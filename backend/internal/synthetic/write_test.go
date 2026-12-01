package synthetic_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/reconcile"
	"github.com/nandini7486/fincore/backend/internal/synthetic"
	"github.com/nandini7486/fincore/backend/internal/testutil/testdb"
	"github.com/nandini7486/fincore/backend/internal/users"
)

var ctx = context.Background()

func small(seed uint64) *synthetic.Plan {
	p, err := synthetic.Generate(synthetic.Config{Seed: seed, Users: 40, Days: 45, End: end, Anomalies: true})
	if err != nil {
		panic(err)
	}
	return p
}

func count(t *testing.T, q *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := q.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func reconcileOK(t *testing.T, d *testdb.DB) reconcile.Report {
	t.Helper()
	rep, err := reconcile.Run(ctx, d.App)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("books do not balance: %+v", rep)
	}
	return rep
}

// Loaded as the API's own least-privilege role: the rows land exactly as
// planned and the books balance.
func TestWriteLoadsThePlanAndReconciles(t *testing.T) {
	d := testdb.New(t)
	p := small(1)
	w, err := synthetic.Write(ctx, d.App, p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	successes := 0
	for _, x := range p.Payments {
		if x.Status == "SUCCESS" {
			successes++
		}
	}
	if w.Users != len(p.Users) || w.Accounts != len(p.Accounts) || w.Payments != len(p.Payments) || w.LedgerEntries != 2*successes {
		t.Fatalf("wrote %+v for %d users, %d accounts, %d payments, %d successes", w, len(p.Users), len(p.Accounts), len(p.Payments), successes)
	}
	rep := reconcileOK(t, d)
	if rep.PaymentsChecked != int64(len(p.Payments)) || rep.AccountsChecked != int64(len(p.Accounts)+1) {
		t.Fatalf("reconcile saw %d payments, %d accounts", rep.PaymentsChecked, rep.AccountsChecked)
	}

	// Every account: balance, status and timestamps as planned.
	for _, a := range p.Accounts {
		var bal int64
		var status string
		var created, updated time.Time
		if err := d.Owner.QueryRow(ctx, `SELECT balance, status, created_at, updated_at FROM accounts WHERE id = $1`, a.ID).
			Scan(&bal, &status, &created, &updated); err != nil {
			t.Fatal(err)
		}
		if bal != a.Balance || status != a.Status || !created.Equal(a.CreatedAt) || !updated.Equal(a.UpdatedAt) {
			t.Fatalf("account %s: %d %s %s %s, planned %+v", a.ID, bal, status, created, updated, a)
		}
	}
	// Every payment: timestamps exact to the microsecond, ledger at the same time.
	var bad int64
	if err := d.Owner.QueryRow(ctx, `SELECT count(*) FROM payments p JOIN ledger_entries l ON l.payment_id = p.id
	        WHERE l.created_at <> p.created_at OR p.updated_at <> p.created_at`).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("%d ledger entries not at their payment's time (%v)", bad, err)
	}
	for _, x := range []synthetic.Payment{p.Payments[0], p.Payments[len(p.Payments)/2], p.Payments[len(p.Payments)-1]} {
		var at time.Time
		var status string
		if err := d.Owner.QueryRow(ctx, `SELECT created_at, status FROM payments WHERE id = $1`, x.ID).Scan(&at, &status); err != nil {
			t.Fatal(err)
		}
		if !at.Equal(x.CreatedAt) || status != x.Status {
			t.Fatalf("payment %s: %s %s, planned %s %s", x.ID, at, status, x.CreatedAt, x.Status)
		}
	}
	// The treasury balance is minus everything issued.
	var treasury int64
	_ = d.Owner.QueryRow(ctx, `SELECT balance FROM accounts WHERE type = 'TREASURY'`).Scan(&treasury)
	if treasury != p.TreasuryDelta {
		t.Fatalf("treasury %d, want %d", treasury, p.TreasuryDelta)
	}
	// No outbox events (no old notifications), one seed audit record with the digest.
	if n := count(t, d.Owner, `SELECT count(*) FROM outbox_events`); n != 0 {
		t.Fatalf("%d outbox events", n)
	}
	if n := count(t, d.Owner, `SELECT count(*) FROM audit_log WHERE action = 'synthetic.seed' AND details->>'digest' = $1`, p.Digest()); n != 1 {
		t.Fatalf("%d synthetic.seed audit records with the digest", n)
	}
	// Synthetic users cannot log in: no password, and nobody knows a token.
	if n := count(t, d.Owner, `SELECT count(*) FROM users WHERE password_hash IS NOT NULL OR email NOT LIKE '%@synthetic.fincore.invalid'`); n != 0 {
		t.Fatalf("%d users with a password or a real-looking email", n)
	}
	// The AI service's views see it all.
	if n := count(t, d.Owner, `SELECT count(*) FROM ai_payments`); n != int64(len(p.Payments)) {
		t.Fatalf("ai_payments has %d rows", n)
	}
}

// Never into a database that has anything in it, and nothing is written
// when refused.
func TestWriteRefusesNonEmptyDatabase(t *testing.T) {
	for name, setup := range map[string]func(d *testdb.DB){
		"a user": func(d *testdb.DB) {
			mustTx(t, d, func(tx pgx.Tx) error {
				_, _, err := users.Create(ctx, tx, users.NewUser{Name: "Real", Email: "real@example.com", Role: auth.RoleUser})
				return err
			})
		},
		"an earlier load": func(d *testdb.DB) {
			if _, err := synthetic.Write(ctx, d.App, small(2), time.Now()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := testdb.New(t)
			setup(d)
			before := count(t, d.Owner, `SELECT (SELECT count(*) FROM users) + (SELECT count(*) FROM payments) + (SELECT count(*) FROM audit_log)`)
			_, err := synthetic.Write(ctx, d.App, small(3), time.Now())
			if !errors.Is(err, synthetic.ErrNotEmpty) {
				t.Fatalf("Write = %v, want ErrNotEmpty", err)
			}
			if after := count(t, d.Owner, `SELECT (SELECT count(*) FROM users) + (SELECT count(*) FROM payments) + (SELECT count(*) FROM audit_log)`); after != before {
				t.Fatalf("rows changed from %d to %d on a refused load", before, after)
			}
			reconcileOK(t, d)
		})
	}
}

func mustTx(t *testing.T, d *testdb.DB, fn func(pgx.Tx) error) {
	t.Helper()
	if err := db.WithTx(ctx, d.App, fn); err != nil {
		t.Fatal(err)
	}
}

// Two loads at once: exactly one wins, the books still balance.
func TestConcurrentWrites(t *testing.T) {
	d := testdb.New(t)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { _, errs[i] = synthetic.Write(ctx, d.App, small(uint64(10+i)), time.Now()) })
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case !errors.Is(err, synthetic.ErrNotEmpty):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d loads succeeded, want exactly 1", wins)
	}
	if n := count(t, d.Owner, `SELECT count(*) FROM audit_log WHERE action = 'synthetic.seed'`); n != 1 {
		t.Fatalf("%d seed records", n)
	}
	reconcileOK(t, d)
}

// A plan that does not balance is rolled back: the in-transaction
// reconciliation is a real guard (negative control).
func TestWriteRollsBackUnbalancedPlans(t *testing.T) {
	for name, corrupt := range map[string]func(p *synthetic.Plan){
		"a balance off by one paisa": func(p *synthetic.Plan) { p.Accounts[3].Balance++ },
		"a failed payment marked SUCCESS": func(p *synthetic.Plan) {
			for i := range p.Payments {
				if p.Payments[i].Status == "FAILED" {
					p.Payments[i].Status, p.Payments[i].FailureReason = "SUCCESS", ""
					return
				}
			}
		},
		"treasury delta wrong": func(p *synthetic.Plan) { p.TreasuryDelta-- },
	} {
		t.Run(name, func(t *testing.T) {
			d := testdb.New(t)
			p := small(4)
			corrupt(p)
			_, err := synthetic.Write(ctx, d.App, p, time.Now())
			if !errors.Is(err, synthetic.ErrUnbalanced) {
				t.Fatalf("Write = %v, want ErrUnbalanced", err)
			}
			if n := count(t, d.Owner, `SELECT (SELECT count(*) FROM users) + (SELECT count(*) FROM payments) + (SELECT count(*) FROM ledger_entries) + (SELECT count(*) FROM audit_log)`); n != 0 {
				t.Fatalf("%d rows left behind by a rolled-back load", n)
			}
			// And the database is still loadable.
			if _, err := synthetic.Write(ctx, d.App, small(4), time.Now()); err != nil {
				t.Fatal(err)
			}
			reconcileOK(t, d)
		})
	}
}

func TestWriteRefusesFutureHistory(t *testing.T) {
	d := testdb.New(t)
	p := small(5)
	_, err := synthetic.Write(ctx, d.App, p, end.Add(-time.Hour)) // "now" is before the plan's end
	if !errors.Is(err, synthetic.ErrInvalidConfig) {
		t.Fatalf("Write = %v, want ErrInvalidConfig", err)
	}
	if n := count(t, d.Owner, `SELECT count(*) FROM payments`); n != 0 {
		t.Fatalf("%d payments written", n)
	}
}

// The real payment path works on top of synthetic data, and the books
// still balance.
func TestRealPaymentsAfterLoad(t *testing.T) {
	d := testdb.New(t)
	p := small(6)
	if _, err := synthetic.Write(ctx, d.App, p, time.Now()); err != nil {
		t.Fatal(err)
	}
	var richest synthetic.Account
	for _, a := range p.Accounts {
		if a.Status == "ACTIVE" && a.Balance > richest.Balance {
			richest = a
		}
	}
	var other synthetic.Account
	for _, a := range p.Accounts {
		if a.Status == "ACTIVE" && a.ID != richest.ID {
			other = a
			break
		}
	}
	mustTx(t, d, func(tx pgx.Tx) error {
		_, err := payments.CreateTransfer(ctx, tx, payments.Request{SenderID: richest.ID.String(), ReceiverID: other.ID.String(),
			Amount: richest.Balance, Currency: "INR", InitiatedBy: richest.UserID.String()})
		return err
	})
	mustTx(t, d, func(tx pgx.Tx) error {
		_, err := payments.CreateTopUp(ctx, tx, payments.Request{ReceiverID: richest.ID.String(), Amount: 100,
			Currency: "INR", InitiatedBy: p.AdminID.String()})
		return err
	})
	reconcileOK(t, d)
	if n := count(t, d.Owner, `SELECT balance FROM accounts WHERE id = $1`, richest.ID); n != 100 {
		t.Fatalf("balance %d after spending all and a 1.00 top-up", n)
	}
}

// Differential test: replay the plan through the real payment code, in the
// same order (with the same freezes), and require the same outcome for
// every payment and the same final balances. This is what makes the
// generator's copy of the rules trustworthy.
func TestReplayThroughRealPaymentCode(t *testing.T) {
	d := testdb.New(t)
	// The first seed whose plan exercises every rule: freezes (ACCOUNT_INACTIVE
	// on both sides and on top-ups), INSUFFICIENT_FUNDS, and every anomaly.
	var p *synthetic.Plan
	for seed := uint64(70); p == nil; seed++ {
		if seed > 300 {
			t.Fatal("no seed exercises every rule; the generator changed")
		}
		c, err := synthetic.Generate(synthetic.Config{Seed: seed, Users: 25, Days: 30, End: end, Anomalies: true})
		if err != nil {
			t.Fatal(err)
		}
		if covers(c) {
			p = c
		}
	}
	mustTx(t, d, func(tx pgx.Tx) error {
		for _, u := range p.Users {
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, name, email, role, api_token_hash) VALUES ($1, $2, $3, $4, $5)`,
				u.ID, u.Name, u.Email, u.Role, u.TokenHash[:]); err != nil {
				return err
			}
		}
		for _, a := range p.Accounts {
			if _, err := tx.Exec(ctx, `INSERT INTO accounts (id, user_id, type, currency) VALUES ($1, $2, 'USER', 'INR')`, a.ID, a.UserID); err != nil {
				return err
			}
		}
		return nil
	})
	sc := 0
	for i, x := range p.Payments {
		for sc < len(p.StatusChanges) && p.StatusChanges[sc].BeforePayment == i {
			if _, err := d.Owner.Exec(ctx, `UPDATE accounts SET status = $2 WHERE id = $1`, p.StatusChanges[sc].AccountID, p.StatusChanges[sc].Status); err != nil {
				t.Fatal(err)
			}
			sc++
		}
		req := payments.Request{SenderID: x.SenderID.String(), ReceiverID: x.ReceiverID.String(), Amount: x.Amount,
			Currency: "INR", InitiatedBy: x.InitiatedBy.String()}
		var got payments.Payment
		err := db.WithTx(ctx, d.App, func(tx pgx.Tx) error {
			var err error
			if x.Type == payments.TopUp {
				got, err = payments.CreateTopUp(ctx, tx, req)
			} else {
				got, err = payments.CreateTransfer(ctx, tx, req)
			}
			var rule *payments.RuleError
			if errors.As(err, &rule) {
				got = rule.Payment
				return nil // a FAILED payment is committed
			}
			return err
		})
		if err != nil {
			t.Fatalf("payment %d (%+v): real code returned %v", i, x, err)
		}
		reason := ""
		if got.FailureReason != nil {
			reason = *got.FailureReason
		}
		if got.Status != x.Status || reason != x.FailureReason {
			t.Fatalf("payment %d (%s %d): real code says %s/%q, generator said %s/%q", i, x.Type, x.Amount, got.Status, reason, x.Status, x.FailureReason)
		}
	}
	for _, a := range p.Accounts {
		var bal int64
		var status string
		_ = d.Owner.QueryRow(ctx, `SELECT balance, status FROM accounts WHERE id = $1`, a.ID).Scan(&bal, &status)
		if bal != a.Balance || status != a.Status {
			t.Fatalf("account %s: real %d/%s, generator %d/%s", a.ID, bal, status, a.Balance, a.Status)
		}
	}
	reconcileOK(t, d)
	t.Logf("seed %d: replayed %d payments (%d freezes) through the real payment code: identical", p.Config.Seed, len(p.Payments), len(p.StatusChanges))
}

// covers reports whether a plan exercises every payment rule the generator
// copies from package payments.
func covers(p *synthetic.Plan) bool {
	frozen := map[synthetic.UUID]bool{}
	for _, s := range p.StatusChanges {
		frozen[s.AccountID] = true
	}
	var senderFrozen, receiverFrozen, topUpFrozen, funds bool
	for _, x := range p.Payments {
		switch {
		case x.FailureReason == payments.ReasonInsufficientFunds:
			funds = true
		case x.FailureReason == payments.ReasonAccountInactive && x.Type == payments.TopUp:
			topUpFrozen = true
		case x.FailureReason == payments.ReasonAccountInactive && frozen[x.SenderID]:
			senderFrozen = true
		case x.FailureReason == payments.ReasonAccountInactive && frozen[x.ReceiverID]:
			receiverFrozen = true
		}
	}
	kinds := map[string]bool{}
	for _, l := range p.Labels {
		kinds[l.Kind] = true
	}
	return senderFrozen && receiverFrozen && topUpFrozen && funds && len(kinds) == len(synthetic.Kinds)
}
