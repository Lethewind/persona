//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// sharedLauncherPools is one computer, m1, running the launcher "claude", and two explicit node pools on it that both
// run that launcher: "deploy" capped at one task and "general" capped at two. It returns the service and the node, so a
// test can list the sessions m1 runs.
func sharedLauncherPools(t *testing.T) (*Service, *fleetNode) {
	t.Helper()
	s, f, _ := modelService(t)
	mux := http.Handler(s)
	f.devices = []Device{{ID: "m1", Name: "box-1", Online: true, Home: "/home/u1"}}
	if err := s.store().PutSetting(t.Context(), models.LaunchersZshrcKey, map[string][]proto.Launcher{
		"m1": {{Name: "claude", Agent: "claude"}},
	}); err != nil {
		t.Fatal(err)
	}
	for id, capVal := range map[string]int{"deploy": 1, "general": 2} {
		raw, _ := json.Marshal(proto.ExecutionPoolConfig{
			ID: proto.ExecutionPoolID(id), Name: id, Kind: proto.ExecutionPoolNode,
			MemberMode: proto.PoolMembersExplicit, Machines: []string{"m1"},
			Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
			MaxConcurrentTasks: capVal,
		})
		if code, body := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/"+id, string(raw)); code != 200 {
			t.Fatalf("save pool %s: %d %s", id, code, body)
		}
	}
	d := &resourceDevs{
		fleetDevs: newFleetDevs(),
		machines:  map[string]*proto.Machine{"m1": admissionMachine(8)},
		samples:   map[string]*proto.MetricSample{"m1": admissionSample(0.5, 16*1024*1024*1024, 6*1024*1024*1024, 1)},
		versions:  map[string]*bool{},
	}
	node := d.add("m1", "box-1")
	s.devs = d
	return s, node
}

// runOnM1 links a working session on m1's "claude" launcher to an open to-do, as an agent a start linked would be,
// and lists it on the node and in the fleet snapshot admission reads.
func runOnM1(s *Service, node *fleetNode, todoID, session string) {
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos[todoID] = &Todo{ID: todoID, Agents: []TodoAgent{{MachineID: "m1", SessionID: session}}}
	if s.todos.activeBySession == nil {
		s.todos.activeBySession = map[[2]string]string{}
	}
	s.todos.activeBySession[[2]string{"m1", session}] = todoID
	s.todos.mu.Unlock()
	addWorkingSession(s, node, session)
}

// addWorkingSession lists a working "claude" session on m1, with no to-do (an HTTP start).
func addWorkingSession(s *Service, node *fleetNode, session string) {
	row := proto.Session{SessionID: session, MachineID: "m1", Launcher: "claude", Agent: "claude",
		Status: proto.StatusWorking, State: proto.StateWorking}
	node.sessions = append(node.sessions, row)
	s.fleetKeepPrevious("m1", node.sessions)
}

func poolActive(t *testing.T, s *Service, pool string) int {
	t.Helper()
	res, err := testResolvePoolBus(t, s, proto.ExecutionPoolResolveRequest{Pool: pool})
	if err != nil {
		t.Fatalf("resolve %s: %v", pool, err)
	}
	return res.ActiveTasks
}

// Two pools that run the same launcher keep separate counts: a task the general pool started never takes the deploy
// pool's only slot, in admission or in the pool's active_tasks, while the deploy pool's own task still fills it.
func TestPoolCapCountsOnlyItsOwnWorkOnASharedLauncher(t *testing.T) {
	needsPoolsModule(t)
	s, node := sharedLauncherPools(t)
	ctx := t.Context()

	// The general pool runs a task on the shared launcher.
	runOnM1(s, node, "todo-general", "s-general")
	s.notePoolTodo(ctx, "todo-general", "general")

	if got := poolActive(t, s, "deploy"); got != 0 {
		t.Fatalf("deploy active_tasks = %d with only a general-pool task running, want 0", got)
	}
	if got := poolActive(t, s, "general"); got != 1 {
		t.Fatalf("general active_tasks = %d, want 1", got)
	}
	release, err := s.admitAgentStartInPool(ctx, "m1", "claude", "deploy")
	if err != nil {
		t.Fatalf("deploy start refused while only the general pool runs a task on its launcher: %v", err)
	}
	release()

	// The deploy pool's own running task still fills its cap.
	runOnM1(s, node, "todo-deploy", "s-deploy")
	s.notePoolTodo(ctx, "todo-deploy", "deploy")
	if got := poolActive(t, s, "deploy"); got != 1 {
		t.Fatalf("deploy active_tasks = %d with its own task running, want 1", got)
	}
	if _, err := s.admitAgentStartInPool(ctx, "m1", "claude", "deploy"); err == nil {
		t.Fatal("deploy start admitted past its cap of one")
	}
	// And the general pool counts its own task only: one of two slots used.
	if got := poolActive(t, s, "general"); got != 1 {
		t.Fatalf("general active_tasks = %d, want 1 (the deploy task is not its)", got)
	}
	release, err = s.admitAgentStartInPool(ctx, "m1", "claude", "general")
	if err != nil {
		t.Fatalf("general start refused with one of two slots used: %v", err)
	}
	release()
}

// Work no pool started keeps counting against every pool on its launcher and computers, as before ownership existed:
// a forgotten owner (a restart, a start outside any pool) can only make a pool more careful.
func TestPoolCapStillCountsUnownedWorkOnItsLauncher(t *testing.T) {
	needsPoolsModule(t)
	s, node := sharedLauncherPools(t)
	runOnM1(s, node, "todo-plain", "s-plain")

	if got := poolActive(t, s, "deploy"); got != 1 {
		t.Fatalf("deploy active_tasks = %d with an unowned task on its launcher, want 1", got)
	}
	if _, err := s.admitAgentStartInPool(t.Context(), "m1", "claude", "deploy"); err == nil {
		t.Fatal("deploy start admitted while unowned work holds its launcher at the cap")
	}
}

// An HTTP start through a pool names its session when it releases the reservation: that session then counts for the
// reserving pool only.
func TestPoolReservationReleaseOwnsTheStartedSession(t *testing.T) {
	needsPoolsModule(t)
	s, node := sharedLauncherPools(t)

	_, id, err := testReservePoolBus(t, s, proto.ExecutionPoolResolveRequest{Pool: "general"})
	if err != nil || id == "" {
		t.Fatalf("reserve general = %q, %v", id, err)
	}
	addWorkingSession(s, node, "s-http")
	raw, _ := json.Marshal(assistantwire.ExecutionPoolReleaseParams{ReservationID: id, MachineID: "m1", SessionID: "s-http"})
	out, err := s.handleExecPoolBus(t.Context(), assistantwire.MethodExecutionPoolRelease, func(v any) error {
		return json.Unmarshal(raw, v)
	})
	if err != nil || !out.(assistantwire.ExecutionPoolReleaseResult).Released {
		t.Fatalf("release = %+v, %v", out, err)
	}
	if got := s.sessionPool("m1", "s-http"); got != "general" {
		t.Fatalf("session owner = %q, want general", got)
	}
	if got := poolActive(t, s, "general"); got != 1 {
		t.Fatalf("general active_tasks = %d, want 1", got)
	}
	if got := poolActive(t, s, "deploy"); got != 0 {
		t.Fatalf("deploy active_tasks = %d with only a general HTTP session running, want 0", got)
	}
}

// After a restart the in-memory book is empty: a plan task's saved Pool gives its to-do back its owner, a finished
// to-do loses it, and a start noted in this process is never overwritten by the plan.
func TestPoolOwnersRebuildFromThePlanAfterARestart(t *testing.T) {
	s := New(Options{Hub: newFakeHub()}) // no store: plans live in memory, as a restarted manager reads them back
	ctx := t.Context()
	plan := &TaskPlan{ID: "plan-1", Conversation: "conv", State: planStarted, Tasks: []PlanTask{
		{Title: "Ship", Prompt: "ship it", Pool: "general", TodoID: "todo-planned"},
		{Title: "Plain", Prompt: "no pool", TodoID: "todo-plain"},
		{Title: "Noted", Prompt: "noted", Pool: "general", TodoID: "todo-noted"},
	}}
	if err := s.savePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	for _, id := range []string{"todo-planned", "todo-plain", "todo-noted"} {
		s.todos.todos[id] = &Todo{ID: id, PlanID: "plan-1"}
	}
	s.todos.mu.Unlock()
	s.notePoolTodo(ctx, "todo-noted", "deploy")

	s.refreshPoolOwners(ctx)
	for id, want := range map[string]string{"todo-planned": "general", "todo-plain": "", "todo-noted": "deploy"} {
		if got := s.todoPool(id); got != want {
			t.Fatalf("owner of %s = %q, want %q", id, got, want)
		}
	}

	now := time.Now()
	s.todos.mu.Lock()
	s.todos.todos["todo-planned"].DoneAt = &now
	s.todos.mu.Unlock()
	s.refreshPoolOwners(ctx)
	if got := s.todoPool("todo-planned"); got != "" {
		t.Fatalf("a finished to-do kept its owner %q", got)
	}
}
