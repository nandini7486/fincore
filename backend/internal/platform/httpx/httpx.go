// Package httpx contains small HTTP helpers shared by all handlers:
// JSON responses, the standard error envelope, and client IP extraction.
package httpx

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nandini7486/fincore/backend/internal/platform/reqctx"
)

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ErrorBody is the standard error envelope.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
	// PaymentID is set on 422 responses: the business-rule failure was
	// stored as a FAILED payment the client can look up.
	PaymentID string `json:"payment_id,omitempty"`
}

// WriteError writes the standard error envelope. Messages must be safe to
// show to clients: never include internal error text.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	WriteJSON(w, status, ErrorBody{Error: ErrorDetail{
		Code:      code,
		Message:   message,
		RequestID: reqctx.RequestID(r.Context()),
	}})
}

// StatusClientClosedRequest is the non-standard 499 (nginx convention): the
// client disconnected before the server finished. Nobody receives it; it
// exists so logs and metrics can tell client disconnects from server faults.
const StatusClientClosedRequest = 499

// WriteInternalError logs err with the request ID and returns a generic 500.
//
// If the client has already gone away (its request context is cancelled),
// the failure was caused by the disconnect, not by a server fault: the work
// was rolled back, so this is logged as a warning with status 499 instead.
func WriteInternalError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		reqctx.Logger(r.Context()).Warn("client disconnected before completion; work rolled back",
			"err", err, "path", r.URL.Path)
		WriteError(w, r, StatusClientClosedRequest, "CLIENT_CLOSED_REQUEST", "The client closed the request.")
		return
	}
	// The database could not be reached at all: nothing was sent to it, so
	// nothing happened and a retry is safe. That is a temporary outage
	// (503 + Retry-After), not an unexpected fault. A connection lost in the
	// middle of a transaction is not this case and stays a 500.
	var connErr *pgconn.ConnectError
	if errors.As(err, &connErr) {
		reqctx.Logger(r.Context()).Error("database unreachable", "err", err, "path", r.URL.Path)
		w.Header().Set("Retry-After", "2")
		WriteError(w, r, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE",
			"The service is temporarily unavailable. Nothing was changed; please retry.")
		return
	}
	reqctx.Logger(r.Context()).Error("internal error", "err", err, "path", r.URL.Path)
	WriteError(w, r, http.StatusInternalServerError, "INTERNAL", "An unexpected error occurred.")
}

// trustedProxies are the networks whose X-Real-IP header is believed.
// Set once at startup (SetTrustedProxies); empty means no proxy is trusted.
var trustedProxies []netip.Prefix

// SetTrustedProxies sets the reverse proxies (CIDRs) allowed to report the
// client address in X-Real-IP. Call it before serving.
func SetTrustedProxies(p []netip.Prefix) { trustedProxies = p }

// ClientIP returns the client's address: the TCP peer, or, when the peer is a
// trusted reverse proxy, the X-Real-IP it set. Any other proxy header, or an
// X-Real-IP from anyone else, is ignored: clients could forge it to escape
// per-IP limits or to put someone else's address in the audit log.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	peer = peer.Unmap()
	for _, p := range trustedProxies {
		if p.Contains(peer) {
			if real, err := netip.ParseAddr(r.Header.Get("X-Real-IP")); err == nil {
				return real.Unmap().String()
			}
			break
		}
	}
	return peer.String()
}

// ClientKey is the per-client key for IP-based limits: the IPv4 address, or
// the /64 network of an IPv6 address. One IPv6 subscriber usually holds a
// whole /64, so keying on the full address would give them 2^64 buckets.
func ClientKey(r *http.Request) string {
	ip := net.ParseIP(ClientIP(r))
	if ip == nil {
		return ""
	}
	if ip.To4() != nil {
		return ip.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}
