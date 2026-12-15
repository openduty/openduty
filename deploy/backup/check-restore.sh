#!/usr/bin/env bash
# Proves a backup restores: starts a throwaway Postgres in Docker, creates OpenDuty's database roles, restores the
# dump into it, and checks the result. Nothing it does touches the real database. Run it on a schedule.
#
#   deploy/backup/check-restore.sh data/backups/openduty-20260101-030000.sql.gz
#
# Environment: PG_IMAGE (default postgres:17: use the same major version as your database).
set -euo pipefail
dump=${1:?usage: check-restore.sh <dump.sql.gz>}
[ -r "$dump" ] || { echo "cannot read $dump" >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd)
image=${PG_IMAGE:-postgres:17}
name=openduty-restore-check-$$
cleanup() { docker rm -f "$name" >/dev/null 2>&1 || true; }
trap cleanup EXIT
docker run -d --name "$name" -e POSTGRES_PASSWORD=check -e POSTGRES_DB=openduty -v "$here/../bootstrap.sql:/bootstrap.sql:ro" "$image" >/dev/null
psql_() { docker exec -i "$name" psql -U postgres -d openduty -v ON_ERROR_STOP=1 "$@"; }
for _ in $(seq 60); do
  # The image restarts once while initialising, so ask for a real query, twice in a row.
  if psql_ -tAc 'select 1' >/dev/null 2>&1 && sleep 1 && psql_ -tAc 'select 1' >/dev/null 2>&1; then ready=1; break; fi
  sleep 1
done
[ -n "${ready:-}" ] || { echo "the scratch Postgres never started" >&2; exit 1; }
psql_ -v owner_pw=x -v app_pw=x -v claim_pw=x -f /bootstrap.sql >/dev/null
echo "restoring $dump ..."
# One transaction: either all of it restores or none of it does.
gzip -dc "$dump" | psql_ -1 -q -o /dev/null
read -r version migrations <<<"$(psql_ -tA -F ' ' -c 'select max(version), count(*) from schema_migration')"
echo "schema version $version ($migrations migrations applied)"
for t in org app_user membership service incident incident_event; do
  printf '  %-16s %s\n' "$t" "$(psql_ -tAc "select count(*) from $t")"
done
# The checkout's newest migration, to catch restoring a dump from a newer version into older code.
newest=$(ls "$here/../../internal/db/migrations" 2>/dev/null | sed -n 's/^\([0-9]*\)_.*/\1/p' | sort | tail -1 | sed 's/^0*//')
if [ -n "$newest" ] && [ "$version" -gt "$newest" ]; then
  echo "WARNING: the dump is at schema $version but this checkout only knows $newest: restore it only into the same or a newer release" >&2
fi
# Ownership and grants must have survived (a dump taken with --no-owner or --no-privileges restores without them, and
# the application then runs with the wrong rights).
wrong=$(psql_ -tAc "select count(*) from pg_tables where schemaname = 'public' and tableowner <> 'openduty_owner'")
if [ "$wrong" != "0" ]; then
  echo "$wrong tables are not owned by openduty_owner: the dump was taken with --no-owner. Take it again without that flag." >&2
  exit 1
fi
if [ "$(psql_ -tAc "select has_table_privilege('openduty_app', 'public.service', 'SELECT')")" != "t" ]; then
  echo "the application role has lost its grants: the dump was taken with --no-privileges. Take it again without that flag." >&2
  exit 1
fi
# Row-level security must have survived: the application role is refused (or sees nothing) until an organization is set.
seen=$(docker exec -i "$name" psql -U openduty_app -d openduty -tAc 'select count(*) from service' 2>&1 || true)
case "$seen" in
  0 | *"app.current_org_id is not set"*) ;;
  *) echo "row-level security did not restore as expected (the app role saw: $seen)" >&2; exit 1 ;;
esac
echo "OK: the backup restores, and row-level security is intact"
