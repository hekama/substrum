package format

import (
	"strings"
	"sync"
	"time"
)

const (
	// DateLayout is the canonical user-facing date format (DD-MM-YYYY).
	DateLayout = "02-01-2006"
	// DateTimeLayout is the canonical user-facing date+time format (DD-MM-YYYY HH:MM).
	DateTimeLayout = "02-01-2006 15:04"
	// ISOInputLayout is strictly for HTML5 <input type="date" value="..."> attributes.
	ISOInputLayout = "2006-01-02"
)

var (
	stockholmOnce sync.Once
	stockholmLoc  *time.Location
)

func stockholmLocation() *time.Location {
	stockholmOnce.Do(func() {
		loc, err := time.LoadLocation("Europe/Stockholm")
		if err != nil {
			loc = time.FixedZone("CET", 3600)
		}
		stockholmLoc = loc
	})
	return stockholmLoc
}

// FormatDate formats t as DD-MM-YYYY ("02-01-2006").
// Returns "" if t is zero.
func FormatDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(DateLayout)
}

// FormatDatePtr formats *t as DD-MM-YYYY ("02-01-2006").
// Returns "" if t is nil or zero.
func FormatDatePtr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return FormatDate(*t)
}

// FormatDateTime converts t to Europe/Stockholm and formats it as DD-MM-YYYY HH:MM ("02-01-2006 15:04").
// Returns "" if t is zero.
func FormatDateTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(stockholmLocation()).Format(DateTimeLayout)
}

// FormatDateTimePtr converts *t to Europe/Stockholm and formats it as DD-MM-YYYY HH:MM ("02-01-2006 15:04").
// Returns "" if t is nil or zero.
func FormatDateTimePtr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return FormatDateTime(*t)
}

// FormatDateString safely parses ISO ("2006-01-02"), RFC3339, or ISO datetime strings into "02-01-2006".
// Returns "" for blank input, and returns the trimmed original string if already formatted or unparseable.
func FormatDateString(s string) string {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return ""
	}

	// Already DD-MM-YYYY
	if t, err := time.Parse(DateLayout, raw); err == nil {
		return t.Format(DateLayout)
	}

	// RFC3339 / RFC3339Nano timestamps (convert to Europe/Stockholm before taking the date)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.In(stockholmLocation()).Format(DateLayout)
		}
	}

	// ISO date and date+time strings
	for _, layout := range []string{
		ISOInputLayout,
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006/01/02",
		"2006.01.02",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.Format(DateLayout)
		}
	}

	return raw
}

// FormatDateTimeString safely parses RFC3339 or ISO date+time strings into "02-01-2006 15:04".
// If the input is a date-only ISO string ("2006-01-02"), returns "02-01-2006".
// Returns "" for blank input, and returns the trimmed original string if already formatted or unparseable.
func FormatDateTimeString(s string) string {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return ""
	}

	// Already DD-MM-YYYY HH:MM
	if t, err := time.Parse(DateTimeLayout, raw); err == nil {
		return t.Format(DateTimeLayout)
	}
	if t, err := time.Parse("02-01-2006 15:04:05", raw); err == nil {
		return t.Format(DateTimeLayout)
	}

	// RFC3339 / RFC3339Nano timestamps (convert to Europe/Stockholm)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.In(stockholmLocation()).Format(DateTimeLayout)
		}
	}

	// ISO date+time strings (already in local Stockholm wall-clock time)
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.Format(DateTimeLayout)
		}
	}

	// Date-only ISO fallback
	if t, err := time.Parse(ISOInputLayout, raw); err == nil {
		return t.Format(DateLayout)
	}

	return raw
}

// FormatISOInput formats t as YYYY-MM-DD ("2006-01-02") strictly for HTML5 <input type="date" value="...">.
// Returns "" if t is zero.
func FormatISOInput(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(ISOInputLayout)
}
