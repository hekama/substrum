-- =============================================================================
-- 22_checklists_engine.sql
-- Event-driven checklist engine (checklist_templates + checklists +
-- spawn_checklists_for_event + realtime notify + views + seed templates).
--
-- Bevarar befintlig historik: om den äldre checklists-tabellen från 01_schema.sql
-- finns kvar (identifierad via kolumnen legacy_id) döps den säkert om till
-- legacy_checklists innan den nya checklists-tabellen skapas.
-- Idempotent migrering.
-- =============================================================================

-- 0. Arkivera eventuell befintlig legacy checklists-tabell utan dataförlust
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_schema = 'public'
          AND table_name = 'checklists'
          AND column_name = 'legacy_id'
    ) AND NOT EXISTS (
        SELECT 1
        FROM information_schema.tables
        WHERE table_schema = 'public'
          AND table_name = 'legacy_checklists'
    ) THEN
        ALTER TABLE checklists RENAME TO legacy_checklists;

        IF EXISTS (
            SELECT 1 FROM pg_class c
            JOIN pg_namespace n ON n.oid = c.relnamespace
            WHERE n.nspname = 'public' AND c.relkind = 'S' AND c.relname = 'checklists_id_seq'
        ) THEN
            ALTER SEQUENCE checklists_id_seq RENAME TO legacy_checklists_id_seq;
        END IF;

        IF EXISTS (
            SELECT 1 FROM pg_constraint
            WHERE conrelid = 'legacy_checklists'::regclass AND conname = 'checklists_pkey'
        ) THEN
            ALTER TABLE legacy_checklists RENAME CONSTRAINT checklists_pkey TO legacy_checklists_pkey;
        END IF;

        IF EXISTS (
            SELECT 1 FROM pg_constraint
            WHERE conrelid = 'legacy_checklists'::regclass AND conname = 'checklists_legacy_id_key'
        ) THEN
            ALTER TABLE legacy_checklists RENAME CONSTRAINT checklists_legacy_id_key TO legacy_checklists_legacy_id_key;
        END IF;

        IF EXISTS (
            SELECT 1 FROM pg_constraint
            WHERE conrelid = 'legacy_checklists'::regclass AND conname = 'checklists_shift_id_fkey'
        ) THEN
            ALTER TABLE legacy_checklists RENAME CONSTRAINT checklists_shift_id_fkey TO legacy_checklists_shift_id_fkey;
        END IF;

        IF EXISTS (
            SELECT 1 FROM pg_constraint
            WHERE conrelid = 'legacy_checklists'::regclass AND conname = 'checklists_operator_id_fkey'
        ) THEN
            ALTER TABLE legacy_checklists RENAME CONSTRAINT checklists_operator_id_fkey TO legacy_checklists_operator_id_fkey;
        END IF;
    END IF;
END $$;

-- 1. Mallar för checklistor
CREATE TABLE IF NOT EXISTS checklist_templates (
    id               BIGSERIAL PRIMARY KEY,
    code             TEXT NOT NULL UNIQUE,
    name             TEXT NOT NULL,
    category         TEXT NOT NULL,
    trigger_event    TEXT NOT NULL,
    trigger_filter   JSONB NOT NULL DEFAULT '{}'::jsonb,
    applicable_lines TEXT[] NOT NULL DEFAULT ARRAY['B01','B02','P01'],
    is_blocking      BOOLEAN NOT NULL DEFAULT FALSE,
    requires_sign    BOOLEAN NOT NULL DEFAULT TRUE,
    is_active        BOOLEAN NOT NULL DEFAULT TRUE,
    items            JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT chk_ct_items_array CHECK (jsonb_typeof(items) = 'array'),
    CONSTRAINT chk_ct_trigger_filter_obj CHECK (jsonb_typeof(trigger_filter) = 'object')
);

-- 2. Instanser av checklistor kopplade till händelser i batchlog
CREATE TABLE IF NOT EXISTS checklists (
    id                BIGSERIAL PRIMARY KEY,
    template_id       BIGINT REFERENCES checklist_templates(id) ON DELETE RESTRICT,
    template_code     TEXT NOT NULL,
    category          TEXT NOT NULL,
    line              TEXT NOT NULL,
    shift_id          BIGINT REFERENCES shifts(id) ON DELETE CASCADE,
    batch_id          BIGINT REFERENCES batches(id) ON DELETE CASCADE,
    stop_id           BIGINT REFERENCES stops(id) ON DELETE CASCADE,
    status            TEXT NOT NULL DEFAULT 'open',
    is_blocking       BOOLEAN NOT NULL DEFAULT FALSE,
    template_snapshot JSONB NOT NULL,
    responses         JSONB NOT NULL DEFAULT '{}'::jsonb,
    completed_by      TEXT,
    signature_svg     TEXT,
    comment           TEXT,
    client_id         UUID UNIQUE,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at      TIMESTAMPTZ,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT chk_checklists_status CHECK (status IN ('open', 'completed', 'skipped', 'failed')),
    CONSTRAINT chk_checklists_completed_at CHECK (
        (status = 'open' AND completed_at IS NULL) OR
        (status <> 'open' AND completed_at IS NOT NULL)
    ),
    CONSTRAINT chk_checklists_context CHECK (
        shift_id IS NOT NULL OR batch_id IS NOT NULL OR stop_id IS NOT NULL
    )
);

-- Index
CREATE INDEX IF NOT EXISTS idx_checklists_open_line
    ON checklists (line, is_blocking) WHERE status = 'open';
CREATE INDEX IF NOT EXISTS idx_checklists_shift
    ON checklists (shift_id) WHERE shift_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_checklists_batch
    ON checklists (batch_id) WHERE batch_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_checklists_stop
    ON checklists (stop_id) WHERE stop_id IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uq_checklists_event_dedup
    ON checklists (template_id, COALESCE(shift_id, 0), COALESCE(batch_id, 0), COALESCE(stop_id, 0))
    WHERE template_id IS NOT NULL;

-- 3. Funktion för att skapa checklistor vid händelser i batchlog
CREATE OR REPLACE FUNCTION spawn_checklists_for_event(
    p_event    TEXT,
    p_line     TEXT,
    p_shift_id BIGINT DEFAULT NULL,
    p_batch_id BIGINT DEFAULT NULL,
    p_stop_id  BIGINT DEFAULT NULL,
    p_context  JSONB  DEFAULT '{}'::jsonb
) RETURNS INT AS $$
DECLARE
    v_inserted INT;
BEGIN
    INSERT INTO checklists (
        template_id, template_code, category,
        line, shift_id, batch_id, stop_id,
        is_blocking, template_snapshot
    )
    SELECT
        t.id, t.code, t.category,
        p_line, p_shift_id, p_batch_id, p_stop_id,
        t.is_blocking,
        jsonb_build_object(
            'name', t.name,
            'requires_sign', t.requires_sign,
            'items', t.items
        )
    FROM checklist_templates t
    WHERE t.is_active = TRUE
      AND t.trigger_event = p_event
      AND p_line = ANY(t.applicable_lines)
      AND p_context @> t.trigger_filter
    ON CONFLICT DO NOTHING;

    GET DIAGNOSTICS v_inserted = ROW_COUNT;
    RETURN v_inserted;
END;
$$ LANGUAGE plpgsql;

-- 4. Realtidsnotis via befintliga SSE-kanaler
CREATE OR REPLACE FUNCTION notify_checklist_event() RETURNS TRIGGER AS $$
DECLARE
    v_row checklists;
BEGIN
    v_row := COALESCE(NEW, OLD);
    IF v_row.shift_id IS NOT NULL THEN
        PERFORM pg_notify('shift_updated', json_build_object('shift_id', v_row.shift_id)::text);
    END IF;
    IF v_row.batch_id IS NOT NULL THEN
        PERFORM pg_notify('batch_updated', json_build_object('batch_id', v_row.batch_id)::text);
    END IF;
    RETURN v_row;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_checklists_notify ON checklists;
CREATE TRIGGER trg_checklists_notify
    AFTER INSERT OR UPDATE OR DELETE ON checklists
    FOR EACH ROW EXECUTE FUNCTION notify_checklist_event();

-- 5. Vyer för arbetsyta och bakåtkompatibilitet med A4-rapporter
CREATE OR REPLACE VIEW v_open_checklists AS
SELECT
    c.id, c.template_code, c.category, c.line,
    c.shift_id, c.batch_id, c.stop_id,
    c.status, c.is_blocking,
    c.template_snapshot->>'name' AS title,
    COALESCE((c.template_snapshot->>'requires_sign')::boolean, TRUE) AS requires_sign,
    c.template_snapshot->'items' AS items,
    c.responses,
    c.created_at
FROM checklists c
WHERE c.status = 'open'
ORDER BY c.is_blocking DESC, c.created_at ASC;

CREATE OR REPLACE VIEW v_shift_startup_checklist AS
SELECT
    c.shift_id, c.id AS checklist_id, c.status,
    c.completed_by, c.completed_at, c.responses
FROM checklists c
WHERE c.category = 'shift_start';

-- 6. Seed-mallar (idempotent)
-- Obs: Sköljning & CIP ligger i lookup_options under between_batch_activity
-- (activity_code = 'rinse', 'cip_hot_water', 'cip_caustic'), medan phase_code
-- anger 'changeover', 'startup', 'shutdown'.
INSERT INTO checklist_templates (code, name, category, trigger_event, trigger_filter, is_blocking, requires_sign, items)
VALUES
(
    'shift_start',
    'Uppstartskontroll skift',
    'shift_start',
    'shift_start',
    '{}'::jsonb,
    TRUE,
    TRUE,
    '[
      {"key":"hygiene_ok","label":"Hygien och arbetskläder kontrollerade","type":"ok_nok","required":true},
      {"key":"glass_plastic_ok","label":"Glas- och hårdplastkontroll utan anmärkning","type":"ok_nok","required":true},
      {"key":"brix_calibrated","label":"Brix-mätare kalibrerad","type":"ok_nok","required":true},
      {"key":"date_coder_ok","label":"Datummärkare kontrollerad (datum/batch)","type":"ok_nok","required":true},
      {"key":"safety_guards_ok","label":"Skydd och nödstopp kontrollerade","type":"ok_nok","required":true}
    ]'::jsonb
),
(
    'batch_start',
    'Batchstartskontroll',
    'batch_start',
    'batch_start',
    '{}'::jsonb,
    FALSE,
    TRUE,
    '[
      {"key":"product_sheet_checked","label":"Produktblad och recept genomgånget","type":"ok_nok","required":true},
      {"key":"can_lid_verified","label":"Burk- och locktyp verifierad mot order","type":"ok_nok","required":true},
      {"key":"barcode_verified","label":"Streckkod / EAN på burk och tråg kontrollerad","type":"ok_nok","required":true},
      {"key":"pallet_label_ok","label":"Pallflagga och märkning kontrollerad","type":"ok_nok","required":true}
    ]'::jsonb
),
(
    'rinse_check',
    'Sköljningskontroll (sortbyte)',
    'rinse',
    'between_batch_phase',
    '{"activity_code":"rinse"}'::jsonb,
    TRUE,
    TRUE,
    '[
      {"key":"rinse_water_clear","label":"Sköljvatten klart, lukt- och smakfritt","type":"ok_nok","required":true},
      {"key":"rinse_brix","label":"Brix på sköljvatten","type":"number","unit":"°Bx","min":0,"max":0.2,"required":true},
      {"key":"allergen_cleared","label":"Allergen/smakrester visuellt bortspolade","type":"ok_nok","required":true}
    ]'::jsonb
),
(
    'cip_hot_water',
    'CIP-kontroll (varmvatten)',
    'cip',
    'between_batch_phase',
    '{"activity_code":"cip_hot_water"}'::jsonb,
    TRUE,
    TRUE,
    '[
      {"key":"cip_hw_temp","label":"Returtemperatur varmvatten","type":"number","unit":"°C","min":80,"max":95,"required":true},
      {"key":"cip_hw_duration","label":"Hålltid varmvatten","type":"number","unit":"min","min":15,"max":60,"required":true},
      {"key":"cip_hw_cycle_complete","label":"Varmvatten-CIP godkänd i PLC","type":"ok_nok","required":true}
    ]'::jsonb
),
(
    'cip_check',
    'CIP-kontroll (lut)',
    'cip',
    'between_batch_phase',
    '{"activity_code":"cip_caustic"}'::jsonb,
    TRUE,
    TRUE,
    '[
      {"key":"cip_temp_return","label":"Returtemperatur lutsteg","type":"number","unit":"°C","min":75,"max":85,"required":true},
      {"key":"cip_conductivity","label":"Konduktivitet lutsteg","type":"number","unit":"mS/cm","min":20,"max":45,"required":true},
      {"key":"cip_final_ph","label":"pH på slutsköljvatten (neutralt)","type":"number","unit":"pH","min":6.5,"max":8.0,"required":true},
      {"key":"cip_cycle_complete","label":"Fullständig CIP-cykel godkänd i PLC","type":"ok_nok","required":true}
    ]'::jsonb
),
(
    'atp_swab',
    'ATP-stickprovskontroll',
    'atp',
    'between_batch_phase',
    '{"activity_code":"cip_caustic"}'::jsonb,
    FALSE,
    TRUE,
    '[
      {"key":"atp_filler_valve","label":"ATP fyllarventil","type":"number","unit":"RLU","min":0,"max":30,"required":true},
      {"key":"atp_seamer_chuck","label":"ATP falschuck / lockmatare","type":"number","unit":"RLU","min":0,"max":30,"required":true},
      {"key":"atp_retest_note","label":"Åtgärd vid värde över gräns (om tillämpligt)","type":"text","required":false}
    ]'::jsonb
),
(
    'shift_handover',
    'Skiftöverlämning',
    'handover',
    'handover',
    '{}'::jsonb,
    FALSE,
    TRUE,
    '[
      {"key":"line_status_briefed","label":"Linjestatus och pågående avvikelser genomgångna","type":"ok_nok","required":true},
      {"key":"materials_staged","label":"Burk, lock och förpackningsmaterial framställt","type":"ok_nok","required":true},
      {"key":"handover_note","label":"Övrigt att känna till för nästa skift","type":"text","required":false}
    ]'::jsonb
),
(
    'cleaning_daily',
    'Städning & hygien',
    'cleaning',
    'manual',
    '{}'::jsonb,
    FALSE,
    TRUE,
    '[
      {"key":"floor_drains_clean","label":"Golv och golvbrunnar rengjorda","type":"ok_nok","required":true},
      {"key":"conveyors_rinsed","label":"Transportbanor avspolade","type":"ok_nok","required":true},
      {"key":"waste_emptied","label":"Skrotburk och emballage tömt","type":"ok_nok","required":true}
    ]'::jsonb
)
ON CONFLICT (code) DO NOTHING;
