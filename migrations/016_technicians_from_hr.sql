-- Technicians come from HR. HR enrolls every employee and consultant; MES
-- keeps a read-only copy of the people in its maintenance department(s),
-- filled from erp.employee.* events and an hourly pull of HR's
-- /department-roster. Nobody adds, edits or deletes a technician in MES.
--
-- hr_employee_no is the key. A leaver is set inactive, never deleted, so work
-- orders and job cards keep the name.
ALTER TABLE mes_technicians ADD COLUMN IF NOT EXISTS hr_employee_no TEXT;
ALTER TABLE mes_technicians ADD COLUMN IF NOT EXISTS employment_type TEXT NOT NULL DEFAULT '';
ALTER TABLE mes_technicians ADD COLUMN IF NOT EXISTS department_code TEXT NOT NULL DEFAULT '';
ALTER TABLE mes_technicians ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();
CREATE UNIQUE INDEX IF NOT EXISTS mes_technicians_hr_employee_no_key
    ON mes_technicians (hr_employee_no) WHERE hr_employee_no IS NOT NULL;
