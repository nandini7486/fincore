package webhooks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

// MaxEndpointsPerUser bounds how many active endpoints one user may have.
const MaxEndpointsPerUser = 5

var (
	ErrTooMany  = errors.New("webhook endpoint limit reached")
	ErrNotFound = errors.New("webhook endpoint not found")
	// ErrNotOwner: the endpoint exists but belongs to someone else. Callers
	// answer exactly as for ErrNotFound (ADR 0001).
	ErrNotOwner = errors.New("webhook endpoint belongs to another user")
)

// Endpoint is a registered URL. Secret is set only when it was just
// created: it is shown to the user once.
type Endpoint struct {
	ID        string
	URL       string
	Secret    string
	CreatedAt time.Time
}

// Create registers url (already validated) for userID. It locks the user
// row, so concurrent requests cannot together pass the limit.
func Create(ctx context.Context, tx pgx.Tx, userID, url string) (Endpoint, error) {
	// Lock, then count, in two statements. In one statement the count's
	// snapshot is taken before waiting for the lock, so racing requests
	// would all count the endpoints as they were before any of them.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		return Endpoint{}, fmt.Errorf("lock user: %w", err)
	}
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM webhook_endpoints WHERE user_id = $1 AND disabled_at IS NULL`, userID).Scan(&n); err != nil {
		return Endpoint{}, fmt.Errorf("count webhook endpoints: %w", err)
	}
	if n >= MaxEndpointsPerUser {
		return Endpoint{}, ErrTooMany
	}
	e := Endpoint{URL: url, Secret: NewSecret()}
	if err := tx.QueryRow(ctx, `
		INSERT INTO webhook_endpoints (user_id, url, secret) VALUES ($1, $2, $3)
		RETURNING id, created_at`, userID, url, e.Secret).Scan(&e.ID, &e.CreatedAt); err != nil {
		return Endpoint{}, fmt.Errorf("insert webhook endpoint: %w", err)
	}
	// Where payment data goes is a security matter: the user is told (ADR 0017).
	if err := outbox.Write(ctx, tx, outbox.WebhookCreated, e.ID, outbox.SecurityEvent{
		UserID: userID, WebhookID: e.ID, URL: e.URL, At: e.CreatedAt.UTC()}); err != nil {
		return Endpoint{}, err
	}
	return e, nil
}

// List returns userID's active endpoints, oldest first, without secrets.
func List(ctx context.Context, q db.DBTX, userID string) ([]Endpoint, error) {
	rows, err := q.Query(ctx, `
		SELECT id, url, created_at FROM webhook_endpoints
		WHERE user_id = $1 AND disabled_at IS NULL
		ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list webhook endpoints: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Endpoint, error) {
		var e Endpoint
		err := r.Scan(&e.ID, &e.URL, &e.CreatedAt)
		return e, err
	})
}

// Delete disables userID's endpoint id and ends its pending deliveries, in
// tx. id must be a valid UUID.
func Delete(ctx context.Context, tx pgx.Tx, userID, id string) error {
	var owner string
	var disabled *time.Time
	err := tx.QueryRow(ctx, `SELECT user_id, disabled_at FROM webhook_endpoints WHERE id = $1 FOR UPDATE`, id).
		Scan(&owner, &disabled)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("look up webhook endpoint: %w", err)
	case owner != userID:
		return ErrNotOwner
	case disabled != nil:
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `UPDATE webhook_endpoints SET disabled_at = now() WHERE id = $1`, id); err != nil {
		return fmt.Errorf("disable webhook endpoint: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE webhook_deliveries SET status = 'failed', last_error = 'endpoint removed'
		WHERE endpoint_id = $1 AND status = 'pending'`, id); err != nil {
		return fmt.Errorf("end pending deliveries: %w", err)
	}
	return nil
}
