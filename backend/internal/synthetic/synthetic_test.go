package synthetic_test

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nandini7486/fincore/backend/internal/money"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/synthetic"
)

var end = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func cfg(seed uint64) synthetic.Config {
	return synthetic.Config{Seed: seed, Users: 150, Days: 90, End: end, Anomalies: true}
}

func gen(t *testing.T, c synthetic.Config) *synthetic.Plan {
	t.Helper()
	p, err := synthetic.Generate(c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidate(t *testing.T) {
	now := end
	cases := map[string]synthetic.Config{
		"no users":       {Users: 0, Days: 10, End: end},
		"one user":       {Users: 1, Days: 10, End: end},
		"too many users": {Users: synthetic.MaxUsers + 1, Days: 10, End: end},
		"negative users": {Users: -5, Days: 10, End: end},
		"no days":        {Users: 10, Days: 0, End: end},
		"too many days":  {Users: 10, Days: synthetic.MaxDays + 1, End: end},
		"negative days":  {Users: 10, Days: -1, End: end},
		"no end":         {Users: 10, Days: 10},
		"future end":     {Users: 10, Days: 10, End: now.Add(time.Microsecond)},
		"far future":     {Users: 10, Days: 10, End: now.AddDate(5, 0, 0)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if err := c.Validate(now); !errors.Is(err, synthetic.ErrInvalidConfig) {
				t.Fatalf("Validate = %v, want ErrInvalidConfig", err)
			}
			if name != "future end" && name != "far future" {
				if _, err := synthetic.Generate(c); !errors.Is(err, synthetic.ErrInvalidConfig) {
					t.Fatalf("Generate = %v, want ErrInvalidConfig", err)
				}
			}
		})
	}
	ok := synthetic.Config{Users: 2, Days: 1, End: now}
	if err := ok.Validate(now); err != nil {
		t.Fatalf("smallest valid config refused: %v", err)
	}
}

// The same config gives the same plan, byte for byte; any other seed does not.
func TestDeterministic(t *testing.T) {
	a, b := gen(t, cfg(7)), gen(t, cfg(7))
	if !reflect.DeepEqual(a, b) || a.Digest() != b.Digest() {
		t.Fatal("same config gave different plans")
	}
	if c := gen(t, cfg(8)); c.Digest() == a.Digest() {
		t.Fatal("different seeds gave the same digest")
	}
	off := cfg(7)
	off.Anomalies = false
	if gen(t, off).Digest() == a.Digest() {
		t.Fatal("anomalies on/off gave the same digest")
	}
}

// Golden digest: pins the generator, so Phase 10 experiments on a seed are
// reproducible. If a deliberate generator change breaks this, update the
// value and say so in the PR: every published seed's data changes.
func TestGoldenDigest(t *testing.T) {
	p := gen(t, synthetic.Config{Seed: 42, Users: 50, Days: 60, End: end, Anomalies: true})
	const want = "ce4331dacc40f52f6ba694bb0c5d79637df873fe93becf1d3a3372026a683bcb"
	if got := p.Digest(); got != want {
		t.Fatalf("digest = %s, want %s", got, want)
	}
}

// Moving the end by whole days moves every timestamp by exactly that much
// and changes nothing else: the data does not depend on the calendar.
func TestShiftInvariant(t *testing.T) {
	a := gen(t, cfg(3))
	c := cfg(3)
	c.End = c.End.AddDate(0, 0, -37)
	b := gen(t, c)
	shift := -37 * 24 * time.Hour
	if len(a.Payments) != len(b.Payments) || len(a.Labels) != len(b.Labels) {
		t.Fatalf("sizes differ: %d/%d payments, %d/%d labels", len(a.Payments), len(b.Payments), len(a.Labels), len(b.Labels))
	}
	for i := range a.Payments {
		x, y := a.Payments[i], b.Payments[i]
		if !x.CreatedAt.Add(shift).Equal(y.CreatedAt) {
			t.Fatalf("payment %d: %s shifted is not %s", i, x.CreatedAt, y.CreatedAt)
		}
		x.CreatedAt = y.CreatedAt
		if x != y {
			t.Fatalf("payment %d differs beyond the shift:\n%+v\n%+v", i, x, y)
		}
	}
}

// oracle re-applies the payment rules independently of the generator and
// checks every invariant FinCore's database and payment path guarantee.
type oracle struct {
	t        *testing.T
	p        *synthetic.Plan
	balance  map[synthetic.UUID]int64
	status   map[synthetic.UUID]string
	owner    map[synthetic.UUID]synthetic.UUID
	accounts map[synthetic.UUID]synthetic.Account
	users    map[synthetic.UUID]synthetic.User
}

func check(t *testing.T, p *synthetic.Plan) {
	t.Helper()
	o := &oracle{t: t, p: p, balance: map[synthetic.UUID]int64{}, status: map[synthetic.UUID]string{},
		owner: map[synthetic.UUID]synthetic.UUID{}, accounts: map[synthetic.UUID]synthetic.Account{}, users: map[synthetic.UUID]synthetic.User{}}
	o.identities()
	o.replay()
	o.final()
}

func (o *oracle) identities() {
	t, p := o.t, o.p
	emails, tokens := map[string]bool{}, map[[32]byte]bool{}
	admins := 0
	for _, u := range p.Users {
		if _, dup := o.users[u.ID]; dup || u.ID.IsZero() {
			t.Fatalf("duplicate or zero user id %s", u.ID)
		}
		o.users[u.ID] = u
		e := strings.ToLower(u.Email)
		if emails[e] || !strings.HasSuffix(e, "@"+synthetic.EmailDomain) {
			t.Fatalf("bad or duplicate email %q", u.Email)
		}
		emails[e] = true
		if tokens[u.TokenHash] || u.TokenHash == [32]byte{} {
			t.Fatalf("duplicate or empty token hash for %s", u.Email)
		}
		tokens[u.TokenHash] = true
		if u.Role == "ADMIN" {
			admins++
		}
		if u.CreatedAt.Before(p.Start) || !u.CreatedAt.Before(p.Config.End) || u.CreatedAt != u.CreatedAt.Truncate(time.Microsecond) {
			t.Fatalf("user %s created at %s, outside [%s, %s) or below microseconds", u.Email, u.CreatedAt, p.Start, p.Config.End)
		}
	}
	if admins != 1 || p.Users[0].ID != p.AdminID || p.Users[0].Role != "ADMIN" {
		t.Fatal("want exactly one admin, first, matching AdminID")
	}
	if len(p.Users) != p.Config.Users+1 {
		t.Fatalf("%d users, want %d + admin", len(p.Users), p.Config.Users)
	}
	for _, a := range p.Accounts {
		if _, dup := o.accounts[a.ID]; dup || a.ID.IsZero() {
			t.Fatalf("duplicate or zero account id %s", a.ID)
		}
		u, ok := o.users[a.UserID]
		if !ok || u.Role != "USER" {
			t.Fatalf("account %s owned by %s, not a synthetic USER", a.ID, a.UserID)
		}
		if a.CreatedAt.Before(u.CreatedAt) || !a.CreatedAt.Before(p.Config.End) {
			t.Fatalf("account %s created %s, before its user (%s) or after the end", a.ID, a.CreatedAt, u.CreatedAt)
		}
		o.accounts[a.ID] = a
		o.owner[a.ID] = a.UserID
		o.status[a.ID] = "ACTIVE"
	}
}

func (o *oracle) replay() {
	t, p := o.t, o.p
	ids, reqs := map[synthetic.UUID]bool{}, map[string]bool{}
	var treasury int64
	var prev time.Time
	sc := 0
	for i, x := range p.Payments {
		for sc < len(p.StatusChanges) && p.StatusChanges[sc].BeforePayment == i {
			s := p.StatusChanges[sc]
			if s.Status != "FROZEN" || o.status[s.AccountID] != "ACTIVE" {
				t.Fatalf("status change %+v on an account that is %s", s, o.status[s.AccountID])
			}
			o.status[s.AccountID] = s.Status
			sc++
		}
		if ids[x.ID] || reqs[x.RequestID] {
			t.Fatalf("payment %d: duplicate id or request id", i)
		}
		ids[x.ID], reqs[x.RequestID] = true, true
		if x.CreatedAt.Before(prev) || x.CreatedAt.Before(p.Start) || !x.CreatedAt.Before(p.Config.End) {
			t.Fatalf("payment %d at %s: out of order or outside the window", i, x.CreatedAt)
		}
		prev = x.CreatedAt
		if x.Amount <= 0 || x.Amount > money.MaxAmount {
			t.Fatalf("payment %d: amount %d outside (0, %d]", i, x.Amount, money.MaxAmount)
		}
		recv, ok := o.accounts[x.ReceiverID]
		if !ok {
			t.Fatalf("payment %d: receiver %s is not a user account (the treasury never receives)", i, x.ReceiverID)
		}
		if x.CreatedAt.Before(recv.CreatedAt) {
			t.Fatalf("payment %d before its receiver existed", i)
		}

		var want string
		switch x.Type {
		case payments.TopUp:
			if !x.SenderID.IsZero() || x.InitiatedBy != p.AdminID {
				t.Fatalf("top-up %d not from the treasury by the admin", i)
			}
			if o.status[x.ReceiverID] != "ACTIVE" {
				want = payments.ReasonAccountInactive
			}
		case payments.Transfer:
			send, ok := o.accounts[x.SenderID]
			if !ok || x.SenderID == x.ReceiverID {
				t.Fatalf("transfer %d: bad sender %s", i, x.SenderID)
			}
			if x.InitiatedBy != o.owner[x.SenderID] {
				t.Fatalf("transfer %d initiated by %s, who does not own the sender", i, x.InitiatedBy)
			}
			if x.CreatedAt.Before(send.CreatedAt) {
				t.Fatalf("transfer %d before its sender existed", i)
			}
			switch {
			case o.status[x.SenderID] != "ACTIVE" || o.status[x.ReceiverID] != "ACTIVE":
				want = payments.ReasonAccountInactive
			case o.balance[x.SenderID] < x.Amount:
				want = payments.ReasonInsufficientFunds
			}
		default:
			t.Fatalf("payment %d: type %q", i, x.Type)
		}
		if x.FailureReason != want || (want == "") != (x.Status == "SUCCESS") || (want != "") != (x.Status == "FAILED") {
			t.Fatalf("payment %d (%s %d): status %s/%q, the rules say %q", i, x.Type, x.Amount, x.Status, x.FailureReason, want)
		}
		if x.Status == "SUCCESS" {
			if x.SenderID.IsZero() {
				treasury -= x.Amount
			} else {
				o.balance[x.SenderID] -= x.Amount
			}
			o.balance[x.ReceiverID] += x.Amount
			if o.balance[x.SenderID] < 0 && !x.SenderID.IsZero() {
				t.Fatalf("payment %d: user balance went negative", i)
			}
		}
	}
	if sc != len(p.StatusChanges) {
		t.Fatalf("%d status changes never applied", len(p.StatusChanges)-sc)
	}
	if treasury != p.TreasuryDelta {
		t.Fatalf("treasury delta %d, payments say %d", p.TreasuryDelta, treasury)
	}
}

func (o *oracle) final() {
	var sum int64
	for _, a := range o.p.Accounts {
		if a.Balance != o.balance[a.ID] || a.Status != o.status[a.ID] {
			o.t.Fatalf("account %s: final %d/%s, replay %d/%s", a.ID, a.Balance, a.Status, o.balance[a.ID], o.status[a.ID])
		}
		sum += a.Balance
	}
	if sum+o.p.TreasuryDelta != 0 {
		o.t.Fatalf("money created or destroyed: accounts %d, treasury %d", sum, o.p.TreasuryDelta)
	}
}

func TestInvariantsAcrossSeedsAndSizes(t *testing.T) {
	for _, c := range []synthetic.Config{
		cfg(1), cfg(2), cfg(99),
		{Seed: 5, Users: 2, Days: 1, End: end, Anomalies: true},                                                     // smallest
		{Seed: 6, Users: 3, Days: 400, End: end, Anomalies: true},                                                   // long and sparse
		{Seed: 7, Users: 600, Days: 7, End: end, Anomalies: true},                                                   // short and dense
		{Seed: 8, Users: 40, Days: 30, End: end, Anomalies: false},                                                  // no anomalies
		{Seed: 0, Users: 10, Days: 10, End: time.Date(2026, 1, 1, 17, 33, 1, 123456789, time.UTC), Anomalies: true}, // odd end time
	} {
		p := gen(t, c)
		check(t, p)
		if !c.Anomalies && len(p.Labels) != 0 {
			t.Fatalf("seed %d: %d labels with anomalies off", c.Seed, len(p.Labels))
		}
	}
}

func istHour(t time.Time) float64 {
	l := t.In(synthetic.IST)
	return float64(l.Hour()) + float64(l.Minute())/60
}

// The data looks like payments: failures are a minority with both causes,
// activity is in the daytime, and some accounts are much busier receivers.
func TestRealistic(t *testing.T) {
	p := gen(t, cfg(11))
	labelled := map[synthetic.UUID]bool{}
	for _, l := range p.Labels {
		labelled[l.PaymentID] = true
	}
	reasons := map[string]int{}
	var transfers, daytime, failed int
	inDegree := map[synthetic.UUID]int{}
	for _, x := range p.Payments {
		if x.Status == "FAILED" {
			failed++
			reasons[x.FailureReason]++
		}
		if x.Type != payments.Transfer || labelled[x.ID] {
			continue
		}
		transfers++
		if h := istHour(x.CreatedAt); h >= 7 {
			daytime++
		}
		inDegree[x.ReceiverID]++
	}
	rate := float64(failed) / float64(len(p.Payments))
	if rate < 0.01 || rate > 0.15 {
		t.Errorf("failure rate %.3f, want 1%%-15%%", rate)
	}
	if reasons[payments.ReasonAccountInactive] == 0 || reasons[payments.ReasonInsufficientFunds] == 0 {
		t.Errorf("want both failure reasons, got %v", reasons)
	}
	if transfers < 100*p.Config.Days/2 {
		t.Errorf("only %d transfers", transfers)
	}
	// Mostly daytime, but not all: some ordinary payments are made at night,
	// so a detector cannot treat any night payment as an anomaly.
	if share := float64(daytime) / float64(transfers); share < 0.96 || share > 0.995 {
		t.Errorf("%.4f of ordinary transfers in IST daytime, want 96%%-99.5%%", share)
	}
	degrees := make([]int, 0, len(inDegree))
	for _, d := range inDegree {
		degrees = append(degrees, d)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(degrees)))
	if degrees[0] < 5*degrees[len(degrees)/2] {
		t.Errorf("busiest receiver %d vs median %d: want popular (merchant) accounts", degrees[0], degrees[len(degrees)/2])
	}
}

// Each label is truthful: the labelled payments really have the property.
func TestLabelsAreTruthful(t *testing.T) {
	p := gen(t, cfg(21))
	byID := map[synthetic.UUID]synthetic.Payment{}
	for _, x := range p.Payments {
		byID[x.ID] = x
	}
	labelled := map[synthetic.UUID]bool{}
	group := map[string]map[synthetic.UUID][]synthetic.Payment{}
	for _, k := range synthetic.Kinds {
		group[k] = map[synthetic.UUID][]synthetic.Payment{}
	}
	for _, l := range p.Labels {
		x, ok := byID[l.PaymentID]
		if !ok {
			t.Fatalf("label %s points at no payment", l.PaymentID)
		}
		if labelled[l.PaymentID] {
			t.Fatalf("payment %s labelled twice", l.PaymentID)
		}
		labelled[l.PaymentID] = true
		if !x.CreatedAt.Equal(l.At) || (x.SenderID != l.AccountID && x.ReceiverID != l.AccountID) {
			t.Fatalf("label %+v does not match its payment %+v", l, x)
		}
		if _, known := group[l.Kind]; !known {
			t.Fatalf("unknown kind %q", l.Kind)
		}
		group[l.Kind][l.AccountID] = append(group[l.Kind][l.AccountID], x)
	}
	// Each account's typical (median) ordinary transfer.
	sent := map[synthetic.UUID][]int64{}
	for _, x := range p.Payments {
		if x.Type == payments.Transfer && !labelled[x.ID] {
			sent[x.SenderID] = append(sent[x.SenderID], x.Amount)
		}
	}
	median := func(id synthetic.UUID) int64 {
		v := slices.Clone(sent[id])
		slices.Sort(v)
		if len(v) == 0 {
			return 0
		}
		return v[len(v)/2]
	}
	for _, k := range synthetic.Kinds {
		if len(group[k]) == 0 {
			t.Errorf("no %s anomalies", k)
		}
	}
	for acc, xs := range group[synthetic.KindLargeAmount] {
		if len(xs) != 1 || xs[0].SenderID != acc {
			t.Fatalf("large_amount: want one transfer sent by the account, got %d", len(xs))
		}
		if m := median(acc); m == 0 || xs[0].Amount < 8*m {
			t.Errorf("large_amount %d is not large against the median %d", xs[0].Amount, m)
		}
	}
	for _, xs := range group[synthetic.KindBurst] {
		peers := map[synthetic.UUID]bool{}
		for _, x := range xs {
			peers[x.ReceiverID] = true
		}
		if len(xs) < 15 || xs[len(xs)-1].CreatedAt.Sub(xs[0].CreatedAt) > 10*time.Minute || len(peers) < len(xs)/2 {
			t.Errorf("burst: %d transfers over %s to %d peers", len(xs), xs[len(xs)-1].CreatedAt.Sub(xs[0].CreatedAt), len(peers))
		}
	}
	// Labels that promise a new payee keep the promise: the sender had never
	// paid that receiver successfully before.
	for _, k := range []string{synthetic.KindLargeAmount, synthetic.KindBurst, synthetic.KindRapidDrain} {
		for acc, xs := range group[k] {
			for _, x := range xs {
				if x.SenderID != acc {
					continue // rapid_drain also labels the inbound transfers
				}
				for _, y := range p.Payments {
					if y.CreatedAt.Before(x.CreatedAt) && y.SenderID == acc && y.ReceiverID == x.ReceiverID && y.Status == "SUCCESS" {
						t.Fatalf("%s transfer %s goes to a payee already paid at %s", k, x.ID, y.CreatedAt)
					}
				}
			}
		}
	}
	for _, xs := range group[synthetic.KindOddHour] {
		for _, x := range xs {
			if h := istHour(x.CreatedAt); h < 1 || h >= 4 {
				t.Errorf("odd_hour transfer at IST %.2f", h)
			}
		}
	}
	for _, xs := range group[synthetic.KindFailureStorm] {
		if len(xs) < 8 || xs[len(xs)-1].CreatedAt.Sub(xs[0].CreatedAt) > 10*time.Minute {
			t.Errorf("failure_storm: %d attempts over %s", len(xs), xs[len(xs)-1].CreatedAt.Sub(xs[0].CreatedAt))
		}
		for _, x := range xs {
			if x.Status != "FAILED" || x.FailureReason != payments.ReasonInsufficientFunds {
				t.Errorf("failure_storm attempt %s/%s", x.Status, x.FailureReason)
			}
		}
	}
	for acc, xs := range group[synthetic.KindRapidDrain] {
		drain := xs[len(xs)-1]
		if drain.SenderID != acc {
			t.Fatalf("rapid_drain: last labelled payment is not the drain")
		}
		var in int64
		for _, x := range xs[:len(xs)-1] {
			if x.ReceiverID != acc {
				t.Fatalf("rapid_drain: inbound payment not to the account")
			}
			if x.Status == "SUCCESS" {
				in += x.Amount
			}
			if drain.CreatedAt.Sub(x.CreatedAt) > 4*time.Hour {
				t.Errorf("rapid_drain: inbound %s before the drain", drain.CreatedAt.Sub(x.CreatedAt))
			}
		}
		if drain.Status == "SUCCESS" && float64(drain.Amount) < 0.8*float64(in) {
			t.Errorf("rapid_drain: drained %d of %d received", drain.Amount, in)
		}
	}
}

// The funds rule's boundary is exercised: some transfers spend exactly the
// whole balance (allowed), so an off-by-one in the rule cannot hide.
func TestExactBalanceTransfersSucceed(t *testing.T) {
	p := gen(t, cfg(31))
	balance := map[synthetic.UUID]int64{}
	exact := 0
	for _, x := range p.Payments {
		if x.Type == payments.Transfer && x.Amount == balance[x.SenderID] && balance[x.SenderID] > 0 {
			if x.Status != "SUCCESS" && x.FailureReason != payments.ReasonAccountInactive {
				t.Fatalf("spending exactly the balance failed: %+v", x)
			}
			exact++
		}
		if x.Status == "SUCCESS" {
			balance[x.SenderID] -= x.Amount
			balance[x.ReceiverID] += x.Amount
		}
	}
	if exact < 10 {
		t.Fatalf("only %d transfers of exactly the balance", exact)
	}
}

func TestAmountsWithinLimits(t *testing.T) {
	p := gen(t, synthetic.Config{Seed: 1, Users: 300, Days: 200, End: end, Anomalies: true})
	var maxA int64
	for _, x := range p.Payments {
		maxA = max(maxA, x.Amount)
	}
	if maxA > money.MaxAmount || maxA <= 0 {
		t.Fatalf("max amount %d", maxA)
	}
	if float64(maxA) > math.MaxInt64/1e6 {
		t.Fatal("amounts near overflow")
	}
}
