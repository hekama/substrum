-- =============================================================================
-- 09_machine_events.sql
-- Local-first machine event ingestion + LISTEN/NOTIFY ('substrum_events').
-- =============================================================================

CREATE TABLE IF NOT EXISTS machine_events (
    id          BIGSERIAL PRIMARY KEY,
    machine_id  TEXT NOT NULL,
    event_type  TEXT NOT NULL,
    payload     JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_machine_events_machine_created
    ON machine_events (machine_id, created_at DESC);

CREATE OR REPLACE FUNCTION notify_machine_event()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_notify(
        'substrum_events',
        json_build_object(
            'id', NEW.id,
            'machine_id', NEW.machine_id,
            'event_type', NEW.event_type,
            'created_at', NEW.created_at
        )::text
    );
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_machine_events_notify ON machine_events;
CREATE TRIGGER trg_machine_events_notify
AFTER INSERT ON machine_events
FOR EACH ROW EXECUTE FUNCTION notify_machine_event();
