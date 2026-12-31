package views

import (
	"fmt"
	"sort"
	"strings"
)

// ChecklistItemDef represents a single item inside checklist_templates.items or
// checklists.template_snapshot->'items'.
type ChecklistItemDef struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Section  string   `json:"section,omitempty"`
	Type     string   `json:"type"` // ok_nok, number, text, boolean
	Unit     string   `json:"unit,omitempty"`
	Min      *float64 `json:"min,omitempty"`
	Max      *float64 `json:"max,omitempty"`
	Required bool     `json:"required"`
}

// ChecklistTemplateView is the admin view model for a checklist_templates row.
type ChecklistTemplateView struct {
	ID                int64
	Code              string
	Name              string
	Category          string
	TriggerEvent      string
	TriggerFilter     map[string]any
	TriggerFilterJSON string
	ApplicableLines   []string
	IsBlocking        bool
	RequiresSign      bool
	IsActive          bool
	Items             []ChecklistItemDef
	ItemsJSON         string
	InstanceCount     int
	UpdatedAt         string

	// Parsed convenience fields for the visual trigger filter editor
	FilterShiftType    string
	FilterActivityCode string
	FilterPhaseCode    string
	FilterBrand        string
	FilterBancoArt     string
}

// ChecklistInstanceView is the admin view model for a checklists instance row.
type ChecklistInstanceView struct {
	ID           int64
	TemplateID   *int64
	TemplateCode string
	Category     string
	Line         string
	ShiftID      *int64
	ShiftRef     string
	BatchID      *int64
	BatchNumber  string
	StopID       *int64
	Status       string
	IsBlocking   bool
	Title        string
	RequiresSign bool
	Items        []ChecklistItemDef
	Responses    map[string]any
	CompletedBy  string
	SignatureSVG string
	Comment      string
	CreatedAt    string
	CompletedAt  string
}

// ChecklistTargetOption represents a shift or batch selectable as target for a one-off checklist.
type ChecklistTargetOption struct {
	ID     int64
	Line   string
	Label  string
	Active bool
}

// ChecklistManualOption represents an active template operators can manually start on a shift.
type ChecklistManualOption struct {
	ID           int64
	Code         string
	Name         string
	Category     string
	TriggerEvent string
}

// ChecklistsAdminData powers /checklists.
type ChecklistsAdminData struct {
	ActiveTab       string // templates, oneoff, instances
	Templates       []ChecklistTemplateView
	EditingTemplate *ChecklistTemplateView
	ShowNewEditor   bool
	Instances       []ChecklistInstanceView
	OpenCount       int
	Activities      []LookupOption
	Phases          []LookupOption
	Brands          []string
	Shifts          []ChecklistTargetOption
	Batches         []ChecklistTargetOption
	DefaultLine     string
	Flash           string
	Error           string
}

func ChecklistTriggerLabel(ev string) string {
	switch strings.TrimSpace(ev) {
	case "shift_start":
		return "Skiftstart"
	case "batch_start":
		return "Batchstart"
	case "between_batch_phase":
		return "Mellan batcher (Skölj/CIP)"
	case "handover":
		return "Skiftöverlämning"
	case "manual":
		return "Manuell / Engångsmall"
	default:
		if ev == "" {
			return "—"
		}
		return ev
	}
}

func ChecklistCategoryLabel(cat string) string {
	switch strings.TrimSpace(cat) {
	case "shift_start":
		return "Skiftstart"
	case "batch_start":
		return "Batchstart"
	case "rinse":
		return "Sköljning"
	case "cip":
		return "CIP"
	case "atp":
		return "ATP"
	case "handover":
		return "Överlämning"
	case "cleaning":
		return "Städ & hygien"
	case "customer_qa":
		return "Kundkrav / QA"
	case "adhoc":
		return "Stickprov / Engångs"
	default:
		if cat == "" {
			return "Allmän"
		}
		return cat
	}
}

func ChecklistStatusLabel(status string) string {
	switch strings.TrimSpace(status) {
	case "open":
		return "Öppen"
	case "completed":
		return "Godkänd"
	case "failed":
		return "Avvikelse"
	case "skipped":
		return "Överhoppad"
	default:
		return status
	}
}

func ChecklistStatusBadgeClass(status string) string {
	switch strings.TrimSpace(status) {
	case "open":
		return "bg-sky-100 text-sky-800 dark:bg-sky-900/50 dark:text-sky-300"
	case "completed":
		return "bg-emerald-100 text-emerald-800 dark:bg-emerald-900/50 dark:text-emerald-300"
	case "failed":
		return "bg-rose-100 text-rose-800 dark:bg-rose-900/50 dark:text-rose-300"
	case "skipped":
		return "bg-slate-200 text-slate-700 dark:bg-slate-700 dark:text-slate-300"
	default:
		return "bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300"
	}
}

func ChecklistItemTypeLabel(typ string) string {
	switch strings.TrimSpace(typ) {
	case "ok_nok":
		return "OK / Ej OK"
	case "number":
		return "Mätvärde"
	case "text":
		return "Fritext"
	case "boolean", "checkbox":
		return "Ja / Nej"
	default:
		return typ
	}
}

func ChecklistFilterBadges(filter map[string]any, activities, phases []LookupOption) []string {
	if len(filter) == 0 {
		return nil
	}
	actMap := make(map[string]string, len(activities))
	for _, a := range activities {
		actMap[a.Code] = a.Label
	}
	phaseMap := make(map[string]string, len(phases))
	for _, p := range phases {
		phaseMap[p.Code] = p.Label
	}

	keys := make([]string, 0, len(filter))
	for k := range filter {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(keys))
	for _, k := range keys {
		v := strings.TrimSpace(fmt.Sprintf("%v", filter[k]))
		if v == "" || v == "<nil>" {
			continue
		}
		switch k {
		case "shift_type":
			out = append(out, "Skift: "+v)
		case "activity_code":
			if lbl, ok := actMap[v]; ok {
				out = append(out, "Aktivitet: "+lbl)
			} else {
				out = append(out, "Aktivitet: "+v)
			}
		case "phase_code":
			if lbl, ok := phaseMap[v]; ok {
				out = append(out, "Fas: "+lbl)
			} else {
				out = append(out, "Fas: "+v)
			}
		case "brand":
			out = append(out, "Kund/Varumärke: "+v)
		case "banco_art":
			out = append(out, "Artikel: "+v)
		default:
			out = append(out, fmt.Sprintf("%s: %s", k, v))
		}
	}
	return out
}

func HasLine(lines []string, line string) bool {
	for _, l := range lines {
		if strings.EqualFold(strings.TrimSpace(l), line) {
			return true
		}
	}
	return false
}

func ChecklistResponseString(responses map[string]any, key string) string {
	if responses == nil {
		return ""
	}
	v, ok := responses[key]
	if !ok || v == nil {
		return ""
	}
	switch val := v.(type) {
	case bool:
		if val {
			return "Ja"
		}
		return "Nej"
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", val))
	}
}
