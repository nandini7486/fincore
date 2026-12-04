#!/usr/bin/env bash
# Sets up, or updates, the hosted FinCore on one Ubuntu server (ADR 0019,
# docs/DEPLOY.md). Run it on the server, from the repository:
#
#   sudo devops/deploy/setup.sh fincore.example.com     # first time
#   sudo devops/deploy/setup.sh                         # later: update and restart
#
# The domain must already point at this server (an A record, or the free
# <ip-with-dashes>.sslip.io name). Caddy then gets a Let's Encrypt
# certificate by itself.
#
# It installs Docker if missing, opens ports 80 and 443 in the server's own
# firewall, writes devops/deploy/.env.prod with fresh random secrets (once:
# it is never overwritten), builds the images, starts everything, and
# installs a nightly database backup. It never prints a secret.
set -euo pipefail

DEPLOY="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DEPLOY/../.." && pwd)"
ENV_FILE="$DEPLOY/.env.prod"
DOMAIN="${1:-}"

[ "$(id -u)" = 0 ] || { echo "run with sudo" >&2; exit 1; }

say() { printf '\n== %s\n' "$*"; }

say "Docker"
if ! command -v docker >/dev/null || ! docker compose version >/dev/null 2>&1; then
  apt-get update -q
  apt-get install -y -q docker.io docker-compose-v2
  systemctl enable --now docker
fi
docker compose version

say "Firewall: allow 80 and 443 (Oracle's Ubuntu images block everything but SSH)"
for port in 80 443; do
  rule=(-p tcp --dport "$port" -m conntrack --ctstate NEW -j ACCEPT)
  iptables -C INPUT "${rule[@]}" 2>/dev/null && continue
  # Before the image's catch-all REJECT, if there is one.
  reject=$(iptables -L INPUT --line-numbers -n | awk '$2 == "REJECT" {print $1; exit}')
  if [ -n "$reject" ]; then iptables -I INPUT "$reject" "${rule[@]}"; else iptables -A INPUT "${rule[@]}"; fi
done
if command -v netfilter-persistent >/dev/null; then netfilter-persistent save >/dev/null; fi

dc() {
  docker compose -f "$ROOT/devops/docker-compose.yml" -f "$DEPLOY/docker-compose.prod.yml" \
    --env-file "$ENV_FILE" --project-name fincore \
    --profile web --profile ai --profile monitoring "$@"
}
secret() { openssl rand -hex 24; }

say "Secrets ($ENV_FILE)"
if [ ! -f "$ENV_FILE" ]; then
  [ -n "$DOMAIN" ] || { echo "first run: give the domain, e.g. sudo $0 1-2-3-4.sslip.io" >&2; exit 1; }
  case "$DOMAIN" in
    *[!a-z0-9.-]* | .* | *. | *..* | "" ) echo "not a domain name: $DOMAIN" >&2; exit 1 ;;
  esac
  umask 077
  cat >"$ENV_FILE" <<EOF
# Written by setup.sh on $(date -u +%F). Secrets: never commit or share.
FINCORE_DOMAIN=$DOMAIN
POSTGRES_PASSWORD=$(secret)
APP_DB_PASSWORD=$(secret)
WORKER_DB_PASSWORD=$(secret)
AI_DB_PASSWORD=$(secret)
NATS_WORKER_PASSWORD=$(secret)
NATS_AI_PASSWORD=$(secret)
GRAFANA_ADMIN_PASSWORD=$(secret)
EOF
  echo "written"
else
  echo "kept (delete it only if you also delete the database volume)"
  if [ -n "$DOMAIN" ] && ! grep -qx "FINCORE_DOMAIN=$DOMAIN" "$ENV_FILE"; then
    echo "the domain differs from FINCORE_DOMAIN in $ENV_FILE: edit that file to change it" >&2
    exit 1
  fi
fi
chmod 600 "$ENV_FILE"

say "Build images"
# Build first: the JWT key is generated with the image's own fincorectl.
JWT_SIGNING_KEY=unset JWT_PUBLIC_KEY=unset dc build --quiet
if ! grep -q '^JWT_SIGNING_KEY=' "$ENV_FILE"; then
  key=$(docker run --rm --entrypoint /app/fincorectl fincore:dev jwt-key generate)
  pub=$(printf '%s\n' "$key" | docker run --rm -i --entrypoint /app/fincorectl fincore:dev jwt-key public)
  printf 'JWT_SIGNING_KEY=%s\nJWT_PUBLIC_KEY=%s\n' "$key" "$pub" >>"$ENV_FILE"
  unset key pub
  echo "JWT key generated"
fi

say "Start"
dc up -d --wait --wait-timeout 300 --remove-orphans
dc ps --format 'table {{.Service}}\t{{.Status}}'

say "Nightly database backup (03:30 UTC, last 7 kept, /var/backups/fincore)"
install -m 0755 "$DEPLOY/backup.sh" /usr/local/sbin/fincore-backup
printf '30 3 * * * root FINCORE_ROOT=%s /usr/local/sbin/fincore-backup >>/var/log/fincore-backup.log 2>&1\n' "$ROOT" >/etc/cron.d/fincore-backup
chmod 0644 /etc/cron.d/fincore-backup

DOMAIN=$(sed -n 's/^FINCORE_DOMAIN=//p' "$ENV_FILE")
cat <<EOF

FinCore is running at https://$DOMAIN
(the certificate can take a minute on first start).

Create your admin user and set a password:
  sudo docker compose -f devops/docker-compose.yml -f devops/deploy/docker-compose.prod.yml \\
    --env-file devops/deploy/.env.prod -p fincore run --rm fincorectl user create -name You -email you@example.com -role ADMIN
  (same prefix) run --rm -T fincorectl user set-password -email you@example.com

Grafana, Mailpit and Prometheus stay private. From your laptop:
  ssh -L 3000:127.0.0.1:3000 -L 8025:127.0.0.1:8025 ubuntu@$DOMAIN
then open http://localhost:3000 (admin; password: GRAFANA_ADMIN_PASSWORD in
devops/deploy/.env.prod) and http://localhost:8025.
EOF
