#!/usr/bin/env bash
# The gate before every new phase (docs/TESTING.md). Every step prints its
# own result and the gate fails if any step fails; nothing is hidden.
#
# Usage: FINCORE_TEST_DATABASE_URL=postgres://user:pass@host:port/db devops/scripts/gate.sh
# The user must be allowed to CREATE DATABASE.
set -uo pipefail  # a failing command before "| tail" must fail its step
: "${FINCORE_TEST_DATABASE_URL:?set FINCORE_TEST_DATABASE_URL}"
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
cd "$ROOT/backend"
fail=0

# Preflight: without the test database every database test fails at once and
# buries the cause. Say it plainly instead.
if ! psql "$FINCORE_TEST_DATABASE_URL" -qtAc 'SELECT 1' >/dev/null 2>&1; then
  echo "== preflight: cannot reach FINCORE_TEST_DATABASE_URL (is the test database running?)"
  echo "== GATE FAILED"
  exit 1
fi
step() { echo "== $1"; }
mark() { [ "$1" = 0 ] && echo "   ok" || { echo "   FAILED"; fail=1; }; }

step "gofmt";       out=$(gofmt -l .); echo "$out"; [ -z "$out" ]; mark $?
step "go vet";      go vet ./...; mark $?
step "go mod tidy"; go mod tidy -diff; mark $?
step "go test -race (all packages)"
go test -race -count=1 ./... 2>&1 | grep -v '^?'; mark "${PIPESTATUS[0]}"

step "migration round trip on an empty database"
MIG=$(python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/fincore_gate_mig")))' "$FINCORE_TEST_DATABASE_URL")
psql "$FINCORE_TEST_DATABASE_URL" -qc 'DROP DATABASE IF EXISTS fincore_gate_mig' -c 'CREATE DATABASE fincore_gate_mig' 2>/dev/null
( export DATABASE_URL=$MIG; go run ./cmd/migrate up >/dev/null && go run ./cmd/migrate reset >/dev/null &&
  go run ./cmd/migrate up >/dev/null && go run ./cmd/migrate status | tail -3 ); mark $?
psql "$FINCORE_TEST_DATABASE_URL" -qc 'DROP DATABASE IF EXISTS fincore_gate_mig' 2>/dev/null

# A check script, showing only its failures and summary line.
run_check() { "$ROOT/devops/scripts/$1" 2>&1 | grep -E "FAIL|stale|${1%.sh}:"; mark "${PIPESTATUS[0]}"; }

step "smoke test (real binaries over HTTP)"
FINCORE_ADMIN_DATABASE_URL=$FINCORE_TEST_DATABASE_URL run_check smoke.sh
step "compose check (image + full stack)"; run_check compose-check.sh

step "AI service: ruff, mypy --strict, pytest (frozen lock)"
UV=$(command -v uv || echo "$HOME/.local/bin/uv")
( cd "$ROOT/ai-service" && "$UV" sync --frozen -q && "$UV" run ruff check -q . && "$UV" run ruff format --check -q . \
  && "$UV" run mypy src | tail -1 && "$UV" run pytest -q -p no:cacheprovider | tail -1 ); mark $?
step "AI service end to end (containers, with the Go API)"; run_check ai-check.sh

step "frontend: npm ci, lint, types, unit tests, build"
( cd "$ROOT/frontend" && npm ci --silent && npm run -s lint && npm run -s typecheck && npm test --silent 2>&1 | tail -3 \
  && npm run -s build >/dev/null ); mark $?

step "dashboard end to end (containers, two browsers)"
"$ROOT/devops/scripts/web-check.sh" 2>&1 | grep -E 'FAIL|passed|failed|web-check:'; mark "${PIPESTATUS[0]}"

step "monitoring lint (promtool, amtool, generated files)"; run_check monitoring-lint.sh
step "monitoring check (stack, dashboards, real alerts end to end)"; run_check monitoring-check.sh

step "deployment check (production configuration: Caddy, secrets, backups, arm64)"; run_check deploy-check.sh

echo "== GATE $([ $fail = 0 ] && echo PASSED || echo FAILED)"
exit $fail
