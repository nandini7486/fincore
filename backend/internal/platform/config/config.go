// Package config loads process configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	HTTPAddr        string
	DatabaseURL     string
	DBMaxConns      int32
	ShutdownTimeout time.Duration

	// metricsAddr is METRICS_ADDR as given; see MetricsListenAddr.
	metricsAddr string

	// Rate limits (ADR 0006). A rate or burst of 0 disables that limit.
	RateLimit RateLimitConfig

	// JWTSigningKey is the base64 Ed25519 seed for access tokens
	// (JWT_SIGNING_KEY, ADR 0007). Empty disables password login.
	JWTSigningKey string
	// TrustedProxies (TRUSTED_PROXIES, comma-separated CIDRs) may report
	// the client address in X-Real-IP, e.g. the dashboard's nginx.
	TrustedProxies []netip.Prefix

	// Worker settings (cmd/worker).
	WorkerPollInterval time.Duration // how often to look for outbox events
	CleanupInterval    time.Duration // how often to delete expired idempotency keys
	// ReconcileInterval is how often the worker reconciles the books and
	// exports the result as metrics (RECONCILE_INTERVAL; "off" disables).
	ReconcileInterval time.Duration

	// WebhookDevHosts (WEBHOOK_DEV_HOSTS, comma-separated host names) may
	// receive webhooks over http on a private address: a local test
	// receiver only (ADR 0016). Empty in production.
	WebhookDevHosts string
	// WebhookSenders is how many deliveries one worker sends at once
	// (WEBHOOK_SENDERS, default 4).
	WebhookSenders int

	// Email (ADR 0017). SMTPAddr (SMTP_ADDR, host:port) empty turns email
	// off. SMTPFrom (SMTP_FROM) is required with it.
	SMTPAddr, SMTPFrom string
	// SMTPTLS (SMTP_TLS): "starttls" (default, required) or "none" (Mailpit
	// on a private network only).
	SMTPTLS                    string
	SMTPUsername, SMTPPassword string
	// EmailSenders is how many messages one worker sends at once
	// (EMAIL_SENDERS, default 2).
	EmailSenders int

	// NATS (ADR 0018). NATSURL (NATS_URL, nats://host:port) empty turns
	// publishing payment events off. Credentials come from NATS_USER and
	// NATS_PASSWORD, never the URL, so they cannot end up in a log.
	NATSURL, NATSUser, NATSPassword string
	// StreamPublishers is how many events one worker publishes at once
	// (STREAM_PUBLISHERS, default 2).
	StreamPublishers int
}

// RateLimitConfig holds the API's rate limits.
type RateLimitConfig struct {
	AuthFailuresPerMin float64 // failed authentications per client IP per minute
	AuthFailuresBurst  int
	UserPerSec         float64 // authenticated requests per user per second
	UserBurst          int
	MoneyPerSec        float64 // payments + top-ups per user per second
	MoneyBurst         int
	LoginPerMin        float64 // password attempts per account per minute (any IP)
	LoginBurst         int
	LoginIPPerMin      float64 // password attempts per client IP per minute, checked before hashing
	LoginIPBurst       int
	MaxKeys            int // buckets kept per limiter (memory bound)
}

// Load reads configuration from the environment. DATABASE_URL is required.
func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:        getenv("HTTP_ADDR", ":8080"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		DBMaxConns:      10,
		ShutdownTimeout: 10 * time.Second,
		metricsAddr:     os.Getenv("METRICS_ADDR"),
		JWTSigningKey:   os.Getenv("JWT_SIGNING_KEY"),

		WorkerPollInterval: time.Second,
		CleanupInterval:    time.Minute,
		ReconcileInterval:  5 * time.Minute,
		WebhookDevHosts:    os.Getenv("WEBHOOK_DEV_HOSTS"),
		WebhookSenders:     4,
		SMTPAddr:           strings.TrimSpace(os.Getenv("SMTP_ADDR")),
		SMTPFrom:           strings.TrimSpace(os.Getenv("SMTP_FROM")),
		SMTPTLS:            getenv("SMTP_TLS", "starttls"),
		SMTPUsername:       os.Getenv("SMTP_USERNAME"),
		SMTPPassword:       os.Getenv("SMTP_PASSWORD"),
		EmailSenders:       2,
		NATSURL:            strings.TrimSpace(os.Getenv("NATS_URL")),
		NATSUser:           os.Getenv("NATS_USER"),
		NATSPassword:       os.Getenv("NATS_PASSWORD"),
		StreamPublishers:   2,

		RateLimit: RateLimitConfig{
			AuthFailuresPerMin: 10, AuthFailuresBurst: 20,
			UserPerSec: 50, UserBurst: 100,
			MoneyPerSec: 10, MoneyBurst: 20,
			LoginPerMin: 1, LoginBurst: 10,
			LoginIPPerMin: 30, LoginIPBurst: 30,
			MaxKeys: 100_000,
		},
	}
	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	if v := os.Getenv("DB_MAX_CONNS"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 1 {
			return Config{}, fmt.Errorf("DB_MAX_CONNS must be a positive integer, got %q", v)
		}
		cfg.DBMaxConns = int32(n)
	}
	if os.Getenv("RECONCILE_INTERVAL") == "off" {
		cfg.ReconcileInterval = 0
	}
	for _, d := range []struct {
		key string
		dst *time.Duration
	}{
		{"RECONCILE_INTERVAL", &cfg.ReconcileInterval},
		{"WORKER_POLL_INTERVAL", &cfg.WorkerPollInterval},
		{"IDEMPOTENCY_CLEANUP_INTERVAL", &cfg.CleanupInterval},
	} {
		if v := os.Getenv(d.key); v != "" && v != "off" {
			dur, err := time.ParseDuration(v)
			if err != nil || dur <= 0 {
				return Config{}, fmt.Errorf("%s must be a positive duration such as 1s or 500ms, got %q", d.key, v)
			}
			*d.dst = dur
		}
	}
	for _, f := range []struct {
		key string
		dst *float64
	}{
		{"RATE_LIMIT_AUTH_FAILURES_PER_MIN", &cfg.RateLimit.AuthFailuresPerMin},
		{"RATE_LIMIT_USER_PER_SEC", &cfg.RateLimit.UserPerSec},
		{"RATE_LIMIT_MONEY_PER_SEC", &cfg.RateLimit.MoneyPerSec},
		{"RATE_LIMIT_LOGIN_PER_ACCOUNT_PER_MIN", &cfg.RateLimit.LoginPerMin},
		{"RATE_LIMIT_LOGIN_PER_IP_PER_MIN", &cfg.RateLimit.LoginIPPerMin},
	} {
		if v := os.Getenv(f.key); v != "" {
			x, err := strconv.ParseFloat(v, 64)
			if err != nil || x < 0 || math.IsNaN(x) || math.IsInf(x, 0) {
				return Config{}, fmt.Errorf("%s must be a number >= 0 (0 disables), got %q", f.key, v)
			}
			*f.dst = x
		}
	}
	for _, f := range []struct {
		key string
		dst *int
		min int
	}{
		{"RATE_LIMIT_AUTH_FAILURES_BURST", &cfg.RateLimit.AuthFailuresBurst, 0},
		{"RATE_LIMIT_USER_BURST", &cfg.RateLimit.UserBurst, 0},
		{"RATE_LIMIT_MONEY_BURST", &cfg.RateLimit.MoneyBurst, 0},
		{"RATE_LIMIT_LOGIN_PER_ACCOUNT_BURST", &cfg.RateLimit.LoginBurst, 0},
		{"RATE_LIMIT_LOGIN_PER_IP_BURST", &cfg.RateLimit.LoginIPBurst, 0},
		{"RATE_LIMIT_MAX_KEYS", &cfg.RateLimit.MaxKeys, 1},
		{"WEBHOOK_SENDERS", &cfg.WebhookSenders, 1},
		{"EMAIL_SENDERS", &cfg.EmailSenders, 1},
		{"STREAM_PUBLISHERS", &cfg.StreamPublishers, 1},
	} {
		if v := os.Getenv(f.key); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < f.min {
				return Config{}, fmt.Errorf("%s must be a whole number >= %d, got %q", f.key, f.min, v)
			}
			*f.dst = n
		}
	}
	if cfg.SMTPAddr != "" {
		if _, port, err := net.SplitHostPort(cfg.SMTPAddr); err != nil || port == "" {
			return Config{}, fmt.Errorf("SMTP_ADDR must be host:port such as mailpit:1025, got %q", cfg.SMTPAddr)
		}
		if a, err := mail.ParseAddress(cfg.SMTPFrom); err != nil || a.Name != "" || a.Address != cfg.SMTPFrom ||
			strings.ContainsFunc(cfg.SMTPFrom, func(r rune) bool { return r < '!' || r > '~' }) {
			return Config{}, fmt.Errorf("SMTP_FROM must be a plain address such as receipts@fincore.example, got %q", cfg.SMTPFrom)
		}
		if cfg.SMTPTLS != "starttls" && cfg.SMTPTLS != "none" {
			return Config{}, fmt.Errorf("SMTP_TLS must be starttls or none, got %q", cfg.SMTPTLS)
		}
	}
	if cfg.NATSURL != "" {
		u, err := url.Parse(cfg.NATSURL)
		if err != nil || (u.Scheme != "nats" && u.Scheme != "tls") || u.Hostname() == "" || u.Port() == "" ||
			u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return Config{}, fmt.Errorf("NATS_URL must be nats://host:port or tls://host:port without credentials, got %q", redactURL(cfg.NATSURL))
		}
		if (cfg.NATSUser == "") != (cfg.NATSPassword == "") {
			return Config{}, errors.New("NATS_USER and NATS_PASSWORD must be set together")
		}
	}
	for _, c := range strings.Split(os.Getenv("TRUSTED_PROXIES"), ",") {
		if c = strings.TrimSpace(c); c == "" {
			continue
		}
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return Config{}, fmt.Errorf("TRUSTED_PROXIES must be comma-separated CIDRs such as 172.16.0.0/12, got %q", c)
		}
		cfg.TrustedProxies = append(cfg.TrustedProxies, p.Masked())
	}
	return cfg, nil
}

// MetricsListenAddr is where the internal /metrics listener binds: def when
// METRICS_ADDR is unset, "" (disabled) when it is "off".
func (c Config) MetricsListenAddr(def string) string {
	switch c.metricsAddr {
	case "":
		return def
	case "off":
		return ""
	}
	return c.metricsAddr
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// redactURL hides a password in a URL before it goes into an error message.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(unparseable)"
	}
	return u.Redacted()
}
