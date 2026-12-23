package assistant

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The independent review of a supervised task's change (#2173, docs/assistant/unified-entry.md "Independent review").
// With manager.json agents.review set, a supervised task the judge says is done does not wait for review at once: a
// fresh reviewer agent (its own launcher and model) first reviews the change in a disposable copy of it
// (worktree.snapshot on the agent's computer), seeded only with the task's ask, its done_when and the change from
// git.review, never the working agent's transcript. Blocking findings go back to the agent as the next rework round
// (the supervisor's rework path and maxReworkRounds); no blocking findings, or no round left, and the task waits for
// review as before, the review attached to its ledger (AutoReview) and to the supervisor's message.
//
// The run is a sub-state of the ledger, not a review state of its own: the task stays "" (or rework) while it runs, so
// the apps, which know the review states, show it going on. Its states:
//
//	running ─┬─ clean     no blocking findings: pending_review
//	         ├─ blocking  blocking findings: rework round, or pending_review once the rounds are used
//	         ├─ skipped   non-code task with no Git repository found: pending_review without a failure banner
//	         ├─ failed    no copy, no reviewer, no answer, past its deadline: pending_review as without a review
//	         └─ cancelled the agent worked again, or the supervisor decided, meanwhile: nothing follows from it
//
// Every transition is a compare-and-set on the ledger (the run's id and running), so a turn end, the tick after a hub
// restart and a cancellation decide it once. The reviewer is linked to the todo (source "review", via the run's id)
// released from the start: it is never one of the task's working agents. It is hidden from the session lists and kept
// quiet (no pushes), and once the run ends it is closed and its copy removed (retried by the tick until both went).

// The states of an AutoReview.
const (
	autoRunning   = "running"
	autoClean     = "clean"
	autoBlocking  = "blocking"
	autoSkipped   = "skipped"
	autoFailed    = "failed"
	autoCancelled = "cancelled"
)

// sourceReview is the todo_agents source of a reviewer.
const sourceReview = "review"

// reviewerBy is TaskReview.By for a rework the reviewer's findings started.
const reviewerBy = "reviewer"

// AutoReview is one independent review run, as the ledger keeps it and the apps get it.
type AutoReview struct {
	ID               string                          `json:"id"` // rv_<hex>: the reviewer's todo_agents via
	State            string                          `json:"state"`
	Work             string                          `json:"work"`
	Round            int                             `json:"round"`
	Judged           string                          `json:"judged,omitempty"`
	MachineID        string                          `json:"machine_id"`
	Cwd              string                          `json:"cwd"`
	RepoRoot         string                          `json:"repo_root,omitempty"`
	OtherRepos       []string                        `json:"other_repos,omitempty"`
	SessionID        string                          `json:"session_id,omitempty"`
	Worktree         string                          `json:"worktree,omitempty"`
	Launcher         string                          `json:"launcher,omitempty"`
	Model            string                          `json:"model,omitempty"`
	Effort           string                          `json:"effort,omitempty"`
	WorkerLauncher   string                          `json:"worker_launcher,omitempty"`
	WorkerModel      string                          `json:"worker_model,omitempty"`
	SameModelWarning bool                            `json:"same_model_warning,omitempty"`
	StartedAt        time.Time                       `json:"started_at"`
	DeadlineAt       time.Time                       `json:"deadline_at,omitzero"`
	EndedAt          *time.Time                      `json:"ended_at,omitempty"`
	Outcome          assistantwire.AutoReviewOutcome `json:"outcome,omitempty"`
	Findings         string                          `json:"findings,omitempty"`
	Count            int                             `json:"count"`
	Blocking         int                             `json:"blocking"`
	ReworkRound      int                             `json:"rework_round,omitempty"`
	Turns            int                             `json:"turns,omitempty"`
	ToolCalls        int                             `json:"tool_calls,omitempty"`
	DedupJoined      bool                            `json:"dedup_joined,omitempty"`
	Error            string                          `json:"error,omitempty"`

	workerSessionID string
}

func (a *AutoReview) viewInput(todoID string, now time.Time) assistantwire.AutoReviewViewInput {
	if a == nil {
		return assistantwire.AutoReviewViewInput{}
	}
	return assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID(todoID), RunState: assistantwire.AutoReviewRunState(a.State),
		Outcome: a.Outcome, Launcher: a.Launcher, Model: a.Model,
		WorkerLauncher: a.WorkerLauncher, WorkerModel: a.WorkerModel, SameModelWarning: a.SameModelWarning,
		StartedAt: a.StartedAt, DeadlineAt: a.DeadlineAt, Now: now,
		Count: a.Count, Blocking: a.Blocking, ReworkRound: a.ReworkRound,
		Turns: a.Turns, ToolCalls: a.ToolCalls, FailureText: a.Error, DedupJoined: a.DedupJoined,
	}
}

// storedAutoReview adds the internal source session to the existing ledger JSON.
type storedAutoReview struct {
	AutoReview
	WorkerSessionID string `json:"worker_session_id,omitempty"`
}

// Package-local aliases kept for existing root callers and tests; definitions live in assistant/codereview.
const (
	whyNoChange            = codereview.WhyNoChange
	whyTimeout             = codereview.WhyTimeout
	whyBlocked             = codereview.WhyBlocked
	whyAutoDegradedStalled = codereview.WhyAutoDegradedStalled
)

// Limits of a run.
var (
	// autoReviewStartWait: a run with no reviewer after this long never got one (the hub restarted while starting it).
	autoReviewStartWait = 10 * time.Minute
	// autoReviewBlockedTimeout: how long a hidden reviewer may stay continuously blocked on an unapprovable
	// permission/approval prompt (or non-working without output after auto-mode degradation) before failing fast.
	autoReviewBlockedTimeout = 75 * time.Second
	// autoReviewCleanFor: an ended run's reviewer and copy are taken away for this long after it ended.
	autoReviewCleanFor = 24 * time.Hour
)

// autoReviewBook holds the lazily created code-review runtime coordinator (Singleflight, BudgetTracker, blocked streaks, cleanup).
type autoReviewBook struct {
	mu    sync.Mutex
	coord *codereview.Coordinator
}

func (s *Service) codeReviewCoord() *codereview.Coordinator {
	b := &s.autoRuns
	b.mu.Lock()
	if b.coord == nil {
		b.coord = codereview.NewCoordinator()
	}
	c := b.coord
	b.mu.Unlock()
	return c
}

type codeReviewHost struct{ s *Service }

func (h codeReviewHost) Call(ctx context.Context, m, method string, params, out any) error {
	return h.s.call(ctx, m, method, params, out)
}
func (h codeReviewHost) EndSessionCards(m, sid string)   { h.s.endSessionCards(m, sid) }
func (h codeReviewHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

func (s *Service) codeReviewHost() codereview.RunnerHost { return codeReviewHost{s} }

func (s *Service) reviewConfig(ctx context.Context) assistantwire.ReviewConfig {
	return s.hello(ctx).Agents.Review
}

func (s *Service) autoReviewConfigTarget(ctx context.Context) assistantwire.AutoReviewTarget {
	return codereview.AutoReviewConfigTarget(ctx, s.models(), s.reviewConfig(ctx))
}

// ---- starting ----

// autoReviewBegin: supervised task t's agents stopped after work (work: when it began) and the judge said done, for
// reason. True when the review takes it from here (it started now, or one already ran or runs for this work): the task
// does not wait for review yet. Otherwise it waits for its supervisor, with any exclusion reason.
func (s *Service) autoReviewBegin(ctx context.Context, t Todo, work time.Time, reason string, guard db.TodoSupervisionGuard) (bool, string) {
	key := work.UTC().Format(time.RFC3339Nano)
	if a := t.Supervision.AutoReview; a != nil && (a.Work == key || a.State == autoRunning) {
		return true, ""
	}
	if s.rolePipelineOn(ctx) {
		p, err := s.loadRolePipeline(ctx, t.ID)
		if err != nil {
			s.logf("task %s: check pipeline before automatic review: %v", t.ID, err)
			return true, "collaboration pipeline unavailable"
		}
		if rolepipeline.HasVerdictStage(p) {
			return false, "handled by collaboration role pipeline"
		}
	}
	c, targetDir, skip := s.autoReviewTarget(ctx, t)
	if skip != "" {
		return false, skip
	}
	if prev := t.Supervision.AutoReview; prev != nil {
		s.cleanAutoReview(ctx, *prev) // the run it replaces on the ledger: its leftovers go first
	}
	target := s.autoReviewConfigTarget(ctx)
	limits := codereview.BudgetLimits(s.reviewConfig(ctx))
	now := time.Now().UTC()
	run := AutoReview{
		ID: "rv_" + randomHex(6), State: autoRunning, Work: key, Judged: clip(oneLine(reason), 300),
		MachineID: c.MachineID, Cwd: targetDir, Launcher: target.Launcher, Model: codereview.CleanModelID(target.Model), Effort: target.Effort,
		StartedAt: now, DeadlineAt: now.Add(limits.MaxDuration), workerSessionID: c.SessionID,
	}
	began, taken := false, false
	_, _, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		if cur.Supervision.state(cur) == reviewParked {
			skip = whyReviewParked
			return false
		}
		return cur.DoneAt == nil && !reviewClosedSince(cur.Supervision, work)
	}, func(v *Supervision) bool {
		if a := v.AutoReview; a != nil && (a.Work == key || a.State == autoRunning) {
			taken = true
			return false
		}
		if st := v.state(t); st != "" && st != reviewRework {
			return false
		}
		run.Round = v.Round
		v.AutoReview = &run
		began = true
		return true
	}, guard)
	if err != nil {
		s.logf("task %s: review: %v", t.ID, err)
		return false, ""
	}
	if !began {
		return taken, skip
	}
	s.holdDoneReportForAutoReview(t.ID, run.DeadlineAt)
	s.logf("task %s: review %s begins on %s", t.ID, run.ID, run.MachineID)
	s.tasks.turns.judging.Go(context.WithoutCancel(ctx), "", func(ctx context.Context) { s.runAutoReview(ctx, t.ID, run) }) // ended by the stop (stopTasks)
	return true, ""
}

// runAutoReview gets run's change, validates read-only reviewer, joins Singleflight, and launches the reviewer.
func (s *Service) runAutoReview(ctx context.Context, todoID string, run AutoReview) {
	t, worker, list, ok := s.readyAutoReviewState(ctx, todoID, run)
	if !ok {
		return
	}
	key := s.taskDirKey(ctx, run.MachineID)
	repoRoot := run.Cwd
	var otherRepos []string
	rev, scope, err := s.reviewChange(ctx, run.MachineID, run.Cwd)
	if err != nil {
		if !codereview.IsNotGitRepoErr(err) {
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: codereview.WhyNoDiff + err.Error()})
			return
		}
		resolved, derr := s.resolveAutoReviewRepo(ctx, t, run, worker, list)
		if derr != nil {
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: codereview.WhyNoDiff + derr.Error()})
			return
		}
		switch {
		case resolved.noRepo:
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{skipped: true})
			return
		case resolved.noChange:
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: whyNoChange})
			return
		case resolved.mainCheckout:
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: whyReviewMain})
			return
		case resolved.unverified:
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: whyReviewUnknown})
			return
		case resolved.occupied:
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: whyReviewShared})
			return
		}
		rev, scope, repoRoot, otherRepos = resolved.rev, resolved.scope, resolved.root, resolved.otherRepos
		if key(repoRoot) != key(run.Cwd) {
			run.RepoRoot = repoRoot
		}
		run.OtherRepos = otherRepos
	} else {
		if len(rev.Files) == 0 && !rev.Truncated {
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: whyNoChange})
			return
		}
		if key(rev.Root) != key(run.Cwd) {
			s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: whyReviewMoved})
			return
		}
	}
	if _, ok := s.readyAutoReview(ctx, todoID, run); !ok {
		return
	}
	// Resolve and validate read-only reviewer (preferring a heterogeneous fallback) BEFORE worktree.snapshot.
	candidates := codereview.LoadAutoReviewCandidates(ctx, s.models(), s.reviewConfig(ctx))
	if len(candidates) == 0 {
		s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: whyReviewDisabled, outcome: assistantwire.AutoReviewOutcomeUnavailable})
		return
	}
	var workerFallback string
	if codereview.WorkerIdentityFromSession(worker, "").Model() == "" {
		if plan, idx, perr := s.currentPlanAssignment(ctx, t); perr == nil && plan != nil && idx >= 0 && idx < len(plan.Tasks) {
			pt := plan.Tasks[idx]
			workerFallback = codereview.PlanFallbackModel(pt.Dispatch, pt.Model, pt.Resolved)
		}
	}
	rctx, rcancel := context.WithTimeout(ctx, taskStartTimeout)
	rctx = context.WithValue(rctx, placementTaskKey{}, todoID)
	workerID, sel, err := codereview.SelectAutoReview(rctx, s.models(), run.MachineID, worker, workerFallback, candidates,
		func(cctx context.Context, cand assistantwire.AutoReviewTarget) (assistantwire.ResolvedLaunchWire, models.StartAgent, error) {
			var startAgent models.StartAgent
			res, _, rerr := s.models().ResolveLaunch(cctx, models.LaunchResolveReq{
				Draft: assistantwire.LaunchDraftInput{
					Machine: run.MachineID, Workdir: repoRoot, Launcher: cand.Launcher,
					Model: cand.Model, Effort: cand.Effort, Capability: "readonly", ReadonlyWork: true, Todo: todoID,
				},
				DraftFn: launchadapt.DraftFromAutoReview, Caller: assistantwire.LaunchCallerInput{Ceiling: "readonly", Outbound: "denied"},
				SkipModelDefaults: cand.Launcher != "", KeepLegacyDefaults: true, OutAgent: &startAgent,
			})
			return res, startAgent, rerr
		})
	rcancel()
	if err != nil {
		s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: codereview.WhyNoReviewerErr + err.Error(), outcome: codereview.ResolveStartOutcome(err)})
		return
	}
	target, resolved := sel.Target(), sel.Resolved()
	effLauncher, effModel, _ := codereview.EffectiveLaunchModel(target, resolved)
	effEffort := cmp.Or(resolved.Effort, target.Effort)
	recordedModel := cmp.Or(codereview.CleanModelID(effModel), codereview.CleanModelID(sel.Reviewer().Model()))
	if !s.updateAutoReview(ctx, todoID, run.ID, func(a *AutoReview) {
		a.Launcher, a.Model, a.Effort = effLauncher, recordedModel, effEffort
		a.WorkerLauncher, a.WorkerModel, a.SameModelWarning = workerID.Launcher(), workerID.Model(), sel.SameModelWarning()
		a.RepoRoot = cmp.Or(run.RepoRoot, a.RepoRoot)
		if len(otherRepos) > 0 {
			a.OtherRepos = append([]string(nil), otherRepos...)
		}
	}) {
		return
	}

	coord := s.codeReviewCoord()
	sfKey := codereview.BuildKey(wireids.MachineID(run.MachineID), cmp.Or(rev.Root, repoRoot), *rev, effLauncher, effModel, effEffort, target.Permission)
	fl, waiterID, isLeader := coord.Flights().Acquire(sfKey)
	if !isLeader {
		if !s.updateAutoReview(ctx, todoID, run.ID, func(a *AutoReview) { a.DedupJoined = true }) {
			coord.BindFlight(run.ID, fl, waiterID)
			coord.ReleaseOrClean(ctx, s.codeReviewHost(), run.ID, run.MachineID, "", "")
			return
		}
		coord.BindFlight(run.ID, fl, waiterID)
		s.followAutoReviewFlight(ctx, todoID, run, fl, effLauncher, recordedModel, effEffort, workerID, sel.SameModelWarning())
		return
	}
	coord.BindFlight(run.ID, fl, waiterID)
	published := false
	failStart := func(wt, why string, out assistantwire.AutoReviewOutcome) {
		published = true
		info, clean := coord.Flights().PublishStart(fl, assistantwire.CodeReviewStartInfo{
			MachineID: wireids.MachineID(run.MachineID), Worktree: wt, FailureText: why,
			Outcome: cmp.Or(out, assistantwire.AutoReviewOutcomeFailed), CloseAction: assistantwire.CodeReviewCloseSessionClose,
		})
		if clean {
			coord.CleanResources(ctx, s.codeReviewHost(), fl, info)
		}
		coord.UnbindFlight(run.ID)
	}
	defer func() {
		if !published {
			failStart(run.Worktree, codereview.WhyNoReviewer, assistantwire.AutoReviewOutcomeFailed)
		}
	}()

	diff, omitted := codereview.RenderDiff(*rev)
	var snap proto.WorktreeSnapshot
	qctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	err = s.call(qctx, run.MachineID, "worktree.snapshot", map[string]any{"cwd": repoRoot, "name_hint": t.Title}, &snap)
	cancel()
	if err != nil || snap.Path == "" {
		why := codereview.WhyNoCopy + errText(err)
		failStart("", why, assistantwire.AutoReviewOutcomeFailed)
		s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: why})
		return
	}
	if info, clean := coord.Flights().SetWorktree(fl, wireids.MachineID(run.MachineID), snap.Path, assistantwire.CodeReviewCloseSessionClose); clean {
		coord.CleanResources(ctx, s.codeReviewHost(), fl, info)
	}
	if key(snap.Root) != key(repoRoot) {
		failStart(snap.Path, whyReviewMoved, assistantwire.AutoReviewOutcomeFailed)
		s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: whyReviewMoved})
		return
	}
	if !s.updateAutoReview(ctx, todoID, run.ID, func(a *AutoReview) { a.Worktree = snap.Path }) {
		failStart(snap.Path, "review leader cancelled before start; retry review", assistantwire.AutoReviewOutcomeFailed)
		return
	}
	run.Worktree = snap.Path
	t, ok = s.readyAutoReview(ctx, todoID, run)
	if !ok {
		failStart(snap.Path, "review leader cancelled before start; retry review", assistantwire.AutoReviewOutcomeFailed)
		return
	}

	resolved.Workdir = snap.Path
	prompt := prompts.RenderAgentReview(prompts.AgentReview{Language: answerLanguage(s.hello(ctx).Locale), Title: t.Title,
		Ask: clipMiddle(strings.TrimSpace(t.Notes), codereview.AskBudget), DoneWhen: t.Supervision.DoneWhen, Scope: scope, Diff: diff,
		Omitted: omitted, Focus: s.settings(ctx).AutoReviewFocusPrompt, DiffHealth: codereview.PromptDiffHealth(*rev, omitted)})
	params := map[string]any{"cwd": snap.Path, "prompt": prompt,
		"permission_mode": target.Permission, "tab_name": "review-" + short(todoID)}
	sctx, cancel := context.WithTimeout(ctx, taskStartTimeout)
	sctx = context.WithValue(sctx, placementTaskKey{}, todoID)
	started, err := s.startResolved(sctx, resolved, params, launchCustodyMeta{
		ParentKind: db.CustodyParentConversation, ParentSession: t.Supervision.Supervisor, Origin: sourceReview, TodoID: todoID,
	})
	cancel()
	if err == nil && (started.SessionID == "" || started.StartError != "") {
		err = errors.New(cmp.Or(started.StartError, "no session"))
	}
	if err != nil {
		why := codereview.WhyNoReviewerErr + err.Error()
		failStart(snap.Path, why, assistantwire.AutoReviewOutcomeFailed)
		s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: why})
		return
	}
	sid := started.SessionID
	actualModel := cmp.Or(codereview.CleanModelID(started.Model), recordedModel)
	startWarn := sel.SameModelWarning()
	if actualModel != "" && !strings.EqualFold(actualModel, recordedModel) {
		_, startWarn = codereview.ReconcileActualModel(ctx, s.models(), run.MachineID, workerID.Launcher(), workerID.Model(), effLauncher, recordedModel, actualModel, startWarn)
	}
	published = true
	publishClaimed, publishCleaned := false, false
	if info, clean := coord.Flights().PublishStart(fl, assistantwire.CodeReviewStartInfo{
		MachineID: wireids.MachineID(run.MachineID), ReviewerSessionID: wireids.SessionID(sid), Worktree: snap.Path,
		Launcher: effLauncher, Model: actualModel, Effort: effEffort, CloseAction: assistantwire.CodeReviewCloseSessionClose,
	}); clean {
		publishClaimed = true
		publishCleaned = coord.CleanResources(ctx, s.codeReviewHost(), fl, info)
	}
	if !s.updateAutoReview(ctx, todoID, run.ID, func(a *AutoReview) {
		a.SessionID, a.Model, a.SameModelWarning = sid, cmp.Or(actualModel, a.Model), a.SameModelWarning || startWarn
	}) {
		if publishClaimed {
			if publishCleaned && fl.IsCleanupDone() {
				coord.UnbindFlight(run.ID)
				coord.MarkCleaned(run.ID + "|" + sid + "|" + snap.Path)
			}
			return
		}
		if !coord.ReleaseOrClean(ctx, s.codeReviewHost(), run.ID, run.MachineID, sid, snap.Path) {
			s.cleanAutoReview(ctx, AutoReview{ID: run.ID, State: autoCancelled, MachineID: run.MachineID, SessionID: sid, Worktree: snap.Path})
		}
		return
	}
	if err := s.linkReviewer(ctx, todoID, run.MachineID, sid, snap.Path, started.Agent, run.ID); err != nil {
		s.logf("task %s: review %s: link %s: %v", todoID, run.ID, short(sid), err)
	}
	s.publishSoon()
	s.logf("task %s: review %s: reviewer %s on %s", todoID, run.ID, short(sid), run.MachineID)
}

func (s *Service) followAutoReviewFlight(ctx context.Context, todoID string, run AutoReview, fl *codereview.Flight, launcher, model, effort string, workerID codereview.ModelIdentity, initialWarn bool) {
	coord, host := s.codeReviewCoord(), s.codeReviewHost()
	select {
	case <-fl.Started():
	case <-ctx.Done():
		coord.ReleaseOrClean(ctx, host, run.ID, run.MachineID, "", "")
		return
	}
	info := fl.StartInfo()
	if info.FailureText != "" {
		s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: info.FailureText, outcome: info.Outcome})
		return
	}
	sid := string(info.ReviewerSessionID)
	flightLauncher, flightModel := cmp.Or(info.Launcher, launcher), cmp.Or(codereview.CleanModelID(info.Model), model)
	sameModel := initialWarn
	if !strings.EqualFold(flightLauncher, launcher) || !strings.EqualFold(flightModel, model) {
		sameModel = initialWarn || codereview.IsSameModelForFlight(ctx, s.models(), run.MachineID, workerID, flightLauncher, flightModel)
	}
	if !s.updateAutoReview(ctx, todoID, run.ID, func(a *AutoReview) {
		a.SessionID, a.Worktree, a.Effort = sid, info.Worktree, cmp.Or(info.Effort, effort)
		a.Launcher, a.Model, a.SameModelWarning = cmp.Or(flightLauncher, a.Launcher), cmp.Or(flightModel, a.Model), a.SameModelWarning || sameModel
	}) {
		coord.ReleaseOrClean(ctx, host, run.ID, run.MachineID, sid, info.Worktree)
		return
	}
	if err := s.linkReviewer(ctx, todoID, run.MachineID, sid, info.Worktree, flightLauncher, run.ID); err != nil {
		s.logf("task %s: review %s: link %s: %v", todoID, run.ID, short(sid), err)
	}
	s.publishSoon()
	select {
	case <-fl.Done():
		s.endAutoReview(ctx, todoID, run.ID, reviewEndFromResult(fl.Result()))
	case <-ctx.Done():
		coord.ReleaseOrClean(ctx, host, run.ID, run.MachineID, sid, info.Worktree)
	}
}

func (s *Service) runningAutoReview(todoID, id string) (Todo, bool) {
	t, ok := s.todoNow(todoID)
	return t, ok && t.Supervision != nil && t.Supervision.AutoReview != nil &&
		t.Supervision.AutoReview.ID == id && t.Supervision.AutoReview.State == autoRunning
}

// Each node call may outlive the evidence used to authorize it.
func (s *Service) readyAutoReview(ctx context.Context, todoID string, run AutoReview) (Todo, bool) {
	t, _, _, ok := s.readyAutoReviewState(ctx, todoID, run)
	return t, ok
}

func (s *Service) readyAutoReviewState(ctx context.Context, todoID string, run AutoReview) (Todo, proto.Session, []proto.Session, bool) {
	t, ok := s.runningAutoReview(todoID, run.ID)
	if !ok || t.DoneAt != nil {
		return Todo{}, proto.Session{}, nil, false
	}
	worker, list, skip := s.autoReviewSource(ctx, t, run)
	if skip != "" {
		s.endAutoReview(ctx, todoID, run.ID, reviewEnd{failed: skip})
		return Todo{}, proto.Session{}, nil, false
	}
	t, ok = s.runningAutoReview(todoID, run.ID)
	return t, worker, list, ok && t.DoneAt == nil
}

func errText(err error) string {
	if err == nil {
		return "the node made none"
	}
	return err.Error()
}

// updateAutoReview changes run id of todo id while it runs; false when it no longer does (ended, replaced, no ledger).
func (s *Service) updateAutoReview(ctx context.Context, todoID, id string, change func(*AutoReview)) bool {
	ok := false
	_, _, err := s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
		if a := v.AutoReview; a != nil && a.ID == id && a.State == autoRunning {
			change(a)
			ok = true
		}
		return ok
	})
	if err != nil {
		s.logf("task %s: review %s: %v", todoID, id, err)
		return false
	}
	return ok
}

// linkReviewer records the reviewer on the todo (sourceReview, released: see above).
func (s *Service) linkReviewer(ctx context.Context, todoID, mid, sid, cwd, agent, via string) error {
	now := time.Now().UTC()
	title := "review"
	if st := s.supervisionDB(); st != nil && s.todoDB() != nil {
		if err := st.LinkTodoReviewer(ctx, todoID, mid, sid, title, cwd, agent, via, now); err != nil {
			return err
		}
	}
	s.todos.mu.Lock()
	if t := s.todos.todos[todoID]; t != nil {
		found := false
		for _, a := range t.Agents {
			found = found || a.MachineID == mid && a.SessionID == sid
		}
		if !found {
			t.Agents = append(t.Agents, TodoAgent{MachineID: mid, SessionID: sid, LinkedAt: now, ReleasedAt: &now, Title: title, Cwd: cwd,
				Agent: agent, Source: sourceReview, Via: via})
			s.recordAgentIntroduced(mid, sid)
		}
	}
	s.todos.unlockMutated()
	s.todosChanged(ctx)
	return nil
}

// ---- the change ----

func (s *Service) reviewChange(ctx context.Context, machine, cwd string) (*proto.GitReview, string, error) {
	return codereview.ReviewChange(ctx, s.codeReviewHost(), machine, cwd, codereview.GitTimeout)
}

// ---- ending ----

// reviewEnd is how a run ends: the reviewer's reply, a clean skip for non-code work, or why it failed or was cancelled.
type reviewEnd struct {
	reply, failed, cancelled, model string
	skipped                         bool
	outcome                         assistantwire.AutoReviewOutcome
	turns, toolCalls                int
}

func reviewEndFromResult(res assistantwire.CodeReviewResult) reviewEnd {
	return reviewEnd{reply: res.Reply, failed: res.FailureText, cancelled: res.Cancelled, model: res.Model, skipped: res.Skipped, outcome: res.Outcome, turns: res.Turns, toolCalls: res.ToolCalls}
}

// endAutoReview ends run id of todo id as e says, once (see above), and does what follows: the rework goes to the
// agent, or the task waits for review and the supervisor hears it. The reviewer and its copy are taken away after.
func (s *Service) endAutoReview(ctx context.Context, todoID, id string, e reviewEnd) {
	coord := s.codeReviewCoord()
	cur, ok := s.runningAutoReview(todoID, id)
	if !ok {
		coord.ClearBlocked(id)
		return
	}
	findings, count, blocking, marked := codereview.ParseFindings(e.reply)
	var worker proto.Session
	var reworkSkip string
	var ended AutoReview
	var beforeRework Supervision
	rework, pending := false, false
	reworkCap := s.maxReworkRounds(ctx)
	preReviewerRounds := cur.Supervision.reviewerReworkRounds(cur.ReopenedAt)
	if marked && blocking > 0 && !e.skipped && e.failed == "" && e.cancelled == "" && cur.DoneAt == nil &&
		codereview.CanAutoRework(preReviewerRounds) && cur.Supervision.stalledReworkRounds() < reworkCap && cur.Supervision.Round < maxTotalReworkRounds {
		worker, _, reworkSkip = s.autoReviewSource(ctx, cur, *cur.Supervision.AutoReview)
	}
	actualModel, endWarn := codereview.CleanModelID(e.model), false
	if ar := cur.Supervision.AutoReview; ar != nil && e.cancelled == "" {
		sctx, scancel := s.tasks.turns.judging.Detach(ctx, 3*time.Second)
		if _, done := coord.FlightResult(id); actualModel == "" && ar.SessionID != "" && (!ar.DedupJoined || !done) {
			if c, ok := s.session(sctx, ar.MachineID, ar.SessionID); ok {
				actualModel = codereview.CleanModelID(c.Model)
			}
		}
		if actualModel != "" && !strings.EqualFold(actualModel, codereview.CleanModelID(ar.Model)) {
			_, endWarn = codereview.ReconcileActualModel(sctx, s.models(), ar.MachineID, ar.WorkerLauncher, ar.WorkerModel, ar.Launcher, ar.Model, actualModel, ar.SameModelWarning)
		}
		scancel()
	}
	usage := assistantwire.CodeReviewBudgetUsage{Turns: e.turns, ToolCalls: e.toolCalls}
	if usage.Turns == 0 && usage.ToolCalls == 0 && cur.Supervision.AutoReview != nil && cur.Supervision.AutoReview.SessionID != "" {
		usage = coord.Budgets().Usage(cur.Supervision.AutoReview.MachineID, cur.Supervision.AutoReview.SessionID)
	}
	v, changed, err := s.updateSupervisionGuarded(ctx, todoID, func(current Todo) bool {
		cur = current
		return true
	}, func(v *Supervision) bool {
		a := v.AutoReview
		if a == nil || a.ID != id || a.State != autoRunning {
			return false
		}
		now := time.Now().UTC()
		a.EndedAt = &now
		a.Model, a.SameModelWarning = cmp.Or(actualModel, a.Model), a.SameModelWarning || endWarn
		if usage.Turns > 0 {
			a.Turns = usage.Turns
		}
		if usage.ToolCalls > 0 {
			a.ToolCalls = usage.ToolCalls
		}
		endState, endOut, endErr, endFindings, endCount, endBlocking := codereview.ClassifyAutoReviewEnd(
			e.cancelled, e.failed, e.skipped, e.outcome, clipMiddle(findings, codereview.FindingMaxRunes), count, blocking, marked, a.OtherRepos)
		a.State, a.Outcome, a.Error = string(endState), endOut, endErr
		if e.cancelled == "" && !e.skipped && e.failed == "" {
			a.Findings, a.Count, a.Blocking = endFindings, endCount, endBlocking
		}
		st := v.state(cur)
		park := v.parking()
		parkedHandoff := park != nil && (park.Evidence == nil || park.Evidence.Kind != "watch")
		if a.State != autoCancelled && (st != "" && st != reviewRework && !parkedHandoff || v.Round != a.Round || cur.DoneAt != nil) {
			a.State, a.Error, a.Outcome = autoCancelled, cmp.Or(a.Error, codereview.WhyDecided), assistantwire.AutoReviewOutcomeCancelled
		}
		if a.State == autoBlocking {
			a.Error = reworkSkip
			if parkedHandoff {
				a.Error = whyReviewParked
			}
		}
		reviewerRounds := v.reviewerReworkRounds(cur.ReopenedAt)
		switch {
		case a.State == autoCancelled:
		case a.State == autoBlocking && a.Error == "" && worker.SessionID != "" &&
			!s.tasks.softFail.Load().IsSuppressed(s.canonical(worker.MachineID), worker.SessionID) &&
			codereview.CanAutoRework(reviewerRounds) && v.stalledReworkRounds() < reworkCap && v.Round < maxTotalReworkRounds:
			beforeRework = *v
			round, stalled := v.applyReworkAccounting("")
			v.State = reviewRework
			a.ReworkRound = reviewerRounds + 1
			v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewRework, By: reviewerBy, Round: round,
				StalledReworkRounds: stalled, Note: clip(a.Findings, 2000)})
			if len(v.Reviews) > 20 {
				v.Reviews = v.Reviews[len(v.Reviews)-20:]
			}
			rework = true
		default:
			if a.State == autoBlocking && a.Error == "" && (!codereview.CanAutoRework(reviewerRounds) || v.stalledReworkRounds() >= reworkCap || v.Round >= maxTotalReworkRounds) {
				a.Outcome = assistantwire.AutoReviewOutcomeReworkCapReached
				a.ReworkRound = reviewerRounds
			}
			v.State, v.Waits, v.ResumedAt = reviewPending, nil, nil
			pending = true
		}
		ended = *a
		return true
	})
	if err != nil {
		s.logf("task %s: review %s: end: %v", todoID, id, err)
		return
	}
	coord.ClearBlocked(id)
	if !changed {
		return
	}
	s.logf("task %s: review %s: %s (%d findings, %d blocking) %s", todoID, id, ended.State, ended.Count, ended.Blocking, ended.Error)
	switch {
	case ended.State == autoCancelled:
		s.dropDoneReportForAutoReview(todoID)
	case rework:
		s.dropDoneReportForAutoReview(todoID)
		displayMax := min(reworkCap, codereview.MaxAutoReworkRounds)
		if v.Round > displayMax {
			displayMax = maxTotalReworkRounds
		}
		text := prompts.RenderSuperviseReviewRework(prompts.SuperviseReviewRework{Round: v.Round, Max: displayMax,
			Count: ended.Count, Blocking: ended.Blocking, Findings: ended.Findings})
		s.sendAutoReviewRework(ctx, cur, worker, ended, v.Round, beforeRework, text)
	case pending:
		s.logf("task %s: waits for review (reviewed: %s)", todoID, ended.State)
		s.signal(superviseSignal{Todo: todoID, Kind: sigReview, Key: reviewKey(&v), Detail: ended.Judged})
	}
	host := s.codeReviewHost()
	if ended.State == autoCancelled {
		if coord.ReleaseOrClean(ctx, host, id, ended.MachineID, ended.SessionID, ended.Worktree) {
			return
		}
	} else if attempted, cleaned := coord.CompleteAndClean(ctx, host, id, ended.MachineID, ended.SessionID, ended.Worktree, assistantwire.CodeReviewResult{
		Reply: e.reply, FailureText: e.failed, Skipped: ended.State == autoSkipped,
		Outcome: ended.Outcome, Turns: ended.Turns, ToolCalls: ended.ToolCalls, Model: cmp.Or(actualModel, codereview.CleanModelID(ended.Model)),
	}); attempted {
		if cleaned {
			coord.MarkCleaned(ended.ID + "|" + ended.SessionID + "|" + ended.Worktree)
		}
		return
	}
	s.cleanAutoReview(ctx, ended)
}

// Send to the reviewed worker only. The ledger write and a fresh session read
// can straddle a takeover, a new turn, or another session entering the worktree.
func (s *Service) sendAutoReviewRework(ctx context.Context, t Todo, worker proto.Session, run AutoReview, round int, before Supervision, text string) {
	currentRework := func(v *Supervision) bool {
		return v != nil && v.State == reviewRework && v.Round == round && v.AutoReview != nil &&
			v.AutoReview.ID == run.ID && v.AutoReview.State == autoBlocking
	}
	work, _ := time.Parse(time.RFC3339Nano, run.Work)
	sctx, cancel := s.tasks.turns.judging.Detach(ctx, 90*time.Second)
	defer cancel()
	var skip string
	_, err := s.sendTaskInputTo(sctx, t, worker, text, false, nil, func(ctx context.Context) error {
		current, ok := s.todoNow(t.ID)
		if !ok || !currentRework(current.Supervision) || !s.taskWorkCurrent(t.ID, work) {
			return db.ErrTodoSupervisionChanged
		}
		_, _, skip = s.autoReviewSource(ctx, current, run)
		current, ok = s.todoNow(t.ID)
		if !ok || current.DoneAt != nil || !currentRework(current.Supervision) || !s.taskWorkCurrent(t.ID, work) {
			skip = ""
			return db.ErrTodoSupervisionChanged
		}
		if skip != "" {
			return errors.New(skip)
		}
		return nil
	})
	if skip != "" {
		v, changed, uerr := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
			return cur.DoneAt == nil && s.taskWorkCurrent(t.ID, work)
		}, func(v *Supervision) bool {
			if !currentRework(v) {
				return false
			}
			v.State, v.Waits, v.ResumedAt = reviewPending, nil, nil
			v.Round, v.StalledReworkRounds, v.Reviews = before.Round, before.StalledReworkRounds, before.Reviews
			v.AutoReview.Error = skip
			return true
		})
		if uerr != nil {
			s.logf("task %s: hold unsafe review rework: %v", t.ID, uerr)
		}
		if changed {
			s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(&v), Detail: run.Judged})
		}
		return
	}
	if err != nil && !errors.Is(err, db.ErrTodoSupervisionChanged) && !errors.Is(err, db.ErrTodoCompleted) {
		s.logf("task %s: review rework: %v", t.ID, err)
		s.signal(superviseSignal{Todo: t.ID, Kind: sigIdle, Key: "review@" + run.ID, Handoff: true,
			Detail: codereview.WhyReworkUnsent + err.Error()})
	}
}

// autoReviewTurnEnded: a session on machine finished a turn; when it is a running review's reviewer, its answer ends
// the review (and any deduplicated Singleflight followers). Called from TurnEnded, on its own.
func (s *Service) autoReviewTurnEnded(ctx context.Context, machine, sid string) {
	runs := s.runsOfReviewer(ctx, machine, sid)
	if len(runs) == 0 {
		return
	}
	coord := s.codeReviewCoord()
	endFromResult := func(res assistantwire.CodeReviewResult) {
		end := reviewEndFromResult(res)
		for _, r := range runs {
			s.endAutoReview(ctx, r.todoID, r.run.ID, end)
		}
	}
	flightResult := func() (assistantwire.CodeReviewResult, bool) {
		for _, r := range runs {
			if res, done := coord.FlightResult(r.run.ID); done {
				return res, true
			}
		}
		return assistantwire.CodeReviewResult{}, false
	}
	if res, done := flightResult(); done {
		endFromResult(res)
		return
	}
	if s.hasPendingSessionInteraction(machine, sid) {
		return
	}
	var liveModel string
	if c, ok := s.session(ctx, machine, sid); ok {
		if s.isHiddenReviewerBlocked(machine, sid, c) {
			return
		}
		liveModel = codereview.CleanModelID(c.Model)
	}
	reply, usage, readOK := coord.ReadReplyAndBudget(ctx, s.codeReviewHost(), machine, sid)
	if !readOK || strings.TrimSpace(reply) == "" {
		if res, done := flightResult(); done {
			endFromResult(res)
			return
		}
	}
	limits := codereview.BudgetLimits(s.reviewConfig(ctx))
	now := time.Now().UTC()
	for _, r := range runs {
		if readOK {
			if breached, out, msg, _ := codereview.EvalBudgetBreach(r.run.StartedAt, now, usage, limits); breached {
				s.endAutoReview(ctx, r.todoID, r.run.ID, reviewEnd{failed: msg, model: liveModel, outcome: out, turns: usage.Turns, toolCalls: usage.ToolCalls})
				continue
			}
		}
		if strings.TrimSpace(reply) == "" {
			s.endAutoReview(ctx, r.todoID, r.run.ID, reviewEnd{failed: codereview.WhySilent, model: liveModel, turns: usage.Turns, toolCalls: usage.ToolCalls})
			continue
		}
		s.endAutoReview(ctx, r.todoID, r.run.ID, reviewEnd{reply: reply, model: liveModel, turns: usage.Turns, toolCalls: usage.ToolCalls})
	}
}

type runningReviewerRef struct {
	todoID string
	run    AutoReview
}

// runsOfReviewer returns every running auto-review sharing reviewer (machine, sid).
func (s *Service) runsOfReviewer(ctx context.Context, machine, sid string) []runningReviewerRef {
	if sid == "" || s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var out []runningReviewerRef
	for id, t := range s.todos.todos {
		if v := t.Supervision; v != nil && v.AutoReview != nil {
			if a := *v.AutoReview; a.State == autoRunning && a.MachineID == machine && a.SessionID == sid {
				out = append(out, runningReviewerRef{todoID: id, run: a})
			}
		}
	}
	return out
}

// autoReviewWorking: one of supervised task t's agents started a turn: a review running on its last work is moot.
func (s *Service) autoReviewWorking(ctx context.Context, t Todo) {
	if v := t.Supervision; v != nil && v.AutoReview != nil && v.AutoReview.State == autoRunning {
		s.endAutoReview(ctx, t.ID, v.AutoReview.ID, reviewEnd{cancelled: codereview.WhyAgentWorks})
	}
}

// ---- the tick ----

// autoReviewTick monitors running reviews (deadlines, hard budgets, blocked fast-fail, restart recovery) and cleans ended ones.
func (s *Service) autoReviewTick(ctx context.Context, now time.Time) {
	ctx, cancel := s.tasks.turns.judging.Ctx(ctx)
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	coord, host := s.codeReviewCoord(), s.codeReviewHost()
	limits := codereview.BudgetLimits(s.reviewConfig(ctx))
	runs := s.todosWhere(ctx, "*", func(t *Todo) bool { return t.Supervision != nil && t.Supervision.AutoReview != nil })
	activeRuns := make(map[string]bool)
	for _, t := range runs {
		v := t.Supervision
		if v == nil || v.AutoReview == nil {
			continue
		}
		a := *v.AutoReview
		if a.State != autoRunning {
			coord.ClearBlocked(a.ID)
			if a.EndedAt != nil && now.Sub(*a.EndedAt) < autoReviewCleanFor {
				s.cleanAutoReview(ctx, a)
			}
			continue
		}
		activeRuns[a.ID] = true
		if res, done := coord.FlightResult(a.ID); done {
			s.endAutoReview(ctx, t.ID, a.ID, reviewEndFromResult(res))
			continue
		}
		switch {
		case t.DoneAt != nil:
			s.endAutoReview(ctx, t.ID, a.ID, reviewEnd{cancelled: codereview.WhyTodoDone})
		case now.Sub(a.StartedAt) > limits.MaxDuration:
			s.endAutoReview(ctx, t.ID, a.ID, reviewEnd{failed: whyTimeout, outcome: assistantwire.AutoReviewOutcomeTimedOut})
		case a.SessionID == "" && now.Sub(a.StartedAt) > autoReviewStartWait:
			s.endAutoReview(ctx, t.ID, a.ID, reviewEnd{failed: codereview.WhyNoReviewer})
		case a.SessionID != "":
			c, ok := s.session(ctx, a.MachineID, a.SessionID)
			if !ok || c.Starting {
				coord.ClearBlocked(a.ID)
				continue
			}
			if s.isHiddenReviewerBlocked(a.MachineID, a.SessionID, c) {
				if coord.NoteBlocked(a.ID, a.SessionID, now) >= autoReviewBlockedTimeout {
					why := whyBlocked
					if c.AutoDegraded {
						why = whyAutoDegradedStalled
					}
					s.logf("task %s: review %s: fast-failing blocked hidden reviewer %s/%s (status=%s state=%s pending=%d auto_degraded=%v mode=%s)",
						t.ID, a.ID, a.MachineID, short(a.SessionID), c.Status, c.State, c.PendingInteractions, c.AutoDegraded, c.PermissionMode)
					s.endAutoReview(ctx, t.ID, a.ID, reviewEnd{failed: why, model: codereview.CleanModelID(c.Model), outcome: assistantwire.AutoReviewOutcomePermissionBlocked})
				}
				continue
			}
			if c.Status == proto.StatusWorking || c.State == proto.StateWorking || c.BackgroundWorking {
				coord.ClearBlocked(a.ID)
				if usage, readOK := coord.SampleBudget(ctx, host, a.MachineID, a.SessionID); readOK {
					if breached, out, msg, _ := codereview.EvalBudgetBreach(a.StartedAt, now, usage, limits); breached {
						s.endAutoReview(ctx, t.ID, a.ID, reviewEnd{failed: msg, model: codereview.CleanModelID(c.Model), outcome: out, turns: usage.Turns, toolCalls: usage.ToolCalls})
					}
				}
				continue
			}
			reply, usage, readOK := coord.ReadReplyAndBudget(ctx, host, a.MachineID, a.SessionID)
			if !readOK {
				coord.ClearBlocked(a.ID)
				continue
			}
			if breached, out, msg, _ := codereview.EvalBudgetBreach(a.StartedAt, now, usage, limits); breached {
				s.endAutoReview(ctx, t.ID, a.ID, reviewEnd{failed: msg, model: codereview.CleanModelID(c.Model), outcome: out, turns: usage.Turns, toolCalls: usage.ToolCalls})
				continue
			}
			if reply != "" {
				coord.ClearBlocked(a.ID)
				s.endAutoReview(ctx, t.ID, a.ID, reviewEnd{reply: reply, model: codereview.CleanModelID(c.Model), turns: usage.Turns, toolCalls: usage.ToolCalls})
				continue
			}
			if codereview.IsAutoDegradedEmptyStall(c) {
				if coord.NoteBlocked(a.ID, a.SessionID, now) >= autoReviewBlockedTimeout {
					s.logf("task %s: review %s: fast-failing stalled auto-degraded reviewer %s/%s (status=%s state=%s mode=%s)",
						t.ID, a.ID, a.MachineID, short(a.SessionID), c.Status, c.State, c.PermissionMode)
					s.endAutoReview(ctx, t.ID, a.ID, reviewEnd{failed: whyAutoDegradedStalled, model: codereview.CleanModelID(c.Model), outcome: assistantwire.AutoReviewOutcomePermissionBlocked})
				}
				continue
			}
			coord.ClearBlocked(a.ID)
		}
	}
	coord.PruneBlocked(activeRuns)
}

func (s *Service) isHiddenReviewerBlocked(machine, sessionID string, c proto.Session) bool {
	if c.Status == proto.StatusBlocked || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 {
		return true
	}
	return s.hasPendingSessionInteraction(machine, sessionID)
}

func (s *Service) hasPendingSessionInteraction(machine, sid string) bool {
	if sid == "" {
		return false
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if !p.claimed && p.ix.SessionID == sid && s.sameMachine(p.ix.MachineID, machine) {
			return true
		}
	}
	return false
}

func (s *Service) pruneCodeReviewBudgets(ctx context.Context) {
	active := map[[2]string]bool{}
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && t.Supervision.AutoReview != nil && t.Supervision.AutoReview.State == autoRunning && t.Supervision.AutoReview.SessionID != ""
	}) {
		a := t.Supervision.AutoReview
		active[[2]string{a.MachineID, a.SessionID}] = true
	}
	if reviews, err := s.sessionReviewRecords(ctx); err == nil {
		for _, e := range reviews {
			if e.State == sessionReviewRunning && e.ReviewerID != "" {
				active[[2]string{e.MachineID, e.ReviewerID}] = true
			}
		}
	}
	s.codeReviewCoord().Budgets().Prune(active)
}

// cleanAutoReview closes an ended run's reviewer and removes its copy, respecting Singleflight multi-waiter ownership.
func (s *Service) cleanAutoReview(ctx context.Context, a AutoReview) {
	if a.State == autoRunning {
		return
	}
	s.codeReviewCoord().CleanEnded(ctx, s.codeReviewHost(), a.ID, a.MachineID, a.SessionID, a.Worktree,
		assistantwire.CodeReviewCloseSessionClose, a.ID+"|"+a.SessionID+"|"+a.Worktree)
}

// ---- hiding the reviewers ----

// reviewerSessions are the reviewers linked to the todos (machine, session): hidden from the session lists, quiet.
func (s *Service) reviewerSessions() map[[2]string]bool {
	rev, keys := s.sessionReviewComp().ReviewerKeys(context.Background())
	return s.todos.indexCache.Reviewers(s.todos.gen.Load(), rev, keys, s.withTodoIndexSnapshot)
}

// reviewerSessionsLocked is reviewerSessions with s.todos.mu held.
func (s *Service) reviewerSessionsLocked() map[[2]string]bool {
	rev, keys := s.sessionReviewComp().ReviewerKeys(context.Background())
	return s.todos.indexCache.ReviewersLocked(s.todos.gen.Load(), rev, keys, s.buildTodoIndexSnapshotLocked)
}

// mustSessionReviews returns the persisted explicit-review records when the store can be read, otherwise none.
func mustSessionReviews(s *Service) []sessionReview {
	reviews, _ := s.sessionReviewRecords(context.Background())
	return reviews
}
func (s *Service) isReviewer(machine, sid string) bool {
	return s.reviewerSessions()[[2]string{machine, sid}]
}
