-- =============================================================================
-- Produktionsplanering (Single-Column Production Queue & Real-Time SSE Sync)
-- Additive, idempotent migration on top of 01_schema.sql .. 05_shift_crew_builder.sql
-- =============================================================================

-- 1. Fast ordered lookup index per line + week
CREATE INDEX IF NOT EXISTS idx_orders_line_week_sort
    ON production_orders(line, year, week, sort_order, id);

-- 2. Thick-DB non-negative constraints (idempotent)
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'chk_orders_amount_nonneg'
    ) THEN
        ALTER TABLE production_orders
            ADD CONSTRAINT chk_orders_amount_nonneg
            CHECK (amount >= 0);
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'chk_orders_sort_order_nonneg'
    ) THEN
        ALTER TABLE production_orders
            ADD CONSTRAINT chk_orders_sort_order_nonneg
            CHECK (sort_order >= 0);
    END IF;
END $$;

-- 3. Real-time LISTEN/NOTIFY trigger for Produktionsplanering & Batchlogg SSE sync
CREATE OR REPLACE FUNCTION notify_production_order_event()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_notify(
        'orders_updated',
        json_build_object(
            'table', TG_TABLE_NAME,
            'op', TG_OP,
            'line', COALESCE(NEW.line, OLD.line),
            'row_id', COALESCE(NEW.id, OLD.id)
        )::text
    );
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_production_orders_notify ON production_orders;
CREATE TRIGGER trg_production_orders_notify
AFTER INSERT OR UPDATE OR DELETE ON production_orders
FOR EACH ROW EXECUTE FUNCTION notify_production_order_event();
