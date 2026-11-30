#!/usr/bin/env bash
# Load test runner. Starts its own Compose stack, creates users, runs k6
# (devops/scripts/loadtest.js) against the real API, samples pool, lock and
# outbox metrics during the run, then waits for the worker to drain and
# reconciles the books. Results go to docs/performance/results/.
#
# Usage: devops/scripts/loadtest.sh [steady|ramp|hot]
# Env:   LOAD_USERS (default 50), API_DB_MAX_CONNS (default 10), KEEP=1 to
#        leave the stack running afterwards, MONITORING=1 to also run
#        Prometheus + Alertmanager and check the metrics against k6 (ADR 0010).
# Requires: docker (with compose), curl, jq.
set -euo pipefail

PROFILE=${1:-steady}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
export COMPOSE_PROJECT_NAME=fincore-load
export POSTGRES_PORT=55489 API_PORT=18380 API_METRICS_PORT=19390 WORKER_METRICS_PORT=19391
export PROMETHEUS_PORT=19392 ALERTMANAGER_PORT=19393
MON=${MONITORING:-0}
PROM="http://127.0.0.1:$PROMETHEUS_PORT"
export FINCORE_VERSION=${FINCORE_VERSION:-loadtest}
export API_DB_MAX_CONNS=${API_DB_MAX_CONNS:-10}
USERS=${LOAD_USERS:-50}
# The load test measures capacity, not the rate limiter: 50 simulated users
# at up to 2,000 req/s would exceed the per-user defaults (ADR 0006), so the
# per-user and money limits are raised for the run. Auth-failure limits stay.
export RATE_LIMIT_USER_PER_SEC=${RATE_LIMIT_USER_PER_SEC:-100000} RATE_LIMIT_USER_BURST=${RATE_LIMIT_USER_BURST:-100000}
export RATE_LIMIT_MONEY_PER_SEC=${RATE_LIMIT_MONEY_PER_SEC:-100000} RATE_LIMIT_MONEY_BURST=${RATE_LIMIT_MONEY_BURST:-100000}
K6_IMAGE=${K6_IMAGE:-grafana/k6:2.4.0}
OUT="$ROOT/docs/performance/results/$(date +%Y-%m-%d)-$PROFILE-pool$API_DB_MAX_CONNS"
# Never overwrite an earlier run (e.g. the committed baseline) from the same day.
[ -e "$OUT" ] && OUT="$OUT-$(date +%H%M%S)"
WORK=$(mktemp -d)
dc() { docker compose -f "$ROOT/devops/docker-compose.yml" --profile monitoring "$@"; }
pq() { curl -s --get "$PROM/api/v1/query" --data-urlencode "query=$1" | jq -r '.data.result[0].value[1] // "none"'; }
SAMPLER=""

cleanup() {
  [ -n "$SAMPLER" ] && kill "$SAMPLER" 2>/dev/null || true
  [ "${KEEP:-0}" = 1 ] || dc --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

metric() { curl -s "http://127.0.0.1:$1/metrics" | grep -v '^#' | grep -F -- "$2 " | awk '{print $NF}' | head -1 || true; }
sql() { dc exec -T postgres psql -U fincore -d fincore -tAc "$1"; }

mkdir -p "$OUT"
echo "== stack (pool size $API_DB_MAX_CONNS)"
dc --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
dc build --quiet
SERVICES="postgres api worker"
[ "$MON" = 1 ] && SERVICES="$SERVICES prometheus alertmanager"
dc up -d --wait --wait-timeout 180 $SERVICES

echo "== creating 1 admin + $USERS users"
token() { dc run --rm -T fincorectl user create -name "$1" -email "$2" -role "$3" 2>/dev/null | sed -n 's/^API token: //p'; }
ADMIN=$(token Admin admin@load.test ADMIN)
: >"$WORK/users"
for i in $(seq 1 "$USERS"); do token "User $i" "user$i@load.test" USER >>"$WORK/users"; done
jq -n --arg admin "$ADMIN" --rawfile users "$WORK/users" \
  '{admin: $admin, users: ($users | split("\n") | map(select(length > 0)))}' >"$WORK/tokens.json"
[ "$(jq '.users | length' "$WORK/tokens.json")" = "$USERS" ] || { echo "user creation failed" >&2; exit 1; }

echo "== sampling every 2s -> samples.csv"
echo "t_seconds,pool_acquired,pool_empty_acquires_total,pool_wait_seconds_total,in_flight,lock_waiters,outbox_pending,outbox_oldest_age_s,db_wait_events" >"$OUT/samples.csv"
(
  start=$(date +%s)
  while true; do
    printf '%s,%s,%s,%s,%s,%s,%s,%s,%s\n' "$(( $(date +%s) - start ))" \
      "$(metric $API_METRICS_PORT fincore_db_pool_acquired_conns)" \
      "$(metric $API_METRICS_PORT fincore_db_pool_empty_acquires_total)" \
      "$(metric $API_METRICS_PORT fincore_db_pool_acquire_wait_seconds_total)" \
      "$(metric $API_METRICS_PORT fincore_http_requests_in_flight)" \
      "$(sql "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock'" 2>/dev/null || echo)" \
      "$(metric $WORKER_METRICS_PORT fincore_outbox_pending_events)" \
      "$(metric $WORKER_METRICS_PORT fincore_outbox_oldest_pending_age_seconds)" \
      "$(sql "SELECT coalesce(string_agg(e || '=' || n, ' '), '') FROM (SELECT wait_event_type || ':' || wait_event AS e, count(*) n FROM pg_stat_activity WHERE state = 'active' AND backend_type = 'client backend' AND wait_event IS NOT NULL GROUP BY 1 ORDER BY 2 DESC) w" 2>/dev/null || echo)" >>"$OUT/samples.csv"
    sleep 2
  done
) &
SAMPLER=$!

echo "== k6 $PROFILE"
set +e
mkdir -p "$WORK/raw"
docker run --rm --network host -u "$(id -u):$(id -g)" \
  -v "$ROOT/devops/scripts/loadtest.js:/scripts/loadtest.js:ro" -v "$WORK:/work:ro" -v "$OUT:/out" -v "$WORK/raw:/raw" \
  -e PROFILE="$PROFILE" -e BASE_URL="http://127.0.0.1:$API_PORT" -e TOKENS_FILE=/work/tokens.json \
  "$K6_IMAGE" run --quiet --out csv=/raw/raw.csv.gz /scripts/loadtest.js 2>&1 | tee "$WORK/k6.log" | tail -20
K6_EXIT=${PIPESTATUS[0]}
set -e

echo "== after the run"
for _ in $(seq 1 300); do
  [ "$(metric $WORKER_METRICS_PORT fincore_outbox_pending_events)" = 0 ] && break
  sleep 1
done
kill "$SAMPLER" 2>/dev/null || true; SAMPLER=""
RECONCILE=$(dc run --rm -T fincorectl reconcile 2>&1) && REC_OK=yes || REC_OK=NO

MON_OK=yes
if [ "$MON" = 1 ]; then
  sleep 12 # final scrapes after k6 ends
  K6_REQS=$(jq '.metrics.http_reqs.values.count' "$OUT/summary-$PROFILE.json")
  API_REQS=$(pq 'sum(fincore_http_requests_total{job="fincore-api",route=~"/api/v1/.+"})')
  RUN_S=$(( $(jq -r '.state.testRunDurationMs' "$OUT/summary-$PROFILE.json" | cut -d. -f1) / 1000 + 60 ))
  FIRED=$(pq "count(max_over_time(ALERTS{alertstate=\"firing\"}[${RUN_S}s])) or vector(0)")
  K6_P99=$(jq '.metrics.http_req_duration.values["p(99)"]' "$OUT/summary-$PROFILE.json")
  PROM_P99=$(pq "histogram_quantile(0.99, sum by (le) (increase(fincore_http_request_duration_seconds_bucket{job=\"fincore-api\",route=~\"/api/v1/.+\"}[${RUN_S}s]))) * 1000")
  AVAIL=$(pq 'slo:error_budget_remaining:ratio{slo="availability"}')
  LAT=$(pq 'slo:error_budget_remaining:ratio{slo="latency"}')
  [ "$K6_REQS" = "$API_REQS" ] || MON_OK=NO
  [ "$FIRED" = 0 ] || MON_OK=NO
  # Server-side p99 excludes network time, so it must not exceed the client's.
  # The histogram is bucketed, so allow up to the next bucket boundary.
  awk -v s="$PROM_P99" -v c="$K6_P99" 'BEGIN { exit !(s <= c * 2.5 + 1) }' || MON_OK=NO
  {
    echo "monitoring:       MONITORING=1 (Prometheus scraped the run)"
    echo "  requests:       API counted $API_REQS, k6 sent $K6_REQS ($([ "$K6_REQS" = "$API_REQS" ] && echo exact match || echo MISMATCH))"
    echo "  p99:            server-side (histogram) ${PROM_P99} ms, client-side (k6) ${K6_P99} ms"
    echo "  alerts fired:   $FIRED during the run"
    echo "  SLO budget:     availability $AVAIL, latency $LAT (1 = untouched)"
    echo "  verdict:        $MON_OK"
  } >"$OUT/monitoring.txt"
fi

{
  echo "profile:          $PROFILE"
  echo "date:             $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  # Results of runs (including this one) are not "uncommitted code".
  echo "commit:           $(git -C "$ROOT" rev-parse --short HEAD)$(git -C "$ROOT" diff --quiet -- . ':(exclude)docs/performance' || echo ' (+ uncommitted changes)')"
  echo "cpu:              $(lscpu | sed -n 's/^Model name: *//p') ($(nproc) threads)"
  echo "memory:           $(free -g | awk '/Mem:/ {print $2}') GiB"
  echo "os:               $(uname -sr)"
  echo "docker:           $(docker version --format '{{.Server.Version}}')"
  echo "k6:               $(docker run --rm "$K6_IMAGE" version | head -1)"
  echo "postgres:         $(sql 'SHOW server_version'), default config"
  echo "api pool size:    $API_DB_MAX_CONNS (DB_MAX_CONNS)"
  echo "rate limits:      per-user $RATE_LIMIT_USER_PER_SEC/s, money $RATE_LIMIT_MONEY_PER_SEC/s (raised for the load test)"
  echo "users/accounts:   $USERS"
  echo "load generator:   same machine as the stack (k6 in Docker, host network)"
  echo
  echo "k6 exit code:     $K6_EXIT (non-zero = a threshold failed: correctness, or the steady p99 guard)"
  echo "payments:         $(sql "SELECT string_agg(status || '=' || n, ' ') FROM (SELECT status, count(*) n FROM payments GROUP BY status ORDER BY status) s")"
  echo "ledger entries:   $(sql 'SELECT count(*) FROM ledger_entries')"
  echo "notifications:    $(sql 'SELECT count(*) FROM notifications')"
  echo "outbox pending:   $(sql 'SELECT count(*) FROM outbox_events WHERE processed_at IS NULL') after drain"
  echo "max outbox lag:   $(awk -F, 'NR>1 && $8!="" && $8>m {m=$8} END {printf "%.1f s\n", m}' "$OUT/samples.csv")"
  echo "max lock waiters: $(awk -F, 'NR>1 && $6!="" && $6>m {m=$6} END {print m+0}' "$OUT/samples.csv")"
  echo "pool waits:       $(metric $API_METRICS_PORT fincore_db_pool_empty_acquires_total) acquires waited, $(metric $API_METRICS_PORT fincore_db_pool_acquire_wait_seconds_total) s total"
  echo "reconcile:        $REC_OK"
  if [ "$MON" = 1 ]; then cat "$OUT/monitoring.txt"; fi
} | tee "$OUT/run.txt"
echo "$RECONCILE" >"$OUT/reconcile.txt"

python3 "$ROOT/devops/scripts/loadtest_report.py" "$WORK/raw/raw.csv.gz" "$OUT/summary-$PROFILE.json" "$OUT/run.txt" "$OUT/samples.csv" "$OUT"
sed -n '/## Per stage/,/## Per endpoint/p' "$OUT/report.md"
echo "results: $OUT"
[ "$REC_OK" = yes ] && [ "$K6_EXIT" = 0 ] && [ "$MON_OK" = yes ]
