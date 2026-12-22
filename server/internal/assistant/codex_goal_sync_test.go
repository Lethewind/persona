package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexgoal"
	"github.com/nwverse/persona/server/internal/assistant/codexgoal/codexgoaltest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codexwake"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type goalSyncDevices struct {
	fakeDevices
	codexgoaltest.Node
	mu       sync.Mutex
	sessions map[string]proto.Session
}

func (d *goalSyncDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, GoalSync: true, Online: true, Reachable: true}, id == "box"
}

func (d *goalSyncDevices) Session(machine, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[session]
	return s, ok
}

func (d *goalSyncDevices) Sessions(string) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Collect(maps.Values(d.sessions)), true
}

func (d *goalSyncDevices) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.Answer(method, raw)
}

func goalSyncTodo(waiting bool) Todo {
	t := Todo{
		ID: "todo-goal-sync", Origin: "conv1",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "thread-1"}},
	}
	if waiting {
		t.Supervision = &Supervision{State: reviewParked, Reviews: []TaskReview{{Verdict: reviewParked, At: time.Now().UTC()}}}
	}
	return t
}

func newGoalSyncService() (*Service, *goalSyncDevices) {
	row := proto.Session{SessionID: "thread-1", Agent: "codex", Goal: &proto.GoalInfo{Status: proto.GoalActive}}
	d := &goalSyncDevices{sessions: map[string]proto.Session{"thread-1": row}}
	s := &Service{devs: d}
	s.logf, s.goalSyncReportFailure = func(string, ...any) {}, func(Todo, SessionRef, string) {}
	return s, d
}

func TestCodexGoalSyncTaskParkAndWake(t *testing.T) {
	s, d := newGoalSyncService()
	ctx := context.Background()
	parked := goalSyncTodo(true)
	s.syncCodexGoalsForTask(ctx, parked)
	s.syncCodexGoalsForTask(ctx, parked) // an unrelated task write in the same park
	calls := d.Calls()
	if len(calls) != 1 || !calls[0].Waiting || calls[0].Generation == "" {
		t.Fatalf("park calls = %+v, want one pause with a generation", calls)
	}
	wake := goalSyncTodo(false)
	s.syncCodexGoalsForTask(ctx, wake)
	s.syncCodexGoalsForTask(ctx, wake)
	calls = d.Calls()
	if len(calls) != 2 || calls[1].Waiting || !strings.HasPrefix(calls[1].Generation, "wake:park:") || !calls[1].WakeCheck {
		t.Fatalf("wake calls = %+v, want one checked resume after the pause", calls)
	}
}

func TestCodexGoalSyncFailureIsNotRetriedForSameGeneration(t *testing.T) {
	s, d := newGoalSyncService()
	d.Fail = true
	task := goalSyncTodo(true)
	for i := 0; i < 3; i++ {
		s.syncCodexGoalsForTask(context.Background(), task)
	}
	if got := len(d.Calls()); got != 1 {
		t.Fatalf("failed park sent %d calls, want 1", got)
	}
	// A new wait generation is a new state and may be attempted once.
	task.Supervision.Reviews[0].At = task.Supervision.Reviews[0].At.Add(time.Hour)
	s.syncCodexGoalsForTask(context.Background(), task)
	if got := len(d.Calls()); got != 2 {
		t.Fatalf("new park generation sent %d total calls, want 2", got)
	}
}

func TestCodexGoalWakeRetriesTransientFailureAndStopsAtThree(t *testing.T) {
	oldDelay := goalResumeRetryDelay
	goalResumeRetryDelay = time.Millisecond
	t.Cleanup(func() { goalResumeRetryDelay = oldDelay })

	s, d := newGoalSyncService()
	task := goalSyncTodo(true)
	ref := SessionRef{MachineID: "box", SessionID: "thread-1"}
	params := assistantwire.GoalSyncParams{SessionID: "thread-1", Waiting: false, Generation: "wake:park-1", WakeCheck: true}
	d.FailNext = 1
	if _, err := s.resumeCodexGoalForWake(context.Background(), task, ref, params); err != nil {
		t.Fatalf("second attempt should recover: %v", err)
	}
	calls := d.Calls()
	if len(calls) != 2 || !calls[1].Retry {
		t.Fatalf("transient recovery calls = %+v", calls)
	}

	s2, d2 := newGoalSyncService()
	d2.Fail = true
	reports := 0
	s2.goalSyncReportFailure = func(Todo, SessionRef, string) { reports++ }
	if _, err := s2.resumeCodexGoalForWake(context.Background(), task, ref, params); err == nil || !strings.Contains(err.Error(), "after 3 attempts") {
		t.Fatalf("persistent failure err = %v", err)
	}
	if _, err := s2.resumeCodexGoalForWake(context.Background(), task, ref, params); err == nil {
		t.Fatal("completed recovery failure was forgotten")
	}
	if got := len(d2.Calls()); got != 3 || reports != 1 {
		t.Fatalf("attempts=%d reports=%d, want 3 and 1", got, reports)
	}
	// A session its to-do let go of after the first attempt (an engine switch moved the link, #34362; here at the failure's log line) is not asked again, and nothing is reported.
	s3, d3 := newGoalSyncService()
	d3.Fail, s3.todos.todos, s3.goalSyncReportFailure, s3.logf = true, map[string]*Todo{task.ID: &task}, s2.goalSyncReportFailure, func(string, ...any) { task.Agents[0].ReleasedAt = new(time.Time) }
	if _, err := s3.resumeCodexGoalForWake(context.Background(), task, ref, params); err != nil || len(d3.Calls()) != 1 || reports != 1 {
		t.Fatalf("released link: err=%v attempts=%d reports=%d, want one quiet attempt", err, len(d3.Calls()), reports)
	}
}

func TestTaskReviewParkPausesAndAgentWakeResumesGoal(t *testing.T) {
	s, _, task := newSupervisedService(t)
	a := task.Agents[0]
	machine, session := a.MachineID, a.SessionID
	row := proto.Session{SessionID: session, Agent: "codex", Status: proto.StatusIdle, Goal: &proto.GoalInfo{Status: proto.GoalActive}}
	s.devs = &goalSyncDevices{sessions: map[string]proto.Session{session: row}}
	d := s.devs.(*goalSyncDevices)
	s.goalSyncReportFailure = func(Todo, SessionRef, string) {}
	if _, err := reviewErr(s, task.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "park reaches the Codex node", func() bool { return len(d.Calls()) == 1 })
	calls := d.Calls()
	if !calls[0].Waiting || calls[0].SessionID.String() != session {
		t.Fatalf("task_review park sync = %+v", calls[0])
	}
	// A real Agent-start transition ends the park and must send the matching resume.
	task = todoNow(s, task.ID)
	s.taskWorking(t.Context(), machine, session, startRow{})
	waitFor(t, "wake reaches the Codex node", func() bool { return len(d.Calls()) == 2 })
	calls = d.Calls()
	if calls[1].Waiting || !strings.HasPrefix(calls[1].Generation, "wake:park:") || !calls[1].WakeCheck {
		t.Fatalf("wake sync = %+v", calls[1])
	}
}

func newGoalSyncServiceWithStore(t *testing.T) (*Service, *goalSyncDevices, *memStore) {
	t.Helper()
	s, d := newGoalSyncService()
	st := &memStore{}
	s.setStore(func() Store { return st })
	return s, d, st
}

// storedTerminalDoc is the durable suppression document as the store keeps it.
func storedTerminalDoc(st Store) (doc map[string]map[string]any) {
	_, _ = st.Setting(context.Background(), codexgoal.SettingsKey, &doc)
	return doc
}

func TestCodexGoalSyncTerminalFailureSuppressedAcrossRestart(t *testing.T) {
	s, d, st := newGoalSyncServiceWithStore(t)
	started := time.Now().Add(-time.Hour).UTC()
	firstRow := proto.Session{
		SessionID: "thread-1", Agent: "codex",
		Goal: &proto.GoalInfo{Status: proto.GoalActive},
	}
	firstRow.SetStartedAt(started)
	d.sessions["thread-1"] = firstRow
	var reports int
	s.goalSyncReportFailure = func(Todo, SessionRef, string) { reports++ }
	d.TerminalCode, d.TerminalError = assistantwire.GoalSyncErrorTerminalFinished, "电脑上这个 Agent 的终端已经结束，这次什么都没输入"

	task := goalSyncTodo(true)
	ctx := context.Background()
	s.syncCodexGoalsForTask(ctx, task)
	if got := len(d.Calls()); got != 1 {
		t.Fatalf("first terminal failure sent %d calls, want 1", got)
	}
	if reports != 1 {
		t.Fatalf("terminal failure reported %d times in first process, want 1", reports)
	}
	doc := storedTerminalDoc(st)
	key := codexgoal.Key("box", firstRow.SessionID)
	rec, ok := doc[key]
	if strings.ContainsRune(key, 0) || !ok || rec["code"] != string(assistantwire.GoalSyncErrorTerminalFinished) || rec["alerted"] != true {
		t.Fatalf("terminal suppression doc = %+v ok=%v", doc, ok)
	}

	// A manager restart loses the in-memory generation book but keeps the settings document.
	s2, _ := newGoalSyncService()
	s2.setStore(func() Store { return st })
	s2.devs = d
	s2.syncCodexGoalsForTask(ctx, task, true) // node reconnect reconciliation
	if got := len(d.Calls()); got != 1 {
		t.Fatalf("restart reconciliation sent %d calls for a suppressed terminal session, want still 1", got)
	}

	// Reopening the terminal gives the session a new incarnation: suppression lifts and one probe runs.
	reopened := started.Add(time.Hour)
	row := d.sessions["thread-1"]
	row.SetStartedAt(reopened)
	d.sessions["thread-1"] = row
	d.TerminalCode, d.TerminalError = "", ""
	s2.syncCodexGoalsForTask(ctx, task, true)
	if got := len(d.Calls()); got != 2 {
		t.Fatalf("reopened session sent %d calls total, want 2", got)
	}
	if len(storedTerminalDoc(st)) != 0 {
		t.Fatal("successful probe did not clear terminal suppression")
	}
}

func TestCodexGoalSyncTransientFailureStillRetriedAfterRestart(t *testing.T) {
	s, d, st := newGoalSyncServiceWithStore(t)
	d.Fail = true // manager-side timeout: no terminal code
	task := goalSyncTodo(true)
	ctx := context.Background()
	s.syncCodexGoalsForTask(ctx, task)
	if got := len(d.Calls()); got != 1 {
		t.Fatalf("first transient failure sent %d calls, want 1", got)
	}
	if doc := storedTerminalDoc(st); len(doc) != 0 {
		t.Fatalf("transient failure persisted terminal suppression: %+v", doc)
	}
	s2, _ := newGoalSyncService()
	s2.setStore(func() Store { return st })
	s2.devs = d
	s2.syncCodexGoalsForTask(ctx, task, true)
	if got := len(d.Calls()); got != 2 {
		t.Fatalf("restart reconciliation sent %d calls for transient failure, want 2", got)
	}
}

// goalStore is what a manager restart keeps.
type goalStore struct {
	*memStore
	codexgoaltest.WakeStore
}

// A wake that comes before a restarted manager's reconciliation fences the wait the session is in, not the one an old
// row names: neither the reconciliation nor a late task write pauses the goal under the wake's work (#34224).
func TestCodexWakeBeforeTheRestartReconciliationKeepsTheGoalActive(t *testing.T) {
	ctx, at := context.Background(), time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, row, tasks string }{{"one task", "", "a"}, {"older row", "wake:park:old", "a"},
		{"shared", "", "ab"}, {"shared, older row", "wake:park:old", "ab"}, {"shared, one works again", "wake:park:old", "ab-"}} {
		t.Run(tc.name, func(t *testing.T) {
			_, d := newGoalSyncService()
			st := &goalStore{memStore: &memStore{}}
			d.Goal, st.Row = assistantwire.GoalSyncStatusActive, codexwake.State{Generation: tc.row, Done: true}
			tasks := map[string]*Todo{}
			wait := func(waiting bool) { // every task enters a new wait, or ends the one it has
				for i, id := range strings.Split(strings.TrimSuffix(tc.tasks, "-"), "") {
					task := goalSyncTodo(waiting)
					task.ID, tasks[id] = id, &task
					if waiting {
						task.Supervision.Reviews[0].At = at.Add(time.Duration(len(d.Calls())*60+i) * time.Minute)
					}
				}
			}
			start := func() *Service {
				s, _ := newGoalSyncService()
				s.setStore(func() Store { return st })
				s.devs, s.todos.loaded, s.todos.todos, s.todos.activeBySession = d, true, tasks, map[[2]string]string{{"box", "thread-1"}: "a"}
				return s
			}
			expect := func(when string, goal assistantwire.GoalSyncStatus, pauses int) {
				if t.Helper(); d.Goal != goal || len(d.Pauses()) != pauses {
					t.Fatalf("%s: the goal is %s after %+v, want %s and %d pauses", when, d.Goal, d.Calls(), goal, pauses)
				}
			}
			wait(true)
			start().syncCodexGoalsForTask(ctx, *tasks["a"])
			expect("the wait", assistantwire.GoalSyncStatusPaused, 1)
			name := d.Pauses()[0].Generation
			if strings.HasSuffix(tc.tasks, "-") { // the session waits no more, though its active task does
				tasks["b"].Supervision, name = nil, "manual"
			}
			s := start()
			err := s.goalWakeBeforeSend(ctx, "box", DeviceSessionSend, map[string]any{"session_id": "thread-1"})
			if err != nil || st.Row.Generation != "wake:"+name || st.Fence != name {
				t.Errorf("wake: err=%v, recovery %q and fence %q, want the session's wait %q", err, st.Row.Generation, st.Fence, name)
			}
			for _, manager := range []*Service{s, start()} {
				manager.reconcileCodexGoalsForMachine(ctx, "box")
				manager.syncCodexGoalsForTask(ctx, *tasks["a"])
			}
			expect("the late pauses", assistantwire.GoalSyncStatusActive, 1)
			wait(true)
			s.syncCodexGoalsForTask(ctx, *tasks["a"])
			expect("a new wait", assistantwire.GoalSyncStatusPaused, 2)
			wait(false) // ended before the next process saw it: the row's success is the earlier wake's
			start().syncCodexGoalsForTask(ctx, *tasks["a"])
			expect("the ended wait", assistantwire.GoalSyncStatusActive, 2)
		})
	}
}

func TestCodexGoalSyncPausesSharedSessionOnlyWhenEveryTaskWaits(t *testing.T) {
	// A session two open tasks share is paused only when both wait, and then once: the working one would stall (#33849).
	s, d := newGoalSyncService()
	waiting, other := goalSyncTodo(true), goalSyncTodo(false)
	other.ID = "todo-other"
	s.todos.todos = map[string]*Todo{waiting.ID: &waiting, other.ID: &other}
	for _, want := range []int{0, 1} { // a linked task is working; then every linked task waits
		s.syncCodexGoalsForTask(context.Background(), waiting)
		s.syncCodexGoalsForTask(context.Background(), other)
		pauses := d.Pauses()
		if len(pauses) != want {
			t.Fatalf("%d pauses of the shared session, want %d: %+v", len(pauses), want, d.Calls())
		}
		other.Supervision = goalSyncTodo(true).Supervision
	}
}

// Each case is the cached goal status, what the node reads, and whether the pause stays. A hub wake has the node read
// the live goal even when the cached row is active and no park is remembered, without a wait's terminal check (#33849).
func TestGoalWakeBeforeSendPausedGoalNote(t *testing.T) {
	for i, tc := range [][3]string{{proto.GoalPaused, "", "kept"}, {proto.GoalPaused, "", ""}, {proto.GoalActive, proto.GoalPaused, "kept"}, {proto.GoalActive, "", ""}} {
		s, _, task := newSupervisedService(t)
		a := task.Agents[0]
		d := &goalSyncDevices{Node: codexgoaltest.Node{Unchanged: tc[2] != "", LiveGoal: assistantwire.GoalSyncStatus(tc[1])}, sessions: map[string]proto.Session{a.SessionID: {SessionID: a.SessionID, Agent: "codex", Goal: &proto.GoalInfo{Status: tc[0]}}}}
		s.devs = d
		p := map[string]any{"session_id": a.SessionID, "text": "wake"}
		err := s.goalWakeBeforeSend(context.Background(), a.MachineID, DeviceSessionSend, p)
		noted, calls := strings.Contains(p["text"].(string), "paused goal does not pause the task"), d.Calls()
		if err != nil || noted != (tc[2] != "") || len(calls) != 1 || !calls[0].Live || calls[0].WakeCheck != (tc[0] == proto.GoalPaused) {
			t.Fatalf("case %d %q: err=%v note=%v calls=%+v, want the note only on a pause that stays, after one live read", i, tc, err, noted, calls)
		}
	}
}
