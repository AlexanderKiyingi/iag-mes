-- Units of measure (phase 7): a reading is kept as reported, plus the same
-- reading in the metric's own unit so rules and meter maths compare like
-- with like. Additive: old rows keep NULL and are read as reported.
ALTER TABLE mes_telemetry_timeseries
    ADD COLUMN IF NOT EXISTS value_normalised NUMERIC(18, 4),
    ADD COLUMN IF NOT EXISTS unit_normalised  TEXT NOT NULL DEFAULT '';
ALTER TABLE mes_asset_telemetry_latest
    ADD COLUMN IF NOT EXISTS value_normalised NUMERIC(18, 4),
    ADD COLUMN IF NOT EXISTS unit_normalised  TEXT NOT NULL DEFAULT '';
