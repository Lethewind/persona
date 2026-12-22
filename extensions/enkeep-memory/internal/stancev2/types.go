// Package stancev2 implements the isolated shadow pipeline for implicit
// dialogue exchange-pair extraction (stimulus-response), dual-track speaker
// verification, decoupled linking, and conservative three-state position
// evolution persisted under <dataDir>/stance-shadow-v2/.
package stancev2

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
)

const (
	// SubDir is the isolated subdirectory inside the extension data directory.
	SubDir = "stance-shadow-v2"

	// LockFile is the cross-process advisory lock file under SubDir.
	LockFile = "stance-v2.lock"

	// EventsFile is the append-only immutable event stream under SubDir.
	EventsFile = "events.jsonl"

	// PositionsFile is the deterministic folded position snapshot under SubDir.
	PositionsFile = "positions.json"

	// ProcessedRefsFile tracks idempotent per-unit fingerprints under SubDir.
	ProcessedRefsFile = "processed-refs.json"

	// MetricsDailyFile is the content-free daily telemetry log under SubDir.
	MetricsDailyFile = "metrics-daily.jsonl"

	// ArchiveDir holds rolled gzip archives of events.jsonl under SubDir.
	ArchiveDir = "archive"

	// StateVersion is the schema version of positions.json and processed-refs.json.
	StateVersion = 1

	// ExtractPromptVersion identifies the embedded exchange-pair extraction prompt contract.
	ExtractPromptVersion = "stancev2-extract/1"

	// LinkerPromptVersion identifies the embedded decoupled linker prompt contract.
	LinkerPromptVersion = "stancev2-linker/1"

	// DefaultDailyMaxUnits bounds per-day shadow extraction volume after signal-to-noise ranking.
	DefaultDailyMaxUnits = 64

	// DefaultMaxBodyRunes is the maximum rune window sent to extraction per unit.
	DefaultMaxBodyRunes = 12000

	// DefaultExploringDecayDays is the soft-decay window for single-source exploring positions.
	DefaultExploringDecayDays = 30

	// DefaultContestZombieIgnoreLimit archives a contested position after this many ignores.
	DefaultContestZombieIgnoreLimit = 2

	// DefaultContestZombieDecayDays archives a contested position after this many untouched days.
	DefaultContestZombieDecayDays = 90

	// DefaultMaxEventsFileBytes triggers streaming gzip archive rotation of events.jsonl.
	DefaultMaxEventsFileBytes = 16 * 1024 * 1024

	// DefaultMaxRecentSeenIDs bounds the sliding dedup window persisted inside positions.json
	// so incremental appends avoid re-reading full archive history.
	DefaultMaxRecentSeenIDs = 4096

	// DefaultTerminalRetentionDays is the grace period before aged terminal positions
	// (retired, archived_contested, superseded) are pruned from the hot positions.json snapshot.
	DefaultTerminalRetentionDays = 30

	// DefaultMaxPositionRefs bounds per-position EventIDs, SourceRefs, and relation ID lists
	// stored in the hot positions.json snapshot while EventCount/SourceRefCount retain totals.
	DefaultMaxPositionRefs = 64

	// DefaultDailyWallClockBudget bounds one post-commit daily shadow pass so runMu
	// is never held for prolonged periods under default shadow mode.
	DefaultDailyWallClockBudget = 10 * 60 // seconds (10 minutes)
)

// Closed 8-value dialogue speech act enum (form-only, never domain taxonomy).
const (
	ActAssert    = "assert"
	ActVeto      = "veto"
	ActRebut     = "rebut"
	ActCondition = "condition"
	ActProbe     = "probe"
	ActDecide    = "decide"
	ActDefer     = "defer"
	ActRetract   = "retract"
)

// Dual epistemic authority and commitment axes (decoupled from single confidence).
const (
	AuthVerifiedSelf    = "verified_self"
	AuthUnverifiedRecap = "unverified_recap"
	AuthReported        = "reported"

	CommitHardDecision = "hard_decision"
	CommitConditional  = "conditional"
	CommitExploring    = "exploring"
	CommitOpen         = "open"
)

// Conservative position lifecycle statuses.
const (
	PosHeld              = "held"
	PosExploring         = "exploring"
	PosContested         = "contested"
	PosArchivedContested = "archived_contested"
	PosSuperseded        = "superseded"
	PosRetired           = "retired"
)

// LinkRelation enumerates decoupled Linker outcomes.
const (
	RelNew                = "new"
	RelCorroborate        = "corroborate"
	RelRefine             = "refine"
	RelCoexistConditional = "coexist_conditional"
	RelContested          = "contested"
	RelExplicitSupersede  = "explicit_supersede" // permitted ONLY via the 3 explicit paths
	RelUnlinked           = "unlinked"
)

// Allowed explicit supersede paths (the ONLY paths allowed to set PosSuperseded).
const (
	SupersedeBasisSelfRetract         = "self_retract"
	SupersedeBasisLedgerTargetID      = "ledger_target_id"
	SupersedeBasisSideBySideConfirmed = "side_by_side_confirmed"
)

// EventKind enumerates record kinds in events.jsonl.
const (
	EventKindExtract            = "extract"
	EventKindLink               = "link"
	EventKindSupersedeConfirmed = "supersede_confirmed"
	EventKindContestIgnored     = "contest_ignored"
	EventKindDecay              = "decay"
)

// Closed domain vocabulary aligned with internal/stance.
const (
	DomainWork    = stance.DomainWork
	DomainLife    = stance.DomainLife
	DomainHealth  = stance.DomainHealth
	DomainGeneral = stance.DomainGeneral
)

// StimulusSpeakerRole enumerates allowed non-owner stimulus roles.
const (
	StimulusRoleOther     = "other"
	StimulusRoleAssistant = "assistant"
	StimulusRoleDocument  = "document"
)

// RejectReason identifies why the dual-track gate dropped an extracted candidate.
type RejectReason string

const (
	RejectNone                     RejectReason = ""
	RejectEmptyProposition         RejectReason = "empty_proposition"
	RejectInvalidSpeechAct         RejectReason = "invalid_speech_act"
	RejectInvalidDomain            RejectReason = "invalid_domain"
	RejectAIOperationRule          RejectReason = "ai_operation_rule"
	RejectMissingReactionQuote     RejectReason = "missing_reaction_quote"
	RejectOtherSpeakerAttributed   RejectReason = "other_speaker_attributed"
	RejectReactionNotInBody        RejectReason = "reaction_not_in_body"
	RejectReactionTooShort         RejectReason = "reaction_too_short"
	RejectShortRebuttalAmbiguous   RejectReason = "short_rebuttal_ambiguous"
	RejectShortRebuttalUnadjacent  RejectReason = "short_rebuttal_unadjacent"
	RejectStimulusAttributedToSelf RejectReason = "stimulus_attributed_to_owner"
	RejectStimulusNotInBody        RejectReason = "stimulus_not_in_body"
	RejectPrivacyKeyword           RejectReason = "privacy_keyword"
)

// StimulusContext is the proposal, question, or excerpt being reacted to.
// INVARIANT: Never attributed to the owner; never contributes epistemic authority.
type StimulusContext struct {
	SpeakerRole string `json:"speaker_role"` // other | assistant | document
	Quote       string `json:"quote"`
	Locator     string `json:"locator,omitempty"`
}

// Clone returns a deep copy of s.
func (s *StimulusContext) Clone() *StimulusContext {
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

// StanceEvent is one immutable append-only record in stance-shadow-v2/events.jsonl.
type StanceEvent struct {
	EventID               string           `json:"event_id"`
	Seq                   uint64           `json:"seq"`
	Kind                  string           `json:"kind"` // extract | link | supersede_confirmed | contest_ignored | decay
	Day                   string           `json:"day"`
	RecordedAt            string           `json:"recorded_at"` // RFC 3339 UTC
	Source                string           `json:"source"`      // S1|S2|S8|S11|docs|space_note|live_ledger
	Ref                   string           `json:"ref"`
	Locator               string           `json:"locator,omitempty"`
	Domain                string           `json:"domain"` // work|life|health|general
	Topic                 string           `json:"topic,omitempty"`
	OriginSpace           string           `json:"origin_space,omitempty"`
	Projects              []string         `json:"projects,omitempty"`
	Entities              []string         `json:"entities,omitempty"`
	SpeechAct             string           `json:"speech_act"`
	EpistemicAuth         string           `json:"epistemic_auth"`
	Commitment            string           `json:"commitment"`
	Stimulus              *StimulusContext `json:"stimulus,omitempty"`
	ReactionQuote         string           `json:"reaction_quote"` // MUST match OwnerLines when verified_self
	Proposition           string           `json:"proposition"`
	Condition             string           `json:"condition,omitempty"`
	ExplicitTargetID      string           `json:"explicit_target_id,omitempty"`
	SupersedeBasis        string           `json:"supersede_basis,omitempty"` // self_retract | ledger_target_id | side_by_side_confirmed
	SideBySideShown       bool             `json:"side_by_side_shown,omitempty"`
	LinkerRelation        string           `json:"linker_relation,omitempty"`
	LinkedPositionID      string           `json:"linked_position_id,omitempty"`
	PromotedMergeTargetID string           `json:"promoted_merge_target_id,omitempty"`
	IdempotencyKey        string           `json:"idempotency_key,omitempty"`
	StaleFetchedAt        string           `json:"stale_fetched_at,omitempty"`
}

// ExchangeEvent aliases StanceEvent for callers referencing the exchange-pair event name.
type ExchangeEvent = StanceEvent

// Clone returns a deep copy of ev.
func (ev StanceEvent) Clone() StanceEvent {
	cp := ev
	cp.Projects = slices.Clone(ev.Projects)
	cp.Entities = slices.Clone(ev.Entities)
	cp.Stimulus = ev.Stimulus.Clone()
	return cp
}

// Position is the deterministic folded projection persisted in positions.json.
type Position struct {
	PositionID       string   `json:"position_id"`
	Domain           string   `json:"domain"`
	Topic            string   `json:"topic"`
	Proposition      string   `json:"proposition"`
	Condition        string   `json:"condition,omitempty"`
	OriginSpace      string   `json:"origin_space,omitempty"`
	Projects         []string `json:"projects,omitempty"`
	Entities         []string `json:"entities,omitempty"`
	EpistemicAuth    string   `json:"epistemic_auth"`
	Commitment       string   `json:"commitment"`
	Status           string   `json:"status"` // held|exploring|contested|archived_contested|superseded|retired
	EventIDs         []string `json:"event_ids"`
	EventCount       int      `json:"event_count,omitempty"`
	SourceRefs       []string `json:"source_refs"`
	SourceRefCount   int      `json:"source_ref_count,omitempty"`
	RefinedByIDs     []string `json:"refined_by_ids,omitempty"`
	CoexistsWithIDs  []string `json:"coexists_with_ids,omitempty"`
	PromotedToIDs    []string `json:"promoted_to_ids,omitempty"`
	ContestedWithIDs []string `json:"contested_with_ids,omitempty"`
	ContestAskedCnt  int      `json:"contest_asked_cnt,omitempty"`
	ContestIgnored   int      `json:"contest_ignored,omitempty"`
	SupersededBy     string   `json:"superseded_by,omitempty"`
	CreatedAt        string   `json:"created_at"`
	UpdatedAt        string   `json:"updated_at"`
	LastTouchedAt    string   `json:"last_touched_at"`
}

// Clone returns a deep copy of p.
func (p *Position) Clone() *Position {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Projects = slices.Clone(p.Projects)
	cp.Entities = slices.Clone(p.Entities)
	cp.EventIDs = slices.Clone(p.EventIDs)
	cp.SourceRefs = slices.Clone(p.SourceRefs)
	cp.RefinedByIDs = slices.Clone(p.RefinedByIDs)
	cp.CoexistsWithIDs = slices.Clone(p.CoexistsWithIDs)
	cp.PromotedToIDs = slices.Clone(p.PromotedToIDs)
	cp.ContestedWithIDs = slices.Clone(p.ContestedWithIDs)
	return &cp
}

// PositionSummary stores aggregate status counts alongside positions.json.
type PositionSummary struct {
	Total             int `json:"total"`
	Held              int `json:"held"`
	Exploring         int `json:"exploring"`
	Contested         int `json:"contested"`
	ArchivedContested int `json:"archived_contested"`
	Superseded        int `json:"superseded"`
	Retired           int `json:"retired"`
}

// PositionsSnapshot is the on-disk schema of positions.json.
type PositionsSnapshot struct {
	Version           int                  `json:"version"`
	UpdatedAt         string               `json:"updated_at,omitempty"`
	LastSeq           uint64               `json:"last_seq,omitempty"`
	ActiveMonth       string               `json:"active_month,omitempty"`
	RecentEventIDs    []string             `json:"recent_event_ids,omitempty"`
	RecentIdempotency []string             `json:"recent_idempotency_keys,omitempty"`
	PendingForgets    []string             `json:"pending_forgets,omitempty"`
	Positions         map[string]*Position `json:"positions"`
	Summary           PositionSummary      `json:"summary"`
}

// ProcessedRefsState is the on-disk schema of processed-refs.json.
type ProcessedRefsState struct {
	Version   int               `json:"version"`
	UpdatedAt string            `json:"updated_at,omitempty"`
	Refs      map[string]string `json:"refs"`
}

// DailyMetric is one content-free daily telemetry entry in metrics-daily.jsonl.
// INVARIANT: Never contains raw quotes, names, room titles, or source body text.
type DailyMetric struct {
	Day                      string         `json:"day"`
	RecordedAt               string         `json:"recorded_at"`
	Mode                     string         `json:"mode"`
	UnitsScanned             int            `json:"units_scanned"`
	UnitsAttempted           int            `json:"units_attempted"`
	UnitsSkippedMeta         int            `json:"units_skipped_meta"`
	UnitsSkippedProcessed    int            `json:"units_skipped_processed"`
	UnitsYieldedRSS          int            `json:"units_yielded_rss"`
	Yielded                  bool           `json:"yielded,omitempty"`
	YieldReason              string         `json:"yield_reason,omitempty"`
	ExchangeEventsTotal      int            `json:"exchange_events_total"`
	ShortRebuttalAccepted    int            `json:"short_rebuttal_accepted"`
	DualTrackOtherBlocked    int            `json:"dual_track_other_blocked"`
	AIRuleBlocked            int            `json:"ai_rule_blocked"`
	PrivacyBlocked           int            `json:"privacy_blocked,omitempty"`
	GateRejectedTotal        int            `json:"gate_rejected_total"`
	LinkerTotal              int            `json:"linker_total"`
	LinkerUnlinked           int            `json:"linker_unlinked"`
	LinkerContested          int            `json:"linker_contested"`
	LinkerExplicitSupersede  int            `json:"linker_explicit_supersede"`
	SilentSupersedeBlocked   int            `json:"silent_supersede_blocked"`
	ExploringPromotedBlocked int            `json:"exploring_promoted_blocked"`
	DurationMS               int64          `json:"duration_ms"`
	PeakVmRSSMiB             int64          `json:"peak_vm_rss_mib,omitempty"`
	ModelCallsByID           map[string]int `json:"model_calls_by_id,omitempty"`
	ForbiddenGPTBlocked      int            `json:"forbidden_gpt_blocked,omitempty"`
	TokensIn                 int            `json:"tokens_in,omitempty"`
	TokensOut                int            `json:"tokens_out,omitempty"`
	Errors                   int            `json:"errors,omitempty"`
}

// UnitLine is one structured line inside a Unit for owner-anchor windowing and
// stimulus-to-reaction adjacency verification.
type UnitLine struct {
	N       int    `json:"n,omitempty"`
	Time    string `json:"time,omitempty"`
	Speaker string `json:"speaker,omitempty"`
	Body    string `json:"body"`
	IsOwner bool   `json:"is_owner,omitempty"`
	IsOther bool   `json:"is_other,omitempty"`
}

// Unit is one normalized input document, recording, or conversation slice
// submitted to stancev2 extraction.
type Unit struct {
	Source           string      `json:"source"`
	Ref              string      `json:"ref"`
	Day              string      `json:"day"`
	Locator          string      `json:"locator,omitempty"`
	Title            string      `json:"title,omitempty"`
	UnitKind         string      `json:"unit_kind,omitempty"` // dm | group | recording | doc | mail | space_note
	MemberCount      int         `json:"member_count,omitempty"`
	OwnerLineCount   int         `json:"owner_line_count,omitempty"`
	TotalLineCount   int         `json:"total_line_count,omitempty"`
	Body             string      `json:"body"`
	BodyLines        []UnitLine  `json:"body_lines,omitempty"`
	HasSummaryOrBody bool        `json:"has_summary_or_body,omitempty"`
	Meta             *kbsrc.Meta `json:"meta,omitempty"`
	SpeakerStatus    string      `json:"speaker_status"`
	SpeakerVerified  bool        `json:"speaker_verified"`
	StaleFetchedAt   string      `json:"stale_fetched_at,omitempty"`
	OriginSpace      string      `json:"origin_space,omitempty"`
	Projects         []string    `json:"projects,omitempty"`
	UpdatedAt        string      `json:"updated_at,omitempty"`
	OwnerLines       []string    `json:"owner_lines,omitempty"`
	OtherLines       []string    `json:"other_lines,omitempty"`
}

// EffectiveStaleFetchedAt resolves the stale timestamp from the unit or its
// Contract 1 kbsrc.Meta completeness envelope.
func (u Unit) EffectiveStaleFetchedAt() string {
	if s := strings.TrimSpace(u.StaleFetchedAt); s != "" {
		return s
	}
	if u.Meta != nil && u.Meta.IsStale() {
		return strings.TrimSpace(u.Meta.BodyFetchedAt)
	}
	return ""
}

// IsMetadataOnly reports whether the unit has no readable body/summary and
// should be skipped without calling the model or marking processed.
func (u Unit) IsMetadataOnly() bool {
	hasContent := u.HasSummaryOrBody || strings.TrimSpace(u.Body) != "" || len(u.BodyLines) > 0
	if u.Meta != nil {
		return u.Meta.IsMetadataOnly(hasContent)
	}
	return !hasContent
}

// Fingerprint computes a deterministic idempotency hash for a Unit.
func Fingerprint(u Unit) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	write(ExtractPromptVersion)
	write(strings.TrimSpace(u.Source))
	write(strings.TrimSpace(u.Ref))
	write(strings.TrimSpace(u.Day))
	write(normalizeEpistemicAuth(u.SpeakerStatus))
	write(u.EffectiveStaleFetchedAt())
	write(strings.TrimSpace(u.Title))
	if b := strings.TrimSpace(u.Body); b != "" {
		write(b)
	} else {
		for _, ln := range u.BodyLines {
			write(ln.Body)
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// DeterministicEventID computes a stable content-addressed event ID ("ev2-<12hex>").
func DeterministicEventID(ev StanceEvent) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(s))))
		_, _ = h.Write([]byte{0})
	}
	write(ev.Kind)
	write(ev.Ref)
	write(ev.Day)
	write(ev.Locator)
	write(ev.Domain)
	write(ev.Topic)
	write(ev.SpeechAct)
	write(ev.ReactionQuote)
	write(ev.Proposition)
	write(ev.Condition)
	if ev.Stimulus != nil {
		write(ev.Stimulus.SpeakerRole)
		write(ev.Stimulus.Quote)
	}
	write(ev.ExplicitTargetID)
	write(ev.SupersedeBasis)
	write(ev.IdempotencyKey)
	return "ev2-" + hex.EncodeToString(h.Sum(nil)[:6])
}

// DeterministicPositionID computes a stable position ID ("pos2-<10hex>").
func DeterministicPositionID(domain, topic, proposition, condition, seedEventID string) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")))
		_, _ = h.Write([]byte{0})
	}
	write(domain)
	write(topic)
	write(proposition)
	write(condition)
	write(seedEventID)
	return "pos2-" + hex.EncodeToString(h.Sum(nil)[:5])
}

// IsValidSpeechAct reports whether act is in the closed 8-value dialogue speech act enum.
func IsValidSpeechAct(act string) bool {
	switch strings.ToLower(strings.TrimSpace(act)) {
	case ActAssert, ActVeto, ActRebut, ActCondition, ActProbe, ActDecide, ActDefer, ActRetract:
		return true
	default:
		return false
	}
}

// IsShortRebuttalAct reports whether act qualifies for the 2-rune minimum length
// when paired with a verified non-owner stimulus context.
func IsShortRebuttalAct(act string) bool {
	switch strings.ToLower(strings.TrimSpace(act)) {
	case ActVeto, ActRebut, ActCondition, ActProbe:
		return true
	default:
		return false
	}
}

func normalizeSpeechAct(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if IsValidSpeechAct(v) {
		return v
	}
	return ""
}

func normalizeDomain(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case DomainWork:
		return DomainWork
	case DomainLife:
		return DomainLife
	case DomainHealth:
		return DomainHealth
	case DomainGeneral:
		return DomainGeneral
	default:
		return ""
	}
}

func normalizeEpistemicAuth(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case AuthVerifiedSelf:
		return AuthVerifiedSelf
	case AuthUnverifiedRecap:
		return AuthUnverifiedRecap
	case AuthReported:
		return AuthReported
	default:
		return ""
	}
}

func normalizeCommitment(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case CommitHardDecision:
		return CommitHardDecision
	case CommitConditional:
		return CommitConditional
	case CommitExploring:
		return CommitExploring
	case CommitOpen:
		return CommitOpen
	default:
		return ""
	}
}

func normalizeLinkRelation(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case RelNew:
		return RelNew
	case RelCorroborate:
		return RelCorroborate
	case RelRefine:
		return RelRefine
	case RelCoexistConditional:
		return RelCoexistConditional
	case RelContested:
		return RelContested
	case RelExplicitSupersede:
		return RelExplicitSupersede
	case RelUnlinked:
		return RelUnlinked
	default:
		return ""
	}
}

func normalizeStimulusRole(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case StimulusRoleOther:
		return StimulusRoleOther
	case StimulusRoleAssistant:
		return StimulusRoleAssistant
	case StimulusRoleDocument:
		return StimulusRoleDocument
	default:
		return ""
	}
}

func mergeUniqueSortedStrings(base, extra []string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	var out []string
	for _, s := range base {
		v := strings.TrimSpace(s)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, s := range extra {
		v := strings.TrimSpace(s)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

func mergeUniqueSortedLowerStrings(base, extra []string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	var out []string
	for _, s := range base {
		v := strings.ToLower(strings.TrimSpace(s))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, s := range extra {
		v := strings.ToLower(strings.TrimSpace(s))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}
