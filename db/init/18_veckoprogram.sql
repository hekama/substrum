-- =============================================================================
-- 18. Veckoprogram — weekly Mon-Fri x FM/EM production schedule grid
-- =============================================================================
-- Allows placing a single production_order in one or more day/shift slots
-- (supporting "Forts." continuations across shifts without duplicating orders).

CREATE TABLE IF NOT EXISTS schedule_entries (
    id              BIGSERIAL PRIMARY KEY,
    order_id        BIGINT NOT NULL REFERENCES production_orders(id) ON DELETE CASCADE,
    line            TEXT NOT NULL DEFAULT 'B02',
    planned_date    DATE NOT NULL,
    shift_code      TEXT NOT NULL CHECK (shift_code IN ('FM', 'EM')),
    sort_order      INTEGER NOT NULL DEFAULT 0,
    is_continuation BOOLEAN NOT NULL DEFAULT FALSE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (order_id, planned_date, shift_code)
);

CREATE INDEX IF NOT EXISTS idx_schedule_entries_week
    ON schedule_entries (line, planned_date, shift_code, sort_order);
