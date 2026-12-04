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
		case webhookOwnerError(w, r, p, webhookID, err):
		case err != nil:
			httpx.WriteInternalError(w, r, err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

// webhookOwnerError writes the answer for an ownership or state error from
// the webhooks package and reports whether err was one of them. Another
// user's endpoint is audited, then answered exactly like a missing one.
func webhookOwnerError(w http.ResponseWriter, r *http.Request, p Pool, webhookID string, err error) bool {
	switch {
	case errors.Is(err, webhooks.ErrNotOwner):
		auditDenied(r, p, "webhook", webhookID)
		fallthrough
	case errors.Is(err, webhooks.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "WEBHOOK_NOT_FOUND", "Webhook not found.")
	case errors.Is(err, webhooks.ErrEndpointRemoved):
		httpx.WriteError(w, r, http.StatusConflict, "WEBHOOK_REMOVED", "This webhook was removed.")
	case errors.Is(err, webhooks.ErrDeliveryNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "DELIVERY_NOT_FOUND", "Delivery not found.")
	case errors.Is(err, webhooks.ErrNotFailed):
		httpx.WriteError(w, r, http.StatusConflict, "DELIVERY_NOT_FAILED", "Only a failed delivery can be resent.")
	default:
		return false
	}
	return true
}

type deliveryResponse struct {
	DeliveryID     string     `json:"delivery_id"`
	EventType      string     `json:"event_type"`
	PaymentID      string     `json:"payment_id"`
	Direction      string     `json:"direction"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	LastStatusCode *int       `json:"last_status_code"`
	LastError      *string    `json:"last_error"`
	NextAttemptAt  *time.Time `json:"next_attempt_at"`
	CreatedAt      time.Time  `json:"created_at"`
	DeliveredAt    *time.Time `json:"delivered_at"`
}

type deliveriesResponse struct {
	Deliveries []deliveryResponse `json:"deliveries"`
	NextCursor *string            `json:"next_cursor"`
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// listWebhookDeliveries handles GET /api/v1/webhooks/{webhookID}/deliveries.
func listWebhookDeliveries(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		webhookID := chi.URLParam(r, "webhookID")
		if !ids.IsUUID(webhookID) {
			webhookOwnerError(w, r, p, webhookID, webhooks.ErrNotFound)
			return
		}
		limit, after, ok := pageParams(w, r)
		if !ok {
			return
		}
		page, next, err := webhooks.ListDeliveries(r.Context(), p, id.UserID, webhookID, after, limit)
		if webhookOwnerError(w, r, p, webhookID, err) {
			return
		}
		if err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		resp := deliveriesResponse{Deliveries: make([]deliveryResponse, 0, len(page))}
		for _, d := range page {
			resp.Deliveries = append(resp.Deliveries, deliveryResponse{
				DeliveryID: d.ID, EventType: d.EventType, PaymentID: d.PaymentID, Direction: d.Direction,
				Status: d.Status, Attempts: d.Attempts, LastStatusCode: d.LastStatusCode, LastError: d.LastError,
				NextAttemptAt: utcPtr(d.NextAttemptAt), CreatedAt: d.CreatedAt.UTC(), DeliveredAt: utcPtr(d.DeliveredAt),
			})
		}
		if next != nil {
			s := next.Encode()
			resp.NextCursor = &s
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// retryWebhookDelivery handles
// POST /api/v1/webhooks/{webhookID}/deliveries/{deliveryID}/retry.
func retryWebhookDelivery(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		webhookID, deliveryID := chi.URLParam(r, "webhookID"), chi.URLParam(r, "deliveryID")
		if !ids.IsUUID(webhookID) {
			webhookOwnerError(w, r, p, webhookID, webhooks.ErrNotFound)
			return
		}
		if !ids.IsUUID(deliveryID) {
			webhookOwnerError(w, r, p, webhookID, webhooks.ErrDeliveryNotFound)
			return
		}
		err := db.WithTx(r.Context(), p, func(tx pgx.Tx) error {
			if err := webhooks.Retry(r.Context(), tx, id.UserID, webhookID, deliveryID); err != nil {
				return err
			}
			actor := id.UserID
			return audit.Write(r.Context(), tx, audit.Entry{
				ActorUserID: &actor, Action: "webhook.retry", ResourceType: "webhook_delivery", ResourceID: deliveryID,
				Outcome: audit.Success, IPAddress: httpx.ClientIP(r), Details: map[string]any{"webhook_id": webhookID},
			})
		})
		if webhookOwnerError(w, r, p, webhookID, err) {
			return
		}
		if err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

// rotateWebhookSecret handles POST /api/v1/webhooks/{webhookID}/rotate-secret.
// The new secret is in this answer and never again; the previous one keeps
// signing for 24 hours.
func rotateWebhookSecret(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		webhookID := chi.URLParam(r, "webhookID")
		if !ids.IsUUID(webhookID) {
			webhookOwnerError(w, r, p, webhookID, webhooks.ErrNotFound)
			return
		}
		var e webhooks.Endpoint
		err := db.WithTx(r.Context(), p, func(tx pgx.Tx) error {
			var err error
			if e, err = webhooks.RotateSecret(r.Context(), tx, id.UserID, webhookID); err != nil {
				return err
			}
			actor := id.UserID
			return audit.Write(r.Context(), tx, audit.Entry{ // never the secrets
				ActorUserID: &actor, Action: "webhook.rotate_secret", ResourceType: "webhook", ResourceID: webhookID,
				Outcome: audit.Success, IPAddress: httpx.ClientIP(r),
			})
		})
		if webhookOwnerError(w, r, p, webhookID, err) {
			return
		}
		if err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, webhookResponse{WebhookID: e.ID, URL: e.URL, Secret: e.Secret, CreatedAt: e.CreatedAt.UTC()})
	}
}
