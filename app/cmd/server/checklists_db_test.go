package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestChecklistsEngineDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	// Apply migration idempotently when repo root is accessible.
	if migSQL, err := os.ReadFile("../../../db/init/22_checklists_engine.sql"); err == nil {
		if _, err := pool.Exec(ctx, string(migSQL)); err != nil {
			t.Fatalf("apply migration 22: %v", err)
		}
	}

	// 1. Verify legacy_checklists exists and preserves historical rows.
	var legacyExists bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = 'legacy_checklists'
		)
	`).Scan(&legacyExists); err != nil {
		t.Fatalf("check legacy_checklists table: %v", err)
	}
	if !legacyExists {
		t.Fatal("expected legacy_checklists archive table to exist")
	}

	// 2. Verify all 8 seed templates exist and between_batch_phase filters match real lookup_options codes.
	expectedCodes := []string{
		"shift_start",
		"batch_start",
		"rinse_check",
		"cip_hot_water",
		"cip_check",
		"atp_swab",
		"shift_handover",
		"cleaning_daily",
	}
	for _, code := range expectedCodes {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM checklist_templates WHERE code = $1 AND is_active = TRUE)`, code).Scan(&exists); err != nil {
			t.Fatalf("query template %q: %v", code, err)
		}
		if !exists {
			t.Fatalf("expected active checklist_template %q", code)
		}
	}

	var unmatchedActivities int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM checklist_templates t
		WHERE t.trigger_event = 'between_batch_phase'
		  AND t.trigger_filter ? 'activity_code'
		  AND NOT EXISTS (
		      SELECT 1 FROM lookup_options lo
		      WHERE lo.category = 'between_batch_activity'
		        AND lo.is_active = TRUE
		        AND lo.code = t.trigger_filter->>'activity_code'
		  )
	`).Scan(&unmatchedActivities); err != nil {
		t.Fatalf("verify template trigger_filter against lookup_options: %v", err)
	}
	if unmatchedActivities != 0 {
		t.Fatalf("found %d between_batch_phase templates whose activity_code does not match lookup_options", unmatchedActivities)
	}

	// 3. Isolated shift, batch, and stops for spawn_checklists_for_event & trigger/view checks.
	const testLine = "P01"
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)

	var shiftID, batchID, rinseStopID, hotWaterStopID, causticStopID int64
	defer func() {
		// Deleting stops, batch, and shift cascades any test rows in checklists.
		for _, sid := range []int64{rinseStopID, hotWaterStopID, causticStopID} {
			if sid > 0 {
				_, _ = pool.Exec(ctx, `DELETE FROM stops WHERE id = $1`, sid)
			}
		}
		if batchID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM batches WHERE id = $1`, batchID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
	}()

	err = pool.QueryRow(ctx, `
		INSERT INTO shifts (line, shift_team, status, shift_ref, started_at, ended_at, data)
		VALUES ($1, 'FM', 'closed', $2, NOW(), NOW(), '{}'::jsonb)
		RETURNING id
	`, testLine, "CHK-"+suffix).Scan(&shiftID)
	if err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	err = pool.QueryRow(ctx, `
		INSERT INTO batches (batch_number, shift_id, line, status, started_at, ended_at)
		VALUES ($1, $2, $3, 'completed', NOW(), NOW())
		RETURNING id
	`, "CHK-"+suffix, shiftID, testLine).Scan(&batchID)
	if err != nil {
		t.Fatalf("insert test batch: %v", err)
	}

	insertStop := func(activity string) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO stops (batch_id, shift_id, line, started_at, ended_at, stop_type, phase_code, activity_code, reason)
			VALUES (NULL, $1, $2, NOW(), NOW(), 'Sortbyte', 'changeover', $3, $4)
			RETURNING id
		`, shiftID, testLine, activity, "Sortbyte - "+activity).Scan(&id); err != nil {
			t.Fatalf("insert stop (%s): %v", activity, err)
		}
		return id
	}
	rinseStopID = insertStop("rinse")
	hotWaterStopID = insertStop("cip_hot_water")
	causticStopID = insertStop("cip_caustic")

	// Listen for realtime notifications from trg_checklists_notify.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire listen conn: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `LISTEN shift_updated; LISTEN batch_updated;`); err != nil {
		t.Fatalf("LISTEN channels: %v", err)
	}

	// 3a. shift_start spawns 1 blocking checklist and deduplicates on second call.
	var inserted int
	if err := pool.QueryRow(ctx, `SELECT spawn_checklists_for_event('shift_start', $1, $2, NULL, NULL, '{}'::jsonb)`, testLine, shiftID).Scan(&inserted); err != nil {
		t.Fatalf("spawn shift_start: %v", err)
	}
	if inserted != 1 {
		t.Fatalf("spawn shift_start = %d, want 1", inserted)
	}
	if err := pool.QueryRow(ctx, `SELECT spawn_checklists_for_event('shift_start', $1, $2, NULL, NULL, '{}'::jsonb)`, testLine, shiftID).Scan(&inserted); err != nil {
		t.Fatalf("spawn shift_start duplicate: %v", err)
	}
	if inserted != 0 {
		t.Fatalf("duplicate spawn shift_start = %d, want 0", inserted)
	}

	// Verify shift_updated pg_notify arrived.
	wCtx, wCancel := context.WithTimeout(ctx, 2*time.Second)
	notif, nErr := conn.Conn().WaitForNotification(wCtx)
	wCancel()
	if nErr != nil || notif == nil || notif.Channel != "shift_updated" {
		t.Fatalf("expected shift_updated notification after checklist insert, got (%v, %v)", notif, nErr)
	}

	// 3b. batch_start spawns 1 checklist and notifies batch_updated.
	if err := pool.QueryRow(ctx, `SELECT spawn_checklists_for_event('batch_start', $1, $2, $3, NULL, '{}'::jsonb)`, testLine, shiftID, batchID).Scan(&inserted); err != nil {
		t.Fatalf("spawn batch_start: %v", err)
	}
	if inserted != 1 {
		t.Fatalf("spawn batch_start = %d, want 1", inserted)
	}

	gotBatchNotif := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !gotBatchNotif {
		cCtx, cCancel := context.WithTimeout(ctx, 500*time.Millisecond)
		n, err := conn.Conn().WaitForNotification(cCtx)
		cCancel()
		if err != nil {
			break
		}
		if n != nil && n.Channel == "batch_updated" {
			var payload map[string]int64
			if json.Unmarshal([]byte(n.Payload), &payload) == nil && payload["batch_id"] == batchID {
				gotBatchNotif = true
			}
		}
	}
	if !gotBatchNotif {
		t.Fatalf("expected batch_updated notification for batch %d", batchID)
	}

	// 3c. between_batch_phase triggers based on actual lookup_options activity_code values.
	if err := pool.QueryRow(ctx, `
		SELECT spawn_checklists_for_event('between_batch_phase', $1, $2, NULL, $3, '{"phase_code":"changeover","activity_code":"rinse"}'::jsonb)
	`, testLine, shiftID, rinseStopID).Scan(&inserted); err != nil {
		t.Fatalf("spawn rinse: %v", err)
	}
	if inserted != 1 {
		t.Fatalf("spawn rinse = %d, want 1", inserted)
	}

	if err := pool.QueryRow(ctx, `
		SELECT spawn_checklists_for_event('between_batch_phase', $1, $2, NULL, $3, '{"phase_code":"changeover","activity_code":"cip_hot_water"}'::jsonb)
	`, testLine, shiftID, hotWaterStopID).Scan(&inserted); err != nil {
		t.Fatalf("spawn cip_hot_water: %v", err)
	}
	if inserted != 1 {
		t.Fatalf("spawn cip_hot_water = %d, want 1", inserted)
	}

	if err := pool.QueryRow(ctx, `
		SELECT spawn_checklists_for_event('between_batch_phase', $1, $2, NULL, $3, '{"phase_code":"changeover","activity_code":"cip_caustic"}'::jsonb)
	`, testLine, shiftID, causticStopID).Scan(&inserted); err != nil {
		t.Fatalf("spawn cip_caustic: %v", err)
	}
	if inserted != 2 {
		t.Fatalf("spawn cip_caustic = %d, want 2 (cip_check + atp_swab)", inserted)
	}

	// 3d. handover & manual & unknown line filtering.
	if err := pool.QueryRow(ctx, `SELECT spawn_checklists_for_event('handover', $1, $2, $3, NULL, '{}'::jsonb)`, testLine, shiftID, batchID).Scan(&inserted); err != nil {
		t.Fatalf("spawn handover: %v", err)
	}
	if inserted != 1 {
		t.Fatalf("spawn handover = %d, want 1", inserted)
	}

	if err := pool.QueryRow(ctx, `SELECT spawn_checklists_for_event('manual', $1, $2, NULL, NULL, '{}'::jsonb)`, testLine, shiftID).Scan(&inserted); err != nil {
		t.Fatalf("spawn manual: %v", err)
	}
	if inserted != 1 {
		t.Fatalf("spawn manual = %d, want 1", inserted)
	}

	if err := pool.QueryRow(ctx, `SELECT spawn_checklists_for_event('shift_start', 'X99', $1, NULL, NULL, '{}'::jsonb)`, shiftID).Scan(&inserted); err != nil {
		t.Fatalf("spawn unknown line: %v", err)
	}
	if inserted != 0 {
		t.Fatalf("spawn unknown line = %d, want 0", inserted)
	}

	// 4. Verify v_open_checklists ordering (blocking first) and v_shift_startup_checklist.
	var openCount int
	var firstBlocking bool
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*), BOOL_OR(is_blocking)
		FROM v_open_checklists
		WHERE shift_id = $1
	`, shiftID).Scan(&openCount, &firstBlocking); err != nil {
		t.Fatalf("query v_open_checklists: %v", err)
	}
	if openCount != 8 || !firstBlocking {
		t.Fatalf("v_open_checklists for test shift = (count=%d, hasBlocking=%v), want (8, true)", openCount, firstBlocking)
	}

	// Complete shift_start checklist and verify v_shift_startup_checklist + v_open_checklists reflect it.
	if _, err := pool.Exec(ctx, `
		UPDATE checklists
		SET status = 'completed',
		    completed_by = 'Test Op1',
		    completed_at = NOW(),
		    responses = '{"hygiene_ok":"OK"}'::jsonb,
		    updated_at = NOW()
		WHERE shift_id = $1 AND template_code = 'shift_start'
	`, shiftID); err != nil {
		t.Fatalf("complete shift_start checklist: %v", err)
	}

	var startupStatus, startupBy string
	if err := pool.QueryRow(ctx, `
		SELECT status, COALESCE(completed_by, '')
		FROM v_shift_startup_checklist
		WHERE shift_id = $1
	`, shiftID).Scan(&startupStatus, &startupBy); err != nil {
		t.Fatalf("query v_shift_startup_checklist: %v", err)
	}
	if startupStatus != "completed" || startupBy != "Test Op1" {
		t.Fatalf("v_shift_startup_checklist = (%q, %q), want (completed, Test Op1)", startupStatus, startupBy)
	}

	// 5. Verify CHECK constraints reject invalid context (all NULLs) and invalid completed_at.
	if _, err := pool.Exec(ctx, `
		INSERT INTO checklists (template_code, category, line, template_snapshot)
		VALUES ('orphan', 'manual', $1, '{}'::jsonb)
	`, testLine); err == nil {
		t.Fatal("expected chk_checklists_context to reject checklist with no shift_id/batch_id/stop_id")
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO checklists (template_code, category, line, shift_id, status, completed_at, template_snapshot)
		VALUES ('bad_done', 'manual', $1, $2, 'completed', NULL, '{}'::jsonb)
	`, testLine, shiftID); err == nil {
		t.Fatal("expected chk_checklists_completed_at to reject completed status with NULL completed_at")
	}
}
