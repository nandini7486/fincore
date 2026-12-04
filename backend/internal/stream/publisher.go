package stream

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
	ResultPublished = "published"
	ResultRetry     = "retry"
)

// Bus publishes one message and returns once the stream has stored it.
// *JetStream is the real one.
type Bus interface {
	Publish(ctx context.Context, subject string, data []byte, msgID string) error
}

// Publisher sends queued stream messages. Several can run at once (SKIP
// LOCKED). A message is retried until it is published: the stream is a
// record of payments, and a gap would go unnoticed by consumers.
type Publisher struct {
	DB  db.Pool
	Bus Bus
	// Lease hides a claimed message from other publishers while it is
	// sent; if this one dies it is retried after that. It must exceed the
	// publish timeout, and stay well inside the stream's duplicate window
	// so a resend after a lost acknowledgement is dropped. Default 30s.
	Lease time.Duration
	// Backoff gives the delay after the n-th failed attempt. Default
	// DefaultBackoff.
	Backoff func(attempts int) time.Duration
	Logger  *slog.Logger
	// Observe, if set, is called once per attempt with its result.
	Observe func(result string, d time.Duration)
}

// DefaultBackoff doubles from 1s, capped at 1 minute: NATS is ours and
// nearby, so it is usually back soon.
func DefaultBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 7 {
		return time.Minute
	}
	return min(time.Second<<(attempts-1), time.Minute)
}

// ProcessOne claims one due message and publishes it. It returns false when
// none is due. The claim commits before publishing: nothing is locked while
// waiting on NATS.
func (p *Publisher) ProcessOne(ctx context.Context) (bool, error) {
	var id, subject string
	var payload []byte
	err := p.DB.QueryRow(ctx, `
		WITH next AS (
			SELECT event_id FROM stream_messages
			WHERE status = 'pending' AND next_attempt_at <= now()
			ORDER BY next_attempt_at, created_at, event_id
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE stream_messages m
		SET attempts = m.attempts + 1, next_attempt_at = now() + $1::interval
		FROM next
		WHERE m.event_id = next.event_id
		RETURNING m.event_id, m.subject, m.payload::text`,
		interval(p.lease()),
	).Scan(&id, &subject, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim stream message: %w", err)
	}
	start := time.Now()
	pubErr := p.Bus.Publish(ctx, subject, payload, id)
	if ctx.Err() != nil {
		// Shutting down mid-publish: the lease expires and it is sent again;
		// the duplicate window drops it if this one got through.
		return true, nil
	}
	result, err := p.record(context.WithoutCancel(ctx), id, pubErr)
	if p.Observe != nil {
		p.Observe(result, time.Since(start))
	}
	return true, err
}

func (p *Publisher) record(ctx context.Context, id string, pubErr error) (string, error) {
	if pubErr == nil {
		_, err := p.DB.Exec(ctx, `
			UPDATE stream_messages SET status = 'published', published_at = now(), last_error = NULL
			WHERE event_id = $1 AND status = 'pending'`, id)
		return ResultPublished, err
	}
	backoff := p.Backoff
	if backoff == nil {
		backoff = DefaultBackoff
	}
	var attempts int
	if err := p.DB.QueryRow(ctx, `SELECT attempts FROM stream_messages WHERE event_id = $1`, id).Scan(&attempts); err != nil {
		return ResultRetry, err
	}
	_, err := p.DB.Exec(ctx, `
		UPDATE stream_messages SET last_error = $2, next_attempt_at = now() + $3::interval
		WHERE event_id = $1 AND status = 'pending'`,
		id, errorText(pubErr), interval(backoff(attempts)))
	if attempts == 1 || attempts%10 == 0 {
		p.logger().Warn("publishing to NATS failed; will retry", "event_id", id, "attempts", attempts, "err", pubErr)
	}
	return ResultRetry, err
}

// Run starts workers publishers, each publishing due messages and then
// waiting pollInterval, until ctx is cancelled.
func (p *Publisher) Run(ctx context.Context, workers int, pollInterval time.Duration) {
	var wg sync.WaitGroup
	for range max(workers, 1) {
		wg.Go(func() {
			t := time.NewTicker(pollInterval)
			defer t.Stop()
			for {
				for ctx.Err() == nil {
					found, err := p.ProcessOne(ctx)
					if err != nil && ctx.Err() == nil {
						p.logger().Error("stream publisher failed", "err", err)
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
		})
	}
	wg.Wait()
}

func (p *Publisher) lease() time.Duration {
	if p.Lease > 0 {
		return p.Lease
	}
	return 30 * time.Second
}

func (p *Publisher) logger() *slog.Logger {
	if p.Logger != nil {
		return p.Logger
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
