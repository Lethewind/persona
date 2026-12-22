package curate

// History Lane configuration tests: the dedicated model/effort/max_tokens
// fields, the widened private-limiter caps (8/60), the mode enum and the execution
// gate. All fixtures use synthetic placeholder values.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
)

func TestHistoryLaneConfigDefaults(t *testing.T) {
	h := DefaultHistoryLane()
	if h.Mode != HistoryModeShadow {
		t.Errorf("default mode = %q, want %q", h.Mode, HistoryModeShadow)
	}
	if h.Effort != HistoryEffortLow {
		t.Errorf("default effort = %q, want %q", h.Effort, HistoryEffortLow)
	}
	if h.MaxTokens != DefaultHistoryMaxTokens || DefaultHistoryMaxTokens != 16384 {
		t.Errorf("default max_tokens = %d, want 16384", h.MaxTokens)
	}
	if h.Model != "" {
		t.Errorf("public default model must be empty (inherit main route), got %q", h.Model)
	}
	if h.MaxConcurrency != 2 || h.MaxRPM != 8 {
		t.Errorf("conservative default limits must stay 2/8, got %d/%d", h.MaxConcurrency, h.MaxRPM)
	}
	if HistoryConcurrencyCap != 8 || HistoryRPMCap != 60 {
		t.Errorf("widened caps = %d/%d, want 8/60", HistoryConcurrencyCap, HistoryRPMCap)
	}
	if h.HistoryExecutionEnabled() {
		t.Fatal("default config (enabled=false) must not execute")
	}
}

func TestNormalizeHistoryMode(t *testing.T) {
	cases := map[string]string{
		"":        HistoryModeShadow,
		"shadow":  HistoryModeShadow,
		"SHADOW":  HistoryModeShadow,
		" off ":   HistoryModeOff,
		"pilot":   HistoryModePilot,
		"ACTIVE":  HistoryModeActive,
		"banana":  HistoryModeShadow, // unknown -> conservative shadow
		"shadow2": HistoryModeShadow,
	}
	for in, want := range cases {
		if got := NormalizeHistoryMode(in); got != want {
			t.Errorf("NormalizeHistoryMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHistoryExecutionEnabledGate(t *testing.T) {
	base := DefaultHistoryLane()
	if base.HistoryExecutionEnabled() {
		t.Fatal("default disabled")
	}
	on := base
	on.Enabled = true
	on.Mode = HistoryModeOff
	if on.HistoryExecutionEnabled() {
		t.Error("enabled + mode=off must stay dark")
	}
	for _, mode := range []string{HistoryModeShadow, HistoryModePilot, HistoryModeActive, "weird"} {
		h := base
		h.Enabled = true
		h.Mode = mode
		if !h.HistoryExecutionEnabled() {
			t.Errorf("enabled + mode=%q should execute (unknown normalizes to shadow)", mode)
		}
	}
	disabled := base
	disabled.Enabled = false
	disabled.Mode = HistoryModeActive
	if disabled.HistoryExecutionEnabled() {
		t.Error("enabled=false must be dark even with mode=active")
	}
}

func TestHistoryLaneValidateEnumsAndModel(t *testing.T) {
	base := DefaultHistoryLane()
	goodModels := []string{
		"synth-lane-model-2026",
		"synth-provider/synth-lane-model",
		"vendor/model.name:tag-1",
		"m",
	}
	for _, m := range goodModels {
		h := base
		h.Model = m
		if err := h.Validate(); err != nil {
			t.Errorf("model %q should validate: %v", m, err)
		}
	}
	badModels := []string{
		"bad model id",
		"model/with space",
		"bad\x00id",
		strings.Repeat("a", HistoryModelMaxLen+1),
		"-leading-dash", // regex requires an alphanumeric first
	}
	for _, m := range badModels {
		h := base
		h.Model = m
		if err := h.Validate(); err == nil {
			t.Errorf("model %q should fail validation", m)
		}
	}
	for _, effort := range []string{"", "low", "MEDIUM", "high"} {
		h := base
		h.Effort = effort
		if err := h.Validate(); err != nil {
			t.Errorf("effort %q should validate: %v", effort, err)
		}
	}
	h := base
	h.Effort = "ultra"
	if err := h.Validate(); err == nil {
		t.Error("effort=ultra must fail validation")
	}
	for _, mode := range []string{"off", "shadow", "pilot", "active", "  Pilot "} {
		hm := base
		hm.Mode = mode
		if err := hm.Validate(); err != nil {
			t.Errorf("mode %q should validate: %v", mode, err)
		}
	}
	h = base
	h.Mode = "review"
	if err := h.Validate(); err == nil {
		t.Error("mode=review must fail validation")
	}
	for _, mt := range []int{HistoryMaxTokensMin, HistoryMaxTokensFloor, DefaultHistoryMaxTokens, HistoryMaxTokensMax} {
		h := base
		h.MaxTokens = mt
		if err := h.Validate(); err != nil {
			t.Errorf("max_tokens=%d should validate: %v", mt, err)
		}
	}
	for _, mt := range []int{1, HistoryMaxTokensMin - 1, HistoryMaxTokensMax + 1} {
		h := base
		h.MaxTokens = mt
		if err := h.Validate(); err == nil {
			t.Errorf("max_tokens=%d must fail validation", mt)
		}
	}
}

func TestHistoryLaneNormalizeClampsNewFields(t *testing.T) {
	h := HistoryLaneConfig{
		Mode:           "PILOT",
		Model:          "  synth-lane-model-2026  ",
		Effort:         "LOW",
		MaxTokens:      4096, // below the 8192 contract floor -> raised
		MaxConcurrency: 99,
		MaxRPM:         999,
	}
	n := h.Normalize()
	if n.Mode != HistoryModePilot {
		t.Errorf("mode not canonicalized: %q", n.Mode)
	}
	if n.Model != "synth-lane-model-2026" {
		t.Errorf("model not trimmed: %q", n.Model)
	}
	if n.Effort != HistoryEffortLow {
		t.Errorf("effort not canonicalized: %q", n.Effort)
	}
	if n.MaxTokens != HistoryMaxTokensFloor {
		t.Errorf("max_tokens floor clamp = %d, want %d", n.MaxTokens, HistoryMaxTokensFloor)
	}
	if n.MaxConcurrency != HistoryConcurrencyCap || n.MaxRPM != HistoryRPMCap {
		t.Errorf("caps = %d/%d, want %d/%d", n.MaxConcurrency, n.MaxRPM, HistoryConcurrencyCap, HistoryRPMCap)
	}

	// Over-large max tokens clamps to the hard max; zero takes the default.
	big := (HistoryLaneConfig{MaxTokens: 99999}).Normalize()
	if big.MaxTokens != HistoryMaxTokensMax {
		t.Errorf("max_tokens high clamp = %d, want %d", big.MaxTokens, HistoryMaxTokensMax)
	}
	zero := (HistoryLaneConfig{}).Normalize()
	if zero.MaxTokens != DefaultHistoryMaxTokens {
		t.Errorf("zero max_tokens should default to %d, got %d", DefaultHistoryMaxTokens, zero.MaxTokens)
	}
	// An invalid effort on a direct Normalize call safely falls back to low.
	badEffort := (HistoryLaneConfig{Effort: "ultra"}).Normalize()
	if badEffort.Effort != HistoryEffortLow {
		t.Errorf("invalid effort normalize = %q, want low", badEffort.Effort)
	}
	// Typical concurrency and RPM limit combinations are accepted unchanged.
	for _, cc := range []int{2, 3, 4} {
		for _, rpm := range []int{8, 12, 20} {
			cfg := DefaultHistoryLane()
			cfg.MaxConcurrency, cfg.MaxRPM = cc, rpm
			got := cfg.Normalize()
			if got.MaxConcurrency != cc || got.MaxRPM != rpm {
				t.Errorf("ramp %d/%d clamped to %d/%d", cc, rpm, got.MaxConcurrency, got.MaxRPM)
			}
		}
	}
}

func TestHistoryLaneParseConfigNewBlock(t *testing.T) {
	raw := []byte(`{"history_lane":{
		"enabled":true,"mode":"active","model":"synth-provider/synth-lane-model",
		"effort":"medium","max_tokens":20000,"max_concurrency":4,"max_rpm":20}}`)
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	h := cfg.HistoryLane
	if !h.HistoryExecutionEnabled() || h.Mode != HistoryModeActive ||
		h.Model != "synth-provider/synth-lane-model" || h.Effort != HistoryEffortMedium ||
		h.MaxTokens != 20000 || h.MaxConcurrency != 4 || h.MaxRPM != 20 {
		t.Fatalf("history_lane block not parsed/normalized: %+v", h)
	}
	// Omitted history_lane fields take the default values.
	def, err := ParseConfig([]byte(`{"history_lane":{"enabled":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	dh := def.HistoryLane
	if dh.Mode != HistoryModeShadow || dh.Effort != HistoryEffortLow ||
		dh.MaxTokens != DefaultHistoryMaxTokens || dh.MaxConcurrency != 2 || dh.MaxRPM != 8 {
		t.Fatalf("omitted history_lane fields should default: %+v", dh)
	}
}

// TestHistoryLanePilotScopeValidation checks the config-side guard: an
// enabled pilot with no month/chat scope is refused (the engine would otherwise
// admit the whole backlog), while shadow/active and a properly scoped pilot pass.
func TestHistoryLanePilotScopeValidation(t *testing.T) {
	emptyPilot := DefaultHistoryLane()
	emptyPilot.Enabled = true
	emptyPilot.Mode = HistoryModePilot
	if err := emptyPilot.Validate(); err == nil {
		t.Fatal("enabled mode=pilot with empty pilot_months/pilot_chats must fail Validate")
	}
	if _, err := ParseConfig([]byte(`{"history_lane":{"enabled":true,"mode":"pilot"}}`)); err == nil {
		t.Fatal("ParseConfig must reject an unscoped pilot")
	}

	// Shadow does not require a scope.
	shadow := DefaultHistoryLane()
	shadow.Enabled = true
	shadow.Mode = HistoryModeShadow
	if err := shadow.Validate(); err != nil {
		t.Fatalf("shadow must not require pilot scope: %v", err)
	}

	// A malformed month in an otherwise scoped pilot is refused.
	scoped := DefaultHistoryLane()
	scoped.Enabled = true
	scoped.Mode = HistoryModePilot
	scoped.PilotMonths = []string{"2024-03", "bad"}
	scoped.PilotChats = []string{"chat-1"}
	if err := scoped.Validate(); err == nil {
		t.Fatal("a malformed pilot month must fail Validate")
	}

	// A clean scoped pilot validates and Normalize trims/dedups/caps.
	clean := DefaultHistoryLane()
	clean.Enabled = true
	clean.Mode = HistoryModePilot
	clean.PilotMonths = []string{"2024-03", "2025-09", "2024-03", " 2025-09 "}
	clean.PilotChats = []string{"chat-1", "chat-2", "chat-1", "  chat-2 "}
	if err := clean.Validate(); err != nil {
		t.Fatalf("clean scoped pilot should validate: %v", err)
	}
	n := clean.Normalize()
	if len(n.PilotMonths) != 2 || n.PilotMonths[0] != "2024-03" || n.PilotMonths[1] != "2025-09" {
		t.Errorf("pilot months normalize = %v, want [2024-03 2025-09]", n.PilotMonths)
	}
	if len(n.PilotChats) != 2 || n.PilotChats[0] != "chat-1" || n.PilotChats[1] != "chat-2" {
		t.Errorf("pilot chats normalize = %v, want [chat-1 chat-2]", n.PilotChats)
	}

	// Invalid month format and over-cap lists are refused.
	badMonth := DefaultHistoryLane()
	badMonth.Enabled = true
	badMonth.Mode = HistoryModePilot
	badMonth.PilotMonths = []string{"2024-13"}
	if err := badMonth.Validate(); err == nil {
		t.Error("pilot month 2024-13 must fail validation")
	}
	tooManyMonths := DefaultHistoryLane()
	tooManyMonths.Enabled = true
	tooManyMonths.Mode = HistoryModePilot
	for i := 0; i < HistoryPilotMaxMonths+1; i++ {
		tooManyMonths.PilotMonths = append(tooManyMonths.PilotMonths, fmt.Sprintf("2025-%02d", i%12+1))
	}
	if err := tooManyMonths.Validate(); err == nil {
		t.Errorf("more than %d pilot months must fail validation", HistoryPilotMaxMonths)
	}
	tooManyChats := DefaultHistoryLane()
	tooManyChats.Enabled = true
	tooManyChats.Mode = HistoryModePilot
	for i := 0; i < HistoryPilotMaxChats+1; i++ {
		tooManyChats.PilotChats = append(tooManyChats.PilotChats, fmt.Sprintf("chat-%03d", i))
	}
	if err := tooManyChats.Validate(); err == nil {
		t.Errorf("more than %d pilot chats must fail validation", HistoryPilotMaxChats)
	}
}

// TestHistoryLaneMemoryYieldMiB covers the optional memory_yield_mib knob:
// since 0.7.57, zero/omitted selects adaptive calculation from the runtime
// memory budget (EffectiveMemoryYieldMiB), explicit values are accepted only
// in 128..1024, and anything else is refused. The low-level engine constant
// history.DefaultMemoryYieldMiB (240) remains unchanged for direct engine callers.
func TestHistoryLaneMemoryYieldMiB(t *testing.T) {
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")

	d := DefaultHistoryLane()
	if d.MemoryYieldMiB != 0 {
		t.Errorf("DefaultHistoryLane.MemoryYieldMiB = %d, want 0 (adaptive)", d.MemoryYieldMiB)
	}
	if got := d.EffectiveMemoryYieldMiB(); got != 312 {
		t.Errorf("DefaultHistoryLane.EffectiveMemoryYieldMiB() under 320 MiB soft limit = %d, want 312", got)
	}
	if history.DefaultMemoryYieldMiB != 240 {
		t.Errorf("history.DefaultMemoryYieldMiB = %d, want 240", history.DefaultMemoryYieldMiB)
	}
	if HistoryMemoryYieldMin != 128 || HistoryMemoryYieldMax != 1024 {
		t.Errorf("yield bounds = %d..%d, want 128..1024", HistoryMemoryYieldMin, HistoryMemoryYieldMax)
	}

	// Validate: 0 means adaptive and is always accepted; the boundaries are
	// inclusive; out-of-range and negative values are refused.
	valid := []int{0, 128, 240, 300, 1024}
	for _, v := range valid {
		h := DefaultHistoryLane()
		h.MemoryYieldMiB = v
		if err := h.Validate(); err != nil {
			t.Errorf("memory_yield_mib=%d should validate: %v", v, err)
		}
	}
	invalid := []int{-1, 1, 127, 1025, 2048, 100000}
	for _, v := range invalid {
		h := DefaultHistoryLane()
		h.MemoryYieldMiB = v
		if err := h.Validate(); err == nil {
			t.Errorf("memory_yield_mib=%d must be rejected (want 0 or %d..%d)",
				v, HistoryMemoryYieldMin, HistoryMemoryYieldMax)
		}
	}

	// Normalize preserves 0 (adaptive), folds negative values to 0, and keeps
	// explicit in-range values untouched.
	if got := (HistoryLaneConfig{MemoryYieldMiB: 0}).Normalize().MemoryYieldMiB; got != 0 {
		t.Errorf("Normalize(0) = %d, want 0", got)
	}
	if got := (HistoryLaneConfig{MemoryYieldMiB: -7}).Normalize().MemoryYieldMiB; got != 0 {
		t.Errorf("Normalize(-7) = %d, want 0", got)
	}
	if got := (HistoryLaneConfig{MemoryYieldMiB: 400}).Normalize().MemoryYieldMiB; got != 400 {
		t.Errorf("Normalize(400) = %d, want 400", got)
	}

	// ParseConfig end-to-end: omitted field -> 0 (adaptive); explicit value
	// passes through; an out-of-range value fails parsing.
	cfg, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatalf("ParseConfig({}): %v", err)
	}
	if cfg.HistoryLane.MemoryYieldMiB != 0 {
		t.Errorf("omitted memory_yield_mib parsed as %d, want 0 (adaptive)", cfg.HistoryLane.MemoryYieldMiB)
	}
	if got := cfg.HistoryLane.EffectiveMemoryYieldMiB(); got != 312 {
		t.Errorf("omitted EffectiveMemoryYieldMiB = %d, want 312", got)
	}
	cfg, err = ParseConfig([]byte(`{"history_lane":{"memory_yield_mib":300}}`))
	if err != nil {
		t.Fatalf("ParseConfig(memory_yield_mib=300): %v", err)
	}
	if cfg.HistoryLane.MemoryYieldMiB != 300 || cfg.HistoryLane.EffectiveMemoryYieldMiB() != 300 {
		t.Errorf("explicit memory_yield_mib = %d (effective %d), want 300",
			cfg.HistoryLane.MemoryYieldMiB, cfg.HistoryLane.EffectiveMemoryYieldMiB())
	}
	if _, err := ParseConfig([]byte(`{"history_lane":{"memory_yield_mib":50}}`)); err == nil {
		t.Error("memory_yield_mib=50 must be rejected by ParseConfig")
	}
	if _, err := ParseConfig([]byte(`{"history_lane":{"memory_yield_mib":2000}}`)); err == nil {
		t.Error("memory_yield_mib=2000 must be rejected by ParseConfig")
	}
}
