-- =============================================================================
-- 11_drop_machine_telemetry.sql
-- Drop machine_telemetry; all machine readings are stored directly in
-- machine_events (JSONB) and queried via jsonb_each().
-- =============================================================================

DROP TABLE IF EXISTS machine_telemetry CASCADE;
