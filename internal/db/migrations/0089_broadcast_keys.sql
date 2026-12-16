CREATE TABLE broadcast_key (
    id uuid PRIMARY KEY,
    org_id uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
    issuer text NOT NULL,
    scheme text NOT NULL CHECK (scheme IN ('eip712','adr36')),
    cosmos_prefix text NOT NULL,
    public_key bytea NOT NULL CHECK (octet_length(public_key) = 33),
    sealed_key bytea,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    retired_at timestamptz,
    revoked_at timestamptz,
    UNIQUE (org_id, id),
    CHECK ((scheme = 'eip712' AND cosmos_prefix = '') OR
           (scheme = 'adr36' AND cosmos_prefix ~ '^[a-z][a-z0-9]{0,50}$')),
    CHECK ((sealed_key IS NOT NULL) = (retired_at IS NULL AND revoked_at IS NULL))
);
CREATE UNIQUE INDEX broadcast_key_active ON broadcast_key (org_id, scheme)
    WHERE sealed_key IS NOT NULL;
ALTER TABLE broadcast_key ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON broadcast_key
    USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
