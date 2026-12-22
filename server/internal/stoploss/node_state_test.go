package stoploss

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestNodeStateNMinus1LegacyManagerNoDeadlock(t *testing.T) {
	var st NodeState
	st.Reset()
	select {
	case <-st.ControlReady():
		t.Fatal("freshly reset stop-loss barrier must be armed")
	default:
	}

	// ApplyStateLoad(nil) racing ahead of node.info MUST keep barrier armed until ObserveManagerSync decides.
	st.ApplyStateLoad(nil)
	select {
	case <-st.ControlReady():
		t.Fatal("ApplyStateLoad(nil) before ObserveManagerSync must NOT release barrier prematurely")
	default:
	}

	// N-1 Manager without stoploss_sync_v1 -> immediate legacy release once node.info arrives.
	st.ObserveManagerSync(false)
	select {
	case <-st.ControlReady():
	default:
		t.Fatal("N-1 Manager without stoploss_sync_v1 must release barrier immediately")
	}
	if !st.Fence().IsLegacy() {
		t.Fatal("expected fence to be marked legacy")
	}
	if err := st.WaitReady(context.Background()); err != nil {
		t.Fatalf("WaitReady on legacy fence: %v", err)
	}
}

func TestNodeStateSyncEventAndSpoolFiltering(t *testing.T) {
	var st NodeState
	st.Reset()
	st.ObserveManagerSync(true)

	// Barrier stays armed while Manager supports stoploss_sync_v1 until snapshot arrives.
	select {
	case <-st.ControlReady():
		t.Fatal("stoploss_sync_v1 Manager must keep barrier armed until snapshot")
	default:
	}

	// Apply state.load snapshot with cancel directive on workflow todo:t-cancel.
	applied, rev := st.ApplyStateLoad(&proto.StopLossSnapshot{
		Revision:  10,
		MachineID: wireids.MachineID("m-1"),
		Directives: []proto.StopLossDirective{
			{ID: "sl-1", Scope: proto.StopLossScopeWorkflow, Target: "todo:t-cancel", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 10},
		},
	})
	if !applied || rev != 10 {
		t.Fatalf("ApplyStateLoad: applied=%v rev=%d", applied, rev)
	}
	select {
	case <-st.ControlReady():
	default:
		t.Fatal("ApplyStateLoad must close ControlReady")
	}

	lookup := func(sid string) (string, string, string, string) {
		if sid == "s-cancel" {
			return "todo:t-cancel", "dir-1", "claude", "sonnet"
		}
		return "todo:t-ok", "dir-1", "claude", "sonnet"
	}
	rawCancel := json.RawMessage(`{"session_id":"s-cancel","hook_event_name":"Stop"}`)
	rawOK := json.RawMessage(`{"session_id":"s-ok","hook_event_name":"Stop"}`)
	if st.AllowSpoolInput("hook", rawCancel, lookup) {
		t.Fatal("cancelled workflow hook spool entry must be rejected")
	}
	if !st.AllowSpoolInput("hook", rawOK, lookup) {
		t.Fatal("unaffected workflow hook spool entry must be allowed")
	}
	// Notify spool entries also parse session_id/todo_id/launcher/model and filter matching cancel directives.
	if st.AllowSpoolInput("notify", rawCancel, lookup) {
		t.Fatal("cancelled workflow notify spool entry must be rejected")
	}
	if st.AllowSpoolInput("notify", json.RawMessage(`{"todo_id":"t-cancel"}`), nil) {
		t.Fatal("cancelled todo_id notify spool entry must be rejected")
	}
	if !st.AllowSpoolInput("notify", rawOK, lookup) {
		t.Fatal("unaffected notify spool entry must be allowed")
	}

	// CheckStart blocks new starts matching active directives.
	if _, blocked := st.CheckStart("t-cancel", "", "claude", "sonnet", nil); !blocked {
		t.Fatal("CheckStart must block cancelled workflow")
	}
	if _, blocked := st.CheckStart("t-ok", "", "claude", "sonnet", nil); blocked {
		t.Fatal("CheckStart must allow unaffected workflow")
	}

	// HandleSync applies newer revision, triggers onApplied callback, and returns InterruptedIDs.
	callbackCalls := 0
	res, err := st.HandleSync(proto.StopLossSyncParams{
		Snapshot: proto.StopLossSnapshot{
			Revision:  11,
			MachineID: wireids.MachineID("m-1"),
			Directives: []proto.StopLossDirective{
				{ID: "sl-2", Scope: proto.StopLossScopeMachine, Target: "m-1", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 11},
			},
		},
	}, func() []string {
		callbackCalls++
		return []string{"s-a", "s-b"}
	})
	if err != nil || res.AppliedRevision != 11 || res.Interrupted != 2 || len(res.InterruptedIDs) != 2 || callbackCalls != 1 {
		t.Fatalf("HandleSync unexpected result: res=%+v err=%v calls=%d", res, err, callbackCalls)
	}

	// Stale and duplicate same-revision ControlLane events are ignored.
	for _, dupRev := range []int64{9, 11} {
		staleBytes, _ := json.Marshal(proto.StopLossSyncParams{Snapshot: proto.StopLossSnapshot{Revision: dupRev}})
		eventApplied := false
		if !st.HandleEvent(proto.EventStopLossSync, staleBytes, func() { eventApplied = true }) {
			t.Fatal("HandleEvent must recognize EventStopLossSync")
		}
		if eventApplied {
			t.Fatalf("stale/duplicate EventStopLossSync (rev=%d) must not invoke onApplied", dupRev)
		}
	}

	// SweepAndInterrupt sweeps BOTH local processes AND working runtime sessions while preserving
	// protected sessions (active asks / ownerDecides cards) and PendingInteractions > 0.
	var procKilled, rtKilled []string
	got := st.SweepAndInterrupt(
		[][2]string{{"s-proc-ok", "claude"}, {"s-proc-card", "claude"}},
		[]proto.Session{
			{SessionID: "s-rt-ok", Launcher: "codex", Status: proto.StatusWorking, State: proto.StateWorking},
			{SessionID: "s-rt-card", Launcher: "codex", Status: proto.StatusWorking, State: proto.StateWorking, PendingInteractions: 1},
			{SessionID: "s-rt-idle", Launcher: "codex", Status: proto.StatusIdle, State: proto.StateIdle},
		},
		nil,
		func(sid string) bool { return sid == "s-proc-card" },
		func(sid string) error { procKilled = append(procKilled, sid); return nil },
		func(sid string) error { rtKilled = append(rtKilled, sid); return nil },
	)
	if len(got) != 2 || len(procKilled) != 1 || procKilled[0] != "s-proc-ok" || len(rtKilled) != 1 || rtKilled[0] != "s-rt-ok" {
		t.Fatalf("SweepAndInterrupt mismatch: got=%v proc=%v rt=%v", got, procKilled, rtKilled)
	}

	// ScheduleInterrupt runs asynchronously (never blocks caller) and coalesces concurrent triggers.
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	var runs atomic.Int32
	done := make(chan struct{}, 1)
	sweepFn := func() {
		if runs.Add(1) == 1 {
			started <- struct{}{}
			<-block
		} else {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	}
	st.ScheduleInterrupt(context.Background(), sweepFn)
	<-started
	// Multiple coalesced triggers while running must not spawn unbounded goroutines.
	st.ScheduleInterrupt(context.Background(), sweepFn)
	st.ScheduleInterrupt(context.Background(), sweepFn)
	close(block)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("coalesced ScheduleInterrupt follow-up did not run")
	}
	if runs.Load() != 2 {
		t.Fatalf("coalesced runs = %d, want 2", runs.Load())
	}
}

func TestScheduleInterruptNoLostWakeupAtCompletionBoundary(t *testing.T) {
	var st NodeState
	ctx := context.Background()
	for iter := range 200 {
		var observed atomic.Int32
		var want atomic.Int32
		firstStarted := make(chan struct{}, 1)
		secondDone := make(chan struct{}, 1)
		sweep := func() {
			v := want.Load()
			observed.Store(v)
			if v == 1 {
				select {
				case firstStarted <- struct{}{}:
				default:
				}
			}
			if v >= 2 {
				select {
				case secondDone <- struct{}{}:
				default:
				}
			}
		}
		want.Store(1)
		st.ScheduleInterrupt(ctx, sweep)
		<-firstStarted
		// Fire trailing trigger concurrently right as the first sweep is exiting its loop.
		want.Store(2)
		st.ScheduleInterrupt(ctx, sweep)
		select {
		case <-secondDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("iter %d: lost wakeup on ScheduleInterrupt at completion boundary (observed=%d, want=%d)", iter, observed.Load(), want.Load())
		}
	}
}

func TestNodeStateConcurrentObserveAndApplyStateLoad(t *testing.T) {
	for iter := range 8000 {
		var st NodeState
		st.Reset()
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			st.ObserveManagerSync(true)
		}()
		go func() {
			defer wg.Done()
			<-start
			st.ApplyStateLoad(nil)
		}()
		close(start)
		wg.Wait()
		if st.Fence().IsReady() || st.Fence().IsLegacy() {
			t.Fatalf("iter %d: ApplyStateLoad(nil) prematurely released barrier as legacy while ObserveManagerSync(true) ran concurrently", iter)
		}
	}
}

func TestNodeStateConcurrentResetAndObserveLegacy(t *testing.T) {
	for iter := range 4000 {
		var st NodeState
		st.Reset()
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			st.Reset()
		}()
		go func() {
			defer wg.Done()
			<-start
			st.ObserveManagerSync(false)
		}()
		close(start)
		wg.Wait()
		// A subsequent ObserveManagerSync(false) on the freshly reset connection must release the barrier.
		st.ObserveManagerSync(false)
		if !st.Fence().IsReady() {
			t.Fatalf("iter %d: concurrent Reset + ObserveManagerSync(false) left new fence permanently stuck unready", iter)
		}
	}
}
