package gemini

import (
	"strings"
	"time"
	"unicode"

	"substrum/internal/format"
)

const (
	StatusMatch    = "match"
	StatusMismatch = "mismatch"
	StatusMissing  = "missing"
)

// BatchExpected holds the database values of a batch/article to verify a pallet flag against.
type BatchExpected struct {
	BatchNumber   string
	ArticleNumber string
	ProductName   string
	BestBefore    string
	GTIN          string
	GTINDfp       string
	GTINPallet    string
}

// FieldComparison represents a single row in the side-by-side pallet flag verification table.
type FieldComparison struct {
	Field     string
	Extracted string
	Expected  string
	Status    string // "match", "mismatch", or "missing"
}

// VerificationResult summarizes the comparison between extracted pallet flag fields and the DB batch.
type VerificationResult struct {
	AllMatched  bool
	HasMismatch bool
	HasMissing  bool
	Fields      []FieldComparison
}

// NormalizeCode strips whitespace, hyphens, underscores, slashes, and dots and uppercases the result.
// Example: "27883 26 12 2026" -> "2788326122026".
func NormalizeCode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToUpper(r))
		}
	}
	return b.String()
}

// NormalizeDigits extracts only ASCII digits (used for GTIN/EAN and SSCC),
// stripping common leading GS1 Application Identifier prefixes like "(01)", "(02)", "(00)".
func NormalizeDigits(s string) string {
	trimmed := strings.TrimSpace(s)
	for _, prefix := range []string{"(01)", "(02)", "(00)"} {
		if strings.HasPrefix(trimmed, prefix) {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
			break
		}
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeDate parses common ISO, European/Swedish, and GS1 (YYMMDD) date formats into YYYY-MM-DD.
// Returns "" if the input cannot be parsed as a valid date.
func NormalizeDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Trim trailing timestamp if present (e.g., "2027-12-26T00:00:00Z")
	if len(s) >= 10 && (s[10-1] >= '0' && s[10-1] <= '9') && len(s) > 10 && (s[10] == 'T' || s[10] == ' ') {
		s = s[:10]
	}

	layouts := []string{
		"2006-01-02",
		"2006/01/02",
		"2006.01.02",
		"02.01.2006",
		"02/01/2006",
		"02-01-2006",
		"20060102",
		"060102",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02")
		}
	}
	return ""
}

// VerifyPalletFlag compares extracted pallet flag data against a DB batch record.
func VerifyPalletFlag(extracted PalletFlagData, expected BatchExpected) VerificationResult {
	var fields []FieldComparison

	// 1. Batchnummer
	fields = append(fields, compareNormalizedCode("Batchnummer", derefStr(extracted.BatchNumber), expected.BatchNumber))

	// 2. Artikelnummer
	fields = append(fields, compareNormalizedCode("Artikelnummer", derefStr(extracted.ArticleNumber), expected.ArticleNumber))

	// 3. Bäst före
	fields = append(fields, compareDate("Bäst före", derefStr(extracted.BestBeforeDate), expected.BestBefore))

	// 4. GTIN (included when at least one GTIN exists in DB or on the pallet flag)
	gtinRow, includeGTIN := compareGTIN(derefStr(extracted.GTIN), expected.GTINPallet, expected.GTINDfp, expected.GTIN)
	if includeGTIN {
		fields = append(fields, gtinRow)
	}

	hasMismatch := false
	hasMissing := false
	matchedCount := 0
	for _, f := range fields {
		switch f.Status {
		case StatusMismatch:
			hasMismatch = true
		case StatusMissing:
			hasMissing = true
		case StatusMatch:
			matchedCount++
		}
	}

	return VerificationResult{
		AllMatched:  !hasMismatch && !hasMissing && matchedCount > 0,
		HasMismatch: hasMismatch,
		HasMissing:  hasMissing,
		Fields:      fields,
	}
}

func compareNormalizedCode(label, extracted, expected string) FieldComparison {
	extTrim := strings.TrimSpace(extracted)
	expTrim := strings.TrimSpace(expected)
	extNorm := NormalizeCode(extTrim)
	expNorm := NormalizeCode(expTrim)

	status := StatusMissing
	switch {
	case extNorm == "" || expNorm == "":
		status = StatusMissing
	case extNorm == expNorm:
		status = StatusMatch
	default:
		status = StatusMismatch
	}
	return FieldComparison{
		Field:     label,
		Extracted: extTrim,
		Expected:  expTrim,
		Status:    status,
	}
}

func compareDate(label, extracted, expected string) FieldComparison {
	extNorm := NormalizeDate(extracted)
	expNorm := NormalizeDate(expected)
	extDisp := format.FormatDateString(extNorm)
	if extDisp == "" {
		extDisp = format.FormatDateString(extracted)
	}
	expDisp := format.FormatDateString(expNorm)
	if expDisp == "" {
		expDisp = format.FormatDateString(expected)
	}

	status := StatusMissing
	switch {
	case extDisp == "" || expDisp == "":
		status = StatusMissing
	case extNorm != "" && expNorm != "" && extNorm == expNorm:
		status = StatusMatch
	case strings.EqualFold(extDisp, expDisp):
		status = StatusMatch
	default:
		status = StatusMismatch
	}
	return FieldComparison{
		Field:     label,
		Extracted: extDisp,
		Expected:  expDisp,
		Status:    status,
	}
}

func compareGTIN(extracted string, candidates ...string) (FieldComparison, bool) {
	extDigits := NormalizeDigits(extracted)

	var nonEmptyExpected []string
	for _, c := range candidates {
		d := NormalizeDigits(c)
		// Ignore legacy placeholder "0"
		if len(d) >= 8 {
			nonEmptyExpected = append(nonEmptyExpected, d)
		}
	}

	if extDigits == "" && len(nonEmptyExpected) == 0 {
		return FieldComparison{}, false
	}

	preferredExpected := ""
	if len(nonEmptyExpected) > 0 {
		preferredExpected = nonEmptyExpected[0]
	}

	if extDigits == "" || len(nonEmptyExpected) == 0 {
		return FieldComparison{
			Field:     "GTIN",
			Extracted: extDigits,
			Expected:  preferredExpected,
			Status:    StatusMissing,
		}, true
	}

	for _, cand := range nonEmptyExpected {
		if extDigits == cand {
			return FieldComparison{
				Field:     "GTIN",
				Extracted: extDigits,
				Expected:  cand,
				Status:    StatusMatch,
			}, true
		}
	}

	return FieldComparison{
		Field:     "GTIN",
		Extracted: extDigits,
		Expected:  preferredExpected,
		Status:    StatusMismatch,
	}, true
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}
