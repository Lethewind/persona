package dispatchcontrol

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInitialSecondRouteAliasProjection(t *testing.T) {
	astra := assistantwire.TierCandidate{Launcher: "codex", Model: "codex/gpt-6.3-astra", Effort: "medium"}
	solMax := assistantwire.TierCandidate{Launcher: "codex", Model: "ade/gpt-6.2-sol", Effort: "max"}
	for _, tc := range []struct {
		name   string
		kind   string
		role   string
		first  assistantwire.TierCandidate
		second assistantwire.TierCandidate
		want   []string
	}{
		{"core astra", "plan", "core", assistantwire.TierCandidate{Launcher: "seed", Model: "seed-model"}, astra, []string{"seed", "astra"}},
		{"dev astra", "development", "dev", assistantwire.TierCandidate{Launcher: "seed", Model: "seed-model"}, astra, []string{"seed", "astra"}},
		{"review astra", "review", "review", assistantwire.TierCandidate{Launcher: "agy", Model: "gemini-4-neon-medium"}, astra, []string{"neon_medium", "astra"}},
		{"core sol max", "plan", "core", assistantwire.TierCandidate{Launcher: "seed", Model: "seed-model"}, solMax, []string{"seed", "sol_max"}},
		{"dev sol max", "development", "dev", assistantwire.TierCandidate{Launcher: "seed", Model: "seed-model"}, solMax, []string{"seed", "sol_max"}},
		{"review sol max", "review", "review", assistantwire.TierCandidate{Launcher: "agy", Model: "gemini-4-neon-medium"}, solMax, []string{"neon_medium", "sol_max"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{
				tc.role: {Candidates: []assistantwire.TierCandidate{tc.first, tc.second}},
			}}
			q := Initial(Snapshot{Kind: tc.kind, Phase: "initial", Signal: "none"}, Config{}, p, nil)
			if q.Locked || !equalStrings(q.Routes, tc.want) {
				t.Fatalf("routes=%v locked=%v, want %v", q.Routes, q.Locked, tc.want)
			}
		})
	}
}

func TestInitialSecondRouteAliasRejectsMismatch(t *testing.T) {
	p := &assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{
		"dev": {Candidates: []assistantwire.TierCandidate{
			{Launcher: "seed", Model: "seed-model"},
			{Launcher: "codex", Model: "other-model", Effort: "medium"},
		}},
	}}
	q := Initial(Snapshot{Kind: "development"}, Config{}, p, nil)
	if q.Locked || !equalStrings(q.Routes, []string{"seed"}) {
		t.Fatalf("mismatched second candidate locked=%v routes=%v", q.Locked, q.Routes)
	}
}

type liveStore struct {
	run     db.TodoRun
	project string
}

func (s *liveStore) TodoMaterialSnapshot(context.Context, string) (*db.TodoMaterialSnapshot, error) {
	return &db.TodoMaterialSnapshot{Todo: &db.TodoRow{ID: "todo-1", Project: s.project}}, nil
}

func (s *liveStore) readRun(context.Context, string) (*db.TodoRun, error) {
	r := s.run
	return &r, nil
}

type adviceFunc func(Snapshot) proto.ToolResult

func (f adviceFunc) DispatchPolicyAdvice(_ context.Context, raw json.RawMessage) (proto.ToolResult, bool) {
	var q Snapshot
	if err := json.Unmarshal(raw, &q); err != nil {
		return proto.ToolResult{}, false
	}
	return f(q), true
}

func liveDeps(t *testing.T, store *liveStore, ext any, profile *assistantwire.ModelProfile, sink InitialRouteSink) InitialDeps {
	t.Helper()
	mode := func(context.Context) (string, error) {
		return `{"mode":"live","provider":"dispatch-policy","route":true,"projects":["persona"]}`, nil
	}
	prof := func(context.Context) (*assistantwire.ModelProfile, error) { return profile, nil }
	return NewInitialDeps(ext, store,
		func(context.Context, string) (InitialPlan, error) {
			return NewInitialPlan("started", "plan-1", []SavedPlanTask{NewSavedPlanTask("todo-1", "development")}), nil
		}, store.readRun, mode, prof, func(string, string, string, map[string]any) {}, func(string) {},
		InitialPermit, InitialRouteCommit(prof, sink))
}

func liveTask() InitialTask {
	run := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	return NewInitialTask("plan-1", 0, "todo-1", "development", "", "", "", "", "", "", "", false, "", &run)
}

func TestStartInitialLiveRoutesWhitelistedProject(t *testing.T) {
	run := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	store := &liveStore{run: run, project: "persona"}
	profile := &assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{
		"dev": {Candidates: []assistantwire.TierCandidate{
			{Launcher: "seed", Model: "seed-model"},
			{Launcher: "codex", Model: "codex/gpt-6.3-astra", Effort: "medium"},
		}},
	}}
	var gotRole, gotRoute, gotLauncher, gotModel, gotEffort string
	ext := adviceFunc(func(q Snapshot) proto.ToolResult {
		p := Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: q.Policy, Action: "route", Route: "astra", Reason: "test_route"}
		b, _ := json.Marshal(p)
		return proto.ToolResult{Content: []proto.Content{{Type: "text", Text: string(b)}}}
	})
	deps := liveDeps(t, store, ext, profile, func(role, route, launcher, model, effort string) {
		gotRole, gotRoute, gotLauncher, gotModel, gotEffort = role, route, launcher, model, effort
	})
	cb := StartInitial(context.Background(), liveTask(), deps)
	if cb == nil {
		t.Fatal("expected live audit callback")
	}
	if gotRole != "dev" || gotRoute != "astra" || gotLauncher != "codex" || gotModel != "codex/gpt-6.3-astra" || gotEffort != "medium" {
		t.Fatalf("route choice = %q %q %q %q %q", gotRole, gotRoute, gotLauncher, gotModel, gotEffort)
	}
}

func TestStartInitialFailClosed(t *testing.T) {
	run := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	profile := &assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{
		"dev": {Candidates: []assistantwire.TierCandidate{
			{Launcher: "seed", Model: "seed-model"},
			{Launcher: "codex", Model: "ade/gpt-6.2-sol", Effort: "max"},
		}},
	}}
	goodProposal := func(route string) adviceFunc {
		return func(q Snapshot) proto.ToolResult {
			p := Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: q.Policy, Action: "route", Route: route, Reason: "test_route"}
			b, _ := json.Marshal(p)
			return proto.ToolResult{Content: []proto.Content{{Type: "text", Text: string(b)}}}
		}
	}
	for _, tc := range []struct {
		name    string
		project string
		ext     any
		task    InitialTask
	}{
		{"non whitelisted project", "other", adviceFunc(goodProposal("sol_max")), liveTask()},
		{"missing extension", "persona", nil, liveTask()},
		{"extension error", "persona", adviceFunc(func(Snapshot) proto.ToolResult { return proto.ToolResult{IsError: true} }), liveTask()},
		{"rejected route", "persona", adviceFunc(goodProposal("not_allowed")), liveTask()},
		{"explicit model locked", "persona", adviceFunc(goodProposal("sol_max")), func() InitialTask {
			task := liveTask()
			return NewInitialTask(task.planID, task.planIndex, task.todoID, task.taskType, task.tier, "pinned-model", task.launcher, task.effort, task.channel, task.runtime, task.pool, task.rolePipeline, task.startOpID, task.run)
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &liveStore{run: run, project: tc.project}
			routed := false
			deps := liveDeps(t, store, tc.ext, profile, func(string, string, string, string, string) { routed = true })
			_ = StartInitial(context.Background(), tc.task, deps)
			if routed {
				t.Fatal("fail-closed path applied a route")
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
