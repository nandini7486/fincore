#!/usr/bin/env bash
# Cross-tenant, token-swap and method-tampering probes (VAPT, docs/security/vapt-2026-12.md).
# Run against a stack started like devops/scripts/web-check.sh does, with
# admin/alice/bob API tokens in $1/{admin,alice,bob}.tok and passwords set.
set -uo pipefail
P=$1; W=http://127.0.0.1:18791
psql() { docker exec -i fincore-vapt-postgres-1 psql -U fincore -d fincore -qtA -c "$1"; }
ALICE=$(cat $P/alice.tok); BOB=$(cat $P/bob.tok); ADMIN=$(cat $P/admin.tok)
CAROL=$(docker compose -f ~/personal/fincore/devops/docker-compose.yml --profile tools run --rm -T fincorectl user create -name Carol -email carol$RANDOM@vapt.test -role USER 2>/dev/null | sed -n 's/^API token: //p')
login() { curl -s -H 'Content-Type: application/json' -d "{\"email\":\"$1\",\"password\":\"$2\"}" $W/api/v1/auth/login; }
AL=$(login alice@vapt.test "plum river quiet orbit"); AJWT=$(jq -r .access_token <<<"$AL"); AREF=$(jq -r .refresh_token <<<"$AL")
BL=$(login bob@vapt.test "seven lanterns over the bay"); BJWT=$(jq -r .access_token <<<"$BL"); BREF=$(jq -r .refresh_token <<<"$BL")
j() { curl -s -H "Authorization: Bearer $1" -H 'Content-Type: application/json' "${@:2}"; }
AA=$(j $ALICE -X POST $W/api/v1/accounts | jq -r .account_id); BA=$(j $BOB -X POST $W/api/v1/accounts | jq -r .account_id); CA=$(j $CAROL -X POST $W/api/v1/accounts | jq -r .account_id)
for a in $AA $BA; do j $ADMIN -X POST -H "Idempotency-Key: $(uuidgen)" -d '{"amount":"500.00","currency":"INR"}' $W/api/v1/accounts/$a/topups >/dev/null; done
P_BC=$(j $BOB -X POST -H "Idempotency-Key: $(uuidgen)" -d "{\"sender_account_id\":\"$BA\",\"receiver_account_id\":\"$CA\",\"amount\":\"7.00\",\"currency\":\"INR\"}" $W/api/v1/payments | jq -r .payment_id)
KEY=$(uuidgen); ABODY="{\"sender_account_id\":\"$AA\",\"receiver_account_id\":\"$BA\",\"amount\":\"5.00\",\"currency\":\"INR\"}"
P_AB=$(j $ALICE -X POST -H "Idempotency-Key: $KEY" -d "$ABODY" $W/api/v1/payments | jq -r .payment_id)
# Notifications are written by the worker: wait until bob has his.
for _ in $(seq 1 30); do BOB_NOTES=$(j $BOB "$W/api/v1/notifications?limit=100" | jq -r '.notifications[].notification_id'); [ "$(wc -w <<<"$BOB_NOTES")" -ge 2 ] && break; sleep 1; done
[ -n "$BOB_NOTES" ] || { echo "bob has no notifications to test with"; exit 2; }
state() { psql "SELECT (SELECT string_agg(balance::text, ',' ORDER BY id) FROM accounts) || ' payments=' || (SELECT count(*) FROM payments)"; }
BEFORE=$(state)
n=0; bad=0
t() { # NAME EXPECTED_CODES curl-args...
  local name=$1 want=$2; shift 2
  local code; code=$(curl -s -o $P/b -w '%{http_code}' "$@"); n=$((n+1))
  if [[ " $want " == *" $code "* ]]; then printf '  ok    %-70s %s\n' "$name" "$code"; else bad=$((bad+1)); printf '  FAIL  %-70s %s (want %s) %s\n' "$name" "$code" "$want" "$(head -c 120 $P/b)"; fi
}
echo "== cross-tenant: alice (API token, then access token) against bob's and carol's things"
for TOK in "API:$ALICE" "JWT:$AJWT"; do K=${TOK%%:*}; T=${TOK#*:}; H=(-H "Authorization: Bearer $T" -H 'Content-Type: application/json')
  t "$K GET bob's account" "404" "${H[@]}" $W/api/v1/accounts/$BA
  t "$K GET bob's history" "404" "${H[@]}" $W/api/v1/accounts/$BA/payments
  t "$K GET payment bob->carol (not a party)" "404" "${H[@]}" $W/api/v1/payments/$P_BC
  t "$K pay FROM bob's account" "404" "${H[@]}" -X POST -H "Idempotency-Key: $(uuidgen)" -d "{\"sender_account_id\":\"$BA\",\"receiver_account_id\":\"$AA\",\"amount\":\"1.00\",\"currency\":\"INR\"}" $W/api/v1/payments
  t "$K top up bob (admin only)" "403" "${H[@]}" -X POST -H "Idempotency-Key: $(uuidgen)" -d '{"amount":"1.00","currency":"INR"}' $W/api/v1/accounts/$BA/topups
  t "$K list accounts shows only her own" "200" "${H[@]}" $W/api/v1/accounts
  [ "$(jq -r '[.accounts[].account_id] | map(select(. == "'$BA'" or . == "'$CA'")) | length' $P/b)" = 0 ] || { bad=$((bad+1)); echo "  FAIL  $K account list leaks other users' accounts"; }
  t "$K list notifications" "200" "${H[@]}" "$W/api/v1/notifications?limit=100"
  LEAK=$(comm -12 <(sort <<<"$BOB_NOTES") <(jq -r '.notifications[].notification_id' $P/b | sort) | wc -l)
  n=$((n+1)); [ "$LEAK" = 0 ] && printf '  ok    %-70s
' "$K sees none of bob's $(wc -w <<<"$BOB_NOTES") notifications" || { bad=$((bad+1)); echo "  FAIL  $K sees $LEAK of bob's notifications"; }
done
echo "== cross-tenant stream: alice opens her stream with Last-Event-ID taken from bob's stream"
OLD_CUR=$(curl -s -H "Authorization: Bearer $BOB" "$W/api/v1/notifications?limit=1" | jq -r .next_cursor)
STREAM=$(curl -sN --max-time 3 -H "Authorization: Bearer $ALICE" -H "Last-Event-ID: $OLD_CUR" $W/api/v1/notifications/stream 2>/dev/null)
LEAK=$(comm -12 <(sort <<<"$BOB_NOTES") <(sed -n 's/^data: //p' <<<"$STREAM" | jq -r .notification_id | sort) | wc -l)
n=$((n+1)); [ "$LEAK" = 0 ] && printf '  ok    %-70s
' "alice's stream, resumed from bob's cursor, sends none of bob's" || { bad=$((bad+1)); echo "  FAIL  alice's stream leaked $LEAK of bob's notifications"; }
echo "== cross-tenant idempotency: bob replays alice's key with alice's exact body"
t "bob + alice's key + alice's body is not replayed to bob" "404" -H "Authorization: Bearer $BOB" -H 'Content-Type: application/json' -X POST -H "Idempotency-Key: $KEY" -d "$ABODY" $W/api/v1/payments
grep -q "$P_AB" $P/b && { bad=$((bad+1)); echo "  FAIL  alice's stored payment answer was returned to bob"; }
echo "== token swapping"
t "alice's refresh token as a bearer" "401" -H "Authorization: Bearer $AREF" $W/api/v1/me
t "alice's access token as a refresh token" "401" -H 'Content-Type: application/json' -d "{\"refresh_token\":\"$AJWT\"}" $W/api/v1/auth/refresh
t "alice's API token as a refresh token" "401" -H 'Content-Type: application/json' -d "{\"refresh_token\":\"$ALICE\"}" $W/api/v1/auth/refresh
t "API token at the AI service" "401" -H "Authorization: Bearer $ALICE" http://127.0.0.1:18792/v1/analytics/failures
HDR=$(cut -d. -f1 <<<"$AJWT"); SIG=$(cut -d. -f3 <<<"$AJWT"); BPAY=$(cut -d. -f2 <<<"$BJWT")
t "alice's header+signature with bob's claims (spliced)" "401" -H "Authorization: Bearer $HDR.$BPAY.$SIG" $W/api/v1/me
APAY=$(cut -d. -f2 <<<"$AJWT" | tr '_-' '/+'); while [ $(( ${#APAY} % 4 )) -ne 0 ]; do APAY="$APAY="; done
BSUB=$(jq -r .sub <<<"$(cut -d. -f2 <<<"$BJWT" | tr '_-' '/+' | { read x; while [ $(( ${#x} % 4 )) -ne 0 ]; do x="$x="; done; echo $x; } | base64 -d)")
FORGED=$(base64 -d <<<"$APAY" | jq -c ".sub=\"$BSUB\"" | base64 -w0 | tr '/+' '_-' | tr -d '=')
t "alice's token with sub changed to bob (signature now wrong)" "401" -H "Authorization: Bearer $HDR.$FORGED.$SIG" $W/api/v1/me
t "alice's API token with one character changed" "401" -H "Authorization: Bearer ${ALICE%?}x" $W/api/v1/me
t "bob signs out using alice's refresh token: only alice's session ends" "204" -H 'Content-Type: application/json' -d "{\"refresh_token\":\"$AREF\"}" $W/api/v1/auth/logout
t "...bob's access token still works" "200" -H "Authorization: Bearer $BJWT" $W/api/v1/me
t "...alice's access token is dead" "401" -H "Authorization: Bearer $AJWT" $W/api/v1/me
echo "== method tampering (PUT/PATCH/DELETE/HEAD/OPTIONS instead of POST or GET; override headers)"
H=(-H "Authorization: Bearer $ALICE" -H 'Content-Type: application/json')
PB="{\"sender_account_id\":\"$AA\",\"receiver_account_id\":\"$BA\",\"amount\":\"1.00\",\"currency\":\"INR\"}"
for m in PUT PATCH DELETE; do
  t "$m /payments (with a valid payment body)" "405" "${H[@]}" -X $m -H "Idempotency-Key: $(uuidgen)" -d "$PB" $W/api/v1/payments
  t "$m /accounts/{own}/topups as admin" "405" -H "Authorization: Bearer $ADMIN" -H 'Content-Type: application/json' -X $m -H "Idempotency-Key: $(uuidgen)" -d '{"amount":"1.00","currency":"INR"}' $W/api/v1/accounts/$AA/topups
  t "$m /accounts/{own}" "405" "${H[@]}" -X $m -d '{"balance":"999999.00"}' $W/api/v1/accounts/$AA
  t "$m /accounts" "405" "${H[@]}" -X $m $W/api/v1/accounts
  t "$m /payments/{id}" "405" "${H[@]}" -X $m -d '{"status":"FAILED"}' $W/api/v1/payments/$P_AB
  t "$m /auth/login" "405" -H 'Content-Type: application/json' -X $m -d '{"email":"alice@vapt.test","password":"plum river quiet orbit"}' $W/api/v1/auth/login
  t "$m /auth/logout-all" "405" "${H[@]}" -X $m $W/api/v1/auth/logout-all
  t "$m /me" "405" "${H[@]}" -X $m -d '{"role":"ADMIN"}' $W/api/v1/me
  t "$m /me/password" "405" "${H[@]}" -X $m -d '{"current_password":"x","new_password":"y y y y y y y"}' $W/api/v1/me/password
done
t "user top-up via PUT is still refused before routing (no 2xx)" "403 405" "${H[@]}" -X PUT -H "Idempotency-Key: $(uuidgen)" -d '{"amount":"1.00","currency":"INR"}' $W/api/v1/accounts/$AA/topups
for hdr in X-HTTP-Method-Override X-HTTP-Method X-Method-Override; do
  t "GET /payments + $hdr: POST (no payment made)" "405" "${H[@]}" -X GET -H "$hdr: POST" -H "Idempotency-Key: $(uuidgen)" $W/api/v1/payments
  t "POST /accounts/{own} + $hdr: PUT" "405" "${H[@]}" -X POST -H "$hdr: PUT" -d '{"balance":"1"}' $W/api/v1/accounts/$AA
  t "POST /payments/{id} + $hdr: DELETE" "405" "${H[@]}" -X POST -H "$hdr: DELETE" $W/api/v1/payments/$P_AB
done
t "POST /payments?_method=PUT works as a normal POST, nothing more" "201" "${H[@]}" -X POST -H "Idempotency-Key: $(uuidgen)" -d "$PB" "$W/api/v1/payments?_method=PUT"
EXPECTED_DELTA="that one ₹1.00 payment"
t "HEAD /accounts/{bob} (auth or tenancy bypass?)" "404 405" -I "${H[@]}" $W/api/v1/accounts/$BA
t "HEAD /me without a token" "401 405" -I $W/api/v1/me
t "OPTIONS /payments (no CORS grant)" "405" "${H[@]}" -X OPTIONS -H "Origin: https://evil.example" $W/api/v1/payments
t "lower-case method 'post' /payments" "400 405 501" "${H[@]}" -X post -H "Idempotency-Key: $(uuidgen)" -d "$PB" $W/api/v1/payments
AFTER=$(state)
echo "== the books"
echo "  before: $BEFORE"; echo "  after:  $AFTER"
REC=$(docker compose -f ~/personal/fincore/devops/docker-compose.yml --profile tools run --rm -T fincorectl reconcile 2>&1 | tail -1); echo "  reconcile: $REC"
PAYS=$(( $(sed 's/.*payments=//' <<<"$AFTER") - $(sed 's/.*payments=//' <<<"$BEFORE") ))
[ "$PAYS" = 1 ] && echo "  ok    exactly one new payment (the ?_method=PUT POST); no tampered request moved money" || { bad=$((bad+1)); echo "  FAIL  $PAYS new payments, want 1"; }
echo; echo "tenancy: $((n - bad)) of $n probes held, $bad failed"
