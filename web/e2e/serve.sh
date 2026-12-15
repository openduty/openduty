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
# The browser matrix repeatedly signs in as the same seeded accounts from loopback.
OPENDUTY_LOGIN_ACCOUNT_PER_MINUTE=1000 OPENDUTY_LOGIN_CLIENT_PER_MINUTE=3000 \
OPENDUTY_OWNER_DATABASE_URL=$(U owner ownerpw) OPENDUTY_DATABASE_URL=$(U app apppw) OPENDUTY_CLAIM_DATABASE_URL=$(U claim claimpw) \
OPENDUTY_GRPC_LISTEN=127.0.0.1:$((PORT + 100)) OPENDUTY_LISTEN=127.0.0.1:$PORT OPENDUTY_BASE_URL=http://127.0.0.1:$PORT \
OPENDUTY_SIGNING_SECRET=e2e-signing OPENDUTY_TELEGRAM_WEBHOOK_SECRET=e2e-tg-secret OPENDUTY_TELEGRAM_BOT_USERNAME=e2e_duty_bot OPENDUTY_ADMIN_EMAIL=admin@e2e.test OPENDUTY_ADMIN_PASSWORD=e2e-password-123 \
  "$W/openduty" >"$W/log" 2>&1 &
SP=$!
# Wait for the server (migrations run at start), then add one member per role to the default organization.
# There is no API to create members, so this is seeded directly; the password is the same for all of them (the target-* ones, one per browser, are the ones whose role tests change).
# /healthz answers before the migrations and the first-boot admin are finished, so wait for the admin's membership.
ready=
for _ in $(seq 200); do
  kill -0 $SP 2>/dev/null || { cat "$W/log"; exit 1; }
  n=$(printf '\\c %s\nSELECT count(*) FROM membership;\n' "$DB" | $ADMIN -tA 2>/dev/null | tail -1 || true)
  [ "${n:-0}" -ge 1 ] 2>/dev/null && ready=1 && break
  sleep 0.3
done
[ -n "$ready" ] || { echo "the server never finished starting"; cat "$W/log"; exit 1; }
HASH='$argon2id$v=19$m=19456,t=2,p=1$MQ0H18Gq2TZ6Wv3Yk5M0ng$z/OETmMoF9IOf96FDqAON5CA2Yc1zZmLWmkabMohj9A' # e2e-password-123
{
  printf '\\c %s\n' "$DB"
  # Keep the multi-organization account outside the default team's fixtures.
  cat <<SQL
WITH o AS (INSERT INTO org(name,slug) VALUES ('North','north'),('South','south') RETURNING id),
     u AS (INSERT INTO app_user(email,name) VALUES ('switch@e2e.test','Switcher') RETURNING id),
     c AS (INSERT INTO app_user_credential(user_id,password_hash) SELECT id,'$HASH' FROM u)
INSERT INTO membership(user_id,org_id,role) SELECT u.id,o.id,'viewer' FROM u CROSS JOIN o;
SQL
  for role in viewer responder admin target-chromium target-firefox target-webkit twofa-chromium twofa-firefox twofa-webkit tg-chromium tg-firefox tg-webkit; do
    level=$role; case $role in target-*|twofa-*|tg-*) level=viewer ;; esac
    printf "WITH u AS (INSERT INTO app_user (email, name, timezone) VALUES ('%s-member@e2e.test', 'E2E %s', 'UTC') RETURNING id), c AS (INSERT INTO app_user_credential (user_id, password_hash) SELECT id, '%s' FROM u) INSERT INTO membership (user_id, org_id, role) SELECT u.id, (SELECT id FROM org WHERE slug = 'default'), '%s' FROM u;\n" "$role" "$role" "$HASH" "$level"
  done
} | $ADMIN >/dev/null
echo "E2E READY"
wait $SP || { cat "$W/log"; exit 1; }
