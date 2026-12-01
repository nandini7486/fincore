package notifications

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

// Channel is the PostgreSQL NOTIFY channel. The worker notifies it with the
// receiving user's ID in the same transaction that inserts the notification,
// so the signal is delivered only if, and when, the notification commits.
const Channel = "fincore_notifications"

// notify signals the API that userID has a new notification. Call it in the
// transaction that inserted the notification.
func notify(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, Channel, userID); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	return nil
}

// Hub listens on Channel with one dedicated connection and wakes the streams
// of the user each signal names. A wake-up says only "look again"; streams
// read the notifications themselves, so a lost or merged signal costs a
// little latency, never a notification.
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
	done chan struct{}
}

func NewHub() *Hub {
	return &Hub{subs: map[string]map[chan struct{}]struct{}{}, done: make(chan struct{})}
}

// Subscribe returns a channel that receives a value whenever userID may have
// new notifications, and a function to stop. The channel holds at most one
// pending wake-up.
func (h *Hub) Subscribe(userID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	if h.subs[userID] == nil {
		h.subs[userID] = map[chan struct{}]struct{}{}
	}
	h.subs[userID][ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs[userID], ch)
		if len(h.subs[userID]) == 0 {
			delete(h.subs, userID)
		}
		h.mu.Unlock()
	}
}

// Done is closed when the hub stops (server shutdown): streams then end.
func (h *Hub) Done() <-chan struct{} { return h.done }

func (h *Hub) wake(userID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[userID] {
		select {
		case ch <- struct{}{}:
		default: // a wake-up is already pending
		}
	}
}

func (h *Hub) wakeAll() {
	h.mu.Lock()
	users := make([]string, 0, len(h.subs))
	for u := range h.subs {
		users = append(users, u)
	}
	h.mu.Unlock()
	for _, u := range users {
		h.wake(u)
	}
}

// Run listens until ctx ends, then closes Done. If the connection fails it
// reconnects with backoff, and wakes every stream afterwards: signals sent
// while it was down are lost, so everyone looks again.
func (h *Hub) Run(ctx context.Context, connect func(context.Context) (*pgx.Conn, error)) {
	defer close(h.done)
	backoff := 100 * time.Millisecond
	for ctx.Err() == nil {
		err := h.listen(ctx, connect)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("notification listener lost its connection; reconnecting", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (h *Hub) listen(ctx context.Context, connect func(context.Context) (*pgx.Conn, error)) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	h.wakeAll()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		h.wake(n.Payload)
	}
}

// Overlap is how far back a stream looks again on every read. A notification
// is stamped when its transaction starts but becomes visible when it
// commits, so one committed later can carry an earlier timestamp than one
// already sent. Worker transactions are short (seconds at most); a minute of
// overlap, with already-sent IDs skipped, means none is missed.
const Overlap = time.Minute

// Since returns the user's notifications created after since minus Overlap,
// oldest first, at most limit. Callers skip IDs they have already sent.
func Since(ctx context.Context, q db.DBTX, userID string, since time.Time, limit int) ([]Notification, error) {
	rows, err := q.Query(ctx, `
		SELECT n.id, n.message, e.aggregate_id, n.created_at
		FROM notifications n JOIN outbox_events e ON e.id = n.event_id
		WHERE n.user_id = $1 AND n.created_at > $2
		ORDER BY n.created_at, n.id
		LIMIT $3`, userID, since.Add(-Overlap), limit)
	if err != nil {
		return nil, fmt.Errorf("read new notifications: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Notification, error) {
		var n Notification
		err := r.Scan(&n.ID, &n.Message, &n.PaymentID, &n.CreatedAt)
		return n, err
	})
}
