package format

import (
	"testing"
	"time"
)

func TestFormatDateAndPtr(t *testing.T) {
	if got := FormatDate(time.Time{}); got != "" {
		t.Fatalf("FormatDate(zero) = %q, want empty", got)
	}
	if got := FormatDatePtr(nil); got != "" {
		t.Fatalf("FormatDatePtr(nil) = %q, want empty", got)
	}
	zero := time.Time{}
	if got := FormatDatePtr(&zero); got != "" {
		t.Fatalf("FormatDatePtr(&zero) = %q, want empty", got)
	}

	d := time.Date(2026, time.December, 27, 0, 0, 0, 0, time.UTC)
	if got := FormatDate(d); got != "27-12-2026" {
		t.Fatalf("FormatDate = %q, want 27-12-2026", got)
	}
	if got := FormatDatePtr(&d); got != "27-12-2026" {
		t.Fatalf("FormatDatePtr = %q, want 27-12-2026", got)
	}
	if got := FormatISOInput(d); got != "2026-12-27" {
		t.Fatalf("FormatISOInput = %q, want 2026-12-27", got)
	}
	if got := FormatISOInput(time.Time{}); got != "" {
		t.Fatalf("FormatISOInput(zero) = %q, want empty", got)
	}
}

func TestFormatDateTimeStockholmConversion(t *testing.T) {
	if got := FormatDateTime(time.Time{}); got != "" {
		t.Fatalf("FormatDateTime(zero) = %q, want empty", got)
	}
	if got := FormatDateTimePtr(nil); got != "" {
		t.Fatalf("FormatDateTimePtr(nil) = %q, want empty", got)
	}

	// Winter time (CET = UTC+1): 23:30 UTC rolls over to 00:30 next day in Stockholm
	winterUTC := time.Date(2026, time.December, 27, 23, 30, 0, 0, time.UTC)
	if got := FormatDateTime(winterUTC); got != "28-12-2026 00:30" {
		t.Fatalf("FormatDateTime(winter UTC) = %q, want 28-12-2026 00:30", got)
	}
	if got := FormatDateTimePtr(&winterUTC); got != "28-12-2026 00:30" {
		t.Fatalf("FormatDateTimePtr(winter UTC) = %q, want 28-12-2026 00:30", got)
	}

	// Summer time (CEST = UTC+2): 12:15 UTC -> 14:15 Stockholm
	summerUTC := time.Date(2026, time.July, 5, 12, 15, 0, 0, time.UTC)
	if got := FormatDateTime(summerUTC); got != "05-07-2026 14:15" {
		t.Fatalf("FormatDateTime(summer UTC) = %q, want 05-07-2026 14:15", got)
	}
}

func TestFormatDateString(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"2026-12-27", "27-12-2026"},
		{"2028-06-22", "22-06-2028"},
		{"27-12-2026", "27-12-2026"},
		{"2026-12-27T23:30:00Z", "28-12-2026"},
		{"2026-12-27T10:15:00+01:00", "27-12-2026"},
		{"2026-12-27 14:05:00", "27-12-2026"},
		{"2026-12-27 14:05", "27-12-2026"},
		{"2026/12/27", "27-12-2026"},
		{"2026.12.27", "27-12-2026"},
		{"ej ett datum", "ej ett datum"},
	}

	for _, tc := range cases {
		if got := FormatDateString(tc.in); got != tc.want {
			t.Errorf("FormatDateString(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatDateTimeString(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"2026-12-26 09:45:00", "26-12-2026 09:45"},
		{"2026-12-26 09:45", "26-12-2026 09:45"},
		{"26-12-2026 09:45", "26-12-2026 09:45"},
		{"26-12-2026 09:45:30", "26-12-2026 09:45"},
		{"2026-12-27T23:30:00Z", "28-12-2026 00:30"},
		{"2026-12-27", "27-12-2026"},
		{"raw-text", "raw-text"},
	}

	for _, tc := range cases {
		if got := FormatDateTimeString(tc.in); got != tc.want {
			t.Errorf("FormatDateTimeString(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
