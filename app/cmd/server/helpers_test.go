package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/internal/format"
	"substrum/internal/production"
)

func TestSafeRedirectPath(t *testing.T) {
	cases := []struct {
		raw, fallback, want string
	}{
		{"/batches?line=B02", "/", "/batches?line=B02"},
		{"  /articles/123  ", "/", "/articles/123"},
		{"//evil.example/phish", "/batches", "/batches"},
		{"https://evil.example", "/batches", "/batches"},
		{"", "/batches", "/batches"},
	}
	for _, tc := range cases {
		if got := safeRedirectPath(tc.raw, tc.fallback); got != tc.want {
			t.Errorf("safeRedirectPath(%q, %q) = %q, want %q", tc.raw, tc.fallback, got, tc.want)
		}
	}
}

func TestSharedFormatAndProductionHelpers(t *testing.T) {
	if got := format.FormatIntSV(12500); got != "12 500" {
		t.Errorf("FormatIntSV(12500) = %q, want 12 500", got)
	}
	if got := format.FormatIntSV(-1234567); got != "-1 234 567" {
		t.Errorf("FormatIntSV(-1234567) = %q, want -1 234 567", got)
	}
	if got := format.FormatSlashDate("2026-12-28"); got != "28 / 12 / 2026" {
		t.Errorf("FormatSlashDate = %q, want 28 / 12 / 2026", got)
	}
	if got := format.TrimFloat(10.50, 2); got != "10.5" {
		t.Errorf("TrimFloat(10.50, 2) = %q, want 10.5", got)
	}
	if got := format.TrimFloat(10.00, 2); got != "10" {
		t.Errorf("TrimFloat(10.00, 2) = %q, want 10", got)
	}
	if got := production.LineLabel("B02"); got != "Aluburk 2" {
		t.Errorf("LineLabel(B02) = %q, want Aluburk 2", got)
	}
	if got := production.ProgressPct(15000, 30000); got != 50 {
		t.Errorf("ProgressPct(15000, 30000) = %d, want 50", got)
	}
	if got := production.ProgressPct(40000, 30000); got != 100 {
		t.Errorf("ProgressPct(40000, 30000) = %d, want 100", got)
	}
}

func TestBuildWeekOptionsAlwaysIncludesCurrent(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, format.StockholmLocation())
	opts := buildWeekOptions(now, 2027, 5, -2, 8)
	found := false
	for _, o := range opts {
		if o.Key == "2027-W05" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected 2027-W05 in week options: %+v", opts)
	}
}

func TestLiveTestRequiresAdmin(t *testing.T) {
	mux := http.NewServeMux()
	registerIngestRoutes(mux, nil, events.NewBroker(), "secret")

	opReq := httptest.NewRequest(http.MethodGet, "/live-test", nil).WithContext(
		auth.WithUser(context.Background(), &auth.User{ID: 2, Name: "Op1", Role: "op1", IsAdmin: false}),
	)
	opRec := httptest.NewRecorder()
	mux.ServeHTTP(opRec, opReq)
	if opRec.Code != http.StatusForbidden {
		t.Fatalf("non-admin /live-test status = %d, want 403", opRec.Code)
	}
}
