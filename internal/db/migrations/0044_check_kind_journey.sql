-- Multi-step HTTP journeys: an ordered list of requests run with one cookie jar, so a login can be followed by an
-- authenticated request.
ALTER TABLE check_def DROP CONSTRAINT check_def_kind_check;
ALTER TABLE check_def ADD CONSTRAINT check_def_kind_check
  CHECK (kind IN ('http','tcp','tls','dns','icmp','smtp','grpc','postgres','redis','domain','host','libp2p','external','journey'));
