package production

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	AppRoles     = []string{"admin", "planner", "qa", "op1", "op2", "wh", "warehouse", "viewer"}
	StationRoles = []string{"p01", "p02", "p03", "p04", "mixer", "warehouse"}
	TeamPalette  = []string{
		"#2563eb", "#16a34a", "#9333ea", "#ea580c",
		"#0891b2", "#be123c", "#4f46e5", "#0d9488",
	}
)

var swedishWeekdays = []string{"Mån", "Tis", "Ons", "Tor", "Fre", "Lör", "Sön"}

type WeekDay struct {
	ISO          string
	ShortLabel   string
	WeekdayIndex int // 0 = Mån .. 6 = Sön
}

type PlannedMember struct {
	StaffID     int64
	PersonalID  string
	Name        string
	Email       string
	StationRole string
}

// OpPosition describes a structured crew position on a production line.
// Code matches PostgreSQL's canonical station_role ('p01'..'p04', 'mixer', 'warehouse').
// p01 / Op1 is always Skiftledare (Shift Leader).
type OpPosition struct {
	Code          string
	OpLabel       string
	RoleTitle     string
	DisplayLabel  string
	IsShiftLeader bool
	Required      bool
}

var AllOpPositions = []OpPosition{
	{Code: "p01", OpLabel: "Op1", RoleTitle: "Skiftledare · Tappförare", DisplayLabel: "Op1 (Skiftledare)", IsShiftLeader: true, Required: true},
	{Code: "p02", OpLabel: "Op2", RoleTitle: "Pack / Kartongvikare", DisplayLabel: "Op2 (Pack)", IsShiftLeader: false, Required: true},
	{Code: "p03", OpLabel: "Op3", RoleTitle: "Avrymmare / Pall", DisplayLabel: "Op3 (Avrymmare)", IsShiftLeader: false, Required: true},
	{Code: "p04", OpLabel: "Op4", RoleTitle: "Extra operatör", DisplayLabel: "Op4 (Extra)", IsShiftLeader: false, Required: false},
	{Code: "mixer", OpLabel: "Blandare", RoleTitle: "Mix / Beredning", DisplayLabel: "Blandare (Mix)", IsShiftLeader: false, Required: true},
	{Code: "warehouse", OpLabel: "Truck", RoleTitle: "Truck / Lager", DisplayLabel: "Truck / Lager", IsShiftLeader: false, Required: false},
}

// NormalizeStationRole converts canonical or legacy station role strings to PostgreSQL's
// canonical snake/lowercase codes ('p01'..'p04', 'mixer', 'warehouse').
func NormalizeStationRole(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "p01", "op1":
		return "p01", true
	case "p02", "op2":
		return "p02", true
	case "p03", "op3":
		return "p03", true
	case "p04", "op4":
		return "p04", true
	case "mixer", "blandare":
		return "mixer", true
	case "warehouse", "truck":
		return "warehouse", true
	default:
		return "", false
	}
}

// PositionsForLine returns the ordered OP positions for a production line.
func PositionsForLine(line string) []OpPosition {
	if line == "P01" {
		// PET line uses Op1 (Skiftledare), Op2, Op3, Blandare, Truck (Op4 optional)
		return []OpPosition{
			AllOpPositions[0],
			AllOpPositions[1],
			AllOpPositions[2],
			AllOpPositions[4],
			AllOpPositions[5],
			AllOpPositions[3],
		}
	}
	return AllOpPositions
}

// IsShiftLeaderRole returns true when the station role represents Op1 (Skiftledare).
func IsShiftLeaderRole(role string) bool {
	norm, ok := NormalizeStationRole(role)
	return ok && norm == "p01"
}

func findOpPosition(role string) (OpPosition, bool) {
	norm, ok := NormalizeStationRole(role)
	if !ok {
		return OpPosition{}, false
	}
	for _, p := range AllOpPositions {
		if p.Code == norm {
			return p, true
		}
	}
	return OpPosition{}, false
}

// StationRoleShortOp returns the concise OP code ("Op1", "Op2", ..., "Blandare", "Truck").
func StationRoleShortOp(role string) string {
	if p, ok := findOpPosition(role); ok {
		return p.OpLabel
	}
	return role
}

// StationRoleDisplay returns the full Swedish position label ("Op1 (Skiftledare)", etc.).
func StationRoleDisplay(role string) string {
	if p, ok := findOpPosition(role); ok {
		return p.DisplayLabel
	}
	return role
}

// ShiftLeader returns the assigned Op1 (Skiftledare) name for a ShiftCrew.
func (c ShiftCrew) ShiftLeader() string {
	return strings.TrimSpace(c.P01)
}

func IsValidAppRole(role string) bool {
	return slices.Contains(AppRoles, role)
}

func IsValidStationRole(role string) bool {
	if strings.TrimSpace(role) == "" {
		return true
	}
	_, ok := NormalizeStationRole(role)
	return ok
}

func StationRoleOrder(role string) int {
	norm, ok := NormalizeStationRole(role)
	if !ok {
		return 99
	}
	if i := slices.Index(StationRoles, norm); i >= 0 {
		return i
	}
	return 99
}

func AppRoleLabel(role string) string {
	switch role {
	case "admin":
		return "Admin"
	case "planner":
		return "Planerare"
	case "qa":
		return "Kvalitet (QA)"
	case "op1":
		return "Operatör P01"
	case "op2":
		return "Operatör P02"
	case "wh":
		return "Lager / Truck"
	case "warehouse":
		return "Lager (Fullgods)"
	case "viewer":
		return "Läsbehörighet"
	default:
		return role
	}
}

func ShiftTimeRange(shiftType string) string {
	switch shiftType {
	case "FM":
		return "06:00–14:30"
	case "DAG":
		return "07:00–15:30"
	case "EM":
		return "14:30–23:00"
	default:
		return ""
	}
}

// AlternateShiftType swaps FM <-> EM for alternating weekly shift schedules while keeping DAG unchanged.
func AlternateShiftType(shiftType string) string {
	switch shiftType {
	case "FM":
		return "EM"
	case "EM":
		return "FM"
	default:
		return shiftType
	}
}

// ParseISOWeekKey parses "YYYY-Www" (e.g. "2026-W52").
func ParseISOWeekKey(key string) (year, week int, ok bool) {
	s := strings.TrimSpace(strings.ToUpper(key))
	parts := strings.Split(s, "-W")
	if len(parts) != 2 {
		return 0, 0, false
	}
	y, err1 := strconv.Atoi(parts[0])
	w, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || y < 2000 || y > 2100 || w < 1 || w > 53 {
		return 0, 0, false
	}
	return y, w, true
}

// FormatISOWeekKey formats (year, week) as "YYYY-Www".
func FormatISOWeekKey(year, week int) string {
	return fmt.Sprintf("%04d-W%02d", year, week)
}

// MondayOfISOWeek returns the UTC midnight Date of Monday for the given ISO year/week.
func MondayOfISOWeek(year, week int) time.Time {
	jan4 := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC)
	dow := int(jan4.Weekday())
	if dow == 0 {
		dow = 7
	}
	week1Mon := jan4.AddDate(0, 0, -(dow - 1))
	return week1Mon.AddDate(0, 0, (week-1)*7)
}

// WeekDays returns the 7 days (Mon..Sun) of the given ISO week.
func WeekDays(year, week int) []WeekDay {
	mon := MondayOfISOWeek(year, week)
	days := make([]WeekDay, 7)
	for i := 0; i < 7; i++ {
		d := mon.AddDate(0, 0, i)
		days[i] = WeekDay{
			ISO:          d.Format("2006-01-02"),
			ShortLabel:   fmt.Sprintf("%s %02d/%02d", swedishWeekdays[i], d.Day(), int(d.Month())),
			WeekdayIndex: i,
		}
	}
	return days
}

// ShiftWeek moves (year, week) forward or backward by deltaWeeks and returns the resulting ISO (year, week).
func ShiftWeek(year, week, deltaWeeks int) (int, int) {
	mon := MondayOfISOWeek(year, week).AddDate(0, 0, deltaWeeks*7)
	return mon.ISOWeek()
}

// BuildShiftCrewFromMembers converts scheduled members for a shift slot into a ShiftCrew struct
// for pre-filling Batchlogg's shift-start wizard.
func BuildShiftCrewFromMembers(members []PlannedMember) ShiftCrew {
	byRole := map[string][]string{}
	for _, m := range members {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			continue
		}
		if norm, ok := NormalizeStationRole(m.StationRole); ok {
			byRole[norm] = append(byRole[norm], name)
		}
	}

	return ShiftCrew{
		P01:       strings.Join(byRole["p01"], ", "),
		P02:       strings.Join(byRole["p02"], ", "),
		P03:       strings.Join(byRole["p03"], ", "),
		P04:       strings.Join(byRole["p04"], ", "),
		Mixer:     strings.Join(byRole["mixer"], ", "),
		Warehouse: strings.Join(byRole["warehouse"], ", "),
	}
}
