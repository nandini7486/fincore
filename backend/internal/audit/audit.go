// Package audit writes records to the append-only audit_log table
// (Blueprint §8.3).
//
// Money-moving actions call Write with the same transaction as the money
// change, so the audit record and the change commit or roll back together.
// Security events outside a transaction (auth failures, denials) use
// WriteBestEffort, which never fails the request.
package audit

import (
	"context"
	"fmt"
	"strings"

	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/reqctx"
)

type Outcome string

const (
	Success Outcome = "SUCCESS"
	Failure Outcome = "FAILURE"
	Denied  Outcome = "DENIED"
)

// Entry is one audit record. Details must never contain secrets or tokens.
type Entry struct {
	ActorUserID  *string // nil for anonymous or system actions
	Action       string  // e.g. "payment.create", "auth.failure"
	ResourceType string
	ResourceID   string
	Outcome      Outcome
	RequestID    string // defaults to the request ID in ctx
	IPAddress    string
	Details      map[string]any
}

// Write inserts the entry using q, which may be a transaction.
func Write(ctx context.Context, q db.DBTX, e Entry) error {
	if e.Action == "" || e.Outcome == "" {
		return fmt.Errorf("audit: action and outcome are required")
	}
	if e.RequestID == "" {
		e.RequestID = reqctx.RequestID(ctx)
	}
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	// Values often come from the request (path, email, reason). PostgreSQL
	// text and jsonb cannot store NUL or invalid UTF-8, and a failed insert
	// would let a request escape the audit log, so they are made storable
	// here, for every caller, instead of being trusted.
	e.ResourceType, e.ResourceID, e.RequestID = clean(e.ResourceType), clean(e.ResourceID), clean(e.RequestID)
	e.Details = cleanValue(e.Details).(map[string]any)
	_, err := q.Exec(ctx, `
		INSERT INTO audit_log
		    (actor_user_id, action, resource_type, resource_id, outcome, request_id, ip_address, details)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, NULLIF($6, ''), NULLIF($7, '')::inet, $8)`,
		e.ActorUserID, e.Action, e.ResourceType, e.ResourceID, string(e.Outcome),
		e.RequestID, e.IPAddress, e.Details)
	if err != nil {
		return fmt.Errorf("write audit record %q: %w", e.Action, err)
	}
	return nil
}

// clean makes s storable: invalid UTF-8 and NUL become U+FFFD, so the fact
// that something odd was sent is kept rather than dropped.
func clean(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}

func cleanValue(v any) any {
	switch x := v.(type) {
	case string:
		return clean(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[clean(k)] = cleanValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cleanValue(val)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, val := range x {
			out[i] = clean(val)
		}
		return out
	default:
		return v
	}
}

// WriteBestEffort writes the entry and logs (rather than returns) any error.
func WriteBestEffort(ctx context.Context, q db.DBTX, e Entry) {
	if err := Write(ctx, q, e); err != nil {
		reqctx.Logger(ctx).Error("audit write failed", "action", e.Action, "err", err)
	}
}
