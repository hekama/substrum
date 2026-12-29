-- =============================================================================
-- 21_batchlog_step1_fixes.sql
-- Steg 1 (Batchlog buggfixar & uppstädning):
--   1. Backfill batches.fullgods_pallets och batches.fullgods_surplus_trays
--      från legacy batches.extra så att de typade kolumnerna är enda sanningskälla.
--   2. Uppdatera notify_batch_event() så att trg_stops_notify inte skickar
--      batch_updated när batch_id IS NULL (mellanbatchstopp / skiftstopp).
--   3. Ta bort oanvända version-kolumner på batches och batch_controls
--      (tabellen checklists behålls helt orörd).
-- Idempotent migrering.
-- =============================================================================

-- 1. Backfill fullgods till typade kolumner (endast rader där typad kolumn är NULL)
UPDATE batches
SET fullgods_pallets = (TRIM(extra->>'Product_Pallets'))::INTEGER
WHERE fullgods_pallets IS NULL
  AND TRIM(COALESCE(extra->>'Product_Pallets', '')) ~ '^[0-9]+$';

UPDATE batches
SET fullgods_surplus_trays = (TRIM(extra->>'Product_DFPs'))::INTEGER
WHERE fullgods_surplus_trays IS NULL
  AND TRIM(COALESCE(extra->>'Product_DFPs', '')) ~ '^[0-9]+$';

-- 2. Städa trg_stops_notify / notify_batch_event(): skicka bara batch_updated när batch_id finns
CREATE OR REPLACE FUNCTION notify_batch_event()
RETURNS TRIGGER AS $$
DECLARE
    v_batch_id BIGINT;
BEGIN
    v_batch_id := COALESCE(NEW.batch_id, OLD.batch_id);
    IF v_batch_id IS NOT NULL THEN
        PERFORM pg_notify(
            'batch_updated',
            json_build_object(
                'table', TG_TABLE_NAME,
                'op', TG_OP,
                'batch_id', v_batch_id,
                'row_id', COALESCE(NEW.id, OLD.id)
            )::text
        );
    END IF;
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

-- 3. Ta bort oanvända version-kolumner (checklists behålls oförändrad)
ALTER TABLE batches DROP COLUMN IF EXISTS version;
ALTER TABLE batch_controls DROP COLUMN IF EXISTS version;
