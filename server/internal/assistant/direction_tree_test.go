//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func sortedIDs(ids ...string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

func TestDirectionTreeGroupsTasksBySupervisor(t *testing.T) {
	e := treeEnv(t)
	setTodosV2Enabled(t, e.s, false)
	e.title("conv_lead_old", "1110 | 功能 | Old line")
	e.leaders("conv_lead_a", "conv_lead_b", "conv_lead_old")
	e.syncLeaders()
	e.leaders("conv_lead_a", "conv_lead_b")
	e.syncLeaders()

	a := e.task("A's task", supervisedBy("conv_lead_a"))
	b := e.task("B's task", supervisedBy("conv_lead_b"))
	mainTask := e.task("Main's task", supervisedBy(treeMain))
	none := e.task("Nobody's task", nil)
	empty := e.task("Empty supervisor", supervisedBy(""))
	ended := e.task("Ended leader's task", supervisedBy("conv_lead_old"))
	unknown := e.task("Unknown conversation's task", supervisedBy("conv_nobody"))

	got := e.tree().Directions
	if len(got) != 3 {
		t.Fatalf("directions: %+v", got)
	}
	if got[0].ID != "conv_lead_a" || got[0].Name != "Android parity" || got[0].Secretary || !slices.Equal(taskIDs(got[0]), []string{a}) {
		t.Fatalf("A: %+v", got[0])
	}
	if got[1].ID != "conv_lead_b" || got[1].Name != "Push relay" || !slices.Equal(taskIDs(got[1]), []string{b}) {
		t.Fatalf("B: %+v", got[1])
	}
	sec := got[2]
	if !sec.Secretary || sec.ID != treeMain || sec.Name != "" {
		t.Fatalf("secretary: %+v", sec)
	}
	if want := sortedIDs(mainTask, none, empty, ended, unknown); !slices.Equal(sortedIDs(taskIDs(sec)...), want) {
		t.Fatalf("secretary's tasks: %v, want %v", taskIDs(sec), want)
	}
	if sec.Counts != (treeCounts{Planned: 5}) || got[0].Counts != (treeCounts{Planned: 1}) {
		t.Fatalf("counts: %+v %+v", got[0].Counts, sec.Counts)
	}
}

func TestDirectionTreeWithoutLeadersIsTheSecretaryAlone(t *testing.T) {
	e := directionEnv(t, &memStore{})
	setSettings(t, e.s, func(v *Settings) { v.Main = treeMain })
	got := e.tree().Directions
	if len(got) != 1 || !got[0].Secretary || got[0].Tasks == nil || len(got[0].Tasks) != 0 {
		t.Fatalf("no leaders, no tasks: %+v", got)
	}
}

func TestDirectionTreeTaskStatesAndCounts(t *testing.T) {
	e := treeEnv(t)
	setTodosV2Enabled(t, e.s, false)
	old := time.Now().Add(-30 * time.Hour)
	e.f.setSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-ask", State: proto.StateNeedsYou},
		proto.Session{MachineID: "mac", SessionID: "s-ask2", State: proto.StateNeedsYou},
		proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking},
		proto.Session{MachineID: "mac", SessionID: "s-run2", State: proto.StateWorking},
		proto.Session{MachineID: "mac", SessionID: "s-idle", State: proto.StateIdle},
		proto.Session{MachineID: "mac", SessionID: "s-old", State: proto.StateIdle, UpdatedAt: old, StateSince: old})
	agent := func(sid string) func(*Todo) {
		return func(t *Todo) {
			t.Supervision = &Supervision{Supervisor: "conv_lead_a"}
			t.DirectionID = "conv_lead_a"
			t.Agents = []TodoAgent{{MachineID: "mac", SessionID: sid, Title: sid}}
		}
	}
	both := func(fns ...func(*Todo)) func(*Todo) {
		return func(t *Todo) {
			for _, f := range fns {
				f(t)
			}
		}
	}
	pending := func(t *Todo) { t.Supervision.State, t.DirectionID = reviewPending, "conv_lead_a" }
	stale := func(t *Todo) { t.CreatedAt, t.UpdatedAt, t.PRURL = old, old, "https://example.com/pull/1" }
	asks := e.task("Agent asks", agent("s-ask"))
	asksPending := e.task("Pending review but asks", both(agent("s-ask2"), pending))
	decides := e.task("Owner decides", both(agent("s-idle"), func(t *Todo) { t.Supervision.State = reviewNeedsUser }))
	review := e.task("Awaiting acceptance", both(agent("s-idle"), pending))
	runningPending := e.task("Pending review, still running", both(agent("s-run2"), pending))
	stuck := e.task("PR to merge, nothing moved for a day", both(agent("s-old"), stale))
	unreached := e.task("On a machine that does not answer", both(func(t *Todo) {
		t.Supervision = &Supervision{Supervisor: "conv_lead_a"}
		t.DirectionID = "conv_lead_a"
		t.Agents = []TodoAgent{{MachineID: "gone", SessionID: "s-x"}}
	}, stale))
	doing := e.task("Running", agent("s-run"))

	a := e.tree().Directions[0]
	state := map[string]string{}
	for _, tk := range a.Tasks {
		state[tk.ID] = tk.State
	}
	want := map[string]string{asks: treeNeedsYou, asksPending: treeNeedsYou, decides: treeNeedsYou, review: treeReview,
		runningPending: treeWorking, stuck: treeStuck, unreached: treeWorking, doing: treeWorking}
	for id, w := range want {
		if state[id] != w {
			t.Errorf("%s: %q, want %q", e.s.todos.todos[id].Title, state[id], w)
		}
	}
	if a.Counts != (treeCounts{NeedsYou: 3, Review: 1, Stuck: 1, Working: 3}) {
		t.Fatalf("counts: %+v", a.Counts)
	}
	if !slices.IsSortedFunc(a.Tasks, func(x, y treeTask) int { return slices.Index(treeStates, x.State) - slices.Index(treeStates, y.State) }) {
		t.Fatalf("order: %+v", a.Tasks)
	}
	for _, tk := range a.Tasks {
		if tk.ID == asks && (len(tk.Agents) != 1 || tk.Agents[0].State != proto.StateNeedsYou || tk.Agents[0].MachineID != "mac") {
			t.Fatalf("an asking task's agent: %+v", tk.Agents)
		}
	}
}

func TestDirectionTreeLeavesOutWhatIsNotOpen(t *testing.T) {
	e := treeEnv(t)
	setTodosV2Enabled(t, e.s, false)
	long := time.Now().Add(-72 * time.Hour)
	now := time.Now().UTC()
	open := e.task("Open", supervisedBy("conv_lead_a"))
	e.task("Closed", func(t *Todo) { t.Supervision, t.DoneAt = &Supervision{Supervisor: "conv_lead_a"}, &now })
	e.task("Cancelled", func(t *Todo) {
		t.Supervision, t.DoneAt, t.CancelledAt = &Supervision{Supervisor: "conv_lead_a", State: reviewCancelled}, &now, &now
	})
	e.task("Accepted", func(t *Todo) {
		t.Supervision = &Supervision{Supervisor: "conv_lead_a", State: reviewAccepted,
			Reviews: []TaskReview{{At: now, Verdict: reviewAccepted}}}
	})
	e.task("Shelved", func(t *Todo) {
		t.Supervision, t.Origin, t.CreatedAt, t.UpdatedAt = &Supervision{Supervisor: "conv_lead_a"}, treeMain, long, long
	})
	if a := e.tree().Directions[0]; !slices.Equal(taskIDs(a), []string{open}) || a.Counts != (treeCounts{Planned: 1}) {
		t.Fatalf("A: %+v", a)
	}
}

func TestDirectionTreeNestsWorkersUnderTheirLeaderAgent(t *testing.T) {
	e := treeEnv(t)
	now := time.Now().UTC()
	e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-lead", State: proto.StateWorking, Title: "Leader"},
		proto.Session{MachineID: "mac", SessionID: "s-w1", State: proto.StateNeedsYou, Title: "Worker one"})
	lead := e.task("Leader's task", func(t *Todo) {
		t.DirectionID = "conv_lead_a"
		t.Supervision = &Supervision{Supervisor: "conv_lead_a"}
		t.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-lead", Source: sourceLeader, Agent: "claude"}}
	})
	worker := e.task("Worker's task", func(t *Todo) {
		t.DirectionID = "conv_lead_a"
		t.Supervision = &Supervision{Supervisor: leaderRef("mac", "s-lead")}
		t.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-w1", Source: sourceWorker, Via: lead}}
	})
	closedLead := e.task("Closed leader's task", func(t *Todo) {
		t.DirectionID = "conv_lead_b"
		t.Supervision, t.DoneAt = &Supervision{Supervisor: "conv_lead_b"}, &now
		t.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-lead-old", Source: sourceLeader}}
	})
	orphan := e.task("Worker of a closed leader", func(t *Todo) {
		t.DirectionID = "conv_lead_b"
		t.Supervision = &Supervision{Supervisor: leaderRef("mac", "s-lead-old")}
		t.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-w2", Source: sourceWorker, Via: closedLead}}
	})

	ds := e.tree().Directions
	a, b := ds[0], ds[1]
	if !slices.Equal(taskIDs(a), []string{lead}) || a.Counts != (treeCounts{Working: 1}) {
		t.Fatalf("A lists the leader's task only, the worker not counted (it needs you, but under its leader): %+v", a)
	}
	agents := a.Tasks[0].Agents
	if len(agents) != 1 || agents[0].SessionID != "s-lead" || agents[0].Title != "Leader" || agents[0].Agent != "claude" ||
		agents[0].State != proto.StateWorking {
		t.Fatalf("leader agent: %+v", agents)
	}
	if kids := agents[0].Children; len(kids) != 1 || kids[0].SessionID != "s-w1" || kids[0].State != proto.StateNeedsYou {
		t.Fatalf("the worker's agent under the leader's: %+v", kids)
	}
	if slices.Contains(taskIDs(ds[2]), worker) {
		t.Fatalf("the worker is listed on its own: %+v", ds[2])
	}
	if !slices.Equal(taskIDs(b), []string{orphan}) || b.Counts != (treeCounts{Working: 1}) {
		t.Fatalf("B lists the closed leader's worker: %+v", b)
	}
}

func TestDirectionTreeRunningIsAnAgentAtWork(t *testing.T) {
	e := treeEnv(t)
	e.f.setSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-ask", State: proto.StateNeedsYou},
		proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking},
		proto.Session{MachineID: "mac", SessionID: "s-idle", State: proto.StateIdle},
		proto.Session{MachineID: "mac", SessionID: "s-p", State: proto.StateIdle,
			Subagents: []proto.Subagent{{ID: "a1", SessionID: "s-p@a1", Description: "Search", Running: true}}})
	on := func(lead string, sids ...string) func(*Todo) {
		return func(t *Todo) {
			t.DirectionID = lead
			t.Supervision = &Supervision{Supervisor: lead}
			for _, sid := range sids {
				t.Agents = append(t.Agents, TodoAgent{MachineID: "mac", SessionID: sid})
			}
		}
	}
	e.task("Stopped", on("conv_lead_a", "s-idle"))
	e.task("Asks while another works", on("conv_lead_b", "s-ask", "s-run"))
	tr := e.tree()
	a, b, sec := tr.Directions[0], tr.Directions[1], tr.Directions[2]
	if a.Counts.Working != 1 || a.Running {
		t.Fatalf("A, a working task with nothing at work: counts %+v, running %v", a.Counts, a.Running)
	}
	if b.Counts.Working != 0 || b.Counts.NeedsYou != 1 || !b.Running {
		t.Fatalf("B, a task that needs the user with an Agent at work: counts %+v, running %v", b.Counts, b.Running)
	}
	if sec.Running {
		t.Fatal("the secretary's group holds nothing")
	}

	e.task("Sub-agent at work", on("conv_lead_a", "s-p"))
	if a := e.tree().Directions[0]; !a.Running {
		t.Fatalf("a running sub-agent under an idle Agent: %+v", a)
	}
}

func TestDirectionTreeNestsSpawnedAndSubAgents(t *testing.T) {
	e := treeEnv(t)
	e.f.setSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-p", State: proto.StateWorking, Title: "Parent",
			Subagents: []proto.Subagent{
				{ID: "a1", SessionID: "s-p@a1", Description: "Search the code", Running: true},
				{ID: "a2", SessionID: "s-p@a2", ParentID: "a1", Description: "Read one file", Running: true},
				{ID: "a3", SessionID: "s-p@a3", Description: "Done already", Running: false},
			}},
		proto.Session{MachineID: "mac", SessionID: "s-c", State: proto.StateIdle, Title: "Spawned"},
		proto.Session{MachineID: "mac", SessionID: "s-cx", State: proto.StateWorking, Title: "Codex child", Agent: "codex",
			ParentSessionID: "s-p"},
		proto.Session{MachineID: "mac", SessionID: "s-cx-done", State: proto.StateIdle, Agent: "codex", ParentSessionID: "s-p"})
	e.task("Parent and spawned", func(t *Todo) {
		t.DirectionID = "conv_lead_a"
		t.Supervision = &Supervision{Supervisor: "conv_lead_a"}
		t.Agents = []TodoAgent{
			{MachineID: "mac", SessionID: "s-c", Source: sourceSpawned, Via: "mac/s-p", Title: "spawned row"},
			{MachineID: "mac", SessionID: "s-p", Source: "manual", Agent: "claude"},
			{MachineID: "mac", SessionID: "s-gone", Title: "Not listed", Agent: "codex"},
		}
	})

	agents := e.tree().Directions[0].Tasks[0].Agents
	if len(agents) != 2 || agents[0].SessionID != "s-p" || agents[1].SessionID != "s-gone" {
		t.Fatalf("top agents: %+v", agents)
	}
	if g := agents[1]; g.State != "" || g.Title != "Not listed" || g.Agent != "codex" || len(g.Children) != 0 {
		t.Fatalf("a session not found: %+v", g)
	}
	kids := agents[0].Children
	var ids []string
	for _, k := range kids {
		ids = append(ids, k.SessionID)
	}
	if !slices.Equal(ids, []string{"s-c", "s-p@a1", "s-p@a3", "s-cx"}) {
		t.Fatalf("children: %+v", kids)
	}
	if kids[0].Title != "Spawned" || kids[0].State != proto.StateIdle {
		t.Fatalf("spawned child: %+v", kids[0])
	}
	if sub := kids[1]; sub.Title != "Search the code" || sub.State != proto.StateWorking || len(sub.Children) != 1 ||
		sub.Children[0].SessionID != "s-p@a2" || sub.Children[0].Title != "Read one file" {
		t.Fatalf("sub-agents: %+v", sub)
	}
	if done := kids[2]; done.Title != "Done already" || done.State != proto.StateIdle {
		t.Fatalf("stopped sub-agent: %+v", done)
	}
	if cx := kids[3]; cx.Title != "Codex child" || cx.Agent != "codex" || cx.State != proto.StateWorking {
		t.Fatalf("codex child: %+v", cx)
	}
}

func TestDirectionTreeStoppedSubagentSnapshot(t *testing.T) {
	e := treeEnv(t)
	id := e.task("Review", func(t *Todo) {
		t.DirectionID = "conv_lead_a"
		t.Supervision = &Supervision{Supervisor: "conv_lead_a"}
		t.Agents = []TodoAgent{{MachineID: "mac", SessionID: "root"}}
	})
	e.s.todos.mu.Lock()
	e.s.todos.activeBySession[[2]string{"mac", "root"}] = id
	e.s.todos.mu.Unlock()
	root := proto.Session{MachineID: "mac", SessionID: "root", State: proto.StateIdle}
	read := func() treeDirection {
		t.Helper()
		e.f.setSessions("mac", root)
		e.s.directionTreeSessions(DeviceSessions{MachineID: "mac", Sessions: []proto.Session{root}})
		rec := httptest.NewRecorder()
		e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree", nil))
		var tree directionTree
		if err := json.Unmarshal(rec.Body.Bytes(), &tree); err != nil || rec.Code != http.StatusOK || len(tree.Directions) == 0 {
			t.Fatalf("direction tree: %d %s", rec.Code, rec.Body)
		}
		return tree.Directions[0]
	}

	for _, running := range []bool{true, false} {
		root.Subagents = []proto.Subagent{
			{ID: "child", ParentID: "parent", Running: running},
			{ID: "parent"},
		}
		d := read()
		if d.Running != running {
			t.Fatalf("child running %v: direction running %v", running, d.Running)
		}
		kids := d.Tasks[0].Agents[0].Children
		if len(kids) != 1 || kids[0].SessionID != "root@parent" || kids[0].State != proto.StateIdle {
			t.Fatalf("expected the stopped parent under the root: %+v", kids)
		}
		wantState := proto.StateIdle
		if running {
			wantState = proto.StateWorking
		}
		if child := kids[0].Children; len(child) != 1 || child[0].SessionID != "root@child" || child[0].State != wantState {
			t.Fatalf("expected %s child under the stopped parent: %+v", wantState, child)
		}
	}

	root.Subagents = []proto.Subagent{
		{ID: "a", ParentID: "b"}, {ID: "b", ParentID: "a"}, {ID: "a", ParentID: "b"},
	}
	kids := read().Tasks[0].Agents[0].Children
	if len(kids) != 1 || kids[0].SessionID != "root@a" || len(kids[0].Children) != 1 ||
		kids[0].Children[0].SessionID != "root@b" || len(kids[0].Children[0].Children) != 0 {
		t.Fatalf("expected one row for each session in the cycle: %+v", kids)
	}

	root.Subagents = nil
	if kids := read().Tasks[0].Agents[0].Children; len(kids) != 0 {
		t.Fatalf("rows absent from the new snapshot: %+v", kids)
	}
}

func TestDirectionTreeRouteShape(t *testing.T) {
	e := treeEnv(t)
	e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking, Title: "Run"})
	e.task("A's task", func(t *Todo) {
		t.DirectionID = "conv_lead_a"
		t.Supervision = &Supervision{Supervisor: "conv_lead_a"}
		t.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-run", Agent: "claude"}}
	})
	e.task("Main's task", supervisedBy(treeMain))

	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var got struct {
		Directions []map[string]json.RawMessage `json:"directions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Directions) != 3 {
		t.Fatalf("%v %s", err, rec.Body)
	}
	keys := func(m map[string]json.RawMessage) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	if k := keys(got.Directions[0]); !slices.Equal(k, []string{"counts", "id", "name", "running", "tasks"}) {
		t.Fatalf("a direction's fields: %v", k)
	}
	if r, idle := string(got.Directions[0]["running"]), string(got.Directions[1]["running"]); r != "true" || idle != "false" {
		t.Fatalf("running: %s, idle direction %s", r, idle)
	}
	if k := keys(got.Directions[2]); !slices.Equal(k, []string{"counts", "id", "name", "running", "secretary", "tasks"}) ||
		string(got.Directions[2]["secretary"]) != "true" || string(got.Directions[2]["name"]) != `""` {
		t.Fatalf("the secretary's fields: %v %s", k, got.Directions[2]["secretary"])
	}
	if c := string(got.Directions[0]["counts"]); c != `{"working":1,"needs_you":0,"stuck":0,"review":0,"planned":0}` {
		t.Fatalf("counts: %s", c)
	}
	if ts := string(got.Directions[1]["tasks"]); ts != "[]" {
		t.Fatalf("an empty direction's tasks: %s", ts)
	}
	var tasks []map[string]json.RawMessage
	_ = json.Unmarshal(got.Directions[0]["tasks"], &tasks)
	if len(tasks) != 1 || !slices.Equal(keys(tasks[0]), []string{"agents", "id", "state", "title"}) || string(tasks[0]["state"]) != `"working"` {
		t.Fatalf("task: %v", tasks)
	}
	if a := string(tasks[0]["agents"]); a != `[{"machine_id":"mac","session_id":"s-run","title":"Run","agent":"claude","state":"working"}]` {
		t.Fatalf("agents: %s", a)
	}
}

func TestDirectionTreeSharesChangedBuild(t *testing.T) {
	for _, order := range []string{"notification first", "GET first"} {
		t.Run(order, func(t *testing.T) {
			env := treeEnv(t)
			session := proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking, Title: "Run"}
			env.f.setSessions("mac", session)
			id := env.task("A's task", func(todo *Todo) {
				supervisedBy("conv_lead_a")(todo)
				todo.Agents = []TodoAgent{{MachineID: "mac", SessionID: session.SessionID}}
			})
			env.s.todos.mu.Lock()
			env.s.todos.activeBySession[[2]string{"mac", session.SessionID}] = id
			env.s.todos.mu.Unlock()
			env.task("Secretary's task", supervisedBy(treeMain))
			env.s.directionTreeSync(context.Background())
			previous := env.s.dtree.digest
			events := env.directionsEvents()

			session.State = proto.StateNeedsYou
			env.f.setSessions("mac", session)
			env.s.directionTreeSessions(DeviceSessions{MachineID: "mac", Sessions: []proto.Session{session}})
			want, err := json.Marshal(env.tree())
			if err != nil {
				t.Fatal(err)
			}
			if sha256.Sum256(want) == previous {
				t.Fatal("fixture did not change the tree")
			}

			var calls []DeviceCall
			ctx := context.WithValue(context.Background(), deviceCallsForTest{}, &calls)
			if order == "notification first" {
				env.s.directionTreeSync(ctx)
			}
			var clients sync.WaitGroup
			for range 4 {
				clients.Go(func() {
					recorder := httptest.NewRecorder()
					req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assistant/directions/tree", nil)
					env.s.ServeHTTP(recorder, req)
					if recorder.Code != http.StatusOK || recorder.Body.String() != string(want)+"\n" {
						t.Errorf("GET did not return the fresh tree in wire order: %d %s; want %s", recorder.Code, recorder.Body, want)
					}
				})
			}
			clients.Wait()
			if order == "GET first" {
				env.s.directionTreeSync(ctx)
			}
			if env.s.dtree.digest != sha256.Sum256(want) || env.directionsEvents() != events+1 {
				t.Fatal("the changed tree was not announced exactly once with the GET body's digest")
			}
			builds := 0
			for _, call := range calls {
				if call.Method == DeviceSessionsList && call.Device == "mac" {
					builds++
				}
			}
			if builds != 1 {
				t.Fatalf("tree builds for one change and four GETs: got %d, want 1", builds)
			}
		})
	}
}

func TestDirectionTreeDoesNotCacheAcrossClockChange(t *testing.T) {
	env := treeEnv(t)
	setTodosV2Enabled(t, env.s, false)
	env.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-idle", State: proto.StateIdle})
	id := env.task("Stopped task", func(todo *Todo) {
		supervisedBy("conv_lead_a")(todo)
		todo.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-idle"}}
	})
	synctest.Test(t, func(t *testing.T) {
		env.s.todos.mu.Lock()
		todo := env.s.todos.todos[id]
		todo.CreatedAt = time.Now().Add(-2 * time.Hour).Add(time.Second)
		todo.UpdatedAt = todo.CreatedAt
		env.s.todos.mu.Unlock()
		env.s.directionTreeSoon()
		read := func() string {
			w := httptest.NewRecorder()
			env.s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree", nil))
			var tree directionTree
			if err := json.Unmarshal(w.Body.Bytes(), &tree); err != nil || w.Code != http.StatusOK {
				t.Fatalf("GET: %d %s (%v)", w.Code, w.Body, err)
			}
			return tree.Directions[0].Tasks[0].State
		}
		if state := read(); state != treeWorking {
			t.Fatalf("before the stuck deadline: %s", state)
		}
		<-time.After(time.Second)
		if state := read(); state != treeStuck {
			t.Fatalf("at the stuck deadline without a notification: %s", state)
		}
	})
}

func TestDirectionTreeDiscardsBuildInvalidatedDuringRead(t *testing.T) {
	env := treeEnv(t)
	session := proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking}
	env.f.setSessions("mac", session)
	id := env.task("Task", supervisedBy("conv_lead_a"))
	if err := env.s.linkTodoAgent(t.Context(), id, "mac", session.SessionID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	directionArmAfterList(env.f, "mac", func() bool {
		session.State = proto.StateNeedsYou
		env.f.setSessions("mac", session)
		env.s.directionTreeSessions(DeviceSessions{MachineID: "mac", Sessions: []proto.Session{session}})
		return false
	})
	ctx := listHooked(t.Context())
	recorder := httptest.NewRecorder()
	env.s.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assistant/directions/tree", nil))
	want, err := json.Marshal(env.tree())
	if err != nil || recorder.Code != http.StatusOK || recorder.Body.String() != string(want)+"\n" {
		t.Fatalf("GET returned the invalidated build: %d %s; want %s (%v)", recorder.Code, recorder.Body, want, err)
	}
}

func TestDirectionTreeEventOnlyWhenTheTreeChanged(t *testing.T) {
	e := treeEnv(t)
	e.s.dtree.after = e.clock.After
	ctx := context.Background()
	e.s.directionTreeSync(ctx)
	first := e.directionsEvents()
	if first != 1 {
		t.Fatalf("the first build tells the apps: %d", first)
	}
	e.s.directionTreeSync(ctx)
	e.s.directionTreeSoon()
	e.clock.advance(directionTreeSettle)
	if n := e.directionsEvents(); n != first {
		t.Fatalf("nothing changed, told again: %d", n)
	}

	id := e.task("A's task", supervisedBy("conv_lead_a"))
	e.s.directionTreeSoon()
	if n := e.directionsEvents(); n != first {
		t.Fatalf("told inside the second: %d", n)
	}
	e.clock.advance(directionTreeSettle)
	if n := e.directionsEvents(); n != first+1 {
		t.Fatalf("a change: %d", n)
	}

	e.title("conv_lead_a", "1110 | 功能 | Android parity v2")
	e.s.directionTreeSoon()
	e.s.directionTreeSync(ctx)
	if n := e.directionsEvents(); n != first+2 {
		t.Fatalf("a renamed direction: %d", n)
	}

	e.s.todos.mu.Lock()
	e.s.todos.todos[id].Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-1"}}
	e.s.todos.activeBySession[[2]string{"mac", "s-1"}] = id
	e.s.todos.mu.Unlock()
	e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-1", State: proto.StateWorking})
	e.s.directionTreeSessions(DeviceSessions{MachineID: "mac"})
	e.s.directionTreeSync(ctx)
	e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-1", State: proto.StateNeedsYou})
	e.s.directionTreeSessions(DeviceSessions{MachineID: "mac"})
	e.s.directionTreeSync(ctx)
	if n := e.directionsEvents(); n != first+4 {
		t.Fatalf("an agent's state: %d", n)
	}
	e.s.directionTreeSync(ctx)
	if n := e.directionsEvents(); n != first+4 {
		t.Fatalf("the same again: %d", n)
	}
}

func TestDirectionTreeCountsAddUpToTheOpenCount(t *testing.T) {
	e := treeEnv(t)
	setTodosV2Enabled(t, e.s, false)
	now := time.Now().UTC()
	long := time.Now().Add(-72 * time.Hour)
	old := time.Now().Add(-30 * time.Hour)
	e.f.setSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-ask", State: proto.StateNeedsYou},
		proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking},
		proto.Session{MachineID: "mac", SessionID: "s-idle", State: proto.StateIdle, UpdatedAt: old, StateSince: old})
	with := func(sup, sid string) func(*Todo) {
		return func(t *Todo) {
			t.Supervision = &Supervision{Supervisor: sup}
			if sid != "" {
				t.Agents = []TodoAgent{{MachineID: "mac", SessionID: sid}}
			}
		}
	}
	e.task("A asks", with("conv_lead_a", "s-ask"))
	e.task("A runs", with("conv_lead_a", "s-run"))
	e.task("B stuck", func(t *Todo) {
		with("conv_lead_b", "s-idle")(t)
		t.CreatedAt, t.UpdatedAt, t.PRURL = old, old, "https://example.com/pull/2"
	})
	e.task("Main pending", func(t *Todo) {
		with(treeMain, "s-idle")(t)
		t.Supervision.State = reviewPending
	})
	e.task("Quiet", func(t *Todo) { with(treeMain, "s-run")(t); t.Quiet = true })
	e.task("Failed start", func(t *Todo) { t.Origin, t.StartError = treeMain, "no such launcher" })
	concern := e.task("Concern", func(t *Todo) { t.Kind = "concern" })
	ask := e.askTask("A question that expired")
	e.task("Hand-made", nil)
	e.task("Closed", func(t *Todo) { with("conv_lead_a", "")(t); t.DoneAt = &now })
	e.task("Shelved", func(t *Todo) { t.Origin, t.CreatedAt, t.UpdatedAt = treeMain, long, long })

	var list todosList
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/todos", "").Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	open := list.Counts.Open
	sum := 0
	for _, d := range e.tree().Directions {
		c := d.Counts
		sum += c.Working + c.NeedsYou + c.Stuck + c.Review + c.Planned
		if n := c.Working + c.NeedsYou + c.Stuck + c.Review + c.Planned; n != len(d.Tasks) {
			t.Fatalf("%s: counts %+v for %d tasks", d.ID, c, len(d.Tasks))
		}
	}
	if sum != open || open != 10 {
		t.Fatalf("the tree counts %d, the To-dos page %d open", sum, open)
	}
	ds := e.tree().Directions
	if sec := taskIDs(ds[len(ds)-1]); !slices.Contains(sec, ask) || !slices.Contains(sec, concern) {
		t.Fatalf("the secretary's tasks: %v, want the ask to-do %s and the concern %s", sec, ask, concern)
	}
}

func TestDirectionTreeOrdersTasksByActivityThenID(t *testing.T) {
	e := treeEnv(t)
	at := func(when time.Time) func(*Todo) {
		return func(t *Todo) { supervisedBy("conv_lead_a")(t); t.CreatedAt, t.UpdatedAt = when, when }
	}
	base := time.Now().Add(-2 * time.Hour).UTC()
	older := e.task("Older", at(base))
	newer := e.task("Newer", at(base.Add(time.Hour)))
	tie1 := e.task("Tie one", at(base.Add(30*time.Minute)))
	tie2 := e.task("Tie two", at(base.Add(30*time.Minute)))
	ties := sortedIDs(tie1, tie2)
	want := []string{newer, ties[0], ties[1], older}
	for range 5 { // the same every build
		if got := taskIDs(e.tree().Directions[0]); !slices.Equal(got, want) {
			t.Fatalf("order: %v, want %v", got, want)
		}
	}
}

func TestDirectionTreeWorkerLoopIsTheSameEveryBuild(t *testing.T) {
	e := treeEnv(t)
	var a, b string
	a = e.task("Loop A", nil)
	b = e.task("Loop B", nil)
	in := e.task("Into the loop", nil)
	set := func(id, sup, sid, via string) {
		e.s.todos.mu.Lock()
		t := e.s.todos.todos[id]
		t.DirectionID = sup
		t.Supervision = &Supervision{Supervisor: sup}
		t.Agents = []TodoAgent{{MachineID: "mac", SessionID: sid, Source: sourceLeader},
			{MachineID: "mac", SessionID: sid + "-w", Source: sourceWorker, Via: via}}
		e.s.todos.mu.Unlock()
	}
	set(a, leaderRef("mac", "s-b"), "s-a", b)
	set(b, leaderRef("mac", "s-a"), "s-b", a)
	set(in, leaderRef("mac", "s-a"), "s-in", a)
	var first []byte
	for i := range 20 {
		raw, _ := json.Marshal(e.tree())
		if i == 0 {
			first = raw
			sec := e.tree().Directions[2]
			if got, want := sortedIDs(taskIDs(sec)...), sortedIDs(a, b); !slices.Equal(got, want) {
				t.Fatalf("the loop listed on its own, the one into it nested: %v, want %v", got, want)
			}
			continue
		}
		if string(raw) != string(first) {
			t.Fatalf("build %d differs:\n%s\n%s", i, raw, first)
		}
	}
}

func TestDirectionTreeToldWhenADirectionIsRenamed(t *testing.T) {
	ctx := context.Background()
	te := newTodoEnv(t, &memStore{})
	if err := te.s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	e := &todoEventEnv{todoEnv: te, clock: clock}
	e.s.directions.after, e.s.dtree.after = clock.After, clock.After
	setSettings(t, e.s, func(v *Settings) { v.Main = treeMain })
	e.title("conv_lead_a", "1110 | 功能 | Android parity")
	e.leaders("conv_lead_a")
	e.s.directionsSync(ctx)
	clock.advance(time.Minute) // whatever the setup scheduled
	e.s.directionTreeSync(ctx)
	first := e.directionsEvents()

	if err := e.s.setDirectionName(ctx, "conv_lead_a", "基建", directionByUser); err != nil {
		t.Fatal(err)
	}
	clock.advance(directionsSettle + directionTreeSettle)
	if n := e.directionsEvents(); n != first+1 {
		t.Fatalf("renamed: told %d times, want once", n-first)
	}
	if d := e.tree().Directions[0]; d.Name != "基建" {
		t.Fatalf("name: %+v", d)
	}
}

func TestDirectionTreeSessionsChangedSchedulesABuild(t *testing.T) {
	e := treeEnv(t)
	e.s.dtree.after = e.clock.After
	e.clock.advance(time.Minute)
	ctx := context.Background()
	id := e.task("A's task", supervisedBy("conv_lead_a"))
	e.s.todos.mu.Lock()
	e.s.todos.todos[id].Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-1"}}
	e.s.todos.activeBySession[[2]string{"mac", "s-1"}] = id
	e.s.todos.mu.Unlock()
	e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-1", State: proto.StateWorking})
	e.s.directionTreeSync(ctx)
	first := e.directionsEvents()

	armed := func() bool {
		e.s.dtree.mu.Lock()
		defer e.s.dtree.mu.Unlock()
		return e.s.dtree.armed
	}
	e.s.SessionsChanged(ctx, DeviceSessions{MachineID: "other"})
	if armed() {
		t.Fatal("a machine with no task's Agent scheduled a build")
	}
	e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-1", State: proto.StateNeedsYou})
	e.s.SessionsChanged(ctx, DeviceSessions{MachineID: "mac", Sessions: []proto.Session{{MachineID: "mac", SessionID: "s-1",
		State: proto.StateNeedsYou}}})
	if !armed() {
		t.Fatal("no build scheduled")
	}
	e.clock.advance(directionTreeSettle)
	if n := e.directionsEvents(); n != first+1 {
		t.Fatalf("an agent's state through SessionsChanged: told %d times", n-first)
	}
}

func TestDirectionTreeUnifiesNeedsYouWithProjectionAndSeparatesUserCheck(t *testing.T) {
	e := treeEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-15 * time.Minute)

	e.f.setSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-idle", Title: "Done run", Status: proto.StatusIdle, State: proto.StateIdle, StateSince: recent, UpdatedAt: recent},
		proto.Session{MachineID: "mac", SessionID: "s-503-sup", Title: "Supervised 503", Status: proto.StatusIdle, State: proto.StateIdle, StateSince: recent, UpdatedAt: recent, TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient},
		proto.Session{MachineID: "mac", SessionID: "s-503-own", Title: "Unsupervised 503", Status: proto.StatusIdle, State: proto.StateIdle, StateSince: recent, UpdatedAt: recent, TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient},
		proto.Session{MachineID: "mac", SessionID: "s-held", Title: "Supervisor-held card", Status: proto.StatusBlocked, State: proto.StateNeedsYou, StateSince: recent, UpdatedAt: recent, PendingInteractions: 1},
		proto.Session{MachineID: "mac", SessionID: "s-owner-ask", Title: "Direct owner card", Status: proto.StatusBlocked, State: proto.StateNeedsYou, StateSince: recent, UpdatedAt: recent, PendingInteractions: 1},
	)
	e.s.fleet.mu.Lock()
	if e.s.fleet.interactions == nil {
		e.s.fleet.interactions = map[string]*pending{}
	}
	e.s.fleet.interactions["ix_tree_held"] = &pending{ix: proto.Interaction{
		ID: "ix_tree_held", MachineID: "mac", SessionID: "s-held",
		Kind: proto.IxPermission, ToolName: "Bash", Delegating: true,
		CreatedAt: recent, ExpiresAt: now.Add(time.Hour),
	}}
	e.s.fleet.interactions["ix_tree_owner"] = &pending{ix: proto.Interaction{
		ID: "ix_tree_owner", MachineID: "mac", SessionID: "s-owner-ask",
		Kind: proto.IxQuestion, ToolName: "AskUserQuestion", Delegating: false,
		CreatedAt: recent, ExpiresAt: now.Add(time.Hour),
	}}
	e.s.fleet.mu.Unlock()

	var userCheckIDs []string
	for i := range 6 {
		id := e.task("Read-only verification "+string(rune('A'+i)), func(td *Todo) {
			td.DirectionID = "conv_lead_a"
			td.Supervision = &Supervision{
				Supervisor: "conv_lead_a",
				State:      reviewUserCheck,
				UpdatedAt:  recent,
				Reviews:    []TaskReview{{At: recent, Verdict: reviewAccepted, UserCheck: true}},
			}
			td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-idle", Title: "Done run"}}
		})
		userCheckIDs = append(userCheckIDs, id)
	}
	sup503ID := e.task("Supervised 503 task", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-503-sup", Title: "Supervised 503"}}
	})
	// One supervisor-held delegating card (C-class): held by supervisor.
	heldID := e.task("Supervisor-held task", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-held", Title: "Supervisor-held card"}}
	})
	// Two genuine A-class tasks under lead A: one needs_user decision, one direct owner card.
	decideID := e.task("Owner decision task", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{
			Supervisor: "conv_lead_a",
			State:      reviewNeedsUser,
			UpdatedAt:  recent,
			Reviews:    []TaskReview{{At: recent, Verdict: reviewNeedsUser, Reason: "Choose rollout"}},
		}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-idle", Title: "Done run"}}
	})
	directCardID := e.task("Direct owner ask task", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-owner-ask", Title: "Direct owner card"}}
	})
	// One unsupervised 503 interrupted task (in secretary group): must STILL alert owner in Needs you.
	unsup503ID := e.task("Personal terminal 503 task", func(td *Todo) {
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-503-own", Title: "Unsupervised 503"}}
	})

	tr := e.s.directionTree(ctx, now)
	leadA := tr.Directions[0]
	sec := tr.Directions[2]

	stateOf := func(d treeDirection) map[string]string {
		m := map[string]string{}
		for _, tk := range d.Tasks {
			m[tk.ID] = tk.State
		}
		return m
	}
	stA := stateOf(leadA)
	for _, id := range userCheckIDs {
		if stA[id] != treeReview {
			t.Errorf("user_check task %s state = %q, want %q", id, stA[id], treeReview)
		}
	}
	if stA[sup503ID] != treeWorking {
		t.Errorf("supervised 503 task state = %q, want %q", stA[sup503ID], treeWorking)
	}
	if stA[heldID] != treeWorking {
		t.Errorf("supervisor-held card task state = %q, want %q", stA[heldID], treeWorking)
	}
	if stA[decideID] != treeNeedsYou {
		t.Errorf("needs_user decision task state = %q, want %q", stA[decideID], treeNeedsYou)
	}
	if stA[directCardID] != treeNeedsYou {
		t.Errorf("direct owner ask task state = %q, want %q", stA[directCardID], treeNeedsYou)
	}
	if stSec := stateOf(sec); stSec[unsup503ID] != treeNeedsYou {
		t.Errorf("unsupervised 503 task state = %q, want %q", stSec[unsup503ID], treeNeedsYou)
	}

	if leadA.Counts.NeedsYou != 2 || leadA.Counts.UserCheck != 6 || leadA.Counts.Review != 6 || leadA.Counts.Working != 2 {
		t.Fatalf("leadA counts = %+v, want NeedsYou=2 UserCheck=6 Review=6 Working=2", leadA.Counts)
	}
	if got := leadA.Counts.Working + leadA.Counts.NeedsYou + leadA.Counts.Stuck + leadA.Counts.Review + leadA.Counts.Planned; got != len(leadA.Tasks) {
		t.Fatalf("leadA 5-state sum = %d, len(tasks) = %d", got, len(leadA.Tasks))
	}
	if sec.Counts.NeedsYou != 1 || sec.Counts.UserCheck != 0 {
		t.Fatalf("sec counts = %+v, want NeedsYou=1 UserCheck=0", sec.Counts)
	}

	// Cross-surface invariant: direction tree NeedsYou total equals projection Counts.NeedsYou.
	listed := e.s.treeTodos()
	projCounts := e.s.todoProjectionOf(ctx, listed, now).counts()
	treeNeedsTotal := 0
	for _, d := range tr.Directions {
		treeNeedsTotal += d.Counts.NeedsYou
	}
	if treeNeedsTotal != projCounts.NeedsYou {
		t.Fatalf("tree total NeedsYou = %d, projection Counts.NeedsYou = %d (must match)", treeNeedsTotal, projCounts.NeedsYou)
	}
}

func TestDirectionTreeDoesNotDoubleCountCarriedPartOfStepInNeedsYou(t *testing.T) {
	e := treeEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-5 * time.Minute)

	e.f.setSessions("mac", proto.Session{
		MachineID: "mac", SessionID: "s-step-ask", Title: "Step asking", Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, UpdatedAt: recent, StateSince: recent,
	})
	e.s.fleet.mu.Lock()
	if e.s.fleet.interactions == nil {
		e.s.fleet.interactions = map[string]*pending{}
	}
	e.s.fleet.interactions["ix_step_q"] = &pending{ix: proto.Interaction{
		ID: "ix_step_q", MachineID: "mac", SessionID: "s-step-ask", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
		CreatedAt: recent, ExpiresAt: now.Add(time.Hour),
	}}
	e.s.fleet.mu.Unlock()

	parentID := e.task("Parent task", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
	})
	e.task("Child step asking owner", func(td *Todo) {
		td.PartOf = parentID
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-step-ask", Title: "Step asking"}}
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
	})

	tr := e.s.directionTree(ctx, now)
	leadA := tr.Directions[0]
	if leadA.Counts.NeedsYou != 1 {
		t.Fatalf("leadA counts.NeedsYou = %d, want 1 (parent carries PartOf step without double-counting)", leadA.Counts.NeedsYou)
	}
	projCounts := e.s.todoProjectionOf(ctx, e.s.treeTodos(), now).counts()
	if leadA.Counts.NeedsYou != projCounts.NeedsYou {
		t.Fatalf("leadA NeedsYou = %d, projection Counts.NeedsYou = %d (must match)", leadA.Counts.NeedsYou, projCounts.NeedsYou)
	}
}

func TestDirectionTreeSupervisorHeldDirectAndFoldedSubagentCards(t *testing.T) {
	e := treeEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-10 * time.Minute)
	older := now.Add(-20 * time.Minute)

	e.f.setSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-alpha-direct", Title: "Alpha direct", Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: recent, UpdatedAt: recent},
		proto.Session{MachineID: "mac", SessionID: "s-alpha-parent", Title: "Alpha parent", Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: recent, UpdatedAt: recent},
		proto.Session{MachineID: "mac", SessionID: "s-alpha-sub", Title: "Alpha subagent", Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: recent, UpdatedAt: recent},
		proto.Session{MachineID: "mac", SessionID: "s-alpha-idle", Title: "Alpha idle", Status: proto.StatusIdle, State: proto.StateIdle, StateSince: recent, UpdatedAt: recent},
		proto.Session{MachineID: "mac", SessionID: "s-beta-mixed", Title: "Beta mixed", Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 2, StateSince: recent, UpdatedAt: recent},
	)

	// Fold s-alpha-sub under s-alpha-parent as fleet_fold does on the hub.
	e.s.fleet.foldMu.Lock()
	if e.s.fleet.folds == nil {
		e.s.fleet.folds = map[string]fleetinventory.Fold{}
	}
	e.s.fleet.folds["mac"] = fleetinventory.FoldSessions([]proto.Session{
		{SessionID: "s-alpha-parent"}, {SessionID: "s-alpha-sub", ParentSessionID: "s-alpha-parent"},
	}, nil)
	e.s.fleet.foldMu.Unlock()

	e.s.fleet.mu.Lock()
	if e.s.fleet.interactions == nil {
		e.s.fleet.interactions = map[string]*pending{}
	}
	e.s.fleet.interactions["ix-alpha-direct-ro"] = &pending{ix: proto.Interaction{
		ID: "ix-alpha-direct-ro", MachineID: "mac", SessionID: "s-alpha-direct",
		Kind: proto.IxPermission, ToolName: "Read", Delegating: true,
		CreatedAt: recent, ExpiresAt: now.Add(time.Hour),
	}}
	e.s.fleet.interactions["ix-alpha-sub-ro"] = &pending{ix: proto.Interaction{
		ID: "ix-alpha-sub-ro", MachineID: "mac", SessionID: "s-alpha-sub",
		Kind: proto.IxPermission, ToolName: "Read", Delegating: true,
		CreatedAt: recent, ExpiresAt: now.Add(time.Hour),
	}}
	// Claimed card must be ignored by pendingOf and heldOnlySessions.
	e.s.fleet.interactions["ix-alpha-claimed"] = &pending{claimed: true, ix: proto.Interaction{
		ID: "ix-alpha-claimed", MachineID: "mac", SessionID: "s-alpha-direct",
		Kind: proto.IxPermission, ToolName: "Bash", Delegating: false,
		CreatedAt: older, ExpiresAt: now.Add(time.Hour),
	}}
	// Beta mixed run: older held card + newer escalated owner card -> must surface as needs_you.
	e.s.fleet.interactions["ix-beta-held-old"] = &pending{ix: proto.Interaction{
		ID: "ix-beta-held-old", MachineID: "mac", SessionID: "s-beta-mixed",
		Kind: proto.IxPermission, ToolName: "Read", Delegating: true,
		CreatedAt: older, ExpiresAt: now.Add(time.Hour),
	}}
	e.s.fleet.interactions["ix-beta-escalated"] = &pending{ix: proto.Interaction{
		ID: "ix-beta-escalated", MachineID: "mac", SessionID: "s-beta-mixed",
		Kind: proto.IxPermission, ToolName: "Bash", Delegating: false,
		CreatedAt: recent, ExpiresAt: now.Add(time.Hour),
	}}
	e.s.fleet.mu.Unlock()

	directHeldID := e.task("dir-alpha direct held permission", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-alpha-direct", Title: "Alpha direct"}}
	})
	foldedHeldID := e.task("dir-alpha folded subagent held permission", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-alpha-parent", Title: "Alpha parent"}}
	})
	failedStartID := e.task("dir-alpha supervised failed start", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
		td.DoneAt = &recent
		td.StartError = "Worker failed to boot"
	})
	userCheckID := e.task("dir-alpha user check", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{
			Supervisor: "conv_lead_a",
			State:      reviewUserCheck,
			UpdatedAt:  recent,
			Reviews:    []TaskReview{{At: recent, Verdict: reviewAccepted, UserCheck: true}},
		}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-alpha-idle", Title: "Alpha idle"}}
	})
	genuineDecideID := e.task("dir-alpha owner decision", func(td *Todo) {
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{
			Supervisor: "conv_lead_a",
			State:      reviewNeedsUser,
			UpdatedAt:  recent,
			Reviews:    []TaskReview{{At: recent, Verdict: reviewNeedsUser, Reason: "Confirm release channel"}},
		}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-alpha-idle", Title: "Alpha idle"}}
	})
	mixedBetaID := e.task("dir-beta mixed cards", func(td *Todo) {
		td.DirectionID = "conv_lead_b"
		td.Supervision = &Supervision{Supervisor: "conv_lead_b", UpdatedAt: recent}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-beta-mixed", Title: "Beta mixed"}}
	})

	tr := e.s.directionTree(ctx, now)
	dirAlpha := tr.Directions[0]
	dirBeta := tr.Directions[1]

	taskMap := func(d treeDirection) map[string]treeTask {
		m := map[string]treeTask{}
		for _, tk := range d.Tasks {
			m[tk.ID] = tk
		}
		return m
	}
	alphaTasks := taskMap(dirAlpha)
	betaTasks := taskMap(dirBeta)

	if alphaTasks[directHeldID].State != treeWorking {
		t.Errorf("direct held task state = %q, want %q", alphaTasks[directHeldID].State, treeWorking)
	}
	if got := alphaTasks[directHeldID].Agents[0].State; got != proto.StateWorking {
		t.Errorf("direct held agent state = %q, want %q", got, proto.StateWorking)
	}
	if alphaTasks[foldedHeldID].State != treeWorking {
		t.Errorf("folded held task state = %q, want %q", alphaTasks[foldedHeldID].State, treeWorking)
	}
	if got := alphaTasks[foldedHeldID].Agents[0].State; got != proto.StateWorking {
		t.Errorf("folded held parent agent state = %q, want %q", got, proto.StateWorking)
	}
	if alphaTasks[failedStartID].State != treeWorking {
		t.Errorf("supervised failed start state = %q, want %q", alphaTasks[failedStartID].State, treeWorking)
	}
	// An open personal verification is the optional "to verify" layer (#15638/#15680): calm review and
	// counts.user_check, kept out of red Needs you on every surface, including the authoritative projection.
	if alphaTasks[userCheckID].State != treeReview {
		t.Errorf("user_check task state = %q, want %q", alphaTasks[userCheckID].State, treeReview)
	}
	if dirAlpha.Counts.UserCheck != 1 {
		t.Errorf("dir-alpha counts = %+v, want UserCheck=1 for the personal verification", dirAlpha.Counts)
	}
	if alphaTasks[genuineDecideID].State != treeNeedsYou {
		t.Errorf("owner decision task state = %q, want %q", alphaTasks[genuineDecideID].State, treeNeedsYou)
	}
	if !dirAlpha.Running {
		t.Errorf("dir-alpha Running = false, want true while supervisor handles held agent cards")
	}
	if dirAlpha.Counts.NeedsYou != 1 {
		t.Fatalf("dir-alpha counts = %+v, want NeedsYou=1 (the owner decision; the personal verification is calm user_check)", dirAlpha.Counts)
	}
	if got := dirAlpha.Counts.Working + dirAlpha.Counts.NeedsYou + dirAlpha.Counts.Stuck + dirAlpha.Counts.Review + dirAlpha.Counts.Planned; got != len(dirAlpha.Tasks) {
		t.Fatalf("dir-alpha 5-state sum = %d, len(tasks) = %d", got, len(dirAlpha.Tasks))
	}
	if betaTasks[mixedBetaID].State != treeNeedsYou || dirBeta.Counts.NeedsYou != 1 {
		t.Fatalf("dir-beta mixed task = %+v counts = %+v, want needs_you=1", betaTasks[mixedBetaID], dirBeta.Counts)
	}
	if got := betaTasks[mixedBetaID].Agents[0].State; got != proto.StateNeedsYou {
		t.Errorf("mixed agent state = %q, want %q", got, proto.StateNeedsYou)
	}

	// Cross-surface agreement: sum of direction tree NeedsYou == projection Counts.NeedsYou.
	projCounts := e.s.todoProjectionOf(ctx, e.s.treeTodos(), now).counts()
	treeNeeds := 0
	for _, d := range tr.Directions {
		treeNeeds += d.Counts.NeedsYou
	}
	if treeNeeds != projCounts.NeedsYou || treeNeeds != 2 {
		t.Fatalf("before escalation: treeNeeds=%d projCounts.NeedsYou=%d, want both 2", treeNeeds, projCounts.NeedsYou)
	}

	// Escalate the folded sub-agent's card to the user: counts must move to 2 in dir-alpha and 3 overall.
	e.s.fleet.mu.Lock()
	e.s.fleet.interactions["ix-alpha-sub-ro"].ix.Delegating = false
	e.s.fleet.mu.Unlock()

	trAfter := e.s.directionTree(ctx, now)
	dirAlphaAfter := trAfter.Directions[0]
	alphaAfter := taskMap(dirAlphaAfter)
	if alphaAfter[foldedHeldID].State != treeNeedsYou || alphaAfter[foldedHeldID].Agents[0].State != proto.StateNeedsYou {
		t.Fatalf("after escalation: folded task=%+v, want task/agent needs_you", alphaAfter[foldedHeldID])
	}
	if dirAlphaAfter.Counts.NeedsYou != 2 {
		t.Fatalf("after escalation: dir-alpha counts=%+v, want NeedsYou=2", dirAlphaAfter.Counts)
	}
	projAfter := e.s.todoProjectionOf(ctx, e.s.treeTodos(), now).counts()
	treeNeedsAfter := 0
	for _, d := range trAfter.Directions {
		treeNeedsAfter += d.Counts.NeedsYou
	}
	if treeNeedsAfter != projAfter.NeedsYou || treeNeedsAfter != 3 {
		t.Fatalf("after escalation: treeNeeds=%d projCounts.NeedsYou=%d, want both 3", treeNeedsAfter, projAfter.NeedsYou)
	}
}

func TestCardStateChangedRefreshesTodoViewsAndDirectionTree(t *testing.T) {
	e := treeEnv(t)
	e.s.dtree.after = e.clock.After
	e.s.tview.after = e.clock.After
	e.clock.advance(time.Minute)
	ctx := context.Background()

	id := e.task("dir-alpha card refresh", supervisedBy("conv_lead_a"))
	e.s.todos.mu.Lock()
	e.s.todos.todos[id].Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-parent"}}
	e.s.todos.activeBySession[[2]string{"mac", "s-parent"}] = id
	e.s.todos.mu.Unlock()

	e.s.fleet.foldMu.Lock()
	if e.s.fleet.folds == nil {
		e.s.fleet.folds = map[string]fleetinventory.Fold{}
	}
	child := proto.Session{SessionID: "s-child", ParentSessionID: "s-parent"}
	child.SetParentMachineID("mac")
	e.s.fleet.folds["worker-box"] = fleetinventory.FoldFleet(map[string][]proto.Session{
		"mac": {{SessionID: "s-parent"}}, "worker-box": {child},
	}, nil)["worker-box"]
	e.s.fleet.foldMu.Unlock()

	e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-parent", State: proto.StateNeedsYou, PendingInteractions: 1})
	e.s.directionTreeSync(ctx)

	resetFlags := func() {
		e.s.dtree.mu.Lock()
		e.s.dtree.armed = false
		e.s.dtree.mu.Unlock()
		e.s.tview.mu.Lock()
		e.s.tview.armed = false
		e.s.tview.machines = nil
		e.s.tview.mu.Unlock()
	}
	checkArmed := func(label string, want bool) {
		e.s.dtree.mu.Lock()
		treeArmed := e.s.dtree.armed
		e.s.dtree.mu.Unlock()
		e.s.tview.mu.Lock()
		runQueued := e.s.tview.machines["mac"]
		e.s.tview.mu.Unlock()
		if treeArmed != want || runQueued != want {
			t.Fatalf("%s: treeArmed=%v runQueued=%v, want %v", label, treeArmed, runQueued, want)
		}
	}

	// Unrelated machine does not schedule refreshes.
	resetFlags()
	e.s.cardStateChanged(proto.Interaction{ID: "ix-other", MachineID: "other", SessionID: "s-x", Delegating: true})
	checkArmed("unrelated machine", false)

	// Cross-machine folded child card routing triggers parent machine todoRunsChanged and directionTreeSoon.
	resetFlags()
	e.s.cardStateChanged(proto.Interaction{ID: "ix-child", MachineID: "worker-box", SessionID: "s-child", Delegating: true})
	checkArmed("cross-machine folded child", true)

	// Direct show / tellApps / finished trigger both even without session byte changes.
	ix := proto.Interaction{ID: "ix-direct", MachineID: "mac", SessionID: "s-parent", Kind: proto.IxPermission, ToolName: "Read", Delegating: true}
	resetFlags()
	e.s.show(ix)
	checkArmed("show(delegating)", true)

	resetFlags()
	ix.Delegating = false
	e.s.tellApps(ix)
	checkArmed("tellApps(escalated)", true)

	resetFlags()
	e.s.finished(&pending{ix: ix})
	checkArmed("finished(resolved)", true)
}

func TestDirectionTreeEffectiveDirectionsTodosV2(t *testing.T) {
	e := treeEnv(t)
	now := time.Now().UTC()

	// New to-dos store even an unassigned direction. These fixtures predate that ownership, so they still exercise
	// the legacy supervisor, origin, ancestor and unanimous-subtree inference rules.

	// 1. Undirected umbrella parent with unanimous children under conv_lead_a (plus an undirected sibling).
	legacyTask := func(title string, edit func(*Todo)) string {
		return e.task(title, func(td *Todo) {
			td.directionStored = false
			if edit != nil {
				edit(td)
			}
		})
	}
	umbrellaA := legacyTask("Umbrella goal A", nil)
	umbrellaAChild1 := e.task("Umbrella A child 1", func(td *Todo) { td.PartOf, td.DirectionID = umbrellaA, "conv_lead_a" })
	umbrellaAChild2 := legacyTask("Umbrella A child 2 (undirected sibling)", func(td *Todo) { td.PartOf = umbrellaA })

	// 2. Directed parent with undirected child (part_of ancestor inheritance).
	directedParentB := e.task("Directed parent B", func(td *Todo) { td.DirectionID = "conv_lead_b" })
	inheritedChildB := legacyTask("Undirected child of B", func(td *Todo) { td.PartOf = directedParentB })

	// 3. Undirected umbrella parent with conflicting children (conv_lead_a vs conv_lead_b) -> stays in secretary.
	conflictUmbrella := legacyTask("Conflicting umbrella", nil)
	conflictChildA := legacyTask("Conflict child A", func(td *Todo) { td.PartOf, td.Supervision = conflictUmbrella, &Supervision{Supervisor: "conv_lead_a"} })
	conflictChildB := legacyTask("Conflict child B", func(td *Todo) { td.PartOf, td.Supervision = conflictUmbrella, &Supervision{Supervisor: "conv_lead_b"} })

	// 4. Explicit direction_id pointing to an ended/unknown (non-leader) direction stays in secretary even when
	// supervisor, origin, and children belong to current leader conv_lead_a.
	endedExplicit := e.task("Explicit ended direction", func(td *Todo) {
		td.DirectionID, td.Origin = "conv_lead_ended", "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a"}
	})
	endedExplicitChild := legacyTask("Child of ended explicit", func(td *Todo) { td.PartOf, td.Supervision = endedExplicit, &Supervision{Supervisor: "conv_lead_a"} })

	// 5. Worker task under a closed task-leader agent keeps existing taskOwner behavior (resolving to conv_lead_b),
	// and an undirected umbrella parent above that orphan worker inherits conv_lead_b.
	closedLead := e.task("Closed leader task", func(td *Todo) {
		td.Supervision, td.DoneAt = &Supervision{Supervisor: "conv_lead_b"}, &now
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-lead-old", Source: sourceLeader}}
	})
	workerUmbrella := legacyTask("Umbrella above orphan worker", nil)
	orphanWorker := legacyTask("Orphan worker of closed leader", func(td *Todo) {
		td.PartOf, td.Supervision = workerUmbrella, &Supervision{Supervisor: leaderRef("mac", "s-lead-old")}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-w2", Source: sourceWorker, Via: closedLead}}
	})

	// 6. Cycle in part_of stays safe and lands in secretary.
	cycleA := legacyTask("Cycle A", nil)
	cycleB := legacyTask("Cycle B", func(td *Todo) { td.PartOf = cycleA })
	e.s.todos.mu.Lock()
	e.s.todos.todos[cycleA].PartOf = cycleB
	e.s.todos.mu.Unlock()

	byID := func(tr directionTree) map[string]string {
		out := map[string]string{}
		for _, d := range tr.Directions {
			if d.Secretary {
				d.ID = "secretary"
			}
			for _, tk := range d.Tasks {
				out[tk.ID] = d.ID
			}
		}
		return out
	}

	v2 := byID(e.tree())
	wantV2 := map[string]string{
		umbrellaA:          "conv_lead_a",
		umbrellaAChild1:    "conv_lead_a",
		umbrellaAChild2:    "conv_lead_a",
		directedParentB:    "conv_lead_b",
		inheritedChildB:    "conv_lead_b",
		conflictUmbrella:   "secretary",
		conflictChildA:     "conv_lead_a",
		conflictChildB:     "conv_lead_b",
		endedExplicit:      "secretary",
		endedExplicitChild: "conv_lead_a",
		workerUmbrella:     "conv_lead_b",
		orphanWorker:       "conv_lead_b",
		cycleA:             "secretary",
		cycleB:             "secretary",
	}
	for id, want := range wantV2 {
		if got := v2[id]; got != want {
			t.Errorf("todos_v2=true task %s (%s): group = %q, want %q", id, e.s.todos.todos[id].Title, got, want)
		}
	}

	boardResp := doTodoHTTP(e.s, http.MethodGet, "/api/v1/todos", "")
	var list todosList
	if boardResp.Code != http.StatusOK || json.Unmarshal(boardResp.Body.Bytes(), &list) != nil || list.Board == nil {
		t.Fatalf("GET /api/v1/todos: %d %s", boardResp.Code, boardResp.Body.String())
	}
	for _, row := range list.Todos {
		if row.ID == orphanWorker || row.ID == workerUmbrella {
			if row.EffectiveDirectionID != v2[row.ID] {
				t.Errorf("board row %s has direction %q, tree has %q", row.ID, row.EffectiveDirectionID, v2[row.ID])
			}
		}
	}
	cold := now.Add(-31 * 24 * time.Hour)
	e.s.todos.mu.Lock()
	e.s.todos.todos[umbrellaAChild1].DoneAt = &cold
	e.s.todos.mu.Unlock()
	hot := byID(e.s.directionTree(todolist.WithCutoff(context.Background(), todolist.Cutoff(now)), now))
	if hot[umbrellaA] != "conv_lead_a" || hot[umbrellaAChild2] != "conv_lead_a" {
		t.Fatalf("hot-window owners = %v; want the umbrella and sibling under conv_lead_a", hot)
	}
}

func TestDirectionTreeWaitingAndParkedTasks(t *testing.T) {
	e := treeEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-15 * time.Minute)
	future := now.Add(2 * time.Hour)
	past := now.Add(-30 * time.Minute)
	e.f.setSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-idle", State: proto.StateIdle, UpdatedAt: recent, StateSince: recent},
		proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking, UpdatedAt: recent, StateSince: recent})

	makeTask := func(title, lead, sid string, extra func(*Todo)) string {
		return e.task(title, func(td *Todo) {
			td.DirectionID = lead
			td.Supervision = &Supervision{Supervisor: lead, UpdatedAt: recent}
			if sid != "" {
				td.Agents = []TodoAgent{{MachineID: "mac", SessionID: sid, Title: sid, LinkedAt: recent}}
			}
			if extra != nil {
				extra(td)
			}
		})
	}

	// Direction A: parked/externally waiting tasks only — counts.working must stay 0 and running must stay false.
	parkedPR := makeTask("Parked on PR merge review", "conv_lead_a", "s-idle", func(td *Todo) {
		td.Supervision.State = reviewParked
		td.Supervision.Reviews = []TaskReview{{
			At:        recent,
			Verdict:   reviewParked,
			Reason:    "Waiting for upstream PR review and merge",
			Until:     future,
			WaitingOn: parkExternalEvent,
			Evidence: &ParkEvidence{
				Kind:   "merge_review",
				Target: "PR #31233",
				URL:    "https://github.com/example/app/pull/31233",
				Wake:   "PR merged",
			},
		}}
		td.Supervision.Parked = td.Supervision.parked()
	})
	parkedExternal := makeTask("Parked on external event", "conv_lead_a", "s-idle", func(td *Todo) {
		td.Supervision.State = reviewParked
		td.Supervision.Reviews = []TaskReview{{
			At:        recent,
			Verdict:   reviewParked,
			Reason:    "Waiting on CI rollout",
			Until:     future,
			WaitingOn: parkExternalEvent,
		}}
		td.Supervision.Parked = td.Supervision.parked()
	})
	parkedPerson := makeTask("Parked on person reply", "conv_lead_a", "s-idle", func(td *Todo) {
		td.Supervision.State = reviewParked
		td.Supervision.Reviews = []TaskReview{{
			At:        recent,
			Verdict:   reviewParked,
			Reason:    "Waiting on design review reply",
			Until:     future,
			WaitingOn: parkSomeoneElse,
		}}
		td.Supervision.Parked = td.Supervision.parked()
	})
	parkedDate := makeTask("Parked until scheduled date", "conv_lead_a", "s-idle", func(td *Todo) {
		td.Supervision.State = reviewParked
		td.Supervision.Reviews = []TaskReview{{
			At:        recent,
			Verdict:   reviewParked,
			Reason:    "Recheck next release window",
			Until:     future,
			WaitingOn: parkDate,
		}}
		td.Supervision.Parked = td.Supervision.parked()
	})
	runtimeWait := makeTask("Structured phase waiting", "conv_lead_a", "s-idle", func(td *Todo) {
		td.Phase = assistantwire.TaskPhaseWaiting
		td.WaitState = &assistantwire.TaskWaitState{
			WaitingOn: assistantwire.WaitExternal,
			Target:    assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: "https://github.com/example/app/pull/42"},
			Reason:    "Waiting for checks",
			Until:     future,
		}
	})

	// Direction B: parked task whose agent resumed working, plus an owner-wait task.
	resumedParked := makeTask("Parked task with resumed agent", "conv_lead_b", "s-run", func(td *Todo) {
		td.Supervision.State = reviewParked
		td.Supervision.Reviews = []TaskReview{{
			At:        past,
			Verdict:   reviewParked,
			Reason:    "Waiting on PR",
			Until:     future,
			WaitingOn: parkExternalEvent,
			Evidence:  &ParkEvidence{Kind: "merge_review", Target: "PR #77", URL: "https://github.com/example/app/pull/77"},
		}}
		td.Supervision.Parked = td.Supervision.parked()
	})
	ownerWait := makeTask("Owner decision wait", "conv_lead_b", "s-idle", func(td *Todo) {
		td.Supervision.State = reviewNeedsUser
		td.Supervision.Reviews = []TaskReview{{At: recent, Verdict: reviewNeedsUser, Reason: "Choose rollout tier"}}
	})

	tr := e.s.directionTree(context.Background(), now)
	a, b := tr.Directions[0], tr.Directions[1]

	tasksA := map[string]treeTask{}
	for _, tk := range a.Tasks {
		tasksA[tk.ID] = tk
	}
	wantA := map[string]assistantwire.TodoWaitKind{
		parkedPR:       assistantwire.TodoWaitKindMergeReview,
		parkedExternal: assistantwire.TodoWaitKindExternalEvent,
		parkedPerson:   assistantwire.TodoWaitKindPersonReply,
		parkedDate:     assistantwire.TodoWaitKindDate,
		runtimeWait:    assistantwire.TodoWaitKindExternalEvent,
	}
	for id, wantKind := range wantA {
		tk := tasksA[id]
		if tk.State != treeWaiting || tk.WaitKind != wantKind {
			t.Errorf("task %s: got state=%q wait_kind=%q, want state=%q wait_kind=%q", id, tk.State, tk.WaitKind, treeWaiting, wantKind)
		}
	}
	if a.Counts != (treeCounts{Waiting: len(wantA)}) || a.Running {
		t.Fatalf("direction A with only waiting tasks: counts=%+v running=%v, want waiting=%d working=0 running=false", a.Counts, a.Running, len(wantA))
	}

	tasksB := map[string]treeTask{}
	for _, tk := range b.Tasks {
		tasksB[tk.ID] = tk
	}
	if tk := tasksB[resumedParked]; tk.State != treeWorking || tk.WaitKind != "" {
		t.Errorf("resumed parked task: got state=%q wait_kind=%q, want %q/empty", tk.State, tk.WaitKind, treeWorking)
	}
	if tk := tasksB[ownerWait]; tk.State != treeNeedsYou || tk.WaitKind != "" {
		t.Errorf("owner wait task: got state=%q wait_kind=%q, want %q/empty", tk.State, tk.WaitKind, treeNeedsYou)
	}
	if b.Counts != (treeCounts{NeedsYou: 1, Working: 1}) || !b.Running {
		t.Fatalf("direction B: counts=%+v running=%v, want needs_you=1 working=1 running=true", b.Counts, b.Running)
	}
}

func TestDirectionTreeBurstDuringSync(t *testing.T) {
	e := treeEnv(t)
	session := proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking}
	e.f.setSessions("mac", session)
	id := e.task("Task", supervisedBy("conv_lead_a"))
	if err := e.s.linkTodoAgent(t.Context(), id, "mac", session.SessionID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	var scheduled []func()
	e.s.dtree.after = func(d time.Duration, f func()) {
		if d == directionTreeSettle {
			scheduled = append(scheduled, f)
		}
	}
	builds := 0
	directionArmAfterList(e.f, "mac", func() bool {
		builds++
		for range 100 {
			e.s.directionTreeSoon()
		}
		if len(scheduled) != 0 {
			t.Error("a new comparison was scheduled while the old one was running")
		}
		return builds < directionTreeMaxBuilds
	})
	e.s.directionTreeSync(listHooked(t.Context()))
	if builds != directionTreeMaxBuilds || len(scheduled) != 1 {
		t.Fatalf("got %d builds and %d pending comparisons", builds, len(scheduled))
	}
	events := e.directionsEvents()
	scheduled[0]()
	if e.s.dtree.latest.gen != e.s.dtree.gen || e.directionsEvents() != events+1 || len(scheduled) != 1 {
		t.Fatal("pending comparison did not publish the final tree exactly once")
	}
}

func TestDirectionsStopStopsPendingTimer(t *testing.T) {
	e := directionEnv(t, &memStore{})
	e.s.directions.after = nil
	e.s.directionsSoon()
	b := &e.s.directions
	b.mu.Lock()
	if b.timer == nil || !b.armed {
		b.mu.Unlock()
		t.Fatal("directionsSoon did not arm the real-clock timer")
	}
	b.mu.Unlock()
	e.s.directionsStop()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil || b.armed {
		t.Fatalf("after directionsStop: timer=%v armed=%v, want nil/false", b.timer != nil, b.armed)
	}
}

func TestDirectionTreeStopStopsPendingTimer(t *testing.T) {
	e := directionEnv(t, &memStore{})
	e.s.dtree.after = nil
	e.s.directionTreeSoon()
	b := &e.s.dtree
	b.mu.Lock()
	if b.timer == nil || !b.armed {
		b.mu.Unlock()
		t.Fatal("directionTreeSoon did not arm the real-clock timer")
	}
	b.mu.Unlock()
	e.s.directionTreeStop()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil || b.armed {
		t.Fatalf("after directionTreeStop: timer=%v armed=%v, want nil/false", b.timer != nil, b.armed)
	}
}
