package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/matter/gate"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
)

const (
	maxInvestigationFindings   = 30
	findingOwnerDecisionPrefix = taskapp.FindingOwnerDecisionPrefix
)

type investigationFinding struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Next    string `json:"next"`
	Source  string `json:"source"`
}
type findingDisposition struct {
	ID         string   `json:"id"`
	FollowUp   string   `json:"follow_up_todo_id,omitempty"`
	FollowUps  []string `json:"follow_up_todo_ids,omitempty"`
	WaitTarget string   `json:"wait_target,omitempty"`
	Done       string   `json:"done_evidence,omitempty"`
	Drop       string   `json:"owner_drop_decision_id,omitempty"`
	NeedsUser  string   `json:"needs_user_todo_id,omitempty"`
	DoneScoped bool     `json:"done_scoped,omitempty"` // evidence bound to the finding when done_when hits its cap (#33522)
}
type findingReview struct {
	Version      uint64               `json:"version"`
	Dispositions []findingDisposition `json:"dispositions,omitempty"`
}
type recordedFinding struct {
	investigationFinding
	Disposition       findingDisposition            `json:"disposition,omitempty"`
	ReportedAt        time.Time                     `json:"reported_at"`
	OwnerAbandonments map[string]db.TodoDecisionRow `json:"owner_abandoned_follow_ups,omitempty"`
}

// A nil report is the ordinary single-scope flow. Version zero with Required=true
// means the task was opted into investigation reports and the worker has not declared
// its findings yet.
type investigationFindings struct {
	Version    uint64                  `json:"version"`
	Confirmed  uint64                  `json:"confirmed,omitempty"`
	Round      int                     `json:"round"`
	Stale      bool                    `json:"stale,omitempty"`
	Required   bool                    `json:"required,omitempty"`
	ReportedAt time.Time               `json:"reported_at,omitzero"`
	Worker     SessionRef              `json:"worker,omitzero"`
	Items      []recordedFinding       `json:"items"`
	Rejections *closeoutgate.Rejection `json:"closeout_rejections,omitempty"`
}

func (r *investigationFindings) clone() *investigationFindings {
	if r == nil {
		return nil
	}
	copy := *r
	copy.Items = slices.Clone(r.Items)
	for i := range copy.Items {
		copy.Items[i].OwnerAbandonments = maps.Clone(copy.Items[i].OwnerAbandonments)
	}
	copy.Rejections = r.Rejections.Clone()
	return &copy
}

func cleanInvestigationFindings(in []json.RawMessage) ([]investigationFinding, error) {
	if len(in) > maxInvestigationFindings {
		return nil, fmt.Errorf("report at most %d investigation findings", maxInvestigationFindings)
	}
	out := make([]investigationFinding, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		var f investigationFinding
		var err error
		if f.ID, f.Summary, f.Next, f.Source, err = taskapp.DecodeReportedFinding(raw, seen); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}
func findingDropID(question string) (string, bool) { return taskapp.FindingDropNames(question) }
func (d findingDisposition) followUpIDs() []string {
	if len(d.FollowUps) > 0 {
		return d.FollowUps
	}
	if d.FollowUp != "" {
		return []string{d.FollowUp}
	}
	return nil
}
func (r *investigationFindings) currentGeneration(t Todo, v *Supervision) bool {
	if r.Version == 0 || r.Round != v.Round || t.ReopenedAt != nil && r.ReportedAt.Before(*t.ReopenedAt) {
		return false
	}
	for _, a := range t.Agents {
		if a.active() && a.LinkedAt.After(r.ReportedAt) &&
			(a.MachineID != r.Worker.MachineID || a.SessionID != r.Worker.SessionID) {
			return false
		}
	}
	return true
}
func (r *investigationFindings) current(t Todo, v *Supervision) bool {
	return !r.Stale && r.currentGeneration(t, v)
}

// Successive reports add and update findings by id; omitting an earlier finding
// never removes it. A changed finding has to be disposed of again.
func (s *Service) recordInvestigationFindings(ctx context.Context, t Todo, worker SessionRef, in []investigationFinding, now time.Time) (uint64, error) {
	s.reviewDismissals.actions.acquire(t.ID)
	defer s.reviewDismissals.actions.release(t.ID)
	readonly, readErr := s.readonlyStage(ctx, t.ID)
	if readErr != nil {
		return 0, readErr
	}
	var version uint64
	var blocked error
	_, _, err := s.updateSupervisionGuardedAt(ctx, t.ID, now, func(cur Todo) bool {
		if cur.DoneAt != nil || s.activeTodoOf(worker.MachineID, worker.SessionID) != cur.ID {
			blocked = errors.New("the task is no longer open for this reporting Agent")
			return false
		}
		return true
	}, func(v *Supervision) bool {
		if v.Investigation == nil && readonly {
			v.Investigation = &investigationFindings{Required: true}
		}
		if v.Investigation == nil {
			if len(in) == 0 {
				return false
			}
			blocked = errors.New("report_to_supervisor findings require a task started with multi_issue_report: true")
			return false
		}
		r := v.Investigation
		current, _ := s.todoNow(t.ID)
		if !r.ReportedAt.IsZero() && now.Before(r.ReportedAt) {
			blocked = errors.New("a newer investigation report is already recorded")
			return false
		}
		version = r.Version
		changed := !r.current(current, v) || r.Worker != worker
		for _, f := range in {
			i := slices.IndexFunc(r.Items, func(item recordedFinding) bool { return item.ID == f.ID })
			if i >= 0 && r.Items[i].investigationFinding == f {
				continue
			}
			next := recordedFinding{investigationFinding: f, ReportedAt: now.UTC()}
			if i >= 0 {
				r.Items[i] = next
			} else {
				r.Items = append(r.Items, next)
			}
			changed = true
		}
		if len(r.Items) > maxInvestigationFindings {
			blocked = fmt.Errorf("this report already holds %d investigation findings", maxInvestigationFindings)
			return false
		}
		if !changed {
			return false
		}
		version++
		r.Version, r.Round, r.ReportedAt, r.Worker, r.Stale = version, v.Round, now.UTC(), worker, false
		// A later empty array cannot erase or confirm an earlier finding.
		if len(r.Items) == 0 {
			r.Confirmed = version
			r.Items = []recordedFinding{}
		}
		v.Investigation = r
		return true
	})
	if err != nil {
		return 0, err
	}
	return version, blocked
}
func (r *investigationFindings) unreportedEmpty() bool {
	return r == nil || closeoutgate.UnreportedInvestigation(r.Version, r.Confirmed, r.Round, r.Stale, r.Required, r.ReportedAt, r.Worker.MachineID, r.Worker.SessionID, len(r.Items))
}
func (r *investigationFindings) review(t Todo, v *Supervision, in findingReview, allowStale bool) error {
	if r.unreportedEmpty() {
		return errors.New("this task has no investigation findings report to review")
	}
	if r.Version == 0 || r.Version != in.Version || (!r.current(t, v) && !allowStale) {
		return errors.New("the investigation findings changed or have not been reported for this round. Review the current version")
	}
	wasStale := !r.current(t, v)
	seen := make(map[string]bool, len(in.Dispositions))
	explicitDisposed := make(map[string]bool, len(in.Dispositions))
	for _, d := range in.Dispositions {
		i := slices.IndexFunc(r.Items, func(f recordedFinding) bool { return f.ID == d.ID })
		if i < 0 || seen[d.ID] {
			return fmt.Errorf("unknown or repeated investigation finding %q", d.ID)
		}
		seen[d.ID] = true
		var explicit bool
		var err error
		d.FollowUp, d.FollowUps, d.WaitTarget, d.Done, d.Drop, d.NeedsUser, explicit, err = taskapp.CleanFindingDisposition(
			d.ID, d.FollowUp, d.FollowUps, d.WaitTarget, d.Done, d.Drop, d.NeedsUser,
		)
		if err != nil {
			return err
		}
		if explicit {
			explicitDisposed[d.ID] = true
		}
		r.Items[i].Disposition = d
	}
	var waitIDs []string
	for _, f := range r.Items {
		if f.Disposition.WaitTarget != "" {
			waitIDs = append(waitIDs, f.ID)
		}
	}
	if len(waitIDs) > 1 {
		return fmt.Errorf("at most one investigation finding may use wait_target at a time (got %s); give follow_up_todo_id, done_evidence, owner_drop_decision_id, or needs_user_todo_id for the others",
			strings.Join(waitIDs, ", "))
	}
	if wasStale {
		if len(r.Items) > 0 {
			var missing []string
			for _, f := range r.Items {
				if !explicitDisposed[f.ID] {
					missing = append(missing, f.ID)
				}
			}
			if len(missing) > 0 {
				return fmt.Errorf("stale investigation findings require fresh verification via rework or an explicit disposition "+
					"(follow_up_todo_id, done_evidence, owner_drop_decision_id, needs_user_todo_id, or wait_target) for every finding: missing %s",
					strings.Join(missing, ", "))
			}
		}
		r.Stale = false
		r.Round = v.Round
		if t.ReopenedAt != nil && r.ReportedAt.Before(*t.ReopenedAt) {
			r.ReportedAt = *t.ReopenedAt
		}
		for _, a := range t.Agents {
			if a.active() && a.LinkedAt.After(r.ReportedAt) {
				r.ReportedAt = a.LinkedAt
			}
		}
	}
	r.Confirmed = in.Version
	return nil
}
func sameActiveAgents(a, b []TodoAgent) bool {
	return slices.EqualFunc(a, b, func(a, b TodoAgent) bool {
		return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.LinkedAt.Equal(b.LinkedAt)
	})
}
func (s *Service) todoAgentPositivelyStopped(ctx context.Context, a TodoAgent) bool {
	list, err := s.sessions(ctx, a.MachineID)
	if err != nil {
		return false
	}
	matched := false
	for _, c := range list {
		if !sessionNamesID(c, a.SessionID) {
			continue
		}
		matched = true
		if !(c.Archived || switchStopped(c)) {
			return false
		}
	}
	if matched {
		return true
	}
	return s.todoAgentConfirmedMissing(ctx, a)
}
func orphanCoversAgent(o TodoOrphan, a TodoAgent) bool {
	return taskapp.OrphanCoversAgent(o.key, a.MachineID, a.SessionID)
}
func (s *Service) todoAgentLiveListed(ctx context.Context, a TodoAgent) bool {
	return s.todoAgentLiveListedAt(ctx, a, false, TodoOrphan{}, time.Now())
}
func (s *Service) todoAgentLiveListedAt(ctx context.Context, a TodoAgent, hasOrphan bool, o TodoOrphan, now time.Time) bool {
	devices := s.devices(ctx)
	reachable := false
	for _, d := range devices {
		if d.ID == a.MachineID {
			reachable = d.Reachable
			break
		}
	}
	if !reachable {
		return true
	}
	connected := s.models().DeviceConnectedAt(a.MachineID)
	if !connected.IsZero() && now.Sub(connected) < orphanReconnectWait {
		return true
	}
	if hasOrphan && !connected.IsZero() && (o.observed.IsZero() || connected.After(o.observed)) {
		return true
	}
	list, err := s.sessions(ctx, a.MachineID)
	if err != nil {
		return true
	}
	matched := false
	for _, c := range list {
		if !sessionNamesID(c, a.SessionID) {
			continue
		}
		matched = true
		if !(c.Archived || switchStopped(c)) &&
			agentGone(orphanAgent{machine: a.MachineID, session: a.SessionID, reachable: true, listed: true, c: c, connected: connected}, now) == "" {
			return true
		}
	}
	if matched {
		return false
	}
	if s.todoAgentConfirmedMissing(ctx, a) {
		return false
	}
	if hasOrphan && (o.Reason == orphanClosed || o.Reason == orphanError) && orphanCoversAgent(o, a) &&
		agentGone(orphanAgent{machine: a.MachineID, session: a.SessionID, reachable: true, listed: false, connected: connected}, now) == orphanClosed {
		return false
	}
	return true
}

// investigationWorkerGone reports whether open to-do t currently has no active Agent
// that can produce a fresh findings report. It returns the active-agent snapshot so
// callers can re-check under the todo write lock that no replacement Agent was linked.
// Live or unreachable Agents stay fail-closed.
func (s *Service) investigationWorkerGone(ctx context.Context, t Todo) ([]TodoAgent, bool) {
	active := activeTodoAgents(t)
	if len(active) == 0 {
		return active, true
	}
	allStopped := true
	for _, a := range active {
		if !s.todoAgentPositivelyStopped(ctx, a) {
			allStopped = false
			break
		}
	}
	if allStopped {
		return active, true
	}
	o, ok := s.orphanOf(t.ID)
	if !ok || (o.Reason != orphanClosed && o.Reason != orphanError) {
		return nil, false
	}
	now := time.Now()
	for _, a := range active {
		if !o.Since.IsZero() && a.LinkedAt.After(o.Since) || !orphanCoversAgent(o, a) || s.todoAgentLiveListedAt(ctx, a, true, o, now) {
			return nil, false
		}
	}
	return active, true
}
func (t Todo) hasStaleInvestigationReport() bool {
	return t.DoneAt == nil && t.Supervision != nil && t.Supervision.Investigation != nil && t.Supervision.Investigation.Version > 0 && t.Supervision.Investigation.Stale
}
func (s *Service) checkStaleInvestigationCancelWorkers(ctx context.Context, t Todo) ([]TodoAgent, bool) {
	if t.DoneAt != nil || t.Supervision == nil || t.Supervision.Investigation.unreportedEmpty() || t.hasStaleInvestigationReport() || t.Supervision.Investigation.current(t, t.Supervision) {
		return nil, false
	}
	return s.investigationWorkerGone(ctx, t)
}

// Cancellation ends the investigation without claiming its findings were resolved.
// Findings received from another investigation remain protected by the caller.
func currentInvestigationCancelAllowed(t Todo) bool {
	return t.DoneAt == nil && t.Supervision != nil && t.Supervision.Investigation != nil &&
		t.Supervision.Investigation.current(t, t.Supervision)
}
func staleInvestigationCancelAllowed(cur Todo, checked []TodoAgent, workersGone bool) bool {
	return cur.hasStaleInvestigationReport() ||
		(workersGone && cur.Supervision != nil && cur.Supervision.Investigation != nil &&
			!cur.Supervision.Investigation.current(cur, cur.Supervision) &&
			sameActiveAgents(activeTodoAgents(cur), checked))
}
func followUpFact(parent, target Todo) closeoutgate.FollowUp {
	doneWhen, criteria := []string(nil), []db.TodoCriterion(nil)
	if target.Supervision != nil {
		doneWhen, criteria = target.Supervision.DoneWhen, target.Supervision.Criteria
	}
	return closeoutgate.NewFollowUp(target.ID, parent.ID, target.PartOf, target.Title, target.Notes, target.DoneBy, target.StartError, doneWhen, criteria, target.After, target.DoneAt, target.Cancelled(), target.isConcern(), target.Supervision != nil && target.Supervision.Supervisor != "").WithBindRoot(parent.PartOf)
}
func (s *Service) investigationActionCovered(ctx context.Context, parent Todo, f recordedFinding, closing bool) bool {
	ids := f.Disposition.followUpIDs()
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		target, ok := s.todoNow(id)
		if !ok || (!followUpFact(parent, target).OpenCovered(closing || parent.DoneAt != nil, f.Next) &&
			!s.ownerAbandonedFollowUp(ctx, target, f)) {
			return false
		}
	}
	return true
}

// A pending finding can open a decision on a linked piece without starting another Agent.
func (s *Service) investigationDecisionPiece(ctx context.Context, self string, child Todo, question string) bool {
	parent, ok := s.todoNow(child.PartOf)
	return ok && parent.DoneAt == nil && parent.Supervision != nil && parent.Supervision.Investigation != nil &&
		s.canReviewLedger(ctx, self, parent, parent.Supervision) &&
		slices.ContainsFunc(parent.Supervision.Investigation.Items, func(f recordedFinding) bool { return f.Next == question })
}
func (s *Service) investigationDecisionMatches(ctx context.Context, parent Todo, f recordedFinding, allowOpen bool) bool {
	target, ok := s.todoNow(f.Disposition.NeedsUser)
	if !ok || target.ID == parent.ID || target.PartOf != parent.ID || target.Cancelled() {
		return false
	}
	ask, ok := s.askCopy(target.ID)
	if !ok || !decideAsk(&ask) || ask.Superseded || acceptAskStale(&ask, target) ||
		(ask.Reason != f.Next && ask.Headline != f.Next) || ask.AskedAt.Before(f.ReportedAt.Truncate(time.Microsecond)) {
		return false
	}
	if allowOpen && target.Supervision.state(target) == reviewNeedsUser && decisionOpen(&ask, target) {
		return true
	}
	st := s.todoDB()
	if ask.AcceptedAt.IsZero() || st == nil {
		return false
	}
	decisions, err := st.ListTodoDecisions(ctx, target.ID, false)
	return err == nil && slices.ContainsFunc(decisions, func(d db.TodoDecisionRow) bool {
		return (d.Question == f.Next || ask.Headline == f.Next && d.Question == ask.Reason) &&
			!d.CreatedAt.Before(ask.AskedAt.Truncate(time.Microsecond)) &&
			(d.Source == db.DecisionManual || ask.ByDefault && d.Source == db.DecisionAgent)
	})
}
func findingActionMet(v *Supervision, next string) bool {
	return v != nil && taskapp.FindingActionMet(v.Criteria, next)
}
func (s *Service) findingDoneCovered(parent Todo, v *Supervision, next string) bool {
	if findingActionMet(v, next) {
		return true
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, target := range s.todos.todos {
		if target != nil && followUpFact(parent, *target).CompletedMet(next) {
			return true
		}
	}
	return false
}
func (s *Service) investigationDropRecorded(ctx context.Context, id string, f recordedFinding) bool {
	if st := s.todoDB(); st != nil {
		if decisions, err := st.ListTodoDecisions(ctx, id, false); err == nil {
			return slices.ContainsFunc(decisions, func(d db.TodoDecisionRow) bool {
				return taskapp.OwnerFindingDrop(d, f.Disposition.Drop, f.ID, f.ReportedAt)
			})
		}
	}
	return false
}

// hasLaterWorkerAgent reports whether any Agent record on t (including released or
// dismissed replacement workers) was linked after r.ReportedAt by a different session.
func hasLaterWorkerAgent(t Todo, r *investigationFindings) bool {
	for _, a := range t.Agents {
		if a.LinkedAt.After(r.ReportedAt) &&
			(a.MachineID != r.Worker.MachineID || a.SessionID != r.Worker.SessionID) {
			return true
		}
	}
	return false
}
func confirmedStaleFindingsEligible(t Todo, v *Supervision, r *investigationFindings) bool {
	if v == nil || r == nil || !r.Stale || r.Version == 0 || r.Confirmed != r.Version {
		return false
	}
	state := v.state(t)
	if state != reviewUserCheck && state != reviewAccepted {
		return false
	}
	return r.currentGeneration(t, v) && !hasLaterWorkerAgent(t, r)
}

// probeConfirmedStaleWorkers runs the network-bound worker-liveness check strictly
// OUTSIDE s.todos.writing and s.supervise.writeMu, returning the active-agent snapshot
// for locked verification in confirmedStaleFindingsCoveredLocked.
func (s *Service) probeConfirmedStaleWorkers(ctx context.Context, t Todo) ([]TodoAgent, bool) {
	if t.Supervision == nil || !confirmedStaleFindingsEligible(t, t.Supervision, t.Supervision.Investigation) {
		return nil, false
	}
	checkCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return s.investigationWorkerGone(checkCtx, t)
}

func (s *Service) staleFollowUpsResolved(ctx context.Context, parent Todo, f recordedFinding) bool {
	for _, id := range f.Disposition.followUpIDs() {
		target, ok := s.todoNow(id)
		if !ok || !followUpFact(parent, target).StaleResolved(f.Next, target.Cancelled() && s.ownerAbandonedFollowUp(ctx, target, f)) {
			return false
		}
	}
	return true
}

// confirmedStaleFindingsCoveredLocked reports whether a stale investigation report whose
// recorded version was already confirmed by the supervisor is in user_check/accepted,
// has no live or replacement worker left (verified against the pre-probed snapshot),
// and every finding is already durably resolved. It performs ZERO network RPCs.
func (s *Service) confirmedStaleFindingsCoveredLocked(ctx context.Context, t Todo, v *Supervision, r *investigationFindings, checked []TodoAgent, workersGone bool) bool {
	if !workersGone || !confirmedStaleFindingsEligible(t, v, r) || !sameActiveAgents(activeTodoAgents(t), checked) {
		return false
	}
	for _, f := range r.Items {
		d := f.Disposition
		switch {
		case d.Done != "" && (s.findingDoneCovered(t, v, f.Next) || d.DoneScoped):
		case len(d.followUpIDs()) > 0 && s.staleFollowUpsResolved(ctx, t, f):
		case d.NeedsUser != "" && s.investigationDecisionMatches(ctx, t, f, false):
		case d.Drop != "" && s.investigationDropRecorded(ctx, t.ID, f):
		default:
			return false
		}
	}
	return true
}
func (s *Service) investigationTransitionError(ctx context.Context, t Todo, v *Supervision, park *ParkEvidence) error {
	return s.investigationTransitionErrorWithProbe(ctx, t, v, park, nil, false)
}
func (s *Service) investigationTransitionErrorWithProbe(ctx context.Context, t Todo, v *Supervision, park *ParkEvidence, checked []TodoAgent, workersGone bool) error {
	if v == nil || v.Investigation.unreportedEmpty() {
		return nil
	}
	r := v.Investigation
	if (!r.current(t, v) || r.Confirmed != r.Version) && !(r.Version > 0 && park != nil && closeoutgate.SupervisorParkBypassesReviewGate(park.SupervisorInitiated)) { // explicit supervisor park may leave an unconfirmed report open (#33522)
		if park == nil && s.confirmedStaleFindingsCoveredLocked(ctx, t, v, r, checked, workersGone) {
			return nil
		}
		if supervisor := s.investigationSupervisorName(ctx, v); supervisor != nil {
			return i18n.ErrEnglish("assistant-tasks.investigation_review_required_by_supervisor", i18n.Args{"supervisor": supervisor})
		}
		return i18n.ErrEnglish("assistant-tasks.investigation_review_required")
	}
	var missing []string
	waitUsed, parkCoversOne := false, false
	for _, f := range r.Items {
		d := f.Disposition
		switch {
		case d.Done != "" && (s.findingDoneCovered(t, v, f.Next) || d.DoneScoped):
			continue
		case len(d.followUpIDs()) > 0 && s.investigationActionCovered(ctx, t, f, park == nil):
			continue
		case d.NeedsUser != "" && s.investigationDecisionMatches(ctx, t, f, true):
			continue
		case d.Drop != "" && s.investigationDropRecorded(ctx, t.ID, f):
			continue
		case d.WaitTarget != "" && park != nil && park.NextActor == nextActorExternal && park.InteractionID == "" &&
			!waitUsed && d.WaitTarget == park.Target:
			waitUsed, parkCoversOne = true, true
		default:
			missing = append(missing, f.ID+" ("+f.Summary+")")
		}
	}
	if gate.Disposed(len(r.Items), len(missing)) {
		return nil
	}
	if park != nil && (park.SupervisorInitiated || parkCoversOne) {
		return nil
	}
	findings := strings.Join(missing, ", ")
	if supervisor := s.investigationSupervisorName(ctx, v); supervisor != nil {
		return i18n.ErrEnglish("assistant-tasks.investigation_findings_open_by_supervisor", i18n.Args{"supervisor": supervisor, "findings": findings})
	}
	return i18n.ErrEnglish("assistant-tasks.investigation_findings_open", i18n.Args{"findings": findings})
}

func (s *Service) investigationAggregateError(ctx context.Context, t Todo, v *Supervision, checks []ReviewCheck) error {
	if v == nil || v.Investigation == nil || !v.Investigation.current(t, v) || v.Investigation.Confirmed != v.Investigation.Version { // stale/unconfirmed keep the write-boundary transition
		return nil
	}
	if gaps := s.investigationFindingGaps(ctx, t, v, v.Investigation.Items, checks); len(gaps) > 0 {
		return errors.New(closeoutgate.Aggregate(closeoutgate.Gap{}, gaps, nil))
	}
	return nil
}
func (s *Service) investigationFindingGaps(ctx context.Context, t Todo, v *Supervision, items []recordedFinding, checks []ReviewCheck) []closeoutgate.Gap {
	var gaps []closeoutgate.Gap
	for _, f := range items {
		gaps = append(gaps, closeoutgate.ForFinding(s.findingCloseoutFacts(ctx, t, v, f, checks))...)
	}
	return gaps
}
func (s *Service) findingCloseoutFacts(ctx context.Context, t Todo, v *Supervision, f recordedFinding, checks []ReviewCheck) closeoutgate.Facts {
	d := f.Disposition
	b := closeoutgate.NewFacts(f.ID, f.Summary, f.Next).BriefClosed(t.DoneAt != nil)
	switch {
	case d.Done != "":
		b.Done(d.Done)
		scoped := taskapp.FindingDoneWhenHas(v.DoneWhen, f.Next)
		b.Scope(scoped, findingActionMet(v, f.Next), s.findingDoneCovered(t, v, f.Next), d.DoneScoped)
	case len(d.followUpIDs()) > 0:
		for _, id := range d.followUpIDs() {
			target, ok := s.todoNow(id)
			if !ok {
				b.FollowUp(id, false, false, false, false, false, false)
				continue
			}
			fu := followUpFact(t, target)
			b.FollowUp(id, true, target.DoneAt == nil, target.Supervision != nil && target.Supervision.Supervisor != "", gate.Linked(t.ID, t.PartOf, target.PartOf, target.After), fu.HandoffBound(f.Next), fu.CompletedMet(f.Next))
		}
	case d.NeedsUser != "":
		b.Decision(s.investigationDecisionMatches(ctx, t, f, true))
	case d.Drop != "":
		b.Drop(s.investigationDropRecorded(ctx, t.ID, f))
	}
	if slices.ContainsFunc(checks, func(c ReviewCheck) bool { return sameCriterion(c.Criterion, f.Next) && !c.Met }) {
		b.Contradiction()
	}
	return b.Build()
}

// investigationSupervisorName uses the ledger's supervisor and keeps the main chat label localizable by the caller.
func (s *Service) investigationSupervisorName(ctx context.Context, v *Supervision) any {
	id := v.Supervisor
	if id == "" || strings.Contains(id, "/") { // task-leader Agent references do not identify Assistant chats
		return nil
	}
	if _, extension := ctx.Value(extensionReaderKey{}).(extensionGrant); extension {
		return nil // a to-do write grant alone does not confer access to conversation titles
	}
	// Several callers hold a to-do or ledger writer here. A missing label can use the original refusal immediately.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	if id == cfg.Main || cfg.Main != "" && isFormerMain(cfg, id) {
		return i18n.ErrEnglish("assistant-feishu_cards.main_chat")
	}
	leader := s.supervisionRoleOf(ctx, id).IsLeader()
	var d direction
	if seat, _ := s.activeSupervisor(ctx, id); seat.IsDirection() {
		d, _, _ = s.directionSnapshot(ctx, id)
	}
	// Match the main-chat fallback in canReviewLedger for legacy assignments.
	if leader && d.Outside != nil || !leader && !v.assigned() {
		if cfg.Main != "" {
			return i18n.ErrEnglish("assistant-feishu_cards.main_chat")
		}
		return nil
	}
	titles, _ := s.conversationTitles()
	name := oneLine(cmp.Or(s.directionNames(ctx, cfg, titles, true)[id], titles[id].title))
	if name == "" || name == id {
		if c, ok := s.session(ctx, cmp.Or(d.MachineID, cfg.MachineID), id); ok && c.Assistant && !c.IsDeleted() {
			name = oneLine(searchTitleOf(c, cfg.Main))
		}
	}
	if name == "" || name == id {
		return nil
	}
	return i18n.Verbatim(name)
}

// findingsTakeoverSupervisor probes (strictly outside write locks) whether main conversation self
// may step in to review or dispose of findings on t because t's recorded supervisor is archived,
// deleted, or confirmed unavailable. It returns the ledger supervisor ID to re-verify under lock.
func (s *Service) findingsTakeoverSupervisor(ctx context.Context, self string, t Todo) (string, bool) {
	if !s.isMain(ctx, self) || t.Origin == "" || t.Supervision == nil || t.Supervision.Supervisor == "" {
		return "", false
	}
	origSup, sup := t.Supervision.Supervisor, t.Supervision.Supervisor
	if s.isLeaderRef(sup) {
		sup, _ = s.supervisorAboveTask(ctx, t)
	}
	cfg := s.settings(ctx)
	if !taskapp.FindingsTakeoverEligible(true, true, sup, cfg.Main, s.isBackground(ctx, sup), s.isLeaderRef(sup)) {
		return "", false
	}
	archived, archErr := s.archiveSnapshot(ctx)
	var d direction
	if seat, _ := s.activeSupervisor(ctx, sup); seat.IsDirection() {
		d, _, _ = s.directionSnapshot(ctx, sup)
	}
	if decided, allowed := taskapp.FindingsTakeoverStoreUnavailable(archErr != nil, archErr == nil && archived[sup] != nil, d.Outside != nil, false, false, false); decided {
		return origSup, allowed
	}
	machine := s.directionMachine(ctx, cfg, sup)
	if machine == "" {
		return "", false
	}
	_, deleted, delErr := s.deletedConversation(ctx, machine, sup)
	inbox, inboxKnown := s.inboxOrigin(ctx, machine, sup)
	_, aside, asideKnown, _ := s.asideParent(ctx, machine, sup)
	if decided, allowed := taskapp.FindingsTakeoverStoreUnavailable(false, false, false, delErr == nil && deleted, inboxKnown && inbox, asideKnown && aside); decided {
		return origSup, allowed
	}
	invMachine, invID, invRuntime := machine, sup, ""
	if st, ok := s.store().(logicalhistory.LogicalConversationStore); ok {
		lc, lcErr := s.physicalLogicalConversation(ctx, st, machine, sup)
		decided, allowed, checkZeroTurn, m, id, rt := taskapp.ResolveLogicalTakeoverTarget(lc, lcErr, machine, sup)
		if decided {
			return origSup, allowed
		}
		if checkZeroTurn {
			if seg, hasActive := lc.Active(); hasActive && s.logicalHistory().IsZeroTurnPreparedSegment(ctx, lc, seg) {
				return origSup, false
			}
		}
		invMachine, invID, invRuntime = m, id, rt
	}
	if c, ok := s.session(ctx, machine, sup); ok {
		if taskapp.SideConversationListedStatus(c) != "" {
			return origSup, true
		}
		ns, nsOK := s.nodeSession(machine, sup)
		if !c.LogicalPlaceholder && (!nsOK || !ns.LogicalPlaceholder) {
			return origSup, false
		}
	}
	if arch, ok, err := s.archivedRow(ctx, machine, sup); err == nil && ok && arch.Archived {
		return origSup, true
	}
	var online, readOK, listed, rowLive, ready bool
	if physical := s.logicalHistory().PhysicalDevices(); physical != nil {
		sum, found := physical.Summary(invMachine)
		online = found && sum.Online && sum.Reachable
	} else if dev, ok := s.device(ctx, invMachine); ok {
		online = dev.Online && dev.Reachable
	}
	if online {
		if list, err := s.sessions(ctx, invMachine); err == nil {
			readOK = true
			listed, rowLive, ready = taskapp.FindingsTakeoverInventoryCheck(sup, invID, invRuntime, list)
		}
	}
	return origSup, taskapp.FindingsTakeoverSessionUnavailable(false, false, false, online, readOK, listed, rowLive, s.supervisionRoleOf(ctx, sup).IsLeader(), ready)
}

const reviewFindings = "findings"

func (s *Service) autoBindFindingFollowUps(ctx context.Context, parent Todo, in *findingReview) {
	if in == nil || parent.Supervision == nil || parent.Supervision.Investigation == nil {
		return
	}
	report := parent.Supervision.Investigation
	bindRoot := cmp.Or(parent.PartOf, parent.ID)
	for _, d := range in.Dispositions {
		idx := slices.IndexFunc(report.Items, func(x recordedFinding) bool { return x.ID == d.ID })
		if idx < 0 {
			continue
		}
		next := report.Items[idx].Next
		for _, id := range []string{d.FollowUp} { // never a split's: each receiver must name the action itself (#17981)
			target, ok := s.todoNow(id)
			if !ok {
				continue
			}
			plan := followUpFact(parent, target).BindPlanFor(next)
			if plan.SetPartOf() {
				updated, err := s.editTodo(ctx, id, db.TodoEdit{PartOf: &bindRoot})
				if err != nil {
					s.logf("closeout gate: auto-bind follow-up %s to %s: %v", id, bindRoot, err)
					continue
				}
				target = updated
			}
			if notes := plan.Note(); notes != "" {
				if _, err := s.editTodo(ctx, id, db.TodoEdit{Notes: &notes}); err != nil {
					s.logf("closeout gate: write next action into follow-up %s: %v", id, err)
				}
			}
		}
	}
}
func (s *Service) recordCloseoutRejection(ctx context.Context, id, reason string, now time.Time) {
	reason = cmp.Or(clipOneLine(reason, 500), "closeout check failed")
	_, _, err := s.updateSupervisionAt(ctx, id, now, func(v *Supervision) bool {
		if v.Investigation == nil {
			v.Investigation = &investigationFindings{Rejections: &closeoutgate.Rejection{}}
		} else if v.Investigation.Rejections == nil {
			v.Investigation.Rejections = &closeoutgate.Rejection{}
		}
		v.Investigation.Rejections.Record(reason, now)
		return true
	})
	if err != nil {
		s.logf("closeout gate: record rejection for %s: %v", id, err)
	}
}
func (s *Service) reviewInvestigationFindings(ctx context.Context, t Todo, in *findingReview, checks []ReviewCheck, reviewer string, allowed func(Todo) bool) (string, error) {
	var checkedAgents []TodoAgent
	allowStale := false
	if in != nil && !t.hasStaleInvestigationReport() && t.Supervision != nil && t.Supervision.Investigation != nil && t.Supervision.Investigation.Version > 0 && !t.Supervision.Investigation.current(t, t.Supervision) {
		checkedAgents, allowStale = s.investigationWorkerGone(ctx, t)
	}
	var problem error
	var current Todo
	var report *investigationFindings
	var boundNotes []string
	if in != nil { // structural follow-up binding runs outside the ledger write lock
		s.autoBindFindingFollowUps(ctx, t, in)
	}
	_, _, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		current = cur
		if !allowed(cur) {
			problem = errors.New("only the current supervisor may review the findings")
			return false
		}
		return true
	}, func(v *Supervision) bool {
		if in == nil {
			report = v.Investigation
			return false
		}
		canReviewStale := current.hasStaleInvestigationReport() ||
			(allowStale && sameActiveAgents(activeTodoAgents(current), checkedAgents))
		if problem = v.Investigation.review(current, v, *in, canReviewStale); problem != nil {
			return false
		}
		now := time.Now().UTC()
		for i := range v.Investigation.Items {
			f := &v.Investigation.Items[i]
			if f.Disposition.Done == "" {
				continue
			}
			contradiction := slices.ContainsFunc(checks, func(c ReviewCheck) bool { return sameCriterion(c.Criterion, f.Next) && !c.Met })
			plan := closeoutgate.PlanDoneScopeForClosed(taskapp.FindingDoneWhenHas(v.DoneWhen, f.Next), closeoutgate.CapacityAvailable(len(v.DoneWhen)), current.DoneAt != nil, contradiction)
			if plan.Skip() {
				continue
			}
			if plan.MarkScoped() {
				f.Disposition.DoneScoped = true
				continue
			}
			if plan.AppendCriterion() {
				v.DoneWhen = append(v.DoneWhen, f.Next)
				boundNotes = append(boundNotes, f.Next)
			}
			v.applyChecks([]ReviewCheck{{Criterion: f.Next, Met: true, Evidence: f.Disposition.Done}}, now, "supervisor:"+reviewer)
		}
		current, _ = s.todoNow(t.ID)
		submitted := make([]recordedFinding, 0, len(in.Dispositions))
		for _, d := range in.Dispositions {
			if i := slices.IndexFunc(v.Investigation.Items, func(x recordedFinding) bool { return x.ID == d.ID }); i >= 0 && strings.TrimSpace(d.WaitTarget) == "" {
				submitted = append(submitted, v.Investigation.Items[i])
			}
		}
		gaps := s.investigationFindingGaps(ctx, current, v, submitted, checks)
		if len(gaps) > 0 {
			problem = errors.New(closeoutgate.AggregateFor(closeoutgate.Gap{}, gaps, nil, current.DoneAt != nil))
			return false
		}
		if current.DoneAt != nil {
			if problem = s.investigationTransitionError(ctx, current, v, nil); problem != nil {
				return false
			}
		}
		v.Investigation.Rejections.NoteAction(now) // nil-safe: no streak yet
		return true
	})
	if err != nil {
		return "", err
	}
	if problem != nil {
		if current.Supervision != nil && !current.Supervision.Investigation.unreportedEmpty() {
			s.recordCloseoutRejection(ctx, t.ID, problem.Error(), time.Now())
		}
		return "", problem
	}
	for _, next := range boundNotes {
		_, _ = s.appendFeed(ctx, cmp.Or(t.Origin, supervisorOf(t)), feedRouted, t.ID, map[string]string{"text": i18n.T(i18n.From(ctx), "assistant-tasks.investigation_closeout_acceptance_prefix") + next, "from": routedFromAssistant})
	}
	if in == nil {
		if report.unreportedEmpty() {
			return "This task has no investigation findings report.", nil
		}
		body, err := json.Marshal(report)
		return string(body), err
	}
	s.dismissAgentSendReplyWaitsForTodo(reviewer, t.ID, time.Now(), t.Agents...)
	return closeoutgate.FindingsReviewReply(in.Version, current.DoneAt != nil), nil
}

type receivedFinding struct {
	ParentID  string          `json:"parent_todo_id"`
	FindingID string          `json:"finding_id"`
	Finding   recordedFinding `json:"finding"`
}

// A handoff remains actionable after the parent is closed. Refuse to close its
// receiver without completion evidence so that cancellation cannot hide it.
func (s *Service) investigationReceivedFindings(id string) []receivedFinding {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var found []receivedFinding
	for _, t := range s.todos.todos {
		if t.Supervision != nil && t.Supervision.Investigation != nil {
			r := t.Supervision.Investigation
			for _, f := range r.Items {
				if slices.Contains(f.Disposition.followUpIDs(), id) {
					found = append(found, receivedFinding{ParentID: t.ID, FindingID: f.ID, Finding: f})
				}
			}
		}
	}
	return found
}
func (s *Service) receivedFindingsCloseError(t Todo, checks []ReviewCheck) error {
	return s.receivedFindingsTransitionError(context.Background(), t, checks, false)
}
func (s *Service) receivedFindingsCancelError(ctx context.Context, t Todo) error {
	return s.receivedFindingsTransitionError(ctx, t, nil, true)
}
func (s *Service) receivedFindingsTransitionError(ctx context.Context, t Todo, checks []ReviewCheck, ownerCancel bool) error {
	for _, received := range s.investigationReceivedFindings(t.ID) {
		f := received.Finding
		if ownerCancel && s.ownerAbandonedFollowUp(ctx, t, f) {
			continue
		}
		parentTodo, ok := s.todoNow(received.ParentID)
		if !ok {
			parentTodo = Todo{ID: received.ParentID}
		}
		fu := followUpFact(parentTodo, t)
		if findingActionMet(t.Supervision, f.Next) || !ownerCancel && fu.CriteriaSatisfy(f.Next) || slices.ContainsFunc(checks, func(c ReviewCheck) bool {
			return sameCriterion(c.Criterion, f.Next) && c.Met && strings.TrimSpace(c.Evidence) != ""
		}) {
			continue
		}
		if len(checks) > 0 && taskapp.ReviewChecksHaveEvidence(checks) && fu.HandoffBound(f.Next) &&
			(len(t.Supervision.DoneWhen) == 0 || taskapp.CompleteReviewCriteriaError(t.Supervision.DoneWhen, checks) == nil) {
			continue
		}
		return i18n.ErrEnglish("assistant-tasks.investigation_handoff_open", i18n.Args{"finding": f.Summary, "parent_todo_id": received.ParentID, "finding_id": f.ID})
	}
	return nil
}
func (s *Service) investigationParentDeleteError(t Todo) error {
	if t.Supervision == nil || t.Supervision.Investigation == nil {
		return nil
	}
	for _, f := range t.Supervision.Investigation.Items {
		ids := f.Disposition.followUpIDs()
		if len(ids) == 0 {
			continue
		}
		done := true
		for _, id := range ids {
			target, ok := s.todoNow(id)
			if !ok || !followUpFact(t, target).CompletedMet(f.Next) {
				done = false
				break
			}
		}
		if !done {
			return i18n.ErrEnglish("assistant-tasks.investigation_parent_handoff_open", i18n.Args{"finding": f.Summary})
		}
	}
	return nil
}

// investigationCloseError probes worker liveness lock-free before checking findings.
// Callers holding s.todos.writing or s.supervise.writeMu must pre-probe via
// probeConfirmedStaleWorkers and call investigationCloseErrorWithProbe instead.
func (s *Service) investigationCloseError(ctx context.Context, t Todo) error {
	checked, gone := s.probeConfirmedStaleWorkers(ctx, t)
	return s.investigationCloseErrorWithProbe(ctx, t, checked, gone)
}
func (s *Service) investigationCloseErrorWithProbe(ctx context.Context, t Todo, checked []TodoAgent, workersGone bool) error {
	if err := s.investigationTransitionErrorWithProbe(ctx, t, t.Supervision, nil, checked, workersGone); err != nil {
		return err
	}
	var checks []ReviewCheck
	if v := t.Supervision; v != nil && len(v.Reviews) > 0 {
		r := v.Reviews[len(v.Reviews)-1]
		checks = roundbind.CurrentAcceptedReviewChecks(v.State, t.ReopenedAt, v.ResumedAt, v.DoneWhen, v.Criteria, r.At, r.Verdict == reviewAccepted && r.By == "" && !r.Cannot, r.Checks)
	}
	return s.receivedFindingsCloseError(t, checks)
}
func isInvestigationGuardError(err error) bool {
	var message *i18n.Message
	return errors.As(err, &message) && strings.HasPrefix(message.Key, "assistant-tasks.investigation_")
}
func isInvestigationReviewRequiredError(err error) bool {
	var message *i18n.Message
	return errors.As(err, &message) &&
		(message.Key == "assistant-tasks.investigation_review_required_by_supervisor" ||
			message.Key == "assistant-tasks.investigation_review_required")
}

const (
	investigationReviewWakeCooldown = 10 * time.Minute
	maxInvestigationWakes           = 256
)

// notifySupervisorInvestigationReviewBlocked emits a deduped supervisor handoff wake
// when an owner Pass/close/delete is legitimately blocked by unconfirmed or stale
// investigation findings, since only the supervisor can confirm findings via task_review.
// Callers must NOT hold s.accept.mu, s.todos.writing, s.todos.mu, or s.supervise.mu.
func (s *Service) notifySupervisorInvestigationReviewBlocked(ctx context.Context, t Todo, err error) {
	if !isInvestigationReviewRequiredError(err) || t.DoneAt != nil || t.Supervision == nil || t.Supervision.Investigation == nil {
		return
	}
	v := t.Supervision
	r := v.Investigation
	if !s.autoSupervisionOn(ctx) || s.reporterStopped(ctx, t.Origin) {
		return
	}
	stateKey := fmt.Sprintf("r%d|v%d|c%d|stale=%t", v.Round, r.Version, r.Confirmed, r.Stale)
	now := time.Now()
	nextSeq := uint64(1)
	b := &s.supervise
	b.mu.Lock()
	if prev, ok := b.investigationWakes[t.ID]; ok && prev.key == stateKey {
		if now.Sub(prev.at) < investigationReviewWakeCooldown {
			b.mu.Unlock()
			return
		}
		nextSeq = prev.seq + 1
	}
	b.mu.Unlock()
	state := "unconfirmed"
	if r.Stale {
		state = "stale"
	}
	sig := superviseSignal{
		Todo:    t.ID,
		Kind:    sigIdle,
		Key:     fmt.Sprintf("investigation-review|%s|n%d", stateKey, nextSeq),
		Handoff: true,
		Detail: fmt.Sprintf(
			"Owner tried to accept or close this task, but closure was blocked because investigation findings (version %d, confirmed %d, %s) require supervisor review. Inspect the task and call task_review(verdict=%q, findings_review=...) to confirm or dispose of every finding so the owner can proceed.",
			r.Version, r.Confirmed, state, reviewFindings,
		),
	}
	if !s.signalReplacing(nil, sig) {
		return
	}
	b.mu.Lock()
	if b.investigationWakes == nil {
		b.investigationWakes = map[string]investigationWakeRecord{}
	}
	cur, exists := b.investigationWakes[t.ID]
	if exists && cur.at.After(now) {
		b.mu.Unlock()
		return
	}
	if !exists && len(b.investigationWakes) >= maxInvestigationWakes {
		for id, rec := range b.investigationWakes {
			if now.Sub(rec.at) >= investigationReviewWakeCooldown {
				delete(b.investigationWakes, id)
			}
		}
		for len(b.investigationWakes) >= maxInvestigationWakes {
			var oldestID string
			var oldestAt time.Time
			for id, rec := range b.investigationWakes {
				if oldestID == "" || rec.at.Before(oldestAt) {
					oldestID, oldestAt = id, rec.at
				}
			}
			delete(b.investigationWakes, oldestID)
		}
	}
	if exists && cur.key == stateKey && cur.seq > nextSeq {
		nextSeq = cur.seq
	}
	b.investigationWakes[t.ID] = investigationWakeRecord{key: stateKey, at: now, seq: nextSeq}
	b.mu.Unlock()
}

func (s *Service) sweepCloseoutRejectionReminders(ctx context.Context, now time.Time) {
	if !s.supervise.closeoutRejectSweep.Allow(now, closeoutRejectSweepEvery) {
		return
	}
	for _, t := range s.staleOpenTodos() {
		if t.Supervision == nil || t.Supervision.Investigation == nil || t.Supervision.Investigation.Rejections == nil {
			continue
		}
		rj := t.Supervision.Investigation.Rejections
		rs, due := rj.ReminderSignal(now)
		if !due {
			continue
		}
		sig := superviseSignal{Todo: t.ID, Kind: sigIdle, Handoff: true, Key: rs.Key(), Detail: rs.Detail(), To: s.todoReadySupervisor(ctx, s.settings(ctx), t)}
		if !s.signalReplacing(nil, sig) {
			continue
		}
		lastAt := rj.LastAt()
		_, _, _ = s.updateSupervisionAt(ctx, t.ID, now, func(cur *Supervision) bool {
			return cur.Investigation != nil && cur.Investigation.Rejections.MarkRemindedIfCurrent(lastAt, now)
		})
	}
}
