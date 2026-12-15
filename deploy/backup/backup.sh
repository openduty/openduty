#!/usr/bin/env bash
# Takes a backup of OpenDuty's database (its only datastore), checks that it is whole, and keeps the newest N.
#
#   deploy/backup/backup.sh [backup-dir]            # default ./data/backups
#
# Environment:
#   DUMP_CMD     command that writes a plain-SQL dump to stdout
#                (default: docker compose exec -T postgres pg_dump -U postgres openduty)
#   KEEP         how many backups to keep (default 14)
#   ENV_FILE     if set, also copies this file (the secrets: OPENDUTY_SIGNING_SECRET and the database passwords) next
#                to the dump with mode 600. A dump without the signing secret cannot restore two-factor seeds or
#                check credentials. Keep both, and encrypt them before they leave the machine.
#
# The dump keeps ownership and grants (do NOT add --no-owner): the application's three database roles and its
# row-level security depend on them. See guides/backup-restore-upgrade.md.
set -euo pipefail
dir=${1:-./data/backups}
keep=${KEEP:-14}
DUMP_CMD=${DUMP_CMD:-docker compose exec -T postgres pg_dump -U postgres openduty}
umask 077
mkdir -p "$dir"
ts=$(date -u +%Y%m%d-%H%M%S)
out="$dir/openduty-$ts.sql.gz"
tmp="$out.partial"
trap 'rm -f "$tmp"' EXIT
# shellcheck disable=SC2086
$DUMP_CMD | gzip -9 > "$tmp"
# pg_dump can fail after writing a good start; pipefail catches the exit status, and these catch a quiet short file.
gzip -t "$tmp"
if ! gzip -dc "$tmp" | tail -n 5 | grep -q "PostgreSQL database dump complete"; then
  echo "backup is incomplete: the dump has no end marker" >&2
  exit 1
fi
mv "$tmp" "$out"
if [ -n "${ENV_FILE:-}" ]; then
  cp "$ENV_FILE" "$dir/openduty-$ts.env"
  chmod 600 "$dir/openduty-$ts.env"
fi
# Keep the newest N dumps (and drop the matching env copies).
# shellcheck disable=SC2012
ls -1t "$dir"/openduty-*.sql.gz 2>/dev/null | tail -n +"$((keep + 1))" | while read -r old; do
  rm -f "$old" "${old%.sql.gz}.env"
done
echo "$out ($(wc -c < "$out" | tr -d ' ') bytes)"
