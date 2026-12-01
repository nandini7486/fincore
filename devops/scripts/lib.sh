# Shared helpers for the check scripts. Source it; it does nothing on its own.
#
#   . "$(dirname "$0")/lib.sh"
#
# smoke.sh uses only the result helpers (pass, fail, finish). The
# Docker checks also use the Compose helpers: set COMPOSE_PROJECT_NAME, the
# port variables and, optionally, DC_PROFILES (e.g. "ai monitoring") and
# LOG_SERVICES (printed on failure) before calling compose_setup.
# shellcheck shell=bash disable=SC2034 # CODE, BODY, PASS... are read by the callers

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)

# --- results ------------------------------------------------------------------
PASS=0
FAIL=0
pass() { PASS=$((PASS + 1)); printf '  ok    %s\n' "$1"; }
fail() { FAIL=$((FAIL + 1)); printf '  FAIL  %s\n' "$1"; }
# check DESCRIPTION 'condition': the condition is eval'd. Conditions grep
# captured output ('grep -q x <<<"$OUT"'), never 'producer | grep -q x': under
# pipefail an early-exiting grep gives the producer SIGPIPE, which can flip
# the result.
check() { if eval "$2"; then pass "$1"; else fail "$1"; fi; }
# until_ok SECONDS 'condition': poll every 2 s until it holds or time runs out.
until_ok() { local end=$((SECONDS + $1)); while [ $SECONDS -lt $end ]; do eval "$2" && return 0; sleep 2; done; return 1; }
# finish NAME: print the summary line; the exit status is the verdict.
finish() { echo; echo "$1: $PASS passed, $FAIL failed"; [ "$FAIL" -eq 0 ]; }

# --- HTTP ---------------------------------------------------------------------
# req METHOD URL TOKEN [BODY] [IDEMPOTENCY_KEY] -> sets CODE and BODY.
# A URL starting with / is relative to $BASE.
req() {
  local url=$2 args=(-s -X "$1" -o "$WORK/body" -w '%{http_code}')
  case $url in /*) url=$BASE$url ;; esac
  [ -n "${3:-}" ] && args+=(-H "Authorization: Bearer $3")
  [ -n "${5:-}" ] && args+=(-H "Idempotency-Key: $5")
  [ -n "${4:-}" ] && args+=(-H 'Content-Type: application/json' -d "$4")
  CODE=$(curl "${args[@]}" "$url" || echo 000)
  BODY=$(cat "$WORK/body" 2>/dev/null || true)
}

# --- Compose ------------------------------------------------------------------
dc() {
  local p profiles=()
  for p in ${DC_PROFILES:-}; do profiles+=(--profile "$p"); done
  docker compose -f "$ROOT/devops/docker-compose.yml" "${profiles[@]}" "$@"
}
# Runs at exit: optional before_cleanup hook, logs on failure, then removes
# the project's containers and volumes.
compose_cleanup() {
  if declare -F before_cleanup >/dev/null; then before_cleanup || true; fi
  # shellcheck disable=SC2086 # LOG_SERVICES is a word list
  if [ "$FAIL" -gt 0 ]; then dc logs --no-color --tail 40 ${LOG_SERVICES:-} >&2 || true; fi
  dc --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
compose_setup() {
  WORK=$(mktemp -d)
  trap compose_cleanup EXIT
}
# compose_start TIMEOUT SERVICE...: fresh project, image built, a new JWT
# signing key (and its public half when the ai service is started), then up.
compose_start() {
  local timeout=$1; shift
  dc --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
  dc build --quiet
  JWT_SIGNING_KEY=$(docker run --rm --entrypoint /app/fincorectl "fincore:$FINCORE_VERSION" jwt-key generate)
  export JWT_SIGNING_KEY
  if [[ " $* " == *" ai "* ]]; then
    JWT_PUBLIC_KEY=$(printf '%s\n' "$JWT_SIGNING_KEY" | docker run --rm -i --entrypoint /app/fincorectl "fincore:$FINCORE_VERSION" jwt-key public)
    export JWT_PUBLIC_KEY
  fi
  dc up -d --wait --wait-timeout "$timeout" "$@"
}
# api_token NAME EMAIL ROLE: creates a user with fincorectl (as the app
# login, in the image) and prints its API token.
api_token() { dc run --rm -T fincorectl user create -name "$1" -email "$2" -role "$3" 2>/dev/null | sed -n 's/^API token: //p'; }
# set_password EMAIL PASSWORD: through stdin, never argv.
set_password() { printf '%s\n' "$2" | dc run --rm -T fincorectl user set-password -email "$1" >/dev/null 2>&1; }
# owner_sql SQL: psql as the schema owner (for test setup and inspection).
owner_sql() { dc exec -T postgres psql -U "${POSTGRES_USER:-fincore}" -d fincore -tAc "$1"; }
