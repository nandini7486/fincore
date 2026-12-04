-- +goose Up
-- Webhooks (ADR 0016): users register endpoints; the worker sends each a
-- signed message when money moves.

CREATE TABLE webhook_endpoints (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     uuid        NOT NULL REFERENCES users (id),
    url         text        NOT NULL CHECK (url ~ '^https?://' AND length(url) <= 2048),
    -- Needed in plain text to sign (a shared key, not a password).
    secret      text        NOT NULL CHECK (secret ~ '^whsec_[A-Za-z0-9_-]{43}$'),
    created_at  timestamptz NOT NULL DEFAULT now(),
    disabled_at timestamptz,
    CONSTRAINT webhook_endpoints_secret_key UNIQUE (secret)
);
CREATE INDEX webhook_endpoints_user_idx ON webhook_endpoints (user_id) WHERE disabled_at IS NULL;

CREATE TABLE webhook_deliveries (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    endpoint_id      uuid        NOT NULL REFERENCES webhook_endpoints (id),
    event_id         uuid        NOT NULL REFERENCES outbox_events (id),
    direction        text        NOT NULL CHECK (direction IN ('debit', 'credit')),
    event_type       text        NOT NULL,
    -- The exact bytes sent on every attempt, so retries are identical.
    body             text        NOT NULL,
    status           text        NOT NULL DEFAULT 'pending'
                                 CHECK (status IN ('pending', 'delivered', 'failed')),
    attempts         int         NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at  timestamptz NOT NULL DEFAULT now(),
    last_status_code int,
    last_error       text,
    created_at       timestamptz NOT NULL DEFAULT now(),
    delivered_at     timestamptz,
    -- One delivery per endpoint, event and direction: a redelivered outbox
    -- event inserts nothing (ADR 0004).
    CONSTRAINT webhook_deliveries_once UNIQUE (endpoint_id, event_id, direction),
    CONSTRAINT webhook_deliveries_delivered_has_time
        CHECK ((status = 'delivered') = (delivered_at IS NOT NULL))
);
-- Senders only ever scan pending deliveries.
CREATE INDEX webhook_deliveries_pending_idx
    ON webhook_deliveries (next_attempt_at) WHERE status = 'pending';

GRANT SELECT, INSERT ON webhook_endpoints, webhook_deliveries TO fincore_app;
GRANT UPDATE (disabled_at) ON webhook_endpoints TO fincore_app;
GRANT UPDATE (status, attempts, next_attempt_at, last_status_code, last_error, delivered_at)
    ON webhook_deliveries TO fincore_app;

-- +goose Down
REVOKE ALL ON webhook_deliveries, webhook_endpoints FROM fincore_app;
DROP TABLE webhook_deliveries;
DROP TABLE webhook_endpoints;
