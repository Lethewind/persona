//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Handover tests exercise ownership and retry budgets, not the installed shell or Agent CLI.
// Join each recovery before restoring its hooks: receiving a send is not the worker's completion.
func stubHandoverRecovery(t *testing.T, nodes ...*Node) {
	t.Helper()
	models, send := assistantRecoveryModels, assistantRecoverySend
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}}}, nil
	}
	t.Cleanup(func() {
		for _, n := range nodes {
			waitHandoverRecovery(t, n)
		}
		assistantRecoveryModels, assistantRecoverySend = models, send
	})
}

func waitHandoverRecovery(t *testing.T, n *Node, retired ...*assistantTurnRecovery) {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		// done is guarded by the shared Registry mutex, not n.mu: the clearing
		// worker may be another generation, so read the channels under reg.mu.
		n.mu.Lock()
		reg := n.recoveryReg()
		n.mu.Unlock()
		reg.Lock()
		var workers []chan struct{}
		for _, r := range reg.Table() {
			if r.done != nil {
				workers = append(workers, r.done)
			}
		}
		for _, r := range retired {
			if r.done != nil {
				workers = append(workers, r.done)
			}
		}
		reg.Unlock()
		if len(workers) == 0 {
			return
		}
		for _, done := range workers {
			select {
			case <-done:
			case <-timer.C:
				t.Fatal("handover recovery worker did not finish before fixture teardown")
			}
		}
	}
}

func TestAssistantCarriedFailureWithoutFallbackEndsTurn(t *testing.T) {
	for _, name := range []string{"catalog unavailable", "catalog empty"} {
		t.Run(name, func(t *testing.T) {
			k := newAssistantKeeper()
			a, b := assistantNode(t), assistantNode(t)
			a.keeperState, b.keeperState = k, k
			const id = "11111111-2222-3333-4444-555555555555"
			p := keptProc(t, a, id, "claude")
			stubHandoverRecovery(t, a, b)
			p.launcher, p.model, p.busy = "claude", modelExecution{Model: "primary-model"}, true
			assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
				if name == "catalog unavailable" {
					return proto.LauncherModels{}, errors.New("synthetic catalog unavailable")
				}
				return proto.LauncherModels{}, nil
			}
			assistantRecoverySend = func(context.Context, *Node, *assistantProc, string, string, modelExecution) error {
				t.Error("a carried failure without a fallback attempted a recovery send")
				return nil
			}
			a.handOverAssistants()
			if !a.recoverAssistantResult(p, true, "API Error: safeguards flagged") {
				t.Fatal("the first failure in the handover gap was not carried")
			}
			if adopted := k.adopt(b); len(adopted) != 1 || adopted[0] != p {
				t.Fatalf("the live conversation was not adopted: %+v", adopted)
			}
			r := b.recoveryReg().Lookup(id)
			b.resumeAdoptedFailures(true)
			waitHandoverRecovery(t, b, r)
			b.mu.Lock()
			recovery, current := b.recoveryReg().Lookup(id), b.processes.Session(id)
			b.mu.Unlock()
			p.mu.Lock()
			busy := p.busy
			p.mu.Unlock()
			if recovery != nil || busy {
				t.Fatal("an undeliverable carried failure left the conversation recovering")
			}
			if current != p || !p.alive() {
				t.Fatal("fallback discovery failure replaced or stopped the handed-over process")
			}
		})
	}
}

// TestAssistantRecoveryCrossGenerationRace verifies the shared registry's n->k->reg lock order through a real gap handover (#33387).
func TestAssistantRecoveryCrossGenerationRace(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	id := "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.launcher, p.model, p.busy = "claude", modelExecution{Model: "primary-model"}, true
	release := make(chan struct{})
	stubHandoverRecovery(t, a, b)
	assistantRecoverySend = func(context.Context, *Node, *assistantProc, string, string, modelExecution) error {
		<-release
		return nil
	}
	a.handOverAssistants()
	var wg sync.WaitGroup
	burst := func(n int, fn func()) {
		for range n {
			wg.Add(1)
			go func() { defer wg.Done(); fn() }()
		}
	}
	burst(12, func() { _ = a.recoverAssistantResult(p, true, "API Error: safeguards flagged") })
	burst(1, func() { _ = k.adopt(b) })
	burst(8, func() {
		for range 200 {
			_ = b.recoveryReg().Lookup(id)
		}
	})
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent gap claim/adopt/readopt deadlocked on the recovery locks")
	}
	if b.recoveryReg().Lookup(id) == nil {
		t.Fatal("the cross-generation recovery chain was lost during the concurrent handover")
	}
	close(release)
	waitHandoverRecovery(t, b)
}

// P1 (#33387 W5-5b): adopt binds the new owner in the owner-read/adoption-lock gap; the locked recheck forwards the gap
// failure to that owner instead of parking one adopt's snapshot passed.
func TestAssistantRecoveryForwardsGapFailureAfterAdoptionOwnerChange(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.launcher, p.model, p.busy = "claude", modelExecution{Model: "primary-model"}, true
	stubHandoverRecovery(t, a, b)
	owner := make(chan *Node, 1)
	assistantRecoverySend = func(_ context.Context, n *Node, _ *assistantProc, _, _ string, _ modelExecution) error {
		owner <- n
		return errors.New("synthetic") // exhausts the chain: finish clears busy and the row
	}
	a.handOverAssistants()
	assistantRecoveryGapGate = func() { _ = k.adopt(b) }
	t.Cleanup(func() { assistantRecoveryGapGate = nil })
	_ = a.recoverAssistantResult(p, true, "API Error: safeguards flagged")
	select {
	case got := <-owner:
		if got != b {
			t.Fatalf("gap failure ran on %p, want new owner %p", got, b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the gap failure was not forwarded to the new owner")
	}
	waitFor(t, "recovery clears its row and busy", func() bool {
		b.mu.Lock()
		gone := b.recoveryReg().Lookup(id) == nil
		b.mu.Unlock()
		p.mu.Lock()
		defer p.mu.Unlock()
		return gone && !p.busy
	})
}

// P2 (#33387 W5-5b): discarding a kept process takes its recovery row too, else the next generation falsely reports the
// session recovering and rejects restore/rewind; a replacement's newer row survives a late forget.
func TestAssistantKeepDiscardsRecoveryWithTheProcess(t *testing.T) {
	const id = "22222222-3333-4444-5555-666666666666"
	env := func(pid int) (*assistantKeeper, *Node, *Node, *assistantProc) {
		k := newAssistantKeeper()
		a, b := assistantNode(t), assistantNode(t)
		a.keeperState, b.keeperState = k, k
		p := fakeAssistantProc(id, pid, "", false, false)
		p.busy = true
		a.processes.Register(id, "", p)
		k.recovery.Set(id, &assistantTurnRecovery{proc: p})
		a.handOverAssistants()
		return k, a, b, p
	}
	t.Run("forget before adoption", func(t *testing.T) {
		_, a, b, p := env(5101)
		a.detachReaped(p, id, "", nil) // the exit the moment Wait returns
		if b.recoveryReg().Lookup(id) != nil {
			t.Fatal("forget left the dead process's recovery row for the next generation")
		}
	})
	t.Run("adopt cannot install an exited process", func(t *testing.T) {
		k, _, b, _ := env(5102)
		assistantAdoptBeforeInstallGate = func(q *assistantProc) { q.reaped.Store(true); close(q.exited) }
		t.Cleanup(func() { assistantAdoptBeforeInstallGate = nil })
		if kept := k.adopt(b); len(kept) != 0 {
			t.Fatalf("an exited process was adopted: %d", len(kept))
		}
		if b.recoveryReg().Lookup(id) != nil || b.processes.Session(id) != nil || k.sessions.Present(id) {
			t.Fatal("the !installed discard left the recovery row or the process in a table")
		}
	})
	t.Run("adopt skips a process reaped before the loop", func(t *testing.T) {
		k, _, b, p := env(5105)
		p.reaped.Store(true)
		if kept := k.adopt(b); len(kept) != 0 {
			t.Fatalf("a reaped process was adopted: %d", len(kept))
		}
		if b.recoveryReg().Lookup(id) != nil || k.sessions.Present(id) {
			t.Fatal("the pre-install discard left the recovery row or keeper entry")
		}
	})
	t.Run("replacement chain survives a late old-process forget", func(t *testing.T) {
		k := newAssistantKeeper()
		old, next := fakeAssistantProc(id, 5103, "", false, false), fakeAssistantProc(id, 5104, "", false, false)
		k.sessions.Set(id, old)
		row := &assistantTurnRecovery{proc: next}
		k.recovery.Set(id, row)
		k.forget(old, false)
		if k.recovery.Lookup(id) != row {
			t.Fatal("forget removed the replacement's recovery row")
		}
	})
}
