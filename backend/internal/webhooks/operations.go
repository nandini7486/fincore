package webhooks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/platform/cursor"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

// RotationOverlap is how long the previous secret keeps signing after a
// rotation, so receivers can switch without dropping messages.
const RotationOverlap = 24 * time.Hour

var (
	// ErrEndpointRemoved: the endpoint exists and is the caller's, but was
	// removed, so nothing can be sent to it.
	ErrEndpointRemoved = errors.New("webhook endpoint was removed")
	// ErrDeliveryNotFound: no such delivery on this endpoint.
	ErrDeliveryNotFound = errors.New("webhook delivery not found")
	// ErrNotFailed: only a failed delivery can be resent.
	ErrNotFailed = errors.New("webhook delivery has not failed")
)

// owned checks that endpoint id exists and is userID's, optionally locking
// it, and reports whether it was removed. id must be a valid UUID.
func owned(ctx context.Context, q db.DBTX, userID, id string, lock bool) (removed bool, err error) {
	sql := `SELECT user_id, disabled_at IS NOT NULL FROM webhook_endpoints WHERE id = $1`
	if lock {
		sql += ` FOR UPDATE`
	}
	var owner string
	err = q.QueryRow(ctx, sql, id).Scan(&owner, &removed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, ErrNotFound
	case err != nil:
		return false, fmt.Errorf("look up webhook endpoint: %w", err)
	case owner != userID:
		return false, ErrNotOwner
	}
	return removed, nil
}

// Delivery is one entry of an endpoint's delivery log.
type Delivery struct {
	ID             string
	EventType      string
	PaymentID      string
	Direction      string
	Status         string
	Attempts       int
	LastStatusCode *int
	LastError      *string
	NextAttemptAt  *time.Time // pending only
	CreatedAt      time.Time
	DeliveredAt    *time.Time
}

// ListDeliveries returns up to limit of the deliveries to userID's endpoint,
// newest first, after the given cursor (nil for the first page). next is
// nil on the last page. A removed endpoint keeps its log.
func ListDeliveries(ctx context.Context, q db.DBTX, userID, endpointID string, after *cursor.Cursor, limit int) (page []Delivery, next *cursor.Cursor, err error) {
	if limit < 1 {
		return nil, nil, fmt.Errorf("limit must be positive")
	}
	if _, err := owned(ctx, q, userID, endpointID, false); err != nil {
		return nil, nil, err
	}
	const cols = `id, event_type, body::jsonb -> 'data' ->> 'payment_id', direction, status, attempts,
		last_status_code, last_error, CASE WHEN status = 'pending' THEN next_attempt_at END, created_at, delivered_at`
	var rows pgx.Rows
	if after == nil {
		rows, err = q.Query(ctx, `SELECT `+cols+` FROM webhook_deliveries WHERE endpoint_id = $1
			ORDER BY created_at DESC, id DESC LIMIT $2`, endpointID, limit+1)
	} else {
		rows, err = q.Query(ctx, `SELECT `+cols+` FROM webhook_deliveries WHERE endpoint_id = $1
			AND (created_at, id) < ($2, $3) ORDER BY created_at DESC, id DESC LIMIT $4`,
			endpointID, after.CreatedAt, after.ID, limit+1)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list webhook deliveries: %w", err)
	}
	page, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Delivery, error) {
		var d Delivery
		var payment *string
		err := r.Scan(&d.ID, &d.EventType, &payment, &d.Direction, &d.Status, &d.Attempts,
			&d.LastStatusCode, &d.LastError, &d.NextAttemptAt, &d.CreatedAt, &d.DeliveredAt)
		if payment != nil {
			d.PaymentID = *payment
		}
		return d, err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list webhook deliveries: %w", err)
	}
	if len(page) > limit {
		page = page[:limit]
		last := page[limit-1]
		next = &cursor.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	return page, next, nil
}

// Retry puts a failed delivery to userID's live endpoint back in the queue,
// due now, with a fresh window. The same id and body are sent again.
func Retry(ctx context.Context, tx pgx.Tx, userID, endpointID, deliveryID string) error {
	removed, err := owned(ctx, tx, userID, endpointID, true)
	if err != nil {
		return err
	}
	if removed {
		return ErrEndpointRemoved
	}
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM webhook_deliveries WHERE id = $1 AND endpoint_id = $2 FOR UPDATE`,
		deliveryID, endpointID).Scan(&status)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrDeliveryNotFound
	case err != nil:
		return fmt.Errorf("look up webhook delivery: %w", err)
	case status != "failed":
		return fmt.Errorf("%w: it is %s", ErrNotFailed, status)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE webhook_deliveries
		SET status = 'pending', next_attempt_at = now(), window_start = now()
		WHERE id = $1`, deliveryID); err != nil {
		return fmt.Errorf("requeue webhook delivery: %w", err)
	}
	return nil
}

// RotateSecret gives userID's live endpoint a new secret and keeps the
// current one signing for RotationOverlap. The returned Endpoint carries the
// new secret: it is shown once.
func RotateSecret(ctx context.Context, tx pgx.Tx, userID, endpointID string) (Endpoint, error) {
	removed, err := owned(ctx, tx, userID, endpointID, true) // the lock serialises rotations
	if err != nil {
		return Endpoint{}, err
	}
	if removed {
		return Endpoint{}, ErrEndpointRemoved
	}
	e := Endpoint{ID: endpointID, Secret: NewSecret()}
	if err := tx.QueryRow(ctx, `
		UPDATE webhook_endpoints
		SET previous_secret = secret, previous_secret_expires_at = now() + $3::interval, secret = $2
		WHERE id = $1
		RETURNING url, created_at`, endpointID, e.Secret, interval(RotationOverlap)).Scan(&e.URL, &e.CreatedAt); err != nil {
		return Endpoint{}, fmt.Errorf("rotate webhook secret: %w", err)
	}
	if err := outbox.Write(ctx, tx, outbox.WebhookSecretRotated, endpointID, outbox.SecurityEvent{
		UserID: userID, WebhookID: endpointID, URL: e.URL, At: time.Now().UTC()}); err != nil {
		return Endpoint{}, err
	}
	return e, nil
}
