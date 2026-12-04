package config

import (
	"strings"
	"testing"
	"time"
)

func TestMetricsListenAddr(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"", ":9090"}, // unset: the binary's default
		{"off", ""},   // disabled
		{"127.0.0.1:9999", "127.0.0.1:9999"},
	} {
		t.Setenv("DATABASE_URL", "postgres://x")
		t.Setenv("METRICS_ADDR", tc.env)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.MetricsListenAddr(":9090"); got != tc.want {
			t.Errorf("METRICS_ADDR=%q: got %q, want %q", tc.env, got, tc.want)
		}
	}
}

func TestRateLimitConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := RateLimitConfig{AuthFailuresPerMin: 10, AuthFailuresBurst: 20, UserPerSec: 50, UserBurst: 100, MoneyPerSec: 10, MoneyBurst: 20, LoginPerMin: 1, LoginBurst: 10, LoginIPPerMin: 30, LoginIPBurst: 30, MaxKeys: 100_000}
	if cfg.RateLimit != want {
		t.Fatalf("defaults = %+v, want %+v", cfg.RateLimit, want)
	}

	t.Setenv("RATE_LIMIT_USER_PER_SEC", "0") // disables
	t.Setenv("RATE_LIMIT_MONEY_PER_SEC", "2.5")
	t.Setenv("RATE_LIMIT_MAX_KEYS", "500")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RateLimit.UserPerSec != 0 || cfg.RateLimit.MoneyPerSec != 2.5 || cfg.RateLimit.MaxKeys != 500 {
		t.Fatalf("overrides not applied: %+v", cfg.RateLimit)
	}

	for key, bad := range map[string]string{
		"RATE_LIMIT_USER_PER_SEC":              "-1",
		"RATE_LIMIT_MONEY_PER_SEC":             "NaN",
		"RATE_LIMIT_AUTH_FAILURES_PER_MIN":     "fast",
		"RATE_LIMIT_USER_BURST":                "1.5",
		"RATE_LIMIT_MAX_KEYS":                  "0",
		"RATE_LIMIT_LOGIN_PER_ACCOUNT_PER_MIN": "-0.5",
		"RATE_LIMIT_LOGIN_PER_ACCOUNT_BURST":   "ten",
		"RATE_LIMIT_LOGIN_PER_IP_PER_MIN":      "-3",
		"RATE_LIMIT_LOGIN_PER_IP_BURST":        "lots",
	} {
		t.Run(key+"="+bad, func(t *testing.T) {
			t.Setenv(key, bad)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q accepted", key, bad)
			}
		})
	}
}

func TestReconcileInterval(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	for env, want := range map[string]time.Duration{"": 5 * time.Minute, "off": 0, "30s": 30 * time.Second} {
		t.Setenv("RECONCILE_INTERVAL", env)
		cfg, err := Load()
		if err != nil || cfg.ReconcileInterval != want {
			t.Errorf("RECONCILE_INTERVAL=%q: %v %v, want %v", env, cfg.ReconcileInterval, err, want)
		}
	}
	for _, bad := range []string{"0s", "-1m", "soon"} {
		t.Setenv("RECONCILE_INTERVAL", bad)
		if _, err := Load(); err == nil {
			t.Errorf("RECONCILE_INTERVAL=%q accepted", bad)
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("TRUSTED_PROXIES", " 172.30.57.10/32, 10.0.0.0/8 ")
	cfg, err := Load()
	if err != nil || len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0].String() != "172.30.57.10/32" {
		t.Fatalf("TrustedProxies = %v, %v", cfg.TrustedProxies, err)
	}
	for _, bad := range []string{"172.30.57.10", "nginx", "10.0.0.0/33"} {
		t.Setenv("TRUSTED_PROXIES", bad)
		if _, err := Load(); err == nil {
			t.Errorf("TRUSTED_PROXIES=%q accepted (must be CIDRs)", bad)
		}
	}
	t.Setenv("TRUSTED_PROXIES", "")
	if cfg, err := Load(); err != nil || len(cfg.TrustedProxies) != 0 {
		t.Fatalf("unset: %v %v, want no trusted proxy", cfg.TrustedProxies, err)
	}
}

func TestWebhookConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := Load()
	if err != nil || cfg.WebhookSenders != 4 || cfg.WebhookDevHosts != "" {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
	t.Setenv("WEBHOOK_SENDERS", "0")
	if _, err := Load(); err == nil {
		t.Fatal("WEBHOOK_SENDERS=0 accepted")
	}
	t.Setenv("WEBHOOK_SENDERS", "8")
	t.Setenv("WEBHOOK_DEV_HOSTS", "webhook-sink")
	if cfg, err = Load(); err != nil || cfg.WebhookSenders != 8 || cfg.WebhookDevHosts != "webhook-sink" {
		t.Fatalf("set: %+v %v", cfg, err)
	}
}

func TestEmailConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := Load()
	if err != nil || cfg.SMTPAddr != "" || cfg.SMTPTLS != "starttls" || cfg.EmailSenders != 2 {
		t.Fatalf("defaults: email must be off, STARTTLS by default, 2 senders: %+v, %v", cfg, err)
	}
	t.Setenv("SMTP_ADDR", "mailpit:1025")
	t.Setenv("SMTP_FROM", "receipts@fincore.test")
	t.Setenv("SMTP_TLS", "none")
	if cfg, err = Load(); err != nil || cfg.SMTPAddr != "mailpit:1025" || cfg.SMTPTLS != "none" {
		t.Fatalf("valid settings: %+v, %v", cfg, err)
	}
	for _, bad := range []struct{ key, val string }{
		{"SMTP_ADDR", "mailpit"},                                   // no port
		{"SMTP_FROM", ""},                                          // required with SMTP_ADDR
		{"SMTP_FROM", "FinCore <receipts@fincore.test>"},           // display name: the From header adds its own
		{"SMTP_FROM", "receipts@fincore.test\r\nBcc: x@evil.test"}, // header injection
		{"SMTP_FROM", "not an address"},
		{"SMTP_FROM", "receipts\u2028@fincore.test"}, // a Unicode line separator net/mail accepts
		{"SMTP_TLS", "tls"},
		{"SMTP_TLS", ""}, // empty would be taken as the default; an explicit bad value is refused
		{"EMAIL_SENDERS", "0"},
	} {
		t.Run(bad.key+"="+bad.val, func(t *testing.T) {
			t.Setenv(bad.key, bad.val)
			if bad.key == "SMTP_TLS" && bad.val == "" {
				if cfg, err := Load(); err != nil || cfg.SMTPTLS != "starttls" {
					t.Fatalf("empty SMTP_TLS should mean starttls: %q, %v", cfg.SMTPTLS, err)
				}
				return
			}
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q accepted", bad.key, bad.val)
			}
		})
	}
}

func TestNATSConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := Load()
	if err != nil || cfg.NATSURL != "" || cfg.StreamPublishers != 2 {
		t.Fatalf("defaults: NATS must be off with 2 publishers: %+v, %v", cfg, err)
	}
	t.Setenv("NATS_URL", "nats://nats:4222")
	t.Setenv("NATS_USER", "worker")
	t.Setenv("NATS_PASSWORD", "s3cret")
	if cfg, err = Load(); err != nil || cfg.NATSURL != "nats://nats:4222" || cfg.NATSUser != "worker" {
		t.Fatalf("valid settings: %+v, %v", cfg, err)
	}
	t.Setenv("NATS_URL", "tls://nats.example:4222")
	if _, err = Load(); err != nil {
		t.Fatalf("tls:// refused: %v", err)
	}
	for _, bad := range []struct{ key, val string }{
		{"NATS_URL", "nats:4222"},                          // no scheme
		{"NATS_URL", "http://nats:4222"},                   // wrong scheme
		{"NATS_URL", "nats://nats"},                        // no port
		{"NATS_URL", "nats://worker:hunter2@nats:4222"},    // credentials in the URL
		{"NATS_URL", "nats://nats:4222/x"},                 // a path
		{"NATS_URL", "nats://nats:4222?x=1"},               // a query
		{"NATS_URL", "nats://nats:4222,nats://other:4222"}, // a list: one server only
		{"NATS_PASSWORD", ""},                              // user without password
		{"STREAM_PUBLISHERS", "0"},
	} {
		t.Run(bad.key+"="+bad.val, func(t *testing.T) {
			t.Setenv(bad.key, bad.val)
			_, err := Load()
			if err == nil {
				t.Fatalf("%s=%q accepted", bad.key, bad.val)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("the error shows the password: %v", err)
			}
		})
	}
	t.Run("password without user", func(t *testing.T) {
		t.Setenv("NATS_USER", "")
		if _, err := Load(); err == nil {
			t.Fatal("NATS_PASSWORD without NATS_USER accepted")
		}
	})
}
