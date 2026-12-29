package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/leaderdown"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/reportline"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---- signals ----
const (
	sigBgJobAlert, sigBgJobEscalated, sigBgJobCompleted = bgjob.Alert, bgjob.Escalated, bgjob.Completed
	sigReview                                           = "review"         // the work looks finished: review it
	sigIdle                                             = "idle"           // its agents stopped, and the work is not finished
	sigUnjudged                                         = "unjudged"       // its agents stopped, and the judge could not say whether the work is finished
	sigNeedsYou                                         = "needs_you"      // an agent waits for an answer
	sigTimedOut                                         = "timed_out"      // terminal agents stopped after unattended lack of progress
	sigStalled                                          = "stalled"        // working, but nothing moved for long
	sigLoopNoop                                         = "loop_noop"      // repeated no-change results from an Agent native schedule
	sigNoProgress                                       = "no_progress"    // working, its session moves, but only waits and repeats: no real progress (supervise_progress.go)
	sigAllStopped                                       = "all_stopped"    // every current participant stopped with nothing scheduled to resume it
	sigInterrupted                                      = "interrupted"    // the model service cut its turn off
	sigAdmissionWait                                    = "admission_wait" // a pinned task is still queued after consecutive resource refusals
	sigFailed                                           = "failed"         // its agent did not start
	sigStarted                                          = "started"        // its agent started after the supervisor's retry (start_remedy.go)
	sigPRConflict                                       = "pr_conflict"    // a followed open delivery PR of the task has merge conflicts at this head
	sigDraftPR                                          = "draft_pr"       // an own linked PR is still draft, not waiting for upstream review
	sigPREvent                                          = "pr_event"       // a PR CI failure, review, or discussion comment fell back from direct Agent routing
	sigReport                                           = "report"         // its agent reported to the supervisor (report_to_supervisor, agent_control.go)
	sigEscalated                                        = "escalated"      // its leader conversation judged it needs the user (supervise_leader.go): told the main one
	sigOrphaned                                         = "orphaned"       // nobody works on it: its agents are closed or offline and nothing brings one back (tasks_orphan.go)
	sigRecovered                                        = "recovered"      // a node reconnected after an outage or reboot and left affected work unresumable (node_recovery.go, #14781)
	sigAsk                                              = "ask"            // its agent's card came to the supervisor before the user (ask_route.go)
	sigDecide                                           = "decide"         // a task leader's worker needs a decision its leader cannot make: told the conversation above the leader (task_leader.go)
	sigDecisionReply                                    = "decision_reply" // the owner wrote in a task's Agent chat; its pending decision needs confirmation
	// sigStuck: the stuck watch found it stuck (did not start, stopped, or no progress for long) and wakes its own
	// supervisor; sigStuckEscalated tells main when the incident remains open past stuckEscalateAfter.
	sigStuck          = "stuck"
	sigStuckEscalated = "stuck_escalated"
	// sigAgentSendReplies: all targets of a conversation's non-handoff agent_send batch have settled.
	sigAgentSendReplies = "agent_send_replies"
	// sigLeaderStuck: a leader's task is stuck (leader_reports.go): the main conversation says so in one line, no push
	// (the owner's ruling after H1, #3609). Detail is the direction's name and where it is stuck.
	sigLeaderStuck = "leader_stuck"
	// sigLeaderDown: a direction lead's launcher cannot fall back (#33594); the kind and wording live in leaderdown.
	sigLeaderDown = leaderdown.Kind
	// sigDirectionIdle: a direction's round left nothing that will wake it and it has sat idle past
	// assistant.direction_idle_hours (leader_reports.go, #33595): one line in main, no push. Direction-level, no to-do.
	sigDirectionIdle = "direction_idle"
	// sigCheck: a recurring schedule linked to the task (schedule_todo.go) has news of it, the hub's and never its
	// Agent's (#11587). Report says which: its check saw no progress, could not save what it saw, or the owner
	// answered the decision it raised (checkDecided), which did not go to the Agent.
	sigCheck = "check"
	// sigTodoReady: an open, unstarted dependent to-do has all of its after prerequisites satisfied (todo_after_ready.go, #12606).
	sigTodoReady = "todo_ready"
	// sigStaleTodo: an open to-do, including one never dispatched, has no Agent, current owner/review wait,
	// structured wake, reminder, prerequisite or queued start past the stale threshold. It is a supervisor review
	// request, not an automatic dispatch or closure (stale_todo.go, #25853).
	sigStaleTodo         = "stale_todo"
	sigBlockersUnblocked = "blockers_unblocked" // the last persistent blocker on an open to-do cleared
	sigMergeTrainTurn    = "mergetrain_turn"    // retired, decoded to discard previously queued promotions
	sigWriteConflict     = "write_conflict"     // two dispatched tasks declared overlapping write scopes
	// sigPRMerged: an unparked open supervised task's delivery PR merged with no other delivery PR open (pr_merge_wake.go, #13100).
	sigPRMerged = "pr_merged"
	// sigParentCloseout: an open parent to-do with no active Agent has all part_of children done (todo_parent_closeout.go, #13100).
	sigParentCloseout = "parent_closeout"
	// sigCoveredByDone: the task another to-do covered by (#31238) reached a terminal state; the registering supervisor
	// gets one look-back reminder (todo_covered_by.go).
	sigCoveredByDone = "covered_by_done"
	// sigOutageRecovery: coalesced per-task recovery digest emitted once a provider-wide outage recovers after holding
	// outage-caused interrupted and unjudged signals (supervise_outage.go, #13158).
	sigOutageRecovery = "outage_recovery"
)
const sigForegroundStalled = "foreground_stalled" // alert from independent pane and transcript observations
// sigCheck's kinds of news (superviseSignal.Report).
const (
	checkNoProgressReport = "no_progress"
	checkErrorReport      = "error"
	checkDecidedReport    = "decided"
)

var (
	// superviseGather is how long a first signal waits for others to go out with it.
	superviseGather = 15 * time.Second
	// Notices respect the minimum interval. Decisions and retries use the shorter cadence.
	superviseEvery       = 10 * time.Minute
	superviseUrgentEvery = 2 * time.Minute
	// newSuperviseTimes are the timings the services made next take as their own (SetSuperviseTimings; nil: these).
	newSuperviseTimes atomic.Pointer[superviseTimings]
	// Throttle diagnostics while the watcher retries without an available conversation.
	superviseNoMainLogEvery = time.Hour
	// Quiet tasks bypass the ordinary wait for the user's answer.
	superviseNeedsAfter = 3 * time.Minute
	// superviseTick is how often the tasks are looked at.
	superviseTick = 30 * time.Second
	// superviseHoldMax bounds how long a supervision message can hold a conversation's pushes.
	superviseHoldMax = 2 * time.Hour
)

// mergeTrainTurnWake retains the serialized identity of a retired promotion in saved digests.
type mergeTrainTurnWake struct {
	RepoKey       string    `json:"repo_key"`
	PreviousPRURL string    `json:"previous_pr_url"`
	PreviousState string    `json:"previous_state"`
	QueuedAt      time.Time `json:"queued_at,omitzero"`
}

// superviseSignal is one thing about one task the supervisor should know. Key names the stretch of state it is about:
// the same signal with the same key is told once.
type superviseSignal struct {
	BgJob           *bgjobwire.Wake    `json:"bg_job,omitempty"`
	RaisedBy        string             `json:"raised_by,omitempty"`
	SpaceSlug       string             `json:"space_slug,omitempty"`
	WakeDelivery    *stuckWakeDelivery `json:"wake_delivery,omitempty"`
	WorkerSet       string             `json:"worker_set,omitempty"` // accepted child generation of an orphaned leader
	Todo, Kind, Key string
	// DecisionAskedAt identifies the decision even when a newer signal inherits an older queue position.
	DecisionAskedAt time.Time `json:"decision_asked_at,omitzero"`
	// DecisionImageAskKey names persisted owner reply images in decision_images for supervisor delivery.
	DecisionImageAskKey string `json:"decision_image_ask_key,omitempty"`
	// Held marks a sigEscalated whose decision is still held for the briefing (can_wait, no phone
	// push and no card yet): the main digest renders the not-pushed variant (#33596). HeldTimeout
	// marks the 2h no-briefing fallback rather than a decision blocking the direction's only work.
	Held         bool   `json:"held,omitempty"`
	HeldTimeout  bool   `json:"held_timeout,omitempty"`
	TaskResultID string `json:"task_result_id,omitempty"`
	// Handoff is an idle-shaped report that an owner's decision or review rework did not reach the agent.
	// It is not a turn-end stop, so a native wakeup must not defer it.
	Handoff bool
	// ParkWake marks a sigReview that a park watch raised after its condition fired: a distinct external event
	// opened a new review round even when the worker's last answer is unchanged. Its round Key must participate
	// in the semantic fingerprint, or the previous round's identical-answer receipt swallows the wake (#26188).
	ParkWake bool `json:"park_wake,omitempty"`
	// P0 is an explicitly supplied top-priority marker from a structured source. It is never inferred from prose.
	// A P0 notice takes the immediate Decision path and releases its recipient's whole held digest.
	P0          bool `json:"p0,omitempty"`
	UserStopped bool `json:"user_stopped,omitempty"`
	// Previous unacknowledged stretches. A reservation alone cannot retire them.
	PendingPredecessors []string
	PRURL               string // the followed PR, revalidated before delivery
	// GenerationKey separates post-reopen PR wakes and reports following a bound leader member.
	GenerationKey string `json:"generation_key,omitempty"`
	// Closeout evidence is captured with the signal so retries render and acknowledge the same facts.
	MergedPRs      []string               `json:"merged_prs,omitzero"`
	ClosedChildren *concernClosedChildren `json:"closed_children,omitempty"`
	// CoveredByDone carries the covering task id/outcome for a sigCoveredByDone look-back wake (#31238).
	CoveredByDone  *coveredByDoneSignal `json:"covered_by_done,omitempty"`
	PREventID      string               `json:"pr_event_id,omitempty"` // names a review or comment, including during owner decisions
	Deliveries     []todoruntime.Key    `json:"todo_deliveries,omitempty"`
	BlockerPRs     []string             `json:"blocker_prs,omitempty"`
	MergeTrainTurn *mergeTrainTurnWake  `json:"merge_train_turn,omitempty"`
	WriteConflict  *writeConflictWake   `json:"write_conflict,omitempty"`
	// Unreachable: this decision exists because its assigned task leader Agent or Assistant supervisor could not be
	// reached, not because the worker waits for the user. It stays a decision even when the worker is not needs_user.
	// Recipient distinguishes an unreachable Assistant supervisor from the existing task-leader-Agent escalation.
	Unreachable      bool
	At               time.Time
	Machine, Session string
	// Launcher is the actual launcher a failed start used. Recipient is the final conversation or task-leader
	// destination, and NotBefore holds a repeated failure until its persistent deduplication window expires.
	Launcher           string
	Recipient          string
	NotBefore          time.Time
	Remedying          bool
	InterruptAttempted bool `json:"interrupt_attempted,omitempty"`
	// Failed-start event or stop reservation, independent of queue position.
	Generation  time.Time `json:"generation,omitzero"`
	failedClaim string
	Detail, Ask string
	// AgentSendIncomplete records whether any target settled without a reply.
	AgentSendIncomplete        bool                        `json:"agent_send_incomplete,omitempty"`
	AgentSendTargets           []agentwait.ReplyWakeTarget `json:"agent_send_targets,omitempty"`
	AgentSendReplyWake         agentwait.ReplyWakeMode     `json:"agent_send_reply_wake,omitzero"`
	AgentSendReplyWakeInterval time.Duration               `json:"agent_send_reply_wake_interval_ns,omitempty"`
	agentSendTracked           bool                        // created by this manager's live reply tracker
	// Unlinked identifies the unreadable panes. Candidate conversations are resolved only for the final recipient.
	Unlinked []unlinkedPane `json:"unlinked,omitempty"`
	Minutes  int
	// A report's (sigReport): its kind (progress, question, blocked, done), evidence and the step it is on.
	DeliveryAssociationPR string // exact PR whose association failure is rechecked before delivery
	SourcePermission      proto.SourcePermission
	Report                string
	// LatestReportAt preserves the newest Agent report time when At keeps a merged report's place in the queue.
	LatestReportAt time.Time `json:"latest_report_at,omitzero"`
	Evidence       []string
	Step, Steps    int
	// no_progress: the tool calls the hub saw in the stretch, and how many were waits or repeats (supervise_progress.go).
	Calls, Waits int
	// Orphan: why nobody works on it (sigOrphaned): orphanError, orphanClosed or orphanOffline.
	Orphan string
	// To is the conversation it goes to when that is not digestTo's to say: a card's rung (sigAsk), the main
	// conversation for a leader's escalated cards.
	To string
	// OriginOnly records that this signal reached its dispatcher through the no-main fallback. The queue preserves
	// that delivery provenance so restoring it after main returns cannot turn it into a legacy closeout grant.
	OriginOnly bool `json:",omitempty"`
	// Cards: the exact rendered cards in an ask delivery, or legacy ask_escalate receipts already handed to the owner.
	Cards []prompts.SuperviseAsk
	// Decision: the decision a recheck or an owner_cannot_answer signal is about, as it was asked (decision.go); for
	// owner_cannot_answer Detail is the owner's answer (decide_yourself, not_what_i_asked, explain_first).
	Decision *prompts.SuperviseDecision
	// Told: a check's decided signal whose answer is already in the task Agent's chat (decisionTold, checkDecided).
	Told bool
	// Inbox: the Inbox item an inbox signal names, and how many new messages it tells (supervise_inbox.go).
	Inbox *prompts.SuperviseInbox
	// Thread guards a linked-topic notification if the task is rebound while its digest waits.
	Thread *TodoThread
	// Optional routine batching keeps these in memory only, after routing and before delivery. They are never part of
	// a persisted relay payload: once admitted, the existing queue owns delivery.
	batchTo                    string
	batchUntil                 time.Time
	stalledShell               string    // current stall identity, recomputed at final screening only
	Rewound                    time.Time `json:"rewound,omitzero"` // when it was told in a message a rewind took out: it is told once more, without the words (rewoundEntry)
	Untold                     bool      `json:"untold,omitzero"`  // it, or one it took the place of (over), is Rewound: no fingerprint says it was told
	deliveredID, leaderAttempt string
	leaderReceipt              bool
	retryEpoch                 time.Time
	reservedFrom               *supervisequeue.Owner
	retryBound                 bool                // a worker routed through its task ledger, as opposed to an explicitly addressed session
	retrySave                  time.Time           // checkpoint this stretch again before dispatch
	hold                       supervisequeue.Hold // a put-back's wait before it is taken again; the same Key raised again keeps it
	askOnly                    bool                // signalAgain asks whether raising it would add it to the outbox; it is not added
	queuedCopy                 bool                // read from the queue: marked as told when that took it, which its own check looks past
	// digestUrgency is the in-memory fail-open urgency verdict for an optional digest Notice. Empty means not judged;
	// routine permits the window, immediate releases at once. It is deliberately not persisted or sent to briefings.
	digestUrgency string
	// Breaker: why the background supervisor's circuit breaker handed this signal once to the main conversation;
	// digestEntry puts it above the entry in the digest's language (breakerNote).
	Breaker *breakerFallback `json:"breaker,omitempty"`
	// BreakerNote is that fact as finished text, as a signal queued by an older hub carries it: shown as it is.
	BreakerNote string `json:"breaker_note,omitempty"`
	// ExternalSource names the source of external information arriving during reviewNeedsUser (#13112).
	ExternalSource string `json:"external_source,omitempty"`
	// Outage carries coalesced provider-outage hold state for sigOutageRecovery (#13158).
	Outage *superviseOutage `json:"outage,omitempty"`
	// JudgeDown: an unjudged stop because the judge itself failed (no model set up, or the service kept failing), not
	// because it read the turn and could not tell. It is a notice (custodyClass): such stops are told together.
	JudgeDown  bool `json:"judge_down,omitempty"`
	Unfinished bool `json:"unfinished,omitempty"` // ordinary not_done judgment, never a decision or delivery failure
	// DriftCheck carries a sanitized, read-only stage drift advisory attached during model_led supervision
	// (supervise_drift.go), persisted on queued digests so rechecks render identically without extra model calls.
	// DriftCheckRound and DriftCheckReopenedAt bind the advisory to the exact supervision round/reopen generation.
	DriftCheck           string    `json:"drift_check,omitempty"`
	DriftCheckRound      int       `json:"drift_check_round,omitempty"`
	DriftCheckReopenedAt time.Time `json:"drift_check_reopened_at,omitzero"`
}

type signalWire superviseSignal

func (g superviseSignal) MarshalJSON() ([]byte, error) {
	return g.hold.EncodePending(json.Marshal(signalWire(g)))
}

func (g *superviseSignal) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, (*signalWire)(g)); err != nil {
		return err
	}
	return g.hold.RestorePending(raw)
}

func (g superviseSignal) mergeWait(cur superviseSignal) superviseSignal {
	if g.Kind == sigAllStopped {
		g.PendingPredecessors = supervisequeue.RecordPredecessors(g.Key, g.PendingPredecessors, cur.Key, cur.PendingPredecessors)
	}
	if cur.Key == g.Key {
		g.hold = g.hold.Later(cur.hold)
		if g.Kind == sigAllStopped {
			g.Generation = maxTime(g.Generation, cur.Generation)
			g.NotBefore, g.To = g.hold.Reobserve(cur.NotBefore, g.NotBefore, cur.To, g.To)
		}
	}
	return g
}

// Do snapshot I/O outside the book and relay locks. A failed or incomplete
// read cannot authorize replacing an incomparable pending or taken key.
func (s *Service) verifyStop(g superviseSignal, other string) bool {
	if supervisequeue.MayReplaceStop(g.Key, other, nil, false) || supervisequeue.StaleStop(g.Key, other, nil) {
		return false
	}
	t, ok := s.todoNow(g.Todo)
	if !ok {
		return false
	}
	_, holds := s.checkedAllStopped(context.Background(), t, g)
	return holds
}

// breakerFallback is what a circuit-breaker fallback note says (prompts.BreakerNote): its kind and their facts.
type breakerFallback struct {
	Kind   string `json:"kind"`             // prompts.BreakerAuth or prompts.BreakerAllStopped
	Tool   string `json:"tool,omitempty"`   // the denied tool (BreakerAuth)
	Rounds int    `json:"rounds,omitempty"` // no-progress rounds in a row (BreakerAllStopped)
	Reason string `json:"reason,omitempty"` // why the breaker tripped (BreakerAllStopped)
}

// breakerNote is g's circuit-breaker fallback note in language (answerLanguage), or "" when it has none.
func breakerNote(g superviseSignal, language string) string {
	if b := g.Breaker; b != nil {
		return prompts.RenderBreakerNote(prompts.BreakerNote{Language: language, Kind: b.Kind, Tool: b.Tool,
			Rounds: b.Rounds, Reason: b.Reason})
	}
	return g.BreakerNote
}

const (
	supervisionInfo   = "info"
	supervisionTriage = "triage"
	supervisionUser   = "user"
)

func (g superviseSignal) matterWake() bool {
	return g.Kind == truth.Unattended || g.Kind == truth.Escalated
}
func (g superviseSignal) level() string {
	if g.Kind == sigParkedSummary {
		return supervisionInfo
	}
	if g.Kind == sigReport && g.Report == upReportProgress {
		return supervisionInfo
	}
	return supervisionTriage
}

// prConflictURL returns the PR URL carried by a sigPRConflict signal, falling back to the prefix before "@" in Key
// for signals queued without PRURL before multi-PR conflict tracking (#15611).
func (g superviseSignal) prConflictURL() string {
	if g.PRURL != "" {
		return g.PRURL
	}
	if url, _, ok := strings.Cut(g.Key, "@"); ok && url != "" {
		return url
	}
	return ""
}

// id names what a newer signal replaces while it waits: the task's signal of that kind (a report: of that kind of
// report, so a progress report does not push out a question).
func (g superviseSignal) id() string {
	if g.Kind == truth.Escalated {
		return g.Kind + "@" + g.Key
	}
	if g.Kind == sigLeaderDown {
		return leaderdown.ID(g.Machine, g.Session)
	}
	if g.Kind == sigForegroundStalled {
		return g.Todo + "|" + g.Kind + "@" + g.Machine + "/" + g.Session
	}
	if g.Kind == sigReport {
		return supervisequeue.ReportID(g.Todo, g.Report, g.Key, g.DeliveryAssociationPR, g.GenerationKey, normalizePRKey)
	}
	if g.Kind == sigMergeTrainTurn && g.MergeTrainTurn != nil {
		return g.Todo + "|" + g.Kind + "@" + g.MergeTrainTurn.RepoKey
	}
	if g.Kind == sigWriteConflict && g.WriteConflict != nil {
		return g.Todo + "|" + g.Kind + "@" + g.WriteConflict.PeerTodo
	}
	if g.Kind == sigDraftPR {
		return g.Todo + "|" + g.Kind + "@" + g.PRURL
	}
	if g.Kind == sigPRConflict && g.PRURL != "" {
		return g.Todo + "|" + g.Kind + "@" + g.PRURL
	}
	if g.Kind == sigRecovered && hasTodoDelivery(g) || g.Kind == sigOwnerWords || g.Kind == sigBgJobAlert || g.Kind == sigBgJobEscalated || g.Kind == sigBgJobCompleted {
		return g.Todo + "|" + g.Kind + "@" + g.Key
	}
	if g.Kind == sigPRMerged {
		id := g.Todo + "|" + g.Kind + "@" + normalizePRKey(g.PRURL)
		if g.GenerationKey != "" {
			id += "@" + g.GenerationKey
		}
		return id
	}
	if g.Kind == sigPREvent {
		id := g.Todo + "|" + g.Kind + "@" + g.PRURL + ":" + g.Report
		if g.PREventID != "" {
			id += ":" + g.PREventID
		}
		return id
	}
	if g.Kind == sigCheck {
		return g.Todo + "|" + g.Kind + ":" + g.Report
	}
	if g.Kind == sigAgentSendReplies {
		return agentwait.ReplyWakeID(g.Todo, g.To)
	}
	if g.Kind == sigAsk { // each recipient is an entry of its own
		return g.Todo + "|" + g.Kind + "@" + g.To
	}
	if g.Kind == sigEscalated && len(g.Cards) > 0 { // a leader's escalated cards, apart from its needs_user
		return g.Todo + "|" + g.Kind + ":cards"
	}
	if g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "sent" {
		return g.Todo + "|" + g.Kind + ":agent_copy" // delivered copies never absorb an earlier failed delivery
	}
	if g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" {
		return g.Todo + "|" + g.Kind + ":unhandled@" + g.Key
	}
	if g.inboxForwardFailed() {
		return g.Todo + "|" + g.Kind + ":forward-failed@" + g.Key
	}
	if g.Kind == sigNeedsUserExternalInfo || g.decisionHandback() {
		// One slot per source event or owner ask, independent of ordinary idle stretches.
		return g.Todo + "|" + g.Kind + "@" + g.Key
	}
	if g.Kind == sigDirectionIdle {
		// Direction-level (no to-do): the key already names the lead and the idle stretch, so leads never collide.
		return g.Kind + "@" + g.Key
	}
	return g.Todo + "|" + g.Kind
}

// own names g among those its task's Agents may have of one kind, which share a slot.
func (g superviseSignal) own() string { return strings.TrimSuffix(g.id()+"@"+g.Session, "@") }

// sameAgent says g and cur are of one task and kind, and not of two Agents.
func (g superviseSignal) sameAgent(cur superviseSignal) bool {
	return g.id() == cur.id() && (g.Session == cur.Session || g.Session == "" || cur.Session == "")
}

// over is g in the place of cur, which was not told: that cur was rewound goes on with g, also when g is the watch's sight of cur itself.
// Another Agent's was not rewound.
func (g superviseSignal) over(cur superviseSignal) superviseSignal {
	if !g.sameAgent(cur) {
		return g
	}
	g.Untold = g.Untold || cur.Untold
	if cur.Key == g.Key {
		g.Rewound = cmp.Or(g.Rewound, cur.Rewound)
	}
	return g
}
func (g superviseSignal) decisionHandback() bool {
	return supervisequeue.IsDecisionHandoff(g.Kind, g.Key, g.Handoff)
}
func (g superviseSignal) inboxForwardFailed() bool {
	return g.Kind == sigInbox && g.Report == inboxForwardFailure && g.Inbox != nil
}
func (g superviseSignal) todoV2Wake() bool {
	switch g.Kind {
	case sigBlockersUnblocked, sigMergeTrainTurn, sigWriteConflict:
		return true
	}
	return false
}

// custodyClass is g's custody class (#22427; docs/assistant/unified-entry.md "Custody classes"): Return hands the work,
// or what became of it, back, Decision asks for one, and every other signal is a Notice, told on the routine spacing.
func (g superviseSignal) custodyClass() custody.Class {
	if g.P0 {
		return custody.ClassDecision()
	}
	switch g.Kind {
	case truth.Unattended, truth.Escalated, sigAcceptanceRecheck, sigReview, sigIdle, sigAllStopped, sigTimedOut, sigInterrupted, sigFailed, sigStarted, sigOrphaned, sigRecovered,
		sigAgentSendReplies, sigHandoffResult, sigPRMerged, sigParentCloseout, sigPREvent:
		return custody.ClassReturn()
	case sigNeedsYou, sigAsk, sigEscalated, sigDecide, sigDecisionReply, sigParkDecided, sigOwnerCannot, sigRecheck,
		sigUndecidable, sigDeliveryHold, sigAdmissionWait, sigCardlessWait, sigStuck, sigStuckEscalated, sigParkedDue,
		sigParkContactDue, sigParkPRReviewDue, sigTodoReady, sigNeedsUserExternalInfo, sigOutageRecovery, sigOwnerPresent,
		sigTopicFollowup, sigPRConflict, sigEstimateDue, sigOwnerWords, sigBgJobAlert, sigBgJobEscalated, sigBgJobCompleted:
		return custody.ClassDecision()
	}
	switch {
	case g.Kind == sigUnjudged && !g.JudgeDown, g.Kind == sigReport && g.Report == upReportDone, g.inboxForwardFailed(), g.Kind == sigCoveredByDone && (g.CoveredByDone == nil || g.CoveredByDone.HealthReason == ""):
		return custody.ClassReturn() // terminal covered-by look-back returns; a health advisory falls through to Notice
	case g.Kind == sigReport && (g.Report == upReportQuestion || g.Report == upReportBlocked), g.todoV2Wake(),
		g.Kind == sigStalled && g.reportedBlock(), g.Kind == sigCheck && g.Report == checkDecidedReport:
		return custody.ClassDecision()
	}
	return custody.ClassNotice()
}

// immediate: g goes out as soon as it is gathered (Return and Decision), past the shared spacing, the routine cooldown
// and an optional per-recipient batch, and its recipient's whole digest goes with it.
func (g superviseSignal) immediate() bool { return g.custodyClass().AtOnce() }

// digestAtOnce also covers a high-priority to-do marked by the enabled digest policy. The verdict is empty on the legacy
// path, where this is exactly immediate().
func (g superviseSignal) digestAtOnce() bool {
	return g.immediate() || g.digestUrgency == supervisionUrgencyImmediate
}

type superviseBook struct {
	parkWatchAsking sync.Mutex   // serialize watch approval cards across reviews
	progress        progressBook // progress watches have their own lock (supervise_progress.go)
	routingMu       sync.RWMutex // moves and card creation exclude routing/delivery; ordinary deliveries may run concurrently
	askTickMu       sync.Mutex   // one askTick pass at a time: a refusal starts a pass of its own beside the tick (#38697)
	mu              sync.Mutex
	writeMu         sync.Mutex // one ledger write at a time (updateSupervision)
	sentinelMu      sync.Mutex // serializes read-modify-write of the #18675 sentinel recovery budget document
	// sentinelMem is the process-memory fallback for the sentinel budget when the Service has no Store
	// (storeless build). The published map is treated as immutable after publication: loadSentinelRecovery
	// copies it under the atomic pointer and mutateSentinelDoc builds a new map and publishes it via save, so a
	// lock-free sweep read cannot race an off-loop nudge worker's settlement write under `go test -race`
	// (#19627 ARK R10 P2, inline 4813936924). sentinelMu still serializes the load-mutate-save RMW.
	sentinelMem atomic.Pointer[sentinelRecoveryDoc]
	// sentinelInflight tracks tasks whose bounded nudge delivery (a stopped-agent resume can take minutes plus
	// compaction) is running on a worker goroutine, so a later 30 s sweep does not dispatch a duplicate attempt while
	// the first delivery is still out (#19627 ARK R6 P2). Guarded by sentinelInflightMu; sentinelWg drains the
	// workers (tests wait on it at cleanup).
	sentinelInflightMu  sync.Mutex
	sentinelInflight    map[string]struct{}
	sentinelWg          sync.WaitGroup
	roundEpochs         map[string]uint64 // by todo, protected by writeMu; distinguishes a new round from a scope's state reset
	digestMu            sync.Mutex        // one whole digest, including todo and durable-pending restoration; teardown drains it
	stopScans           supervisequeue.StopScans
	dedupMu             sync.Mutex // serializes digest reservations and delivery
	dedup               map[string]superviseFingerprint
	checkpointRev       uint64
	saving              map[string]bool
	lastStopReservation time.Time // monotonic delivery generation under dedupMu
	// failedBatchMu serializes the durable leader-failure cooldown document. failedBatches is its memory-only
	// fallback when this manager has no store; failedBatchesLoaded says whether deferred members were restored.
	failedBatchMu       sync.Mutex
	failedBatches       failedStartBatchDoc
	failedBatchesLoaded bool
	pending             map[string]superviseSignal // by todo|kind
	retiring            supervisequeue.PendingRetirements[superviseSignal]
	pendingLoadMu       sync.Mutex                   // one durable pending restoration at a time
	pendingLoaded       bool                         // the durable pending has been merged into pending
	sent                map[string]string            // todo|kind → the key last told
	taken               map[string]string            // todo|kind → the key a running digest took and has not marked sent yet (#17838)
	heldBack            supervisequeue.HeldBack      // the to-dos signalAgain held a signal back for in this pass
	asks                map[string]string            // todo → what its agent last asked (InteractionRaised)
	last                time.Time                    // when the last supervision message went out
	queued              map[string][]superviseSignal // conversation → the signals of the message still waiting in its queue
	batch               map[string]time.Time         // conversation → its routine batch's first-signal deadline
	// legacyBackground: legacyBackgroundKey(conversation, todo) → an old notice reached this background conversation,
	// so it may finish that task. relayState persists the same grant across manager restarts.
	legacyBackground map[string]bool
	batchInterval    time.Duration        // last scheduled optional interval, to release it when disabled
	told             map[string]time.Time // conversation → last accepted supervision message
	todoTold         map[string]time.Time // conversation + to-do → last wake carrying that to-do's routine news (digest on)
	timer            *time.Timer
	timerAt          time.Time
	lastOutageSince  time.Time              // monotonic outage-episode anchor for distinct recovery digest keys (#13158)
	stopped          bool                   // set by stopSuperviseTimers under mu; stops timer callbacks and prevents re-arming
	off              supervisionOff         // the automatic-supervision switch's memory (supervise_switch.go)
	resuming         map[[2]string]struct{} // fingerprints of offline leader sends in flight, under dedupMu
	// staleTodoMu guards lastStaleSweep. It is only an I/O throttle; durable per-phase delivery dedup lives in
	// dedup/supervision_dedup and therefore survives restarts and manager replacement.
	staleTodoMu    sync.Mutex
	lastStaleSweep time.Time
	staleOwnerMu   sync.Mutex // serializes the durable per-phase owner-notice ledger
	// noMainSince is when digests started leaving signals waiting for a main conversation (zero: the last one left none
	// waiting), noMainLogged when that was last logged (sendDigest).
	noMainSince, noMainLogged time.Time
	absenceStreaks            taskapp.AbsenceStreaks // consecutive watches confirming a soft list absence per side (#33509)
	holds                     map[string]supervisionHold
	holdsLoaded, holdsDirty   bool
	retirements               supervisequeue.Retirements
	activeHolds               map[string]map[time.Time]supervisionHold
	pendingHolds              map[string]map[string]pendingSupervisionHold
	// endedUncertainHolds keeps an unconfirmed delivery's removed pending hold for the rest of this process.
	// Unlike the persisted holds it cannot survive a restart; it prevents the finish tool from treating that exact
	// just-ended turn as an ordinary conversation before a newer turn starts.
	endedUncertainHolds map[string]supervisionHold
	stallsHandled       map[string]handledStall
	// failSeen: tasks whose failed start a supervision message carried, when, and for which conversation
	// (start_remedy.go remedyTurnEnded)
	failSeen      map[string]failSeen
	retryReceipts supervisequeue.RetryReceipts
	// closeoutScanned bounds startup reconciliation; durable Automatic.Turn prevents replay across restarts.
	closeoutScanned map[string]bool
	// lines are the reports being paraphrased for the Progress row (report_line.go; the tests wait on them), paced
	// by reportLines.
	lines       sync.WaitGroup
	reportLines reportline.Lines
	// inboxReminders answers the Inbox's side of a queued reminder's recheck (supervise_digest.go); the Inbox module
	// sets it when it registers (inbox_module.go), before any digest runs.
	inboxReminders inboxReminderReader
	// investigationWakes bounds repeated supervisor wakes when owner Pass/Close/Delete
	// hits the same unconfirmed or stale investigation findings version. Protected by mu.
	investigationWakes  map[string]investigationWakeRecord
	closeoutRejectSweep closeoutgate.SweepThrottle
}

const closeoutRejectSweepEvery = time.Minute

type investigationWakeRecord struct {
	key string
	at  time.Time
	seq uint64
}

func (b *superviseBook) init() {
	if b.pending == nil {
		b.pending, b.sent, b.asks = map[string]superviseSignal{}, map[string]string{}, map[string]string{}
		b.legacyBackground = map[string]bool{}
		b.retiring = supervisequeue.PendingRetirements[superviseSignal]{}
	}
	if b.failSeen == nil {
		b.failSeen = map[string]failSeen{}
	}
	if b.batch == nil {
		b.batch = map[string]time.Time{}
	}
	if b.todoTold == nil {
		b.todoTold = map[string]time.Time{}
	}
	if b.taken == nil {
		b.taken = map[string]string{}
	}
}

// Allow a handoff to repeat only this stretch. The caller holds supervise.mu.
func (b *superviseBook) forgetToldLocked(g superviseSignal) {
	if b.sent[g.id()] == g.Key {
		delete(b.sent, g.id())
	}
	if b.taken[g.id()] == g.Key {
		delete(b.taken, g.id())
	}
}

// Merge durable and local signals once, after retracting provisional starts. Retry unreadable snapshots.
func (s *Service) restoreSupervisePending(ctx context.Context) {
	b := &s.supervise
	b.mu.Lock()
	loaded := b.pendingLoaded
	b.mu.Unlock()
	if loaded {
		return
	}
	if !s.retractToldStartUnknowns(ctx) {
		s.retrySupervisionSoon()
		return
	}
	b.pendingLoadMu.Lock()
	defer b.pendingLoadMu.Unlock()
	b.mu.Lock()
	loaded = b.pendingLoaded
	b.mu.Unlock()
	if loaded {
		return
	}
	// A crash between an older queue write and its ACK could leave both. The exact queued stretch wins, even after
	// the shorter deduplication window has expired; it must not be restored for a second queue admission.
	var queued []superviseSignal
	var persisted map[string]superviseSignal
	var legacyWakeKeys map[string]string
	if !s.superviseOutbox().Restore(ctx, func(queues map[string][]relayMsg, pending map[string]superviseSignal) bool {
		// A stop needs the assignment history loaded by reserveBatch. Until
		// then even an identical legacy queue key may name a previous owner.
		for _, signals := range queuedSupervision(queues) {
			queued = append(queued, slices.DeleteFunc(signals, isStop)...)
		}
		legacyWakeKeys = agentwait.MigrateLegacyReplyWakeIDs(pending, func(g superviseSignal) (string, string, string) { return g.id(), g.Key, g.AgentSendReplyWake.String() }, s.mergeAgentSendReplyPoliciesLocked)
		before, rekeyed := len(pending), false
		ackSupervisePendingLocked(pending, queued)
		for id, g := range pending {
			target := g.id()
			if _, exists := pending[target]; g.decisionHandback() && target != id && !exists {
				pending[target], rekeyed = g, true
				delete(pending, id)
			}
		}
		persisted = maps.Clone(pending)
		return len(legacyWakeKeys) > 0 || len(pending) != before || rekeyed
	}) {
		s.retrySupervisionSoon()
		return
	}
	var wakeKeys []string
	for _, g := range slices.Concat(queued, slices.Collect(maps.Values(persisted))) {
		if g.Kind == sigAgentSendReplies {
			wakeKeys = append(wakeKeys, g.Key)
		}
	}
	s.tasks.replyWaits.ObserveRestored(wakeKeys, legacyWakeKeys)
	verified := map[string]string{}
	for id, saved := range persisted {
		if saved.Kind == sigAllStopped {
			b.mu.Lock()
			local := b.pending[id]
			b.mu.Unlock()
			if local.Key != "" && s.verifyStop(local, saved.Key) {
				verified[id] = local.Key
			}
		}
	}
	b.mu.Lock()
	b.init()
	now := time.Now()
	for id, g := range persisted {
		to, until, urg, hasMeta := s.writerLease.Handover().ConsumeSuperviseMeta(id, now)
		if cur, newer := b.pending[id]; newer && (g.Kind != sigAllStopped || supervisequeue.MayReplaceStop(cur.Key, g.Key, g.PendingPredecessors, verified[id] == cur.Key)) {
			b.pending[id] = cur.mergeWait(g)
		} else {
			if hasMeta {
				g.batchTo, g.batchUntil, g.digestUrgency = to, until, urg
			}
			b.pending[id] = g
		}
	}
	b.pendingLoaded = true
	if len(b.pending) > 0 {
		s.scheduleDigestLocked(time.Now())
	}
	b.mu.Unlock()
}

// Update one outbox delta under relays.mu. Callers may hold supervise.mu, so relay code acquires no scheduler lock.
func (s *Service) updateSupervisePending(change func(map[string]superviseSignal)) bool {
	return s.superviseOutbox().Register(context.Background(), func(pending map[string]superviseSignal) bool { change(pending); return true }) == nil
}

// Use the CAS winner for both dispatch and its timer.
func (s *Service) savedStop(g superviseSignal) superviseSignal {
	s.superviseOutbox().Read(context.Background(), func(_ map[string][]relayMsg, pending map[string]superviseSignal) {
		if saved := pending[g.id()]; saved.Key != "" {
			g = saved
		}
	})
	return g
}

// superviseOutbox is what supervision still has to say, with the queues its messages wait in.
func (s *Service) superviseOutbox(candidate ...*relayState) relay.Outbox[relayMsg, superviseSignal] {
	return relayOutbox(s, func(st *relayState) *map[string]superviseSignal { return &st.SupervisePending }, candidate...)
}

// relayOutbox is the outbox of the feature that has its record at in.
func relayOutbox[R any](s *Service, in func(*relayState) *map[string]R, candidate ...*relayState) relay.Outbox[relayMsg, R] {
	st := &s.relays.st
	if len(candidate) > 0 {
		st = candidate[0]
	}
	return relay.NewOutbox(&s.relays.mu, relayQueues{s}, relayRecord[R]{st, in})
}

// relayRecord is what one feature has saved in st beside the queues (relay.Record).
type relayRecord[R any] struct {
	st *relayState
	in func(*relayState) *map[string]R
}

func (r relayRecord[R]) Entries() map[string]R           { return *r.in(r.st) }
func (r relayRecord[R]) SetEntries(entries map[string]R) { *r.in(r.st) = entries }

// relayQueues is every queue of the relay state, as conversation/relay works on them (relay.Queues).
type relayQueues struct{ s *Service }

func (q relayQueues) Load(ctx context.Context) bool       { return q.s.relayLocked(ctx) }
func (q relayQueues) All() map[string][]relayMsg          { return q.s.relays.st.Queue }
func (q relayQueues) SetAll(queues map[string][]relayMsg) { q.s.relays.st.Queue = queues }
func (q relayQueues) Sending(to string) bool              { return q.s.relays.sending.Sending(to) }
func (q relayQueues) Held(to string) bool                 { return q.Sending(to) || q.s.relays.replacingLocked(to) }
func (q relayQueues) Unsure(m relayMsg) bool              { return m.Withdrawn || !m.DoubtedAt.IsZero() }
func (q relayQueues) Tried(m relayMsg) bool               { return isRelayHeadPinned(m) }
func (q relayQueues) Save() error                         { return q.s.saveRelayLocked() }
func (q relayQueues) SaveSoon()                           { q.s.saveRelayBestEffortLocked() }
func (q relayQueues) SaveWithin(ctx context.Context) error {
	_, err := q.s.commitRelayLocked(ctx, q.s.relays.st)
	return err
}
func (q relayQueues) Left(to string, gone ...relayMsg) {
	b := &q.s.relays
	for _, m := range gone {
		b.tries.Settled(relayMsgID(to, m))
	}
	if len(q.All()[to]) == 0 {
		b.clearRetryLocked(to)
	}
}

// superviseMail reads supervision's messages among the queued ones (supervisequeue.Mail).
type superviseMail struct{}

func (superviseMail) Ours(m relayMsg) bool { return m.Tool == superviseTool }
func (superviseMail) Signals(m relayMsg) ([]superviseSignal, bool) {
	return decodeDigestSignals(m.Signals)
}
func (superviseMail) Struck(m relayMsg) bool { return m.Withdrawn }
func (superviseMail) Carrying(m relayMsg, signals []superviseSignal) relayMsg {
	m.Signals = encodeDigestSignals(signals)
	return m
}
func (w superviseMail) Strike(m relayMsg, replay []superviseSignal) relayMsg {
	m.Withdrawn = true
	return w.Carrying(m, replay)
}

// Require a matching durable row before sending or acknowledging any member of the digest.
func (s *Service) supervisePendingDurably(list []superviseSignal) bool {
	for _, g := range list {
		if _, valid := s.agentSendReplyStillValid(g, false); !valid {
			return false
		}
	}
	if s.store() == nil {
		return true
	}
	missing := false
	return s.superviseOutbox().Read(context.Background(), func(_ map[string][]relayMsg, pending map[string]superviseSignal) {
		missing = slices.ContainsFunc(list, func(g superviseSignal) bool {
			cur, ok := pending[g.id()]
			return !ok || cur.Key != g.Key || !sameJobWake(cur, g)
		})
	}) && !missing
}

// Only the reservation that read a pending row can retire it.
func stopOwnership(g superviseSignal) supervisequeue.Owner {
	return supervisequeue.Ownership(g.Generation, g.To, g.Recipient)
}
func sameStopOwner(a, b superviseSignal) bool { return stopOwnership(a) == stopOwnership(b) }

// ackSupervisePendingLocked removes exactly these stretches while relays.mu is held and the queue is saved atomically.
func ackSupervisePendingLocked(pending map[string]superviseSignal, list []superviseSignal) {
	supervisequeue.Ack(pending, list, signalIdentity, func(row, ack superviseSignal) bool {
		if !isStop(row) {
			return sameJobWake(row, ack)
		}
		owner := stopOwnership(row)
		return sameStopOwner(row, ack) || ack.reservedFrom != nil && owner == *ack.reservedFrom
	}, removeStopAncestors)
}

func removeStopAncestors(g superviseSignal, keys []string) superviseSignal {
	trimmed := trimStopLineage(g, keys)
	if len(trimmed.PendingPredecessors) != len(g.PendingPredecessors) {
		trimmed.Untold = false
	}
	return trimmed
}

func trimStopLineage(g superviseSignal, keys []string) superviseSignal {
	g.PendingPredecessors = slices.DeleteFunc(slices.Clone(g.PendingPredecessors), func(k string) bool { return slices.Contains(keys, k) })
	return g
}

// Under supervise.mu for stops, apply the very same intent to both books.
func (s *Service) retirePending(list []superviseSignal) bool {
	for _, g := range list {
		if g.Kind == sigAllStopped {
			ackSupervisePendingLocked(s.supervise.pending, []superviseSignal{g})
		}
	}
	b := &s.supervise
	return s.settlingOutbox(func(book map[string]bool) {
		for _, g := range list {
			if g.leaderReceipt {
				recordStops(book, supervisequeue.LeaderStop, []superviseSignal{g}, g.To, relayMsg{OnceID: g.leaderAttempt, At: g.Generation}, "")
			} else if g.deliveredID != "" {
				recordStops(book, supervisequeue.DeliveredStop, []superviseSignal{g}, g.To, relayMsg{OnceID: g.deliveredID}, "")
			}
		}
	}).Commit(context.Background(), func(p map[string]superviseSignal) { ackSupervisePendingLocked(p, list) }, func(p map[string]superviseSignal) {
		if slices.ContainsFunc(list, isStop) {
			b.init()
			supervisequeue.PublishRetirements(b.pending, p, list, signalIdentity, isStop, sameStopOwner, b.forgetToldLocked)
		}
	}) == nil
}

func (s *Service) ackSupervisePending(list []superviseSignal) {
	if len(list) == 0 {
		return
	}
	b := &s.supervise
	stops := slices.ContainsFunc(list, isStop)
	if stops {
		b.mu.Lock()
	}
	if !s.retirePending(list) {
		for _, g := range list {
			if g.Kind == sigAllStopped {
				at := time.Now().Add(s.superviseTimings().urgent)
				b.retiring.Defer(g.id(), g.Key, g, at)
				s.armDigestLocked(at)
			}
		}
	}
	if stops {
		b.mu.Unlock()
	}
	s.applyReplyWakes(nil, s.tasks.replyWaits.Retire(replyNotices(list), time.Now()))
}

const startUnknownDetail = "启动结果还没确认；待办会按 creation_id 补联，不要重复开 Agent" // i18n-ignore: legacy supervisor diagnostic
// legacyStartUnknownMessage identifies only an unambiguous legacy provisional-start notice. A mixed rendered digest
// has multiple task entries and cannot be withdrawn wholesale without risking a genuine later stop.
func legacyStartUnknownMessage(text, todoID string) bool {
	return strings.Contains(text, todoID) && strings.Contains(text, startUnknownDetail) && strings.Count(text, "任务「") <= 1 // i18n-ignore: legacy rendered entry marker
}

// legacyIdleMessage identifies only a one-entry pre-structured idle. A mixed legacy digest has no exact way to rebuild
// its other members, so it stays queued rather than risking an unrelated stop or a genuine later decision.
func legacyIdleMessage(text, todoID string) bool {
	return strings.Contains(text, todoID) && strings.Contains(text, "Agent 停下了，但没做完") && strings.Count(text, "任务「") <= 1 // i18n-ignore: legacy rendered idle and entry markers
}

// startUnknownArmed reports whether any durable or in-memory form still needs retraction. The read-only check keeps
// repeated sightings of an already-recognized done session from writing an empty acknowledgment on every sync.
func (s *Service) startUnknownArmed(g superviseSignal) bool {
	exact := func(candidate superviseSignal) bool {
		return candidate.Todo == g.Todo && candidate.Kind == g.Kind && candidate.Key == g.Key
	}
	pendingMatch := func(candidate superviseSignal) bool {
		return exact(candidate) || slices.Contains(candidate.PendingPredecessors, g.Key)
	}
	b := &s.supervise
	b.mu.Lock()
	armed := pendingMatch(b.pending[g.id()])
	for _, queue := range b.queued {
		for _, candidate := range queue {
			armed = armed || exact(candidate)
		}
	}
	b.mu.Unlock()
	if armed {
		return true
	}
	if !s.superviseOutbox().Read(context.Background(), func(queues map[string][]relayMsg, pending map[string]superviseSignal) {
		armed = pendingMatch(pending[g.id()])
		for _, queue := range queues {
			for _, msg := range queue {
				signals, structured := decodeDigestSignals(msg.Signals)
				// A legacy text queue has no structured key: only its unambiguous provisional-start text is retractable.
				armed = armed || !structured && legacyStartUnknownMessage(msg.Text, g.Todo) || slices.ContainsFunc(signals, exact)
			}
		}
	}) || armed {
		return true // also when the store is unreadable: it cannot prove that retraction is a no-op
	}
	turns := &s.tasks.turns
	turns.mu.Lock()
	defer turns.mu.Unlock()
	if !s.turnsReadLocked(context.Background()) {
		return true // an unloaded or unreadable ledger cannot prove that retraction is a no-op
	}
	if entry, ok := turns.doc.Turns[g.Todo]; ok && entry.Signal != nil {
		sig := entry.Signal
		return sig.Kind == g.Kind && sig.Key == g.Key && sig.Told == nil
	}
	return false
}

// retractStartUnknown retires the provisional start result once its exact session has been linked. A newer unjudged
// stop on the same task has another key and remains pending; queued mixed digests keep and regather their other signals.
func (s *Service) retractStartUnknown(ctx context.Context, todoID string) bool {
	return s.retractStartUnknowns(ctx, []string{todoID})
}

// retractStartUnknowns serializes a whole confirmation batch with durable restoration and digest admission. Otherwise
// restoreSupervisePending can snapshot the old outbox before cleanup and insert that snapshot after it, or a digest can
// slip between two confirmed ids. pendingLoadMu precedes dedupMu, matching simulateSupervisionRestart.
func (s *Service) retractStartUnknowns(ctx context.Context, todoIDs []string) bool {
	b := &s.supervise
	b.pendingLoadMu.Lock()
	defer b.pendingLoadMu.Unlock()
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	for _, todoID := range todoIDs {
		if !s.retractStartUnknownLocked(ctx, todoID) {
			return false
		}
	}
	return true
}
func (s *Service) retractStartUnknownLocked(ctx context.Context, todoID string) bool {
	g := superviseSignal{Todo: todoID, Kind: sigUnjudged, Key: "start-unknown@" + todoID}
	// sendDigest holds dedupMu through queueDigest. Confirmation therefore either precedes a new digest's snapshot or
	// waits for its queue admission and retracts that message too; a post-confirmation queue cannot slip between them.
	if !s.startUnknownArmed(g) {
		return true
	}
	// Persist the exact ledger receipt before discarding every other durable form. A read/write failure leaves the
	// outbox, queue and in-memory signal available for a later exact-session sync or watchTurn to retry.
	if !s.turnsToldDurably(ctx, []superviseSignal{g}) {
		return false
	}
	s.retractSuperviseSignalLocked(g)
	return true
}

// retractSuperviseSignalLocked removes exactly g from pending and queue-admitted supervision. The caller holds
// dedupMu, so no new digest can be admitted between the key scan and the queue write. unsent: a queued message that
// carried g left its queue before any send of it began, and none whose send is under way or in doubt carried it too.
func (s *Service) retractSuperviseSignalLocked(g superviseSignal) (unsent bool) {
	b := &s.supervise
	b.mu.Lock()
	b.init()
	ackSupervisePendingLocked(b.pending, []superviseSignal{g})
	for to, queue := range b.queued {
		found := false
		for _, candidate := range queue {
			found = found || candidate.Todo == g.Todo && candidate.Kind == g.Kind && candidate.Key == g.Key
		}
		if found {
			b.setQueuedLocked(to, nil)
		}
	}
	b.mu.Unlock()
	// Queue removal, exact outbox acknowledgment and regathering the rest share each relay-state write. Do not hold
	// supervise.mu across that I/O; a newer durable stretch with the same id wins over anything regathered here.
	replay := map[string]superviseSignal{}
	update := func(pending map[string]superviseSignal, _ []superviseSignal, regather []superviseSignal) bool {
		before, had := pending[g.id()]
		beforeLen := len(pending)
		ackSupervisePendingLocked(pending, []superviseSignal{g})
		after, ok := pending[g.id()]
		changed := len(pending) != beforeLen || had && (!ok || !slices.Equal(before.PendingPredecessors, after.PendingPredecessors))
		for _, candidate := range regather {
			cur, exists := pending[candidate.id()]
			if !exists {
				cur = candidate
				pending[candidate.id()] = cur
				changed = true
			}
			replay[candidate.id()] = cur
		}
		return changed
	}
	conversations := s.queuedConversations(context.Background())
	if len(conversations) == 0 {
		s.updateSupervisePending(func(pending map[string]superviseSignal) { update(pending, nil, nil) })
	}
	left, open := 0, 0
	for _, to := range conversations {
		n, taken := s.dropQueuedSupervisionSignalAtomic(to, g, update)
		left, open = left+n, open+len(taken)-n // a struck message stays for the send under way (supervisequeue.Dropped)
	}
	b.mu.Lock()
	for id, candidate := range replay {
		if _, exists := b.pending[id]; !exists {
			b.pending[id] = candidate
		}
	}
	if len(b.pending) > 0 {
		s.scheduleDigestLocked(time.Now())
	}
	b.mu.Unlock()
	return left > 0 && open == 0
}

func isTurnScopedReport(g superviseSignal) bool {
	return g.Kind == sigReport && g.DeliveryAssociationPR == "" && supervisequeue.TurnScopedReportKey(g.Key)
}

func isTurnScopedIdle(g superviseSignal) bool {
	return g.Kind == sigIdle && !g.decisionHandback() && !g.supervisorFollowUp()
}

func signalTurnTime(g superviseSignal) time.Time {
	return supervisequeue.SignalTurnTime(g.Kind == sigReport, g.Kind == sigIdle, g.Key, g.LatestReportAt, g.At)
}

// turnScoped is g as the turn ledger's handled marks read it.
func turnScoped(g superviseSignal) supervisequeue.TurnScoped {
	report := isTurnScopedReport(g)
	return supervisequeue.NewTurnScoped(g.Todo, g.Key, report, !report && isTurnScopedIdle(g), signalTurnTime(g), g.At)
}

// retractSupervisedIdle retires every idle stretch and prior-turn report that exists when an agent resumes. The
// turn-ledger receipt lands before any other durable form is discarded, so a restart cannot replay an idle or stale
// report that was only recorded there. A later signal has a new key and stays pending; mixed queue messages keep and
// regather their unrelated signals. False leaves every durable form available for retry when the ledger cannot be
// read or written. What still waited is kept as taken back, not as told (turnSignal.TakenBack): a start heard late
// leaves the same turn at rest, and its judgment, put back, tells the supervisor what nobody got (#42491).
func (s *Service) retractSupervisedIdle(ctx context.Context, t Todo) bool {
	mid, sid := codereview.TurnStartSourceFrom(ctx) // the agent whose turn started (taskWorking)
	return s.retractSupervisedTurnSignals(ctx, t.ID, supervisequeue.StartRetraction(supervisequeue.ScopedTurnAgent(len(t.Agents), s.canonical(mid), sid)))
}

// retractSupervisedTurnSignals retracts pending/queued/outbox sigIdle and turn-scoped sigReport signals for todoID
// belonging to the prior/same turn, as r says (supervisequeue.TurnRetraction.Retires): a directive's retraction only
// those emitted at or before its cutoff, so newer reports emitted after the supervisor directive stay pending; a start's
// (working resume) not the reports emitted after their agent's latest directive whose turn has not yet ended. One for
// one agent leaves what the task's other agents said (#48903).
func (s *Service) retractSupervisedTurnSignals(ctx context.Context, todoID string, r supervisequeue.TurnRetraction) bool {
	b, fromDirective := &s.supervise, r.Directive()
	// A restore holds pendingLoadMu from its durable snapshot through insertion. Take it before dedupMu, matching
	// retractStartUnknowns and simulateSupervisionRestart, so an older snapshot cannot land after this retraction.
	b.pendingLoadMu.Lock()
	defer b.pendingLoadMu.Unlock()
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	turns := &s.tasks.turns
	turns.mu.Lock()
	if !s.turnsReadLocked(ctx) {
		turns.mu.Unlock()
		return false
	}
	// What the ledger has now, read under its lock: the directives are never changed in place.
	entry, whole, byAgent := turns.doc.Turns[todoID], turns.doc.Directives[todoID], turns.doc.AgentDirectives[todoID]
	var ledgerSig *turnSignal
	if entry.Signal != nil {
		cp := *entry.Signal
		ledgerSig = &cp
	}
	turnAgent := supervisequeue.NewTurnAgent(s.canonical(entry.Machine), entry.Session)
	shouldRetract := func(g superviseSignal) bool {
		if g.Todo != todoID {
			return false
		}
		agent, repAt := s.signalAgent(g, entry), signalTurnTime(g)
		return r.Retires(turnScoped(g).Of(agent), g.Kind == sigIdle && !g.decisionHandback(), g.supervisorFollowUp(), func() bool {
			// On working resume, preserve a report emitted AFTER a supervisor directive if no turn has ended since
			// that report (e.g. a delayed taskWorking callback for the turn initiated by the directive).
			directiveAt := supervisequeue.TurnDirectiveCutoff(whole, byAgent, agent)
			return !directiveAt.IsZero() && repAt.After(directiveAt) && !supervisequeue.TurnEnded(turnAgent, entry.State != turnBefore, entry.At, agent, repAt)
		})
	}
	type signalRef struct {
		id  string
		key string
	}
	collected := map[signalRef]superviseSignal{}
	collect := func(g superviseSignal) bool {
		if shouldRetract(g) {
			collected[signalRef{id: g.id(), key: g.Key}] = g
			return true
		}
		return false
	}
	if ledgerSig != nil {
		collect(superviseSignal{Todo: todoID, Kind: ledgerSig.Kind, Key: ledgerSig.Key, Machine: ledgerSig.Machine, Session: ledgerSig.Session, Recipient: ledgerSig.Recipient})
	}
	turns.mu.Unlock()
	// waits are the signals that still gather: no digest took them, so no send of them is under way (a digest holds
	// dedupMu, a leader's send in the background keeps its signals out of pending). Before the durable pending is
	// merged nothing was sent by this manager, and the stored signals say the same.
	waits, rest := map[[2]string]bool{}, []superviseSignal(nil) // rest: what the struck messages tell besides
	b.mu.Lock()
	gathers := !b.pendingLoaded
	for _, g := range b.pending {
		waits[[2]string{g.Kind, g.Key}] = collect(g) || waits[[2]string{g.Kind, g.Key}]
	}
	for _, queue := range b.queued {
		for _, g := range queue {
			collect(g)
		}
	}
	b.mu.Unlock()
	s.superviseOutbox().Read(context.Background(), func(queues map[string][]relayMsg, pending map[string]superviseSignal) {
		for _, g := range pending {
			waits[[2]string{g.Kind, g.Key}] = collect(g) && gathers || waits[[2]string{g.Kind, g.Key}]
		}
		for _, queue := range queues {
			for _, msg := range queue {
				signals, structured := decodeDigestSignals(msg.Signals)
				if !structured && legacyIdleMessage(msg.Text, todoID) {
					collect(superviseSignal{Todo: todoID, Kind: sigIdle, Key: "legacy-idle@" + todoID, At: msg.At})
				}
				rest = append(rest, supervisequeue.StruckRest(signals, collect)...)
			}
		}
	})
	refs := make([]signalRef, 0, len(collected))
	for ref := range collected {
		refs = append(refs, ref)
	}
	slices.SortFunc(refs, func(a, b signalRef) int {
		if c := strings.Compare(a.id, b.id); c != 0 {
			return c
		}
		return strings.Compare(a.key, b.key)
	})
	var old, told, back []superviseSignal
	for _, ref := range refs {
		g := collected[ref]
		old = append(old, g)
		if isTold, isBack := supervisequeue.RetractedStop(fromDirective, waits[[2]string{g.Kind, g.Key}], ledgerSig != nil && ledgerSig.TakenBack && ledgerSig.matches(g)); isBack {
			back = append(back, g)
		} else if isTold {
			told = append(told, g)
		}
	}
	if !s.turnsToldDurably(ctx, told, back...) {
		return false
	}
	back = back[:0]
	for _, g := range old {
		if s.retractSuperviseSignalLocked(g) && !fromDirective {
			back = append(back, g)
		}
	}
	if len(back)+len(rest) > 0 {
		// Queued where a restart keeps it counted as told: taken out before any send began, nobody got it. Its
		// reservation in the deduplication history goes first, or the same words would count as said when the
		// judgment is put back; while that cannot be written the stop stays told, as the ledger has it. So it is
		// with the rest of a struck message, which is gathered again: what another agent or another task said.
		if err := s.forgetWithdrawnStops(ctx, back, rest...); err != nil {
			s.logf("task %s: could not release its queued stop's deduplication entry; it stays told: %v", todoID, err)
		} else if !s.turnsWithdrawnDurably(ctx, back) {
			s.logf("task %s: could not note that its queued stop was taken back; it stays told", todoID)
		}
	}
	return true
}

// toldStartUnknownIDs returns provisional starts whose confirmation receipt survived the old process. The caller
// decides whether to reconcile only these durable receipts or add current exact creation ids too. Before the ledger's
// first ordinary read, inspect its stored document without loading the book: loading also restores quiet-turn marks
// and publishes their rows, while this recovery scan must not change that lazy projection's ordering.
func (s *Service) toldStartUnknownIDs(ctx context.Context) ([]string, bool) {
	turns := &s.tasks.turns
	turns.mu.Lock()
	defer turns.mu.Unlock()
	doc := turns.doc
	if !turns.loaded {
		st := s.store()
		if st == nil {
			return nil, true
		}
		found, err := st.Setting(ctx, taskTurnsKey, &doc)
		if err != nil {
			s.logf("task turns: %v", err)
			return nil, false
		}
		if !found {
			return nil, true
		}
	}
	var ids []string
	for id, entry := range doc.Turns {
		if sig := entry.Signal; sig != nil && sig.Kind == sigUnjudged && sig.Key == "start-unknown@"+id && sig.Told != nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, true
}

// retractToldStartUnknowns runs before restoreSupervisePending takes its snapshot. Taking the same
// pendingLoadMu → dedupMu order as every other retraction keeps a concurrent restore or digest from reinserting it.
func (s *Service) retractToldStartUnknowns(ctx context.Context) bool {
	ids, ok := s.toldStartUnknownIDs(ctx)
	return ok && s.retractStartUnknowns(ctx, ids)
}

// retractConfirmedStartUnknowns reconciles every start whose exact outcome is already known before a session-list
// drain or digest can deliver an old signal. A persisted told receipt is confirmation even when the task Agent is
// listed by another computer or no relay message is queued; a non-offline creation id also confirms before the
// asynchronous auto-link write. False holds the drain so an unreadable relay or ledger cannot get a second chance to
// deliver the stale start result before retraction.
func (s *Service) retractConfirmedStartUnknowns(ctx context.Context, sessions []proto.Session) bool {
	if !s.superviseOutbox().Read(context.Background(), func(map[string][]relayMsg, map[string]superviseSignal) {}) {
		return false // drainRelays must not get a second, successful read before retraction.
	}
	ids, ok := s.toldStartUnknownIDs(ctx)
	if !ok {
		return false
	}
	confirmed := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		confirmed[id] = struct{}{}
	}
	for _, session := range sessions {
		if session.Status == proto.StatusOffline {
			continue
		}
		if id := session.CreationID(); id != "" {
			confirmed[id] = struct{}{}
		}
	}
	ids = ids[:0]
	for id := range confirmed {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return s.retractStartUnknowns(ctx, ids)
}

// replaceSupervisePending atomically turns an undelivered leader signal into the escalation that replaces it.
func (s *Service) replaceSupervisePending(old, next superviseSignal) {
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		if cur, ok := pending[old.id()]; ok && cur.Key == old.Key {
			delete(pending, old.id())
			pending[next.id()] = next
		}
	})
}

// forgetSupervisePending removes signals answered or silenced elsewhere, whether or not they were restored in memory.
// A working/review sweep calls this even when the outbox has no matching entry; do not turn those no-ops into writes.
func (s *Service) forgetSupervisePending(keys ...string) {
	s.dropSupervisePending(func(id string) bool { return slices.Contains(keys, id) })
}

func (s *Service) dropSupervisePending(match func(id string) bool) {
	s.superviseOutbox().Settle(context.Background(), func(pending map[string]superviseSignal) bool {
		before := len(pending)
		maps.DeleteFunc(pending, func(id string, _ superviseSignal) bool { return match(id) })
		return len(pending) != before
	})
}

// forgetSupervisePendingPrefix removes any durable outbox entries whose signal id begins with prefix.
func (s *Service) forgetSupervisePendingPrefix(prefix string) {
	s.dropSupervisePending(func(id string) bool { return strings.HasPrefix(id, prefix) })
}

// superviseTimings are how supervision messages gather and space out (Service.superviseTimes; a zero field: the
// package's superviseGather, superviseEvery or superviseUrgentEvery).
type superviseTimings struct {
	gather, every, urgent time.Duration
	// cooldown: how long routine signals for a conversation wait after a supervision message went to it (zero:
	// routineCooldown's default).
	cooldown time.Duration
}

// superviseTimings are s's own timings, the package's for each one it does not set. Tests set them on their Service
// (SetSuperviseTimings as it is made), so that a digest timer left over from one test never reads another test's.
func (s *Service) superviseTimings() superviseTimings {
	p := s.superviseTimes
	if p.gather <= 0 {
		p.gather = superviseGather
	}
	if p.every <= 0 {
		p.every = superviseEvery
	}
	if p.urgent <= 0 {
		p.urgent = superviseUrgentEvery
	}
	return p
}
func superviseGatherAt(g superviseSignal, gather time.Duration) time.Time {
	if g.Kind == sigIdle && g.Handoff || g.TaskResultID != "" {
		return g.At
	}
	return g.At.Add(gather)
}

// digestWait is how long until the pending signals are due (false: none): most wait p.gather after they came, and
// p.every after the last message (last; zero: none yet), except an immediate one (custodyClass: Return or Decision).
func digestWait(now, last time.Time, pending []superviseSignal, p superviseTimings) (time.Duration, bool) {
	return digestWaitWithUrgency(now, last, pending, p, false)
}

// The legacy scheduler ignores cached urgency verdicts when the digest policy is off.
func digestWaitWithUrgency(now, last time.Time, pending []superviseSignal, p superviseTimings, digestEnabled bool) (time.Duration, bool) {
	var due supervisequeue.DigestDue
	var cooldown time.Time
	if !last.IsZero() {
		cooldown = last.Add(p.every)
	}
	for _, g := range pending {
		atOnce := g.immediate() || (digestEnabled && g.digestAtOnce())
		due.Add(superviseGatherAt(g, p.gather), g.hold.Due(g.NotBefore), cooldown, g.batchUntil, atOnce)
	}
	return due.Wait(now)
}

// Schedule a newly observed stretch unless it was already told.
func (s *Service) signal(g superviseSignal) {
	if s.interceptAgentWaitReview(g) {
		return
	}
	s.signalReplacing(nil, g)
}

// signalReplacing records g and, when old is still pending, atomically replaces that older stretch in the outbox.
// It reports whether the outbox write succeeded, or for one that only asks (askOnly) whether it would be added.
func (s *Service) signalReplacing(old *superviseSignal, g superviseSignal) bool {
	if !s.supervisionAllowed(context.Background(), g) {
		return false // the mode drops it (off, or a routine check under outcomes): nothing is gathered, scheduled or told (supervise_switch.go)
	}
	if g.Todo != "" {
		if t, ok := s.todoNow(g.Todo); ok && s.reporterStopped(context.Background(), t.Origin) {
			return false // /stop silences the reporting task's notices on every route until the user speaks again (#3308)
		}
	}
	if g.level() == supervisionInfo && g.Kind != sigParkedSummary {
		return false // Progress is already recorded on the task card; it never wakes the assistant.
	}
	if g.At.IsZero() {
		g.At = time.Now()
	}
	if g.Rewound.IsZero() && s.turnSignalSuppressed(context.Background(), g) {
		return false
	}
	s.restoreSupervisePending(context.Background())
	g, allowed := s.taskResultReviewSignal(context.Background(), g)
	if !allowed {
		return false
	}
	b := &s.supervise
	if turnSignalKind(g) && !g.Handoff && g.Rewound.IsZero() {
		if told, held := s.turnSignalled(g); told {
			// How its turn ended was told already, by this manager or by the one before a restart (task_turns.go).
			b.mu.Lock()
			b.init()
			b.sent[g.id()] = g.Key
			b.mu.Unlock()
			return false
		} else if held {
			return false // still owed: told once the ledger has it
		}
	}
	return s.queueSignalReplacing(old, g)
}

// queueSignal only adds a validated signal to the in-memory digest. It does not change the turn ledger.
func (s *Service) queueSignal(g superviseSignal) {
	s.queueSignalReplacing(nil, g)
}

// preserveIdleHandoff lets a newer turn idle replace the handoff's key without erasing the undelivered decision.
func preserveIdleHandoff(cur, next superviseSignal) superviseSignal {
	if cur.Kind == sigIdle && next.Kind == sigIdle && cur.Handoff && !next.Handoff {
		next.Handoff = true
		next.Detail = cur.Detail
	}
	return next
}

// Wait briefly for a turn-end signal so it and the report can share a single digest entry.
var reportStopHold = 2 * time.Minute

// activeAutoReviewDeadlines returns effective deadlines for todos with an actively running auto-review.
// Callers MUST invoke this before locking s.supervise.mu (lock order: todos.mu -> supervise.mu).
func (s *Service) activeAutoReviewDeadlines(now time.Time, fallbackTimeout time.Duration) map[string]time.Time {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var out map[string]time.Time
	for id, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Supervision == nil || t.Supervision.AutoReview == nil {
			continue
		}
		a := t.Supervision.AutoReview
		if !codereview.IsActivelyRunning(a.State, a.StartedAt, a.DeadlineAt, now, fallbackTimeout) {
			continue
		}
		until := a.DeadlineAt
		if until.IsZero() {
			until = a.StartedAt.Add(fallbackTimeout)
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[id] = until
	}
	return out
}
func (s *Service) holdDoneReportForAutoReview(todoID string, until time.Time) {
	if todoID == "" || until.IsZero() {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	var updated []string
	for id, g := range b.pending {
		if g.Todo == todoID && g.Kind == sigReport && g.Report == upReportDone && g.NotBefore.Before(until) {
			g.NotBefore = until
			b.pending[id] = g
			updated = append(updated, id)
		}
	}
	if len(updated) > 0 {
		s.updateSupervisePending(func(pending map[string]superviseSignal) {
			for _, id := range updated {
				if cur, ok := pending[id]; ok && cur.NotBefore.Before(until) {
					cur.NotBefore = until
					pending[id] = cur
				}
			}
		})
	}
	b.mu.Unlock()
}
func (s *Service) dropDoneReportForAutoReview(todoID string) {
	if todoID == "" {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	for id, g := range b.pending {
		if g.Todo == todoID && g.Kind == sigReport && g.Report == upReportDone {
			delete(b.pending, id)
		}
	}
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		for id, cur := range pending {
			if cur.Todo == todoID && cur.Kind == sigReport && cur.Report == upReportDone {
				delete(pending, id)
			}
		}
	})
	b.mu.Unlock()
}

// releaseReportsLocked: g ends its task's turn, so the reports of that task held for it (reportStopHold) are due now
// and go out with it. It returns their ids for the durable outbox; s.supervise.mu is held.
func (s *Service) releaseReportsLocked(g superviseSignal) []string {
	if !turnSignalKind(g) || g.Todo == "" {
		return nil
	}
	b := &s.supervise
	var ids []string
	for id, cur := range b.pending {
		if cur.Kind == sigReport && cur.Todo == g.Todo && !cur.NotBefore.IsZero() {
			cur.NotBefore = time.Time{}
			b.pending[id] = cur
			ids = append(ids, id)
		}
	}
	return ids
}

// queueSignalReplacing also removes the older stretch it supersedes from the durable outbox.
func (s *Service) queueSignalReplacing(old *superviseSignal, g superviseSignal) bool {
	if !s.supervisionAllowed(context.Background(), g) {
		return false // the same for a signal that skipped signal (supervise_switch.go)
	}
	if g.Kind != sigAsk {
		g = s.currentSupervisorSignal(g)
	}
	currentSupervisor := ""
	if g.Kind == sigReview && g.Recipient == "" {
		if t, ok := s.todoNow(g.Todo); ok && t.Supervision != nil {
			currentSupervisor = t.Supervision.Supervisor
		}
	}
	if g.At.IsZero() {
		g.At = time.Now()
	}
	b := &s.supervise
	verified := ""
	if g.Kind == sigAllStopped {
		cfg := s.settings(context.Background())
		g.hold = g.hold.RememberRoute(g.To, cfg.BackgroundSupervisor)
		b.mu.Lock()
		other := cmp.Or(b.pending[g.id()].Key, b.taken[g.id()], b.sent[g.id()])
		b.mu.Unlock()
		if s.verifyStop(g, other) {
			verified = other
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	var valid bool
	if g, valid = s.agentSendReplyStillValid(g, false); !valid {
		return false // a newer send registered before this completed batch reached the gather
	}
	if g.Kind == sigReport && g.GenerationKey == "" {
		if !s.superviseOutbox().Read(context.Background(), func(_ map[string][]relayMsg, saved map[string]superviseSignal) {
			g.GenerationKey = supervisequeue.ReportGeneration(g.Todo, g.id(), g.Key, func(id string) (string, bool) {
				cur, ok := saved[id]
				if !ok || cur.Key == g.Key {
					return cur.Key, false
				}
				_, waiting := b.pending[id]
				open := supervisequeue.OpenLeaders(s.legacyBackgroundTold().Record().Entries(), leaderEvent)
				return cur.Key, !waiting || supervisequeue.BoundReport(s.store(), superviseDedupKey, open, cur.Todo, id, cur.Key, cur.At, readFingerprint)
			})
		}) {
			_, g.GenerationKey = supervisequeue.EventFingerprint(g.Todo, g.id(), g.Key)
		}
	}
	// Source-backed events need a durable receipt. Their fingerprints deduplicate delivery even
	// after the digest has dequeued the signal and the source retries its cursor write.
	sourceBacked := g.BgJob != nil || g.Kind == sigAcceptanceRecheck || g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.PREventID != "" || g.inboxForwardFailed()
	current, waits := b.pending[g.id()]
	other := cmp.Or(current.Key, b.taken[g.id()], b.sent[g.id()])
	if g.Kind == sigAllStopped && !supervisequeue.MayReplaceStop(g.Key, other, current.PendingPredecessors, verified == other) {
		return false
	}
	if g.Untold && waits || !g.Untold && (b.sent[g.id()] == g.Key || b.taken[g.id()] == g.Key) && !sourceBacked && g.Key != "" {
		return false // told, or being told by the digest that took it (#17838); or rewound, and its task raised it anew
	}
	if g.askOnly {
		return true
	}
	var absorbedIDs []string
	if cur, ok := b.pending[g.id()]; ok {
		if g.Kind == sigAllStopped && cur.Key == g.Key {
			// An observer may have captured the row before a predecessor ACK.
			g.PendingPredecessors = nil
		}
		g = s.mergeAgentSendReplyPoliciesLocked(cur, g)
		if g.Kind == sigOutageRecovery && g.Outage != nil {
			g = joinOutageRecovery(cur, g)
		} else if g.Kind == sigFailed {
			if cur.Key != g.Key && newerFailedSignal(cur, g) {
				return false // a restored or delayed old attempt cannot replace the newer pending one
			}
			if cur.Key == g.Key {
				g.At = cur.At // the same failed attempt keeps its queue position and delivery generation
				g.Generation = cmp.Or(g.Generation, cur.Generation)
				g.NotBefore = cmp.Or(g.NotBefore, cur.NotBefore)
			}
		} else if g.Kind == sigReport {
			// Keep the queue position and the newer report's own timestamp.
			g = joinReports(cur, g)
			g.At = cur.At
		} else if g.Key == cur.Key || (g.Kind != sigParkedSummary && g.Kind != sigAgentSendReplies) {
			g.At = cur.At // still waiting: it keeps its place; a new summary day or batch keeps its own date
		}
		g = g.mergeWait(cur)
		g.Ask = cmp.Or(g.Ask, cur.Ask)
		if g.Detail == "" && cur.Key == g.Key {
			g.Detail = cur.Detail // the watch's sight of what an event told already
		}
		if len(g.Deliveries) == 0 && cur.Key == g.Key {
			g.Deliveries = cur.Deliveries
		}
		if g.Recipient == "" && cur.Recipient != "" && cur.Key == g.Key &&
			(g.To == "" || g.To == cur.Recipient) &&
			(cur.To == "" || g.To == "" || cur.To == g.To) &&
			(currentSupervisor == "" || currentSupervisor == cur.Recipient) {
			g.Recipient = cur.Recipient
		}
		g = preserveIdleHandoff(cur, g)
		g.ParkWake = g.ParkWake || cur.ParkWake
		if g.Kind == sigInbox {
			if cur.Key != g.Key {
				g = joinInbox(cur, g) // more messages before the message went: the newest, with how many came
			} else {
				g.Inbox = cur.Inbox // the same message again: counted once
			}
		}
		if g.Kind == sigReport && cur.NotBefore.Before(g.NotBefore) {
			g.NotBefore = cur.NotBefore // either report can release the batch
		}
		g.batchTo, g.batchUntil = cur.batchTo, cur.batchUntil
	} else if g.Kind == sigOutageRecovery && g.Outage != nil {
		meta := g.Outage.clone()
		since := meta.Since
		if since.IsZero() {
			since = g.At.UTC()
		}
		if !since.After(b.lastOutageSince) {
			since = b.lastOutageSince.Add(time.Nanosecond)
		}
		b.lastOutageSince = since
		meta.Since = since
		g.Outage = meta
		if g.Key == "" {
			g.Key = outageSignalKey(meta.Provider, since)
		}
		g, absorbedIDs = absorbPendingOutageSiblingLocked(b, g)
	}
	held := s.releaseReportsLocked(g)
	stale := false
	persisted := (g.Kind != sigAllStopped || b.pendingLoaded) && s.updateSupervisePending(func(pending map[string]superviseSignal) {
		saved := pending[g.id()]
		if stale = g.Kind == sigAllStopped && !supervisequeue.MayReplaceStop(g.Key, saved.Key, saved.PendingPredecessors, verified == saved.Key); stale {
			return
		}
		for _, id := range held {
			if cur, ok := pending[id]; ok {
				cur.NotBefore = time.Time{}
				pending[id] = cur
			}
		}
		// sendDigest may already have taken the older stretch out of b.pending. Its durable outbox entry remains until
		// real delivery or queue admission, so it is the reliable evidence that this different Key replaces an unACKed one.
		if cur, ok := pending[g.id()]; ok {
			g = g.over(cur).mergeWait(cur)
			if g.Kind != sigAllStopped {
				g.PendingPredecessors = supervisequeue.RecordPredecessors(g.Key, nil, cur.Key, cur.PendingPredecessors)
			}
		}
		if old != nil {
			if cur, ok := pending[old.id()]; ok && cur.Key == old.Key {
				delete(pending, old.id())
			}
		}
		for _, id := range absorbedIDs {
			delete(pending, id)
		}
		pending[g.id()] = g
	})
	if stale {
		return false
	}
	if g.Kind == sigAllStopped {
		if persisted {
			original := g.Key
			g = s.savedStop(g)
			stale = original != g.Key
		}
		b.retiring.Supersede(g.id(), g.Key)
	}
	if !persisted && (g.Kind == sigAllStopped || !current.retrySave.IsZero()) {
		g.retrySave = time.Now().Add(s.superviseTimings().urgent)
	}
	b.pending[g.id()] = g
	s.scheduleDigestLocked(time.Now())
	return persisted && !stale
}

// releaseHolds lets the signals held for a recipient's turn go once list shows it out of that turn.
func (s *Service) releaseHolds(list []proto.Session) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, g := range b.pending {
		if h, ok := g.hold.Release(list); ok {
			g.hold = h
			if g.deadlineWake() {
				g.NotBefore = time.Time{}
				s.updateSupervisePending(func(p map[string]superviseSignal) {
					if p[id].Key == g.Key {
						p[id] = g
					}
				})
			}
			b.pending[id] = g
			s.scheduleDigestLocked(time.Now())
		}
	}
}

func (p supervisionDigestPolicy) wait(now, last time.Time, list []superviseSignal, timing superviseTimings) (time.Duration, bool) {
	if p.Enabled {
		return digestWaitForPolicy(now, list, timing)
	}
	return digestWaitWithBatch(now, last, list, timing, p.Batch)
}

// Both the timer and the dispatch check use the same per-key deadlines.
func (s *Service) scheduleDigestLocked(now time.Time) {
	b := &s.supervise
	policy := s.supervisionDigestPolicy(context.Background())
	b.syncBatchInterval(policy.Batch)
	list := slices.Collect(maps.Values(b.pending))
	list = slices.DeleteFunc(list, func(g superviseSignal) bool {
		if g.retrySave.IsZero() {
			return false
		}
		if !b.saving[g.id()] {
			s.armDigestLocked(g.retrySave)
		}
		return true
	})
	if wait, ok := policy.wait(now, b.last, list, s.superviseTimings()); ok {
		s.armDigestLocked(now.Add(wait))
	}
}

func (s *Service) retryDigestLocked(d time.Duration) {
	s.armDigestLocked(time.Now().Add(d))
}

func (s *Service) armDigestLocked(at time.Time) {
	b := &s.supervise
	if b.stopped || s.runCtx().Err() != nil || !s.autoSupervisionOn(context.Background()) {
		return
	}
	if b.timer != nil {
		if !b.timerAt.After(at) {
			return
		}
		b.timer.Stop()
	}
	b.timerAt = at
	b.timer = time.AfterFunc(time.Until(at), s.runDigestTimer)
}

// runDigestTimer runs a timer-scheduled digest while supervision timers remain active. Checking b.stopped under
// b.digestMu closes the window where a timer fired just before stopSuperviseTimers and would otherwise run after it returns.
func (s *Service) runDigestTimer() {
	b := &s.supervise
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	b.mu.Lock()
	stopped := b.stopped
	b.mu.Unlock()
	if stopped {
		return
	}
	s.sendDigestLocked(s.runCtx())
}

// stopSuperviseTimers prevents new digest timers from arming, disarms any pending timer, and waits for any in-flight
// digest callback to finish; it drops the report lines waiting for their window the same way. Explicit sendDigest
// calls with a live context still run.
func (s *Service) stopSuperviseTimers() {
	b := &s.supervise
	b.mu.Lock()
	b.stopped = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer, b.timerAt = nil, time.Time{}
	}
	b.mu.Unlock()
	b.digestMu.Lock()
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer, b.timerAt = nil, time.Time{}
	}
	b.mu.Unlock()
	b.digestMu.Unlock()
	b.reportLines.Stop()
}

// watchSignals are what t and its agents show now that the supervisor should hear of, by their state alone: a task
// waiting for review (told once per review: the turns' ledger keeps that it was told across a restart of the
// assistant, task_turns.go; a review no turn on the ledger raised is told again after one), an
// agent waiting for an answer (at once for a quiet task), working without progress for long, or in any other state
// with nothing new in its transcript for longer still (silentAfter, #5124). Nothing more for a
// task waiting for review or for the user, only that its time came for a parked one, and nothing for one done or not
// supervised. A task nobody works on any more
// is told from what the minute pass found (orphanSignal, tasks_orphan.go), since that asks whether its computers answer.
func watchSignals(t Todo, agents []proto.Session, now time.Time, groups ...superviseGroup) []superviseSignal {
	v := t.Supervision
	if v == nil || t.DoneAt != nil {
		return nil
	}
	if v.AutoReview != nil && v.AutoReview.State == autoRunning {
		return nil
	}
	if signals := supervisorFollowUpSignals(t, agents, now); len(signals) > 0 {
		return signals
	}
	switch v.state(t) {
	case reviewClosing, reviewUserCheck:
		return nil
	case reviewTimedOut:
		return []superviseSignal{{Todo: t.ID, Kind: sigTimedOut, Key: reviewKey(v)}}
	case reviewPending:
		if h := v.handoffResult(); h != nil {
			if h.ToldAt.IsZero() {
				return []superviseSignal{handoffResultSignal(t.ID, h)}
			}
			return nil
		}
		return []superviseSignal{{Todo: t.ID, Kind: sigReview, Key: reviewKey(v)}}
	case reviewParked:
		signals := parkFollowUpSignals(t, now)
		if g, ok := parkedDueSignal(t, now); ok {
			signals = append(signals, g)
		}
		return signals
	}
	if b := t.stoppedRuntimeBlock(agents); b != nil && !b.Due.IsZero() && v.state(t) != reviewNeedsUser {
		if !now.Before(b.Due) {
			return []superviseSignal{b.stalledSignal(t, now)}
		}
		if len(currentTaskAgents(agents, supersededAgents(t, agents))) == 1 {
			return nil // this worker has a bounded recheck already
		}
	}
	group := superviseGroup{tasks: []Todo{t}, sessions: agents}
	if len(groups) > 0 {
		group = groups[0]
	}
	if g, ok := allStoppedSignal(t, group.tasks, group.sessions, now, group.proven); ok && !group.unknown {
		return []superviseSignal{g} // one group diagnosis, not another silent signal for each member
	}
	if v.state(t) == reviewNeedsUser {
		return nil
	}
	var out []superviseSignal
	// An Agent-declared quiet window (a long build or test run) pauses only the working-Agent
	// stall signals until it ends; needs_you and the other wait signals above still fire.
	quiet := stallpolicy.Active(v.QuietUntil, now)
	// An agent the task was handed over from is not watched: it would raise stalled from its last update forever (#6483).
	for _, c := range currentTaskAgents(agents, supersededAgents(t, agents)) {
		base := superviseSignal{Todo: t.ID, Machine: c.MachineID, Session: c.SessionID}
		switch {
		case c.State == proto.StateNeedsYou || c.PendingInteractions > 0:
			since := cmp.Or(c.StateSince, c.UpdatedAt)
			if wait := now.Sub(since); t.Quiet || wait >= superviseNeedsAfter {
				g := base
				g.Kind, g.Key, g.Minutes = sigNeedsYou, c.SessionID+"@"+since.UTC().Format(time.RFC3339), int(wait.Minutes())
				out = append(out, g)
			}
		case c.Assistant && (c.State != proto.StateWorking || c.BackgroundWorking):
			// An assistant conversation (a task leader) waits on its workers, each told of on its own; a message always reaches it.
		default:
			if taskapp.CleanlyStoppedAgent(c) || taskprojection.AliveBackgroundWork(c, now) {
				continue
			}
			moved := taskprojection.LastSessionProgress(c)
			// Quiet covers only a working-but-silent Agent; idle/offline keep the #5124 fallback.
			quietWorking := quiet && c.State == proto.StateWorking
			// Unresolved waits and unreachable agents still use the silentAfter fallback (#5124).
			after := silentAfter(v.ExpectMinutes)
			if c.State == proto.StateWorking {
				after = stallAfter(v.ExpectMinutes)
			}
			if still := v.activeTimeSince(moved, now); !quietWorking && !moved.IsZero() && still >= after {
				g := base
				g.Kind, g.Key, g.Minutes = sigStalled, stalledSignalKey(c.SessionID, moved), int(still.Minutes())
				g.Detail = strings.TrimSpace(c.Activity)
				out = append(out, g)
			} else if !quietWorking {
				if since := taskprojection.ForegroundStallSince(&c, now); !since.IsZero() &&
					(v.state(t) == "" || v.state(t) == reviewRework) {
					g := base
					g.Kind, g.Key, g.Minutes = sigForegroundStalled, stalledSignalKey(c.SessionID, since), int(now.Sub(since).Minutes())
					g.Detail = "The Agent may be stuck. Its terminal and work history have stopped changing. Let the owner know and leave the Agent running."
					out = append(out, g)
				}
			}
		}
	}
	return out
}

func stalledSignalKey(session string, moved time.Time) string {
	return session + "@" + moved.UTC().Format(time.RFC3339)
}

// reviewKey names one review a task waits for: when it began to wait. The time is cut to the microsecond the database
// keeps: a manager that loaded the task again (a restart) reads UpdatedAt back at that precision, and a key of the
// nanosecond one would name the same review differently than the pending copy the manager before it left in the
// outbox, so both would be told.
func reviewKey(v *Supervision) string {
	if r := v.externalPRWake(); r != nil {
		return externalPRReviewPrefix + r.At.UTC().Format(time.RFC3339Nano)
	}
	return taskapp.OrdinaryReviewKey(v.UpdatedAt)
}

// stallAfter / silentAfter are the root names for the shared stallpolicy thresholds.
const (
	superviseStallMin  = stallpolicy.MinStall
	superviseSilentMin = stallpolicy.MinSilent
)

func stallAfter(expect int) time.Duration  { return stallpolicy.StallAfter(expect) }
func silentAfter(expect int) time.Duration { return stallpolicy.SilentAfter(expect) }

// superviseLoop looks at the supervised tasks every superviseTick, and lets the supervision messages go out.
func (s *Service) superviseLoop(ctx context.Context) {
	ctx = db.Background(ctx)
	t := time.NewTicker(superviseTick)
	defer t.Stop()
	s.turnOf(ctx, "") // the turns' ledger is kept from the manager's start, not from its first tick (task_turns.go)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.tasks.replyWaits.Prune(now)
			s.sweepAgentSendReplyWaits(now)
		}
		s.rehomeLeaderlessWorkers(ctx) // a worker whose leader's task closed is rehomed even with no signal of its own
		s.handOverFormerMainTasks(ctx) // what a replaced main conversation still holds goes to the main one (main_handover.go)
		s.backgroundStranded(ctx)      // what waits for a background supervisor that is gone is told again (supervise_background.go)
		s.superviseWatch(ctx, time.Now())
		s.drainHeldRelays(ctx, time.Now()) // nothing held for the owner is left behind (relay_drain.go)
		s.RunConversationPatrol(ctx, time.Now())
		s.sweepKeptRelays(ctx, time.Now()) // kept messages unread past their look-by, or gone unread, are told (keptwatch)
	}
}

// superviseWatch records what the supervised tasks' agents show now (watchSignals), hands a review a side
// conversation left waiting to the main conversation's follow-up (handOverUnreviewed), and lets go of a hold on the
// main conversation's pushes that outlived superviseHoldMax.
func (s *Service) superviseWatch(ctx context.Context, now time.Time) {
	s.logicalHistory().SettleRewinds(ctx)
	s.syncAutoSupervision(ctx) // a switch left off, also across a restart, empties what automatic supervision holds
	s.sweepAcceptanceRechecks(ctx)
	s.watchOutboundCommitments(ctx, now)
	s.checkInboxReplyApprovals(ctx, now)
	checkInboxAutoAgents(ctx, s, now)
	s.autoReviewTick(ctx, now)
	s.sessionReviewTick(ctx, now)
	s.pruneCodeReviewBudgets(ctx)
	s.recheckOutageHolds(ctx, now)
	s.askTick(now)                 // cards held past their time go up a rung (ask_route.go)
	s.handOverUnreviewed(ctx, now) // a review a side conversation left waiting goes to the main one's follow-up (side_handover.go)
	routed := s.routedSessions()
	escalated := s.escalatedUserSessions()
	s.pruneTurns(ctx) // the turns' ledger: read before the first signal (what was told before a restart is not told again), closed tasks off it
	s.recoverTaskInboxEvents(ctx)
	// Only the open tasks: everything below passes the finished ones by, and there can be thousands of them.
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil })
	openIDs := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		openIDs[t.ID] = true
	}
	s.recoverOutsideDirectionDigests(ctx)
	s.pruneAllStoppedDedup(ctx)
	s.prunePRMergeWakes(ctx)
	s.startParkWatchSweep(ctx, now)
	s.startAgentWaitSweep(ctx, now)
	s.sweepTodoAfterReady(ctx)
	s.sweepParentCloseout(ctx)
	s.sweepCoveredByLookbacks(ctx)
	s.sweepStaleTodos(ctx, now)
	s.sweepCloseoutRejectionReminders(ctx, now)
	if err := s.replayPRStatusClaims(ctx); err != nil {
		s.logf("PR status: replay observations: %v", err)
	}
	if err := s.replayTodoOutbox(ctx); err != nil {
		s.logf("to-do Outbox: replay: %v", err)
	}
	lists := machineSessions{}                 // each machine listed once for all the supervised tasks (#3029)
	history := s.planHistoryOnce()             // and the plans read once, when a task's start needs them (start_remedy.go)
	_, _ = loadTodoPlans(ctx, s, tasks)        // batch open tasks' plans once for remedyWatch and stuckWatch
	sentinelDoc := s.loadSentinelRecovery(ctx) // #18675: the sentinel budget is one shared settings row; read once per sweep
	var remediedPlans []string                 // plan ids remedied this sweep, so the stuck watch sees post-remedy history
	s.backfillBriefs(ctx, tasks)               // tasks from before briefs get one from what they still have (task_brief.go)
	groups := allStoppedTaskGroups(tasks)
	if err := s.runRestartRecovery(ctx, s.settings(ctx), now, lists); err != nil {
		s.logf("restart recovery: %v", err)
	}
	backfilled := 0
	for _, t := range tasks {
		if undispatchedExternalWait(t) || t.Supervision.parking() != nil && t.Supervision.parking().By == todoWaitReviewBy {
			t = s.reconcileUndispatchedWait(ctx, t, now)
		}
		t = s.reconcileContinuationPark(ctx, t) // heal post-park replacement binds an older build left stuck
		if t.Supervision == nil && t.DoneAt == nil {
			_, rep := s.reporterOf(ctx, t.Origin)
			e, hasTurn, readable := s.turnLookup(ctx, t.ID)
			cfg, dirLeader := s.settings(ctx), s.isLeader(ctx, t.DirectionID)
			taskapp.RecoverUnsupervisedTask(ctx, t.Origin, t.DirectionID, t.Cancelled(), rep, dirLeader,
				dirLeader && s.runtimeWithoutSupervisionPolicy(ctx, s.directionMachine(ctx, cfg, t.DirectionID), t.DirectionID),
				cfg.Main, taskapp.CountActiveItems(t.Agents, func(a TodoAgent) bool { return a.active() }),
				func() []proto.Session { return s.taskAgentsIn(ctx, t, lists) },
				readable, hasTurn, hasTurn && e.State == turnDone, hasTurn && e.Judged != nil, hasTurn && e.settled(),
				func(agents []proto.Session) { s.watchTurn(ctx, t, agents) },
				func(sup string, agents []proto.Session) {
					if attached, err := s.superviseTodoGuarded(ctx, t.ID, sup, nil, 0, true); err == nil && attached {
						if cur, ok := s.todoNow(t.ID); ok && cur.DoneAt == nil {
							s.watchTurn(ctx, cur, agents)
						}
					}
				})
			continue
		}
		if t.Supervision == nil || t.DoneAt != nil {
			continue
		}
		s.watchMissingDeliveryPR(ctx, t, now)
		if planID := s.remedyWatch(ctx, t, now, history); planID != "" && !slices.Contains(remediedPlans, planID) {
			remediedPlans = append(remediedPlans, planID)
		}
		t = s.checkTaskHandoff(ctx, t, now)
		agents := s.taskAgentsIn(ctx, t, lists)
		for _, c := range agents {
			if c.State == proto.StateWorking {
				s.observeProgressForTask(t, c, now)
			}
			if c.State == proto.StateWorking || strings.EqualFold(strings.TrimSpace(c.Status), proto.StatusWorking) {
				if err := s.RecordSupervisedTaskActive(ctx, t.ID, c.MachineID, c.SessionID, s.runtimeBootEpoch()); err != nil {
					s.logf("restart recovery checkpoint %s: %v", t.ID, err)
				}
			}
		}
		if t.Check != nil && t.Check.Verdict == verdictDone ||
			t.Supervision != nil && t.Supervision.Progress != nil && t.Supervision.Progress.Kind == "done" {
			if err := s.ResetSupervisedTaskRecovery(ctx, t.ID); err != nil {
				s.logf("restart recovery reset %s: %v", t.ID, err)
			}
		}
		s.closeStalledTask(ctx, t, agents, now)
		if current, ok := s.todoNow(t.ID); ok {
			t = current
		} else {
			continue
		}
		if backfilled < closeoutBackfillMost {
			var scanned bool
			t, scanned = s.backfillCloseout(ctx, t, lists, now)
			if scanned {
				backfilled++
			}
		}
		group := s.allStoppedGroup(ctx, t, groups[t.ID], lists)
		allStopped := false
		stalled := map[string]bool{}
		for _, g := range watchSignals(t, agents, now, group) {
			if !g.reportedBlock() {
				s.projectReviewStall(ctx, g, agents)
			}
			allStopped = allStopped || g.Kind == sigAllStopped
			stalled[g.Session] = stalled[g.Session] || g.Kind == sigStalled
			if g.Kind == sigNeedsYou && (routed[[2]string{g.Machine, g.Session}] || escalated[[2]string{g.Machine, g.Session}]) {
				continue // its card is with the supervisor as an ask or already escalated to the user
			}
			s.signalAgain(ctx, g, now)
		}
		if !allStopped && t.Supervision.state(t) == "" { // going on: neither parked nor with the owner nor waiting for review
			for _, c := range currentTaskAgents(agents, supersededAgents(t, agents)) {
				if g, ok := s.noProgressSignal(t, c, now); ok && !stalled[c.SessionID] {
					s.projectReviewStall(ctx, g, []proto.Session{c})
					s.signalAgain(ctx, g, now)
				}
			}
		}
		if g, ok := s.orphanSignal(t); ok && !allStopped { // a fresh complete group outranks the minute pass's orphan snapshot
			s.signalAgain(ctx, g, now)
		}
		ownerEvidencePending := s.parkDecidedRetry(ctx, t) // a stored owner answer outranks legacy reconciliation
		t = s.reconcileLegacyOwnerPriority(ctx, t, ownerEvidencePending)
		if g, ok := s.automaticParkSummary(ctx, t, now.In(s.location(ctx))); ok {
			s.signal(g)
		}
		if g, ok := parkDecidedSignal(t); ok { // a decision ended its parking, and no message carried that yet (parked.go)
			s.signal(g)
		}
		if !ownerEvidencePending { // a stored or unreadable answer must not be replaced with another question
			if g, ok := s.undecidableSignal(ctx, t, now); ok {
				s.signal(g)
			}
			s.signalCardlessWait(ctx, t, agents, lists, now) // a review the owner cannot answer (#12648)
			s.signalPendingReviewNudge(ctx, t, agents, lists, now)
		}
		if g, ok := s.deliveryHoldSignal(ctx, t, now); ok { // an owner hold with no card goes to its supervisor first
			s.signal(g)
		}
		s.briefClock(ctx, t, now) // past its brief's clock with no end (task_brief_scope.go)
		s.signalNativeLoopNoop(ctx, t)
		s.watchTurn(ctx, t, agents)                                         // a turn that ended with no working heard, or was left half handled (task_turns.go)
		s.maybeSentinelRecoveryDoc(ctx, t, agents, lists, now, sentinelDoc) // #18675 bounded resume for the sentinel
	}
	s.sweepMatters(ctx, now, lists)
	s.stuckWatch(ctx, now, &stuckWatchReads{lists: lists, history: s.planHistoryAfterRemedies(ctx, history, remediedPlans)})
	if s.expireSupervisionHolds(ctx, now) {
		s.publish(ctx)
	}
	if s.todosLoaded() {
		s.pruneHandledStalls(ctx, openIDs)
		s.pruneSentinelRecovery(ctx, openIDs) // #19627 r4: drop episodes of finished/deleted tasks
	}
	s.queueTodoBlockerSweep(ctx, now)
}

// planHistoryAfterRemedies refreshes only the plans the tick edited. An edit moves the plan timestamp used by all
// its tasks without their own dispatch receipt, not just the task whose remedy expired.
func (s *Service) planHistoryAfterRemedies(ctx context.Context, history func(context.Context) ([]*TaskPlan, error), planIDs []string) func(context.Context) ([]*TaskPlan, error) {
	if len(planIDs) == 0 {
		return history
	}
	read := sync.OnceValues(func() ([]*TaskPlan, error) {
		plans, err := history(ctx)
		if err != nil {
			return nil, err
		}
		for _, id := range planIDs {
			fresh, err := s.loadPlan(ctx, id)
			if err != nil {
				return nil, err
			}
			if index := slices.IndexFunc(plans, func(plan *TaskPlan) bool { return plan.ID == id }); index >= 0 {
				plans[index] = fresh
			} else {
				plans = append(plans, fresh)
			}
		}
		return plans, nil
	})
	return func(context.Context) ([]*TaskPlan, error) { return read() }
}

// SetSuperviseTimings makes the supervision messages of the services made from now on gather for gather and come at
// most every every (urgent: urgent), and answers what puts them back: for end-to-end tests outside the package.
func SetSuperviseTimings(gather, every, urgent time.Duration) (restore func()) {
	was := newSuperviseTimes.Swap(&superviseTimings{gather: gather, every: every, urgent: urgent})
	return func() { newSuperviseTimes.Store(was) }
}

// The outbox slot is stable across reminders. An older in-flight digest
// must never acknowledge a replacement in that slot.
func sameJobWake(a, b superviseSignal) bool {
	return a.BgJob == b.BgJob || a.BgJob != nil && b.BgJob != nil && *a.BgJob == *b.BgJob
}

// A sweep may have read its tasks before the park committed. Recheck the
// live ledger both when queuing its result and when rendering a queued wake.
func (s *Service) parkedMatter(id string, now time.Time) bool {
	t, ok := s.todoNow(id)
	if !ok {
		return false
	}
	p := t.Supervision.parking()
	return p != nil && (now.Before(p.Until) || s.matterReviewActive(t, now))
}

func (s *Service) sweepMatters(ctx context.Context, now time.Time, lists machineSessions) {
	st, ok := s.store().(truth.MatterWriter)
	if !ok || !s.autoSupervisionOn(ctx) || !s.todosLoaded() {
		return
	}
	cfg := s.settings(ctx)
	var tasks []Todo
	satisfiedDependencies := map[string]bool{}
	parents := map[string]string{}
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		parents[t.ID] = t.PartOf
		if t.DoneAt != nil || t.Cancelled() {
			satisfiedDependencies[t.ID] = true
		}
		if t.DoneAt == nil && !t.Cancelled() && !t.isConcern() && !isAskTodo(t.ID) && !isOutsideDecisionTodo(t.ID) && t.ItemType != db.ItemTypePersonal && (t.PartOf != "" || supervisorOf(*t) != "") {
			tasks = append(tasks, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	if len(tasks) == 0 {
		return
	}
	if lists = maps.Clone(lists); lists == nil {
		lists = machineSessions{}
	}
	waits := truth.Read(ctx, waitHost{s, tasks, cfg.mainRouteMachine(), cfg.Main, nil, nil, lists})
	scheduled, _, _, err := s.schedule().PeekSchedule(ctx)
	if err != nil {
		waits.Missing("schedule")
	}
	sweep := truth.NewSweep(waits, now, satisfiedDependencies).WithMatterRoots(truth.MatterRoots(parents))
	for _, f := range scheduled {
		if f.Repeat == schedule.RepeatOnce && f.Enabled && f.LastRun.IsZero() {
			sweep.Follow(f.TodoID, f.At)
		}
	}
	s.supervise.mu.Lock()
	pending := slices.Collect(maps.Values(s.supervise.pending))
	s.supervise.mu.Unlock()
	pendingWake := s.supervise.heldBack.Take() // a signal held back counts as one that waits
	for _, g := range pending {
		if g.Todo != "" && !g.matterWake() && g.level() != supervisionInfo && supervisionSignalAllowed(supervisionModeOf(cfg), g) && !s.routineSignalSuppressedByWait(g) {
			pendingWake[g.Todo] = true
		}
	}
taskLoop:
	for _, t := range tasks {
		var until time.Time
		if p := t.Supervision.parking(); p != nil && p.Reason != "" && (slices.Contains(parkWaitingOn, p.WaitingOn) || p.WaitingOn == parkTodoHandoff) {
			until = p.Until
		}
		v := t.Supervision
		working := pendingWake[t.ID] || s.matterReviewActive(t, now) || s.taskStartInFlight(t.ID) || v != nil && v.Progress != nil && truth.ProgressLive(v.Progress.At, now, stallAfter(v.ExpectMinutes))
		if !waits.Complete() && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { _, ok := lists[a.MachineID]; return !ok && a.active() }) {
			sweep.Observe(t.ID, working, until, t.WaitState, t.After) // A timed-out scan must not start new unbounded node reads.
			continue taskLoop
		}
		for _, c := range s.taskAgentsIn(ctx, t, lists) {
			c.State = c.FoldedState()
			_, _ = s.noProgressSignal(t, c, now)
			if truth.AgentLive(c, now, superviseAllStoppedAfter) {
				working = true
				break
			}
		}
		if !working {
			working = truth.StartupGraceActive(t.CreatedAt, now, truth.StartupGrace, len(t.Agents) > 0, t.StartError != "",
				v != nil && (v.state(t) != "" || v.Waits != nil || v.ResumedAt != nil || len(v.Reviews) > 0))
			if !working && !waits.IsLaunching(t.ID) {
				inFlight := s.taskStartInFlight(t.ID)
				if cur, ok := s.todoNow(t.ID); inFlight || !ok || cur.DoneAt != nil || cur.Cancelled() || len(cur.Agents) > len(t.Agents) {
					continue taskLoop // concurrent close or agent launch/link invalidated this snapshot
				}
			}
		}
		sweep.Observe(t.ID, working, until, t.WaitState, t.After)
	}
	if err := sweep.Apply(ctx, st, cfg.Main, func(id, kind, key, to string) {
		if kind == truth.Unattended && s.parkedMatter(id, now) {
			return
		}
		s.signal(superviseSignal{Todo: id, Kind: kind, Key: key, To: to, At: now})
	}); err != nil {
		s.logf("matter watch: %v", err)
	}
}
func (s *Service) matterReviewActive(t Todo, now time.Time) bool {
	v := t.Supervision
	if v == nil {
		return false
	}
	w, dp, lp, state := v.Waits, v.decidedPark(), v.legacyOwnerPriorityReview(), v.state(t)
	waitActive := w != nil && w.CardlessToldAt == nil && (w.InteractionID != "" || now.Sub(w.At) < cardlessSettle)
	if truth.ReviewActive(v.AutoReviewRunning, waitActive, dp != nil && dp.DecidedTold.IsZero(), lp != nil && lp.Decided == "" && lp.RestateAt.IsZero(), state, cardlessSince(t), v.UpdatedAt, now, cardlessSettle, superviseAllStoppedAfter) {
		return true
	}
	p := v.parking()
	if state != reviewParked || p == nil {
		return false
	}
	if p.WaitingOn == parkCoveredBy {
		_, err := s.validateCoveredByTarget(t.ID, t.CoveredBy)
		return err == nil
	}
	_, due := parkedDueSignal(t, now)
	return truth.ParkDueActive(due, p.DueAt, p.Until, p.DueDeliveredAt, p.DueResends, maxParkedDueResends, parkedDueResendAfter, now)
}

func signalIdentity(g superviseSignal) (string, string) { return g.id(), g.Key }
