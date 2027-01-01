-- 037: why a maintenance request is raised, picked from a list with a code.
-- The list is the app's to change in Settings; what is here is a start, in the
-- same words a job card's problem uses. A reason is switched off, not deleted,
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
    ('BRG', 'Bearing failure', 10),
    ('BLT', 'Belt or chain failure', 20),
    ('ELE', 'Electrical fault', 30),
    ('MOT', 'Motor failure', 40),
    ('HOT', 'Overheating', 50),
    ('VIB', 'Abnormal vibration or noise', 60),
    ('LEK', 'Leak', 70),
    ('JAM', 'Blockage or jam', 80),
    ('WRN', 'Worn or broken part', 90),
    ('ALN', 'Misalignment', 100),
    ('SEN', 'Sensor or control fault', 110),
    ('STR', 'Structural damage', 120),
    ('SVC', 'Service or lubrication due', 130),
    ('SAF', 'Safety concern', 140),
    ('OTH', 'Other', 900)
ON CONFLICT DO NOTHING;
