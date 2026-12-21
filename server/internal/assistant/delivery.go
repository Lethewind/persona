package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Delivery tracks the recorded release state separately from a task's stage. A delivery hold carries a display
// reason and an explicit actor. Forge observations, reviews and typed waits can supersede a recorded hold.

// Deliveries: how far a task's work went out.
const (
	deliveryLive   = "live"   // live and checked
	deliveryPR     = "pr"     // stopped at a PR
	deliveryMerged = "merged" // merged, not deployed (or not checked)
	deliveryOff    = "off"    // deployed, off by default
	deliveryNone   = "none"   // nothing to ship
)

// Who can unhold a delivery.
const (
	unblockUser  = "user"
	unblockAgent = "agent"
	unblockOther = "other"
	// unblockSupervisor: an owner hold an Agent (or the done judge) reported on a supervised task that its supervisor
	// has not reviewed yet (#13191). It is read, never stored: currentDelivery derives it from a recorded user hold.
	// Clients that do not know it treat it as not the owner's, as for agent and other.
	unblockSupervisor = "supervisor"
)

// TodoDelivery is where a finished task's work is held short of live (Todo.Delivery): State one of pr, merged, off
// (live and none are kept too, so a later judgment replaces an earlier hold), Gate what holds it in a line, Unblock
// who can unhold it (user, agent, other; the apps also get supervisor, currentDelivery).
type TodoDelivery struct {
	State   string    `json:"state"`
	Gate    string    `json:"gate,omitempty"`
	Unblock string    `json:"unblock,omitempty"`
	At      time.Time `json:"at"`
	// SupervisorTold: when the hub handed this unreviewed owner hold to the task's supervisor (deliveryHoldSignal),
	// kept with the hold so a restart does not tell it again. Stored only: currentDelivery leaves it off the wire.
	SupervisorTold time.Time `json:"supervisor_told,omitzero"`
}

// held: the work is finished as asked but not out yet.
func (d *TodoDelivery) held() bool {
	return d != nil && (d.State == deliveryPR || d.State == deliveryMerged || d.State == deliveryOff)
}

// deliveryClosable: a task delivered so far may be closed.
func deliveryClosable(state string) bool { return state == deliveryLive || state == deliveryNone }

func (t Todo) hasStructuredDelivery(brief TaskBrief) bool {
	return t.hasTaskRuntime() || brief.workModeDeclared() || brief.CompletionModeNow.Valid()
}

// judgedDelivery validates the legacy done judge's JSON fields. Gate text is for display.
func judgedDelivery(state, gate, unblock string) TodoDelivery {
	switch state = strings.ToLower(strings.TrimSpace(state)); state {
	case deliveryPR, deliveryMerged, deliveryOff:
		unblock = strings.ToLower(strings.TrimSpace(unblock))
		switch unblock {
		case unblockUser, unblockAgent, unblockOther:
		default:
			unblock = ""
		}
		return TodoDelivery{State: state, Gate: clip(oneLine(gate), 40), Unblock: unblock}
	case deliveryLive, deliveryNone:
		return TodoDelivery{State: state}
	default:
		return TodoDelivery{}
	}
}

// deliveryStage is the stage bar's step a delivery shows at least (reports.go).
func deliveryStage(state string) string {
	switch state {
	case deliveryPR:
		return "review"
	case deliveryMerged:
		return "merge"
	case deliveryOff, deliveryLive:
		return "deploy"
	}
	return ""
}

// setTaskDelivery keeps the delivery in the stage ledger and on the to-do.
// False leaves the previous state intact so deterministic supervision cannot consume a failed write.
func (s *Service) setTaskDelivery(ctx context.Context, id string, d TodoDelivery) bool {
	return s.writeTaskDelivery(ctx, id, d, false)
}

func (s *Service) writeTaskDelivery(ctx context.Context, id string, d TodoDelivery, legacy bool) bool {
	var reviewedAt time.Time // the latest review: a hold told to the supervisor before it is told again (#13191)
	if t, ok := s.todoNow(id); ok {
		if r := triageLatestReview(t.Supervision); r != nil {
			reviewedAt = r.At
		}
	}
	b := &s.reports
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	b.mu.Lock()
	if !s.loadStagesLocked(ctx) {
		b.mu.Unlock()
		s.logf("task %s: delivery %s not kept: the stages could not be read", id, d.State)
		return false
	}
	cur := b.stages[id]
	if legacy && cur.hasTaskRuntime() {
		b.mu.Unlock()
		return false
	}
	// A later owner hold can ask for the same action again after a review cleared it.
	if dd := cur.Delivery; dd != nil && dd.State == d.State && dd.Gate == d.Gate && dd.Unblock == d.Unblock &&
		(d.Unblock != unblockUser || !d.At.After(dd.At)) {
		b.mu.Unlock()
		return true
	}
	if dd := cur.Delivery; dd != nil && dd.State == d.State && dd.Gate == d.Gate && dd.Unblock == d.Unblock &&
		!dd.SupervisorTold.IsZero() && reviewedAt.Before(dd.SupervisorTold) {
		// The same owner hold again with no review since its supervisor was told: not news for the supervisor.
		d.SupervisorTold = dd.SupervisorTold
	}
	cur.Delivery = &d
	next := maps.Clone(b.stages)
	next[id] = cur
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, reportStagesKey, next); err != nil {
			s.logf("task %s: delivery: %v", id, err)
			b.mu.Unlock()
			return false
		}
	}
	b.stages = next
	b.mu.Unlock()
	s.todos.mu.Lock()
	if t := s.todos.todos[id]; t != nil {
		t.Delivery = &d
	}
	s.todos.mu.Unlock()
	s.todosChanged(ctx)
	return true
}

// Delivery gate tiers (assistant.delivery_gate): how far a PR/Issue-backed task must go before task_review accepted
// closes it. "merged" is the default; "live" matches legacy assistant.done_needs_delivery=true; "off" disables the
// gate (legacy assistant.done_needs_delivery=false).
const (
	deliveryGateOff    = taskapp.DeliveryGateOff
	deliveryGateMerged = taskapp.DeliveryGateMerged
	deliveryGateLive   = taskapp.DeliveryGateLive
)

var deliveryGates = []string{deliveryGateOff, deliveryGateMerged, deliveryGateLive}

// deliveryGateOf resolves the effective delivery closeout tier from v, preserving backward compatibility with the
// legacy boolean done_needs_delivery setting (true -> live, explicit false -> off, both unset -> merged).
func deliveryGateOf(v Settings) string {
	return taskapp.DeliveryFloor(v.DeliveryGate, v.DoneNeedsDelivery)
}

// deliveryGate is the effective delivery closeout gate (off, merged or live; merged by default).
func (s *Service) deliveryGate(ctx context.Context) string {
	settings, _ := s.settingsLastGood(ctx)
	return deliveryGateOf(settings)
}

func (t Todo) observedDeploymentWait() bool {
	wait := t.WaitState
	if !t.runtimeObservedWait || wait == nil || wait.WaitingOn != assistantwire.WaitExternal || wait.Target.Kind != assistantwire.WaitTargetPR ||
		t.Delivery == nil || t.Delivery.State != deliveryMerged {
		return false
	}
	status, found := todoObservedPRState(t, wait.Target.Ref)
	return found && status.State == "merged" || !found && sameReplyPR(t.PRURL, wait.Target.Ref)
}

func (s *Service) reconcileDeploymentPolicy(ctx context.Context) {
	for id, stage := range s.todoStages(ctx) {
		if stage.Delivery == nil || stage.Delivery.State != deliveryMerged || stage.Deploy == nil && len(stage.Deployments) == 0 && !stage.ObservedWait {
			continue
		}
		task, ok := s.todoNow(id)
		if ok && task.DoneAt == nil && !task.Cancelled() {
			s.reconcileTaskDeployment(ctx, id)
		}
	}
}

func (s *Service) reconcileTaskDeployment(ctx context.Context, id string) {
	in, err := s.runtimeInputs(ctx, id)
	if err == nil {
		_, err = s.updateTaskRuntime(ctx, id, func(task Todo, stage *todoStage) (bool, error) {
			previous := stage.Delivery
			if previous == nil || previous.State != deliveryMerged || previous.Unblock == unblockUser {
				return false, nil
			}
			if !stage.hasTaskRuntime() {
				watch := stage.Deploy
				if watch == nil || watch.PR != stage.PR || !watch.Merged && watch.State != deployOut || previous.Unblock != unblockOther || in.gate() == deliveryGateLive {
					return false, nil
				}
				updated := *previous
				updated.Gate, updated.Unblock = "", unblockAgent
				stage.Delivery = &updated
				return true, nil
			}
			if stage.ObservedWait && !task.observedDeploymentWait() {
				return false, nil
			}
			return stage.refreshRuntimeFromProviders(time.Now(), in, ""), nil
		})
	}
	if err != nil {
		s.logf("task %s: reconcile deployment policy: %v", id, err)
	}
}

// doneNeedsDelivery: a finished task closes only once live and checked (delivery_gate == live, or legacy
// assistant.done_needs_delivery == true; false by default).
func (s *Service) doneNeedsDelivery(ctx context.Context) bool {
	return s.deliveryGate(ctx) == deliveryGateLive
}

var deliveryLabels = map[string]string{deliveryPR: "停在 PR", deliveryMerged: "已合未上线", deliveryOff: "默认关待启用"}

var unblockLabels = map[string]string{unblockUser: "要用户点头", unblockAgent: "Agent 自己能接着做", unblockOther: "等别人 / CI / 环境",
	unblockSupervisor: "Agent 说要用户点头，督办还没判断，没给用户开卡"} // i18n-ignore: the snapshot's words

// currentDelivery reads the hold against the same facts for the apps and snapshot. The recorded delivery remains
// available to the deployment checks. Review, decision and forge writes already notify clients to read the todo again.
func currentDelivery(t Todo) *TodoDelivery {
	if !t.Delivery.held() {
		return t.Delivery
	}
	d := *t.Delivery
	structured := t.hasTaskRuntime()
	if p := prFacts(t, t.PRURL); !structured && d.State == deliveryPR && p != nil && !p.CheckedAt.IsZero() && !p.CheckedAt.Before(d.At) {
		if p.State == "merged" && len(polledPRs(t)) == 1 {
			d.State, d.Gate, d.Unblock = deliveryMerged, "", unblockAgent
		}
	}
	if t.DoneAt != nil {
		d.Gate, d.Unblock = "", ""
		return &d
	}
	d.SupervisorTold = time.Time{}
	if structured && !t.observedDeploymentWait() {
		if w := t.WaitState; t.Phase == assistantwire.TaskPhaseWaiting && d.Gate == "" && w != nil &&
			w.WaitingOn == assistantwire.WaitExternal && w.Target.Kind == assistantwire.WaitTargetPR && sameReplyPR(w.Target.Ref, t.PRURL) {
			d.Gate, d.Unblock = clip(oneLine(w.Reason), 60), unblockOther
		}
	}
	v := t.Supervision
	r := triageLatestReview(v)
	reviewed := false // the supervisor's own needs_user makes it the owner's
	if r != nil {
		switch {
		case v.parking() != nil && slices.Contains(parkWaitingOn, r.WaitingOn):
			d.Gate, d.Unblock = r.Reason, unblockOther
		case r.Verdict == reviewNeedsUser && triageReviewState(t) == reviewNeedsUser:
			d.Gate, d.Unblock = cmp.Or(r.Reason, r.Note), unblockUser
			reviewed = true
		case !r.At.Before(d.At) && (acceptanceStands(t) ||
			v.State == reviewUserCheck && userCheckAsked(t) && (t.ReopenedAt == nil || !r.At.Before(*t.ReopenedAt))):
			// The current round's personal verification replaces the earlier delivery approval.
			d.Gate, d.Unblock = "", ""
		case d.Unblock == unblockUser && !r.At.Before(d.At) &&
			(r.Verdict == reviewNeedsUser || r.Verdict == reviewParked || r.Verdict == reviewRework):
			// Rework or an ended wait supersedes the earlier owner gate until a new judgment supplies one.
			d.Gate, d.Unblock = "", unblockAgent
		}
	}
	if d.Unblock == unblockUser && !reviewed && supervisedHold(t, r) {
		d.Unblock = unblockSupervisor
	}
	return &d
}

// supervisedHold: task t has a supervisor and its latest review r (nil for none) came before its recorded delivery
// hold. Only the supervisor's needs_user card or a real interaction reaches the owner's Needs you; a hold an Agent or
// the done judge reported goes to the supervisor first, which opens the card, parks or sends the work on (#13191).
// An unsupervised task keeps its owner hold (#10787).
func supervisedHold(t Todo, r *TaskReview) bool {
	return t.Supervision != nil && t.Supervision.Supervisor != "" && t.Delivery != nil &&
		(r == nil || r.At.Before(t.Delivery.At))
}

// deliverySummary is an open task's held delivery in a line for the snapshot ("" when it is not held).
func deliverySummary(t Todo) string {
	d := currentDelivery(t)
	if t.DoneAt != nil || !d.held() {
		return ""
	}
	out := deliveryLabels[d.State]
	if d.Gate != "" {
		out += "，卡在「" + d.Gate + "」"
	}
	if u := unblockLabels[d.Unblock]; u != "" {
		out += "，" + u
	}
	return out
}

// snapshotApprovals are the open tasks held for the user's nod, oldest first (scopeSnapshot shows a conversation the
// oldest snapshotApprovalLimit of its own).
func (s *Service) snapshotApprovals(ctx context.Context, web string) []prompts.SnapshotApproval {
	var list []Todo
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil }) {
		t.Delivery = currentDelivery(t)
		if t.Delivery.waitsForOwner() {
			list = append(list, t)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Delivery.At.Before(list[j].Delivery.At) })
	var out []prompts.SnapshotApproval
	for _, t := range list {
		gate := t.Delivery.Gate
		if gate == "" {
			gate = "等用户批准"
		}
		out = append(out, prompts.SnapshotApproval{ID: t.ID, Title: clip(oneLine(t.Title), 60), Stage: deliveryLabels[t.Delivery.State],
			Gate: clip(oneLine(gate), 60),
			Link: todoLink(web, t.ID), Owner: todoOwner(t)})
	}
	return out
}

func (d *TodoDelivery) waitsForOwner() bool {
	return d.held() && d.Unblock == unblockUser
}
