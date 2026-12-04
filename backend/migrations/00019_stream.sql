-- +goose Up
-- Payment events published to NATS JetStream (ADR 0018).

-- One row per outbox event to publish, written by the outbox handler in the
-- outbox transaction; publishers send it to NATS outside any transaction.
CREATE TABLE stream_messages (
    event_id        uuid        PRIMARY KEY REFERENCES outbox_events (id),
    subject         text        NOT NULL CHECK (subject IN (
                        'fincore.events.payment.succeeded', 'fincore.events.topup.succeeded')),
    payload         jsonb       NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    status          text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'published')),
    attempts        int         NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    published_at    timestamptz,
    CONSTRAINT stream_messages_published_has_time CHECK ((status = 'published') = (published_at IS NOT NULL))
);
-- Publishers only ever scan pending messages.
CREATE INDEX stream_messages_pending_idx ON stream_messages (next_attempt_at) WHERE status = 'pending';

GRANT SELECT, INSERT ON stream_messages TO fincore_app;
GRANT UPDATE (status, attempts, next_attempt_at, last_error, published_at) ON stream_messages TO fincore_app;

-- +goose Down
REVOKE ALL ON stream_messages FROM fincore_app;
DROP TABLE stream_messages;
