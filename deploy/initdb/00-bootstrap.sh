#!/bin/bash
# Runs once, on first start of an empty Postgres data directory.
set -euo pipefail
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
  -v owner_pw="$OPENDUTY_OWNER_PASSWORD" -v app_pw="$OPENDUTY_APP_PASSWORD" -v claim_pw="$OPENDUTY_CLAIM_PASSWORD" \
  -f /bootstrap.sql
