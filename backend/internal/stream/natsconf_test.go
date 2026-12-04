package stream_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/nandini7486/fincore/backend/internal/stream"
)

const (
	AIAPIPrefix    = "events.api"
	workerPassword = "worker-test-password"
	aiPassword     = "ai-test-password"
)

// confServer runs NATS with the real devops/docker/nats/nats.conf, only
// moved to a free port and a temporary store.
func confServer(t *testing.T) *server.Server {
	t.Helper()
	t.Setenv("NATS_WORKER_PASSWORD", workerPassword)
	t.Setenv("NATS_AI_PASSWORD", aiPassword)
	opts, err := server.ProcessConfigFile("../../../devops/docker/nats/nats.conf")
	if err != nil {
		t.Fatal(err)
	}
	opts.Host, opts.Port, opts.HTTPPort = "127.0.0.1", -1, 0
	opts.StoreDir = t.TempDir()
	opts.NoLog, opts.NoSigs = true, true
	s, err := server.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	go s.Start()
	if !s.ReadyForConnections(10 * time.Second) {
		t.Fatal("NATS did not start")
	}
	t.Cleanup(s.Shutdown)
	return s
}

// as connects as user; errs collects asynchronous errors (permission
// violations are reported that way).
func as(t *testing.T, url, user, password, inbox string) (*nats.Conn, jetstream.JetStream, chan error) {
	t.Helper()
	errs := make(chan error, 16)
	nc, err := nats.Connect(url, nats.UserInfo(user, password), nats.CustomInboxPrefix(inbox),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if user == "ai" { // as the AI service: through the imports (nats.conf)
		js, err = jetstream.NewWithAPIPrefix(nc, AIAPIPrefix)
	}
	if err != nil {
		t.Fatal(err)
	}
	return nc, js, errs
}

func shortCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// denied reports whether subscribing to subject is refused.
func subscribeDenied(t *testing.T, nc *nats.Conn, errs chan error, subject string) bool {
	t.Helper()
	// Drop errors left by earlier steps: only this subscription's counts.
	_ = nc.Flush()
	for drained := false; !drained; {
		select {
		case <-errs:
		case <-time.After(200 * time.Millisecond):
			drained = true
		}
	}
	sub, err := nc.SubscribeSync(subject)
	if err != nil {
		return true
	}
	defer sub.Unsubscribe()
	_ = nc.Flush()
	select {
	case err := <-errs:
		return strings.Contains(strings.ToLower(err.Error()), "permissions violation") &&
			strings.Contains(err.Error(), subject)
	case <-time.After(time.Second):
		return false
	}
}

func streamCount(t *testing.T, js jetstream.JetStream) uint64 {
	t.Helper()
	st, err := js.Stream(context.Background(), stream.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	info, err := st.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return info.State.Msgs
}

func TestNATSConfigAllowsOnlyWhatEachUserNeeds(t *testing.T) {
	s := confServer(t)
	url := s.ClientURL()

	t.Run("strangers are refused", func(t *testing.T) {
		for _, opt := range []nats.Option{nil, nats.UserInfo("worker", "wrong"), nats.UserInfo("ai", workerPassword), nats.UserInfo("admin", "admin")} {
			opts := []nats.Option{nats.MaxReconnects(0)}
			if opt != nil {
				opts = append(opts, opt)
			}
			if nc, err := nats.Connect(url, opts...); err == nil {
				nc.Close()
				t.Fatal("connected without the right credentials")
			}
		}
	})

	// The worker, exactly as cmd/worker connects: creates the stream and the
	// AI's consumer, and publishes.
	bus, err := stream.Connect(url, "worker", workerPassword)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	env := stream.Envelope{Schema: 1, ID: "e1", Type: "payment.succeeded"}
	data, _ := json.Marshal(env)
	if err := bus.Publish(context.Background(), stream.Subject("payment.succeeded"), data, "e1"); err != nil {
		t.Fatalf("worker cannot publish: %v", err)
	}
	if err := bus.Publish(context.Background(), stream.Subject("topup.succeeded"), data, "e2"); err != nil {
		t.Fatalf("worker cannot publish a top-up: %v", err)
	}

	wnc, wjs, werrs := as(t, url, "worker", workerPassword, stream.InboxPrefix)
	anc, ajs, aerrs := as(t, url, "ai", aiPassword, "_INBOX_ai")

	t.Run("the AI service reads through its consumer", func(t *testing.T) {
		c, err := ajs.Consumer(shortCtx(t), stream.StreamName, stream.AIConsumer.Durable)
		if err != nil {
			t.Fatalf("ai cannot bind its consumer: %v", err)
		}
		batch, err := c.Fetch(5, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for m := range batch.Messages() {
			got = append(got, m.Subject())
			if err := m.DoubleAck(shortCtx(t)); err != nil {
				t.Fatalf("ai cannot acknowledge: %v", err)
			}
		}
		// Only payments: top-ups are filtered out by the consumer.
		if len(got) != 1 || got[0] != "fincore.events.payment.succeeded" {
			t.Fatalf("ai read %v", got)
		}
	})

	t.Run("the AI service cannot write, manage or snoop", func(t *testing.T) {
		before := streamCount(t, wjs)
		if _, err := ajs.Publish(shortCtx(t), "fincore.events.payment.succeeded", []byte(`{}`)); err == nil {
			t.Fatal("ai published a payment event")
		}
		if err := ajs.DeleteStream(shortCtx(t), stream.StreamName); err == nil {
			t.Fatal("ai deleted the stream")
		}
		if _, err := ajs.CreateStream(shortCtx(t), jetstream.StreamConfig{Name: "MINE", Subjects: []string{"mine.>"}}); err == nil {
			t.Fatal("ai created a stream")
		}
		if _, err := ajs.CreateOrUpdateConsumer(shortCtx(t), stream.StreamName, jetstream.ConsumerConfig{Durable: "ai-scorer", FilterSubject: ">", AckPolicy: jetstream.AckNonePolicy}); err == nil {
			t.Fatal("ai changed its own consumer")
		}
		if _, err := ajs.CreateOrUpdateConsumer(shortCtx(t), stream.StreamName, jetstream.ConsumerConfig{Durable: "other"}); err == nil {
			t.Fatal("ai created another consumer")
		}
		if err := ajs.DeleteConsumer(shortCtx(t), stream.StreamName, "ai-scorer"); err == nil {
			t.Fatal("ai deleted its consumer")
		}
		if st, err := ajs.Stream(shortCtx(t), stream.StreamName); err == nil {
			if _, err := st.GetMsg(shortCtx(t), 1); err == nil {
				t.Fatal("ai read the stream directly, around its consumer")
			}
			if err := st.Purge(shortCtx(t)); err == nil {
				t.Fatal("ai purged the stream")
			}
		}
		plain, _ := jetstream.New(anc)
		if _, err := plain.Stream(shortCtx(t), stream.StreamName); err == nil {
			t.Fatal("ai reached the stream through $JS.API")
		}
		for _, subj := range []string{"fincore.events.>", ">", "_INBOX_worker.>", "$JS.API.>"} {
			if !subscribeDenied(t, anc, aerrs, subj) {
				t.Fatalf("ai may subscribe to %s", subj)
			}
		}
		// A pull request whose reply subject is inside the stream would make
		// NATS write payment events back into it.
		_ = anc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.FINCORE_EVENTS.ai-scorer", "fincore.events.payment.succeeded", []byte(`{"batch":1,"expires":500000000}`))
		_ = anc.Flush()
		time.Sleep(time.Second)
		if after := streamCount(t, wjs); after != before {
			t.Fatalf("stream grew from %d to %d", before, after)
		}
	})

	t.Run("the worker cannot read payments back or touch other subjects", func(t *testing.T) {
		if !subscribeDenied(t, wnc, werrs, "fincore.events.>") {
			t.Fatal("worker may subscribe to the events")
		}
		if !subscribeDenied(t, wnc, werrs, "_INBOX_ai.>") {
			t.Fatal("worker may read the AI service's replies")
		}
		if _, err := wjs.CreateOrUpdateConsumer(shortCtx(t), stream.StreamName, jetstream.ConsumerConfig{Durable: "worker-reader"}); err == nil {
			t.Fatal("worker created a consumer of its own")
		}
		if err := wjs.DeleteStream(shortCtx(t), stream.StreamName); err == nil {
			t.Fatal("worker deleted the stream")
		}
		if err := wnc.Publish("elsewhere", []byte("x")); err == nil {
			_ = wnc.Flush()
			select {
			case err := <-werrs:
				if !strings.Contains(strings.ToLower(err.Error()), "permissions violation") {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("worker may publish to any subject")
			}
		}
	})
}
