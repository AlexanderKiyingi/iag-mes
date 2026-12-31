-- 028: a machine registered before Finance had its asset is claimed later.
--
-- Maintenance suggests which of Finance's assets a machine is; Finance
-- confirms or refuses (user decision 2026-12-30). Confirming writes
-- mes_assets.finance_asset_ref and leaves the machine's tag and history as they
-- are. Decided rows are kept as the record of who said what.
-- One suggestion waits per machine and per asset. Additive only, re-runnable.
CREATE TABLE IF NOT EXISTS mes_finance_claims (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    machine_id    UUID NOT NULL REFERENCES mes_assets(id) ON DELETE CASCADE,
    asset_ref     TEXT NOT NULL,
    asset_name    TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'waiting'
                  CHECK (status IN ('waiting', 'confirmed', 'refused', 'withdrawn')),
    suggested_by  TEXT NOT NULL DEFAULT '',
    suggested_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    decided_by    TEXT NOT NULL DEFAULT '',
    decided_at    TIMESTAMPTZ,
    reason        TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS mes_finance_claims_machine_waiting_key
    ON mes_finance_claims (machine_id) WHERE status = 'waiting';
CREATE UNIQUE INDEX IF NOT EXISTS mes_finance_claims_asset_waiting_key
    ON mes_finance_claims (asset_ref) WHERE status = 'waiting';
CREATE INDEX IF NOT EXISTS mes_finance_claims_machine_idx
    ON mes_finance_claims (machine_id, suggested_at DESC);
