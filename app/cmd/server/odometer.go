package main

import (
	"fmt"
	"strconv"
)

// OdometerResult captures both internal hardware odometer snapshots and
// operator-facing zero-based / seamless-handover batch totals.
type OdometerResult struct {
	StartCount        *int64 `json:"start_count"`
	EndCount          *int64 `json:"end_count"`
	LatestTotalCans   *int64 `json:"latest_total_cans"`
	DisplayStartCount int64  `json:"display_start_count"`
	PartProduced      *int64 `json:"part_produced"`
	DisplayTotal      *int64 `json:"display_total"`
	Produced          string `json:"produced"`
	Hint              string `json:"hint"`
}

// computeOdometer calculates part_produced and display_total from the batch's
// display_start_count, raw odometer start_count/end_count, and latest total_cans.
//
//   - Closed / handed-over batch (endCount != nil): freezes using endCount - startCount.
//   - Active batch (endCount == nil): tracks live using latest - startCount.
//   - Fallback (missing telemetry or counter reset): leaves PartProduced/DisplayTotal nil
//     and Produced empty with a human-readable Swedish hint (never exposing raw odometer values).
func computeOdometer(displayStartCount int64, startCount, endCount, latest *int64) OdometerResult {
	if displayStartCount < 0 {
		displayStartCount = 0
	}
	res := OdometerResult{
		StartCount:        startCount,
		EndCount:          endCount,
		LatestTotalCans:   latest,
		DisplayStartCount: displayStartCount,
	}

	// Closed / handed-over batch: permanently frozen at end_count
	if endCount != nil {
		if startCount != nil && *endCount >= *startCount {
			part := *endCount - *startCount
			total := displayStartCount + part
			res.PartProduced = &part
			res.DisplayTotal = &total
			res.Produced = strconv.FormatInt(total, 10)
			if displayStartCount > 0 {
				res.Hint = fmt.Sprintf("Låst slutvärde (%d + %d)", displayStartCount, part)
			} else {
				res.Hint = fmt.Sprintf("Låst slutvärde (%d st)", total)
			}
			return res
		}
		res.Hint = "Ingen maskindata låst vid avslut — ange antal manuellt."
		return res
	}

	// Active batch
	if startCount == nil {
		res.Hint = "Inget starträkneverk från maskin — ange antal manuellt."
		return res
	}
	if latest == nil {
		res.Hint = "Ingen aktuell maskindata — ange antal manuellt."
		return res
	}
	if *latest < *startCount {
		res.Hint = "Räkneverket verkar ha nollställts — ange antal manuellt."
		return res
	}

	part := *latest - *startCount
	total := displayStartCount + part
	res.PartProduced = &part
	res.DisplayTotal = &total
	res.Produced = strconv.FormatInt(total, 10)
	if displayStartCount > 0 {
		res.Hint = fmt.Sprintf("Auto från räkneverk (%d + %d)", displayStartCount, part)
	} else {
		res.Hint = fmt.Sprintf("Auto från räkneverk (%d st)", part)
	}
	return res
}

// computeOdometerSuggestion preserves the 2-return helper signature for unit tests
// and zero-based single-part calls.
func computeOdometerSuggestion(startCount, latest *int64) (string, string) {
	res := computeOdometer(0, startCount, nil, latest)
	return res.Produced, res.Hint
}
