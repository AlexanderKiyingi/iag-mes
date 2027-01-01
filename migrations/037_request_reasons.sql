-- 037: why a maintenance request is raised, picked from a list with a code.
-- The list is the app's to change in Settings; what is here is a start, broad
-- enough for any machine. The exact fault is the job card's to say. A reason is switched off, not deleted,
-- and its code never changes, because requests keep both.
-- On a fault report and its work order: attrs.reason_code and attrs.reason.
CREATE TABLE IF NOT EXISTS mes_request_reasons (
    code       TEXT PRIMARY KEY CHECK (code ~ '^[A-Z0-9][A-Z0-9-]{1,11}$'),
    label      TEXT NOT NULL CHECK (btrim(label) <> ''),
    active     BOOLEAN NOT NULL DEFAULT TRUE,
    sort       INT NOT NULL DEFAULT 500,
    updated_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS mes_request_reasons_label_key ON mes_request_reasons (lower(btrim(label)));
INSERT INTO mes_request_reasons (code, label, sort) VALUES
    ('MEC', 'Mechanical fault', 10),
    ('ELE', 'Electrical fault', 20),
    ('CTL', 'Control or sensor fault', 30),
    ('FLO', 'Blockage or leak', 40),
    ('RUN', 'Running abnormally (heat, noise, vibration)', 50),
    ('QUA', 'Poor output or quality', 60),
    ('SVC', 'Service or lubrication due', 70),
    ('SAF', 'Safety concern', 80),
    ('OTH', 'Other', 900)
ON CONFLICT DO NOTHING;
