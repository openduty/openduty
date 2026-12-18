ALTER TABLE check_def DROP CONSTRAINT check_def_kind_check;
ALTER TABLE check_def ADD CONSTRAINT check_def_kind_check
  CHECK (kind IN ('http','tcp','tls','dns','icmp','smtp','grpc','postgres','redis','domain','host','libp2p','external','journey','docker','udp','mqtt','celestia_validator','celestia_node','langfuse','helicone','llm','status_feed')
         OR kind ~ '^custom:[a-z][a-z0-9_-]{0,31}$');
