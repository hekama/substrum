-- =============================================================================
-- 20_staff_roster_refactor.sql
-- Consolidate staff scheduling from 4 tables (staff, staff_teams,
-- staff_schedule, staff_schedule_members) into 3 clean tables:
--   1. staff (with competencies TEXT[])
--   2. shift_templates (replaces staff_teams; stores role->staff_id JSONB slots)
--   3. staff_roster (replaces staff_schedule + staff_schedule_members; supports
--      scheduled slots, pre-planned & day-of absences, and manual overrides)
-- =============================================================================

BEGIN;

-- 1. Seed absence reasons in lookup_options (English snake_case codes + Swedish labels)
INSERT INTO lookup_options (category, code, label, sort_order, is_active) VALUES
    ('absence_reason', 'sick',     'Sjuk',     10, TRUE),
    ('absence_reason', 'vab',      'VAB',      20, TRUE),
    ('absence_reason', 'vacation', 'Semester', 30, TRUE),
    ('absence_reason', 'leave',    'Ledig',    40, TRUE)
ON CONFLICT (category, code) DO NOTHING;

-- 2. Create shift_templates (replaces staff_teams for line templates)
CREATE TABLE IF NOT EXISTS shift_templates (
    code       TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    color      TEXT NOT NULL DEFAULT '#2563eb',
    slots      JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 3. Create staff_roster (replaces staff_schedule + staff_schedule_members)
CREATE TABLE IF NOT EXISTS staff_roster (
    id                 BIGSERIAL PRIMARY KEY,
    work_date          DATE NOT NULL,
    staff_id           BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
    status             TEXT NOT NULL DEFAULT 'scheduled' CHECK (status IN ('scheduled', 'absent')),
    line               TEXT,
    shift_type         TEXT CHECK (shift_type IN ('FM', 'EM', 'DAG')),
    station_role       TEXT CHECK (station_role IN ('p01', 'p02', 'p03', 'p04', 'mixer', 'warehouse')),
    absence_reason     TEXT,
    source_template    TEXT REFERENCES shift_templates(code) ON DELETE SET NULL,
    is_manual_override BOOLEAN NOT NULL DEFAULT FALSE,
    note               TEXT NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (
        (status = 'scheduled' AND line IS NOT NULL AND shift_type IS NOT NULL AND station_role IS NOT NULL AND absence_reason IS NULL)
        OR
        (status = 'absent' AND station_role IS NULL AND absence_reason IS NOT NULL)
    )
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_roster_slot
    ON staff_roster (work_date, line, shift_type, station_role)
    WHERE status = 'scheduled';

CREATE UNIQUE INDEX IF NOT EXISTS idx_roster_person_day
    ON staff_roster (work_date, staff_id);

CREATE INDEX IF NOT EXISTS idx_roster_shift_lookup
    ON staff_roster (work_date, line, shift_type);

-- 4. Real-time LISTEN/NOTIFY triggers on the new tables (reuses notify_schedule_event)
CREATE OR REPLACE FUNCTION notify_schedule_event()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_notify(
        'schedule_updated',
        json_build_object(
            'table', TG_TABLE_NAME,
            'op', TG_OP
        )::text
    );
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_shift_templates_notify ON shift_templates;
CREATE TRIGGER trg_shift_templates_notify
AFTER INSERT OR UPDATE OR DELETE ON shift_templates
FOR EACH ROW EXECUTE FUNCTION notify_schedule_event();

DROP TRIGGER IF EXISTS trg_staff_roster_notify ON staff_roster;
CREATE TRIGGER trg_staff_roster_notify
AFTER INSERT OR UPDATE OR DELETE ON staff_roster
FOR EACH ROW EXECUTE FUNCTION notify_schedule_event();

-- 5. Backfill shift_templates and staff_roster from legacy tables (idempotent)
DO $$
DECLARE
    has_staff_teams          BOOLEAN;
    has_staff_schedule       BOOLEAN;
    has_staff_sched_members  BOOLEAN;
    has_shift_team_col       BOOLEAN;
    has_default_role_col     BOOLEAN;
    comp_data_type           TEXT;
BEGIN
    SELECT EXISTS (
        SELECT 1 FROM information_schema.tables
        WHERE table_schema = 'public' AND table_name = 'staff_teams'
    ) INTO has_staff_teams;

    SELECT EXISTS (
        SELECT 1 FROM information_schema.tables
        WHERE table_schema = 'public' AND table_name = 'staff_schedule'
    ) INTO has_staff_schedule;

    SELECT EXISTS (
        SELECT 1 FROM information_schema.tables
        WHERE table_schema = 'public' AND table_name = 'staff_schedule_members'
    ) INTO has_staff_sched_members;

    SELECT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'staff' AND column_name = 'shift_team'
    ) INTO has_shift_team_col;

    SELECT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'staff' AND column_name = 'default_station_role'
    ) INTO has_default_role_col;

    -- 5a. Migrate line templates from staff_teams (category = 'linje') into shift_templates
    IF has_staff_teams THEN
        IF has_shift_team_col AND has_default_role_col THEN
            INSERT INTO shift_templates (code, name, color, slots, created_at)
            SELECT
                st.code,
                st.name,
                st.color,
                COALESCE(slot_map.slots, '{}'::jsonb),
                st.created_at
            FROM staff_teams st
            LEFT JOIN (
                SELECT
                    team_code,
                    jsonb_object_agg(norm_role, to_jsonb(staff_id)) AS slots
                FROM (
                    SELECT DISTINCT ON (TRIM(s.shift_team), norm_role)
                        TRIM(s.shift_team) AS team_code,
                        norm_role,
                        s.id AS staff_id
                    FROM staff s
                    CROSS JOIN LATERAL (
                        SELECT CASE LOWER(TRIM(COALESCE(s.default_station_role, '')))
                            WHEN 'p01' THEN 'p01'
                            WHEN 'p02' THEN 'p02'
                            WHEN 'p03' THEN 'p03'
                            WHEN 'p04' THEN 'p04'
                            WHEN 'blandare' THEN 'mixer'
                            WHEN 'mixer' THEN 'mixer'
                            WHEN 'truck' THEN 'warehouse'
                            WHEN 'warehouse' THEN 'warehouse'
                            ELSE NULL
                        END AS norm_role
                    ) r
                    WHERE s.shift_team IS NOT NULL
                      AND TRIM(s.shift_team) <> ''
                      AND r.norm_role IS NOT NULL
                    ORDER BY TRIM(s.shift_team), norm_role, s.active DESC, s.id ASC
                ) dedup
                GROUP BY team_code
            ) slot_map ON slot_map.team_code = st.code
            WHERE st.category = 'linje'
            ON CONFLICT (code) DO NOTHING;
        ELSE
            INSERT INTO shift_templates (code, name, color, slots, created_at)
            SELECT st.code, st.name, st.color, '{}'::jsonb, st.created_at
            FROM staff_teams st
            WHERE st.category = 'linje'
            ON CONFLICT (code) DO NOTHING;
        END IF;
    END IF;

    -- 5b. Backfill existing roster rows from staff_schedule_members + staff_schedule + staff
    IF has_staff_schedule AND has_staff_sched_members THEN
        INSERT INTO staff_roster (
            work_date,
            staff_id,
            status,
            line,
            shift_type,
            station_role,
            absence_reason,
            source_template,
            is_manual_override,
            note
        )
        SELECT
            sc.work_date,
            sm.staff_id,
            'scheduled',
            sc.line,
            sc.shift_type,
            r.norm_role,
            NULL,
            t.code,
            FALSE,
            ''
        FROM staff_schedule_members sm
        JOIN staff_schedule sc ON sc.id = sm.schedule_id
        JOIN staff s ON s.id = sm.staff_id
        LEFT JOIN shift_templates t ON t.code = sc.team_code
        CROSS JOIN LATERAL (
            SELECT CASE LOWER(TRIM(COALESCE(
                NULLIF(TRIM(sm.station_role), ''),
                CASE WHEN has_default_role_col THEN NULLIF(TRIM(s.default_station_role), '') ELSE NULL END,
                ''
            )))
                WHEN 'p01' THEN 'p01'
                WHEN 'p02' THEN 'p02'
                WHEN 'p03' THEN 'p03'
                WHEN 'p04' THEN 'p04'
                WHEN 'blandare' THEN 'mixer'
                WHEN 'mixer' THEN 'mixer'
                WHEN 'truck' THEN 'warehouse'
                WHEN 'warehouse' THEN 'warehouse'
                ELSE NULL
            END AS norm_role
        ) r
        WHERE r.norm_role IS NOT NULL
        ORDER BY sc.work_date ASC, sc.line ASC, sc.shift_type ASC, sm.id ASC
        ON CONFLICT DO NOTHING;
    END IF;

    -- 5c. Convert staff.competencies from TEXT to TEXT[] NOT NULL DEFAULT '{}'
    SELECT data_type
      INTO comp_data_type
      FROM information_schema.columns
     WHERE table_schema = 'public'
       AND table_name = 'staff'
       AND column_name = 'competencies';

    IF comp_data_type = 'text' THEN
        ALTER TABLE staff ALTER COLUMN competencies DROP DEFAULT;
        ALTER TABLE staff
            ALTER COLUMN competencies TYPE TEXT[]
            USING CASE
                WHEN TRIM(COALESCE(competencies, '')) = '' THEN '{}'::text[]
                ELSE regexp_split_to_array(TRIM(competencies), '\s*,\s*')
            END;
        ALTER TABLE staff ALTER COLUMN competencies SET DEFAULT '{}'::text[];
        ALTER TABLE staff ALTER COLUMN competencies SET NOT NULL;

        -- Normalize any existing role tokens inside competencies
        UPDATE staff s
        SET competencies = COALESCE(
            (
                SELECT ARRAY(
                    SELECT DISTINCT norm_tok
                    FROM (
                        SELECT CASE LOWER(TRIM(tok))
                            WHEN 'p01' THEN 'p01'
                            WHEN 'p02' THEN 'p02'
                            WHEN 'p03' THEN 'p03'
                            WHEN 'p04' THEN 'p04'
                            WHEN 'blandare' THEN 'mixer'
                            WHEN 'mixer' THEN 'mixer'
                            WHEN 'truck' THEN 'warehouse'
                            WHEN 'warehouse' THEN 'warehouse'
                            ELSE TRIM(tok)
                        END AS norm_tok
                        FROM unnest(s.competencies) AS tok
                        WHERE TRIM(tok) <> ''
                    ) parsed
                    WHERE norm_tok <> ''
                    ORDER BY norm_tok
                )
            ),
            '{}'::text[]
        )
        WHERE cardinality(s.competencies) > 0;
    END IF;

    -- Seed each staff member's normalized default_station_role into staff.competencies
    IF has_default_role_col THEN
        UPDATE staff s
        SET competencies = ARRAY(
            SELECT DISTINCT elem
            FROM unnest(
                s.competencies || ARRAY[
                    CASE LOWER(TRIM(COALESCE(s.default_station_role, '')))
                        WHEN 'p01' THEN 'p01'
                        WHEN 'p02' THEN 'p02'
                        WHEN 'p03' THEN 'p03'
                        WHEN 'p04' THEN 'p04'
                        WHEN 'blandare' THEN 'mixer'
                        WHEN 'mixer' THEN 'mixer'
                        WHEN 'truck' THEN 'warehouse'
                        WHEN 'warehouse' THEN 'warehouse'
                        ELSE NULL
                    END
                ]
            ) AS elem
            WHERE elem IS NOT NULL AND elem <> ''
            ORDER BY elem
        )
        WHERE s.default_station_role IS NOT NULL
          AND TRIM(s.default_station_role) <> '';
    END IF;
END $$;

-- 6. Drop legacy columns on staff and legacy tables
ALTER TABLE staff
    DROP CONSTRAINT IF EXISTS staff_default_station_role_check;

ALTER TABLE staff
    DROP COLUMN IF EXISTS shift_team,
    DROP COLUMN IF EXISTS default_station_role;

DROP TABLE IF EXISTS staff_schedule_members;
DROP TABLE IF EXISTS staff_schedule;
DROP TABLE IF EXISTS staff_teams;
DROP FUNCTION IF EXISTS sync_schedule_member_date();

COMMIT;
