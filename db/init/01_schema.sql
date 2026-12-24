-- =============================================================================
-- 1. STAMDATA (Artiklar, Personal, Maskiner)
-- =============================================================================

CREATE TABLE articles (
    id                  BIGSERIAL PRIMARY KEY,
    banco_art           TEXT UNIQUE NOT NULL,
    customer_art        TEXT,
    name                TEXT NOT NULL,
    name_print          TEXT,
    brand               TEXT,
    product_type        TEXT,
    status              TEXT NOT NULL DEFAULT 'Godkänd',
    active              BOOLEAN NOT NULL DEFAULT TRUE,

    -- GTIN & Förpackning
    gtin                TEXT,
    gtin_dfp            TEXT,
    gtin_pallet         TEXT,
    bb_days             INTEGER,
    product_size_ml     NUMERIC(10,2),
    can_type            TEXT,
    lid_type            TEXT,
    dfp_tray            TEXT,
    dfp_size            INTEGER,
    dfps_per_pallet     INTEGER,
    pallet_type         TEXT,

    -- Process- & receptparametrar (nominella + linjespecifika inställningar)
    co2_nominal         NUMERIC(5,2),
    brix_nominal        NUMERIC(5,2),
    pasteur_temp        TEXT,
    line_settings       JSONB NOT NULL DEFAULT '{}'::jsonb, -- t.ex. L1/L2 mixer & CO2-inställningar

    -- Filer & Etiketter (sökvägar i /data/storage)
    recipe_file         TEXT,
    logotype_image      TEXT,
    has_can_label       BOOLEAN NOT NULL DEFAULT FALSE,
    can_label_name      TEXT,
    can_label_image     TEXT,

    notes               TEXT,
    editor              TEXT,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE staff (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_id           TEXT UNIQUE,
    personal_id         TEXT UNIQUE NOT NULL,
    name                TEXT NOT NULL,
    email               TEXT UNIQUE,
    phone               TEXT,
    shift_team          TEXT,
    is_admin            BOOLEAN NOT NULL DEFAULT FALSE,
    active              BOOLEAN NOT NULL DEFAULT TRUE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE machines (
    id                  BIGSERIAL PRIMARY KEY,
    maskin_id           TEXT UNIQUE NOT NULL,
    line                TEXT NOT NULL,
    name                TEXT NOT NULL,
    extra               JSONB NOT NULL DEFAULT '{}'::jsonb
);

-- =============================================================================
-- 2. PLANERING & SKIFT (Produktion, Skift, Checklistor)
-- =============================================================================

CREATE TABLE production_orders (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_id           TEXT UNIQUE,
    article_id          BIGINT REFERENCES articles(id) ON DELETE RESTRICT,
    banco_art           TEXT NOT NULL, -- denormaliserat för snabb visning/fallback
    name                TEXT NOT NULL,
    amount              INTEGER NOT NULL DEFAULT 0,
    result              INTEGER NOT NULL DEFAULT 0,
    line                TEXT NOT NULL DEFAULT 'BACKLOG',
    status              TEXT NOT NULL DEFAULT 'Planerad',
    week                INTEGER,
    year                INTEGER,
    sort_order          INTEGER NOT NULL DEFAULT 0,
    planned_date        DATE,
    shift               TEXT,
    comment             TEXT,
    extra               JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE shifts (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_id           TEXT UNIQUE,
    line                TEXT,
    shift_team          TEXT,
    started_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ended_at            TIMESTAMPTZ,
    data                JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE checklists (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_id           TEXT UNIQUE,
    shift_id            BIGINT REFERENCES shifts(id) ON DELETE SET NULL,
    completed_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    operator_id         BIGINT REFERENCES staff(id) ON DELETE SET NULL,
    data                JSONB NOT NULL DEFAULT '{}'::jsonb
);

-- =============================================================================
-- 3. BATCHLOGG, KONTROLLER, STOPP & AVVIKELSER
-- =============================================================================

CREATE TABLE batches (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_id           TEXT UNIQUE,
    batch_number        TEXT NOT NULL,
    order_id            BIGINT REFERENCES production_orders(id) ON DELETE SET NULL,
    article_id          BIGINT REFERENCES articles(id) ON DELETE RESTRICT,
    line                TEXT,
    status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'completed', 'archived')),
    started_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ended_at            TIMESTAMPTZ,
    best_before         DATE,
    produced_units      INTEGER NOT NULL DEFAULT 0,

    -- Fryst kopia av artikeln + uppstartskontroller vid batchstart
    article_snapshot    JSONB NOT NULL DEFAULT '{}'::jsonb,
    startup_checks      JSONB NOT NULL DEFAULT '{}'::jsonb,
    extra               JSONB NOT NULL DEFAULT '{}'::jsonb,

    version             INTEGER NOT NULL DEFAULT 1,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE batch_controls (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_id           TEXT UNIQUE,
    batch_id            BIGINT NOT NULL REFERENCES batches(id) ON DELETE CASCADE,
    logged_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    operator_id         BIGINT REFERENCES staff(id) ON DELETE SET NULL,
    operator_name       TEXT,
    brix                NUMERIC(5,2),
    co2                 NUMERIC(5,2),
    temperature         NUMERIC(5,2),
    seam_ok             BOOLEAN,
    comment             TEXT,
    extra               JSONB NOT NULL DEFAULT '{}'::jsonb,
    version             INTEGER NOT NULL DEFAULT 1,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE stops (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_id           TEXT UNIQUE,
    batch_id            BIGINT REFERENCES batches(id) ON DELETE CASCADE,
    shift_id            BIGINT REFERENCES shifts(id) ON DELETE SET NULL,
    machine_id          BIGINT REFERENCES machines(id) ON DELETE SET NULL,
    started_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ended_at            TIMESTAMPTZ,
    duration_min        INTEGER,
    reason              TEXT,
    comment             TEXT,
    extra               JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE deviations (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_id           TEXT UNIQUE,
    batch_id            BIGINT REFERENCES batches(id) ON DELETE SET NULL,
    shift_id            BIGINT REFERENCES shifts(id) ON DELETE SET NULL,
    reported_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    reported_by         TEXT,
    description         TEXT,
    action_taken        TEXT,
    status              TEXT DEFAULT 'open',
    extra               JSONB NOT NULL DEFAULT '{}'::jsonb
);

-- =============================================================================
-- 4. ÄNDRINGSLOGG (Audit)
-- =============================================================================

CREATE TABLE change_log (
    id                  BIGSERIAL PRIMARY KEY,
    legacy_log_id       BIGINT UNIQUE,
    table_name          TEXT NOT NULL,
    record_id           TEXT NOT NULL,
    action              TEXT NOT NULL,
    old_value           TEXT,
    new_value           TEXT,
    changed_by          TEXT,
    changed_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- =============================================================================
-- 5. INDEX FÖR SNABBA RAPPORTER & FILTER
-- =============================================================================

CREATE INDEX idx_batches_started_at      ON batches(started_at);
CREATE INDEX idx_batches_best_before     ON batches(best_before);
CREATE INDEX idx_batch_controls_batch_id ON batch_controls(batch_id, logged_at);
CREATE INDEX idx_stops_batch_id          ON stops(batch_id);
CREATE INDEX idx_stops_started_at        ON stops(started_at);
CREATE INDEX idx_orders_year_week        ON production_orders(year, week, line);
CREATE INDEX idx_change_log_table_rec    ON change_log(table_name, record_id);

-- =============================================================================
-- 6. REALTIDSTRIGGERS (LISTEN/NOTIFY mot Go + HTMX SSE)
-- =============================================================================

CREATE OR REPLACE FUNCTION notify_batch_event()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_notify(
        'batch_updated',
        json_build_object(
            'table', TG_TABLE_NAME,
            'op', TG_OP,
            'batch_id', COALESCE(NEW.batch_id, OLD.batch_id),
            'row_id', COALESCE(NEW.id, OLD.id)
        )::text
    );
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_batch_controls_notify
AFTER INSERT OR UPDATE OR DELETE ON batch_controls
FOR EACH ROW EXECUTE FUNCTION notify_batch_event();

CREATE TRIGGER trg_stops_notify
AFTER INSERT OR UPDATE OR DELETE ON stops
FOR EACH ROW EXECUTE FUNCTION notify_batch_event();

-- =============================================================================
-- 7. MASKINTELEMETRI (TimescaleDB Hypertable för Node-RED)
-- =============================================================================

CREATE TABLE machine_telemetry (
    time                TIMESTAMPTZ NOT NULL,
    machine_id          TEXT NOT NULL,      -- motsvarar machines.maskin_id
    batch_id            BIGINT,             -- valfri koppling, ingen FK pga hypertable
    metric              TEXT NOT NULL,      -- t.ex. 'brix', 'co2', 'temp', 'cans_per_min'
    value               DOUBLE PRECISION NOT NULL
);

SELECT create_hypertable('machine_telemetry', 'time', if_not_exists => TRUE);
CREATE INDEX idx_telemetry_machine_metric ON machine_telemetry(machine_id, metric, time DESC);
