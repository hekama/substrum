package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

func TestParsePlanningAmount(t *testing.T) {
	if got, err := parsePlanningAmount("30 000"); err != nil || got != 30000 {
		t.Fatalf("parsePlanningAmount('30 000') = (%d, %v), want (30000, nil)", got, err)
	}
	for _, bad := range []string{"", "0", "-500", "abc"} {
		if _, err := parsePlanningAmount(bad); err == nil {
			t.Errorf("expected error for amount %q, got nil", bad)
		}
	}
}

func TestOrdersEventsSSEHandler(t *testing.T) {
	hub := events.NewHub()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /planning/events", makeOrdersEventsHandler(hub, time.Hour))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/planning/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	line, _ := reader.ReadString('\n')
	if !strings.HasPrefix(line, ": connected") {
		t.Fatalf("initial SSE line = %q", line)
	}
	_, _ = reader.ReadString('\n')

	hub.PublishOrders()
	evLine, _ := reader.ReadString('\n')
	dataLine, _ := reader.ReadString('\n')
	if strings.TrimSpace(evLine) != "event: orders-updated" || strings.TrimSpace(dataLine) != "data: refresh" {
		t.Fatalf("unexpected SSE lines: %q / %q", evLine, dataLine)
	}
}

func TestPlanningViewsRender(t *testing.T) {
	pageData := views.PlanningPageData{
		SelectedLine: "B02",
		WeekKey:      "2026-W52",
		PrevWeekKey:  "2026-W51",
		NextWeekKey:  "2026-W53",
		WeekOptions:  []views.WeekOption{{Key: "2026-W52", Label: "2026 – Vecka 52"}},
		CurrentYear:  2026,
		CurrentWeek:  52,
		Lines: []views.PlanningLineTab{
			{Line: "B01", Label: "Aluburk 1", QueuedCount: 0},
			{Line: "B02", Label: "Aluburk 2", QueuedCount: 3, HasActive: true},
			{Line: "P01", Label: "PET 1", QueuedCount: 0},
		},
		ActiveOrders: []views.PlanningOrderCard{
			{ID: 10, BancoArt: "13899", Name: "Candy Cola", Amount: 30000, Status: "Pågående", LidType: "Silver"},
		},
		PlannedOrders: []views.PlanningOrderCard{
			{ID: 11, BancoArt: "29619", Name: "Clean Lemon Lime", Amount: 30000, Status: "Planerad", LidType: "Svart", Comment: "Körs efter lunch"},
			{ID: 12, BancoArt: "29620", Name: "Clean Strawberry", Amount: 45000, Status: "Planerad", LidType: "Svart"},
		},
		TotalPlannedUnits: 105000,
	}

	var buf bytes.Buffer
	if err := views.PlanningPage(pageData).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render PlanningPage: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`/static/js/sortable.min.js`,
		`sse-connect="/planning/events"`,
		`id="planned-orders-sortable"`,
		`Pågående i Batchlogg (låst överst)`,
		`drag-handle`,
		`data-order-id="11"`,
		`Lägg till artikel i B02-kön`,
		`hx-get="/planning/add-modal?line=B02&amp;week=2026-W52"`,
		`Körs efter lunch`,
		`Lockbyte`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("PlanningPage HTML missing %q", want)
		}
	}

	// Verify "+ Lägg till artikel" sits AFTER the sortable container (never draggable)
	sortableIdx := strings.Index(html, `id="planned-orders-sortable"`)
	addBtnIdx := strings.Index(html, `hx-get="/planning/add-modal?line=B02&amp;week=2026-W52"`)
	if sortableIdx < 0 || addBtnIdx <= sortableIdx {
		t.Fatalf("expected add-modal button after sortable container (sortable=%d, addBtn=%d)", sortableIdx, addBtnIdx)
	}

	// Add modal renders searchable/scrollable article bank
	var addBuf bytes.Buffer
	if err := views.PlanningAddOrderModal(views.PlanningAddModalData{
		Line:    "B02",
		WeekKey: "2026-W52",
		Articles: []views.PlanningArticleOption{
			{ID: 1, BancoArt: "13899", Name: "Candy Cola", Brand: "Rühl", ProductType: "ALU", Compatible: true},
		},
	}).Render(context.Background(), &addBuf); err != nil {
		t.Fatalf("render PlanningAddOrderModal: %v", err)
	}
	for _, want := range []string{`hx-post="/planning/orders"`, `Candy Cola`, `name="amount"`, `name="comment"`} {
		if !strings.Contains(addBuf.String(), want) {
			t.Errorf("PlanningAddOrderModal missing %q", want)
		}
	}
}

// TestPlanningCRUDReorderAndBatchloggDBIntegration verifies:
// 1. Adding planned orders with quantity and optional comment
// 2. Atomic reordering via POST /planning/reorder
// 3. Batchlogg's queryQueuedOrdersForLine picking up the top planned order in the new sequence
// 4. Active ('Pågående') orders stay locked at the top and cannot be deleted
func TestPlanningCRUDReorderAndBatchloggDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set; skipping DB integration test")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect pg: %v", err)
	}
	defer pool.Close()

	// Use an isolated future ISO week so we never touch real live week orders
	const testLine = "B01"
	const testYear = 2099
	const testWeek = 30
	weekKey := production.FormatISOWeekKey(testYear, testWeek)

	// Pick 3 real active articles from DB
	rows, err := pool.Query(ctx, `SELECT banco_art FROM articles WHERE active = TRUE ORDER BY banco_art ASC LIMIT 3`)
	if err != nil {
		t.Fatalf("query sample articles: %v", err)
	}
	var arts []string
	for rows.Next() {
		var ba string
		if err := rows.Scan(&ba); err == nil {
			arts = append(arts, ba)
		}
	}
	rows.Close()
	if len(arts) < 3 {
		t.Skip("need at least 3 articles in DB for integration test")
	}

	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM production_orders WHERE line = $1 AND year = $2 AND week = $3`, testLine, testYear, testWeek)
	}
	cleanup()
	defer cleanup()

	// 1. Create 3 planned orders with quantity & optional comment
	idA, err := createPlannedOrder(ctx, pool, testLine, testYear, testWeek, arts[0], 15000, "Första ordern")
	if err != nil {
		t.Fatalf("createPlannedOrder A: %v", err)
	}
	idB, err := createPlannedOrder(ctx, pool, testLine, testYear, testWeek, arts[1], 30000, "")
	if err != nil {
		t.Fatalf("createPlannedOrder B: %v", err)
	}
	idC, err := createPlannedOrder(ctx, pool, testLine, testYear, testWeek, arts[2], 45000, "Prioriterad")
	if err != nil {
		t.Fatalf("createPlannedOrder C: %v", err)
	}

	// Verify initial sequence in Batchlogg (A must be #1)
	now := production.MondayOfISOWeek(testYear, testWeek)
	initialQueue, err := queryQueuedOrdersForLine(ctx, pool, testLine, testYear, testWeek, now)
	if err != nil {
		t.Fatalf("queryQueuedOrdersForLine initial: %v", err)
	}
	if len(initialQueue) != 3 || initialQueue[0].ID != idA || initialQueue[0].Comment != "Första ordern" {
		t.Fatalf("unexpected initial Batchlogg queue: %+v", initialQueue)
	}

	// 2. Reorder atomically via POST /planning/reorder -> [C, A, B]
	hub := events.NewHub()
	mux := http.NewServeMux()
	registerPlanningRoutes(mux, pool, hub)

	bodyBytes, _ := json.Marshal(map[string]any{
		"line":      testLine,
		"week":      weekKey,
		"order_ids": []int64{idC, idA, idB},
	})
	req := httptest.NewRequest(http.MethodPost, "/planning/reorder", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /planning/reorder status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 3. Verify Batchlogg IMMEDIATELY picks up Order C as top planned order in new sequence
	reorderedQueue, err := queryQueuedOrdersForLine(ctx, pool, testLine, testYear, testWeek, now)
	if err != nil {
		t.Fatalf("queryQueuedOrdersForLine reordered: %v", err)
	}
	if len(reorderedQueue) != 3 || reorderedQueue[0].ID != idC || reorderedQueue[1].ID != idA || reorderedQueue[2].ID != idB {
		t.Fatalf("Batchlogg queue did not reflect reorder [C,A,B]: got [%d, %d, %d]",
			reorderedQueue[0].ID, reorderedQueue[1].ID, reorderedQueue[2].ID)
	}

	// 4. Mark Order A as 'Pågående' -> must stay locked at top after reorder [B, C] and reject deletion
	if _, err := pool.Exec(ctx, `UPDATE production_orders SET status = 'Pågående' WHERE id = $1`, idA); err != nil {
		t.Fatalf("mark active: %v", err)
	}
	if err := reorderPlannedOrders(ctx, pool, testLine, testYear, testWeek, []int64{idB, idC}); err != nil {
		t.Fatalf("reorder with active order: %v", err)
	}
	pageData, err := loadPlanningPageData(ctx, pool, testLine, weekKey, false, "", "")
	if err != nil {
		t.Fatalf("loadPlanningPageData: %v", err)
	}
	if len(pageData.ActiveOrders) != 1 || pageData.ActiveOrders[0].ID != idA {
		t.Fatalf("expected active order A locked at top, got %+v", pageData.ActiveOrders)
	}
	if len(pageData.PlannedOrders) != 2 || pageData.PlannedOrders[0].ID != idB || pageData.PlannedOrders[1].ID != idC {
		t.Fatalf("expected planned order [B, C], got %+v", pageData.PlannedOrders)
	}
	if _, _, _, err := deletePlannedOrder(ctx, pool, idA); err == nil {
		t.Fatal("expected error deleting Pågående order, got nil")
	}

	// 5. Update Order C and delete Order B
	if _, _, _, err := updatePlannedOrder(ctx, pool, idC, 50000, "Uppdaterad"); err != nil {
		t.Fatalf("updatePlannedOrder C: %v", err)
	}
	if _, _, _, err := deletePlannedOrder(ctx, pool, idB); err != nil {
		t.Fatalf("deletePlannedOrder B: %v", err)
	}
	updatedC, err := queryPlanningOrderByID(ctx, pool, idC)
	if err != nil || updatedC.Amount != 50000 || updatedC.Comment != "Uppdaterad" {
		t.Fatalf("unexpected updated Order C: %+v (err=%v)", updatedC, err)
	}
}
