// Package ledger implements the v0.5 stateful rule and anti-misread guardrail sidecar ledger
// persisted in ledger-state.json beside state.json.
//
// Rules and guardrails live on Clock A: they never become dormant from quiet days alone, accumulate
// deterministic evidence/violation/counter counts in Go code (never invented by the model), emit
// high-leverage confirmation proposals (rule_promote_hard, rule_sharpen, guardrail_new, rule_reconcile),
// supply a compact Digest() into daily extraction to prevent fragmentation, and export read-only
// []entry.ResidentLedgerItem projections for downstream memsrc compilation with zero circular imports.
package ledger

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// File is the ledger state file stored beside state.json in the extension data directory.
const File = "ledger-state.json"

// StateVersion is the current persisted ledger-state.json schema version.
const StateVersion = 1

// RuleKind categorizes a ledger rule (aligned with Stage 0 entry.LedgerKind* constants).
type RuleKind string

const (
	KindRule             RuleKind = entry.LedgerKindRule             // "rule": collaboration rule constraining AI behavior
	KindGuardrail        RuleKind = entry.LedgerKindGuardrail        // "guardrail": anti-misread interaction boundary
	KindCognitivePattern RuleKind = entry.LedgerKindCognitivePattern // "cognitive_pattern": communication/cognition pattern affecting AI interpretation
	KindPrinciple        RuleKind = entry.LedgerKindPrinciple        // "principle": cross-event cognitive principle ([原], v0.7 single source)
)

// RuleKinds lists all valid RuleKind values in canonical display order.
var RuleKinds = []RuleKind{KindGuardrail, KindRule, KindCognitivePattern, KindPrinciple}

// Valid reports whether k is a known RuleKind.
func (k RuleKind) Valid() bool {
	return slices.Contains(RuleKinds, k)
}

// ParseRuleKind normalizes s and returns the matching RuleKind when valid.
func ParseRuleKind(s string) (RuleKind, bool) {
	k := RuleKind(strings.ToLower(strings.TrimSpace(s)))
	if !k.Valid() {
		return "", false
	}
	return k, true
}

// RuleStatus is the lifecycle status of a ledger rule (aligned with Stage 0 entry.LedgerStatus* constants).
type RuleStatus string

const (
	StatusProposed RuleStatus = entry.LedgerStatusProposed // "proposed": awaiting user confirmation or multi-day evidence
	StatusActive   RuleStatus = entry.LedgerStatusActive   // "active": in force, eligible for resident and recall
	StatusHard     RuleStatus = entry.LedgerStatusHard     // "hard": red-line rule with top resident priority
	StatusDemoted  RuleStatus = entry.LedgerStatusDemoted  // "demoted": stepped down by counter-examples or user action
	StatusRetired  RuleStatus = entry.LedgerStatusRetired  // "retired": rejected by user or merged into another rule
)

// RuleStatuses lists all valid RuleStatus values.
var RuleStatuses = []RuleStatus{StatusProposed, StatusActive, StatusHard, StatusDemoted, StatusRetired}

// Valid reports whether st is a known RuleStatus.
func (st RuleStatus) Valid() bool {
	return slices.Contains(RuleStatuses, st)
}

// Live reports whether a rule in status st is neither retired nor demoted.
func (st RuleStatus) Live() bool {
	return st == StatusProposed || st == StatusActive || st == StatusHard
}

// StandingEligible reports whether a rule in status st may enter the resident standing set.
func (st RuleStatus) StandingEligible() bool {
	return st == StatusActive || st == StatusHard
}

// Rule origin constants.
const (
	OriginExtracted        = "extracted"
	OriginSeedConfirmed    = "seed_confirmed"
	OriginSeedHypothesis   = "seed_hypothesis"
	OriginUserAuthored     = "user_authored"
	OriginCorroboratedClue = "corroborated_clue"
	// OriginOverviewSynth marks a rule the periodic overview synthesized and handed to the ledger (v0.7 single
	// source): the overview no longer feeds the standing set itself.
	OriginOverviewSynth = "overview_synth"
)

// Hard promotion reason constants.
const (
	HardUserConfirmed     = "user_confirmed"
	HardViolationPromoted = "violation_promoted"
	HardSeedHard          = "seed_hard"
)

// PermissionPolarity constants classify whether a rule grants/relaxes or restricts/verifies permissions.
// Rules with PermissionGrantOrRelax (or unknown/empty polarity) must never auto-promote to standing or Band 0 hot slot.
const (
	PermissionGrantOrRelax     = entry.PermissionGrantOrRelax
	PermissionRestrictOrVerify = entry.PermissionRestrictOrVerify
	PermissionNeutral          = entry.PermissionNeutral
)

// NormalizePermissionPolarity returns a canonical PermissionPolarity value, or "" if unknown.
func NormalizePermissionPolarity(s string) string {
	return entry.NormalizePermissionPolarity(s)
}

// PromotionBasis method constants record how a rule attained standing eligibility.
const (
	PromotionMethod1107Strict  = "1107_strict"
	PromotionMethod2w2sRelaxed = "2w2s_relaxed"
	PromotionMethodUser        = "user"
	PromotionMethodSeed        = "seed"
	// PromotionMethodOverviewSynth records a rule migrated from an overview pattern that passed standing eligibility on its own
	// same-source leaf evidence (v0.7): not a new auto-promotion, so the shadow auto-promotion hold does not apply.
	PromotionMethodOverviewSynth = "overview_synth"
)

// PromotionBasis records auditable provenance for how a rule was promoted to standing without adding a new status enum.
type PromotionBasis struct {
	ISOWeeks   int      `json:"iso_weeks,omitempty"`
	SceneTypes []string `json:"scene_types,omitempty"`
	QuoteIDs   []string `json:"quote_ids,omitempty"` // non-S6 user quote L0 IDs or qr refs (capped at 5)
	Method     string   `json:"method,omitempty"`    // "1107_strict" | "2w2s_relaxed" | "user" | "seed"
}

// Polarity constants for collaboration rules.
const (
	PolarityAct         = "act"
	PolarityCheck       = "check"
	PolarityCommunicate = "communicate"
	PolarityRoute       = "route"
)

// Polarities lists allowed rule polarity values.
var Polarities = []string{PolarityAct, PolarityCheck, PolarityCommunicate, PolarityRoute}

// NormalizePolarity returns a valid polarity or "" if unknown.
func NormalizePolarity(s string) string {
	p := strings.ToLower(strings.TrimSpace(s))
	if slices.Contains(Polarities, p) {
		return p
	}
	return ""
}

// Relation kinds emitted during daily extraction or mapping against an existing rule.
const (
	RelReinforce = "reinforce"
	RelViolation = "violation"
	RelCounter   = "counter"
)

// NormalizeRel normalizes a ledger relation verb, returning "" if unrecognized.
func NormalizeRel(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case RelReinforce, "support", "confirm":
		return RelReinforce
	case RelViolation, "violate", "correction":
		return RelViolation
	case RelCounter, "contradict", "exception":
		return RelCounter
	default:
		return ""
	}
}

// Proposal kinds emitted deterministically by ledger accounting.
const (
	PropRulePromoteHard = "rule_promote_hard"
	PropRuleSharpen     = "rule_sharpen"
	PropRuleDemote      = "rule_demote"
	PropRuleReconcile   = "rule_reconcile"
	PropGuardrailNew    = "guardrail_new"
)

// Pole expresses one side of a two-pole conditional rule ("when A -> X; when B -> Y").
type Pole struct {
	When   string `json:"when"`
	Choice string `json:"choice"`
}

// SightingEvent records one timestamped violation or counter sighting for deterministic window counts.
type SightingEvent struct {
	ID    string `json:"id"`
	Day   string `json:"day"`
	Quote string `json:"quote,omitempty"`
}

// LedgerRule is one stateful collaboration rule, anti-misread guardrail, or cognitive/communication pattern.
// All counters (EvidenceCount, ViolationCount, RecentViol14d, CounterCount) are computed deterministically in Go.
type LedgerRule struct {
	ID          string   `json:"id"`                     // stable ID: lr-<hash10> / lg-<hash10> / lp-<hash10>
	Kind        RuleKind `json:"kind"`                   // rule | guardrail | cognitive_pattern
	Scope       string   `json:"scope"`                  // "global" | "project:<name>" | "runtime:<name>"
	Polarity    string   `json:"polarity,omitempty"`     // act | check | communicate | route
	Text        string   `json:"text"`                   // canonical full wording
	CompactText string   `json:"compact_text,omitempty"` // curated compact wording for resident compilation
	Exception   string   `json:"exception,omitempty"`
	Poles       []Pole   `json:"poles,omitempty"`

	// Authority and confirmation state.
	Status          RuleStatus `json:"status"`
	Origin          string     `json:"origin"`                     // extracted | seed_confirmed | seed_hypothesis | user_authored | corroborated_clue
	ConfirmedBy     string     `json:"confirmed_by,omitempty"`     // user | seed | evidence_auto
	ConfirmedAt     string     `json:"confirmed_at,omitempty"`     // YYYY-MM-DD or RFC 3339
	HardReason      string     `json:"hard_reason,omitempty"`      // user_confirmed | violation_promoted | seed_hard
	GuardrailExempt bool       `json:"guardrail_exempt,omitempty"` // true only for pure interaction guardrails
	MergedInto      string     `json:"merged_into,omitempty"`

	// Deterministic stateful accumulators (always maintained by Go code).
	EvidenceIDs     []string        `json:"evidence_ids,omitempty"`
	EvidenceCount   int             `json:"evidence_count"`
	DistinctDays    []string        `json:"distinct_days,omitempty"`
	DistinctScenes  []string        `json:"distinct_scenes,omitempty"`
	ViolationIDs    []string        `json:"violation_ids,omitempty"`
	ViolationCount  int             `json:"violation_count"`
	ViolationDays   []string        `json:"violation_days,omitempty"`
	ViolationEvents []SightingEvent `json:"violation_events,omitempty"`
	RecentViol14d   int             `json:"recent_violations_14d"`
	CounterIDs      []string        `json:"counter_ids,omitempty"`
	CounterCount    int             `json:"counter_count"`
	CounterDays     []string        `json:"counter_days,omitempty"`
	CounterEvents   []SightingEvent `json:"counter_events,omitempty"`
	FirstSeen       string          `json:"first_seen"`
	LastEvidenceAt  string          `json:"last_evidence_at"`
	LastViolationAt string          `json:"last_violation_at,omitempty"`
	UserEdited      bool            `json:"user_edited,omitempty"` // T0 user wording lock; curation never overwrites

	// Optional scene-gating, retrieval subjects, and provenance metadata.
	Categories  []string `json:"categories,omitempty"`
	OriginSpace string   `json:"origin_space,omitempty"`
	Subjects    []string `json:"subjects,omitempty"`
	// Situation is the optional trigger or occasion clause curated for the rule.
	// ScenarioTags holds at most two canonical entry.Scenarios codes.
	Situation    string   `json:"situation,omitempty"`
	ScenarioTags []string `json:"scenario_tags,omitempty"`
	Provenance   string   `json:"provenance,omitempty"`

	// v0.6 forward-compatible hydration and governance metadata (all omitempty; never mutates 0.5.4 DistinctDays).
	HydratedDays       []string        `json:"hydrated_days,omitempty"`
	HydratedWeeks      []string        `json:"hydrated_weeks,omitempty"`
	HydratedSceneTypes []string        `json:"hydrated_scene_types,omitempty"`
	PromotionBasis     *PromotionBasis `json:"promotion_basis,omitempty"`
	PermissionPolarity string          `json:"permission_polarity,omitempty"` // grant_or_relax | restrict_or_verify | neutral
	SupersedesRuleID   string          `json:"supersedes_rule_id,omitempty"`  // conflict-winner superseding chain
	ReviewBy           string          `json:"review_by,omitempty"`           // YYYY-MM-DD decay/review check date

	// v0.7 (omitempty; ignored by 0.6 readers): up to MaxBoundClasses depth-1 classes the rule rests on in place of an
	// abstract umbrella entry, each checked against the rule's wording on its own (BindClasses).
	BoundClasses []string `json:"bound_classes,omitempty"`
}

// EffectiveText returns CompactText when present, otherwise Text.
func (r *LedgerRule) EffectiveText() string {
	if r == nil {
		return ""
	}
	if s := strings.TrimSpace(r.CompactText); s != "" {
		return s
	}
	return strings.TrimSpace(r.Text)
}

// LastViolated returns the most recent violation date (YYYY-MM-DD) for r.
func (r *LedgerRule) LastViolated() string {
	if r == nil {
		return ""
	}
	return r.LastViolationAt
}

// Active reports whether r is live, unmerged, and eligible to participate in active/hard enforcement.
func (r *LedgerRule) Active() bool {
	if r == nil || r.MergedInto != "" {
		return false
	}
	return r.Status.StandingEligible()
}

// RuleProposal is a deterministic high-leverage suggestion produced by the ledger accounting engine.
type RuleProposal struct {
	Kind     string   `json:"kind"` // rule_promote_hard | rule_sharpen | rule_demote | rule_reconcile | guardrail_new
	RuleID   string   `json:"rule_id"`
	OtherIDs []string `json:"other_ids,omitempty"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Quotes   []string `json:"quotes,omitempty"`
	Day      string   `json:"day,omitempty"`
}

// State is the persisted ledger-state.json document.
type State struct {
	Version                int                      `json:"version"`
	Rules                  map[string]*LedgerRule   `json:"rules"`
	MappedSig              string                   `json:"mapped_sig,omitempty"`
	MappedAt               string                   `json:"mapped_at,omitempty"`
	MappedRefused          int                      `json:"mapped_refused,omitempty"`
	UpdatedAt              string                   `json:"updated_at,omitempty"`
	RejectedLineages       []entry.LineageTombstone `json:"rejected_lineages,omitempty"`
	ProvenanceCacheVersion int                      `json:"provenance_cache_version,omitempty"`
}

// NewState initializes an empty ledger State.
func NewState() *State {
	return &State{
		Version: StateVersion,
		Rules:   map[string]*LedgerRule{},
	}
}

func (s *State) init() {
	if s.Version == 0 {
		s.Version = StateVersion
	}
	if s.Rules == nil {
		s.Rules = map[string]*LedgerRule{}
	}
}

// Clone returns a deep copy of s.
func (s *State) Clone() *State {
	if s == nil {
		return NewState()
	}
	b, err := json.Marshal(s)
	if err != nil {
		return NewState()
	}
	out := NewState()
	if err := json.Unmarshal(b, out); err != nil {
		return NewState()
	}
	out.init()
	return out
}

// RuleID deterministically derives a stable rule ID (lr-/lg-/lp- + 10 hex chars). Principles keep the lr- prefix so
// every ledger-ID check (mark wrong, lineage, portrait refs) recognizes them; the kind is part of the hash key.
func RuleID(kind RuleKind, scope, text string) string {
	prefix := "lr-"
	switch kind {
	case KindGuardrail:
		prefix = "lg-"
	case KindCognitivePattern:
		prefix = "lp-"
	}
	sc := strings.ToLower(strings.TrimSpace(scope))
	if sc == "" {
		sc = "global"
	}
	key := string(kind) + "|" + sc + "|" + norm.Q(text)
	h := sha1.Sum([]byte(key))
	return prefix + hex.EncodeToString(h[:])[:10]
}

// Resolve follows MergedInto chains (up to 5 hops) and returns the canonical rule, or nil if absent.
func (s *State) Resolve(id string) *LedgerRule {
	if s == nil || id == "" {
		return nil
	}
	cur := strings.TrimSpace(id)
	for i := 0; i < 5; i++ {
		r := s.Rules[cur]
		if r == nil {
			return nil
		}
		if r.MergedInto == "" || r.MergedInto == cur {
			return r
		}
		cur = r.MergedInto
	}
	return s.Rules[cur]
}

// Sorted returns rules matching keep (nil matches all) in deterministic priority order:
// hard > active > proposed > demoted > retired, then guardrail > rule > cognitive_pattern,
// then RecentViol14d desc, ViolationCount desc, EvidenceCount desc, ID asc.
func (s *State) Sorted(keep func(*LedgerRule) bool) []*LedgerRule {
	if s == nil {
		return nil
	}
	var out []*LedgerRule
	for _, r := range s.Rules {
		if r != nil && (keep == nil || keep(r)) {
			out = append(out, r)
		}
	}
	sortRules(out)
	return out
}

func sortRules(rules []*LedgerRule) {
	statusRank := func(st RuleStatus) int {
		switch st {
		case StatusHard:
			return 0
		case StatusActive:
			return 1
		case StatusProposed:
			return 2
		case StatusDemoted:
			return 3
		case StatusRetired:
			return 4
		default:
			return 5
		}
	}
	kindRank := func(k RuleKind) int {
		switch k {
		case KindGuardrail:
			return 0
		case KindRule:
			return 1
		case KindCognitivePattern:
			return 2
		default:
			return 3
		}
	}
	sort.Slice(rules, func(i, j int) bool {
		a, b := rules[i], rules[j]
		if ra, rb := statusRank(a.Status), statusRank(b.Status); ra != rb {
			return ra < rb
		}
		if a.RecentViol14d != b.RecentViol14d {
			return a.RecentViol14d > b.RecentViol14d
		}
		if a.ViolationCount != b.ViolationCount {
			return a.ViolationCount > b.ViolationCount
		}
		if ka, kb := kindRank(a.Kind), kindRank(b.Kind); ka != kb {
			return ka < kb
		}
		if a.EvidenceCount != b.EvidenceCount {
			return a.EvidenceCount > b.EvidenceCount
		}
		if a.LastEvidenceAt != b.LastEvidenceAt {
			return a.LastEvidenceAt > b.LastEvidenceAt
		}
		return a.ID < b.ID
	})
}

// Digest bounds for daily/fast extraction context injection.
const (
	DefaultDigestMaxRules = 80
	DefaultDigestMaxBytes = 3500
)

// Digest formats a compact "ID | Kind | CompactText" digest of live ledger rules for injection into
// daily and fast-path extraction prompts so repeated observations attach via ledger_ref instead of fragmenting.
// Non-exempt sensitive rules are excluded so private content never bleeds into unrelated daily extraction prompts.
func Digest(s *State, maxRules int) string {
	return s.Digest(maxRules)
}

// Digest formats up to maxRules live, unmerged, non-sensitive rules in compact "ID | Kind | CompactText" form,
// bounded to DefaultDigestMaxBytes (~3.5 KB). Returns "" when the ledger has no eligible rules.
func (s *State) Digest(maxRules int) string {
	if s == nil || len(s.Rules) == 0 {
		return ""
	}
	if maxRules <= 0 {
		maxRules = DefaultDigestMaxRules
	}
	rules := s.Sorted(func(r *LedgerRule) bool {
		if r.MergedInto != "" || !r.Status.Live() {
			return false
		}
		if !r.GuardrailExempt && (len(r.Categories) > 0 || r.OriginSpace != "") {
			return false
		}
		return strings.TrimSpace(r.EffectiveText()) != ""
	})
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	written := 0
	for _, r := range rules {
		if written >= maxRules {
			break
		}
		txt := clipRunes(strings.ReplaceAll(strings.TrimSpace(r.EffectiveText()), "\n", " "), 90)
		line := fmt.Sprintf("%s | %s | %s", r.ID, r.Kind, txt)
		addBytes := len(line)
		if written > 0 {
			addBytes++ // newline
		}
		if b.Len()+addBytes > DefaultDigestMaxBytes {
			break
		}
		if written > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
		written++
	}
	return b.String()
}

// Hash returns a deterministic FNV-128a hash over the ledger's sorted rules for cache invalidation.
func (s *State) Hash() [16]byte {
	var out [16]byte
	if s == nil || len(s.Rules) == 0 {
		return out
	}
	h := fnv.New128a()
	rules := s.Sorted(nil)
	for _, r := range rules {
		fmt.Fprintf(h, "%s|%s|%s|%s|%s|%s|%t|%d|%d|%d|%s|%d|%d|%d|%s|%s\n",
			r.ID, r.Kind, r.Status, r.Scope, r.Text, r.CompactText,
			r.GuardrailExempt, r.EvidenceCount, r.ViolationCount, r.RecentViol14d, r.MergedInto,
			len(r.HydratedDays), len(r.HydratedWeeks), len(r.HydratedSceneTypes),
			r.PermissionPolarity, r.SupersedesRuleID)
	}
	for _, ts := range s.RejectedLineages {
		fmt.Fprintf(h, "ts:%s|%s|%s\n", ts.LedgerRef, strings.Join(ts.EvidenceIDs, ","), ts.TextFingerprint)
	}
	copy(out[:], h.Sum(nil))
	return out
}

func clipRunes(s string, maxRunes int) string {
	rs := []rune(strings.TrimSpace(s))
	if maxRunes <= 0 || len(rs) <= maxRunes {
		return string(rs)
	}
	return string(rs[:maxRunes-1]) + "…"
}

func normalizeScope(scope string) string {
	sc := strings.TrimSpace(scope)
	if sc == "" || strings.EqualFold(sc, "global") {
		return "global"
	}
	return sc
}

func addUnique(list []string, vals ...string) []string {
	out := list
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func addSortedUnique(list []string, vals ...string) []string {
	out := addUnique(list, vals...)
	sort.Strings(out)
	return out
}

// mergeSortedUnique unions extra keys into base with O(n log n) deduplication and a single sort pass.
func mergeSortedUnique(base []string, extra map[string]bool) []string {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
	for _, v := range base {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for v := range extra {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func dayAdd(day string, delta int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.AddDate(0, 0, delta).Format("2006-01-02")
}

func cleanPoles(ps []Pole) []Pole {
	var out []Pole
	for _, p := range ps {
		w := strings.TrimSpace(p.When)
		c := strings.TrimSpace(p.Choice)
		if w == "" || c == "" || len(out) >= 2 {
			continue
		}
		out = append(out, Pole{When: clipRunes(w, 80), Choice: clipRunes(c, 80)})
	}
	return out
}

func compactPolesText(ps []Pole) string {
	var parts []string
	for _, p := range ps {
		w := strings.TrimSuffix(strings.TrimSpace(p.When), "时")
		c := strings.TrimRight(strings.TrimSpace(p.Choice), "。.")
		if w == "" || c == "" {
			continue
		}
		parts = append(parts, w+"时→"+c)
	}
	if len(parts) < 2 {
		return ""
	}
	return strings.Join(parts[:2], "；")
}
