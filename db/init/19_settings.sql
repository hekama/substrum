-- =============================================================================
-- 19_settings.sql
-- Generic application settings table for line speeds and future configuration.
-- =============================================================================

CREATE TABLE IF NOT EXISTS settings (
    key         TEXT PRIMARY KEY,
    category    TEXT NOT NULL DEFAULT 'general',
    label       TEXT NOT NULL DEFAULT '',
    value       TEXT NOT NULL,
    value_type  TEXT NOT NULL DEFAULT 'text' CHECK (value_type IN ('text', 'integer', 'number', 'boolean', 'json')),
    unit        TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    updated_by  TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_settings_category
    ON settings (category, key);

-- Seed nominal line speeds (units per minute) for production lines
INSERT INTO settings (key, category, label, value, value_type, unit, description) VALUES
    ('line_speed_B01', 'line_speed', 'Linjehastighet Aluburk 1 (B01)', '300', 'number', 'enh/min', 'Nominell produktionshastighet för linje B01 i enheter per minut'),
    ('line_speed_B02', 'line_speed', 'Linjehastighet Aluburk 2 (B02)', '420', 'number', 'enh/min', 'Nominell produktionshastighet för linje B02 i enheter per minut'),
    ('line_speed_P01', 'line_speed', 'Linjehastighet PET 1 (P01)',     '200', 'number', 'enh/min', 'Nominell produktionshastighet för linje P01 i enheter per minut')
ON CONFLICT (key) DO NOTHING;
