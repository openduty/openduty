-- Tenancy and identity base tables. RLS policies arrive in 0002.
CREATE TABLE org (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name       text NOT NULL,
  slug       text NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE app_user (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email      text NOT NULL UNIQUE,
  name       text NOT NULL,
  timezone   text NOT NULL DEFAULT 'UTC',
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE membership (
  user_id uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  org_id  uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  role    text NOT NULL CHECK (role IN ('owner','admin','responder','viewer')),
  PRIMARY KEY (user_id, org_id)
);
CREATE INDEX membership_org_idx ON membership (org_id);

-- Runtime role: DML only. Never the owner, never BYPASSRLS (see bootstrap.sql).
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO openduty_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO openduty_app;
