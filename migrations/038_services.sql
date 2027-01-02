-- 038: planned services.
-- A procedure gets its number here (PROC-0001) when none is given, so nobody
-- has to invent one. Codes already in use stay as they are.
CREATE SEQUENCE IF NOT EXISTS mes_pm_template_num_seq;
SELECT setval('mes_pm_template_num_seq', m)
FROM (SELECT MAX(substring(code FROM 6)::bigint) AS m FROM mes_pm_templates WHERE code ~ '^PROC-[0-9]{1,12}$') x
WHERE m IS NOT NULL
  AND m > (SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM mes_pm_template_num_seq);

-- A service by running hours alone has no date.
ALTER TABLE mes_pm_schedules ALTER COLUMN next_due_at DROP NOT NULL;

-- Who a machine's service goes to, when it is not the procedure's usual team:
-- team_id, team (its name), assignee.
ALTER TABLE mes_pm_schedules ADD COLUMN IF NOT EXISTS attrs JSONB NOT NULL DEFAULT '{}';
