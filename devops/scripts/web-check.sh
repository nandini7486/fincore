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
#   - sign-in and sign-out edge cases in a real browser: a lost refresh
#     answer, a duplicated tab, tokens dead at sign-out, an unreachable
#     server on reload. None may look like token theft to the server.
#
# Usage: devops/scripts/web-check.sh      (about 2 minutes)
# Requires: docker (with compose), curl, jq, uuidgen, node/npm (Playwright).
set -euo pipefail

. "$(dirname "$0")/lib.sh"
export COMPOSE_PROJECT_NAME=fincore-webcheck
export POSTGRES_PORT=55469 API_PORT=18780 API_METRICS_PORT=19790 WORKER_METRICS_PORT=19791 WEB_PORT=18781
export FINCORE_VERSION=${FINCORE_VERSION:-web-check}
BASE="http://127.0.0.1:$API_PORT" WEB="http://127.0.0.1:$WEB_PORT"
DC_PROFILES="web" LOG_SERVICES="web api"
compose_setup

echo "== build and start (api, worker, web)"
compose_start 180 postgres api worker web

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

echo "== Playwright: two browsers on the real stack"
E2E=$(cd "$ROOT/frontend" && WEB_URL="$WEB" ALICE_EMAIL=alice@web.test ALICE_PASSWORD="$ALICE_PW" ALICE_ACCT="$ALICE_ACCT" \
  BOB_EMAIL=bob@web.test BOB_PASSWORD="$BOB_PW" BOB_ACCT="$BOB_ACCT" \
  DAVE_EMAIL=dave@web.test DAVE_PASSWORD="$DAVE_PW" npx playwright test 2>&1; echo "exit=$?")
printf '%s\n' "$E2E" | grep -E "✓|✘|passed|failed|Error" | sed 's/^/        /' || true
check "every browser test passed" 'grep -q "exit=0" <<<"$E2E" && grep -qE "[0-9]+ passed" <<<"$E2E" && ! grep -qE "[0-9]+ failed" <<<"$E2E"'
check "no browser session was mistaken for a stolen one (no auth.refresh_reuse)" \
  '[ "$(owner_sql "SELECT count(*) FROM audit_log WHERE action = '"'"'auth.refresh_reuse'"'"'")" = 0 ]'

finish web-check
