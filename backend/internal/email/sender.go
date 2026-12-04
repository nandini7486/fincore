package email

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

// Results, as reported to Observe.
const (
	ResultSent   = "sent"
	ResultRetry  = "retry"
	ResultFailed = "failed"
)

// Transport sends one built message. *SMTP is the real one.
type Transport interface {
	Send(ctx context.Context, to string, msg []byte) error
}

// Sender sends queued messages. Several can run at once (SKIP LOCKED).
type Sender struct {
	DB        db.Pool
	Transport Transport
	From      string
	// Lease hides a claimed message from other senders while it is sent;
	// if this sender dies it is retried after that. Must exceed the
	// transport's timeout. Default 60s.
	Lease time.Duration
	// Backoff gives the delay after the n-th failed attempt. Default
	// DefaultBackoff.
	Backoff func(attempts int) time.Duration
	// GiveUpAfter: a message still failing this long after it was queued
	// is marked failed. Default 24h.
	GiveUpAfter time.Duration
	Logger      *slog.Logger
	// Observe, if set, is called once per attempt with its result.
	Observe func(result string, d time.Duration)
}

// DefaultBackoff doubles from 30s, capped at 1 hour.
func DefaultBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 8 {
		return time.Hour
	}
	return min(30*time.Second<<(attempts-1), time.Hour)
}

// ProcessOne claims one due message and sends it. It returns false when
// none is due. The claim commits before SMTP starts: nothing is locked
// while waiting on the mail server.
func (s *Sender) ProcessOne(ctx context.Context) (bool, error) {
	var m Message
	err := s.DB.QueryRow(ctx, `
		WITH next AS (
			SELECT id FROM email_messages
			WHERE status = 'pending' AND next_attempt_at <= now()
			ORDER BY next_attempt_at, id
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE email_messages m
		SET attempts = m.attempts + 1, next_attempt_at = now() + $1::interval
		FROM next
		WHERE m.id = next.id
		RETURNING m.id, m.to_address, m.subject, m.body, m.created_at`,
		interval(s.lease()),
	).Scan(&m.ID, &m.To, &m.Subject, &m.Body, &m.Created)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim email: %w", err)
	}
	start := time.Now()
	sendErr := s.send(ctx, m)
	if ctx.Err() != nil {
		// Shutting down mid-send: let the lease expire and retry, rather
		// than record a failure that was ours.
		return true, nil
	}
	result, err := s.record(context.WithoutCancel(ctx), m.ID, sendErr)
	if s.Observe != nil {
		s.Observe(result, time.Since(start))
	}
	return true, err
}

func (s *Sender) send(ctx context.Context, m Message) error {
	raw, err := Build(s.From, m)
	if err != nil {
		return PermanentError{err} // the same message would fail every time
	}
	return s.Transport.Send(ctx, m.To, raw)
}

// record stores an attempt's outcome: sent; failed for good on a permanent
// error or once the next attempt would fall after GiveUpAfter; otherwise
// rescheduled.
func (s *Sender) record(ctx context.Context, id string, sendErr error) (string, error) {
	if sendErr == nil {
		_, err := s.DB.Exec(ctx, `
			UPDATE email_messages SET status = 'sent', sent_at = now(), last_error = NULL
			WHERE id = $1 AND status = 'pending'`, id)
		return ResultSent, err
	}
	var perm PermanentError
	if errors.As(sendErr, &perm) {
		_, err := s.DB.Exec(ctx, `
			UPDATE email_messages SET status = 'failed', last_error = $2
			WHERE id = $1 AND status = 'pending'`, id, errorText(sendErr))
		s.logger().Warn("email refused for good", "email_id", id, "err", sendErr)
		return ResultFailed, err
	}
	var attempts int
	if err := s.DB.QueryRow(ctx, `SELECT attempts FROM email_messages WHERE id = $1`, id).Scan(&attempts); err != nil {
		return ResultRetry, err
	}
	backoff := s.Backoff
	if backoff == nil {
		backoff = DefaultBackoff
	}
	giveUp := s.GiveUpAfter
	if giveUp <= 0 {
		giveUp = 24 * time.Hour
	}
	var final string
	err := s.DB.QueryRow(ctx, `
		UPDATE email_messages
		SET last_error = $2, next_attempt_at = now() + $3::interval,
		    status = CASE WHEN created_at + $4::interval < now() + $3::interval THEN 'failed' ELSE 'pending' END
		WHERE id = $1 AND status = 'pending'
		RETURNING status`,
		id, errorText(sendErr), interval(backoff(attempts)), interval(giveUp)).Scan(&final)
	if errors.Is(err, pgx.ErrNoRows) {
		return ResultFailed, nil
	}
	if final == "failed" {
		s.logger().Warn("email failed for good", "email_id", id, "attempts", attempts, "err", sendErr)
		return ResultFailed, err
	}
	return ResultRetry, err
}

// Run starts workers senders, each sending due messages and then waiting
// pollInterval, until ctx is cancelled.
func (s *Sender) Run(ctx context.Context, workers int, pollInterval time.Duration) {
	var wg sync.WaitGroup
	for range max(workers, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(pollInterval)
			defer t.Stop()
			for {
				for ctx.Err() == nil {
					found, err := s.ProcessOne(ctx)
					if err != nil && ctx.Err() == nil {
						s.logger().Error("email sender failed", "err", err)
					}
					if !found || err != nil {
						break
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	}
	wg.Wait()
}

func (s *Sender) lease() time.Duration {
	if s.Lease > 0 {
		return s.Lease
	}
	return time.Minute
}

func (s *Sender) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func interval(d time.Duration) string { return fmt.Sprintf("%d milliseconds", d.Milliseconds()) }

// errorText makes an error storable: valid UTF-8, no NUL, at most 500 bytes.
func errorText(err error) string {
	s := strings.ReplaceAll(strings.ToValidUTF8(err.Error(), "�"), "\x00", "�")
	n := 500
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
