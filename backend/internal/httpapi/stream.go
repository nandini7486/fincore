package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/notifications"
	"github.com/nandini7486/fincore/backend/internal/platform/cursor"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
	"github.com/nandini7486/fincore/backend/internal/platform/metrics"
)

// StreamConfig bounds the notification stream. The zero value disables the
// endpoint (404), which is what tests of other routes get.
type StreamConfig struct {
	Hub        *notifications.Hub
	PerUser    int           // open streams per user
	Total      int           // open streams per API instance
	Heartbeat  time.Duration // keep-alive, re-authentication and re-read interval
	ReadLimit  int           // notifications read per wake-up
	WriteLimit time.Duration // deadline for each write to the client
}

// DefaultStreamConfig is used by the API binary.
func DefaultStreamConfig(h *notifications.Hub) StreamConfig {
	return StreamConfig{Hub: h, PerUser: 5, Total: 1000, Heartbeat: 15 * time.Second, ReadLimit: 500, WriteLimit: 10 * time.Second}
}

type streamCounts struct {
	mu      sync.Mutex
	total   int
	perUser map[string]int
}

// open reserves a stream slot; "" means granted, otherwise the error code.
func (c *streamCounts) open(user string, cfg StreamConfig) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.perUser[user] >= cfg.PerUser:
		return "TOO_MANY_STREAMS"
	case c.total >= cfg.Total:
		return "STREAMS_UNAVAILABLE"
	}
	c.perUser[user]++
	c.total++
	return ""
}

func (c *streamCounts) close(user string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total--
	if c.perUser[user]--; c.perUser[user] == 0 {
		delete(c.perUser, user)
	}
}

// streamNotifications handles GET /api/v1/notifications/stream: the caller's
// new notifications as Server-Sent Events.
//
//   - Each event's id is a cursor. A reconnecting client sends it back as
//     Last-Event-ID and receives what it missed.
//   - Delivery is at least once: an event may be sent again after a
//     reconnect. Clients drop duplicates by notification_id.
//   - The token is checked again on every heartbeat. When it expires or is
//     revoked (logout-all, password change) the stream sends "end" and
//     closes; the client reconnects with a fresh token.
func streamNotifications(p Pool, signer *auth.Signer, cfg StreamConfig, m *metrics.HTTP) http.HandlerFunc {
	counts := &streamCounts{perUser: map[string]int{}}
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Hub == nil {
			httpx.WriteError(w, r, http.StatusNotFound, "NOT_FOUND", "Resource not found.")
			return
		}
		id, _ := auth.FromContext(r.Context())
		token, _ := auth.BearerToken(r.Header.Get("Authorization"))

		since := time.Time{}
		if last := r.Header.Get("Last-Event-ID"); last != "" {
			c, err := cursor.Decode(last)
			if err != nil {
				httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_CURSOR", "Last-Event-ID is not a stream event ID.")
				return
			}
			since = c.CreatedAt
		} else if err := p.QueryRow(r.Context(), `SELECT now()`).Scan(&since); err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}

		switch code := counts.open(id.UserID, cfg); code {
		case "TOO_MANY_STREAMS":
			w.Header().Set("Retry-After", "5")
			httpx.WriteError(w, r, http.StatusTooManyRequests, code, "Too many open notification streams for this user.")
			return
		case "STREAMS_UNAVAILABLE":
			w.Header().Set("Retry-After", "5")
			httpx.WriteError(w, r, http.StatusServiceUnavailable, code, "No notification streams available; retry shortly.")
			return
		}
		defer counts.close(id.UserID)
		m.StreamOpened()
		defer m.StreamClosed()

		wake, stop := cfg.Hub.Subscribe(id.UserID)
		defer stop()

		// The server's WriteTimeout is for ordinary requests; a stream lives
		// for minutes, so each write gets its own deadline instead.
		rc := http.NewResponseController(w)
		write := func(s string) error {
			if err := rc.SetWriteDeadline(time.Now().Add(cfg.WriteLimit)); err != nil {
				return err
			}
			if _, err := fmt.Fprint(w, s); err != nil {
				return err
			}
			return rc.Flush()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Accel-Buffering", "no") // proxies must not buffer the stream
		w.WriteHeader(http.StatusOK)
		if write("retry: 3000\n\n") != nil {
			return
		}

		sent := map[string]time.Time{}
		send := func() error {
			page, err := notifications.Since(r.Context(), p, id.UserID, since, cfg.ReadLimit)
			if err != nil {
				return err
			}
			for _, n := range page {
				if _, ok := sent[n.ID]; ok {
					continue
				}
				data, _ := json.Marshal(notificationResponse{
					NotificationID: n.ID, Message: n.Message, PaymentID: n.PaymentID, CreatedAt: n.CreatedAt.UTC(),
				})
				ev := cursor.Cursor{CreatedAt: n.CreatedAt, ID: n.ID}.Encode()
				if err := write("id: " + ev + "\nevent: notification\ndata: " + string(data) + "\n\n"); err != nil {
					return err
				}
				sent[n.ID] = n.CreatedAt
				if n.CreatedAt.After(since) {
					since = n.CreatedAt
				}
			}
			for k, at := range sent { // forget what can no longer come back
				if at.Before(since.Add(-notifications.Overlap)) {
					delete(sent, k)
				}
			}
			return nil
		}

		heartbeat := time.NewTicker(cfg.Heartbeat)
		defer heartbeat.Stop()
		if send() != nil {
			return
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case <-cfg.Hub.Done():
				_ = write("event: end\ndata: {\"reason\":\"shutdown\"}\n\n")
				return
			case <-wake:
			case <-heartbeat.C:
				if _, err := auth.Authenticate(r.Context(), p, signer, token); err != nil {
					_ = write("event: end\ndata: {\"reason\":\"reauthenticate\"}\n\n")
					return
				}
				if write(": keep-alive\n\n") != nil {
					return
				}
			}
			if send() != nil {
				return
			}
		}
	}
}
