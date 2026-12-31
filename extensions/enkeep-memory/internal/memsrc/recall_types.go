package memsrc

import (
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Unified recall contract.
//
// Every non-permanent dynamic memory is projected onto one isomorphic
// RecallItem and selected through a single deterministic pipeline. The
// contract is additive: all new fields are omitempty so older hubs keep
// decoding the legacy memory.entries payload unchanged.

// Recall kind vocabulary. The six canonical kinds are the stable wire enum.
// Two legacy design aliases are accepted on input and normalized to the
// canonical names on output so older callers and internal projections keep
// working.
const (
	RecallKindWorkflowCard  = "workflow_card"
	RecallKindToolPitfall   = "tool_pitfall"
	RecallKindStanceTension = "stance_tension"
	RecallKindRuleScoped    = "rule_scoped"
	RecallKindEntityFact    = "entity_fact"
	RecallKindPersonProfile = "person_profile"

	// Legacy aliases kept for wire/internal compatibility.
	RecallKindAliasInteractionScoped = "interaction_scoped"
	RecallKindAliasPortraitCard      = "portrait_card"
)

// NormalizeRecallKind maps accepted kind spellings to the canonical six-value
// vocabulary. Unknown values are returned lower-cased and trimmed so callers
// can still filter them, but they never match a canonical bucket.
func NormalizeRecallKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case RecallKindAliasInteractionScoped:
		return RecallKindRuleScoped
	case RecallKindAliasPortraitCard:
		return RecallKindPersonProfile
	default:
		return strings.ToLower(strings.TrimSpace(k))
	}
}

// ValidRecallKind reports whether k is one of the six canonical kinds.
func ValidRecallKind(k string) bool {
	switch NormalizeRecallKind(k) {
	case RecallKindWorkflowCard, RecallKindToolPitfall, RecallKindStanceTension,
		RecallKindRuleScoped, RecallKindEntityFact, RecallKindPersonProfile:
		return true
	}
	return false
}

// Recall trigger vocabulary.
const (
	RecallTriggerTurnOpen   = "turn_open"
	RecallTriggerPhaseShift = "phase_shift"
	RecallTriggerToolError  = "tool_error"
	RecallTriggerMissRetry  = "miss_retry"
)

// ValidRecallTrigger reports whether t is a supported trigger.
func ValidRecallTrigger(t string) bool {
	switch t {
	case RecallTriggerTurnOpen, RecallTriggerPhaseShift, RecallTriggerToolError, RecallTriggerMissRetry:
		return true
	}
	return false
}

// Budget ceilings (bytes). These are hard arbitration limits, not targets.
const (
	// RecallDefaultTotalBytes is the regular per-turn dynamic ceiling.
	RecallDefaultTotalBytes = 1400
	// RecallPhaseShiftTotalBytes bounds incremental phase-shift deltas.
	RecallPhaseShiftTotalBytes = 600
	// RecallMissRetryTotalBytes bounds explicit expand / correction retries.
	RecallMissRetryTotalBytes = 600
	// RecallWorkflowMaxBytes is the regular workflow-card slice ceiling.
	RecallWorkflowMaxBytes = 600
	// RecallWorkflowMaxItems is the regular workflow-card item ceiling.
	RecallWorkflowMaxItems = 3
	// RecallWorkflowTensionMaxBytes is the workflow ceiling when a tension
	// card is active in the same round (downgrade rule).
	RecallWorkflowTensionMaxBytes = 200
	// RecallWorkflowTensionMaxItems is the downgraded workflow item ceiling.
	RecallWorkflowTensionMaxItems = 1
	// RecallToolErrorItemMaxBytes is the first-error single antidote ceiling.
	RecallToolErrorItemMaxBytes = 256
	// RecallToolErrorSessionMaxBytes caps cumulative tool_error injection per
	// session.
	RecallToolErrorSessionMaxBytes = 1024
	// RecallToolOpenMaxBytes bounds turn-open environment hints for pitfalls.
	RecallToolOpenMaxBytes = 300
	// RecallRuleScopedMaxBytes / RecallEntityFactMaxBytes / RecallPersonMaxBytes
	// are the per-kind slice ceilings from the architecture contract.
	RecallRuleScopedMaxBytes = 300
	RecallEntityFactMaxBytes = 450
	RecallPersonMaxBytes     = 400

	// RecallDedupJaccard is the cross-kind bigram similarity threshold.
	RecallDedupJaccard = 0.55

	// RecallMaxQueryBytes bounds the sanitized intent query.
	RecallMaxQueryBytes = 200
	// RecallMaxHintBytes bounds a task hint.
	RecallMaxHintBytes = 120
	// RecallMaxItemTextBytes is the compact one-line summary ceiling.
	RecallMaxItemTextBytes = 220
	// RecallMaxExpandBodyBytes is the on-demand expansion ceiling.
	RecallMaxExpandBodyBytes = 480
)

// RecallRequest is the single read-only entry contract for all three trigger
// moments (open / shift / error / miss-retry).
type RecallRequest struct {
	Contribution string `json:"contribution"`
	SessionID    string `json:"session_id,omitempty"`
	Trigger      string `json:"trigger"`
	Domain       string `json:"domain,omitempty"`
	Space        string `json:"space,omitempty"`
	// IsOwnerPrivateSpace marks a private owner-only space; sensitive kinds
	// (life/health/private person facts) require it.
	IsOwnerPrivateSpace bool     `json:"is_owner_private_space,omitempty"`
	Projects            []string `json:"projects,omitempty"`
	Query               string   `json:"query,omitempty"`
	TaskType            string   `json:"task_type,omitempty"`
	ToolScopes          []string `json:"tool_scopes,omitempty"`
	ErrorSig            string   `json:"error_sig,omitempty"`
	Kinds               []string `json:"kinds,omitempty"`
	// Entities optionally carries normalized project/people/system anchors.
	Entities []string `json:"entities,omitempty"`
	// ExcludeIDs are items already injected this session (platform-side gate).
	ExcludeIDs []string `json:"exclude_ids,omitempty"`
	// CatalogHandle expands one catalog handle directly (miss_retry).
	CatalogHandle string `json:"catalog_handle,omitempty"`
	// ItemIDs explicitly expands stored item ids (miss_retry).
	ItemIDs []string `json:"item_ids,omitempty"`
	// MaxBytes overrides the trigger default when positive and within bounds.
	MaxBytes int `json:"max_bytes,omitempty"`
	// BudgetMS is the optional selection time budget; the pure-rule path is
	// deterministic and ignores it except as a future async-refiner hint.
	BudgetMS int `json:"budget_ms,omitempty"`
	// TensionActive indicates a valid tension/analogy card is present this
	// round, triggering the workflow downgrade.
	TensionActive bool `json:"tension_active,omitempty"`
	// NowDay is an optional evaluation day (YYYY-MM-DD) for TTL checks;
	// wire-invisible like other evaluation hooks.
	NowDay         string                `json:"-"`
	ExitQuarantine *entry.ExitQuarantine `json:"-"`
	// SpaceDomains holds Hub-resolved space -> domain overrides (wire-invisible).
	SpaceDomains map[string]string `json:"-"`
}

// RecallResponse is the unified recall result.
type RecallResponse struct {
	Items      []RecallItem    `json:"items"`
	TotalBytes int             `json:"total_bytes"`
	Degraded   bool            `json:"degraded,omitempty"`
	Warnings   []string        `json:"warnings,omitempty"`
	TraceID    string          `json:"trace_id,omitempty"`
	Feedback   *RecallFeedback `json:"feedback,omitempty"`
}

// RecallTriggers is the compact trigger index of a RecallItem.
type RecallTriggers struct {
	TaskTypes  []string `json:"task_types,omitempty"`
	TaskHint   string   `json:"task_hint,omitempty"`
	ToolScopes []string `json:"tool_scopes,omitempty"`
	ErrorSigs  []string `json:"error_sigs,omitempty"`
	Entities   []string `json:"entities,omitempty"`
}

// RecallItem is the isomorphic dynamic-memory contract.
type RecallItem struct {
	// Stable legacy Entry fields (zero-break).
	ID              string   `json:"id"`
	Text            string   `json:"text"`
	Status          string   `json:"status"`
	OriginSpace     string   `json:"origin_space,omitempty"`
	Standing        bool     `json:"standing,omitempty"`
	Rank            int      `json:"rank,omitempty"`
	Domain          string   `json:"domain,omitempty"`
	Subjects        []string `json:"subjects,omitempty"`
	SourceRef       string   `json:"source_ref,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
	SpeakerVerified *bool    `json:"speaker_verified,omitempty"`
	Supersedes      string   `json:"supersedes,omitempty"`

	// Unified recall core fields.
	Kind         string          `json:"kind"`
	SubKind      string          `json:"sub_kind,omitempty"`
	Triggers     *RecallTriggers `json:"triggers,omitempty"`
	ExpandBody   string          `json:"expand_body,omitempty"`
	LineageKey   string          `json:"lineage_key,omitempty"`
	TTLPolicy    string          `json:"ttl_policy,omitempty"`
	DoInstead    string          `json:"do_instead,omitempty"`
	TaskType     string          `json:"task_type,omitempty"`
	Steps        []string        `json:"steps,omitempty"`
	AntiPatterns []string        `json:"anti_patterns,omitempty"`
	// Verified reports the evidence/confirmation strength for ranking.
	Verified bool `json:"verified,omitempty"`
	// Score is the deterministic rule score used before budget arbitration.
	Score int `json:"score,omitempty"`
}

// RecallFeedback is the privacy-minimized miss-recall closure event. It stores
// no verbatim user text: only a session hash, trigger, task type and the
// missed item/handle hint.
type RecallFeedback struct {
	SessionHash   string   `json:"session_hash"`
	Trigger       string   `json:"trigger"`
	TaskType      string   `json:"task_type,omitempty"`
	MissedItemID  string   `json:"missed_item_id_or_hint,omitempty"`
	CatalogHandle string   `json:"catalog_handle,omitempty"`
	InjectedIDs   []string `json:"injected_ids,omitempty"`
	Kind          string   `json:"kind"` // miss_report | expand_request
	Day           string   `json:"day,omitempty"`
}

// RecallFeedbackRequest is the write side of the miss-recall closure. It is a
// read-mostly ledger append; callers never submit raw utterances.
type RecallFeedbackRequest struct {
	Contribution string   `json:"contribution"`
	SessionID    string   `json:"session_id,omitempty"`
	Trigger      string   `json:"trigger,omitempty"`
	TaskType     string   `json:"task_type,omitempty"`
	MissedHint   string   `json:"missed_item_id_or_hint,omitempty"`
	ItemID       string   `json:"item_id,omitempty"`
	InjectedIDs  []string `json:"injected_ids,omitempty"`
}
