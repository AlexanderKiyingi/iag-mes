-- 036: maintenance teams. A work order goes to a team or to one person, and
-- whoever receives it reports back on its job card. Teams and the people in
-- them are set up in the app's Settings; none are made here. A team is
-- switched off, not deleted, so old work orders keep its name.
-- On a work order: attrs.team_id and attrs.team (its name).
CREATE TABLE IF NOT EXISTS mes_teams (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name       TEXT NOT NULL CHECK (btrim(name) <> ''),
    active     BOOLEAN NOT NULL DEFAULT TRUE,
    updated_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS mes_teams_name_key ON mes_teams (lower(btrim(name)));
CREATE TABLE IF NOT EXISTS mes_team_members (
    team_id       UUID NOT NULL REFERENCES mes_teams(id) ON DELETE CASCADE,
    technician_id UUID NOT NULL REFERENCES mes_technicians(id) ON DELETE CASCADE,
    PRIMARY KEY (team_id, technician_id)
);
