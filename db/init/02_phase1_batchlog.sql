-- =============================================================================
-- Phase 1: Batchlog (P01) & Formulärvy (KVA-03-01 + Tappningsrapport)
-- Additive, idempotent migration on top of 01_schema.sql
-- =============================================================================

-- 1. Shifts: explicit status, shift_ref, and single-active-shift-per-line constraint
ALTER TABLE shifts
    ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'closed'
        CHECK (status IN ('active', 'closed'));

ALTER TABLE shifts
    ADD COLUMN IF NOT EXISTS shift_ref TEXT;

CREATE INDEX IF NOT EXISTS idx_shifts_line_status ON shifts(line, status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_shifts_one_active_per_line
    ON shifts(line) WHERE status = 'active';

-- 2. Batches: shift_id link, frozen recept_bom_snapshot, single-active-batch-per-line constraint
ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS shift_id BIGINT REFERENCES shifts(id) ON DELETE SET NULL;

ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS recept_bom_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE INDEX IF NOT EXISTS idx_batches_shift_id ON batches(shift_id);
CREATE INDEX IF NOT EXISTS idx_batches_line_status ON batches(line, status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_batches_one_active_per_line
    ON batches(line) WHERE status = 'active';

-- 3. Stops: explicit stop_type column for classification (Sortbyte, Tekniskt, Operativt, Planerat, Annat, Oklassificerat)
ALTER TABLE stops
    ADD COLUMN IF NOT EXISTS stop_type TEXT;

CREATE INDEX IF NOT EXISTS idx_stops_shift_id ON stops(shift_id);
CREATE INDEX IF NOT EXISTS idx_deviations_shift_id ON deviations(shift_id);

-- 4. Backfill legacy shift_id links and shift_ref on migrated data (idempotent)
UPDATE shifts
SET shift_ref = COALESCE(
    NULLIF(shift_ref, ''),
    NULLIF(legacy_id, ''),
    COALESCE(data->>'Date', to_char(started_at, 'YYYY-MM-DD')) || '-' || COALESCE(line, '') || '-' || COALESCE(data->>'Shift_Type', '')
)
WHERE shift_ref IS NULL OR shift_ref = '';

UPDATE batches b
SET shift_id = s.id
FROM shifts s
WHERE b.shift_id IS NULL
  AND b.extra->>'Shift_Ref' IS NOT NULL
  AND b.extra->>'Shift_Ref' = s.legacy_id;

UPDATE stops st
SET shift_id = s.id
FROM shifts s
WHERE st.shift_id IS NULL
  AND st.extra->>'Shift_Ref' IS NOT NULL
  AND st.extra->>'Shift_Ref' = s.legacy_id;

UPDATE stops
SET stop_type = extra->>'Type'
WHERE stop_type IS NULL
  AND extra->>'Type' IS NOT NULL;

UPDATE deviations d
SET shift_id = s.id
FROM shifts s
WHERE d.shift_id IS NULL
  AND d.extra->>'Shift_Ref' IS NOT NULL
  AND d.extra->>'Shift_Ref' = s.legacy_id;

-- 5. Real-time LISTEN/NOTIFY triggers for bidirectional sync across Batchlog, KVA-03-01 & Tappningsrapport
CREATE OR REPLACE FUNCTION notify_batch_record()
RETURNS TRIGGER AS $$
DECLARE
    v_batch_id BIGINT;
    v_shift_id BIGINT;
    v_line     TEXT;
BEGIN
    v_batch_id := COALESCE(NEW.id, OLD.id);
    v_shift_id := COALESCE(NEW.shift_id, OLD.shift_id);
    v_line     := COALESCE(NEW.line, OLD.line);

    PERFORM pg_notify(
        'batch_updated',
        json_build_object(
            'table', TG_TABLE_NAME,
            'op', TG_OP,
            'batch_id', v_batch_id,
            'shift_id', v_shift_id,
            'line', v_line
        )::text
    );

    IF v_shift_id IS NOT NULL THEN
        PERFORM pg_notify(
            'shift_updated',
            json_build_object(
                'table', TG_TABLE_NAME,
                'op', TG_OP,
                'shift_id', v_shift_id,
                'batch_id', v_batch_id,
                'line', v_line
            )::text
        );
    END IF;

    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_batches_notify ON batches;
CREATE TRIGGER trg_batches_notify
AFTER INSERT OR UPDATE OR DELETE ON batches
FOR EACH ROW EXECUTE FUNCTION notify_batch_record();

CREATE OR REPLACE FUNCTION notify_shift_record()
RETURNS TRIGGER AS $$
DECLARE
    v_shift_id BIGINT;
    v_line     TEXT;
BEGIN
    v_shift_id := COALESCE(NEW.id, OLD.id);
    v_line     := COALESCE(NEW.line, OLD.line);

    PERFORM pg_notify(
        'shift_updated',
        json_build_object(
            'table', TG_TABLE_NAME,
            'op', TG_OP,
            'shift_id', v_shift_id,
            'line', v_line
        )::text
    );
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_shifts_notify ON shifts;
CREATE TRIGGER trg_shifts_notify
AFTER INSERT OR UPDATE OR DELETE ON shifts
FOR EACH ROW EXECUTE FUNCTION notify_shift_record();

CREATE OR REPLACE FUNCTION notify_shift_child_event()
RETURNS TRIGGER AS $$
DECLARE
    v_shift_id BIGINT;
BEGIN
    v_shift_id := COALESCE(NEW.shift_id, OLD.shift_id);
    IF v_shift_id IS NOT NULL THEN
        PERFORM pg_notify(
            'shift_updated',
            json_build_object(
                'table', TG_TABLE_NAME,
                'op', TG_OP,
                'shift_id', v_shift_id,
                'row_id', COALESCE(NEW.id, OLD.id)
            )::text
        );
    END IF;
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_stops_shift_notify ON stops;
CREATE TRIGGER trg_stops_shift_notify
AFTER INSERT OR UPDATE OR DELETE ON stops
FOR EACH ROW EXECUTE FUNCTION notify_shift_child_event();

DROP TRIGGER IF EXISTS trg_deviations_shift_notify ON deviations;
CREATE TRIGGER trg_deviations_shift_notify
AFTER INSERT OR UPDATE OR DELETE ON deviations
FOR EACH ROW EXECUTE FUNCTION notify_shift_child_event();
