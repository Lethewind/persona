package hooks

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestSpoolReplayControlBarrierBlocksEvenAfterStateMissedAndFiltersCancelled(t *testing.T) {
	sp := OpenSpool(filepath.Join(t.TempDir(), SpoolFile))
	now := time.Now()

	addHook := func(spoolID, sid string) {
		raw, err := json.Marshal(hookwire.Input{
			SessionID:     wireids.SessionID(sid),
			HookEventName: "Stop",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sp.Add(NewEntry(spoolID, now, "hook", nodeclient.Request{Kind: "hook", Input: raw})); err != nil {
			t.Fatal(err)
		}
	}
	addHook("sp-cancel", "sess-cancelled")
	addHook("sp-allow", "sess-allowed")

	var mu sync.Mutex
	var sent []string
	controlReady := make(chan struct{})
	stateReady := make(chan struct{})
	stateMissed := make(chan struct{})
	replayed := make(chan struct{})

	r := (&Replay{
		ahead:     &ReplayAhead{},
		questions: &Questions{},
		ownPane:   func(s string) string { return s },
		observe:   func(nodeclient.Request, hookwire.Input, time.Time) (string, bool) { return "", true },
		send: func(e event) error {
			mu.Lock()
			sent = append(sent, e.SpoolID)
			mu.Unlock()
			return nil
		},
		logf: func(string, ...any) {},
	}).WithControlBarrier(controlReady, func(kind string, req nodeclient.Request) bool {
		if kind != "hook" {
			return true
		}
		var in hookwire.Input
		if json.Unmarshal(req.Input, &in) == nil && string(in.SessionID) == "sess-cancelled" {
			return false
		}
		return true
	})

	done := make(chan bool, 1)
	go func() {
		done <- r.Run(context.Background(), sp, replayed, stateReady, stateMissed)
	}()

	// Fire stateMissed while controlReady is still closed-pending: replay MUST stay fenced.
	close(stateMissed)
	wait := time.NewTimer(80 * time.Millisecond)
	select {
	case <-replayed:
		wait.Stop()
		t.Fatal("replayed opened after stateMissed before controlReady closed")
	case <-wait.C:
	}
	mu.Lock()
	earlySent := len(sent)
	mu.Unlock()
	if earlySent != 0 {
		t.Fatalf("spooled entries sent before controlReady: %d", earlySent)
	}

	// Release controlReady: replayed gate opens immediately even before stateReady closes,
	// and once retried state.load closes stateReady, cancelled entry is dropped while allowed entry replays.
	close(controlReady)
	select {
	case <-replayed:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for replayed after controlReady closed")
	}
	close(stateReady)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Replay.Run to finish after stateReady closed")
	}

	mu.Lock()
	got := append([]string(nil), sent...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "sp-allow" {
		t.Fatalf("replayed entries = %v, want [sp-allow]", got)
	}
	if left := sp.Load(); len(left) != 0 {
		t.Fatalf("spool should be drained after filtering cancelled entry, left=%d", len(left))
	}
}

func TestSpoolReplayRetryNotificationsFiltersBlockedEntries(t *testing.T) {
	sp := OpenSpool(filepath.Join(t.TempDir(), SpoolFile))
	now := time.Now()
	rawBlocked, _ := json.Marshal(hookwire.Input{SessionID: "sess-blocked", HookEventName: "Notification"})
	rawAllowed, _ := json.Marshal(hookwire.Input{SessionID: "sess-ok", HookEventName: "Notification"})
	if _, err := sp.Add(NewEntry("n-block", now, "notify", nodeclient.Request{Kind: "notify", Input: rawBlocked})); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.Add(NewEntry("n-ok", now, "notify", nodeclient.Request{Kind: "notify", Input: rawAllowed})); err != nil {
		t.Fatal(err)
	}

	var sent []string
	r := (&Replay{
		ownPane: func(s string) string { return s },
		notifyCall: func(_ context.Context, _ nodeclient.Request, spoolID string) (nodeclient.NotifyReply, error) {
			sent = append(sent, spoolID)
			return nodeclient.NotifyReply{}, nil
		},
		logf: func(string, ...any) {},
	}).WithControlBarrier(nil, func(_ string, req nodeclient.Request) bool {
		var in hookwire.Input
		return json.Unmarshal(req.Input, &in) != nil || string(in.SessionID) != "sess-blocked"
	})

	if more := r.RetryNotificationsOnce(context.Background(), sp); more {
		t.Fatal("expected spool to drain cleanly")
	}
	if len(sent) != 1 || sent[0] != "n-ok" {
		t.Fatalf("sent notifications = %v, want [n-ok]", sent)
	}
	if left := sp.Load(); len(left) != 0 {
		t.Fatalf("expected empty spool after drop+replay, got %d", len(left))
	}
}

func TestSpoolReplayWiredDirectlyWithStopLossNodeStateFiltersHookAndNotify(t *testing.T) {
	sp := OpenSpool(filepath.Join(t.TempDir(), SpoolFile))
	now := time.Now()
	var ns stoploss.NodeState
	ns.Reset()
	ns.ObserveManagerSync(true)
	ns.ApplyStateLoad(&proto.StopLossSnapshot{
		Revision:  3,
		MachineID: wireids.MachineID("box-1"),
		Directives: []proto.StopLossDirective{
			{ID: "sl-wf-cancel", Scope: proto.StopLossScopeWorkflow, Target: "todo:wf-drop", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 3},
		},
	})
	lookup := func(sid string) (string, string, string, string) {
		if sid == "s-drop" {
			return "todo:wf-drop", "dir-1", "claude", "sonnet"
		}
		return "todo:wf-keep", "dir-1", "claude", "sonnet"
	}

	rawDrop, _ := json.Marshal(hookwire.Input{SessionID: "s-drop", HookEventName: "Stop"})
	rawKeep, _ := json.Marshal(hookwire.Input{SessionID: "s-keep", HookEventName: "Stop"})
	if _, err := sp.Add(NewEntry("hk-drop", now, "hook", nodeclient.Request{Kind: "hook", Input: rawDrop})); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.Add(NewEntry("hk-keep", now, "hook", nodeclient.Request{Kind: "hook", Input: rawKeep})); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.Add(NewEntry("nt-drop", now, "notify", nodeclient.Request{Kind: "notify", Input: rawDrop})); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.Add(NewEntry("nt-keep", now, "notify", nodeclient.Request{Kind: "notify", Input: rawKeep})); err != nil {
		t.Fatal(err)
	}

	var sentHooks, sentNotifies []string
	r := (&Replay{
		ahead:     &ReplayAhead{},
		questions: &Questions{},
		ownPane:   func(s string) string { return s },
		observe:   func(nodeclient.Request, hookwire.Input, time.Time) (string, bool) { return "", true },
		send: func(e event) error {
			sentHooks = append(sentHooks, e.SpoolID)
			return nil
		},
		notifyCall: func(_ context.Context, _ nodeclient.Request, spoolID string) (nodeclient.NotifyReply, error) {
			sentNotifies = append(sentNotifies, spoolID)
			return nodeclient.NotifyReply{}, nil
		},
		logf: func(string, ...any) {},
	}).WithControlBarrier(ns.ControlReady(), func(kind string, req nodeclient.Request) bool {
		return ns.AllowSpoolInput(kind, req.Input, lookup)
	})

	stateReady := make(chan struct{})
	close(stateReady)
	replayed := make(chan struct{})
	if more := r.Run(context.Background(), sp, replayed, stateReady, make(chan struct{})); more {
		t.Fatal("expected hook+notify spool to drain cleanly")
	}
	if len(sentHooks) != 1 || sentHooks[0] != "hk-keep" {
		t.Fatalf("sentHooks = %v, want [hk-keep]", sentHooks)
	}
	if len(sentNotifies) != 1 || sentNotifies[0] != "nt-keep" {
		t.Fatalf("sentNotifies = %v, want [nt-keep]", sentNotifies)
	}
	if left := sp.Load(); len(left) != 0 {
		t.Fatalf("spool left = %d, want 0", len(left))
	}
}
