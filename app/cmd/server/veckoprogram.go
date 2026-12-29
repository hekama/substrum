package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/format"
	"substrum/internal/production"
	"substrum/views"
)

var veckoprogramWeekdays = [5]string{"Måndag", "Tisdag", "Onsdag", "Torsdag", "Fredag"}

const (
	veckoprogramMonThuFM     = "06:00 - 14:30"
	veckoprogramMonThuEM     = "14:30 - 23:00"
	veckoprogramFriFM        = "06:00 - 12:00"
	veckoprogramFriEM        = "12:00 - 18:00"
	veckoprogramMonThuMin    = 510 // 8.5 hours
	veckoprogramFriMin       = 360 // 6.0 hours
	veckoprogramSlotEpsilon  = 1e-6
)

type veckoprogramOrder struct {
	OrderID           int64
	BancoArt          string
	ArticleName       string
	Amount            int
	Result            int
	OrderStatus       string
	HasActiveBatch    bool
	HasCompletedBatch bool
	BatchesProduced   int
}

func registerVeckoprogramRoutes(mux *http.ServeMux, pool *pgxpool.Pool) {
	// Read-only recalculated weekly schedule view accessible to all users and shop-floor screens.
	mux.HandleFunc("GET /veckoprogram", func(w http.ResponseWriter, r *http.Request) {
		line := resolveVeckoprogramLine(r.URL.Query().Get("line"))
		year, week := resolveISOWeek(r.URL.Query().Get("week"))
		isAdmin := isRequestAdmin(r)

		data, err := loadVeckoprogramData(
			r.Context(), pool, line, year, week, isAdmin,
			strings.TrimSpace(r.URL.Query().Get("msg")),
			strings.TrimSpace(r.URL.Query().Get("err")),
		)
		if err != nil {
			log.Printf("load veckoprogram (%s %04d-W%02d): %v", line, year, week, err)
			http.Error(w, "Databasfel vid laddning av veckoprogram", http.StatusInternalServerError)
			return
		}
		renderComponent(w, r, "veckoprogram page", views.VeckoprogramPage(data))
	})

	// Admin-only: update line speed in settings table and immediately recalculate the weekly schedule.
	mux.Handle("POST /veckoprogram/settings", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}

		line := strings.ToUpper(strings.TrimSpace(r.PostForm.Get("line")))
		if !production.IsValidLine(line) {
			http.Error(w, "Ogiltig linje", http.StatusBadRequest)
			return
		}
		speedUPM, err := parsePositiveFloat(r.PostForm.Get("line_speed_upm"))
		if err != nil {
			http.Error(w, "Ogiltig linjehastighet: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := updateLineSpeedUPM(r.Context(), pool, line, speedUPM, actorName(r, "admin")); err != nil {
			log.Printf("update line speed (%s = %v): %v", line, speedUPM, err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		year, week := resolveISOWeek(r.PostForm.Get("week"))
		weekKey := production.FormatISOWeekKey(year, week)
		flash := fmt.Sprintf("Linjehastighet för %s uppdaterad till %s enh/min", line, formatSpeedLabel(speedUPM))

		if r.Header.Get("HX-Request") == "true" {
			data, err := loadVeckoprogramData(r.Context(), pool, line, year, week, true, flash, "")
			if err != nil {
				log.Printf("reload veckoprogram after speed update: %v", err)
				http.Error(w, "Databasfel vid omräkning", http.StatusInternalServerError)
				return
			}
			renderComponent(w, r, "veckoprogram grid", views.VeckoprogramGrid(data))
			return
		}
		target := fmt.Sprintf("/veckoprogram?week=%s&line=%s&msg=%s",
			url.QueryEscape(weekKey), url.QueryEscape(line), url.QueryEscape(flash))
		http.Redirect(w, r, target, http.StatusSeeOther)
	})))
}

func resolveVeckoprogramLine(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if production.IsValidLine(s) {
		return s
	}
	return production.DefaultLine
}

func isRequestAdmin(r *http.Request) bool {
	u, ok := auth.UserFromContext(r.Context())
	return ok && u.IsAdminUser()
}

func formatSpeedLabel(speed float64) string {
	return strings.ReplaceAll(format.TrimFloat(speed, 1), ".", ",")
}

func formatHoursLabel(minutes float64) string {
	if minutes <= 0 {
		return "0 h"
	}
	hours := math.Round((minutes/60.0)*10.0) / 10.0
	return strings.ReplaceAll(format.TrimFloat(hours, 1), ".", ",") + " h"
}

// buildVeckoprogramDays computes the Monday-Friday rows and DD-MM-YYYY date span for an ISO week.
func buildVeckoprogramDays(year, week int, todayISO string) ([]views.VeckoprogramDayRow, string, string, string) {
	mon := production.MondayOfISOWeek(year, week)
	days := make([]views.VeckoprogramDayRow, 5)
	for i := 0; i < 5; i++ {
		d := mon.AddDate(0, 0, i)
		iso := d.Format(format.ISOInputLayout)
		isFri := i == 4
		fmRange, emRange := veckoprogramMonThuFM, veckoprogramMonThuEM
		capMin := veckoprogramMonThuMin
		if isFri {
			fmRange, emRange = veckoprogramFriFM, veckoprogramFriEM
			capMin = veckoprogramFriMin
		}
		days[i] = views.VeckoprogramDayRow{
			WeekdayName:       veckoprogramWeekdays[i],
			DateISO:           iso,
			DateFormatted:     format.FormatDate(d),
			IsFriday:          isFri,
			IsToday:           iso == todayISO,
			FMTimeRange:       fmRange,
			EMTimeRange:       emRange,
			FMCapacityMinutes: capMin,
			EMCapacityMinutes: capMin,
		}
	}
	fri := mon.AddDate(0, 0, 4)
	span := fmt.Sprintf("%s – %s", format.FormatDate(mon), format.FormatDate(fri))
	return days, span, mon.Format(format.ISOInputLayout), fri.Format(format.ISOInputLayout)
}

// formatScheduleAmountK formats an order quantity in thousands with an acute accent suffix, e.g. 80000 -> "80´", 8600 -> "8,6´".
func formatScheduleAmountK(amount int) string {
	if amount <= 0 {
		return ""
	}
	if amount%1000 == 0 {
		return fmt.Sprintf("%d´", amount/1000)
	}
	rounded := math.Round(float64(amount)/100.0) / 10.0
	num := strings.ReplaceAll(format.TrimFloat(rounded, 1), ".", ",")
	return num + "´"
}

// computeScheduleEntryStatus derives live status ("completed", "active", "planned") and progress percentage.
func computeScheduleEntryStatus(orderStatus string, hasActiveBatch, hasCompletedBatch bool, amount, result, batchesProduced int) (string, int, int) {
	produced := result
	if batchesProduced > produced {
		produced = batchesProduced
	}

	var status string
	if hasActiveBatch {
		status = "active"
	} else {
		switch strings.ToLower(strings.TrimSpace(orderStatus)) {
		case "klar", "utförd", "utford", "completed":
			status = "completed"
		case "pågående":
			status = "active"
		default:
			if hasCompletedBatch && amount > 0 && produced >= amount {
				status = "completed"
			} else {
				status = "planned"
			}
		}
	}

	pct := 0
	if status == "active" && amount > 0 && produced > 0 {
		pct = production.ProgressPct(produced, amount)
	}
	return status, produced, pct
}

func shiftSlotCapacity(days []views.VeckoprogramDayRow, slotIdx int) float64 {
	dayIdx := slotIdx / 2
	if dayIdx < 0 || dayIdx >= len(days) {
		return 0
	}
	if slotIdx%2 == 0 {
		return float64(days[dayIdx].FMCapacityMinutes)
	}
	return float64(days[dayIdx].EMCapacityMinutes)
}

// projectOrdersToVeckoprogram projects a week's ordered planning queue sequentially across
// Monday-Friday FM/EM shifts using the line's nominal speed (units per minute).
// Orders that cross a shift boundary automatically receive a "Forts." continuation entry
// in subsequent shift slots; anything exceeding Friday EM is returned in overflow.
func projectOrdersToVeckoprogram(
	days []views.VeckoprogramDayRow,
	line string,
	orders []veckoprogramOrder,
	speedUPM float64,
) ([]views.VeckoprogramDayRow, []views.VeckoprogramEntry, float64) {
	if speedUPM <= 0 {
		speedUPM = defaultLineSpeedUPM(line)
	}

	totalSlots := len(days) * 2
	slotUsed := make([]float64, totalSlots)
	slotIdx := 0
	slotRem := shiftSlotCapacity(days, 0)

	var overflow []views.VeckoprogramEntry
	var totalMinutes float64

	for _, o := range orders {
		status, produced, pct := computeScheduleEntryStatus(
			o.OrderStatus, o.HasActiveBatch, o.HasCompletedBatch, o.Amount, o.Result, o.BatchesProduced,
		)
		amountK := formatScheduleAmountK(o.Amount)

		durationMin := 0.0
		if o.Amount > 0 {
			durationMin = float64(o.Amount) / speedUPM
			totalMinutes += durationMin
		}

		// Advance past an exhausted shift before placing the next order.
		if slotIdx < totalSlots && slotRem <= veckoprogramSlotEpsilon {
			slotIdx++
			if slotIdx < totalSlots {
				slotRem = shiftSlotCapacity(days, slotIdx)
			}
		}

		// Zero-amount orders still appear in the current slot (or overflow if week is full).
		if durationMin <= veckoprogramSlotEpsilon {
			entry := views.VeckoprogramEntry{
				OrderID:        o.OrderID,
				Line:           line,
				IsContinuation: false,
				BancoArt:       o.BancoArt,
				ArticleName:    o.ArticleName,
				Amount:         o.Amount,
				AmountKLabel:   amountK,
				Status:         status,
				ProgressPct:    pct,
				Produced:       produced,
			}
			if slotIdx >= totalSlots {
				overflow = append(overflow, entry)
				continue
			}
			dayIdx := slotIdx / 2
			entry.PlannedDateISO = days[dayIdx].DateISO
			if slotIdx%2 == 0 {
				entry.ShiftCode = "FM"
				days[dayIdx].FMEntries = append(days[dayIdx].FMEntries, entry)
			} else {
				entry.ShiftCode = "EM"
				days[dayIdx].EMEntries = append(days[dayIdx].EMEntries, entry)
			}
			continue
		}

		remaining := durationMin
		started := false
		for remaining > veckoprogramSlotEpsilon {
			if slotIdx >= totalSlots {
				overEntry := views.VeckoprogramEntry{
					OrderID:          o.OrderID,
					Line:             line,
					IsContinuation:   started,
					BancoArt:         o.BancoArt,
					ArticleName:      o.ArticleName,
					Amount:           o.Amount,
					Status:           status,
					ProgressPct:      pct,
					Produced:         produced,
					EstimatedMinutes: int(math.Round(remaining)),
				}
				if !started {
					overEntry.AmountKLabel = amountK
				}
				overflow = append(overflow, overEntry)
				break
			}

			alloc := math.Min(remaining, slotRem)
			dayIdx := slotIdx / 2
			shiftCode := "FM"
			if slotIdx%2 == 1 {
				shiftCode = "EM"
			}
			entry := views.VeckoprogramEntry{
				OrderID:          o.OrderID,
				Line:             line,
				PlannedDateISO:   days[dayIdx].DateISO,
				ShiftCode:        shiftCode,
				IsContinuation:   started,
				BancoArt:         o.BancoArt,
				ArticleName:      o.ArticleName,
				Amount:           o.Amount,
				Status:           status,
				ProgressPct:      pct,
				Produced:         produced,
				EstimatedMinutes: int(math.Round(alloc)),
			}
			if !started {
				entry.AmountKLabel = amountK
			}

			if slotIdx%2 == 0 {
				days[dayIdx].FMEntries = append(days[dayIdx].FMEntries, entry)
			} else {
				days[dayIdx].EMEntries = append(days[dayIdx].EMEntries, entry)
			}

			slotUsed[slotIdx] += alloc
			remaining -= alloc
			slotRem -= alloc
			started = true

			if slotRem <= veckoprogramSlotEpsilon {
				slotIdx++
				if slotIdx < totalSlots {
					slotRem = shiftSlotCapacity(days, slotIdx)
				}
			}
		}
	}

	for i := range days {
		days[i].FMUsedMinutes = int(math.Round(slotUsed[i*2]))
		days[i].EMUsedMinutes = int(math.Round(slotUsed[i*2+1]))
	}

	return days, overflow, totalMinutes
}

func loadVeckoprogramData(ctx context.Context, pool dbQuerier, line string, year, week int, isAdmin bool, flash, errMsg string) (views.VeckoprogramPageData, error) {
	now := swedishNow()
	todayISO := now.Format(format.ISOInputLayout)
	nowY, nowW := now.ISOWeek()

	days, dateSpan, _, _ := buildVeckoprogramDays(year, week, todayISO)

	speedUPM, err := getLineSpeedUPM(ctx, pool, line)
	if err != nil {
		return views.VeckoprogramPageData{}, err
	}

	const ordersSQL = `
		SELECT
			po.id,
			COALESCE(NULLIF(TRIM(po.banco_art), ''), COALESCE(a.banco_art, '')) AS banco_art,
			COALESCE(NULLIF(TRIM(a.name), ''), NULLIF(TRIM(po.name), ''), '') AS article_name,
			po.amount,
			po.result,
			po.status,
			EXISTS (
				SELECT 1 FROM batches b
				WHERE b.order_id = po.id AND b.status = 'active'
			) AS has_active_batch,
			EXISTS (
				SELECT 1 FROM batches b
				WHERE b.order_id = po.id AND b.status IN ('completed', 'archived')
			) AS has_completed_batch,
			COALESCE((
				SELECT SUM(b.produced_units) FROM batches b
				WHERE b.order_id = po.id AND b.status IN ('active', 'completed', 'archived')
			), 0) AS batches_produced
		FROM production_orders po
		LEFT JOIN articles a ON (
			(po.article_id IS NOT NULL AND a.id = po.article_id)
			OR (po.article_id IS NULL AND a.banco_art = po.banco_art)
		)
		WHERE po.line = $1
		  AND po.year = $2
		  AND po.week = $3
		  AND lower(po.status) <> 'raderad'
		ORDER BY po.sort_order ASC, po.id ASC
	`

	rows, err := pool.Query(ctx, ordersSQL, line, year, week)
	if err != nil {
		return views.VeckoprogramPageData{}, fmt.Errorf("query planning orders for veckoprogram: %w", err)
	}
	defer rows.Close()

	var orders []veckoprogramOrder
	totalUnits := 0
	for rows.Next() {
		var o veckoprogramOrder
		if err := rows.Scan(
			&o.OrderID,
			&o.BancoArt,
			&o.ArticleName,
			&o.Amount,
			&o.Result,
			&o.OrderStatus,
			&o.HasActiveBatch,
			&o.HasCompletedBatch,
			&o.BatchesProduced,
		); err != nil {
			return views.VeckoprogramPageData{}, fmt.Errorf("scan planning order for veckoprogram: %w", err)
		}
		if o.Amount > 0 {
			totalUnits += o.Amount
		}
		orders = append(orders, o)
	}
	if err := rows.Err(); err != nil {
		return views.VeckoprogramPageData{}, fmt.Errorf("iterate planning orders: %w", err)
	}

	days, overflow, totalMinutes := projectOrdersToVeckoprogram(days, line, orders, speedUPM)

	py, pw := production.ShiftWeek(year, week, -1)
	ny, nw := production.ShiftWeek(year, week, 1)
	weekKey := production.FormatISOWeekKey(year, week)
	docURL := fmt.Sprintf("/documents/veckoprogram?week=%s&line=%s&speed=%s",
		url.QueryEscape(weekKey), url.QueryEscape(line), url.QueryEscape(format.TrimFloat(speedUPM, 1)))

	return views.VeckoprogramPageData{
		SelectedLine:    line,
		Lines:           production.ValidLines,
		Year:            year,
		Week:            week,
		WeekKey:         weekKey,
		PrevWeekKey:     production.FormatISOWeekKey(py, pw),
		CurrentWeekKey:  production.FormatISOWeekKey(nowY, nowW),
		NextWeekKey:     production.FormatISOWeekKey(ny, nw),
		DateSpan:        dateSpan,
		DocURL:          docURL,
		LineSpeedUPM:    speedUPM,
		LineSpeedLabel:  formatSpeedLabel(speedUPM),
		TotalOrders:     len(orders),
		TotalUnits:      totalUnits,
		TotalHoursLabel: formatHoursLabel(totalMinutes),
		Days:            days,
		OverflowEntries: overflow,
		IsAdmin:         isAdmin,
		FlashMessage:    flash,
		ErrorMessage:    errMsg,
	}, nil
}

type veckoprogramDocSlot struct {
	FMHeading string
	EMHeading string
	FMEntry   *views.VeckoprogramEntry
	EMEntry   *views.VeckoprogramEntry
	IsLast    bool
}

type veckoprogramDocDay struct {
	WeekdayName   string
	DateFormatted string
	Rows          []veckoprogramDocSlot
}

type veckoprogramDocumentData struct {
	Week              int
	DateSpan          string
	SelectedLine      string
	LineLabel         string
	LineShortLabel    string
	LineCategoryLabel string
	LineSpeedLabel    string
	Days              []veckoprogramDocDay
	OverflowEntries   []views.VeckoprogramEntry
}

func veckoprogramLineMeta(line string) (shortLabel, categoryLabel string) {
	switch strings.ToUpper(strings.TrimSpace(line)) {
	case "B01":
		return "BL 1", "Burk"
	case "B02":
		return "BL 2", "Burk"
	case "P01":
		return "PET 1", "PET"
	default:
		return strings.ToUpper(strings.TrimSpace(line)), "Burk"
	}
}

// buildVeckoprogramDocumentData maps the recalculated Mon-Fri schedule into the ruled
// A4 portrait paper-mirror rows matching the printed Preliminärt Veckoprogram sheet.
func buildVeckoprogramDocumentData(data views.VeckoprogramPageData) veckoprogramDocumentData {
	shortLabel, catLabel := veckoprogramLineMeta(data.SelectedLine)

	docDays := make([]veckoprogramDocDay, 0, len(data.Days))
	for i, d := range data.Days {
		defaultRows := 8
		if d.IsFriday {
			defaultRows = 7
		}

		maxEntries := len(d.FMEntries)
		if len(d.EMEntries) > maxEntries {
			maxEntries = len(d.EMEntries)
		}

		hasHeaderRow := i == 0 || d.IsFriday
		minNeeded := maxEntries
		if hasHeaderRow {
			minNeeded = maxEntries + 1
		}
		rowCount := defaultRows
		if minNeeded > rowCount {
			rowCount = minNeeded
		}

		// Leave a clean breathing-room row above entries (like the paper sheet) when entries fit comfortably.
		startRow := 0
		if hasHeaderRow {
			startRow = 1
			if rowCount-1-maxEntries >= 2 {
				startRow = 2
			}
		} else if rowCount-maxEntries >= 2 {
			startRow = 1
		}

		slots := make([]veckoprogramDocSlot, rowCount)
		if i == 0 {
			slots[0].FMHeading = shortLabel
			slots[0].EMHeading = shortLabel
		} else if d.IsFriday {
			slots[0].FMHeading = d.FMTimeRange
			slots[0].EMHeading = d.EMTimeRange
		}

		for j := range d.FMEntries {
			e := d.FMEntries[j]
			slots[startRow+j].FMEntry = &e
		}
		for j := range d.EMEntries {
			e := d.EMEntries[j]
			slots[startRow+j].EMEntry = &e
		}
		slots[rowCount-1].IsLast = true

		docDays = append(docDays, veckoprogramDocDay{
			WeekdayName:   d.WeekdayName,
			DateFormatted: d.DateFormatted,
			Rows:          slots,
		})
	}

	return veckoprogramDocumentData{
		Week:              data.Week,
		DateSpan:          data.DateSpan,
		SelectedLine:      data.SelectedLine,
		LineLabel:         production.LineLabel(data.SelectedLine),
		LineShortLabel:    shortLabel,
		LineCategoryLabel: catLabel,
		LineSpeedLabel:    data.LineSpeedLabel,
		Days:              docDays,
		OverflowEntries:   data.OverflowEntries,
	}
}
