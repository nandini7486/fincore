package httpapi

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/audit"
	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
)

type preferences struct {
	// Receipts for payments and top-ups (ADR 0017). Security emails cannot
	// be turned off.
	EmailReceipts *bool `json:"email_receipts"`
}

// getPreferences handles GET /api/v1/me/preferences.
func getPreferences(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		var on bool
		if err := p.QueryRow(r.Context(), `SELECT email_receipts FROM users WHERE id = $1`, id.UserID).Scan(&on); err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, preferences{EmailReceipts: &on})
	}
}

// putPreferences handles PUT /api/v1/me/preferences with
// {"email_receipts": true|false}. Audited.
func putPreferences(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		var req preferences
		if err := decodeJSONBody(w, r, &req, 1<<10); err != nil || req.EmailReceipts == nil {
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", `Request body must be {"email_receipts": true} or {"email_receipts": false}.`)
			return
		}
		err := db.WithTx(r.Context(), p, func(tx pgx.Tx) error {
			if _, err := tx.Exec(r.Context(), `UPDATE users SET email_receipts = $2 WHERE id = $1`, id.UserID, *req.EmailReceipts); err != nil {
				return err
			}
			actor := id.UserID
			return audit.Write(r.Context(), tx, audit.Entry{
				ActorUserID: &actor, Action: "user.preferences_update", ResourceType: "user", ResourceID: id.UserID,
				Outcome: audit.Success, IPAddress: httpx.ClientIP(r), Details: map[string]any{"email_receipts": *req.EmailReceipts},
			})
		})
		if err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, req)
	}
}
