-- 023: give back the date of fault reports stored as 0001-01-01.
--
-- Until 6e93f01 CreateAlert stored Go's zero time when no time was given. The
-- alert row kept no other time, but two records written in the same request
-- did, so these are recorded times and not estimates:
--   1. the stoppage the report opened (attrs.fault_report_id);
--   2. the "Fault reported on …" notice left in the event outbox.
-- A notice is used only when it can belong to one report: same machine, title
-- and reporter, one such report and one such notice. Everything else is left
-- as it is; the maintenance app shows no date for it.
--
-- attrs.date_source says where the date came from. Safe to run twice.

UPDATE mes_alerts a
   SET occurred_at = d.at,
       attrs = a.attrs || '{"date_source": "stoppage"}'::jsonb
  FROM (SELECT attrs->>'fault_report_id' AS report, min(created_at) AS at
          FROM mes_downtime_events
         WHERE COALESCE(attrs->>'fault_report_id', '') <> ''
         GROUP BY 1) d
 WHERE a.id::text = d.report
   AND a.attrs->>'kind' = 'fault_report'
   AND a.occurred_at < TIMESTAMPTZ '1900-01-01 00:00:00+00';

WITH notice AS (
    SELECT event_key AS tag, payload->'data'->'variables'->>'Message' AS message,
           min(created_at) AS at
      FROM mes_event_outbox
     WHERE event_type = 'mes.alert.raised'
       AND payload->'data'->>'channel' = 'in_app'
       AND payload->'data'->'variables'->>'Title' LIKE 'Fault reported on %'
     GROUP BY 1, 2
    HAVING count(*) = 1
), report AS (
    SELECT attrs->>'asset_tag' AS tag,
           (attrs->>'title') || ' — reported by ' || (attrs->>'reported_by') || '.' AS message,
           (array_agg(id))[1] AS id, min(occurred_at) AS occurred_at
      FROM mes_alerts
     WHERE attrs->>'kind' = 'fault_report'
     GROUP BY 1, 2
    HAVING count(*) = 1
)
UPDATE mes_alerts a
   SET occurred_at = n.at,
       attrs = a.attrs || '{"date_source": "notice"}'::jsonb
  FROM report r JOIN notice n USING (tag, message)
 WHERE a.id = r.id
   AND a.occurred_at < TIMESTAMPTZ '1900-01-01 00:00:00+00';
