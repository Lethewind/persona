package curate

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// Config is the extension's settings (persona-extension.json "configuration"; the hub fills in the defaults, and
// Defaults does the same for dry runs and tests).
type Config struct {
	Mode            string `json:"mode"`             // auto (shadow for shadow_days, then review) | shadow | review
	ShadowDays      int    `json:"shadow_days"`      // 14
	Timezone        string `json:"timezone"`         // empty: the hub's
	Language        string `json:"language"`         // empty: the hub's
	DailyAt         string `json:"daily_at"`         // 03:30, local time: digests the day before; "" disables automatic daily
	WeeklyAt        string `json:"weekly_at"`        // 05:30 on Mondays: the ISO week before; "" disables automatic weekly
	PauseBackground bool   `json:"pause_background"` // true: pause all automatic background curation (online reads/UI/tools remain available)

	DailyTier  string `json:"daily_tier"`  // small (Haiku class)
	WeeklyTier string `json:"weekly_tier"` // medium (Sonnet class)

	ActivityDays        int      `json:"activity_days"`    // 3
	Tiers               bool     `json:"tiers"`            // true: each unit gets a tier that bounds what it may give
	EngagedDays         int      `json:"engaged_days"`     // 30: a group the owner wrote in within these days is the owner's
	NoiseMembers        int      `json:"noise_members"`    // 200: a quiet group this big that does not name the owner is noise
	MentionWindow       int      `json:"mention_window"`   // 15
	AdmitAllBelowTokens int      `json:"admit_all_below"`  // 20000 (estimated tokens); was admit_all_below_tokens
	AIMinRelevance      int      `json:"ai_min_relevance"` // 60
	PinChats            []string `json:"pin_chats"`
	BlockChats          []string `json:"block_chats"`
	BlockSenders        []string `json:"block_senders"`
	BulkDomains         []string `json:"bulk_domains"`
	PrivateKeywords     []string `json:"privacy_keywords"` // was private_keywords
	OwnerAliases        []string `json:"owner_aliases"`

	Graph            bool     `json:"graph"` // true: entity-relation graph from every source
	CustomTypes      []string `json:"custom_types"`
	CustomPredicates []string `json:"custom_predicates"`

	AutoApplyKinds        []string `json:"auto_apply_kinds"`         // default ["person_card"] (v0.5 Tier 1 safe writeback)
	AutoApplyMinPrecision float64  `json:"auto_apply_min_precision"` // 0.95
	ProposalExpiryDays    int      `json:"proposal_expiry_days"`     // 14
	// v0.5 Focus Roster & dual-channel people portrait defaults.
	FocusPeopleLimit          int  `json:"focus_people_limit"`           // default 25 (range 5..100)
	PeoplePortraitDualChannel bool `json:"people_portrait_dual_channel"` // default true
	// v0.6 standing auto-promotion shadow switch and corroborated S6 four-facet switch.
	StandingAutoPromote           string `json:"standing_auto_promote,omitempty"`             // "shadow" (default) | "active"
	OverviewStanding              string `json:"overview_standing,omitempty"`                 // "shadow" (default) | "single" | "direct" (v0.7)
	AllowS6CorroboratedFourFacets *bool  `json:"allow_s6_corroborated_four_facets,omitempty"` // default true (3-condition gated S6 backflow)
	// StandingProfile selects the standing nucleus profile (persona-extension.json
	// "standing_profile"): "" / "legacy" keeps the v05/v06 band allocator byte-identical;
	// "core15" selects the deterministic <=15-rule core with standing_bytes=8192 and welded
	// subjects; "applicability" selects the applicability-ordered 32768-byte profile;
	// "nucleus4k" selects the <=4 KB zero-loss segmented standing nucleus (3800 B content +
	// 296 B headroom, standing_bytes=4096) with migrated entries preserved in dynamic recall.
	// memory_source.go resolves it with ENKEEP_STANDING_PROFILE env precedence and
	// memsrc.NormalizeStandingProfile canonicalizes unknown values to legacy.
	StandingProfile string `json:"standing_profile,omitempty"`
	// SettleV2 enables the v2 settlement engine (persona-extension.json
	// "settle_v2"): "" / "off" keeps the legacy frequency promotion and every
	// existing behavior byte-identical; "shadow" runs the pure settle package
	// read-only alongside the old pipeline and writes a content-free diff report;
	// "on" lets state/event/plan core-slot entries be adjudicated by settle.Settle
	// with COW-persisted closures. SettleV2Mode resolves the ENKEEP_SETTLE_V2
	// environment override first (offline/shadow evaluation); unknown values
	// normalize to off.
	SettleV2 string `json:"settle_v2,omitempty"`
	// ApplicabilityMerge controls the evidence-based applicability merge,
	// non-mutating periodic passes, valid-time-only retirement, condition-
	// preserving ledger compacts, and portrait guardrail origin retention
	// ("off" | "shadow" | "on", default "off"). ENKEEP_APPLICABILITY_MERGE
	// overrides this setting when non-empty; unknown values normalize to off.
	ApplicabilityMerge string `json:"applicability_merge,omitempty"`
	// ApplicabilityMergeCoercedFromConfig records in-memory that app-level
	// config parsing folded a configured "on" value to "shadow" so curate can
	// report config-source coercion warnings distinctly from env overrides.
	ApplicabilityMergeCoercedFromConfig bool `json:"-"`
	// ClaimsRead controls per-group applicability reading across exits,
	// retirement, and overview promotion ("off" | "shadow" | "on", default
	// "off"). ENKEEP_CLAIMS_READ overrides this setting when non-empty;
	// unknown values normalize to off.
	ClaimsRead string `json:"claims_read,omitempty"`
	// OverviewPrincipleV2 controls the dual-lane overview synthesis shadow
	// evaluation separating hard collaboration contracts from bounded cognitive
	// principles ("off" | "shadow", default "off"). ENKEEP_OVERVIEW_PRINCIPLE_V2
	// overrides this setting when non-empty; any other value (including "on")
	// is treated as a config error, falls back to "off", and records the error.
	OverviewPrincipleV2      string `json:"overview_principle_v2,omitempty"`
	OverviewPrincipleV2Error string `json:"-"`

	BackfillDays int    `json:"backfill_days"` // the first-run replay's reach in days (4.1); 0: none
	RerunRange   string `json:"rerun_range"`   // "YYYY-MM-DD..YYYY-MM-DD": days to digest again with the current daily prompt, once each
	StaleDays    int    `json:"stale_days"`    // 30
	// SelfcardAtlas enables the self-card and atlas consumption surface
	// (persona-extension.json "selfcard_atlas"), a plain boolean defaulting
	// to false. When false (the default) the memory.entries surface, the
	// exit compilation and every existing behavior stay byte-identical. When
	// true the first block is the frozen self-card and atlas surface: self card projected from
	// settle core-slot currents, the value-free memory atlas, the <=15-rule
	// core nucleus, and the once-per-day freeze with C0/C1 correction break;
	// the exit-gate CLI audits the same surface. SelfcardAtlasOn resolves the
	// ENKEEP_SELFCARD_ATLAS environment override first (offline/gate evaluation).
	SelfcardAtlas bool `json:"selfcard_atlas"`
	// WireApplicability controls whether memory.entries attaches optional folded
	// applicability blocks (where/who/when) via settle.FoldForWire (default false).
	// When false, wire output stays byte-for-byte identical to the legacy path.
	// WireApplicabilityOn resolves ENKEEP_WIRE_APPLICABILITY first.
	WireApplicability bool `json:"wire_applicability"`
	// StanceLayer controls the isolated judgement-and-stance memory layer
	// ("off" | "shadow" | "on", default "off").
	//   - "off": no extraction, no snapshot loading, zero impact on memory.entries.
	//   - "shadow": incremental daily extraction writes to stances-state.json; serving omits stances.
	//   - "on": daily extraction + serving dynamic recall pool includes active/tentative stances.
	// StanceLayerMode resolves $ENKEEP_STANCE_LAYER > setting > "off".
	StanceLayer string `json:"stance_layer"`
	// StanceV2Mode controls the isolated exchange-pair extraction and conservative
	// three-state stance shadow pipeline ("off" | "shadow" | "on", default "shadow").
	//   - "off": no extraction, zero disk I/O, zero impact on memory.entries.
	//   - "shadow" (default): post-commit daily pass writes only to <dataDir>/stance-shadow-v2/
	//     under its own file lock with zero mutation of state.json or memory.entries.
	//   - "on": enables the isolated pipeline for downstream readers without mutating legacy state.
	// EffectiveStanceV2Mode resolves $ENKEEP_STANCE_V2_MODE > setting > "shadow".
	StanceV2Mode string         `json:"stance_v2_mode"`
	StanceV2     StanceV2Config `json:"stance_v2,omitempty"`
	// ResidentBytes is the room the standing set is chosen for (0.2.0-beta.52): the hub's standing room for the
	// extension, 1400 while the hub gives 1536 after its ledger; raise it when the hub gives more.
	ResidentBytes int `json:"resident_bytes"` // 1400
	// FastMinutes is how often the correction fast path looks at today's assistant conversations (RunFast); 0: off.
	FastMinutes int `json:"fast_minutes"` // 10

	// The model route (0.2.0-beta.30, docs/model-routes.md): "chain" tries ModelPrimary in order, then ModelLong for
	// a call estimated above ModelLongAbove tokens (input and room for the answer), else ModelShort, then ModelFallback
	// in order; "purpose" is the behaviour before: every call on the model of the extension's purpose in the hub's
	// model settings.
	ModelRoute     string   `json:"model_route"`      // chain
	ModelPrimary   []string `json:"model_primary"`    // none: set it to the connection's fast model
	ModelLong      string   `json:"model_long"`       // empty by default; configure explicitly
	ModelShort     string   `json:"model_short"`      // empty by default; configure explicitly
	ModelFallback  []string `json:"model_fallback"`   // none: tried after model_long/model_short in order
	ModelLongAbove int      `json:"model_long_above"` // 16000
	ModelTimeout   int      `json:"model_timeout"`    // 180 seconds each candidate may take
	// ModelEffort is the optional reasoning effort hint for routed main-pipeline calls:
	// "" (default: omit, preserving Hub/provider defaults), "off", "low", "medium",
	// "high", "xhigh", or "max". Sent via model.complete candidates when the Hub
	// advertises model_candidate_effort; a non-empty per-request Request.Effort takes precedence.
	ModelEffort string `json:"model_effort"`

	// HistoryLane is the configuration block for the opt-in KB history backfill lane
	// (default disabled; see history_config.go and docs/extensions/enkeep-memory.md).
	HistoryLane HistoryLaneConfig `json:"history_lane"`
}

// ValidModelEffort reports whether e is an accepted main-route effort hint.
// "" leaves the Hub/provider default untouched; "minimal" is excluded because
// the Hub messages path ignores it.
func ValidModelEffort(e string) bool {
	switch strings.ToLower(strings.TrimSpace(e)) {
	case "", "off", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

// NormalizeModelEffort canonicalizes a main-route effort hint, returning ""
// for empty or unrecognized values.
func NormalizeModelEffort(e string) string {
	s := strings.ToLower(strings.TrimSpace(e))
	if ValidModelEffort(s) {
		return s
	}
	return ""
}

// Route is the model route the settings ask for; nil: every call on the purpose's model.
func (c Config) Route() *model.Route {
	if c.ModelRoute == "purpose" {
		return nil
	}
	rt := &model.Route{
		Primary:   slices.Clone(c.ModelPrimary),
		Long:      c.ModelLong,
		Short:     c.ModelShort,
		Fallback:  slices.Clone(c.ModelFallback),
		LongAbove: c.ModelLongAbove,
		Timeout:   c.ModelTimeout,
		Effort:    NormalizeModelEffort(c.ModelEffort),
	}
	if !rt.Enabled() {
		return nil
	}
	return rt
}

// FocusLimit returns the clamped Focus Roster limit (default 25, range 5..100).
func (c Config) FocusLimit() int {
	return people.NormalizeFocusLimit(c.FocusPeopleLimit)
}

// SelfcardAtlasEnv overrides the selfcard_atlas boolean setting for offline
// evaluation and gate runs, following the extension's env-override convention.
// Truthy tokens: 1, true, on, yes; falsy: 0, false, off, no. Any other value
// is ignored and the saved setting is used.
const SelfcardAtlasEnv = "ENKEEP_SELFCARD_ATLAS"

// SelfcardAtlasOn resolves the effective selfcard_atlas switch: the environment override
// wins when it carries a recognized boolean token; otherwise the saved
// persona setting (default false).
func (c Config) SelfcardAtlasOn() bool {
	if env := strings.TrimSpace(os.Getenv(SelfcardAtlasEnv)); env != "" {
		switch strings.ToLower(env) {
		case "1", "true", "on", "yes":
			return true
		case "0", "false", "off", "no":
			return false
		}
	}
	return c.SelfcardAtlas
}

// WireApplicabilityEnv overrides the wire_applicability boolean setting.
// Truthy tokens: 1, true, on, yes; falsy: 0, false, off, no. Any other value
// is ignored and the saved setting is used.
const WireApplicabilityEnv = "ENKEEP_WIRE_APPLICABILITY"

// WireApplicabilityOn resolves the effective wire_applicability switch: the
// environment override wins when it carries a recognized boolean token;
// otherwise the saved configuration value (default false).
func (c Config) WireApplicabilityOn() bool {
	if env := strings.TrimSpace(os.Getenv(WireApplicabilityEnv)); env != "" {
		switch strings.ToLower(env) {
		case "1", "true", "on", "yes":
			return true
		case "0", "false", "off", "no":
			return false
		}
	}
	return c.WireApplicability
}

// StandingAutoPromoteEnv, when set, overrides the standing_auto_promote setting ("shadow" | "active"). Any value other
// than "active" means shadow.
const StandingAutoPromoteEnv = "ENKEEP_STANDING_AUTO_PROMOTE"

// LedgerPolicy returns the resolved v0.6 ledger governance policy (default: shadow auto-promote + gated S6 backflow).
// standing_auto_promote resolves as: $ENKEEP_STANDING_AUTO_PROMOTE > the setting > "shadow".
func (c Config) LedgerPolicy() ledger.Policy {
	pol := ledger.DefaultPolicy()
	if strings.TrimSpace(c.StandingAutoPromote) != "" {
		pol.StandingAutoPromoteMode = ledger.NormalizeStandingAutoPromoteMode(c.StandingAutoPromote)
	}
	if env := strings.TrimSpace(os.Getenv(StandingAutoPromoteEnv)); env != "" {
		pol.StandingAutoPromoteMode = ledger.NormalizeStandingAutoPromoteMode(env)
	}
	if c.AllowS6CorroboratedFourFacets != nil {
		pol.AllowS6CorroboratedFourFacets = *c.AllowS6CorroboratedFourFacets
	}
	return pol.Normalized()
}

// Single-source cut-over modes for the standing set:
//   - "shadow" (default): the standing set is still the 0.6 one (overview patterns stand directly); every completed
//     daily run also compiles the single-source set and writes a line-by-line anonymous diff of the two, so a week of
//     diffs is reviewed before the cut-over.
//   - "single": overview patterns never stand; the ledger and the portrait (which the overview's patterns were handed
//     to by migrate-v07 -apply) are the only standing sources. The daily diff keeps being written.
//   - "direct": the 0.6 standing set without the daily diff.
const (
	OverviewStandingShadow = "shadow"
	OverviewStandingSingle = "single"
	OverviewStandingDirect = "direct"
	// OverviewStandingEnv, when set, overrides the overview_standing setting.
	OverviewStandingEnv = "ENKEEP_OVERVIEW_STANDING"
)

// NormalizeOverviewStanding maps s to a known mode, "shadow" when unknown or empty.
func NormalizeOverviewStanding(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case OverviewStandingSingle, "single_source", "single-source":
		return OverviewStandingSingle
	case OverviewStandingDirect, "legacy":
		return OverviewStandingDirect
	default:
		return OverviewStandingShadow
	}
}

// OverviewStandingMode resolves overview_standing as $ENKEEP_OVERVIEW_STANDING > the setting > "shadow".
func (c Config) OverviewStandingMode() string {
	if env := strings.TrimSpace(os.Getenv(OverviewStandingEnv)); env != "" {
		return NormalizeOverviewStanding(env)
	}
	return NormalizeOverviewStanding(c.OverviewStanding)
}

// ClaimsRead switch values and environment override (canonical definitions in exitline).
const (
	ClaimsReadOff    = exitline.ClaimsReadOff
	ClaimsReadShadow = exitline.ClaimsReadShadow
	ClaimsReadOn     = exitline.ClaimsReadOn
	ClaimsReadEnv    = exitline.ClaimsReadEnv
)

// NormalizeClaimsRead canonicalizes raw into off | shadow | on, defaulting
// empty or unknown values to off.
func NormalizeClaimsRead(s string) string {
	return exitline.NormalizeClaimsRead(s)
}

// ClaimsReadMode resolves claims_read as $ENKEEP_CLAIMS_READ > setting > "off".
func (c Config) ClaimsReadMode() string {
	if env := strings.TrimSpace(os.Getenv(ClaimsReadEnv)); env != "" {
		return NormalizeClaimsRead(env)
	}
	return NormalizeClaimsRead(c.ClaimsRead)
}

// StanceLayer switch values and environment override.
const (
	StanceLayerOff    = "off"
	StanceLayerShadow = "shadow"
	StanceLayerOn     = "on"
	StanceLayerEnv    = "ENKEEP_STANCE_LAYER"
)

// NormalizeStanceLayer canonicalizes raw into off | shadow | on, defaulting
// empty or unknown values to off.
func NormalizeStanceLayer(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case StanceLayerShadow:
		return StanceLayerShadow
	case StanceLayerOn:
		return StanceLayerOn
	default:
		return StanceLayerOff
	}
}

// StanceLayerMode resolves stance_layer as $ENKEEP_STANCE_LAYER > setting > "off".
func (c Config) StanceLayerMode() string {
	if env := strings.TrimSpace(os.Getenv(StanceLayerEnv)); env != "" {
		return NormalizeStanceLayer(env)
	}
	return NormalizeStanceLayer(c.StanceLayer)
}

// StanceV2 switch values and environment override.
const (
	StanceV2Off    = "off"
	StanceV2Shadow = "shadow"
	StanceV2On     = "on"
	StanceV2Env    = "ENKEEP_STANCE_V2_MODE"
)

// StanceV2Config holds normalized settings for the isolated stance-v2 shadow pipeline.
type StanceV2Config struct {
	Mode string `json:"mode,omitempty"`
}

// NormalizeStanceV2Mode canonicalizes raw into off | shadow | on, defaulting
// empty or unknown values to shadow.
func NormalizeStanceV2Mode(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case StanceV2Off:
		return StanceV2Off
	case StanceV2On:
		return StanceV2On
	default:
		return StanceV2Shadow
	}
}

// EffectiveStanceV2Mode resolves stance_v2_mode as $ENKEEP_STANCE_V2_MODE > setting > "shadow".
func (c Config) EffectiveStanceV2Mode() string {
	if env := strings.TrimSpace(os.Getenv(StanceV2Env)); env != "" {
		return NormalizeStanceV2Mode(env)
	}
	if strings.TrimSpace(c.StanceV2Mode) != "" {
		return NormalizeStanceV2Mode(c.StanceV2Mode)
	}
	if strings.TrimSpace(c.StanceV2.Mode) != "" {
		return NormalizeStanceV2Mode(c.StanceV2.Mode)
	}
	return StanceV2Shadow
}

// ResolvedStanceV2 returns the normalized StanceV2Config snapshot.
func (c Config) ResolvedStanceV2() StanceV2Config {
	return StanceV2Config{Mode: c.EffectiveStanceV2Mode()}
}

// Defaults are the settings when nothing is set.
func Defaults() Config {
	return Config{
		Mode: "auto", ShadowDays: 14, DailyAt: "03:30", WeeklyAt: "05:30",
		DailyTier: "small", WeeklyTier: "medium",
		ActivityDays: 3, Tiers: true, EngagedDays: 30, NoiseMembers: 200, MentionWindow: 15, AdmitAllBelowTokens: 20000, AIMinRelevance: 60,
		Graph: true, BackfillDays: DefaultBackfillDays, AutoApplyKinds: []string{"person_card"}, AutoApplyMinPrecision: 0.95, ProposalExpiryDays: 14,
		FocusPeopleLimit: people.DefaultFocusLimit, PeoplePortraitDualChannel: true,
		StandingAutoPromote: ledger.StandingAutoPromoteShadow,
		StandingProfile:     "legacy",
		SettleV2:            SettleV2Off,
		ApplicabilityMerge:  ApplicabilityMergeOff,
		ClaimsRead:          ClaimsReadOff,
		OverviewPrincipleV2: OverviewPrincipleV2Off,
		SelfcardAtlas:       false,
		WireApplicability:   false,
		StanceLayer:         StanceLayerOff,
		StanceV2Mode:        StanceV2Shadow,
		StanceV2:            StanceV2Config{Mode: StanceV2Shadow},
		StaleDays:           30, ResidentBytes: 1400, FastMinutes: 10,
		ModelRoute: "chain", ModelLong: "",
		ModelShort: "", ModelLongAbove: 16000, ModelTimeout: 180, ModelEffort: "",
		HistoryLane: DefaultHistoryLane(),
	}
}

// ParseConfig reads the settings over the defaults.
func ParseConfig(raw json.RawMessage) (Config, error) {
	c := Defaults()
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &c); err != nil {
			return c, err
		}
		// The names before 0.2.0 (the hub's install preview took them for secrets: "token", "private_key"). A hub
		// keeps a configuration as it was saved, so they can still be there: a value set under the old name counts
		// when the new one is at its default, and privacy keywords from both are kept, so none is ever lost.
		var old struct {
			AdmitAllBelowTokens *int     `json:"admit_all_below_tokens"`
			PrivateKeywords     []string `json:"private_keywords"`
		}
		if err := json.Unmarshal(raw, &old); err != nil {
			return c, err
		}
		if old.AdmitAllBelowTokens != nil && c.AdmitAllBelowTokens == Defaults().AdmitAllBelowTokens {
			c.AdmitAllBelowTokens = *old.AdmitAllBelowTokens
		}
		for _, k := range old.PrivateKeywords {
			if !slices.Contains(c.PrivateKeywords, k) {
				c.PrivateKeywords = append(c.PrivateKeywords, k)
			}
		}
	}
	if !ValidModelEffort(c.ModelEffort) {
		return c, fmt.Errorf("model_effort: want one of \"\"|off|low|medium|high|xhigh|max, got %q", c.ModelEffort)
	}
	c.ModelEffort = NormalizeModelEffort(c.ModelEffort)
	// History Lane block: refuse malformed dates/windows/source ids, then clamp the
	// numeric sub-limits into the process-wide guardrails. The block defaults to disabled.
	if err := c.HistoryLane.Validate(); err != nil {
		return c, err
	}
	c.HistoryLane = c.HistoryLane.Normalize()
	if mode, err := ParseOverviewPrincipleV2(c.OverviewPrincipleV2); err != nil {
		c.OverviewPrincipleV2 = OverviewPrincipleV2Off
		c.OverviewPrincipleV2Error = err.Error()
	} else {
		c.OverviewPrincipleV2 = mode
		c.OverviewPrincipleV2Error = ""
	}
	c.StanceLayer = NormalizeStanceLayer(c.StanceLayer)
	var rawKeys map[string]json.RawMessage
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &rawKeys)
	}
	_, hasTopStanceV2 := rawKeys["stance_v2_mode"]
	_, hasNestedStanceV2 := rawKeys["stance_v2"]
	if !hasTopStanceV2 && hasNestedStanceV2 && strings.TrimSpace(c.StanceV2.Mode) != "" {
		c.StanceV2Mode = NormalizeStanceV2Mode(c.StanceV2.Mode)
	} else {
		c.StanceV2Mode = NormalizeStanceV2Mode(c.StanceV2Mode)
	}
	c.StanceV2.Mode = c.StanceV2Mode
	return c, nil
}

func (c Config) triage() triage.Config {
	return triage.Config{ActivityDays: c.ActivityDays, Tiers: c.Tiers, EngagedDays: c.EngagedDays, NoiseMembers: c.NoiseMembers, MentionWindow: c.MentionWindow, AdmitAllBelow: c.AdmitAllBelowTokens,
		AIMinRelevance: c.AIMinRelevance, PinChats: c.PinChats, BlockChats: c.BlockChats, BlockSenders: c.BlockSenders,
		BulkDomains: c.BulkDomains, Private: c.PrivateKeywords}
}

func tier(s string) model.Tier {
	if s == "medium" {
		return model.Medium
	}
	return model.Small
}

// Shadow says whether the curator only proposes (never writes) on day `now`.
func (c Config) Shadow(installed string, now time.Time) bool {
	switch c.Mode {
	case "shadow":
		return true
	case "review":
		return false
	}
	t, err := time.Parse(time.RFC3339, installed)
	if err != nil {
		return true
	}
	return now.Sub(t) < time.Duration(c.ShadowDays)*24*time.Hour
}

// RerunDays are the days of RerunRange in order, at most 31; empty when it is unset or not a valid range.
func (c Config) RerunDays() []string {
	from, to, ok := strings.Cut(c.RerunRange, "..")
	if !ok {
		return nil
	}
	a, err1 := time.Parse("2006-01-02", from)
	b, err2 := time.Parse("2006-01-02", to)
	if err1 != nil || err2 != nil || b.Before(a) {
		return nil
	}
	var days []string
	for d := a; !d.After(b) && len(days) < 31; d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format("2006-01-02"))
	}
	return days
}

// ParseScheduleTime parses an "HH:MM" local wall-clock schedule on now's calendar day in loc.
// An empty or whitespace string explicitly disables that automatic schedule and returns (zero, false);
// malformed or out-of-range times also return (zero, false) rather than silently defaulting to 00:00.
func ParseScheduleTime(hhmm string, now time.Time, loc *time.Location) (time.Time, bool) {
	s := strings.TrimSpace(hhmm)
	if s == "" {
		return time.Time{}, false
	}
	hs, ms, ok := strings.Cut(s, ":")
	if !ok || len(hs) == 0 || len(hs) > 2 || len(ms) != 2 {
		return time.Time{}, false
	}
	for _, ch := range hs + ms {
		if ch < '0' || ch > '9' {
			return time.Time{}, false
		}
	}
	h, err1 := strconv.Atoi(hs)
	m, err2 := strconv.Atoi(ms)
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return time.Time{}, false
	}
	if loc == nil {
		loc = now.Location()
	}
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, loc), true
}
