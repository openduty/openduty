-- Keep large subscriber blasts off the index used by reserved page workers.
CREATE INDEX notification_page_due_idx ON notification (send_after,id)
 WHERE state='pending' AND purpose='incident';
CREATE INDEX notification_background_due_idx ON notification (send_after,id)
 WHERE state='pending' AND purpose<>'incident';
CREATE INDEX timer_page_due_idx ON timer (due_at,id)
 WHERE kind IN ('escalate','ack_expire','maintenance_release','upstream_release');

-- A process can disappear after claiming its last attempt. Do not retry an
-- ambiguous delivery indefinitely, but make it visible to the watchdog.
CREATE FUNCTION stranded_notifications() RETURNS bigint
 LANGUAGE sql STABLE SECURITY DEFINER SET search_path=public,pg_temp AS $$
 SELECT count(*) FROM notification WHERE state='pending' AND attempts>=max_attempts
 AND claimed_until<=now() $$;
REVOKE ALL ON FUNCTION stranded_notifications() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION stranded_notifications() TO openduty_app;

-- One installation-wide pressure signal, shared by separate timer/API roles.
CREATE TABLE ping_pressure (singleton boolean PRIMARY KEY CHECK(singleton), defer_until timestamptz NOT NULL);
INSERT INTO ping_pressure VALUES(true,'-infinity');
REVOKE ALL ON ping_pressure FROM PUBLIC,openduty_app;
CREATE FUNCTION mark_slow_ping() RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path=public,pg_temp AS $$
 UPDATE ping_pressure SET defer_until=clock_timestamp()+interval '30 seconds'
 WHERE defer_until<clock_timestamp()+interval '25 seconds' $$;
CREATE FUNCTION ping_overloaded() RETURNS boolean LANGUAGE sql STABLE SECURITY DEFINER SET search_path=public,pg_temp AS $$
 SELECT defer_until>now() FROM ping_pressure $$;
REVOKE ALL ON FUNCTION mark_slow_ping(),ping_overloaded() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mark_slow_ping(),ping_overloaded() TO openduty_app;
