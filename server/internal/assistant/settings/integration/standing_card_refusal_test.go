package integration_test

import (
	"encoding/json"
	"net/http"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// When an automatic plan falls back to a Start card (a standing authorization was revoked while it started) and that
// card could not start its task either, task_plan refuses the submission. A revision of an open card it reuses leaves
// that card exactly as it was, and says so; nothing is started.
func TestStandingFallbackRefusalKeepsTheReusedCard(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	repo := func(cwd, root, common string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: root, CommonDir: common}, nil
	}
	var allowAuto, flipped atomic.Bool
	hub.itemsFn = func(machine, session string) ([]proto.Item, error) {
		return []proto.Item{{ID: "msg-brief-keep", Role: "user", Kind: proto.KindText, Text: "Fix the login crash"}}, nil
	}
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		// The directory turns out to be the revoked one only once the automatic start checks it.
		if allowAuto.Load() && cwd == "/code/flip" && !flipped.Load() && strings.Contains(string(debug.Stack()), "startPlanWithReleaseOptions") {
			flipped.Store(true)
		}
		if cwd == "/code/flip" && flipped.Load() {
			return repo("/code/app", "/code/app", "/code/app/.git")
		}
		return repo(cwd, cwd, cwd+"/.git")
	}
	hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
		return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
	}
	svc := newGuidedPgService(t, st, hub)
	seedStandingRow(t, st, 1, assistant.StandingAuthorization{
		ID: "sa_app", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true,
	})
	if w := deleteStandingHTTP(t, svc, "sa_app"); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_app = %d %s", w.Code, w.Body)
	}
	res1, text1 := callTaskPlan(t, svc, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Initial valid Codex full prompt", "machine": "box", "cwd": "/code/flip",
		"launcher": "codex", "capability": "full", "role": "worker", "done_when": []string{"tests pass"}, "terminal_authorized": true,
	})
	if res1.IsError || !strings.Contains(text1, "needs the user's Start") {
		t.Fatalf("the waiting card was not made: err=%v text=%s", res1.IsError, text1)
	}
	plans1, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plans1) != 1 || plans1[0].State != "open" {
		t.Fatalf("plans = %+v err=%v", plans1, err)
	}
	orig := plans1[0]
	// Codex on box no longer takes Full access: a card could not start the revision.
	hub.fleetTestHub.mu.Lock()
	hub.fleetTestHub.launchers["box"] = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "codex", Agent: "codex", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)},
	}
	hub.fleetTestHub.mu.Unlock()
	allowAuto.Store(true)
	res2, text2 := callTaskPlan(t, svc, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Revised prompt on codex full", "machine": "box", "cwd": "/code/flip",
		"launcher": "codex", "capability": "full", "role": "worker", "done_when": []string{"tests pass"},
	})
	if !flipped.Load() {
		t.Fatal("the automatic start never met the revoked directory")
	}
	if !res2.IsError || !strings.Contains(text2, "the plan's earlier Start card stays as it was") {
		t.Fatalf("the revision was not refused as one leaving its card: err=%v text=%s", res2.IsError, text2)
	}
	plans2, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plans2) != 1 {
		t.Fatalf("plans = %+v err=%v", plans2, err)
	}
	if got := plans2[0]; got.ID != orig.ID || got.State != "open" || strings.Contains(string(got.Tasks), "Revised prompt") ||
		!strings.Contains(string(got.Tasks), "Initial valid Codex full prompt") {
		t.Fatalf("the reused card changed: %s %s %s", got.ID, got.State, got.Tasks)
	}
	if len(hub.starts()) != 0 {
		t.Fatalf("a refused revision started %+v", hub.starts())
	}
}

// A launch held for the owner's confirmation (createStandingHoldPlan) whose hold card could not start the task fails
// like any other start: no card is made, the plan's task records the refusal and lets go of its start, and the to-do
// says why.
func TestStandingHoldRefusalFailsTheStart(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	gA := assistant.StandingAuthorization{
		ID: "sa_a", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
	}
	gB := assistant.StandingAuthorization{
		ID: "sa_b", MachineID: "box", Directory: "/code/other",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge other", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, gA, gB)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, gB.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_b = %d %s", w.Code, w.Body)
	}
	var attempts atomic.Int32
	hub.onSessionStart = func(machine string, params json.RawMessage) (json.RawMessage, error, bool) {
		if attempts.Add(1) == 1 { // revoked while the first try starts, which then retries inline and is held
			if w := deleteStandingHTTP(t, s, gA.ID); w.Code != http.StatusOK {
				t.Errorf("DELETE sa_a = %d %s", w.Code, w.Body)
			}
			return nil, &rpc.Error{Code: proto.CodeStartGoalUnsupported, Message: "goal unsupported"}, true
		}
		return nil, nil, false
	}
	res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Fix app with codex workspace", "prompt": "Fix the bug", "machine": "box", "cwd": "/code/app",
		"launcher": "codex", "capability": "workspace", "done_when": []string{"checks pass"},
	})
	if res.IsError {
		t.Fatalf("the automatic plan was refused: %s", text)
	}
	type planTask struct {
		Error         string `json:"error"`
		StartOpID     string `json:"start_op_id"`
		LaunchClaimID string `json:"launch_claim_id"`
	}
	var task planTask
	if !pollGuidedUntil(10*time.Second, func() bool {
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err != nil || len(plans) != 1 {
			return false
		}
		var pts []planTask
		if json.Unmarshal(plans[0].Tasks, &pts) != nil || len(pts) != 1 {
			return false
		}
		task = pts[0]
		return task.Error != ""
	}) {
		t.Fatalf("the plan's task never recorded the refusal: %+v (attempts %d)", task, attempts.Load())
	}
	if !strings.Contains(task.Error, "capability=workspace") || task.StartOpID != "" || task.LaunchClaimID != "" {
		t.Fatalf("the plan's task after the refusal = %+v, want the refusal and its start let go", task)
	}
	plans, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, pl := range plans {
		if pl.State == "open" {
			t.Fatalf("a hold card nobody can start was made: %+v", pl)
		}
	}
	todos, err := database.ListTodos(t.Context())
	if err != nil || len(todos) == 0 || !strings.Contains(todos[0].StartError, "capability=workspace") {
		t.Fatalf("the to-do does not say why its start failed: %+v %v", todos, err)
	}
}

// An automatic plan with no card to reuse whose fallback to a Start card is refused keeps its row as a failed start
// saying why, as task_plan's error says, rather than a generic failure; nothing starts.
func TestStandingFallbackRefusalRecordsItsReason(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	var flipped atomic.Bool
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if cwd == "/code/flip" && !flipped.Load() && strings.Contains(string(debug.Stack()), "startPlanWithReleaseOptions") {
			flipped.Store(true)
		}
		if cwd == "/code/flip" && flipped.Load() {
			cwd = "/code/app"
		}
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
		return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
	}
	hub.fleetTestHub.mu.Lock()
	hub.fleetTestHub.launchers["box"] = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "codex", Agent: "codex", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)},
	}
	hub.fleetTestHub.mu.Unlock()
	svc := newGuidedPgService(t, st, hub)
	seedStandingRow(t, st, 1, assistant.StandingAuthorization{
		ID: "sa_app", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true,
	})
	if w := deleteStandingHTTP(t, svc, "sa_app"); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_app = %d %s", w.Code, w.Body)
	}
	res, text := callTaskPlan(t, svc, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Fix it on codex", "machine": "box", "cwd": "/code/flip",
		"launcher": "codex", "capability": "full", "role": "worker", "done_when": []string{"tests pass"},
	})
	if !flipped.Load() {
		t.Fatalf("the automatic start never met the revoked directory: %s", text)
	}
	if !res.IsError || !strings.Contains(text, "so its start failed and no Start card was made") {
		t.Fatalf("the fallback was not refused as a failed start: err=%v text=%s", res.IsError, text)
	}
	plans, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plans) != 1 {
		t.Fatalf("plans = %+v err=%v", plans, err)
	}
	if plans[0].State == "open" || !strings.Contains(string(plans[0].Tasks), "Persona cannot start in bypassPermissions (capability=full)") {
		t.Fatalf("the plan row = %s %s, want a failed start keeping the refusal", plans[0].State, plans[0].Tasks)
	}
	if len(hub.starts()) != 0 {
		t.Fatalf("a refused plan started %+v", hub.starts())
	}
}
