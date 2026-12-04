-- +goose Up
-- Operating webhooks (ADR 0016 amendment): delivery log, resend, secret
-- rotation.

-- Resend gives a failed delivery a fresh 24-hour window; created_at keeps
-- meaning when it was queued.
ALTER TABLE webhook_deliveries ADD COLUMN window_start timestamptz NOT NULL DEFAULT now();
UPDATE webhook_deliveries SET window_start = created_at;
GRANT UPDATE (window_start) ON webhook_deliveries TO fincore_app;

-- The delivery log pages newest first per endpoint (ADR 0002).
CREATE INDEX webhook_deliveries_endpoint_keyset_idx
    ON webhook_deliveries (endpoint_id, created_at DESC, id DESC);

-- Rotation: the old secret keeps signing for 24 hours.
ALTER TABLE webhook_endpoints
    ADD COLUMN previous_secret text CHECK (previous_secret ~ '^whsec_[A-Za-z0-9_-]{43}$'),
    ADD COLUMN previous_secret_expires_at timestamptz,
    ADD CONSTRAINT webhook_endpoints_previous_secret_pair
        CHECK ((previous_secret IS NULL) = (previous_secret_expires_at IS NULL));
GRANT UPDATE (secret, previous_secret, previous_secret_expires_at) ON webhook_endpoints TO fincore_app;

-- +goose Down
REVOKE UPDATE (secret, previous_secret, previous_secret_expires_at) ON webhook_endpoints FROM fincore_app;
ALTER TABLE webhook_endpoints
    DROP CONSTRAINT webhook_endpoints_previous_secret_pair,
    DROP COLUMN previous_secret_expires_at,
    DROP COLUMN previous_secret;
DROP INDEX webhook_deliveries_endpoint_keyset_idx;
REVOKE UPDATE (window_start) ON webhook_deliveries FROM fincore_app;
ALTER TABLE webhook_deliveries DROP COLUMN window_start;
