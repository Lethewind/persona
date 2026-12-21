package runtime_test

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openOutbox(t *testing.T) (*db.DB, runtime.Outbox) {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " is not set")
	}
	store, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store, runtime.NewOutbox(store)
}

func TestOutboxDuplicateTriggersPostgres(t *testing.T) {
	_, outbox := openOutbox(t)
	ctx := t.Context()
	const todo = "todo_duplicate_triggers"
	parent := runtime.NewKey(todo, "children-1", runtime.ParentWake())
	merge := runtime.NewKey(todo, "pr-1", runtime.PRMergeWake())
	var inserted atomic.Int32
	var workers sync.WaitGroup
	for i := range 24 {
		workers.Go(func() {
			key, covered := parent, merge
			if i%2 == 1 {
				key, covered = covered, key
			}
			_, added, err := outbox.Enqueue(ctx, key, "same observation", covered)
			if err != nil {
				t.Error(err)
			}
			if added {
				inserted.Add(1)
			}
		})
	}
	workers.Wait()
	if inserted.Load() != 1 {
		t.Fatalf("insertions = %d, want 1", inserted.Load())
	}
	first, ok, err := outbox.Lookup(ctx, parent)
	if err != nil || !ok || first.State() != runtime.Queued() {
		t.Fatalf("queued parent or covering PR = %+v, found %t, err %v", first, ok, err)
	}
	second, ok, err := outbox.Lookup(ctx, merge)
	if err != nil || !ok || first.Key() != second.Key() {
		t.Fatalf("same-snapshot PR = %+v, found %t, err %v", second, ok, err)
	}
	var claimed atomic.Int32
	for range 16 {
		workers.Go(func() {
			_, won, err := outbox.Dispatch(ctx, first, runtime.NewTransport(runtime.Worker(), "worker-input", "", ""))
			if err != nil {
				t.Error(err)
			}
			if won {
				claimed.Add(1)
			}
		})
	}
	workers.Wait()
	if claimed.Load() != 1 {
		t.Fatalf("dispatch reservations = %d, want 1", claimed.Load())
	}
}

func TestOutboxReplaysBothUnackedStatesPostgres(t *testing.T) {
	_, outbox := openOutbox(t)
	ctx := t.Context()
	key := runtime.NewKey("todo_replay", "round-1", runtime.PREvent())
	before := time.Now()
	queued, _, err := outbox.Enqueue(ctx, key, "event")
	after := time.Now()
	if err != nil {
		t.Fatal(err)
	}
	_, restarted := openOutbox(t)
	requirePending(t, restarted, key, runtime.Queued())
	dispatched, won, err := restarted.Dispatch(ctx, queued, runtime.NewTransport(runtime.Worker(), "worker-input", "", ""))
	if err != nil || !won || dispatched.Attempt() != 1 {
		t.Fatalf("worker attempt = %+v, won %t, err %v", dispatched, won, err)
	}
	requirePending(t, outbox, key, runtime.Dispatched())
	redirected := runtime.NewTransport(runtime.Relay(), "supervisor-relay", "", "")
	fallback, won, err := outbox.Dispatch(ctx, dispatched, redirected)
	if err != nil || !won || fallback.Attempt() != 2 {
		t.Fatalf("fallback attempt = %+v, won %t, err %v", fallback, won, err)
	}
	if err := restarted.Ack(ctx, dispatched); err != nil {
		t.Fatal(err)
	}
	requirePending(t, restarted, key, runtime.Dispatched())
	if err := restarted.Ack(ctx, fallback); err != nil {
		t.Fatal(err)
	}
	acked, ok, err := outbox.Lookup(ctx, key)
	if err != nil || !ok || acked.State() != runtime.Acked() || acked.Transport() != redirected {
		t.Fatalf("acknowledged fallback = %+v, found %t, err %v", acked, ok, err)
	}
	if replay, added, err := outbox.Enqueue(ctx, key, "repeated poll"); err != nil || added || replay.Predates(before) || !replay.Predates(after) {
		t.Fatalf("repeat after ACK inserted = %t, err %v", added, err)
	}
}

func requirePending(t *testing.T, outbox runtime.Outbox, key runtime.Key, state runtime.State) {
	t.Helper()
	rows, err := outbox.Pending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rows {
		if e.Key() == key && e.State() == state {
			return
		}
	}
	t.Fatalf("delivery missing from replay in state %v", state)
}
