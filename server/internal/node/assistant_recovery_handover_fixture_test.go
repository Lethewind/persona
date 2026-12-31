//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// recoveryAttempts joins the attempts sent on n's recovery chains. Each is joined by the channel it has as a hook sees it:
// its chain leaves the table before the attempt has said that the turn is over.
type recoveryAttempts struct {
	n     *Node
	mu    sync.Mutex
	ended []<-chan struct{}
}

func (r *recoveryAttempts) look() {
	r.n.mu.Lock()
	recoveries := r.n.recoveries()
	r.n.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range recoveries.Standing() {
		if ended, _ := recoveries.Sending(id); ended != nil && !slices.Contains(r.ended, ended) {
			r.ended = append(r.ended, ended)
		}
	}
}

// wait returns once no attempt is left. One that follows another has begun before that one ended.
func (r *recoveryAttempts) wait(t *testing.T) {
	t.Helper()
	late := time.After(2 * time.Second)
	for i := 0; ; i++ {
		r.look()
		r.mu.Lock()
		left := r.ended[i:]
		r.mu.Unlock()
		if len(left) == 0 {
			return
		}
		select {
		case <-left[0]:
		case <-late:
			t.Fatal("handover recovery worker did not finish before fixture teardown")
		}
	}
}

// handoverRecoveries has the nodes offer two models, and joins n's recoveries before that ends: a refused send is not yet
// the end of what goes on from it.
func handoverRecoveries(t *testing.T, n *Node) *recoveryAttempts {
	t.Helper()
	attempts, models := &recoveryAttempts{n: n}, assistantRecoveryModels
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		attempts.look()
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}}}, nil
	}
	t.Cleanup(func() {
		attempts.wait(t)
		assistantRecoveryModels = models
	})
	return attempts
}

// sendsStop has what n sends to id stop where it asks whether its launcher has the model, before any process starts. The
// log says which model that was.
func sendsStop(t *testing.T, n *Node, id string) *syncBuffer {
	t.Helper()
	logs := &syncBuffer{}
	n.logger = log.New(logs, "", 0)
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), OriginKnown: true})
	modelProbeCache.Lock()
	defer modelProbeCache.Unlock()
	for _, model := range []string{"primary-model", "fallback-model", "second-fallback"} {
		modelProbeCache.results[n.home+"\x00claude\x00"+model] = modelProbeResult{at: time.Now(), agent: "claude", err: errors.New("stopped on " + model)}
	}
	return logs
}

// A Stop ends the chain of a recovery that is being sent, and waits for its turn at the conversation. A hand-over that
// comes then waits too: the process is gone before the next connection looks for it.
func TestAHandoverWaitsForAStopBehindARecoverySend(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	a, b := assistantNode(t), assistantNode(t)
	residentOf(a, b)
	p := keptProc(t, a, id, "claude", func(v *procNow) {
		v.Launcher, v.Model, v.Busy = "claude", modelExecution{Model: "primary-model"}, true
	})
	sent, stopped, handed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handoverRecoveries(t, a)
	_, attempt, _ := a.reserveRecovery(p, nil, true, recoveryChoiceFailure(p))
	if attempt == nil {
		t.Fatal("the failed turn did not enter recovery")
	}
	delivered := a.execution().Writes().Take(id)
	go func() {
		defer attempt.Ended()
		<-sent
		delivered()
		attempt.Sent()
	}()
	assistantRecoveryGapGate = func() {
		a.cancelAssistantRecovery(id)
		go func() {
			defer close(stopped)
			defer a.execution().Writes().Take(id)()
			a.stopAssistantProcess(id)
		}()
		waitForTaskGoroutine(t, "select", "node.TestAHandoverWaitsForAStopBehindARecoverySend.func")
	}
	t.Cleanup(func() { assistantRecoveryGapGate = nil })
	go func() { defer close(handed); a.handOverAssistants() }()
	waitFor(t, "the hand-over to wait, or to be over", func() bool {
		select {
		case <-handed:
			return true
		default:
			return goroutineAt("select", "keyqueue.(*Queue).Take(") && goroutineAt("select", "node.(*Node).handOverAssistants(")
		}
	})
	close(sent)
	<-stopped
	<-handed
	if taken := b.takeOverAssistants(); len(taken) != 0 || !p.Stopped() {
		t.Fatalf("the next connection goes on with a stopped conversation: %d taken over, stopped %v", len(taken), p.Stopped())
	}
}

func TestAssistantCarriedFailureWithoutFallbackEndsTurn(t *testing.T) {
	for _, name := range []string{"catalog unavailable", "catalog empty"} {
		t.Run(name, func(t *testing.T) {
			a, b := assistantNode(t), assistantNode(t)
			residentOf(a, b)
			const id = "11111111-2222-3333-4444-555555555555"
			p := keptProc(t, a, id, "claude", func(s *procNow) { s.Launcher = "claude" }, func(v *procNow) {
				v.Model, v.Busy, v.ReplyModel = modelExecution{Model: "primary-model"}, true, "primary-model"
			})
			attempts, logs := handoverRecoveries(t, a), sendsStop(t, b, id)
			p.MessageStarted(0, "primary-model", true)
			a.retried(p)
			assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
				attempts.look()
				if name == "catalog unavailable" {
					return proto.LauncherModels{}, errors.New("synthetic catalog unavailable")
				}
				return proto.LauncherModels{}, nil
			}
			a.handOverAssistants()
			if !a.recoverAssistantResult(p, true, "There is an issue with the selected model (primary-model). It may not exist or you may not have access to it.") {
				t.Fatal("the first failure in the handover gap was not carried")
			}
			if adopted := b.takeOverAssistants(); len(adopted) != 1 || adopted[0] != p {
				t.Fatalf("the live conversation was not adopted: %+v", adopted)
			}
			b.resumeAdoptedFailures(true)
			attempts.wait(t)
			b.mu.Lock()
			recovery, current := b.recoveries().Of(id), b.processes.Session(id)
			b.mu.Unlock()
			busy := nowOf(p).Busy
			if strings.Contains(logs.String(), "stopped on") {
				t.Error("a carried failure without a fallback attempted a recovery send")
			}
			if recovery != nil || busy {
				t.Fatal("an undeliverable carried failure left the conversation recovering")
			}
			if current != p || !p.Alive() {
				t.Fatal("fallback discovery failure replaced or stopped the handed-over process")
			}
		})
	}
}

// TestAssistantRecoveryCrossGenerationRace verifies the shared registry's n->k->reg lock order through a real gap handover (#33387).
func TestAssistantRecoveryCrossGenerationRace(t *testing.T) {
	a, b := assistantNode(t), assistantNode(t)
	residentOf(a, b)
	id := "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude", func(v *procNow) {
		v.Launcher = "claude"
		v.Model, v.Busy = modelExecution{Model: "primary-model"}, true
	})
	failure := recoveryChoiceFailure(p)
	attempts := handoverRecoveries(t, a)
	release := b.execution().Writes().Take(id) // a resend waits here
	a.handOverAssistants()
	var wg sync.WaitGroup
	burst := func(n int, fn func()) {
		for range n {
			wg.Add(1)
			go func() { defer wg.Done(); fn() }()
		}
	}
	burst(12, func() { _ = a.recoverAssistantResult(p, true, failure) })
	burst(1, func() { _ = b.takeOverAssistants() })
	burst(8, func() {
		for range 200 {
			_ = b.recoveries().Of(id)
		}
	})
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent gap claim/adopt/readopt deadlocked on the recovery locks")
	}
	if b.recoveries().Of(id) == nil {
		t.Fatal("the cross-generation recovery chain was lost during the concurrent handover")
	}
	release()
	attempts.wait(t)
}

// P1 (#33387 W5-5b): adopt binds the new owner in the owner-read/adoption-lock gap; the locked recheck forwards the gap
// failure to that owner instead of parking one adopt's snapshot passed.
func TestAssistantRecoveryForwardsGapFailureAfterAdoptionOwnerChange(t *testing.T) {
	a, b := assistantNode(t), assistantNode(t)
	residentOf(a, b)
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude", func(v *procNow) {
		v.Launcher = "claude"
		v.Model, v.Busy = modelExecution{Model: "primary-model"}, true
	})
	handoverRecoveries(t, a)
	old, now := sendsStop(t, a, id), sendsStop(t, b, id) // which exhausts the chain: finish clears busy and the row
	a.handOverAssistants()
	assistantRecoveryGapGate = func() { _ = b.takeOverAssistants() }
	t.Cleanup(func() { assistantRecoveryGapGate = nil })
	_ = a.recoverAssistantResult(p, true, recoveryChoiceFailure(p))
	waitWithin(t, 5*time.Second, "the new owner to send the gap failure again", func() bool { return strings.Contains(now.String(), "stopped on") })
	if strings.Contains(old.String(), "stopped on") {
		t.Fatal("the gap failure ran on the old node")
	}
	waitFor(t, "recovery clears its row and busy", func() bool {
		b.mu.Lock()
		gone := b.recoveries().Of(id) == nil
		b.mu.Unlock()
		return gone && !p.Turning()
	})
}

// P2 (#33387 W5-5b): the exit of a process between two connections takes its recovery row too, else the next generation
// falsely reports the session recovering and rejects restore/rewind.
func TestAssistantKeepDiscardsRecoveryWithTheProcess(t *testing.T) {
	a, b := assistantNode(t), assistantNode(t)
	k := residentOf(a, b)
	p := fakeAssistantProc("conv", 5101, "", false, false)
	p.HoldTurn()
	a.processes.Register("conv", "", p)
	a.retried(p)
	a.handOverAssistants()
	p.WaitedFor() // the exit the moment Wait returns
	a.detachReaped(p)
	if b.recoveries().Of("conv") != nil || k.holder("conv") != nil {
		t.Fatal("the exit left the dead process or its recovery row for the next generation")
	}
}

// A Stop that waits for the write lock while its connection ends finds the process where it went: in the gap, or on the next
// connection. It dropped the chain before it waited, so the hand-over had nothing to wait for.
func TestAStopFollowsTheProcessToTheNextConnection(t *testing.T) {
	for _, taken := range []bool{false, true} {
		const id = "11111111-2222-3333-4444-555555555555"
		a, b := assistantNode(t), assistantNode(t)
		residentOf(a, b)
		p := keptProc(t, a, id, "claude", func(v *procNow) { v.Launcher, v.Busy = "claude", true })
		a.failTurn(p)
		release, stopped := a.execution().Writes().Take(id), make(chan error, 1)
		go func() { stopped <- a.interruptAssistantTarget(id) }()
		waitFor(t, "the Stop to drop the chain", func() bool { return a.recoveries().Of(id) == nil })
		a.handOverAssistants()
		if taken && len(b.takeOverAssistants()) != 1 {
			t.Fatal("the next connection did not take the process over")
		}
		release()
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		if left := b.takeOverAssistants(); !p.Stopped() || b.processes.Session(id) != nil && !taken || !taken && len(left) != 0 {
			t.Fatalf("taken over %v: the stopped conversation goes on: stopped %v, %d left", taken, p.Stopped(), len(left))
		}
	}
}

// Such a Stop only interrupts a Codex: the next connection goes on with it, idle, also when a recovery held the turn, and
// also when that connection had the process before the Stop and the attempt only fails after it.
func TestAStopInterruptsACodexBetweenConnections(t *testing.T) {
	for _, turn := range []string{"turn-1", ""} {
		for _, taken := range []string{"after", "meanwhile", "before"} {
			a, b := codexTestNode(t), codexTestNode(t)
			residentOf(a, b)
			b.carriedBooks = a.books()
			p, c, f := newFakeCodexOn(t, a, t.TempDir(), agentexec.CodexLink{Thread: testThread, Turn: turn}, func(s *procNow) { s.ID, s.Busy = testThread, true })
			exitWatched(p)
			f.beforeAnswer(func(m agentexec.CodexMessage) {
				if m.Method == "turn/interrupt" {
					_ = f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": turn, "status": "interrupted"}}})
				}
			})
			a.processes.Register(testThread, "", p)
			a.seat().Keep(p)
			fails := func() {}
			if turn == "" {
				attempt := a.failTurn(p)
				fails = func() { a.attemptSent(p, attempt, errAssistantRecoveryCancelled) }
			}
			release, stopped := a.execution().Writes().Take(testThread), make(chan error, 1)
			a.leaves()
			takes := func(when string) {
				if taken == when && len(b.takeOverAssistants()) != 1 {
					t.Fatalf("taken over %s: nothing is left for the next connection", taken)
				}
			}
			takes("before")
			on := a
			if taken == "before" {
				on = b
			}
			go func() { stopped <- on.interruptAssistantTarget(testThread) }()
			waitForTaskGoroutine(t, "select", "node.TestAStopInterruptsACodexBetweenConnections.func")
			takes("meanwhile")
			release()
			if err := <-stopped; err != nil {
				t.Fatal(err)
			}
			takes("after")
			fails()
			waitFor(t, "the turn to be over", func() bool { return !p.Turning() })
			if got := len(f.sent("turn/interrupt")); p.Stopped() || p.StoppingTasks() || c.Turn() != "" || got != len(turn)/len("turn-1") || len(f.sent("thread/backgroundTerminals/clean")) != 1 {
				t.Errorf("turn %q, taken over %s: stopped %v, %d interrupts, %d cleans", turn, taken, p.Stopped(), got, len(f.sent("thread/backgroundTerminals/clean")))
			}
		}
	}
}

// The next connection does not wait long for the one before. An attempt that fails there only then ends the turn it held,
// wherever the process is by now, unless the next connection sends one of its own, be it at the last moment.
func TestAnAttemptThatHungThroughATakeOverEndsItsTurn(t *testing.T) {
	for _, name := range []string{"taken over", "between", "followed, no model left", "followed late", "followed late, no model left", "followed as it ends"} {
		followed, noModel := strings.Contains(name, "followed"), strings.Contains(name, "no model")
		const id = "11111111-2222-3333-4444-555555555555"
		a, b := assistantNode(t), assistantNode(t)
		residentOf(a, b)
		handoverRecoveries(t, a)
		p := keptProc(t, a, id, "claude", func(v *procNow) {
			v.Launcher, v.Model, v.Busy, v.TasksObserved = "claude", modelExecution{Model: "primary-model"}, true, true
		})
		a.seat().Keep(p)
		if noModel {
			a.retried(p, "fallback-model") // no model is left for the attempt that hangs
		}
		logs, attempt := sendsStop(t, a, id), a.failTurn(p)
		if name == "between" {
			a.leaves()
		} else if len(b.takeOverAssistants()) != 1 {
			t.Fatal("the next connection did not take the process over")
		}
		follows, over := func() { t.Cleanup(b.failTurn(p).Ended) }, make(chan struct{})
		// release lets go of what the attempt that hung needs next: to end the chain, or to record that it ended.
		var release func()
		if name == "followed as it ends" { // the main conversation's record says so
			recordtest.Set(b.state, id, recordtest.Row{Launcher: "claude", OriginKnown: true, IsMain: true})
			release = recordtest.HoldWrites(b.state)
		} else if strings.HasPrefix(name, "followed late") {
			b.mu.Lock()
			release = b.mu.Unlock
		} else if followed {
			follows()
		}
		go func() { defer close(over); a.runAssistantRecovery(p, attempt) }()
		if release != nil {
			waitForTaskGoroutine(t, "sync.Mutex.Lock", "node.(*Node).finishAssistantRecovery(")
			follows()
			release()
		}
		<-over
		if strings.Contains(logs.String(), "stopped on primary-model") == noModel || (b.recoveries().Of(id) != nil) != followed || p.Turning() != followed || p.Stopped() {
			t.Errorf("%s: chain %v, turn held %v, stopped %v: %s", name, b.recoveries().Of(id) != nil, p.Turning(), p.Stopped(), logs.String())
		}
	}
}
