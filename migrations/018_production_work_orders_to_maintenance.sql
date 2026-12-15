-- Work orders are owned and raised by maintenance (user rule, 2026-12-15).
--
-- The Production app used to file its "batch records" here as work orders of
-- type 'production', and the maintenance app hid that type, so those rows
-- belonged to nobody. POST /work-orders now refuses the type (#35); this moves
-- the rows already filed into maintenance as corrective jobs, as the user
-- chose. Each keeps its number, status, machine and attrs, and gains
-- attrs.moved_from = 'production' (plus the original type text) so maintenance
-- can tell where it came from.
--
-- Safe to run again: once moved, no row matches.
UPDATE mes_work_orders
   SET wo_type    = 'corrective',
       attrs      = COALESCE(attrs, '{}'::jsonb)
                    || jsonb_build_object('moved_from', 'production', 'original_wo_type', wo_type),
       updated_at = NOW()
 WHERE lower(btrim(wo_type)) = 'production';
