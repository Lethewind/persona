//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

type supervisionStateRevStore struct {
	planUpdateStore
	todoStore
	mu           sync.Mutex
	todos        map[string]db.TodoRow
	agents       []db.TodoAgentRow
	runningIDs   map[string]bool
	supervisions map[string]db.TodoSupervisionRow
	decisions    []db.TodoDecisionRow
	threads      map[string]db.TodoThread
	sources      map[string]db.TodoSource
}

func newSupervisionStateRevStore() *supervisionStateRevStore {
	return &supervisionStateRevStore{
		planUpdateStore: planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}},
		todos:           map[string]db.TodoRow{},
		runningIDs:      map[string]bool{},
		supervisions:    map[string]db.TodoSupervisionRow{},
		threads:         map[string]db.TodoThread{},
		sources:         map[string]db.TodoSource{},
	}
}

func cloneSupervisionTodoRow(r db.TodoRow) db.TodoRow {
	cp := r
	cp.After = slices.Clone(r.After)
	if r.DoneAt != nil {
		t := *r.DoneAt
		cp.DoneAt = &t
	}
	if r.SomedayUntil != nil {
		t := *r.SomedayUntil
		cp.SomedayUntil = &t
	}
	if r.SeenAt != nil {
		t := *r.SeenAt
		cp.SeenAt = &t
	}
	if r.ReopenedAt != nil {
		t := *r.ReopenedAt
		cp.ReopenedAt = &t
	}
	return cp
}

func cloneSupervisionRow(r db.TodoSupervisionRow) db.TodoSupervisionRow {
	cp := r
	cp.DoneWhen = slices.Clone(r.DoneWhen)
	cp.Criteria = slices.Clone(r.Criteria)
	cp.Reviews = slices.Clone(r.Reviews)
	cp.Waits = slices.Clone(r.Waits)
	cp.OwnerWork = slices.Clone(r.OwnerWork)
	cp.InvestigationFindings = slices.Clone(r.InvestigationFindings)
	cp.AutoReview = slices.Clone(r.AutoReview)
	return cp
}

func (m *supervisionStateRevStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.TodoRow, 0, len(m.todos))
	for _, r := range m.todos {
		out = append(out, cloneSupervisionTodoRow(r))
	}
	return out, nil
}

func (m *supervisionStateRevStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (m *supervisionStateRevStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.agents), nil
}

func (m *supervisionStateRevStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]db.TodoThread, len(m.threads))
	for k, v := range m.threads {
		out[k] = v
	}
	return out, nil
}

func (m *supervisionStateRevStore) SetTodoThread(_ context.Context, todoID string, th db.TodoThread, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.threads[todoID] = th
	return nil
}

func (m *supervisionStateRevStore) ClearTodoThread(_ context.Context, todoID string, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.threads[todoID]
	delete(m.threads, todoID)
	return ok, nil
}

func (m *supervisionStateRevStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]db.TodoSource, len(m.sources))
	for k, v := range m.sources {
		out[k] = v
	}
	return out, nil
}

func (m *supervisionStateRevStore) SetTodoSource(_ context.Context, todoID string, src db.TodoSource) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sources[todoID] = src
	return nil
}

func (m *supervisionStateRevStore) ListTodoDecisions(_ context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.TodoDecisionRow
	for _, d := range m.decisions {
		if todoID != "" && d.TodoID != todoID {
			continue
		}
		if !all && d.SupersededBy != "" {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

func (m *supervisionStateRevStore) InsertTodoDecision(_ context.Context, r db.TodoDecisionRow) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.decisions {
		if d.ID == r.ID {
			return false, nil
		}
	}
	m.decisions = append(m.decisions, r)
	return true, nil
}

func (m *supervisionStateRevStore) SetTodoDecisionSupersedes(_ context.Context, todoID, id, supersedesID string, at time.Time) (*db.TodoDecisionRow, time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.decisions {
		if m.decisions[i].TodoID == todoID && m.decisions[i].ID == id {
			m.decisions[i].SupersedesID = supersedesID
			cp := m.decisions[i]
			return &cp, at, nil
		}
	}
	return nil, time.Time{}, nil
}

func (m *supervisionStateRevStore) CreateTodo(_ context.Context, r db.TodoRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.todos[r.ID] = cloneSupervisionTodoRow(r)
	return nil
}

func (m *supervisionStateRevStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	cp := cloneSupervisionTodoRow(r)
	return &cp, nil
}

func (m *supervisionStateRevStore) dbRevision(id string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.todos[id].StateRevision
}

func (m *supervisionStateRevStore) EditTodo(_ context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if err := db.CheckExpectedVersion(e.ExpectedVersion, r.StateRevision); err != nil {
		return nil, err
	}
	e.Apply(&r, updatedAt)
	r.StateRevision++
	m.todos[id] = cloneSupervisionTodoRow(r)
	cp := cloneSupervisionTodoRow(r)
	return &cp, nil
}

func (m *supervisionStateRevStore) FailTodo(_ context.Context, id, startError string, at time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	r.DoneAt = &at
	r.DoneBy = ""
	r.DoneReason = ""
	r.StartError = startError
	r.UpdatedAt = at
	r.StateRevision++
	m.runningIDs[id] = false
	m.todos[id] = cloneSupervisionTodoRow(r)
	cp := cloneSupervisionTodoRow(r)
	return &cp, nil
}

func (m *supervisionStateRevStore) DeleteTodo(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.todos, id)
	return nil
}

func (m *supervisionStateRevStore) linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, allowDone bool) ([]string, error) {
	target, ok := m.todos[todoID]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if target.DoneAt != nil && !allowDone {
		return nil, db.ErrTodoCompleted
	}
	var released []string
	for i := range m.agents {
		a := &m.agents[i]
		if a.MachineID == mid && a.SessionID == sid && a.ReleasedAt == nil && a.TodoID != todoID {
			a.ReleasedAt = &linkedAt
			released = append(released, a.TodoID)
		}
	}
	m.agents = append(m.agents, db.TodoAgentRow{
		TodoID: todoID, MachineID: mid, SessionID: sid, LinkedAt: linkedAt,
		Title: title, Cwd: cwd, Agent: agent, StartError: startError, Source: source, Via: via,
	})
	target.UpdatedAt = linkedAt
	if target.DoneAt == nil && startError == "" && !m.runningIDs[todoID] {
		m.runningIDs[todoID] = true
		target.StateRevision++
	}
	m.todos[todoID] = target
	return released, nil
}

func (m *supervisionStateRevStore) LinkTodoAgentWithSource(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, false)
}

func (m *supervisionStateRevStore) LinkTodoAgentOfDoneTask(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, true)
}

func (m *supervisionStateRevStore) AutoLinkUnlinkedTodoAgent(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ *db.TodoRun) (bool, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rel, err := m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, false)
	return err == nil, rel, err
}

func (m *supervisionStateRevStore) UnlinkTodoAgent(_ context.Context, todoID, mid, sid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for i := range m.agents {
		if m.agents[i].TodoID == todoID && m.agents[i].MachineID == mid && m.agents[i].SessionID == sid && m.agents[i].ReleasedAt == nil {
			m.agents[i].ReleasedAt = &now
		}
	}
	return nil
}

func (m *supervisionStateRevStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}

func (m *supervisionStateRevStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(m.supervisions))
	for _, r := range m.supervisions {
		out = append(out, cloneSupervisionRow(r))
	}
	return out, nil
}

func (m *supervisionStateRevStore) PutTodoSupervision(_ context.Context, r db.TodoSupervisionRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.todos[r.TodoID]
	if !ok {
		return db.ErrTodoNotFound
	}
	if prev, exists := m.supervisions[r.TodoID]; exists && r.StateGuard.PriorAt != nil {
		if !prev.UpdatedAt.Truncate(time.Microsecond).Equal(r.StateGuard.PriorAt.Truncate(time.Microsecond)) {
			return db.ErrTodoSupervisionChanged
		}
	}
	if r.StateGuard.ClearStartFailureAt != nil && (r.State == todobook.ReviewParked || r.State == todobook.ReviewNeedsUser) && cur.StartError != "" {
		if cur.DoneAt == nil || !cur.DoneAt.Truncate(time.Microsecond).Equal(r.StateGuard.ClearStartFailureAt.Truncate(time.Microsecond)) {
			return db.ErrTodoStateConflict
		}
		cur.ClearStartFailure(r.UpdatedAt)
	}
	switch r.State {
	case todobook.ReviewParked, todobook.ReviewNeedsUser, todobook.ReviewUserCheck:
		m.runningIDs[r.TodoID] = false
	case todobook.ReviewRework, todobook.ReviewPending:
		if cur.DoneAt == nil {
			m.runningIDs[r.TodoID] = true
		}
	}
	if r.StateGuard.DirectionID != nil && (!r.StateGuard.DirectionIfEmpty || cur.DirectionID == "") {
		cur.DirectionID = *r.StateGuard.DirectionID
		cur.DirectionStored = true
	}
	if r.StateGuard.CoveredByTarget != "" {
		cur.CoveredBy = r.StateGuard.CoveredByTarget
	}
	if r.StateGuard.ExternalRun != nil {
		next := r.StateGuard.ExternalRun.Next
		cur.ExternalRun = &next
		cur.UpdatedAt = r.UpdatedAt
	}
	// Matches db/todo_state.go WriteTodoStateTx: every PutTodoSupervision bumps todos.state_revision.
	cur.StateRevision++
	m.todos[r.TodoID] = cur
	m.supervisions[r.TodoID] = cloneSupervisionRow(r)
	return nil
}

func (m *supervisionStateRevStore) ReviewTodo(_ context.Context, id, reason string, accepted bool, at time.Time, ledger *db.TodoSupervisionRow, _ *db.FeedRow, _ db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error) {
	if guard != nil {
		if err := guard(); err != nil {
			return nil, false, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.todos[id]
	if !ok {
		return nil, false, db.ErrTodoNotFound
	}
	if cur.DoneAt != nil && cur.StartError == "" {
		// Matches db/todo_supervision.go reviewDoneTodo: already-closed task commits ledger via edit.write (bumping state_revision) and returns (nil, false, nil).
		if ledger != nil {
			cur.StateRevision++
			m.todos[id] = cur
			m.supervisions[id] = cloneSupervisionRow(*ledger)
		}
		return nil, false, nil
	}
	cur.DoneAt = &at
	if accepted {
		cur.DoneBy = db.DoneByReview
	} else {
		cur.DoneBy = db.DoneByCancelled
	}
	cur.DoneReason = reason
	cur.StartError = ""
	cur.UpdatedAt = at
	cur.StateRevision++
	m.todos[id] = cur
	if ledger != nil {
		m.supervisions[id] = cloneSupervisionRow(*ledger)
	}
	cp := cloneSupervisionTodoRow(cur)
	return &cp, true, nil
}

func (m *supervisionStateRevStore) LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error {
	return nil
}

func assertSupervisionEditCASRejectsStale(t testing.TB, s *Service, id string, staleRev int64) {
	t.Helper()
	title := "stale-overwrite"
	_, err := s.editTodo(t.Context(), id, db.TodoEdit{
		Title:           &title,
		ExpectedVersion: &staleRev,
	})
	var vc *db.TodoVersionConflictError
	if !errors.As(err, &vc) || vc.ExpectedVersion() != staleRev {
		t.Fatalf("expected TodoVersionConflictError(expected=%d), got %v", staleRev, err)
	}
}

func assertSupervisionEditCASAcceptsCurrent(t testing.TB, s *Service, id string, curRev int64, suffix string) Todo {
	t.Helper()
	title := "edited-" + suffix
	updated, err := s.editTodo(t.Context(), id, db.TodoEdit{
		Title:           &title,
		ExpectedVersion: &curRev,
	})
	if err != nil {
		t.Fatalf("editTodo with current ExpectedVersion=%d failed: %v", curRev, err)
	}
	if updated.StateRevision != curRev+1 {
		t.Fatalf("after editTodo StateRevision = %d, want %d", updated.StateRevision, curRev+1)
	}
	return updated
}

// A manual rework records the verdict, claims delivery, binds the target
// and settles the receipt. Each write publishes exactly one revision.
func supervisionRevisionAfterReview(t *testing.T, before, after Todo, verdict string, receipt assistantwire.ReworkDeliveryState) int64 {
	t.Helper()
	if verdict != todobook.ReviewRework {
		return before.StateRevision + 1
	}
	if after.Supervision == nil || len(after.Supervision.Reviews) == 0 {
		t.Fatal("missing rework review")
	}
	reviews := after.Supervision.Reviews
	delivery := reviews[len(reviews)-1].Delivery
	if delivery.State != receipt || delivery.Machine == "" || delivery.Session == "" {
		t.Fatalf("rework delivery = %+v, want a bound target and state %s", delivery, receipt)
	}
	return before.StateRevision + 4
}

func TestUpdateSupervisionNonClosingStateRevisionMockDB(t *testing.T) {
	ctx := t.Context()

	for _, verdict := range []string{todobook.ReviewRework, todobook.ReviewParked, todobook.ReviewNeedsUser, todobook.ReviewUserCheck} {
		t.Run("verdict="+verdict, func(t *testing.T) {
			st := newSupervisionStateRevStore()
			s, f, todo := newSupervisedServiceOn(t, st)
			waitsForReview(t, s, f, todo.ID, "ready for "+verdict)
			before := todoNow(s, todo.ID)
			if gotDB := st.dbRevision(todo.ID); gotDB != before.StateRevision {
				t.Fatalf("precondition mismatch: mem rev=%d db rev=%d", before.StateRevision, gotDB)
			}

			switch verdict {
			case todobook.ReviewRework:
				// A definite refusal records a retryable receipt without a successful follow-up.
				f.beforeNodeCall(DeviceSessionSend, func(context.Context, DeviceCall) error {
					return errors.New("send unavailable")
				})
				raw, _ := json.Marshal(map[string]any{
					"todo_id":     todo.ID,
					"verdict":     todobook.ReviewRework,
					"rework_kind": reworkSubstantiveNew,
					"note":        "add missing assertion",
				})
				_, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
				f.beforeNodeCall(DeviceSessionSend, nil)
				if err == nil || !strings.Contains(err.Error(), "send unavailable") || !strings.Contains(err.Error(), "delivery_review_key=") {
					t.Fatalf("expected post-commit rework send error, got %v", err)
				}
			case todobook.ReviewParked:
				reviewTask(t, s, todo.ID, parkEvidenceArgs("date"))
			case todobook.ReviewNeedsUser:
				reviewTask(t, s, todo.ID, map[string]any{
					"verdict":   todobook.ReviewNeedsUser,
					"reason":    "Need owner decision on target behavior",
					"recommend": "Keep current behavior",
				})
			case todobook.ReviewUserCheck:
				reviewTask(t, s, todo.ID, map[string]any{
					"verdict":    todobook.ReviewAccepted,
					"user_check": true,
					"reason":     "Implemented and ready for owner check",
				})
			}

			after := todoNow(s, todo.ID)
			wantRev := supervisionRevisionAfterReview(t, before, after, verdict, assistantwire.ReworkNotSent)
			if gotDB := st.dbRevision(todo.ID); gotDB != wantRev {
				t.Fatalf("after %s: db StateRevision = %d, want %d", verdict, gotDB, wantRev)
			}
			if after.StateRevision != wantRev {
				t.Fatalf("after %s: mem StateRevision = %d, want %d", verdict, after.StateRevision, wantRev)
			}
			assertSupervisionEditCASRejectsStale(t, s, todo.ID, before.StateRevision)
			edited := assertSupervisionEditCASAcceptsCurrent(t, s, todo.ID, after.StateRevision, verdict)
			if gotDB := st.dbRevision(todo.ID); gotDB != edited.StateRevision {
				t.Fatalf("after editTodo(%s): db rev=%d != mem rev=%d", verdict, gotDB, edited.StateRevision)
			}
		})
	}

	t.Run("clear_start_failure_syncs_revision", func(t *testing.T) {
		st := newSupervisionStateRevStore()
		s, _, todo := newSupervisedServiceOn(t, st)
		if err := s.failTodo(ctx, todo.ID, "agent failed to launch"); err != nil {
			t.Fatalf("failTodo: %v", err)
		}
		failed := todoNow(s, todo.ID)
		if !failed.FailedStart() || failed.DoneAt == nil {
			t.Fatalf("expected failedStart todo, got %+v", failed)
		}
		if gotDB := st.dbRevision(todo.ID); gotDB != failed.StateRevision {
			t.Fatalf("failedStart mem rev=%d != db rev=%d", failed.StateRevision, gotDB)
		}

		_, changed, err := s.updateSupervisionGuarded(ctx, todo.ID, nil, func(v *Supervision) bool {
			v.State = todobook.ReviewNeedsUser
			return true
		}, db.TodoSupervisionGuard{ClearStartFailureAt: failed.DoneAt})
		if err != nil || !changed {
			t.Fatalf("updateSupervisionGuarded(ClearStartFailureAt): changed=%v err=%v", changed, err)
		}
		after := todoNow(s, todo.ID)
		if after.DoneAt != nil || after.StartError != "" {
			t.Fatalf("expected start failure cleared, got doneAt=%v startErr=%q", after.DoneAt, after.StartError)
		}
		wantRev := failed.StateRevision + 1
		if gotDB := st.dbRevision(todo.ID); gotDB != wantRev {
			t.Fatalf("db StateRevision = %d, want %d", gotDB, wantRev)
		}
		if after.StateRevision != wantRev {
			t.Fatalf("mem StateRevision = %d, want %d", after.StateRevision, wantRev)
		}
		assertSupervisionEditCASRejectsStale(t, s, todo.ID, failed.StateRevision)
		assertSupervisionEditCASAcceptsCurrent(t, s, todo.ID, after.StateRevision, "recovered")
	})

	t.Run("already_closed_non_closing_review_syncs_revision", func(t *testing.T) {
		st := newSupervisionStateRevStore()
		s, _, todo := newSupervisedServiceOn(t, st)
		// Simulate a task already closed in DB while ReviewTodo commits a ledger update and returns (nil, false, nil).
		now := time.Now().UTC()
		st.mu.Lock()
		row := st.todos[todo.ID]
		row.DoneAt = &now
		row.DoneBy = db.DoneByReview
		row.DoneReason = "closed concurrently"
		row.StartError = ""
		row.StateRevision++
		st.todos[todo.ID] = row
		st.mu.Unlock()

		beforeMem := todoNow(s, todo.ID)
		priorDBRev := row.StateRevision
		if err := s.loadTaskActivity(ctx); err != nil {
			t.Fatalf("loadTaskActivity: %v", err)
		}

		s.todos.writing.Lock()
		s.supervise.writeMu.Lock()
		_, changed, _, err := s.updateSupervisionGuardedLockedAtEvent(ctx, todo.ID, now.Add(time.Second), nil, func(v *Supervision) bool {
			v.State = todobook.ReviewAccepted
			return true
		}, &taskReviewClose{accepted: true, reason: "late review"})
		s.supervise.writeMu.Unlock()
		s.todos.writing.Unlock()
		if err != nil || !changed {
			t.Fatalf("updateSupervisionGuardedLockedAtEvent(already closed): changed=%v err=%v", changed, err)
		}
		wantRev := priorDBRev + 1
		afterMem := todoNow(s, todo.ID)
		if gotDB := st.dbRevision(todo.ID); gotDB != wantRev {
			t.Fatalf("already-closed db StateRevision = %d, want %d", gotDB, wantRev)
		}
		if afterMem.StateRevision != wantRev {
			t.Fatalf("already-closed mem StateRevision = %d, want %d (beforeMem=%d)", afterMem.StateRevision, wantRev, beforeMem.StateRevision)
		}
	})
}

func TestUpdateSupervisionNonClosingStateRevisionStoreless(t *testing.T) {
	ctx := t.Context()

	for _, verdict := range []string{todobook.ReviewRework, todobook.ReviewParked, todobook.ReviewNeedsUser, todobook.ReviewUserCheck} {
		t.Run("verdict="+verdict, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			waitsForReview(t, s, f, todo.ID, "storeless ready for "+verdict)
			before := todoNow(s, todo.ID)

			switch verdict {
			case todobook.ReviewRework:
				reviewTask(t, s, todo.ID, map[string]any{
					"verdict":     todobook.ReviewRework,
					"rework_kind": reworkSubstantiveNew,
					"note":        "add missing check",
				})
			case todobook.ReviewParked:
				reviewTask(t, s, todo.ID, parkEvidenceArgs("date"))
			case todobook.ReviewNeedsUser:
				reviewTask(t, s, todo.ID, map[string]any{
					"verdict":   todobook.ReviewNeedsUser,
					"reason":    "Need owner choice",
					"recommend": "Proceed with option A",
				})
			case todobook.ReviewUserCheck:
				reviewTask(t, s, todo.ID, map[string]any{
					"verdict":    todobook.ReviewAccepted,
					"user_check": true,
					"reason":     "Done, ready for user check",
				})
			}

			after := todoNow(s, todo.ID)
			wantRev := supervisionRevisionAfterReview(t, before, after, verdict, assistantwire.ReworkSent)
			if after.StateRevision != wantRev {
				t.Fatalf("storeless after %s: StateRevision = %d, want %d", verdict, after.StateRevision, wantRev)
			}
			assertSupervisionEditCASRejectsStale(t, s, todo.ID, before.StateRevision)
			assertSupervisionEditCASAcceptsCurrent(t, s, todo.ID, after.StateRevision, verdict)
		})
	}

	t.Run("clear_start_failure_advances_by_one", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		if err := s.failTodo(ctx, todo.ID, "spawn timeout"); err != nil {
			t.Fatalf("failTodo: %v", err)
		}
		failed := todoNow(s, todo.ID)
		if !failed.FailedStart() || failed.DoneAt == nil {
			t.Fatalf("expected failedStart todo, got %+v", failed)
		}

		_, changed, err := s.updateSupervisionGuarded(ctx, todo.ID, nil, func(v *Supervision) bool {
			v.State = todobook.ReviewParked
			return true
		}, db.TodoSupervisionGuard{ClearStartFailureAt: failed.DoneAt})
		if err != nil || !changed {
			t.Fatalf("updateSupervisionGuarded(ClearStartFailureAt): changed=%v err=%v", changed, err)
		}

		after := todoNow(s, todo.ID)
		if after.DoneAt != nil || after.StartError != "" {
			t.Fatalf("expected start failure cleared, got doneAt=%v startErr=%q", after.DoneAt, after.StartError)
		}
		wantRev := failed.StateRevision + 1
		if after.StateRevision != wantRev {
			t.Fatalf("storeless ClearStartFailureAt StateRevision = %d, want %d", after.StateRevision, wantRev)
		}
		assertSupervisionEditCASRejectsStale(t, s, todo.ID, failed.StateRevision)
		assertSupervisionEditCASAcceptsCurrent(t, s, todo.ID, after.StateRevision, "storeless-recovered")
	})
}

func TestUpdateSupervisionStateRevisionRapid(t *testing.T) {
	st := newSupervisionStateRevStore()
	dbSvc, _, _ := newSupervisedServiceOn(t, st)
	memSvc, _, _ := newSupervisedService(t)

	var seq int
	rapid.Check(t, func(rt *rapid.T) {
		seq++
		useMockDB := rapid.Bool().Draw(rt, "useMockDB")
		s := memSvc
		var activeStore *supervisionStateRevStore
		if useMockDB {
			s = dbSvc
			activeStore = st
		}

		ctx := context.Background()
		created, err := s.createTodo(ctx, fmt.Sprintf("rapid-sup-%d", seq), "", "conv1", "")
		if err != nil {
			rt.Fatalf("createTodo: %v", err)
		}
		if _, changed, err := s.updateSupervision(ctx, created.ID, func(v *Supervision) bool {
			v.Supervisor = "conv1"
			v.DoneWhen = []string{"check done"}
			return true
		}); err != nil || !changed {
			rt.Fatalf("init updateSupervision: changed=%v err=%v", changed, err)
		}

		curRev := todoNow(s, created.ID).StateRevision
		steps := rapid.IntRange(4, 15).Draw(rt, "steps")
		states := []string{todobook.ReviewPending, todobook.ReviewRework, todobook.ReviewParked, todobook.ReviewNeedsUser, todobook.ReviewUserCheck}

		for step := range steps {
			op := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case 0:
				nextState := rapid.SampledFrom(states).Draw(rt, fmt.Sprintf("state_%d", step))
				_, changed, err := s.updateSupervision(ctx, created.ID, func(v *Supervision) bool {
					v.State = nextState
					v.Reviews = append(v.Reviews, TaskReview{
						At:      time.Now().UTC(),
						Verdict: nextState,
						Note:    fmt.Sprintf("step-%d", step),
					})
					return true
				})
				if err != nil || !changed {
					rt.Fatalf("step %d updateSupervision(%s): changed=%v err=%v", step, nextState, changed, err)
				}
				curRev++
			case 1:
				title := fmt.Sprintf("title-%d", step)
				updated, err := s.editTodo(ctx, created.ID, db.TodoEdit{
					Title:           &title,
					ExpectedVersion: &curRev,
				})
				if err != nil {
					rt.Fatalf("step %d editTodo(rev=%d): %v", step, curRev, err)
				}
				curRev++
				if updated.StateRevision != curRev {
					rt.Fatalf("step %d editTodo StateRevision=%d, want %d", step, updated.StateRevision, curRev)
				}
			case 2:
				if curRev > 0 {
					stale := rapid.Int64Range(0, curRev-1).Draw(rt, fmt.Sprintf("stale_%d", step))
					title := "stale"
					_, err := s.editTodo(ctx, created.ID, db.TodoEdit{
						Title:           &title,
						ExpectedVersion: &stale,
					})
					var vc *db.TodoVersionConflictError
					if !errors.As(err, &vc) {
						rt.Fatalf("step %d stale editTodo(expected=%d, cur=%d) got %v, want TodoVersionConflictError", step, stale, curRev, err)
					}
				}
			}

			live := todoNow(s, created.ID)
			if live.StateRevision != curRev {
				rt.Fatalf("step %d mem StateRevision=%d, want %d", step, live.StateRevision, curRev)
			}
			if activeStore != nil {
				if dbRev := activeStore.dbRevision(created.ID); dbRev != curRev {
					rt.Fatalf("step %d db StateRevision=%d, want %d", step, dbRev, curRev)
				}
			}
		}
	})
}

type partialSupervisionNoGetTodoStore struct {
	Store
	todoStore // intentionally left nil; GetTodo is not implemented
	mu        sync.Mutex
	todos     []db.TodoRow
	putCalls  int
}

var _ roundbind.SupervisionStore = (*partialSupervisionNoGetTodoStore)(nil)

func (p *partialSupervisionNoGetTodoStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.todos), nil
}

func (p *partialSupervisionNoGetTodoStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (p *partialSupervisionNoGetTodoStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return nil, nil
}

func (p *partialSupervisionNoGetTodoStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (p *partialSupervisionNoGetTodoStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (p *partialSupervisionNoGetTodoStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}

func (p *partialSupervisionNoGetTodoStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return nil, nil
}

func (p *partialSupervisionNoGetTodoStore) PutTodoSupervision(context.Context, db.TodoSupervisionRow) error {
	p.mu.Lock()
	p.putCalls++
	p.mu.Unlock()
	return nil
}

func (p *partialSupervisionNoGetTodoStore) ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error) {
	return nil, false, nil
}

func (p *partialSupervisionNoGetTodoStore) LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error {
	return nil
}

func TestUpdateSupervisionPartialStoreWithoutGetTodoStateRevision(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	st := &partialSupervisionNoGetTodoStore{
		Store: &memStore{},
		todos: []db.TodoRow{{
			ID:            "t_partial_sup",
			Title:         "Partial supervision store",
			CreatedAt:     now,
			UpdatedAt:     now,
			StateRevision: 1,
		}},
	}
	s, _ := newQuietServiceWithOpts(t, st, shortSuperviseTimings, Options{})
	if s.supervisionDB() == nil || s.todoDB() == nil {
		t.Fatal("expected both supervisionDB and todoDB to be non-nil")
	}

	s.supervise.writeMu.Lock()
	v, changed, _, err := s.updateSupervisionGuardedLockedAtEvent(ctx, "t_partial_sup", now.Add(time.Second), nil, func(v *Supervision) bool {
		v.Supervisor = "conv1"
		v.DoneWhen = []string{"check done"}
		v.State = todobook.ReviewNeedsUser
		return true
	}, nil)
	s.supervise.writeMu.Unlock()

	if err != nil || !changed {
		t.Fatalf("updateSupervisionGuardedLockedAtEvent failed: changed=%v err=%v", changed, err)
	}
	if v.State != todobook.ReviewNeedsUser {
		t.Fatalf("supervision state = %q, want %q", v.State, todobook.ReviewNeedsUser)
	}
	st.mu.Lock()
	calls := st.putCalls
	st.mu.Unlock()
	if calls != 1 {
		t.Fatalf("PutTodoSupervision calls = %d, want 1", calls)
	}
}
