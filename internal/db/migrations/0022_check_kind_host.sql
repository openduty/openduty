-- Host checks: CPU, memory or disk usage of the machine an agent runs on.
ALTER TABLE check_def DROP CONSTRAINT check_def_kind_check;
ALTER TABLE check_def ADD CONSTRAINT check_def_kind_check
  CHECK (kind IN ('http','tcp','tls','dns','icmp','smtp','grpc','postgres','redis','domain','host'));
