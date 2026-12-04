-- +goose Up
-- Email receipts and security emails (ADR 0017).

-- Receipts can be turned off; security emails cannot.
ALTER TABLE users ADD COLUMN email_receipts boolean NOT NULL DEFAULT true;
GRANT UPDATE (email_receipts) ON users TO fincore_app;

CREATE TABLE email_messages (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         uuid        NOT NULL REFERENCES users (id),
    event_id        uuid        NOT NULL REFERENCES outbox_events (id),
    kind            text        NOT NULL CHECK (kind IN (
                        'payment.sent', 'payment.received', 'topup.received',
                        'security.sessions_ended', 'security.password_changed', 'security.webhook_created',
                        'security.webhook_secret_rotated')),
    -- Fixed when queued, so every attempt sends the same message. No line
    -- breaks or control characters: they would let an address add headers.
    to_address      text        NOT NULL CHECK (octet_length(to_address) <= 320 AND to_address !~ '[[:cntrl:]]'),
    subject         text        NOT NULL CHECK (subject !~ '[[:cntrl:]]' AND char_length(subject) <= 200),
    body            text        NOT NULL,
    status          text        NOT NULL DEFAULT 'pending'
                                CHECK (status IN ('pending', 'sent', 'failed')),
    attempts        int         NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    sent_at         timestamptz,
    -- One message per event and kind: a redelivered outbox event inserts
    -- nothing (ADR 0004).
    CONSTRAINT email_messages_once UNIQUE (event_id, kind),
    CONSTRAINT email_messages_sent_has_time CHECK ((status = 'sent') = (sent_at IS NOT NULL))
);
-- Senders only ever scan pending messages.
CREATE INDEX email_messages_pending_idx ON email_messages (next_attempt_at) WHERE status = 'pending';
CREATE INDEX email_messages_user_idx ON email_messages (user_id, created_at DESC);

GRANT SELECT, INSERT ON email_messages TO fincore_app;
GRANT UPDATE (status, attempts, next_attempt_at, last_error, sent_at) ON email_messages TO fincore_app;

-- +goose Down
REVOKE ALL ON email_messages FROM fincore_app;
DROP TABLE email_messages;
REVOKE UPDATE (email_receipts) ON users FROM fincore_app;
ALTER TABLE users DROP COLUMN email_receipts;
