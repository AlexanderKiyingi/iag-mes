-- 027: the departments that install machines are chosen in the Maintenance
-- app's Settings.
--
-- One row, written when someone first saves. No row means "never saved":
-- MACHINES_FROM_STORES_DEPARTMENTS then applies, so nothing changes on deploy.
-- departments is a list of {"code", "name"} as Stores has them; Stores may
-- write either one on a hand-over. An empty list turns the step off.
-- Additive only, re-runnable.
CREATE TABLE IF NOT EXISTS mes_install_departments (
    id          BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    departments JSONB NOT NULL,
    updated_by  TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
