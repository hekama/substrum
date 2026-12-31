package views

import (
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
	Absences  []production.ShiftAbsence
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
	SelectedLine           string
	ActiveTab              string // "operator" or "history"
	ScopeRestricted        bool
	ScopeUnassigned        bool
	ScopeBlockedOtherShift bool
	AssignedShiftType      string
	AssignedStationRole    string
	Lines                  []LineBadge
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
	ShiftBatches         []BatchDetail
	ShiftStops         []StopRow
	ShiftDeviations    []DeviationRow
	ActiveStop         *StopRow
	LineMachines       []MachineOption
	StaffNames         []string
	PlannedCrew        production.ShiftCrew
	PlannedAbsences    []production.ShiftAbsence
	PlannedTeamName    string
	PlannedHasSchedule bool
	TodayPlannedShifts []PlannedShiftPreview
	RecentBatches            []BatchSummary
	RecentShifts             []ShiftSummary
	OpenChecklists           []ChecklistInstanceView
	ManualChecklistTemplates []ChecklistManualOption
	MachineDebug             MachineDebugData
	FlashMessage             string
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
	ID           int64
	PersonalID   string
	Name         string
	Email        string
	Phone        string
	AppRole      string
	Competencies []string
	IsAdmin      bool
	Active       bool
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
	ID               int64
	StaffID          int64
	PersonalID       string
	Name             string
	StationRole      string
	IsManualOverride bool
}

type RosterAbsenceRow struct {
	ID          int64
	WorkDate    string // YYYY-MM-DD
	StaffID     int64
	StaffName   string
	Line        string
	ShiftType   string
	ReasonCode  string
	ReasonLabel string
	Note        string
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
	Absences   []RosterAbsenceRow
}

type StaffPlannerData struct {
	ActiveTab      string // "schedule", "templates", or "directory"
	IsAdmin        bool
	WeekKey        string
	PrevWeekKey    string
	NextWeekKey    string
	WeekOptions    []WeekOption
	Days           []production.WeekDay
	Teams          []TeamRow
	Cells          map[string]ScheduleCell // key: "YYYY-MM-DD_LINE_SHIFT"
	WeekAbsences   []RosterAbsenceRow
	AbsenceReasons []LookupOption
	Staff          []StaffMemberRow
	ActiveStaff    []StaffMemberRow
	SearchQuery    string
	StatusFilter   string // "active", "inactive", "all"
	Builder        *ScheduleCellModalData
	TeamBuilders   []TeamBuilderCard
	Unassigned     []StaffMemberRow
	FlashMessage   string
	WarningMsg     string
}

type StaffOptionWithConflict struct {
	Member      StaffMemberRow
	Conflict    string // e.g. "B01 FM – Op2" or "Frånvarande: Sjuk"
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
	Unassigned []StaffMemberRow
}

type ScheduleCellModalData struct {
	WeekKey        string
	Date           string
	Line           string
	ShiftType      string
	Cell           ScheduleCell
	Slots          []OpSlotView
	Unassigned     []ScheduleCellMember
	Teams          []TeamRow
	Available      []StaffOptionWithConflict
	AbsenceReasons []LookupOption
	IsAdmin        bool
	InlineTarget   string // "#modal-root"
	WarningMsg     string
	SuccessMsg     string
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

type VeckoprogramEntry struct {
	OrderID          int64
	Line             string
	PlannedDateISO   string
	ShiftCode        string // "FM" | "EM"
	IsContinuation   bool
	BancoArt         string
	ArticleName      string
	Amount           int
	AmountKLabel     string // e.g. "80´" (empty when IsContinuation)
	Status           string // "completed" | "active" | "planned"
	ProgressPct      int
	Produced         int
	EstimatedMinutes int
}

type VeckoprogramDayRow struct {
	WeekdayName       string // "Måndag" .. "Fredag"
	DateISO           string // "2026-12-28"
	DateFormatted     string // "28-12-2026"
	IsFriday          bool
	IsToday           bool
	FMTimeRange       string // "06:00 - 14:30" (Mon-Thu), "06:00 - 12:00" (Fri)
	EMTimeRange       string // "14:30 - 23:00" (Mon-Thu), "12:00 - 18:00" (Fri)
	FMCapacityMinutes int
	EMCapacityMinutes int
	FMUsedMinutes     int
	EMUsedMinutes     int
	FMEntries         []VeckoprogramEntry
	EMEntries         []VeckoprogramEntry
}

type VeckoprogramPageData struct {
	SelectedLine    string
	Lines           []string
	Year            int
	Week            int
	WeekKey         string
	PrevWeekKey     string
	CurrentWeekKey  string
	NextWeekKey     string
	DateSpan        string
	DocURL          string
	LineSpeedUPM    float64
	LineSpeedLabel  string
	TotalOrders     int
	TotalUnits      int
	TotalHoursLabel string
	Days            []VeckoprogramDayRow
	OverflowEntries []VeckoprogramEntry
	IsAdmin         bool
	FlashMessage    string
	ErrorMessage    string
}
