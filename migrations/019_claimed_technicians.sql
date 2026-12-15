-- Maintenance claims technicians. A supervisor picks a working employee from
-- HR's people directory (any department) and adds them to the maintenance
-- team; "Remove from team" takes them off again. HR's MAINT department is
-- still added automatically (016), alongside.
--
-- claimed_at: claimed by hand. A claimed person stays a technician whatever
--   HR department they are in; the department sync never deactivates them.
-- released_at: taken off the team by hand. The department sync never puts
--   them back; claiming them again clears it.
-- Nobody is deleted: old work orders keep the name.
ALTER TABLE mes_technicians ADD COLUMN IF NOT EXISTS claimed_at  TIMESTAMPTZ;
ALTER TABLE mes_technicians ADD COLUMN IF NOT EXISTS claimed_by  TEXT NOT NULL DEFAULT '';
ALTER TABLE mes_technicians ADD COLUMN IF NOT EXISTS released_at TIMESTAMPTZ;
ALTER TABLE mes_technicians ADD COLUMN IF NOT EXISTS released_by TEXT NOT NULL DEFAULT '';
