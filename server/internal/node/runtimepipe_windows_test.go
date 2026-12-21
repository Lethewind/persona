//go:build windows && (!node_shard || node_runtime)

package node

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

// Node.js on Windows cannot reach the Unix socket, so the host also listens on a named pipe, tells the runtimes it
// starts that pipe, and serves a runtime that dials it as it serves one on the socket.
func TestRuntimePipeServesRuntimes(t *testing.T) {
	rh := sharedHost(t)
	if !strings.HasPrefix(rh.pipe, `\\.\pipe\persona-runtime-`) {
		t.Fatalf("pipe %q", rh.pipe)
	}
	if rh.dialPath() != rh.pipe {
		t.Fatalf("runtimes are told %q, not the pipe %q", rh.dialPath(), rh.pipe)
	}
	timeout := 5 * time.Second
	c, err := winio.DialPipe(rh.pipe, &timeout)
	if err != nil {
		t.Fatal(err)
	}
	rt := runtimeOn(t, c, dshHello())
	if p, _ := rt.helloR["protocol"].(float64); int(p) != RuntimeProtocol {
		t.Fatalf("hello over the pipe answered %v", rt.helloR)
	}
	waitFor(t, "the runtime on the pipe listed as ready", func() bool { return len(rh.reg.ready()) == 1 })
	if s := rh.reg.launchers(); len(s) != 1 || s[0].Name != "dsh" {
		t.Fatalf("launchers %+v", s)
	}
}

// Each host gets a pipe of its own, so two nodes (or a name someone made first) never meet.
func TestRuntimePipeNamesDiffer(t *testing.T) {
	a, b := sharedHost(t), sharedHost(t)
	if a.pipe == "" || a.pipe == b.pipe {
		t.Fatalf("pipes %q and %q", a.pipe, b.pipe)
	}
}

// The pipe's DACL is protected and allows this account alone.
func TestRuntimePipeOnlyThisAccount(t *testing.T) {
	sd, err := currentUserOnlySDDL()
	if err != nil {
		t.Fatal(err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if want := "D:P(A;;GA;;;" + u.User.Sid.String() + ")"; sd != want {
		t.Fatalf("SDDL %q, want %q", sd, want)
	}
}

// Across a Windows Spawn handover, the outgoing RuntimeHost saves its pipe name inside the protected
// handover directory and closes its listener cleanly, and the replacement RuntimeHost reclaims the
// exact same pipe name so surviving companion runtimes can reconnect.
func TestRuntimePipeHandoverCleanRebuild(t *testing.T) {
	root := shortTempDir(t) // its runtime socket, <root>\run\sock\runtime.sock, stays under 108 bytes (#32723)
	sockDir := PrivateSocketDir(root)
	if err := EnsurePrivateDir(sockDir); err != nil {
		t.Fatal(err)
	}
	handoverDir := WindowsHandoverDir(root)

	ctx1, cancel1 := context.WithCancel(context.Background())
	rh1 := testRuntimeHost(t, "v1", filepath.Join(sockDir, "runtime.sock"))
	rh1.logger = log.New(io.Discard, "", 0)
	if err := listenTestRuntime(ctx1, rh1); err != nil {
		cancel1()
		t.Fatal(err)
	}
	pipe1 := rh1.PipeName()
	if !validRuntimePipeName(pipe1) {
		cancel1()
		t.Fatalf("invalid first pipe name %q", pipe1)
	}
	if err := SaveRuntimePipeHandover(handoverDir, pipe1); err != nil {
		cancel1()
		t.Fatalf("SaveRuntimePipeHandover: %v", err)
	}
	// Cleanly tear down the outgoing host before spawning the replacement.
	cancel1()
	rh1.WaitClosed()

	reclaimed, err := TakeRuntimePipeHandover(handoverDir)
	if err != nil || reclaimed != pipe1 {
		t.Fatalf("TakeRuntimePipeHandover = (%q, %v), want (%q, nil)", reclaimed, err, pipe1)
	}
	// One-shot: a second read sees nothing left behind.
	if again, err := TakeRuntimePipeHandover(handoverDir); err != nil || again != "" {
		t.Fatalf("second TakeRuntimePipeHandover = (%q, %v), want empty", again, err)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	rh2 := testRuntimeHost(t, "v2", filepath.Join(sockDir, "runtime.sock"))
	rh2.logger = log.New(io.Discard, "", 0)
	rh2.SetHandoverPipe(reclaimed)
	if err := listenTestRuntime(ctx2, rh2); err != nil {
		cancel2()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel2()
		rh2.WaitClosed()
	})
	if rh2.PipeName() != pipe1 {
		t.Fatalf("rebuilt pipe = %q, want reclaimed %q", rh2.PipeName(), pipe1)
	}

	timeout := 5 * time.Second
	c, err := winio.DialPipe(pipe1, &timeout)
	if err != nil {
		t.Fatalf("dial rebuilt runtime pipe %q: %v", pipe1, err)
	}
	rt := runtimeOn(t, c, dshHello())
	if p, _ := rt.helloR["protocol"].(float64); int(p) != RuntimeProtocol {
		t.Fatalf("hello over rebuilt pipe answered %v", rt.helloR)
	}
}

func TestRuntimePipeHandoverRejectsInvalidPipeNames(t *testing.T) {
	for _, bad := range []string{
		"",
		`\\.\pipe\other-0123456789abcdef`,
		`\\.\pipe\persona-runtime-short`,
		`\\.\pipe\persona-runtime-0123456789ABCDEF`,
		`\\.\pipe\persona-runtime-0123456789abcdef\..\x`,
	} {
		if validRuntimePipeName(bad) {
			t.Errorf("validRuntimePipeName(%q) = true, want false", bad)
		}
	}
	dir := filepath.Join(t.TempDir(), "handover")
	if err := SaveRuntimePipeHandover(dir, `\\.\pipe\evil`); err == nil {
		t.Fatal("SaveRuntimePipeHandover accepted an invalid pipe name")
	}
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, runtimePipeHandoverFile), []byte(`{"pipe":"\\\\.\\pipe\\evil"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := TakeRuntimePipeHandover(dir); err != nil || got != "" {
		t.Fatalf("TakeRuntimePipeHandover on invalid record = (%q, %v), want empty", got, err)
	}
}

func TestRuntimeHostWaitClosedReturnsOnTimeout(t *testing.T) {
	origTimeout := runtimePipeCloseTimeout
	runtimePipeCloseTimeout = 50 * time.Millisecond
	t.Cleanup(func() { runtimePipeCloseTimeout = origTimeout })

	var buf bytes.Buffer
	rh := &RuntimeHost{logger: log.New(&buf, "", 0)}
	rh.bgWG.Add(1)
	t.Cleanup(func() { rh.bgWG.Done() })

	started := time.Now()
	rh.WaitClosed()
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("WaitClosed blocked for %s, want bounded return around %s", elapsed, runtimePipeCloseTimeout)
	}
	if !strings.Contains(buf.String(), "timed out") {
		t.Fatalf("WaitClosed timeout log = %q, want timeout warning", buf.String())
	}
}
