package webhooks

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// RequestTimeout bounds one delivery attempt, connection to last byte.
const RequestTimeout = 10 * time.Second

// NewClient returns the HTTP client deliveries are sent with. It refuses
// to connect to any address that is not public (IsPublic), checked on the
// resolved address at connect time so DNS rebinding cannot get around it;
// follows no redirects; ignores HTTP_PROXY; and requires TLS 1.2 or newer.
// Hosts in dev skip the address check (a local test receiver).
func NewClient(dev DevHosts) *http.Client {
	guarded := &net.Dialer{Timeout: 5 * time.Second, Control: refusePrivate}
	open := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		Proxy: nil, // never route through an environment-configured proxy
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if dev[strings.ToLower(host)] {
				return open.DialContext(ctx, network, addr)
			}
			return guarded.DialContext(ctx, network, addr)
		},
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  RequestTimeout,
		MaxIdleConnsPerHost:    2,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 16 << 10,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   RequestTimeout,
		// A redirect could bounce the request to an internal address, and
		// a webhook receiver has no reason to redirect: treat it as a
		// failed attempt.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// refusePrivate runs after DNS resolution, just before connecting, with the
// actual address.
func refusePrivate(network, address string, _ syscall.RawConn) error {
	if network != "tcp4" && network != "tcp6" {
		return fmt.Errorf("%w: network %s", errBlockedAddress, network)
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", errBlockedAddress, address)
	}
	if !IsPublic(ap.Addr()) {
		return fmt.Errorf("%w: %s", errBlockedAddress, ap.Addr())
	}
	return nil
}

// IsBlocked reports whether err is a refused-address error.
func IsBlocked(err error) bool { return errors.Is(err, errBlockedAddress) }
