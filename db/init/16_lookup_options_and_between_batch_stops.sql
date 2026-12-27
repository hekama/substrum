-- =============================================================================
-- 16_lookup_options_and_between_batch_stops.sql
-- Generic DB-backed lookup_options table (English snake_case codes + Swedish
-- UI labels) and between-batch downtime support on stops.
-- =============================================================================

-- 1. Generic reusable lookup_options table
CREATE TABLE IF NOT EXISTS lookup_options (
    id BIGSERIAL PRIMARY KEY,
    category TEXT NOT NULL,
    code TEXT NOT NULL,
    label TEXT NOT NULL,
    sort_order INTEGER NOT NULL DEFAULT 0,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (category, code)
);

CREATE INDEX IF NOT EXISTS idx_lookup_options_category
    ON lookup_options(category, is_active, sort_order);

-- Seed between-batch phases (left dropdown)
INSERT INTO lookup_options (category, code, label, sort_order, is_active) VALUES
    ('between_batch_phase', 'changeover', 'Sortbyte', 10, TRUE),
    ('between_batch_phase', 'startup',    'Uppstart', 20, TRUE),
    ('between_batch_phase', 'shutdown',   'Avslut',   30, TRUE)
ON CONFLICT (category, code) DO NOTHING;

-- Seed between-batch activities (right dropdown)
INSERT INTO lookup_options (category, code, label, sort_order, is_active) VALUES
    ('between_batch_activity', 'rinse',         'Sköljning',      10, TRUE),
    ('between_batch_activity', 'cip_hot_water', 'CIP varmvatten', 20, TRUE),
    ('between_batch_activity', 'cip_caustic',   'CIP med lut',    30, TRUE)
ON CONFLICT (category, code) DO NOTHING;

-- 2. Extend stops table for line-level between-batch downtime (batch_id is already nullable;
--    machine_id BIGINT is kept intact as FK to machines(id), while line TEXT maps to B01/B02/P01)
ALTER TABLE stops
    ADD COLUMN IF NOT EXISTS line TEXT,
    ADD COLUMN IF NOT EXISTS phase_code TEXT,
    ADD COLUMN IF NOT EXISTS activity_code TEXT;

CREATE INDEX IF NOT EXISTS idx_stops_open_between_batch
    ON stops (line)
    WHERE batch_id IS NULL AND ended_at IS NULL AND phase_code IS NOT NULL;
