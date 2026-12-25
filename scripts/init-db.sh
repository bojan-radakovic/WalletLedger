#!/usr/bin/env bash
# Creates the database and its two roles. The PostgreSQL image runs this once, on an empty
# data directory. The tests use the same script.
set -euo pipefail

: "${WALLET_OWNER_PASSWORD:?is not set}" "${WALLET_APP_PASSWORD:?is not set}"

psql --set ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname postgres \
  --set owner_password="$WALLET_OWNER_PASSWORD" --set app_password="$WALLET_APP_PASSWORD" <<'SQL'
-- Owns the schema and runs the migrations.
CREATE ROLE wallet_owner LOGIN PASSWORD :'owner_password';
-- Used by the service. The migrations give it only the privileges it needs.
CREATE ROLE wallet_app LOGIN PASSWORD :'app_password';

CREATE DATABASE wallet OWNER wallet_owner;
REVOKE ALL ON DATABASE wallet FROM PUBLIC;
GRANT CONNECT ON DATABASE wallet TO wallet_app;
SQL
