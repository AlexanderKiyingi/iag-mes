-- 035: a service schedule can be paused, and cancelling its job skips that
-- service instead of having it raised again every hour.
-- skipped_at is where running hours count from after a skip; last_done_at stays
-- the day the service was really done.
ALTER TABLE mes_pm_schedules ADD COLUMN IF NOT EXISTS paused_at  TIMESTAMPTZ;
ALTER TABLE mes_pm_schedules ADD COLUMN IF NOT EXISTS skipped_at TIMESTAMPTZ;
