-- =============================================================================
-- Personalplanering (Staff Directory, Teams & Shift Crew Scheduling)
-- Additive, idempotent migration on top of 01_schema.sql & 02_phase1_batchlog.sql
-- =============================================================================

-- 1. Extend existing staff table with app_role, default_station_role, competencies
ALTER TABLE staff
    ADD COLUMN IF NOT EXISTS app_role TEXT NOT NULL DEFAULT 'op1'
        CHECK (app_role IN ('admin', 'planner', 'qa', 'op1', 'op2', 'wh', 'viewer'));

ALTER TABLE staff
    ADD COLUMN IF NOT EXISTS default_station_role TEXT
        CHECK (default_station_role IS NULL OR default_station_role IN ('P01', 'P02', 'P03', 'P04', 'Blandare', 'Truck'));

ALTER TABLE staff
    ADD COLUMN IF NOT EXISTS competencies TEXT NOT NULL DEFAULT '';

-- Backfill app_role for existing admins
UPDATE staff
SET app_role = 'admin'
WHERE is_admin = TRUE AND app_role = 'op1';

-- 2. Teams (Skiftlag & Fasttjänst)
CREATE TABLE IF NOT EXISTS staff_teams (
    code        TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    color       TEXT NOT NULL DEFAULT '#2563eb',
    category    TEXT NOT NULL DEFAULT 'linje' CHECK (category IN ('linje', 'fast')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Seed teams from migrated staff.shift_team values (idempotent)
INSERT INTO staff_teams (code, name, color, category)
SELECT DISTINCT
    TRIM(shift_team) AS code,
    CASE
        WHEN UPPER(TRIM(shift_team)) LIKE 'FAST%' THEN 'Fasttjänst'
        ELSE 'Lag ' || TRIM(shift_team)
    END AS name,
    CASE
        WHEN UPPER(TRIM(shift_team)) LIKE 'FAST%' THEN '#475569'
        WHEN TRIM(shift_team) = 'TEAM-A' THEN '#2563eb'
        WHEN TRIM(shift_team) = 'TEAM-1' THEN '#16a34a'
        ELSE '#9333ea'
    END AS color,
    CASE
        WHEN UPPER(TRIM(shift_team)) LIKE 'FAST%' THEN 'fast'
        ELSE 'linje'
    END AS category
FROM staff
WHERE shift_team IS NOT NULL AND TRIM(shift_team) <> ''
ON CONFLICT (code) DO NOTHING;

-- 3. Weekly/daily shift schedule slots (work_date + line + shift_type)
CREATE TABLE IF NOT EXISTS staff_schedule (
    id          BIGSERIAL PRIMARY KEY,
    work_date   DATE NOT NULL,
    line        TEXT NOT NULL CHECK (line IN ('B01', 'B02', 'P01')),
    shift_type  TEXT NOT NULL CHECK (shift_type IN ('FM', 'DAG', 'EM')),
    team_code   TEXT REFERENCES staff_teams(code) ON DELETE SET NULL,
    notes       TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (work_date, line, shift_type)
);

CREATE INDEX IF NOT EXISTS idx_staff_schedule_date ON staff_schedule(work_date, line, shift_type);

-- 4. Assigned crew members per shift slot (strict double-booking prevention per work_date)
CREATE TABLE IF NOT EXISTS staff_schedule_members (
    id           BIGSERIAL PRIMARY KEY,
    schedule_id  BIGINT NOT NULL REFERENCES staff_schedule(id) ON DELETE CASCADE,
    work_date    DATE NOT NULL,
    staff_id     BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
    station_role TEXT CHECK (station_role IS NULL OR station_role IN ('P01', 'P02', 'P03', 'P04', 'Blandare', 'Truck')),
    UNIQUE (work_date, staff_id),
    UNIQUE (schedule_id, staff_id)
);

CREATE INDEX IF NOT EXISTS idx_schedule_members_schedule ON staff_schedule_members(schedule_id);
CREATE INDEX IF NOT EXISTS idx_schedule_members_date_staff ON staff_schedule_members(work_date, staff_id);

-- Keep staff_schedule_members.work_date automatically synced to parent staff_schedule.work_date
CREATE OR REPLACE FUNCTION sync_schedule_member_date()
RETURNS TRIGGER AS $$
BEGIN
    SELECT work_date INTO NEW.work_date
    FROM staff_schedule
    WHERE id = NEW.schedule_id;
    IF NEW.work_date IS NULL THEN
        RAISE EXCEPTION 'staff_schedule % does not exist', NEW.schedule_id;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_sync_schedule_member_date ON staff_schedule_members;
CREATE TRIGGER trg_sync_schedule_member_date
BEFORE INSERT OR UPDATE OF schedule_id, work_date ON staff_schedule_members
FOR EACH ROW EXECUTE FUNCTION sync_schedule_member_date();

-- 5. Real-time LISTEN/NOTIFY trigger for Personalplanering SSE sync
CREATE OR REPLACE FUNCTION notify_schedule_event()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_notify(
        'schedule_updated',
        json_build_object(
            'table', TG_TABLE_NAME,
            'op', TG_OP
        )::text
    );
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_staff_schedule_notify ON staff_schedule;
CREATE TRIGGER trg_staff_schedule_notify
AFTER INSERT OR UPDATE OR DELETE ON staff_schedule
FOR EACH ROW EXECUTE FUNCTION notify_schedule_event();

DROP TRIGGER IF EXISTS trg_staff_schedule_members_notify ON staff_schedule_members;
CREATE TRIGGER trg_staff_schedule_members_notify
AFTER INSERT OR UPDATE OR DELETE ON staff_schedule_members
FOR EACH ROW EXECUTE FUNCTION notify_schedule_event();

DROP TRIGGER IF EXISTS trg_staff_teams_notify ON staff_teams;
CREATE TRIGGER trg_staff_teams_notify
AFTER INSERT OR UPDATE OR DELETE ON staff_teams
FOR EACH ROW EXECUTE FUNCTION notify_schedule_event();

DROP TRIGGER IF EXISTS trg_staff_notify ON staff;
CREATE TRIGGER trg_staff_notify
AFTER INSERT OR UPDATE OR DELETE ON staff
FOR EACH ROW EXECUTE FUNCTION notify_schedule_event();
