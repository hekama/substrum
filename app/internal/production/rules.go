package production

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"substrum/internal/format"
)

const (
	DefaultLine        = "B02"
	DefaultBBDays      = 546
	LidChangeLeadCans  = 8000
	BrixToleranceDown  = 0.4
	BrixToleranceUp    = 0.4
	CO2ToleranceDown   = 0.3
	CO2ToleranceUp     = 0.3
	PasteurTolDown     = 1.0
	PasteurTolUp       = 2.0
	PHMin              = 0.0
	PHMax              = 13.0
	DefaultCansPerLay  = 506
	DefaultLaysPerPal  = 17
)

var (
	ValidLines  = []string{"B01", "B02", "P01"}
	ValidShifts = []string{"FM", "DAG", "EM"}
	StopTypes   = []string{"Sortbyte", "Tekniskt", "Operativt", "Planerat", "Annat", "Oklassificerat"}

	rangeRe = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*[-–]\s*(\d+(?:\.\d+)?)`)
	numRe   = regexp.MustCompile(`^(\d+(?:\.\d+)?)`)
)

// ShiftCrew mirrors the 6 production shift crew roles plus legacy free-text absent summary.
type ShiftCrew struct {
	P01       string `json:"p01"`
	P02       string `json:"p02"`
	P03       string `json:"p03"`
	P04       string `json:"p04"`
	Mixer     string `json:"mixer"`
	Warehouse string `json:"warehouse"`
	Absent    string `json:"absent,omitempty"`
}

// ShiftAbsence represents a structured absence entry frozen in shifts.data.absences.
type ShiftAbsence struct {
	StaffID int64  `json:"staff_id"`
	Name    string `json:"name"`
	Reason  string `json:"reason"`
	Note    string `json:"note"`
}

// ShiftChecklist holds the 6 mandatory P01 shift startup checks.
type ShiftChecklist struct {
	CIPCheck      string `json:"cipCheck"`
	DesFiller     string `json:"desFiller"`
	FillLevel     string `json:"fillLevel"`
	DateMarker    string `json:"dateMarker"`
	RinserType    string `json:"rinserType"`
	Refractometer string `json:"refractometer"`
}

// StartupChecks holds KVA-03-01 batch startup checks (inherited from shift + batch-specific).
type StartupChecks struct {
	CIPControl     string `json:"cipControl"`
	ProductSheet   string `json:"productSheet"`
	Foaming        string `json:"foaming"`
	FillLevelCheck string `json:"fillLevelCheck"`
	DateCheck      string `json:"dateCheck"`
	RinseWater     string `json:"rinseWater"`
	OperatorSign   string `json:"operatorSign"`
	VerifiedBy     string `json:"verifiedBy"`
}

// InheritStartupChecks copies a shift's startup checklist into a newly started batch.
func InheritStartupChecks(sc ShiftChecklist, operatorSign string) StartupChecks {
	return StartupChecks{
		CIPControl:     sc.CIPCheck,
		ProductSheet:   "",
		Foaming:        sc.DesFiller,
		FillLevelCheck: sc.FillLevel,
		DateCheck:      sc.DateMarker,
		RinseWater:     sc.RinserType,
		OperatorSign:   strings.TrimSpace(operatorSign),
		VerifiedBy:     "",
	}
}

// BomSnapshot is the frozen article specification stored in batches.article_snapshot.
type BomSnapshot struct {
	BancoArt        string         `json:"banco_art"`
	CustomerArt     string         `json:"customer_art,omitempty"`
	Name            string         `json:"name"`
	NamePrint       string         `json:"name_print,omitempty"`
	BatchPrefix     string         `json:"batch_prefix,omitempty"`
	Brand           string         `json:"brand,omitempty"`
	ProductType     string         `json:"product_type,omitempty"`
	CompatibleLines []string       `json:"compatible_lines,omitempty"`
	GTIN            string         `json:"gtin,omitempty"`
	GTINDfp         string         `json:"gtin_dfp,omitempty"`
	GTINPallet      string         `json:"gtin_pallet,omitempty"`
	BBDays          int            `json:"bb_days,omitempty"`
	ProductSizeML   string         `json:"product_size_ml,omitempty"`
	CanType         string         `json:"can_type,omitempty"`
	LidType         string         `json:"lid_type,omitempty"`
	DFPTray         string         `json:"dfp_tray,omitempty"`
	DFPSize         int            `json:"dfp_size,omitempty"`
	DFPsPerPallet   int            `json:"dfps_per_pallet,omitempty"`
	PalletType      string         `json:"pallet_type,omitempty"`
	BrixNominal     string         `json:"brix_nominal,omitempty"`
	CO2Nominal      string         `json:"co2_nominal,omitempty"`
	PasteurTemp     string         `json:"pasteur_temp,omitempty"`
	LineSettings    map[string]any `json:"line_settings,omitempty"`
	QualitySpecs    QualitySpecs   `json:"quality_specs,omitempty"`
	RecipeItems     []BomItem      `json:"recipe_items,omitempty"`
	RecipeFile      string         `json:"recipe_file,omitempty"`
	LogotypeImage   string         `json:"logotype_image,omitempty"`
	HasCanLabel     bool           `json:"has_can_label,omitempty"`
	CanLabelName    string         `json:"can_label_name,omitempty"`
	Notes           string         `json:"notes,omitempty"`
	SnapshotTaken   string         `json:"snapshot_taken_at,omitempty"`
}

// TargetSpec describes a nominal target and its allowed [Min, Max] range.
type TargetSpec struct {
	Label  string
	Hint   string
	HasMin bool
	Min    float64
	HasMax bool
	Max    float64
}

// ParseNumericTarget parses either an explicit range ("72-74") or a single nominal value
// with asymmetric tolerances into a TargetSpec.
func ParseNumericTarget(raw string, tolDown, tolUp float64, unit string) TargetSpec {
	s := strings.ReplaceAll(strings.TrimSpace(raw), ",", ".")
	if s == "" {
		return TargetSpec{}
	}

	unitSuffix := ""
	if unit != "" {
		unitSuffix = " " + unit
	}

	if m := rangeRe.FindStringSubmatch(s); m != nil {
		minV, err1 := strconv.ParseFloat(m[1], 64)
		maxV, err2 := strconv.ParseFloat(m[2], 64)
		if err1 == nil && err2 == nil {
			return TargetSpec{
				Label:  fmt.Sprintf("%s – %s%s", formatTrimFloat(minV), formatTrimFloat(maxV), unitSuffix),
				Hint:   fmt.Sprintf("(%s–%s)", formatTrimFloat(minV), formatTrimFloat(maxV)),
				HasMin: true,
				Min:    minV,
				HasMax: true,
				Max:    maxV,
			}
		}
	}

	if m := numRe.FindStringSubmatch(s); m != nil {
		nom, err := strconv.ParseFloat(m[1], 64)
		if err == nil {
			minV := math.Max(0, math.Round((nom-tolDown)*100)/100)
			maxV := math.Round((nom+tolUp)*100)/100
			return TargetSpec{
				Label:  fmt.Sprintf("%s%s", formatTrimFloat(nom), unitSuffix),
				Hint:   fmt.Sprintf("(%s–%s)", formatTrimFloat(minV), formatTrimFloat(maxV)),
				HasMin: true,
				Min:    minV,
				HasMax: true,
				Max:    maxV,
			}
		}
	}

	return TargetSpec{Label: s}
}

func (ts TargetSpec) IsOutOfRange(val *float64) bool {
	if val == nil || math.IsNaN(*val) {
		return false
	}
	if ts.HasMin && *val < ts.Min {
		return true
	}
	if ts.HasMax && *val > ts.Max {
		return true
	}
	return false
}

// ControlTolerances summarizes target specs and out-of-range flags for a control row.
type ControlTolerances struct {
	BrixSpec       TargetSpec
	CO2Spec        TargetSpec
	PasteurSpec    TargetSpec
	PHSpec         TargetSpec
	FillHeightSpec TargetSpec
	BrixOut        bool
	CO2Out         bool
	PasteurOut     bool
	PHOut          bool
}

// AnyOutOfRange returns true if any measurement falls outside specification.
func (ct ControlTolerances) AnyOutOfRange() bool {
	return ct.BrixOut || ct.CO2Out || ct.PasteurOut || ct.PHOut
}

// EvaluateControlTolerances validates Brix, CO2, Pasteur temp, and pH against a frozen BomSnapshot.
func EvaluateControlTolerances(snap BomSnapshot, brix, co2, pasteur, ph *float64) ControlTolerances {
	qs := snap.QualitySpecs
	brixSpec := BuildTargetSpecWithOverrides(snap.BrixNominal, qs.BrixMin, qs.BrixMax, BrixToleranceDown, BrixToleranceUp, "")
	co2Spec := BuildTargetSpecWithOverrides(snap.CO2Nominal, qs.CO2Min, qs.CO2Max, CO2ToleranceDown, CO2ToleranceUp, "")
	pasteurSpec := BuildTargetSpecWithOverrides(snap.PasteurTemp, qs.PasteurMin, qs.PasteurMax, PasteurTolDown, PasteurTolUp, "°C")

	phMinVal := PHMin
	phMaxVal := PHMax
	if qs.PHMin != nil {
		phMinVal = *qs.PHMin
	}
	if qs.PHMax != nil {
		phMaxVal = *qs.PHMax
	}
	phNom := ""
	if qs.PHTarget != nil {
		phNom = formatTrimFloat(*qs.PHTarget)
	}
	phSpec := BuildTargetSpecWithOverrides(phNom, &phMinVal, &phMaxVal, 0, 0, "")
	if qs.PHTarget == nil && qs.PHMin == nil && qs.PHMax == nil {
		phSpec.Label = ""
		phSpec.Hint = "(0–13)"
	}

	fhNom := ""
	if qs.FillHeightTarget != nil {
		fhNom = formatTrimFloat(*qs.FillHeightTarget)
	}
	fhUnit := strings.TrimSpace(qs.FillHeightUnit)
	if fhUnit == "" && (qs.FillHeightTarget != nil || qs.FillHeightMin != nil || qs.FillHeightMax != nil) {
		fhUnit = "mm"
	}
	fillSpec := BuildTargetSpecWithOverrides(fhNom, qs.FillHeightMin, qs.FillHeightMax, 0, 0, fhUnit)

	return ControlTolerances{
		BrixSpec:       brixSpec,
		CO2Spec:        co2Spec,
		PasteurSpec:    pasteurSpec,
		PHSpec:         phSpec,
		FillHeightSpec: fillSpec,
		BrixOut:        brixSpec.IsOutOfRange(brix),
		CO2Out:         co2Spec.IsOutOfRange(co2),
		PasteurOut:     pasteurSpec.IsOutOfRange(pasteur),
		PHOut:          phSpec.IsOutOfRange(ph),
	}
}

// CalculateBBF returns YYYY-MM-DD for startDate + bbDays (defaulting to 546 days if bbDays <= 0).
func CalculateBBF(startDate time.Time, bbDays int) string {
	days := bbDays
	if days <= 0 {
		days = DefaultBBDays
	}
	base := time.Date(startDate.Year(), startDate.Month(), startDate.Day(), 0, 0, 0, 0, time.UTC)
	return base.AddDate(0, 0, days).Format("2006-01-02")
}

// BuildBatchNumber produces the canonical Substrum batch number: {bancoArt}{dd}{mm}{yyyy}.
func BuildBatchNumber(bancoArt string, now time.Time) string {
	prefix := strings.TrimSpace(bancoArt)
	return fmt.Sprintf("%s%02d%02d%04d", prefix, now.Day(), int(now.Month()), now.Year())
}

// BuildShiftRef builds a compact shift reference like "261224-B02-FM".
func BuildShiftRef(line, shiftType string, now time.Time) string {
	yy := fmt.Sprintf("%02d", now.Year()%100)
	ref := fmt.Sprintf("%s%02d%02d-%s-%s", yy, int(now.Month()), now.Day(), strings.TrimSpace(line), strings.TrimSpace(shiftType))
	if len(ref) > 20 {
		return ref[:20]
	}
	return ref
}

// DefaultShiftType selects FM / DAG / EM based on local Swedish hour.
func DefaultShiftType(now time.Time) string {
	h := now.Hour()
	switch {
	case h >= 4 && h < 7:
		return "FM"
	case h >= 7 && h < 12:
		return "DAG"
	case h >= 12 && h < 23:
		return "EM"
	default:
		return "FM"
	}
}

// CalcHmDiff calculates duration between two HH:MM(:SS) strings on the same day.
// Returns ok=false if end <= start or either string is invalid.
func CalcHmDiff(startHm, stopHm string) (durationHMS string, durationMin int, ok bool) {
	s, ok1 := parseHmsSeconds(startHm)
	e, ok2 := parseHmsSeconds(stopHm)
	if !ok1 || !ok2 || e <= s {
		return "", 0, false
	}
	diff := e - s
	h := diff / 3600
	m := (diff % 3600) / 60
	sec := diff % 60
	return fmt.Sprintf("%02d:%02d:%02d", h, m, sec), int(math.Round(float64(diff) / 60.0)), true
}

func parseHmsSeconds(raw string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) < 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	s := 0
	if len(parts) >= 3 && parts[2] != "" {
		secPart := strings.Split(parts[2], ".")[0]
		if sv, err := strconv.Atoi(secPart); err == nil && sv >= 0 && sv <= 59 {
			s = sv
		}
	}
	return h*3600 + m*60 + s, true
}

// NormalizeLidKey normalizes lid descriptions for case/slash-insensitive comparison.
func NormalizeLidKey(lid string) string {
	s := strings.TrimSpace(lid)
	s = strings.ReplaceAll(s, "/", "-")
	return strings.ToLower(s)
}

// LidChangeReminder describes whether a lid change is needed before the next queued order.
type LidChangeReminder struct {
	Status          string // "none", "upcoming", "due", "acknowledged"
	CurrentLid      string
	NextLid         string
	NextOrderName   string
	NextOrderArt    string
	OrderAmount     int
	CurrentProduced int
	RemainingCans   int
	ChangeAtCount   int
}

// EvaluateLidChange compares the active batch lid against the next queued order's lid
// and triggers "due" when <= 8,000 cans remain.
func EvaluateLidChange(currentLid, nextLid, nextOrderArt, nextOrderName string, orderAmount, produced int, acknowledged bool) LidChangeReminder {
	cur := strings.TrimSpace(currentLid)
	nxt := strings.TrimSpace(nextLid)
	rem := orderAmount - produced
	if rem < 0 {
		rem = 0
	}
	changeAt := orderAmount - LidChangeLeadCans
	if changeAt < 0 {
		changeAt = 0
	}

	out := LidChangeReminder{
		Status:          "none",
		CurrentLid:      cur,
		NextLid:         nxt,
		NextOrderArt:    nextOrderArt,
		NextOrderName:   nextOrderName,
		OrderAmount:     orderAmount,
		CurrentProduced: produced,
		RemainingCans:   rem,
		ChangeAtCount:   changeAt,
	}

	if cur == "" || nxt == "" || NormalizeLidKey(cur) == NormalizeLidKey(nxt) {
		return out
	}

	if acknowledged {
		out.Status = "acknowledged"
		return out
	}

	if orderAmount > 0 && rem <= LidChangeLeadCans {
		out.Status = "due"
	} else {
		out.Status = "upcoming"
	}
	return out
}

// EmptiesPreset defines standard pallet/layer counts for empties calculation.
type EmptiesPreset struct {
	ID              string
	Label           string
	LayersPerPallet int
	CansPerLayer    int
	SizeML          int
	ProductType     string
}

var EmptiesPresets = []EmptiesPreset{
	{ID: "alu330", Label: "330 ml Aluburk (17 lager × 506 = 8 602/pall)", LayersPerPallet: 17, CansPerLayer: 506, SizeML: 330, ProductType: "ALU"},
	{ID: "alu500", Label: "500 ml Aluburk (14 lager × 389 = 5 446/pall)", LayersPerPallet: 14, CansPerLayer: 389, SizeML: 500, ProductType: "ALU"},
	{ID: "alu250", Label: "250 ml Slimburk (19 lager × 602 = 11 438/pall)", LayersPerPallet: 19, CansPerLayer: 602, SizeML: 250, ProductType: "ALU"},
	{ID: "pet500", Label: "500 ml PET-flaska (10 lager × 280 = 2 800/pall)", LayersPerPallet: 10, CansPerLayer: 280, SizeML: 500, ProductType: "PET"},
}

func FindEmptiesPreset(id string) EmptiesPreset {
	for _, p := range EmptiesPresets {
		if p.ID == id {
			return p
		}
	}
	return EmptiesPresets[0]
}

// CalcCanDiscrepancies computes Tappningsrapport's Tomburk>Datum and Datum>Pallmärk diffs.
func CalcCanDiscrepancies(stopCount, empPallets, empLayers, cansPerLayer, layersPerPallet, prodPallets, prodDfps, dfpSize, dfpsPerPallet int) (emptiesDiff string, productDiff string) {
	if cansPerLayer <= 0 {
		cansPerLayer = DefaultCansPerLay
	}
	if layersPerPallet <= 0 {
		layersPerPallet = DefaultLaysPerPal
	}
	emptiesCount := (empPallets*layersPerPallet + empLayers) * cansPerLayer
	if emptiesCount == 0 {
		emptiesDiff = "Mängd saknas"
	} else {
		emptiesDiff = strconv.Itoa(stopCount - emptiesCount)
	}

	productCount := 0
	if dfpSize > 0 && dfpsPerPallet > 0 {
		productCount = (prodPallets*dfpsPerPallet + prodDfps) * dfpSize
	}
	if productCount == 0 {
		productDiff = "Mängd saknas"
	} else {
		productDiff = strconv.Itoa(productCount - stopCount)
	}
	return emptiesDiff, productDiff
}

func formatTrimFloat(v float64) string {
	return format.TrimFloat(v, 2)
}

func IsValidLine(line string) bool {
	return slices.Contains(ValidLines, line)
}

func IsValidShift(s string) bool {
	return slices.Contains(ValidShifts, s)
}

// LineLabel returns the canonical Swedish display label for a production line.
func LineLabel(line string) string {
	switch line {
	case "B01":
		return "Aluburk 1"
	case "B02":
		return "Aluburk 2"
	case "P01":
		return "PET 1"
	default:
		return line
	}
}

// LineHeading returns the canonical Tappningsrapport heading for a production line.
func LineHeading(line string) string {
	if line == "P01" {
		return "Tappningsrapport P01 PET-linjen"
	}
	return fmt.Sprintf("Tappningsrapport %s Burklinjen", line)
}

// BatchStatusLabel returns the canonical Swedish label for a batch status.
func BatchStatusLabel(status string) string {
	switch status {
	case "active":
		return "Pågående"
	case "completed":
		return "Slutförd"
	case "archived":
		return "Arkiverad"
	default:
		return status
	}
}

// ProgressPct computes rounded percentage progress clamped to [0, 100].
func ProgressPct(produced, total int) int {
	if total <= 0 || produced <= 0 {
		return 0
	}
	pct := (produced*100 + total/2) / total
	if pct > 100 {
		return 100
	}
	return pct
}
