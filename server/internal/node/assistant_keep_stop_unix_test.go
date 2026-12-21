//go:build !windows && (!node_shard || node_assistant)

package node

import (
	"syscall"
	"testing"
	"time"
)

// exitSignal is the signal that ended p, or 0 if it exited on its own; p has exited.
func exitSignal(t *testing.T, p *assistantProc) syscall.Signal {
	t.Helper()
	ws, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("%s: no wait status", p.id)
	}
	if !ws.Signaled() {
		return 0
	}
	return ws.Signal()
}

// A kept conversation that ignores SIGTERM is killed before stopAll returns: the resident node exits or execs right
// after it, and the delayed SIGKILL stop() leaves to a goroutine would die with the node, leaving the conversation
// running orphaned. One that ends on SIGTERM next to it is not killed.
func TestStopAllKillsAConversationThatIgnoresTerm(t *testing.T) {
	shortenKeeperStop(t, 200*time.Millisecond, 10*time.Second)
	k := newAssistantKeeper()
	stubborn := keptShell(t, k, "11111111-2222-3333-4444-000000000021", `trap '' TERM; echo ready; exec sleep 60`)
	polite := keptShell(t, k, "11111111-2222-3333-4444-000000000022", `echo ready; exec cat`)

	k.stopAll()
	for _, p := range []*assistantProc{stubborn, polite} {
		select {
		case <-p.exited:
		default:
			t.Fatalf("stopAll returned with %s still running", p.id)
		}
	}
	if sig := exitSignal(t, stubborn); sig != syscall.SIGKILL {
		t.Fatalf("the conversation ignoring SIGTERM ended by %v, want SIGKILL", sig)
	}
	if sig := exitSignal(t, polite); sig == syscall.SIGKILL {
		t.Fatal("a conversation that ends on SIGTERM was killed")
	}
}

// Conversations that end when asked are waited for, not killed: stopAll returns once they have exited, without
// waiting out its grace.
func TestStopAllReturnsOnceConversationsEnd(t *testing.T) {
	shortenKeeperStop(t, time.Minute, 10*time.Second)
	k := newAssistantKeeper()
	ps := []*assistantProc{
		keptShell(t, k, "11111111-2222-3333-4444-000000000023", `echo ready; exec cat`),
		keptShell(t, k, "11111111-2222-3333-4444-000000000024", `echo ready; exec cat`),
	}

	start := time.Now()
	k.stopAll()
	if d := time.Since(start); d >= keeperStopGrace {
		t.Fatalf("stopAll took %s: it waited out its grace", d)
	}
	for _, p := range ps {
		select {
		case <-p.exited:
		default:
			t.Fatalf("stopAll returned before %s exited", p.id)
		}
		if sig := exitSignal(t, p); sig == syscall.SIGKILL {
			t.Fatalf("%s was killed although it ended when asked", p.id)
		}
	}
	if k.sessions.Len() != 0 {
		t.Fatal("stopAll left conversations in the keeper")
	}
}
