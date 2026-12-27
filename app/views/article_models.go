package views

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"substrum/internal/production"
)

type ArticleDetail struct {
	ID              int64
	BancoArt        string
	CustomerArt     string
	Name            string
	NamePrint       string
	BatchPrefix     string
	Brand           string
	ProductType     string
	CompatibleLines []string
	Status          string
	Active          bool

	GTIN          string
	GTINDfp       string
	GTINPallet    string
	BBDays        int
	BBFPreview    string
	JulianToday   string
	IsFazer       bool
	ProductSizeML string
	CanType       string
	LidType       string
	DFPTray       string
	DFPSize       int
	DFPsPerPallet int
	UnitsPerPal   int
	PalletType    string

	CO2Nominal   string
	BrixNominal  string
	PasteurTemp  string
	LineSettings map[string]any
	L1CO2        string
	L1Mixer      string
	L2CO2        string
	L2Mixer      string
	L2Water      string

	QualitySpecs   production.QualitySpecs
	BrixSpec       production.TargetSpec
	CO2Spec        production.TargetSpec
	PasteurSpec    production.TargetSpec
	PHSpec         production.TargetSpec
	FillHeightSpec production.TargetSpec

	RecipeItems   []production.BomItem
	RecipeFile    string
	RecipeLink    *production.RecipeLink
	LogotypeImage string
	HasCanLabel   bool
	CanLabelName  string
	CanLabelImage string

	Notes      string
	Editor     string
	CreatedAt  string
	UpdatedAt  string
	ChangeLogs []ArticleChangeLogRow
}

type ArticleBrandGroup struct {
	Brand    string
	Articles []ArticleDetail
}

type ArticleWeekOrder struct {
	ID       int64
	BancoArt string
	Name     string
	Comment  string
	Amount   int
	Result   int
	Line     string
	Status   string
	Week     int
	Year     int
}

type ArticleChangeLogRow struct {
	ID        int64
	TableName string
	RecordID  string
	Action    string
	OldValue  string
	NewValue  string
	ChangedBy string
	ChangedAt string
}

type ArticleFilter struct {
	Tab          string // "all", "validate", "production", "changelog"
	Query        string
	ProductType  string // "ALL", "ALU", "PET"
	Line         string // "ALL", "B01", "B02", "P01"
	Brand        string // "ALL" or exact brand
	Status       string // "ALL", "Godkänd", "Granskad", "Utkast"
	ShowArchived bool
	ViewMode     string // "cards", "table"
	ProdLine     string // "ALL", "B01", "B02", "P01"
}

type ArticleListData struct {
	Filter           ArticleFilter
	Articles         []ArticleDetail
	Groups           []ArticleBrandGroup
	TotalActive      int
	UnvalidatedCount int
	Brands           []string
	WeekOrders       []ArticleWeekOrder
	CurrentWeek      int
	CurrentYear      int
	ChangeLogs       []ArticleChangeLogRow
	FlashMessage     string
	ErrorMessage     string
}

type ArticleFormData struct {
	Mode         string // "create", "update", "clone"
	SourceArt    string
	Title        string
	Article      ArticleDetail
	Brands       []string
	Lids         []string
	DFPTrays     []string
	DFPSizes     []int
	CanOptions   []string
	ErrorMessage string
}

func articlePath(bancoArt string) string {
	return "/articles/" + url.PathEscape(bancoArt)
}

func articleStatusBadgeClass(status string) string {
	switch status {
	case "Godkänd":
		return "bg-emerald-100 text-emerald-800 dark:bg-emerald-900/50 dark:text-emerald-300"
	case "Granskad":
		return "bg-amber-100 text-amber-800 dark:bg-amber-900/50 dark:text-amber-300"
	default:
		return "bg-red-100 text-red-800 dark:bg-red-900/50 dark:text-red-300"
	}
}

func articleNumberTextClass(status string) string {
	switch status {
	case "Godkänd":
		return "text-emerald-700 dark:text-emerald-400"
	case "Granskad":
		return "text-amber-700 dark:text-amber-400"
	default:
		return "text-red-700 dark:text-red-400"
	}
}

func productTypeBadgeClass(pt string) string {
	if strings.EqualFold(pt, "PET") {
		return "bg-emerald-100 text-emerald-800 dark:bg-emerald-900/50 dark:text-emerald-300"
	}
	return "bg-sky-100 text-sky-800 dark:bg-sky-900/50 dark:text-sky-300"
}

func hasLine(lines []string, target string) bool {
	for _, l := range lines {
		if l == target {
			return true
		}
	}
	return false
}

func optFloatStr(v *float64) string {
	if v == nil {
		return ""
	}
	s := strconv.FormatFloat(*v, 'f', 2, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s
}

func bomItemTypeLabel(t string) string {
	switch t {
	case "packaging":
		return "Förpackning"
	case "other":
		return "Övrigt"
	default:
		return "Ingrediens"
	}
}

func bomItemTypeBadgeClass(t string) string {
	switch t {
	case "packaging":
		return "bg-amber-100 text-amber-800 dark:bg-amber-900/50 dark:text-amber-300"
	case "other":
		return "bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300"
	default:
		return "bg-sky-100 text-sky-800 dark:bg-sky-900/50 dark:text-sky-300"
	}
}

func articleTabURL(f ArticleFilter, tab string) string {
	v := url.Values{}
	if tab != "" && tab != "all" {
		v.Set("tab", tab)
	}
	if f.ViewMode == "table" {
		v.Set("view", "table")
	}
	if len(v) == 0 {
		return "/"
	}
	return "/?" + v.Encode()
}

func articleSearchQueryURL(f ArticleFilter) string {
	v := url.Values{}
	if f.Tab != "" && f.Tab != "all" {
		v.Set("tab", f.Tab)
	}
	if f.Query != "" {
		v.Set("q", f.Query)
	}
	if f.ProductType != "" && f.ProductType != "ALL" {
		v.Set("type", f.ProductType)
	}
	if f.Line != "" && f.Line != "ALL" {
		v.Set("line", f.Line)
	}
	if f.Brand != "" && f.Brand != "ALL" {
		v.Set("brand", f.Brand)
	}
	if f.Status != "" && f.Status != "ALL" {
		v.Set("status", f.Status)
	}
	if f.ShowArchived {
		v.Set("archived", "1")
	}
	if f.ViewMode == "table" {
		v.Set("view", "table")
	}
	if len(v) == 0 {
		return "/articles/search"
	}
	return "/articles/search?" + v.Encode()
}

func formatKAmount(amount int) string {
	if amount <= 0 {
		return "–"
	}
	if amount >= 1000 {
		return fmt.Sprintf("%dk", (amount+500)/1000)
	}
	return formatIntSV(amount)
}

func articleFormAlpineData(a ArticleDetail) string {
	return fmt.Sprintf(`{
		gtin: %q,
		gtinDfp: %q,
		gtinPallet: %q,
		bbDays: %d,
		dfpSize: %d,
		dfpsPerPallet: %d,
		hasCanLabel: %t,
		bomItems: %s,
		validEan13(raw) {
			const s = (raw || '').trim();
			if (!s || s === '0000000000000') return true;
			if (!/^\d{13}$/.test(s)) return false;
			let sum = 0;
			for (let i = 0; i < 12; i++) sum += Number(s[i]) * (i %% 2 === 0 ? 1 : 3);
			return ((10 - (sum %% 10)) %% 10) === Number(s[12]);
		},
		validGtin13Or14(raw) {
			const s = (raw || '').trim();
			if (!s || s === '0' || s === '0000000000000' || s === '00000000000000') return true;
			if (!/^\d{13,14}$/.test(s)) return false;
			const p = s.length === 13 ? '0' + s : s;
			let sum = 0;
			for (let i = 0; i < 13; i++) sum += Number(p[i]) * (i %% 2 === 0 ? 3 : 1);
			return ((10 - (sum %% 10)) %% 10) === Number(p[13]);
		},
		calcBBF() {
			const days = Number(this.bbDays) > 0 ? Number(this.bbDays) : 546;
			const d = new Date();
			d.setDate(d.getDate() + days);
			return String(d.getDate()).padStart(2, '0') + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + d.getFullYear();
		},
		unitsPerPallet() {
			const a = Number(this.dfpSize) || 0;
			const b = Number(this.dfpsPerPallet) || 0;
			return a > 0 && b > 0 ? (a * b).toLocaleString('sv-SE') + ' st/pall' : '';
		},
		addBomItem() {
			this.bomItems.push({ item_type: 'ingredient', code: '', name: '', quantity: '', unit: '', notes: '' });
		},
		removeBomItem(idx) {
			this.bomItems.splice(idx, 1);
		}
	}`, a.GTIN, a.GTINDfp, a.GTINPallet, a.BBDays, a.DFPSize, a.DFPsPerPallet, a.HasCanLabel, bomItemsJSON(a.RecipeItems))
}
