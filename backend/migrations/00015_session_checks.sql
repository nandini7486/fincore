-- +goose Up
-- Sessions end for real on sign-out (ADR 0007): every access token names its
-- session (refresh token family) and is accepted only while that session is
-- live.

-- A refresh retried within the retry window spends the session's current
-- token on behalf of the lost answer that carried it. replaced_at marks such
-- tokens: presenting one later is a reuse, never another retry.
ALTER TABLE refresh_tokens ADD COLUMN replaced_at timestamptz;
GRANT UPDATE (replaced_at) ON refresh_tokens TO fincore_app;

-- The AI service checks sessions too. It sees which sessions are live and
-- whose they are; never a token hash.
CREATE VIEW ai_live_sessions AS
SELECT family_id AS session_id, user_id
FROM refresh_tokens
WHERE revoked_at IS NULL AND expires_at > now();
GRANT SELECT ON ai_live_sessions TO fincore_ai;

-- +goose Down
REVOKE ALL ON ai_live_sessions FROM fincore_ai;
DROP VIEW ai_live_sessions;
REVOKE UPDATE (replaced_at) ON refresh_tokens FROM fincore_app;
ALTER TABLE refresh_tokens DROP COLUMN replaced_at;
