package production

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// QualitySpecs holds optional per-article target and min/max overrides.
// When Min/Max are nil, EvaluateControlTolerances falls back to nominal +/- default tolerances.
type QualitySpecs struct {
	BrixMin          *float64 `json:"brix_min,omitempty"`
	BrixMax          *float64 `json:"brix_max,omitempty"`
	CO2Min           *float64 `json:"co2_min,omitempty"`
	CO2Max           *float64 `json:"co2_max,omitempty"`
	PasteurMin       *float64 `json:"pasteur_min,omitempty"`
	PasteurMax       *float64 `json:"pasteur_max,omitempty"`
	PHTarget         *float64 `json:"ph_target,omitempty"`
	PHMin            *float64 `json:"ph_min,omitempty"`
	PHMax            *float64 `json:"ph_max,omitempty"`
	FillHeightTarget *float64 `json:"fill_height_target,omitempty"`
	FillHeightMin    *float64 `json:"fill_height_min,omitempty"`
	FillHeightMax    *float64 `json:"fill_height_max,omitempty"`
	FillHeightUnit   string   `json:"fill_height_unit,omitempty"`
}

// HasAny returns true if at least one quality spec override is set.
func (q QualitySpecs) HasAny() bool {
	return q.BrixMin != nil || q.BrixMax != nil ||
		q.CO2Min != nil || q.CO2Max != nil ||
		q.PasteurMin != nil || q.PasteurMax != nil ||
		q.PHTarget != nil || q.PHMin != nil || q.PHMax != nil ||
		q.FillHeightTarget != nil || q.FillHeightMin != nil || q.FillHeightMax != nil
}

// BomItem represents an ingredient, concentrate, or extra packaging BOM row on an article.
type BomItem struct {
	ID        int64  `json:"id,omitempty"`
	ItemType  string `json:"item_type"` // "ingredient", "packaging", "other"
	Code      string `json:"code,omitempty"`
	Name      string `json:"name"`
	Quantity  string `json:"quantity,omitempty"`
	Unit      string `json:"unit,omitempty"`
	Notes     string `json:"notes,omitempty"`
	SortOrder int    `json:"sort_order,omitempty"`
}

// RecipeLink describes a resolved recipe document link (Google Drive direct ID, URL, or search fallback).
type RecipeLink struct {
	Label      string
	ViewURL    string
	PreviewURL string
	IsDirectID bool
}

var (
	driveFileURLRe = regexp.MustCompile(`drive\.google\.com/file/d/([A-Za-z0-9_-]{15,})`)
	driveIDOnlyRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{20,64}$`)
	ean13DigitsRe  = regexp.MustCompile(`^\d{13}$`)
	gtin13Or14Re   = regexp.MustCompile(`^\d{13,14}$`)

	ValidArticleStatuses = []string{"Utkast", "Granskad", "Godkänd"}
	ValidProductTypes    = []string{"ALU", "PET"}
	ValidPalletTypes     = []string{"EUR", "CHEP"}
	DefaultCanOptions    = []string{"Silver", "Med tryck", "Vit", "Svart"}
	ValidBomItemTypes    = []string{"ingredient", "packaging", "other"}
)

// IsValidArticleStatus returns true for canonical Swedish article statuses.
func IsValidArticleStatus(status string) bool {
	for _, s := range ValidArticleStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// IsValidBomItemType returns true for supported BOM item categories.
func IsValidBomItemType(t string) bool {
	for _, v := range ValidBomItemTypes {
		if v == t {
			return true
		}
	}
	return false
}

// IsValidEAN13 validates an EAN-13 barcode check digit.
// Empty string and "0000000000000" (AppSheet default placeholder) are accepted.
func IsValidEAN13(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0000000000000" {
		return true
	}
	if !ean13DigitsRe.MatchString(s) {
		return false
	}
	sum := 0
	for i := 0; i < 12; i++ {
		d := int(s[i] - '0')
		if i%2 == 0 {
			sum += d
		} else {
			sum += d * 3
		}
	}
	check := (10 - (sum % 10)) % 10
	return check == int(s[12]-'0')
}

// IsValidGTIN13Or14 validates a 13- or 14-digit GTIN check digit.
// Empty string, legacy "0", and all-zero 13/14-digit placeholders are accepted.
func IsValidGTIN13Or14(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" || s == "0000000000000" || s == "00000000000000" {
		return true
	}
	if !gtin13Or14Re.MatchString(s) {
		return false
	}
	padded := s
	if len(padded) == 13 {
		padded = "0" + padded
	}
	sum := 0
	for i := 0; i < 13; i++ {
		d := int(padded[i] - '0')
		if i%2 == 0 {
			sum += d * 3
		} else {
			sum += d
		}
	}
	check := (10 - (sum % 10)) % 10
	return check == int(padded[13]-'0')
}

// NormalizeBarcode strips whitespace from a barcode string.
func NormalizeBarcode(raw string) string {
	return strings.Join(strings.Fields(raw), "")
}

// BarcodeMatches compares two barcodes, treating 13-digit EAN and 0-prefixed 14-digit GTIN as equivalent.
func BarcodeMatches(fieldVal, scanned string) bool {
	f := NormalizeBarcode(fieldVal)
	s := NormalizeBarcode(scanned)
	if f == "" || s == "" {
		return false
	}
	if f == s {
		return true
	}
	fNoZero := strings.TrimLeft(f, "0")
	sNoZero := strings.TrimLeft(s, "0")
	return fNoZero != "" && fNoZero == sNoZero
}

// ResolveDriveRecipeLinks turns a stored Google Drive file ID, URL, or filename into clickable view/preview links.
func ResolveDriveRecipeLinks(raw string) *RecipeLink {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if m := driveFileURLRe.FindStringSubmatch(s); len(m) == 2 {
		id := m[1]
		return &RecipeLink{
			Label:      s,
			ViewURL:    "https://drive.google.com/file/d/" + id + "/view",
			PreviewURL: "https://drive.google.com/file/d/" + id + "/preview",
			IsDirectID: true,
		}
	}
	if driveIDOnlyRe.MatchString(s) && !strings.Contains(s, ".") {
		return &RecipeLink{
			Label:      s,
			ViewURL:    "https://drive.google.com/file/d/" + s + "/view",
			PreviewURL: "https://drive.google.com/file/d/" + s + "/preview",
			IsDirectID: true,
		}
	}
	parts := strings.Split(s, "/")
	fileName := parts[len(parts)-1]
	if fileName == "" {
		fileName = s
	}
	return &RecipeLink{
		Label:      fileName,
		ViewURL:    "https://drive.google.com/drive/search?q=" + url.QueryEscape(fileName),
		PreviewURL: "",
		IsDirectID: false,
	}
}

// CalcJulianDate returns YYDDD (e.g. "26358") used for Fazer date marking.
func CalcJulianDate(now time.Time) string {
	return fmt.Sprintf("%02d%03d", now.Year()%100, now.YearDay())
}

// NormalizeBBDays converts shelf life values expressed in months (<= 60) into days, defaulting to 546.
func NormalizeBBDays(raw float64) int {
	if math.IsNaN(raw) || raw <= 0 {
		return DefaultBBDays
	}
	if raw <= 60 {
		switch int(math.Round(raw)) {
		case 12:
			return 365
		case 18:
			return 546
		case 24:
			return 730
		default:
			return int(math.Round(raw * 30.4))
		}
	}
	return int(math.Round(raw))
}

// EffectiveCompatibleLines returns explicit valid lines or derives them from ProductType (ALU -> B01/B02, PET -> P01).
func EffectiveCompatibleLines(productType string, explicit []string) []string {
	var clean []string
	seen := map[string]bool{}
	for _, ln := range explicit {
		u := strings.ToUpper(strings.TrimSpace(ln))
		if IsValidLine(u) && !seen[u] {
			seen[u] = true
			clean = append(clean, u)
		}
	}
	if len(clean) > 0 {
		return clean
	}
	switch strings.ToUpper(strings.TrimSpace(productType)) {
	case "PET":
		return []string{"P01"}
	case "ALU":
		return []string{"B01", "B02"}
	default:
		return nil
	}
}

// BuildTargetSpecWithOverrides builds a TargetSpec using explicit min/max overrides when present,
// falling back to ParseNumericTarget(nominal, tolDown, tolUp, unit).
func BuildTargetSpecWithOverrides(nominal string, minOv, maxOv *float64, tolDown, tolUp float64, unit string) TargetSpec {
	base := ParseNumericTarget(nominal, tolDown, tolUp, unit)
	if minOv == nil && maxOv == nil {
		return base
	}
	unitSuffix := ""
	if unit != "" {
		unitSuffix = " " + unit
	}
	spec := base
	if minOv != nil {
		spec.HasMin = true
		spec.Min = *minOv
	}
	if maxOv != nil {
		spec.HasMax = true
		spec.Max = *maxOv
	}
	if spec.HasMin && spec.HasMax {
		spec.Hint = fmt.Sprintf("(%s–%s)", formatTrimFloat(spec.Min), formatTrimFloat(spec.Max))
		if spec.Label == "" {
			spec.Label = fmt.Sprintf("%s – %s%s", formatTrimFloat(spec.Min), formatTrimFloat(spec.Max), unitSuffix)
		}
	} else if spec.HasMin {
		spec.Hint = fmt.Sprintf("(≥%s)", formatTrimFloat(spec.Min))
		if spec.Label == "" {
			spec.Label = fmt.Sprintf("≥ %s%s", formatTrimFloat(spec.Min), unitSuffix)
		}
	} else if spec.HasMax {
		spec.Hint = fmt.Sprintf("(≤%s)", formatTrimFloat(spec.Max))
		if spec.Label == "" {
			spec.Label = fmt.Sprintf("≤ %s%s", formatTrimFloat(spec.Max), unitSuffix)
		}
	}
	return spec
}

// NiceLabelRow holds the canonical Loftware NiceLabel artiklar.csv columns.
type NiceLabelRow struct {
	BancoArt      string
	CustomerArt   string
	Name          string
	NamePrint     string
	GTIN          string
	GTINDfp       string
	GTINPallet    string
	BBDays        string
	BatchPrefix   string
	Brand         string
	ProductSizeML string
	ProductType   string
	DFPTray       string
	DFPSize       int
	DFPsPerPallet int
	PalletType    string
	LidType       string
	CanType       string
	HasCanLabel   bool
	CanLabelName  string
	PasteurTemp   string
	BrixNominal   string
	CO2Nominal    string
	Notes         string
	Status        string
	UpdatedAt     string
}

// BuildNiceLabelCSV renders UTF-8 BOM + semicolon-delimited CRLF CSV matching Loftware NiceLabel.
func BuildNiceLabelCSV(rows []NiceLabelRow) string {
	headers := []string{
		"Banco_Art",
		"Customer_Art",
		"Name",
		"Name_Print",
		"GTIN",
		"GTIN_DFP",
		"GTIN_Pallet",
		"BB",
		"Batch",
		"Brand",
		"Product_Size",
		"Product_Type",
		"DFP_Tray",
		"DFP_Size",
		"DFPs_Per_Pallet",
		"Units_Per_Pallet",
		"Pallet_Type",
		"Lid",
		"Can",
		"Has_Can_Label",
		"Can_Label_Name",
		"Pasteur_Temp",
		"Brix_Nominal",
		"co2_Nominal",
		"Notes",
		"Status",
		"Updated_At",
	}

	var b strings.Builder
	b.WriteString("\uFEFF")
	b.WriteString(strings.Join(headers, ";"))
	b.WriteString("\r\n")

	for _, r := range rows {
		dfpSizeStr := ""
		if r.DFPSize > 0 {
			dfpSizeStr = strconv.Itoa(r.DFPSize)
		}
		dfpsPerPalStr := ""
		if r.DFPsPerPallet > 0 {
			dfpsPerPalStr = strconv.Itoa(r.DFPsPerPallet)
		}
		unitsPerPalStr := ""
		if r.DFPSize > 0 && r.DFPsPerPallet > 0 {
			unitsPerPalStr = strconv.Itoa(r.DFPSize * r.DFPsPerPallet)
		}
		hasLabel := "0"
		if r.HasCanLabel {
			hasLabel = "1"
		}
		namePrint := strings.TrimSpace(r.NamePrint)
		if namePrint == "" {
			namePrint = r.Name
		}
		batchVal := strings.TrimSpace(r.BatchPrefix)
		if batchVal == "" {
			batchVal = r.BancoArt
		}

		cells := []string{
			r.BancoArt,
			r.CustomerArt,
			r.Name,
			namePrint,
			r.GTIN,
			r.GTINDfp,
			r.GTINPallet,
			r.BBDays,
			batchVal,
			r.Brand,
			r.ProductSizeML,
			r.ProductType,
			r.DFPTray,
			dfpSizeStr,
			dfpsPerPalStr,
			unitsPerPalStr,
			r.PalletType,
			r.LidType,
			r.CanType,
			hasLabel,
			r.CanLabelName,
			r.PasteurTemp,
			r.BrixNominal,
			r.CO2Nominal,
			r.Notes,
			r.Status,
			r.UpdatedAt,
		}
		for i, c := range cells {
			if i > 0 {
				b.WriteByte(';')
			}
			b.WriteString(escapeNiceLabelCell(c))
		}
		b.WriteString("\r\n")
	}
	return b.String()
}

func escapeNiceLabelCell(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, ";\"") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}
