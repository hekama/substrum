-- =============================================================================
-- 14_pallet_flag_verification.sql
-- Adds pallet flag start-control verification audit columns to batches.
-- (fullgods_pallets, fullgods_surplus_trays, fullgods_updated_at, and
--  fullgods_updated_by already exist from 10_warehouse_fullgods.sql.)
-- =============================================================================

ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS pallet_flag_verified_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS pallet_flag_verified_by TEXT,
    ADD COLUMN IF NOT EXISTS pallet_flag_extracted JSONB;
