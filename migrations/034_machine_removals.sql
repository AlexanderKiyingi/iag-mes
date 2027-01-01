-- 034: a machine leaves the register only through a request a second person
-- approves. Decided rows are kept, and name the machine themselves because one
-- that was never used is deleted when its removal is approved.
CREATE TABLE IF NOT EXISTS mes_machine_removals (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    asset_tag        TEXT NOT NULL,
    machine_name     TEXT NOT NULL DEFAULT '',
    plant_code       TEXT NOT NULL DEFAULT '',
    reason           TEXT NOT NULL,
    status           TEXT NOT NULL DEFAULT 'waiting'
                     CHECK (status IN ('waiting', 'approved', 'refused', 'withdrawn')),
    outcome          TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('', 'retired', 'deleted')),
    requested_by     TEXT NOT NULL DEFAULT '',
    requested_by_id  TEXT NOT NULL DEFAULT '',
    requested_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    decided_by       TEXT NOT NULL DEFAULT '',
    decided_at       TIMESTAMPTZ,
    decision_note    TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS mes_machine_removals_waiting_key
    ON mes_machine_removals (asset_tag) WHERE status = 'waiting';
CREATE INDEX IF NOT EXISTS mes_machine_removals_tag_idx
    ON mes_machine_removals (asset_tag, requested_at DESC);
