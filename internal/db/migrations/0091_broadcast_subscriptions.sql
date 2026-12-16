CREATE TABLE broadcast_subscription (
 org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 issuer text NOT NULL,
 network text NOT NULL,
 service_id uuid NOT NULL,
 key_id uuid NOT NULL,
 scheme text NOT NULL CHECK (scheme IN ('eip712','adr36')),
 cosmos_prefix text NOT NULL,
 public_key bytea NOT NULL CHECK (octet_length(public_key)=33),
 revoked_at timestamptz,
 active_service_id uuid GENERATED ALWAYS AS (CASE WHEN revoked_at IS NULL THEN service_id END) STORED,
 FOREIGN KEY (org_id,active_service_id) REFERENCES service(org_id,id),
 UNIQUE (org_id,issuer,network,key_id),
 UNIQUE (org_id,issuer,network,public_key)
);
CREATE UNIQUE INDEX broadcast_subscription_active ON broadcast_subscription(org_id,issuer,network)
 WHERE revoked_at IS NULL;
ALTER TABLE broadcast_subscription ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON broadcast_subscription USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());
REVOKE DELETE, UPDATE ON broadcast_subscription FROM openduty_app;
GRANT UPDATE(revoked_at) ON broadcast_subscription TO openduty_app;

CREATE TABLE broadcast_receipt (
 org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
 issuer text NOT NULL,
 key_id uuid NOT NULL,
 event_id uuid NOT NULL,
 incident_id uuid NOT NULL,
 sequence bigint NOT NULL CHECK (sequence > 0),
 service_id uuid NOT NULL,
 payload bytea NOT NULL CHECK (octet_length(payload) BETWEEN 1 AND 8192),
 PRIMARY KEY (org_id,issuer,event_id),
 UNIQUE (org_id,issuer,incident_id,sequence)
);
ALTER TABLE broadcast_receipt ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON broadcast_receipt USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());
REVOKE UPDATE, DELETE ON broadcast_receipt FROM openduty_app;
