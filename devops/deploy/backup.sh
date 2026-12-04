#!/usr/bin/env bash
# Nightly logical backup of the FinCore database (installed by setup.sh as
# /usr/local/sbin/fincore-backup). Keeps the last 7. Restore, into an empty
# database:  gunzip -c FILE | docker compose ... exec -T postgres psql -U fincore -d fincore
set -euo pipefail
ROOT=${FINCORE_ROOT:?FINCORE_ROOT}
DIR=${BACKUP_DIR:-/var/backups/fincore}
KEEP=${BACKUP_KEEP:-7}
ENV_FILE=${FINCORE_ENV_FILE:-$ROOT/devops/deploy/.env.prod}
umask 077
mkdir -p "$DIR"
out="$DIR/fincore-$(date -u +%Y%m%dT%H%M%SZ).sql.gz"
docker compose -f "$ROOT/devops/docker-compose.yml" -f "$ROOT/devops/deploy/docker-compose.prod.yml" \
  --env-file "$ENV_FILE" -p "${COMPOSE_PROJECT_NAME:-fincore}" \
  exec -T postgres pg_dump -U fincore -d fincore --no-owner | gzip >"$out.part"
mv "$out.part" "$out"
ls -1t "$DIR"/fincore-*.sql.gz | tail -n +$((KEEP + 1)) | xargs -r rm --
echo "$(date -u +%FT%TZ) backup $out ($(du -h "$out" | cut -f1))"
