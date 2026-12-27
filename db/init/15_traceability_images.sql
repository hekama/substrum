-- =============================================================================
-- 15_traceability_images.sql
-- Metadata table for archived traceability photos captured via POST /api/extract.
-- Raw image binaries are stored on disk under UPLOAD_DIR, never in PostgreSQL.
-- =============================================================================

CREATE TABLE IF NOT EXISTS traceability_images (
    id BIGSERIAL PRIMARY KEY,
    batch_id BIGINT REFERENCES batches(id) ON DELETE SET NULL,
    extract_type TEXT NOT NULL,
    extracted_value TEXT,
    file_path TEXT NOT NULL,
    mime_type TEXT NOT NULL DEFAULT 'image/jpeg',
    file_size_bytes INTEGER NOT NULL,
    created_by TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_traceability_images_batch_id ON traceability_images(batch_id);
