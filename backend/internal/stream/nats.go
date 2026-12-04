package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// StreamConfig is the stream the worker creates (or updates) before its
// first publish. Limits suit a single small server: a week or 256 MiB of
// events, whichever comes first, oldest dropped.
var StreamConfig = jetstream.StreamConfig{
	Name:        StreamName,
	Description: "FinCore payment events (ADR 0018)",
	Subjects:    []string{SubjectPrefix + ">"},
	Storage:     jetstream.FileStorage,
	Retention:   jetstream.LimitsPolicy,
	Discard:     jetstream.DiscardOld,
	MaxAge:      7 * 24 * time.Hour,
	MaxBytes:    256 << 20,
	MaxMsgSize:  64 << 10,
	// Longer than any publisher lease, so a resend after a lost
	// acknowledgement is dropped.
	Duplicates: 10 * time.Minute,
	Replicas:   1,
}

// AIConsumer is the AI service's durable pull consumer (ADR 0018). The
// worker creates it with the stream, so the AI service only needs to read
// and acknowledge: it cannot change what it receives or where NATS sends it.
// Payments only; a message not acknowledged within AckWait is sent again.
var AIConsumer = jetstream.ConsumerConfig{
	Durable:       "ai-scorer",
	Description:   "AI service: scores each payment as it happens",
	FilterSubject: SubjectPrefix + "payment.succeeded",
	DeliverPolicy: jetstream.DeliverAllPolicy,
	AckPolicy:     jetstream.AckExplicitPolicy,
	AckWait:       30 * time.Second,
	MaxDeliver:    -1,
	MaxAckPending: 256,
}

// InboxPrefix is the worker's reply subject prefix, as allowed in nats.conf.
const InboxPrefix = "_INBOX_worker"

// JetStream publishes to the FinCore stream on one NATS connection.
type JetStream struct {
	nc      *nats.Conn
	js      jetstream.JetStream
	timeout time.Duration

	mu    sync.Mutex
	ready bool // the stream and its consumers exist as configured
}

// Connect opens a connection that keeps reconnecting for ever, so the worker
// starts, and keeps running, while NATS is down: messages wait in
// stream_messages.
func Connect(url, user, password string) (*JetStream, error) {
	opts := []nats.Option{
		nats.Name("fincore-worker"),
		// The only replies the server lets this user read (nats.conf).
		nats.CustomInboxPrefix(InboxPrefix),
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		nats.Timeout(5 * time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				slog.Warn("disconnected from NATS", "err", err)
			}
		}),
		nats.ReconnectHandler(func(c *nats.Conn) { slog.Info("reconnected to NATS", "server", c.ConnectedUrlRedacted()) }),
	}
	if user != "" {
		opts = append(opts, nats.UserInfo(user, password))
	}
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		return nil, fmt.Errorf("connect to NATS: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, err
	}
	return &JetStream{nc: nc, js: js, timeout: 10 * time.Second}, nil
}

// Close drains nothing (every publish waits for its acknowledgement) and
// closes the connection.
func (j *JetStream) Close() { j.nc.Close() }

// Connected reports whether the connection is up (for metrics).
func (j *JetStream) Connected() bool { return j.nc.IsConnected() }

// Publish stores data on subject and waits for the stream's
// acknowledgement. msgID is the Nats-Msg-Id: the stream drops a second
// message with the same ID within its duplicate window.
func (j *JetStream) Publish(ctx context.Context, subject string, data []byte, msgID string) error {
	if !j.nc.IsConnected() {
		// Fail at once rather than wait out the timeout: the message stays
		// queued in the database, which is safer than the client's buffer.
		return errNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, j.timeout)
	defer cancel()
	if err := j.ensureStream(ctx); err != nil {
		return err
	}
	_, err := j.js.PublishMsg(ctx, &nats.Msg{Subject: subject, Data: data},
		jetstream.WithMsgID(msgID), jetstream.WithExpectStream(StreamName))
	if err != nil {
		// The stream may have been deleted or changed behind our back:
		// check it again before the next publish.
		j.mu.Lock()
		j.ready = false
		j.mu.Unlock()
	}
	return err
}

var errNotConnected = errors.New("not connected to NATS")

// Prepare creates the stream and the AI service's consumer at startup, so
// consumers can bind before the first payment. It retries until it succeeds
// or ctx ends; publishing also creates them if this has not finished.
func (j *JetStream) Prepare(ctx context.Context) {
	for ctx.Err() == nil {
		if j.nc.IsConnected() {
			attempt, cancel := context.WithTimeout(ctx, j.timeout)
			err := j.ensureStream(attempt)
			cancel()
			if err == nil {
				slog.Info("NATS stream ready", "stream", StreamName, "consumer", AIConsumer.Durable)
				return
			}
			if ctx.Err() == nil {
				slog.Warn("NATS stream not ready yet; will retry", "err", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (j *JetStream) ensureStream(ctx context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.ready {
		return nil
	}
	if _, err := j.js.CreateOrUpdateStream(ctx, StreamConfig); err != nil {
		return fmt.Errorf("create stream %s: %w", StreamName, err)
	}
	if _, err := j.js.CreateOrUpdateConsumer(ctx, StreamName, AIConsumer); err != nil {
		return fmt.Errorf("create consumer %s: %w", AIConsumer.Durable, err)
	}
	j.ready = true
	return nil
}
