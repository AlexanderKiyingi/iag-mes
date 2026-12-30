-- 025: the fixed asset a machine is.
--
-- Finance owns the asset; MES holds where it stands and how it is serviced.
-- finance_asset_ref is Finance's fa_assets.asset_ref. One asset is one machine
-- (user decision 2026-12-30), hence the unique index. NULL on machines
-- registered before this. Additive only, re-runnable.
ALTER TABLE mes_assets ADD COLUMN IF NOT EXISTS finance_asset_ref TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS mes_assets_finance_asset_ref_key
    ON mes_assets (finance_asset_ref) WHERE finance_asset_ref IS NOT NULL;
