package migrations_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/nandini7486/fincore/backend/internal/testutil/testdb"
	"github.com/nandini7486/fincore/backend/migrations"
)

const (
	sqlstateCheckViolation   = "23514"
	sqlstateUniqueViolation  = "23505"
	sqlstateInsufficientPriv = "42501"
)

func TestMigrations(t *testing.T) {
	// A fresh, empty database just for this test (dropped afterwards).
	dsn := testdb.NewEmpty(t)
	ctx := context.Background()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	p, err := migrations.NewProvider(db)
	if err != nil {
		t.Fatal(err)
	}

	// Round trip: start clean, apply all, roll all back, apply again.
	if _, err := p.DownTo(ctx, 0); err != nil {
		t.Fatalf("initial reset: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	if _, err := p.DownTo(ctx, 0); err != nil {
		t.Fatalf("down to 0: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	t.Run("treasury seeded once", func(t *testing.T) {
		var n int
		err := conn.QueryRow(ctx,
			`SELECT count(*) FROM accounts WHERE type = 'TREASURY' AND currency = 'INR'`).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("treasury accounts = %d, want 1", n)
		}
	})

	t.Run("second treasury rejected", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			_, err := tx.Exec(ctx, `INSERT INTO accounts (type, currency) VALUES ('TREASURY', 'INR')`)
			wantSQLState(t, err, sqlstateUniqueViolation)
		})
	})

	t.Run("user balance cannot go negative", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			_, err := tx.Exec(ctx, `UPDATE accounts SET balance = -1 WHERE id = $1`, f.alice)
			wantSQLState(t, err, sqlstateCheckViolation)
		})
	})

	// Migration 11: password login and refresh tokens.
	for _, tc := range []struct{ name, sql string }{
		{"password hash must be argon2id", `UPDATE users SET password_hash = 'plaintext-password' WHERE id = $1`},
		{"bcrypt hash rejected", `UPDATE users SET password_hash = '$2a$10$abcdefghijklmnopqrstuu' WHERE id = $1`},
		{"auth_version must be positive", `UPDATE users SET auth_version = 0 WHERE id = $1`},
		{"refresh token hash must be 32 bytes", `INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at) VALUES ($1, gen_random_uuid(), '\x00', now() + interval '1 day')`},
		{"refresh token must expire after creation", `INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at) VALUES ($1, gen_random_uuid(), decode(repeat('ab', 32), 'hex'), now() - interval '1 day')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				f := seed(t, tx)
				var owner string
				if err := tx.QueryRow(ctx, `SELECT user_id FROM accounts WHERE id = $1`, f.alice).Scan(&owner); err != nil {
					t.Fatal(err)
				}
				_, err := tx.Exec(ctx, tc.sql, owner)
				wantSQLState(t, err, sqlstateCheckViolation)
			})
		})
	}
	t.Run("refresh token hashes are unique", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			var owner string
			if err := tx.QueryRow(ctx, `SELECT user_id FROM accounts WHERE id = $1`, f.alice).Scan(&owner); err != nil {
				t.Fatal(err)
			}
			ins := `INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at) VALUES ($1, gen_random_uuid(), decode(repeat('cd', 32), 'hex'), now() + interval '1 day')`
			if _, err := tx.Exec(ctx, ins, owner); err != nil {
				t.Fatal(err)
			}
			_, err := tx.Exec(ctx, ins, owner)
			wantSQLState(t, err, sqlstateUniqueViolation)
		})
	})

	t.Run("treasury may go negative", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			_, err := tx.Exec(ctx, `UPDATE accounts SET balance = -500000 WHERE type = 'TREASURY'`)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	})

	t.Run("payment to self rejected", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			_, err := tx.Exec(ctx, `
				INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
				                      status, initiated_by_user_id, request_id)
				VALUES ('TRANSFER', $1, $1, 100, 'INR', 'SUCCESS', $2, 'req-test')`, f.alice, f.user)
			wantSQLState(t, err, sqlstateCheckViolation)
		})
	})

	t.Run("failed payment requires reason", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			_, err := tx.Exec(ctx, `
				INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
				                      status, initiated_by_user_id, request_id)
				VALUES ('TRANSFER', $1, $2, 100, 'INR', 'FAILED', $3, 'req-test')`, f.alice, f.bob, f.user)
			wantSQLState(t, err, sqlstateCheckViolation)
		})
	})

	t.Run("non-positive amount rejected", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			_, err := tx.Exec(ctx, `
				INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
				                      status, initiated_by_user_id, request_id)
				VALUES ('TRANSFER', $1, $2, 0, 'INR', 'SUCCESS', $3, 'req-test')`, f.alice, f.bob, f.user)
			wantSQLState(t, err, sqlstateCheckViolation)
		})
	})

	t.Run("amount above the maximum rejected", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			_, err := tx.Exec(ctx, `
				INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
				                      status, initiated_by_user_id, request_id)
				VALUES ('TRANSFER', $1, $2, 1000000001, 'INR', 'SUCCESS', $3, 'req-test')`, f.alice, f.bob, f.user)
			wantSQLState(t, err, sqlstateCheckViolation)
		})
	})

	t.Run("PROCESSING status no longer allowed", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			_, err := tx.Exec(ctx, `
				INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
				                      status, initiated_by_user_id, request_id)
				VALUES ('TRANSFER', $1, $2, 100, 'INR', 'PROCESSING', $3, 'req-test')`, f.alice, f.bob, f.user)
			wantSQLState(t, err, sqlstateCheckViolation)
		})
	})

	// Payments must use the right kinds of account.
	for name, stmt := range map[string]string{
		"top-up from a user account": `INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
			status, initiated_by_user_id, request_id) VALUES ('TOPUP', $1, $2, 100, 'INR', 'SUCCESS', $3, 'req-test')`,
		"transfer from the treasury": `INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
			status, initiated_by_user_id, request_id)
			SELECT 'TRANSFER', id, $2, 100, 'INR', 'SUCCESS', $3, 'req-test' FROM accounts WHERE type = 'TREASURY' AND $1::uuid IS NOT NULL`,
		"payment into the treasury": `INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
			status, initiated_by_user_id, request_id)
			SELECT 'TRANSFER', $1, id, 100, 'INR', 'SUCCESS', $3, 'req-test' FROM accounts WHERE type = 'TREASURY' AND $2::uuid IS NOT NULL`,
	} {
		t.Run(name+" rejected", func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				f := seed(t, tx)
				_, err := tx.Exec(ctx, stmt, f.alice, f.bob, f.user)
				wantSQLState(t, err, sqlstateCheckViolation)
			})
		})
	}
	t.Run("top-up from the treasury allowed", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			if _, err := tx.Exec(ctx, `
				INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
				                      status, initiated_by_user_id, request_id)
				SELECT 'TOPUP', id, $1, 100, 'INR', 'SUCCESS', $2, 'req-test' FROM accounts WHERE type = 'TREASURY'`,
				f.alice, f.user); err != nil {
				t.Fatal(err)
			}
		})
	})

	// A stored idempotency response is complete or absent.
	for name, stmt := range map[string]string{
		"status without body": `INSERT INTO idempotency_records (user_id, key, request_hash, response_status)
			VALUES ($1, 'k', sha256('x'::bytea), 201)`,
		"body without status": `INSERT INTO idempotency_records (user_id, key, request_hash, response_body)
			VALUES ($1, 'k', sha256('x'::bytea), '{}')`,
		"payment without response": `INSERT INTO idempotency_records (user_id, key, request_hash, payment_id)
			VALUES ($1, 'k', sha256('x'::bytea), $2)`,
	} {
		t.Run("idempotency "+name+" rejected", func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				f := seed(t, tx)
				args := []any{f.user}
				if strings.Contains(stmt, "$2") {
					args = append(args, f.payment)
				}
				_, err := tx.Exec(ctx, stmt, args...)
				wantSQLState(t, err, sqlstateCheckViolation)
			})
		})
	}

	// Migration 17: a previous secret always has an expiry, and the reverse.
	for name, set := range map[string]string{
		"previous secret without expiry": `previous_secret = secret`,
		"expiry without previous secret": `previous_secret_expires_at = now()`,
		"malformed previous secret":      `previous_secret = 'plain', previous_secret_expires_at = now()`,
	} {
		t.Run(name, func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				f := seed(t, tx)
				if _, err := tx.Exec(ctx, `INSERT INTO webhook_endpoints (user_id, url, secret)
					VALUES ($1, 'https://m.example.com/', 'whsec_'||repeat('b', 43))`, f.user); err != nil {
					t.Fatal(err)
				}
				_, err := tx.Exec(ctx, `UPDATE webhook_endpoints SET `+set)
				wantSQLState(t, err, sqlstateCheckViolation)
			})
		})
	}

	// Migration 18 (ADR 0017): a queued email cannot carry a line break into
	// a header, a kind nobody sends, or a "sent" without a time; and each
	// event queues one email of a kind.
	emailRow := func(t *testing.T, tx pgx.Tx, f fixture, cols, vals string) error {
		t.Helper()
		var event string
		if err := tx.QueryRow(ctx, `INSERT INTO outbox_events (event_type, aggregate_id, payload)
			VALUES ('payment.succeeded', $1, '{}') RETURNING id`, f.payment).Scan(&event); err != nil {
			t.Fatal(err)
		}
		_, err := tx.Exec(ctx, `INSERT INTO email_messages (user_id, event_id, `+cols+`)
			VALUES ($1, $2, `+vals+`)`, f.user, event)
		return err
	}
	for name, c := range map[string]struct{ cols, vals string }{
		"line break in the address": {"kind, to_address, subject, body", `'payment.sent', E'a@b.test\r\nBcc: x@evil.test', 's', 'b'`},
		"tab in the address":        {"kind, to_address, subject, body", `'payment.sent', E'a@b.test\t', 's', 'b'`},
		"line break in the subject": {"kind, to_address, subject, body", `'payment.sent', 'a@b.test', E'Paid\nBcc: x@evil.test', 'b'`},
		"unknown kind":              {"kind, to_address, subject, body", `'marketing.offer', 'a@b.test', 's', 'b'`},
		"sent without a time":       {"kind, to_address, subject, body, status", `'payment.sent', 'a@b.test', 's', 'b', 'sent'`},
		"a time without sent":       {"kind, to_address, subject, body, sent_at", `'payment.sent', 'a@b.test', 's', 'b', now()`},
		"negative attempts":         {"kind, to_address, subject, body, attempts", `'payment.sent', 'a@b.test', 's', 'b', -1`},
	} {
		t.Run("email_messages refuses "+name, func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				wantSQLState(t, emailRow(t, tx, seed(t, tx), c.cols, c.vals), sqlstateCheckViolation)
			})
		})
	}
	t.Run("one email per event and kind", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			var event string
			if err := tx.QueryRow(ctx, `INSERT INTO outbox_events (event_type, aggregate_id, payload)
				VALUES ('payment.succeeded', $1, '{}') RETURNING id`, f.payment).Scan(&event); err != nil {
				t.Fatal(err)
			}
			q := `INSERT INTO email_messages (user_id, event_id, kind, to_address, subject, body) VALUES ($1, $2, $3, 'a@b.test', 's', 'b')`
			for _, kind := range []string{"payment.sent", "payment.received"} {
				if _, err := tx.Exec(ctx, q, f.user, event, kind); err != nil {
					t.Fatal(err)
				}
			}
			_, err := tx.Exec(ctx, q, f.user, event, "payment.sent")
			wantSQLState(t, err, sqlstateUniqueViolation)
		})
	})

	// Migration 19 (ADR 0018): a queued stream message goes to a known
	// subject, is a JSON object, and "published" always has a time; one per
	// event.
	streamRow := func(t *testing.T, tx pgx.Tx, f fixture, cols, vals string) error {
		t.Helper()
		var event string
		if err := tx.QueryRow(ctx, `INSERT INTO outbox_events (event_type, aggregate_id, payload)
			VALUES ('payment.succeeded', $1, '{}') RETURNING id`, f.payment).Scan(&event); err != nil {
			t.Fatal(err)
		}
		_, err := tx.Exec(ctx, `INSERT INTO stream_messages (event_id, `+cols+`) VALUES ($1, `+vals+`)`, event)
		return err
	}
	for name, c := range map[string]struct{ cols, vals string }{
		"an unknown subject":       {"subject, payload", `'fincore.events.>', '{}'`},
		"a subject outside":        {"subject, payload", `'elsewhere.payment.succeeded', '{}'`},
		"a payload not an object":  {"subject, payload", `'fincore.events.payment.succeeded', '[1]'`},
		"published without a time": {"subject, payload, status", `'fincore.events.payment.succeeded', '{}', 'published'`},
		"a time without published": {"subject, payload, published_at", `'fincore.events.payment.succeeded', '{}', now()`},
		"an unknown status":        {"subject, payload, status", `'fincore.events.payment.succeeded', '{}', 'failed'`},
		"negative attempts":        {"subject, payload, attempts", `'fincore.events.payment.succeeded', '{}', -1`},
	} {
		t.Run("stream_messages refuses "+name, func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				wantSQLState(t, streamRow(t, tx, seed(t, tx), c.cols, c.vals), sqlstateCheckViolation)
			})
		})
	}
	t.Run("one stream message per event", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			var event string
			if err := tx.QueryRow(ctx, `INSERT INTO outbox_events (event_type, aggregate_id, payload)
				VALUES ('payment.succeeded', $1, '{}') RETURNING id`, f.payment).Scan(&event); err != nil {
				t.Fatal(err)
			}
			q := `INSERT INTO stream_messages (event_id, subject, payload) VALUES ($1, 'fincore.events.payment.succeeded', '{}')`
			if _, err := tx.Exec(ctx, q, event); err != nil {
				t.Fatal(err)
			}
			_, err := tx.Exec(ctx, q, event)
			wantSQLState(t, err, sqlstateUniqueViolation)
		})
	})

	t.Run("no temporary tables for the application roles", func(t *testing.T) {
		for _, role := range []string{"fincore_app", "fincore_ai"} {
			inTx(t, conn, func(tx pgx.Tx) {
				if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+role); err != nil {
					t.Fatal(err)
				}
				_, err := tx.Exec(ctx, `CREATE TEMP TABLE scratch (id int)`)
				wantSQLState(t, err, sqlstateInsufficientPriv)
			})
		}
	})

	t.Run("only one debit per payment", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			_, err := tx.Exec(ctx, `
				INSERT INTO ledger_entries (payment_id, account_id, entry_type, amount, currency)
				VALUES ($1, $2, 'DEBIT', 100, 'INR')`, f.payment, f.alice)
			wantSQLState(t, err, sqlstateUniqueViolation)
		})
	})

	t.Run("duplicate idempotency key rejected", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			hash := make([]byte, 32)
			q := `INSERT INTO idempotency_records (user_id, key, request_hash) VALUES ($1, 'k1', $2)`
			if _, err := tx.Exec(ctx, q, f.user, hash); err != nil {
				t.Fatal(err)
			}
			_, err := tx.Exec(ctx, q, f.user, hash)
			wantSQLState(t, err, sqlstateUniqueViolation)
		})
	})

	// Append-only tables: even the owner is stopped by the trigger.
	for _, stmt := range []string{
		`UPDATE ledger_entries SET amount = 1`,
		`DELETE FROM ledger_entries`,
		`TRUNCATE ledger_entries`,
		`UPDATE audit_log SET outcome = 'SUCCESS'`,
		`DELETE FROM audit_log`,
		`TRUNCATE audit_log`,
	} {
		t.Run("trigger blocks: "+stmt, func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				seed(t, tx)
				_, err := tx.Exec(ctx, stmt)
				wantSQLState(t, err, sqlstateInsufficientPriv)
				if !strings.Contains(err.Error(), "append-only") {
					t.Fatalf("expected trigger error, got %v", err)
				}
			})
		})
	}

	// The application role is never granted UPDATE/DELETE on append-only tables.
	for _, stmt := range []string{
		`UPDATE ledger_entries SET amount = 1`,
		`DELETE FROM ledger_entries`,
		`UPDATE audit_log SET outcome = 'SUCCESS'`,
		`DELETE FROM audit_log`,
	} {
		t.Run("fincore_app denied: "+stmt, func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				seed(t, tx)
				if _, err := tx.Exec(ctx, `SET LOCAL ROLE fincore_app`); err != nil {
					t.Fatal(err)
				}
				_, err := tx.Exec(ctx, stmt)
				wantSQLState(t, err, sqlstateInsufficientPriv)
				if !strings.Contains(err.Error(), "permission denied") {
					t.Fatalf("expected permission error, got %v", err)
				}
			})
		})
	}

	// fincore_app may update only the columns the code updates. Every other
	// column of a money or identity row is out of reach, even for a SQL bug.
	for _, stmt := range []string{
		`UPDATE payments SET amount = 1`,
		`UPDATE payments SET status = 'SUCCESS'`,
		`UPDATE users SET role = 'ADMIN'`,
		`UPDATE users SET email = 'x@example.com'`,
		`UPDATE accounts SET user_id = NULL`,
		`UPDATE accounts SET status = 'ACTIVE'`,
		`UPDATE outbox_events SET payload = '{}'`,
		`UPDATE notifications SET message = 'x'`,
		`UPDATE refresh_tokens SET user_id = NULL`,
		`UPDATE webhook_endpoints SET url = 'https://attacker.example.com/'`,
		`UPDATE webhook_endpoints SET user_id = NULL`,
		`UPDATE webhook_deliveries SET body = '{}'`,
		`UPDATE webhook_deliveries SET endpoint_id = NULL`,
		`DELETE FROM webhook_endpoints`,
		`DELETE FROM webhook_deliveries`,
		// Migration 18: a queued email is fixed; only its delivery state moves.
		`UPDATE email_messages SET to_address = 'attacker@evil.test'`,
		`UPDATE email_messages SET subject = 'x'`,
		`UPDATE email_messages SET body = 'x'`,
		`UPDATE email_messages SET user_id = NULL`,
		`UPDATE email_messages SET kind = 'payment.sent'`,
		`DELETE FROM email_messages`,
		// Migration 19: what is published is fixed when queued.
		`UPDATE stream_messages SET payload = '{}'`,
		`UPDATE stream_messages SET subject = 'fincore.events.topup.succeeded'`,
		`UPDATE stream_messages SET event_id = NULL`,
		`DELETE FROM stream_messages`,
		`UPDATE users SET name = 'x'`,
	} {
		t.Run("fincore_app denied: "+stmt, func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				seed(t, tx)
				if _, err := tx.Exec(ctx, `SET LOCAL ROLE fincore_app`); err != nil {
					t.Fatal(err)
				}
				_, err := tx.Exec(ctx, stmt)
				wantSQLState(t, err, sqlstateInsufficientPriv)
			})
		})
	}
	for _, stmt := range []string{
		`UPDATE accounts SET balance = balance, updated_at = now()`,
		`UPDATE users SET auth_version = auth_version, password_hash = password_hash`,
		`UPDATE outbox_events SET processed_at = now(), attempts = 0, last_error = NULL, next_attempt_at = now()`,
		`UPDATE refresh_tokens SET used_at = now(), revoked_at = now()`,
		`UPDATE webhook_endpoints SET disabled_at = now()`,
		// Rotation (migration 17).
		`UPDATE webhook_endpoints SET previous_secret = secret, previous_secret_expires_at = now(), secret = 'whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'`,
		`UPDATE webhook_deliveries SET window_start = now()`,
		`UPDATE webhook_deliveries SET status = 'pending', attempts = 1, next_attempt_at = now(), last_status_code = 500, last_error = 'x', delivered_at = NULL`,
		// Migration 18.
		`UPDATE users SET email_receipts = false`,
		`UPDATE email_messages SET status = 'failed', attempts = 1, next_attempt_at = now(), last_error = 'x', sent_at = NULL`,
		`INSERT INTO email_messages (user_id, event_id, kind, to_address, subject, body)
			SELECT id, (SELECT id FROM outbox_events LIMIT 1), 'payment.sent', 'a@b.test', 's', 'b' FROM users WHERE false`,
		// Migration 19.
		`UPDATE stream_messages SET status = 'published', attempts = 1, next_attempt_at = now(), last_error = NULL, published_at = now() WHERE false`,
		`INSERT INTO stream_messages (event_id, subject, payload)
			SELECT id, 'fincore.events.payment.succeeded', '{}' FROM outbox_events WHERE false`,
		`SELECT 1 FROM accounts FOR UPDATE`,
		`SELECT 1 FROM users FOR UPDATE`,
	} {
		t.Run("fincore_app allowed: "+stmt, func(t *testing.T) {
			inTx(t, conn, func(tx pgx.Tx) {
				seed(t, tx)
				if _, err := tx.Exec(ctx, `SET LOCAL ROLE fincore_app`); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			})
		})
	}

	t.Run("fincore_app can insert ledger and audit rows", func(t *testing.T) {
		inTx(t, conn, func(tx pgx.Tx) {
			f := seed(t, tx)
			if _, err := tx.Exec(ctx, `SET LOCAL ROLE fincore_app`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO audit_log (actor_user_id, action, outcome, request_id)
				VALUES ($1, 'payment.create', 'SUCCESS', 'req-test')`, f.user); err != nil {
				t.Fatalf("audit insert: %v", err)
			}
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM ledger_entries`).Scan(&n); err != nil {
				t.Fatalf("ledger select: %v", err)
			}
		})
	})
}

type fixture struct {
	user, alice, bob, payment string
}

// seed inserts a user with two accounts, a successful payment between
// them with both ledger entries, and one audit record.
func seed(t *testing.T, tx pgx.Tx) fixture {
	t.Helper()
	ctx := context.Background()
	var f fixture

	err := tx.QueryRow(ctx, `
		INSERT INTO users (name, email, api_token_hash)
		VALUES ('Test User', 'test@example.com', sha256('token'::bytea))
		RETURNING id`).Scan(&f.user)
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	for _, dst := range []*string{&f.alice, &f.bob} {
		err := tx.QueryRow(ctx, `
			INSERT INTO accounts (user_id, type, currency, balance)
			VALUES ($1, 'USER', 'INR', 100000) RETURNING id`, f.user).Scan(dst)
		if err != nil {
			t.Fatalf("seed account: %v", err)
		}
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,
		                      status, initiated_by_user_id, request_id)
		VALUES ('TRANSFER', $1, $2, 100, 'INR', 'SUCCESS', $3, 'req-test')
		RETURNING id`, f.alice, f.bob, f.user).Scan(&f.payment)
	if err != nil {
		t.Fatalf("seed payment: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO ledger_entries (payment_id, account_id, entry_type, amount, currency)
		VALUES ($1, $2, 'DEBIT', 100, 'INR'), ($1, $3, 'CREDIT', 100, 'INR')`,
		f.payment, f.alice, f.bob)
	if err != nil {
		t.Fatalf("seed ledger: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log (actor_user_id, action, outcome) VALUES ($1, 'payment.create', 'SUCCESS')`,
		f.user)
	if err != nil {
		t.Fatalf("seed audit: %v", err)
	}
	return f
}

// inTx runs fn in a transaction that is always rolled back, so each
// subtest starts from the freshly migrated state.
func inTx(t *testing.T, conn *pgx.Conn, fn func(pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	fn(tx)
}

func wantSQLState(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected SQLSTATE %s, got no error", code)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected PostgreSQL error %s, got %v", code, err)
	}
	if pgErr.Code != code {
		t.Fatalf("SQLSTATE = %s (%s), want %s", pgErr.Code, pgErr.Message, code)
	}
}

// Once money has moved, rolling back past the treasury seed must refuse with
// a clear message and leave every table and row in place.
func TestRollbackRefusedAfterMoneyMoved(t *testing.T) {
	dsn := testdb.NewEmpty(t)
	ctx := context.Background()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err := migrations.NewProvider(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// A user, an account and one top-up from the treasury.
	if _, err := db.ExecContext(ctx, `
		WITH u AS (
			INSERT INTO users (name, email, role, api_token_hash)
			VALUES ('A', 'a@example.com', 'USER', decode(repeat('ab', 32), 'hex')) RETURNING id
		), a AS (
			INSERT INTO accounts (user_id, type, currency) SELECT id, 'USER', 'INR' FROM u RETURNING id, user_id
		)
		INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency, status,
		                      initiated_by_user_id, request_id)
		SELECT 'TOPUP', (SELECT id FROM accounts WHERE type = 'TREASURY'), a.id, 100, 'INR', 'SUCCESS',
		       a.user_id, 'req_test'
		FROM a`); err != nil {
		t.Fatal(err)
	}

	_, err = p.DownTo(ctx, 0)
	if err == nil || !strings.Contains(err.Error(), "refusing to remove the INR treasury: 1 payment(s) reference it") {
		t.Fatalf("rollback err = %v, want a clear refusal", err)
	}

	// The rollback stops at migration 9 (later migrations, which hold no
	// data, may roll back first); the treasury and all payments are intact.
	version, err := p.GetDBVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version != 9 {
		t.Fatalf("database version = %d after refused rollback, want 9", version)
	}
	var payments, treasuries int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM payments), (SELECT count(*) FROM accounts WHERE type = 'TREASURY')`).Scan(&payments, &treasuries); err != nil {
		t.Fatal(err)
	}
	if payments != 1 || treasuries != 1 {
		t.Fatalf("after refused rollback: payments=%d treasuries=%d, want 1 and 1", payments, treasuries)
	}
}
