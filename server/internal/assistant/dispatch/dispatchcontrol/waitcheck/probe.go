package waitcheck

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/settings/dispatchcatalog"
	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// History is the read-only data source for the production bgjob poll. It never writes
// supervised_jobs and never calls JobSignal: the production Module.round/poll owns observing the
// snapshot, persisting the completed state and emitting the Completed notification once. The
// snapshot slice is swapped under mu because the registered bgjob loop may call JobSnapshots
// concurrently with the test advancing the fixture.
type History struct {
	mu    sync.RWMutex
	snaps []bgjobwire.JobSnapshot
	wakes chan string
}

func NewHistory() *History {
	return &History{
		snaps: []bgjobwire.JobSnapshot{{JobKey: "logs", State: bgjobwire.StateRunning, Cursor: "c1"}},
		wakes: make(chan string, 8),
	}
}

func (h *History) setSnapshots(snaps []bgjobwire.JobSnapshot) {
	h.mu.Lock()
	h.snaps = snaps
	h.mu.Unlock()
}

func (h *History) JobSnapshots(context.Context) []bgjobwire.JobSnapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]bgjobwire.JobSnapshot(nil), h.snaps...)
}
func (h *History) JobWakes() <-chan string { return h.wakes }

func WriterLease(t *testing.T, database *db.DB) {
	ctx := t.Context()
	lease, err := database.AcquireManagerWriterLease(ctx, "e2e-probe", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	database.SetWriterLease(lease)
	t.Cleanup(func() { database.SetWriterLease(nil) })
}

// Probe runs the production poll, wait state machine and outbox. The fake Hub
// proves sends only, never node acceptance, a model turn or a service receipt.
func Probe(t *testing.T, database *db.DB, todo string, reg *seam.Registry, hist *History, callerCtx context.Context,
	submit func(json.RawMessage) proto.ToolResult, drain func(), waitFor func(testing.TB, string, func() bool), cleared func() bool,
	sends func() []map[string]any, modelRequests func() int) {
	ctx := t.Context()
	modelBaseline := modelRequests()
	beforeWakes := len(sends())
	loopCtx, cancelLoop := context.WithCancel(ctx)
	defer cancelLoop()
	reg.StartLoops(loopCtx)

	register := func(source string) string {
		t.Helper()
		args, err := json.Marshal(map[string]any{
			"title": "probe " + source, "probe_kind": "builtin", "probe_target": "kb_history",
			"probe_spec": map[string]string{"source": source}, "todo_id": todo, "shadow": false, "enabled": true,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, ok, err := reg.RunTool(callerCtx, "bgjob_register", args)
		if err != nil || !ok {
			t.Fatalf("bgjob_register ok=%v err=%v out=%s", ok, err, out)
		}
		var job bgjobwire.Job
		if err := json.Unmarshal([]byte(out), &job); err != nil {
			t.Fatal(err)
		}
		if job.ID == "" || job.SupervisorID != "conv1" || string(job.TodoID) != todo || job.Shadow || !job.Enabled {
			t.Fatalf("registration not bound correctly: %+v", job)
		}
		return string(job.ID)
	}
	jobID := register("logs")
	waitArgs := json.RawMessage(`{"reason":"probe completion","background_task":"` + jobID + `","until":"1h"}`)
	if res := submit(waitArgs); !res.IsError {
		t.Fatal("dispatch off must reject a new background wait")
	}

	if err := database.PutSetting(ctx, dispatchcatalog.DispatchModeKey,
		json.RawMessage(`{"mode":"shadow","provider":"dispatch-policy","wait":true}`)); err != nil {
		t.Fatal(err)
	}
	res := submit(waitArgs)
	if res.IsError {
		t.Fatal(res)
	}
	drain()
	waitFor(t, "durable dispatch_wait open row", func() bool {
		var n int64
		return database.QueryRow(ctx,
			`SELECT count(*) FROM dispatch_wait_records WHERE outcome='' AND condition->>'reference'=$1`, jobID).
			Scan(&n) == nil && n == 1
	})

	// Close the switch after the durable intent exists. The already-registered wait must still
	// be processed; a brand-new wait (no pending review short-circuit) must be refused later.
	if err := database.PutSetting(ctx, dispatchcatalog.DispatchModeKey, json.RawMessage(`{"mode":"off"}`)); err != nil {
		t.Fatal(err)
	}
	second := register("logs2")
	if second == jobID {
		t.Fatal("second registration reused the first job")
	}

	// The read-only source advances to completion; a wake hint drives the same production round
	// the 5s loop would run (source-scoped due query), so no test code marks the job complete.
	hist.setSnapshots([]bgjobwire.JobSnapshot{{JobKey: "logs", State: bgjobwire.StateCompleted, Cursor: "c2"}})
	hist.wakes <- "logs"

	waitFor(t, "one Hub send to execution session", func() bool {
		return len(sends()) == beforeWakes+1
	})
	drain()
	if got := len(sends()); got != beforeWakes+1 {
		t.Fatalf("agent wakes = %d want %d", got, beforeWakes+1)
	}
	last := sends()[beforeWakes]
	if sid, _ := last["session_id"].(string); sid != "s1" {
		t.Fatalf("wake destination session = %q want s1 (the bound execution worker)", sid)
	}

	waitFor(t, "parking cleared after one wake", cleared)
	// Now, with the switch off and no pending review, a genuinely NEW background wait is refused.
	newJobArgs := json.RawMessage(`{"reason":"second job","background_task":"` + second + `","until":"1h"}`)
	if res := submit(newJobArgs); !res.IsError {
		t.Fatalf("off switch must reject a NEW background wait for a different job: %+v", res)
	}

	var waitKey string
	if err := database.QueryRow(ctx,
		`SELECT key FROM dispatch_wait_records WHERE condition->>'reference'=$1 ORDER BY registered_at DESC LIMIT 1`, jobID).
		Scan(&waitKey); err != nil {
		t.Fatal(err)
	}
	var receipt string
	found, err := database.Setting(ctx, "assistant.dispatch_wake.v1/"+waitKey, &receipt)
	if err != nil || !found || receipt == "" {
		t.Fatalf("durable wake receipt missing found=%v err=%v", found, err)
	}
	waitFor(t, "poll notification and outbox persisted", func() bool {
		var notified bool
		var pending, delivered int
		err := database.QueryRow(ctx, `SELECT completed_notified_at IS NOT NULL,
(SELECT count(*) FROM dispatch_wait_wake_outbox WHERE delivered_at IS NULL),
(SELECT count(*) FROM dispatch_wait_wake_outbox WHERE key=$2 AND delivered_at IS NOT NULL)
FROM supervised_jobs WHERE id=$1`, jobID, waitKey).Scan(&notified, &pending, &delivered)
		if err != nil {
			t.Fatal(err)
		}
		return notified && pending == 0 && delivered == 1
	})

	due, err := database.DueSupervisedJobs(ctx, time.Now().Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range due {
		if string(j.ID) == jobID {
			t.Fatal("completed+notified job is due for another production poll")
		}
	}
	drain()
	if got := len(sends()); got != beforeWakes+1 {
		t.Fatalf("after a later due-scan agent wakes = %d want %d", got, beforeWakes+1)
	}
	if got := modelRequests() - modelBaseline; got != 0 {
		t.Fatalf("model HTTP requests during register/poll/wait/sweep = %d want 0", got)
	}
}
