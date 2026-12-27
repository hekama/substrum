package views

import (
	"fmt"
	"strconv"
	"strings"

	"substrum/internal/format"
	"substrum/internal/production"
)

type LineBadge struct {
	Line           string
	Label          string
	HasActiveShift bool
	HasActiveBatch bool
}

type ShiftSummary struct {
	ID        int64
	ShiftRef  string
	Line      string
	ShiftType string
	Date      string
	Status    string
	Crew      production.ShiftCrew
	Checklist production.ShiftChecklist
	BrixCal   BrixCalibration
	Comment   string
}

type BrixCalibration struct {
	Status    string `json:"status"`
	Signature string `json:"signature"`
}

type OrderRow struct {
	ID            int64
	ArticleID     int64
	BancoArt      string
	Name          string
	Brand         string
	Amount        int
	Result        int
	Line          string
	Status        string
	Week          int
	Year          int
	SortOrder     int
	Comment       string
	LidType       string
	CanType       string
	GTIN          string
	BBDays        int
	SuggestedBB   string
	SuggestedCode string
	StartCount    int
}

type BatchSummary struct {
	ID           int64
	ShiftID      int64
	BatchNumber  string
	BancoArt     string
	ArticleName  string
	Brand        string
	Line         string
	Status       string
	BatchDate    string
	Shift        string
	BrixNominal  string
	CO2Nominal   string
	ControlCount int
}

type BatchDetail struct {
	ID                    int64
	ShiftID               int64
	ShiftRef              string
	OrderID               int64
	BatchNumber           string
	BancoArt              string
	ArticleName           string
	Brand                 string
	GTIN                  string
	Line                  string
	Status                string
	BatchDate             string
	Shift                 string
	StartTime             string
	StopTime              string
	StartedAtMs           int64
	LastControlMs         int64
	BestBefore            string
	OrderAmount           int
	StartCount            int
	DisplayStartCount     int64
	OdometerStartCount    *int64
	OdometerEndCount      *int64
	SuggestedProduced     string
	OdometerHint          string
	LiveStatus            BatchLiveStatus
	StopCount             string
	ProducedUnits         string
	PalletType            string
	LidBatchNo            string
	Comment               string
	EmptiesPreset         string
	EmptiesPallets        string
	EmptiesLayers         string
	EmptiesCansPerLayer   int
	EmptiesLayersPerPal   int
	ProductPallets        string
	ProductDfps           string
	LiquidAmount          string
	FirstQualitySummary   string
	LidChangeAcknowledged bool
	BrixNominal           string
	CO2Nominal            string
	PasteurTemp           string
	BomSnapshot           production.BomSnapshot
	StartupChecks         production.StartupChecks
	BrixSpec              production.TargetSpec
	CO2Spec               production.TargetSpec
	PasteurSpec           production.TargetSpec
	PHSpec                production.TargetSpec
	FillHeightSpec        production.TargetSpec
}

type BatchLiveStatus struct {
	BatchID      int64
	MachineID    string
	OrderAmount  int
	Produced     int
	Percent      int
	HasLiveBrix  bool
	LiveBrixText string
	BrixOut      bool
	BrixSpecHint string
	CounterReset bool
	OdometerHint string
}

type ControlRow struct {
	ID           int64
	LoggedAt     string
	TimeLabel    string
	CurAmount    string
	Taste        string
	Aroma        string
	Appearance   string
	FillLevel    string
	OperatorName string
	Brix         string
	CO2          string
	Temperature  string
	PH           string
	SeamOK       string
	Comment      string
	Signature    string
	BrixOut      bool
	CO2Out       bool
	PasteurOut   bool
	PHOut        bool
}

type StopRow struct {
	ID          int64
	ShiftID     int64
	BatchID     int64
	MachineID   int64
	MachineName string
	BancoArt    string
	StopType    string
	Reason      string
	Comment     string
	StartTime   string
	StopTime    string
	DurationMin string
	Active      bool
	AutoLogged  bool
}

type DeviationRow struct {
	ID          int64
	ShiftID     int64
	BancoArt    string
	Description string
	Amount      string
	SignedBy    string
	Signature   string
	Status      string
}

type MachineOption struct {
	ID       int64
	MaskinID string
	Name     string
}

type MachineEventRow struct {
	ID        int64
	MachineID string
	EventType string
	Payload   string
	CreatedAt string
}

type MachineMetricItem struct {
	Metric string
	Value  string
}

type MachineDebugGroup struct {
	MachineID string
	Metrics   []MachineMetricItem
}

type MachineDebugData struct {
	Machines      []MachineDebugGroup
	LatestReading string
}

type LagerBatchOption struct {
	BatchID     int64
	BatchNumber string
	BancoArt    string
	ArticleName string
	Line        string
	Status      string
	BatchDate   string
}

type LagerVerificationField struct {
	Field     string
	Extracted string
	Expected  string
	Status    string // "match", "mismatch", "missing"
}

type LagerScanView struct {
	FallbackToActive bool
	FallbackReason   string
	AllMatched       bool
	HasMismatch      bool
	HasMissing       bool
	Fields           []LagerVerificationField
	ProductName      string
	SSCC             string
	TraysPerPallet   string
	UnitsPerPallet   string
	Notes            string
	ExtractedJSON    string
}

type LagerBatchMatch struct {
	BatchID          int64
	BatchNumber      string
	BancoArt         string
	ArticleName      string
	Line             string
	Status           string
	BatchDate        string
	BestBefore       string
	GTIN             string
	GTINDfp          string
	GTINPallet       string
	Pallets          string
	SurplusTrays     string
	UpdatedBy        string
	UpdatedAt        string
	FlagVerifiedAt   string
	FlagVerifiedBy   string
}

type LagerSaveResult struct {
	BatchID      int64
	BatchNumber  string
	BancoArt     string
	ArticleName  string
	Pallets      int
	SurplusTrays int
}

type BomModalData struct {
	Title              string
	Subtitle           string
	BatchID            int64
	MarkedProductSheet bool
	PlannerComment     string
	Bom                production.BomSnapshot
}

type FinishedBatchItem struct {
	ID            int64
	BatchNumber   string
	BancoArt      string
	ArticleName   string
	BatchDate     string
	StartTime     string
	StopTime      string
	ProducedUnits string
	OrderAmount   int
}

type LookupOption struct {
	Code      string
	Label     string
	SortOrder int
}

type BetweenBatchStopView struct {
	ID            int64
	Line          string
	PhaseCode     string
	PhaseLabel    string
	ActivityCode  string
	ActivityLabel string
	StartTime     string
}

type WorkspaceData struct {
	SelectedLine         string
	ActiveTab            string // "operator" or "history"
	Lines                []LineBadge
	DefaultShiftType     string
	TodayDate            string
	CurrentWeek          int
	CurrentYear          int
	ActiveShift          *ShiftSummary
	ActiveBatch            *BatchDetail
	ActiveBetweenBatchStop *BetweenBatchStopView
	BetweenBatchPhases     []LookupOption
	BetweenBatchActivities []LookupOption
	ActiveControls         []ControlRow
	LidReminder          production.LidChangeReminder
	FinishedBatches      []FinishedBatchItem
	TotalFinishedBatches int
	QueuedOrders         []OrderRow
	CompletedOrders      []OrderRow
	ShiftBatches       []BatchDetail
	ShiftStops         []StopRow
	ShiftDeviations    []DeviationRow
	ActiveStop         *StopRow
	LineMachines       []MachineOption
	StaffNames         []string
	PlannedCrew        production.ShiftCrew
	PlannedTeamName    string
	PlannedHasSchedule bool
	TodayPlannedShifts []PlannedShiftPreview
	RecentBatches      []BatchSummary
	RecentShifts       []ShiftSummary
	MachineDebug       MachineDebugData
	FlashMessage       string
}

type PlannedShiftPreview struct {
	Line       string
	ShiftType  string
	TeamName   string
	TeamColor  string
	P01        string
	MemberCnt  int
}

type StaffMemberRow struct {
	ID                 int64
	PersonalID         string
	Name               string
	Email              string
	Phone              string
	AppRole            string
	ShiftTeam          string
	DefaultStationRole string
	Competencies       string
	IsAdmin            bool
	Active             bool
}

type TeamRow struct {
	Code        string
	Name        string
	Color       string
	Category    string
	MemberCount int
}

type WeekOption struct {
	Key   string
	Label string
}

type ScheduleCellMember struct {
	ID          int64
	StaffID     int64
	PersonalID  string
	Name        string
	StationRole string
}

type ScheduleCell struct {
	ScheduleID int64
	Date       string
	Line       string
	ShiftType  string
	TeamCode   string
	TeamName   string
	TeamColor  string
	Notes      string
	Members    []ScheduleCellMember
}

type StaffPlannerData struct {
	ActiveTab    string // "schedule", "builder", or "directory"
	WeekKey      string
	PrevWeekKey  string
	NextWeekKey  string
	WeekOptions  []WeekOption
	Days         []production.WeekDay
	Teams        []TeamRow
	Cells        map[string]ScheduleCell // key: "YYYY-MM-DD_LINE_SHIFT"
	Staff        []StaffMemberRow
	SearchQuery  string
	StatusFilter string // "active", "inactive", "all"
	Builder      *ScheduleCellModalData
	TeamBuilders []TeamBuilderCard
	Unassigned   []StaffMemberRow
	FlashMessage string
	WarningMsg   string
}

type StaffOptionWithConflict struct {
	Member      StaffMemberRow
	Conflict    string // e.g. "B01 FM – Op2" if booked on another line/shift same date
	SameShiftOp string // e.g. "Op2" if already in another slot of THIS shift
}

type OpSlotView struct {
	Position production.OpPosition
	Member   *ScheduleCellMember
}

type TeamSlotView struct {
	Position production.OpPosition
	Member   *StaffMemberRow
}

type TeamBuilderCard struct {
	Team       TeamRow
	Slots      []TeamSlotView
	Unassigned []StaffMemberRow // team members without an OP role yet
}

type ScheduleCellModalData struct {
	WeekKey      string
	Date         string
	Line         string
	ShiftType    string
	Cell         ScheduleCell
	Slots        []OpSlotView
	Unassigned   []ScheduleCellMember // members in this shift without an OP position yet
	Teams        []TeamRow
	Available    []StaffOptionWithConflict
	InlineTarget string // "#modal-root" (modal) or "#crew-builder-panel" (builder tab)
	WarningMsg   string
	SuccessMsg   string
}

type TappningsRapportData struct {
	Shift         ShiftSummary
	Batches       []BatchDetail
	Stops         []StopRow
	Deviations    []DeviationRow
	StaffNames    []string
	TotalProduced int
}

type PlanningLineTab struct {
	Line        string
	Label       string
	QueuedCount int
	HasActive   bool
}

type PlanningOrderCard struct {
	ID          int64
	ArticleID   int64
	BancoArt    string
	Name        string
	Brand       string
	ProductType string
	LidType     string
	Amount      int
	Result      int
	Line        string
	Status      string
	Week        int
	Year        int
	SortOrder   int
	Comment     string
}

type PlanningArticleOption struct {
	ID          int64
	BancoArt    string
	Name        string
	Brand       string
	ProductType string
	LidType     string
	Compatible  bool
}

type PlanningPageData struct {
	SelectedLine      string
	WeekKey           string
	PrevWeekKey       string
	NextWeekKey       string
	WeekOptions       []WeekOption
	CurrentYear       int
	CurrentWeek       int
	Lines             []PlanningLineTab
	ActiveOrders      []PlanningOrderCard
	PlannedOrders     []PlanningOrderCard
	CompletedOrders   []PlanningOrderCard
	ShowCompleted     bool
	TotalPlannedUnits int
	FlashMessage      string
	ErrorMessage      string
}

type PlanningAddModalData struct {
	Line     string
	WeekKey  string
	Articles []PlanningArticleOption
}

type PlanningEditModalData struct {
	WeekKey string
	Order   PlanningOrderCard
}

func batchStatusLabel(status string) string {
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

func batchStatusClass(status string) string {
	switch status {
	case "active":
		return "bg-emerald-100 text-emerald-800 dark:bg-emerald-900/50 dark:text-emerald-300"
	case "completed":
		return "bg-blue-100 text-blue-800 dark:bg-blue-900/50 dark:text-blue-300"
	default:
		return "bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300"
	}
}

func valOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "–"
	}
	return v
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func odometerStartStr(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

func seamBadgeClass(seam string) string {
	switch seam {
	case "OK":
		return "bg-emerald-100 text-emerald-800 dark:bg-emerald-900/50 dark:text-emerald-300"
	case "Ej OK", "EJ OK":
		return "bg-red-100 text-red-800 dark:bg-red-900/50 dark:text-red-300"
	default:
		return "bg-slate-100 text-slate-600 dark:bg-slate-800 dark:text-slate-400"
	}
}

func viewToggleClass(active bool) string {
	if active {
		return "rounded-md bg-white dark:bg-slate-700 px-3 py-1.5 text-sm font-semibold text-slate-900 dark:text-white shadow-sm"
	}
	return "rounded-md px-3 py-1.5 text-sm font-medium text-slate-600 dark:text-slate-400 hover:text-slate-900 dark:hover:text-slate-100"
}

func formatIntSV(n int) string {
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

func formatDateStr(s string) string {
	return format.FormatDateString(s)
}

func formatDateTimeStr(s string) string {
	return format.FormatDateTimeString(s)
}

func formatSlashDate(iso string) string {
	s := strings.TrimSpace(iso)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return fmt.Sprintf("%s / %s / %s", s[8:10], s[5:7], s[0:4])
	}
	return valOrDash(s)
}

func lineHeading(line string) string {
	if line == "P01" {
		return "Tappningsrapport P01 PET-linjen"
	}
	return fmt.Sprintf("Tappningsrapport %s Burklinjen", line)
}

func lineSettingStr(m map[string]any, key string) string {
	if m == nil {
		return "–"
	}
	v, ok := m[key]
	if !ok || v == nil {
		return "–"
	}
	s := strings.TrimSpace(fmt.Sprintf("%v", v))
	if s == "" {
		return "–"
	}
	return s
}

func batchCanDiscrepancies(b BatchDetail) (string, string) {
	stopCount, _ := strconv.Atoi(strings.TrimSpace(b.StopCount))
	if stopCount == 0 {
		stopCount, _ = strconv.Atoi(strings.TrimSpace(b.ProducedUnits))
	}
	empPal, _ := strconv.Atoi(strings.TrimSpace(b.EmptiesPallets))
	empLay, _ := strconv.Atoi(strings.TrimSpace(b.EmptiesLayers))
	prodPal, _ := strconv.Atoi(strings.TrimSpace(b.ProductPallets))
	prodDfps, _ := strconv.Atoi(strings.TrimSpace(b.ProductDfps))
	dfpSize := b.BomSnapshot.DFPSize
	dfpsPerPal := b.BomSnapshot.DFPsPerPallet
	if dfpSize == 0 {
		dfpSize = 24
	}
	return production.CalcCanDiscrepancies(
		stopCount,
		empPal,
		empLay,
		b.EmptiesCansPerLayer,
		b.EmptiesLayersPerPal,
		prodPal,
		prodDfps,
		dfpSize,
		dfpsPerPal,
	)
}

func progressPct(produced, total int) int {
	if total <= 0 || produced <= 0 {
		return 0
	}
	pct := (produced*100 + total/2) / total
	if pct > 100 {
		return 100
	}
	return pct
}

func parseIntSafe(s string) int {
	v, _ := strconv.Atoi(strings.TrimSpace(s))
	return v
}
