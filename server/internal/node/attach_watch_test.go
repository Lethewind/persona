//go:build unix

package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"

	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// stdioTestNode is a Node as `node --stdio` makes it, in a home of its own, that scans no process of the machine.
func stdioTestNode(t *testing.T, home string) *Node {
	t.Helper()
	t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CODEX_CONFIG_DIR", "")
	t.Setenv("HERDR_CONFIG_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PATH", os.Getenv("PATH")) // New puts ~/.local/bin and the like in front
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.logger.SetOutput(io.Discard)
	testSetScan(n, func() map[int]claude.ProcEnv { return nil })
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	return n
}

// A node the hub started over ssh before the resident node (a Mac's starts at the desktop sign-in; a deploy restarts
// it) serves its connection itself, and used to for as long as the connection lasted: no node_resume_v1, no secret
// fills, until someone killed it (#24268). Now it says a resident node is installed, keeps looking without disturbing
// it (each look ends before a byte), waits while ending would cut work, takes its restart back when work began
// during the barrier, and then ends the connection as a planned restart, with no error, for the hub's next
// connection to be relayed to the resident node.
func TestStdioNodeMovesToAResidentNodeThatStartsLater(t *testing.T) {
	shortenSocketCheckEvery(t, 200*time.Millisecond)
	home := shortHome(t)
	n := stdioTestNode(t, home)
	look := residentLookEvery
	residentLookEvery = 20 * time.Millisecond
	t.Cleanup(func() { residentLookEvery = look })
	// Whether ending the connection would cut work: the next answers queued in script, else cut.
	var cut atomic.Bool
	script := make(chan bool, 8)
	wouldCut := connectionWouldCut
	connectionWouldCut = func(context.Context, *Node) bool {
		select {
		case v := <-script:
			return v
		default:
			return cut.Load()
		}
	}
	t.Cleanup(func() { connectionWouldCut = wouldCut })

	// A resident node ran here and stopped (the Mac restarted and nobody signed in yet): its socket file refuses.
	sock := AttachSocketPath()
	stale, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = stale.Close()
	n.ResidentSocket = sock
	if !slices.Contains(n.capabilities(), nodeproto.ResidentPending) || slices.Contains(n.capabilities(), nodeproto.NodeResume) {
		t.Fatalf("capabilities %v: want %s without %s", n.capabilities(), nodeproto.ResidentPending, nodeproto.NodeResume)
	}

	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	hub := rpc.New("h", h2nW)
	restarts, barriers := make(chan struct{}, 8), make(chan bool, 8)
	hub.OnEvent = func(event string, _ json.RawMessage) {
		if event == nodeproto.EventRestarting {
			restarts <- struct{}{}
		}
	}
	hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var b struct {
			RestartBarrier *bool `json:"restart_barrier"`
		}
		if method == "state.load" && json.Unmarshal(params, &b) == nil && b.RestartBarrier != nil {
			barriers <- *b.RestartBarrier
			return map[string]bool{"restart_ready": *b.RestartBarrier}, nil
		}
		return map[string]any{}, nil
	}
	hubCtx, hubStop := context.WithCancel(context.Background())
	go func() { _ = hub.Serve(hubCtx, n2hR) }()
	ctx, cancel := context.WithCancel(context.Background())
	served, serveErr := make(chan struct{}), error(nil)
	go func() {
		defer close(served)
		serveErr = serveStandalone(ctx, n, DefaultLocalConfig(), struct{ io.Reader }{h2nR}, n2hW) // a blocking stdin: nothing closes it
	}()
	t.Cleanup(func() {
		cancel()
		hubStop()
		_ = h2nW.Close()
		_ = n2hR.Close()
		select {
		case <-served:
		case <-time.After(30 * time.Second):
		}
	})
	callCtx, callDone := context.WithTimeout(context.Background(), 20*time.Second)
	defer callDone()
	if err := hub.Call(callCtx, "ping", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	n.sessionConfigReceived() // as node.configure does: the manager took the connection as its own

	quiet := func(why string) {
		t.Helper()
		select {
		case <-restarts:
			t.Fatalf("restart announced %s", why)
		case <-served:
			t.Fatalf("connection ended %s: %v", why, serveErr)
		case <-time.After(15 * residentLookEvery):
		}
	}
	quiet("with nothing listening on the socket")

	// The resident node starts while ending would cut work: the node waits, its looks writing nothing.
	cut.Store(true)
	hookBefore := socketFile(t, nodeclient.SocketPath())
	runtimeBefore := socketFile(t, RuntimeSocketPath())
	resident := openTestResident(t)
	ln := resident.sockets.binding(resident.config.AttachPath)
	looks := make(chan int64, 64)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			got, _ := io.Copy(io.Discard, c)
			_ = c.Close()
			select {
			case looks <- got:
			default:
			}
		}
	}()
	for range 3 {
		select {
		case got := <-looks:
			if got != 0 {
				t.Fatalf("a look wrote %d bytes to the resident node", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no look at the resident node's socket")
		}
	}
	config := resident.config
	rh := NewRuntimeHost("test", config.DataDir, config.RuntimePath)
	_, stopLocal := resident.sockets.startLocal(t.Context(), config, rh, newStandby(nil, t.Logf), t.Logf)
	defer stopLocal()
	quiet("while ending would cut work")
	if !os.SameFile(hookBefore, socketFile(t, nodeclient.SocketPath())) ||
		!os.SameFile(runtimeBefore, socketFile(t, RuntimeSocketPath())) {
		t.Fatal("late resident changed the busy standalone's socket pair")
	}

	// Work is done: the restart is announced, but work begins during the barrier, so it is taken back; at the next
	// look nothing would be cut on either side of the barrier, and the connection ends.
	for _, v := range []bool{false, true, false, false} {
		script <- v
	}
	next := func() (barrier bool) {
		t.Helper()
		select {
		case <-restarts:
		case <-time.After(10 * time.Second):
			t.Fatal("no restart announced once nothing would be cut")
		}
		select {
		case barrier = <-barriers:
		case <-time.After(10 * time.Second):
			t.Fatal("no restart barrier after the announcement")
		}
		return barrier
	}
	if !next() {
		t.Fatal("the first barrier did not prepare the restart")
	}
	select {
	case b := <-barriers:
		if b {
			t.Fatal("work began during the barrier and the restart was not taken back")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the restart was not taken back")
	}
	if !next() {
		t.Fatal("the next barrier did not prepare the restart")
	}
	select {
	case <-served:
		if serveErr != nil {
			t.Fatalf("the connection moved to the resident node and ended with %v", serveErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the connection did not end once the resident node listened")
	}
	waitWithin(t, socketCheckEvery+5*time.Second, "resident to acquire the relinquished pair", func() bool {
		hook := resident.sockets.binding(config.HookPath)
		runtime := resident.sockets.binding(config.RuntimePath)
		return hook != nil && runtime != nil && hook.matchesPath() && runtime.matchesPath()
	})
	got, err := nodeclient.Dial(t.Context(), sockRequest{Kind: "ping"})
	if err != nil || !strings.Contains(string(got), `"standby":true`) {
		t.Fatalf("resident did not serve the relinquished hook endpoint: %s, %v", got, err)
	}
	if hello := dialRuntimeAt(t, config.RuntimePath, dshHello()).helloR; hello["hub"] != false {
		t.Fatalf("resident did not serve hello while offline: %v", hello)
	}

}

// Only a node serving itself where a resident node ran announces it: not one with no resident node's socket on the
// computer (no resident node installed: install Persona Link), nor one that never looks (a resident node's own).
func TestResidentPendingNeedsTheSocketAndALook(t *testing.T) {
	home := shortHome(t)
	n := stdioTestNode(t, home)
	if slices.Contains(n.capabilities(), nodeproto.ResidentPending) {
		t.Fatal("announced without looking for a resident node")
	}
	n.ResidentSocket = filepath.Join(home, "a.sock")
	if slices.Contains(n.capabilities(), nodeproto.ResidentPending) {
		t.Fatal("announced with no resident node's socket on the computer")
	}
	writeFile(t, n.ResidentSocket, "")
	if !slices.Contains(n.capabilities(), nodeproto.ResidentPending) {
		t.Fatal("not announced with a resident node's socket on the computer")
	}
	residentOf(n) // a resident node's Node
	if slices.Contains(n.capabilities(), nodeproto.ResidentPending) {
		t.Fatal("a resident node's own Node announced it")
	}
}
