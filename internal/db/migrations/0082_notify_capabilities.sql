CREATE TABLE notify_capability (
  worker text PRIMARY KEY,
  kinds text[] NOT NULL,
  reported_at timestamptz NOT NULL DEFAULT now()
);
REVOKE ALL ON notify_capability FROM PUBLIC, openduty_app;
GRANT SELECT (kinds, reported_at) ON notify_capability TO openduty_app;

CREATE FUNCTION report_notify_capabilities(text, text[]) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path=public,pg_temp AS $$
  DELETE FROM notify_capability WHERE reported_at < now() - interval '1 day';
  INSERT INTO notify_capability(worker, kinds) VALUES ($1, $2)
  ON CONFLICT (worker) DO UPDATE SET kinds=excluded.kinds, reported_at=now();
$$;
REVOKE ALL ON FUNCTION report_notify_capabilities(text, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION report_notify_capabilities(text, text[]) TO openduty_claim;
