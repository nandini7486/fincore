#!/usr/bin/env bash
# Monitoring check (Phase 8, ADR 0009). Starts the full stack with the
# monitoring profile and proves it works, not just that it starts:
#   - every scrape target is up, every rule loads healthy;
#   - Grafana has the dashboard and a working Prometheus datasource;
#   - after real traffic, every dashboard query is valid PromQL and the
#     core panels have data;
#   - real alerts fire end to end and reach Alertmanager: stopping the
#     worker raises FinCoreWorkerDown, tampering with a balance raises
#     FinCoreBooksUnbalanced; both resolve when fixed.
#
# Usage: devops/scripts/monitoring-check.sh      (takes about 3 minutes)
# Requires: docker (with compose), curl, jq, uuidgen, python3.
set -euo pipefail

. "$(dirname "$0")/lib.sh"
export COMPOSE_PROJECT_NAME=fincore-moncheck
export POSTGRES_PORT=55479 API_PORT=18480 API_METRICS_PORT=19490 WORKER_METRICS_PORT=19491
export PROMETHEUS_PORT=19190 ALERTMANAGER_PORT=19193 GRAFANA_PORT=13000
export FINCORE_VERSION=${FINCORE_VERSION:-monitoring-check}
export RECONCILE_INTERVAL=5s GRAFANA_ADMIN_PASSWORD="moncheck-$RANDOM$RANDOM"
BASE="http://127.0.0.1:$API_PORT" PROM="http://127.0.0.1:$PROMETHEUS_PORT"
AM="http://127.0.0.1:$ALERTMANAGER_PORT" GRAF="http://127.0.0.1:$GRAFANA_PORT"
DASHDIR="$ROOT/devops/monitoring/grafana/dashboards"
RULEDIR="$ROOT/devops/monitoring/prometheus/rules"
# Expected rule counts come from the rule files, not from this script.
WANT_ALERTS=$(cat "$RULEDIR"/*.yml | grep -c '^\s*- alert:')
WANT_RECORDS=$(cat "$RULEDIR"/*.yml | grep -c '^\s*- record:')
DC_PROFILES=monitoring LOG_SERVICES="prometheus alertmanager grafana worker"
TRICKLE=""
before_cleanup() { [ -z "$TRICKLE" ] || kill "$TRICKLE" 2>/dev/null; }
compose_setup

pq() { curl -s --get "$PROM/api/v1/query" --data-urlencode "query=$1"; }
firing() { pq "ALERTS{alertname=\"$1\",alertstate=\"firing\"}" | jq -e '.data.result | length > 0' >/dev/null; }
in_am() { curl -s "$AM/api/v2/alerts?active=true" | jq -e --arg a "$1" 'map(select(.labels.alertname == $a)) | length > 0' >/dev/null; }

echo "== start (app + monitoring)"
compose_start 180 postgres api worker nats prometheus alertmanager grafana

echo "== wiring"
check "all 4 scrape targets up" 'until_ok 60 "[ \"\$(curl -s $PROM/api/v1/targets | jq \"[.data.activeTargets[] | select(.health == \\\"up\\\")] | length\")\" = 4 ]"'
RULES=$(curl -s "$PROM/api/v1/rules")
check "$WANT_ALERTS alerting + $WANT_RECORDS recording rules loaded" '[ "$(jq "[.data.groups[].rules[] | select(.type == \"alerting\")] | length" <<<"$RULES")" = "$WANT_ALERTS" ] && [ "$(jq "[.data.groups[].rules[] | select(.type == \"recording\")] | length" <<<"$RULES")" = "$WANT_RECORDS" ]'
check "every rule evaluates healthy" '[ "$(jq "[.data.groups[].rules[] | select(.health != \"ok\" and .health != \"unknown\")] | length" <<<"$RULES")" = 0 ]'
check "Prometheus sends alerts to Alertmanager" '[ "$(curl -s $PROM/api/v1/alertmanagers | jq ".data.activeAlertmanagers | length")" = 1 ]'
G=(-s -u "admin:$GRAFANA_ADMIN_PASSWORD")
check "Grafana rejects anonymous access" '[ "$(curl -s -o /dev/null -w "%{http_code}" $GRAF/api/dashboards/uid/fincore-overview)" = 401 ]'
check "Grafana's Prometheus datasource works" '[ "$(curl "${G[@]}" $GRAF/api/datasources/uid/prometheus/health | jq -r .status)" = OK ]'
for DASH in "$DASHDIR"/*.json; do
  uid=$(jq -r .uid "$DASH")
  check "dashboard $uid is provisioned with all its panels" '[ "$(curl "${G[@]}" $GRAF/api/dashboards/uid/$uid | jq "[.dashboard.panels[] | select(.type != \"row\")] | length")" = "$(jq "[.panels[] | select(.type != \"row\")] | length" "$DASH")" ]'
done

echo "== traffic"
ADMIN=$(api_token Admin admin@mon.test ADMIN); ALICE=$(api_token Alice alice@mon.test USER); BOB=$(api_token Bob bob@mon.test USER)
req POST /api/v1/accounts "$ALICE"; A=$(jq -r .account_id <<<"$BODY")
req POST /api/v1/accounts "$BOB"; B=$(jq -r .account_id <<<"$BODY")
req POST "/api/v1/accounts/$A/topups" "$ADMIN" '{"amount":"100.00","currency":"INR"}' "$(uuidgen)"
pay() { printf '{"sender_account_id":"%s","receiver_account_id":"%s","amount":"%s","currency":"INR"}' "$A" "$B" "$1"; }
for _ in $(seq 1 20); do req POST /api/v1/payments "$ALICE" "$(pay 1.00)" "$(uuidgen)"; done
req POST /api/v1/payments "$ALICE" "$(pay 5000.00)" "$(uuidgen)"  # 422
for _ in $(seq 1 5); do req GET /api/v1/me fct_forged; done          # 401s
# Steady background traffic, like real users. Rates (and so SLO ratios) need
# increases between scrapes: a single burst before the first scrape measures
# as zero traffic, and an SLO over zero traffic is NaN, not "no errors".
( while :; do curl -s -o /dev/null -H "Authorization: Bearer $ALICE" "$BASE/api/v1/accounts/$A"; sleep 0.5; done ) &
TRICKLE=$!
check "Prometheus sees the payments" 'until_ok 60 "[ \"\$(pq '"'"'sum(fincore_http_requests_total{route=\"/api/v1/payments\",status=\"201\"})'"'"' | jq -r \".data.result[0].value[1] // 0\")\" = 20 ]"'
sleep 35 # several scrapes plus one 30 s SLO rule evaluation, so rate() windows have data

echo "== every dashboard query against live Prometheus"
TOTAL=0; VALID=0; WITHDATA=0; EMPTY=""
while IFS=$'\t' read -r title expr; do
  TOTAL=$((TOTAL + 1))
  r=$(pq "$expr")
  if [ "$(jq -r .status <<<"$r")" = success ]; then VALID=$((VALID + 1)); else fail "invalid query in \"$title\": $expr"; continue; fi
  if [ "$(jq '.data.result | length' <<<"$r")" -gt 0 ]; then WITHDATA=$((WITHDATA + 1)); else EMPTY="$EMPTY [$title]"; fi
done < <(jq -r '.panels[] | select(.type != "row") | .title as $t | .targets[] | [$t, .expr] | @tsv' "$DASHDIR"/*.json)
check "all $TOTAL dashboard queries are valid PromQL ($VALID valid)" '[ "$VALID" = "$TOTAL" ]'
echo "        $WITHDATA of $TOTAL have data; empty (nothing of that kind happened yet):${EMPTY:- none}"
for core in "Availability: budget left (30 days)" "Latency: budget left (30 days)" "Books" "Requests per second by route" "API latency" "Payments by outcome" "API connection pool" "Pending events" "401 Unauthenticated"; do
  n=$(jq -s --arg t "$core" '[.[].panels[] | select(.title == $t) | .targets[]] | length' "$DASHDIR"/*.json)
  got=0
  while read -r expr; do [ "$(pq "$expr" | jq '.data.result | length')" -gt 0 ] && got=$((got + 1)); done < <(jq -r --arg t "$core" '.panels[] | select(.title == $t) | .targets[].expr' "$DASHDIR"/*.json)
  check "core panel \"$core\" has data" '[ "$got" = "$n" ]'
done
check "Grafana can query Prometheus (datasource proxy)" '[ "$(curl "${G[@]}" --get "$GRAF/api/datasources/proxy/uid/prometheus/api/v1/query" --data-urlencode "query=up" | jq -r .status)" = success ]'
check "books balance (fincore_reconcile_ok = 1)" 'until_ok 30 "[ \"\$(pq fincore_reconcile_ok | jq -r \".data.result[0].value[1]\")\" = 1 ]"'
check "healthy traffic leaves the whole availability budget (100%)" 'until_ok 90 "[ \"\$(pq '"'"'slo:error_budget_remaining:ratio{slo=\"availability\"}'"'"' | jq -r \".data.result[0].value[1]\")\" = 1 ]"'
check "no alert firing in a healthy system" '[ "$(pq "ALERTS{alertstate=\"firing\"}" | jq ".data.result | length")" = 0 ]'

echo "== alert: worker down (fires after 1 min, reaches Alertmanager, resolves)"
dc stop -t 10 worker >/dev/null 2>&1
check "FinCoreWorkerDown fires" 'until_ok 120 "firing FinCoreWorkerDown"'
check "FinCoreWorkerDown reaches Alertmanager" 'until_ok 30 "in_am FinCoreWorkerDown"'
dc start worker >/dev/null 2>&1
check "FinCoreWorkerDown resolves when the worker returns" 'until_ok 60 "! firing FinCoreWorkerDown"'

echo "== alert: books unbalanced (tampered balance)"
owner_sql "UPDATE accounts SET balance = balance + 1 WHERE id = '$B'" >/dev/null
check "reconciliation detects it (fincore_reconcile_ok = 0)" 'until_ok 40 "[ \"\$(pq fincore_reconcile_ok | jq -r \".data.result[0].value[1]\")\" = 0 ]"'
check "FinCoreBooksUnbalanced fires" 'until_ok 30 "firing FinCoreBooksUnbalanced"'
check "FinCoreBooksUnbalanced reaches Alertmanager as critical" 'until_ok 30 "curl -s \"$AM/api/v2/alerts?active=true\" | jq -e \"map(select(.labels.alertname == \\\"FinCoreBooksUnbalanced\\\" and .labels.severity == \\\"critical\\\")) | length > 0\" >/dev/null"'
owner_sql "UPDATE accounts SET balance = balance - 1 WHERE id = '$B'" >/dev/null
check "it resolves once the balance is corrected" 'until_ok 60 "! firing FinCoreBooksUnbalanced"'

echo "== privacy"
# Checked last: Grafana's background installer starts ~30 s after startup,
# so an early check would pass even with downloads enabled.
check "Grafana downloaded nothing from the internet over the whole run" '! grep -qiE "Installing plugin|Downloaded and extracted" <<<"$(dc logs --no-color grafana 2>&1)"'

finish monitoring-check
