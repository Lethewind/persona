package book

import (
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/freshness"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// EffectiveRuntime returns a todo's effective runtime phase and wait state without allocating a copy.
// Completed tasks report done with no wait, and tasks reopened after their last runtime update clear stale
// pre-reopen waits back to working.
func (t Todo) EffectiveRuntime() (assistantwire.TaskPhase, *assistantwire.TaskWaitState) {
	phase, wait := t.Phase, t.WaitState
	if phase.Valid() {
		switch {
		case t.DoneAt != nil:
			return assistantwire.TaskPhaseDone, nil
		case t.ReopenedAt != nil && t.RuntimeAt.Before(*t.ReopenedAt):
			return assistantwire.TaskPhaseWorking, nil
		}
	}
	return phase, wait
}

// CopyTodo returns the snapshot root readers and mutation paths get. It shares nothing a caller can change with t: every
// pointer, slice and map is its own (TestCopyTodoSharesNothing fails for a new field left out). The one pointer kept is
// a history row's brief entry, which only package briefs can write.
func CopyTodo(t *Todo) Todo {
	if t == nil {
		return Todo{}
	}
	out := *t
	out.ApplyCompletion(OwnCopy(t.DoneAt), t.DoneBy, t.DoneReason, t.StartError)
	phase, wait := t.EffectiveRuntime()
	out.Phase, out.WaitState = phase, OwnCopy(wait)
	if t.PlanPending && t.DoneAt == nil && !t.StageVerified && taskview.StageIndex(t.Stage) <= taskview.StageIndex("develop") {
		out.Stage = "plan" // approval is current, not a rollback of the stored forward-only stage
	}
	out.Terminal = OwnCopy(t.Terminal)
	out.Historical = t.Historical.clone()
	if out.GoalReview = OwnCopy(t.GoalReview); out.GoalReview != nil {
		out.GoalReview.Artifacts = slices.Clone(t.GoalReview.Artifacts)
	}
	out.ReopenedAt, out.CancelledAt = OwnCopy(t.ReopenedAt), OwnCopy(t.CancelledAt)
	out.RestoredAt, out.SomedayUntil, out.SeenAt = OwnCopy(t.RestoredAt), OwnCopy(t.SomedayUntil), OwnCopy(t.SeenAt)
	out.DueAt, out.RemindAt, out.RemindedAt = OwnCopy(t.DueAt), OwnCopy(t.RemindAt), OwnCopy(t.RemindedAt)
	out.Spaces = make([]TodoSpace, len(t.Spaces))
	copy(out.Spaces, t.Spaces)
	out.After, out.Images, out.PRs = slices.Clone(t.After), slices.Clone(t.Images), slices.Clone(t.PRs)
	out.Agents = CopyAgents(t.Agents)
	out.CriterionObservations = slices.Clone(t.CriterionObservations)
	out.Supervision = t.Supervision.Clone() // callers may edit their copy; never the book's ledger (#36374)
	out.RolePipeline = cloneRolePipeline(t.RolePipeline)
	out.RuntimeBlock, out.Delivery, out.ResultReport = OwnCopy(t.RuntimeBlock), OwnCopy(t.Delivery), OwnCopy(t.ResultReport)
	out.PRStatus = t.PRStatus.Clone()
	out.OtherPRs = slices.Clone(t.OtherPRs)
	for i := range out.OtherPRs {
		out.OtherPRs[i] = *t.OtherPRs[i].Clone()
	}
	out.Check = stages.CloneCheck(t.Check)
	out.Thread, out.Source = OwnCopy(t.Thread), OwnCopy(t.Source)
	out.ExternalRun = freshness.CloneExternalRun(t.ExternalRun)
	out.Responsible = todolist.CloneResponsible(t.Responsible)
	out.Brief = t.Brief.Clone()
	out.Lineage = slices.Clone(t.Lineage)
	for i := range out.Lineage {
		out.Lineage[i].Ended = OwnCopy(out.Lineage[i].Ended)
	}
	out.ToolEnv, out.MergeTrain, out.ImageData = maps.Clone(t.ToolEnv), maps.Clone(t.MergeTrain), maps.Clone(t.ImageData)
	for id, data := range out.ImageData {
		out.ImageData[id] = slices.Clone(data)
	}
	return out
}

// CopyHeader returns a lightweight header-only copy for cold or historical rows, cloning only the slices and
// supervision header fields mutated during list projection.
func CopyHeader(t *Todo, cold bool) Todo {
	row := *t
	if cold {
		row.HistoryHeader = true
	}
	row.After, row.Spaces, row.Agents = slices.Clone(row.After), slices.Clone(row.Spaces), slices.Clone(row.Agents)
	if row.Supervision != nil {
		sv := *row.Supervision
		if len(sv.Criteria) > 0 {
			sv.Criteria = slices.Clone(sv.Criteria)
		}
		row.Supervision = &sv
	}
	return row
}

// CopyAgents returns agents with their own times; never nil, since an app reads [] for no agents.
func CopyAgents(agents []TodoAgent) []TodoAgent {
	out := make([]TodoAgent, len(agents))
	copy(out, agents)
	for i := range out {
		out[i].ReleasedAt, out[i].DismissedAt = OwnCopy(out[i].ReleasedAt), OwnCopy(out[i].DismissedAt)
	}
	return out
}

func (h *HistoricalTodo) clone() *HistoricalTodo {
	if h == nil {
		return nil
	}
	out := *h
	if h.Agents != nil {
		out.Agents = CopyAgents(h.Agents)
	}
	out.Head.Conversations = slices.Clone(h.Head.Conversations)
	if h.Stage != nil {
		stage := h.Stage.Clone()
		out.Stage = &stage
	}
	return &out
}

func cloneRolePipeline(p *assistantwire.RolePipelineSummary) *assistantwire.RolePipelineSummary {
	if p == nil {
		return nil
	}
	out := *p
	out.Stages = slices.Clone(p.Stages)
	for i := range out.Stages {
		out.Stages[i].VerifySeats = slices.Clone(out.Stages[i].VerifySeats)
	}
	out.LastSwap, out.Handler = OwnCopy(p.LastSwap), OwnCopy(p.Handler)
	out.VisibleInDock, out.OwnerActionRequired = OwnCopy(p.VisibleInDock), OwnCopy(p.OwnerActionRequired)
	out.SuggestedActions = slices.Clone(p.SuggestedActions)
	return &out
}

func (r TaskReview) clone() TaskReview {
	if r.WaitReading = OwnCopy(r.WaitReading); r.WaitReading != nil {
		r.WaitReading.Criteria = slices.Clone(r.WaitReading.Criteria)
		r.WaitReading.Artifacts = slices.Clone(r.WaitReading.Artifacts)
	}
	if r.ParkDelay = OwnCopy(r.ParkDelay); r.ParkDelay != nil {
		r.ParkDelay.Evidence, r.ParkDelay.ConsumedAt = r.ParkDelay.Evidence.Clone(), OwnCopy(r.ParkDelay.ConsumedAt)
	}
	if r.WatchObservation = OwnCopy(r.WatchObservation); r.WatchObservation != nil {
		r.WatchObservation.Failure = OwnCopy(r.WatchObservation.Failure)
	}
	if r.Handoff = OwnCopy(r.Handoff); r.Handoff != nil {
		r.Handoff.Deliverables, r.Handoff.OpenRisks = slices.Clone(r.Handoff.Deliverables), slices.Clone(r.Handoff.OpenRisks)
	}
	r.Checks = slices.Clone(r.Checks)
	for i := range r.Checks {
		r.Checks[i].Artifacts, r.Checks[i].Index = slices.Clone(r.Checks[i].Artifacts), OwnCopy(r.Checks[i].Index)
	}
	r.Options = slices.Clone(r.Options)
	for i := range r.Options {
		o := &r.Options[i]
		o.DropsFindings = slices.Clone(o.DropsFindings)
		if o.ExecutionPermission = OwnCopy(o.ExecutionPermission); o.ExecutionPermission != nil {
			o.ExecutionPermission.AllowedModes = slices.Clone(o.ExecutionPermission.AllowedModes)
		}
	}
	if r.DeliveryRecheck = OwnCopy(r.DeliveryRecheck); r.DeliveryRecheck != nil {
		r.DeliveryRecheck.Delivery, r.DeliveryRecheck.QueuedAt = r.DeliveryRecheck.Delivery.clone(), OwnCopy(r.DeliveryRecheck.QueuedAt)
	}
	if r.ExternalPR = OwnCopy(r.ExternalPR); r.ExternalPR != nil {
		r.ExternalPR.CurrentHeadReviewed = OwnCopy(r.ExternalPR.CurrentHeadReviewed)
	}
	r.VerifiedDelivery = r.VerifiedDelivery.clone()
	r.DeliveryVerification = stages.CloneDeliveryVerification(r.DeliveryVerification)
	r.Links = slices.Clone(r.Links)
	r.VisualEvidence, r.Evidence, r.AgentWait = r.VisualEvidence.Clone(), r.Evidence.Clone(), r.AgentWait.Clone()
	r.AutoReviewDisposition, r.Automatic = OwnCopy(r.AutoReviewDisposition), OwnCopy(r.Automatic)
	r.Reply, r.ExternalIssue = OwnCopy(r.Reply), OwnCopy(r.ExternalIssue)
	r.Deadline, r.Reversible = OwnCopy(r.Deadline), OwnCopy(r.Reversible)
	return r
}

func (d *ReviewDelivery) clone() *ReviewDelivery {
	if d == nil {
		return nil
	}
	out := *d
	out.RepoRevision = OwnCopy(d.RepoRevision)
	if out.Stage = OwnCopy(d.Stage); out.Stage != nil {
		out.Stage.PRs = slices.Clone(out.Stage.PRs)
	}
	out.DeliveryPRs, out.DeliveryIssues = slices.Clone(d.DeliveryPRs), slices.Clone(d.DeliveryIssues)
	out.UncheckedPRs, out.PRHeads = slices.Clone(d.UncheckedPRs), maps.Clone(d.PRHeads)
	if a := OwnCopy(d.OwnerAttestation); a != nil {
		a.DeliveryPrs, a.DeliveryIssues, a.PrHeads = slices.Clone(a.DeliveryPrs), slices.Clone(a.DeliveryIssues), maps.Clone(a.PrHeads)
		out.OwnerAttestation = a
	}
	return &out
}

func (f RecordedFinding) clone() RecordedFinding {
	f.Disposition.FollowUps = slices.Clone(f.Disposition.FollowUps)
	f.OwnerAbandonments = maps.Clone(f.OwnerAbandonments)
	for id, decision := range f.OwnerAbandonments {
		decision.DropsFindings = slices.Clone(decision.DropsFindings)
		f.OwnerAbandonments[id] = decision
	}
	f.DeletedAbandonments = maps.Clone(f.DeletedAbandonments)
	return f
}
