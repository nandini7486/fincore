// Package stream publishes payment events to NATS JetStream (ADR 0018), so
// that other services (the AI service) can react to them as they happen.
//
// It is the outbox pattern again: an outbox handler queues one
// stream_messages row per event, in the outbox transaction, and Publishers
// send queued rows to JetStream outside any transaction. Each message carries
// the outbox event ID as Nats-Msg-Id, so JetStream drops a resend within its
// duplicate window; consumers must still be idempotent (at least once).
package stream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/platform/ids"
)

// Stream layout. Consumers bind to these names.
const (
	StreamName    = "FINCORE_EVENTS"
	SubjectPrefix = "fincore.events."
	// SchemaVersion is the envelope's "schema"; a breaking change bumps it.
	SchemaVersion = 1
)

// Envelope is what is published: the event's identity and time, and the
// payment exactly as the outbox recorded it. No names, emails or balances.
type Envelope struct {
	Schema     int                   `json:"schema"`
	ID         string                `json:"id"` // the outbox event ID, also Nats-Msg-Id
	Type       string                `json:"type"`
	OccurredAt time.Time             `json:"occurred_at"`
	Data       outbox.SucceededEvent `json:"data"`
}

// Subject is where an event type is published.
func Subject(eventType string) string { return SubjectPrefix + eventType }

// Handlers returns the outbox handlers that queue events for publishing.
// With enabled false (no NATS configured) it returns none: the payment
// events have other handlers, so nothing is left unacknowledged.
func Handlers(enabled bool) map[string]outbox.Handler {
	if !enabled {
		return map[string]outbox.Handler{}
	}
	return map[string]outbox.Handler{
		outbox.PaymentSucceeded: queue,
		outbox.TopUpSucceeded:   queue,
	}
}

func queue(ctx context.Context, tx pgx.Tx, e outbox.Event) error {
	env, err := envelope(e)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(env)
	if err != nil {
		return err
	}
	// A redelivered outbox event inserts nothing (ADR 0004).
	_, err = tx.Exec(ctx, `
		INSERT INTO stream_messages (event_id, subject, payload) VALUES ($1, $2, $3)
		ON CONFLICT (event_id) DO NOTHING`, e.ID, Subject(e.Type), payload)
	if err != nil {
		return fmt.Errorf("queue stream message: %w", err)
	}
	return nil
}

// envelope checks the outbox payload strictly: unknown fields or a payment
// that does not match the event type are refused rather than published.
func envelope(e outbox.Event) (Envelope, error) {
	var ev outbox.SucceededEvent
	dec := json.NewDecoder(bytes.NewReader(e.Payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ev); err != nil {
		return Envelope{}, fmt.Errorf("decode %s payload: %w", e.Type, err)
	}
	want := string(payments.Transfer)
	if e.Type == outbox.TopUpSucceeded {
		want = string(payments.TopUp)
	}
	if ev.Type != want || !ids.IsUUID(ev.PaymentID) || !ids.IsUUID(ev.SenderAccountID) ||
		!ids.IsUUID(ev.ReceiverAccountID) || ev.AmountMinor <= 0 || ev.Currency != "INR" {
		return Envelope{}, fmt.Errorf("%s payload is incomplete or invalid", e.Type)
	}
	return Envelope{Schema: SchemaVersion, ID: e.ID, Type: e.Type, OccurredAt: e.CreatedAt.UTC(), Data: ev}, nil
}
