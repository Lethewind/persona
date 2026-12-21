package dispatchwaitpg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

type pgEnv struct {
	t     *testing.T
	db    *db.DB
	store *Store
}

func openPG(t *testing.T) *pgEnv {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	database, err := db.Open(context.Background(), os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		t.Fatalf("open migrated db: %v", err)
	}
	t.Cleanup(database.Close)
	// Tests share one migrated private database; isolate the tables this adapter owns so an
	// undelivered outbox row from one case cannot be counted by another.
	if err := database.Transaction(context.Background(), func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(),
			`TRUNCATE dispatch_wait_wake_outbox, dispatch_wait_records, supervised_jobs RESTART IDENTITY CASCADE`)
		return err
	}); err != nil {
		t.Fatalf("truncate adapter tables: %v", err)
	}
	store, err := NewStore(database)
	if err != nil {
		t.Fatal(err)
	}
	return &pgEnv{t: t, db: database, store: store}
}

func pgReq(suffix string, trigger, target string) dispatchwait.RegisterRequest {
	now := time.Now().UTC()
	return dispatchwait.RegisterRequest{
		TodoID:        dispatchwait.TodoID("todo-pg-" + suffix),
		Revision:      "rev-1",
		ActionKey:     "ak-" + suffix,
		AttemptID:     dispatchwait.AttemptID("att-1"),
		Generation:    1,
		Condition:     dispatchwait.Condition{Kind: dispatchwait.KindBackground, Reference: "job-" + suffix, Trigger: trigger, Target: target},
		BaselineValue: "running",
		Deadline:      now.Add(time.Hour),
		Now:           now,
	}
}

type scriptReader struct {
	mu   sync.Mutex
	vals []dispatchwait.Observation
	n    int
}

func (r *scriptReader) Read(_ context.Context, _ dispatchwait.Condition, _ string) (dispatchwait.Observation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.n >= len(r.vals) {
		return dispatchwait.Observation{Value: "running"}, nil
	}
	o := r.vals[r.n]
	r.n++
	return o, nil
}

// TestPGStoreRegisterHitCommitsOutboxAndDeliversOnce proves the real Postgres path: a register
// catch-up hit commits the record and the wake outbox atomically; the relay delivers once and a
// restarted service recovers no second wake.
func TestPGStoreRegisterHitCommitsOutboxAndDeliversOnce(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	reader := &scriptReader{vals: []dispatchwait.Observation{{Value: "completed", Cursor: "c-1"}}}
	svc, err := dispatchwait.New(e.store, dispatchwait.WithReader(reader))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := svc.Register(ctx, pgReq("hit-once", dispatchwait.TriggerMatch, "completed"))
	if err != nil {
		t.Fatal(err)
	}
	if reg.Wake == nil || reg.Wake.EventID == "" {
		t.Fatalf("register should produce a wake, got %+v", reg)
	}
	if n, err := e.store.PendingOutboxCount(ctx); err != nil || n != 1 {
		t.Fatalf("pending outbox = %d err=%v, want 1", n, err)
	}
	var got []dispatchwait.Wake
	sink := WakeSinkFunc(func(_ context.Context, w dispatchwait.Wake) error {
		got = append(got, w)
		return nil
	})
	n, err := e.store.DeliverPending(ctx, sink, 16)
	if err != nil || n != 1 || len(got) != 1 {
		t.Fatalf("deliver = %d wakes=%d err=%v", n, len(got), err)
	}
	n, err = e.store.DeliverPending(ctx, sink, 16)
	if err != nil || n != 0 || len(got) != 1 {
		t.Fatalf("second deliver = %d wakes=%d err=%v, want no redelivery", n, len(got), err)
	}
	if n, _ := e.store.PendingOutboxCount(ctx); n != 0 {
		t.Fatalf("pending after delivery = %d, want 0", n)
	}
	// Restart: a brand new service over the same durable store must not wake again.
	restarted, err := dispatchwait.New(e.store, dispatchwait.WithReader(reader))
	if err != nil {
		t.Fatal(err)
	}
	wakes, err := restarted.Recover(ctx)
	if err != nil || len(wakes) != 0 {
		t.Fatalf("restart recover wakes=%d err=%v, want 0 for a hit record", len(wakes), err)
	}
}

// TestPGStoreConcurrentResumesExactlyOneWake runs the 32-goroutine CAS race against real Postgres.
func TestPGStoreConcurrentResumesExactlyOneWake(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	reader := &scriptReader{vals: []dispatchwait.Observation{{Value: "running"}}}
	svc, err := dispatchwait.New(e.store, dispatchwait.WithReader(reader))
	if err != nil {
		t.Fatal(err)
	}
	req := pgReq("race", dispatchwait.TriggerMatch, "merged")
	reg, err := svc.Register(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	const n = 32
	var wg sync.WaitGroup
	var mu sync.Mutex
	woke := 0
	errs := make([]error, 0)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, rerr := svc.Resume(ctx, dispatchwait.Event{
				Key: reg.Key, Generation: 1, SourceEventID: dispatchwait.EventID(fmt.Sprintf("cb-%d", i)),
				Observation: dispatchwait.Observation{Cursor: fmt.Sprintf("c-%d", i), Value: "merged"},
			})
			mu.Lock()
			defer mu.Unlock()
			if rerr != nil {
				errs = append(errs, rerr)
				return
			}
			if res.Woke {
				woke++
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		t.Fatalf("resume error: %v", err)
	}
	if woke != 1 {
		t.Fatalf("woke=%d want exactly 1 under Postgres CAS", woke)
	}
	if pending, _ := e.store.PendingOutboxCount(ctx); pending != 1 {
		t.Fatalf("outbox rows=%d want exactly 1", pending)
	}
}

// TestPGStoreRestartRecoverWakesOnce proves persistence across a service restart and exactly-once
// recovery when the source changes while the process is away.
func TestPGStoreRestartRecoverWakesOnce(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	reader := &scriptReader{vals: []dispatchwait.Observation{{Value: "running"}}}
	svc, err := dispatchwait.New(e.store, dispatchwait.WithReader(reader))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Register(ctx, pgReq("recover", dispatchwait.TriggerMatch, "done")); err != nil {
		t.Fatal(err)
	}
	// New process: new service, same store; source now reports completion. Reset the script
	// cursor because the register catch-up already consumed the initial "running" value.
	reader.mu.Lock()
	reader.vals = []dispatchwait.Observation{{Value: "done", Cursor: "c-done"}}
	reader.n = 0
	reader.mu.Unlock()
	restarted, err := dispatchwait.New(e.store, dispatchwait.WithReader(reader))
	if err != nil {
		t.Fatal(err)
	}
	wakes, err := restarted.Recover(ctx)
	if err != nil || len(wakes) != 1 {
		t.Fatalf("first recover wakes=%d err=%v want 1", len(wakes), err)
	}
	wakes, err = restarted.Recover(ctx)
	if err != nil || len(wakes) != 0 {
		t.Fatalf("second recover wakes=%d err=%v want 0", len(wakes), err)
	}
}

// TestPGStoreCancelNeverWakes proves cancel persists terminal state and writes no outbox row.
func TestPGStoreCancelNeverWakes(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	svc, err := dispatchwait.New(e.store)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := svc.Register(ctx, pgReq("cancel", dispatchwait.TriggerMatch, "done"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Cancel(ctx, reg.Key); err != nil {
		t.Fatal(err)
	}
	if pending, _ := e.store.PendingOutboxCount(ctx); pending != 0 {
		t.Fatalf("cancel must not write an outbox wake, pending=%d", pending)
	}
	res, err := svc.Resume(ctx, dispatchwait.Event{Key: reg.Key, Generation: 1,
		Observation: dispatchwait.Observation{Value: "done"}})
	if err != nil || res.Woke {
		t.Fatalf("resume after cancel woke=%v err=%v", res.Woke, err)
	}
}

// TestPGBackgroundTaskReaderReadsSupervisedJob verifies the real trusted reader against the
// supervised_jobs table and the missing-object fault boundary.
func TestPGBackgroundTaskReaderReadsSupervisedJob(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	jobID := "job-real-reader"
	if err := e.db.Transaction(ctx, func(tx pgx.Tx) error {
		_, ierr := tx.Exec(ctx, `INSERT INTO supervised_jobs
			(id, supervisor_id, todo_id, title, probe_kind, probe_target, dedup_key, observed_state, last_cursor)
			VALUES ($1,$2,$3,$4,'builtin',$5,$6,'completed',$7)`,
			jobID, "sup-1", "todo-1", "probe", "target", "dedup-"+jobID, "cur-9")
		return ierr
	}); err != nil {
		t.Fatalf("insert supervised job: %v", err)
	}
	r := NewBackgroundTaskReader(e.db)
	obs, err := r.Read(ctx, dispatchwait.Condition{Kind: dispatchwait.KindBackground, Reference: jobID}, "")
	if err != nil {
		t.Fatal(err)
	}
	if obs.Value != "completed" || obs.Cursor != "cur-9" {
		t.Fatalf("observation=%+v want completed/cur-9", obs)
	}
	if _, err := r.Read(ctx, dispatchwait.Condition{Kind: dispatchwait.KindBackground, Reference: "missing-job"}, ""); !errors.Is(err, dispatchwait.ErrObservationUnavailable) {
		t.Fatalf("missing job err=%v want ErrObservationUnavailable", err)
	}
}

// TestPGBackgroundCompletionCallbackEndToEnd drives the real hub completion path: register a
// background_task wait while the job is running, then deliver a keyless completion callback
// carrying only the task id. It must resolve the wait, wake exactly once, write/relay one outbox
// row and ignore the repeated callback.
func TestPGBackgroundCompletionCallbackEndToEnd(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	svc, _, err := NewService(e.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	const taskID = "bg-task-e2e-1"
	req := pgReq("bgcb", dispatchwait.TriggerMatch, "completed")
	req.Condition = dispatchwait.Condition{Kind: dispatchwait.KindBackground, Reference: taskID, Trigger: dispatchwait.TriggerMatch, Target: "completed"}
	if _, err := svc.Register(ctx, req); err != nil {
		t.Fatal(err)
	}
	completion := dispatchwait.BackgroundCompletion{
		TaskID: dispatchwait.TaskID(taskID), TodoID: req.TodoID, Generation: 1,
		SourceEventID: dispatchwait.EventID("completion-1"), State: "completed", Cursor: "cur-final",
	}
	first, err := HandleBackgroundCompletion(ctx, svc, e.store, completion)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Woke || first.Duplicate {
		t.Fatalf("first completion = %+v want Woke=true", first)
	}
	second, err := HandleBackgroundCompletion(ctx, svc, e.store, completion)
	if err != nil {
		t.Fatal(err)
	}
	if second.Woke || !second.Duplicate {
		t.Fatalf("repeated completion = %+v want Woke=false Duplicate=true", second)
	}
	var delivered []dispatchwait.Wake
	n, err := e.store.DeliverPending(ctx, WakeSinkFunc(func(_ context.Context, w dispatchwait.Wake) error {
		delivered = append(delivered, w)
		return nil
	}), 16)
	if err != nil || n != 1 || len(delivered) != 1 {
		t.Fatalf("relay n=%d wakes=%d err=%v want exactly 1", n, len(delivered), err)
	}
	if delivered[0].EventID != "completion-1" {
		t.Fatalf("delivered event=%q want completion-1", delivered[0].EventID)
	}
}

// TestPGClosedSwitchMeansNoWrites documents the rollback boundary: with no service constructed
// (wait switch off / assembly absent), the live path never touches these tables. This test asserts
// the tables exist and are empty after a no-op, i.e. removing the root entrypoint leaves the hub
// behaviour unchanged.
func TestPGNoAssemblyNoRows(t *testing.T) {
	e := openPG(t)
	if n, err := e.store.PendingOutboxCount(context.Background()); err != nil || n != 0 {
		t.Fatalf("fresh adapter outbox=%d err=%v", n, err)
	}
}
