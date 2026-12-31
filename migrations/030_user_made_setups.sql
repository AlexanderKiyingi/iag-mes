-- 030: machine types are a list users keep, and a line step can say that its
-- machines each make their own product (user decisions 2026-12-31).
CREATE TABLE IF NOT EXISTS mes_machine_types (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name        TEXT NOT NULL,
    active      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS mes_machine_types_name_key ON mes_machine_types (lower(name));

-- The types the Maintenance app offered until now, then any other in use.
INSERT INTO mes_machine_types (name) VALUES
    ('Roaster'), ('Cooler'), ('De-stoner'), ('Grinder'), ('Mixer'), ('Packer'), ('Silo'), ('Crusher'),
    ('Mill'), ('Generator'), ('Pump'), ('Conveyor'), ('Compressor'), ('Packaging line'), ('Other')
ON CONFLICT DO NOTHING;
INSERT INTO mes_machine_types (name)
SELECT DISTINCT ON (lower(btrim(category))) btrim(category) FROM mes_assets WHERE btrim(category) <> ''
ON CONFLICT DO NOTHING;

-- Such machines work side by side but cannot stand in for each other.
ALTER TABLE mes_line_steps ADD COLUMN IF NOT EXISTS own_products BOOLEAN NOT NULL DEFAULT FALSE;
