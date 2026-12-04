#!/usr/bin/env bash
# Dashboard check (Phase 11b, ADR 0015): the React app behind nginx, with the
# real API and worker, in containers, as deployed.
#   - nginx runs as non-root, serves the app with a strict CSP, routes any
#     path to the single page and proxies /api;
#   - the API sees the real client address through the proxy, and a forged
#     X-Real-IP is ignored both through nginx and directly;
#   - the notification stream passes through nginx unbuffered;
#   - Playwright drives two real browsers: a payment from one appears live
#     in the other, a refused payment shows its reason, sessions survive a
#     reload and end with "sign out everywhere";
#   - a webhook pointed at the stack's own services is refused on connect,
#     and the dashboard shows those deliveries, rotates and adds webhooks;
#   - sign-in and sign-out edge cases in a real browser: a lost refresh
#     answer, a duplicated tab, tokens dead at sign-out, an unreachable
#     server on reload. None may look like token theft to the server.
#
# Usage: devops/scripts/web-check.sh      (about 2 minutes)
# Requires: docker (with compose), curl, jq, uuidgen, node/npm (Playwright).
set -euo pipefail

. "$(dirname "$0")/lib.sh"
export COMPOSE_PROJECT_NAME=fincore-webcheck
export POSTGRES_PORT=55469 API_PORT=18780 API_METRICS_PORT=19790 WORKER_METRICS_PORT=19791 WEB_PORT=18781 MAILPIT_PORT=18785
export FINCORE_VERSION=${FINCORE_VERSION:-web-check}
BASE="http://127.0.0.1:$API_PORT" WEB="http://127.0.0.1:$WEB_PORT"
DC_PROFILES="web" LOG_SERVICES="web api"
compose_setup

echo "== build and start (api, worker, web, mailpit)"
compose_start 180 postgres api worker web mailpit nats

echo "== the web container"
WEB_ID=$(dc ps -q web)
check "runs as a non-root user" '[ "$(docker exec "$WEB_ID" id -u)" != 0 ]'
check "is healthy" 'until_ok 30 "[ \"\$(docker inspect -f {{.State.Health.Status}} $WEB_ID)\" = healthy ]"'
HDRS=$(curl -sI "$WEB/")
check "serves the app with a strict CSP" 'grep -qi "^content-security-policy: default-src '"'"'self'"'"'" <<<"$HDRS" && grep -qi "^x-frame-options: DENY" <<<"$HDRS"'
check "does not announce the nginx version" '! grep -qi "^server: nginx/" <<<"$HDRS"'
DEEP=$(curl -s "$WEB/accounts/anything")
check "any path serves the single page" 'grep -q "<div id=\"root\"></div>" <<<"$DEEP"'
ASSET=$(grep -o '/assets/[^"]*\.js' <<<"$DEEP" | head -1)
check "hashed assets are cacheable for good" 'grep -qi "cache-control: public, max-age=31536000, immutable" <<<"$(curl -sI "$WEB$ASSET")"'

echo "== users (fincorectl) and money (API)"
ADMIN=$(api_token Admin admin@web.test ADMIN)
ALICE=$(api_token Alice alice@web.test USER)
BOB=$(api_token Bob bob@web.test USER)
CAROL=$(api_token Carol carol@web.test USER)
api_token Dave dave@web.test USER >/dev/null
ALICE_PW="plum river quiet orbit" BOB_PW="seven lanterns over the bay" DAVE_PW="copper kites drift north"
set_password alice@web.test "$ALICE_PW"
set_password bob@web.test "$BOB_PW"
set_password dave@web.test "$DAVE_PW"
CAROL_PW="amber gulls over salt flats"
set_password carol@web.test "$CAROL_PW"
req POST /api/v1/accounts "$ALICE"; ALICE_ACCT=$(jq -r .account_id <<<"$BODY")
req POST /api/v1/accounts "$BOB"; BOB_ACCT=$(jq -r .account_id <<<"$BODY")
req POST /api/v1/accounts "$CAROL"; CAROL_ACCT=$(jq -r .account_id <<<"$BODY")
req POST "/api/v1/accounts/$ALICE_ACCT/topups" "$ADMIN" '{"amount":"1000.00","currency":"INR"}' "$(uuidgen)"
check "alice funded with ₹1,000.00" '[ "$CODE" = 201 ]'

echo "== through the proxy"
req GET "$WEB/api/v1/me" "$ALICE"
check "/api is proxied to the API" '[ "$CODE" = 200 ] && [ "$(jq -r .email <<<"$BODY")" = alice@web.test ]'
GATEWAY=$(docker network inspect "${COMPOSE_PROJECT_NAME}_default" -f '{{(index .IPAM.Config 0).Gateway}}')
login_ip() { owner_sql "SELECT host(ip_address) FROM audit_log WHERE action = 'auth.login' AND outcome = 'FAILURE' ORDER BY occurred_at DESC, id DESC LIMIT 1"; }
curl -s -o /dev/null -H 'X-Real-IP: 203.0.113.9' -H 'Content-Type: application/json' \
  -d '{"email":"alice@web.test","password":"wrong guess number one"}' "$WEB/api/v1/auth/login"
check "through nginx the API records the real client ($GATEWAY), not nginx and not a forged X-Real-IP" '[ "$(login_ip)" = "$GATEWAY" ]'
curl -s -o /dev/null -H 'X-Real-IP: 203.0.113.9' -H 'Content-Type: application/json' \
  -d '{"email":"alice@web.test","password":"wrong guess number two"}' "$BASE/api/v1/auth/login"
check "directly, a forged X-Real-IP is ignored (the client is not a trusted proxy)" '[ "$(login_ip)" = "$GATEWAY" ]'

echo "== the notification stream through nginx"
curl -sN --max-time 8 -H "Authorization: Bearer $CAROL" "$WEB/api/v1/notifications/stream" >"$WORK/stream" 2>/dev/null &
STREAM=$!
sleep 1
req POST "/api/v1/accounts/$CAROL_ACCT/topups" "$ADMIN" '{"amount":"5.00","currency":"INR"}' "$(uuidgen)"
check "carol's stream receives the top-up through nginx within 3 s (not buffered)" 'until_ok 3 "grep -q \"₹5.00 was added to your account.\" \"$WORK/stream\""'
kill "$STREAM" 2>/dev/null || true; wait "$STREAM" 2>/dev/null || true

echo "== VAPT findings (Phase 11d), each fixed and checked here"
H=$(curl -sI -H 'Host: evil.example' "$WEB/api")
check "F1 /api does not redirect to a Host-header or internal-port URL" '! grep -qi "^location:" <<<"$H" && grep -q " 404" <<<"$H"'
CT_CODE=$(curl -s -o "$WORK/ct" -w '%{http_code}' -H 'Content-Type: text/plain' \
  -d '{"email":"alice@web.test","password":"plum river quiet orbit"}' "$WEB/api/v1/auth/login")
check "F2 a text/plain body (cross-site form) is refused with 415" '[ "$CT_CODE" = 415 ] && grep -q UNSUPPORTED_MEDIA_TYPE "$WORK/ct"'
BIG=$(curl -s -o "$WORK/big" -w '%{http_code} %{content_type}' -H 'Content-Type: application/json' --data-binary @<(head -c 40000 /dev/zero | tr '\0' a) "$WEB/api/v1/auth/login")
check "F5 an oversized body gets the API's JSON error, not an nginx page ($BIG)" '[ "${BIG%% *}" = 413 ] && grep -q BODY_TOO_LARGE "$WORK/big"'
# Half a request, then silence: time until nginx closes the socket.
exec 3<>"/dev/tcp/127.0.0.1/$WEB_PORT"; printf 'GET / HTTP/1.1\r\nHost: x\r\n' >&3
START=$SECONDS; timeout 40 cat <&3 >/dev/null 2>&1 || true; SLOW=$((SECONDS - START)); exec 3>&-
check "F5 a slow-header client is cut off within 15 s (took $SLOW s)" '[ "$SLOW" -le 15 ]'
for _ in $(seq 1 105); do (printf 'POST /api/v1/auth/login HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{'; sleep 8) | nc 127.0.0.1 "$WEB_PORT" >/dev/null 2>&1 & done
sleep 2
LC=$(curl -s -o "$WORK/lc" -w '%{http_code}' "$WEB/api/v1/me")
check "F5 one address holding 100+ connections is refused (got $LC, JSON)" '[ "$LC" = 429 ] && grep -q RATE_LIMITED "$WORK/lc"'
wait 2>/dev/null || true
check "after the connection test, the address is served normally again" 'until_ok 15 "[ \"\$(curl -s -o /dev/null -w %{http_code} $WEB/)\" = 200 ]"'
HDRS=$(curl -sI "$WEB/")
check "F6 the page sets Permissions-Policy and Cross-Origin-Opener-Policy" 'grep -qi "^permissions-policy: camera=()" <<<"$HDRS" && grep -qi "^cross-origin-opener-policy: same-origin" <<<"$HDRS"'
check "F6 API answers forbid framing and active content" 'grep -qi "^content-security-policy: default-src .none.; frame-ancestors .none." <<<"$(curl -sI "$WEB/api/v1/me")"'
for svc in api worker web; do
  CID=$(dc ps -q "$svc")
  check "F4 $svc: read-only root, no capabilities, no-new-privileges" \
    '[ "$(docker inspect -f "{{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}}" "$CID")" = "true [ALL] [no-new-privileges:true]" ]'
done
# The nginx user owns its config directory; only the read-only root stops a
# compromised nginx from rewriting its own configuration.
check "F4 web: cannot rewrite its own nginx configuration" '! docker exec "$(dc ps -q web)" sh -c "echo x > /etc/nginx/conf.d/pwned.conf" 2>/dev/null'

echo "== webhooks: server-side request forgery inside the real network (ADR 0016)"
# Registration refuses internal names. The check that matters is on connect,
# after Docker's DNS has resolved the name: it is what stops a URL that
# passed registration and later resolves inside (DNS rebinding). Simulate
# that by re-pointing a registered endpoint at the stack's own services.
req POST /api/v1/webhooks "$CAROL" '{"url":"https://postgres:5432/"}'
check "registering an internal service name is refused" '[ "$CODE" = 400 ] && grep -q INVALID_WEBHOOK_URL <<<"$BODY"'
req POST /api/v1/webhooks "$CAROL" '{"url":"https://merchant.example.com/hooks"}'
HOOK=$(jq -r .webhook_id <<<"$BODY")
check "carol registers a public webhook" '[ "$CODE" = 201 ]'
mails_to() { curl -s -G "http://127.0.0.1:$MAILPIT_PORT/api/v1/search" --data-urlencode "query=to:$1 subject:\"$2\"" | jq -r '.messages_count // 0'; }
check "carol is emailed that a webhook was added (ADR 0017)" 'until_ok 15 "[ \"\$(mails_to carol@web.test \"a webhook was added\")\" = 1 ]"'
hook_refused() {
  [ "$(owner_sql "SELECT count(*) FROM webhook_deliveries d JOIN outbox_events e ON e.id = d.event_id
    WHERE e.aggregate_id = '$1' AND d.status <> 'delivered' AND d.attempts >= 1 AND d.last_error LIKE '%not allowed%'")" = 1 ]
}
for target in http://api:8080/healthz http://worker:9091/metrics http://postgres:5432/ http://169.254.169.254/latest/meta-data/; do
  owner_sql "UPDATE webhook_endpoints SET url = '$target' WHERE id = '$HOOK'" >/dev/null
  # A top-up to carol (her credit webhook); alice's balance is left for Playwright.
  req POST "/api/v1/accounts/$CAROL_ACCT/topups" "$ADMIN" '{"amount":"1.00","currency":"INR"}' "$(uuidgen)"
  P=$(jq -r .payment_id <<<"$BODY")
  check "a webhook re-pointed at $target is refused on connect, never sent" 'until_ok 12 "hook_refused $P"'
done
check "no webhook was ever delivered inside the network" '[ "$(owner_sql "SELECT count(*) FROM webhook_deliveries WHERE status = '"'"'delivered'"'"'")" = 0 ]'

echo "== Playwright: two browsers on the real stack"
E2E=$(cd "$ROOT/frontend" && WEB_URL="$WEB" ALICE_EMAIL=alice@web.test ALICE_PASSWORD="$ALICE_PW" ALICE_ACCT="$ALICE_ACCT" \
  BOB_EMAIL=bob@web.test BOB_PASSWORD="$BOB_PW" BOB_ACCT="$BOB_ACCT" \
  DAVE_EMAIL=dave@web.test DAVE_PASSWORD="$DAVE_PW" CAROL_EMAIL=carol@web.test CAROL_PASSWORD="$CAROL_PW" npx playwright test 2>&1; echo "exit=$?")
if grep -q "exit=0" <<<"$E2E"; then
  printf '%s\n' "$E2E" | grep -E "✓|passed" | sed 's/^/        /' || true
else
  printf '%s\n' "$E2E" | sed 's/^/        /' # the whole report: which test, where, and why
fi
check "every browser test passed" 'grep -q "exit=0" <<<"$E2E" && grep -qE "[0-9]+ passed" <<<"$E2E" && ! grep -qE "[0-9]+ failed" <<<"$E2E"'
check "no browser session was mistaken for a stolen one (no auth.refresh_reuse)" \
  '[ "$(owner_sql "SELECT count(*) FROM audit_log WHERE action = '"'"'auth.refresh_reuse'"'"'")" = 0 ]'

finish web-check
