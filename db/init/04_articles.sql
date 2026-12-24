-- =============================================================================
-- Artiklar (Articles, Recipes, BOM & Quality Specifications)
-- Additive, idempotent migration on top of 01_schema.sql .. 03_personalplanering.sql
-- =============================================================================

-- 1. Extend existing articles table with batch_prefix, compatible_lines, and quality_specs
ALTER TABLE articles
    ADD COLUMN IF NOT EXISTS batch_prefix TEXT;

ALTER TABLE articles
    ADD COLUMN IF NOT EXISTS compatible_lines TEXT[] NOT NULL DEFAULT '{}'::text[];

ALTER TABLE articles
    ADD COLUMN IF NOT EXISTS quality_specs JSONB NOT NULL DEFAULT '{}'::jsonb;

-- Backfill compatible_lines from product_type where not yet specified (idempotent)
UPDATE articles
SET compatible_lines = CASE
    WHEN UPPER(COALESCE(product_type, '')) = 'PET' THEN ARRAY['P01']
    WHEN UPPER(COALESCE(product_type, '')) = 'ALU' THEN ARRAY['B01', 'B02']
    ELSE compatible_lines
END
WHERE cardinality(compatible_lines) = 0
  AND product_type IS NOT NULL
  AND TRIM(product_type) <> '';

-- Normalize any unexpected legacy status values before adding CHECK constraint
UPDATE articles
SET status = 'Utkast'
WHERE status IS NULL OR status NOT IN ('Utkast', 'Granskad', 'Godkänd');

-- Enforce Thick-DB constraints idempotently
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'chk_articles_status'
    ) THEN
        ALTER TABLE articles
            ADD CONSTRAINT chk_articles_status
            CHECK (status IN ('Utkast', 'Granskad', 'Godkänd'));
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'chk_articles_product_type'
    ) THEN
        ALTER TABLE articles
            ADD CONSTRAINT chk_articles_product_type
            CHECK (product_type IS NULL OR product_type = '' OR product_type IN ('ALU', 'PET'));
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'chk_articles_bb_days'
    ) THEN
        ALTER TABLE articles
            ADD CONSTRAINT chk_articles_bb_days
            CHECK (bb_days IS NULL OR bb_days > 0);
    END IF;
END $$;

-- Helpful indexes for fast search & filtering
CREATE INDEX IF NOT EXISTS idx_articles_active_status ON articles(active, status);
CREATE INDEX IF NOT EXISTS idx_articles_brand         ON articles(brand);
CREATE INDEX IF NOT EXISTS idx_articles_product_type  ON articles(product_type);
CREATE INDEX IF NOT EXISTS idx_articles_gtin          ON articles(gtin);
CREATE INDEX IF NOT EXISTS idx_articles_gtin_dfp      ON articles(gtin_dfp);

-- 2. Recipe ingredients & extra packaging BOM items per article
CREATE TABLE IF NOT EXISTS article_bom_items (
    id          BIGSERIAL PRIMARY KEY,
    article_id  BIGINT NOT NULL REFERENCES articles(id) ON DELETE CASCADE,
    item_type   TEXT NOT NULL DEFAULT 'ingredient'
                CHECK (item_type IN ('ingredient', 'packaging', 'other')),
    code        TEXT NOT NULL DEFAULT '',
    name        TEXT NOT NULL,
    quantity    TEXT NOT NULL DEFAULT '',
    unit        TEXT NOT NULL DEFAULT '',
    notes       TEXT NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_article_bom_items_article
    ON article_bom_items(article_id, sort_order, id);

-- 3. Real-time LISTEN/NOTIFY triggers for Artiklar SSE sync
CREATE OR REPLACE FUNCTION notify_article_event()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_notify(
        'article_updated',
        json_build_object(
            'table', TG_TABLE_NAME,
            'op', TG_OP,
            'article_id', COALESCE(NEW.id, OLD.id),
            'banco_art', COALESCE(NEW.banco_art, OLD.banco_art)
        )::text
    );
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_articles_notify ON articles;
CREATE TRIGGER trg_articles_notify
AFTER INSERT OR UPDATE OR DELETE ON articles
FOR EACH ROW EXECUTE FUNCTION notify_article_event();

CREATE OR REPLACE FUNCTION notify_article_bom_item_event()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_notify(
        'article_updated',
        json_build_object(
            'table', TG_TABLE_NAME,
            'op', TG_OP,
            'article_id', COALESCE(NEW.article_id, OLD.article_id),
            'row_id', COALESCE(NEW.id, OLD.id)
        )::text
    );
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_article_bom_items_notify ON article_bom_items;
CREATE TRIGGER trg_article_bom_items_notify
AFTER INSERT OR UPDATE OR DELETE ON article_bom_items
FOR EACH ROW EXECUTE FUNCTION notify_article_bom_item_event();
