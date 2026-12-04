// Command worker delivers outbox events and runs housekeeping jobs.
//
// It polls outbox_events, turning payment.succeeded and
// topup.succeeded events into in-app notifications and queued webhooks; sends
// the webhooks (ADR 0016); and periodically deletes expired idempotency
// records. Several workers can run at once: events are
// claimed with FOR UPDATE SKIP LOCKED.
//
// Usage:
//
//	DATABASE_URL=postgres://... go run ./cmd/worker
//
// Optional: WORKER_POLL_INTERVAL (default 1s), IDEMPOTENCY_CLEANUP_INTERVAL
// (default 1m), RECONCILE_INTERVAL (default 5m, "off" disables), DB_MAX_CONNS, METRICS_ADDR (default :9091, "off" disables),
// WEBHOOK_SENDERS (default 4), WEBHOOK_DEV_HOSTS (local test receivers only),
// SMTP_ADDR, SMTP_FROM, SMTP_TLS, SMTP_USERNAME, SMTP_PASSWORD, EMAIL_SENDERS
// (email, ADR 0017; off unless SMTP_ADDR is set), NATS_URL, NATS_USER,
// NATS_PASSWORD, STREAM_PUBLISHERS (payment events to NATS JetStream, ADR
// 0018; off unless NATS_URL is set).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/email"
	"github.com/nandini7486/fincore/backend/internal/idempotency"
	"github.com/nandini7486/fincore/backend/internal/notifications"
	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/platform/config"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/metrics"
	"github.com/nandini7486/fincore/backend/internal/reconcile"
	"github.com/nandini7486/fincore/backend/internal/stream"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("worker exited with error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// SIGTERM/SIGINT cancel ctx: the worker finishes the event it is
	// handling (its transaction commits or rolls back), then exits.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()

	reg := metrics.NewRegistry("worker")
	metrics.RegisterPool(reg, pool)
	om := metrics.NewOutbox(reg, pool)
	stopMetrics, err := metrics.Serve(cfg.MetricsListenAddr(":9091"), reg)
	if err != nil {
		return fmt.Errorf("metrics listener: %w", err)
	}
	defer stopMetrics()

	emailOn := cfg.SMTPAddr != ""
	streamOn := cfg.NATSURL != ""
	w := &outbox.Worker{DB: pool, Observe: om.Observe, Handlers: outbox.Combine(
		notifications.Handlers(), webhooks.Handlers(), email.Handlers(emailOn), stream.Handlers(streamOn))}
	dev := webhooks.ParseDevHosts(cfg.WebhookDevHosts)
	if len(dev) > 0 {
		slog.Warn("webhooks may reach these hosts on private addresses (development only)", "hosts", cfg.WebhookDevHosts)
	}
	sender := &webhooks.Sender{DB: pool, Client: webhooks.NewClient(dev), Observe: metrics.NewWebhooks(reg, pool).Observe}
	slog.Info("worker started", "poll_interval", cfg.WorkerPollInterval, "cleanup_interval", cfg.CleanupInterval, "version", metrics.Version)

	rm := metrics.NewReconcile(reg)

	var wg sync.WaitGroup
	if emailOn {
		if cfg.SMTPTLS == email.TLSNone {
			slog.Warn("email is sent without TLS (development only)", "smtp_addr", cfg.SMTPAddr)
		}
		mailer := &email.Sender{DB: pool, From: cfg.SMTPFrom, Observe: metrics.NewEmail(reg, pool).Observe,
			Transport: &email.SMTP{Addr: cfg.SMTPAddr, From: cfg.SMTPFrom, TLS: cfg.SMTPTLS, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword}}
		wg.Add(1)
		go func() {
			defer wg.Done()
			mailer.Run(ctx, cfg.EmailSenders, cfg.WorkerPollInterval)
		}()
	} else {
		slog.Info("email is off (SMTP_ADDR is not set)")
	}
	if streamOn {
		bus, err := stream.Connect(cfg.NATSURL, cfg.NATSUser, cfg.NATSPassword)
		if err != nil {
			return err
		}
		defer bus.Close()
		pub := &stream.Publisher{DB: pool, Bus: bus, Observe: metrics.NewStream(reg, pool, bus.Connected).Observe}
		slog.Info("publishing payment events to NATS", "nats_url", cfg.NATSURL, "stream", stream.StreamName)
		wg.Go(func() { bus.Prepare(ctx) })
		wg.Go(func() { pub.Run(ctx, cfg.StreamPublishers, cfg.WorkerPollInterval) })
	} else {
		slog.Info("publishing to NATS is off (NATS_URL is not set)")
	}
	wg.Add(4)
	go func() {
		defer wg.Done()
		sender.Run(ctx, cfg.WebhookSenders, cfg.WorkerPollInterval)
	}()
	go func() {
		defer wg.Done()
		w.Run(ctx, cfg.WorkerPollInterval)
	}()
	go func() {
		defer wg.Done()
		cleanupLoop(ctx, pool, cfg.CleanupInterval)
	}()
	go func() {
		defer wg.Done()
		reconcileLoop(ctx, pool, cfg.ReconcileInterval, rm)
	}()
	wg.Wait()
	slog.Info("worker stopped")
	return nil
}

// reconcileLoop checks that the books balance every interval and exports the
// result (fincore_reconcile_*), so an imbalance raises an alert. 0 disables.
func reconcileLoop(ctx context.Context, pool *pgxpool.Pool, every time.Duration, m *metrics.Reconcile) {
	if every <= 0 {
		slog.Info("periodic reconciliation disabled")
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		start := time.Now()
		rep, err := reconcile.Run(ctx, pool)
		if ctx.Err() != nil {
			return
		}
		m.Observe(rep.OK(), rep.AccountMismatchCount, rep.PaymentProblemCount, rep.LedgerSum, err, time.Since(start), time.Now())
		switch {
		case err != nil:
			slog.Error("reconciliation failed to run", "err", err)
		case !rep.OK():
			slog.Error("RECONCILIATION FOUND PROBLEMS", "ledger_sum_minor", rep.LedgerSum,
				"account_mismatches", rep.AccountMismatchCount, "payment_problems", rep.PaymentProblemCount)
		default:
			slog.Info("books balance", "accounts", rep.AccountsChecked, "payments", rep.PaymentsChecked, "took", time.Since(start))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func cleanupLoop(ctx context.Context, pool *pgxpool.Pool, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		n, err := idempotency.DeleteExpired(ctx, pool)
		switch {
		case err != nil && ctx.Err() == nil:
			slog.Error("idempotency cleanup failed", "err", err, "deleted", n)
		case n > 0:
			slog.Info("deleted expired idempotency records", "deleted", n)
		}
		// Expired refresh tokens are kept 7 days so a late reuse is still
		// recognised as a reuse, then removed.
		r, err := auth.DeleteExpiredRefreshTokens(ctx, pool, 7*24*time.Hour)
		switch {
		case err != nil && ctx.Err() == nil:
			slog.Error("refresh token cleanup failed", "err", err)
		case r > 0:
			slog.Info("deleted expired refresh tokens", "deleted", r)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
