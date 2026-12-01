-- +goose Up
-- The API and worker update only these columns. Granting UPDATE on whole
-- tables let any SQL bug rewrite a payment's amount or status, a user's role
-- or an account's owner. Payments and notifications are never updated.
REVOKE UPDATE ON users, accounts, payments, outbox_events, notifications, refresh_tokens FROM fincore_app;
GRANT UPDATE (balance, updated_at) ON accounts TO fincore_app;
GRANT UPDATE (auth_version, password_hash) ON users TO fincore_app;
GRANT UPDATE (processed_at, attempts, last_error, next_attempt_at) ON outbox_events TO fincore_app;
GRANT UPDATE (used_at, revoked_at) ON refresh_tokens TO fincore_app;

-- The largest single payment, ₹1,00,00,000.00 (money.MaxAmount), also
-- enforced by the database.
ALTER TABLE payments ADD CONSTRAINT payments_amount_max CHECK (amount <= 1000000000);
ALTER TABLE ledger_entries ADD CONSTRAINT ledger_entries_amount_max CHECK (amount <= 1000000000);

-- +goose Down
ALTER TABLE ledger_entries DROP CONSTRAINT ledger_entries_amount_max;
ALTER TABLE payments DROP CONSTRAINT payments_amount_max;
REVOKE UPDATE ON users, accounts, outbox_events, refresh_tokens FROM fincore_app;
GRANT UPDATE ON users, accounts, payments, outbox_events, notifications, refresh_tokens TO fincore_app;
