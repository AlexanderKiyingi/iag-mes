-- One-off: removes the machines, factories, work orders and alerts recorded
-- while testing in 2026. Each removed row is kept in mes_removed_records.
-- Nothing is removed if anything that is not a test record would go with it;
-- the service starts either way.
CREATE TABLE IF NOT EXISTS mes_removed_records (
    id          BIGSERIAL PRIMARY KEY,
    table_name  TEXT NOT NULL,
    record      JSONB NOT NULL,
    removed_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

DO $$
DECLARE
  tags   TEXT[] := ARRAY['QADXRFD-M1','QAGYYLS-MC','QAMT26X-M1','QAFORMSUP4S-M1','QAMT26Y-M1','ROASTER-1','ZZVOCAB','ZZREJECT-3','ZZQA9A1MP-PMP','ZZQA9QR1M-PMP','ZZQAA1R4G-PMP'];
  plants TEXT[] := ARRAY['qagyyls','qamt26x-f'];
  ids    UUID[];
  r      RECORD;
  c      BIGINT;
  put    CONSTANT TEXT := 'WITH d AS (DELETE FROM %1$I t WHERE %2$s RETURNING t.*) INSERT INTO mes_removed_records (table_name, record) SELECT %1$L, to_jsonb(d) FROM d';
BEGIN
  SELECT COALESCE(array_agg(id), '{}') INTO ids FROM mes_plants WHERE code = ANY(plants);

  SELECT count(*) INTO c FROM mes_work_orders WHERE asset_tag = ANY(tags) AND NOT (num ~ '^WO-22(8[1-9]|9[0-5])$' AND title ~ '^(QADXRFD|QAMT2)');
  IF c > 0 THEN RAISE EXCEPTION '% work orders on test machines do not look like tests', c; END IF;
  SELECT count(*) INTO c FROM mes_assets a LEFT JOIN mes_sections s ON s.id = a.section_id
    WHERE (a.plant_id = ANY(ids) OR s.plant_id = ANY(ids)) AND a.tag <> ALL(tags);
  IF c > 0 THEN RAISE EXCEPTION '% other machines stand in the test factories', c; END IF;
  SELECT count(*) INTO c FROM mes_sections WHERE plant_id = ANY(ids) AND code NOT IN ('qagyyls-floor','qamt26x-z');
  IF c > 0 THEN RAISE EXCEPTION '% other shop floors are in the test factories', c; END IF;
  SELECT count(*) INTO c FROM mes_technicians WHERE plant_code = ANY(plants);
  IF c > 0 THEN RAISE EXCEPTION '% technicians belong to the test factories', c; END IF;

  EXECUTE format(put, 'mes_alerts', 'source = ANY($1) OR (source = ''production'' AND (attrs->>''scope_key'' = ANY($1) OR attrs->>''plant_code'' = ANY($2)))') USING tags, plants;
  -- Factory figures Production worked out from a test machine alone.
  EXECUTE format(put, 'mes_kpi_snapshots', 'source = ''production'' AND COALESCE(asset_tag, '''') = '''' AND scope_type <> ''asset'' AND EXISTS (SELECT 1 FROM mes_kpi_snapshots k WHERE k.asset_tag = ANY($1) AND k.plant_code = t.plant_code AND k.recorded_at = t.recorded_at) AND NOT EXISTS (SELECT 1 FROM mes_kpi_snapshots k WHERE k.asset_tag <> ALL($1) AND k.asset_tag <> '''' AND k.plant_code = t.plant_code AND k.recorded_at = t.recorded_at)') USING tags;
  -- Everything that names a test machine or factory. The audit tables name
  -- neither this way, so who did what is kept.
  FOR r IN SELECT k.table_name AS t, k.column_name AS col FROM information_schema.columns k
           JOIN information_schema.tables b USING (table_schema, table_name)
           WHERE k.table_schema = current_schema() AND b.table_type = 'BASE TABLE' AND k.column_name IN ('asset_tag','plant_code') ORDER BY 1, 2 LOOP
    EXECUTE format(put, r.t, format('%I = ANY(%s)', r.col, CASE r.col WHEN 'asset_tag' THEN '$1' ELSE '$2' END)) USING tags, plants;
  END LOOP;
  EXECUTE format(put, 'mes_shift_definitions', 'plant_id = ANY($1)') USING ids;
  EXECUTE format(put, 'mes_assets', 'tag = ANY($1)') USING tags;
  EXECUTE format(put, 'mes_lines', 'section_id IN (SELECT id FROM mes_sections WHERE plant_id = ANY($1))') USING ids;
  EXECUTE format(put, 'mes_sections', 'plant_id = ANY($1)') USING ids;
  EXECUTE format(put, 'mes_plants', 'id = ANY($1)') USING ids;
EXCEPTION WHEN OTHERS THEN
  RAISE WARNING 'test records not removed: %', SQLERRM;
END $$;
