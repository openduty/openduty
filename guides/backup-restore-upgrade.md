# Backup, restore and upgrade

OpenDuty keeps everything in one PostgreSQL database. That makes backup simple, and it means the backup is the whole
product: if the database is gone and you have no copy, the pager is gone. Read this before you rely on it.

The commands here assume the Docker Compose install in [install](install.md). They were run, as written, against a
real database and the real server (see [What has and has not been tested](#what-has-and-has-not-been-tested)).

## What to back up

1. **The database.** Everything: incidents, schedules, people, checks, the audit log, sessions.
2. **The secrets file** (`.env` next to `compose.yaml`). A database copy without it cannot be fully restored:

   | Setting | What breaks if you lose it |
   |---|---|
   | `OPENDUTY_SIGNING_SECRET` | Two-factor authenticator seeds are stored sealed with a key made from it, so **everyone with two-factor on is locked out** until an administrator turns theirs off and they enrol again. Credentials stored on checks (basic, bearer, secret headers) cannot be decrypted. Acknowledge links in old messages, email confirmation links and status page subscription links stop working. |
   | `OPENDUTY_SECRETS_KEY` (if you set it) | The same for check credentials. |
   | `OPENDUTY_OWNER_PASSWORD`, `_APP_PASSWORD`, `_CLAIM_PASSWORD` | The three database roles are created with these on the first start; they have to match on the new install. |
   | Provider tokens (`OPENDUTY_TELEGRAM_BOT_TOKEN`, Twilio, SMTP, Cloudflare and so on) | Notifications through that provider stop until you put the token back. Most can be reissued at the provider. |

Everything else is rebuilt: check agents re-enrol (or keep their own state directory), Caddy obtains certificates again,
the push relay keeps its own small state file. **The [export](export.md) is not a backup**: it leaves out credentials,
sessions and queues on purpose, and there is no importer for it.

## Authentication and delivery retention

Hourly maintenance removes expired sessions and member invites and clears expired password reset digests
without deleting credentials. Accepting an invite or using a reset already consumes it. Email verification
links are signed, so there is no token table to prune. Unverified accounts remain pending.

Read the organization's settings with `GET /api/v1/org/retention`. An administrator can send
`{"delivery_retention_days":180}` to `PATCH /api/v1/org/retention` without changing the other settings.
The default is 90 days and the range is 1–3650. Take a backup before shortening the window. Deleted history
also disappears from delivery reports, and existing backups retain their copies.

Notifications include outbound webhooks. Sent, failed and cancelled rows age from the latest of creation,
scheduled send, delivery and lease expiry. Pending rows (including stranded final attempts), pages for
unresolved incidents, invite deliveries with an existing invite, failures retryable from a current status
post and sent or failed lifecycle deliveries replayable through an existing hook are kept.

Each hourly run skips locked rows and processes up to 500 records per authentication category and ten
batches of 500 deliveries across all organizations. Large backlogs may take several runs. Allow time for
migration 0083 to build indexes during upgrade, as writes can wait during the build.

## Take a backup

```sh
deploy/backup/backup.sh                 # writes ./data/backups/openduty-<UTC time>.sql.gz
ENV_FILE=.env deploy/backup/backup.sh   # also copies the secrets file next to it, mode 600
```

The script runs `pg_dump` through `docker compose exec`, compresses it, **checks the file is whole** (it must end with
pg_dump's completion marker; a failed or short dump leaves no file and a non-zero exit) and keeps the newest `KEEP`
(default 14). Run it every night:

```cron
15 3 * * *  cd /opt/openduty && ENV_FILE=.env deploy/backup/backup.sh >> data/backups/backup.log 2>&1
```

- **Do not add `--no-owner` or `--no-privileges`** if you write your own command. The three database roles, their
  grants and the row-level security that separates organizations are part of the dump, and a restore without them runs
  the application with the wrong rights. The restore check below catches this.
- **Not Compose, or a Postgres you do not run in a container?** Set `DUMP_CMD` to any command that writes a plain-SQL dump
  to stdout, for example `DUMP_CMD="pg_dump postgres://openduty_owner:...@db.example.com/openduty"`. The owner role works
  (it owns the tables and the tables do not force row-level security); a superuser works too.
- **Copy it off the machine.** A backup on the same disk is not a backup. Keep a copy somewhere else, and encrypt the
  `.env` copy first (`age`, `gpg`): it holds your secrets. The script does not do either for you.
- **How much can you lose?** Everything since the last backup. Backups are daily; if that is too much, the next step up
  is continuous archiving (WAL) with a tool such as pgBackRest or Barman. That is standard Postgres and not documented
  or tested here.
- **A downloaded dump is a point in time:** it is one consistent snapshot, taken while OpenDuty keeps running. Nothing
  needs to be stopped.

## Check that it restores

A backup you have never restored is a hope. This restores a dump into a throwaway Postgres container, creates the
database roles, and checks the result. It never touches your real database:

```sh
deploy/backup/check-restore.sh data/backups/openduty-20261215-031500.sql.gz
```

It fails (non-zero exit, with the reason) if the dump is truncated or not a dump, if tables lost their owner or the
application role lost its grants (a `--no-owner` or `--no-privileges` dump), or if row-level security did not come back.
It also prints the schema version and row counts so you can compare them with the live system, and warns when the dump
is from a newer version than your checkout. Set `PG_IMAGE` to the major version you run (default `postgres:17`).
Run it after the first backup, after every upgrade, and on a schedule.

## Restore

Use the same release of OpenDuty as the backup (or a newer one: it migrates forward; never an older one, which does not
know the newer schema and will refuse or misbehave). Have the `.env` that matches the backup.

**On a new machine**, bring up only Postgres from the same `.env`, so it creates the three roles with your passwords:

```sh
docker compose up -d postgres
```

**On the existing machine**, stop everything that uses the database and empty it:

```sh
docker compose --profile agent --profile proxy stop openduty notify agent
docker compose exec -T postgres psql -U postgres -c "DROP DATABASE openduty WITH (FORCE)"
docker compose exec -T postgres psql -U postgres -c "CREATE DATABASE openduty"
docker compose exec -T postgres psql -U postgres -d openduty -c \
  "ALTER SCHEMA public OWNER TO openduty_owner; GRANT USAGE ON SCHEMA public TO openduty_app, openduty_claim;"
```

The three database roles survive `DROP DATABASE`, so they are not created again here. (On a new machine the first start
of the `postgres` container did it.)

Then restore, in one transaction (all of it or none of it):

```sh
gzip -dc data/backups/openduty-20261215-031500.sql.gz \
  | docker compose exec -T postgres psql -U postgres -d openduty -v ON_ERROR_STOP=1 -1 -q -o /dev/null
```

**Before you start the pager again, think about time.** The restored database is the moment of the backup. An incident
that was resolved after that moment is open again, and its escalation timers are overdue. If you start everything at
once, people get paged for things that were already handled. So start the core first and leave the delivery worker
(`notify`) stopped while you look:

```sh
docker compose up -d openduty         # applies any newer migrations, then serves
# sign in, review open incidents, acknowledge or resolve the stale ones
docker compose up -d notify agent
```

Then check `https://your-host/healthz`, sign in, open an incident you know, and send yourself a test page. People with
two-factor on need the original `OPENDUTY_SIGNING_SECRET`; if you did not keep it, see the table above.

## Upgrade

```sh
deploy/backup/backup.sh                               # 1. a backup, first, always
deploy/backup/check-restore.sh data/backups/<newest>  # 2. and know that it restores
# 3. bring in the new release (git pull, or sync the release tree), then:
docker compose --profile agent --profile proxy up -d --build
```

- **Migrations run by themselves** when the core starts, as the owner role, one at a time, each in its own transaction,
  under a database lock, so several replicas starting together are safe. The log says `migrations applied count=N`.
  Migrations are matched by number, so a release that skips several versions applies every one it has not seen.
  With **Helm** the chart runs `openduty migrate` as a pre-upgrade hook, and with the **systemd** units
  `openduty-migrate.service` does; the long-running processes then never hold the owner credential. (Only the Compose
  route was run for this guide.)
- **There is no downgrade.** Migrations only move forward. To go back to an older release, restore the backup you took
  in step 1 into that release. You lose what was written since.
- **Upgrade the core, `notify` and the agents together.** One `docker compose up --build` does that. A rolling
  upgrade across mixed versions is not something the project has tested or promised; the agent protocol is additive,
  so an agent older than the core is meant to keep working, but read the [changelog](../CHANGELOG.md) first.
- **Read the [changelog](../CHANGELOG.md).** Entries marked **Action** need something from you.
- **Check afterwards:** `docker compose ps` shows everything up, the core's log shows its version and the migration
  count, `/healthz` answers, a check is still running, and a test page arrives.
- **Which version am I running?** `docker compose exec openduty /openduty --version` (or look for
  `openduty starting version=...` in the core's log). Until the next tag, the version is a commit.
- **Upgrading PostgreSQL itself to a new major version** is a dump and restore, not an in-place change: take a backup,
  run `check-restore.sh` with `PG_IMAGE` set to the new major, and only then move the data over. Not tested here.

## What has and has not been tested

Run against a real Postgres 17 and the real server binary:

- `backup.sh`: a good dump; a failing dump command (no file left, exit 1); a dump without the end marker (no file left,
  exit 1); keeping the newest N with their `.env` copies; mode 600.
- `check-restore.sh`: a good dump passes; a `--no-owner --no-privileges` dump fails with the reason; a truncated dump
  and a file that is not a dump fail; no container is left behind.
- The "existing machine" steps above, as written, on a database created the way Compose creates it (owned by
  `postgres`): drop, create, schema ownership, restore, then the real server started against it and the original
  administrator signing in to the same organization; the server reported zero migrations to apply (the data was already
  current).
- A dump taken as `openduty_owner` (not a superuser) of a database with 131 thousand incident events restores with the
  same row counts.
- Migrations applying out of order (a lower number arriving after a higher one) on the live system.

Not tested: restoring onto a different Postgres major version; the nightly schedule over weeks; copying off-host and
encrypting; restoring a dump into a *newer* release than the one that made it (the upgrade path above, which the
project's own deploys exercise, but not as a restore); how long a restore takes on a database in the tens of gigabytes;
WAL archiving and point-in-time recovery; the Helm and systemd installs (the scripts take `DUMP_CMD`, but only the
Compose path was run).
