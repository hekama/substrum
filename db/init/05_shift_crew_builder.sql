-- =============================================================================
-- Skiftlagsbyggare (Shift Crew Builder) — Thick-DB Uniqueness Constraints
-- Additive, idempotent migration on top of 03_personalplanering.sql
-- =============================================================================

-- 1. Denormalize line and shift_type onto staff_schedule_members so PostgreSQL
--    can enforce strict date+shift double-booking and single-occupant OP slot constraints.
ALTER TABLE staff_schedule_members
    ADD COLUMN IF NOT EXISTS line TEXT;

ALTER TABLE staff_schedule_members
    ADD COLUMN IF NOT EXISTS shift_type TEXT;

-- Backfill existing rows from parent staff_schedule (idempotent)
UPDATE staff_schedule_members sm
SET work_date  = sc.work_date,
    line       = sc.line,
    shift_type = sc.shift_type
FROM staff_schedule sc
WHERE sm.schedule_id = sc.id
  AND (sm.line IS NULL OR sm.shift_type IS NULL OR sm.work_date <> sc.work_date);

-- Enforce NOT NULL once backfilled
ALTER TABLE staff_schedule_members
    ALTER COLUMN line SET NOT NULL;

ALTER TABLE staff_schedule_members
    ALTER COLUMN shift_type SET NOT NULL;

-- 2. Keep work_date, line, and shift_type automatically synced from parent staff_schedule
CREATE OR REPLACE FUNCTION sync_schedule_member_date()
RETURNS TRIGGER AS $$
BEGIN
    SELECT work_date, line, shift_type
      INTO NEW.work_date, NEW.line, NEW.shift_type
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
BEFORE INSERT OR UPDATE OF schedule_id, work_date, line, shift_type ON staff_schedule_members
FOR EACH ROW EXECUTE FUNCTION sync_schedule_member_date();

-- 3. Strict PostgreSQL UNIQUE constraints:
--    (a) Same staff member cannot be booked on >1 line or OP position during same date & shift
CREATE UNIQUE INDEX IF NOT EXISTS idx_schedule_members_staff_date_shift
    ON staff_schedule_members(staff_id, work_date, shift_type);

--    (b) Two people cannot occupy the same OP position on the same line, date, and shift
CREATE UNIQUE INDEX IF NOT EXISTS idx_schedule_members_one_per_op_slot
    ON staff_schedule_members(line, work_date, shift_type, station_role)
    WHERE station_role IS NOT NULL AND station_role <> '';
