//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func pipelineTestHub() *fakeHub {
	f := newFakeHub().withMachine()
	f.ownModels = true
	return f
}

func TestPipelineConsistencyConsecutiveParallelStages(t *testing.T) {
	f := pipelineTestHub()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	todo, head := parallelDoc(t, s, "Verify twice")
	ctx := t.Context()
	p := mustRolePipeline(t, s, todo.ID)
	second := rolepipeline.Clone(p).Stages[1]
	second.ID = "another-check"
	p.Stages = append(p.Stages, second)
	if _, err := s.saveRolePipeline(ctx, p, p.Revision, time.Now()); err != nil {
		t.Fatal(err)
	}
	entered, gate, done := make(chan struct{}, 2), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	f.beforeNodeCall(DeviceSessionStart, func(context.Context, DeviceCall) error {
		entered <- struct{}{}
		<-gate
		return nil
	})
	go func() { defer close(done); s.dispatchParallelVerify(ctx, todo.ID, 1) }()
	defer func() { release(); recvWithin(t, done, 5*time.Second, "previous dispatch did not finish") }()
	for range 2 {
		recvWithin(t, entered, 5*time.Second, "seat did not start")
	}
	f.beforeNodeCall(DeviceSessionStart, nil)
	for _, role := range p.Stages[1].ParallelRoles {
		if _, _, err := s.applyRolePipelineReceipt(ctx, todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 1, SeatRole: role, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: "pass"}, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	s.dispatchParallelVerify(ctx, todo.ID, 2)
	for _, seat := range mustRolePipeline(t, s, todo.ID).Stages[2].VerifySeats {
		if seat.SessionID == "" {
			t.Fatalf("next stage suppressed during previous dispatch: %+v", seat)
		}
	}
}

func TestPipelineConsistencyCachePublication(t *testing.T) {
	h := rolePipelineStoreHost{&Service{}}
	p := &assistantwire.RolePipeline{TodoID: "task", CreatedAt: time.Now(), Revision: 7}
	h.SetCached("task", p)
	p.Revision = 6
	h.SetCached("task", p)
	if got := h.Cached("task"); got.Revision != 7 {
		t.Errorf("late read replaced revision 7 with %d", got.Revision)
	}
	old := rolepipeline.Clone(p)
	p.CreatedAt = p.CreatedAt.Add(time.Second)
	p.Revision = 1
	h.SetCached("task", p)
	h.SetCached("task", old)
	if got := h.Cached("task"); !got.CreatedAt.Equal(p.CreatedAt) || got.Revision != 1 {
		t.Fatalf("late previous document replaced the new pipeline: %+v", got)
	}
}

func TestPipelineConsistencyBatchSettlement(t *testing.T) {
	st := newPipelineTestStore()
	s := newServiceOn(t, pipelineTestHub(), st)
	enablePipeline(t, s, nil)
	todo, _ := parallelDoc(t, s, "Expired verification")
	p := mustRolePipeline(t, s, todo.ID)
	for _, seat := range p.Stages[1].VerifySeats {
		rolepipeline.SeatStarted(p, 1, seat.Role, "server", assistantwire.RolePipelineSessionID(seat.Role), time.Now().Add(-time.Hour))
	}
	if _, err := s.saveRolePipeline(t.Context(), p, p.Revision, time.Now()); err != nil {
		t.Fatal(err)
	}
	h := rolePipelineStoreHost{s}
	h.DropCached(todo.ID)
	list := []listedTodo{{Todo: todo}}
	s.hydrateTodoRolePipelines(t.Context(), list)
	latest := h.Cached(todo.ID)
	if got := list[0].RolePipeline; latest.State != assistantwire.RolePipelineNeedsUser || got == nil || got.State != latest.State || int64(got.Revision) != latest.Revision {
		t.Fatalf("projected %+v after settlement to %s at %d", got, latest.State, latest.Revision)
	}
}

type pipelineFailureStore struct {
	*pipelineTestStore
	todoStore
	roundbind.SupervisionStore
	unlink func() error
	review func(db.TodoSupervisionRow) error
}

func (st *pipelineFailureStore) UnlinkTodoAgent(context.Context, string, string, string) error {
	return st.unlink()
}
func (st *pipelineFailureStore) PutTodoSupervision(_ context.Context, row db.TodoSupervisionRow) error {
	return st.review(row)
}

func TestPipelineConsistencyReviewGuard(t *testing.T) {
	for _, change := range []string{"revision", "rework", "owner", "question", "round"} {
		t.Run(change, func(t *testing.T) {
			s := newServiceOn(t, pipelineTestHub(), newPipelineTestStore())
			enablePipeline(t, s, nil)
			todo := Todo{ID: "review", Title: "Review", Supervision: &Supervision{Supervisor: "conv1", Round: 1}}
			putTodo(s, todo)
			p := saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{{Role: "@codeinsight", Prompt: "investigate"}})
			final, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{Kind: "done", ArtifactRef: "report.md"}, p.Revision, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			live := todoNow(s, todo.ID)
			switch change {
			case "rework", "revision":
				newer := rolepipeline.Clone(final)
				if change == "rework" {
					newer.State = assistantwire.RolePipelineStateRework
					newer.ReworkRounds++
				}
				if _, err := s.saveRolePipeline(t.Context(), newer, newer.Revision, time.Now()); err != nil {
					t.Fatal(err)
				}
			case "owner":
				live.Supervision.State = reviewNeedsUser
			case "question":
				live.Supervision.Waits = &OwnerWait{InteractionID: "open"}
			case "round":
				live.Supervision.Round++
			}
			putTodo(s, live)
			s.markRolePipelineReview(t.Context(), todo, final, time.Now())
			if v := todoNow(s, todo.ID).Supervision; v.State != live.Supervision.State || (v.Waits == nil) != (live.Supervision.Waits == nil) || len(pendingKinds(s, todo.ID)) != 0 {
				t.Fatalf("stale review replaced supervision: %+v", v)
			}
		})
	}
}

func TestPipelineConsistencyReviewWriteFailure(t *testing.T) {
	st := newPipelineTestStore()
	s := newServiceOn(t, pipelineTestHub(), st)
	enablePipeline(t, s, nil)
	todo := Todo{ID: "review", Title: "Review", Supervision: &Supervision{Supervisor: "conv1"}}
	putTodo(s, todo)
	saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{{Role: "@codeinsight", Prompt: "investigate"}})
	fail := &pipelineFailureStore{pipelineTestStore: st, review: func(db.TodoSupervisionRow) error { return errors.New("ledger unavailable") }}
	s.setStore(func() Store { return fail })
	defer s.setStore(func() Store { return st })
	out := s.rolePipelineReport(t.Context(), todo, "", "", "done", "", "report.md", "", "done", nil, nil, time.Now())
	if out.WaitReview || !out.Handled || !out.FollowUpFailed || out.Note == "" {
		t.Errorf("reported success despite failed ledger: %+v", out)
	}
	saved := mustRolePipeline(t, s, todo.ID)
	if saved.State != assistantwire.RolePipelinePendingReview || len(saved.Attempts) != 1 || todoNow(s, todo.ID).Supervision.State == reviewPending {
		t.Fatal("receipt and ledger were not distinguished")
	}
	fail.review = func(row db.TodoSupervisionRow) error {
		if guard := row.StateGuard.Pipeline; guard == nil || guard.ExpectedRevision != saved.Revision || len(guard.Pipeline) != 0 {
			t.Error("ledger write did not check the saved pipeline revision")
		}
		return nil
	}
	out = s.rolePipelineReport(t.Context(), todo, "", "", "done", "", "other.md", "", "done", nil, nil, time.Now())
	if out.WaitReview || todoNow(s, todo.ID).Supervision.State == reviewPending {
		t.Fatal("a different receipt triggered a review")
	}
	out = s.rolePipelineReport(t.Context(), todo, "", "", "done", "", "report.md", "", "done", nil, nil, time.Now())
	latest := mustRolePipeline(t, s, todo.ID)
	if !out.WaitReview || todoNow(s, todo.ID).Supervision.State != reviewPending || len(latest.Attempts) != 1 || latest.Revision != saved.Revision {
		t.Fatal("could not repair review without replaying the receipt")
	}
}

func TestPipelineConsistencyReviewReadFailure(t *testing.T) {
	st := newPipelineTestStore()
	s := newServiceOn(t, pipelineTestHub(), st)
	enablePipeline(t, s, nil)
	todo := Todo{ID: "broken", Supervision: &Supervision{Supervisor: "conv1"}}
	putTodo(s, todo)
	if blocked, _ := s.rolePipelineBlocksReview(t.Context(), todo); blocked {
		t.Fatal("missing pipeline blocked ordinary review")
	}
	st.mu.Lock()
	st.rows[todo.ID] = []byte("{")
	st.mu.Unlock()
	if blocked, why := s.rolePipelineBlocksReview(t.Context(), todo); !blocked || why == "" {
		t.Errorf("unreadable pipeline was allowed through: %q", why)
	}
	if hold, why := s.autoReviewBegin(t.Context(), todo, time.Now(), "done", db.TodoSupervisionGuard{}); !hold || why == "" {
		t.Errorf("judgment can proceed to pending review: %v %q", hold, why)
	}
}

func TestPipelineConsistencyProducerRelease(t *testing.T) {
	for _, scenario := range []string{"failed", "relinked", "success"} {
		t.Run(scenario, func(t *testing.T) {
			st := newPipelineTestStore()
			s := newServiceOn(t, pipelineTestHub(), st)
			todo := roleTestTodo(t, s, "Release", "box", "worker", "claude", "/work")
			if scenario == "relinked" {
				cur := todoNow(s, todo.ID)
				cur.Agents[0].LinkedAt = cur.Agents[0].LinkedAt.Add(time.Second)
				putTodo(s, cur)
			}
			called := false
			fail := &pipelineFailureStore{pipelineTestStore: st, unlink: func() error {
				called = true
				if s.todos.writing.TryLock() {
					s.todos.writing.Unlock()
					t.Error("relink can commit during unlink")
				}
				if scenario == "failed" {
					return errors.New("unlink failed")
				}
				return nil
			}}
			s.setStore(func() Store { return fail })
			defer s.setStore(func() Store { return st })
			err := personalHost{s, todo}.ReleaseProducers(t.Context())
			if (err != nil) != (scenario == "failed") {
				t.Fatalf("release error = %v", err)
			}
			a := todoNow(s, todo.ID).Agents[0]
			s.todos.mu.RLock()
			active := s.todos.activeBySession[[2]string{"box", "worker"}] == todo.ID
			s.todos.mu.RUnlock()
			released := scenario == "success"
			if called != (scenario != "relinked") || (a.ReleasedAt != nil) != released || (a.DismissedAt != nil) != released || active == released {
				t.Fatalf("unlink=%v, agent=%+v, active=%v", called, a, active)
			}
		})
	}
}

func TestPipelineConsistencyLateWorkerCleanup(t *testing.T) {
	for _, relink := range []bool{false, true} {
		s := newServiceOn(t, pipelineTestHub(), newPipelineTestStore())
		todo := roleTestTodo(t, s, "Handoff", "box", "previous", "claude", "/work")
		host := rolePipelineManagerHost{s}.Delivery(todo.ID)
		ss := assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "new", Cwd: "/work", Agent: "claude"}
		if err := host.Link(t.Context(), ss); err != nil {
			t.Fatal(err)
		}
		if relink {
			cur := todoNow(s, todo.ID)
			cur.Agents[1].LinkedAt = cur.Agents[1].LinkedAt.Add(time.Second)
			putTodo(s, cur)
		}
		host.Release(t.Context(), ss.MachineID, ss.SessionID)
		if got := todoNow(s, todo.ID).Agents[1]; (got.ReleasedAt == nil) != relink {
			t.Fatalf("late cleanup with relink=%v: %+v", relink, got)
		}
	}
}

func TestPipelineConsistencyReportReleasesLateSibling(t *testing.T) {
	s := newServiceOn(t, pipelineTestHub(), newPipelineTestStore())
	enablePipeline(t, s, nil)
	todo, head := parallelDoc(t, s, "Concurrent seats")
	ctx := t.Context()
	s.dispatchParallelVerify(ctx, todo.ID, 1)
	seats := mustRolePipeline(t, s, todo.ID).Stages[1].VerifySeats
	// The reporting worker captured the task before its sibling finished linking.
	snapshot := todoNow(s, todo.ID)
	for i, a := range snapshot.Agents {
		if a.SessionID == string(seats[0].SessionID) {
			snapshot.Agents = append(snapshot.Agents[:i], snapshot.Agents[i+1:]...)
			break
		}
	}
	if _, _, err := s.applyRolePipelineReceipt(ctx, todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 1, SeatRole: seats[0].Role, Kind: "done", Head: head, Verdict: "pass"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	out := s.rolePipelineReport(ctx, snapshot, string(seats[1].MachineID), string(seats[1].SessionID), "done", head, "", "pass", "verified", nil, nil, time.Now())
	if !out.WaitReview {
		t.Fatalf("final report = %+v", out)
	}
	for _, a := range todoNow(s, todo.ID).Agents {
		if a.Source == "role-seat" && a.ReleasedAt == nil {
			t.Fatalf("resolved seat is still linked: %+v", a)
		}
	}
}

func TestPipelineConsistencyRouteReviewRepair(t *testing.T) {
	st := newPipelineTestStore()
	s := newServiceOn(t, pipelineTestHub(), st)
	enablePipeline(t, s, nil)
	todo := Todo{ID: "review", Title: "Review", Supervision: &Supervision{Supervisor: "conv1"}}
	putTodo(s, todo)
	saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{{Role: "@codeinsight", Prompt: "investigate"}})
	fail := &pipelineFailureStore{pipelineTestStore: st, review: func(db.TodoSupervisionRow) error { return errors.New("ledger unavailable") }}
	s.setStore(func() Store { return fail })
	defer s.setStore(func() Store { return st })
	path := "/api/v1/todos/" + todo.ID + "/pipeline/receipt"
	const body = `{"receipt":{"kind":"done","artifact_ref":"report.md"}}`
	if w := pipelinePost(t, s, path, body); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing ledger error: %d %s", w.Code, w.Body)
	}
	saved := mustRolePipeline(t, s, todo.ID)
	fail.review = func(db.TodoSupervisionRow) error { return nil }
	if w := pipelinePost(t, s, path, `{"expected_revision":1,"receipt":{"kind":"done","artifact_ref":"report.md"}}`); w.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d %s", w.Code, w.Body)
	}
	if w := pipelinePost(t, s, path, `{"receipt":{"kind":"done","artifact_ref":"other.md"}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("different receipt: %d %s", w.Code, w.Body)
	}
	if w := pipelinePost(t, s, path, body); w.Code != http.StatusOK {
		t.Fatalf("retry of recorded receipt: %d %s", w.Code, w.Body)
	}
	if latest := mustRolePipeline(t, s, todo.ID); latest.Revision != saved.Revision || len(latest.Attempts) != 1 || todoNow(s, todo.ID).Supervision.State != reviewPending {
		t.Fatal("expected only the missing supervision write")
	}
}
