-- +goose Up
-- Phase 7b: password login, JWT access tokens, rotating refresh tokens
-- (ADR 0007).

-- argon2id hash in PHC string form ($argon2id$v=19$m=...,t=...,p=...$salt$hash).
-- NULL means the user has no password and can only use an API token.
ALTER TABLE users ADD COLUMN password_hash text
    CHECK (password_hash IS NULL OR password_hash LIKE '$argon2id$%');

-- Carried in every access token as "ver". Incrementing it (logout from all
-- devices, password change) invalidates every outstanding access token at
-- once, without waiting for them to expire.
ALTER TABLE users ADD COLUMN auth_version integer NOT NULL DEFAULT 1 CHECK (auth_version > 0);

-- One row per refresh token ever issued. Tokens are one-time: using one
-- marks it used and issues its successor in the same family. Presenting a
-- used token again means it was copied, so the whole family is revoked.
CREATE TABLE refresh_tokens (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     uuid        NOT NULL REFERENCES users (id),
    family_id   uuid        NOT NULL,
    -- SHA-256 of the token; the raw token is never stored.
    token_hash  bytea       NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz,
    revoked_at  timestamptz,
    CHECK (expires_at > created_at)
);
CREATE INDEX refresh_tokens_family_idx ON refresh_tokens (family_id);
CREATE INDEX refresh_tokens_user_idx ON refresh_tokens (user_id) WHERE revoked_at IS NULL;
CREATE INDEX refresh_tokens_expires_idx ON refresh_tokens (expires_at);

-- The app may read, issue and rotate/revoke tokens, and the worker deletes
-- long-expired ones. It may set a password hash and bump auth_version.
GRANT SELECT, INSERT, UPDATE, DELETE ON refresh_tokens TO fincore_app;

-- +goose Down
REVOKE ALL ON refresh_tokens FROM fincore_app;
DROP TABLE refresh_tokens;
ALTER TABLE users DROP COLUMN auth_version;
ALTER TABLE users DROP COLUMN password_hash;
