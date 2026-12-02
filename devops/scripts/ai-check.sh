#!/usr/bin/env bash
# AI service check (Phase 9, ADR 0011): the Python service together with the
# real Go API, in containers, as deployed.
#   - an access token from the Go login is accepted by the AI service, and
#     "logout everywhere" in Go revokes it in the AI service at once;
#   - a real FAILED payment made through the Go API shows up in the analysis;
#   - read-only from the outside: the AI database login cannot write, the
#     container runs as non-root, and only the PUBLIC key is in its environment;
#   - database outage -> 503 and recovery; Prometheus discovers the service;
#   - synthetic history (Phase 9b) loads through the image's fincorectl as the
#     least-privilege login, reconciles, refuses a second load, and the AI
#     service profiles its accounts and ranks its anomalies (Phase 10).
#
# Usage: devops/scripts/ai-check.sh      (about 2 minutes)
# Requires: docker (with compose), curl, jq, uuidgen.
set -euo pipefail

. "$(dirname "$0")/lib.sh"
export COMPOSE_PROJECT_NAME=fincore-aicheck
export POSTGRES_PORT=55459 API_PORT=18680 API_METRICS_PORT=19690 WORKER_METRICS_PORT=19691
export AI_PORT=18690 AI_METRICS_PORT=19694 PROMETHEUS_PORT=19695 ALERTMANAGER_PORT=19696
export FINCORE_VERSION=${FINCORE_VERSION:-ai-check}
BASE="http://127.0.0.1:$API_PORT" AI="http://127.0.0.1:$AI_PORT" PROM="http://127.0.0.1:$PROMETHEUS_PORT"
DC_PROFILES="ai monitoring" LOG_SERVICES="ai api"
compose_setup

echo "== build and start (api, worker, ai, prometheus)"
compose_start 180 postgres api worker ai prometheus

echo "== the AI container"
AI_ID=$(dc ps -q ai)
check "runs as a non-root user" '[ "$(docker inspect -f "{{.Config.User}}" "$AI_ID")" = fincore-ai ]'
check "is healthy (its own HEALTHCHECK)" 'until_ok 30 "[ \"\$(docker inspect -f {{.State.Health.Status}} $AI_ID)\" = healthy ]"'
ENV=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$AI_ID")
check "has only the PUBLIC key, never the signing key" 'grep -q "^JWT_PUBLIC_KEY=$JWT_PUBLIC_KEY$" <<<"$ENV" && ! grep -q "$JWT_SIGNING_KEY" <<<"$ENV" && ! grep -q "^JWT_SIGNING_KEY=" <<<"$ENV"'
req GET "$AI/healthz"; check "healthz 200" '[ "$CODE" = 200 ]'
req GET "$AI/readyz"; check "readyz 200 (database reachable as the AI login)" '[ "$CODE" = 200 ]'
req GET "$AI/docs"; check "no API docs or schema exposed" '[ "$CODE" = 404 ]'
AH=$(curl -sI "$AI/healthz")
check "VAPT F3: no server banner; answers are no-store, nosniff, not frameable" \
  '! grep -qi "^server:" <<<"$AH" && grep -qi "^cache-control: no-store" <<<"$AH" && grep -qi "^x-content-type-options: nosniff" <<<"$AH" && grep -qi "^content-security-policy: default-src .none." <<<"$AH"'
check "VAPT F4: read-only root, no capabilities, no-new-privileges" \
  '[ "$(docker inspect -f "{{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}}" "$AI_ID")" = "true [ALL] [no-new-privileges:true]" ]'

echo "== the AI database login is read-only"
# Each -c runs in its own transaction, in one session (one -c with two
# statements would be a single, already read-only transaction).
ai_sql() { local a=(); for q in "$@"; do a+=(-c "$q"); done; dc exec -T postgres psql -U fincore_ai_login -d fincore -tA "${a[@]}" 2>&1 || true; }
check "cannot UPDATE balances" 'grep -qE "permission denied|read-only transaction" <<<"$(ai_sql "UPDATE accounts SET balance = balance + 1")"'
check "cannot read the users table" 'grep -q "permission denied" <<<"$(ai_sql "SELECT email FROM users LIMIT 1")"'
check "cannot write even with read-only switched off (privileges hold)" 'out=$(ai_sql "SET default_transaction_read_only = off" "SHOW transaction_read_only" "UPDATE accounts SET balance = balance + 1"); grep -q "^off$" <<<"$out" && grep -q "permission denied" <<<"$out"'
check "can read its views" '[ "$(ai_sql "SELECT count(*) FROM ai_users")" -ge 0 ] 2>/dev/null'

echo "== synthetic history (fincorectl in the image, app login)"
# It ends 30 days ago, outside the default 7-day windows checked below.
SYN_END=$(date -u -d '30 days ago' +%F)
SEED_OUT=$(dc run --rm -T fincorectl seed synthetic -seed 7 -users 40 -days 30 -end "$SYN_END" 2>&1 || true)
check "loads into the empty database and reconciles inside the load" 'grep -q "the books balance" <<<"$SEED_OUT"'
REC=$(dc run --rm -T fincorectl reconcile 2>&1 || true)
check "fincorectl reconcile: OK after the load" 'grep -q "^OK: the books balance" <<<"$REC"'
AGAIN=$(dc run --rm -T fincorectl seed synthetic -seed 8 -users 40 -days 30 -end "$SYN_END" 2>&1; echo "exit=$?")
check "a second load is refused (exit 2, database not empty)" 'grep -q "database is not empty" <<<"$AGAIN" && grep -q "exit=2" <<<"$AGAIN"'
SYN_ACCT=$(owner_sql "SELECT receiver_account_id FROM payments WHERE type = 'TRANSFER' GROUP BY 1 ORDER BY count(*) DESC, 1 LIMIT 1")

echo "== Go login -> AI service, and cross-service revocation"
ADMIN_API=$(api_token Admin admin@ai.test ADMIN); ALICE_API=$(api_token Alice alice@ai.test USER); BOB_API=$(api_token Bob bob@ai.test USER)
set_password admin@ai.test "plum river quiet orbit"; set_password alice@ai.test "harbour lantern violet 7"
login() { req POST /api/v1/auth/login "" "{\"email\":\"$1\",\"password\":\"$2\"}"; jq -r .access_token <<<"$BODY"; }
ADMIN_JWT=$(login admin@ai.test "plum river quiet orbit"); ALICE_JWT=$(login alice@ai.test "harbour lantern violet 7")
check "Go issued access tokens" '[ ${#ADMIN_JWT} -gt 100 ] && [ ${#ALICE_JWT} -gt 100 ]'

# A real FAILED payment through the Go API: alice has no money.
req POST /api/v1/accounts "$ALICE_API"; A=$(jq -r .account_id <<<"$BODY")
req POST /api/v1/accounts "$BOB_API"; B=$(jq -r .account_id <<<"$BODY")
req POST /api/v1/payments "$ALICE_API" "{\"sender_account_id\":\"$A\",\"receiver_account_id\":\"$B\",\"amount\":\"12.34\",\"currency\":\"INR\"}" "$(uuidgen)"
check "Go API recorded a FAILED payment (422 INSUFFICIENT_FUNDS)" '[ "$CODE" = 422 ]'

req GET "$AI/v1/analytics/failures" "$ADMIN_JWT"
check "Go-issued admin token accepted by the Python service" '[ "$CODE" = 200 ]'
check "the analysis shows that failed payment (1 x INSUFFICIENT_FUNDS, 12.34)" '[ "$(jq -c ".by_reason" <<<"$BODY")" = "[{\"reason\":\"INSUFFICIENT_FUNDS\",\"count\":1,\"amount\":\"12.34\",\"share_of_failures\":1.0}]" ]'
req GET "$AI/v1/analytics/accounts/$A" "$ADMIN_JWT"
check "profile of alice's account: 1 failed attempt (INSUFFICIENT_FUNDS, 12.34)" '[ "$(jq -c "[.sent.attempts, .sent.failed, .sent.failure_reasons, .sent.max_amount, .account.status]" <<<"$BODY")" = "[1,1,{\"INSUFFICIENT_FUNDS\":1},\"12.34\",\"ACTIVE\"]" ]'
req GET "$AI/v1/analytics/accounts/$SYN_ACCT?from=$(date -u -d '61 days ago' +%FT00:00:00Z)&to=${SYN_END}T00:00:00Z" "$ADMIN_JWT"
check "profile of the busiest synthetic account: dozens of payments received" '[ "$CODE" = 200 ] && [ "$(jq .received.attempts <<<"$BODY")" -gt 20 ]'
req GET "$AI/v1/analytics/anomalies?from=$(date -u -d '61 days ago' +%FT00:00:00Z)&to=${SYN_END}T00:00:00Z&limit=10" "$ADMIN_JWT"
check "anomaly ranking over the synthetic history (Isolation Forest in the image)" '[ "$CODE" = 200 ] && [ "$(jq ".anomalies | length" <<<"$BODY")" = 10 ] && [ "$(jq ".scored" <<<"$BODY")" -gt 200 ]'
check "...the top flags say why, in words" '[ "$(jq "[.anomalies[:5][] | select(.reasons | length > 0)] | length" <<<"$BODY")" -ge 3 ]'
req GET "$AI/v1/analytics/anomalies" "$ALICE_JWT"; check "...and is admin only" '[ "$CODE" = 403 ]'
req GET "$AI/v1/analytics/failures" "$ALICE_JWT"; check "a user's token gets 403" '[ "$CODE" = 403 ]'
req GET "$AI/v1/analytics/accounts/$A" "$ALICE_JWT"; check "...also for profiles (even of their own account)" '[ "$CODE" = 403 ]'
req GET "$AI/v1/analytics/failures" "$ADMIN_API"; check "API tokens (fct_) are not accepted by the AI service" '[ "$CODE" = 401 ]'
req POST /api/v1/auth/logout-all "$ADMIN_JWT"
check "logout-all in Go" '[ "$CODE" = 204 ]'
req GET "$AI/v1/analytics/failures" "$ADMIN_JWT"; check "...revokes the token in the AI service immediately" '[ "$CODE" = 401 ]'

echo "== outage and recovery"
dc stop -t 10 postgres >/dev/null 2>&1
req GET "$AI/readyz"; check "readyz 503 while the database is down" '[ "$CODE" = 503 ]'
req GET "$AI/healthz"; check "healthz stays 200" '[ "$CODE" = 200 ]'
dc start postgres >/dev/null 2>&1
check "recovers by itself" 'until_ok 60 "req GET $AI/readyz \"\"; [ \"\$CODE\" = 200 ]"'
ADMIN_JWT=$(login admin@ai.test "plum river quiet orbit")
req GET "$AI/v1/analytics/failures" "$ADMIN_JWT"; check "analysis works again after recovery" '[ "$CODE" = 200 ]'

echo "== observability"
METRICS=$(curl -s "http://127.0.0.1:$AI_METRICS_PORT/metrics")
check "exposes metrics labelled by route template" 'grep -q "fincore_ai_http_requests_total{method=\"GET\",route=\"/v1/analytics/failures\",status=\"200\"}" <<<"$METRICS"'
check "Prometheus discovers it by DNS and scrapes it" 'until_ok 60 "[ \"\$(curl -s $PROM/api/v1/targets | jq -r \"[.data.activeTargets[] | select(.labels.job == \\\"fincore-ai\\\") | .health] | first\")\" = up ]"'
LOGS=$(dc logs --no-color ai 2>&1)
check "no token or password in the AI service log" '! grep -qE "eyJ|fct_|plum river quiet orbit" <<<"$LOGS"'
check "logs are JSON with request IDs" 'grep -q "\"request_id\": \"req_" <<<"$LOGS"'

finish ai-check
