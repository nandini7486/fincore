-- +goose Up
-- Phase 9 (ADR 0011): the AI service's read-only access.
--
-- fincore_ai is a NOLOGIN group role. It gets SELECT on three views and
-- nothing else: no table grants, no writes anywhere. The views run with
-- their owner's privileges, and expose only what analytics needs. There are
-- no emails, names, token or password hashes, request IDs, balances, or links
-- from accounts to users. The login role is created per environment (Compose:
-- devops/docker/postgres-init) and defaults to read-only transactions.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'fincore_ai') THEN
        CREATE ROLE fincore_ai NOLOGIN;
    END IF;
EXCEPTION
    -- Another database on this cluster created it at the same moment.
    WHEN duplicate_object OR unique_violation THEN NULL;
END
$$;
-- +goose StatementEnd

CREATE VIEW ai_payments AS
SELECT id, type, sender_account_id, receiver_account_id, amount, currency,
       status, failure_reason, created_at
FROM payments;

CREATE VIEW ai_accounts AS
SELECT id, type, status, currency, created_at
FROM accounts;

-- For verifying access tokens only: role (admin checks) and auth_version
-- (immediate revocation, ADR 0007).
CREATE VIEW ai_users AS
SELECT id, role, auth_version
FROM users;

GRANT USAGE ON SCHEMA public TO fincore_ai;
GRANT SELECT ON ai_payments, ai_accounts, ai_users TO fincore_ai;

-- +goose Down
REVOKE ALL ON ai_payments, ai_accounts, ai_users FROM fincore_ai;
DROP VIEW ai_users;
DROP VIEW ai_accounts;
DROP VIEW ai_payments;
-- fincore_ai is cluster-wide and may be used by other databases; it is kept.
