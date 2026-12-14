#!/usr/bin/env bash
# Starts a real OpenDuty (front-end embedded) on a fresh database and stays in the foreground until stopped.
# Needs: Go, Node, and Postgres with the roles from deploy/bootstrap.sql. Env:
#   E2E_PG_ADMIN   command that runs psql as a superuser reading SQL on stdin
#                  (default: docker exec -i openduty-test-pg psql -U postgres -v ON_ERROR_STOP=1)
#   E2E_PG_HOSTPORT host:port the app connects to (default 127.0.0.1:54329)
#   E2E_PORT        port for the server (default 18900)
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
PORT=${E2E_PORT:-18900}
HP=${E2E_PG_HOSTPORT:-127.0.0.1:54329}
ADMIN=${E2E_PG_ADMIN:-docker exec -i openduty-test-pg psql -U postgres -v ON_ERROR_STOP=1}
DB=e2e_$$
W=$(mktemp -d)
cleanup() {
  kill "${SP:-0}" 2>/dev/null || true; wait "${SP:-0}" 2>/dev/null || true
  echo "DROP DATABASE IF EXISTS $DB WITH (FORCE);" | $ADMIN >/dev/null 2>&1 || true
  find "$ROOT/internal/ui/dist" -mindepth 1 ! -name placeholder.html -delete 2>/dev/null || true
  rm -rf "$W"
}
trap cleanup EXIT INT TERM
echo "CREATE DATABASE $DB OWNER openduty_owner;" | $ADMIN >/dev/null
printf 'GRANT CONNECT ON DATABASE %s TO openduty_app, openduty_claim;\n\\c %s\nALTER SCHEMA public OWNER TO openduty_owner;\nGRANT USAGE ON SCHEMA public TO openduty_app, openduty_claim;\n' "$DB" "$DB" | $ADMIN >/dev/null
cd "$ROOT/web"
# Rebuild the UI when any source is newer than the last export, so tests never run against a stale build.
if [ ! -f out/index.html ] || [ -n "${E2E_REBUILD_UI:-}" ] || [ -n "$(find src public package.json -newer out/index.html -print -quit)" ]; then npm run build >/dev/null; fi
cp -R out/. "$ROOT/internal/ui/dist/"
(cd "$ROOT" && go build -o "$W/openduty" ./cmd/openduty)
find "$ROOT/internal/ui/dist" -mindepth 1 ! -name placeholder.html -delete
U() { echo "postgres://openduty_$1:$2@$HP/$DB"; }
OPENDUTY_OWNER_DATABASE_URL=$(U owner ownerpw) OPENDUTY_DATABASE_URL=$(U app apppw) OPENDUTY_CLAIM_DATABASE_URL=$(U claim claimpw) \
OPENDUTY_GRPC_LISTEN=127.0.0.1:$((PORT + 100)) OPENDUTY_LISTEN=127.0.0.1:$PORT OPENDUTY_BASE_URL=http://127.0.0.1:$PORT \
OPENDUTY_SIGNING_SECRET=e2e-signing OPENDUTY_ADMIN_EMAIL=admin@e2e.test OPENDUTY_ADMIN_PASSWORD=e2e-password-123 \
  "$W/openduty" >"$W/log" 2>&1 &
SP=$!
wait $SP || { cat "$W/log"; exit 1; }
