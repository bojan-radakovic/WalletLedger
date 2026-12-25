#!/usr/bin/env bash
# Creates the database and its roles. The PostgreSQL image runs this once, on an empty
# data directory. The tests use the same script.
set -euo pipefail

: "${WALLET_OWNER_PASSWORD:?is not set}" "${WALLET_APP_PASSWORD:?is not set}"
: "${WALLET_RELAY_PASSWORD:?is not set}" "${WALLET_REPORTS_PASSWORD:?is not set}"

psql --set ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname postgres \
  --set owner_password="$WALLET_OWNER_PASSWORD" --set app_password="$WALLET_APP_PASSWORD" \
  --set relay_password="$WALLET_RELAY_PASSWORD" --set reports_password="$WALLET_REPORTS_PASSWORD" <<'SQL'
-- Owns the schema and runs the migrations.
CREATE ROLE wallet_owner LOGIN PASSWORD :'owner_password';
-- One role per service. The migrations give each only the privileges it needs.
CREATE ROLE wallet_app LOGIN PASSWORD :'app_password';
CREATE ROLE wallet_relay LOGIN PASSWORD :'relay_password';
CREATE ROLE wallet_reports LOGIN PASSWORD :'reports_password';

CREATE DATABASE wallet OWNER wallet_owner;
REVOKE ALL ON DATABASE wallet FROM PUBLIC;
GRANT CONNECT ON DATABASE wallet TO wallet_app, wallet_relay, wallet_reports;
SQL
