// Package usageattribwire holds the data shapes shared between the devices
// usage adapter and the storage-free usageattrib attribution core (#33440).
// It is a contract package: types, JSON tags and stable string codes only;
// matching, reconciliation and rate math live in usageattrib.
//
//persona:layer contract
package usageattribwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Typed identifiers keep the contract's ID fields from being bare strings.
// They are opaque and serialise as JSON strings. The shared ids alias the
// generated wireids so the devices adapter assigns db/wire values directly;
// RequestID has no generated id yet and stays this contract's own named type.
type (
	TodoID    = wireids.TodoID
	MachineID = wireids.MachineID
	SessionID = wireids.SessionID
	RequestID string
)

// Tokens are the five usage counts using the same JSON names as
// proto.UsageBucket / devicewire.UsageTokens: In is non-cache input,
// CacheWrite/CacheRead the cache kinds, Out is output, Requests the reply
// count. Every aggregate stays additive and non-negative.
type Tokens struct {
	In         int64 `json:"in"`
	CacheWrite int64 `json:"cache_write"`
	CacheRead  int64 `json:"cache_read"`
	Out        int64 `json:"out"`
	Requests   int   `json:"req"`
}

// Add adds other to t. It is a trivial additive helper shared by the core and
// the devices adapter.
func (t *Tokens) Add(o Tokens) {
	t.In += o.In
	t.CacheWrite += o.CacheWrite
	t.CacheRead += o.CacheRead
	t.Out += o.Out
	t.Requests += o.Requests
}

// Total counts the four token kinds (requests excluded).
func (t Tokens) Total() int64 { return t.In + t.CacheWrite + t.CacheRead + t.Out }

// Association states how strongly a source record can be tied to a concrete
// session/request. The adapter decides this from what the source carries; the
// core never invents an identity.
type Association int

const (
	// AssocNone: machine/time bucket with no session or request identity.
	AssocNone Association = iota
	// AssocMachineTime: machine + time only (an aggregated minute bucket).
	AssocMachineTime
	// AssocSession: machine + session identity.
	AssocSession
	// AssocRequest: machine + session + stable request identity.
	AssocRequest
)

// Evidence says how the served model/effort was proven.
type Evidence string

const (
	EvidenceHeader     Evidence = "header"
	EvidenceUsageEvent Evidence = "usage_event"
	EvidenceNone       Evidence = "none"
)

// MatchLevel says how strongly an attributed record is tied to its task.
type MatchLevel string

const (
	MatchRequest     MatchLevel = "request"
	MatchSession     MatchLevel = "session"
	MatchMachineTime MatchLevel = "machine_time"
)

// Reason classifies an attribution outcome.
type Reason string

const (
	ReasonAttributed      Reason = "attributed"
	ReasonNoBinding       Reason = "no_binding"
	ReasonMultiBinding    Reason = "multi_binding"
	ReasonSummaryOnly     Reason = "summary_only"
	ReasonMissingEvidence Reason = "missing_evidence"
)

// Record is one deduplicated fact in the source universe.
type Record struct {
	Source    string
	DedupKey  string // internal stable identity; never serialized to the API
	MirrorOf  string // canonical DedupKey this record mirrors (Magpie)
	MachineID MachineID
	SessionID SessionID
	RequestID RequestID

	Model string
	Agent string
	Dir   string

	Start time.Time
	End   time.Time

	Tokens Tokens

	RequestedModel  string
	RequestedEffort string
	ServedModel     string
	ServedEffort    string
	Evidence        Evidence

	Association Association

	// MissingEvidence marks a record known to sit in a task window but lacking
	// the correlation receipt (native AGY). It stays unattributed.
	MissingEvidence bool
	// SummaryOnly marks unsplittable totals.
	SummaryOnly bool
	// WholeMinute marks a minute-bucket shard whose Start is the minute start;
	// matching then requires the binding to cover the whole [Start,Start+60s).
	WholeMinute bool
	// ParentKey ties a session shard to its aggregated parent bucket identity
	// (machine|minute|model|launcher|agent|dir); empty for standalone records.
	ParentKey string
}

// Binding is one task↔session binding interval, half-open [Start, End); a zero
// End means still open.
type Binding struct {
	TodoID         TodoID
	AttemptOrdinal int
	MachineID      MachineID
	SessionID      SessionID
	Start          time.Time
	End            time.Time
}

// Contains reports whether instant t falls in the half-open [Start, End).
func (b Binding) Contains(t time.Time) bool {
	if t.Before(b.Start) {
		return false
	}
	if !b.End.IsZero() && !t.Before(b.End) {
		return false
	}
	return true
}

// CoversMinute reports whether the binding interval fully covers the half-open
// minute [minute, minute+60s). Session shards are minute buckets; batch 11
// requires the whole minute to be uniquely inside a binding before attribution,
// so a link that starts or ends inside the minute does not claim it. A zero End
// is an open (still bound) interval.
func (b Binding) CoversMinute(minute time.Time) bool {
	if b.Start.After(minute) {
		return false
	}
	if b.End.IsZero() {
		return true
	}
	return !b.End.Before(minute.Add(time.Minute))
}

// Result is one record's attribution decision.
type Result struct {
	Record     Record
	Reason     Reason
	TodoID     TodoID
	Attempt    int
	MatchLevel MatchLevel
	Candidates []TodoID
}

// DedupStats reports cross-source deduplication.
type DedupStats struct {
	Input           int
	Removed         int
	RemovedBySource map[string]int
}

// TypePartition is one token kind's source/attributed/unattributed split.
type TypePartition struct {
	TokenType    string
	SourceTotal  int64
	Attributed   int64
	Unattributed int64
	Diff         int64
}

// ReasonPartition aggregates unattributed records by reason.
type ReasonPartition struct {
	Reason   Reason
	Requests int
	Tokens   Tokens
}

// Reconciliation proves attributed + unattributed == source total.
type Reconciliation struct {
	Reconciled bool
	ByType     []TypePartition
	Reasons    []ReasonPartition
}

// Window is a half-open UTC interval.
type Window struct {
	From time.Time
	To   time.Time
}

// MissingFields counts records in scope lacking each field.
type MissingFields struct {
	ServedModel    int
	ServedEffort   int
	Classification int
	Acceptance     int
	ParentLink     int
	Cache          int
	Cost           int
}

// Rate is a numerator/denominator pair with a nil value at zero denominator.
type Rate struct {
	Value       *float64
	Numerator   int
	Denominator int
}

// OutcomeRates are the window-level layered rates.
type OutcomeRates struct {
	FirstPassRate         Rate
	ReworkRate            Rate
	UpgradeResolutionRate Rate
	RouteFulfillmentRate  Rate
	// CacheHitRate uses the repository's canonical formula
	// cache_read / (input + cache_write + cache_read), over attributed tokens.
	CacheHitRate Rate
	// DurationP50/P95 are nearest-rank percentiles over tasks with a real
	// created→delivered duration; nil when the window has no such task.
	DurationP50          *int64
	DurationP95          *int64
	DurationCount        int
	RouteUnknownRequests int
}

// MissingRate is one field's missing/expected pair.
type MissingRate struct {
	Field    string
	Expected int
	Missing  int
	Rate     *float64
}

// TaskFacts is the evidence an adapter assembled for one todo.
type TaskFacts struct {
	TodoID       TodoID
	Title        string
	ProjectKey   string
	ProjectName  string
	TaskType     string
	Complexity   string
	Nature       string
	ParentTodoID TodoID
	ChildIDs     []TodoID

	DispatchedAt     int64
	FirstDeliveredAt int64
	// WindowDelivered reports whether the durable first-delivery time falls in
	// the request window. Tasks with window consumption but no in-window
	// delivery are grouped as open; the window's rate denominator is the
	// in-window-delivered set.
	WindowDelivered bool
	AcceptedAt      int64
	DurationSeconds int64
	ActiveSeconds   int64
	Attempts        int
	Requests        int
	Tokens          Tokens
	FamilyTokens    Tokens
	// FirstAcceptanceExists reports whether a first acceptance/rework verdict
	// exists in the durable ledger.
	FirstAcceptanceExists bool
	// FirstPassed is nil when no first verdict exists (missing evidence); a
	// non-nil false is a real first rework conclusion.
	FirstPassed *bool
	// AcceptanceCount/QualityReworks are nil when the supervision ledger row
	// is absent (unknown); a present ledger yields a pointer, possibly to 0.
	AcceptanceCount *int
	QualityReworks  *int
	// Retries is nil unless a durable same-route retry source exists. Lifecycle
	// reopens are not same-route retries, so today it stays unknown/null.
	Retries *int
	// UpgradeHandoffs is the number of actually executed quality-model
	// hand-offs (rework_escalated success events), one per independent hand-off.
	UpgradeHandoffs int
	// UpgradeConcluded / UpgradeFirstPassed count hand-offs whose first
	// re-verification review is known. A hand-off with no matching later review
	// is unresolved and stays out of the denominator; an ambiguous match is
	// likewise excluded. First-pass means that first review was accepted.
	UpgradeConcluded   int
	UpgradeFirstPassed int
	RouteTargeted      int
	RouteFulfilled     int
	RouteUnknown       int
	Missing            MissingFields
}
