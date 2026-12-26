-- =============================================================================
-- 10_warehouse_fullgods.sql
-- Restricted "Fullgods lager" warehouse role + explicit finished-goods audit
-- columns on batches (synced with extra->'Product_Pallets'/'Product_DFPs' for
-- live-mirrored Tappningsrapport).
-- =============================================================================

-- 1. Allow 'warehouse' role alongside existing canonical roles on staff.app_role
ALTER TABLE staff
    DROP CONSTRAINT IF EXISTS staff_app_role_check;

ALTER TABLE staff
    ADD CONSTRAINT staff_app_role_check
    CHECK (app_role IN ('admin', 'planner', 'qa', 'op1', 'op2', 'wh', 'warehouse', 'viewer'));

-- 2. Explicit finished-goods warehouse columns on batches
ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS fullgods_pallets INTEGER;

ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS fullgods_surplus_trays INTEGER;

ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS fullgods_updated_at TIMESTAMPTZ;

ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS fullgods_updated_by TEXT;

-- Fast case-insensitive lookup by batch_number for pallet flag scan / manual search
CREATE INDEX IF NOT EXISTS idx_batches_batch_number_lower
    ON batches (LOWER(TRIM(batch_number)));
