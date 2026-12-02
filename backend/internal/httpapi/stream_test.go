package httpapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/httpapi"
	"github.com/nandini7486/fincore/backend/internal/notifications"
	"github.com/nandini7486/fincore/backend/internal/platform/cursor"
)

type sseEvent struct {
	id, event, data string
}

type notificationEvent struct {
	NotificationID string `json:"notification_id"`
	Message        string `json:"message"`
	PaymentID      string `json:"payment_id"`
}

// streamEnv serves the real router from a real HTTP server whose read and
// write timeouts are far shorter than a stream lives, as in production.
type streamEnv struct {
	*moneyEnv
	srv     *httptest.Server
	stopHub context.CancelFunc
	hub     *notifications.Hub
}

func newStreamEnv(t *testing.T, cfg func(*httpapi.StreamConfig)) *streamEnv {
	t.Helper()
	m, signer := sessionEnv(t, httpapi.Limits{})
	hub := notifications.NewHub()
	ctx, stop := context.WithCancel(context.Background())
	go hub.Run(ctx, func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, m.db.DSN) })
	t.Cleanup(stop)
	sc := httpapi.StreamConfig{Hub: hub, PerUser: 5, Total: 100, Heartbeat: 200 * time.Millisecond, ReadLimit: 500, WriteLimit: time.Second}
	if cfg != nil {
		cfg(&sc)
	}
	m.handler = httpapi.NewRouter(httpapi.Deps{DB: m.db.App, Signer: signer, Stream: sc})
	srv := httptest.NewUnstartedServer(m.handler)
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	return &streamEnv{moneyEnv: m, srv: srv, stopHub: stop, hub: hub}
}

// open starts a stream and returns its events as they arrive. The channel
// closes when the server ends the stream.
func (s *streamEnv) open(t *testing.T, token, lastEventID string) (*http.Response, <-chan sseEvent) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.srv.URL+"/api/v1/notifications/stream", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	events := make(chan sseEvent, 100)
	if resp.StatusCode != http.StatusOK {
		close(events)
		return resp, events
	}
	go func() {
		defer close(events)
		sc := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.event != "" {
					events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				ev.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return resp, events
}

func next(t *testing.T, events <-chan sseEvent, within time.Duration) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatal("stream ended")
		}
		return ev
	case <-time.After(within):
		t.Fatalf("no event within %s", within)
	}
	return sseEvent{}
}

func quiet(t *testing.T, events <-chan sseEvent, d time.Duration) {
	t.Helper()
	select {
	case ev, ok := <-events:
		if ok {
			t.Fatalf("unexpected event %+v", ev)
		}
	case <-time.After(d):
	}
}

func decodeNotification(t *testing.T, ev sseEvent) notificationEvent {
	t.Helper()
	if ev.event != "notification" {
		t.Fatalf("event %+v, want a notification", ev)
	}
	var n notificationEvent
	if err := json.Unmarshal([]byte(ev.data), &n); err != nil {
		t.Fatal(err)
	}
	if _, err := cursor.Decode(ev.id); err != nil {
		t.Fatalf("event id %q is not a cursor", ev.id)
	}
	return n
}

// A payment to alice reaches her open stream once the worker commits the
// notification. The stream outlives the server's read and write timeouts.
func TestStreamDeliversNotificationsLive(t *testing.T) {
	// A long heartbeat: delivery within a second must come from the
	// database signal, not from the periodic re-read.
	s := newStreamEnv(t, func(c *httpapi.StreamConfig) { c.Heartbeat = 10 * time.Second })
	s.topUp(t, s.adminToken, s.bobAcct, "100.00")
	s.runWorker(t) // bob's top-up notification: not alice's
	_, alice := s.open(t, s.aliceToken, "")
	_, bob := s.open(t, s.bobToken, "")
	next(t, bob, 2*time.Second) // the top-up, within the overlap window

	time.Sleep(700 * time.Millisecond) // past both server timeouts
	p := s.pay(t, s.bobToken, s.bobAcct, s.aliceAcct, "25.00")
	quiet(t, alice, 300*time.Millisecond) // not before the worker commits
	s.runWorker(t)
	n := decodeNotification(t, next(t, alice, time.Second))
	if n.Message != "You received ₹25.00 from Test." || n.PaymentID != p.payment.PaymentID {
		t.Fatalf("notification %+v, want the ₹25.00 payment %s", n, p.payment.PaymentID)
	}
	quiet(t, bob, 500*time.Millisecond) // bob never sees alice's notification
}

// A notification can commit after a newer one was already streamed (its
// transaction started earlier). It must still be delivered.
func TestStreamDeliversANotificationThatCommitsLate(t *testing.T) {
	s := newStreamEnv(t, nil)
	_, events := s.open(t, s.aliceToken, "")
	quiet(t, events, 200*time.Millisecond)
	alice := s.aliceID(t)
	ctx := context.Background()
	insert := func(tx pgx.Tx, msg string) {
		t.Helper()
		var ev string
		if err := tx.QueryRow(ctx, `INSERT INTO outbox_events (event_type, aggregate_id, payload, processed_at)
			VALUES ('payment.succeeded', gen_random_uuid(), '{}', now()) RETURNING id`).Scan(&ev); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO notifications (user_id, event_id, message) VALUES ($1, $2, $3)`, alice, ev, msg); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notifications.Channel, alice); err != nil {
			t.Fatal(err)
		}
	}
	early, err := s.db.Owner.Begin(ctx) // stamped first, commits last
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = early.Rollback(ctx) }()
	insert(early, "early")
	time.Sleep(20 * time.Millisecond)
	late, err := s.db.Owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	insert(late, "late")
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := decodeNotification(t, next(t, events, 2*time.Second)); n.Message != "late" {
		t.Fatalf("first = %q, want late", n.Message)
	}
	if err := early.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := decodeNotification(t, next(t, events, 2*time.Second)); n.Message != "early" {
		t.Fatalf("second = %q, want early (committed late, stamped earlier)", n.Message)
	}
	quiet(t, events, 500*time.Millisecond) // and nothing is sent twice on one stream
}

// A client that reconnects with Last-Event-ID gets what it missed.
func TestStreamResumesFromLastEventID(t *testing.T) {
	s := newStreamEnv(t, nil)
	s.topUp(t, s.adminToken, s.bobAcct, "100.00")
	resp, events := s.open(t, s.aliceToken, "")
	s.pay(t, s.bobToken, s.bobAcct, s.aliceAcct, "1.00")
	s.runWorker(t)
	first := next(t, events, 2*time.Second)
	_ = resp.Body.Close() // the client goes away

	s.pay(t, s.bobToken, s.bobAcct, s.aliceAcct, "2.00")
	s.runWorker(t)
	_, again := s.open(t, s.aliceToken, first.id)
	seen := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for !seen["You received ₹2.00 from Test."] {
		select {
		case ev := <-again:
			seen[decodeNotification(t, ev).Message] = true
		case <-deadline:
			t.Fatalf("the missed notification was not delivered; got %v", seen)
		}
	}
}

// Logout-all revokes the token; the stream notices at the next heartbeat,
// says why and closes. An expired token ends the same way.
func TestStreamEndsWhenTheTokenIsRevoked(t *testing.T) {
	s := newStreamEnv(t, nil)
	_, tk := s.login(t, "alice@example.com", alicePassword)
	_, events := s.open(t, tk.AccessToken, "")
	quiet(t, events, 300*time.Millisecond)
	if rec := s.postJSON(t, "/api/v1/auth/logout-all", tk.AccessToken, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("logout-all = %d", rec.Code)
	}
	ev := next(t, events, 2*time.Second)
	if ev.event != "end" || !strings.Contains(ev.data, "reauthenticate") {
		t.Fatalf("event %+v, want end/reauthenticate", ev)
	}
	if _, open := <-events; open {
		t.Fatal("stream still open after end")
	}
}

// Signing out of one session ends that session's stream too, not 15
// minutes later when its access token would have expired.
func TestStreamEndsWhenItsSessionSignsOut(t *testing.T) {
	s := newStreamEnv(t, nil)
	_, tk := s.login(t, "alice@example.com", alicePassword)
	_, events := s.open(t, tk.AccessToken, "")
	quiet(t, events, 300*time.Millisecond)
	s.logout(t, tk.RefreshToken)
	ev := next(t, events, 2*time.Second)
	if ev.event != "end" || !strings.Contains(ev.data, "reauthenticate") {
		t.Fatalf("event %+v, want end/reauthenticate", ev)
	}
}

func TestStreamLimitsAndValidation(t *testing.T) {
	s := newStreamEnv(t, func(c *httpapi.StreamConfig) { c.PerUser = 2; c.Total = 3 })
	for i := 0; i < 2; i++ {
		if resp, _ := s.open(t, s.aliceToken, ""); resp.StatusCode != http.StatusOK {
			t.Fatalf("stream %d = %d", i, resp.StatusCode)
		}
	}
	if resp, _ := s.open(t, s.aliceToken, ""); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third stream for one user = %d, want 429", resp.StatusCode)
	}
	if resp, _ := s.open(t, s.bobToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("another user = %d", resp.StatusCode)
	}
	if resp, _ := s.open(t, s.adminToken, ""); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("over the instance limit = %d, want 503", resp.StatusCode)
	}
	if resp, _ := s.open(t, "fct_not_a_token", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token = %d, want 401", resp.StatusCode)
	}
	s2 := newStreamEnv(t, nil)
	if resp, _ := s2.open(t, s2.aliceToken, "not-a-cursor"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad Last-Event-ID = %d, want 400", resp.StatusCode)
	}
}

// Server shutdown ends every stream with a reason, so Shutdown can finish.
func TestStreamEndsOnShutdown(t *testing.T) {
	s := newStreamEnv(t, nil)
	_, events := s.open(t, s.aliceToken, "")
	quiet(t, events, 200*time.Millisecond)
	s.stopHub()
	ev := next(t, events, 2*time.Second)
	if ev.event != "end" || !strings.Contains(ev.data, "shutdown") {
		t.Fatalf("event %+v, want end/shutdown", ev)
	}
}

// If the listening connection dies, the hub reconnects and streams catch up.
func TestStreamSurvivesTheListenerConnectionDying(t *testing.T) {
	s := newStreamEnv(t, nil)
	s.topUp(t, s.adminToken, s.bobAcct, "100.00")
	_, events := s.open(t, s.aliceToken, "")
	quiet(t, events, 300*time.Millisecond)
	var killed int
	if err := s.db.Owner.QueryRow(context.Background(), `
		SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
		WHERE datname = current_database() AND query LIKE 'LISTEN%'`).Scan(&killed); err != nil || killed != 1 {
		t.Fatalf("terminated %d listeners: %v", killed, err)
	}
	s.pay(t, s.bobToken, s.bobAcct, s.aliceAcct, "3.00")
	s.runWorker(t)
	if n := decodeNotification(t, next(t, events, 3*time.Second)); n.Message != "You received ₹3.00 from Test." {
		t.Fatalf("after reconnect: %+v", n)
	}
}

func TestListAccountsShowsOnlyYours(t *testing.T) {
	m := setupMoney(t)
	extra := m.createAccount(t, m.aliceToken).AccountID
	rec := m.send(t, http.MethodGet, "/api/v1/accounts", m.aliceToken, nil, "")
	var body struct {
		Accounts []struct {
			AccountID string `json:"account_id"`
		} `json:"accounts"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	if len(body.Accounts) != 2 || body.Accounts[0].AccountID != m.aliceAcct || body.Accounts[1].AccountID != extra {
		t.Fatalf("accounts = %+v, want alice's two, oldest first", body.Accounts)
	}
}
