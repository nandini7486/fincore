// Command api is the FinCore HTTP API server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/httpapi"
	"github.com/nandini7486/fincore/backend/internal/notifications"
	"github.com/nandini7486/fincore/backend/internal/platform/config"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
	"github.com/nandini7486/fincore/backend/internal/platform/metrics"
	"github.com/nandini7486/fincore/backend/internal/ratelimit"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

func main() {
	// "api healthcheck [url]" is for container HEALTHCHECKs: the image is
	// distroless (no shell, no curl), so the binary does the HTTP check.
	// Without a URL it asks this API's /readyz; the worker container passes
	// its metrics URL instead.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		target := readyzURL(os.Getenv("HTTP_ADDR"))
		if len(os.Args) > 2 {
			target = os.Args[2]
		}
		if err := healthcheck(target); err != nil {
			fmt.Fprintln(os.Stderr, "healthcheck:", err)
			os.Exit(1)
		}
		return
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("api exited with error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()

	reg := metrics.NewRegistry("api")
	metrics.RegisterPool(reg, pool)
	stopMetrics, err := metrics.Serve(cfg.MetricsListenAddr(":9090"), reg)
	if err != nil {
		return fmt.Errorf("metrics listener: %w", err)
	}
	// Runs after srv.Shutdown: metrics stay scrapeable while draining.
	defer stopMetrics()

	// Password login needs a signing key; without one only API tokens work.
	var signer *auth.Signer
	if cfg.JWTSigningKey != "" {
		if signer, err = auth.NewSigner(cfg.JWTSigningKey); err != nil {
			return fmt.Errorf("JWT_SIGNING_KEY: %w", err)
		}
		slog.Info("password login enabled", "jwt_key_id", signer.KeyID())
	} else {
		slog.Warn("JWT_SIGNING_KEY not set: password login disabled; API tokens still work")
	}

	httpx.SetTrustedProxies(cfg.TrustedProxies)
	if len(cfg.TrustedProxies) > 0 {
		slog.Info("client address taken from X-Real-IP for trusted proxies", "trusted_proxies", cfg.TrustedProxies)
	}

	// Live notifications: one LISTEN connection wakes the streams.
	hubCtx, stopHub := context.WithCancel(context.Background())
	defer stopHub()
	hub := notifications.NewHub()
	go hub.Run(hubCtx, func(ctx context.Context) (*pgx.Conn, error) {
		return pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	})

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpapi.NewRouter(httpapi.Deps{DB: pool, Metrics: metrics.NewHTTP(reg), Limits: limits(cfg.RateLimit),
			Signer: signer, Stream: httpapi.DefaultStreamConfig(hub), WebhookDevHosts: webhooks.ParseDevHosts(cfg.WebhookDevHosts)}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Streams never finish on their own: end them when shutdown starts, so
	// Shutdown can wait for ordinary requests.
	srv.RegisterOnShutdown(stopHub)

	errCh := make(chan error, 1)
	go func() {
		slog.Info("api listening", "addr", cfg.HTTPAddr, "version", metrics.Version, "rate_limits", cfg.RateLimit)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	// Graceful shutdown: stop accepting, let in-flight requests (and their
	// transactions) finish, then the deferred pool.Close runs.
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// limits builds the API's rate limiters from configuration.
func limits(c config.RateLimitConfig) httpapi.Limits {
	return httpapi.Limits{
		AuthFailures:    ratelimit.New(c.AuthFailuresPerMin/60, c.AuthFailuresBurst, c.MaxKeys),
		PerUser:         ratelimit.New(c.UserPerSec, c.UserBurst, c.MaxKeys),
		MoneyWrites:     ratelimit.New(c.MoneyPerSec, c.MoneyBurst, c.MaxKeys),
		LoginPerAccount: ratelimit.New(c.LoginPerMin/60, c.LoginBurst, c.MaxKeys),
		LoginPerIP:      ratelimit.New(c.LoginIPPerMin/60, c.LoginIPBurst, c.MaxKeys),
	}
}

// readyzURL is the local /readyz URL for an HTTP_ADDR such as ":8080".
func readyzURL(addr string) string {
	if addr == "" {
		addr = ":8080"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	return "http://" + addr + "/readyz"
}

// healthcheck fails unless GET url returns 200.
func healthcheck(url string) error {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %d", url, resp.StatusCode)
	}
	return nil
}
