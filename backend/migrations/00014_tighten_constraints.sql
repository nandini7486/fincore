-- +goose Up
-- Rules the code already follows, now enforced by the database too, so a
-- bug elsewhere cannot break them silently.

-- PROCESSING was planned for asynchronous payments and is never used.
ALTER TABLE payments DROP CONSTRAINT payments_status_check;
ALTER TABLE payments ADD CONSTRAINT payments_status_check CHECK (status IN ('SUCCESS', 'FAILED'));

-- A stored response is complete or absent (absent only inside the claiming
-- transaction), and a payment is linked only together with its response.
ALTER TABLE idempotency_records ADD CONSTRAINT idempotency_response_complete
    CHECK ((response_status IS NULL) = (response_body IS NULL)
       AND (payment_id IS NULL OR response_status IS NOT NULL));

-- A transfer moves money between user accounts; a top-up comes from the
-- treasury into a user account.
-- +goose StatementBegin
CREATE FUNCTION payments_check_account_types() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    sender_type   text;
    receiver_type text;
BEGIN
    SELECT type INTO sender_type FROM accounts WHERE id = NEW.sender_account_id;
    SELECT type INTO receiver_type FROM accounts WHERE id = NEW.receiver_account_id;
    IF receiver_type IS DISTINCT FROM 'USER'
       OR (NEW.type = 'TRANSFER' AND sender_type IS DISTINCT FROM 'USER')
       OR (NEW.type = 'TOPUP' AND sender_type IS DISTINCT FROM 'TREASURY') THEN
        RAISE EXCEPTION 'a % payment cannot go from a % account to a % account',
            NEW.type, coalesce(sender_type, 'missing'), coalesce(receiver_type, 'missing')
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER payments_account_types BEFORE INSERT ON payments
    FOR EACH ROW EXECUTE FUNCTION payments_check_account_types();

-- Nobody needs temporary tables. Without this, PUBLIC keeps TEMPORARY on the
-- database, and a read-only login could still create session-local tables.
-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('REVOKE TEMPORARY ON DATABASE %I FROM PUBLIC', current_database());
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('GRANT TEMPORARY ON DATABASE %I TO PUBLIC', current_database());
END
$$;
-- +goose StatementEnd
DROP TRIGGER payments_account_types ON payments;
DROP FUNCTION payments_check_account_types();
ALTER TABLE idempotency_records DROP CONSTRAINT idempotency_response_complete;
ALTER TABLE payments DROP CONSTRAINT payments_status_check;
ALTER TABLE payments ADD CONSTRAINT payments_status_check CHECK (status IN ('PROCESSING', 'SUCCESS', 'FAILED'));
