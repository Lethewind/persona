// Package projection works out the To-dos view (#10226): for each to-do its phase, section, reason, line 2, times,
// marks, asks and steps (assistantwire.TodoSummary), its rank in its section, and the list's counts and places, by the
// decision table of docs/design/proposals/todos-redesign.md 6.3. The rules are pinned by the shared cases in
// spec/fixtures/todo-view and spec/fixtures/todo-counts, whose READMEs list every rule, line key and judgement call.
//
// It is pure: no IO and no clock (the caller passes now). Its input, Facts, is the to-do as GET /api/v1/todos lists it,
// decoded from the same JSON, plus its canonical state and what
// the row does not carry: the linked sessions, the steps
// and the owner's zone. The manager's adapter (internal/assistant/todo_projection.go) builds it.
package projection

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Facts is one to-do as the projection reads it. The JSON fields are the ones of a row of GET /api/v1/todos (the
// manager's listedTodo) that the rules read, under the same names, so a listed row decodes straight into it; the
// fields without JSON come from elsewhere.
type Facts struct {
	// Canonical is present once a writer has materialized the row's state axes.
	Canonical         *assistantwire.TodoDisplayState `json:"-"`
	CanonicalWaitTodo *BlockerTodo                    `json:"-"`
	StartWait         *assistantwire.TodoWait         `json:"-"`
	StartQueuedAt     time.Time                       `json:"-"`
	// StartInFlight reports that this manager process currently has an active session.start launch in flight
	// for the to-do (before its session has been linked), so projection surfaces working/starting instead of idle/queued.
	StartInFlight bool `json:"-"`
	// HasDismissedAgents reports that the to-do had linked Agent rows that were soft-unlinked (dismissed_at set) and
	// stripped from the wire Agents list. Legacy rows left in canonical running with every Agent dismissed use
	// this so projection settles them out of working instead of spinning forever.
	HasDismissedAgents bool `json:"-"`
	// OrphanReason and OrphanSince: nobody is working on the open to-do, as the manager's orphan watch found (error,
	// offline, closed or queued), and since when from stored facts; zero when none says (#24266).
	OrphanReason string     `json:"-"`
	OrphanSince  time.Time  `json:"-"`
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	DoneAt       *time.Time `json:"done_at"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	Origin       string     `json:"origin,omitempty"`
	// DirectionID is the to-do's explicit direction membership (the row's direction_id); the card affordance offers
	// ask_in_direction only when the manager's current-leader predicate accepts this or the supervisor/origin id.
	DirectionID string `json:"direction_id,omitempty"`
	// EffectiveDirectionID/Name are the board-resolved direction after explicit, supervisor, origin and parent-chain
	// resolution. They are not row JSON: the assistant adapter fills them from the manager's direction pass before the
	// Core Task summary is projected.
	EffectiveDirectionID   string `json:"-"`
	EffectiveDirectionName string `json:"-"`
	PlanID                 string `json:"plan_id,omitempty"`
	StartError             string `json:"start_error,omitempty"`
	// DoneBy as the list sends it: auto, review (also for a cancellation: the ledger's cancelled state tells them
	// apart), reported, or "" when the owner closed it.
	DoneBy                  string       `json:"done_by,omitempty"`
	ReopenedAt              *time.Time   `json:"reopened_at,omitempty"`
	CancelledAt             *time.Time   `json:"cancelled_at,omitempty"`
	CancelledReason         string       `json:"cancelled_reason,omitempty"`
	DirectCancel            bool         `json:"-"`
	Agents                  []Agent      `json:"agents"`
	Quiet                   bool         `json:"quiet"`
	Supervision             *Supervision `json:"supervision,omitempty"`
	PRURL                   string       `json:"pr_url,omitempty"`
	PRStatus                *PRStatus    `json:"pr_status,omitempty"`
	OtherPRs                []PRStatus   `json:"other_prs,omitempty"`
	Delivery                *Delivery    `json:"delivery,omitempty"`
	DueAt                   *time.Time   `json:"due_at,omitempty"`
	DueDate                 string       `json:"due_date,omitempty"`
	Priority                string       `json:"priority,omitempty"`
	OwnerRequested          bool         `json:"owner_requested,omitempty"`
	OwnerPriorityOverride   bool         `json:"owner_priority_override,omitempty"`
	PrioritizeOwnerRequests bool         `json:"-"`
	Project                 string       `json:"project,omitempty"`
	Kind                    string       `json:"kind,omitempty"`
	SeenAt                  *time.Time   `json:"seen_at,omitempty"`
	PartOf                  string       `json:"part_of,omitempty"`
	After                   []string     `json:"after,omitempty"`
	// InboxItem is the Inbox row the to-do was made from; SplitFrom/MergedInto name related ledger tasks. They feed the
	// Core Task summary so extension readers get the same provenance markers as the legacy /todos row.
	InboxItem  string `json:"inbox_item,omitempty"`
	SplitFrom  string `json:"split_from,omitempty"`
	MergedInto string `json:"merged_into,omitempty"`
	// WaitingKind and WaitingOn are the wait the owner or the assistant recorded on the to-do itself (todo_create,
	// todo_update, task_create, task_update, PATCH /api/v1/todos/{id}). An external one places an open to-do that
	// nothing else holds in Waiting (ledgerWait), so the pages say what the assistant saved.
	WaitingKind string `json:"waiting_kind,omitempty"`
	WaitingOn   string `json:"waiting_on,omitempty"`
	// ExternalRun is the generic workflow run bound to the to-do (#16160); nil unless one is linked.
	ExternalRun *assistantwire.TodoExternalRun `json:"external_run,omitempty"`
	// StateRevision is the monotonic server-owned revision advanced on every committed edit or lifecycle transition (#39867).
	StateRevision int64 `json:"state_revision,omitempty"`
	// Check is the latest automatic completion judgment the row carries (its check); nil until one is kept.
	Check *assistantwire.TaskCheck `json:"check,omitempty"`
	// Ask is the to-do's own open ask, DecisionReview its decision round and whether the owner chose Don't handle on it.
	Ask                *Ask            `json:"ask,omitempty"`
	DecisionReview     *DecisionReview `json:"decision_review,omitempty"`
	DecisionLaterUntil time.Time       `json:"-"` // the row's decision_later.later_until (the adapter copies it)
	// Decision freshness inputs copied from the row's lifecycle projection for the Core Task summary.
	LifecycleState assistantwire.OverviewLifecycleState `json:"-"`
	ExpiresAt      time.Time                            `json:"-"`
	AskTodo        bool                                 `json:"-"`
	Freshness      assistantwire.TodoFreshnessGroup     `json:"freshness,omitempty"`
	// RestoredAt: the owner's latest restore from Inactive, which counts as activity; SomedayUntil: until when the owner
	// put it off (somedayNoDate and later: with no date), which counts as activity once it passed. The list carries both
	// once the hub keeps them (#10226).
	RestoredAt   *time.Time `json:"restored_at,omitempty"`
	SomedayUntil *time.Time `json:"someday_until,omitempty"`

	Phase     assistantwire.TaskPhase      `json:"phase,omitempty"`
	WaitState *assistantwire.TaskWaitState `json:"wait_state,omitempty"`
	// The current task contract and the provenance of the runtime wait come from the brief and stage ledgers.
	WorkModeNow            assistantwire.WorkMode `json:"-"`
	RequiresDeployment     bool                   `json:"-"`
	RuntimeAt              time.Time              `json:"-"`
	ObservedDeploymentWait bool                   `json:"-"`
	// RepoGate is the wait on a delivery PR. BlockerWaits also includes live prerequisites without a stored edge.
	// ActiveBlockers keeps the individual persisted edges for shared-blocker grouping.
	RepoGate          *assistantwire.TodoWait           `json:"-"`
	BlockerWaits      []assistantwire.TodoWait          `json:"-"`
	BlockerReadFailed bool                              `json:"-"`
	ActiveBlockers    []assistantwire.TodoActiveBlocker `json:"-"`

	// Sessions are the to-do's linked runs' sessions as the hub sends them to the apps (state worked out); a linked
	// run whose session is not among them is offline.
	Sessions []proto.Session `json:"-"`
	// Interactions are the pending cards of its linked runs' sessions as the hub holds them, a health conversation's
	// marked Private (its push says nothing of what it asks, as a Just me card's); a run that asks is asked by one of
	// its own (asksBefore), which says what kind of ask it is and how risky answering it is.
	Interactions []proto.Interaction `json:"-"`
	// Unreached: a computer one of its active runs is on did not answer, so their sessions are unknown; it then gets no
	// Inactive mark, since a run there may be working on it (as the direction tree judges no task stuck then).
	Unreached bool `json:"-"`
	// Steps are the to-dos whose part_of names this one, oldest first (Views fills them from the list).
	Steps []Facts `json:"-"`
	// Superseded: a failed start whose work is covered by a related active or finished to-do (Views works it out over
	// the list); it reads as closed. SupersededBy and SupersededByTitle carry the covering to-do when known.
	Superseded        bool   `json:"-"`
	SupersededBy      string `json:"-"`
	SupersededByTitle string `json:"-"`
	// Loc is the owner's time zone, for a due day; nil is UTC.
	Loc *time.Location `json:"-"`
	// PendingReviewSLAHours overrides the default 24h pending_review quiet window when > 0 (#16098).
	// PendingReviewSLADisabled disables pending_review quiet sinking so it surfaces immediately to needs_you.
	PendingReviewSLAHours    int  `json:"-"`
	PendingReviewSLADisabled bool `json:"-"`
	// CanWaitSLAHours overrides the default 48h can_wait auto-escalation window when > 0 (#16098).
	// CanWaitSLADisabled disables automatic aging of can_wait decisions into active needs_you.
	CanWaitSLAHours    int  `json:"-"`
	CanWaitSLADisabled bool `json:"-"`
	// Deterministic server-side close blockers for an open to-do, matching PATCH {done: true}.
	OutsideDecisionPending      bool `json:"-"`
	InvestigationReviewRequired bool `json:"-"`
	InvestigationFindingsOpen   bool `json:"-"`
	InvestigationHandoffOpen    bool `json:"-"`
}

func (f *Facts) stepWithSLA(index int) *Facts {
	step := f.Steps[index]
	step.PendingReviewSLAHours = f.PendingReviewSLAHours
	step.PendingReviewSLADisabled = f.PendingReviewSLADisabled
	step.CanWaitSLAHours = f.CanWaitSLAHours
	step.CanWaitSLADisabled = f.CanWaitSLADisabled
	return &step
}

// Agent is one of the to-do's runs (an Agent session) as the list links it (agents[]).
type Agent struct {
	MachineID   string     `json:"machine_id"`
	SessionID   string     `json:"session_id"`
	LinkedAt    *time.Time `json:"linked_at,omitempty"`
	ReleasedAt  *time.Time `json:"released_at,omitempty"`
	Title       string     `json:"title"`
	StartError  string     `json:"start_error,omitempty"`
	DismissedAt *time.Time `json:"dismissed_at,omitempty"`
}

// Ask is the to-do's own open ask (the list's ask): a conclusion's outcome (done, cannot, decide; "" a deployed task's
// Please verify), the round it was asked in, how risky answering it is, and a decision's question, options, deadline
// and whether it can wait. Risk is the manager's rule (askRisk), which reads what the list does not carry (whether
// taking it at its deadline can be undone, also once that deadline passed): the view reads it as listed.
type Ask struct {
	SourceCheck assistantwire.DecisionCheck    `json:"-"`
	Outcome     string                         `json:"outcome,omitempty"`
	Verdict     string                         `json:"verdict"`
	Recommend   string                         `json:"recommend,omitempty"`
	AskedAt     time.Time                      `json:"asked_at"`
	Risk        string                         `json:"risk,omitempty"`
	Question    string                         `json:"question,omitempty"`
	Options     []assistantwire.OwnerAskOption `json:"options,omitempty"`
	Link        string                         `json:"link,omitempty"`
	Links       []proto.TodoCardLink           `json:"links,omitempty"`
	Deadline    *time.Time                     `json:"deadline,omitempty"`
	Default     string                         `json:"default,omitempty"`
	ForBriefing bool                           `json:"for_briefing,omitempty"`
	// Delivery "blocked": the round's answer is recorded and the Agent's computer refused it before anything was
	// typed, so it stays open until answered again (#25490); Chosen is that recorded answer.
	Delivery string `json:"delivery,omitempty"`
	Chosen   string `json:"chosen,omitempty"`
}

// DecisionReview is the decision round under review; DismissalID is set when the owner chose Don't handle on it.
type DecisionReview struct {
	ReviewAt    time.Time `json:"review_at"`
	DismissalID string    `json:"dismissal_id,omitempty"`
}

// Supervision is a supervised task's ledger: the review state, the park that holds it, the reviews (latest last) and
// the moments that count as activity.
type Supervision struct {
	// Supervisor: the conversation that handed it out and supervises it. Its failed starts and the cards it routes are
	// that conversation's to handle, not the owner's.
	Supervisor   string     `json:"supervisor,omitempty"`
	State        string     `json:"state"`
	Parked       *Parked    `json:"parked,omitempty"`
	Reviews      []Review   `json:"reviews"`
	PendingSince *time.Time `json:"pending_since,omitempty"`
	FollowedUpAt *time.Time `json:"followed_up_at,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
	Progress     *Progress  `json:"progress,omitempty"`
}

// Parked is what a parked task waits for: why, until when, on what kind of thing.
type Parked struct {
	// FollowUpAt is the durable reminder exhaustion deadline; no owner question is invented.
	FollowUpAt       time.Time                               `json:"follow_up_at,omitempty"`
	WatchStopped     bool                                    `json:"watch_stopped,omitempty"`
	WatchObservation *assistantwire.TodoWaitWatchObservation `json:"watch_observation,omitempty"`
	Reason           string                                  `json:"reason"`
	Until            time.Time                               `json:"until"`
	WaitingOn        string                                  `json:"waiting_on"`
	Evidence         *ParkEvidence                           `json:"evidence,omitempty"`
	Handoff          *assistantwire.TodoHandoffRef           `json:"handoff,omitempty"`
	TargetTodo       *BlockerTodo                            `json:"-"`
}

// BlockerTodo is the manager's display snapshot of a prerequisite. Status is absent when the target is unavailable.
type BlockerTodo struct {
	ID     wireids.TodoID
	Title  string
	Status assistantwire.TodoBlockerTargetStatus
}

// ParkEvidence carries the fields of parked evidence the projection reads (owner-request link, shared-blocker root cause, and waiting details).
type ParkEvidence struct {
	Watch         *assistantwire.TodoWaitWatch   `json:"watch,omitempty"`
	Kind          string                         `json:"kind,omitempty"`
	Target        string                         `json:"target,omitempty"`
	URL           string                         `json:"url,omitempty"`
	Wake          string                         `json:"wake,omitempty"`
	InteractionID string                         `json:"interaction_id,omitempty"`
	Contact       *assistantwire.TodoWaitContact `json:"contact,omitempty"`
}

// Review is one review of the ledger: when, its verdict, its note (a cancellation's why), and a needs_user review's
// question and recommended option.
type Review struct {
	At        time.Time `json:"at"`
	Verdict   string    `json:"verdict"`
	By        string    `json:"by,omitempty"`
	Note      string    `json:"note,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Recommend string    `json:"recommend,omitempty"`
}

// Progress is the moment of the task's Agent's latest report and its kind (progress, question, blocked, done).
type Progress struct {
	Kind string    `json:"kind,omitempty"`
	At   time.Time `json:"at"`
}

// Delivery is how far the finished work went out (live: deployed) and when that was judged.
type Delivery struct {
	State string    `json:"state"`
	At    time.Time `json:"at"`
	Owner bool      `json:"owner,omitempty"` // an open delivery hold asks the owner to release it
	Gate  string    `json:"gate,omitempty"`
}

// PRStatus is an observation of one of the task's PRs.
type PRStatus struct {
	URL       string    `json:"url"`
	Title     string    `json:"title,omitempty"`
	State     string    `json:"state"`
	Draft     bool      `json:"draft"`
	Review    string    `json:"review,omitempty"`
	Checks    string    `json:"checks,omitempty"`
	Conflicts bool      `json:"conflicts,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// Values the rules compare, as the manager writes them.
const (
	kindConcern = "concern"

	doneByCancelled = "cancelled" // the stored value; the list sends review, with the ledger cancelled
	doneByReview    = "review"
	doneByReported  = "reported"

	reviewPending   = "pending_review"
	reviewAccepted  = "accepted"
	reviewUserCheck = "user_check"
	reviewNeedsUser = "needs_user"
	reviewCancelled = "cancelled"
	reviewParked    = "parked"

	parkSomeoneElse   = "someone_else"
	parkExternalEvent = "external_event"
	parkDate          = "date"
	parkTodoHandoff   = "todo_handoff"

	parkEvidencePersonReply   = "person_reply"
	parkEvidenceMergeReview   = "merge_review"
	parkEvidenceExternalEvent = "external_event"
	parkEvidenceDate          = "date"

	outcomeDone   = "done"
	outcomeCannot = "cannot"
	outcomeDecide = "decide"

	// The manager's completion-check verdicts and report kinds read by the canonical placement.
	checkVerdictDone    = "done"
	checkVerdictWaiting = "waiting"
	checkVerdictUnsure  = "unsure"
	progressKindDone    = "done"
	// deliveryBlocked: the ask's recorded answer was refused before anything was typed (#25490).
	deliveryBlocked = "blocked"
	defaultTaken    = "taken"

	deliveryLive   = "live"
	deliveryMerged = "merged"
	prOpen         = "open"

	priorityHigh = "high"
	priorityLow  = "low"
)

// somedayNoDate is the someday_until of a to-do put off with no date: the hub stores Someday with no date as this
// moment, so "put off until" is one rule for both.
var somedayNoDate = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// closed: the to-do's lifecycle is closed. A failed start keeps done_at as stored but reads as open, unless its work
// is covered by a related active or finished to-do (6.2 invariant 1; #10226) or its supervisor cancelled it (#24264).
func (f *Facts) closed() bool {
	if f.Canonical != nil {
		return f.Canonical.Lifecycle == "closed" || f.Canonical.Lifecycle == "cancelled" || f.Canonical.Lifecycle == "delivered" ||
			f.Canonical.ExecutionState == "start_failed" && (f.Superseded || f.cancelledStart())
	}
	return f.DoneAt != nil && (f.StartError == "" || f.Superseded || f.cancelledStart())
}

// CancelledFailedStart says whether a start that failed (a start_error and done_at, no done_by) was cancelled by its
// supervisor after it failed: the ledger's last review is that cancellation, at or after the failure. Since #5322 such
// a review closes the start as cancelled; one written before left the row failed, and it reads cancelled all the same,
// with no backfill (#24264). A cancellation older than the failure belongs to an earlier round of a reopened task.
// The manager's Todo.Cancelled reads the same rows the same way.
func CancelledFailedStart(startError, doneBy string, doneAt *time.Time, lastVerdict string, lastAt time.Time) bool {
	return startError != "" && doneBy == "" && doneAt != nil && lastVerdict == reviewCancelled && !lastAt.Before(*doneAt)
}

// cancelledStart: CancelledFailedStart for f, whose ledger says cancelled.
func (f *Facts) cancelledStart() bool {
	v := f.Supervision
	if v == nil || v.State != reviewCancelled || len(v.Reviews) == 0 {
		return false
	}
	last := v.Reviews[len(v.Reviews)-1]
	return CancelledFailedStart(f.StartError, f.DoneBy, f.DoneAt, last.Verdict, last.At)
}

// outsideDecisionRow has its own answer home: part_of associates it with
// existing work, but does not make the request a step of that work (#8235).
func outsideDecisionRow(f Facts) bool { return strings.HasPrefix(f.ID, "todo_od_") }

// relatedFacts keeps the caller's list read-only. A row gets a private copy on
// its first change, shared by the park, supersession and step passes.
type relatedFacts struct {
	list    []Facts
	changed map[int]*Facts
}

func (r relatedFacts) at(i int) *Facts {
	if f := r.changed[i]; f != nil {
		return f
	}
	return &r.list[i]
}

func (r *relatedFacts) edit(i int) *Facts {
	if f := r.changed[i]; f != nil {
		return f
	}
	if r.changed == nil {
		r.changed = make(map[int]*Facts)
	}
	f := r.list[i]
	r.changed[i] = &f
	return &f
}

// maxNestedSteps bounds both the indexed read and the canonical step rollup.
const maxNestedSteps = 8

func relateAt(list []Facts, now time.Time) relatedFacts {
	rows := relatedFacts{list: list}
	superseded := SupersededTargetsAt(list, now)
	hasPark, checkSuperseded := false, len(superseded) != 0
	steps := map[string][]int{}
	for i := range list {
		f := &list[i]
		hasPark = hasPark || parkEvidenceInteractionID(f) != ""
		checkSuperseded = checkSuperseded || f.Superseded
		if f.PartOf != "" && f.PartOf != f.ID && !outsideDecisionRow(*f) {
			steps[f.PartOf] = append(steps[f.PartOf], i)
		}
	}
	// A step must inherit the same routed card and replacement as its own row.
	if hasPark {
		rows.routeLinkedInteractions()
	}
	if checkSuperseded {
		rows.applySuperseded(superseded)
	}
	if len(steps) != 0 {
		rows.attachSteps(steps)
	}
	return rows
}

func (r *relatedFacts) applySuperseded(targets map[string][2]string) {
	for i := range r.list {
		f := r.at(i)
		if f.HasPriorAgentRound() {
			if f.Superseded || f.SupersededBy != "" || f.SupersededByTitle != "" {
				row := r.edit(i)
				row.Superseded = false
				row.SupersededBy, row.SupersededByTitle = "", ""
			}
			continue
		}
		if target, ok := targets[f.ID]; ok && (!f.Superseded || f.SupersededBy == "") {
			row := r.edit(i)
			row.Superseded = true
			if row.SupersededBy == "" {
				row.SupersededBy, row.SupersededByTitle = target[0], target[1]
			}
		}
	}
}

// Sort the indices once, then copy only the steps actually attached to a parent.
// Only canonical steps carry their own steps (#27083). Rebuild them for each
// path so a cycle, depth limit or pre-existing Steps slice cannot leak across roots.
func (r *relatedFacts) attachSteps(steps map[string][]int) {
	for _, indices := range steps {
		slices.SortStableFunc(indices, func(i, j int) int {
			a, b := &r.list[i], &r.list[j]
			return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
		})
	}
	path := map[string]bool{}
	var stepsOf func(string, int) []Facts
	stepsOf = func(id string, depth int) []Facts {
		indices := steps[id]
		if len(indices) == 0 {
			return nil
		}
		out := make([]Facts, len(indices))
		path[id] = true
		for i, index := range indices {
			out[i] = *r.at(index)
			s := &out[i]
			s.Steps = nil
			if s.Canonical != nil && depth < maxNestedSteps && !path[s.ID] {
				s.Steps = stepsOf(s.ID, depth+1)
			}
		}
		delete(path, id)
		return out
	}
	for i := range r.list {
		if own := stepsOf(r.list[i].ID, 1); own != nil {
			r.edit(i).Steps = own
		}
	}
}

// ---- related to-dos (ported from the legacy triage's related rows, which the view keeps only for superseded) ----

var (
	relatedIssueRef  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`#(\d{2,7})\b`) })
	relatedTitleDrop = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[\s\p{Z}\p{P}\p{S}]+`) })
)

// normalizeRelatedTitle lowercases title and drops whitespace, separators, punctuation, and symbols
// (equivalent to [\s\p{Z}\p{P}\p{S}]+ removal). Pure ASCII titles run on a fast byte loop without regex overhead.
func normalizeRelatedTitle(title string) string {
	for i := 0; i < len(title); i++ {
		if title[i] >= utf8.RuneSelf {
			return relatedTitleDrop().ReplaceAllString(strings.ToLower(title), "")
		}
	}
	var b strings.Builder
	b.Grow(len(title))
	for i := 0; i < len(title); i++ {
		c := title[i]
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteByte(c)
		}
	}
	return b.String()
}

// WorkIdentityKeys are the keys that identify the same piece of work across plans: the same PR, the same issue number
// in the title, or the same normalized title (six characters or more). Unlike RelatedKeys, this omits plan_id so an
// active sibling in a multi-task plan never masks an unrelated failed task in the same plan.
func WorkIdentityKeys(f Facts) []string {
	var keys []string
	if pr := normalizePRURL(f.PRURL); pr != "" {
		keys = append(keys, "pr:"+pr)
	}
	if strings.IndexByte(f.Title, '#') >= 0 {
		if m := relatedIssueRef().FindStringSubmatch(f.Title); m != nil {
			keys = append(keys, "issue:"+m[1])
		}
	}
	if title := normalizeRelatedTitle(f.Title); utf8.RuneCountInString(title) >= 6 {
		keys = append(keys, "title:"+title)
	}
	return keys
}

// RelatedKeys are the keys that make two to-dos the same piece of work in the legacy view: the same PR, the same issue number in the
// title, the same title without case, spaces and punctuation (six characters or more), the same plan
// (docs/assistant/todo-status-sop.md "Related to-dos").
func RelatedKeys(f Facts) []string {
	keys := WorkIdentityKeys(f)
	if f.PlanID != "" {
		keys = append(keys, "plan:"+f.PlanID)
	}
	return keys
}

func cancelledFacts(f Facts) bool {
	return f.CancelledAt != nil || f.DoneBy == doneByCancelled ||
		f.DoneBy == doneByReview && f.Supervision != nil && f.Supervision.State == reviewCancelled ||
		f.Canonical != nil && f.Canonical.Lifecycle == "cancelled"
}

// HasPriorAgentRound reports whether the task already ran a prior non-dismissed
// agent round (not itself a failed start), so a subsequent start_error reflects
// a follow-up/retry failure rather than the task never starting (#39513).
func (f *Facts) HasPriorAgentRound() bool {
	if f == nil {
		return false
	}
	for _, a := range f.Agents {
		if a.SessionID == "" || a.DismissedAt != nil || a.StartError != "" {
			continue
		}
		failed := false
		for i := range f.Sessions {
			if s := &f.Sessions[i]; s.MachineID == a.MachineID && s.SessionID == a.SessionID {
				if s.StartError != "" || s.Starting {
					failed = true
				}
				break
			}
		}
		if !failed {
			return true
		}
	}
	return false
}

func isFailedStart(f Facts) bool {
	if f.HasPriorAgentRound() {
		return false
	}
	if f.Canonical != nil {
		return f.Canonical.ExecutionState == "start_failed"
	}
	return f.StartError != ""
}

// MapAgents maps a caller's agent slice onto projection.Agent values while preserving nil vs non-nil slices.
func MapAgents[T any](items []T, fn func(T) Agent) []Agent {
	if items == nil {
		return nil
	}
	out := make([]Agent, len(items))
	for i, item := range items {
		out[i] = fn(item)
	}
	return out
}

// WithSessions populates Sessions from look for linked non-dismissed agents and returns f.
func (f *Facts) WithSessions(includeReleased bool, look func(machine, session string) (proto.Session, bool)) *Facts {
	if look != nil {
		for _, a := range f.Agents {
			if a.DismissedAt != nil || a.ReleasedAt != nil && !includeReleased {
				continue
			}
			if c, ok := look(a.MachineID, a.SessionID); ok {
				c.MachineID = a.MachineID
				f.Sessions = append(f.Sessions, c)
			}
		}
	}
	return f
}

func isFinishedReplacement(f Facts) bool {
	if cancelledFacts(f) || isFailedStart(f) {
		return false
	}
	if f.Canonical != nil {
		return f.Canonical.Lifecycle == "closed" || f.Canonical.Lifecycle == "delivered"
	}
	return f.DoneAt != nil && f.StartError == ""
}

func isSomedayFacts(f Facts, now time.Time) bool {
	if f.Canonical != nil {
		return f.Canonical.Lifecycle == "someday"
	}
	return f.SomedayUntil != nil && (now.IsZero() || now.Before(*f.SomedayUntil))
}

func isOpenReplacement(f Facts, now time.Time) bool {
	if cancelledFacts(f) || isFailedStart(f) || f.Kind == kindConcern || isSomedayFacts(f, now) {
		return false
	}
	if f.Canonical != nil {
		return f.Canonical.Lifecycle == "open"
	}
	return f.DoneAt == nil || f.StartError != ""
}

func betterSuperseding(a, b Facts) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	aDone, bDone := isFinishedReplacement(a), isFinishedReplacement(b)
	if aDone != bDone {
		return aDone
	}
	return a.ID < b.ID
}

// Superseded are the failed starts of list whose work is covered by a related active or finished to-do
// (SupersededTargets). A caller that works out the views of a part of a list sets Superseded (and optional target
// metadata) from the whole list's, so they read as the whole list's views do.
func Superseded(list []Facts) map[string]bool { return SupersededAt(list, time.Time{}) }

// SupersededAt is Superseded evaluated at now so legacy someday_until deferrals expire consistently with canonical views.
func SupersededAt(list []Facts, now time.Time) map[string]bool {
	targets := SupersededTargetsAt(list, now)
	out := make(map[string]bool, len(targets))
	for id := range targets {
		out[id] = true
	}
	return out
}

// SupersededTargets maps each superseded failed start's ID to its covering to-do's [id, title].
// A failed start is superseded when:
//  1. a related non-cancelled, non-failed-start, non-someday to-do (active/open or finished, never an open concern)
//     matches on work identity (PR URL, issue number, or normalized title, chaining across work-identity keys only so
//     unrelated siblings in a multi-task plan are never masked), or
//  2. a closed, non-cancelled, non-failed-start to-do matches on RelatedKeys (including plan_id) in the closed side.
func SupersededTargets(list []Facts) map[string][2]string {
	return SupersededTargetsAt(list, time.Time{})
}

// SupersededWithSessionsAt attaches sessions from the first non-nil lookup before evaluating SupersededAt.
func SupersededWithSessionsAt(list []Facts, now time.Time, look ...func(machine, session string) (proto.Session, bool)) map[string]bool {
	targets := SupersededTargetsWithSessionsAt(list, now, look...)
	out := make(map[string]bool, len(targets))
	for id := range targets {
		out[id] = true
	}
	return out
}

// SupersededTargetsWithSessionsAt attaches sessions from the first non-nil lookup before evaluating SupersededTargetsAt.
func SupersededTargetsWithSessionsAt(list []Facts, now time.Time, look ...func(machine, session string) (proto.Session, bool)) map[string][2]string {
	if len(look) > 0 && look[0] != nil {
		for i := range list {
			list[i].WithSessions(true, look[0])
		}
	}
	return SupersededTargetsAt(list, now)
}

// SupersededTargetsAt is SupersededTargets evaluated at now for legacy someday_until expiry.
func SupersededTargetsAt(list []Facts, now time.Time) map[string][2]string {
	hasFailed := false
	for i := range list {
		if isFailedStart(list[i]) && !cancelledFacts(list[i]) {
			hasFailed = true
			break
		}
	}
	if !hasFailed {
		return map[string][2]string{}
	}
	workKeys := make([][]string, len(list))
	workKeysKnown := make([]bool, len(list))
	getWorkKeys := func(i int) []string {
		if !workKeysKnown[i] {
			workKeys[i] = WorkIdentityKeys(list[i])
			workKeysKnown[i] = true
		}
		return workKeys[i]
	}
	union := func(includePlan bool, include func(Facts) bool) func(string) string {
		parent := make(map[string]string, len(list))
		for _, f := range list {
			parent[f.ID] = f.ID
		}
		var find func(string) string
		find = func(id string) string {
			r := id
			for parent[r] != r {
				r = parent[r]
			}
			parent[id] = r
			return r
		}
		owner := make(map[string]string, len(list))
		for i, f := range list {
			if !include(f) {
				continue
			}
			for _, k := range getWorkKeys(i) {
				if other, ok := owner[k]; ok {
					parent[find(f.ID)] = find(other)
				} else {
					owner[k] = f.ID
				}
			}
			if includePlan && f.PlanID != "" {
				k := "plan:" + f.PlanID
				if other, ok := owner[k]; ok {
					parent[find(f.ID)] = find(other)
				} else {
					owner[k] = f.ID
				}
			}
		}
		return find
	}
	bestByRoot := func(find func(string) string, qualifies func(Facts) bool) map[string]Facts {
		best := map[string]Facts{}
		for _, f := range list {
			if !qualifies(f) {
				continue
			}
			root := find(f.ID)
			if prev, ok := best[root]; !ok || betterSuperseding(f, prev) {
				best[root] = f
			}
		}
		return best
	}

	// Pass 1: work-identity keys across open and finished replacements (omits plan_id and non-failed someday rows).
	findWork := union(false, func(f Facts) bool {
		return !cancelledFacts(f) && !(!isFinishedReplacement(f) && f.Kind == kindConcern) &&
			(isFailedStart(f) || !isSomedayFacts(f, now))
	})
	workCover := bestByRoot(findWork, func(f Facts) bool {
		return isOpenReplacement(f, now) || isFinishedReplacement(f)
	})

	// Pass 2: closed-side RelatedKeys (including plan_id) against finished replacements.
	findClosed := union(true, func(f Facts) bool {
		return !cancelledFacts(f) && (isFailedStart(f) && f.DoneAt != nil || isFinishedReplacement(f))
	})
	closedCover := bestByRoot(findClosed, isFinishedReplacement)

	out := map[string][2]string{}
	for _, f := range list {
		if !isFailedStart(f) || cancelledFacts(f) {
			continue
		}
		if cover, ok := workCover[findWork(f.ID)]; ok {
			out[f.ID] = [2]string{cover.ID, cover.Title}
			continue
		}
		if f.DoneAt != nil {
			if cover, ok := closedCover[findClosed(f.ID)]; ok {
				out[f.ID] = [2]string{cover.ID, cover.Title}
			}
		}
	}
	return out
}
