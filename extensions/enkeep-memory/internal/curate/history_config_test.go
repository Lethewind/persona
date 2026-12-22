package curate

import (
	"testing"
	"time"
)

func TestHistoryLaneDefaults(t *testing.T) {
	h := DefaultHistoryLane()
	if h.Enabled {
		t.Fatal("history lane must default to disabled (zero intrusion)")
	}
	if !h.Shadow {
		t.Fatal("shadow must default to true for the observation period")
	}
	if h.HistoryHorizon != "" {
		t.Fatalf("public default horizon must be empty (no personal epoch date), got %q", h.HistoryHorizon)
	}
	wantWindows := []string{DefaultHistoryWindowNight, DefaultHistoryWindowAfter}
	if len(h.Windows) != len(wantWindows) || h.Windows[0] != wantWindows[0] || h.Windows[1] != wantWindows[1] {
		t.Fatalf("default windows = %v, want %v", h.Windows, wantWindows)
	}
	if h.MaxConcurrency != 2 || h.MaxRPM != 8 || h.MaxCallsPerNight != 800 ||
		h.MaxBytesPerNight != 30<<20 || h.MaxDaysPerNight != 60 {
		t.Fatalf("default budgets/limits wrong: %+v", h)
	}
	d := Defaults()
	if d.HistoryLane.Enabled || d.HistoryLane.MaxRPM != h.MaxRPM {
		t.Fatalf("Defaults() must carry DefaultHistoryLane: %+v", d.HistoryLane)
	}
}

func TestParseHistoryWindow(t *testing.T) {
	cases := []struct {
		w          string
		start, end int
		ok         bool
	}{
		{"00:30-02:45", 30, 165, true},
		{"13:00-17:00", 780, 1020, true},
		{" 09:05 - 09:10 ", 545, 550, true},
		{"00:00-23:59", 0, 1439, true},
		{"02:45-00:30", 0, 0, false}, // overnight ranges are not accepted
		{"24:00-25:00", 0, 0, false},
		{"03:30", 0, 0, false},
		{"", 0, 0, false},
		{"ab:cd-ef:gh", 0, 0, false},
	}
	for _, tc := range cases {
		s, e, ok := ParseHistoryWindow(tc.w)
		if ok != tc.ok || (ok && (s != tc.start || e != tc.end)) {
			t.Errorf("ParseHistoryWindow(%q) = (%d,%d,%v), want (%d,%d,%v)", tc.w, s, e, ok, tc.start, tc.end, tc.ok)
		}
	}
}

func TestHistoryLaneValidateRejectsBadShape(t *testing.T) {
	base := DefaultHistoryLane()
	bad := []HistoryLaneConfig{
		func() HistoryLaneConfig { h := base; h.HistoryHorizon = "2026/03/01"; return h }(),
		func() HistoryLaneConfig { h := base; h.HistoryHorizon = "2026-13-01"; return h }(),
		func() HistoryLaneConfig { h := base; h.Windows = []string{"nonsense"}; return h }(),
		func() HistoryLaneConfig { h := base; h.Windows = []string{"10:00-09:00"}; return h }(),
		func() HistoryLaneConfig {
			h := base
			h.Windows = make([]string, DefaultHistoryMaxWindows+1)
			for i := range h.Windows {
				h.Windows[i] = "00:00-01:00"
			}
			return h
		}(),
		func() HistoryLaneConfig { h := base; h.Sources = []string{"bad source!"}; return h }(),
		func() HistoryLaneConfig { h := base; h.Sources = []string{""}; return h }(),
	}
	for i, h := range bad {
		if err := h.Validate(); err == nil {
			t.Errorf("bad case %d should fail validation: %+v", i, h)
		}
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
}

func TestHistoryLaneNormalizeClampsAndDedups(t *testing.T) {
	h := HistoryLaneConfig{
		Enabled:          true,
		Shadow:           false,
		Sources:          []string{"Lark", "lark", " openwechat ", "", "*"},
		HistoryHorizon:   " 2026-03-01 ",
		Windows:          []string{"13:00-17:00", "13:00-17:00", "00:30-02:45", "bad"},
		MaxConcurrency:   99,
		MaxRPM:           999,
		MaxCallsPerNight: 999999,
		MaxBytesPerNight: 99 << 30,
		MaxDaysPerNight:  99999,
	}
	n := h.Normalize()
	if n.MaxConcurrency != HistoryConcurrencyCap || n.MaxRPM != HistoryRPMCap {
		t.Errorf("sub-limits not clamped: conc=%d rpm=%d", n.MaxConcurrency, n.MaxRPM)
	}
	if n.MaxCallsPerNight != HistoryCallsBudgetCap || n.MaxBytesPerNight != HistoryBytesBudgetCap ||
		n.MaxDaysPerNight != HistoryDaysBudgetCap {
		t.Errorf("budgets not clamped: %+v", n)
	}
	if n.HistoryHorizon != "2026-03-01" {
		t.Errorf("horizon not trimmed: %q", n.HistoryHorizon)
	}
	// Case-insensitive de-dup of sources keeps the first spelling; "*" stays.
	if len(n.Sources) != 3 || n.Sources[0] != "Lark" || n.Sources[1] != "openwechat" || n.Sources[2] != "*" {
		t.Errorf("sources normalize = %v", n.Sources)
	}
	// Valid windows de-duplicated and invalid dropped.
	if len(n.Windows) != 2 {
		t.Errorf("windows normalize = %v, want 2 unique valid", n.Windows)
	}
	// Out-of-range low values clamp to the floor for concurrency/rpm; budgets keep 0 (unlimited).
	low := HistoryLaneConfig{MaxConcurrency: 0, MaxRPM: 0, MaxCallsPerNight: 0, MaxBytesPerNight: 0, MaxDaysPerNight: 0}.Normalize()
	if low.MaxConcurrency != 1 || low.MaxRPM != 1 {
		t.Errorf("floor clamp wrong: conc=%d rpm=%d", low.MaxConcurrency, low.MaxRPM)
	}
	if low.MaxCallsPerNight != 0 || low.MaxBytesPerNight != 0 || low.MaxDaysPerNight != 0 {
		t.Errorf("zero budgets must mean unlimited, got %+v", low)
	}
	// Absent windows (nil) get the defaults; an explicit empty list stays empty.
	if got := (HistoryLaneConfig{}).Normalize().Windows; len(got) != 2 {
		t.Errorf("nil windows should default, got %v", got)
	}
	empty := DefaultHistoryLane()
	empty.Windows = []string{}
	if got := empty.Normalize().Windows; len(got) != 0 {
		t.Errorf("explicit empty windows must stay empty, got %v", got)
	}
}

func TestParseConfigHistoryLane(t *testing.T) {
	// Omitted block: defaults, disabled.
	c, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.HistoryLane.Enabled || !c.HistoryLane.Shadow || c.HistoryLane.MaxRPM != 8 {
		t.Fatalf("omitted history_lane should take defaults: %+v", c.HistoryLane)
	}
	// Partial block overrides only given fields; numeric extremes are clamped.
	// The history lane widens the lane's PRIVATE limiter caps to concurrency 8 / RPM 60
	// (defaults stay 2 / 8); max_tokens below the 8192 floor is raised.
	raw := `{"history_lane":{"enabled":true,"shadow":false,"mode":"pilot",
		"model":"synth-lane-model-2026","effort":"low","max_tokens":4096,
		"history_horizon":"2026-03-01",
		"sources":["lark"],"windows":["01:00-02:00"],"max_concurrency":50,"max_rpm":999,
		"max_calls_per_night":50000,"max_bytes_per_night":2000000000,"max_days_per_night":5000,
		"pilot_months":["2026-03"]}}`
	c, err = ParseConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	h := c.HistoryLane
	if !h.Enabled || h.Shadow || h.Mode != HistoryModePilot ||
		h.Model != "synth-lane-model-2026" || h.Effort != HistoryEffortLow ||
		h.MaxTokens != HistoryMaxTokensFloor ||
		h.HistoryHorizon != "2026-03-01" ||
		len(h.PilotMonths) != 1 || h.PilotMonths[0] != "2026-03" ||
		len(h.Sources) != 1 || h.Sources[0] != "lark" || len(h.Windows) != 1 || h.Windows[0] != "01:00-02:00" {
		t.Fatalf("partial override lost: %+v", h)
	}
	if h.MaxConcurrency != HistoryConcurrencyCap || h.MaxRPM != HistoryRPMCap || h.MaxCallsPerNight != 10000 ||
		h.MaxBytesPerNight != 1<<30 || h.MaxDaysPerNight != 1000 {
		t.Fatalf("clamp via ParseConfig wrong: %+v", h)
	}
	// Malformed shape is a safe refusal.
	if _, err := ParseConfig([]byte(`{"history_lane":{"history_horizon":"not-a-date"}}`)); err == nil {
		t.Error("bad horizon must make ParseConfig fail")
	}
	if _, err := ParseConfig([]byte(`{"history_lane":{"windows":["25:00-26:00"]}}`)); err == nil {
		t.Error("bad window must make ParseConfig fail")
	}
	if _, err := ParseConfig([]byte(`{"history_lane":{"mode":"banana"}}`)); err == nil {
		t.Error("bad mode must make ParseConfig fail")
	}
	if _, err := ParseConfig([]byte(`{"history_lane":{"effort":"ultra"}}`)); err == nil {
		t.Error("bad effort must make ParseConfig fail")
	}
	if _, err := ParseConfig([]byte(`{"history_lane":{"model":"bad model id!"}}`)); err == nil {
		t.Error("bad model id must make ParseConfig fail")
	}
	if _, err := ParseConfig([]byte(`{"history_lane":{"max_tokens":100}}`)); err == nil {
		t.Error("max_tokens outside 4096..32768 must make ParseConfig fail")
	}
}

func TestHistoryLaneSourceAllowedAndEra(t *testing.T) {
	h := DefaultHistoryLane()
	if !h.SourceAllowed("lark") || !h.SourceAllowed("openwechat") {
		t.Error("empty source list must cover every source")
	}
	h.Sources = []string{"Lark"}
	if !h.SourceAllowed("lark") || !h.SourceAllowed("LARK") {
		t.Error("source match must be case-insensitive")
	}
	if h.SourceAllowed("openwechat") {
		t.Error("source outside the list must be excluded")
	}
	h.Sources = []string{"*"}
	if !h.SourceAllowed("anything") {
		t.Error("* must cover every source")
	}

	horizon := "2025-01-01"
	h = DefaultHistoryLane()
	h.HistoryHorizon = horizon
	ht, ok := h.Horizon()
	if !ok || ht.Format(HistoryDayLayout) != horizon {
		t.Fatalf("Horizon() = %v %v", ht, ok)
	}
	if !h.IsHistoryDay("2024-12-31") {
		t.Error("the day before the horizon is history era")
	}
	if h.IsHistoryDay("2025-01-01") {
		t.Error("the horizon day itself is the start of the current period, not history (strict before)")
	}
	if h.IsHistoryDay("2025-01-02") {
		t.Error("days after the horizon are current era")
	}
	if (DefaultHistoryLane()).IsHistoryDay("2000-01-01") {
		t.Error("without a configured horizon nothing is classified historical")
	}
	if h.IsHistoryDay("garbage") {
		t.Error("unparseable day must not be history")
	}
}

func TestHistoryLaneInWindow(t *testing.T) {
	h := DefaultHistoryLane() // 00:30-02:45 and 13:00-17:00
	loc := time.FixedZone("test", 8*3600)
	at := func(hh, mm int) time.Time {
		return time.Date(2026, 12, 5, hh, mm, 0, 0, loc)
	}
	for _, tc := range []struct {
		hh, mm int
		want   bool
	}{
		{0, 29, false}, {0, 30, true}, {2, 44, true}, {2, 45, false},
		{12, 59, false}, {13, 0, true}, {16, 59, true}, {17, 0, false},
		{23, 59, false},
	} {
		if got := h.InWindow(at(tc.hh, tc.mm), loc); got != tc.want {
			t.Errorf("InWindow(%02d:%02d) = %v, want %v", tc.hh, tc.mm, got, tc.want)
		}
	}
	// nil location falls back to the time's own location.
	if !h.InWindow(at(1, 0), nil) {
		t.Error("nil loc should use at.Location()")
	}
	// No windows configured: never inside.
	empty := DefaultHistoryLane()
	empty.Windows = nil
	if empty.InWindow(at(1, 0), loc) {
		t.Error("nil windows after Normalize? direct struct with nil windows must report false")
	}
}
