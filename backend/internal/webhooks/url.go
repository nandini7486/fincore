// Package webhooks sends signed messages to URLs that users register, when
// money moves (ADR 0016).
//
// The URL is chosen by a user and the request is made from inside our
// network, so most of this package is about server-side request forgery:
// see url.go (what may be registered) and client.go (what may be reached).
package webhooks

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// MaxURLLength bounds a registered URL.
const MaxURLLength = 2048

// ErrInvalidURL is returned for a URL that may not be registered. The
// message says why, and is safe to show the user.
type ErrInvalidURL struct{ Reason string }

func (e ErrInvalidURL) Error() string { return "invalid webhook URL: " + e.Reason }

// DevHosts are host names that may be reached over plain http and on a
// private address: a test receiver inside Docker's network
// (WEBHOOK_DEV_HOSTS). Exact names, never address ranges, so allowing the
// receiver does not open the database. Empty in production.
type DevHosts map[string]bool

// ParseDevHosts reads a comma-separated list of host names.
func ParseDevHosts(list string) DevHosts {
	d := DevHosts{}
	for _, h := range strings.Split(list, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			d[h] = true
		}
	}
	return d
}

// ValidateURL checks a URL a user wants to register and returns it
// normalised. This is the first line only: the address is checked again
// when connecting, after DNS resolution (client.go), because a name that
// resolves to a public address today may resolve to 10.0.0.5 tomorrow.
func ValidateURL(raw string, dev DevHosts) (string, error) {
	bad := func(reason string) (string, error) { return "", ErrInvalidURL{reason} }
	if raw == "" || len(raw) > MaxURLLength {
		return bad("must be 1 to 2048 characters")
	}
	for _, r := range raw {
		if r <= ' ' || r == 0x7f || r > 0x7e {
			return bad("must be printable ASCII without spaces")
		}
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Opaque != "" {
		return bad("must be an absolute URL such as https://example.com/webhooks")
	}
	if u.User != nil {
		return bad("must not contain a user name or password")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return bad("must not contain a fragment (#)")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return bad("must have a host")
	}
	if port := u.Port(); port != "" {
		if p, err := netip.ParseAddrPort("0.0.0.0:" + port); err != nil || p.Port() == 0 {
			return bad("has an invalid port")
		}
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !dev[host] {
			return bad("must use https")
		}
	default:
		return bad("must use https")
	}
	if dev[host] {
		return u.String(), nil
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !IsPublic(ip) {
			return bad("must not point to a private, loopback or reserved address")
		}
		return u.String(), nil
	}
	if net.ParseIP(host) != nil || looksNumeric(host) {
		// Forms such as 0x7f.1 or 2130706433 that some resolvers treat as
		// addresses.
		return bad("must use a host name or a standard IP address")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return bad("must not point to a local host")
	}
	if !strings.Contains(strings.TrimSuffix(host, "."), ".") {
		// Single-label names (postgres, api) only resolve inside a private
		// network.
		return bad("must use a fully qualified host name")
	}
	return u.String(), nil
}

// looksNumeric reports host names made only of digits, dots and hex
// prefixes, which inet_aton-style resolvers read as IPv4 addresses.
func looksNumeric(h string) bool {
	h = strings.TrimSuffix(h, ".")
	last := h[strings.LastIndex(h, ".")+1:]
	if last == "" {
		return false
	}
	if strings.HasPrefix(last, "0x") {
		return true
	}
	for _, r := range last {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true // a numeric final label is never a valid TLD
}

// blocked are ranges netip's predicates do not cover but which must never
// be reached: shared, reserved, documentation and translation ranges. NAT64
// and 6to4 addresses embed an IPv4 address and could reach a private one.
var blocked = func() []netip.Prefix {
	var ps []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32",
		"2001:db8::/32", "2002::/16",
	} {
		ps = append(ps, netip.MustParsePrefix(s))
	}
	return ps
}()

// IsPublic reports whether ip is an ordinary public unicast address that a
// webhook may be sent to.
func IsPublic(ip netip.Addr) bool {
	ip = ip.Unmap() // ::ffff:10.0.0.1 is 10.0.0.1
	if !ip.IsValid() || ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() ||
		ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// errBlockedAddress is the connection error for a refused address.
var errBlockedAddress = errors.New("address not allowed for webhooks")
