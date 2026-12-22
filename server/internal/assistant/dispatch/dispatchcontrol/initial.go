package dispatchcontrol

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// InitialTask is the scalar projection of the root PlanTask the initial
// dispatch snapshot needs.
type InitialTask struct {
	planID       string
	planIndex    int
	todoID       string
	taskType     string
	tier         string
	model        string
	launcher     string
	effort       string
	channel      string
	runtime      string
	pool         string
	rolePipeline bool
	startOpID    string
	run          *db.TodoRun
}

// NewInitialTask gathers the scalar start facts for the initial snapshot.
func NewInitialTask(planID string, planIndex int, todoID, taskType, tier, model, launcher, effort, channel, runtime, pool string, rolePipeline bool, startOpID string, run *db.TodoRun) InitialTask {
	return InitialTask{
		planID: planID, planIndex: planIndex, todoID: todoID, taskType: taskType, tier: tier,
		model: model, launcher: launcher, effort: effort, channel: channel, runtime: runtime,
		pool: pool, rolePipeline: rolePipeline, startOpID: startOpID, run: run,
	}
}

// InitialPlan is the saved plan projection used for kind resolution.
type InitialPlan struct {
	state string
	id    string
	tasks []SavedPlanTask
}

// NewInitialPlan builds the saved-plan projection.
func NewInitialPlan(state, id string, tasks []SavedPlanTask) InitialPlan {
	return InitialPlan{state: state, id: id, tasks: tasks}
}

// InitialDeps are the root-owned reads and side effects Start needs.
type InitialDeps struct {
	ext     any
	store   any
	load    func(context.Context, string) (InitialPlan, error)
	readRun func(context.Context, string) (*db.TodoRun, error)
	mode    func(context.Context) (string, error)
	profile func(context.Context) (*assistantwire.ModelProfile, error)
	emit    func(string, string, string, map[string]any)
	setKey  func(string)
	permit  func(context.Context, Snapshot) Gate
	route   func(context.Context, Snapshot, Proposal) error
}

// NewInitialDeps wires the root-owned reads and side effects.
func NewInitialDeps(ext, store any, load func(context.Context, string) (InitialPlan, error),
	readRun func(context.Context, string) (*db.TodoRun, error), mode func(context.Context) (string, error),
	profile func(context.Context) (*assistantwire.ModelProfile, error), emit func(string, string, string, map[string]any),
	setKey func(string), permit func(context.Context, Snapshot) Gate, route func(context.Context, Snapshot, Proposal) error) InitialDeps {
	return InitialDeps{ext: ext, store: store, load: load, readRun: readRun, mode: mode, profile: profile, emit: emit, setKey: setKey, permit: permit, route: route}
}

// StartObserveGuard reports whether the initial dispatch observation should be
// installed for this start attempt: first try, not a reconnect replay or
// handoff/reuse, and a to-do is present.
func StartObserveGuard(firstTry, retry, reconnectReplay bool, handoffID, reuseTodo, todoID string) bool {
	return firstTry && !retry && !reconnectReplay && handoffID == "" && reuseTodo == "" && todoID != ""
}

// StartInitial runs the plan-start dispatch observation. It returns the observe
// callback the start path invokes after a successful launch. The action key is
// reported through SetKey exactly when the snapshot commits, as before.
func StartInitial(ctx context.Context, t InitialTask, d InitialDeps) func(string, string, string, string) {
	if t.planID == "" || t.run == nil || d.ext == nil || t.startOpID != "" {
		return nil
	}
	return Start(ctx, d.ext, t.tier, d.permit, d.mode, func(ctx context.Context, c Config) (Snapshot, error) {
		p, err := d.load(ctx, t.planID)
		if err != nil {
			return Snapshot{}, err
		}
		var saved *SavedPlanTask
		if t.planIndex >= 0 && t.planIndex < len(p.tasks) {
			saved = &p.tasks[t.planIndex]
		}
		q, err := StartSnapshot(ctx, d.store, c, t.todoID, t.planID,
			PlanKind(p.state, p.id, t.planID, t.planIndex, t.todoID, t.taskType, saved),
			PlanLocked(t.model, t.launcher, t.effort, t.channel, t.runtime, t.pool, t.rolePipeline),
			t.run, d.readRun, d.profile)
		if err == nil && d.setKey != nil {
			d.setKey(q.Key)
		}
		return q, err
	}, d.emit, d.route)
}
