#!/usr/bin/env bash
# Runs the acceptance tests against a disposable OpenDuty server.
#
# It needs a throwaway Postgres where you can create a database, the three OpenDuty roles already created (see
# deploy/bootstrap.sql), terraform on the path, and Go. Nothing here touches any other database or server.
#
#   PG_ADMIN_CMD   a command that runs psql as a superuser, reading SQL on stdin
#                  (e.g. "docker exec -i my-postgres psql -U postgres -v ON_ERROR_STOP=1")
#   PG_HOST_PORT   host:port the roles reach that Postgres on (e.g. 127.0.0.1:54329)
#   OWNER_PW, APP_PW, CLAIM_PW   passwords of openduty_owner, openduty_app, openduty_claim
set -euo pipefail
: "${PG_ADMIN_CMD:?}" "${PG_HOST_PORT:?}" "${OWNER_PW:?}" "${APP_PW:?}" "${CLAIM_PW:?}"
here=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$here/.." && pwd)
work=$(mktemp -d)
db="tfacc_$(date +%s)_$$"
port=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
admin_pw=$(python3 -c 'import secrets;print(secrets.token_urlsafe(24))')
pid=""
cleanup() {
  [ -n "$pid" ] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null || true
  echo "DROP DATABASE IF EXISTS \"$db\" WITH (FORCE);" | $PG_ADMIN_CMD >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

echo "CREATE DATABASE \"$db\" OWNER openduty_owner;" | $PG_ADMIN_CMD >/dev/null
printf 'GRANT CONNECT ON DATABASE "%s" TO openduty_app, openduty_claim;\n\\c "%s"\nALTER SCHEMA public OWNER TO openduty_owner;\nGRANT USAGE ON SCHEMA public TO openduty_app, openduty_claim;\n' "$db" "$db" | $PG_ADMIN_CMD >/dev/null

(cd "$root" && go build -o "$work/openduty" ./cmd/openduty)
url() { echo "postgres://openduty_$1:$2@$PG_HOST_PORT/$db"; }
OPENDUTY_OWNER_DATABASE_URL=$(url owner "$OWNER_PW") OPENDUTY_DATABASE_URL=$(url app "$APP_PW") OPENDUTY_CLAIM_DATABASE_URL=$(url claim "$CLAIM_PW") \
OPENDUTY_LISTEN="127.0.0.1:$port" OPENDUTY_BASE_URL="http://127.0.0.1:$port" OPENDUTY_SIGNING_SECRET=acceptance-only-secret \
OPENDUTY_ADMIN_EMAIL=admin@acceptance.test OPENDUTY_ADMIN_PASSWORD="$admin_pw" \
  "$work/openduty" >"$work/server.log" 2>&1 &
pid=$!
for _ in $(seq 1 60); do curl -fs "http://127.0.0.1:$port/api/v1/auth/config" >/dev/null 2>&1 && break; sleep 1; done
curl -fs "http://127.0.0.1:$port/api/v1/auth/config" >/dev/null || { echo "the server did not start:"; tail -20 "$work/server.log"; exit 1; }

cd "$here"
TF_ACC=1 OPENDUTY_URL="http://127.0.0.1:$port" OPENDUTY_EMAIL=admin@acceptance.test OPENDUTY_PASSWORD="$admin_pw" \
  go test -count=1 -timeout 15m -v ./internal/provider -run 'TestAcc' "$@"
