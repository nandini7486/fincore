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
#     service profiles its accounts and ranks its anomalies (Phase 10);
#   - live scoring (Phase 13b, ADR 0018): payments made through the Go API go
#     worker -> NATS JetStream -> AI service, a burst is flagged as it happens,
#     and a NATS outage loses nothing.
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
DC_PROFILES="ai monitoring" LOG_SERVICES="ai api worker nats"
compose_setup

echo "== build and start (api, worker, nats, ai, prometheus)"
compose_start 180 postgres nats api worker ai prometheus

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

echo "== live scoring: Go API -> worker -> NATS -> AI service (ADR 0018)"
live_connected() { req GET "$AI/v1/analytics/live" "$ADMIN_JWT"; [ "$(jq -r .connected <<<"$BODY")" = true ]; }
live_flagged() { # PAYMENT_ID: flagged for the burst rule
  req GET "$AI/v1/analytics/live" "$ADMIN_JWT"
  jq -e --arg p "$1" '.flagged[] | select(.payment_id == $p) | .reasons[] | select(test("transfers by the sender within 10 minutes"))' <<<"$BODY" >/dev/null
}
ai_events() { # RESULTS (regex): sum of fincore_ai_live_events_total for them
  curl -s "http://127.0.0.1:$AI_METRICS_PORT/metrics" |
    awk -v re="^fincore_ai_live_events_total[{]result=\"($1)\"[}]" '$0 ~ re {n += $2} END {print n + 0}'
}
stream_rows() { owner_sql "SELECT count(*) FROM stream_messages WHERE status = '$1' ${2:-}"; }
money_events() { owner_sql "SELECT count(*) FROM outbox_events WHERE event_type IN ('payment.succeeded', 'topup.succeeded')"; }
worker_metric() { curl -s "http://127.0.0.1:$WORKER_METRICS_PORT/metrics" | grep -qE "^$1\$"; }

NATS_ID=$(dc ps -q nats)
check "NATS is healthy, hardened and not published to the host" \
  '[ "$(docker inspect -f "{{.State.Health.Status}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}}" "$NATS_ID")" = "healthy true [ALL]" ] && [ -z "$(docker port "$NATS_ID")" ]'
ADMIN_JWT=$(login admin@ai.test "plum river quiet orbit")
check "the AI service is reading from NATS" 'until_ok 60 live_connected'
req POST "/api/v1/accounts/$A/topups" "$ADMIN_API" '{"amount":"5000.00","currency":"INR"}' "$(uuidgen)"
check "alice topped up" '[ "$CODE" = 201 ]'
# Ten transfers within a minute: the burst rule fires from the eighth.
LAST="" OK=0
for i in $(seq 1 10); do
  req POST /api/v1/payments "$ALICE_API" "{\"sender_account_id\":\"$A\",\"receiver_account_id\":\"$B\",\"amount\":\"1.0$((i % 10))\",\"currency\":\"INR\"}" "$(uuidgen)"
  if [ "$CODE" = 201 ]; then OK=$((OK + 1)); LAST=$(jq -r .payment_id <<<"$BODY"); fi
done
check "ten transfers succeeded" '[ "$OK" = 10 ]'
check "the worker published every payment event, none left pending" 'until_ok 30 "[ \"\$(stream_rows published)\" = \"\$(money_events)\" ] && [ \"\$(stream_rows pending)\" = 0 ]"'
check "the burst is flagged by the AI service as it happens" 'until_ok 30 "live_flagged $LAST"'
req GET "$AI/v1/analytics/live" "$ALICE_JWT"; check "...and only admins see the flags" '[ "$CODE" = 403 ]'
check "AI metrics: the 10 transfers scored, at least 3 flagged, none refused" \
  'until_ok 20 "[ \$(ai_events \"clean|flagged\") = 10 ]" && [ "$(ai_events flagged)" -ge 3 ] && [ "$(ai_events "invalid|error")" = 0 ]'
check "worker metrics: connected to NATS, nothing pending" \
  'worker_metric "fincore_stream_connected 1" && worker_metric "fincore_stream_pending_messages 0" && worker_metric "fincore_stream_publish_total[{]result=\"published\"[}] [0-9]+"'

echo "== NATS outage: payments wait in the database and go out afterwards"
dc stop -t 10 nats >/dev/null 2>&1
req POST /api/v1/payments "$BOB_API" "{\"sender_account_id\":\"$B\",\"receiver_account_id\":\"$A\",\"amount\":\"2.00\",\"currency\":\"INR\"}" "$(uuidgen)"
check "payments still succeed while NATS is down" '[ "$CODE" = 201 ]'
check "...and the event waits, with the error recorded" 'until_ok 30 "[ \"\$(stream_rows pending \"AND last_error IS NOT NULL\")\" = 1 ]"'
check "the worker reports it is disconnected" 'until_ok 20 "worker_metric \"fincore_stream_connected 0\""'
dc start nats >/dev/null 2>&1
check "after NATS returns the event is published" 'until_ok 90 "[ \"\$(stream_rows pending)\" = 0 ]"'
check "...and the AI service scores it (the stream survived the restart)" 'until_ok 90 "[ \$(ai_events \"clean|flagged\") = 11 ]"'
LOGS_W=$(dc logs --no-color worker nats ai 2>&1)
check "no NATS password in the worker, NATS or AI logs" '! grep -qE "fincore_nats_(worker|ai)_local_dev" <<<"$LOGS_W"'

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
