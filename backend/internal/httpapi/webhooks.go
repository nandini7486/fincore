package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/audit"
	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
	"github.com/nandini7486/fincore/backend/internal/platform/ids"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

// maxWebhookBodyBytes: a URL of at most 2,048 characters plus JSON.
const maxWebhookBodyBytes = 4 << 10

type webhookResponse struct {
	WebhookID string    `json:"webhook_id"`
	URL       string    `json:"url"`
	Secret    string    `json:"secret,omitempty"` // only when just created
	CreatedAt time.Time `json:"created_at"`
}

type createWebhookRequest struct {
	URL string `json:"url"`
}

// createWebhook handles POST /api/v1/webhooks (ADR 0016). The signing
// secret is in this answer and never again.
func createWebhook(p Pool, dev webhooks.DevHosts) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		var req createWebhookRequest
		if err := decodeJSONBody(w, r, &req, maxWebhookBodyBytes); err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Request body must be a single JSON object with a \"url\" field.")
			return
		}
		url, err := webhooks.ValidateURL(req.URL, dev)
		var invalid webhooks.ErrInvalidURL
		if errors.As(err, &invalid) {
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_WEBHOOK_URL", "The URL "+invalid.Reason+".")
			return
		}
		if err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		var e webhooks.Endpoint
		err = db.WithTx(r.Context(), p, func(tx pgx.Tx) error {
			if e, err = webhooks.Create(r.Context(), tx, id.UserID, url); err != nil {
				return err
			}
			actor := id.UserID
			// The secret is never audited.
			return audit.Write(r.Context(), tx, audit.Entry{
				ActorUserID: &actor, Action: "webhook.create", ResourceType: "webhook", ResourceID: e.ID,
				Outcome: audit.Success, IPAddress: httpx.ClientIP(r), Details: map[string]any{"url": e.URL},
			})
		})
		if errors.Is(err, webhooks.ErrTooMany) {
			httpx.WriteError(w, r, http.StatusConflict, "WEBHOOK_LIMIT_REACHED", "You can have at most 5 webhooks. Remove one first.")
			return
		}
		if err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		w.Header().Set("Location", "/api/v1/webhooks/"+e.ID)
		httpx.WriteJSON(w, http.StatusCreated, webhookResponse{WebhookID: e.ID, URL: e.URL, Secret: e.Secret, CreatedAt: e.CreatedAt.UTC()})
	}
}

type webhooksResponse struct {
	Webhooks []webhookResponse `json:"webhooks"`
}

// listWebhooks handles GET /api/v1/webhooks: the caller's own, no secrets.
func listWebhooks(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		list, err := webhooks.List(r.Context(), p, id.UserID)
		if err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		resp := webhooksResponse{Webhooks: make([]webhookResponse, 0, len(list))}
		for _, e := range list {
			resp.Webhooks = append(resp.Webhooks, webhookResponse{WebhookID: e.ID, URL: e.URL, CreatedAt: e.CreatedAt.UTC()})
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// deleteWebhook handles DELETE /api/v1/webhooks/{webhookID}. Its pending
// deliveries stop. Someone else's, a removed one and a malformed ID all get
// the same 404.
func deleteWebhook(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		webhookID := chi.URLParam(r, "webhookID")
		notFound := func() {
			httpx.WriteError(w, r, http.StatusNotFound, "WEBHOOK_NOT_FOUND", "Webhook not found.")
		}
		if !ids.IsUUID(webhookID) {
			notFound()
			return
		}
		err := db.WithTx(r.Context(), p, func(tx pgx.Tx) error {
			if err := webhooks.Delete(r.Context(), tx, id.UserID, webhookID); err != nil {
				return err
			}
			actor := id.UserID
			return audit.Write(r.Context(), tx, audit.Entry{
				ActorUserID: &actor, Action: "webhook.delete", ResourceType: "webhook", ResourceID: webhookID,
				Outcome: audit.Success, IPAddress: httpx.ClientIP(r),
			})
		})
		switch {
		case errors.Is(err, webhooks.ErrNotOwner):
			auditDenied(r, p, "webhook", webhookID)
			notFound()
		case errors.Is(err, webhooks.ErrNotFound):
			notFound()
		case err != nil:
			httpx.WriteInternalError(w, r, err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
