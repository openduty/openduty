-- One-time bootstrap, run by a Postgres superuser (e.g. the postgres role):
--   psql -v owner_pw=... -v app_pw=... -v claim_pw=... -f deploy/bootstrap.sql
-- Three roles, none superuser, none BYPASSRLS:
--   openduty_owner  owns tables, runs migrations
--   openduty_app    runtime role for api/web/timer/notify; subject to RLS
--   openduty_claim  may only run the timer/notification claim queries
CREATE ROLE openduty_owner LOGIN PASSWORD :'owner_pw' NOSUPERUSER NOBYPASSRLS;
CREATE ROLE openduty_app   LOGIN PASSWORD :'app_pw'   NOSUPERUSER NOBYPASSRLS;
CREATE ROLE openduty_claim LOGIN PASSWORD :'claim_pw' NOSUPERUSER NOBYPASSRLS;

-- Let the owner create objects in public and the runtime roles use them.
ALTER SCHEMA public OWNER TO openduty_owner;
GRANT USAGE ON SCHEMA public TO openduty_app, openduty_claim;
