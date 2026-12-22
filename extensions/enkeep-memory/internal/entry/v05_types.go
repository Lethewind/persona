package entry

import (
	"slices"
	"strings"
)

// SessionClass describes the interaction nature of a session, decoupled from its transport channel (S1/S3/S8).
type SessionClass string

const (
	// SessionDirectHuman is a user-initiated 1:1 interactive, reflective, or general conversation
	// (including S1 assistant chats and non-dispatched interactive S3 sessions).
	SessionDirectHuman SessionClass = "direct_human"
	// SessionCodingAgent is a tool-heavy or code-editing engineering agent session.
	SessionCodingAgent SessionClass = "coding_agent"
	// SessionDispatchedTask is a platform- or supervisor-dispatched task session (ByPersona or relay template).
	SessionDispatchedTask SessionClass = "dispatched_task"
	// SessionMetaDev is a session developing or debugging agents, prompts, or memory extensions themselves.
	SessionMetaDev SessionClass = "meta_dev"
	// SessionScheduled is a cron, scheduled patrol, or batch-export session (T3, dropped up front).
	SessionScheduled SessionClass = "scheduled"
)

// SessionClasses lists all known SessionClass values in canonical order.
var SessionClasses = []SessionClass{
	SessionDirectHuman,
	SessionCodingAgent,
	SessionDispatchedTask,
	SessionMetaDev,
	SessionScheduled,
}

// Valid reports whether c is a known SessionClass.
func (c SessionClass) Valid() bool {
	return slices.Contains(SessionClasses, c)
}

// ParseSessionClass normalizes s and returns the matching SessionClass when valid.
func ParseSessionClass(s string) (SessionClass, bool) {
	c := SessionClass(strings.ToLower(strings.TrimSpace(s)))
	if !c.Valid() {
		return "", false
	}
	return c, true
}

// IsUntrusted reports whether c represents an automated, dispatched, coding-agent, or meta-dev session
// whose unqualified observations must not directly drive user persona or portrait claims.
func (c SessionClass) IsUntrusted() bool {
	switch c {
	case SessionCodingAgent, SessionDispatchedTask, SessionMetaDev, SessionScheduled:
		return true
	}
	return false
}

// SpeakerAuthority describes the epistemic authority of a single Evidence item, decoupled from source codes.
type SpeakerAuthority string

const (
	// AuthDirectSelfStatement is a direct user-typed self-statement or stated preference.
	AuthDirectSelfStatement SpeakerAuthority = "direct_self_statement"
	// AuthDirectSelfCorrection is a direct user-typed correction or standing rule for the AI.
	AuthDirectSelfCorrection SpeakerAuthority = "direct_self_correction"
	// AuthUserConfirmedSeed is an externally imported seed explicitly confirmed by the user.
	AuthUserConfirmedSeed SpeakerAuthority = "user_confirmed_seed"
	// AuthReportedByOther is a third-party speaker mentioning a subject (must retain ReportedBy provenance).
	AuthReportedByOther SpeakerAuthority = "reported_by_other"
	// AuthAIInferred is an AI inference or S6 assistant-authored note (T2 clue).
	AuthAIInferred SpeakerAuthority = "ai_inferred"
	// AuthAutomatedDispatch is a T3 system, supervisor-dispatch, or scheduled prompt template.
	AuthAutomatedDispatch SpeakerAuthority = "automated_dispatch"
)

// SpeakerAuthorities lists all known SpeakerAuthority values in descending authority order.
var SpeakerAuthorities = []SpeakerAuthority{
	AuthUserConfirmedSeed,
	AuthDirectSelfCorrection,
	AuthDirectSelfStatement,
	AuthReportedByOther,
	AuthAIInferred,
	AuthAutomatedDispatch,
}

// Valid reports whether a is a known SpeakerAuthority.
func (a SpeakerAuthority) Valid() bool {
	return slices.Contains(SpeakerAuthorities, a)
}

// ParseSpeakerAuthority normalizes s and returns the matching SpeakerAuthority when valid.
func ParseSpeakerAuthority(s string) (SpeakerAuthority, bool) {
	a := SpeakerAuthority(strings.ToLower(strings.TrimSpace(s)))
	if !a.Valid() {
		return "", false
	}
	return a, true
}

// Weight returns the deterministic authority rank (higher is stronger; 0 for unknown or automated dispatch).
func (a SpeakerAuthority) Weight() int {
	switch a {
	case AuthUserConfirmedSeed:
		return 100
	case AuthDirectSelfCorrection:
		return 95
	case AuthDirectSelfStatement:
		return 90
	case AuthReportedByOther:
		return 50
	case AuthAIInferred:
		return 30
	case AuthAutomatedDispatch:
		return 0
	default:
		return 0
	}
}

// IsDirectUser reports whether a represents direct user-authored or user-confirmed authority.
func (a SpeakerAuthority) IsDirectUser() bool {
	switch a {
	case AuthDirectSelfStatement, AuthDirectSelfCorrection, AuthUserConfirmedSeed:
		return true
	}
	return false
}

// IsTrusted reports whether a carries human or user-confirmed authority (neither AI-inferred nor automated).
func (a SpeakerAuthority) IsTrusted() bool {
	switch a {
	case AuthDirectSelfStatement, AuthDirectSelfCorrection, AuthUserConfirmedSeed, AuthReportedByOther:
		return true
	}
	return false
}

// ClockKind identifies which of the three lifecycle clocks governs an entry or ledger/portrait item.
type ClockKind string

const (
	// ClockGuardrail (Clock A) governs collaboration rules, anti-misread guardrails, and universal contracts.
	// Entries on ClockGuardrail never transition to Dormant from quiet days alone.
	ClockGuardrail ClockKind = "guardrail"
	// ClockDeclaration (Clock B) governs direct user declarations, stable portrait traits, and persistent entity facts.
	// Entries on ClockDeclaration are not suppressed by one-off filters and change via superseding or explicit expiry.
	ClockDeclaration ClockKind = "declaration"
	// ClockEphemeral (Clock C) governs behavioral hypotheses, ops runbooks, and short-lived operational dynamics
	// that follow standard time-based decay windows.
	ClockEphemeral ClockKind = "ephemeral"
)

// ClockKinds lists all known ClockKind values in canonical order (Clock A, B, C).
var ClockKinds = []ClockKind{ClockGuardrail, ClockDeclaration, ClockEphemeral}

// Valid reports whether k is a known ClockKind.
func (k ClockKind) Valid() bool {
	return slices.Contains(ClockKinds, k)
}

// ParseClockKind normalizes s and returns the matching ClockKind when valid.
func ParseClockKind(s string) (ClockKind, bool) {
	k := ClockKind(strings.ToLower(strings.TrimSpace(s)))
	if !k.Valid() {
		return "", false
	}
	return k, true
}

// NeverTimeDormant reports whether entries governed by k must never auto-transition to Dormant from quiet days alone.
func (k ClockKind) NeverTimeDormant() bool {
	return k == ClockGuardrail
}

// v0.5 guardrail-exemption flag, seed trust levels, and contact portrait tier constants.
const (
	// FlagGuardrailExempt marks pure interaction guardrails exempt from sensitive-category resident eviction.
	FlagGuardrailExempt = "guardrail_exempt"

	// SeedTrustUserConfirmed marks an externally imported seed approved as user-confirmed (eligible to take effect directly).
	SeedTrustUserConfirmed = "user_confirmed"
	// SeedTrustHypothesis marks a historical/imported hypothesis that must stay proposed until user confirmation.
	SeedTrustHypothesis = "hypothesis"

	// Contact PortraitTier values for Focus Roster tiering.
	PortraitTierFocus    = "focus"
	PortraitTierStandard = "standard"
	PortraitTierNormal   = "normal"
	PortraitTierExcluded = "excluded"
)

// ValidSeedTrustLevel reports whether s is a recognized seed trust level.
func ValidSeedTrustLevel(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SeedTrustUserConfirmed, SeedTrustHypothesis:
		return true
	}
	return false
}

// NormalizeSeedTrustLevel normalizes s to a valid seed trust level, defaulting empty values to SeedTrustUserConfirmed.
func NormalizeSeedTrustLevel(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", SeedTrustUserConfirmed:
		return SeedTrustUserConfirmed
	case SeedTrustHypothesis:
		return SeedTrustHypothesis
	default:
		return ""
	}
}

// IsGuardrailExempt reports whether e carries the anti-misread guardrail exemption via field or flag.
func IsGuardrailExempt(e *Entry) bool {
	if e == nil {
		return false
	}
	return e.GuardrailExempt || slices.Contains(e.Flags, FlagGuardrailExempt)
}

// IsFocusContact reports whether c belongs to the Focus Roster for deep people portraits.
// Explicit user removal or exclusion always takes precedence over focus/added markers.
func IsFocusContact(c *Contact) bool {
	if c == nil {
		return false
	}
	tier := strings.ToLower(strings.TrimSpace(c.PortraitTier))
	if strings.EqualFold(strings.TrimSpace(c.Manual), "removed") || tier == PortraitTierExcluded {
		return false
	}
	return tier == PortraitTierFocus || strings.EqualFold(strings.TrimSpace(c.Manual), "added")
}

// DefaultClockKind deterministically maps a rule/item kind, facet, and architectural memory class to one of
// the three v0.5 lifecycle clocks.
func DefaultClockKind(kind string, facet Facet, memClass MemoryClass) ClockKind {
	k := strings.ToLower(strings.TrimSpace(kind))

	// Explicit ephemeral, ops-runbook, env-procedure, or unconfirmed hypothesis markers always take Clock C.
	if memClass == ClassEphemeral || memClass == ClassOpsRunbook || memClass == ClassEnvProcedure {
		return ClockEphemeral
	}
	switch k {
	case "ephemeral", "ops_runbook", "env_procedure", "runbook", "status", "hypothesis", "inferred":
		return ClockEphemeral
	}

	// Clock A: rules, guardrails, cognitive patterns, universal contracts, and non-ops interaction rules.
	switch k {
	case LedgerKindGuardrail, LedgerKindRule, LedgerKindCognitivePattern, "correction", "contract":
		return ClockGuardrail
	}
	if memClass == ClassUniversalContract {
		return ClockGuardrail
	}
	if facet == Interaction {
		return ClockGuardrail
	}

	// Clock B: user declarations, portrait traits, confirmed fact/preference seeds, and persistent entity facts.
	switch k {
	case "fact", "preference", "declaration", "self_fact", "portrait", "profile_core", "responsibility", "relation", "person_note":
		return ClockDeclaration
	}
	if IsSkeletonPredicate(k) {
		return ClockDeclaration
	}
	if memClass == ClassCoreProfile || memClass == ClassEntityDossier {
		return ClockDeclaration
	}
	if facet == Persona {
		return ClockDeclaration
	}

	// Clock C: behavioral principles, tools, and transient observations.
	return ClockEphemeral
}

// ClockOf returns the effective v0.5 lifecycle clock for e, honoring an explicit e.Clock when set and
// falling back deterministically for legacy 0.4.3 entries without e.Clock.
func ClockOf(e *Entry) ClockKind {
	if e == nil {
		return ClockEphemeral
	}
	return ClockOfWithFlags(e, SelfFact(e), hasDirectSelfAuthority(e))
}

// ClockOfWithFlags is ClockOf using precomputed evidence flags (hasSelfFactQuote, hasDirectSelfAuth)
// so lazy serve states avoid reading externalized evidence on disk.
func ClockOfWithFlags(e *Entry, hasSelfFactQuote, hasDirectSelfAuth bool) ClockKind {
	if e == nil {
		return ClockEphemeral
	}
	if e.Clock.Valid() {
		return e.Clock
	}
	if IsGuardrailExempt(e) || strings.TrimSpace(e.LedgerRef) != "" {
		return ClockGuardrail
	}
	if e.Seed != nil {
		if strings.EqualFold(strings.TrimSpace(e.TrustLevel), SeedTrustHypothesis) {
			return ClockEphemeral
		}
		sk := strings.ToLower(strings.TrimSpace(e.Seed.Kind))
		if e.Seed.Hard || sk == LedgerKindRule || sk == LedgerKindGuardrail {
			return ClockGuardrail
		}
		if sk == "fact" || sk == "preference" {
			return ClockDeclaration
		}
	}
	if IsEphemeral(e) || IsOpsRunbookEntry(e) {
		return ClockEphemeral
	}
	if (e.Inferred || IsAssistantNote(e.Origin)) && !IsTrueUserOwned(e) {
		return ClockEphemeral
	}
	if e.MemoryClass == ClassUniversalContract || e.Facet == Interaction {
		return ClockGuardrail
	}
	if e.MemoryClass == ClassCoreProfile || e.MemoryClass == ClassEntityDossier {
		return ClockDeclaration
	}
	if SelfFactWithFlag(e, hasSelfFactQuote) || IsSkeletonPredicate(e.Predicate) || IsTrueUserOwned(e) {
		return ClockDeclaration
	}
	if e.Facet == Persona && (slices.Contains(e.Flags, "durable") || hasDirectSelfAuth) {
		return ClockDeclaration
	}
	return DefaultClockKind(e.Type, e.Facet, e.MemoryClass)
}

// IsDirectSelfAuthorityEvidence reports whether ev satisfies ClockOf's direct-user authority check.
func IsDirectSelfAuthorityEvidence(ev Evidence) bool {
	if IsExcludedOwnerQuote(ev, SessionQuoteHint{}, ProfileDefault) {
		return false
	}
	return ev.Authority.IsDirectUser()
}

// hasDirectSelfAuthority is an evidence-local pure helper (zero external
// SessionQuoteHint) backing ClockOf. It checks unified automated exclusions before
// accepting direct-user authority.
func hasDirectSelfAuthority(e *Entry) bool {
	for _, ev := range e.Evidence {
		if IsDirectSelfAuthorityEvidence(ev) {
			return true
		}
	}
	return false
}

// IsUntrustedAgentOnlyWithFlag is IsUntrustedAgentOnly using precomputed (hasEvidence, allUntrusted) flags.
func IsUntrustedAgentOnlyWithFlag(e *Entry, hasEvidence, allUntrusted bool) bool {
	if e == nil || IsTrueUserOwned(e) || !hasEvidence {
		return false
	}
	if e.Origin == Seed && strings.EqualFold(strings.TrimSpace(e.TrustLevel), SeedTrustUserConfirmed) {
		return false
	}
	return allUntrusted
}

// IsUntrustedAgentOnly is the single source of truth replacing duplicate isS3S4Only checks across packages.
// It reports whether e has evidence and every piece of evidence comes solely from untrusted automated,
// dispatched, coding-agent, or meta-dev sources without direct user ownership, confirmed seed trust,
// direct human session backing, or direct self-correction authority.
//
// Legacy 0.4.3 entries whose Evidence items carry neither SessionClass nor Authority preserve exact 0.4.3
// semantics: pure S3/S4 (SrcAgent/SrcTools) evidence returns true, while any non-S3/S4 source returns false.
func IsUntrustedAgentOnly(e *Entry) bool {
	if e == nil || IsTrueUserOwned(e) || len(e.Evidence) == 0 {
		return false
	}
	if e.Origin == Seed && strings.EqualFold(strings.TrimSpace(e.TrustLevel), SeedTrustUserConfirmed) {
		return false
	}
	for _, ev := range e.Evidence {
		if !IsUntrustedAgentEvidence(ev) {
			return false
		}
	}
	return true
}

// IsUntrustedAgentEvidence reports whether a single evidence row is untrusted-agent-only.
func IsUntrustedAgentEvidence(ev Evidence) bool {
	return isUntrustedAgentEvidence(ev)
}

func isUntrustedAgentEvidence(ev Evidence) bool {
	// T3 automated dispatch templates and scheduled runs are always untrusted regardless of source.
	if ev.Authority == AuthAutomatedDispatch || ev.SessionClass == SessionScheduled {
		return true
	}
	// Confirmed seeds and direct user corrections outside scheduled sessions are trusted.
	if ev.Authority == AuthUserConfirmedSeed || ev.Authority == AuthDirectSelfCorrection {
		return false
	}
	// Explicit v0.5 session classification takes precedence over legacy source-code heuristics.
	if ev.SessionClass != "" {
		if ev.SessionClass == SessionDirectHuman {
			return ev.Authority == AuthAIInferred
		}
		if ev.SessionClass.IsUntrusted() {
			return true
		}
	}
	// No SessionClass (legacy 0.4.3 evidence or non-S3 sources): honor explicit Authority when present.
	if ev.Authority == AuthDirectSelfStatement {
		return false
	}
	// Legacy 0.4.3 fallback: treat pure S3/S4 (SrcAgent/SrcTools) evidence without trusted authority as untrusted.
	return ev.Source == SrcAgent || ev.Source == SrcTools
}

// Shared ledger rule kind and status constants consumed by internal/ledger and internal/memsrc.
const (
	LedgerKindRule             = "rule"
	LedgerKindGuardrail        = "guardrail"
	LedgerKindCognitivePattern = "cognitive_pattern"
	LedgerKindPrinciple        = "principle" // v0.7: cross-event principle migrated from the overview ([原])

	LedgerStatusProposed = "proposed"
	LedgerStatusActive   = "active"
	LedgerStatusHard     = "hard"
	LedgerStatusDemoted  = "demoted"
	LedgerStatusRetired  = "retired"
)

// LedgerPole is one conditional branch of a two-pole ledger rule carried on
// ResidentLedgerItem so downstream exit formatting consumes structured poles
// directly without reparsing a flattened string.
type LedgerPole struct {
	When   string `json:"when"`
	Choice string `json:"choice"`
}

// ResidentLedgerItem is a lightweight read-only projection of a ledger rule passed into memsrc
// so resident compilation and ExitTrace stay free of circular imports.
type ResidentLedgerItem struct {
	ID              string       `json:"id"`
	Kind            string       `json:"kind"`                       // rule | guardrail | cognitive_pattern | principle
	Scope           string       `json:"scope,omitempty"`            // "global" | "project:<name>" | "runtime:<name>"
	Polarity        string       `json:"polarity,omitempty"`         // act | check | communicate | route
	Text            string       `json:"text"`                       // full canonical rule wording
	CompactText     string       `json:"compact_text,omitempty"`     // curated compact wording for resident compilation
	Exception       string       `json:"exception,omitempty"`        // explicit exception clause, when any
	Poles           []LedgerPole `json:"poles,omitempty"`            // raw two-pole branches when carried for unified exit formatting
	Status          string       `json:"status"`                     // proposed | active | hard | demoted | retired
	Origin          string       `json:"origin,omitempty"`           // extracted | seed_confirmed | user_authored | corroborated_clue
	ConfirmedBy     string       `json:"confirmed_by,omitempty"`     // user | seed | evidence_auto; declared for downstream projection
	HardReason      string       `json:"hard_reason,omitempty"`      // user_confirmed | violation_promoted | seed_hard
	GuardrailExempt bool         `json:"guardrail_exempt,omitempty"` // true only for pure interaction guardrails
	EvidenceCount   int          `json:"evidence_count,omitempty"`   // total supporting evidence count
	ViolationCount  int          `json:"violation_count,omitempty"`  // total recorded violations
	RecentViol14d   int          `json:"recent_violations_14d,omitempty"`
	CounterCount    int          `json:"counter_count,omitempty"`     // total recorded counter-examples
	CoveredIDs      []string     `json:"covered_ids,omitempty"`       // L0 entry or seed IDs covered by this rule
	Categories      []string     `json:"categories,omitempty"`        // sensitive categories, empty for general/guardrail-exempt
	OriginSpace     string       `json:"origin_space,omitempty"`      // originating space slug, empty for main space
	Subjects        []string     `json:"subjects,omitempty"`          // retrieval subjects for memory.entries
	LastEvidenceAt  string       `json:"last_evidence_at,omitempty"`  // YYYY-MM-DD or RFC 3339
	LastViolationAt string       `json:"last_violation_at,omitempty"` // YYYY-MM-DD or RFC 3339
	UserEdited      bool         `json:"user_edited,omitempty"`       // T0 user-edited wording lock

	// v0.6 standing qualification, Band 0 hot-slot, conflict, and ranking metadata (all omitempty).
	StandingDisqualified bool    `json:"standing_disqualified,omitempty"` // legacy StatusActive failing the automatic standing promotion gate (stays recall/hot-slot only)
	HotSlotEligible      bool    `json:"hot_slot_eligible,omitempty"`     // 7-day Band 0 high-start correction passing all safety & shadow gates
	RankScore            float64 `json:"rank_score,omitempty"`            // tie-breaking rank score (never a promotion threshold)
	PermissionPolarity   string  `json:"permission_polarity,omitempty"`   // grant_or_relax | restrict_or_verify | neutral
	SupersedesRuleID     string  `json:"supersedes_rule_id,omitempty"`    // conflict-winner chain
	DemotedByConflict    bool    `json:"demoted_by_conflict,omitempty"`   // loser in conflict resolution
	MemoryClassV06       string  `json:"memory_class_v06,omitempty"`      // universal_contract | workflow_policy | env_procedure | ephemeral

	StandingDisqualifiedReason string `json:"standing_disqualified_reason,omitempty"` // ExitReason* when StandingDisqualified; declared for a follow-up projection change

	// Recall projection metadata (all omitempty). These fields enrich the on-demand
	// recall channel without changing the wire contract or legacy JSON when unset.
	RecallQualified bool     `json:"recall_qualified,omitempty"` // passes the Tier 1 evidence gate for active non-standing recall
	VisibilityTier  int      `json:"visibility_tier,omitempty"`  // 0 withheld | 1 recall active | 2 standing candidate | 3 hard
	BackingFacet    string   `json:"backing_facet,omitempty"`    // majority facet of the rule's live backing L0 entries
	Situation       string   `json:"situation,omitempty"`        // rule situation or a lossless inherited backing situation
	Action          string   `json:"action,omitempty"`           // unambiguous concrete action inherited from backing L0
	ScenarioTags    []string `json:"scenario_tags,omitempty"`    // closed-set collaboration scenario codes (<= 2)
}

// EffectiveText returns the curated compact wording when present, falling back to full Text.
func (r ResidentLedgerItem) EffectiveText() string {
	if s := strings.TrimSpace(r.CompactText); s != "" {
		return s
	}
	return strings.TrimSpace(r.Text)
}

// CanonicalText returns the full raw rule wording when present, falling back to EffectiveText.
// Unified-line rendering and ledger-to-portrait sync share this display contract so ledger rules
// and synced portrait mirrors do not diverge between Text and CompactText.
func (r ResidentLedgerItem) CanonicalText() string {
	if s := strings.TrimSpace(r.Text); s != "" {
		return s
	}
	return r.EffectiveText()
}

// Canonical 10-dimension user portrait keys and claim statuses.
const (
	PortraitDimGuardrails             = "guardrails"
	PortraitDimIdentityStage          = "identity_stage"
	PortraitDimValuesBeliefs          = "values_beliefs"
	PortraitDimThinkingDecision       = "thinking_decision"
	PortraitDimCommunicationCognition = "communication_cognition"
	PortraitDimNonWorkInterests       = "non_work_interests"
	PortraitDimEmotionStress          = "emotion_stress"
	PortraitDimRelationshipsFamily    = "relationships_family"
	PortraitDimHealthLifestyle        = "health_lifestyle"
	PortraitDimFinanceLegal           = "finance_legal"

	PortraitStatusConfirmed = "confirmed"
	PortraitStatusProposed  = "proposed"
	PortraitStatusRejected  = "rejected"
)

// PortraitDimensions lists all 10 canonical portrait dimensions in display order.
var PortraitDimensions = []string{
	PortraitDimGuardrails,
	PortraitDimIdentityStage,
	PortraitDimValuesBeliefs,
	PortraitDimThinkingDecision,
	PortraitDimCommunicationCognition,
	PortraitDimNonWorkInterests,
	PortraitDimEmotionStress,
	PortraitDimRelationshipsFamily,
	PortraitDimHealthLifestyle,
	PortraitDimFinanceLegal,
}

// IsSensitivePortraitDim reports whether dim is one of the four controlled private portrait dimensions
// that must never enter the global resident block.
func IsSensitivePortraitDim(dim string) bool {
	switch strings.ToLower(strings.TrimSpace(dim)) {
	case PortraitDimEmotionStress, PortraitDimRelationshipsFamily, PortraitDimHealthLifestyle, PortraitDimFinanceLegal:
		return true
	}
	return false
}

// PortraitExportClaim is a lightweight read-only portrait claim passed from internal/portrait to memsrc.
type PortraitExportClaim struct {
	ID              string   `json:"id"`
	Dimension       string   `json:"dimension"`                  // PortraitDim*
	Text            string   `json:"text"`                       // target-language concise statement
	Status          string   `json:"status"`                     // confirmed | proposed | rejected
	SourceKind      string   `json:"source_kind,omitempty"`      // self_statement | seed_confirmed | seed_hypothesis | multi_scene | user_edited
	Confidence      string   `json:"confidence,omitempty"`       // high | medium
	GuardrailExempt bool     `json:"guardrail_exempt,omitempty"` // true for anti-misread guardrails
	Categories      []string `json:"categories,omitempty"`       // sensitive categories for private dimensions
	OriginSpace     string   `json:"origin_space,omitempty"`     // originating space slug
	EvidenceIDs     []string `json:"evidence_ids,omitempty"`     // backing L0 entry or seed IDs
	Subjects        []string `json:"subjects,omitempty"`         // retrieval subjects for memory.entries
	UpdatedAt       string   `json:"updated_at,omitempty"`       // YYYY-MM-DD or RFC 3339
	// UserEdited and LedgerRef are wire-invisible (json:"-"); UserEdited marks
	// claims directly edited or authored by the user, and LedgerRef carries the
	// canonical ledger rule ID for in-memory standing lineage consolidation.
	UserEdited bool   `json:"-"`
	LedgerRef  string `json:"-"`
}

// PortraitBioSentence binds one BioOverview sentence to its supporting portrait
// claim IDs for read-only synthesis filtering without altering exported JSON.
type PortraitBioSentence struct {
	Text     string
	ClaimIDs []string
}

// PortraitExportView is a lightweight read-only snapshot of portrait.json consumed by memsrc
// without importing internal/portrait.
type PortraitExportView struct {
	GeneratedAt string                `json:"generated_at,omitempty"`
	DataThrough string                `json:"data_through,omitempty"`
	BioOverview string                `json:"bio_overview,omitempty"`
	Claims      []PortraitExportClaim `json:"claims,omitempty"`
	// BioSentences carries sentence-to-claim bindings strictly in memory
	// (json:"-") so off/shadow JSON serialization stays byte-identical.
	BioSentences []PortraitBioSentence `json:"-"`
}

// PersonPortraitExport is a lightweight read-only view of one Focus person's dual-channel export
// consumed by memsrc without importing internal/people:
// objective Facts/Commitments/Advice feed person:fact:<id> (general), while PortraitSummary, Inferred,
// UserEvals, and attributed ReportedMentions feed person:portrait:<id> (relationships scene-gated).
type PersonPortraitExport struct {
	Person           string         `json:"person"` // "person:<id>"
	Name             string         `json:"name"`
	Aliases          []string       `json:"aliases,omitempty"`
	DerivedAliases   []DerivedAlias `json:"derived_aliases,omitempty"` // read-only graph aliases for Subjects matching only
	PortraitTier     string         `json:"portrait_tier,omitempty"`   // focus | standard | normal | excluded
	LocalOnly        bool           `json:"local_only,omitempty"`
	Subjects         []string       `json:"subjects,omitempty"`
	PortraitSummary  string         `json:"portrait_summary,omitempty"`
	Facts            []string       `json:"facts,omitempty"`
	Commitments      []string       `json:"commitments,omitempty"`
	Advice           string         `json:"advice,omitempty"`
	Inferred         []string       `json:"inferred,omitempty"`
	UserEvals        []string       `json:"user_evals,omitempty"`
	ReportedMentions []string       `json:"reported_mentions,omitempty"` // carries explicit speaker attribution
	EvidenceIDs      []string       `json:"evidence_ids,omitempty"`
	OriginSpace      string         `json:"origin_space,omitempty"`
	UpdatedAt        string         `json:"updated_at,omitempty"`
}

// ExitTrace disposition and exclusion reason constants.
const (
	ExitDispStanding          = "standing"
	ExitDispCoveredByStanding = "covered_by_standing"
	ExitDispRecallOnly        = "recall_only"
	ExitDispKBProfile         = "kb_profile"
	ExitDispUIOnly            = "ui_only"
	ExitDispExcluded          = "excluded"

	ExitReasonBudgetFull           = "budget_full"
	ExitReasonLineOverBudget       = "line_over_budget"
	ExitReasonEmptyBody            = "empty_body"
	ExitReasonSensitiveSceneGated  = "sensitive_scene_gated"
	ExitReasonOpsRunbookRecallOnly = "ops_runbook_recall_only"
	ExitReasonDemotedByCounter     = "demoted_by_counter"
	ExitReasonSupersededByHard     = "superseded_by_hard"
	ExitReasonPendingUserConfirm   = "pending_user_confirm"
	ExitReasonUntrustedAgentOnly   = "untrusted_agent_only"
	ExitReasonEphemeralExpired     = "ephemeral_expired"
	ExitReasonApplicabilityNoSend  = "applicability_no_send"
	ExitReasonApplicabilityExpired = "applicability_expired"
	ExitReasonPlaceMismatch        = "place_mismatch"
	ExitReasonPlaceCorrected       = "place_corrected"
	ExitReasonActorMismatch        = "actor_mismatch"
	ExitReasonActorCorrected       = "actor_corrected"
)

// Additional exit reasons shared by later policy and trace consumers.
const (
	ExitReasonSupersededByAuthority = "superseded_by_authority"
	ExitReasonLedgerTombstoned      = "ledger_tombstoned"
	ExitReasonAutoHardSafetyBlocked = "auto_hard_safety_blocked"
	ExitReasonAutoHardNoUserQuote   = "auto_hard_no_user_quote"
	ExitReasonNoGroupUserRejected   = "no_group_user_rejected"
)

// ExitTraceItem records the deterministic exit-routing decision for an important entry, ledger rule,
// portrait claim, or person portrait during resident compilation.
type ExitTraceItem struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`                     // entry | ledger_rule | guardrail | portrait_claim | person_portrait
	Text          string `json:"text,omitempty"`           // compact display preview for status/UI reporting
	Disposition   string `json:"disposition"`              // ExitDisp*
	Slot          string `json:"slot,omitempty"`           // band0_hot | band1_guardrail | band1_profile | band2_hard | band2_contract | band3_principle
	CoveredBy     string `json:"covered_by,omitempty"`     // covering standing item ID when Disposition == covered_by_standing
	ExcludeReason string `json:"exclude_reason,omitempty"` // ExitReason* when not standing
}
