-- =============================================================================
-- Consolidate frozen article snapshot on batches:
-- Keep batches.article_snapshot as single source of truth and drop recept_bom_snapshot.
-- Safe and idempotent for both fresh and existing databases.
-- =============================================================================

DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_schema = 'public'
          AND table_name = 'batches'
          AND column_name = 'recept_bom_snapshot'
    ) THEN
        UPDATE batches
        SET article_snapshot = recept_bom_snapshot
        WHERE (article_snapshot IS NULL OR article_snapshot = '{}'::jsonb)
          AND recept_bom_snapshot IS NOT NULL
          AND recept_bom_snapshot <> '{}'::jsonb;
    END IF;
END $$;

ALTER TABLE batches DROP COLUMN IF EXISTS recept_bom_snapshot;
