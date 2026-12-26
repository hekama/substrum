-- Zero-based batch display counters & seamless shift handover ("Överlämna")
-- Keeps raw hardware odometer snapshots (start_count, end_count) separate from
-- operator-facing batch counters (display_start_count).

ALTER TABLE batches
    ADD COLUMN IF NOT EXISTS end_count BIGINT,
    ADD COLUMN IF NOT EXISTS display_start_count BIGINT NOT NULL DEFAULT 0;
