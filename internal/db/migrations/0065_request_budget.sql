-- Shared across replicas. Store only digests, one row per active budget.
CREATE TABLE request_budget (
 bucket bytea PRIMARY KEY,
 resets_at timestamptz NOT NULL,
 used bigint NOT NULL
);
CREATE INDEX request_budget_expiry_idx ON request_budget(resets_at);
REVOKE ALL ON request_budget FROM PUBLIC,openduty_app;

-- Check the two dimensions in consistent order and spend both or neither.
-- A rejection never moves the reset time forward.
CREATE FUNCTION spend_budget(a bytea, a_limit int, b bytea, b_limit int, cost int) RETURNS int
 LANGUAGE plpgsql SECURITY DEFINER SET search_path=public,pg_temp AS $$
DECLARE
 t timestamptz:=clock_timestamp();
 first_row request_budget;
 second_row request_budget;
 retry timestamptz;
BEGIN
 IF cost<1 OR a_limit<1 OR b_limit<1 OR a=b THEN RAISE EXCEPTION 'invalid budget'; END IF;
 IF random()<0.01 THEN
   DELETE FROM request_budget WHERE bucket IN
     (SELECT bucket FROM request_budget WHERE resets_at<t-interval '1 minute'
      ORDER BY resets_at LIMIT 500 FOR UPDATE SKIP LOCKED);
 END IF;
 INSERT INTO request_budget VALUES(a,t+interval '1 minute',0) ON CONFLICT DO NOTHING;
 SELECT * INTO first_row FROM request_budget WHERE bucket=a FOR UPDATE;
 IF first_row.resets_at>t AND first_row.used+cost>a_limit THEN
   retry:=first_row.resets_at;
 ELSE
   INSERT INTO request_budget VALUES(b,t+interval '1 minute',0) ON CONFLICT DO NOTHING;
   SELECT * INTO second_row FROM request_budget WHERE bucket=b FOR UPDATE;
   IF second_row.resets_at>t AND second_row.used+cost>b_limit THEN
     retry:=second_row.resets_at;
   END IF;
 END IF;
 IF retry IS NOT NULL THEN RETURN greatest(1,ceil(extract(epoch FROM retry-t))::int); END IF;
 IF cost>least(a_limit,b_limit) THEN RETURN 60; END IF;
 UPDATE request_budget SET used=CASE WHEN resets_at<=t THEN cost ELSE used+cost END,
   resets_at=CASE WHEN resets_at<=t THEN t+interval '1 minute' ELSE resets_at END
 WHERE bucket=a OR bucket=b;
 RETURN 0;
END $$;
REVOKE ALL ON FUNCTION spend_budget(bytea,int,bytea,int,int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION spend_budget(bytea,int,bytea,int,int) TO openduty_app;
