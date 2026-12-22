package main

import (
	"slices"
	"strings"
	"time"
)

const (
	schemaVersion = 1

	sourceWSCN         = "wallstreetcn"
	sourceFaireconomy  = "faireconomy"
	sourceFedRSS       = "fed_rss"
	sourceYahooMarkets = "yahoo_markets"
	sourceCustom       = "custom"
	sourceRecurring    = "recurring"

	marketUSEquity = "us_equity"
	marketUSBond   = "us_bond"
	marketUS10Y    = "us_10y"
	marketGold     = "gold"
	marketHKEquity = "hk_equity"
	marketAShare   = "a_share"

	kindData     = "data"
	kindEvent    = "event"
	kindCatalyst = "catalyst"
	kindPolicy   = "policy"
	kindEarnings = "earnings"
)

// Config holds user-configurable settings from manifest configuration.
type Config struct {
	TriageRules               string   `json:"triage_rules"`
	Regions                   []string `json:"regions"`
	MinImportance             int      `json:"min_importance"`
	RemindDays                int      `json:"remind_days"`
	SyncIntervalMinutes       int      `json:"sync_interval_minutes"`
	WatchThemes               []string `json:"watch_themes"`
	EnableFaireconomyFallback *bool    `json:"enable_faireconomy_fallback"`
	EnableFedRSS              *bool    `json:"enable_fed_rss"`
}

func defaultConfig() Config {
	t := true
	return Config{
		Regions:                   []string{"US", "CN", "EU", "HK"},
		MinImportance:             3,
		RemindDays:                3,
		SyncIntervalMinutes:       60,
		WatchThemes:               defaultWatchThemeNames(),
		EnableFaireconomyFallback: &t,
		EnableFedRSS:              &t,
	}
}

func (c Config) normalized() Config {
	def := defaultConfig()
	if len(c.Regions) == 0 {
		c.Regions = def.Regions
	} else {
		seen := map[string]bool{}
		out := make([]string, 0, len(c.Regions))
		for _, r := range c.Regions {
			code := normalizeRegionCode(r)
			if code != "" && !seen[code] {
				seen[code] = true
				out = append(out, code)
			}
		}
		if len(out) == 0 {
			out = def.Regions
		}
		c.Regions = out
	}
	if c.MinImportance < 1 || c.MinImportance > 4 {
		c.MinImportance = def.MinImportance
	}
	if c.RemindDays < 0 || c.RemindDays > 14 {
		c.RemindDays = def.RemindDays
	}
	if c.SyncIntervalMinutes < 15 || c.SyncIntervalMinutes > 720 {
		c.SyncIntervalMinutes = def.SyncIntervalMinutes
	}
	if len(c.WatchThemes) == 0 {
		c.WatchThemes = def.WatchThemes
	} else {
		seen := map[string]bool{}
		out := make([]string, 0, len(c.WatchThemes))
		for _, t := range c.WatchThemes {
			t = strings.TrimSpace(t)
			if t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
		c.WatchThemes = out
	}
	if c.EnableFaireconomyFallback == nil {
		c.EnableFaireconomyFallback = def.EnableFaireconomyFallback
	}
	if c.EnableFedRSS == nil {
		c.EnableFedRSS = def.EnableFedRSS
	}
	return c
}

func (c Config) allowRegion(code string) bool {
	if code == "GLOBAL" {
		return true
	}
	return slices.Contains(c.Regions, code)
}

func (c Config) faireconomyEnabled() bool {
	return c.EnableFaireconomyFallback == nil || *c.EnableFaireconomyFallback
}

func (c Config) fedRSSEnabled() bool {
	return c.EnableFedRSS == nil || *c.EnableFedRSS
}

func (c Config) matchesWatchTheme(themes []string) bool {
	for _, t := range themes {
		if slices.Contains(c.WatchThemes, t) {
			return true
		}
	}
	return false
}

// Event represents a single macroeconomic data release, policy window, or portfolio catalyst.
type Event struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Region         string   `json:"region"`       // US | CN | EU | HK | JP | UK | GLOBAL
	Kind           string   `json:"kind"`         // data | event | catalyst | policy | earnings
	Source         string   `json:"source"`       // wallstreetcn | faireconomy | fed_rss | custom | recurring
	ScheduledAt    string   `json:"scheduled_at"` // RFC3339 timestamp
	Date           string   `json:"date"`         // YYYY-MM-DD in local timezone
	AllDay         bool     `json:"all_day,omitempty"`
	Importance     int      `json:"importance"` // 1..4
	Actual         string   `json:"actual,omitempty"`
	Forecast       string   `json:"forecast,omitempty"`
	Previous       string   `json:"previous,omitempty"`
	Unit           string   `json:"unit,omitempty"`
	Themes         []string `json:"themes,omitempty"` // matched portfolio themes
	Note           string   `json:"note,omitempty"`
	URL            string   `json:"url,omitempty"`
	Pinned         bool     `json:"pinned,omitempty"`
	Muted          bool     `json:"muted,omitempty"`
	Archived       bool     `json:"archived,omitempty"`
	USEquityImpact *float64 `json:"us_equity_impact,omitempty"` // optional manual override (-3..+3)
	USBondImpact   *float64 `json:"us_bond_impact,omitempty"`   // optional manual override (-3..+3; positive = bond price up / yield down)
	GoldImpact     *float64 `json:"gold_impact,omitempty"`      // optional manual override (-3..+3)
	HKEquityImpact *float64 `json:"hk_equity_impact,omitempty"` // optional manual override (-3..+3)
	AShareImpact   *float64 `json:"a_share_impact,omitempty"`   // optional manual override (-3..+3)
	ImpactNote     string   `json:"impact_note,omitempty"`      // optional custom impact rationale
	RuleID         string   `json:"rule_id,omitempty"`          // set for recurring-generated instances
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

func (e Event) scheduledTime(loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	if e.ScheduledAt != "" {
		if t, err := time.Parse(time.RFC3339, e.ScheduledAt); err == nil {
			return t.In(loc)
		}
	}
	if e.Date != "" {
		if t, err := time.ParseInLocation("2006-01-02", e.Date, loc); err == nil {
			return t.Add(9 * time.Hour)
		}
	}
	return time.Time{}
}

func (e Event) isCustomOrRecurring() bool {
	return e.Source == sourceCustom || e.Source == sourceRecurring
}

func (e Event) hasActual() bool {
	s := strings.TrimSpace(e.Actual)
	return s != "" && s != "-" && s != "--" && s != "待公布"
}

// RecurringRule automatically generates monthly scheduled events (e.g., PBOC LPR on the 20th or Official PMI at month-end).
type RecurringRule struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Region     string   `json:"region"`
	Kind       string   `json:"kind"`
	Importance int      `json:"importance"`
	DayOfMonth int      `json:"day_of_month"` // 1..31, or -1 for last day of month
	Hour       int      `json:"hour"`
	Minute     int      `json:"minute"`
	Themes     []string `json:"themes,omitempty"`
	Note       string   `json:"note,omitempty"`
	Enabled    bool     `json:"enabled"`
}

// ThemeRule maps keywords in event titles/notes to portfolio themes.
type ThemeRule struct {
	Name     string   `json:"name"`
	Keywords []string `json:"keywords"`
}

// SourceSync tracks the health of one external data source.
type SourceSync struct {
	LastAttempt string `json:"last_attempt,omitempty"`
	LastSuccess string `json:"last_success,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	ItemCount   int    `json:"item_count,omitempty"`
}

// MarketPoint is one daily closing quote for a benchmark market index/ETF/yield.
type MarketPoint struct {
	Date  string  `json:"date"`
	Close float64 `json:"close"`
}

// MarketSeries caches recent daily closes for a real market benchmark.
type MarketSeries struct {
	Key       string        `json:"key"`
	Symbol    string        `json:"symbol"`
	Name      string        `json:"name"`
	Unit      string        `json:"unit,omitempty"`
	Latest    float64       `json:"latest"`
	ChangePct float64       `json:"change_pct"`
	UpdatedAt string        `json:"updated_at,omitempty"`
	Points    []MarketPoint `json:"points"`
}

// Data is the persisted root structure in macro-radar.json.
type Data struct {
	SchemaVersion  int                     `json:"schema_version"`
	Seeded         bool                    `json:"seeded"`
	Events         []Event                 `json:"events"`
	RecurringRules []RecurringRule         `json:"recurring_rules"`
	ThemeRules     []ThemeRule             `json:"theme_rules"`
	Markets        map[string]MarketSeries `json:"markets,omitempty"`
	Sources        map[string]SourceSync   `json:"sources,omitempty"`
	LastSyncAt     string                  `json:"last_sync_at,omitempty"`
}

// EventFilter filters event queries across UI, HTTP API, and connector tools.
type EventFilter struct {
	Days          int
	IncludePast   bool
	PastDays      int
	Region        string
	Theme         string
	Kind          string
	Source        string
	MinImportance int
	WatchOnly     bool
	CustomOnly    bool
	ReleasesOnly  bool
	Query         string
	WithArchived  bool
}

// Summary aggregates top-level metrics for dashboard and assistant overview.
type Summary struct {
	TotalActive         int                   `json:"total_active"`
	Upcoming7dCount     int                   `json:"upcoming_7d_count"`
	Upcoming7dHighCount int                   `json:"upcoming_7d_high_count"`
	Upcoming30dCount    int                   `json:"upcoming_30d_count"`
	PortfolioMatchCount int                   `json:"portfolio_match_count"`
	RecentReleaseCount  int                   `json:"recent_release_count"`
	CustomCatalystCount int                   `json:"custom_catalyst_count"`
	ActiveRecurring     int                   `json:"active_recurring"`
	NextFocusTitle      string                `json:"next_focus_title,omitempty"`
	NextFocusDate       string                `json:"next_focus_date,omitempty"`
	NextFocusDays       int                   `json:"next_focus_days"`
	LastSyncAt          string                `json:"last_sync_at,omitempty"`
	Sources             map[string]SourceSync `json:"sources,omitempty"`
}

var regionLabels = map[string]string{
	"US":     "美国",
	"CN":     "中国",
	"EU":     "欧元区",
	"HK":     "香港",
	"JP":     "日本",
	"UK":     "英国",
	"GLOBAL": "全球",
}

var kindLabels = map[string]string{
	kindData:     "宏观数据",
	kindEvent:    "重磅事件",
	kindCatalyst: "持仓催化",
	kindPolicy:   "政策会议",
	kindEarnings: "财报/经营",
}

func regionLabel(code string) string {
	if lbl, ok := regionLabels[code]; ok {
		return lbl
	}
	if code == "" {
		return "全球"
	}
	return code
}

func kindLabel(kind string) string {
	if lbl, ok := kindLabels[kind]; ok {
		return lbl
	}
	return "事件"
}

func normalizeRegionCode(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "US", "USD", "USA", "美国":
		return "US"
	case "CN", "CH", "CNY", "CHN", "中国":
		return "CN"
	case "EU", "TE", "EUR", "EZ", "EMU", "EA", "欧元区", "欧盟":
		return "EU"
	case "HK", "HKD", "HKG", "香港", "中国香港":
		return "HK"
	case "JP", "JN", "JPY", "JPN", "日本":
		return "JP"
	case "UK", "GB", "GBP", "GBR", "英国":
		return "UK"
	case "ALL", "GLOBAL", "全球":
		return "GLOBAL"
	default:
		return strings.ToUpper(strings.TrimSpace(raw))
	}
}

func normalizeKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case kindData, "fd", "indicator", "宏观数据":
		return kindData
	case kindEvent, "fe", "重磅事件":
		return kindEvent
	case kindCatalyst, "持仓催化", "催化":
		return kindCatalyst
	case kindPolicy, "政策", "政策会议":
		return kindPolicy
	case kindEarnings, "财报", "产销", "经营":
		return kindEarnings
	default:
		return kindCatalyst
	}
}

func starsText(n int) string {
	if n < 1 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	return strings.Repeat("★", n)
}
