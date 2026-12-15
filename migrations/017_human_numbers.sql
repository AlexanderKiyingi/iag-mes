-- Readable numbers for the records people talk about.
--
-- Work orders have always had `num` (WO-…) and machines a tag. Fault reports
-- (the maintenance app's "requests") and PM schedules had nothing but a UUID,
-- so the app had to show or link by that. They now get FR-0001 and PM-0001.
--
-- Numbers are padded to four digits and simply grow past 9999 (FR-10000);
-- `lpad` alone would truncate, hence the greatest().
--
-- Existing rows are numbered in the order they were created, so the oldest
-- request is FR-0001. Numbers are never reused: a deleted request's number is
-- gone, like a void cheque.

CREATE SEQUENCE IF NOT EXISTS mes_fault_report_num_seq;
CREATE SEQUENCE IF NOT EXISTS mes_pm_schedule_num_seq;

-- The next number for a prefix: one nextval, then pad. One function so the
-- column default and the Go insert path format numbers identically.
CREATE OR REPLACE FUNCTION mes_next_num(prefix TEXT, seq REGCLASS) RETURNS TEXT
LANGUAGE sql VOLATILE AS $$
    SELECT prefix || '-' || lpad(n::text, greatest(4, length(n::text)), '0')
    FROM (SELECT nextval(seq) AS n) s
$$;

-- Fault reports live in mes_alerts (attrs.kind = 'fault_report'); the number
-- goes beside the rest of the report in attrs.
WITH numbered AS (
    SELECT id, row_number() OVER (ORDER BY occurred_at, id) AS n
    FROM mes_alerts
    WHERE attrs->>'kind' = 'fault_report' AND COALESCE(attrs->>'num', '') = ''
)
UPDATE mes_alerts a
SET attrs = COALESCE(a.attrs, '{}'::jsonb)
    || jsonb_build_object('num', 'FR-' || lpad(n.n::text, greatest(4, length(n.n::text)), '0'))
FROM numbered n
WHERE a.id = n.id;

-- Move the counter up to the highest number in use, never down: a re-run, or
-- numbers already handed out, must not be issued twice.
SELECT setval('mes_fault_report_num_seq', m)
FROM (SELECT MAX(substring(attrs->>'num' FROM 4)::bigint) AS m
      FROM mes_alerts
      WHERE attrs->>'kind' = 'fault_report' AND attrs->>'num' ~ '^FR-[0-9]+$') x
WHERE m IS NOT NULL
  AND m > (SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM mes_fault_report_num_seq);

CREATE UNIQUE INDEX IF NOT EXISTS mes_alerts_fault_report_num_uq
    ON mes_alerts ((attrs->>'num'))
    WHERE attrs->>'kind' = 'fault_report';

-- PM schedules: a real column with a default, so every insert path numbers
-- itself.
ALTER TABLE mes_pm_schedules ADD COLUMN IF NOT EXISTS num TEXT;

WITH numbered AS (
    SELECT id, row_number() OVER (ORDER BY created_at, id) AS n
    FROM mes_pm_schedules
    WHERE num IS NULL
)
UPDATE mes_pm_schedules s
SET num = 'PM-' || lpad(n.n::text, greatest(4, length(n.n::text)), '0')
FROM numbered n
WHERE s.id = n.id;

SELECT setval('mes_pm_schedule_num_seq', m)
FROM (SELECT MAX(substring(num FROM 4)::bigint) AS m
      FROM mes_pm_schedules WHERE num ~ '^PM-[0-9]+$') x
WHERE m IS NOT NULL
  AND m > (SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM mes_pm_schedule_num_seq);

ALTER TABLE mes_pm_schedules
    ALTER COLUMN num SET DEFAULT mes_next_num('PM', 'mes_pm_schedule_num_seq'),
    ALTER COLUMN num SET NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS mes_pm_schedules_num_uq ON mes_pm_schedules (num);
