package curate

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
)

// HistoryLaneConfig is the configuration block for the opt-in KB history backfill lane
// (the "History Lane" design: periodic unattended digestion of older KB chats such as
// imported message histories). The block is registered in persona-extension.json as the
// single nested "history_lane" configuration object because the hub's configuration form
// subset allows one level of object fields with scalar or string-array values.
//
// Zero behaviour change for existing installs: Defaults sets Enabled=false and
// Mode=HistoryModeShadow, and the production scheduler only mounts the executor when
// Enabled is true and Mode is not HistoryModeOff. The lane runs on its own model chain
// (Model overrides the main route's Sonnet/Haiku chain when set) and its own
// model.Limiter, so it never contends with the online daily pass's shared limiter.
type HistoryLaneConfig struct {
	// Enabled turns the lane on. Default false: the lane is delivered dark first.
	Enabled bool `json:"enabled"`
	// Mode selects the executor operating mode: "off" (no execution at all),
	// "shadow" (extract/archive/mark done but never write state or Ack the queue;
	// the default), "pilot" (commit only the configured pilot scope) or "active"
	// (full queue under the per-run budget and gates). Unknown values normalize to
	// the conservative "shadow".
	Mode string `json:"mode"`
	// Shadow is the legacy history lane observation flag. Discovery still carries it in its
	// report; execution mode is governed by Mode. Kept for backward-compatible saved
	// configurations and the discovery shadow marker.
	Shadow bool `json:"shadow"`
	// Sources filters the KB chats sources the lane covers (source ids as reported by the
	// KB layer, e.g. "lark" or "openwechat"). Empty or ["*"] covers every chats source.
	// There is deliberately no chat-group allow/deny list here: group selection and any
	// per-chat policy stay with the upstream KB selection layer (kb/selection).
	Sources []string `json:"sources"`
	// HistoryHorizon is the epoch boundary day "YYYY-MM-DD" (UTC calendar day). Evidence
	// dated before it is historical-era. Empty means no boundary is configured; the public
	// extension ships no personal epoch date, so deployments set their own.
	HistoryHorizon string `json:"history_horizon"`
	// Windows are local wall-clock low-peak execution windows as "HH:MM-HH:MM"; the lane
	// only starts inside one. Empty list means no automatic window.
	Windows []string `json:"windows"`
	// Model is the history lane's dedicated model id (a candidate the Hub's model.complete
	// "models" chain tries first and alone for lane calls). Empty string inherits the main
	// route's Sonnet/Haiku chain. The public manifest ships no concrete deployment model
	// id; the dedicated history lane model is supplied by deployment configuration.
	Model string `json:"model"`
	// Effort is the reasoning effort hint for the lane's model calls: "" (hub/channel
	// default), "low" (the locked history-backfill default), "medium" or "high".
	// On a hub advertising model_candidate_effort it is sent on each candidate of
	// the lane's model.complete chain; older hubs and calls without a candidate
	// chain ignore it and keep their previous request shape.
	Effort string `json:"effort"`
	// MaxTokens is the per-answer output ceiling for the lane's structured extraction calls.
	// Default 16384. The configuration acceptance range is 4096..32768; Normalize raises
	// values below HistoryMaxTokensFloor (8192) to the minimum safety floor and caps at
	// HistoryMaxTokensMax.
	MaxTokens int `json:"max_tokens"`
	// MaxConcurrency is the lane's own model-call concurrency sub-limit (default 2).
	// The lane mounts a PRIVATE model.Limiter with this value; the hard cap is widened to
	// 8 so a validated direct-connection shadow can ramp 2 -> 3 -> 4 (and up to 8)
	// without a code change. The conservative default stays 2.
	MaxConcurrency int `json:"max_concurrency"`
	// MaxRPM is the lane's own calls-per-minute sub-limit (default 8), likewise enforced by
	// the lane's private limiter. Hard cap widened to 60 for the staged ramp 8 -> 12 -> 20.
	MaxRPM int `json:"max_rpm"`
	// MemoryYieldMiB is the live-resident-memory yield line for the history
	// executor in whole MiB. Zero (the default / omitted value) selects adaptive
	// calculation from the process's active soft memory limit and container cgroup
	// hard limit via memguard.ResolveYieldThreshold(YieldProfileHistory, 0).
	// Explicit values are accepted only in HistoryMemoryYieldMin..HistoryMemoryYieldMax
	// (128..1024); Validate rejects anything else so a typo cannot disable or shrink
	// the guard. The guard samples current VmRSS (not the lifetime VmHWM) and runs
	// one throttled GC/FreeOSMemory recheck before yielding.
	MemoryYieldMiB int `json:"memory_yield_mib,omitempty"`
	// MaxCallsPerNight, MaxBytesPerNight and MaxDaysPerNight are the per-night budgets;
	// zero means that budget is unlimited. The scheduler stops launching new rounds once
	// the night's call budget is reached; discovery applies the byte/day budgets when
	// enqueueing. The lane stops at the first budget reached.
	MaxCallsPerNight int `json:"max_calls_per_night"`
	MaxBytesPerNight int `json:"max_bytes_per_night"`
	MaxDaysPerNight  int `json:"max_days_per_night"`
	// PilotMonths scopes mode=pilot execution to these YYYY-MM months (the engine's
	// PilotMonths allow-list). PilotMonths and PilotChats together must be non-empty
	// for an enabled pilot config: an empty scope would make filterPilotScope admit
	// the whole backlog and commit it to state.
	PilotMonths []string `json:"pilot_months"`
	// PilotChats scopes mode=pilot execution to these exact KB chat ids (the engine's
	// PilotChats allow-list). The status surface reports only the count, never the
	// chat ids, to avoid leaking conversation identifiers.
	PilotChats []string `json:"pilot_chats"`
}

const (
	// HistoryDayLayout is the accepted calendar-day format for history_horizon.
	HistoryDayLayout = "2006-01-02"
	// HistoryWindowLayout is the "HH:MM" wall-clock format used inside windows.
	HistoryWindowLayout = "15:04"

	// History lane operating modes (the executor's shadow/pilot/active modes plus
	// the explicit off switch). Unknown mode strings normalize to shadow.
	HistoryModeOff    = "off"
	HistoryModeShadow = "shadow"
	HistoryModePilot  = "pilot"
	HistoryModeActive = "active"

	// Reasoning effort hints for the lane model chain.
	HistoryEffortLow    = "low"
	HistoryEffortMedium = "medium"
	HistoryEffortHigh   = "high"

	// MaxTokens defaults and bounds for the lane's structured extraction calls. The
	// manifest accepts the outer 4096..32768 range; the structured daily response
	// needs at least 8192 output tokens, so Normalize raises smaller positive values
	// to HistoryMaxTokensFloor.
	DefaultHistoryMaxTokens = 16384
	HistoryMaxTokensMin     = 4096
	HistoryMaxTokensFloor   = 8192
	HistoryMaxTokensMax     = 32768
	HistoryModelMaxLen      = 200

	// Memory yield threshold acceptance range for memory_yield_mib. Zero means
	// "adaptive from runtime memory limit and container cgroup ceiling"; explicit
	// values must stay within 128..1024 MiB so a typo cannot disable the guard
	// (a huge value) or make it fire on ordinary baseline RSS (a tiny value).
	HistoryMemoryYieldMin = int(memguard.YieldMinMiB)
	HistoryMemoryYieldMax = int(memguard.YieldMaxMiB)

	// Default low-peak windows from the History Lane design: after the 03:30 daily
	// run's buffer, and the afternoon low-peak block.
	DefaultHistoryWindowNight   = "00:30-02:45"
	DefaultHistoryWindowAfter   = "13:00-17:00"
	DefaultHistoryMaxWindows    = 8
	DefaultHistoryConcurrency   = 2
	DefaultHistoryRPM           = 8
	DefaultHistoryCallsPerNight = 800
	DefaultHistoryBytesPerNight = 30 << 20 // 30 MiB of KB text read per night
	DefaultHistoryDaysPerNight  = 60

	// Hard caps for the lane's PRIVATE limiter. The lane no longer shares the
	// process-wide 4/20 limiter (it mounts its own model.Limiter), so the caps can
	// be widened for the validated staged ramp (2/8 -> 3/12 -> 4/20, headroom to
	// 8/60) while the defaults stay the conservative locked 2/8.
	HistoryConcurrencyCap   = 8
	HistoryRPMCap           = 60
	HistoryCallsBudgetCap   = 10000
	HistoryBytesBudgetCap   = 1 << 30 // 1 GiB
	HistoryDaysBudgetCap    = 1000
	HistorySourceNameMaxLen = 64

	// Pilot scope bounds. An enabled mode=pilot config must name at least one
	// pilot month or pilot chat; the lists are bounded and de-duplicated.
	HistoryPilotMaxMonths  = 24
	HistoryPilotMaxChats   = 64
	HistoryPilotChatMaxLen = 128
)

var (
	historySourceNameRe = regexp.MustCompile(`^[A-Za-z0-9_.*-]+$`)
	// historyModelIDRe accepts the model id vocabulary the Hub model.complete
	// "models" chain uses: provider/model ids, bare model names and optional
	// tag/suffix segments (e.g. "vendor/model-name-20261128"). It deliberately
	// rejects whitespace, control characters and path/URL separators beyond the
	// single "/" used by provider-prefixed ids.
	historyModelIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,198}[A-Za-z0-9]$|^[A-Za-z0-9]$`)
	// historyPilotMonthRe is the strict YYYY-MM pilot month key (calendar-correct
	// month number).
	historyPilotMonthRe = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)
	// historyPilotChatRe accepts non-empty chat ids without whitespace or control
	// characters, bounded to HistoryPilotChatMaxLen bytes.
	historyPilotChatRe = regexp.MustCompile(`^[^\s\x00-\x1f]{1,128}$`)
)

// NormalizeHistoryMode canonicalizes a history_lane.mode value; empty or unknown
// values safely default to the most conservative execution mode (shadow).
func NormalizeHistoryMode(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case HistoryModeOff:
		return HistoryModeOff
	case HistoryModePilot:
		return HistoryModePilot
	case HistoryModeActive:
		return HistoryModeActive
	case HistoryModeShadow, "":
		return HistoryModeShadow
	default:
		return HistoryModeShadow
	}
}

// ValidHistoryEffort reports whether e is an accepted effort hint ("" means the
// hub/channel default and is always accepted).
func ValidHistoryEffort(e string) bool {
	switch strings.ToLower(strings.TrimSpace(e)) {
	case "", HistoryEffortLow, HistoryEffortMedium, HistoryEffortHigh:
		return true
	default:
		return false
	}
}

// HistoryExecutionEnabled reports whether the mounted scheduler may run the
// executor for this config: the lane must be explicitly enabled and its mode
// must not be "off". Default config (Enabled=false, mode=shadow) is false.
func (h HistoryLaneConfig) HistoryExecutionEnabled() bool {
	return h.Enabled && NormalizeHistoryMode(h.Mode) != HistoryModeOff
}

// DefaultHistoryLane returns the default history lane configuration. The horizon is intentionally empty: the
// mechanism is generic and the epoch date is a deployment decision, not a public default.
func DefaultHistoryLane() HistoryLaneConfig {
	return HistoryLaneConfig{
		Enabled:          false,
		Mode:             HistoryModeShadow,
		Shadow:           true,
		Sources:          nil,
		HistoryHorizon:   "",
		Windows:          []string{DefaultHistoryWindowNight, DefaultHistoryWindowAfter},
		Model:            "",
		Effort:           HistoryEffortLow,
		MaxTokens:        DefaultHistoryMaxTokens,
		MaxConcurrency:   DefaultHistoryConcurrency,
		MaxRPM:           DefaultHistoryRPM,
		MemoryYieldMiB:   0,
		MaxCallsPerNight: DefaultHistoryCallsPerNight,
		MaxBytesPerNight: DefaultHistoryBytesPerNight,
		MaxDaysPerNight:  DefaultHistoryDaysPerNight,
	}
}

// ParseHistoryWindow parses one "HH:MM-HH:MM" low-peak window and returns the start and
// end minutes since midnight. Overnight windows (end <= start) are rejected; the
// default windows are both same-day ranges.
func ParseHistoryWindow(w string) (startMin, endMin int, ok bool) {
	w = strings.TrimSpace(w)
	start, end, found := strings.Cut(w, "-")
	if !found {
		return 0, 0, false
	}
	s, err1 := time.Parse(HistoryWindowLayout, strings.TrimSpace(start))
	e, err2 := time.Parse(HistoryWindowLayout, strings.TrimSpace(end))
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	sm := s.Hour()*60 + s.Minute()
	em := e.Hour()*60 + e.Minute()
	if em <= sm {
		return 0, 0, false
	}
	return sm, em, true
}

// Validate checks the human-authored shape of the block. Numeric out-of-range values are
// clamped by Normalize rather than rejected (except MaxTokens outside the outer acceptance
// range, which is refused so a typo cannot silently shrink the contract room); malformed
// dates, windows, mode/effort enums and model ids are refused so a bad configuration cannot
// silently schedule the lane at the wrong time or call an unknown model chain.
func (h HistoryLaneConfig) Validate() error {
	if horizon := strings.TrimSpace(h.HistoryHorizon); horizon != "" {
		t, err := time.Parse(HistoryDayLayout, horizon)
		if err != nil || t.Format(HistoryDayLayout) != horizon {
			return fmt.Errorf("history_lane.history_horizon: want YYYY-MM-DD, got %q", h.HistoryHorizon)
		}
	}
	switch strings.ToLower(strings.TrimSpace(h.Mode)) {
	case "", HistoryModeOff, HistoryModeShadow, HistoryModePilot, HistoryModeActive:
	default:
		return fmt.Errorf("history_lane.mode: want one of off|shadow|pilot|active, got %q", h.Mode)
	}
	if !ValidHistoryEffort(h.Effort) {
		return fmt.Errorf("history_lane.effort: want one of \"\"|low|medium|high, got %q", h.Effort)
	}
	if model := strings.TrimSpace(h.Model); model != "" {
		if len(model) > HistoryModelMaxLen || !historyModelIDRe.MatchString(model) {
			return fmt.Errorf("history_lane.model: invalid model id %q (at most %d chars, letters/digits and ._:/+- only)", model, HistoryModelMaxLen)
		}
	}
	if h.MaxTokens != 0 && (h.MaxTokens < HistoryMaxTokensMin || h.MaxTokens > HistoryMaxTokensMax) {
		return fmt.Errorf("history_lane.max_tokens: want %d..%d, got %d", HistoryMaxTokensMin, HistoryMaxTokensMax, h.MaxTokens)
	}
	if h.MemoryYieldMiB != 0 && (h.MemoryYieldMiB < HistoryMemoryYieldMin || h.MemoryYieldMiB > HistoryMemoryYieldMax) {
		return fmt.Errorf("history_lane.memory_yield_mib: want 0 (adaptive) or %d..%d, got %d",
			HistoryMemoryYieldMin, HistoryMemoryYieldMax, h.MemoryYieldMiB)
	}
	if len(h.Windows) > DefaultHistoryMaxWindows {
		return fmt.Errorf("history_lane.windows: at most %d windows, got %d", DefaultHistoryMaxWindows, len(h.Windows))
	}
	for i, w := range h.Windows {
		if _, _, ok := ParseHistoryWindow(w); !ok {
			return fmt.Errorf("history_lane.windows[%d]: invalid window %q (want HH:MM-HH:MM with end after start)", i, w)
		}
	}
	for i, src := range h.Sources {
		s := strings.TrimSpace(src)
		if s == "" {
			return fmt.Errorf("history_lane.sources[%d]: empty source name", i)
		}
		if len(s) > HistorySourceNameMaxLen || !historySourceNameRe.MatchString(s) {
			return fmt.Errorf("history_lane.sources[%d]: invalid source id %q", i, src)
		}
	}
	if len(h.PilotMonths) > HistoryPilotMaxMonths {
		return fmt.Errorf("history_lane.pilot_months: at most %d months, got %d", HistoryPilotMaxMonths, len(h.PilotMonths))
	}
	for i, m := range h.PilotMonths {
		if !historyPilotMonthRe.MatchString(strings.TrimSpace(m)) {
			return fmt.Errorf("history_lane.pilot_months[%d]: want YYYY-MM, got %q", i, m)
		}
	}
	if len(h.PilotChats) > HistoryPilotMaxChats {
		return fmt.Errorf("history_lane.pilot_chats: at most %d chats, got %d", HistoryPilotMaxChats, len(h.PilotChats))
	}
	for i, c := range h.PilotChats {
		ct := strings.TrimSpace(c)
		if ct == "" || len(ct) > HistoryPilotChatMaxLen || !historyPilotChatRe.MatchString(ct) {
			return fmt.Errorf("history_lane.pilot_chats[%d]: invalid chat id %q", i, c)
		}
	}
	// Fail closed: an enabled pilot with no scope would make the engine's
	// filterPilotScope admit the entire backlog and commit it to state.
	if h.Enabled && NormalizeHistoryMode(h.Mode) == HistoryModePilot &&
		len(h.PilotMonths) == 0 && len(h.PilotChats) == 0 {
		return fmt.Errorf("history_lane.mode=pilot requires at least one pilot_months or pilot_chats scope (an empty scope would process the whole backlog)")
	}
	return nil
}

// normalizeHistoryPilotMonths trims, validates, de-duplicates (first occurrence)
// and caps the pilot month allow-list.
func normalizeHistoryPilotMonths(in []string) []string {
	if in == nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, m := range in {
		m = strings.TrimSpace(m)
		if !historyPilotMonthRe.MatchString(m) || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
		if len(out) >= HistoryPilotMaxMonths {
			break
		}
	}
	return out
}

// normalizeHistoryPilotChats trims, validates, de-duplicates (exact id, first
// occurrence) and caps the pilot chat allow-list.
func normalizeHistoryPilotChats(in []string) []string {
	if in == nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, c := range in {
		c = strings.TrimSpace(c)
		if c == "" || len(c) > HistoryPilotChatMaxLen || !historyPilotChatRe.MatchString(c) || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
		if len(out) >= HistoryPilotMaxChats {
			break
		}
	}
	return out
}

// Normalize returns a copy with trimmed values, de-duplicated sources/windows and numeric
// sub-limits clamped into the safe ranges. It fills the default windows only when the
// field was absent (nil); an explicit empty list stays empty (no scheduled window).
func (h HistoryLaneConfig) Normalize() HistoryLaneConfig {
	h.HistoryHorizon = strings.TrimSpace(h.HistoryHorizon)
	h.Mode = NormalizeHistoryMode(h.Mode)
	h.Model = strings.TrimSpace(h.Model)
	h.Effort = strings.ToLower(strings.TrimSpace(h.Effort))
	if !ValidHistoryEffort(h.Effort) {
		h.Effort = HistoryEffortLow
	}
	if h.MaxTokens <= 0 {
		h.MaxTokens = DefaultHistoryMaxTokens
	} else {
		h.MaxTokens = clampHistoryInt(h.MaxTokens, HistoryMaxTokensFloor, HistoryMaxTokensMax, DefaultHistoryMaxTokens)
	}

	if h.Sources != nil {
		seen := map[string]bool{}
		out := make([]string, 0, len(h.Sources))
		for _, s := range h.Sources {
			s = strings.TrimSpace(s)
			if s == "" || seen[strings.ToLower(s)] {
				continue
			}
			seen[strings.ToLower(s)] = true
			out = append(out, s)
		}
		h.Sources = out
	}

	if h.Windows == nil {
		h.Windows = []string{DefaultHistoryWindowNight, DefaultHistoryWindowAfter}
	} else {
		seen := map[string]bool{}
		out := make([]string, 0, len(h.Windows))
		for _, w := range h.Windows {
			w = strings.TrimSpace(w)
			if _, _, ok := ParseHistoryWindow(w); !ok || seen[w] {
				continue
			}
			seen[w] = true
			out = append(out, w)
		}
		h.Windows = out
	}

	h.MaxConcurrency = clampHistoryInt(h.MaxConcurrency, 1, HistoryConcurrencyCap, DefaultHistoryConcurrency)
	h.MaxRPM = clampHistoryInt(h.MaxRPM, 1, HistoryRPMCap, DefaultHistoryRPM)
	// Zero/negative means adaptive runtime resolution (derived from the active
	// soft memory limit and container cgroup ceiling). Out-of-range positive
	// values are refused by Validate before Normalize runs (ParseConfig order).
	if h.MemoryYieldMiB < 0 {
		h.MemoryYieldMiB = 0
	}
	h.MaxCallsPerNight = clampHistoryInt(h.MaxCallsPerNight, 0, HistoryCallsBudgetCap, DefaultHistoryCallsPerNight)
	h.MaxBytesPerNight = clampHistoryInt(h.MaxBytesPerNight, 0, HistoryBytesBudgetCap, DefaultHistoryBytesPerNight)
	h.MaxDaysPerNight = clampHistoryInt(h.MaxDaysPerNight, 0, HistoryDaysBudgetCap, DefaultHistoryDaysPerNight)
	h.PilotMonths = normalizeHistoryPilotMonths(h.PilotMonths)
	h.PilotChats = normalizeHistoryPilotChats(h.PilotChats)
	return h
}

// EffectiveMemoryYieldMiB resolves the live-RSS yield threshold in MiB for the
// history lane against the current runtime memory limit and container cgroup
// ceiling. When MemoryYieldMiB is 0 (auto), it adapts to the active memory
// budget; an explicit value in 128..1024 is honored while still bounded by any
// container cgroup safety ceiling.
func (h HistoryLaneConfig) EffectiveMemoryYieldMiB() int64 {
	return memguard.ResolveYieldThreshold(memguard.YieldProfileHistory, int64(h.MemoryYieldMiB))
}

func clampHistoryInt(v, lo, hi, _ int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// Horizon returns the parsed epoch boundary and true when configured and valid.
func (h HistoryLaneConfig) Horizon() (time.Time, bool) {
	s := strings.TrimSpace(h.HistoryHorizon)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(HistoryDayLayout, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// IsHistoryDay reports whether day (YYYY-MM-DD) is strictly before the configured
// horizon. Per the History Lane design and the manifest description, evidence
// dated earlier than the boundary is historical era; the horizon day itself is the first
// day of the current real-time period and is NOT historical. With no horizon configured
// it returns false: without an explicit boundary nothing is classified as historical era
// by the configuration layer.
func (h HistoryLaneConfig) IsHistoryDay(day string) bool {
	horizon, ok := h.Horizon()
	if !ok {
		return false
	}
	d, err := time.Parse(HistoryDayLayout, strings.TrimSpace(day))
	if err != nil {
		return false
	}
	return d.Before(horizon)
}

// SourceAllowed reports whether a KB chats source id is covered by the lane's source list.
// An empty list or a "*" entry covers every source; matching is case-insensitive.
// The matcher lives in the history package so discovery, the executor and the
// status preflight share exactly the same boundary semantics.
func (h HistoryLaneConfig) SourceAllowed(source string) bool {
	return history.SourceAllowed(h.Sources, source)
}

// InWindow reports whether at falls inside one of the configured local windows in loc.
// A nil loc uses at's own location. Window boundaries are inclusive of the start minute
// and exclusive of the end minute.
func (h HistoryLaneConfig) InWindow(at time.Time, loc *time.Location) bool {
	if len(h.Windows) == 0 {
		return false
	}
	if loc == nil {
		loc = at.Location()
	}
	local := at.In(loc)
	cur := local.Hour()*60 + local.Minute()
	for _, w := range h.Windows {
		start, end, ok := ParseHistoryWindow(w)
		if !ok {
			continue
		}
		if cur >= start && cur < end {
			return true
		}
	}
	return false
}
