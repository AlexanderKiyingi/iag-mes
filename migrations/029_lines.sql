-- 029: production and packaging lines (user decision 2026-12-31).
--
-- A line stands on one shop floor and is a list of steps in order. The machines
-- on a step work side by side. A line feeds other lines from one of its steps:
-- roasted beans go to whole-bean packing, ground coffee to ground packing.
-- A machine is on one line at most, hence the unique machine_id.
-- Additive only, re-runnable.
CREATE SEQUENCE IF NOT EXISTS mes_line_code_seq;
CREATE TABLE IF NOT EXISTS mes_lines (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    section_id  UUID NOT NULL REFERENCES mes_sections(id),
    code        TEXT NOT NULL UNIQUE DEFAULT 'LINE-' || lpad(nextval('mes_line_code_seq')::text, 3, '0'),
    name        TEXT NOT NULL,
    kind        TEXT NOT NULL CHECK (kind IN ('production', 'packaging')),
    status      TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'inactive')),
    version     INT  NOT NULL DEFAULT 1,
    updated_by  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS mes_lines_section_idx ON mes_lines (section_id);

CREATE TABLE IF NOT EXISTS mes_line_steps (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    line_id        UUID NOT NULL REFERENCES mes_lines(id) ON DELETE CASCADE,
    position       INT  NOT NULL,
    name           TEXT NOT NULL,
    -- Only some of the coffee goes through it, as with grinding.
    takes_part     BOOLEAN NOT NULL DEFAULT FALSE,
    -- Holds coffee between steps, as a silo does, so it sets no pace.
    is_storage     BOOLEAN NOT NULL DEFAULT FALSE,
    -- What leaves this step is what the line made. One per line.
    counts_output  BOOLEAN NOT NULL DEFAULT FALSE,
    UNIQUE (line_id, position)
);
CREATE UNIQUE INDEX IF NOT EXISTS mes_line_steps_output_key ON mes_line_steps (line_id) WHERE counts_output;

CREATE TABLE IF NOT EXISTS mes_line_machines (
    machine_id  UUID PRIMARY KEY REFERENCES mes_assets(id) ON DELETE CASCADE,
    step_id     UUID NOT NULL REFERENCES mes_line_steps(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS mes_line_machines_step_idx ON mes_line_machines (step_id);

CREATE TABLE IF NOT EXISTS mes_line_feeds (
    step_id     UUID NOT NULL REFERENCES mes_line_steps(id) ON DELETE CASCADE,
    to_line_id  UUID NOT NULL REFERENCES mes_lines(id),
    PRIMARY KEY (step_id, to_line_id)
);
CREATE INDEX IF NOT EXISTS mes_line_feeds_to_idx ON mes_line_feeds (to_line_id);
