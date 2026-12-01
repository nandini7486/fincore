#!/bin/sh
# Runs once, when the PostgreSQL volume is first initialised.
#
# Creates the logins the API (and fincorectl) and the worker connect as. They
# own nothing and have no privileges of their own: everything comes from
# membership of fincore_app, whose grants are made by the migrations. The
# worker gets its own login so its sessions are identifiable
# (pg_stat_activity), and can be limited or rotated without touching the API.
# The schema owner (POSTGRES_USER) is used only by the migrate step.
set -eu
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
     -v app_user="$APP_DB_USER" -v app_password="$APP_DB_PASSWORD" \
     -v worker_user="$WORKER_DB_USER" -v worker_password="$WORKER_DB_PASSWORD" \
     -v ai_user="$AI_DB_USER" -v ai_password="$AI_DB_PASSWORD" <<'SQL'
SELECT 'CREATE ROLE fincore_app NOLOGIN'
 WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'fincore_app') \gexec
CREATE ROLE :"app_user" LOGIN PASSWORD :'app_password' NOSUPERUSER NOCREATEDB NOCREATEROLE;
GRANT fincore_app TO :"app_user";
CREATE ROLE :"worker_user" LOGIN PASSWORD :'worker_password' NOSUPERUSER NOCREATEDB NOCREATEROLE;
GRANT fincore_app TO :"worker_user";

-- The AI service's login (ADR 0011): member of fincore_ai only (SELECT on
-- three views, granted by migration 00012), read-only by default.
SELECT 'CREATE ROLE fincore_ai NOLOGIN'
 WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'fincore_ai') \gexec
CREATE ROLE :"ai_user" LOGIN PASSWORD :'ai_password' NOSUPERUSER NOCREATEDB NOCREATEROLE;
GRANT fincore_ai TO :"ai_user";
ALTER ROLE :"ai_user" SET default_transaction_read_only = on;
SQL
