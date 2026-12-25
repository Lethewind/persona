//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// readsStore calls tasks when the task list is read and plans when the plans are.
type readsStore struct {
	*memStore
	tasks, plans func()
}

func (r *readsStore) TaskPlansQueued(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	r.tasks()
	return nil, nil
}
func (r *readsStore) Feed(ctx context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	r.plans()
	return r.memStore.Feed(ctx, conversation, since, limit)
}

// The live snapshot does not wait for its task list before it starts on the plans: a message may be waiting for it.
func TestTakeSnapshotReadsSourcesSideBySide(t *testing.T) {
	tasks, tasksRead := context.WithCancel(t.Context())
	plans, plansRead := context.WithCancel(t.Context())
	meet := func(mine func(), other context.Context) func() {
		return func() {
			mine()
			select {
			case <-other.Done():
			case <-time.After(5 * time.Second):
				t.Error("one source was read only after another one had been")
			}
		}
	}
	s := newServiceOn(t, newFakeHub().withMachine(), &readsStore{&memStore{}, meet(tasksRead, plans), meet(plansRead, tasks)})
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main1", "server" })
	s.live.slowest = 30 * time.Second // the wait above ends first
	s.takeSnapshot(make(chan struct{}))
}

// The first load of the to-dos corrects what it read, and no source is read before it is through with that.
func TestTakeSnapshotFinishesTheFirstLoad(t *testing.T) {
	plans, plansRead := context.WithCancel(t.Context())
	s, done := newServiceOn(t, newFakeHub().withMachine(), &readsStore{&memStore{}, func() {}, plansRead}), make(chan struct{})
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main1", "server" })
	s.todos.loaded = false
	s.supervise.mu.Lock() // the load gets no further than restoreSupervisePending
	go s.takeSnapshot(done)
	time.Sleep(300 * time.Millisecond)
	if plans.Err() != nil {
		t.Error("the plans were read while the first load was still at work")
	}
	s.supervise.mu.Unlock()
	<-done
}

// Read side by side, the sources fill the snapshot with what each gives when read by itself.
func TestTakeSnapshotHoldsEverySource(t *testing.T) {
	s, ctx := liveSnapshotService(t), t.Context()
	s.takeSnapshot(make(chan struct{}))
	snap, web := s.live.snap, s.webBase(ctx)
	open, total := s.snapshotOpenTodos(ctx, web)
	for name, pair := range map[string][2]any{
		"tasks":      {snap.Tasks, s.snapshotTasks(ctx, web)},
		"open to-do": {snap.OpenTodos, open},
		"health":     {snap.MatterHealth, s.snapshotMatterHealth(ctx, snap.Now, web)},
		"approvals":  {snap.Approvals, s.snapshotApprovals(ctx, web)},
	} {
		got, _ := json.Marshal(pair[0])
		want, _ := json.Marshal(pair[1])
		if string(got) != string(want) {
			t.Errorf("%s: snapshot holds %.300s, want %.300s", name, got, want)
		}
	}
	if len(snap.Tasks) == 0 || total == 0 || snap.OpenTodosTotal != total {
		t.Fatalf("tasks %d, open %d of %d", len(snap.Tasks), snap.OpenTodosTotal, total)
	}
}

// liveSnapshotService is a manager with 1200 to-dos: 28 open, 110 finished within the last hour, 3 that did not start.
func liveSnapshotService(tb testing.TB) *Service {
	s := benchTodosManager(tb, 1200, Options{}, true)
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	i := 0
	for _, t := range s.todos.todos {
		switch {
		case i < 28:
			t.DoneAt = nil
		case i < 138:
			at := time.Now().Add(-time.Hour)
			t.DoneAt, t.UpdatedAt = &at, at
		case i < 141:
			t.StartError = "did not start"
		}
		i++
	}
	return s
}

// BenchmarkTakeSnapshot is one whole read of the live snapshot's sources: what a message waits for once the snapshot
// held is older than snapshotFresh.
func BenchmarkTakeSnapshot(b *testing.B) {
	s := liveSnapshotService(b)
	b.ReportAllocs()
	for b.Loop() {
		s.takeSnapshot(make(chan struct{}))
	}
}
