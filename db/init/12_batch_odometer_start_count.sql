-- =============================================================================
-- 12_batch_odometer_start_count.sql
-- Odometer-based produced-unit tracking: nullable start_count snapshot from
-- machine_events (payload->>'total_cans') recorded when a batch starts.
-- =============================================================================

ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS start_count BIGINT;
