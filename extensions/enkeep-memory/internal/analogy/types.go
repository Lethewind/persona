// Package analogy implements the isolated de-entitized decision Frame and
// cross-context Ruler derivation pipeline persisted under <dataDir>/analogy/.
package analogy

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

const (
	// SubDir is the isolated subdirectory inside the extension data directory.
	SubDir = "analogy"

	// LockFile is the cross-process advisory lock file under SubDir.
	LockFile = "analogy.lock"

	// FramesFile is the append-only de-entitized Frame log under SubDir.
	FramesFile = "frames.jsonl"

	// FramesIndexFile is the compact hot Frame index snapshot under SubDir.
	FramesIndexFile = "frames-index.json"

	// RulersFile is the derived Ruler snapshot under SubDir.
	RulersFile = "rulers.json"

	// ProcessedPositionsFile tracks idempotent per-position fingerprints under SubDir.
	ProcessedPositionsFile = "processed-positions.json"

	// NegativeTransfersFile records exact (frame_id, target_tension) negative-transfer blocks under SubDir.
	NegativeTransfersFile = "negative-transfers.jsonl"

	// LedgerFeedbackFile records idempotent delayed batch feedback events under SubDir.
	LedgerFeedbackFile = "ledger-feedback.jsonl"

	// AnalogyTraceFile records content-free tension-brief audit traces under SubDir.
	AnalogyTraceFile = "analogy-trace.jsonl"

	// MetricsDailyFile records content-free per-day Frame/Ruler derivation metrics under SubDir.
	MetricsDailyFile = "metrics-daily.jsonl"

	// StateVersion is the schema version of analogy JSON snapshots.
	StateVersion = 1

	// FrameExtractPromptVersion identifies the embedded Frame extraction prompt contract.
	FrameExtractPromptVersion = "analogy-frame-extract/1"

	// RulerInducePromptVersion identifies the embedded Ruler induction prompt contract.
	RulerInducePromptVersion = "analogy-ruler-induce/1"

	// MatchPromptVersion identifies the embedded analogy matching prompt contract.
	MatchPromptVersion = "analogy-match/1"

	// GatePromptVersion identifies the embedded difference-first analogy gate prompt contract.
	GatePromptVersion = "analogy-gate/1"

	// DefaultColdScanThreshold switches between full compact Frame scan (<=120)
	// and O(1) soft-feature/tension-term coarse Top-20 + rerank (>120).
	DefaultColdScanThreshold = 120

	// DefaultCoarseTopK caps candidates passed from O(1) coarse filtering to rerank.
	DefaultCoarseTopK = 20

	// TensionBriefSchemaVersion identifies the tension_brief/v1 response contract.
	TensionBriefSchemaVersion = "tension_brief/v1"

	// TensionBriefMaxBytes is the hard UTF-8 serialized JSON ceiling for tension briefs.
	TensionBriefMaxBytes = 1536

	// TensionBriefMinBytes is the minimum caller-configurable max_bytes bound.
	TensionBriefMinBytes = 512

	// MaxDeliveredAnalogies caps analogies delivered per tension brief.
	MaxDeliveredAnalogies = 2

	// DefaultBriefBudgetMS is the default wall-clock budget for online tension_brief calls.
	DefaultBriefBudgetMS = 4500

	// MinBriefBudgetMS is the minimum caller-configurable budget_ms.
	MinBriefBudgetMS = 500

	// MaxBriefBudgetMS is the hard upper bound for budget_ms.
	MaxBriefBudgetMS = 8000

	// MaxActiveRulers caps concurrently active derived Rulers.
	MaxActiveRulers = 12

	// MaxActiveRulersBytes caps total UTF-8 summary bytes across all active Rulers.
	MaxActiveRulersBytes = 2048

	// MinRulerContexts requires at least two independent cross-context held cases.
	MinRulerContexts = 2

	// MaxCompactSummaryBytes caps compact_summary UTF-8 bytes per Frame for cold-start scans.
	MaxCompactSummaryBytes = 120

	// RulerFailDemoteThreshold demotes a Ruler to challenged after this many consecutive independent failures.
	RulerFailDemoteThreshold = 2

	// DefaultMaxPositionsPerPass bounds Frame derivation calls in a single daily post-pass.
	DefaultMaxPositionsPerPass = 32

	// DefaultWallClockBudgetSeconds bounds one post-daily derivation pass when no outer budget is given.
	DefaultWallClockBudgetSeconds = 5 * 60
)

// Domain constants enforcing the work|life domain hard wall (health strictly forbidden).
const (
	DomainWork    = stance.DomainWork
	DomainLife    = stance.DomainLife
	DomainHealth  = stance.DomainHealth
	DomainGeneral = stance.DomainGeneral
)

// Frame lifecycle statuses.
const (
	FrameStatusActive  = "active"
	FrameStatusRetired = "retired"
)

// Frame outcome enum.
const (
	OutcomeUnknown   = "unknown"
	OutcomeHeld      = "held"
	OutcomeRegretted = "regretted"
)

// Ruler lifecycle statuses.
const (
	RulerStatusCandidate  = "candidate"
	RulerStatusActive     = "active"
	RulerStatusChallenged = "challenged"
	RulerStatusRetired    = "retired"
)

// Ruler retirement reason tags.
const (
	RetiredReasonForget               = "retired_by_forget"
	RetiredReasonInsufficientContexts = "insufficient_contexts"
	RetiredReasonInvalidDomain        = "invalid_domain"
)

// SoftFeatures closed vocabulary values ("unknown" always passes coarse filters).
const (
	SoftUnknown               = "unknown"
	ReversibilityReversible   = "reversible"
	ReversibilityCostly       = "costly"
	ReversibilityIrreversible = "irreversible"
	SoftYes                   = "yes"
	SoftNo                    = "no"
	HorizonShort              = "short"
	HorizonMedium             = "medium"
	HorizonLong               = "long"
)

// RejectReason identifies why deterministic Frame/Ruler guards rejected a candidate.
type RejectReason string

const (
	RejectNone                  RejectReason = ""
	RejectNotHeldPosition       RejectReason = "not_held_position"
	RejectUnverifiedAuth        RejectReason = "unverified_epistemic_auth"
	RejectHealthDomain          RejectReason = "health_domain_forbidden"
	RejectInvalidDomain         RejectReason = "invalid_domain"
	RejectMissingRequiredSlot   RejectReason = "missing_required_slot"
	RejectMissingHardConstraint RejectReason = "missing_hard_constraint"
	RejectBoilerplate           RejectReason = "boilerplate_because"
	RejectEntityLeak            RejectReason = "entity_leak"
	RejectPrivacyKeyword        RejectReason = "privacy_keyword"
	RejectMissingFailureBound   RejectReason = "missing_failure_boundary"
	RejectInsufficientContexts  RejectReason = "insufficient_distinct_contexts"
	RejectPrimedEvidenceOnly    RejectReason = "primed_evidence_excluded"
)

// SoftFeatures holds 3-5 colloquial soft cues; "unknown" ALWAYS passes coarse filter.
type SoftFeatures struct {
	Reversibility     string   `json:"reversibility"`      // reversible | costly | irreversible | unknown
	IncentiveMismatch string   `json:"incentive_mismatch"` // yes | no | unknown
	ProxyMetricRisk   string   `json:"proxy_metric_risk"`  // yes | no | unknown
	TimeHorizon       string   `json:"time_horizon"`       // short | medium | long | unknown
	TensionTerms      []string `json:"tension_terms,omitempty"`
}

// Clone returns a deep copy of sf.
func (sf SoftFeatures) Clone() SoftFeatures {
	cp := sf
	cp.TensionTerms = slices.Clone(sf.TensionTerms)
	return cp
}

// Frame is a de-entitized relational decision structure derived ONLY from held positions.
type Frame struct {
	FrameID           string       `json:"frame_id"`
	PositionID        string       `json:"position_id"`
	Domain            string       `json:"domain"` // work | life (health strictly forbidden)
	OriginSpace       string       `json:"origin_space,omitempty"`
	OriginProjects    []string     `json:"origin_projects,omitempty"` // provenance only, NEVER filter scope
	OriginMonth       string       `json:"origin_month"`              // YYYY-MM
	Actors            []string     `json:"actors"`                    // role-only (no personal/project names)
	TensionA          string       `json:"tension_a"`
	TensionB          string       `json:"tension_b"`
	BindingConstraint string       `json:"binding_constraint"` // preserves physical/regulatory/irreversible hard constraints
	Move              string       `json:"move"`
	Because           string       `json:"because"` // deterministic guard: must link >=2 actors/constraints
	WouldFlipIf       string       `json:"would_flip_if"`
	Outcome           string       `json:"outcome"` // unknown | held | regretted
	Soft              SoftFeatures `json:"soft"`
	CompactSummary    string       `json:"compact_summary"` // <=120 B for cold-start full scan
	SourceRefs        []string     `json:"source_refs"`
	PrimedBy          string       `json:"primed_by,omitempty"` // non-empty => never counts toward Ruler quorum
	Status            string       `json:"status"`              // active | retired
	CreatedAt         string       `json:"created_at"`
	UpdatedAt         string       `json:"updated_at"`
}

// Clone returns a deep copy of f.
func (f Frame) Clone() Frame {
	cp := f
	cp.OriginProjects = slices.Clone(f.OriginProjects)
	cp.Actors = slices.Clone(f.Actors)
	cp.SourceRefs = slices.Clone(f.SourceRefs)
	cp.Soft = f.Soft.Clone()
	return cp
}

// FrameIndexEntry is a compact hot-index view of one Frame persisted in frames-index.json.
type FrameIndexEntry struct {
	FrameID        string       `json:"frame_id"`
	PositionID     string       `json:"position_id"`
	Domain         string       `json:"domain"`
	OriginSpace    string       `json:"origin_space,omitempty"`
	OriginProjects []string     `json:"origin_projects,omitempty"`
	OriginMonth    string       `json:"origin_month"`
	Outcome        string       `json:"outcome"`
	Soft           SoftFeatures `json:"soft"`
	CompactSummary string       `json:"compact_summary"`
	SourceRefs     []string     `json:"source_refs"`
	PrimedBy       string       `json:"primed_by,omitempty"`
	Status         string       `json:"status"`
	UpdatedAt      string       `json:"updated_at"`
}

// FrameSummary stores aggregate counts alongside frames-index.json.
type FrameSummary struct {
	Total   int `json:"total"`
	Active  int `json:"active"`
	Retired int `json:"retired"`
	Work    int `json:"work"`
	Life    int `json:"life"`
}

// FramesIndexSnapshot is the on-disk schema of frames-index.json.
type FramesIndexSnapshot struct {
	Version        int               `json:"version"`
	UpdatedAt      string            `json:"updated_at,omitempty"`
	PendingForgets []string          `json:"pending_forgets,omitempty"`
	Entries        []FrameIndexEntry `json:"entries"`
	Summary        FrameSummary      `json:"summary"`
}

// Ruler is a purely derived cross-context decision ruler.
// INVARIANT: Never injected bare; MUST pair with >=1 gated source Frame + mismatch_risk.
type Ruler struct {
	RulerID           string   `json:"ruler_id"`
	Domain            string   `json:"domain"` // work | life (health forbidden)
	Principle         string   `json:"principle"`
	FailureBoundary   string   `json:"failure_boundary"` // required >=1 explicit boundary
	SupportingFrames  []string `json:"supporting_frames"`
	DistinctContexts  int      `json:"distinct_contexts"` // >=2 cross project/entity/month
	Status            string   `json:"status"`            // candidate | active | challenged | retired
	RetiredReason     string   `json:"retired_reason,omitempty"`
	ConsecutiveFails  int      `json:"consecutive_fails,omitempty"`
	CounterexampleIDs []string `json:"counterexample_ids,omitempty"`
	NetUtilityScore   float64  `json:"net_utility_score,omitempty"`
	OwnerVoteCount    int      `json:"owner_vote_count,omitempty"` // explicit confirm counts as 1 vote, never solo bypass
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
}

// Clone returns a deep copy of r.
func (r *Ruler) Clone() *Ruler {
	if r == nil {
		return nil
	}
	cp := *r
	cp.SupportingFrames = slices.Clone(r.SupportingFrames)
	cp.CounterexampleIDs = slices.Clone(r.CounterexampleIDs)
	return &cp
}

// RulerSummary stores aggregate counts and byte accounting alongside rulers.json.
type RulerSummary struct {
	Total       int `json:"total"`
	Active      int `json:"active"`
	ActiveBytes int `json:"active_bytes"`
	Candidate   int `json:"candidate"`
	Challenged  int `json:"challenged"`
	Retired     int `json:"retired"`
}

// RulersSnapshot is the on-disk schema of rulers.json.
type RulersSnapshot struct {
	Version        int          `json:"version"`
	UpdatedAt      string       `json:"updated_at,omitempty"`
	PendingForgets []string     `json:"pending_forgets,omitempty"`
	Rulers         []*Ruler     `json:"rulers"`
	Summary        RulerSummary `json:"summary"`
}

// ProcessedPositionsState is the on-disk schema of processed-positions.json.
// Keys are stancev2 position_id values; values are deterministic content fingerprints.
type ProcessedPositionsState struct {
	Version   int               `json:"version"`
	UpdatedAt string            `json:"updated_at,omitempty"`
	Positions map[string]string `json:"positions"`
}

// IsAllowedDomain reports whether d is strictly work or life (rejecting health and others).
func IsAllowedDomain(d string) bool {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case DomainWork, DomainLife:
		return true
	default:
		return false
	}
}

// IsHealthDomain reports whether d targets the strictly forbidden health domain.
func IsHealthDomain(d string) bool {
	return strings.EqualFold(strings.TrimSpace(d), DomainHealth)
}

// NormalizeAllowedDomain normalizes work|life or returns "" if disallowed.
func NormalizeAllowedDomain(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case DomainWork:
		return DomainWork
	case DomainLife:
		return DomainLife
	default:
		return ""
	}
}

// NormalizeSoftFeatures clamps each soft-feature field to its closed vocabulary,
// defaulting unknown or invalid values to "unknown".
func NormalizeSoftFeatures(sf SoftFeatures) SoftFeatures {
	out := SoftFeatures{
		Reversibility:     SoftUnknown,
		IncentiveMismatch: SoftUnknown,
		ProxyMetricRisk:   SoftUnknown,
		TimeHorizon:       SoftUnknown,
	}
	switch strings.ToLower(strings.TrimSpace(sf.Reversibility)) {
	case ReversibilityReversible, ReversibilityCostly, ReversibilityIrreversible:
		out.Reversibility = strings.ToLower(strings.TrimSpace(sf.Reversibility))
	}
	switch strings.ToLower(strings.TrimSpace(sf.IncentiveMismatch)) {
	case SoftYes, SoftNo:
		out.IncentiveMismatch = strings.ToLower(strings.TrimSpace(sf.IncentiveMismatch))
	}
	switch strings.ToLower(strings.TrimSpace(sf.ProxyMetricRisk)) {
	case SoftYes, SoftNo:
		out.ProxyMetricRisk = strings.ToLower(strings.TrimSpace(sf.ProxyMetricRisk))
	}
	switch strings.ToLower(strings.TrimSpace(sf.TimeHorizon)) {
	case HorizonShort, HorizonMedium, HorizonLong:
		out.TimeHorizon = strings.ToLower(strings.TrimSpace(sf.TimeHorizon))
	}
	out.TensionTerms = cleanUniqueStrings(sf.TensionTerms, 8)
	return out
}

// NormalizeOutcome clamps outcome to unknown|held|regretted.
func NormalizeOutcome(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case OutcomeHeld:
		return OutcomeHeld
	case OutcomeRegretted:
		return OutcomeRegretted
	default:
		return OutcomeUnknown
	}
}

// NormalizeFrameStatus clamps status to active|retired.
func NormalizeFrameStatus(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), FrameStatusRetired) {
		return FrameStatusRetired
	}
	return FrameStatusActive
}

// DeterministicFrameID computes a stable content-addressed Frame ID ("frm-<12hex>").
func DeterministicFrameID(f Frame) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")))
		_, _ = h.Write([]byte{0})
	}
	write(f.PositionID)
	write(f.Domain)
	write(f.OriginMonth)
	for _, a := range f.Actors {
		write(a)
	}
	write(f.TensionA)
	write(f.TensionB)
	write(f.BindingConstraint)
	write(f.Move)
	write(f.Because)
	return "frm-" + hex.EncodeToString(h.Sum(nil)[:6])
}

// DeterministicRulerID computes a stable content-addressed Ruler ID ("rlr-<12hex>").
func DeterministicRulerID(domain, principle string) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")))
		_, _ = h.Write([]byte{0})
	}
	write(domain)
	write(principle)
	return "rlr-" + hex.EncodeToString(h.Sum(nil)[:6])
}

// PositionFingerprint computes a deterministic idempotency hash for a stancev2 Position.
func PositionFingerprint(pos *stancev2.Position) string {
	if pos == nil {
		return ""
	}
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(strings.TrimSpace(s)))
		_, _ = h.Write([]byte{0})
	}
	write(FrameExtractPromptVersion)
	write(pos.PositionID)
	write(pos.Domain)
	write(pos.Topic)
	write(pos.Proposition)
	write(pos.Condition)
	write(pos.Status)
	write(pos.EpistemicAuth)
	write(pos.Commitment)
	write(pos.UpdatedAt)
	write(strconv.Itoa(pos.EventCount))
	refs := slices.Clone(pos.SourceRefs)
	slices.Sort(refs)
	for _, r := range refs {
		write(r)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// TruncateUTF8Bytes truncates s cleanly at a UTF-8 rune boundary so len(out) <= maxBytes.
func TruncateUTF8Bytes(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		cut = i
	}
	if cut == 0 {
		// Handle edge case where first rune itself exceeds maxBytes.
		_, sz := utf8.DecodeRuneInString(s)
		if sz > maxBytes {
			return ""
		}
		cut = sz
	}
	return strings.TrimSpace(s[:cut])
}

func cleanUniqueStrings(in []string, maxItems int) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
		if maxItems > 0 && len(out) >= maxItems {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractMonth(timestamps ...string) string {
	for _, ts := range timestamps {
		t := strings.TrimSpace(ts)
		if len(t) >= 7 && t[4] == '-' {
			yr := t[:4]
			mo := t[5:7]
			if isASCIIAllDigits(yr) && isASCIIAllDigits(mo) {
				return yr + "-" + mo
			}
		}
	}
	return ""
}

func isASCIIAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
