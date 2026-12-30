-- 026: machines Stores has handed over and Maintenance has not registered yet.
--
-- One row per asset tag, written from warehouse.asset.checked_out and
-- checked_in. A row is waiting while returned_at and dismissed_at are NULL and
-- no machine has its tag. event_at is the time on the last event applied: the
-- two events can arrive out of order, and the older one must not win.
-- Additive only, re-runnable.
CREATE TABLE IF NOT EXISTS mes_store_machines (
    tag             TEXT PRIMARY KEY,
    name            TEXT NOT NULL DEFAULT '',
    sku             TEXT NOT NULL DEFAULT '',
    serial_no       TEXT NOT NULL DEFAULT '',
    department      TEXT NOT NULL DEFAULT '',
    custodian       TEXT NOT NULL DEFAULT '',
    event_at        TIMESTAMPTZ NOT NULL,
    returned_at     TIMESTAMPTZ,
    dismissed_at    TIMESTAMPTZ,
    dismissed_by    TEXT NOT NULL DEFAULT '',
    dismiss_reason  TEXT NOT NULL DEFAULT ''
);
