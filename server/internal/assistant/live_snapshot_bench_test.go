//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// meetingStore answers the read the task list makes only once the read the plans make has begun, and the other way
// round.
type meetingStore struct {
	*memStore
	once  [2]sync.Once
	begun [2]chan struct{}
	alone bool // under mu
	mu    sync.Mutex
}

func (m *meetingStore) meet(mine int) {
	m.once[mine].Do(func() { close(m.begun[mine]) })
	select {
	case <-m.begun[1-mine]:
	case <-time.After(5 * time.Second):
		m.mu.Lock()
		m.alone = true
		m.mu.Unlock()
	}
}

func (m *meetingStore) TaskPlansQueued(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	m.meet(0)
	return nil, nil
}

func (m *meetingStore) Feed(ctx context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	m.meet(1)
	return m.memStore.Feed(ctx, conversation, since, limit)
}

// The live snapshot does not wait for its task list before it starts on the plans: a message may be waiting for it.
func TestTakeSnapshotReadsSourcesSideBySide(t *testing.T) {
	st := &meetingStore{memStore: &memStore{}, begun: [2]chan struct{}{make(chan struct{}), make(chan struct{})}}
	s := newServiceOn(t, newFakeHub().withMachine(), st)
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main1", "server" })
	s.live.slowest = 30 * time.Second // the wait above ends first
	done := make(chan struct{})
	s.takeSnapshot(done)
	<-done
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.alone {
		t.Fatal("one source was read only after another one had been")
	}
}

// Read side by side, the sources fill the snapshot with what each gives when read by itself.
func TestTakeSnapshotHoldsEverySource(t *testing.T) {
	s, ctx := liveSnapshotService(t), t.Context()
	done := make(chan struct{})
	s.takeSnapshot(done)
	<-done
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
	recent := time.Now().Add(-time.Hour)
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	i := 0
	for _, t := range s.todos.todos {
		switch {
		case i < 28:
			t.DoneAt = nil
		case i < 138:
			at := recent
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
