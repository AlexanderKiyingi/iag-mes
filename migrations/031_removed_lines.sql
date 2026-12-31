-- 031: a removed line keeps its number and name (user, 2026-12-31), so a packing
-- run made on it still says where it was packed. Numbers are never used again.
CREATE TABLE IF NOT EXISTS mes_removed_lines (
    code          TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    kind          TEXT NOT NULL,
    plant_code    TEXT NOT NULL,
    section_name  TEXT NOT NULL,
    removed_by    TEXT NOT NULL DEFAULT '',
    removed_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
