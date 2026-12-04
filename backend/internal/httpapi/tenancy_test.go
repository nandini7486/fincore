package httpapi_test

// Cross-tenant access and method tampering, over every registered route, so
// a new endpoint is covered without anyone remembering to add it here.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/httpapi"
)

var allMethods = []string{
	http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
	http.MethodDelete, http.MethodHead, http.MethodOptions,
}

// Any method a path does not register gets 405 and changes nothing,
// whatever the body, and however privileged the caller (admin). Method
// override headers and a _method parameter are ignored: PUT or DELETE
// cannot be smuggled in through a GET or POST.
func TestUnregisteredMethodsAreRefused(t *testing.T) {
	m := setupMoney(t)
	m.topUp(t, m.adminToken, m.aliceAcct, "100.00")
	before := m.snap(t)

	registered := map[string]map[string]bool{} // path pattern -> methods
	for _, rt := range allRoutes(t, httpapi.NewRouter(httpapi.Deps{DB: m.db.App})) {
		if registered[rt.pattern] == nil {
			registered[rt.pattern] = map[string]bool{}
		}
		registered[rt.pattern][rt.method] = true
	}
	body := payBody(m.aliceAcct, m.bobAcct, "1.00")
	for pattern, methods := range registered {
		path := strings.ReplaceAll(concrete(pattern), "00000000-0000-4000-8000-000000000000", m.aliceAcct)
		for _, method := range allMethods {
			if methods[method] {
				continue
			}
			rec := m.send(t, method, path, m.adminToken, map[string]string{"Idempotency-Key": newKey()}, body)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s = %d, want 405", method, pattern, rec.Code)
			}
		}
		// Overrides: send a method the path does not have, dressed as one it does.
		for _, real := range []string{http.MethodGet, http.MethodPost} {
			if methods[real] {
				continue
			}
			for _, hdr := range []string{"X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override"} {
				for want := range methods {
					rec := m.send(t, real, path+"?_method="+want, m.adminToken,
						map[string]string{hdr: want, "Idempotency-Key": newKey()}, body)
					if rec.Code != http.StatusMethodNotAllowed {
						t.Errorf("%s %s with %s: %s = %d, want 405 (override must be ignored)", real, pattern, hdr, want, rec.Code)
					}
				}
			}
		}
	}
	if after := m.snap(t); after != before {
		t.Fatalf("a refused method changed state: %+v -> %+v", before, after)
	}
}

// Every route that names an account or payment refuses another user's,
// for each kind of credential the caller might hold, and moves no money.
// 404, not 403: whether the ID exists is not revealed.
func TestEveryRouteWithAnIDIsOwnerScoped(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{}) // password login on, alice's password set
	m.topUp(t, m.adminToken, m.bobAcct, "100.00")
	_, carolToken := m.createUser(t, "carol@example.com", auth.RoleUser)
	carolAcct := m.createAccount(t, carolToken).AccountID
	bobToCarol := m.pay(t, m.bobToken, m.bobAcct, carolAcct, "7.00")
	if bobToCarol.code != http.StatusCreated {
		t.Fatalf("setup payment = %d", bobToCarol.code)
	}
	_, aliceJWT := m.login(t, "alice@example.com", alicePassword)
	bobHook := m.createWebhook(t, m.bobToken, "https://bob.example.com/hooks")
	bobDelivery := m.queueDelivery(t, bobHook.WebhookID, "failed")
	before := m.snap(t)

	ids := map[string]string{"accountID": m.bobAcct, "paymentID": bobToCarol.payment.PaymentID, "webhookID": bobHook.WebhookID, "deliveryID": bobDelivery}
	checked := 0
	for _, rt := range allRoutes(t, httpapi.NewRouter(httpapi.Deps{DB: m.db.App})) {
		if !strings.Contains(rt.pattern, "{") {
			continue
		}
		path := rt.pattern
		for name, id := range ids {
			path = strings.ReplaceAll(path, "{"+name+"}", id)
		}
		if strings.Contains(path, "{") {
			t.Errorf("%s %s: unknown path parameter; add it to this test", rt.method, rt.pattern)
			continue
		}
		for cred, token := range map[string]string{"API token": m.aliceToken, "access token": aliceJWT.AccessToken} {
			rec := m.send(t, rt.method, path, token, map[string]string{"Idempotency-Key": newKey()},
				payBody(m.bobAcct, m.aliceAcct, "1.00"))
			want := http.StatusNotFound
			if adminRoutes[rt.method+" "+rt.pattern] {
				want = http.StatusForbidden // the role check comes first
			}
			if rec.Code != want {
				t.Errorf("alice (%s) %s %s with bob's IDs = %d, want %d: %s", cred, rt.method, rt.pattern, rec.Code, want, rec.Body)
			}
			if strings.Contains(rec.Body.String(), m.bobAcct) || strings.Contains(rec.Body.String(), carolAcct) {
				t.Errorf("alice (%s) %s %s: response names another user's account: %s", cred, rt.method, rt.pattern, rec.Body)
			}
			checked++
		}
	}
	if checked < 6 {
		t.Fatalf("checked only %d route/credential pairs; route walking is broken", checked)
	}
	if after := m.snap(t); after != before {
		t.Fatalf("a cross-tenant request changed state: %+v -> %+v", before, after)
	}
	if n := m.count(t, `SELECT count(*) FROM webhook_endpoints WHERE disabled_at IS NULL`); n != 1 {
		t.Fatalf("bob's webhook was removed by alice: %d active", n)
	}
	if n := m.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'failed'`); n != 1 {
		t.Fatal("alice resent bob's delivery")
	}
	if n := m.count(t, `SELECT count(*) FROM webhook_endpoints WHERE previous_secret IS NOT NULL`); n != 0 {
		t.Fatal("alice rotated bob's secret")
	}
}

// reviewedRoutes is every route the API serves. A new route, or a new
// method on an existing path (say PUT next to POST /payments), fails this
// test until it is added here: each one is a security decision to review
// (authentication, owner scoping, idempotency, rate limits).
var reviewedRoutes = []string{
	"GET /healthz",
	"GET /readyz",
	"POST /api/v1/auth/login",
	"POST /api/v1/auth/refresh",
	"POST /api/v1/auth/logout",
	"GET /api/v1/me",
	"POST /api/v1/auth/logout-all",
	"POST /api/v1/me/password",
	"GET /api/v1/me/preferences",
	"PUT /api/v1/me/preferences",
	"GET /api/v1/accounts",
	"POST /api/v1/accounts",
	"GET /api/v1/accounts/{accountID}",
	"POST /api/v1/accounts/{accountID}/topups",
	"POST /api/v1/payments",
	"GET /api/v1/payments/{paymentID}",
	"GET /api/v1/accounts/{accountID}/payments",
	"GET /api/v1/notifications",
	"GET /api/v1/notifications/stream",
	"GET /api/v1/webhooks",
	"POST /api/v1/webhooks",
	"DELETE /api/v1/webhooks/{webhookID}",
	"GET /api/v1/webhooks/{webhookID}/deliveries",
	"POST /api/v1/webhooks/{webhookID}/deliveries/{deliveryID}/retry",
	"POST /api/v1/webhooks/{webhookID}/rotate-secret",
}

func TestRouteListIsReviewed(t *testing.T) {
	want := map[string]bool{}
	for _, r := range reviewedRoutes {
		want[r] = true
	}
	got := map[string]bool{}
	for _, rt := range allRoutes(t, httpapi.NewRouter(httpapi.Deps{})) {
		name := rt.method + " " + rt.pattern
		got[name] = true
		if !want[name] {
			t.Errorf("unreviewed route %s: review it, then add it to reviewedRoutes", name)
		}
	}
	for r := range want {
		if !got[r] {
			t.Errorf("reviewedRoutes lists %s, which no longer exists; remove it", r)
		}
	}
}
