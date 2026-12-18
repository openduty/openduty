ALTER TABLE check_def DROP CONSTRAINT check_def_kind_check;
ALTER TABLE check_def ADD CONSTRAINT check_def_kind_check
  CHECK (kind IN ('http','tcp','tls','dns','icmp','smtp','grpc','postgres','redis','domain','host','libp2p','external','journey','docker','udp','mqtt','celestia_validator','celestia_node','langfuse','helicone','llm','status_feed','cosmos_validator')
         OR kind ~ '^custom:[a-z][a-z0-9_-]{0,31}$');

ALTER TABLE check_result ADD COLUMN observation_error boolean NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION check_maintenance(p_now timestamptz DEFAULT now()) RETURNS TABLE (partitions_created int, partitions_dropped int)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r record; created int; dropped int := 0; lo timestamptz; hi timestamptz;
BEGIN
  created := ensure_check_result_partitions((p_now AT TIME ZONE 'UTC')::date - 1, 4);
  FOR r IN
    SELECT c.relname, pg_get_expr(c.relpartbound, c.oid) AS bound
      FROM pg_class c JOIN pg_inherits i ON i.inhrelid = c.oid JOIN pg_class p ON p.oid = i.inhparent
     WHERE p.relname = 'check_result' AND c.relnamespace = 'public'::regnamespace
  LOOP
    lo := (regexp_match(r.bound, 'FROM \(''([^'']+)''\)'))[1]::timestamptz;
    hi := (regexp_match(r.bound, 'TO \(''([^'']+)''\)'))[1]::timestamptz;
    IF hi <= p_now - interval '24 hours' THEN
      INSERT INTO check_rollup_1m (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms)
        SELECT org_id, check_id, agent_id, date_trunc('minute', ts), count(*), count(*) FILTER (WHERE NOT ok), sum(latency_ms), max(latency_ms)
          FROM check_result WHERE ts >= lo AND ts < hi AND NOT observation_error GROUP BY 1,2,3,4
        ON CONFLICT (check_id, agent_id, bucket) DO UPDATE
          SET total = EXCLUDED.total, failed = EXCLUDED.failed, latency_sum_ms = EXCLUDED.latency_sum_ms, latency_max_ms = EXCLUDED.latency_max_ms;
      EXECUTE format('DROP TABLE %I', r.relname);
      dropped := dropped + 1;
    END IF;
  END LOOP;
  INSERT INTO check_rollup_1h (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms)
    SELECT org_id, check_id, agent_id, date_trunc('hour', bucket), sum(total), sum(failed), sum(latency_sum_ms), max(latency_max_ms)
      FROM check_rollup_1m WHERE bucket < date_trunc('hour', p_now - interval '7 days') GROUP BY 1,2,3,4
    ON CONFLICT (check_id, agent_id, bucket) DO UPDATE
      SET total = EXCLUDED.total, failed = EXCLUDED.failed, latency_sum_ms = EXCLUDED.latency_sum_ms, latency_max_ms = EXCLUDED.latency_max_ms;
  DELETE FROM check_rollup_1m WHERE bucket < date_trunc('hour', p_now - interval '7 days');
  DELETE FROM check_rollup_1h WHERE bucket < p_now - interval '400 days';
  RETURN QUERY SELECT created, dropped;
END $$;
