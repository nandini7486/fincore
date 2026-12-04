package webhooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

// Delivery results, as reported to Observe.
const (
	ResultDelivered = "delivered"
	ResultRetry     = "retry"
	ResultFailed    = "failed"
)

// Sender sends due deliveries. Several senders (in one process or many)
// can run at once: each claims a different delivery (SKIP LOCKED).
type Sender struct {
	DB     db.Pool
	Client *http.Client // NewClient(...)
	// Lease is how long a claimed delivery is hidden from other senders
	// while this one sends it. If the sender dies, it is retried after
	// that. Must exceed the client's timeout. Default 60s.
	Lease time.Duration
	// Backoff gives the delay after the n-th failed attempt. Default
	// DefaultBackoff.
	Backoff func(attempts int) time.Duration
	// GiveUpAfter: a delivery still failing this long after it was queued
	// (or resent) is marked failed. Default 24h.
	GiveUpAfter time.Duration
	Logger      *slog.Logger
	// Observe, if set, is called once per attempt with its result.
	Observe func(result string, d time.Duration)
	// Now is the clock for signatures; time.Now by default.
	Now func() time.Time
}

// DefaultBackoff doubles from 30s (30s, 1m, 2m ... 32m), capped at 1 hour.
func DefaultBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 8 {
		return time.Hour
	}
	return min(30*time.Second<<(attempts-1), time.Hour)
}

type claimed struct {
	id, body, url, secret string
	previous              *string // the rotated-out secret, while it still signs
	removed               bool
}

// ProcessOne claims one due delivery and attempts it. It returns false when
// none is due. The claim commits before the request is made: no database
// transaction or lock is held while waiting on someone else's server.
func (s *Sender) ProcessOne(ctx context.Context) (bool, error) {
	var c claimed
	err := s.DB.QueryRow(ctx, `
		WITH next AS (
			SELECT id FROM webhook_deliveries
			WHERE status = 'pending' AND next_attempt_at <= now()
			ORDER BY next_attempt_at, id
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE webhook_deliveries d
		SET attempts = d.attempts + 1, next_attempt_at = now() + $1::interval
		FROM next, webhook_endpoints w
		WHERE d.id = next.id AND w.id = d.endpoint_id
		RETURNING d.id, d.body, w.url, w.secret,
		          CASE WHEN w.previous_secret_expires_at > now() THEN w.previous_secret END,
		          w.disabled_at IS NOT NULL`,
		interval(s.lease()),
	).Scan(&c.id, &c.body, &c.url, &c.secret, &c.previous, &c.removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim webhook delivery: %w", err)
	}
	if c.removed {
		// The endpoint was removed after this delivery was claimed by a
		// sender that died; do not send it.
		_, err := s.DB.Exec(ctx, `
			UPDATE webhook_deliveries SET status = 'failed', last_error = 'endpoint removed'
			WHERE id = $1 AND status = 'pending'`, c.id)
		return true, err
	}

	start := time.Now()
	code, sendErr := s.send(ctx, c)
	if ctx.Err() != nil {
		// Shutting down mid-request: leave the lease to expire, so the
		// delivery is retried, rather than recording a failure that was ours.
		return true, nil
	}
	result, err := s.record(context.WithoutCancel(ctx), c.id, code, sendErr)
	if s.Observe != nil {
		s.Observe(result, time.Since(start))
	}
	return true, err
}

// send makes one attempt. It returns the HTTP status (0 if there was none).
func (s *Sender) send(ctx context.Context, c claimed) (int, error) {
	body := []byte(c.body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "FinCore-Webhooks/1")
	req.Header.Set(IDHeader, c.id)
	secrets := []string{c.secret}
	if c.previous != nil {
		secrets = append(secrets, *c.previous)
	}
	req.Header.Set(SignatureHeader, Sign(now(), body, secrets...))
	resp, err := s.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	// Read a little so the connection can be reused; never store it.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, fmt.Errorf("receiver answered %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// record stores an attempt's outcome. On failure it schedules the next
// attempt, or gives up once the next one would fall after GiveUpAfter.
func (s *Sender) record(ctx context.Context, id string, code int, sendErr error) (string, error) {
	var status *int
	if code != 0 {
		status = &code
	}
	if sendErr == nil {
		_, err := s.DB.Exec(ctx, `
			UPDATE webhook_deliveries
			SET status = 'delivered', delivered_at = now(), last_status_code = $2, last_error = NULL
			WHERE id = $1 AND status = 'pending'`, id, status)
		return ResultDelivered, err
	}
	var attempts int
	if err := s.DB.QueryRow(ctx, `SELECT attempts FROM webhook_deliveries WHERE id = $1`, id).Scan(&attempts); err != nil {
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
		UPDATE webhook_deliveries
		SET last_status_code = $2, last_error = $3, next_attempt_at = now() + $4::interval,
		    status = CASE WHEN window_start + $5::interval < now() + $4::interval THEN 'failed' ELSE 'pending' END
		WHERE id = $1 AND status = 'pending'
		RETURNING status`,
		id, status, errorText(sendErr), interval(backoff(attempts)), interval(giveUp)).Scan(&final)
	if errors.Is(err, pgx.ErrNoRows) {
		return ResultFailed, nil // removed meanwhile
	}
	if final == "failed" {
		s.logger().Warn("webhook delivery failed for good", "delivery_id", id, "attempts", attempts, "err", sendErr)
		return ResultFailed, err
	}
	return ResultRetry, err
}

// Run starts workers senders, each sending due deliveries and then
// waiting pollInterval, until ctx is cancelled.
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
						s.logger().Error("webhook sender failed", "err", err)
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

// errorText makes an error storable and short: valid UTF-8, no NUL, at
// most 500 bytes.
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
