package synthetic

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/audit"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/reconcile"
)

var (
	// ErrNotEmpty: the database already has users, accounts or payments.
	// Synthetic history is only ever loaded into an empty database, so it
	// can never mix with real customers' money.
	ErrNotEmpty = errors.New("database is not empty: synthetic data is only loaded into a fresh FinCore database")
	// ErrUnbalanced: the plan did not reconcile. Nothing was committed.
	ErrUnbalanced = errors.New("synthetic data does not reconcile; nothing was written")
)

// seedLockKey serialises concurrent loads (pg_advisory_xact_lock).
const seedLockKey = 0x66696e636f72_5359 // "fincor" + "SY"

// Written summarises a successful load.
type Written struct {
	Users, Accounts, Payments, LedgerEntries int
	Reconcile                                reconcile.Report
}

// Write loads plan into an empty FinCore database, in one transaction, with
// the privileges of the API's login role (it needs only INSERT and UPDATE).
//
// The rows are what the payment path would have written, back-dated:
// payments, ledger entries (one DEBIT and one CREDIT per SUCCESS payment),
// account balances and the treasury balance. Two things are deliberately not
// written:
//   - outbox events: a load must not send months of old notifications;
//   - per-payment audit records: one synthetic.seed record describes the
//     load instead (config and digest).
//
// Before committing, reconciliation runs inside the same transaction; if the
// books do not balance, everything is rolled back (ErrUnbalanced).
func Write(ctx context.Context, b db.TxBeginner, plan *Plan, now time.Time) (Written, error) {
	if err := plan.Config.Validate(now); err != nil {
		return Written{}, err
	}
	var w Written
	err := db.WithTx(ctx, b, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '10min'"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(seedLockKey)); err != nil {
			return err
		}
		var users, userAccounts, pays int64
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM users),
		        (SELECT count(*) FROM accounts WHERE type <> 'TREASURY'),
		        (SELECT count(*) FROM payments)`).Scan(&users, &userAccounts, &pays); err != nil {
			return err
		}
		if users+userAccounts+pays > 0 {
			return fmt.Errorf("%w (%d users, %d accounts, %d payments)", ErrNotEmpty, users, userAccounts, pays)
		}
		var treasury UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM accounts WHERE type = 'TREASURY' AND currency = $1`, Currency).Scan(&treasury); err != nil {
			return fmt.Errorf("find treasury: %w", err)
		}

		var err error
		if w, err = copyRows(ctx, tx, plan, treasury); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE accounts SET balance = balance + $2, updated_at = $3 WHERE id = $1`,
			treasury, plan.TreasuryDelta, plan.Config.End); err != nil {
			return fmt.Errorf("treasury balance: %w", err)
		}

		if w.Reconcile, err = reconcile.Check(ctx, tx); err != nil {
			return err
		}
		if !w.Reconcile.OK() {
			return fmt.Errorf("%w: %d account mismatches, %d payment problems, ledger sum %d",
				ErrUnbalanced, w.Reconcile.AccountMismatchCount, w.Reconcile.PaymentProblemCount, w.Reconcile.LedgerSum)
		}
		c := plan.Config
		return audit.Write(ctx, tx, audit.Entry{
			Action: "synthetic.seed", ResourceType: "database", Outcome: audit.Success,
			RequestID: fmt.Sprintf("syn_%d_seed", c.Seed),
			Details: map[string]any{
				"seed": c.Seed, "users": c.Users, "days": c.Days, "end": c.End.UTC().Format(time.RFC3339Nano),
				"anomalies": c.Anomalies, "digest": plan.Digest(), "payments": len(plan.Payments),
				"labels": len(plan.Labels),
			},
		})
	})
	if err != nil {
		return Written{}, err
	}
	return w, nil
}

func copyRows(ctx context.Context, tx pgx.Tx, plan *Plan, treasury UUID) (Written, error) {
	var w Written
	rows := make([][]any, 0, len(plan.Users))
	for _, u := range plan.Users {
		rows = append(rows, []any{u.ID, u.Name, u.Email, u.Role, u.TokenHash[:], u.CreatedAt})
	}
	n, err := tx.CopyFrom(ctx, pgx.Identifier{"users"},
		[]string{"id", "name", "email", "role", "api_token_hash", "created_at"}, pgx.CopyFromRows(rows))
	if err != nil {
		return w, fmt.Errorf("copy users: %w", err)
	}
	w.Users = int(n)

	rows = rows[:0]
	for _, a := range plan.Accounts {
		rows = append(rows, []any{a.ID, a.UserID, "USER", Currency, a.Balance, a.Status, a.CreatedAt, a.UpdatedAt})
	}
	n, err = tx.CopyFrom(ctx, pgx.Identifier{"accounts"},
		[]string{"id", "user_id", "type", "currency", "balance", "status", "created_at", "updated_at"}, pgx.CopyFromRows(rows))
	if err != nil {
		return w, fmt.Errorf("copy accounts: %w", err)
	}
	w.Accounts = int(n)

	side := func(id UUID) UUID {
		if id.IsZero() {
			return treasury
		}
		return id
	}
	rows = make([][]any, 0, len(plan.Payments))
	ledger := make([][]any, 0, 2*len(plan.Payments))
	for _, p := range plan.Payments {
		var reason *string
		if p.FailureReason != "" {
			reason = &p.FailureReason
		}
		from, to := side(p.SenderID), side(p.ReceiverID)
		rows = append(rows, []any{p.ID, string(p.Type), from, to, p.Amount, Currency, p.Status, reason,
			p.InitiatedBy, p.RequestID, p.CreatedAt, p.CreatedAt})
		if p.Status == "SUCCESS" {
			ledger = append(ledger,
				[]any{p.ID, from, "DEBIT", p.Amount, Currency, p.CreatedAt},
				[]any{p.ID, to, "CREDIT", p.Amount, Currency, p.CreatedAt})
		}
	}
	n, err = tx.CopyFrom(ctx, pgx.Identifier{"payments"},
		[]string{"id", "type", "sender_account_id", "receiver_account_id", "amount", "currency", "status",
			"failure_reason", "initiated_by_user_id", "request_id", "created_at", "updated_at"}, pgx.CopyFromRows(rows))
	if err != nil {
		return w, fmt.Errorf("copy payments: %w", err)
	}
	w.Payments = int(n)
	n, err = tx.CopyFrom(ctx, pgx.Identifier{"ledger_entries"},
		[]string{"payment_id", "account_id", "entry_type", "amount", "currency", "created_at"}, pgx.CopyFromRows(ledger))
	if err != nil {
		return w, fmt.Errorf("copy ledger entries: %w", err)
	}
	w.LedgerEntries = int(n)
	return w, nil
}
