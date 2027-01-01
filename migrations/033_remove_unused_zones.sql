-- One-off: the five zones Africa Coffee Park was first set up with are not its
-- shop floors. Any that is in use by now stays.
DO $$
BEGIN
  WITH d AS (
    DELETE FROM mes_sections s USING mes_plants p
    WHERE p.id = s.plant_id AND p.code = 'acp'
      AND s.code IN ('z1-pre-primary','z2-primary','z3-secondary','z4-tertiary','z5-utilities')
      AND NOT EXISTS (SELECT 1 FROM mes_assets a WHERE a.section_id = s.id)
      AND NOT EXISTS (SELECT 1 FROM mes_lines l WHERE l.section_id = s.id)
    RETURNING s.*)
  INSERT INTO mes_removed_records (table_name, record) SELECT 'mes_sections', to_jsonb(d) FROM d;
EXCEPTION WHEN OTHERS THEN
  RAISE WARNING 'unused zones not removed: %', SQLERRM;
END $$;
