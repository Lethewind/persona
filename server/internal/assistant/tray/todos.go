package tray

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type todo = assistantwire.TrayTodo

// A task's status (lib/todos.ts TodoStatus).
const (
	statusDone        = "done"
	statusNeedsYou    = "needs_you"
	statusInterrupted = "interrupted"
	statusUsageLimit  = "usage_limit"
	statusUnread      = "unread"
	statusWorking     = "working"
	statusWaiting     = "waiting"
	statusFollowUp    = "follow_up"
	statusNotStarted  = "not_started"
	statusQueued      = "queued"
	statusFailed      = "failed"
)

// statusRank is where a status sorts (lib/todos.ts TODO_STATUS_RANK), in tenths: Awaiting review is 20.
var statusRank = map[string]int{
	statusNeedsYou: 0, statusInterrupted: 10, statusUsageLimit: 15, statusFailed: 30, statusWorking: 40,
	statusWaiting: 45, statusQueued: 47, statusNotStarted: 50, statusUnread: 60, statusFollowUp: 70, statusDone: 80,
}

// The review states the tray reads (lib/supervision.ts ReviewState).
const (
	reviewPending   = "pending_review"
	reviewNeedsUser = "needs_user"
	reviewUserCheck = "user_check"
	reviewAccepted  = "accepted"
	reviewParked    = "parked"
	reviewCancelled = "cancelled"
)

// closed says the to-do was closed (done, put in Done by its view, or cancelled): assistant-entries' isClosedTodo.
func closed(t *todo) bool {
	return !t.DoneAt.IsZero() || (t.View != nil && t.View.Section == assistantwire.TodoListSectionDone) || cancelled(t)
}

// cancelled says the to-do was cancelled, the legacy supervision-only way included (lib/todos.ts isCancelled).
func cancelled(t *todo) bool {
	return !t.CancelledAt.IsZero() || t.DoneBy == "cancelled" || (t.DoneBy == "review" && reviewState(t) == reviewCancelled)
}

// supersededByView says the manager's view files this failed start as superseded (lib/todos.ts isSupersededFailedStart).
func supersededByView(t *todo) bool {
	return t.View != nil && (t.View.Reason == assistantwire.TodoReasonSuperseded || (t.View.Line != nil && t.View.Line.Key == "superseded"))
}

// closedForHistory matches the hub's closed window: a failed start stays open for its retry unless superseded
// (lib/todos.ts isClosedForHistory).
func closedForHistory(t *todo) bool {
	return (!t.DoneAt.IsZero() && (t.StartError == "" || cancelled(t))) || supersededByView(t)
}

// latestReview is the supervision's latest review, nil when none.
func latestReview(sup *assistantwire.TraySupervision) *assistantwire.TrayReview {
	if sup == nil || len(sup.Reviews) == 0 {
		return nil
	}
	return &sup.Reviews[len(sup.Reviews)-1]
}

// acceptanceStands says the latest review accepted the task and no review came since (lib/supervision.ts).
func acceptanceStands(t *todo) bool {
	sup := t.Supervision
	r := latestReview(sup)
	return sup != nil && sup.State == reviewAccepted && r != nil && r.Verdict == "accepted"
}

// reviewState is the review state that holds now (lib/supervision.ts reviewState).
func reviewState(t *todo) string {
	if t.Supervision == nil {
		return ""
	}
	st := string(t.Supervision.State)
	done := !t.DoneAt.IsZero()
	switch {
	case done && st == reviewUserCheck:
		return reviewAccepted
	case !done && st == reviewAccepted && !acceptanceStands(t):
		return ""
	case !done && st == reviewCancelled:
		return ""
	case done && st == reviewPending:
		return ""
	case st == reviewParked && (done || t.Supervision.Parked == nil):
		return ""
	}
	return st
}

// decisionDismissed says the owner chose Don't handle on the decision round waiting now (lib/supervision.ts).
func decisionDismissed(t *todo) bool {
	r := t.DecisionReview
	if r == nil || r.DismissalID == "" {
		return false
	}
	round := r.ReviewAt
	if l := latestReview(t.Supervision); l != nil && !l.At.IsZero() {
		round = l.At
	}
	return r.ReviewAt.Equal(round)
}

func decisionHidden(t *todo) bool {
	return t.DecisionLater != nil || decisionDismissed(t)
}

// openAsk is the ask the to-do waits on when the hub sent a whole one (a verdict and a round), nil otherwise.
func openAsk(t *todo) *assistantwire.TrayAsk {
	if a := t.Ask; a != nil && a.Verdict != "" && !a.AskedAt.IsZero() {
		return a
	}
	return nil
}

// taskReviewDecisionAsk is the open decision a supervisor raised for the owner (lib/todos.ts).
func taskReviewDecisionAsk(t *todo) *assistantwire.TrayAsk {
	a := openAsk(t)
	if t.DoneAt.IsZero() && reviewState(t) == reviewNeedsUser && !decisionHidden(t) && a != nil && a.Outcome == "decide" && len(a.Questions) == 0 {
		return a
	}
	return nil
}

// heldDelivery is an open task's finished work held short of live (at a PR, merged, off by default), nil otherwise.
func heldDelivery(t *todo) *assistantwire.TrayDelivery {
	d := t.Delivery
	if !t.DoneAt.IsZero() || d == nil {
		return nil
	}
	if d.State == "pr" || d.State == "merged" || d.State == "off" {
		return d
	}
	return nil
}

// heldForSupervisor says its finished work waits for its supervisor to read an owner hold (#13191).
func heldForSupervisor(t *todo) bool {
	d := heldDelivery(t)
	return d != nil && d.Unblock == "supervisor"
}

// waitsForOwner says an undismissed decision only the owner can move waits (lib/todos.ts waitsForOwner).
func waitsForOwner(t *todo) bool {
	outcome := ""
	if a := openAsk(t); a != nil {
		outcome = a.Outcome
	}
	return t.DoneAt.IsZero() && !decisionHidden(t) && (reviewState(t) == reviewNeedsUser || outcome == "decide" || outcome == "cannot")
}

// atRest says a status is a finished, stopped or not started turn.
func atRest(status string) bool {
	return status == statusFollowUp || status == statusUnread || status == statusNotStarted
}

// awaitsReview says the task waits for review while nothing of it runs or asks (lib/todos.ts awaitsReview).
func awaitsReview(t *todo, status string) bool {
	required := reviewState(t) == reviewPending || openAsk(t) != nil ||
		(t.Kind != "concern" && t.Delivery != nil && t.Delivery.State == "live")
	return t.DoneAt.IsZero() && !acceptanceStands(t) && !waitsForOwner(t) && required && atRest(status)
}

// acceptedAtRest says an open accepted task with nothing running reads as accepted (lib/todos.ts acceptedAtRest).
func acceptedAtRest(t *todo, status string) bool {
	return t.Kind != "concern" && t.DoneAt.IsZero() && (!waitsForOwner(t) || decisionDismissed(t)) && acceptanceStands(t) &&
		(atRest(status) || status == statusUsageLimit)
}

// shownStatus is the status a row draws its tone from (lib/todos.ts shownStatus).
func shownStatus(t *todo, status string) string {
	switch {
	case acceptedAtRest(t, status):
		return statusDone
	case waitsForOwner(t):
		return statusNeedsYou
	case awaitsReview(t, status):
		return statusUnread
	}
	return status
}

// todoRank is the task's place in the order, in tenths (lib/todos.ts todoRank).
func todoRank(t *todo, status string) int {
	if cancelled(t) {
		return 90
	}
	if awaitsReview(t, status) {
		return 20
	}
	return statusRank[shownStatus(t, status)]
}

// agentTask says the to-do is a task for Agents rather than the owner's own (lib/todos.ts isAgentTask).
func agentTask(t *todo) bool {
	switch t.ItemType {
	case "personal", "quick", "concern":
		return false
	case "task", "goal":
		return true
	}
	switch t.Audience {
	case "autonomous":
		return true
	case "human":
		return false
	}
	return len(t.Agents) > 0 || t.Supervision != nil || t.Origin != "" || t.PlanID != "" || t.Brief != nil || t.StartError != ""
}

// hasResponsible says someone named answers for the to-do (lib/todos.ts responsibleOf).
func hasResponsible(t *todo) bool {
	r := t.Responsible
	return r != nil && (r.Kind == "session" || r.Kind == "person") && strings.TrimSpace(r.Name) != ""
}

// parkInteractionID is the pending card an external-event park names, "" for none (lib/supervision.ts).
func parkInteractionID(t *todo) string {
	sup := t.Supervision
	if !t.DoneAt.IsZero() || sup == nil || sup.State != reviewParked || sup.Parked == nil || sup.Parked.Evidence == nil ||
		sup.Parked.Evidence.Kind != "external_event" {
		return ""
	}
	return strings.TrimSpace(string(sup.Parked.Evidence.InteractionID))
}

// linkedPark is the pending card an external-event park names, when its exact worker is one of the task's Agents.
func linkedPark(t *todo, ix *proto.Interaction) *proto.Interaction {
	id := parkInteractionID(t)
	if id == "" || ix == nil || ix.ID != id {
		return nil
	}
	for _, a := range t.Agents {
		if a.DismissedAt.IsZero() && a.StartError == "" && string(a.MachineID) == ix.MachineID && string(a.SessionID) == ix.SessionID {
			return ix
		}
	}
	return nil
}

// linkedParkInteraction is linkedPark over the pending cards.
func (b *book) linkedParkInteraction(t *todo) *proto.Interaction {
	id := parkInteractionID(t)
	if id == "" {
		return nil
	}
	return linkedPark(t, b.byID[id])
}

// linkedParkOwnerAsk says the manager's view lists the park's card as the owner's ask.
func linkedParkOwnerAsk(t *todo) bool {
	id := parkInteractionID(t)
	if id == "" || t.View == nil {
		return false
	}
	for _, a := range t.View.Asks {
		if string(a.Interaction) == id {
			return true
		}
	}
	return false
}

// withoutParkInteraction is a copy of the to-do whose park names no card: its card is homed elsewhere.
func withoutParkInteraction(t *todo) *todo {
	if parkInteractionID(t) == "" {
		return t
	}
	c := *t
	sup := *t.Supervision
	parked := *sup.Parked
	evidence := *parked.Evidence
	evidence.InteractionID = ""
	parked.Evidence = &evidence
	sup.Parked = &parked
	c.Supervision = &sup
	return &c
}

// supervisorHeld says the task's supervisor holds the card (delegating, not a question): not the owner's yet.
func supervisorHeld(ix *proto.Interaction) bool { return ix.Delegating && ix.Kind != "question" }

// cardOwner is whose an agent's pending cards are: user when one is the owner's, supervisor when its supervisor holds
// every one, assistant otherwise; "" without cards.
func (b *book) cardOwner(a *assistantwire.TrayAgent) string {
	cards := b.pendingCards(string(a.MachineID), string(a.SessionID))
	if len(cards) == 0 {
		return ""
	}
	held := true
	for _, ix := range cards {
		if !ix.Delegating {
			return "user"
		}
		held = held && supervisorHeld(ix)
	}
	if held {
		return "supervisor"
	}
	return "assistant"
}

// active are the to-do's Agents not released.
func active(t *todo) []assistantwire.TrayAgent {
	out := make([]assistantwire.TrayAgent, 0, len(t.Agents))
	for _, a := range t.Agents {
		if a.ReleasedAt.IsZero() {
			out = append(out, a)
		}
	}
	return out
}

// status is a to-do's status (lib/todos.ts todoStatus), the first rule that holds:
// a failed start, done, a linked park card, queued, then its Agents' (asking, held by the supervisor, interrupted, on
// a usage limit, unread, working, waiting, stopped), else follow-up or not started.
func (b *book) status(t *todo) string {
	if t.StartError != "" {
		return statusFailed
	}
	if !t.DoneAt.IsZero() {
		return statusDone
	}
	linkedID := parkInteractionID(t)
	ownerAsk := linkedParkOwnerAsk(t)
	keepsPark := linkedID != "" && t.View != nil && !ownerAsk && t.View.Section != assistantwire.TodoListSectionNeedsYou &&
		t.View.Section != assistantwire.TodoListSectionCanWait
	var linked *proto.Interaction
	if !keepsPark && linkedID != "" {
		linked = linkedPark(t, b.byID[linkedID])
	}
	if linked != nil {
		return statusNeedsYou
	}
	if t.View != nil && t.View.Reason == assistantwire.TodoReasonQueued {
		return statusQueued
	}
	agents := active(t)
	if len(agents) == 0 {
		v := t.View
		switch {
		case t.ChildSummary != nil && t.ChildSummary.Working > 0:
			return statusWorking
		case v != nil && v.Section == assistantwire.TodoListSectionWorking && v.Reason != assistantwire.TodoReasonStarting:
			return statusWorking
		case v != nil && v.Steps != nil && v.Steps.Total > 0 && (v.Section == assistantwire.TodoListSectionWaiting || v.Phase == assistantwire.TodoPhaseWaiting):
			return statusWaiting
		case hasResponsible(t):
			return statusFollowUp
		}
		return statusNotStarted
	}
	var supervisorWork, interrupted, limit, unread, working, waiting bool
	for i := range agents {
		a := &agents[i]
		if a.StartError != "" {
			continue // a failed start counts as stopped
		}
		s := b.session(string(a.MachineID), string(a.SessionID))
		switch b.cardOwner(a) {
		case "user":
			return statusNeedsYou
		case "supervisor":
			supervisorWork = true
			continue
		}
		st := stateOffline
		if s != nil {
			st = b.foldedState(s)
		}
		if st == stateNeedsYou {
			if linkedID != "" && linked == nil && s != nil && s.Work != nil && string(s.Work.InteractionID) == linkedID {
				continue // the exact linked card is gone: its stale session state, not a new question
			}
			return statusNeedsYou
		}
		switch {
		case b.usageLimitAgent(s):
			limit = true
		case b.interruptedAgent(s) && (s.TurnErrorKind == "unrecoverable" || s.TurnErrorCode == "compaction_sealed" || unrecoverableError(s.TurnError)):
			interrupted = true
		case len(agents) > 1 && st != stateWorking && s != nil && agentWaits(s):
			waiting = true
		case b.interruptedAgent(s):
			interrupted = true
		case st == stateUnread:
			unread = true
		case s != nil && agentWaits(s):
			waiting = true
		case st == stateWorking || (s != nil && s.Starting):
			working = true
		}
	}
	switch {
	case supervisorWork:
		return statusWorking
	case interrupted && !working && !waiting && (t.Supervision == nil || t.Supervision.State != reviewParked):
		return statusInterrupted
	case limit:
		return statusUsageLimit
	case unread:
		return statusUnread
	case working:
		return statusWorking
	case waiting:
		return statusWaiting
	}
	return statusFollowUp
}

// withAgents is a copy of the to-do with only the given Agents.
func withAgents(t *todo, agents []assistantwire.TrayAgent) *todo {
	c := *t
	c.Agents = agents
	return &c
}

// activeSubtaskStatus is working or waiting rolled up from a parent's open direct subtasks, "" for neither
// (lib/todos.ts activeSubtaskStatus).
func (b *book) activeSubtaskStatus(parent wireids.TodoID, todos []*todo) string {
	rolled := ""
	for _, child := range todos {
		if child.PartOf != parent || child.ID == parent || !child.DoneAt.IsZero() || cancelled(child) ||
			strings.HasPrefix(string(child.ID), "todo_od_") {
			continue
		}
		switch b.status(child) {
		case statusWorking:
			return statusWorking
		case statusWaiting:
			rolled = statusWaiting
		}
	}
	return rolled
}

// activeSubtaskStatusOf rolls up working or waiting from a parent's pre-filtered open direct subtasks.
func (b *book) activeSubtaskStatusOf(children []*todo) string {
	rolled := ""
	for _, child := range children {
		switch b.status(child) {
		case statusWorking:
			return statusWorking
		case statusWaiting:
			rolled = statusWaiting
		}
	}
	return rolled
}

// taskBackgroundWork says one of the open task's Agents has background work (lib/background-work.ts).
func (b *book) taskBackgroundWork(t *todo) bool {
	if t == nil || !t.DoneAt.IsZero() {
		return false
	}
	for _, a := range t.Agents {
		if a.ReleasedAt.IsZero() && hasBackgroundWork(b.session(string(a.MachineID), string(a.SessionID))) {
			return true
		}
	}
	return false
}
