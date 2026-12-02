package webhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/money"
	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/platform/ids"
)

// Handlers returns the outbox handlers that queue webhook deliveries.
func Handlers() map[string]outbox.Handler {
	return map[string]outbox.Handler{
		outbox.PaymentSucceeded: fanOut,
		outbox.TopUpSucceeded:   fanOut,
	}
}

// Message is the body sent to an endpoint. It is built for one recipient
// and carries nothing of the other party's beyond the account ID they
// already see on the payment: never a balance or a name.
type Message struct {
	ID        string      `json:"id"`
	Type      string      `json:"type"`
	CreatedAt time.Time   `json:"created_at"`
	Data      MessageData `json:"data"`
}

type MessageData struct {
	PaymentID             string  `json:"payment_id"`
	PaymentType           string  `json:"payment_type"`
	Direction             string  `json:"direction"` // debit or credit
	AccountID             string  `json:"account_id"`
	CounterpartyAccountID *string `json:"counterparty_account_id"` // null for top-ups
	Amount                string  `json:"amount"`
	Currency              string  `json:"currency"`
}

// fanOut queues one delivery per endpoint of each party: the receiver
// (credit) and, for transfers, the sender (debit). It runs in the outbox
// transaction and is idempotent: UNIQUE (endpoint_id, event_id, direction).
func fanOut(ctx context.Context, tx pgx.Tx, e outbox.Event) error {
	var ev outbox.SucceededEvent
	if err := json.Unmarshal(e.Payload, &ev); err != nil {
		return fmt.Errorf("decode %s payload: %w", e.Type, err)
	}
	if (ev.Type != string(payments.Transfer) && ev.Type != string(payments.TopUp)) ||
		!ids.IsUUID(ev.SenderAccountID) || !ids.IsUUID(ev.ReceiverAccountID) || ev.AmountMinor <= 0 || ev.PaymentID == "" {
		return fmt.Errorf("%s payload is incomplete or invalid", e.Type)
	}

	type party struct {
		direction, account string
		counterparty       *string
	}
	sender, receiver := ev.SenderAccountID, ev.ReceiverAccountID
	parties := []party{{"credit", receiver, &sender}}
	if ev.Type == string(payments.TopUp) {
		parties[0].counterparty = nil // the treasury: not meaningful to the user
	} else {
		parties = append(parties, party{"debit", sender, &receiver})
	}

	for _, p := range parties {
		rows, err := tx.Query(ctx, `
			SELECT w.id FROM webhook_endpoints w
			JOIN accounts a ON a.user_id = w.user_id
			WHERE a.id = $1 AND w.disabled_at IS NULL
			ORDER BY w.id`, p.account)
		if err != nil {
			return fmt.Errorf("find webhook endpoints: %w", err)
		}
		endpoints, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("find webhook endpoints: %w", err)
		}
		for _, endpoint := range endpoints {
			msg := Message{
				ID: ids.New(), Type: e.Type, CreatedAt: e.CreatedAt.UTC().Truncate(time.Millisecond),
				Data: MessageData{
					PaymentID: ev.PaymentID, PaymentType: ev.Type, Direction: p.direction,
					AccountID: p.account, CounterpartyAccountID: p.counterparty,
					Amount: money.Format(ev.AmountMinor), Currency: ev.Currency,
				},
			}
			body, err := json.Marshal(msg)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO webhook_deliveries (id, endpoint_id, event_id, direction, event_type, body)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (endpoint_id, event_id, direction) DO NOTHING`,
				msg.ID, endpoint, e.ID, p.direction, e.Type, string(body)); err != nil {
				return fmt.Errorf("queue webhook delivery: %w", err)
			}
		}
	}
	return nil
}
