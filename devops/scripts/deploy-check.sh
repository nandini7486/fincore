#!/usr/bin/env bash
# Deployment check (Phase 13c, ADR 0019): the hosted configuration
# (devops/deploy) run on this machine, with Caddy's local CA instead of
# Let's Encrypt and high ports instead of 80/443.
#   - Compose refuses to start with any secret missing;
#   - only Caddy is reachable beyond the machine; everything else is on
#     127.0.0.1;
#   - https works, http redirects, HSTS, no server banner, body limit;
#   - the client address survives Caddy -> nginx -> API, and a forged
#     X-Real-IP is ignored;
#   - payments, notifications and live scoring work through it;
#   - no local default password reaches a container; tokens stay out of
#     Caddy's log;
#   - the nightly backup produces a dump that restores;
#   - every image the server builds or pulls exists for arm64 (Oracle's free
#     Ampere VM).
#
# Usage: devops/scripts/deploy-check.sh      (about 3 minutes)
# Requires: docker (with compose), curl, jq, uuidgen, openssl.
set -euo pipefail

. "$(dirname "$0")/lib.sh"
export COMPOSE_PROJECT_NAME=fincore-deploycheck
export POSTGRES_PORT=55471 API_PORT=18780 API_METRICS_PORT=19780 WORKER_METRICS_PORT=19781
export AI_PORT=18790 AI_METRICS_PORT=19794 WEB_PORT=18781 MAILPIT_PORT=18725
export PROMETHEUS_PORT=19795 ALERTMANAGER_PORT=19796 GRAFANA_PORT=13780
export PUBLIC_HTTP_PORT=18880 PUBLIC_HTTPS_PORT=18443
export FINCORE_VERSION=${FINCORE_VERSION:-deploy-check}
LOG_SERVICES="caddy web api worker ai"
ENV_FILE=""

dc() {
  docker compose -f "$ROOT/devops/docker-compose.yml" -f "$ROOT/devops/deploy/docker-compose.prod.yml" \
    --env-file "$ENV_FILE" --profile web --profile ai --profile monitoring "$@"
}
compose_setup
ENV_FILE="$WORK/.env.prod"
SECRETS=(POSTGRES_PASSWORD APP_DB_PASSWORD WORKER_DB_PASSWORD AI_DB_PASSWORD NATS_WORKER_PASSWORD NATS_AI_PASSWORD GRAFANA_ADMIN_PASSWORD)
{
  echo "FINCORE_DOMAIN=localhost"
  echo "CADDY_GLOBAL_OPTIONS=local_certs"
  for s in "${SECRETS[@]}"; do echo "$s=$(openssl rand -hex 24)"; done
} >"$ENV_FILE"
HTTPS="https://localhost:$PUBLIC_HTTPS_PORT"

echo "== configuration"
docker build -q -f "$ROOT/devops/docker/Dockerfile" -t "fincore:$FINCORE_VERSION" "$ROOT" >/dev/null
KEY=$(docker run --rm --entrypoint /app/fincorectl "fincore:$FINCORE_VERSION" jwt-key generate)
PUB=$(printf '%s\n' "$KEY" | docker run --rm -i --entrypoint /app/fincorectl "fincore:$FINCORE_VERSION" jwt-key public)
printf 'JWT_SIGNING_KEY=%s\nJWT_PUBLIC_KEY=%s\n' "$KEY" "$PUB" >>"$ENV_FILE"
check "the full configuration is valid" 'dc config -q 2>/dev/null'
MISSING_OK=0
for s in "${SECRETS[@]}" JWT_SIGNING_KEY JWT_PUBLIC_KEY FINCORE_DOMAIN; do
  grep -v "^$s=" "$ENV_FILE" >"$WORK/partial.env"
  out=$(docker compose -f "$ROOT/devops/docker-compose.yml" -f "$ROOT/devops/deploy/docker-compose.prod.yml" \
    --env-file "$WORK/partial.env" --profile web --profile ai --profile monitoring config -q 2>&1 || true)
  if grep -q "set $s in .env.prod" <<<"$out"; then MISSING_OK=$((MISSING_OK + 1)); else echo "    accepted without $s: $out"; fi
done
check "Compose refuses to start without each of the 9 secrets or the domain" '[ "$MISSING_OK" = 10 ]'
CFG=$(dc config --format json)
check "only Caddy publishes beyond 127.0.0.1" \
  '[ "$(jq -r "[.services | to_entries[] | select(any(.value.ports[]?; (.host_ip // \"\") != \"127.0.0.1\")) | .key] | join(\",\")" <<<"$CFG")" = caddy ]'
check "...and it publishes only http and https" '[ "$(jq -c "[.services.caddy.ports[].target] | sort" <<<"$CFG")" = "[80,443]" ]'
check "no local default password left in the configuration" '! grep -q "local_dev" <<<"$CFG"'

echo "== start (build, all profiles, Caddy with its local CA)"
dc --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
dc build --quiet
dc up -d --wait --wait-timeout 300 >"$WORK/up.log" 2>&1 || { fail "stack started"; grep -iE "error|fail|unhealthy" "$WORK/up.log" | tail -20; dc ps -a; exit 1; }
pass "stack started"
CADDY_ID=$(dc ps -q caddy)
CADDY_HC=$(docker inspect -f "{{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.CapAdd}} {{.HostConfig.SecurityOpt}}" "$CADDY_ID")
check "Caddy: read-only root, only NET_BIND_SERVICE, no-new-privileges ($CADDY_HC)" \
  '[ "$(docker inspect -f "{{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.CapAdd}} {{.HostConfig.SecurityOpt}}" "$CADDY_ID")" = "true [ALL] [CAP_NET_BIND_SERVICE] [no-new-privileges:true]" ]'
check "no container received a local default password" \
  '! for c in $(dc ps -q); do docker inspect -f "{{range .Config.Env}}{{println .}}{{end}}" "$c"; done | grep -q local_dev'

echo "== https in front"
check "https answers (certificate from the local CA)" 'until_ok 60 "curl -sk -o /dev/null -w %{http_code} $HTTPS/ | grep -q 200"'
CERT=$(echo | openssl s_client -connect "localhost:$PUBLIC_HTTPS_PORT" -servername localhost 2>/dev/null | openssl x509 -noout -issuer 2>/dev/null || true)
check "...for the configured domain, issued by Caddy's CA (Let's Encrypt on the server)" 'grep -q "Caddy Local Authority" <<<"$CERT"'
H=$(curl -sk -D - -o "$WORK/index.html" "$HTTPS/")
check "the dashboard is served" 'grep -q "<div id=\"root\">" "$WORK/index.html"'
check "HSTS, no-referrer, and no Server header" 'grep -qi "^strict-transport-security: max-age=31536000" <<<"$H" && grep -qi "^referrer-policy: no-referrer" <<<"$H" && ! grep -qi "^server:" <<<"$H"'
R=$(curl -s -D - -o /dev/null "http://localhost:$PUBLIC_HTTP_PORT/api/v1/accounts")
check "http redirects to https" 'grep -qE "^HTTP/1.1 30[18]" <<<"$R" && grep -qi "^location: https://localhost" <<<"$R"'
BIG=$(head -c 100000 /dev/zero | tr '\0' a)
check "a 100 KB body is refused before the API" '[ "$(curl -sk -o /dev/null -w %{http_code} -X POST -H "Content-Type: application/json" --data "{\"x\":\"$BIG\"}" "$HTTPS/api/v1/auth/login")" = 413 ]'

echo "== the app through https"
WORK_BASE=$HTTPS
api_token() { dc run --rm -T fincorectl user create -name "$1" -email "$2" -role "$3" 2>/dev/null | sed -n 's/^API token: //p'; }
set_password() { printf '%s\n' "$2" | dc run --rm -T fincorectl user set-password -email "$1" >/dev/null 2>&1; }
ADMIN_API=$(api_token Admin admin@deploy.test ADMIN); ALICE_API=$(api_token Alice alice@deploy.test USER); BOB_API=$(api_token Bob bob@deploy.test USER)
set_password alice@deploy.test "copper meadow north 42"
check "users created with fincorectl" '[ -n "$ADMIN_API" ] && [ -n "$ALICE_API" ] && [ -n "$BOB_API" ]'
hreq() { # METHOD PATH TOKEN [BODY] [KEY] [EXTRA_HEADER]
  local args=(-sk -X "$1" -o "$WORK/body" -w '%{http_code}')
  [ -n "${3:-}" ] && args+=(-H "Authorization: Bearer $3")
  [ -n "${5:-}" ] && args+=(-H "Idempotency-Key: $5")
  [ -n "${6:-}" ] && args+=(-H "$6")
  [ -n "${4:-}" ] && args+=(-H 'Content-Type: application/json' -d "$4")
  CODE=$(curl "${args[@]}" "$WORK_BASE$2" || echo 000); BODY=$(cat "$WORK/body")
}
hreq POST /api/v1/auth/login "" '{"email":"alice@deploy.test","password":"copper meadow north 42"}' "" "X-Real-IP: 203.0.113.7"
ALICE_JWT=$(jq -r .access_token <<<"$BODY")
check "password login over https" '[ "$CODE" = 200 ] && [ ${#ALICE_JWT} -gt 100 ]'
# The address Caddy saw for that login (Docker's bridge, for a client on this machine).
GW=$(dc logs --no-color caddy 2>/dev/null | grep '"uri":"/api/v1/auth/login"' | grep '"status":200' | tail -1 | sed -n 's/.*"remote_ip":"\([^"]*\)".*/\1/p' || true)
IP=$(dc exec -T postgres psql -U fincore -d fincore -tAc "SELECT host(ip_address) FROM audit_log WHERE action = 'auth.login' ORDER BY id DESC LIMIT 1" || true)
check "the audit log has the client's address ($GW), not Caddy's, nginx's or a forged one ($IP)" '[ -n "$GW" ] && [ "$IP" = "$GW" ] && [ "$IP" != 203.0.113.7 ] && [ "$IP" != 172.30.57.20 ] && [ "$IP" != 172.30.57.10 ]'
hreq POST /api/v1/accounts "$ALICE_API"; A=$(jq -r .account_id <<<"$BODY")
hreq POST /api/v1/accounts "$BOB_API"; B=$(jq -r .account_id <<<"$BODY")
hreq POST "/api/v1/accounts/$A/topups" "$ADMIN_API" '{"amount":"100.00","currency":"INR"}' "$(uuidgen)"
check "top-up over https" '[ "$CODE" = 201 ]'
hreq POST /api/v1/payments "$ALICE_JWT" "{\"sender_account_id\":\"$A\",\"receiver_account_id\":\"$B\",\"amount\":\"25.00\",\"currency\":\"INR\"}" "$(uuidgen)"
check "payment over https with a password-login token" '[ "$CODE" = 201 ]'
check "bob is notified (worker running)" 'until_ok 30 "hreq GET /api/v1/notifications $BOB_API; [ \"\$(jq \".notifications | length\" <<<\"\$BODY\")\" -ge 1 ]"'
SSE=$(curl -sk -N --max-time 3 -H "Authorization: Bearer $ALICE_JWT" "$HTTPS/api/v1/notifications/stream" || true)
check "the live notification stream passes through Caddy unbuffered" 'grep -q "^: " <<<"$SSE" || grep -q "^event:\|^data:\|^retry:" <<<"$SSE"'
check "the payment reached NATS and the AI service scored it" 'until_ok 60 "curl -s http://127.0.0.1:$AI_METRICS_PORT/metrics | grep -qE \"^fincore_ai_live_events_total[{]result=\\\"(clean|flagged)\\\"[}] [1-9]\""'
check "an email receipt is in Mailpit (private, 127.0.0.1)" 'until_ok 30 "curl -s http://127.0.0.1:$MAILPIT_PORT/api/v1/messages | jq -e \".total >= 1\" >/dev/null"'
CLOG=$(dc logs --no-color caddy 2>&1)
check "Caddy logs requests as JSON without tokens or passwords" 'grep -q "\"uri\":\"/api/v1/payments\"" <<<"$CLOG" && ! grep -qE "$ALICE_JWT|${ALICE_API:0:20}|copper meadow" <<<"$CLOG"'

echo "== backup and restore"
BK="$WORK/backups"
backup() { FINCORE_ROOT="$ROOT" FINCORE_ENV_FILE="$ENV_FILE" BACKUP_DIR="$BK" BACKUP_KEEP=2 "$ROOT/devops/deploy/backup.sh"; }
BOUT=$(backup 2>&1 || true)
DUMP=$(ls -1t "$BK"/fincore-*.sql.gz 2>/dev/null | head -1)
check "backup writes a compressed dump" '[ -n "$DUMP" ] && grep -q "backup " <<<"$BOUT" && [ "$(stat -c %a "$DUMP")" = 600 ]'
dc exec -T postgres psql -U fincore -d postgres -qc "CREATE DATABASE restore_check" >/dev/null
gunzip -c "$DUMP" | dc exec -T postgres psql -U fincore -d restore_check -q >/dev/null 2>&1 || true
check "the dump restores: same payments and ledger" '[ "$(dc exec -T postgres psql -U fincore -d restore_check -tAc "SELECT count(*), sum(amount) FROM ledger_entries")" = "$(dc exec -T postgres psql -U fincore -d fincore -tAc "SELECT count(*), sum(amount) FROM ledger_entries")" ]'
for _ in 1 2; do sleep 1; backup >/dev/null 2>&1 || true; done
check "only the newest backups are kept" '[ "$(ls -1 "$BK"/fincore-*.sql.gz | wc -l)" = 2 ]'

echo "== arm64 (Oracle Ampere)"
IMAGES="postgres:16-alpine nats:2.15.3-alpine axllent/mailpit:v1.34.1 caddy:2.10.2-alpine golang:1.26-alpine gcr.io/distroless/static-debian12:nonroot python:3.13-slim node:24.11.1-alpine nginxinc/nginx-unprivileged:1.29.3-alpine prom/prometheus:v3.16.0 prom/alertmanager:v0.35.1 grafana/grafana:13.3.2"
NO_ARM=""
for img in $IMAGES; do
  out=$(docker buildx imagetools inspect "$img" 2>&1 || true) # captured: grep -q in a pipe can SIGPIPE the producer
  grep -q "linux/arm64" <<<"$out" || NO_ARM="$NO_ARM $img"
done
check "every base and service image exists for linux/arm64" '[ -z "$NO_ARM" ] || { echo "    missing:$NO_ARM"; false; }'
check "every compiled Python dependency has an aarch64 wheel (no compiler on the server)" \
  '! for p in numpy scipy scikit-learn psycopg-binary; do grep -A200 "^name = \"$p\"" "$ROOT/ai-service/uv.lock" | grep -q "manylinux.*aarch64" || echo "$p"; done | grep -q .'
check "the Go build is pure Go (CGO off), so it compiles on arm64" 'grep -q "CGO_ENABLED=0" "$ROOT/devops/docker/Dockerfile" && (cd "$ROOT/backend" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /dev/null ./cmd/...)'

finish deploy-check
