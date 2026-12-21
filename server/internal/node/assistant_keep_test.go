//go:build !node_shard || node_assistant

package node

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

// keptProc starts cat as a conversation's process: what is written to it comes back as its output.
func keptProc(t *testing.T, n *Node, id, agent string) *assistantProc {
	t.Helper()
	cmd := exec.Command("cat")
	cmd.SysProcAttr = osproc.GroupAttr()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &assistantProc{id: id, agent: agent, cmd: cmd, stdin: stdin, exited: make(chan struct{}), born: time.Now()}
	liveAssistants.Store(p, struct{}{}) // as spawnClaude does
	go n.readAssistant(p, stdout)
	go func() { _ = cmd.Wait(); liveAssistants.Delete(p); close(p.exited) }()
	t.Cleanup(func() { p.stop() })
	n.processes.Register(id, "", p)
	return p
}

// A resident node's connection ends (hub restarted): its conversations go on and the Node serving the next connection takes them over, so their later output belongs to it.
func TestResidentNodeKeepsConversations(t *testing.T) {
	const id, codexID = "11111111-2222-3333-4444-000000000011", "11111111-2222-3333-4444-000000000012"
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	p := keptProc(t, a, id, "claude")
	cx := keptProc(t, a, codexID, "codex")
	cx.cx = &codexConn{n: a, p: cx, key: "codex-key"}
	a.processes.Register("", "codex-key", cx)
	a.handOverAssistants()
	if a.processes.Count() != 0 {
		t.Fatal("the ended connection's Node still has conversations")
	}
	if !cx.alive() {
		t.Fatal("the Codex conversation was stopped with the connection")
	}

	if !p.alive() {
		t.Fatal("the claude conversation was stopped with the connection")
	}

	b.state.put(id, sessionState{Launcher: "claude", Cwd: "/home/u/.persona/assistant"})
	adopted := k.adopt(b)
	if len(adopted) != 2 || b.processes.Session(id) != p || b.processes.Session(codexID) != cx {
		t.Fatalf("not taken over: %v", adopted)
	}
	if b.processes.Provisional("codex-key") != cx || a.processes.Count() != 0 || cx.ownerOr(a) != b {
		t.Fatal("Codex MCP identity did not move to the new connection")
	}
	if _, err := p.stdin.Write([]byte(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"description":"watch the deploy"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if st, _ := b.state.get(id); len(st.Tasks) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the conversation's output did not reach the Node that took it over")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !AssistantsBusy() {
		t.Fatal("a conversation waiting on a background task is busy: a restart of the node waits for it")
	}
	b.handOverAssistants()
	k.stopAll() // the resident node itself ends
	select {
	case <-p.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("stopAll left the process running")
	}
	if AssistantsBusy() {
		t.Fatal("an exited conversation is still counted")
	}
}

// A relay waits for a restarting resident node (socket refused) once it is back, even while the stale socket is removed and the new one not yet listening; with no resident node at all it does not wait.
func TestRelayWaitsForARestartingResidentNode(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "attach") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "node-attach.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // exec'ing: the socket stays, nobody answers
	go func() {
		time.Sleep(600 * time.Millisecond)
		_ = os.Remove(path)
		// As Attach does between removing the stale socket and listening, but long enough for a dial to land in it.
		time.Sleep(500 * time.Millisecond)
		ln, err := net.Listen("unix", path)
		if err != nil {
			return
		}
		defer ln.Close()
		if c, err := ln.Accept(); err == nil {
			c.Close()
		}
	}()
	c, err := dialResident(context.Background(), path, 5*time.Second)
	if err != nil {
		t.Fatalf("did not wait for the restarting node: %v", err)
	}
	c.Close()
	start := time.Now()
	if _, err := dialResident(context.Background(), filepath.Join(dir, "none.sock"), 5*time.Second); err == nil || time.Since(start) > time.Second {
		t.Fatalf("no resident node: %v after %s", err, time.Since(start))
	}
}

// w63Check is a one-line boolean assertion, keeping the recovery-lifecycle regressions dense under the root line ratchet.
func w63Check(t *testing.T, ok bool, msg string) {
	t.Helper()
	if !ok {
		t.Fatal(msg)
	}
}

// A same-id restart detaches the old process but keeps the recovery chain (same pointer, so its cancel/handover and
// fallback-hold state survives) for the successor to rebind; a normal terminal retire still clears the exact chain (#33387 P1).
func TestW63RestartDetachKeepsRecoveryChain(t *testing.T) {
	n, k := assistantNode(t), newAssistantKeeper()
	n.keeperState = k
	id := "w63-restart"
	p := &assistantProc{id: id, agent: "claude", exited: make(chan struct{})}
	n.processes.Register(id, "", p)
	k.registerSession(p)
	r := &assistantTurnRecovery{proc: p, switched: true}
	k.recovery.Set(id, r)
	w63Check(t, n.detachAssistantForRestart(p, nil, true), "restart detach refused the active process")
	w63Check(t, k.recovery.Lookup(id) == r && !k.sessions.Has(id, p), "detach lost the chain or kept the authority")
	q := &assistantProc{id: id, agent: "claude", exited: make(chan struct{})}
	n.noteAssistantRecoveryProcess(withAssistantRecovery(context.Background(), r, true), q)
	w63Check(t, r.proc == q && r.switched, "rebind did not move the retained chain to the successor")
	p2 := &assistantProc{id: "w63-stop", agent: "claude", exited: make(chan struct{})}
	n.processes.Register(p2.id, "", p2)
	k.registerSession(p2)
	k.recovery.Set(p2.id, &assistantTurnRecovery{proc: p2})
	n.retireAuthority(true, p2, false)
	w63Check(t, k.recovery.Lookup(p2.id) == nil && !k.sessions.Has(p2.id, p2), "terminal retire did not clear the chain")
}

// keep discarding a stopped-but-unreaped proc deletes exactly its own chain, so adoption never leaves the next Node
// falsely recovering; a same-id successor that already rebound the row is untouched (#33387 P2).
func TestW63KeepStoppedProcClearsExactRecovery(t *testing.T) {
	n, k := assistantNode(t), newAssistantKeeper()
	n.keeperState = k
	id := "w63-keep"
	p := &assistantProc{id: id, agent: "claude", exited: make(chan struct{})}
	p.stopped.Store(true)
	k.registerSession(p)
	k.recovery.Set(id, &assistantTurnRecovery{proc: p})
	stop := k.keep(n, map[string]*assistantProc{id: p})
	w63Check(t, len(stop) == 1 && stop[0] == p && k.recovery.Lookup(id) == nil, "keep did not clear the stopped proc chain")
	next := assistantNode(t)
	next.keeperState = k
	w63Check(t, len(k.adopt(next)) == 0 && next.recoveryReg().Lookup(id) == nil, "adopt left the new Node falsely recovering")
	q := &assistantProc{id: id, agent: "claude", exited: make(chan struct{})}
	r2 := &assistantTurnRecovery{proc: q}
	k.recovery.Set(id, r2)
	k.keep(n, map[string]*assistantProc{id: p})
	w63Check(t, k.recovery.Lookup(id) == r2 && r2.proc == q, "stale discard deleted the replacement's rebound row")
}

// W6-3a (F6): a restored runner is born straight into the keyed view + authority; same-node adopt keeps one router generation, reconnect migrates and rebinds once.
func TestW63aDirectRestoreBirthAndAdoptIsStable(t *testing.T) {
	id, key := "w63a-direct", "w63a-key"
	k, n := newAssistantKeeper(), assistantNode(t)
	n.keeperState = k
	p := fakeAssistantProc(id, 5301, "", false, false)
	p.cx = &codexConn{p: p, key: key}
	n.publishSession(p)
	w63Check(t, n.processes.Session(id) == p && n.processes.Provisional(key) == p && k.sessions.Has(id, p), "direct birth missed a table")
	gen := k.router.Snapshot().Generation()
	w63Check(t, len(k.adopt(n)) == 1 && k.router.Load() == n && k.router.Snapshot().Generation() == gen && n.processes.Session(id) == p, "same-node adopt moved or rebound")
	m := assistantNode(t)
	m.keeperState = k
	w63Check(t, len(k.adopt(m)) == 1 && m.processes.Session(id) == p && m.processes.Provisional(key) == p && k.router.Load() == m && k.router.Snapshot().Generation() == gen+1, "reconnect migration/rebind wrong")
}

// A direct-born proc that exits between publish and adopt is evicted from the view (session + Codex key) and authority.
func TestW63aDirectRestoreDeadBeforeAdoptEvicted(t *testing.T) {
	id, key := "w63a-dead", "w63a-dead-key"
	k, n := newAssistantKeeper(), assistantNode(t)
	n.keeperState = k
	p := fakeAssistantProc(id, 5302, "", false, false)
	p.cx = &codexConn{p: p, key: key}
	n.publishSession(p)
	close(p.exited)
	w63Check(t, len(k.adopt(n)) == 0 && n.processes.Session(id) == nil && n.processes.Provisional(key) == nil && !k.sessions.Present(id), "dead direct proc leaked a table")
}
