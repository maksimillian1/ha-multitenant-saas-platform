ALTER TABLE usage_events ADD COLUMN app text;

CREATE FUNCTION write_usage_events(
    ids uuid[], times timestamptz[], tenants text[], metrics text[], quantities bigint[], attrs text[], apps text[]
) RETURNS TABLE (event_id uuid, event_time timestamptz)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    tenant text := current_setting('app.current_tenant_id', true);
    n      int  := cardinality(ids);
BEGIN
    IF tenant IS NULL OR tenant = '' THEN
        RAISE EXCEPTION 'no tenant in app.current_tenant_id' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF cardinality(times) <> n OR cardinality(tenants) <> n OR cardinality(metrics) <> n
       OR cardinality(quantities) <> n OR cardinality(attrs) <> n OR cardinality(apps) <> n THEN
        RAISE EXCEPTION 'arrays of different length';
    END IF;
    IF EXISTS (SELECT 1 FROM unnest(tenants) AS t(id) WHERE t.id IS DISTINCT FROM tenant) THEN
        RAISE EXCEPTION 'batch has events of another tenant than %', tenant USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN QUERY
    INSERT INTO usage_events AS e (event_id, event_time, tenant_id, metric, quantity, attributes, app)
    SELECT u.id, u.t, u.tenant, u.metric, u.quantity, u.attrs::jsonb, NULLIF(u.app, '')
    FROM unnest(ids, times, tenants, metrics, quantities, attrs, apps) AS u(id, t, tenant, metric, quantity, attrs, app)
    ON CONFLICT ON CONSTRAINT usage_events_pkey DO NOTHING
    RETURNING e.event_id, e.event_time;
END $$;

REVOKE ALL ON FUNCTION write_usage_events(uuid[], timestamptz[], text[], text[], bigint[], text[], text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION write_usage_events(uuid[], timestamptz[], text[], text[], bigint[], text[], text[]) TO usage_writer;

CREATE OR REPLACE VIEW usage_events_tenant WITH (security_barrier) AS
SELECT event_id, event_time, tenant_id, metric, quantity, attributes, stored_at, app
FROM usage_events
WHERE tenant_id = current_setting('app.current_tenant_id', true);
