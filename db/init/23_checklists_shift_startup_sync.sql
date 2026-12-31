-- =============================================================================
-- 23_checklists_shift_startup_sync.sql
-- Synkroniserar seed-mallen 'shift_start' så att dess punkter matchar de 6
-- uppstartskontrollerna i ShiftStartWizard (och därmed mappar 1:1 mot
-- v_shift_startup_checklist för KVA-03-01 och Tappningsrapport).
-- Idempotent migrering.
-- =============================================================================

UPDATE checklist_templates
SET items = '[
      {"key":"cipCheck","label":"CIP genomförd och verifierad","type":"ok_nok","required":true},
      {"key":"desFiller","label":"Tappmaskin klorskummad & sköljd","type":"ok_nok","required":true},
      {"key":"fillLevel","label":"Fyllhöjdskontroll OK","type":"ok_nok","required":true},
      {"key":"dateMarker","label":"Datummärkare kontrollerad","type":"ok_nok","required":true},
      {"key":"rinserType","label":"Rinsertyp rätt inställd","type":"ok_nok","required":true},
      {"key":"refractometer","label":"Brixkalibrering (refraktometer)","type":"ok_nok","required":true}
    ]'::jsonb,
    updated_at = NOW()
WHERE code = 'shift_start'
  AND NOT (items @> '[{"key":"cipCheck"}]'::jsonb);
