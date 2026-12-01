// Package synthetic generates months of realistic, back-dated FinCore payment
// history for analytics and anomaly-detection work (Blueprint §9: "synthetic
// payment data first"; ADR 0012).
//
// Generate is pure and deterministic: the same Config always produces the
// same Plan, byte for byte (see Plan.Digest). It simulates users over time
// and applies the payment rules of package payments in time order, so
// failures arise the way they do in production:
//   - ACCOUNT_INACTIVE when either account is frozen,
//   - INSUFFICIENT_FUNDS when a user account cannot cover the amount,
//   - the treasury may go negative.
//
// A differential test replays a Plan through the real payments code and
// requires identical outcomes.
//
// Anomalies can be injected and are returned as ground-truth labels, so the
// Phase 10 detectors can be scored. The labels never enter the database.
//
// Write loads a Plan into an empty FinCore database in one transaction and
// refuses to commit unless reconciliation passes (see write.go).
package synthetic

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/nandini7486/fincore/backend/internal/money"
	"github.com/nandini7486/fincore/backend/internal/payments"
)

const (
	MaxUsers = 2000
	MaxDays  = 400
	// EmailDomain uses the reserved .invalid TLD (RFC 2606), so synthetic
	// users can never receive mail.
	EmailDomain = "synthetic.fincore.invalid"
	Currency    = "INR"
)

// Anomaly kinds: the ground-truth labels for Phase 10.
const (
	KindLargeAmount  = "large_amount"  // one transfer 20-50x the sender's typical amount
	KindBurst        = "burst"         // 15-30 transfers to new counterparties within 10 minutes
	KindRapidDrain   = "rapid_drain"   // several inbound transfers, then ~95% of the balance out within an hour
	KindOddHour      = "odd_hour"      // transfers between 01:00 and 04:00 IST
	KindFailureStorm = "failure_storm" // 8-15 attempts above the balance within 10 minutes
)

// Kinds lists every anomaly kind, in a stable order.
var Kinds = []string{KindLargeAmount, KindBurst, KindRapidDrain, KindOddHour, KindFailureStorm}

// IST is the zone synthetic users live in (UTC+05:30, no daylight saving).
var IST = time.FixedZone("IST", 5*3600+1800)

// Config describes the history to generate.
type Config struct {
	Seed      uint64
	Users     int       // user accounts holders, 2..MaxUsers (plus one admin)
	Days      int       // length of the history, 1..MaxDays
	End       time.Time // the history ends here (exclusive); must not be in the future
	Anomalies bool      // inject labelled anomalies
}

var ErrInvalidConfig = errors.New("invalid synthetic data config")

// Validate checks the config. now is the current time: the history is
// back-dated and must never contain future timestamps.
func (c Config) Validate(now time.Time) error {
	switch {
	case c.Users < 2 || c.Users > MaxUsers:
		return fmt.Errorf("%w: users must be between 2 and %d", ErrInvalidConfig, MaxUsers)
	case c.Days < 1 || c.Days > MaxDays:
		return fmt.Errorf("%w: days must be between 1 and %d", ErrInvalidConfig, MaxDays)
	case c.End.IsZero():
		return fmt.Errorf("%w: end is required", ErrInvalidConfig)
	case c.End.After(now):
		return fmt.Errorf("%w: end %s is in the future; synthetic history is back-dated", ErrInvalidConfig, c.End.UTC().Format(time.RFC3339))
	}
	return nil
}

// UUID is a 16-byte identifier, generated from the seed.
type UUID [16]byte

func (u UUID) String() string {
	h := hex.EncodeToString(u[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// IsZero reports whether u is the zero UUID, which stands for the treasury
// in a Plan (its real ID is only known to the database).
func (u UUID) IsZero() bool { return u == UUID{} }

type User struct {
	ID        UUID
	Name      string
	Email     string
	Role      string // USER or ADMIN
	TokenHash [32]byte
	Persona   string
	CreatedAt time.Time
}

type Account struct {
	ID        UUID
	UserID    UUID
	Status    string // final status: ACTIVE or FROZEN
	Balance   int64  // final balance, minor units
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Payment struct {
	ID            UUID
	Type          payments.Type
	SenderID      UUID // zero = the treasury
	ReceiverID    UUID
	Amount        int64
	Status        string // SUCCESS or FAILED
	FailureReason string // "" unless FAILED
	InitiatedBy   UUID
	RequestID     string
	CreatedAt     time.Time
}

// StatusChange freezes an account. It happened after the first
// BeforePayment payments (in Plan order) and before the rest.
type StatusChange struct {
	AccountID     UUID
	Status        string
	At            time.Time
	BeforePayment int
}

// Label marks one payment as part of an injected anomaly. AccountID is the
// account behaving anomalously (for rapid_drain inbound transfers, the
// receiving account).
type Label struct {
	PaymentID UUID
	AccountID UUID
	Kind      string
	At        time.Time
}

// Plan is a generated history, in time order.
type Plan struct {
	Config        Config
	Start         time.Time
	AdminID       UUID
	Users         []User
	Accounts      []Account
	Payments      []Payment
	StatusChanges []StatusChange
	Labels        []Label
	// TreasuryDelta is the change to the treasury balance (negative: money issued).
	TreasuryDelta int64
}

// Digest is a SHA-256 over the whole plan in a canonical form. Equal
// configs give equal digests; any change to the generator changes it.
func (p *Plan) Digest() string {
	h := sha256.New()
	t := func(x time.Time) string { return x.UTC().Format("2006-01-02T15:04:05.000000Z") }
	fmt.Fprintf(h, "cfg %d %d %d %s %t\n", p.Config.Seed, p.Config.Users, p.Config.Days, t(p.Config.End), p.Config.Anomalies)
	for _, u := range p.Users {
		fmt.Fprintf(h, "u %s %s %s %s %x %s %s\n", u.ID, u.Name, u.Email, u.Role, u.TokenHash, u.Persona, t(u.CreatedAt))
	}
	for _, a := range p.Accounts {
		fmt.Fprintf(h, "a %s %s %s %d %s %s\n", a.ID, a.UserID, a.Status, a.Balance, t(a.CreatedAt), t(a.UpdatedAt))
	}
	for _, x := range p.Payments {
		fmt.Fprintf(h, "p %s %s %s %s %d %s %s %s %s %s\n", x.ID, x.Type, x.SenderID, x.ReceiverID, x.Amount,
			x.Status, x.FailureReason, x.InitiatedBy, x.RequestID, t(x.CreatedAt))
	}
	for _, s := range p.StatusChanges {
		fmt.Fprintf(h, "s %s %s %s %d\n", s.AccountID, s.Status, t(s.At), s.BeforePayment)
	}
	for _, l := range p.Labels {
		fmt.Fprintf(h, "l %s %s %s %s\n", l.PaymentID, l.AccountID, l.Kind, t(l.At))
	}
	fmt.Fprintf(h, "t %d\n", p.TreasuryDelta)
	return hex.EncodeToString(h.Sum(nil))
}

// persona shapes a user's behaviour.
type persona struct {
	name        string
	share       float64 // fraction of users
	rate        float64 // transfers sent per day
	typLo       int64   // typical transfer, rupees
	typHi       int64
	recvWeight  float64 // how often others pay them
	salary      bool    // monthly top-up
	contactBias float64 // chance a transfer goes to a known contact
}

var personas = []persona{
	{"regular", 0.62, 0.7, 200, 1500, 1, false, 0.7},
	{"salaried", 0.22, 1.1, 400, 2500, 1, true, 0.75},
	{"merchant", 0.10, 0.4, 2000, 10000, 12, false, 0.5},
	{"dormant", 0.06, 0.04, 100, 800, 0.3, false, 0.5},
}

const (
	maxContacts  = 12
	freezeShare  = 0.03
	topUpChance  = 0.04 // per account per day, besides salary
	frozenRetry  = 0.15 // a frozen account still tries to pay, at this share of its rate
	anomalyEvery = 50   // one anomaly of each kind per this many accounts
	sweepShare   = 0.01 // transfers that send the whole balance (the funds rule's boundary)
)

type acct struct {
	idx       int
	id        UUID
	user      int
	p         *persona
	created   time.Time
	eligible  time.Time // first top-up done: may send and receive transfers
	typical   int64
	balance   int64
	status    string
	updated   time.Time
	contacts  []int        // frequent payees (capped), for the contact bias
	paid      map[int]bool // everyone ever paid successfully: "new payee" means not in here
	anomalous bool
}

type evKind int

const (
	evTopUp evKind = iota
	evTransfer
	evFreeze
)

type event struct {
	at       time.Time
	seq      int
	kind     evKind
	from, to int // account indexes; -1 = choose when processed
	amount   int64
	amountFn func(senderBalance int64) int64 // computed when processed, if set
	newPeer  bool                            // receiver must never have been paid by the sender
	label    string
	labelAcc int
}

type gen struct {
	cfg      Config
	rng      *rand.Rand
	plan     *Plan
	start    time.Time
	end      time.Time
	day0     time.Time // IST midnight on or before start
	accts    []*acct
	events   []event
	byElig   []int // account indexes by eligible time
	eligible []int // processing: accounts eligible so far
	seq      int
	reqN     int
}

// Generate builds the plan for cfg. It checks the sizes but not the clock:
// callers that write the plan call cfg.Validate(time.Now()) as well.
func Generate(cfg Config) (*Plan, error) {
	if err := cfg.Validate(cfg.End); err != nil {
		return nil, err
	}
	cfg.End = cfg.End.UTC().Truncate(time.Microsecond)
	g := &gen{
		cfg:  cfg,
		rng:  rand.New(rand.NewPCG(cfg.Seed, 0x66696e636f7265)), // "fincore"
		plan: &Plan{Config: cfg},
		end:  cfg.End,
	}
	g.start = g.end.Add(-time.Duration(cfg.Days) * 24 * time.Hour)
	s := g.start.In(IST)
	g.day0 = time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, IST)
	g.plan.Start = g.start

	g.people()
	g.routine()
	if cfg.Anomalies {
		g.anomalies()
	}
	g.freezes()
	g.process()
	return g.plan, nil
}

func (g *gen) uuid() UUID {
	var u UUID
	a, b := g.rng.Uint64(), g.rng.Uint64()
	for i := range 8 {
		u[i], u[8+i] = byte(a>>(8*i)), byte(b>>(8*i))
	}
	u[6] = u[6]&0x0f | 0x40 // version 4
	u[8] = u[8]&0x3f | 0x80 // RFC 4122 variant
	return u
}

func (g *gen) uniform(lo, hi float64) float64 { return lo + g.rng.Float64()*(hi-lo) }

func (g *gen) dur(lo, hi time.Duration) time.Duration {
	return lo + time.Duration(g.rng.Int64N(int64(hi-lo)+1))
}

func (g *gen) poisson(lambda float64) int {
	l, k, p := math.Exp(-lambda), 0, 1.0
	for {
		p *= g.rng.Float64()
		if p <= l {
			return k
		}
		k++
	}
}

// micro truncates to PostgreSQL's timestamp precision, so a plan and the
// rows read back from the database compare equal.
func micro(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// amount draws a transfer amount around typical (log-normal), mostly in
// whole rupees, within (0, money.MaxAmount].
func (g *gen) amount(typical int64, scale float64) int64 {
	v := float64(typical) * scale * math.Exp(g.rng.NormFloat64()*0.6)
	a := int64(v)
	if g.rng.Float64() < 0.7 {
		a = a / 100 * 100
	}
	return clampAmount(a)
}

func clampAmount(a int64) int64 { return min(max(a, 100), money.MaxAmount) }

// dayTime is a moment on day d (counted from day0, IST) at a daytime hour,
// with an evening-leaning peak.
func (g *gen) dayTime(d int) time.Time {
	var h float64
	switch r := g.rng.Float64(); {
	case r < 0.02: // some ordinary payments happen late at night, so night alone is not an anomaly
		h = g.uniform(0, 7)
	case r < 0.85:
		h = min(max(14+g.rng.NormFloat64()*3.5, 7), 23.999)
	default:
		h = g.uniform(7, 24)
	}
	return micro(g.day0.AddDate(0, 0, d).Add(time.Duration(h * float64(time.Hour))))
}

func (g *gen) inWindow(t time.Time) bool { return !t.Before(g.start) && t.Before(g.end) }

func (g *gen) push(e event) {
	if !g.inWindow(e.at) {
		return
	}
	e.seq = g.seq
	g.seq++
	g.events = append(g.events, e)
}

func (g *gen) pickPersona() *persona {
	r := g.rng.Float64()
	for i := range personas {
		if r < personas[i].share {
			return &personas[i]
		}
		r -= personas[i].share
	}
	return &personas[0]
}

// people creates the admin, the users and their accounts, and each
// account's opening top-up.
func (g *gen) people() {
	span := g.end.Sub(g.start)
	g.plan.AdminID = g.uuid()
	admin := User{ID: g.plan.AdminID, Name: "Synthetic Operator", Email: "operator@" + EmailDomain,
		Role: "ADMIN", Persona: "operator", CreatedAt: micro(g.start)}
	g.fillToken(&admin)
	g.plan.Users = append(g.plan.Users, admin)

	for i := range g.cfg.Users {
		p := g.pickPersona()
		// A founding cohort joins on day one; the rest over the first 70%.
		var join time.Time
		if g.rng.Float64() < 0.4 {
			join = g.start.Add(g.dur(0, min(24*time.Hour, span/4)))
		} else {
			join = g.start.Add(g.dur(0, time.Duration(float64(span)*0.7)))
		}
		u := User{ID: g.uuid(), Name: fmt.Sprintf("Synthetic %s %04d", strings.ToUpper(p.name[:1])+p.name[1:], i+1),
			Email: fmt.Sprintf("user%05d@%s", i+1, EmailDomain), Role: "USER", Persona: p.name, CreatedAt: micro(join)}
		g.fillToken(&u)
		g.plan.Users = append(g.plan.Users, u)
		n := 1
		if g.rng.Float64() < 0.08 {
			n = 2
		}
		opened := join
		for range n {
			opened = opened.Add(g.dur(time.Minute, 10*time.Minute))
			if opened.Add(2 * time.Hour).After(g.end) {
				break // too close to the end to open and fund an account
			}
			g.newAccount(len(g.plan.Users)-1, p, opened)
			opened = opened.Add(g.dur(time.Hour, 72*time.Hour)) // a second account comes later
		}
	}
	for _, a := range g.accts {
		g.byElig = append(g.byElig, a.idx)
	}
	slices.SortStableFunc(g.byElig, func(x, y int) int { return g.accts[x].eligible.Compare(g.accts[y].eligible) })
}

func (g *gen) fillToken(u *User) {
	for i := range 4 {
		v := g.rng.Uint64()
		for j := range 8 {
			u.TokenHash[i*8+j] = byte(v >> (8 * j))
		}
	}
}

func (g *gen) newAccount(user int, p *persona, created time.Time) {
	a := &acct{idx: len(g.accts), id: g.uuid(), user: user, p: p, created: micro(created), status: "ACTIVE"}
	a.typical = (p.typLo + g.rng.Int64N(p.typHi-p.typLo+1)) * money.MinorUnitsPerMajor
	a.updated = a.created
	first := a.created.Add(g.dur(time.Minute, time.Hour))
	a.eligible = micro(first.Add(time.Minute))
	g.accts = append(g.accts, a)
	g.push(event{at: micro(first), kind: evTopUp, from: -1, to: a.idx,
		amount: clampAmount(int64(float64(a.typical) * g.uniform(15, 40)))})
}

// dayOf is the IST day index of t, counted from day0.
func (g *gen) dayOf(t time.Time) int { return int(t.Sub(g.day0) / (24 * time.Hour)) }

// routine schedules everyday activity: transfers, salaries and top-ups.
func (g *gen) routine() {
	days := g.dayOf(g.end) + 1
	for _, a := range g.accts {
		first := g.dayOf(a.eligible)
		for d := first; d < days; d++ {
			rate := a.p.rate * (1 + 0.15*math.Sin(2*math.Pi*float64(d)/7)) // a weekly rhythm
			for range g.poisson(rate) {
				at := g.dayTime(d)
				e := event{at: at, kind: evTransfer, from: a.idx, to: -1, amount: g.amount(a.typical, 1)}
				if g.rng.Float64() < sweepShare {
					e.amountFn = func(bal int64) int64 { return bal } // send everything: exactly the balance
				}
				if at.After(a.eligible) {
					g.push(e)
				}
			}
			if a.p.salary && d > first && (d-first)%30 == 0 {
				at := micro(g.day0.AddDate(0, 0, d).Add(10*time.Hour + g.dur(-time.Hour, time.Hour)))
				g.push(event{at: at, kind: evTopUp, from: -1, to: a.idx,
					amount: clampAmount(int64(float64(a.typical) * g.uniform(25, 40)))})
			}
			if g.rng.Float64() < topUpChance {
				at := g.dayTime(d)
				amount := clampAmount(int64(float64(a.typical) * g.uniform(5, 20)))
				if at.After(a.eligible) {
					g.push(event{at: at, kind: evTopUp, from: -1, to: a.idx, amount: amount})
				}
			}
		}
	}
}

// anomalyCandidate picks a distinct, not yet anomalous accounts of the given
// personas, eligible at least a week before the second half of the window,
// with a time T for the anomaly.
func (g *gen) anomalyCandidate(personaNames ...string) (*acct, time.Time, bool) {
	half := g.start.Add(g.end.Sub(g.start) / 2)
	var pool []*acct
	for _, a := range g.accts {
		if !a.anomalous && slices.Contains(personaNames, a.p.name) {
			pool = append(pool, a)
		}
	}
	for range 50 {
		if len(pool) == 0 {
			return nil, time.Time{}, false
		}
		a := pool[g.rng.IntN(len(pool))]
		lo := a.eligible.Add(7 * 24 * time.Hour)
		if lo.Before(half) {
			lo = half
		}
		hi := g.end.Add(-24 * time.Hour)
		if !lo.Before(hi) {
			continue
		}
		at := g.dayTime(g.dayOf(lo.Add(g.dur(0, hi.Sub(lo)))))
		if at.Before(lo) || !at.Before(hi) {
			continue
		}
		a.anomalous = true
		return a, at, true
	}
	return nil, time.Time{}, false
}

func (g *gen) anomalies() {
	n := max(1, len(g.accts)/anomalyEvery)
	for range n {
		if a, at, ok := g.anomalyCandidate("regular", "salaried"); ok { // large_amount
			amt := clampAmount(int64(float64(a.typical) * g.uniform(20, 50)))
			g.push(event{at: micro(at.Add(-g.dur(24*time.Hour, 72*time.Hour))), kind: evTopUp, from: -1, to: a.idx, amount: clampAmount(amt + amt/10)})
			g.push(event{at: at, kind: evTransfer, from: a.idx, to: -1, amount: amt, newPeer: true, label: KindLargeAmount, labelAcc: a.idx})
		}
		if a, at, ok := g.anomalyCandidate("regular", "salaried"); ok { // burst
			k := 15 + g.rng.IntN(16)
			g.push(event{at: micro(at.Add(-24 * time.Hour)), kind: evTopUp, from: -1, to: a.idx, amount: clampAmount(a.typical * int64(k))})
			for range k {
				g.push(event{at: micro(at.Add(g.dur(0, 10*time.Minute))), kind: evTransfer, from: a.idx, to: -1,
					amount: g.amount(a.typical, 0.5), newPeer: true, label: KindBurst, labelAcc: a.idx})
			}
		}
		if a, at, ok := g.anomalyCandidate("dormant", "regular"); ok { // rapid_drain
			for range 3 + g.rng.IntN(4) {
				g.push(event{at: micro(at.Add(-g.dur(10*time.Minute, 3*time.Hour))), kind: evTransfer, from: -1, to: a.idx,
					amountFn: func(bal int64) int64 { return bal / 3 }, label: KindRapidDrain, labelAcc: a.idx})
			}
			share := g.uniform(0.90, 0.98)
			g.push(event{at: micro(at.Add(g.dur(10*time.Minute, time.Hour))), kind: evTransfer, from: a.idx, to: -1, newPeer: true,
				amountFn: func(bal int64) int64 { return int64(float64(bal)*share) / 100 * 100 }, label: KindRapidDrain, labelAcc: a.idx})
		}
		if a, at, ok := g.anomalyCandidate("regular", "salaried"); ok { // odd_hour
			night := g.day0.AddDate(0, 0, g.dayOf(at))
			for range 3 + g.rng.IntN(4) {
				t := micro(night.Add(g.dur(time.Hour, 4*time.Hour-time.Microsecond)))
				g.push(event{at: t, kind: evTransfer, from: a.idx, to: -1, amount: g.amount(a.typical, 2.5), label: KindOddHour, labelAcc: a.idx})
			}
		}
		if a, at, ok := g.anomalyCandidate("regular", "salaried"); ok { // failure_storm
			for range 8 + g.rng.IntN(8) {
				extra := int64(float64(a.typical) * g.uniform(1, 4))
				g.push(event{at: micro(at.Add(g.dur(0, 10*time.Minute))), kind: evTransfer, from: a.idx, to: -1,
					amountFn: func(bal int64) int64 { return bal + extra }, label: KindFailureStorm, labelAcc: a.idx})
			}
		}
	}
}

// freezes freezes a few ordinary accounts at some point after their first
// week. Frozen accounts keep trying to pay now and then, and others still
// try to pay them: both fail with ACCOUNT_INACTIVE.
func (g *gen) freezes() {
	for _, a := range g.accts {
		if a.anomalous || g.rng.Float64() >= freezeShare {
			continue
		}
		lo := a.eligible.Add(7 * 24 * time.Hour)
		if !lo.Before(g.end) {
			continue
		}
		at := micro(lo.Add(g.dur(0, g.end.Sub(lo)-time.Microsecond)))
		g.push(event{at: at, kind: evFreeze, from: a.idx, to: a.idx})
		for d := g.dayOf(at); d <= g.dayOf(g.end); d++ {
			for range g.poisson(a.p.rate * frozenRetry) {
				if t := g.dayTime(d); t.After(at) {
					g.push(event{at: t, kind: evTransfer, from: a.idx, to: -1, amount: g.amount(a.typical, 1)})
				}
			}
		}
	}
}

// pick chooses a counterparty for a, among accounts eligible so far:
// usually a known contact, otherwise someone new, weighted towards
// popular (merchant) accounts.
func (g *gen) pick(a *acct, newPeer bool) int {
	if a != nil && !newPeer && len(a.contacts) > 0 && g.rng.Float64() < a.p.contactBias {
		return a.contacts[g.rng.IntN(len(a.contacts))]
	}
	if len(g.eligible) == 0 {
		return -1
	}
	for range 200 {
		c := g.eligible[g.rng.IntN(len(g.eligible))]
		if a != nil && (c == a.idx || (newPeer && a.paid[c])) {
			continue
		}
		if g.rng.Float64()*12 < g.accts[c].p.recvWeight {
			return c
		}
	}
	return -1
}

func (g *gen) payment(t payments.Type, from UUID, to UUID, amount int64, by UUID, at time.Time, reason string) Payment {
	g.reqN++
	p := Payment{ID: g.uuid(), Type: t, SenderID: from, ReceiverID: to, Amount: amount, Status: "SUCCESS",
		InitiatedBy: by, RequestID: fmt.Sprintf("syn_%d_%07d", g.cfg.Seed, g.reqN), CreatedAt: at}
	if reason != "" {
		p.Status, p.FailureReason = "FAILED", reason
	}
	return p
}

// process applies the events in time order with the payment rules.
func (g *gen) process() {
	slices.SortStableFunc(g.events, func(x, y event) int {
		if c := x.at.Compare(y.at); c != 0 {
			return c
		}
		return x.seq - y.seq
	})
	next := 0
	for _, e := range g.events {
		for next < len(g.byElig) && !g.accts[g.byElig[next]].eligible.After(e.at) {
			g.eligible = append(g.eligible, g.byElig[next])
			next++
		}
		switch e.kind {
		case evFreeze:
			a := g.accts[e.from]
			a.status, a.updated = "FROZEN", e.at
			g.plan.StatusChanges = append(g.plan.StatusChanges,
				StatusChange{AccountID: a.id, Status: "FROZEN", At: e.at, BeforePayment: len(g.plan.Payments)})
		case evTopUp:
			r := g.accts[e.to]
			reason := ""
			if r.status != "ACTIVE" {
				reason = payments.ReasonAccountInactive
			} else {
				r.balance += e.amount
				r.updated = e.at
				g.plan.TreasuryDelta -= e.amount
			}
			g.plan.Payments = append(g.plan.Payments, g.payment(payments.TopUp, UUID{}, r.id, e.amount, g.plan.AdminID, e.at, reason))
		case evTransfer:
			g.transfer(e)
		}
	}
	for _, a := range g.accts {
		g.plan.Accounts = append(g.plan.Accounts, Account{ID: a.id, UserID: g.plan.Users[a.user].ID,
			Status: a.status, Balance: a.balance, CreatedAt: a.created, UpdatedAt: a.updated})
	}
}

func (g *gen) transfer(e event) {
	from, to := e.from, e.to
	if from < 0 {
		from = g.pick(g.accts[to], true)
	}
	if from < 0 {
		return
	}
	s := g.accts[from]
	if to < 0 {
		to = g.pick(s, e.newPeer)
	}
	if to < 0 || to == from {
		return
	}
	r := g.accts[to]
	amount := e.amount
	if e.amountFn != nil {
		amount = clampAmount(e.amountFn(s.balance))
	}
	// The order of the rules matches package payments.
	reason := ""
	switch {
	case s.status != "ACTIVE" || r.status != "ACTIVE":
		reason = payments.ReasonAccountInactive
	case s.balance < amount:
		reason = payments.ReasonInsufficientFunds
	default:
		s.balance -= amount
		r.balance += amount
		s.updated, r.updated = e.at, e.at
		if !slices.Contains(s.contacts, to) && len(s.contacts) < maxContacts {
			s.contacts = append(s.contacts, to)
		}
		if s.paid == nil {
			s.paid = map[int]bool{}
		}
		s.paid[to] = true
	}
	p := g.payment(payments.Transfer, s.id, r.id, amount, g.plan.Users[s.user].ID, e.at, reason)
	g.plan.Payments = append(g.plan.Payments, p)
	if e.label != "" {
		g.plan.Labels = append(g.plan.Labels, Label{PaymentID: p.ID, AccountID: g.accts[e.labelAcc].id, Kind: e.label, At: e.at})
	}
}
