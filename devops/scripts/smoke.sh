#!/usr/bin/env bash
# End-to-end smoke test: builds the real binaries, creates a fresh database,
# starts the API and the worker, exercises every endpoint over HTTP
# (including notifications delivered by the worker), then reconciles.
#
# It is the gate before starting a new phase: everything built so far must
# still work through the real server, not only in unit tests.
#
# Usage:
#   FINCORE_ADMIN_DATABASE_URL=postgres://user:pass@localhost:5432/postgres devops/scripts/smoke.sh
#
# The admin URL must allow CREATE DATABASE. A throwaway database is created
# and dropped. Requires: go, curl, jq, uuidgen.
set -euo pipefail

: "${FINCORE_ADMIN_DATABASE_URL:?set FINCORE_ADMIN_DATABASE_URL (a server where you may CREATE DATABASE)}"
for tool in go curl jq uuidgen psql; do
  command -v "$tool" >/dev/null || { echo "missing required tool: $tool" >&2; exit 2; }
done

. "$(dirname "$0")/lib.sh"
WORK=$(mktemp -d)
DB="fincore_smoke_$(date +%s)_$$"
PORT=${FINCORE_SMOKE_PORT:-18181}
BASE="http://127.0.0.1:$PORT"
API_PID=""
WORKER_PID=""

# Swap the database name in the admin URL.
DATABASE_URL=$(python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$FINCORE_ADMIN_DATABASE_URL" "$DB")
export DATABASE_URL HTTP_ADDR="127.0.0.1:$PORT"
# Metrics are covered by compose-check.sh; use free ports here so a busy
# 9090/9091 on this machine cannot break the smoke test.
export METRICS_ADDR="127.0.0.1:0"
# The local webhook receiver below is on 127.0.0.1: allow it, and only it
# (ADR 0016). Production leaves this empty.
export WEBHOOK_DEV_HOSTS=127.0.0.1
SINK_PID=""
MAIL_PID=""

cleanup() {
  [ -n "$API_PID" ] && kill "$API_PID" 2>/dev/null && wait "$API_PID" 2>/dev/null || true
  [ -n "$WORKER_PID" ] && kill "$WORKER_PID" 2>/dev/null && wait "$WORKER_PID" 2>/dev/null || true
  [ -n "$SINK_PID" ] && kill "$SINK_PID" 2>/dev/null && wait "$SINK_PID" 2>/dev/null || true
  [ -n "$MAIL_PID" ] && kill "$MAIL_PID" 2>/dev/null && wait "$MAIL_PID" 2>/dev/null || true
  psql "$FINCORE_ADMIN_DATABASE_URL" -qc "DROP DATABASE IF EXISTS $DB WITH (FORCE)" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

# req METHOD PATH TOKEN [BODY] [IDEMPOTENCY_KEY] -> sets CODE, BODY, HDRS
# (lib.sh's req plus the response headers)
req() {
  local method=$1 path=$2 token=$3 body=${4:-} key=${5:-}
  local args=(-s -X "$method" -o "$WORK/body" -D "$WORK/hdrs" -w '%{http_code}')
  [ -n "$token" ] && args+=(-H "Authorization: Bearer $token")
  [ -n "$key" ] && args+=(-H "Idempotency-Key: $key")
  [ -n "$body" ] && args+=(-H 'Content-Type: application/json' -d "$body")
  CODE=$(curl "${args[@]}" "$BASE$path")
  BODY=$(cat "$WORK/body")
  HDRS=$(tr -d '\r' <"$WORK/hdrs")
}

# expect DESCRIPTION WANT_CODE [JQ_FILTER EXPECTED]
expect() {
  local desc=$1 want=$2
  if [ "$CODE" != "$want" ]; then
    fail "$desc (HTTP $CODE, want $want): $BODY"
    return
  fi
  if [ $# -ge 4 ]; then
    local got
    got=$(jq -r "$3" <<<"$BODY" 2>/dev/null || echo "<invalid json>")
    if [ "$got" != "$4" ]; then
      fail "$desc ($3 = '$got', want '$4')"
      return
    fi
  fi
  pass "$desc"
}

echo "== build"
(cd "$ROOT/backend" && go build -o "$WORK/api" ./cmd/api && go build -o "$WORK/migrate" ./cmd/migrate && go build -o "$WORK/fincorectl" ./cmd/fincorectl && go build -o "$WORK/worker" ./cmd/worker)

echo "== fresh database $DB"
psql "$FINCORE_ADMIN_DATABASE_URL" -qc "CREATE DATABASE $DB" >/dev/null
"$WORK/migrate" up >/dev/null

token() { "$WORK/fincorectl" user create -name "$1" -email "$2" -role "$3" | sed -n 's/^API token: //p'; }
ADMIN=$(token Admin admin@smoke.test ADMIN)
ALICE=$(token Alice alice@smoke.test USER)
BOB=$(token Bob bob@smoke.test USER)
MALLORY=$(token Mallory mallory@smoke.test USER)

# Password login (ADR 0007): a signing key for the API, and a password for
# alice, given on stdin so it never appears in argv or shell history.
JWT_SIGNING_KEY=$("$WORK/fincorectl" jwt-key generate)
export JWT_SIGNING_KEY
ALICE_PW="smoke-test password $RANDOM$RANDOM"
printf '%s\n' "$ALICE_PW" | "$WORK/fincorectl" user set-password -email alice@smoke.test >/dev/null

echo "== start API on :$PORT"
"$WORK/api" >"$WORK/api.log" 2>&1 &
API_PID=$!
for _ in $(seq 1 50); do curl -sf "$BASE/readyz" >/dev/null && break; sleep 0.1; done

echo "== start SMTP sink and worker"
# A minimal SMTP server (stdlib only) that records every message's envelope
# and raw bytes, so the email checks below see exactly what was sent.
MAIL_PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
cat >"$WORK/smtpsink.py" <<'PY'
import base64, json, socketserver, sys
out = open(sys.argv[2], "a")
class H(socketserver.StreamRequestHandler):
    def handle(self):
        def w(s): self.wfile.write((s + "\r\n").encode())
        w("220 smoke-sink ESMTP")
        frm, rcpts = None, []
        while line := self.rfile.readline():
            cmd = line.decode("utf-8", "replace").rstrip("\r\n")
            verb = cmd[:4].upper()
            if verb == "EHLO":
                w("250-smoke-sink"); w("250 8BITMIME")
            elif verb == "MAIL":
                frm = cmd; w("250 ok")
            elif verb == "RCPT":
                rcpts.append(cmd); w("250 ok")
            elif verb == "DATA":
                w("354 go ahead")
                data = b""
                while (l := self.rfile.readline()) not in (b".\r\n", b""):
                    data += l[1:] if l.startswith(b"..") else l
                out.write(json.dumps({"from": frm, "rcpts": rcpts, "data": base64.b64encode(data).decode()}) + "\n")
                out.flush()
                rcpts = []; w("250 queued")
            elif verb == "QUIT":
                w("221 bye"); return
            else:
                w("250 ok")
class S(socketserver.ThreadingTCPServer):
    allow_reuse_address = daemon_threads = True
S(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
: >"$WORK/mail.jsonl"
python3 -I "$WORK/smtpsink.py" "$MAIL_PORT" "$WORK/mail.jsonl" &
MAIL_PID=$!
WORKER_POLL_INTERVAL=200ms SMTP_ADDR="127.0.0.1:$MAIL_PORT" SMTP_FROM=receipts@smoke.test SMTP_TLS=none \
  "$WORK/worker" >"$WORK/worker.log" 2>&1 &
WORKER_PID=$!

echo "== health"
req GET /healthz ""; expect "GET /healthz" 200 .status ok
req GET /readyz ""; expect "GET /readyz" 200 .status ready

echo "== authentication"
req GET /api/v1/me ""; expect "no token -> 401" 401 .error.code UNAUTHENTICATED
req GET /api/v1/me "fct_forged"; expect "forged token -> 401" 401
req GET /api/v1/me "$ALICE"; expect "valid token -> 200" 200 .email alice@smoke.test

echo "== accounts"
req POST /api/v1/accounts "$ALICE"; expect "create account" 201 .balance 0.00
A=$(jq -r .account_id <<<"$BODY")
req POST /api/v1/accounts "$BOB" '{"currency":"INR"}'; expect "create account with currency" 201 .currency INR
B=$(jq -r .account_id <<<"$BODY")
req POST /api/v1/accounts "$ALICE" '{"currency":"USD"}'; expect "unsupported currency -> 400" 400 .error.code UNSUPPORTED_CURRENCY
req POST /api/v1/accounts "$ALICE" '{"balance":"1000000.00"}'; expect "client-chosen balance rejected" 400 .error.code INVALID_REQUEST
req GET "/api/v1/accounts/$A" "$ALICE"; expect "owner reads account" 200 .account_id "$A"
req GET "/api/v1/accounts/$A" "$MALLORY"; expect "other user -> 404" 404 .error.code ACCOUNT_NOT_FOUND

echo "== top-ups"
req POST "/api/v1/accounts/$A/topups" "$ADMIN" '{"amount":"1000.00","currency":"INR"}' "$(uuidgen)"; expect "admin top-up" 201 .type TOPUP
req POST "/api/v1/accounts/$A/topups" "$ALICE" '{"amount":"1.00","currency":"INR"}' "$(uuidgen)"; expect "non-admin top-up -> 403" 403 .error.code FORBIDDEN

echo "== payments"
pay() { printf '{"sender_account_id":"%s","receiver_account_id":"%s","amount":"%s","currency":"INR"}' "$1" "$2" "$3"; }
req POST /api/v1/payments "$ALICE" "$(pay "$A" "$B" 250.50)" "$(uuidgen)"; expect "transfer" 201 .amount 250.50
P1=$(jq -r .payment_id <<<"$BODY")
req POST /api/v1/payments "$ALICE" "$(pay "$A" "$B" 5000.00)" "$(uuidgen)"; expect "insufficient funds -> 422" 422 .error.code INSUFFICIENT_FUNDS
req POST /api/v1/payments "$MALLORY" "$(pay "$A" "$B" 1.00)" "$(uuidgen)"; expect "spending someone else's account -> 404" 404
req POST /api/v1/payments "$ALICE" "$(pay "$A" "$B" 1.005)" "$(uuidgen)"; expect "three decimals -> 400" 400 .error.code INVALID_AMOUNT
req POST /api/v1/payments "$ALICE" "$(pay "$A" "$B" 1.00)"; expect "missing Idempotency-Key -> 400" 400 .error.code IDEMPOTENCY_KEY_REQUIRED

echo "== idempotency"
KEY=$(uuidgen)
for i in 1 2 3 4 5; do
  curl -s -o "$WORK/dup$i" -D "$WORK/duph$i" -X POST "$BASE/api/v1/payments" \
    -H "Authorization: Bearer $ALICE" -H "Idempotency-Key: $KEY" -H 'Content-Type: application/json' \
    -d "$(pay "$A" "$B" 10.00)" &
  DUP_PIDS[$i]=$!
done
for i in 1 2 3 4 5; do wait "${DUP_PIDS[$i]}"; done
ids=$(for i in 1 2 3 4 5; do jq -r .payment_id "$WORK/dup$i"; done | sort -u | wc -l)
fresh=$(for i in 1 2 3 4 5; do grep -qi '^Idempotent-Replayed: true' "$WORK/duph$i" || echo x; done | wc -l)
if [ "$ids" = 1 ] && [ "$fresh" = 1 ]; then pass "5 simultaneous duplicates -> 1 payment, 4 replays"; else fail "duplicates: $ids distinct payments, $fresh processed"; fi
req POST /api/v1/payments "$ALICE" "$(pay "$A" "$B" 20.00)" "$KEY"; expect "same key, different amount -> 409" 409 .error.code IDEMPOTENCY_KEY_REUSED
req GET "/api/v1/accounts/$A" "$ALICE"; expect "alice charged once: 1000 - 250.50 - 10" 200 .balance 739.50

echo "== reading payments"
req GET "/api/v1/payments/$P1" "$BOB"; expect "receiver reads payment" 200 .payment_id "$P1"
req GET "/api/v1/payments/$P1" "$MALLORY"; expect "stranger -> 404" 404 .error.code PAYMENT_NOT_FOUND
req GET "/api/v1/accounts/$A/payments?limit=2" "$ALICE"; expect "history page 1" 200 '.payments | length' 2
CURSOR=$(jq -r .next_cursor <<<"$BODY")
SEEN=$(jq -r '.payments[].payment_id' <<<"$BODY")
while [ "$CURSOR" != "null" ]; do
  req GET "/api/v1/accounts/$A/payments?limit=2&cursor=$CURSOR" "$ALICE"
  [ "$CODE" = 200 ] || { fail "history next page: HTTP $CODE"; break; }
  SEEN+=$'\n'$(jq -r '.payments[].payment_id' <<<"$BODY")
  CURSOR=$(jq -r .next_cursor <<<"$BODY")
done
total=$(grep -c . <<<"$SEEN"); unique=$(sort -u <<<"$SEEN" | grep -c .)
# top-up, transfer, failed transfer, idempotent transfer
if [ "$total" = 4 ] && [ "$unique" = 4 ]; then pass "history: 4 payments across pages, no duplicates"; else fail "history: $total seen, $unique unique, want 4"; fi
req GET "/api/v1/accounts/$A/payments?cursor=tampered" "$ALICE"; expect "tampered cursor -> 400" 400 .error.code INVALID_CURSOR

echo "== notifications (delivered by the worker)"
# bob received 250.50 and 10.00 (the duplicate-tested payment, once); the
# failed 5000.00 payment produced none. alice's top-up produced one.
for _ in $(seq 1 50); do
  req GET /api/v1/notifications "$BOB"
  [ "$(jq '.notifications | length' <<<"$BODY")" = 2 ] && break
  sleep 0.1
done
expect "bob has 2 notifications (worker delivered them)" 200 '.notifications | length' 2
expect "newest: the idempotent 10.00 payment" 200 '.notifications[0].message' "You received ₹10.00 from Alice."
expect "older: the 250.50 payment" 200 '.notifications[1].payment_id' "$P1"
req GET /api/v1/notifications "$ALICE"; expect "alice: top-up notification" 200 '.notifications[0].message' "₹1,000.00 was added to your account."
req GET "/api/v1/notifications?limit=1" "$BOB"; expect "notifications page 1 of 2" 200 '.notifications | length' 1
req GET /api/v1/notifications ""; expect "notifications without token -> 401" 401
pending=$(psql "$DATABASE_URL" -Atc "SELECT count(*) FROM outbox_events WHERE processed_at IS NULL")
if [ "$pending" = 0 ]; then pass "no undelivered outbox events"; else fail "$pending outbox events still pending"; fi

echo "== live notifications (Server-Sent Events)"
# The Go tests cover streams outliving the server's timeouts; here the real
# binaries deliver one notification end to end.
curl -sN --max-time 6 -H "Authorization: Bearer $BOB" "$BASE/api/v1/notifications/stream" >"$WORK/stream" 2>/dev/null &
STREAM_PID=$!
sleep 1
req POST /api/v1/payments "$ALICE" "{\"sender_account_id\":\"$A\",\"receiver_account_id\":\"$B\",\"amount\":\"7.25\",\"currency\":\"INR\"}" "$(uuidgen)"
expect "payment while bob's stream is open" 201
for _ in $(seq 1 40); do grep -q '₹7.25' "$WORK/stream" && break; sleep 0.1; done
if grep -q '^event: notification' "$WORK/stream" && grep -q 'You received ₹7.25 from Alice.' "$WORK/stream"; then
  pass "bob's open stream received the 7.25 notification live"
else
  fail "no live notification on the stream: $(head -c 300 "$WORK/stream")"
fi
kill "$STREAM_PID" 2>/dev/null; wait "$STREAM_PID" 2>/dev/null || true
CODE=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/v1/notifications/stream")
if [ "$CODE" = 401 ]; then pass "stream without token -> 401"; else fail "stream without token -> $CODE"; fi
req GET /api/v1/accounts "$ALICE"; expect "GET /accounts lists alice's account" 200 '.accounts[0].account_id' "$A"

echo "== password login and sessions"
if printf 'short\n' | "$WORK/fincorectl" user set-password -email bob@smoke.test >/dev/null 2>&1; then
  fail "fincorectl accepted a weak password"
else pass "fincorectl refuses a weak password"; fi
login() { printf '{"email":"%s","password":"%s"}' "$1" "$2"; }
req POST /api/v1/auth/login "" "$(login alice@smoke.test "wrong password here")"; expect "wrong password -> 401" 401 .error.code INVALID_CREDENTIALS
req POST /api/v1/auth/login "" "$(login nobody@smoke.test "$ALICE_PW")"; expect "unknown email -> same 401" 401 .error.code INVALID_CREDENTIALS
req POST /api/v1/auth/login "" "$(login alice@smoke.test "$ALICE_PW")"; expect "login" 200 .token_type Bearer
if grep -qi '^cache-control: no-store' <<<"$HDRS"; then pass "token response is not cacheable"; else fail "token response lacks Cache-Control: no-store"; fi
ACCESS1=$(jq -r .access_token <<<"$BODY"); REFRESH1=$(jq -r .refresh_token <<<"$BODY")
req GET /api/v1/me "$ACCESS1"; expect "access token authenticates" 200 .auth_method access_token
req GET "/api/v1/accounts/$A" "$ACCESS1"; expect "access token reads alice's account" 200 .account_id "$A"
req POST /api/v1/auth/refresh "" "{\"refresh_token\":\"$REFRESH1\"}"; expect "refresh rotates" 200 .token_type Bearer
ACCESS2=$(jq -r .access_token <<<"$BODY"); REFRESH2=$(jq -r .refresh_token <<<"$BODY")
# Presenting REFRESH1 again within 30 s is a retry of a lost answer (ADR 0007).
req POST /api/v1/auth/refresh "" "{\"refresh_token\":\"$REFRESH1\"}"; expect "retrying a refresh whose answer was lost -> 200" 200 .token_type Bearer
ACCESS_R=$(jq -r .access_token <<<"$BODY"); REFRESH_R=$(jq -r .refresh_token <<<"$BODY")
# REFRESH2 (the lost answer) was replaced: whoever presents it is a thief.
req POST /api/v1/auth/refresh "" "{\"refresh_token\":\"$REFRESH2\"}"; expect "presenting the replaced refresh token -> reuse" 401 .error.code REFRESH_TOKEN_REUSED
req GET /api/v1/me "$ACCESS_R"; expect "reuse ended every session (newest access token revoked)" 401
req POST /api/v1/auth/refresh "" "{\"refresh_token\":\"$REFRESH_R\"}"; expect "reuse revoked the newest refresh token" 401
req POST /api/v1/auth/login "" "$(login alice@smoke.test "$ALICE_PW")"; ACCESS4=$(jq -r .access_token <<<"$BODY"); REFRESH4=$(jq -r .refresh_token <<<"$BODY")
req POST /api/v1/auth/logout "" "{\"refresh_token\":\"$REFRESH4\"}"; expect "sign out" 204
req GET /api/v1/me "$ACCESS4"; expect "access token dies immediately after sign-out" 401
req GET /api/v1/me "$ALICE"; expect "alice's API token is unaffected" 200 .auth_method api_token
req POST /api/v1/auth/login "" "$(login alice@smoke.test "$ALICE_PW")"; ACCESS3=$(jq -r .access_token <<<"$BODY")
req POST /api/v1/auth/logout-all "$ACCESS3"; expect "logout everywhere" 204
req GET /api/v1/me "$ACCESS3"; expect "access token dies immediately after logout-all" 401
NEW_PW="smoke changed password $RANDOM$RANDOM"
chg() { printf '{"current_password":"%s","new_password":"%s"}' "$1" "$2"; }
req POST /api/v1/me/password "$ALICE" "$(chg "$ALICE_PW" "Password12345")"; expect "common new password refused" 400 .error.code WEAK_PASSWORD
req POST /api/v1/me/password "$ALICE" "$(chg "not the current one" "$NEW_PW")"; expect "wrong current password refused" 403 .error.code INVALID_CURRENT_PASSWORD
req POST /api/v1/me/password "$ALICE" "$(chg "$ALICE_PW" "$NEW_PW")"; expect "password change returns a fresh session" 200 .token_type Bearer
ACCESS4=$(jq -r .access_token <<<"$BODY")
req GET /api/v1/me "$ACCESS4"; expect "fresh session works" 200 .auth_method access_token
req POST /api/v1/auth/login "" "$(login alice@smoke.test "$ALICE_PW")"; expect "old password no longer works" 401
req POST /api/v1/auth/login "" "$(login alice@smoke.test "$NEW_PW")"; expect "new password works" 200 .token_type Bearer

echo "== webhooks (ADR 0016)"
# A merchant's receiver: records each request (signature, id, body).
HOOK_PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
cat >"$WORK/sink.py" <<'PY'
import http.server, json, sys
out = open(sys.argv[2], "a")
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        out.write(json.dumps({"sig": self.headers.get("FinCore-Signature"),
                              "id": self.headers.get("FinCore-Webhook-Id"), "body": body.decode()}) + "\n")
        out.flush()
        self.send_response(200)
        self.end_headers()
    def log_message(self, *a): pass
http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
: >"$WORK/hooks.jsonl"
python3 -I "$WORK/sink.py" "$HOOK_PORT" "$WORK/hooks.jsonl" &
SINK_PID=$!
hook() { printf '{"url":"%s"}' "$1"; }
req POST /api/v1/webhooks "$BOB" "$(hook https://10.0.0.5/hooks)"; expect "webhook to a private address refused" 400 .error.code INVALID_WEBHOOK_URL
req POST /api/v1/webhooks "$BOB" "$(hook https://169.254.169.254/latest/meta-data/)"; expect "webhook to the metadata service refused" 400 .error.code INVALID_WEBHOOK_URL
req POST /api/v1/webhooks "$BOB" "$(hook http://merchant.example.com/hooks)"; expect "plain http refused (not a dev host)" 400 .error.code INVALID_WEBHOOK_URL
req POST /api/v1/webhooks "$BOB" "$(hook "http://127.0.0.1:$HOOK_PORT/hooks")"; expect "bob registers a webhook" 201
HOOK_ID=$(jq -r .webhook_id <<<"$BODY"); HOOK_SECRET=$(jq -r .secret <<<"$BODY")
req GET /api/v1/webhooks "$BOB"; expect "listed, without its secret" 200 '.webhooks[0].secret' null
req DELETE "/api/v1/webhooks/$HOOK_ID" "$MALLORY"; expect "another user cannot remove it" 404 .error.code WEBHOOK_NOT_FOUND
req POST /api/v1/payments "$ALICE" "$(pay "$A" "$B" 3.50)" "$(uuidgen)"; expect "payment to bob" 201
P_HOOK=$(jq -r .payment_id <<<"$BODY")
for _ in $(seq 1 50); do [ -s "$WORK/hooks.jsonl" ] && break; sleep 0.1; done
if python3 - "$WORK/hooks.jsonl" "$HOOK_SECRET" "$P_HOOK" "$B" <<'PY'
import hashlib, hmac, json, sys, time
lines = open(sys.argv[1]).read().splitlines()
assert len(lines) == 1, f"{len(lines)} requests"
r = json.loads(lines[0])
parts = dict(p.split("=", 1) for p in r["sig"].split(","))
mac = hmac.new(sys.argv[2].encode(), f"{parts['t']}.{r['body']}".encode(), hashlib.sha256).hexdigest()
assert hmac.compare_digest(mac, parts["v1"]), "signature"
assert abs(time.time() - int(parts["t"])) < 300, "timestamp"
m = json.loads(r["body"])
assert m["id"] == r["id"] and m["type"] == "payment.succeeded", m
d = m["data"]
assert (d["payment_id"], d["direction"], d["account_id"], d["amount"]) == (sys.argv[3], "credit", sys.argv[4], "3.50"), d
assert "balance" not in r["body"], "balance leaked"
PY
then pass "bob's receiver got the credit, signed with his secret, no balances"
else fail "webhook delivery: $(cat "$WORK/hooks.jsonl")"; fi
req GET "/api/v1/webhooks/$HOOK_ID/deliveries" "$BOB"; expect "delivery log shows it delivered" 200 '.deliveries[0].status' delivered
expect "delivery log names the payment" 200 '.deliveries[0].payment_id' "$P_HOOK"
req GET "/api/v1/webhooks/$HOOK_ID/deliveries" "$MALLORY"; expect "another user cannot read the log" 404 .error.code WEBHOOK_NOT_FOUND
req POST "/api/v1/webhooks/$HOOK_ID/rotate-secret" "$BOB"; expect "bob rotates his secret" 200
NEW_SECRET=$(jq -r .secret <<<"$BODY")
req POST /api/v1/payments "$ALICE" "$(pay "$A" "$B" 2.00)" "$(uuidgen)"; expect "payment after rotation" 201
for _ in $(seq 1 50); do [ "$(wc -l <"$WORK/hooks.jsonl")" = 2 ] && break; sleep 0.1; done
if python3 - "$WORK/hooks.jsonl" "$HOOK_SECRET" "$NEW_SECRET" <<'PY'
import hashlib, hmac, json, sys
r = json.loads(open(sys.argv[1]).read().splitlines()[1])
t = r["sig"].split(",")[0].split("=", 1)[1]
sigs = [p.split("=", 1)[1] for p in r["sig"].split(",")[1:]]
assert len(sigs) == 2, r["sig"]
for secret in sys.argv[2:]:
    mac = hmac.new(secret.encode(), f"{t}.{r['body']}".encode(), hashlib.sha256).hexdigest()
    assert any(hmac.compare_digest(mac, s) for s in sigs), "a secret does not verify"
PY
then pass "after rotation the message verifies with the old and the new secret"
else fail "rotation signatures: $(tail -1 "$WORK/hooks.jsonl")"; fi
req DELETE "/api/v1/webhooks/$HOOK_ID" "$BOB"; expect "bob removes his webhook" 204
req POST /api/v1/payments "$ALICE" "$(pay "$A" "$B" 1.25)" "$(uuidgen)"; expect "payment after removal" 201
sleep 1.5
if [ "$(wc -l <"$WORK/hooks.jsonl")" = 2 ]; then pass "a removed webhook receives nothing more"; else fail "removed webhook still received: $(cat "$WORK/hooks.jsonl")"; fi

echo "== email (ADR 0017)"
# Everything above emailed someone: receipts, a password change, a reused
# refresh token, a webhook added and its secret rotated. Wait for the
# security emails, then check every message the worker sent.
for _ in $(seq 1 100); do
  [ "$(wc -l <"$WORK/mail.jsonl")" -ge 8 ] && python3 -I - "$WORK/mail.jsonl" <<'PY' >/dev/null 2>&1 && break
import base64, json, sys
from email import message_from_bytes, policy
subjects = {message_from_bytes(base64.b64decode(json.loads(l)["data"]), policy=policy.default)["Subject"] for l in open(sys.argv[1])}
assert "Security alert: a webhook secret was changed" in subjects
PY
  sleep 0.2
done
if OUT=$(python3 -I - "$WORK/mail.jsonl" "$P_HOOK" <<'PY' 2>&1
import base64, json, sys
from email import message_from_bytes, policy
msgs, ids = [], set()
for line in open(sys.argv[1]):
    r = json.loads(line)
    raw = base64.b64decode(r["data"])
    m = message_from_bytes(raw, policy=policy.default)
    to = str(m["To"])
    # One envelope recipient, the same as the one To header; nothing else.
    assert r["rcpts"] == [f"RCPT TO:<{to}>"], (r["rcpts"], to)
    assert r["from"].startswith("MAIL FROM:<receipts@smoke.test>"), r["from"]
    assert len(m.get_all("To")) == 1 and m["Cc"] is None and m["Bcc"] is None, dict(m)
    assert m["From"] == "FinCore <receipts@smoke.test>" and m["Auto-Submitted"] == "auto-generated", dict(m)
    assert b"\n" not in raw.replace(b"\r\n", b"") and b"\r" not in raw.replace(b"\r\n", b""), "bare CR or LF"
    assert m["Message-ID"] not in ids, "Message-ID repeated"
    ids.add(m["Message-ID"])
    body = m.get_content().replace("\r\n", "\n")
    assert "balance" not in body.lower(), body
    msgs.append((to, m["Subject"], body))
def find(to, subject, text=""):
    hits = [b for t, s, b in msgs if t == to and s == subject and text in b]
    assert len(hits) == 1, f"{len(hits)} x {to} / {subject} / {text!r}: {[(t, s) for t, s, _ in msgs]}"
find("bob@smoke.test", "Payment received: ₹3.50", "You received ₹3.50 from Alice.\n\nTo your account ending")
find("bob@smoke.test", "Security alert: a webhook was added", "http://127.0.0.1:")
find("bob@smoke.test", "Security alert: a webhook secret was changed", "The old secret keeps working for 24 hours.")
find("alice@smoke.test", "Security alert: your password was changed")
find("alice@smoke.test", "Security alert: you were signed out everywhere")
find("alice@smoke.test", "Payment sent: ₹3.50", sys.argv[2])
print(f"{len(msgs)} messages")
PY
); then pass "every email: one recipient, no Cc/Bcc, CRLF only, unique Message-ID, no balances ($OUT)"
else fail "email: $OUT"; fi
if grep -q "email sender failed\|email refused" "$WORK/worker.log"; then fail "worker logged email errors"; else pass "no email errors in the worker log"; fi

echo "== reconciliation"
if "$WORK/fincorectl" reconcile >"$WORK/reconcile.txt"; then pass "fincorectl reconcile: books balance"; else fail "fincorectl reconcile: $(cat "$WORK/reconcile.txt")"; fi

echo "== hygiene"
# A missing log would make the greps below pass vacuously: check it first.
if [ -s "$WORK/api.log" ] && [ -s "$WORK/worker.log" ]; then pass "server and worker logs captured"; else fail "server or worker log missing or empty"; fi
if grep -q 'fct_' "$WORK/api.log" "$WORK/worker.log"; then fail "a token appeared in a server log"; else pass "no tokens in server or worker logs"; fi
if grep -qE 'fcr_|eyJ|'"$ALICE_PW|$NEW_PW" "$WORK/api.log" "$WORK/worker.log"; then fail "a refresh token, access token or password appeared in a server log"; else pass "no refresh tokens, access tokens or passwords in logs"; fi
if grep -q 'whsec_' "$WORK/api.log" "$WORK/worker.log"; then fail "a webhook secret appeared in a server log"; else pass "no webhook secrets in logs"; fi

finish smoke
