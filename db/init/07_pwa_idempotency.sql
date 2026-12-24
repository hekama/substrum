-- 07_pwa_idempotency.sql
-- Idempotens för tillfälligt offline-köade operatörsformulär (batch_controls & stops).

ALTER TABLE batch_controls
    ADD COLUMN IF NOT EXISTS client_id TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS uq_batch_controls_client_id
    ON batch_controls(client_id);

ALTER TABLE stops
    ADD COLUMN IF NOT EXISTS client_id TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS uq_stops_client_id
    ON stops(client_id);
