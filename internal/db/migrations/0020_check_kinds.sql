-- More check kinds: ICMP (unprivileged), SMTP, gRPC health, Postgres and Redis
-- liveness, and domain-registration expiry.
ALTER TABLE check_def DROP CONSTRAINT check_def_kind_check;
ALTER TABLE check_def ADD CONSTRAINT check_def_kind_check
  CHECK (kind IN ('http','tcp','tls','dns','icmp','smtp','grpc','postgres','redis','domain'));
