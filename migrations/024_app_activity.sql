-- 024: the Maintenance app's activity log.
--
-- The app sent its events, its errors included, to the legacy Go API, which no
-- longer answers: the Activity log page was empty and "the team has been
-- notified" was not true. Same design as warehouse 054 (user decision
-- 2026-12-26: changes, downloads and errors are kept, page visits are not).
-- Additive only, re-runnable.
CREATE TABLE IF NOT EXISTS mes_app_activity (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    occurred_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    actor_id      TEXT NOT NULL DEFAULT '',
    actor_name    TEXT NOT NULL DEFAULT '',
    actor_email   TEXT NOT NULL DEFAULT '',
    action        TEXT NOT NULL,
    module        TEXT NOT NULL DEFAULT '',
    entity        TEXT NOT NULL DEFAULT '',
    record_id     TEXT NOT NULL DEFAULT '',
    record_label  TEXT NOT NULL DEFAULT '',
    details       TEXT NOT NULL DEFAULT '',
    meta          JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX IF NOT EXISTS mes_app_activity_when_idx ON mes_app_activity (occurred_at DESC);
CREATE INDEX IF NOT EXISTS mes_app_activity_actor_idx ON mes_app_activity (actor_id, occurred_at DESC);
