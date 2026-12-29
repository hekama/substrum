package format

import (
	"fmt"
	"strconv"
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

// StockholmLocation returns the cached Europe/Stockholm timezone location.
func StockholmLocation() *time.Location {
	return stockholmLocation()
}

// StockholmNow returns the current time in Europe/Stockholm.
func StockholmNow() time.Time {
	return time.Now().In(stockholmLocation())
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

// ValOrDash returns "–" when v is blank, otherwise returns v as-is.
func ValOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "–"
	}
	return v
}

// FormatIntSV formats an integer with Swedish space thousand separators (e.g. 12500 -> "12 500").
func FormatIntSV(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var out []byte
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	rem := len(s) % 3
	if rem > 0 {
		out = append(out, s[:rem]...)
	}
	for i := rem; i < len(s); i += 3 {
		if len(out) > 0 {
			out = append(out, ' ')
		}
		out = append(out, s[i:i+3]...)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// FormatSlashDate formats an ISO date prefix ("YYYY-MM-DD...") as "DD / MM / YYYY".
func FormatSlashDate(iso string) string {
	s := strings.TrimSpace(iso)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return fmt.Sprintf("%s / %s / %s", s[8:10], s[5:7], s[0:4])
	}
	return ValOrDash(s)
}

// TrimFloat formats f with up to decimals fractional digits, stripping trailing zeros and decimal point.
func TrimFloat(f float64, decimals int) string {
	return TrimNumericZeros(strconv.FormatFloat(f, 'f', decimals, 64))
}

// TrimNumericZeros strips trailing fractional zeros (and trailing dot) from a numeric string.
func TrimNumericZeros(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	return strings.TrimRight(s, ".")
}
