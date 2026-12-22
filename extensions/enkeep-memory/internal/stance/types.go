// Package stance implements the physically isolated judgement-and-stance memory
// layer persisted in <dataDir>/stances-state.json. It separates domain principles
// and topic stances from assistant operational rules (interaction_rule), enforces
// speaker verifiability and non-GPT model routing, and projects active entries
// into immutable read-only entry.StanceExportView slices for dynamic recall.
package stance

import "slices"

const (
	// StateFile is the isolated sidecar filename stored inside the extension data directory.
	StateFile = "stances-state.json"

	// StateVersion is the persisted stances-state.json schema version.
	StateVersion = 1

	// PromptVersion identifies the embedded stance extraction prompt contract.
	PromptVersion = "stance/1"

	// Layer values emitted by this package.
	LayerDomainPrinciple = "domain_principle"
	LayerStance          = "stance"

	// Closed domain vocabulary aligned with the extended memory.entries wire contract.
	DomainWork    = "work"
	DomainLife    = "life"
	DomainHealth  = "health"
	DomainGeneral = "general"

	// Speaker epistemic provenance states.
	SpeakerVerifiedSelf    = "verified_self"    // directly attributed to owner (direct chat, authored doc, diarized self)
	SpeakerUnverifiedRecap = "unverified_recap" // summary/recap without explicit speaker attribution
	SpeakerReported        = "reported"         // secondhand quote attributed to the owner by another party

	// Confidence grades.
	ConfidenceHigh      = "high"      // verified self with direct quote or corroborating sources
	ConfidenceMedium    = "medium"    // verified self single-source clear statement
	ConfidenceTentative = "tentative" // unverified recap, reported speech, or explicit open/uncertain position

	// Lifecycle statuses.
	StatusActive              = "active"
	StatusTentativeUnverified = "tentative_unverified" // recallable with explicit unverified caveat; never asserted as hard premise
	StatusSuperseded          = "superseded"
	StatusRetired             = "retired"

	// Closed MemoryWhere mode values.
	WhereModeAny      = "any"
	WhereModeLimited  = "limited"
	WhereModeUnstated = "unstated"

	// Closed MemoryPlaceRef kind values.
	PlaceKindSystem  = "system"
	PlaceKindSpace   = "space"
	PlaceKindProject = "project"
	PlaceKindTask    = "task"

	// Recall rank band for exported stance/domain_principle entries (never standing).
	RankUnverifiedMin = 860
	RankTentativeSelf = 870
	RankMediumBase    = 880
	RankMediumStance  = 890
	RankHighPrinciple = 920
	RankHighStance    = 930
	RankHighMax       = 940
)

// SourceRef is a verifiable citation backing a stance or domain principle.
type SourceRef struct {
	Source          string `json:"source"`                     // e.g. S1 | S2 | S8 | S11 | docs | space_note
	Ref             string `json:"ref"`                        // e.g. "recordings/rec-001" | "chats/room-1" | "docs/doc-1"
	Day             string `json:"day"`                        // YYYY-MM-DD
	Locator         string `json:"locator,omitempty"`          // e.g. "seq=42" | "recap" | "L18"
	Quote           string `json:"quote"`                      // verbatim quote in its original language
	SpeakerStatus   string `json:"speaker_status"`             // verified_self | unverified_recap | reported
	SpeakerVerified bool   `json:"speaker_verified"`           // true ONLY when SpeakerStatus == SpeakerVerifiedSelf
	StaleFetchedAt  string `json:"stale_fetched_at,omitempty"` // RFC 3339 when source KB body was stale
}

// WherePlace is a closed-vocabulary location reference (system | space | project | task).
type WherePlace struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// WhereHint holds optional structured applicability hints for a stance record.
type WhereHint struct {
	Mode       string       `json:"mode"`                 // any | limited | unstated
	Places     []WherePlace `json:"places,omitempty"`     // allowed places when Mode == "limited"
	Excluded   []WherePlace `json:"excluded,omitempty"`   // excluded places
	Reincluded []WherePlace `json:"reincluded,omitempty"` // re-included places
	Executors  []string     `json:"executors,omitempty"`  // subset of main | leader | worker | background
}

// Clone returns a deep copy of w.
func (w *WhereHint) Clone() *WhereHint {
	if w == nil {
		return nil
	}
	return &WhereHint{
		Mode:       w.Mode,
		Places:     slices.Clone(w.Places),
		Excluded:   slices.Clone(w.Excluded),
		Reincluded: slices.Clone(w.Reincluded),
		Executors:  slices.Clone(w.Executors),
	}
}

// Record is one persisted domain principle or topic stance in stances-state.json.
type Record struct {
	ID                 string      `json:"id"`
	Layer              string      `json:"layer"` // domain_principle | stance
	Domain             string      `json:"domain"`
	Topic              string      `json:"topic"`
	TopicAliases       []string    `json:"topic_aliases,omitempty"`
	Projects           []string    `json:"projects,omitempty"`
	Entities           []string    `json:"entities,omitempty"`
	StanceSummary      string      `json:"stance_summary"`
	ReasoningPrinciple string      `json:"reasoning_principle,omitempty"`
	Counterexample     string      `json:"counterexample,omitempty"`
	SourceRefs         []SourceRef `json:"source_refs"`
	UpdatedAt          string      `json:"updated_at"` // RFC 3339 UTC
	Confidence         string      `json:"confidence"` // high | medium | tentative
	Status             string      `json:"status"`     // active | tentative_unverified | superseded | retired
	Supersedes         string      `json:"supersedes,omitempty"`
	OriginSpace        string      `json:"origin_space,omitempty"`
	Where              *WhereHint  `json:"where,omitempty"`
}

// Clone returns a deep copy of r.
func (r Record) Clone() Record {
	r.TopicAliases = slices.Clone(r.TopicAliases)
	r.Projects = slices.Clone(r.Projects)
	r.Entities = slices.Clone(r.Entities)
	r.SourceRefs = slices.Clone(r.SourceRefs)
	r.Where = r.Where.Clone()
	return r
}

// HasVerifiedSelfSource reports whether r has at least one verified-self source citation.
func (r Record) HasVerifiedSelfSource() bool {
	for _, ref := range r.SourceRefs {
		if ref.SpeakerStatus == SpeakerVerifiedSelf && ref.SpeakerVerified {
			return true
		}
	}
	return false
}

// IsStaleOnly reports whether every source citation on r came from a stale KB body snapshot.
func (r Record) IsStaleOnly() bool {
	if len(r.SourceRefs) == 0 {
		return false
	}
	for _, ref := range r.SourceRefs {
		if ref.StaleFetchedAt == "" {
			return false
		}
	}
	return true
}

// RunSummary captures the latest incremental or backfill pass metadata inside
// stances-state.json without polluting state.json.
type RunSummary struct {
	Day                 string `json:"day,omitempty"`
	At                  string `json:"at,omitempty"`
	Scanned             int    `json:"scanned,omitempty"`
	Attempted           int    `json:"attempted,omitempty"`
	Extracted           int    `json:"extracted,omitempty"`
	Inserted            int    `json:"inserted,omitempty"`
	Updated             int    `json:"updated,omitempty"`
	Superseded          int    `json:"superseded,omitempty"`
	Rejected            int    `json:"rejected,omitempty"`
	SkippedMetadataOnly int    `json:"skipped_metadata_only,omitempty"`
	Yielded             bool   `json:"yielded,omitempty"`
	YieldReason         string `json:"yield_reason,omitempty"`
	RouteError          string `json:"route_error,omitempty"`
	InTokens            int    `json:"in_tokens,omitempty"`
	OutTokens           int    `json:"out_tokens,omitempty"`
}

// State is the root JSON object persisted in <dataDir>/stances-state.json.
type State struct {
	Version       int                `json:"version"`
	UpdatedAt     string             `json:"updated_at,omitempty"`
	Records       map[string]*Record `json:"records"`
	ProcessedRefs map[string]string  `json:"processed_refs,omitempty"` // ref -> deterministic fingerprint
	LastRun       *RunSummary        `json:"last_run,omitempty"`
}

// Candidate is the unverified extraction output produced by the model or caller
// before ValidateAndClassify applies the anti-mixing and speaker gates.
type Candidate struct {
	Layer                  string      `json:"layer"`
	Domain                 string      `json:"domain"`
	Topic                  string      `json:"topic"`
	TopicAliases           []string    `json:"topic_aliases,omitempty"`
	Projects               []string    `json:"projects,omitempty"`
	Entities               []string    `json:"entities,omitempty"`
	StanceSummary          string      `json:"stance_summary"`
	ReasoningPrinciple     string      `json:"reasoning_principle,omitempty"`
	Counterexample         string      `json:"counterexample,omitempty"`
	Quote                  string      `json:"quote,omitempty"`
	Locator                string      `json:"locator,omitempty"`
	Confidence             string      `json:"confidence,omitempty"`
	Supersedes             string      `json:"supersedes,omitempty"`
	IsAssistantInstruction bool        `json:"is_assistant_instruction,omitempty"`
	SourceRefs             []SourceRef `json:"source_refs,omitempty"`
	Where                  *WhereHint  `json:"where,omitempty"`
	OriginSpace            string      `json:"origin_space,omitempty"`
	UpdatedAt              string      `json:"updated_at,omitempty"`
}

// SpeakerContext conveys the epistemic authority of the source unit being extracted.
type SpeakerContext struct {
	Source          string   // S1 | S2 | S8 | S11 | docs | space_note
	Ref             string   // canonical KB/conversation ref
	Day             string   // YYYY-MM-DD
	Locator         string   // optional default locator
	SpeakerStatus   string   // verified_self | unverified_recap | reported
	SpeakerVerified bool     // true ONLY when SpeakerStatus == SpeakerVerifiedSelf
	StaleFetchedAt  string   // RFC 3339 when source KB body was stale
	OriginSpace     string   // space slug when stated inside a space
	Projects        []string // associated KB project slugs
	UpdatedAt       string   // RFC 3339 timestamp for the unit
	// OwnerLines, when non-empty on multi-speaker units (such as group chats or
	// diarized transcripts), holds the verbatim lines verified as spoken by the
	// owner. Any candidate quote not matching one of OwnerLines is checked against
	// OtherLines (rejected as other_speaker) or downgraded to tentative_unverified.
	OwnerLines []string
	// OtherLines holds verbatim lines explicitly attributed to non-owner
	// participants on multi-speaker units. A quote matching OtherLines (and not
	// OwnerLines) is rejected rather than stored as the owner's stance.
	OtherLines []string
	// UnitBody holds the verbatim source unit text submitted to extraction so
	// ValidateAndClassify verifies every quote actually appears in the source body.
	UnitBody string
}

// RejectReason explains why a candidate did not pass ValidateAndClassify.
type RejectReason string

const (
	RejectNone                  RejectReason = ""
	RejectEmpty                 RejectReason = "empty_summary"
	RejectInvalidLayer          RejectReason = "invalid_layer"
	RejectInvalidDomain         RejectReason = "invalid_domain"
	RejectAIRule                RejectReason = "ai_operation_rule"
	RejectMissingAnchor         RejectReason = "missing_topic_or_anchor"
	RejectMissingQuote          RejectReason = "missing_source_quote"
	RejectMissingReasoning      RejectReason = "missing_reasoning_principle"
	RejectMissingCounterexample RejectReason = "missing_counterexample"
	RejectVaguePersonality      RejectReason = "vague_personality_trait"
	RejectParaphrase            RejectReason = "verbatim_paraphrase"
	RejectOtherSpeaker          RejectReason = "other_speaker"
)
