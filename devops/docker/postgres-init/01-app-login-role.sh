#!/bin/sh
# Runs once, when the PostgreSQL volume is first initialised.
#
# Creates the login role the API, worker and fincorectl connect as. It owns
# nothing and has no privileges of its own: everything comes from membership
# of fincore_app, whose table grants are made by migration 00008. The schema
# owner (POSTGRES_USER) is used only by the migrate step.
set -eu
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
     -v app_user="$APP_DB_USER" -v app_password="$APP_DB_PASSWORD" \
     -v ai_user="$AI_DB_USER" -v ai_password="$AI_DB_PASSWORD" <<'SQL'
SELECT 'CREATE ROLE fincore_app NOLOGIN'
 WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'fincore_app') \gexec
CREATE ROLE :"app_user" LOGIN PASSWORD :'app_password' NOSUPERUSER NOCREATEDB NOCREATEROLE;
GRANT fincore_app TO :"app_user";

-- The AI service's login (ADR 0011): member of fincore_ai only (SELECT on
-- three views, granted by migration 00012), read-only by default.
SELECT 'CREATE ROLE fincore_ai NOLOGIN'
 WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'fincore_ai') \gexec
CREATE ROLE :"ai_user" LOGIN PASSWORD :'ai_password' NOSUPERUSER NOCREATEDB NOCREATEROLE;
GRANT fincore_ai TO :"ai_user";
ALTER ROLE :"ai_user" SET default_transaction_read_only = on;
SQL
