//go:build !node_shard || node_assistant

package node

import (
	"context"
	"testing"
	"time"
)

// Reaping idle candidates after releasing n.mu must not kill a process that was replaced, became active, or is held
// under assistantLife during the sweep window (for example while another conversation runs compactIdle).
func TestSweepAssistantsDoesNotReapAfterConcurrentActivity(t *testing.T) {
	const (
		compactID = "11111111-1111-4111-8111-111111111111"
		idleID    = "22222222-2222-4222-8222-222222222222"
	)
	for _, tc := range []struct {
		name  string
		inter func(t *testing.T, n *Node, idleProc *assistantProc) (wantProc *assistantProc, wantStdin *reapHookStdin, cleanup func())
	}{
		{
			name: "process replaced mid-sweep",
			inter: func(t *testing.T, n *Node, idleProc *assistantProc) (*assistantProc, *reapHookStdin, func()) {
				replacement, replIn := reapTestProc(idleID, 0)
				replacement.busy = true
				n.mu.Lock()
				n.processes.Register(idleID, "", replacement)
				n.mu.Unlock()
				return replacement, replIn, func() {}
			},
		},
		{
			name: "same process became busy mid-sweep",
			inter: func(t *testing.T, n *Node, idleProc *assistantProc) (*assistantProc, *reapHookStdin, func()) {
				idleProc.mu.Lock()
				idleProc.busy = true
				idleProc.lastActive = time.Now()
				idleProc.mu.Unlock()
				return idleProc, idleProc.stdin.(*reapHookStdin), func() {}
			},
		},
		{
			name: "assistantLife held mid-sweep",
			inter: func(t *testing.T, n *Node, idleProc *assistantProc) (*assistantProc, *reapHookStdin, func()) {
				unlock := n.assistantExec().Life().Take(idleID)
				return idleProc, idleProc.stdin.(*reapHookStdin), unlock
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			n.state.put(compactID, sessionState{IsMain: true})
			pCompact, compactIn := reapTestProc(compactID, assistantIdleTimeout+time.Minute)
			pCompact.context = 100000
			pCompact.compactIdleAt = 100000

			pIdle, idleIn := reapTestProc(idleID, assistantIdleTimeout+time.Minute)
			var wantProc *assistantProc
			var wantIn *reapHookStdin
			var cleanup func()
			hookRan := false
			compactIn.onWrite = func() {
				hookRan = true
				wantProc, wantIn, cleanup = tc.inter(t, n, pIdle)
			}

			n.mu.Lock()
			n.processes.Register(compactID, "", pCompact)
			n.processes.Register(idleID, "", pIdle)
			n.mu.Unlock()
			n.sweepAssistants()
			if cleanup != nil {
				cleanup()
			}
			if !hookRan {
				t.Fatal("compactIdle write hook did not run during sweep")
			}

			n.mu.Lock()
			got := n.processes.Session(idleID)
			n.mu.Unlock()
			if got != wantProc {
				t.Fatalf("the process directory[%s] = %p, want %p", idleID, got, wantProc)
			}
			if closes, _ := wantIn.counts(); closes != 0 {
				t.Fatalf("active/replaced process was stopped (closes=%d)", closes)
			}
			if wantProc == pIdle {
				if closes, _ := idleIn.counts(); closes != 0 {
					t.Fatalf("idle process was stopped unexpectedly (closes=%d)", closes)
				}
			}
		})
	}
}

func TestReapableGuardsActiveProcessState(t *testing.T) {
	now := time.Now()
	stale := now.Add(-(assistantIdleTimeout + time.Minute))
	for _, tc := range []struct {
		name string
		set  func(p *assistantProc)
	}{
		{name: "manual compaction", set: func(p *assistantProc) { p.manual = true }},
		{name: "pending control", set: func(p *assistantProc) {
			p.controls = map[string]chan assistantControlResponse{"req-1": make(chan assistantControlResponse, 1)}
		}},
		{name: "queued input", set: func(p *assistantProc) {
			p.written = []assistantInput{{at: stale, queued: true}}
		}},
		{name: "unacknowledged lifecycle input", set: func(p *assistantProc) {
			p.lifecycle = true
			p.written = []assistantInput{{at: now}}
		}},
		{name: "active codex turn", set: func(p *assistantProc) {
			p.agent = "codex"
			p.cx = &codexConn{p: p, turnID: "turn-1"}
		}},
		{name: "pending codex ask", set: func(p *assistantProc) {
			p.agent = "codex"
			p.cx = &codexConn{p: p, asks: map[string]context.CancelFunc{"ask-1": func() {}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &assistantProc{
				id:         "33333333-3333-4333-8333-333333333333",
				agent:      "claude",
				exited:     make(chan struct{}),
				lastActive: stale,
			}
			tc.set(p)
			if p.reapable(now) {
				t.Fatalf("reapable = true for %s, want false", tc.name)
			}
		})
	}
}

func TestSweepAndCompactIdleRespectRecoveriesHooksAndWorkingState(t *testing.T) {
	const sid = "44444444-4444-4444-8444-444444444444"

	t.Run("sweep keeps process with active recovery", func(t *testing.T) {
		n := assistantNode(t)
		p, in := reapTestProc(sid, assistantIdleTimeout+time.Minute)
		n.mu.Lock()
		n.processes.Register(sid, "", p)
		n.recoveryReg().Replace(map[string]*assistantTurnRecovery{sid: {proc: p}})
		n.mu.Unlock()
		n.sweepAssistants()

		n.mu.Lock()
		got := n.processes.Session(sid)
		rec := n.recoveryReg().Lookup(sid)
		n.mu.Unlock()
		if got != p || rec == nil {
			t.Fatalf("process or recovery dropped during active recovery: proc=%v rec=%v", got != nil, rec != nil)
		}
		if closes, _ := in.counts(); closes != 0 {
			t.Fatalf("closes=%d, want 0", closes)
		}
	})
	t.Run("sweep keeps process with active hook flight", func(t *testing.T) {
		n := assistantNode(t)
		p, in := reapTestProc(sid, assistantIdleTimeout+time.Minute)
		n.mu.Lock()
		n.processes.Register(sid, "", p)
		n.mu.Unlock()
		leave := n.hookFlights.enter(sid)
		defer leave()

		n.sweepAssistants()
		n.mu.Lock()
		got := n.processes.Session(sid)
		n.mu.Unlock()
		if got != p {
			t.Fatal("process dropped while hook flight was active")
		}
		if closes, _ := in.counts(); closes != 0 {
			t.Fatalf("closes=%d, want 0", closes)
		}
	})

	for _, tc := range []struct {
		name string
		set  func(n *Node, p *assistantProc) func()
	}{
		{name: "queued input", set: func(_ *Node, p *assistantProc) func() {
			p.written = []assistantInput{{at: time.Now(), queued: true}}
			return func() {}
		}},
		{name: "pending control", set: func(_ *Node, p *assistantProc) func() {
			p.controls = map[string]chan assistantControlResponse{"req-1": make(chan assistantControlResponse, 1)}
			return func() {}
		}},
		{name: "background task", set: func(_ *Node, p *assistantProc) func() {
			p.tasks = []string{"bg-1"}
			return func() {}
		}},
		{name: "active recovery", set: func(n *Node, p *assistantProc) func() {
			n.mu.Lock()
			n.recoveryReg().Replace(map[string]*assistantTurnRecovery{p.id: {proc: p}})
			n.mu.Unlock()
			return func() {}
		}},
		{name: "active hook flight", set: func(n *Node, p *assistantProc) func() {
			return n.hookFlights.enter(p.id)
		}},
	} {
		t.Run("compactIdle skips "+tc.name, func(t *testing.T) {
			n := assistantNode(t)
			p, in := reapTestProc(sid, assistantIdleTimeout+time.Minute)
			p.context = 100000
			p.compactIdleAt = 100000
			n.mu.Lock()
			n.processes.Register(sid, "", p)
			n.mu.Unlock()
			cleanup := tc.set(n, p)
			defer cleanup()
			n.compactIdle(p)

			if _, writes := in.counts(); writes != 0 {
				t.Fatalf("compactIdle wrote %d message(s) during %s, want 0", writes, tc.name)
			}
		})
	}
}
