package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/platform/cursor"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
	"github.com/nandini7486/fincore/backend/internal/platform/ids"
)

const (
	defaultHistoryLimit = 20
	maxHistoryLimit     = 100
)

// getPayment handles GET /api/v1/payments/{paymentID} (FR-06). Visible to
// the owner of the sender or receiver account; everyone else gets the same
// 404 as for a payment that does not exist.
func getPayment(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := auth.FromContext(r.Context())
		paymentID := chi.URLParam(r, "paymentID")

		notFound := func() {
			httpx.WriteError(w, r, http.StatusNotFound, "PAYMENT_NOT_FOUND", "Payment not found.")
		}
		if !ids.IsUUID(paymentID) {
			notFound()
			return
		}

		pay, err := payments.GetForUser(r.Context(), p, paymentID, id.UserID)
		switch {
		case errors.Is(err, payments.ErrPaymentNotFound):
			notFound()
		case errors.Is(err, payments.ErrPaymentNotVisible):
			auditDenied(r, p, "payment", paymentID)
			notFound()
		case err != nil:
			httpx.WriteInternalError(w, r, err)
		default:
			httpx.WriteJSON(w, http.StatusOK, toPaymentResponse(pay))
		}
	}
}

type historyResponse struct {
	Payments []paymentResponse `json:"payments"`
	// NextCursor is null on the last page. Pass it back as ?cursor= to get
	// the next page.
	NextCursor *string `json:"next_cursor"`
}

// accountPayments handles GET /api/v1/accounts/{accountID}/payments (FR-07):
// payments sent or received by the account, newest first, with keyset
// pagination. Owner only.
func accountPayments(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, after, ok := pageParams(w, r)
		if !ok {
			return
		}

		acct, ok := ownedAccount(w, r, p)
		if !ok {
			return
		}

		page, next, err := payments.History(r.Context(), p, acct.ID, after, limit)
		if err != nil {
			httpx.WriteInternalError(w, r, err)
			return
		}
		resp := historyResponse{Payments: make([]paymentResponse, 0, len(page))}
		for _, pay := range page {
			resp.Payments = append(resp.Payments, toPaymentResponse(pay))
		}
		if next != nil {
			s := next.Encode()
			resp.NextCursor = &s
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// pageParams reads ?limit= (1-100, default 20) and ?cursor= for keyset
// pagination. On invalid input it writes a 400 and returns ok=false.
func pageParams(w http.ResponseWriter, r *http.Request) (limit int, after *cursor.Cursor, ok bool) {
	limit = defaultHistoryLimit
	q := r.URL.Query()
	// A repeated parameter is ambiguous (which one did the caller mean, and
	// which one did a proxy or cache key on?), so it is refused.
	if len(q["limit"]) > 1 {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_LIMIT", "limit may be given only once.")
		return 0, nil, false
	}
	if len(q["cursor"]) > 1 {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_CURSOR", "cursor may be given only once.")
		return 0, nil, false
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxHistoryLimit {
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_LIMIT", "limit must be a whole number from 1 to 100.")
			return 0, nil, false
		}
		limit = n
	}
	if v := q.Get("cursor"); v != "" {
		c, err := cursor.Decode(v)
		if err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_CURSOR", "cursor is not valid. Use the next_cursor value from a previous page.")
			return 0, nil, false
		}
		after = &c
	}
	return limit, after, true
}
