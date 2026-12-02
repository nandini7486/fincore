package webhooks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

func TestIsPublic(t *testing.T) {
	for s, want := range map[string]bool{
		"8.8.8.8": true, "1.1.1.1": true, "2606:4700::1111": true, "93.184.216.34": true,
		"127.0.0.1": false, "127.255.255.254": false, "10.0.0.1": false, "172.16.0.1": false,
		"172.31.255.255": false, "192.168.0.1": false, "169.254.169.254": false, "100.64.0.1": false,
		"100.127.255.255": false, "0.0.0.0": false, "0.1.2.3": false, "255.255.255.255": false,
		"224.0.0.1": false, "240.0.0.1": false, "192.0.0.8": false, "192.0.2.1": false,
		"198.18.0.1": false, "198.51.100.1": false, "203.0.113.1": false,
		"::1": false, "::": false, "fe80::1": false, "fc00::1": false, "fd12::1": false, "ff02::1": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "::ffff:8.8.8.8": true,
		// netip's predicates unwrap IPv4-mapped addresses; prefix checks do
		// not, so these need the explicit Unmap.
		"::ffff:100.64.0.1": false, "::ffff:198.18.0.1": false, "::ffff:0.1.2.3": false, "::ffff:240.0.0.1": false,
		"64:ff9b::a00:1": false, "64:ff9b:1::1": false, "2002:a00:1::": false, "2001:db8::1": false,
		"2001:0::1": false, "100::1": false,
	} {
		if got := webhooks.IsPublic(netip.MustParseAddr(s)); got != want {
			t.Errorf("IsPublic(%s) = %v, want %v", s, got, want)
		}
	}
	if webhooks.IsPublic(netip.MustParseAddr("fe80::1%eth0")) {
		t.Error("a zoned address is public")
	}
}

func TestValidateURLNormalisesAndRefuses(t *testing.T) {
	got, err := webhooks.ValidateURL("HTTPS://Merchant.Example.com/Hook?x=1", nil)
	if err != nil || got != "https://Merchant.Example.com/Hook?x=1" {
		t.Fatalf("= %q, %v", got, err)
	}
	// A dev host is matched case-insensitively and exactly.
	dev := webhooks.ParseDevHosts(" Webhook-Sink , ")
	if _, err := webhooks.ValidateURL("http://WEBHOOK-SINK:8080/", dev); err != nil {
		t.Fatalf("dev host refused: %v", err)
	}
	if _, err := webhooks.ValidateURL("http://webhook-sink.example.com/", dev); err == nil {
		t.Fatal("a name that merely starts with a dev host was accepted over http")
	}
	if len(webhooks.ParseDevHosts("")) != 0 {
		t.Fatal("empty WEBHOOK_DEV_HOSTS allows something")
	}
}

func TestSignAndVerify(t *testing.T) {
	secret, body, now := webhooks.NewSecret(), []byte(`{"id":"x"}`), time.Unix(1_800_000_000, 0)
	h := webhooks.Sign(secret, now, body)
	if !strings.HasPrefix(h, "t=1800000000,v1=") || len(h) != len("t=1800000000,v1=")+64 {
		t.Fatalf("header %q", h)
	}
	if !webhooks.Verify(secret, h, body, now.Add(time.Minute)) {
		t.Fatal("valid signature refused")
	}
	for name, ok := range map[string]bool{
		"other body":        webhooks.Verify(secret, h, []byte(`{"id":"y"}`), now),
		"other secret":      webhooks.Verify(webhooks.NewSecret(), h, body, now),
		"too old":           webhooks.Verify(secret, h, body, now.Add(webhooks.Tolerance+time.Second)),
		"from the future":   webhooks.Verify(secret, h, body, now.Add(-webhooks.Tolerance-time.Second)),
		"t changed":         webhooks.Verify(secret, strings.Replace(h, "t=1800000000", "t=1800000001", 1), body, now),
		"no signature":      webhooks.Verify(secret, "t=1800000000", body, now),
		"empty":             webhooks.Verify(secret, "", body, now),
		"garbage":           webhooks.Verify(secret, "t=x,v1=zz", body, now),
		"signature of 't.'": webhooks.Verify(secret, webhooks.Sign(secret, now, nil), body, now),
	} {
		if ok {
			t.Errorf("%s: accepted", name)
		}
	}
	// Several v1 values (secret rotation): any one may match.
	if !webhooks.Verify(secret, h+",v1="+strings.Repeat("00", 32), body, now) {
		t.Fatal("an extra signature made a valid one fail")
	}
	if webhooks.NewSecret() == webhooks.NewSecret() {
		t.Fatal("secrets repeat")
	}
}

// The client refuses private addresses when connecting, after DNS: a URL
// that passed registration but now resolves inside (DNS rebinding) is
// still refused. localhost stands in for such a name here.
func TestClientRefusesPrivateAddressesOnConnect(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	c := webhooks.NewClient(nil)
	for _, u := range []string{srv.URL, "http://localhost" + port, "http://[::ffff:127.0.0.1]" + port} {
		resp, err := c.Post(u, "application/json", strings.NewReader("{}"))
		if err == nil {
			resp.Body.Close()
			t.Errorf("%s: connected", u)
			continue
		}
		if !webhooks.IsBlocked(err) {
			t.Errorf("%s: error %v is not a refused address", u, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("the private server was reached %d times", hits.Load())
	}
	// A dev host is reachable.
	resp, err := webhooks.NewClient(webhooks.DevHosts{"127.0.0.1": true}).Post(srv.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// An environment proxy is ignored: requests are not sent through it, where
// the proxy would connect to the private address on our behalf.
func TestClientIgnoresEnvironmentProxy(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxied.Add(1) }))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// The proxy is a dev host, so only the Proxy setting keeps the request
	// from going through it.
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://10.255.255.1/hook", strings.NewReader("{}"))
	resp, err := webhooks.NewClient(webhooks.DevHosts{"127.0.0.1": true}).Do(req)
	if err == nil {
		resp.Body.Close()
	}
	if !webhooks.IsBlocked(err) {
		t.Fatalf("err = %v, want a refused address", err)
	}
	if proxied.Load() != 0 {
		t.Fatal("the request went through the environment proxy")
	}
	// net/http reads the proxy environment once per process, so the request
	// above cannot see a proxy set by this test if an earlier test already
	// made a request. Check the setting itself too.
	if tr, ok := webhooks.NewClient(nil).Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatal("the client's transport may use a proxy")
	}
}

// Redirects are not followed: one could point inside.
func TestClientDoesNotFollowRedirects(t *testing.T) {
	var inside atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { inside.Add(1) }))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	resp, err := webhooks.NewClient(webhooks.DevHosts{"127.0.0.1": true}).Post(redirector.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || inside.Load() != 0 {
		t.Fatalf("status %d, target hit %d times", resp.StatusCode, inside.Load())
	}
}

func TestDefaultBackoff(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	for i, w := range want {
		if got := webhooks.DefaultBackoff(i + 1); got != w {
			t.Errorf("attempt %d: %v, want %v", i+1, got, w)
		}
	}
	if webhooks.DefaultBackoff(0) != 30*time.Second || webhooks.DefaultBackoff(1000) != time.Hour {
		t.Fatal("edges")
	}
}
