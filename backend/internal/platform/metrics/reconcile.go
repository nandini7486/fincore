package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Reconcile exposes the result of the worker's periodic reconciliation, so
// "the books do not balance" is an alert, not something found by hand.
type Reconcile struct {
	ok          prometheus.Gauge
	problems    *prometheus.GaugeVec
	ledgerSum   prometheus.Gauge
	lastRun     prometheus.Gauge
	lastSuccess prometheus.Gauge
	duration    prometheus.Gauge
	errors      prometheus.Counter
}

// NewReconcile registers the reconciliation metrics on reg.
func NewReconcile(reg prometheus.Registerer) *Reconcile {
	r := &Reconcile{
		ok: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "fincore_reconcile_ok",
			Help: "1 if the last completed reconciliation found the books balanced, 0 if it found problems.",
		}),
		problems: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "fincore_reconcile_problems",
			Help: "Problems found by the last completed reconciliation, by kind.",
		}, []string{"kind"}),
		ledgerSum: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "fincore_reconcile_ledger_sum_minor",
			Help: "Sum of all ledger entries (credits minus debits) in minor units; must be 0.",
		}),
		lastRun: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "fincore_reconcile_last_run_timestamp_seconds",
			Help: "Unix time the last reconciliation attempt finished (success or not).",
		}),
		lastSuccess: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "fincore_reconcile_last_success_timestamp_seconds",
			Help: "Unix time of the last reconciliation that completed (balanced or not). Stale means reconciliation is not running.",
		}),
		duration: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "fincore_reconcile_duration_seconds",
			Help: "Duration of the last reconciliation attempt.",
		}),
		errors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "fincore_reconcile_errors_total",
			Help: "Reconciliation attempts that could not complete (database errors).",
		}),
	}
	reg.MustRegister(r.ok, r.problems, r.ledgerSum, r.lastRun, r.lastSuccess, r.duration, r.errors)
	return r
}

// Observe records one reconciliation attempt. When err is not nil the
// previous result is kept (an outage is not evidence that the books are
// wrong) and the errors counter rises; staleness alerts on lastSuccess.
func (r *Reconcile) Observe(ok bool, accountMismatches, paymentProblems, ledgerSum int64, err error, took time.Duration, now time.Time) {
	r.lastRun.Set(float64(now.Unix()))
	r.duration.Set(took.Seconds())
	if err != nil {
		r.errors.Inc()
		return
	}
	if ok {
		r.ok.Set(1)
	} else {
		r.ok.Set(0)
	}
	r.problems.WithLabelValues("account_mismatch").Set(float64(accountMismatches))
	r.problems.WithLabelValues("payment").Set(float64(paymentProblems))
	r.ledgerSum.Set(float64(ledgerSum))
	r.lastSuccess.Set(float64(now.Unix()))
}
