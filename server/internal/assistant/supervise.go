package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Supervised tasks (#3124, docs/assistant/unified-entry.md"Supervision"). A task the main conversation hands out (task_plan, or an
// agent_start that became a quiet task) has the main conversation as its supervisor: the task keeps a ledger (what
// done means, how long it should take, where its review stands) and the hub watches it without a model call. What
// needs the supervisor — the work looks finished and waits for review, an agent stopped short of it, waits for an
// answer too long, makes no progress, was cut off or did not start — becomes a signal; the signals of all tasks go to
// the main conversation as one supervision message (the quiet tasks' notices are among them), at most every few minutes, and
// the turn it starts is not pushed unless the assistant pushes (notify_user). The assistant answers with task_review:
// accepted closes the todo unless personal verification is pending (user_check); its agents close later, tasks_close.go.
// rework sends the gaps back to the agent (at
// most maxReworkRounds times), needs_user waits for the user, parked waits for something else until a time
// (parked.go), cancelled ends it.
//
// A supervised todo is never closed by the hub's judge (done.go): a finished stretch of work waits for review instead.
const (
	reviewClosing   = "timeout_closing"
	reviewTimedOut  = "timed_out"
	reviewPending   = "pending_review"
	reviewUserCheck = "user_check"
	reviewAccepted  = "accepted"
	reviewRework    = "rework"
	reviewNeedsUser = "needs_user"
	reviewCancelled = "cancelled"
)

// maxReworkRounds is the default strict circuit breaker for consecutive stalled/low-ROI rework rounds
// (repeated_error, low_roi_edge, or legacy unspecified rework) when assistant.max_rework_rounds is unset.
const maxReworkRounds = 2

// maxTotalReworkRounds is the overall safety valve across all rework kinds (including external_input
// and substantive_new) to prevent runaway supervision loops.
const maxTotalReworkRounds = 10

// Optional rework_kind values on task_review(verdict="rework").
const (
	reworkExternalInput  = "external_input"
	reworkSubstantiveNew = "substantive_new"
	reworkRepeatedError  = "repeated_error"
	reworkLowROIEdge     = "low_roi_edge"
)

// Supervision is a supervised task's ledger, as the apps get it on the todo (supervision).
type Supervision struct {
	transferID        string                   // private identity of the last explicit handoff
	AcceptanceRecheck *acceptanceRecheckStatus `json:"acceptance_recheck,omitempty"`
	Supervisor        string                   `json:"supervisor"`                  // the conversation currently supervising it
	SupervisorSource  string                   `json:"supervisor_source,omitempty"` // "plan" for a planned leader assignment; "explicit" after a move
	DoneWhen          []string                 `json:"done_when"`
	Criteria          []db.TodoCriterion       `json:"criteria"`
	ExpectMinutes     int                      `json:"expect_minutes,omitempty"`
	State             string                   `json:"state"` // "" going on, or one of review*
	// Parked: what a parked task waits for (parked.go); nil unless State is parked. Read off its latest review each time
	// the ledger is copied, not kept on its own.
	Parked              *Parked      `json:"parked,omitempty"`
	Round               int          `json:"round"`                           // total reworks so far
	StalledReworkRounds int          `json:"stalled_rework_rounds,omitempty"` // consecutive stalled/low-ROI reworks
	Reviews             []TaskReview `json:"reviews"`
	// AutoReview is the latest independent review of its change (supervise_autoreview.go, #2173); nil when none ran.
	AutoReview *AutoReview `json:"auto_review,omitempty"`
	// AutoReviewRunning is a wire-only projection derived from AutoReview.State == "running" (never persisted separately).
	AutoReviewRunning bool `json:"auto_review_running,omitempty"`
	// Waits: the done judge found the latest stretch of work stopped on a decision only the owner can make (verdict
	// needs_user, #1277). While it holds, task_review accepted is refused: closing the task would lose the decision.
	// Its agent working again, or any review, clears it. nil when the last judgment said otherwise.
	Waits *OwnerWait `json:"waits,omitempty"`
	// PendingSince: when the task entered pending_review (updateSupervision keeps it: set on the way in, kept while the
	// review waits, gone on the way out). The apps list a review younger than an hour with the tasks in progress, as
	// its supervisor's to do, and an older one under Needs you (docs/assistant/unified-entry.md "Needs you and In
	// progress"). nil in every other state, and for a task that waited for review before the hub kept the time.
	PendingSince *time.Time `json:"pending_since,omitempty"`
	// FollowedUpAt records a successful supervisor review or Agent send, not an automatic judgment or progress report.
	FollowedUpAt *time.Time `json:"followed_up_at,omitempty"`
	// CardlessToldAt: when the watch handed this pending_review round back to its supervisor because it waits on the
	// owner with no card they can answer (supervise_cardless.go); one hand-back per review round, nil outside
	// pending_review and on every new review round.
	CardlessToldAt *time.Time `json:"cardless_told_at,omitempty"`
	ResumedAt      *time.Time `json:"resumed_at,omitempty"`
	// QuietUntil/QuietSince are the bounded Agent-declared quiet window and its cumulative anchor.
	QuietUntil *time.Time `json:"quiet_until,omitempty"`
	QuietSince *time.Time `json:"quiet_since,omitempty"`
	UpdatedAt  time.Time  `json:"updated_at"`
	// Progress: what its agent last reported to the supervisor (report_to_supervisor, agent_control.go). A live
	// reading kept in memory only (the next report brings it back after a restart), and apart from UpdatedAt, which
	// names the review a task waits for.
	Progress      *TaskProgress          `json:"progress,omitempty"`
	Investigation *investigationFindings `json:"investigation_findings,omitempty"`
	// OwnerWork keeps the latest authenticated owner instruction and Persona assignment per linked Agent session.
	// The instruction excerpts stay private to the ledger.
	OwnerWork []ownerSessionWork `json:"-"`
	// Transient validated bytes for this process's next ledger write; never marshaled. row()
	// attaches them only while the latest review is still the one they were prepared for.
	decisionAskKey string
	decisionImages []db.DecisionImageInput
	hasDoneWhen    bool
}

// assigned records a current ownership decision, rather than a pre-policy legacy ledger.
func (v *Supervision) assigned() bool {
	return v != nil && v.Supervisor != "" && v.SupervisorSource != ""
}

// TaskProgress is a supervised task's agent's latest report: its kind, the step it is on of how many (0: not said),
// what it said in a line, and when. Line and Detail are for the apps only (#3181): no prompt, supervision message,
// briefing, card or push reads them.
type TaskProgress struct {
	// Evidence retains explicit report artifacts for wait-progress comparison, never report timestamps.
	Evidence []string `json:"evidence,omitempty"`
	Kind     string   `json:"kind"`
	Step     int      `json:"step,omitempty"`
	Steps    int      `json:"steps,omitempty"`
	Text     string   `json:"text"`
	// Line: the report paraphrased in one sentence in the user's language (report_line.go), for the Progress row; ""
	// until the model wrote it, and for good when there is no model or it failed (the apps show Text).
	Line string `json:"line,omitempty"`
	// Detail: the report as the agent wrote it (Markdown, at most 2000 characters), for the task's details; "" when it
	// is Text (one line of at most 200 characters).
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
	// machine and session name the Agent that sent this report (in memory only, never on the wire), so a done report
	// only settles left-over shells of the Agent that wrote it (#16418).
	machine string
	session string
}

// TaskReview is one review: the assistant's verdict, with each criterion's evidence or gap.
type TaskReview struct {
	DecisionKey string `json:"decision_key,omitempty"`
	// WaitReading persists progress across Agent turns and manager restarts.
	WaitReading         *parkWaitReading `json:"wait_reading,omitempty"`
	At                  time.Time        `json:"at"`
	Verdict             string           `json:"verdict"`
	By                  string           `json:"by,omitempty"`                    // "reviewer": the independent reviewer's rework (#2173); "judge": the done judge's own acceptance (#3128); "" the supervisor's
	Round               int              `json:"round,omitempty"`                 // the total rework round it started (rework)
	ReworkKind          string           `json:"rework_kind,omitempty"`           // external_input, substantive_new, repeated_error, low_roi_edge (rework)
	QualityDefect       bool             `json:"quality_defect,omitempty"`        // substantive_new attributed to an in-scope defect
	StalledReworkRounds int              `json:"stalled_rework_rounds,omitempty"` // consecutive stalled/low-ROI rework rounds after this rework
	Checks              []ReviewCheck    `json:"checks,omitempty"`
	Note                string           `json:"note,omitempty"`
	// UserCheck: an accepted review that still wants the owner to look themselves (task_review user_check): its
	// "Please verify" waits for them instead of being passed by the supervisor (acceptance_supervisor.go, #3240).
	UserCheck            bool                                `json:"user_check,omitempty"`
	Links                []visualLink                        `json:"links,omitempty"`
	Link                 string                              `json:"link,omitempty"` // Deliverable named by the supervisor for owner verification.
	Cannot               bool                                `json:"cannot,omitempty"`
	VerifiedDelivery     *reviewDelivery                     `json:"verified_delivery,omitempty"`
	DeliveryRecheck      *deliveryRecheck                    `json:"delivery_recheck,omitempty"`
	DeliveryVerification *assistantwire.DeliveryVerification `json:"delivery_verification,omitempty"`
	// UnconfirmedOwnerInstructions records the number of linked sessions with an owner instruction outside the last assignment.
	UnconfirmedOwnerInstructions int `json:"unconfirmed_owner_instructions,omitempty"`
	// DeferredScope, FollowUpTodoID, and FollowUpMode record what an accepted review handed back or disposed of separately.
	DeferredScope  string `json:"deferred_scope,omitempty"`
	FollowUpTodoID string `json:"follow_up_todo_id,omitempty"`
	FollowUpMode   string `json:"follow_up_mode,omitempty"`
	// AutoReviewDisposition records the explicit structured disposition that let an accepted review pass an
	// active running/blocking/failed independent auto-review gate.
	AutoReviewDisposition *assistantwire.AutoReviewDisposition `json:"auto_review_disposition,omitempty"`
	// A needs_user review's decision (#3804, decision.go): why only the owner can decide, what is to be decided, the
	// option recommended, the options (the recommended first) and what waiting costs.
	WhyOwner       string                     `json:"why_owner,omitempty"`
	Headline       string                     `json:"headline,omitempty"`
	Reason         string                     `json:"reason,omitempty"`
	EvidenceDetail string                     `json:"evidence_detail,omitempty"`
	VisualEvidence *acceptance.VisualEvidence `json:"visual_evidence,omitempty"`
	Recommend      string                     `json:"recommend,omitempty"`
	Options        []DecisionOption           `json:"options,omitempty"`
	CostOfWaiting  string                     `json:"cost_of_waiting,omitempty"`
	CanWait        bool                       `json:"can_wait,omitempty"`
	// ParkDelay is the original park held on an internal-delay consent decision (#24561). It is nil for an ordinary
	// needs_user review. ConsumedAt is set when the owner answers; only an explicit "agree" appends the park below.
	ParkDelay *parkDelayState `json:"park_delay,omitempty"`
	// Deadline and Reversible: the needs_user decision's deadline and whether its recommendation can be undone, as the
	// supervisor's task_review said them (decision_deadline.go); absent when it gave none, and on reviews from before
	// they were kept.
	Deadline   *time.Time `json:"deadline,omitempty"`
	Reversible *bool      `json:"reversible,omitempty"`
	// A parked review's (parked.go): until when it waits, what kind of thing it waits on (Reason says what), how many
	// identical wait readings this one records (legacy: parks without a turn), and when parked_due was delivered.
	Until     time.Time `json:"until,omitzero"`
	WaitingOn string    `json:"waiting_on,omitempty"`
	Parks     int       `json:"parks,omitempty"`
	DueAt     time.Time `json:"due_at,omitzero"`
	// DueResends: how many times its parked_due was told again because no task_review followed the reminder.
	DueResends        int                       `json:"due_resends,omitempty"`
	DueDeliveredAt    time.Time                 `json:"due_delivered_at,omitzero"`
	WatchStopped      bool                      `json:"watch_stopped,omitempty"`
	WatchObservation  *parkWatchObservation     `json:"watch_observation,omitempty"`
	DeployObservation parkDeploymentObservation `json:"deploy_observation,omitzero"`
	// ParkEndedAt is recorded when this wait is replaced or resolved, so its time is excluded from stalled checks.
	ParkEndedAt time.Time `json:"park_ended_at,omitzero"`
	// ParkRestoredAt records the last unrelated turn that returned this review to waiting.
	ParkRestoredAt time.Time `json:"park_restored_at,omitzero"`
	// Evidence is absent on legacy parks. A new park records its external wait, inspected source receipt and
	// recording conversation here, in the existing Reviews JSON; it needs no new state store.
	Evidence *ParkEvidence `json:"evidence,omitempty"`
	// AgentWait is present only for a wait the executing Agent registered itself (wait_until).
	AgentWait *agentWaitState `json:"agent_wait,omitempty"`
	// Automatic keeps closeout admission and its unchanged-dependency streak in the existing review JSON.
	Automatic *automaticPark `json:"automatic,omitempty"`
	// Reply is the source receipt that ended this exact park, committed with the pending-review transition.
	Reply *connectorwire.LarkReplyObservation `json:"reply,omitempty"`
	// ExternalPR is this external-event park's observed object, independent of the task's PR associations.
	ExternalPR *externalPRObservation `json:"external_pr,omitempty"`
	// ExternalIssue is the last read of the GitHub issue this park's evidence names (park_issue_wake.go, #14050).
	ExternalIssue *externalIssueObservation `json:"external_issue,omitempty"`
	// Decided: the owner's decision (its id) that ended this park before its time (parkDecided, parked.go), and
	// DecidedTold: when a supervision message carried that to the supervisor.
	Decided     string    `json:"decided,omitempty"`
	DecidedTold time.Time `json:"decided_told,omitzero"`
	// RestateAt: when the hub handed this needs_user back to its supervisor because the owner could not answer it
	// (undecidable, or owner_cannot_answer): told once.
	RestateAt time.Time `json:"restate_at,omitzero"`
	// RecheckAt: when this decision went back to its supervisor to confirm stale facts. While it is the latest review,
	// the old round is neither shown nor answerable; a fresh needs_user review starts a new round (decision.go).
	RecheckAt time.Time `json:"recheck_at,omitzero"`
	// OwnerResponse: the fixed answer the owner gave its decision (decide_yourself, not_what_i_asked, explain_first)
	// and when; HoldReleased: after not_what_i_asked, the supervisor sent the task's agent on again.
	OwnerResponse   string    `json:"owner_response,omitempty"`
	OwnerResponseAt time.Time `json:"owner_response_at,omitzero"`
	HoldReleased    bool      `json:"hold_released,omitempty"`
	// Handoff is an internal wait recorded after session.send was acknowledged.
	Handoff *taskHandoff `json:"handoff,omitempty"`
	// SupersededReason records the supervisor's natural-language reason when this task_review superseded an earlier
	// pending needs_user decision without fabricating an owner selection (#13112).
	SupersededReason string `json:"superseded_reason,omitempty"`
	// OutwardPreviousState is the state before an automated outward-promise decision.
	OutwardPreviousState string `json:"outward_previous_state,omitempty"`
	// WithdrewNeedsUser: this accepted review is the supervisor taking back the needs_user it had raised
	// (task_review withdraw_needs_user): no owner answered it, and nothing was pushed or carded for it.
	WithdrewNeedsUser bool `json:"withdrew_needs_user,omitempty"`
}

// OwnerWait is a judgment that a supervised task's stretch of work (begun at Work) stopped on a decision its agent
// says is the owner's: when it was judged and the judge's reason. It goes to the supervisor, never straight to the
// owner (noteOwnerWait). PushPending and NotifiedAt are what earlier versions recorded of their own push to the owner;
// they are read and kept, never set. CardlessToldAt records this wait's own card-less hand-back independently of the
// pending_review round marker on Supervision. InteractionID names the exact pending ask_user card this wait is bound
// to; the answer to that card ends the wait.
type OwnerWait struct {
	Work           time.Time  `json:"work"`
	At             time.Time  `json:"at"`
	Reason         string     `json:"reason,omitempty"`
	PushPending    bool       `json:"push_pending,omitempty"`
	NotifiedAt     *time.Time `json:"notified_at,omitempty"`
	CardlessToldAt *time.Time `json:"cardless_told_at,omitempty"`
	InteractionID  string     `json:"interaction_id,omitempty"`
}
type ReviewCheck = assistantwire.ReviewCheck

// header retains ownership and the terminal verdict for the direction tree,
// cancellation and dependency checks. Do not retain the review backing array.
func (v *Supervision) header() *Supervision {
	if v == nil {
		return nil
	}
	out := &Supervision{transferID: v.transferID, Supervisor: v.Supervisor, SupervisorSource: v.SupervisorSource, State: v.State, Round: v.Round, UpdatedAt: v.UpdatedAt, ExpectMinutes: v.ExpectMinutes, hasDoneWhen: len(v.DoneWhen) > 0}
	if n := len(v.Reviews); n > 0 {
		r := v.Reviews[n-1]
		out.Reviews = []TaskReview{{At: r.At, Verdict: r.Verdict, By: r.By, UserCheck: r.UserCheck, Note: r.Note}}
	}
	return out
}

func (out *Supervision) setRecheck(v *Supervision) {
	out.AcceptanceRecheck = nil
	if p := pendingDeliveryRecheck(v); p != nil {
		out.AcceptanceRecheck = &acceptanceRecheckStatus{Reason: p.Reason, RequestedAt: p.At, Queued: p.QueuedAt != nil}
	}
}

func (p *TaskProgress) view() *TaskProgress {
	if p == nil || isCodexRouteProgress(p) {
		return nil
	}
	out := *p
	out.Evidence = slices.Clone(p.Evidence)
	return &out
}

// view borrows review history: use it on a ledger the caller owns (a fresh decode, a copyTodoLocked snapshot).
// Writers clone before editing and replace the ledger under the book lock; a book row leaves the lock through clone.
func (v *Supervision) view() *Supervision {
	if v == nil {
		return nil
	}
	out := *v
	out.decisionAskKey, out.decisionImages = "", nil
	out.setRecheck(v)
	if len(v.Criteria) == len(v.DoneWhen) {
		out.Criteria = slices.Clone(v.Criteria)
	} else {
		out.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	}
	if out.Criteria == nil {
		out.Criteria = []db.TodoCriterion{}
	}
	out.Progress = v.Progress.view()
	out.AutoReviewRunning = out.AutoReview != nil && out.AutoReview.State == autoRunning
	out.Parked = out.parked()
	if out.Reviews == nil {
		out.Reviews = []TaskReview{}
	}
	out.DoneWhen = append([]string{}, v.DoneWhen...)
	return &out
}

func (v *Supervision) clone() *Supervision {
	if v == nil {
		return nil
	}
	out := *v
	out.decisionAskKey, out.decisionImages = "", nil
	out.setRecheck(v)
	out.DoneWhen = slices.Clone(v.DoneWhen)
	out.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	out.Reviews = make([]TaskReview, len(v.Reviews))
	for i, r := range v.Reviews {
		out.Reviews[i] = r
		if r.WaitReading != nil {
			reading := *r.WaitReading
			reading.Criteria = slices.Clone(reading.Criteria)
			reading.Artifacts = slices.Clone(reading.Artifacts)
			out.Reviews[i].WaitReading = &reading
		}
		if r.ParkDelay != nil {
			delay := *r.ParkDelay
			delay.Evidence = r.ParkDelay.Evidence.clone()
			delay.ConsumedAt = ownCopy(r.ParkDelay.ConsumedAt)
			out.Reviews[i].ParkDelay = &delay
		}
		if r.WatchObservation != nil {
			o := *r.WatchObservation
			o.Failure = ownCopy(o.Failure)
			out.Reviews[i].WatchObservation = &o
		}
		out.Reviews[i].Handoff = ownCopy(r.Handoff)
		out.Reviews[i].Checks = slices.Clone(r.Checks)
		for j := range out.Reviews[i].Checks {
			out.Reviews[i].Checks[j].Artifacts = slices.Clone(r.Checks[j].Artifacts)
		}
		out.Reviews[i].Options = slices.Clone(r.Options)
		out.Reviews[i].VisualEvidence = r.VisualEvidence.Clone()
		out.Reviews[i].Evidence = r.Evidence.clone()
		out.Reviews[i].AgentWait = r.AgentWait.clone()
		out.Reviews[i].Automatic = ownCopy(r.Automatic)
		out.Reviews[i].Reply = ownCopy(r.Reply)
		out.Reviews[i].ExternalPR = ownCopy(r.ExternalPR)
	}
	if out.DoneWhen == nil {
		out.DoneWhen = []string{}
	}
	out.Progress = v.Progress.view()
	out.OwnerWork = make([]ownerSessionWork, len(v.OwnerWork))
	for i, w := range v.OwnerWork {
		out.OwnerWork[i] = w
		out.OwnerWork[i].Instruction = ownCopy(w.Instruction)
	}
	if v.AutoReview != nil {
		a := *v.AutoReview
		a.OtherRepos = slices.Clone(v.AutoReview.OtherRepos)
		out.AutoReview = &a
	}
	out.AutoReviewRunning = out.AutoReview != nil && out.AutoReview.State == autoRunning
	if v.Waits != nil {
		w := *v.Waits
		w.NotifiedAt = taskapp.CloneTime(v.Waits.NotifiedAt)
		w.CardlessToldAt = taskapp.CloneTime(v.Waits.CardlessToldAt)
		out.Waits = &w
	}
	out.PendingSince = taskapp.CloneTime(v.PendingSince)
	out.FollowedUpAt = taskapp.CloneTime(v.FollowedUpAt)
	out.CardlessToldAt = taskapp.CloneTime(v.CardlessToldAt)
	out.ResumedAt = taskapp.CloneTime(v.ResumedAt)
	out.QuietUntil = taskapp.CloneTime(v.QuietUntil)
	out.QuietSince = taskapp.CloneTime(v.QuietSince)
	out.Investigation = v.Investigation.clone()
	out.Parked = out.parked()
	return &out
}

// state is the review state that holds now: an accepted or cancelled task the user reopened goes on again, and a
// parked one that was closed is no longer parked.
func (v *Supervision) state(t Todo) string {
	if v == nil {
		return ""
	}
	return taskapp.SupervisionEffectiveState(v.State, t.DoneAt != nil, v.parking() != nil)
}

// reviewerReworkRounds counts reviewer-triggered blocking rework rounds in the current task cycle (stopping at a
// prior non-user-check acceptance, cancellation, or reopen timestamp). Never reset by substantive_new and independent
// of assistant.max_rework_rounds so the hard 2-round automatic rework cap cannot be bypassed.
func (v *Supervision) reviewerReworkRounds(reopenedAt *time.Time) int {
	if v == nil {
		return 0
	}
	return taskapp.ReviewerReworkRounds(reopenedAt, len(v.Reviews), func(i int) (time.Time, string, string, bool) {
		r := v.Reviews[i]
		return r.At, r.Verdict, r.By, r.UserCheck
	})
}

// resetReopenedUserCheck mirrors the store's reopen and also reads rows written before the ledger reset was atomic.
// A review written after the reopen starts a fresh check.
func (t *Todo) resetReopenedUserCheck(resetAt time.Time) {
	v := t.Supervision
	if t.DoneAt != nil || t.ReopenedAt == nil || v == nil || v.State != reviewUserCheck {
		return
	}
	reviewedAt := v.UpdatedAt
	if userCheckAsked(*t) {
		reviewedAt = v.Reviews[len(v.Reviews)-1].At
	}
	if reviewedAt.Before(*t.ReopenedAt) {
		t.Supervision = v.clone()
		t.Supervision.State = ""
		t.Supervision.PendingSince = nil
		t.Supervision.UpdatedAt = maxTime(v.UpdatedAt, resetAt)
	}
}

// activeTimeSince discounts owner-wait intervals; the interval classification is ownerwait.Interval, and the
// overlap arithmetic stays in taskapp.ActiveTimeOutsideParks.
func (v *Supervision) activeTimeSince(since, now time.Time) time.Duration {
	return taskapp.ActiveTimeOutsideParks(since, now, len(v.Reviews), func(i int) (time.Time, time.Time) {
		r := v.Reviews[i]
		next, hasNext := time.Time{}, i+1 < len(v.Reviews)
		if hasNext {
			next = v.Reviews[i+1].At
		}
		return ownerwait.Interval(r.Verdict, r.UserCheck, r.At, r.ParkEndedAt, next, hasNext, v.State, v.UpdatedAt, now)
	})
}
func (s *Service) registerAskUserOwnerWait(ctx context.Context, id, ixID, reason string) {
	if id == "" || ixID == "" {
		return
	}
	now := time.Now().UTC()
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		work, ok := ownerwait.RegisterDecision(v.Waits != nil, v.State, v.UpdatedAt, now, ixID)
		if !ok {
			return false
		}
		v.Waits = &OwnerWait{Work: work, At: now, Reason: ownerwait.ClipReason(reason), InteractionID: ixID}
		return true
	}); err != nil {
		s.logf("task %s: register ask_user owner wait %s: %v", id, ixID, err)
	}
}
func (s *Service) clearAskUserOwnerWait(ctx context.Context, ix proto.Interaction, r proto.Resolution) bool {
	id := string(ix.TodoID)
	if id == "" {
		return false
	}
	cleared := false
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		bound := ""
		if v.Waits != nil {
			bound = v.Waits.InteractionID
		}
		if !ownerwait.MatchesAnswer(bound, ix, r) {
			return false
		}
		v.Waits, cleared = nil, true
		return true
	}); err != nil {
		s.logf("task %s: clear ask_user owner wait %s: %v", id, ix.ID, err)
		return false
	}
	return cleared
}
func (s *Service) bindExplicitAskTodo(ctx context.Context, machine, session, explicit string) (string, bool) {
	id := strings.TrimSpace(explicit)
	if id == "" || s.ensureTodosLoaded(ctx) != nil {
		return "", false
	}
	t, ok := s.todoNow(id)
	if !ok || t.DoneAt != nil || t.Cancelled() {
		return "", false
	}
	// A task may not yet have a supervision ledger row; canReviewLedger handles a nil ledger, and the active-agent
	// match below still binds the calling worker.
	if t.Supervision != nil && s.canReviewLedger(ctx, session, t, t.Supervision) {
		return id, true
	}
	for _, a := range t.Agents {
		if a.SessionID == session && a.MachineID == machine && a.active() {
			return id, true
		}
	}
	return "", false
}
func parkedDueReminder(r *TaskReview, key string) (int, bool) {
	if r == nil {
		return 0, false
	}
	return taskapp.ParkReminderReceipt(key, parkKey(r), !r.DueAt.IsZero(), r.DueResends)
}
func (s *Service) restoreParkAfterSideTurn(ctx context.Context, id string, work time.Time) {
	now := time.Now().UTC()
	absorb := false
	_, changed, err := s.updateSupervisionAt(ctx, id, now, func(v *Supervision) bool {
		if len(v.Reviews) == 0 {
			return false
		}
		r := &v.Reviews[len(v.Reviews)-1]
		blocked := r.Verdict != reviewParked || r.AgentWait != nil || r.Handoff != nil || r.Decided != "" || r.Reply != nil ||
			r.ExternalPR != nil && r.ExternalPR.wakes(r) || r.ExternalIssue != nil && r.ExternalIssue.State == "closed" ||
			r.DeployObservation.HasBuild() || r.WatchObservation != nil && r.WatchObservation.Hit ||
			r.Evidence != nil && r.Evidence.WakeOn != nil && r.Evidence.WakeOn.Woke != nil
		var restored bool
		restored, absorb = taskapp.RestoreParkAfterSideTurn(&v.State, r.Until, work, now, &r.ParkEndedAt, &r.ParkRestoredAt, blocked)
		if restored {
			v.ResumedAt = nil
		}
		return restored
	})
	if err != nil {
		s.logf("task %s: restore park after unrelated side turn: %v", id, err)
		return
	}
	if changed {
		s.logf("task %s: unrelated turn ended; restored the original park", id)
	}
	if absorb && s.storeTaskCheck(ctx, id, nil) {
		s.todosChanged(ctx)
	}
}

// supervisionDB is the ledgers' store (nil: they are kept in memory only) through the gate of task supervision's
// writes: a service stopped for good writes no ledger, whatever context its caller has (stopTasks).
func (s *Service) supervisionDB() roundbind.SupervisionStore {
	st, _ := s.store().(roundbind.SupervisionStore)
	return s.tasks.turns.judging.GatedSupervision(st)
}
func supervisionFromRow(r db.TodoSupervisionRow) *Supervision {
	if v := decodeSupervision(r); v != nil {
		return v
	}
	r.Reviews = nil
	return decodeSupervision(r)
}

func decodeSupervision(r db.TodoSupervisionRow) *Supervision {
	v := &Supervision{transferID: r.TransferIntentFor(r.Supervisor), Supervisor: r.Supervisor, SupervisorSource: r.SupervisorSource, DoneWhen: r.DoneWhen, Criteria: r.Criteria, ExpectMinutes: r.ExpectMinutes, State: r.State, Round: r.Round,
		PendingSince: r.PendingSince, CardlessToldAt: r.CardlessToldAt, FollowedUpAt: r.FollowedUpAt, ResumedAt: r.ResumedAt, QuietUntil: r.QuietUntil, QuietSince: r.QuietSince, UpdatedAt: r.UpdatedAt}
	if len(r.Reviews) != 0 && json.Unmarshal(r.Reviews, &v.Reviews) != nil {
		return nil
	}
	if len(r.OwnerWork) > 0 {
		_ = json.Unmarshal(r.OwnerWork, &v.OwnerWork)
	}
	v.StalledReworkRounds = v.stalledReworkRounds()
	if len(r.InvestigationFindings) != 0 {
		if json.Unmarshal(r.InvestigationFindings, &v.Investigation) != nil || v.Investigation == nil {
			v.Investigation = &investigationFindings{Stale: true}
		}
	}
	if len(r.AutoReview) > 0 {
		var a storedAutoReview
		if json.Unmarshal(r.AutoReview, &a) == nil {
			a.workerSessionID = a.WorkerSessionID
			v.AutoReview = &a.AutoReview
		}
	}
	if len(r.Waits) > 0 {
		var w OwnerWait
		if json.Unmarshal(r.Waits, &w) == nil {
			v.Waits = &w
		}
	}
	return v.view()
}
func (v *Supervision) stalledReworkRounds() int {
	if v == nil {
		return 0
	}
	return taskapp.StalledReworkRounds(v.Round, v.StalledReworkRounds, len(v.Reviews), func(i int) (string, bool, string, int, int) {
		r := v.Reviews[i]
		return r.Verdict, r.UserCheck, r.ReworkKind, r.Round, r.StalledReworkRounds
	})
}
func (v *Supervision) reworkBlockedForPolicy(kind string, modelLed bool) (blocked, safetyCap bool, count int) {
	return v.reworkBlockedWithLimit(kind, modelLed, maxReworkRounds)
}
func (v *Supervision) reworkBlockedWithLimit(kind string, modelLed bool, stalledCap int) (blocked, safetyCap bool, count int) {
	if v == nil {
		return false, false, 0
	}
	return taskapp.ReworkBlocked(v.Round, v.stalledReworkRounds(), effectiveMaxReworkRounds(stalledCap), kind, modelLed)
}
func (v *Supervision) applyReworkAccounting(kind string) (round, stalled int) {
	v.Round, v.StalledReworkRounds = taskapp.ApplyReworkAccounting(v.Round, v.stalledReworkRounds(), kind)
	return v.Round, v.StalledReworkRounds
}
func (v *Supervision) row(todoID string) db.TodoSupervisionRow {
	raw, err := json.Marshal(v.Reviews)
	if err != nil {
		raw = json.RawMessage{}
	}
	var auto json.RawMessage
	ownerWork, _ := json.Marshal(v.OwnerWork)
	if len(v.OwnerWork) == 0 {
		ownerWork = json.RawMessage("[]")
	}
	if v.AutoReview != nil {
		auto, _ = json.Marshal(storedAutoReview{AutoReview: *v.AutoReview, WorkerSessionID: v.AutoReview.workerSessionID})
	}
	waits, investigation := taskapp.MarshalOptionalJSON(v.Waits), taskapp.MarshalOptionalJSON(v.Investigation)
	row := db.TodoSupervisionRow{TodoID: todoID, InvestigationFindings: investigation, Supervisor: v.Supervisor, SupervisorSource: v.SupervisorSource, DoneWhen: v.DoneWhen, Criteria: v.Criteria, ExpectMinutes: v.ExpectMinutes,
		State: v.State, Round: v.Round, Reviews: raw, AutoReview: auto, Waits: waits, OwnerWork: ownerWork,
		PendingSince: v.PendingSince, CardlessToldAt: v.CardlessToldAt, FollowedUpAt: v.FollowedUpAt, ResumedAt: v.ResumedAt, QuietUntil: v.QuietUntil, QuietSince: v.QuietSince, UpdatedAt: v.UpdatedAt,
		StateGuard: db.TodoSupervisionGuard{PriorAt: &v.UpdatedAt}}
	if len(v.Reviews) > 0 && v.decisionAskKey != "" && v.Reviews[len(v.Reviews)-1].Verdict == reviewNeedsUser {
		row.DecisionAskKey, row.DecisionImages = v.decisionAskKey, v.decisionImages
	}
	return row.WithTransferIntent(v.transferID)
}
func cleanDoneWhen(list []string) []string { return taskapp.CleanDoneWhen(list) }

// superviseTodo makes todo id a supervised task of conversation supervisor. A persistence failure leaves its in-memory
// ledger untouched; callers that must not start untracked work check the returned error.
func (s *Service) superviseTodo(ctx context.Context, id, supervisor string, doneWhen []string, expect int, source ...string) error {
	_, err := s.superviseTodoGuarded(ctx, id, supervisor, doneWhen, expect, false, source...)
	return err
}
func (s *Service) superviseTodoGuarded(ctx context.Context, id, supervisor string, doneWhen []string, expect int, onlyIfNil bool, source ...string) (bool, error) {
	var guard func(Todo) bool
	if onlyIfNil {
		s.supervise.routingMu.Lock()
		defer s.supervise.routingMu.Unlock()
		guard = func(t Todo) bool { return t.Supervision == nil && t.DoneAt == nil && !t.Cancelled() }
	}
	change := func(v *Supervision) bool {
		if len(source) > 0 && !v.assigned() {
			v.SupervisorSource = source[0]
		}
		v.Supervisor, v.DoneWhen, v.ExpectMinutes = supervisor, cleanDoneWhen(doneWhen), max(0, min(expect, 24*60))
		return true
	}
	var guards []db.TodoSupervisionGuard
	if dir := tododir.SupervisorDirection(ctx, supervisor, Todo{Supervision: &Supervision{Supervisor: supervisor}}, s.isLeader, s.directionForTodo); dir != "" {
		guards = []db.TodoSupervisionGuard{{DirectionID: &dir, DirectionIfEmpty: true}}
	}
	_, changed, err := s.updateSupervisionGuardedAt(ctx, id, time.Now().UTC(), guard, change, guards...)
	if err != nil {
		s.logf("task %s: supervision: %v", id, err)
	}
	return changed, err
}

// startSupervisionRound: a plan's task took todo id over to start a new Agent on it (task_plan continues, or its
// todo_id; takeTodoForTask), so the work from here is a new round of its supervision (#11553). A terminal review of the
// work before it (accepted or cancelled) stays in the ledger's reviews, as history, and no longer decides the to-do's
// state: the ledger goes back to going on, with no reworks and no owner wait yet. Otherwise every client (web
// acceptanceStands, Apple, Android and the hub's triage alike) went on showing the earlier round's acceptance on the
// new work, filed the to-do under Just finished or Done whenever its new Agent stopped, and superviseJudged dropped the
// new round's stops as more work sent after an acceptance. That rule stays for what it was made for (#3156, #7539):
// more work sent to an accepted task's Agent, a message on its card, a Reopen by hand. A to-do with no ledger gets
// none here, and a ledger in any other state is the current round's already.
func (s *Service) startSupervisionRound(ctx context.Context, id string) {
	t, ok := s.todoNow(id)
	if !ok || t.Supervision == nil {
		return
	}
	s.clearDriftCheck(id)
	s.clearPlaceholderState(ctx, id, false)
	wasParked := t.Supervision.parking() != nil
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		changed := false
		if v.State == reviewAccepted || v.State == reviewCancelled {
			v.State, v.Round, v.StalledReworkRounds, v.Waits, v.ResumedAt = "", 0, 0, nil, nil
			changed = true
		}
		if p := v.parking(); p != nil { // replacement round ends the park (incl. command-watch); hook stamps ParkEndedAt
			p.WatchStopped = true
			v.State = parkwatch.EndedParkState(v.Round)
			changed = true
		}
		// A new Agent round is distinct evidence even when a scope already cleared the terminal state; the epoch
		// still prevents a failed takeover restoring acceptance.
		if v.QuietUntil != nil || v.QuietSince != nil {
			v.QuietUntil, v.QuietSince = nil, nil
			changed = true
		}
		if s.supervise.roundEpochs == nil {
			s.supervise.roundEpochs = map[string]uint64{}
		}
		s.supervise.roundEpochs[id]++
		return changed
	}); err != nil {
		s.logf("task %s: new supervision round: %v", id, err)
		return
	}
	if wasParked {
		s.dropPendingSignals(id, sigParkedDue)
	}
}

func (s *Service) dropPendingSignals(id string, kinds ...string) { // named in-process/durable pending keys
	keys := make([]string, len(kinds))
	b := &s.supervise
	b.mu.Lock()
	for i, kind := range kinds {
		keys[i] = id + "|" + kind
		delete(b.pending, keys[i])
	}
	b.mu.Unlock()
	s.forgetSupervisePending(keys...)
}
func pendingSince(before, after string, since *time.Time, now time.Time) *time.Time {
	return taskapp.PendingSince(before, after, since, now)
}
func cardlessToldSince(before, after string, told *time.Time) *time.Time {
	return taskapp.CardlessToldSince(before, after, told)
}

// updateSupervision changes todo id's ledger (a new one when it has none) with change, which says whether it changed
// anything; the ledger as it is then. Writes are one at a time.
func (s *Service) updateSupervision(ctx context.Context, id string, change func(*Supervision) bool) (Supervision, bool, error) {
	return s.updateSupervisionAt(ctx, id, time.Now().UTC(), change)
}

type taskReviewClose struct {
	reason        string
	accepted      bool
	exempt        taskCloseExempt
	ownerDelivery *ownerResultDelivery
	closed        bool
	row           *db.TodoRow
	after         func()
	expected      db.TodoReviewGuard
}

// updateSupervisionWithClose validates on a private ledger, then commits it with a terminal review's closure before
// the caller records any review effects. A late activity refusal therefore leaves no review on the open task.
func (s *Service) updateSupervisionWithClose(ctx context.Context, id string, change func(*Supervision) bool, closing *taskReviewClose) (Supervision, bool, error) {
	return s.updateSupervisionGuardedWithClose(ctx, id, nil, change, closing)
}

// updateSupervisionGuardedWithClose validates a current-todo guard and a private ledger in one write boundary,
// committing a terminal review's closure before any post-commit effects run.
func (s *Service) updateSupervisionGuardedWithClose(ctx context.Context, id string, guard func(Todo) bool, change func(*Supervision) bool, closing *taskReviewClose, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	if closing == nil {
		return s.updateSupervisionGuarded(ctx, id, guard, change, guards...)
	}
	if closing.accepted {
		if err := s.outboundCompletionError(ctx, id); err != nil {
			return Supervision{}, false, err
		}
	}
	return s.updateSupervisionWithCloseBody(ctx, id, guard, change, closing, guards...)
}
func (s *Service) updateSupervisionWithCloseBody(ctx context.Context, id string, guard func(Todo) bool, change func(*Supervision) bool, closing *taskReviewClose, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	s.loadSeen(ctx)
	_ = s.loadTaskActivity(ctx)
	var progressEv taskapp.TerminalEvent
	defer func() {
		if progressEv.Valid() {
			s.notifyInboxTaskProgress(progressEv)
		}
	}()
	v, changed, err := func() (Supervision, bool, error) {
		if closing.accepted {
			// Serialize accepted reviews with turn starts (completionMu -> todos.writing -> supervise.writeMu).
			s.tasks.completionMu.Lock()
			defer s.tasks.completionMu.Unlock()
		}
		// Match guarded supervision writes: the to-do writer must be acquired before the ledger writer.
		s.todos.writing.Lock()
		defer s.todos.writing.Unlock()
		s.supervise.writeMu.Lock()
		defer s.supervise.writeMu.Unlock()
		v, changed, ev, err := s.updateSupervisionGuardedLockedAtEvent(ctx, id, time.Now().UTC(), guard, change, closing, guards...)
		progressEv = ev
		return v, changed, err
	}()
	if closing.after != nil {
		closing.after()
	}
	return v, changed, err
}

// updateSupervisionAt is updateSupervision at the caller's supervision-pass time.
func (s *Service) updateSupervisionAt(ctx context.Context, id string, now time.Time, change func(*Supervision) bool) (Supervision, bool, error) {
	return s.updateSupervisionGuardedAt(ctx, id, now, nil, change)
}

// updateSupervisionGuarded is updateSupervision with a current-todo guard evaluated in the same write boundary.
func (s *Service) updateSupervisionGuarded(ctx context.Context, id string, guard func(Todo) bool, change func(*Supervision) bool, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	return s.updateSupervisionGuardedAt(ctx, id, time.Now().UTC(), guard, change, guards...)
}

// updateSupervisionGuardedAt preserves both the caller's supervision-pass time and the guarded write boundary.
func (s *Service) updateSupervisionGuardedAt(ctx context.Context, id string, now time.Time, guard func(Todo) bool, change func(*Supervision) bool, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	var progressEv taskapp.TerminalEvent
	defer func() {
		if progressEv.Valid() {
			s.notifyInboxTaskProgress(progressEv)
		}
	}()
	if guard != nil || len(guards) > 0 && (guards[0].DirectionID != nil || guards[0].ClearStartFailureAt != nil) {
		// Match editTodo's write boundary: todos.writing -> supervise.writeMu.
		s.todos.writing.Lock()
		defer s.todos.writing.Unlock()
	}
	s.supervise.writeMu.Lock()
	defer s.supervise.writeMu.Unlock()
	v, changed, ev, err := s.updateSupervisionGuardedLockedAtEvent(ctx, id, now, guard, change, nil, guards...)
	progressEv = ev
	return v, changed, err
}

// updateSupervisionLockedAt is updateSupervisionAt with supervise.writeMu already held.
func (s *Service) updateSupervisionLockedAt(ctx context.Context, id string, now time.Time, change func(*Supervision) bool) (Supervision, bool, error) {
	return s.updateSupervisionGuardedLockedAt(ctx, id, now, nil, change, nil)
}

// updateSupervisionGuardedLockedAt is the guarded form with supervise.writeMu already held.
func (s *Service) updateSupervisionGuardedLockedAt(ctx context.Context, id string, now time.Time, guard func(Todo) bool, change func(*Supervision) bool, closing *taskReviewClose, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	v, changed, _, err := s.updateSupervisionGuardedLockedAtEvent(ctx, id, now, guard, change, closing, guards...)
	return v, changed, err
}
func (s *Service) updateSupervisionGuardedLockedAtEvent(ctx context.Context, id string, now time.Time, guard func(Todo) bool, change func(*Supervision) bool, closing *taskReviewClose, guards ...db.TodoSupervisionGuard) (Supervision, bool, taskapp.TerminalEvent, error) {
	if err := s.todos.warm(ctx, id); err != nil {
		return Supervision{}, false, taskapp.TerminalEvent{}, err
	}
	t, ok := s.todoNow(id)
	if !ok {
		return Supervision{}, false, taskapp.TerminalEvent{}, db.ErrTodoNotFound
	}
	v := t.Supervision.clone()
	if v == nil {
		v = (&Supervision{}).clone()
	}
	if guard != nil && !guard(t) {
		return *v, false, taskapp.TerminalEvent{}, nil
	}
	var sg db.TodoSupervisionGuard
	if len(guards) > 0 {
		sg = guards[0]
	}
	pgLedger := s.supervisionDB() != nil && s.todoDB() != nil
	if sg.ExternalRun != nil && s.todoDB() != nil && s.supervisionDB() == nil {
		return Supervision{}, false, taskapp.TerminalEvent{}, errors.New("to-do supervision store unavailable")
	}
	var direction *string
	if !sg.DirectionIfEmpty || t.DirectionID == "" {
		direction = sg.DirectionID
	}
	priorAt := v.UpdatedAt
	before := v.State
	var parkedAt time.Time
	if p := v.parking(); p != nil {
		parkedAt = p.At
	}
	park := v.parking()
	if !change(v) {
		return *v, false, taskapp.TerminalEvent{}, nil
	}
	v.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	v.UpdatedAt = now.UTC()
	if v.State == reviewPending && len(v.Reviews) > 0 {
		// Provider wakes are not all the requested result. An Agent-owned wait stays parked and quiet until its
		// exact condition is observed; the signal interceptor handles the matching pending review below.
		if p := &v.Reviews[len(v.Reviews)-1]; p.AgentWait != nil && p.AgentWait.Outcome == "" && !agentWaitConditionMet(t, p) {
			v.State = reviewParked
			v.PendingSince = nil
		}
	}
	if p := v.parking(); !parkedAt.IsZero() && (p == nil || !p.At.Equal(parkedAt)) {
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			r := &v.Reviews[i]
			if r.Verdict == reviewParked && r.At.Equal(parkedAt) {
				r.ParkEndedAt = v.UpdatedAt
				if i+1 < len(v.Reviews) {
					r.ParkEndedAt = v.Reviews[i+1].At
					if r.AgentWait != nil && taskapp.FenceSupersededAgentWait(r.AgentWait.Outcome, r.AgentWait.WakeSentAt, r.Until, r.ParkEndedAt) {
						r.WatchStopped, r.AgentWait.Outcome, r.AgentWait.WakeSentAt = true, agentWaitOutcomeCancelled, r.ParkEndedAt
					}
				}
				break
			}
		}
	}
	v.PendingSince = pendingSince(before, v.State, v.PendingSince, v.UpdatedAt)
	if park != nil && v.State == reviewPending && !park.DeployObservation.CheckedAt.IsZero() {
		park.DeployObservation.PendingSince = v.UpdatedAt.Truncate(time.Microsecond)
	}
	v.CardlessToldAt = cardlessToldSince(before, v.State, v.CardlessToldAt)
	if park != nil && v.State == reviewPending && park.ExternalPR != nil && park.ExternalPR.wakes(park) {
		// Match the review period after a reload. Postgres stores PendingSince to microsecond precision.
		park.ExternalPR.PendingSince = v.UpdatedAt.Truncate(time.Microsecond)
	}
	sg.ClearStartFailureAt = taskapp.ClearStartFailureForState(sg.ClearStartFailureAt, v.State)
	if closing != nil && !t.isConcern() {
		var err error
		closing.expected.PriorSupervisionAt = &priorAt
		closing.row, closing.after, err = s.reviewDoneTodoLocked(ctx, id, closing, v, false)
		closing.closed = closing.row != nil
		if err != nil {
			if errors.Is(err, db.ErrTodoSupervisionChanged) {
				s.refreshTodoSupervision(ctx, id)
			}
			return Supervision{}, false, taskapp.TerminalEvent{}, err
		}
		if closing.closed {
			return *v, true, taskapp.TerminalEvent{}, nil // the row and ledger were published together
		}
		// ReviewTodo also commits the ledger when the task was already closed.
	} else if st := s.supervisionDB(); st != nil && s.todoDB() != nil {
		row := v.row(id)
		row.StateGuard = sg
		row.StateGuard.PriorAt, row.StateGuard.DirectionID = &priorAt, direction
		if err := records.SaveReviews(ctx, st, row, &v.Reviews); err != nil {
			if errors.Is(err, db.ErrTodoSupervisionChanged) {
				s.refreshTodoSupervision(ctx, id)
			}
			return Supervision{}, false, taskapp.TerminalEvent{}, err
		}
	}
	s.todos.mu.Lock()
	clearedFailedStart := false
	if cur := s.todos.todos[id]; cur != nil {
		if sg.CoveredByTarget != "" {
			if !pgLedger {
				target := s.todos.todos[sg.CoveredByTarget] // validate under the same write lock as the edge commit
				if target == nil || target.DoneAt != nil || target.Cancelled() || target.StartError != "" || (sg.CoveredByScope != nil && sg.CoveredByScope.Fingerprint != "" && sg.CoveredByScope.Fingerprint != coveredByScopeFingerprint(*target)) || (sg.CoveredByScope != nil && sg.CoveredByScope.RequireActiveAgent && !todoHasActiveAgent(*target)) {
					s.todos.unlockMutated()
					return Supervision{}, false, taskapp.TerminalEvent{}, db.ErrTodoCoveredByChanged
				}
			}
			cur.CoveredBy = sg.CoveredByTarget
		}
		if sg.ClearStartFailureAt != nil && cur.failedStart() {
			if clearedFailedStart = taskapp.SameFailureMoment(cur.DoneAt, sg.ClearStartFailureAt); clearedFailedStart {
				s.todos.applyStartFailureLocked(cur, nil, "", now.UTC(), 0)
			} else if !pgLedger {
				s.todos.unlockMutated()
				return Supervision{}, false, taskapp.TerminalEvent{}, db.ErrTodoStateConflict
			}
		}
		next := v.clone()
		if cur.Supervision != nil { // the progress is noteProgress's: a report that came meanwhile stays
			next.Progress = ownCopy(cur.Supervision.Progress)
		}
		if direction != nil && (!sg.DirectionIfEmpty || cur.DirectionID == "") {
			cur.DirectionID, cur.directionStored = *direction, true
		}
		cur.Supervision = next
		if sg.ExternalRun != nil {
			cur.ExternalRun = cloneExternalRun(&sg.ExternalRun.Next)
			cur.UpdatedAt = now.UTC()
		}
	}
	s.todos.unlockMutated(id)
	s.todosChanged(ctx)
	if clearedFailedStart {
		s.republishTodoPlan(ctx, t)
	}
	after := t // a review or an owner wait opened a round (a judgment closes its own)
	if after.Supervision = v; roundbind.RoundOpened(roundOpens(after)).After(roundbind.RoundOpened(roundOpens(t))) {
		s.tasks.turns.judging.Go(s.runCtx(), "", func(ctx context.Context) { s.markRound(ctx, id, time.Time{}) })
	}
	return *v, true, supervisionProgressEvent(t, before, *v), nil
}
func supervisionProgressEvent(t Todo, beforeState string, v Supervision) taskapp.TerminalEvent {
	if t.DoneAt != nil || t.Cancelled() || t.ItemType == db.ItemTypePersonal || t.isConcern() || isAskTodo(t.ID) {
		return taskapp.TerminalEvent{}
	}
	var parkedReason, headline, reason, note, link string
	if p := v.parked(); p != nil {
		parkedReason = p.Reason
	}
	if n := len(v.Reviews); n > 0 {
		r := v.Reviews[n-1]
		headline, reason, note, link = r.Headline, r.Reason, r.Note, r.Link
	}
	summary := taskapp.SupervisionProgressSummary(v.State, parkedReason, headline, reason, note, link)
	return taskapp.SupervisionProgressEvent(t.ID, t.Title, t.InboxItem, beforeState, v.State, summary, v.UpdatedAt)
}

// refreshTodoSupervision lets a retry use the ledger a concurrent manager committed. The ledger writer is held.
func (s *Service) refreshTodoSupervision(ctx context.Context, id string) {
	rows, err := s.supervisionDB().ListTodoSupervision(ctx)
	if err != nil {
		s.logf("task %s: reload supervision: %v", id, err)
		return
	}
	for _, row := range rows {
		if row.TodoID != id {
			continue
		}
		next := supervisionFromRow(row)
		s.todos.mu.Lock()
		if cur := s.todos.todos[id]; cur != nil {
			if cur.Supervision != nil {
				next.Progress = ownCopy(cur.Supervision.Progress)
			}
			cur.Supervision = next
			cur.resetReopenedUserCheck(time.Time{})
		}
		s.todos.unlockMutated(id)
		s.todosChanged(ctx)
		return
	}
}

// noteProgress keeps p as supervised task id's progress (in memory, no ledger write: see Supervision.Progress) and
// tells the apps; false when id is no supervised task or p is a legacy startup notice.
func (s *Service) noteProgress(ctx context.Context, id string, p TaskProgress) bool {
	if isCodexRouteProgress(&p) {
		return false
	}
	s.todos.mu.Lock()
	cur := s.todos.todos[id]
	ok := cur != nil && cur.Supervision != nil
	if ok {
		v := cur.Supervision.clone()
		v.Progress = &p
		cur.Supervision = v
	}
	s.todos.mu.Unlock()
	if ok {
		s.todosChanged(ctx)
	}
	return ok
}

// clearDoneProgress drops a prior turn's in-memory done report when a new turn begins on supervised task id, so an
// earlier done report cannot settle shells left behind by a later turn (#16418).
func (s *Service) clearDoneProgress(ctx context.Context, id string) {
	s.todos.mu.Lock()
	cur := s.todos.todos[id]
	cleared := false
	if cur != nil && cur.Supervision != nil && cur.Supervision.Progress != nil && cur.Supervision.Progress.Kind == upReportDone {
		v := cur.Supervision.clone()
		v.Progress = nil
		cur.Supervision = v
		cleared = true
	}
	s.todos.mu.Unlock()
	if cleared {
		s.todosChanged(ctx)
	}
}

// ---- the snapshot ----
// taskHealth is how supervised task t stands, for the snapshot: a label and a rank (lower: the more it needs the
// assistant). "" for a task that is not supervised.
func taskHealth(t Todo, agents []proto.Session, now time.Time) (string, int) {
	v := t.Supervision
	if v == nil {
		return "", 5
	}
	if label, rank, ok := taskapp.TaskHealthByState(v.state(t), triageReviewState(t) == reviewNeedsUser, func() string { return parkedHealth(v.parked(), now.Location()) }); ok {
		return label, rank
	}
	if t.failedStart() {
		// Its agent never started: stored done (#1077) but nothing was done. Only the supervisor can retry it, so it
		// heads the list rather than sitting among the finished ones.
		return "启动失败，待你处理（重试只有你能做）", 0 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if v.Investigation != nil && v.Investigation.Rejections.AwaitingAction() {
		return closeoutgate.HealthLabel(v.Investigation.Rejections.Count()), 0
	}
	if t.DoneAt != nil {
		return "", 8
	}
	if v.Waits != nil { // the judge found it stopped on what its agent says is the owner's decision (#1277)
		return "Agent 停下说要用户拍板：先判断是不是用户的事，别直接验收", 0 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if snapshotDoneRule(t, agents, nil, nil, now, now.Location()) == ruleAccepted {
		// v.state masks an accepted review after reopening; acceptanceStands inside the shared triage rule still holds
		// until a newer review. Reopened accepted work is normal, not a second delivery awaiting review (#5732).
		return "正常", 5 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if deliveryAwaitsReview(t, agents) {
		return "已交付·待看", 1 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if b := t.stoppedRuntimeBlock(agents); b != nil {
		return b.health(now), 2
	}
	if label, rank, ok := taskapp.TaskHealthByAgents(agents, now, stallAfter(v.ExpectMinutes), taskprojection.AliveBackgroundWork, taskprojection.LastSessionProgress, v.activeTimeSince, schedule.HumanDuration); ok {
		return label, rank
	}
	if v.state(t) == reviewRework {
		return fmt.Sprintf("返工第 %d 轮", v.Round), 3
	}
	return "正常", 5
}
