#!/usr/bin/env bash
# Static checks for devops/monitoring (no running stack needed, ~10 s):
#   1. generated files are up to date with their generators
#      (rule tests from rules + RUNBOOK; dashboard from generate.py),
#      and every alert has a firing test and a working runbook link;
#   2. promtool: config valid, rules valid, rule unit tests pass;
#   3. amtool: Alertmanager config valid.
# Images are the pinned versions from docker-compose.yml.
set -uo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
M="$ROOT/devops/monitoring"
PROM_IMAGE=prom/prometheus:v3.16.0
AM_IMAGE=prom/alertmanager:v0.35.1
fail=0
step() { echo "== $1"; }
mark() { [ "$1" = 0 ] && echo "   ok" || { echo "   FAILED"; fail=1; }; }

step "generated files are current"
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
cp -r "$M" "$T/m"
# Order matters: SLO rules first (the rule tests read them).
if ( python3 "$T/m/prometheus/slo/generate.py" && python3 "$T/m/prometheus/tests/generate.py" && python3 "$T/m/grafana/generate.py" ) >/dev/null \
  && diff -q "$T/m/prometheus/rules/slo.yml" "$M/prometheus/rules/slo.yml" \
  && diff -q "$T/m/prometheus/tests/fincore_test.yml" "$M/prometheus/tests/fincore_test.yml" \
  && diff -rq "$T/m/grafana/dashboards" "$M/grafana/dashboards"; then
  mark 0
else
  echo "   stale or failing: run the generators in devops/monitoring and commit the result"
  mark 1
fi

step "promtool check config + rules"
{ docker run --rm -v "$M/prometheus:/p:ro" --entrypoint promtool $PROM_IMAGE check config /p/prometheus.yml >/dev/null \
  && docker run --rm -v "$M/prometheus:/p:ro" --entrypoint promtool $PROM_IMAGE check rules /p/rules/fincore.yml /p/rules/slo.yml | grep -v '^\s*$' | tail -1; } && mark 0 || mark 1

step "promtool test rules"
docker run --rm -v "$M/prometheus:/p:ro" -w /p/tests --entrypoint promtool $PROM_IMAGE test rules fincore_test.yml | grep -v '^\s*$' | tail -1 && mark 0 || mark 1

step "amtool check-config"
docker run --rm -v "$M/alertmanager:/a:ro" --entrypoint amtool $AM_IMAGE check-config /a/alertmanager.yml >/dev/null && mark 0 || mark 1

exit $fail
