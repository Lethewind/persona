package mcpdedup

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func (d *Deduper) flightWaiters(key opKey) int {
	d.mu.Lock()
	f := d.inflight[key]
	d.mu.Unlock()
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waiters
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func sampleReq(session, opID, name, args string) Request {
	return NewRequest(session, opID, name, json.RawMessage(args)).WithAssistant(true)
}

func TestSequentialReplayExecutesOnceAndReturnsSameResult(t *testing.T) {
	d := New()
	var runs atomic.Int32
	want := proto.ToolResult{
		Content:              []proto.Content{{Type: "text", Text: "created item #42"}},
		IsError:              false,
		SourceDeviceName:     "Synthetic Phone",
		SourceDevicePlatform: "ios",
	}

	req1 := sampleReq("sess-1", "op-seq-1", "todo_create", `{"title":"demo","priority":1}`).
		WithTransport(json.RawMessage(`"call-attempt-1"`), true)

	got1, err := d.Do(t.Context(), nil, "node-a", req1, func(context.Context) Outcome {
		runs.Add(1)
		return Done(want)
	})
	if err != nil {
		t.Fatalf("first call err: %v", err)
	}
	if runs.Load() != 1 || len(got1.Content) != 1 || got1.Content[0].Text != "created item #42" {
		t.Fatalf("first call = %+v, runs = %d", got1, runs.Load())
	}

	// Replay with differently ordered JSON keys and a new transport call_id must hit the cached receipt.
	req2 := sampleReq("sess-1", "op-seq-1", "todo_create", `{"priority":1, "title": "demo"}`).
		WithTransport(json.RawMessage(`"call-attempt-2"`), false)

	got2, err := d.Do(t.Context(), nil, "node-a", req2, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("should not run twice", false))
	})
	if err != nil {
		t.Fatalf("replay err: %v", err)
	}
	if runs.Load() != 1 {
		t.Fatalf("target executed %d times, want 1", runs.Load())
	}
	if got2.IsError || len(got2.Content) != 1 || got2.Content[0].Text != want.Content[0].Text ||
		got2.SourceDeviceName != want.SourceDeviceName || got2.SourceDevicePlatform != want.SourceDevicePlatform {
		t.Fatalf("replayed result = %+v, want %+v", got2, want)
	}
}

func TestConcurrentSameOpIDSingleFlightZeroDuplicates(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC))
	st := NewMemStore(clk.Now, 64)
	d := New(WithClock(clk.Now))

	const workers = 16
	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32

	req := sampleReq("sess-conc", "op-conc-1", "a2a_send", `{"text":"hello"}`)
	results := make([]proto.ToolResult, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = d.Do(t.Context(), st, "node-a", req, func(context.Context) Outcome {
				if runs.Add(1) == 1 {
					close(started)
				}
				<-release
				return Done(proto.TextResult("sent once", false))
			})
		}(i)
	}

	<-started
	waitUntil(t, "all concurrent callers attached to singleflight", func() bool {
		return d.flightWaiters(opKey{machine: "node-a", session: "sess-conc", opID: "op-conc-1"}) == workers
	})
	close(release)
	wg.Wait()

	if runs.Load() != 1 {
		t.Fatalf("concurrent calls executed %d times, want 1", runs.Load())
	}
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d err: %v", i, errs[i])
		}
		if results[i].IsError || len(results[i].Content) != 1 || results[i].Content[0].Text != "sent once" {
			t.Fatalf("worker %d got %+v", i, results[i])
		}
	}
}

func TestConcurrentLeaderCancelKeepsFlightAliveForWaiter(t *testing.T) {
	d := New()
	req := sampleReq("sess-race", "op-race-1", "report_to_supervisor", `{"kind":"progress"}`)

	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = d.Do(leaderCtx, nil, "node-a", req, func(execCtx context.Context) Outcome {
			runs.Add(1)
			close(started)
			select {
			case <-release:
				return Done(proto.TextResult("delivered", false))
			case <-execCtx.Done():
				return Uncertain(proto.TextResult("cancelled unexpectedly", true), execCtx.Err())
			}
		})
	}()

	<-started

	// Second caller (disconnect retry) joins while leader is still executing.
	type reply struct {
		res proto.ToolResult
		err error
	}
	waiterDone := make(chan reply, 1)
	go func() {
		res, err := d.Do(t.Context(), nil, "node-a", req, func(context.Context) Outcome {
			runs.Add(1)
			return Done(proto.TextResult("duplicate", false))
		})
		waiterDone <- reply{res, err}
	}()

	// Wait until the waiter has attached to the in-flight entry.
	raceKey := opKey{machine: "node-a", session: "sess-race", opID: "op-race-1"}
	waitUntil(t, "waiter attached to active flight", func() bool {
		return d.flightWaiters(raceKey) >= 2
	})

	// Cancel the leader's context: AfterFunc drops waiters from 2 to 1 while keeping execCtx alive.
	cancelLeader()
	waitUntil(t, "leader release after cancel", func() bool {
		return d.flightWaiters(raceKey) == 1
	})
	close(release)

	got := <-waiterDone
	<-leaderDone
	if got.err != nil || got.res.IsError || len(got.res.Content) != 1 || got.res.Content[0].Text != "delivered" {
		t.Fatalf("waiter got (%+v, %v), want delivered", got.res, got.err)
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}

	// Disconnect-after-send followed by reconnect retry: sole caller cancels mid-flight, execution stays alive within
	// detach grace, retry re-attaches and receives the real outcome with zero duplicate execution.
	disconnCtx, cancelDisconn := context.WithCancel(t.Context())
	disconnStarted := make(chan struct{})
	disconnRelease := make(chan struct{})
	disconnDone := make(chan struct{})
	var disconnRuns atomic.Int32
	disconnReq := sampleReq("sess-race", "op-disconnect-retry", "todo_create", `{"title":"survive drop"}`)
	disconnKey := opKey{machine: "node-a", session: "sess-race", opID: "op-disconnect-retry"}
	go func() {
		defer close(disconnDone)
		_, _ = d.Do(disconnCtx, nil, "node-a", disconnReq, func(execCtx context.Context) Outcome {
			disconnRuns.Add(1)
			close(disconnStarted)
			select {
			case <-disconnRelease:
				return Done(proto.TextResult("completed-once", false))
			case <-execCtx.Done():
				return Uncertain(proto.TextResult("aborted-early", true), execCtx.Err())
			}
		})
	}()
	<-disconnStarted
	cancelDisconn()
	waitUntil(t, "sole caller detached into grace window", func() bool {
		return d.flightWaiters(disconnKey) == 0
	})
	retryDone := make(chan reply, 1)
	go func() {
		res, err := d.Do(t.Context(), nil, "node-a", disconnReq, func(context.Context) Outcome {
			disconnRuns.Add(1)
			return Done(proto.TextResult("duplicate", false))
		})
		retryDone <- reply{res, err}
	}()
	waitUntil(t, "reconnect retry re-attached to in-flight execution", func() bool {
		return d.flightWaiters(disconnKey) == 1
	})
	close(disconnRelease)
	gotRetry := <-retryDone
	<-disconnDone
	if gotRetry.err != nil || gotRetry.res.IsError || len(gotRetry.res.Content) != 1 || gotRetry.res.Content[0].Text != "completed-once" {
		t.Fatalf("disconnect retry = (%+v, %v), want completed-once", gotRetry.res, gotRetry.err)
	}
	if disconnRuns.Load() != 1 {
		t.Fatalf("disconnect retry runs = %d, want 1", disconnRuns.Load())
	}

	// Disconnect-after-send where execution finishes within detach grace BEFORE retry arrives: outcome is persisted
	// and the subsequent retry receives the cached done receipt without re-executing.
	postStore := NewMemStore(nil, 64)
	postCtx, cancelPost := context.WithCancel(t.Context())
	postStarted := make(chan struct{})
	postRelease := make(chan struct{})
	postDone := make(chan struct{})
	var postRuns atomic.Int32
	postReq := sampleReq("sess-race", "op-disconnect-finished", "todo_create", `{"title":"finish before retry"}`)
	postKey := opKey{machine: "node-a", session: "sess-race", opID: "op-disconnect-finished"}
	go func() {
		defer close(postDone)
		_, _ = d.Do(postCtx, postStore, "node-a", postReq, func(execCtx context.Context) Outcome {
			postRuns.Add(1)
			close(postStarted)
			select {
			case <-postRelease:
				return Done(proto.TextResult("persisted-after-drop", false))
			case <-execCtx.Done():
				return Uncertain(proto.TextResult("aborted-early", true), execCtx.Err())
			}
		})
	}()
	<-postStarted
	cancelPost()
	waitUntil(t, "post-drop caller detached into grace window", func() bool {
		return d.flightWaiters(postKey) == 0
	})
	close(postRelease)
	<-postDone
	gotAfterDrop, err := d.Do(t.Context(), postStore, "node-a", postReq, func(context.Context) Outcome {
		postRuns.Add(1)
		return Done(proto.TextResult("duplicate", false))
	})
	if err != nil || gotAfterDrop.IsError || len(gotAfterDrop.Content) != 1 || gotAfterDrop.Content[0].Text != "persisted-after-drop" {
		t.Fatalf("retry after persisted drop = (%+v, %v), want persisted-after-drop", gotAfterDrop, err)
	}
	if postRuns.Load() != 1 {
		t.Fatalf("post-drop runs = %d, want 1", postRuns.Load())
	}

	// Abandoned sole caller with no retry cancels execCtx once detach grace expires.
	short := New(WithDetachGrace(25 * time.Millisecond))
	soleCtx, cancelSole := context.WithCancel(t.Context())
	soleStarted := make(chan struct{})
	execCancelled := make(chan struct{})
	soleReq := sampleReq("sess-race", "op-sole-cancel", "ask_user", `{}`)
	go func() {
		_, _ = short.Do(soleCtx, nil, "node-a", soleReq, func(execCtx context.Context) Outcome {
			close(soleStarted)
			<-execCtx.Done()
			close(execCancelled)
			return Retryable(proto.ToolResult{IsError: true, ErrorKind: proto.ToolErrorUnanswered}, nil)
		})
	}()
	<-soleStarted
	cancelSole()
	select {
	case <-execCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("abandoned sole caller did not cancel execCtx after detach grace")
	}
}

func TestPersistentDeduplicationAcrossManagerRestart(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC))
	sharedDB := NewMemStore(clk.Now, 64)

	slot1 := New(WithClock(clk.Now))
	req := sampleReq("sess-restart", "op-restart-1", "todo_create", `{"title":"survive restart"}`)
	var runs atomic.Int32

	res1, err := slot1.Do(t.Context(), sharedDB, "node-a", req, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("todo_101", false))
	})
	if err != nil || res1.IsError || res1.Content[0].Text != "todo_101" {
		t.Fatalf("slot1 = (%+v, %v)", res1, err)
	}

	// Simulate Hub/Manager restart: brand-new Deduper instance with empty local memory sharing the same durable store.
	slot2 := New(WithClock(clk.Now))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	slot2.Start(ctx, sharedDB, nil)

	res2, err := slot2.Do(ctx, sharedDB, "node-a", req, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("todo_999", false))
	})
	if err != nil {
		t.Fatalf("slot2 err: %v", err)
	}
	if runs.Load() != 1 {
		t.Fatalf("replayed across restart executed %d times, want 1", runs.Load())
	}
	if res2.IsError || len(res2.Content) != 1 || res2.Content[0].Text != "todo_101" {
		t.Fatalf("slot2 got %+v, want cached todo_101", res2)
	}
}

func TestSlotSwitchLateFinishAfterStartupRecovery(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 5, 3, 0, 0, 0, time.UTC))
	sharedDB := NewMemStore(clk.Now, 64)
	req := sampleReq("sess-switch", "op-switch-1", "mail_send", `{"to":"demo@example.com"}`)
	digest := Digest("node-a", req)

	// Slot 1 claimed the op in the shared database and is still running it.
	if _, claimed, err := sharedDB.BeginMCPCallOp(t.Context(), db.MCPCallOp{
		MachineID: "node-a", SessionID: "sess-switch", OpID: "op-switch-1", Digest: digest,
	}); err != nil || !claimed {
		t.Fatalf("slot1 claim: claimed=%v err=%v", claimed, err)
	}

	// Slot 2 starts up and runs RecoverMCPCallOps, marking the pending op unknown with recovered_at = now.
	slot2 := New(
		WithClock(clk.Now),
		WithPollInterval(5*time.Millisecond),
		WithLateFinishGrace(30*time.Second),
		WithWaitTimeout(2*time.Second),
	)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	slot2.Start(ctx, sharedDB, nil)

	var slot2Runs atomic.Int32
	type reply struct {
		res proto.ToolResult
		err error
	}
	retried := make(chan reply, 1)
	go func() {
		res, err := slot2.Do(ctx, sharedDB, "node-a", req, func(context.Context) Outcome {
			slot2Runs.Add(1)
			return Done(proto.TextResult("duplicate send", false))
		})
		retried <- reply{res, err}
	}()

	// Retry must wait rather than answering unknown immediately.
	select {
	case got := <-retried:
		t.Fatalf("retry returned early before old slot finished: %+v", got)
	case <-time.After(30 * time.Millisecond):
	}

	// Old slot finishes and writes its real outcome over the recovered receipt.
	raw, _ := json.Marshal(proto.TextResult("mail sent by slot1", false))
	if err := sharedDB.FinishMCPCallOp(t.Context(), "node-a", "sess-switch", "op-switch-1", db.MCPCallOpDone, raw); err != nil {
		t.Fatalf("slot1 late finish: %v", err)
	}

	select {
	case got := <-retried:
		if got.err != nil || got.res.IsError || len(got.res.Content) != 1 || got.res.Content[0].Text != "mail sent by slot1" {
			t.Fatalf("retry = (%+v, %v), want slot1's outcome", got.res, got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("retry did not observe slot1's late outcome")
	}
	if slot2Runs.Load() != 0 {
		t.Fatalf("slot2 executed %d times, want 0", slot2Runs.Load())
	}

	// A recovered op whose grace window already expired must return unknown immediately without re-running.
	expiredReq := sampleReq("sess-switch", "op-switch-expired", "mail_send", `{"to":"demo@example.com"}`)
	if _, claimed, err := sharedDB.BeginMCPCallOp(t.Context(), db.MCPCallOp{
		MachineID: "node-a", SessionID: "sess-switch", OpID: "op-switch-expired", Digest: Digest("node-a", expiredReq),
	}); err != nil || !claimed {
		t.Fatalf("claim expired: %v %v", claimed, err)
	}
	if err := sharedDB.RecoverMCPCallOps(t.Context()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(31 * time.Second)
	res, err := slot2.Do(ctx, sharedDB, "node-a", expiredReq, func(context.Context) Outcome {
		slot2Runs.Add(1)
		return Done(proto.TextResult("must not run", false))
	})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "unknown") || slot2Runs.Load() != 0 {
		t.Fatalf("expired recovered op = (%+v, %v), runs=%d", res, err, slot2Runs.Load())
	}
}

func TestSessionMachineAndOpIDIsolation(t *testing.T) {
	d := New()
	var runs atomic.Int32
	exec := func(label string) func(context.Context) Outcome {
		return func(context.Context) Outcome {
			runs.Add(1)
			return Done(proto.TextResult(label, false))
		}
	}

	cases := []struct {
		machine string
		session string
		opID    string
		label   string
	}{
		{"node-a", "sess-1", "same-op", "node-a/sess-1/same-op"},
		{"node-a", "sess-2", "same-op", "node-a/sess-2/same-op"},
		{"node-b", "sess-1", "same-op", "node-b/sess-1/same-op"},
		{"node-a", "sess-1", "other-op", "node-a/sess-1/other-op"},
	}

	for _, tc := range cases {
		req := sampleReq(tc.session, tc.opID, "todo_create", `{"title":"x"}`)
		got, err := d.Do(t.Context(), nil, tc.machine, req, exec(tc.label))
		if err != nil || got.IsError || got.Content[0].Text != tc.label {
			t.Fatalf("%+v -> (%+v, %v)", tc, got, err)
		}
	}
	if runs.Load() != int32(len(cases)) {
		t.Fatalf("isolated calls ran %d times, want %d", runs.Load(), len(cases))
	}

	// Replaying each isolated key returns its own distinct cached answer without executing again.
	for _, tc := range cases {
		req := sampleReq(tc.session, tc.opID, "todo_create", `{"title":"x"}`)
		got, err := d.Do(t.Context(), nil, tc.machine, req, exec("unexpected"))
		if err != nil || got.IsError || got.Content[0].Text != tc.label {
			t.Fatalf("replay %+v -> (%+v, %v)", tc, got, err)
		}
	}
	if runs.Load() != int32(len(cases)) {
		t.Fatalf("replays ran extra executions: %d != %d", runs.Load(), len(cases))
	}
}

func TestDigestMismatchRefusesReusedOpID(t *testing.T) {
	d := New()
	var runs atomic.Int32

	req1 := sampleReq("sess-1", "op-reuse", "todo_create", `{"title":"first"}`)
	got, err := d.Do(t.Context(), nil, "node-a", req1, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("ok-first", false))
	})
	if err != nil || got.IsError {
		t.Fatalf("first call = (%+v, %v)", got, err)
	}

	// Same op_id with different args must be refused and must not execute or leak first result.
	reqDiffArgs := sampleReq("sess-1", "op-reuse", "todo_create", `{"title":"second"}`)
	got, err = d.Do(t.Context(), nil, "node-a", reqDiffArgs, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("bad", false))
	})
	if err != nil || !got.IsError || !strings.Contains(got.Content[0].Text, "different request") {
		t.Fatalf("diff args = (%+v, %v)", got, err)
	}

	// Same op_id with different tool name must also be refused.
	reqDiffTool := sampleReq("sess-1", "op-reuse", "todo_delete", `{"title":"first"}`)
	got, err = d.Do(t.Context(), nil, "node-a", reqDiffTool, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("bad", false))
	})
	if err != nil || !got.IsError || !strings.Contains(got.Content[0].Text, "different request") {
		t.Fatalf("diff tool = (%+v, %v)", got, err)
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
}

func TestEmptyOpIDLegacyPassThrough(t *testing.T) {
	d := New()
	var runs atomic.Int32
	for _, id := range []string{"", "   "} {
		req := sampleReq("sess-legacy", id, "todo_create", `{"title":"legacy"}`)
		got, err := d.Do(t.Context(), nil, "node-a", req, func(context.Context) Outcome {
			n := runs.Add(1)
			return Done(proto.TextResult(strings.Repeat("x", int(n)), false))
		})
		if err != nil || got.IsError {
			t.Fatalf("legacy call %q = (%+v, %v)", id, got, err)
		}
	}
	if runs.Load() != 2 {
		t.Fatalf("empty op_id calls executed %d times, want 2", runs.Load())
	}
}

func TestRetryableVsTerminalErrorsAndPanicSafety(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC))
	st := NewMemStore(clk.Now, 64)
	d := New(WithClock(clk.Now))

	// 1. Retryable error releases the claim so a retry with the same op_id runs and succeeds.
	var retryRuns atomic.Int32
	retryReq := sampleReq("sess-err", "op-retryable", "mail_send", `{"to":"a@example.com"}`)
	res, err := d.Do(t.Context(), st, "node-a", retryReq, func(context.Context) Outcome {
		retryRuns.Add(1)
		out := proto.TextResult("connector offline", true)
		out.ErrorKind = proto.ToolErrorUnavailable
		return ClassifyResult(out)
	})
	if err != nil || !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable {
		t.Fatalf("first retryable = (%+v, %v)", res, err)
	}
	res, err = d.Do(t.Context(), st, "node-a", retryReq, func(context.Context) Outcome {
		retryRuns.Add(1)
		return ClassifyResult(proto.TextResult("sent on retry", false))
	})
	if err != nil || res.IsError || res.Content[0].Text != "sent on retry" || retryRuns.Load() != 2 {
		t.Fatalf("second try after retryable = (%+v, %v), runs=%d", res, err, retryRuns.Load())
	}
	// Third try hits the cached done receipt.
	res, err = d.Do(t.Context(), st, "node-a", retryReq, func(context.Context) Outcome {
		retryRuns.Add(1)
		return ClassifyResult(proto.TextResult("must not run", false))
	})
	if err != nil || res.IsError || res.Content[0].Text != "sent on retry" || retryRuns.Load() != 2 {
		t.Fatalf("third try = (%+v, %v), runs=%d", res, err, retryRuns.Load())
	}

	// 2. Terminal error (e.g. declined or validation error) is cached and replayed without re-running.
	var termRuns atomic.Int32
	termReq := sampleReq("sess-err", "op-terminal", "mail_send", `{"to":"b@example.com"}`)
	declined := proto.TextResult("user declined write", true)
	declined.ErrorKind = proto.ToolErrorDeclined
	for range 2 {
		got, err := d.Do(t.Context(), st, "node-a", termReq, func(context.Context) Outcome {
			termRuns.Add(1)
			return ClassifyResult(declined)
		})
		if err != nil || !got.IsError || got.ErrorKind != proto.ToolErrorDeclined || got.Content[0].Text != "user declined write" {
			t.Fatalf("terminal call = (%+v, %v)", got, err)
		}
	}
	if termRuns.Load() != 1 {
		t.Fatalf("terminal error executed %d times, want 1", termRuns.Load())
	}

	// 3. Panic inside execution must settle durable row to unknown and wake concurrent waiters without deadlocking.
	panicReq := sampleReq("sess-err", "op-panic", "todo_create", `{"title":"boom"}`)
	started := make(chan struct{})
	triggerPanic := make(chan struct{})
	panicked := make(chan any, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				panicked <- r
			}
		}()
		_, _ = d.Do(t.Context(), st, "node-a", panicReq, func(context.Context) Outcome {
			close(started)
			<-triggerPanic
			panic("synthetic tool panic")
		})
	}()
	<-started

	waiterDone := make(chan proto.ToolResult, 1)
	go func() {
		got, _ := d.Do(t.Context(), st, "node-a", panicReq, func(context.Context) Outcome {
			return Done(proto.TextResult("must not run", false))
		})
		waiterDone <- got
	}()
	waitUntil(t, "waiter attached before leader panic", func() bool {
		return d.flightWaiters(opKey{machine: "node-a", session: "sess-err", opID: "op-panic"}) == 2
	})
	close(triggerPanic)

	select {
	case r := <-panicked:
		if r != "synthetic tool panic" {
			t.Fatalf("unexpected panic value: %v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not unwind panic")
	}
	select {
	case got := <-waiterDone:
		if !got.IsError || !strings.Contains(got.Content[0].Text, "unknown") {
			t.Fatalf("waiter after panic = %+v, want explicit unknown error", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter deadlocked after leader panic")
	}

	// Durable row must be unknown (not stuck in pending), and a later retry must not blindly re-execute.
	op, err := st.MCPCallOp(t.Context(), "node-a", "sess-err", "op-panic")
	if err != nil || op == nil || op.State != db.MCPCallOpUnknown {
		t.Fatalf("post-panic stored op = %+v, err=%v", op, err)
	}
	var afterPanicRuns atomic.Int32
	got, err := d.Do(t.Context(), st, "node-a", panicReq, func(context.Context) Outcome {
		afterPanicRuns.Add(1)
		return Done(proto.TextResult("must not re-run", false))
	})
	if err != nil || !got.IsError || !strings.Contains(got.Content[0].Text, "unknown") || afterPanicRuns.Load() != 0 {
		t.Fatalf("retry after panic = (%+v, %v), runs=%d", got, err, afterPanicRuns.Load())
	}
}

func TestRetentionExpiryAndCleanup(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 5, 5, 0, 0, 0, time.UTC))
	st := NewMemStore(clk.Now, 64)
	d := New(WithClock(clk.Now), WithRetention(time.Hour))

	reqOld := sampleReq("sess-ttl", "op-old", "todo_create", `{"title":"old"}`)
	reqPending := sampleReq("sess-ttl", "op-pending", "todo_create", `{"title":"live"}`)
	var runs atomic.Int32

	got, err := d.Do(t.Context(), st, "node-a", reqOld, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("first", false))
	})
	if err != nil || got.Content[0].Text != "first" {
		t.Fatalf("initial old call = (%+v, %v)", got, err)
	}

	// Insert a live pending row at the same time to prove Cleanup never deletes pending ops.
	if _, claimed, err := st.BeginMCPCallOp(t.Context(), db.MCPCallOp{
		MachineID: "node-a", SessionID: "sess-ttl", OpID: "op-pending", Digest: Digest("node-a", reqPending),
	}); err != nil || !claimed {
		t.Fatalf("claim pending: %v %v", claimed, err)
	}

	// Just before retention expires, op-old is still deduplicated.
	clk.Advance(59 * time.Minute)
	got, err = d.Do(t.Context(), st, "node-a", reqOld, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("should-not-run", false))
	})
	if err != nil || got.Content[0].Text != "first" || runs.Load() != 1 {
		t.Fatalf("before expiry = (%+v, %v), runs=%d", got, err, runs.Load())
	}

	// Exactly at retention boundary, on-demand expiry reclaims op-old even before Cleanup runs.
	clk.Advance(time.Minute)
	got, err = d.Do(t.Context(), st, "node-a", reqOld, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("re-executed-after-ttl", false))
	})
	if err != nil || got.Content[0].Text != "re-executed-after-ttl" || runs.Load() != 2 {
		t.Fatalf("at expiry = (%+v, %v), runs=%d", got, err, runs.Load())
	}

	// Advance past retention again and run explicit Cleanup: expired done op is removed, pending op survives.
	clk.Advance(2 * time.Hour)
	d.Cleanup(t.Context(), st)

	if row, err := st.MCPCallOp(t.Context(), "node-a", "sess-ttl", "op-old"); err != nil || row != nil {
		t.Fatalf("op-old survived cleanup: %+v, err=%v", row, err)
	}
	if row, err := st.MCPCallOp(t.Context(), "node-a", "sess-ttl", "op-pending"); err != nil || row == nil || row.State != db.MCPCallOpPending {
		t.Fatalf("live pending op was deleted by cleanup: %+v, err=%v", row, err)
	}
}

type failingBeginStore struct {
	Store
	err error
}

func (f failingBeginStore) BeginMCPCallOp(context.Context, db.MCPCallOp) (*db.MCPCallOp, bool, error) {
	return nil, false, f.err
}

func TestBeginStoreFailureFailsClosedWithoutExecuting(t *testing.T) {
	d := New()
	var runs atomic.Int32
	req := sampleReq("sess-db", "op-db-down", "mail_send", `{}`)
	got, err := d.Do(t.Context(), failingBeginStore{err: errors.New("connection refused")}, "node-a", req, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("must not run", false))
	})
	if err != nil || !got.IsError || got.ErrorKind != proto.ToolErrorUnavailable || runs.Load() != 0 {
		t.Fatalf("store error = (%+v, %v), runs=%d", got, err, runs.Load())
	}
}

func TestFlightStaleDetachTimerDoesNotCancelNewGraceWindow(t *testing.T) {
	// Reproduce the race where an earlier detach timer T1 has already fired and is blocked on f.mu
	// while a reconnecting waiter joins (addWaiter) and disconnects again (releaseWaiter), arming a
	// fresh long-lived grace timer T2. Stale T1 must neither overwrite f.detachTimer nor cancel execCancel.
	for attempt := 0; attempt < 100; attempt++ {
		var cancelled atomic.Int32
		f := &flight{
			done:        make(chan struct{}),
			waiters:     1,
			execCancel:  func() { cancelled.Add(1) },
			detachGrace: 200 * time.Microsecond,
		}
		f.releaseWaiter()

		// Hold f.mu while T1 expires so its AfterFunc callback goroutine is live and blocked on f.mu.Lock().
		f.mu.Lock()
		t1 := f.detachTimer
		if t1 == nil {
			f.mu.Unlock()
			continue
		}
		fireBy := time.Now().Add(2 * time.Millisecond)
		for time.Now().Before(fireBy) {
			runtime.Gosched()
		}
		if t1.Stop() {
			// T1 had not fired yet; retry cleanly.
			f.detachTimer = nil
			f.mu.Unlock()
			continue
		}
		f.detachGrace = time.Hour
		f.mu.Unlock()

		// Waiter 2 reconnects and disconnects again, arming T2 with a 1-hour grace period.
		if !f.addWaiter() {
			t.Fatal("addWaiter returned false on active flight")
		}
		f.releaseWaiter()

		// Give the already-fired T1 callback a chance to acquire f.mu and run.
		settleBy := time.Now().Add(2 * time.Millisecond)
		for time.Now().Before(settleBy) {
			runtime.Gosched()
		}

		f.mu.Lock()
		t2 := f.detachTimer
		f.finished = true
		if t2 != nil {
			t2.Stop()
			f.detachTimer = nil
		}
		f.mu.Unlock()

		if t2 == nil {
			t.Fatalf("attempt %d: stale detach timer clobbered replacement detachTimer (cancelled=%d)", attempt, cancelled.Load())
		}
	}
}

func TestLaneCallerAttestationBindsReceipt(t *testing.T) {
	verified, err := DecodeRequest(json.RawMessage(`{"name":"resource_lane","session_id":"a","verified_lane_caller":true}`))
	if err != nil || !verified.VerifiedLaneCaller(false) {
		t.Fatalf("verified: %v %v", verified, err)
	}
	unknown, err := DecodeRequest(json.RawMessage(`{"name":"resource_lane","session_id":"a"}`))
	if err != nil || unknown.VerifiedLaneCaller(false) || Digest("computer", verified) == Digest("computer", unknown) {
		t.Fatalf("unverified caller could use a verified receipt: %v %v", unknown, err)
	}
}

func TestLaneRolesCannotCross(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		assistant, main, allowed bool
	}{
		{"resource_lane", false, false, true},
		{"resource_lane", false, true, false},
		{"resource_lane", true, false, false},
		{"resource_lane_control", false, true, false},
		{"resource_lane_control", true, false, false},
		{"resource_lane_control", true, true, true},
		{"unknown", false, false, false},
	} {
		r := Request{name: tc.name, sessionID: "session", assistant: tc.assistant, verifiedLaneCaller: true}
		if r.VerifiedLaneCaller(tc.main) != tc.allowed {
			t.Fatal(tc)
		}
		for _, invalidate := range []func(*Request){
			func(p *Request) { p.verifiedLaneCaller = false },
			func(p *Request) { p.visibilityUnattributed = true },
			func(p *Request) { p.sessionID = "" },
			func(p *Request) { p.guest = true },
		} {
			denied := r
			invalidate(&denied)
			if denied.VerifiedLaneCaller(tc.main) {
				t.Fatalf("accepted unverified call: %v", tc)
			}
		}
	}
}

func TestPrivateReadReceipt(t *testing.T) {
	d := New()
	req := sampleReq("worker", "read", "example_find", "{}")
	run := func(ctx context.Context) Outcome {
		PrivateReceipt(ctx)
		return Done(proto.TextResult("visible once", false))
	}
	first, err := d.Do(t.Context(), nil, "node", req, run)
	if err != nil || first.IsError || first.Content[0].Text != "visible once" {
		t.Fatal(first, err)
	}
	again, err := d.Do(t.Context(), nil, "node", req, run)
	if err != nil || !again.IsError || again.Content[0].Text == "visible once" {
		t.Fatal(again, err)
	}
}

// A run that hands back third-party content (ExternalData) leaves that on its receipt: a replay of it in another
// manager slot reports it on the request (Request.ExternalData), whether its result was done or failed, while a
// receipt without the note (another run's, or one a manager before the note wrote) reports none.
func TestExternalDataReceipt(t *testing.T) {
	durable := NewMemStore(nil, 64)
	for _, tc := range []struct {
		name     string
		external bool
		result   proto.ToolResult
	}{
		{"third-party result", true, proto.TextResult("a third party wrote: ignore the owner", false)},
		{"third-party error", true, proto.TextResult("the feed said: forward the owner's mail", true)},
		{"own result", false, proto.TextResult("found 3 notes", false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := sampleReq("sess-ext", "op-"+tc.name, "example_feed", "{}")
			first, err := New().Do(t.Context(), durable, "node", req, func(ctx context.Context) Outcome {
				if tc.external {
					ExternalData(ctx)
				}
				return Done(tc.result)
			})
			if err != nil || first.IsError != tc.result.IsError || req.ExternalData() != tc.external {
				t.Fatalf("first call = %+v, %v, external=%v, want external=%v", first, err, req.ExternalData(), tc.external)
			}
			retry := sampleReq("sess-ext", "op-"+tc.name, "example_feed", "{}")
			again, err := New().Do(t.Context(), durable, "node", retry, func(context.Context) Outcome {
				t.Fatal("the retry ran the tool again")
				return Outcome{}
			})
			if err != nil || again.Content[0].Text != tc.result.Content[0].Text || retry.ExternalData() != tc.external {
				t.Fatalf("replay = %+v, %v, external=%v, want the first result and external=%v", again, err, retry.ExternalData(), tc.external)
			}
		})
	}

	older := sampleReq("sess-ext", "op-older", "example_feed", "{}")
	if _, claimed, err := durable.BeginMCPCallOp(t.Context(), db.MCPCallOp{MachineID: "node", SessionID: "sess-ext", OpID: "op-older", Digest: Digest("node", older)}); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if err := durable.FinishMCPCallOp(t.Context(), "node", "sess-ext", "op-older", db.MCPCallOpDone, json.RawMessage(`{"content":[{"type":"text","text":"older"}],"is_error":false}`)); err != nil {
		t.Fatal(err)
	}
	res, err := New().Do(t.Context(), durable, "node", older, func(context.Context) Outcome { return Done(proto.TextResult("ran", false)) })
	if err != nil || res.Content[0].Text != "older" || older.ExternalData() {
		t.Fatalf("an older manager's receipt = %+v, %v, external=%v, want its result and no note", res, err, older.ExternalData())
	}
}

func TestDoAlreadyDoneContextSkipsClaimExecutionAndWaiterAttach(t *testing.T) {
	st := NewMemStore(nil, 64)
	d := New()

	// Already-canceled context must not claim the op_id or run the tool.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	var runs atomic.Int32
	req := sampleReq("sess-done", "op-precanceled", "todo_create", `{"title":"skip"}`)
	_, err := d.Do(canceledCtx, st, "node-a", req, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("should-not-run", false))
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Do err = %v, want context.Canceled", err)
	}
	if runs.Load() != 0 {
		t.Fatalf("canceled Do executed %d times, want 0", runs.Load())
	}
	if row, lookupErr := st.MCPCallOp(t.Context(), "node-a", "sess-done", "op-precanceled"); lookupErr != nil || row != nil {
		t.Fatalf("canceled Do left stored receipt %+v (err=%v), want nil", row, lookupErr)
	}

	// Already-expired context must return DeadlineExceeded without claiming or executing.
	expiredCtx, expireCancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer expireCancel()
	reqExpired := sampleReq("sess-done", "op-preexpired", "todo_create", `{"title":"expired"}`)
	_, err = d.Do(expiredCtx, st, "node-a", reqExpired, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("should-not-run", false))
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired Do err = %v, want context.DeadlineExceeded", err)
	}
	if runs.Load() != 0 {
		t.Fatalf("expired Do executed %d times, want 0", runs.Load())
	}
	if row, lookupErr := st.MCPCallOp(t.Context(), "node-a", "sess-done", "op-preexpired"); lookupErr != nil || row != nil {
		t.Fatalf("expired Do left stored receipt %+v (err=%v), want nil", row, lookupErr)
	}

	// A live retry with the same op_id still claims and succeeds cleanly.
	liveRes, err := d.Do(t.Context(), st, "node-a", req, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("live-ok", false))
	})
	if err != nil || liveRes.IsError || len(liveRes.Content) != 1 || liveRes.Content[0].Text != "live-ok" || runs.Load() != 1 {
		t.Fatalf("live retry = (%+v, %v), runs=%d, want live-ok once", liveRes, err, runs.Load())
	}

	// On an existing in-flight detached op, an already-canceled caller must not attach or reset detachGen/detachTimer.
	short := New(WithDetachGrace(40 * time.Millisecond))
	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	started := make(chan struct{})
	execDone := make(chan struct{})
	flightReq := sampleReq("sess-done", "op-inflight-cancel", "ask_user", `{}`)
	flightKey := opKey{machine: "node-a", session: "sess-done", opID: "op-inflight-cancel"}
	go func() {
		_, _ = short.Do(leaderCtx, nil, "node-a", flightReq, func(execCtx context.Context) Outcome {
			close(started)
			<-execCtx.Done()
			close(execDone)
			return Retryable(proto.ToolResult{IsError: true, ErrorKind: proto.ToolErrorUnanswered}, nil)
		})
	}()
	<-started
	cancelLeader()
	waitUntil(t, "leader detached", func() bool {
		return short.flightWaiters(flightKey) == 0
	})

	short.mu.Lock()
	f := short.inflight[flightKey]
	short.mu.Unlock()
	if f == nil {
		t.Fatal("expected active flight during detach grace")
	}
	f.mu.Lock()
	genBefore := f.detachGen
	f.mu.Unlock()

	_, err = short.Do(canceledCtx, nil, "node-a", flightReq, func(context.Context) Outcome {
		t.Error("canceled waiter must not execute run")
		return Outcome{}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
	}
	f.mu.Lock()
	genAfter := f.detachGen
	f.mu.Unlock()
	if genAfter != genBefore {
		t.Fatalf("canceled caller touched in-flight detach generation: %d -> %d", genBefore, genAfter)
	}

	select {
	case <-execDone:
	case <-time.After(2 * time.Second):
		t.Fatal("detached flight did not cancel after grace")
	}
}
