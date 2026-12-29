package views

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"substrum/internal/format"
	"substrum/internal/production"
)

const inputClass = "w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 text-slate-900 dark:text-slate-100 px-2.5 py-2"

func batchStatusLabel(status string) string {
	return production.BatchStatusLabel(status)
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
	return format.ValOrDash(v)
}

func intOrDash(n int) string {
	if n <= 0 {
		return "–"
	}
	return strconv.Itoa(n)
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func firstOrDefault(v, fallback string) string {
	return firstNonEmptyStr(v, fallback)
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

func activeRowClass(active bool) string {
	if !active {
		return "bg-slate-50/70 dark:bg-slate-900/50 opacity-65"
	}
	return "hover:bg-slate-50 dark:hover:bg-slate-800/50"
}

func formatIntSV(n int) string {
	return format.FormatIntSV(n)
}

func formatDateStr(s string) string {
	return format.FormatDateString(s)
}

func formatDateTimeStr(s string) string {
	return format.FormatDateTimeString(s)
}

func lineHeading(line string) string {
	return production.LineHeading(line)
}

func progressPct(produced, total int) int {
	return production.ProgressPct(produced, total)
}

func parseIntSafe(s string) int {
	v, _ := strconv.Atoi(strings.TrimSpace(s))
	return v
}

func urlQueryEscape(s string) string {
	return url.QueryEscape(s)
}

func cellBgColor(c string) string {
	if c == "" {
		return "#334155"
	}
	return c
}

func bomItemsJSON(items []production.BomItem) string {
	if len(items) == 0 {
		return "[]"
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func frozenBomLidName(snap production.BomSnapshot) string {
	if s := strings.TrimSpace(snap.LidType); s != "" {
		return s
	}
	for _, item := range snap.RecipeItems {
		if strings.EqualFold(strings.TrimSpace(item.ItemType), "packaging") {
			lower := strings.ToLower(item.Name)
			if strings.Contains(lower, "lock") || strings.Contains(lower, "lid") || strings.Contains(lower, "end") || strings.Contains(lower, "kork") {
				if name := strings.TrimSpace(item.Name); name != "" {
					return name
				}
			}
		}
	}
	return ""
}

func compareExpectedAttrs(expected string) templ.Attributes {
	trimmed := strings.TrimSpace(expected)
	if trimmed == "" {
		return nil
	}
	return templ.Attributes{"compare-expected": trimmed}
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
