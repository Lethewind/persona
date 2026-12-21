//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func TestPackagedAgyCompanionLogsDialFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses an unused Unix socket path")
	}
	t.Setenv(runtimepkg.OverrideEnv, "")
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil {
		t.Fatal(err)
	}
	if pkg == nil {
		t.Skip("run go generate ./internal/runtimepkg to embed the companion")
	}
	js, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required to run the packaged companion")
	}
	t.Setenv("PERSONA_NODEJS", js)
	home := shortHome(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, "agy"))
	data := agyCompanionTestDir(t)
	socket := filepath.Join(data, "runtime.sock")
	host := NewRuntimeHost("test", data, socket)
	companion, err := host.launchAgyCompanion(t.Context(), filepath.Join(home, "unused-agy"), "builtin-agy-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { companion.stop(data) })
	name := "runner-" + companion.runner.conv + ".log"
	logPath := filepath.Join(data, "logs", name)
	want := "persona-agy: persona: dial " + socket + " failed: ENOENT"
	waitFor(t, "the packaged companion's dial diagnostic in "+name, func() bool {
		out, _ := os.ReadFile(logPath)
		select {
		case <-companion.runner.done:
			t.Fatalf("companion exited before logging its dial failure: %s", out)
		default:
		}
		return strings.Contains(string(out), want)
	})
	t.Logf("%s contains the missing runtime socket path and ENOENT", name)
}

func TestAgyBridgeCommandKeepsExternalRuntimeStore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	pkgRoot := filepath.Join(dir, "pkgs", agyPackage)
	for rel, body := range map[string]string{
		"antigravity/package.json":    `{"type":"module"}`,
		"antigravity/companion.mjs":   "console.log('ok')\n",
		"antigravity/desktop.mjs":     "console.log('ok')\n",
		"antigravity/mcp-proxy.mjs":   "export {}\n",
		"antigravity/media-guard.mjs": "export {}\n",
		"antigravity/lib/runtime.js":  "export {}\n",
		"runtime-sdk/package.json":    `{"type":"module"}`,
		"runtime-sdk/index.js":        "export {}\n",
		"runtime-sdk/lib/runtime.js":  "export {}\n",
	} {
		p := filepath.Join(pkgRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fakeNode := filepath.Join(dir, "node-22")
	if err := os.WriteFile(fakeNode, []byte("#!/bin/sh\nprintf 22.19.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, filepath.Join(dir, "pkgs"))
	t.Setenv("PERSONA_NODEJS", fakeNode)

	externalStore := filepath.Join(dir, "state", "runtime-packages", agyPackage)
	externalVersion := strings.Repeat("a", 64)
	externalProxy := filepath.Join(externalStore, externalVersion, "antigravity", "mcp-proxy.mjs")
	if err := os.MkdirAll(filepath.Dir(externalProxy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(externalProxy, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(externalVersion, filepath.Join(externalStore, "current")); err != nil {
		t.Fatal(err)
	}

	builtinStore := filepath.Join(dir, "state", "runtime-packages", agyPackage+"-builtin")
	busyVersion := strings.Repeat("b", 64)
	busyProxy := filepath.Join(builtinStore, busyVersion, "antigravity", "mcp-proxy.mjs")
	idleProxy := filepath.Join(builtinStore, strings.Repeat("c", 64), "antigravity", "mcp-proxy.mjs")
	for _, path := range []string{busyProxy, idleProxy} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("builtin\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lease := filepath.Join(builtinStore, ".active", busyVersion)
	if err := os.MkdirAll(lease, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lease, fmt.Sprintf("%d-2222222222222222", os.Getpid())), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	idleLease := filepath.Join(builtinStore, ".active", strings.Repeat("c", 64))
	if err := os.MkdirAll(idleLease, 0o700); err != nil {
		t.Fatal(err)
	}
	// This is an old node startup reservation, not a companion lease. It must not survive a same-PID exec upgrade.
	if err := os.WriteFile(filepath.Join(idleLease, fmt.Sprintf("%d-0000000000000000", os.Getpid())), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(dir, "state", "runtime.sock")
	rh := testRuntimeHost(t, "test", sock)
	lock := filepath.Join(builtinStore, ".install.lock")
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	owner := filepath.Join(lock, fmt.Sprintf("%d-1111111111111111", os.Getpid()))
	if err := os.WriteFile(owner, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := agyBridgeCommand(context.Background(), rh, "/usr/local/bin/agy", "builtin-agy-1-1"); err == nil {
		t.Fatal("built-in cleanup proceeded while the runtime-sdk store lock was live")
	}
	if _, err := os.Stat(idleProxy); err != nil {
		t.Fatalf("a blocked cleanup still removed an idle generation: %v", err)
	}
	if err := os.WriteFile(owner, []byte("not-this-process-start"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The same live PID with a different recorded start identity is a reused PID, so Go reclaims the stale lock.
	cmd, err := agyBridgeCommand(context.Background(), rh, "/usr/local/bin/agy", "builtin-agy-1-1")
	if err != nil {
		t.Fatalf("agyBridgeCommand: %v", err)
	}
	wantPrefix := builtinStore + string(filepath.Separator)
	if !strings.HasPrefix(cmd.Dir, wantPrefix) {
		t.Fatalf("cmd.Dir = %q, want isolated builtin prefix %q", cmd.Dir, wantPrefix)
	}
	reservation := filepath.Join(builtinStore, ".active", filepath.Base(cmd.Dir), fmt.Sprintf("%d-0000000000000000", os.Getpid()))
	if _, err := os.Stat(reservation); err != nil {
		t.Fatalf("the launched generation has no node-owned lease before companion registration: %v", err)
	}
	if got, err := os.ReadFile(externalProxy); err != nil || string(got) != "external\n" {
		t.Fatalf("external running version changed: data %q, error %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(externalStore, "current", "antigravity", "mcp-proxy.mjs")); err != nil {
		t.Fatalf("external current is no longer usable: %v", err)
	}
	if _, err := os.Stat(busyProxy); err != nil {
		t.Fatalf("built-in cleanup removed a generation with a live lease: %v", err)
	}
	if _, err := os.Stat(idleProxy); !os.IsNotExist(err) {
		t.Fatalf("idle built-in generation was not reclaimed: %v", err)
	}
	for _, flag := range []string{"--socket", sock, "--agy-bin", "/usr/local/bin/agy", "--no-update", "--parent-stdin", "--native-proxy-file", filepath.Join(filepath.Dir(sock), "agy-proxy"), "--instance", "builtin-agy-1-1"} {
		if !slices.Contains(cmd.Args, flag) {
			t.Fatalf("cmd.Args %v missing %q", cmd.Args, flag)
		}
	}
}

func TestAgyBridgeWakesOnExternalDisconnect(t *testing.T) {
	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() {
		findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe
	})
	agyBridgeProbeEvery = 30 * time.Second
	findAgyExecutable = func() string { return "agy" }
	synctest.Test(t, func(t *testing.T) {
		start := make(chan struct{}, 1)
		agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
			start <- struct{}{}
			return nil, errors.New("test companion")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", "runtime.sock")
		client, hello := startAgyHello(t, ctx, host, "external")
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		host.setAgyBridge(true)
		defer host.setAgyBridge(false)
		synctest.Wait()
		select {
		case <-start:
			t.Fatal("started while external agy was connected")
		default:
		}
		_ = client.Close()
		select {
		case <-start:
		case <-time.After(100 * time.Millisecond):
			t.Fatal("builtin agy did not resume within 100ms of external disconnect")
		}
	})
}

func TestAgyBridgeSupervisesAndYieldsToExternalRuntime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "starts")
	swap(t, &agyBridgeRestartMin, 10*time.Millisecond)
	swap(t, &agyBridgeProbeEvery, 10*time.Millisecond)
	var probes atomic.Int32
	swap(t, &findAgyExecutable, func() string {
		probes.Add(1)
		return "/opt/agent/bin/agy"
	})
	swap(t, &agyBridgeCommand, func(ctx context.Context, rh *RuntimeHost, agyBin, instance string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, agyBin), nil
	})

	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	if pkg, _ := runtimepkg.Load(agyPackage); pkg != nil {
		hello["companion_hash"] = pkg.Hash
	}
	ext := dialRuntime(t, n, hello)

	// While an external agy runtime is connected, the built-in supervisor yields.
	n.runtimeHost.setAgyBridge(true)
	defer n.runtimeHost.setAgyBridge(false)
	waitFor(t, "probed while external agy runtime connected", func() bool { return probes.Load() >= 2 })
	if len(starts(marks)) != 0 {
		t.Fatalf("started while external agy runtime was connected: %v", starts(marks))
	}

	// Once the external runtime leaves, the built-in supervisor starts companion.mjs and stops cleanly.
	_ = ext.conn.Close()
	waitFor(t, "built-in agy companion supervised", func() bool { return len(starts(marks)) == 1 && agySupervised(n.runtimeHost) })
	if got := starts(marks); got[0] != "/opt/agent/bin/agy" {
		t.Fatalf("unexpected agy binary: %v", got)
	}
	n.runtimeHost.setAgyBridge(false)
	if got := starts(marks); len(got) != 2 || got[1] != "stopped" {
		t.Fatalf("companion was not stopped cleanly: %v", got)
	}
}

func TestAgyBridgeYieldsWhenExternalRuntimeConnectsAfterStart(t *testing.T) {
	t.Run("settled", func(t *testing.T) { testAgyBridgeHandoff(t, false) })
	t.Run("deadline", func(t *testing.T) { testAgyBridgeHandoff(t, true) })
}

func testAgyBridgeHandoff(t *testing.T, expires bool) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "starts")
	swap(t, &agyBridgeRestartMin, 10*time.Millisecond)
	swap(t, &agyBridgeProbeEvery, 10*time.Millisecond)
	var probes atomic.Int32
	swap(t, &findAgyExecutable, func() string {
		probes.Add(1)
		return "/opt/agent/bin/agy"
	})
	instances := make(chan string, 4)
	swap(t, &agyBridgeCommand, func(ctx context.Context, rh *RuntimeHost, agyBin, instance string) (*exec.Cmd, error) {
		instances <- instance
		return markedUntilTerm(marks, agyBin), nil
	})

	n, hub := runtimeNode(t)
	assistantHub(hub)
	if expires {
		n.runtimeHost.agy().yieldGrace = 100 * time.Millisecond
	}

	// Start the built-in companion first and register its socket connection as the supervised instance.
	n.runtimeHost.setAgyBridge(true)
	defer n.runtimeHost.setAgyBridge(false)
	builtinInstance := <-instances
	waitFor(t, "built-in agy companion started", func() bool { return len(starts(marks)) == 1 })

	builtinHello := assistantRuntimeHello()
	builtinHello["runtime"], builtinHello["agent"], builtinHello["launcher"], builtinHello["instance"] = "agy", "agy", "agy", builtinInstance
	builtin := dialRuntime(t, n, builtinHello)
	n.runtimeHost.reg.mu.Lock()
	handle := n.runtimeHost.reg.byRuntime(agyRuntimeID)
	n.runtimeHost.reg.mu.Unlock()
	const session = "active"
	setStatus := func(status string) {
		t.Helper()
		if err := builtin.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{SessionID: session, Status: status}}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "session status "+status, func() bool {
			handle.mu.Lock()
			defer handle.mu.Unlock()
			return len(handle.sessions) == 1 && handle.sessions[0].Status == status
		})
	}
	setStatus(proto.StatusWorking)
	callCtx, cancelCall := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancelCall()
	var reply chan struct{}
	var callDone <-chan error
	if !expires {
		reply, callDone = holdAgyCall(t, callCtx, builtin, handle)
	}

	started := time.Now()
	external, hello := startAgyHello(t, callCtx, n.runtimeHost, "external")
	if !expires {
		waitWithin(t, time.Second, "builtin agy stopped admitting new calls", func() bool {
			err := handle.peer.Call(callCtx, "test.probe", nil, nil)
			if errors.Is(err, rpc.ErrSuspended) {
				return true
			}
			if err != nil {
				t.Fatalf("builtin agy disconnected during a pending call: %v", err)
			}
			return false
		})
		close(reply)
		if err := <-callDone; err != nil {
			t.Fatalf("pending builtin call was interrupted: %v", err)
		}
		setStatus(proto.StatusIdle)
	}
	if err := <-hello; err != nil {
		t.Fatalf("external runtime registration: %v", err)
	}
	if expires && time.Since(started) < n.runtimeHost.agy().yieldGrace {
		t.Fatal("external runtime registered before the grace window elapsed")
	}

	waitWithin(t, time.Second, "built-in agy companion yielded and stopped", func() bool {
		got := starts(marks)
		return len(got) == 2 && got[1] == "stopped"
	})
	probesBefore := probes.Load()
	waitFor(t, "probed while external agy runtime stayed connected", func() bool { return probes.Load() >= probesBefore+2 })
	if got := starts(marks); len(got) != 2 {
		t.Fatalf("built-in companion restarted while external runtime was connected: %v", got)
	}
	n.runtimeHost.reg.mu.Lock()
	active := n.runtimeHost.reg.byRuntime(agyRuntimeID)
	var activeInst string
	if active != nil {
		active.mu.Lock()
		activeInst = active.hello.Instance
		active.mu.Unlock()
	}
	n.runtimeHost.reg.mu.Unlock()
	if activeInst != "external" {
		t.Fatalf("active agy instance = %q, want external", activeInst)
	}

	// Once the external runtime disconnects, the built-in supervisor resumes.
	_ = external.Close()
	waitFor(t, "built-in agy companion resumed after external disconnect", func() bool { return len(starts(marks)) == 3 && agySupervised(n.runtimeHost) })
	n.runtimeHost.setAgyBridge(false)
	if got := starts(marks); len(got) != 4 || got[3] != "stopped" {
		t.Fatalf("resumed companion was not stopped cleanly: %v", got)
	}
}

func holdAgyCall(t *testing.T, ctx context.Context, builtin *fakeRuntime, handle *runtimeConn) (chan struct{}, <-chan error) {
	t.Helper()
	started, reply := make(chan struct{}), make(chan struct{})
	builtin.mu.Lock()
	builtin.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "test.hold" {
			close(started)
			select {
			case <-reply:
			case <-builtin.peer.Done():
			}
		}
		return nil, nil
	}
	builtin.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- handle.peer.Call(ctx, "test.hold", nil, nil) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("builtin did not receive the pending call")
	}
	return reply, done
}

// agySupervised: the bridge has launched its companion and supervises it, so a stop now sends it a TERM. Its start
// mark comes earlier, mid-launch; a stop then abandons the launch, and the runner kills the companion outright.
func agySupervised(rh *RuntimeHost) bool {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	return rh.agy().pid > 0
}

func TestAgyBridgeCancelsHandoffWhenExternalDisconnects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", "runtime.sock")
		host.agy().instance = "builtin"
		builtin, hello := startAgyHello(t, ctx, host, "builtin")
		defer builtin.Close()
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		handle, _ := host.agyPeers("builtin")
		host.reg.setSessions(handle, []proto.Session{{SessionID: "active", Status: proto.StatusWorking}})
		external, hello := startAgyHello(t, ctx, host, "external")
		synctest.Wait()
		select {
		case err := <-hello:
			t.Fatalf("external runtime did not wait for the working session: %v", err)
		default:
		}
		if err := handle.peer.Call(ctx, "test.probe", nil, nil); !errors.Is(err, rpc.ErrSuspended) {
			t.Fatalf("builtin RPC during drain: %v, want suspended", err)
		}
		_ = external.Close()
		synctest.Wait()
		// The companion answers again (it has no handler for the probe: an error from its side), not the suspension.
		var answered *rpc.Error
		if err := handle.peer.Call(ctx, "test.probe", nil, nil); !errors.As(err, &answered) {
			t.Fatalf("builtin RPC after canceled drain: %v", err)
		}
	})
}

func TestAgyBridgeJSRuntimeRequiresSQLite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	writeFakeNode := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	noSQLite := writeFakeNode("node-20", "exit 1")
	t.Setenv("PERSONA_NODEJS", noSQLite)
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	if js, err := findAgyJSRuntime(context.Background()); err == nil && js.Path == noSQLite {
		t.Fatalf("accepted Node without node:sqlite: %+v", js)
	}

	withSQLite := writeFakeNode("node-22", "printf 22.14.0")
	t.Setenv("PERSONA_NODEJS", withSQLite)
	js, err := findAgyJSRuntime(context.Background())
	if err != nil || js.Path != withSQLite {
		t.Fatalf("findAgyJSRuntime = %+v, %v; want %s", js, err, withSQLite)
	}
}

func TestAgyBridgeJSRuntimeDiscoversFnm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	hideMachineAgents(t)
	home := t.TempDir()
	t.Setenv("PERSONA_NODEJS", "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)

	writeFnmNode := func(root, version, body string) string {
		p := filepath.Join(root, "node-versions", version, "installation", "bin", "node")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	defaultRoot := filepath.Join(home, ".local", "share", "fnm")
	_ = writeFnmNode(defaultRoot, "v18.20.8", "exit 1")
	v22 := writeFnmNode(defaultRoot, "v22.22.0", "printf 22.22.0")
	v24 := writeFnmNode(defaultRoot, "v24.13.0", "printf 24.13.0")

	js, err := findAgyJSRuntime(context.Background())
	if err != nil || js.Path != v24 || js.Version != "24.13.0" {
		t.Fatalf("findAgyJSRuntime default fnm = %+v, %v; want %s (24.13.0)", js, err, v24)
	}

	// Removing the newest version falls back to the older SQLite-capable version and skips v18.
	if err := os.Remove(v24); err != nil {
		t.Fatal(err)
	}
	js, err = findAgyJSRuntime(context.Background())
	if err != nil || js.Path != v22 || js.Version != "22.22.0" {
		t.Fatalf("findAgyJSRuntime fallback fnm = %+v, %v; want %s (22.22.0)", js, err, v22)
	}

	// Custom FNM_DIR takes precedence over default directories.
	customRoot := filepath.Join(t.TempDir(), "custom-fnm")
	t.Setenv("FNM_DIR", customRoot)
	customV24 := writeFnmNode(customRoot, "v24.2.0", "printf 24.2.0")
	js, err = findAgyJSRuntime(context.Background())
	if err != nil || js.Path != customV24 || js.Version != "24.2.0" {
		t.Fatalf("findAgyJSRuntime custom FNM_DIR = %+v, %v; want %s (24.2.0)", js, err, customV24)
	}

	// If no fnm version supports node:sqlite, findAgyJSRuntime reports the probe failure.
	t.Setenv("FNM_DIR", "")
	if err := os.Remove(v22); err != nil {
		t.Fatal(err)
	}
	if js, err := findAgyJSRuntime(context.Background()); err == nil || !strings.Contains(err.Error(), "Node.js 22.5+") {
		t.Fatalf("findAgyJSRuntime without SQLite = %+v, %v; want Node.js 22.5+ error", js, err)
	}
}

func TestAgyChannelForResolvesIsolatedPoolsOnDemand(t *testing.T) {
	n := &Node{bin: "/usr/local/bin/personad"}
	n.setCatalog([]proto.ManagedLauncher{
		{Name: "claude-gw", APIKey: "claude-key"},
		{Name: "gw-b", Agent: "agy", BaseURL: "https://gw-b.example.com", APIKey: "key-b", Rev: "rev-b1"},
		{Name: "gw-a", Agent: "agy", BaseURL: "https://gw-a.example.com", APIKey: "key-a", Rev: "rev-a1"},
		{Name: "agy-signin", Agent: "agy"},
	})

	// Native agy and a keyless managed agy launcher both route to the native OAuth pool (nil channel spec).
	if ch, err := n.agyChannelFor(t.Context(), "agy"); err != nil || ch != nil {
		t.Fatalf("native agy channel = %+v, %v; want nil", ch, err)
	}
	if ch, err := n.agyChannelFor(t.Context(), "agy-signin"); err != nil || ch != nil {
		t.Fatalf("keyless agy channel = %+v, %v; want nil", ch, err)
	}

	// Each managed agy launcher resolves its own isolated pool key and credentials without overwriting others.
	chA, err := n.agyChannelFor(t.Context(), "gw-a")
	if err != nil || chA == nil {
		t.Fatalf("gw-a channel = %+v, %v", chA, err)
	}
	chB, err := n.agyChannelFor(t.Context(), "gw-b")
	if err != nil || chB == nil {
		t.Fatalf("gw-b channel = %+v, %v", chB, err)
	}
	if chA.ID != "gw-a" || chA.AuthMode != "gemini-api-key" || chA.Rev != "rev-a1" ||
		chA.Env["GOOGLE_GEMINI_BASE_URL"] != "https://gw-a.example.com" ||
		chA.Env["GEMINI_API_KEY"] != "key-a" || chA.Env["PERSONA_AGY_MODEL_PROVIDER"] != "gemini" {
		t.Fatalf("unexpected gw-a spec: %+v", chA)
	}
	if chB.ID != "gw-b" || chB.AuthMode != "gemini-api-key" || chB.Rev != "rev-b1" ||
		chB.Env["GOOGLE_GEMINI_BASE_URL"] != "https://gw-b.example.com" ||
		chB.Env["GEMINI_API_KEY"] != "key-b" || chB.Env["PERSONA_AGY_MODEL_PROVIDER"] != "gemini" {
		t.Fatalf("unexpected gw-b spec: %+v", chB)
	}

	// Rotating the key without an explicit rev still yields a distinct deterministic rev hash.
	n.setCatalog([]proto.ManagedLauncher{
		{Name: "gw-a", Agent: "agy", BaseURL: "https://gw-a.example.com", APIKey: "key-a-v2"},
	})
	chA2, err := n.agyChannelFor(t.Context(), "gw-a")
	if err != nil || chA2 == nil || chA2.Rev == "" || chA2.Rev == chA.Rev {
		t.Fatalf("rotated gw-a spec = %+v, %v; want new rev != %q", chA2, err, chA.Rev)
	}

	// Companion control-plane env never carries channel secrets or PERSONA_AGY_MODEL_PROVIDER.
	rh := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
	bridgeEnv := agyBridgeEnv(t.Context(), rh, []string{"PATH=/usr/bin"})
	for _, kv := range bridgeEnv {
		if strings.HasPrefix(kv, "GEMINI_API_KEY=") || strings.HasPrefix(kv, "GOOGLE_GEMINI_BASE_URL=") || strings.HasPrefix(kv, "PERSONA_AGY_MODEL_PROVIDER=") {
			t.Fatalf("companion control-plane env leaked channel setting: %s", kv)
		}
	}
}

// Redline regression test: catalog updates (adding a managed agy launcher, expanding scope, rotating key/BaseURL)
// must never stop or restart a running Antigravity companion or interrupt active sessions.
func TestAgyCatalogChangesNeverRestartRunningCompanion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "starts")
	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
	agyBridgeProbeEvery = 10 * time.Millisecond
	var probes atomic.Int32
	findAgyExecutable = func() string {
		probes.Add(1)
		return filepath.Join(dir, "agy")
	}
	writeAgy(t, filepath.Join(dir, "agy"), "v1")
	agyBridgeCommand = func(_ context.Context, rh *RuntimeHost, _, _ string) (*exec.Cmd, error) {
		for _, kv := range agyBridgeEnv(t.Context(), rh, []string{"PATH=/usr/bin"}) {
			if strings.HasPrefix(kv, "GEMINI_API_KEY=") || strings.HasPrefix(kv, "PERSONA_AGY_MODEL_PROVIDER=") {
				t.Errorf("companion started with channel secret in control-plane env: %s", kv)
			}
		}
		return markedUntilTerm(marks, "start"), nil
	}

	n, hub := runtimeNode(t)
	assistantHub(hub)
	n.runtimeHost.setAgyBridge(true)
	defer n.runtimeHost.setAgyBridge(false)
	waitFor(t, "companion started once", func() bool { return slices.Equal(starts(marks), []string{"start"}) })

	// Push managed agy launchers, expand scope, rotate key/BaseURL/rev, and remove them.
	n.setCatalog([]proto.ManagedLauncher{
		{Name: "gw-one", Agent: "agy", BaseURL: "https://gw1.example.com", APIKey: "secret-1", Rev: "r1"},
	})
	n.setCatalog([]proto.ManagedLauncher{
		{Name: "gw-one", Agent: "agy", BaseURL: "https://gw1.example.com", APIKey: "secret-2", Rev: "r2"},
		{Name: "gw-two", Agent: "agy", BaseURL: "https://gw2.example.com", APIKey: "secret-3", Rev: "r1"},
	})
	n.setCatalog(nil)

	probesAfter := probes.Load()
	waitFor(t, "probes continued after catalog changes", func() bool { return probes.Load() >= probesAfter+5 })
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("catalog/scope/key changes restarted the running companion: %v", got)
	}
}

// A Persona-managed agy launcher with a key reaches a herdr pane the way a managed Claude launcher does: the pane
// types `personad launch <name>` (the name, never the key), and launch gets the launcher's environment from the node
// and starts agy with the Gemini provider setting (#13762).
func TestManagedAgyLauncherPaneStartAndResumeCarryNoSecret(t *testing.T) {
	const key = "pane-secret-key"
	l := proto.ManagedLauncher{Name: "agy-gw", Agent: "agy", BaseURL: "https://gateway.example.com", APIKey: key}
	n := &Node{bin: "/usr/local/bin/personad"}
	n.setCatalog([]proto.ManagedLauncher{l})

	env := managedEnv(l)
	if !slices.Equal(env, []string{"GOOGLE_GEMINI_BASE_URL=https://gateway.example.com", "GEMINI_API_KEY=" + key}) {
		t.Fatalf("launcher env = %v", env)
	}

	start := workAgentCommand(n.launcherCommand("agy-gw"), "agy", "gemini-4-neon-high", "high", proto.ModeBypass)
	if want := "/usr/local/bin/personad launch agy-gw --model gemini-4-neon-high --effort high --dangerously-skip-permissions"; start != want {
		t.Fatalf("start command = %q, want %q", start, want)
	}
	spec := agentLaunch{Agent: agyAgent, Launcher: "agy-gw", Model: "gemini-4-neon-high", Effort: "high", Mode: proto.ModeBypass, AgyConversation: "11111111-2222-3333-4444-555555555555"}
	argv, ok := n.agentResumeArgv(spec, "11111111-2222-3333-4444-555555555555")
	if !ok || !strings.Contains(argv[1], "launch agy-gw --model") || !strings.Contains(argv[1], "--conversation 11111111-2222-3333-4444-555555555555") {
		t.Fatalf("resume argv = %q, %v", argv, ok)
	}
	for _, typed := range []string{start, strings.Join(argv, " ")} {
		if strings.Contains(typed, key) || strings.Contains(typed, "gateway.example.com") {
			t.Fatalf("the pane's typed command carries the provider's secret or address: %q", typed)
		}
	}

	// What personad launch then execs: agy with the provider setting before the pane's own flags, the key in the env.
	got := launchArgv(agyAgent, []string{"--model", "gemini-4-neon-high", "--dangerously-skip-permissions"}, nil, "", "", env, "")
	want := []string{"agy", "--settings", `{"modelProvider":"gemini"}`, "--model", "gemini-4-neon-high", "--dangerously-skip-permissions"}
	if !slices.Equal(got, want) {
		t.Fatalf("launch argv = %q, want %q", got, want)
	}
	for _, a := range got {
		if strings.Contains(a, key) {
			t.Fatalf("argv carries the key: %q", got)
		}
	}
}

func TestCustomAntigravityRuntimeCoexistsWithBuiltinAgy(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)

	builtinHello := assistantRuntimeHello()
	builtinHello["runtime"], builtinHello["agent"], builtinHello["launcher"], builtinHello["instance"] = "agy", "agy", "agy", "builtin-1"
	_ = dialRuntime(t, n, builtinHello)

	customHello := assistantRuntimeHello()
	customHello["runtime"], customHello["agent"], customHello["launcher"], customHello["instance"] = "agy-wrap", "agy", "agy-wrap", "custom-1"
	customHello["name"] = "Antigravity Wrapped"
	customHello["launchers"] = []map[string]any{{"name": "agy-wrap", "agent": "agy", "display_name": "Antigravity Wrapped"}}
	_ = dialRuntime(t, n, customHello)

	if _, external := n.runtimeHost.agyPeers("builtin-1"); external {
		t.Fatal("custom runtime id agy-wrap must not be treated as an external agy peer that makes built-in yield")
	}
	if h := n.assistantRuntime("agy"); h == nil || h.hello.Runtime != "agy" {
		t.Fatalf("assistantRuntime(agy) = %v, want agy runtime", h)
	}
	if h := n.assistantRuntime("agy-wrap"); h == nil || h.hello.Runtime != "agy-wrap" {
		t.Fatalf("assistantRuntime(agy-wrap) = %v, want agy-wrap runtime", h)
	}
}

// The companion keeps the agy it started on until the node notices another (#14533): one replaced in place (an update)
// or installed elsewhere with the old one removed restarts it on the agy found now; an unchanged one never does.
func TestAgyBridgeRestartsOnANewAgyBinary(t *testing.T) {
	dir := t.TempDir()
	first, moved := filepath.Join(dir, "a", "agy"), filepath.Join(dir, "b", "agy")
	writeAgy(t, first, "v1")
	var where atomic.Value
	where.Store(first)
	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
	agyBridgeProbeEvery = 10 * time.Millisecond
	findAgyExecutable = func() string { return where.Load().(string) }
	started := make(chan string, 8)
	agyBridgeCommand = func(_ context.Context, _ *RuntimeHost, agyBin, _ string) (*exec.Cmd, error) {
		started <- agyBin
		return exec.Command("sleep", "30"), nil
	}
	host := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
	logs := &syncBuffer{}
	host.logger = log.New(logs, "", 0)
	host.setAgyBridge(true)
	defer host.setAgyBridge(false)
	next := func(what string) string {
		t.Helper()
		select {
		case bin := <-started:
			return bin
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the companion was not (re)started; log:\n%s", what, logs.String())
			return ""
		}
	}
	if got := next("first start"); got != first {
		t.Fatalf("first start on %q, want %q", got, first)
	}
	waitFor(t, "the bridge to start supervising the original binary", func() bool {
		return strings.Contains(logs.String(), "agy runtime: running")
	})
	select {
	case bin := <-started:
		t.Fatalf("restarted on an unchanged agy (%s); log:\n%s", bin, logs.String())
	case <-time.After(150 * time.Millisecond): // fifteen probes
	}

	writeAgy(t, first, "v2")
	if got := next("replaced in place"); got != first {
		t.Fatalf("restart after an update on %q, want %q", got, first)
	}

	writeAgy(t, moved, "v3")
	where.Store(moved)
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if got := next("installed elsewhere"); got != moved {
		t.Fatalf("restart after a move on %q, want %q", got, moved)
	}
}

// A new agy does not cut the companion's work: while one of its sessions is working the restart waits (the old file
// keeps running it), and it happens once the session is idle.
func TestAgyBridgeRestartWaitsForAWorkingSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	bin, marks := filepath.Join(dir, "agy"), filepath.Join(dir, "marks")
	writeAgy(t, bin, "v1")
	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
	agyBridgeProbeEvery = 10 * time.Millisecond
	findAgyExecutable = func() string { return bin }
	agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	logs := &syncBuffer{}
	host.logger = log.New(logs, "", 0)
	host.setAgyBridge(true)
	defer host.setAgyBridge(false)
	waitFor(t, "the bridge to start supervising the companion", func() bool {
		return slices.Equal(starts(marks), []string{"start"}) && strings.Contains(logs.String(), "agy runtime: running")
	})

	// the companion's own connection, with one session at work
	instance := host.builtinAgyInstance()
	client, hello := startAgyHello(t, ctx, host, instance)
	if err := <-hello; err != nil {
		t.Fatal(err)
	}
	var builtin *runtimeConn
	waitFor(t, "the companion registered", func() bool { builtin, _ = host.agyPeers(instance); return builtin != nil })
	status := func(s string) {
		builtin.mu.Lock()
		builtin.sessions = []proto.Session{{SessionID: "s1", Status: s}}
		builtin.mu.Unlock()
	}
	status(proto.StatusWorking)

	writeAgy(t, bin, "v2")
	waitFor(t, "the restart to wait for the session", func() bool {
		return strings.Contains(logs.String(), "agy at "+bin+" was replaced; restarting once no agy session is working")
	})
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the companion was stopped while its session was working: %v", got)
	}

	status(proto.StatusIdle)
	waitFor(t, "the restart once the session is idle", func() bool { return slices.Contains(starts(marks), "stopped") })
	_ = client.Close() // the old companion's connection goes with it
	waitFor(t, "the companion started again", func() bool { m := starts(marks); return len(m) >= 3 && m[2] == "start" })
}

// A session whose turn ended keeps the companion working while finite background work it started still runs (#17200):
// a command, workflow or subagent, as a Background entry or a running Subagents / Workflows entry. A standing schedule
// (kind monitor) never ends and does not.
func TestAgyWorkingCountsFiniteBackgroundWork(t *testing.T) {
	idle := func(edit func(*proto.Session)) proto.Session {
		s := proto.Session{SessionID: "s1", Status: proto.StatusIdle}
		if edit != nil {
			edit(&s)
		}
		return s
	}
	task := func(kind proto.BackgroundTaskKind) proto.BackgroundTask {
		t := proto.BackgroundTask{ID: "s1/task-1", Kind: kind, StartedAt: time.Now()}
		if kind == proto.BackgroundTaskKindShell {
			t.Command = "make test" // a matched run_command carries its command line
		}
		return t
	}
	for _, tc := range []struct {
		name     string
		sessions []proto.Session
		want     bool
	}{
		{"no sessions", nil, false},
		{"idle", []proto.Session{idle(nil)}, false},
		{"working", []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}, true},
		{"background command", []proto.Session{idle(func(s *proto.Session) { s.Background = []proto.BackgroundTask{task("shell")} })}, true},
		{"background workflow", []proto.Session{idle(func(s *proto.Session) { s.Background = []proto.BackgroundTask{task("workflow")} })}, true},
		{"background subagent", []proto.Session{idle(func(s *proto.Session) { s.Background = []proto.BackgroundTask{task("agent")} })}, true},
		{"only monitor schedules", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{task("monitor"), {ID: "s1/task-2", Kind: "monitor"}}
		})}, false},
		{"cron schedule reported as a shell", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "shell", Description: "Cron: */5 * * * * Poll"}}
		})}, false},
		{"command described as cron", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "shell", Description: "Cron: rotate logs", Command: "./rotate.sh"}}
		})}, true},
		{"unmatched timer reported as a shell", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "shell", Description: "Timer: 60s"}}
		})}, false},
		{"unmatched task reported as a shell", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "shell", Description: "Check status"}}
		})}, false},
		{"one-shot timer (monitor)", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "monitor", Description: "Timer: 60s"}}
		})}, false},
		{"monitor beside a command", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{task("monitor"), {ID: "s1/task-2", Kind: "shell", Command: "./serve"}}
		})}, true},
		{"running subagent", []proto.Session{idle(func(s *proto.Session) { s.Subagents = []proto.Subagent{{ID: "a1", Running: true}} })}, true},
		{"finished subagent", []proto.Session{idle(func(s *proto.Session) { s.Subagents = []proto.Subagent{{ID: "a1"}} })}, false},
		{"running workflow", []proto.Session{idle(func(s *proto.Session) {
			s.Workflows = []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowRunning, Running: true}}
		})}, true},
		{"finished workflow", []proto.Session{idle(func(s *proto.Session) {
			s.Workflows = []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowCompleted}}
		})}, false},
		{"another session's command", []proto.Session{idle(nil), {SessionID: "s2", Status: proto.StatusDone,
			Background: []proto.BackgroundTask{{ID: "s2/task-1", Kind: "shell", Command: "make test"}}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &runtimeConn{sessions: tc.sessions}
			if got := h.agyWorking(); got != tc.want {
				t.Fatalf("agyWorking() = %v, want %v", got, tc.want)
			}
		})
	}
}

// agyWorking reads the companion's runtime.sessions as the node keeps them: the background rows the companion sends
// (integrations/antigravity/lib/background.js backgroundRow) keep their kinds through normalizeRuntimeSessions, so a
// command holds the drain and a schedule alone does not; a stopped session's tasks are dropped (#17200).
func TestAgyWorkingReadsTheCompanionsList(t *testing.T) {
	reg := newRuntimeRegistry()
	h := reg.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID
	id := agyAgent + "-" + agyTestID
	pushTasks := func(status string, tasks ...string) bool {
		t.Helper()
		raw := fmt.Sprintf(`{"sessions":[{"session_id":%q,"status":%q,"background":[%s]}]}`, id, status, strings.Join(tasks, ","))
		var p struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		reg.setSessions(h, normalizeRuntimeSessions(h, p.Sessions))
		return h.agyWorking()
	}
	push := func(status string, kinds ...string) bool {
		t.Helper()
		var tasks []string
		for i, kind := range kinds {
			command := ""
			if kind == "shell" {
				command = `,"command":"make test"` // a matched run_command carries its command line
			}
			tasks = append(tasks, fmt.Sprintf(`{"id":"%s/task-%d","kind":%q%s,"started_at":"2026-11-28T09:00:00Z"}`, agyTestID, i+1, kind, command))
		}
		return pushTasks(status, tasks...)
	}
	if !push(proto.StatusIdle, "monitor", "shell") {
		t.Error("an idle session with a background command does not hold the drain")
	}
	if !push(proto.StatusIdle, "workflow") || !push(proto.StatusIdle, "agent") {
		t.Error("an idle session with a background workflow or subagent does not hold the drain")
	}
	if push(proto.StatusIdle, "monitor") {
		t.Error("a standing schedule alone holds the drain")
	}
	if push(proto.StatusOffline, "shell") {
		t.Error("a stopped session's tasks hold the drain")
	}
	if push(proto.StatusIdle) {
		t.Error("an idle session with nothing running holds the drain")
	}
	// A cron schedule whose start notice the companion could not match to its call arrives as a shell (background.js
	// extractBackground's default); its description still says it is one.
	unmatchedCron := `{"id":"` + agyTestID + `/task-1","kind":"shell","description":"Cron: */30 * * * * Check status","started_at":"2026-11-28T09:00:00Z"}`
	if pushTasks(proto.StatusIdle, unmatchedCron) {
		t.Error("a cron schedule reported as a shell holds the drain")
	}
	command := `{"id":"` + agyTestID + `/task-2","kind":"shell","description":"Run the tests","command":"make test","started_at":"2026-11-28T09:00:00Z"}`
	unmatchedCommand := `{"id":"` + agyTestID + `/task-3","kind":"shell","description":"Wait for ready","started_at":"2026-11-28T09:00:00Z"}`
	if !pushTasks(proto.StatusIdle, unmatchedCron, command) {
		t.Error("a background command beside a cron schedule does not hold the drain")
	}
	// Unmatched tasks (no command line) and schedules cannot be told apart from the row, so neither holds the drain:
	// a misread one must never keep an upgrade waiting forever.
	if pushTasks(proto.StatusIdle, unmatchedCommand) {
		t.Error("an unmatched task without its command line holds the drain")
	}
}

// A new agy waits for a background command a session left running, as it does for a working turn (#17200), and both
// the restart and waitAgyIdle go ahead once only a standing schedule (monitor) is left.
func TestAgyBridgeRestartWaitsForFiniteBackgroundWork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	bin, marks := filepath.Join(dir, "agy"), filepath.Join(dir, "marks")
	writeAgy(t, bin, "v1")
	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
	agyBridgeProbeEvery = 10 * time.Millisecond
	var probes atomic.Int32 // the bridge looks up agy once per probe, before it asks whether the companion is busy
	findAgyExecutable = func() string {
		probes.Add(1)
		return bin
	}
	agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	logs := &syncBuffer{}
	host.logger = log.New(logs, "", 0)
	host.setAgyBridge(true)
	defer host.setAgyBridge(false)
	waitFor(t, "the companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })

	instance := host.builtinAgyInstance()
	client, hello := startAgyHello(t, ctx, host, instance)
	if err := <-hello; err != nil {
		t.Fatal(err)
	}
	var builtin *runtimeConn
	waitFor(t, "the companion registered", func() bool { builtin, _ = host.agyPeers(instance); return builtin != nil })
	monitor := proto.BackgroundTask{ID: "s1/task-1", Kind: "monitor", Description: "Cron: */5 * * * *"}
	background := func(tasks ...proto.BackgroundTask) {
		builtin.mu.Lock()
		builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusIdle, Background: tasks}}
		builtin.mu.Unlock()
	}
	command := proto.BackgroundTask{ID: "s1/task-2", Kind: "shell", Command: "make test"}

	// waitAgyIdle (the external-runtime handoff's wait) holds while the command runs. Without it waitAgyIdle returns on
	// its first look, with no tick to wait for, so the window below only has to outlast a goroutine start.
	background(monitor, command)
	idle := make(chan struct{})
	go func() {
		builtin.waitAgyIdle(ctx)
		close(idle)
	}()
	select {
	case <-idle:
		t.Fatal("waitAgyIdle returned while a background command was running")
	case <-time.After(100 * time.Millisecond):
	}
	background(monitor)
	select {
	case <-idle:
	case <-time.After(5 * time.Second):
		t.Fatal("waitAgyIdle still waits with only a monitor schedule left")
	}

	// So does the restart on a new agy.
	background(monitor, command)
	writeAgy(t, bin, "v2")
	waitFor(t, "the restart to wait for the background command", func() bool {
		return strings.Contains(logs.String(), "agy at "+bin+" was replaced; restarting once no agy session is working or running background work")
	})
	// Two more probes found the command still running. Had one restarted, it would have stopped the companion (and its
	// trap written "stopped") before the next lookup of agy, the one for the companion's next start.
	seen := probes.Load()
	waitFor(t, "two more probes", func() bool { return probes.Load() >= seen+2 })
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the companion was stopped while a background command was running: %v", got)
	}

	background(monitor)
	waitFor(t, "the restart once only the monitor is left", func() bool { return slices.Contains(starts(marks), "stopped") })
	_ = client.Close()
	waitFor(t, "the companion started again", func() bool { m := starts(marks); return len(m) >= 3 && m[2] == "start" })
}

// What counts as a change: another path, another file at the path, none any more; the same one seen twice in a row.
func TestAgyChangeSettlesOnTwoProbes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	writeAgy(t, path, "v1")
	bin := statAgy(path)
	var c agyChange
	if c.see(bin, statAgy(path)) || c.seen != nil {
		t.Fatalf("the same file is a change: %+v", c)
	}
	writeAgy(t, path, "v2")
	if c.see(bin, statAgy(path)) {
		t.Fatal("one probe's change restarted")
	}
	if !c.see(bin, statAgy(path)) {
		t.Fatal("the same change on the next probe did not")
	}
	if c.see(bin, statAgy(path+"-gone")) || c.see(bin, statAgy("")) {
		t.Fatal("a different change must be seen twice of its own")
	}
	if !c.see(bin, statAgy("")) || c.describe(bin) != "agy at "+path+" is gone" {
		t.Fatalf("agy gone: %q", c.describe(bin))
	}
	if c.see(bin, bin) || c.seen != nil {
		t.Fatal("back to the companion's own agy is no change")
	}
}

// A companion whose node ended mid-stop (a hub switch cuts a stdio node's ssh) keeps its record for the next node (#35545).
func TestAgyBridgeReclaimsTheCompanionAnEarlierNodeLeft(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell child")
	}
	data, alive, began := agyCompanionTestDir(t), true, time.Now().Add(-agyYieldGrace)
	r, err := launchHostedProcess(t.Context(), data, "agyc-0000aaaa", agyCompanionRuntime, noderunner.CommandSpec(exec.Command("sh", "-c", "trap '' TERM; exec sleep 600")))
	if err != nil {
		t.Fatal(err)
	}
	c, host := &agyCompanion{runner: r, instance: "builtin-agy-4141-1-ab"}, NewRuntimeHost("test", data, filepath.Join(data, "runtime.sock"))
	c.supervise(data, filepath.Join(data, "runtime.sock"))
	go c.stop(data) // its term goes unanswered (TERM is ignored): it waits, as a stop its node never finished
	waitFor(t, "the stop to begin", func() bool { _, ours := liveCompanions.Load(r.conv); return !ours })
	t.Cleanup(swapProcessAlive(func(pid int, _ string) bool { return alive && pid == 4141 }))
	if _, err := os.Stat(companionRecordPath(data, r.conv)); err != nil || host.replaceLeftAgy(t.Context(), began) != 0 {
		t.Fatalf("record of a companion mid-stop: %v (its node still runs: kept)", err)
	}
	alive = false
	host.replaceLeftAgy(t.Context(), began) // its node is gone: reclaimed now, before the stop's own kill
	if listed, err := noderunner.List(t.Context(), data); err != nil || len(listed) != 0 {
		t.Fatalf("runners after the reclaim: %v (%v)", listed, err)
	}
}

// The companion is told the node's own program, which serves its chats' Persona tools (`<program> mcp`): a Persona
// Link install calls it persona-node, and the companion's lookup by name found only personad (#14582).
func TestAgyBridgeCommandPassesTheNodeProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	for rel, body := range map[string]string{
		"antigravity/package.json":  `{"type":"module"}`,
		"antigravity/companion.mjs": "console.log('ok')\n",
		"runtime-sdk/package.json":  `{"type":"module"}`,
		"runtime-sdk/index.js":      "export {}\n",
	} {
		p := filepath.Join(dir, "pkgs", agyPackage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fakeNode := filepath.Join(dir, "node-22")
	if err := os.WriteFile(fakeNode, []byte("#!/bin/sh\nprintf 22.19.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, filepath.Join(dir, "pkgs"))
	t.Setenv("PERSONA_NODEJS", fakeNode)
	program := filepath.Join(dir, "home", ".persona", "bin", "persona-node")
	oldSelf := selfProgram
	selfProgram = func(string, string) (string, string, error) { return program, program, nil }
	t.Cleanup(func() { selfProgram = oldSelf })

	rh := testRuntimeHost(t, "test", filepath.Join(dir, "state", "runtime.sock"))
	cmd, err := agyBridgeCommand(context.Background(), rh, "/usr/local/bin/agy", "builtin-agy-1-1")
	if err != nil {
		t.Fatalf("agyBridgeCommand: %v", err)
	}
	i := slices.Index(cmd.Args, "--personad-bin")
	if i < 0 || i+1 >= len(cmd.Args) || cmd.Args[i+1] != program {
		t.Fatalf("cmd.Args %q: want --personad-bin %s", cmd.Args, program)
	}
}

func TestManagedAgyRuntimeCallsCarryIsolatedChannelSpec(t *testing.T) {
	n, f, home := herdrNode(t)
	n.logger = log.New(io.Discard, "", 0)
	path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
		t.Fatal(err)
	}

	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["caps"].(map[string]any)["models"] = true
	hello["launchers"] = []map[string]any{{"name": agyAgent, "agent": agyAgent}}
	companion := dialRuntime(t, n, hello)
	nextID := 0
	sessionIDs := []string{"agy-native-1", "agy-managed-1"}
	companion.mu.Lock()
	companion.answer = func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			id := sessionIDs[nextID]
			nextID++
			return map[string]any{"session": proto.Session{SessionID: id, Cwd: home, Status: proto.StatusIdle}}, nil
		case "launchers.models":
			var req struct {
				Channel *agyChannelSpec `json:"channel"`
			}
			_ = json.Unmarshal(raw, &req)
			if req.Channel != nil && req.Channel.ID == "gw-alpha" {
				return proto.LauncherModels{Agent: agyAgent, Models: []proto.AgentModel{{ID: "gw-alpha-model"}}}, nil
			}
			return proto.LauncherModels{Agent: agyAgent, Models: []proto.AgentModel{{ID: "native-oauth-model"}}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	companion.mu.Unlock()

	n.setCatalog([]proto.ManagedLauncher{
		{Name: "gw-alpha", Agent: agyAgent, BaseURL: "https://alpha.example.com", APIKey: "alpha-secret", Rev: "r7"},
	})

	// 1. Native agy start carries no channel spec; managed agy start carries its isolated channel spec.
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd": home, "launcher": agyAgent, "host": proto.HostAgy,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd": home, "launcher": "gw-alpha", "host": proto.HostAgy,
	}); err != nil {
		t.Fatal(err)
	}
	starts := companion.got("session.start")
	if len(starts) != 2 {
		t.Fatalf("session.start count = %d, want 2", len(starts))
	}
	var nativeStart, managedStart struct {
		Channel *agyChannelSpec `json:"channel"`
	}
	_ = json.Unmarshal(starts[0], &nativeStart)
	_ = json.Unmarshal(starts[1], &managedStart)
	if nativeStart.Channel != nil {
		t.Fatalf("native agy start unexpectedly carried channel: %+v", nativeStart.Channel)
	}
	if managedStart.Channel == nil || managedStart.Channel.ID != "gw-alpha" ||
		managedStart.Channel.AuthMode != "gemini-api-key" || managedStart.Channel.Rev != "r7" ||
		managedStart.Channel.Env["GEMINI_API_KEY"] != "alpha-secret" {
		t.Fatalf("managed agy start channel = %+v", managedStart.Channel)
	}

	// 2. Follow-up session.send on the managed session replays its isolated channel spec.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": "agy-managed-1", "text": "hello",
	}); err != nil {
		t.Fatal(err)
	}
	sends := companion.got("session.send")
	if len(sends) != 1 {
		t.Fatalf("session.send count = %d, want 1", len(sends))
	}
	var managedSend struct {
		Channel *agyChannelSpec `json:"channel"`
	}
	_ = json.Unmarshal(sends[0], &managedSend)
	if managedSend.Channel == nil || managedSend.Channel.ID != "gw-alpha" || managedSend.Channel.Rev != "r7" {
		t.Fatalf("managed agy send channel = %+v", managedSend.Channel)
	}

	// 3. launchers.models isolates native agy catalog from managed channel catalog.
	nativeModels, err := nodeCall(t, n, "launchers.models", map[string]any{"name": agyAgent, "host": proto.HostAgy})
	if err != nil || !strings.Contains(string(nativeModels), "native-oauth-model") {
		t.Fatalf("native models = %s, %v", nativeModels, err)
	}
	managedModels, err := nodeCall(t, n, "launchers.models", map[string]any{"name": "gw-alpha", "host": proto.HostAgy})
	if err != nil || !strings.Contains(string(managedModels), "gw-alpha-model") {
		t.Fatalf("managed models = %s, %v", managedModels, err)
	}
}

func TestAgyBridgePreemptsOutdatedExternalCompanion(t *testing.T) {
	dir := t.TempDir()
	writeAgy(t, filepath.Join(dir, agyPackage, "antigravity", "package.json"), `{"type":"module","version":"0.2.0"}`)
	t.Setenv(runtimepkg.OverrideEnv, dir)
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil || pkg == nil {
		t.Fatalf("load builtin: %v", err)
	}
	oldFind, oldCmd := findAgyExecutable, agyBridgeCommand
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand = oldFind, oldCmd })
	findAgyExecutable = func() string { return "agy" }
	for _, phase := range []string{"startup", "builtin-hello", "external-hello"} {
		for _, hash := range []string{"", "old", pkg.Hash} {
			t.Run(phase+"/"+hash, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					host := testRuntimeHost(t, "test", "runtime.sock")
					host.logger = log.New(io.Discard, "", 0)
					var launched bool
					agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
						launched = true
						return nil, errors.New("test companion")
					}
					if phase == "external-hello" {
						host.agy().instance = "builtin"
						_, hello := startAgyHello(t, ctx, host, "builtin")
						if err := <-hello; err != nil {
							t.Fatal(err)
						}
					}
					// No instance or metadata from a legacy companion must not reserve the slot forever.
					_, hello := startAgyHello(t, ctx, host, hash, map[string]any{"companion_hash": hash})
					err := <-hello
					current := hash == pkg.Hash
					if phase == "external-hello" {
						if (err == nil) != current {
							t.Fatalf("external hello: %v, current=%v", err, current)
						}
					} else {
						if err != nil {
							t.Fatal(err)
						}
						host.reg.mu.Lock()
						external := host.reg.byRuntime(agyRuntimeID)
						host.reg.mu.Unlock()
						if phase == "startup" {
							host.setAgyBridge(true)
							synctest.Wait()
							host.setAgyBridge(false)
							if launched == current {
								t.Fatalf("builtin launch=%v, current=%v", launched, current)
							}
						} else {
							host.agy().instance = "builtin"
							_, hello = startAgyHello(t, ctx, host, "builtin")
							if err := <-hello; (err != nil) != current {
								t.Fatalf("builtin hello: %v, current=%v", err, current)
							}
						}
						synctest.Wait()
						if disconnected := external.peer.Err() != nil; disconnected == current {
							t.Fatalf("external disconnected=%v, current=%v", disconnected, current)
						}
					}
				})
			})
		}
	}
}

func TestAgyBridgeOutdatedExternalSelfUpdate(t *testing.T) {
	dir := t.TempDir()
	writeAgy(t, filepath.Join(dir, agyPackage, "antigravity", "package.json"), `{"type":"module","version":"0.2.0"}`)
	writeAgy(t, filepath.Join(dir, "persona-dsh-runtime", "dsh", "package.json"), `{"type":"module","version":"0.2.0"}`)
	t.Setenv(runtimepkg.OverrideEnv, dir)
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil || pkg == nil {
		t.Fatalf("load builtin: %v", err)
	}

	type helloReply struct {
		Protocol    int      `json:"protocol"`
		NodeVersion string   `json:"node_version"`
		Hub         bool     `json:"hub"`
		Features    []string `json:"features"`
		Update      *struct {
			Name    string `json:"name"`
			Hash    string `json:"hash"`
			Version string `json:"version"`
		} `json:"update"`
	}
	type packageReply struct {
		Name    string `json:"name"`
		Hash    string `json:"hash"`
		Version string `json:"version"`
		Files   []struct {
			Path string `json:"path"`
			Data string `json:"data"`
		} `json:"files"`
	}

	setupHostWithBuiltin := func(t *testing.T, ctx context.Context) (*RuntimeHost, *runtimeConn) {
		t.Helper()
		host := testRuntimeHost(t, "test-v2", "runtime.sock")
		host.autoCompanions = true
		host.logger = log.New(io.Discard, "", 0)
		host.agy().instance = "builtin"
		_, builtinHello := startAgyHello(t, ctx, host, "builtin")
		if err := <-builtinHello; err != nil {
			t.Fatalf("builtin hello: %v", err)
		}
		builtin, external := host.agyPeers("builtin")
		if builtin == nil || external {
			t.Fatalf("expected builtin only, got builtin=%v external=%v", builtin != nil, external)
		}
		return host, builtin
	}

	for _, tc := range []struct {
		name          string
		companionHash string
		withBuiltin   bool
	}{
		{name: "legacy_empty_hash_with_builtin", companionHash: "", withBuiltin: true},
		{name: "mismatched_hash_with_builtin", companionHash: "old-hash", withBuiltin: true},
		{name: "mismatched_hash_auto_companions_without_builtin", companionHash: "old-hash", withBuiltin: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var (
					host    *RuntimeHost
					builtin *runtimeConn
				)
				if tc.withBuiltin {
					host, builtin = setupHostWithBuiltin(t, ctx)
				} else {
					host = testRuntimeHost(t, "test-v2", "runtime.sock")
					host.autoCompanions = true
					host.logger = log.New(io.Discard, "", 0)
				}

				extPeer, extConn := dialAgyPeer(t, ctx, host)
				params := map[string]any{
					"runtime":  agyRuntimeID,
					"instance": "ext-old",
					"package":  map[string]any{"name": agyPackage, "hash": "old-hash"},
				}
				if tc.companionHash != "" {
					params["companion_hash"] = tc.companionHash
				}
				var reply helloReply
				if err := extPeer.Call(ctx, "runtime.hello", params, &reply); err != nil {
					t.Fatalf("outdated self-updatable external hello failed: %v", err)
				}
				if reply.Hub {
					t.Fatalf("expected update-only hello hub=false, got true")
				}
				if reply.Update == nil || reply.Update.Name != agyPackage || reply.Update.Hash != pkg.Hash || reply.Update.Version != "test-v2" {
					t.Fatalf("unexpected update offer: %+v (want %s %s)", reply.Update, agyPackage, pkg.Hash)
				}

				// Update-only connection must not displace builtin or register sessions.
				if err := extPeer.Notify("runtime.sessions", map[string]any{
					"sessions": []proto.Session{{SessionID: "agy-stale-1", Agent: "agy", Status: proto.StatusIdle}},
				}); err != nil {
					t.Fatalf("notify runtime.sessions: %v", err)
				}
				synctest.Wait()
				if tc.withBuiltin {
					gotBuiltin, gotExternal := host.agyPeers("builtin")
					if gotBuiltin != builtin || gotExternal || builtin.peer.Err() != nil {
						t.Fatalf("builtin was displaced: gotBuiltin=%v external=%v err=%v", gotBuiltin == builtin, gotExternal, builtin.peer.Err())
					}
				} else if host.agyConnected() {
					t.Fatalf("update-only external must not register as active agy runtime")
				}
				if got := host.reg.appendSessions(nil); len(got) != 0 {
					t.Fatalf("update-only external sessions leaked into registry: %+v", got)
				}

				// Non-package RPCs and unrelated packages are refused on update-only connections.
				var rpcErr *rpc.Error
				if err := extPeer.Call(ctx, "mcp.tools", map[string]any{}, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "runtime_conflict" {
					t.Fatalf("mcp.tools on update-only conn: got %v, want runtime_conflict", err)
				}
				if err := extPeer.Call(ctx, "runtime.package", map[string]any{"name": "persona-dsh-runtime"}, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "bad_request" {
					t.Fatalf("unrelated runtime.package on update-only conn: got %v, want bad_request", err)
				}

				// Fetching the offered agy package succeeds so the companion can self-update.
				var fetched packageReply
				if err := extPeer.Call(ctx, "runtime.package", map[string]any{"name": agyPackage}, &fetched); err != nil {
					t.Fatalf("runtime.package failed on update-only conn: %v", err)
				}
				if fetched.Name != agyPackage || fetched.Hash != pkg.Hash || len(fetched.Files) != len(pkg.Files) {
					t.Fatalf("unexpected package response: %+v", fetched)
				}

				// After exiting and restarting on the installed package, the matching companion registers normally.
				_ = extConn.Close()
				synctest.Wait()
				restartedPeer, _ := dialAgyPeer(t, ctx, host)
				var restartedReply helloReply
				if err := restartedPeer.Call(ctx, "runtime.hello", map[string]any{
					"runtime":        agyRuntimeID,
					"instance":       "ext-new",
					"companion_hash": pkg.Hash,
					"package":        map[string]any{"name": agyPackage, "hash": pkg.Hash},
				}, &restartedReply); err != nil {
					t.Fatalf("restarted matching external hello failed: %v", err)
				}
				if restartedReply.Update != nil {
					t.Fatalf("matching external should not receive an update offer: %+v", restartedReply.Update)
				}
				synctest.Wait()
				if tc.withBuiltin {
					gotBuiltin, gotExternal := host.agyPeers("builtin")
					if gotBuiltin != nil || !gotExternal || builtin.peer.Err() == nil {
						t.Fatalf("expected matching external to take over from builtin: builtin=%v external=%v builtinErr=%v",
							gotBuiltin != nil, gotExternal, builtin.peer.Err())
					}
				} else {
					host.reg.mu.Lock()
					active := host.reg.byRuntime(agyRuntimeID)
					host.reg.mu.Unlock()
					if active == nil {
						t.Fatalf("expected matching external to register as active agy runtime")
					}
				}
			})
		})
	}

	for _, tc := range []struct {
		name          string
		companionHash string
		pkg           map[string]any
	}{
		{name: "no_package_empty_hash", companionHash: "", pkg: nil},
		{name: "no_package_old_hash_no_update", companionHash: "old-hash", pkg: nil},
		{name: "unrelated_package", companionHash: "old-hash", pkg: map[string]any{"name": "persona-dsh-runtime", "hash": "old-hash"}},
		{name: "empty_package_hash", companionHash: "old-hash", pkg: map[string]any{"name": agyPackage, "hash": ""}},
		{name: "package_hash_already_matches_builtin", companionHash: "old-hash", pkg: map[string]any{"name": agyPackage, "hash": pkg.Hash}},
	} {
		t.Run("rejects_non_self_updatable/"+tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				host, builtin := setupHostWithBuiltin(t, ctx)

				extPeer, _ := dialAgyPeer(t, ctx, host)
				params := map[string]any{
					"runtime":        agyRuntimeID,
					"instance":       "ext-reject",
					"companion_hash": tc.companionHash,
				}
				if tc.pkg != nil {
					params["package"] = tc.pkg
				}
				var rpcErr *rpc.Error
				err := extPeer.Call(ctx, "runtime.hello", params, nil)
				if !errors.As(err, &rpcErr) || rpcErr.Code != "runtime_conflict" || !strings.Contains(rpcErr.Message, "outdated external agy companion") {
					t.Fatalf("expected outdated runtime_conflict, got %v", err)
				}
				// Rejected connection cannot fetch packages either.
				if err := extPeer.Call(ctx, "runtime.package", map[string]any{"name": agyPackage}, nil); err == nil {
					t.Fatalf("expected runtime.package to fail after rejected hello")
				}
				gotBuiltin, gotExternal := host.agyPeers("builtin")
				if gotBuiltin != builtin || gotExternal || builtin.peer.Err() != nil {
					t.Fatalf("builtin should remain active after rejecting non-self-updatable external")
				}
			})
		})
	}

	t.Run("matching_hash_without_package_registers_normally", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			host, builtin := setupHostWithBuiltin(t, ctx)

			extPeer, _ := dialAgyPeer(t, ctx, host)
			var reply helloReply
			if err := extPeer.Call(ctx, "runtime.hello", map[string]any{
				"runtime":        agyRuntimeID,
				"instance":       "ext-current",
				"companion_hash": pkg.Hash,
			}, &reply); err != nil {
				t.Fatalf("matching external hello failed: %v", err)
			}
			if reply.Update != nil {
				t.Fatalf("unexpected update offer: %+v", reply.Update)
			}
			synctest.Wait()
			gotBuiltin, gotExternal := host.agyPeers("builtin")
			if gotBuiltin != nil || !gotExternal || builtin.peer.Err() == nil {
				t.Fatalf("expected matching external to take over from builtin: builtin=%v external=%v builtinErr=%v",
					gotBuiltin != nil, gotExternal, builtin.peer.Err())
			}
		})
	})
}

// A companion advertising caps.binary_update cuts over to a new agy binary live without blocking on long sessions or
// setting draining, while active sessions finish on their existing workers (#21106).
func TestAgyBridgeLiveBinaryCutoverWhileBusy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	bin, marks := filepath.Join(dir, "agy"), filepath.Join(dir, "marks")
	writeAgy(t, bin, "v1")
	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
	agyBridgeProbeEvery = 10 * time.Millisecond
	findAgyExecutable = func() string { return bin }
	agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	logs := &syncBuffer{}
	host.logger = log.New(logs, "", 0)
	host.setAgyBridge(true)
	defer host.setAgyBridge(false)
	waitFor(t, "the companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })

	instance := host.builtinAgyInstance()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go host.serve(ctx, server)
	peer := rpc.New("test", client)
	updatedPaths := make(chan string, 2)
	peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "runtime.binary_update" {
			var p struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			updatedPaths <- p.Path
			return map[string]any{"ok": true, "binary_gen": 1}, nil
		}
		return nil, &rpc.Error{Code: "unsupported", Message: method}
	}
	go peer.Serve(ctx, client)
	helloParams := map[string]any{
		"runtime":  "agy",
		"instance": instance,
		"caps":     map[string]any{"start": true, "binary_update": true},
	}
	if pkg, _ := runtimepkg.Load(agyPackage); pkg != nil {
		helloParams["companion_hash"] = pkg.Hash
	}
	if err := peer.Call(ctx, "runtime.hello", helloParams, nil); err != nil {
		t.Fatal(err)
	}
	var builtin *runtimeConn
	waitFor(t, "the companion registered", func() bool { builtin, _ = host.agyPeers(instance); return builtin != nil })
	builtin.mu.Lock()
	builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	builtin.mu.Unlock()

	writeAgy(t, bin, "v2")
	select {
	case got := <-updatedPaths:
		if got != bin {
			t.Fatalf("runtime.binary_update path = %q, want %q", got, bin)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("live binary cutover was not sent while busy; log:\n%s", logs.String())
	}
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("live binary cutover restarted the companion process: %v", got)
	}
}

// When findAgyExecutable resolves to a relocated binary path during a live cutover, builtinAgyExecutable and the
// companion's handover state must advance to the new path rather than staying pinned to the old/removed binary.
func TestAgyBridgeLiveBinaryCutoverUpdatesPathAndHandoverState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	binV1 := filepath.Join(dir, "v1", "agy")
	binV2 := filepath.Join(dir, "v2", "agy")
	marks := filepath.Join(dir, "marks")
	if err := os.MkdirAll(filepath.Dir(binV1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(binV2), 0o755); err != nil {
		t.Fatal(err)
	}
	writeAgy(t, binV1, "v1")
	writeAgy(t, binV2, "v2")

	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
	agyBridgeProbeEvery = 10 * time.Millisecond
	var currentBin atomic.Value
	currentBin.Store(binV1)
	findAgyExecutable = func() string { return currentBin.Load().(string) }
	agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	logs := &syncBuffer{}
	host.logger = log.New(logs, "", 0)
	host.setAgyBridge(true)
	defer host.setAgyBridge(false)
	waitFor(t, "the companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })

	instance := host.builtinAgyInstance()
	if got := host.builtinAgyExecutable(); got != binV1 {
		t.Fatalf("initial builtinAgyExecutable = %q, want %q", got, binV1)
	}

	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go host.serve(ctx, server)
	peer := rpc.New("test", client)
	updatedPaths := make(chan string, 2)
	peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "runtime.binary_update" {
			var p struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			updatedPaths <- p.Path
			return map[string]any{"ok": true, "binary_gen": 1}, nil
		}
		return nil, &rpc.Error{Code: "unsupported", Message: method}
	}
	go peer.Serve(ctx, client)
	helloParams := map[string]any{
		"runtime":  "agy",
		"instance": instance,
		"caps":     map[string]any{"start": true, "binary_update": true},
	}
	if pkg, _ := runtimepkg.Load(agyPackage); pkg != nil {
		helloParams["companion_hash"] = pkg.Hash
	}
	if err := peer.Call(ctx, "runtime.hello", helloParams, nil); err != nil {
		t.Fatal(err)
	}
	var builtin *runtimeConn
	waitFor(t, "the companion registered", func() bool { builtin, _ = host.agyPeers(instance); return builtin != nil })
	builtin.mu.Lock()
	builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	builtin.mu.Unlock()

	if err := os.Remove(binV1); err != nil {
		t.Fatal(err)
	}
	currentBin.Store(binV2)

	select {
	case got := <-updatedPaths:
		if got != binV2 {
			t.Fatalf("runtime.binary_update path = %q, want %q", got, binV2)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("live binary cutover was not sent while busy; log:\n%s", logs.String())
	}

	waitFor(t, "builtinAgyExecutable and handover state updated to relocated binary", func() bool {
		if host.builtinAgyExecutable() != binV2 {
			return false
		}
		var handoverBin string
		liveCompanions.Range(func(_, v any) bool {
			hc := v.(*hostedCompanion)
			raw, err := hc.state()
			if err != nil {
				return true
			}
			st, err := decodeAgyCompanionState(raw)
			if err != nil || st.Instance != instance {
				return true
			}
			handoverBin = st.AgyBin
			return false
		})
		return handoverBin == binV2
	})
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("live binary cutover restarted the companion process: %v", got)
	}
}

// A legacy companion without live binary cutover restarts once agyBridgeDrainMax elapses instead of stalling
// indefinitely behind long sessions (#21106). Meanwhile new starts are not refused: the companion keeps serving them
// on the old binary until the restart, with no draining state on the node.
func TestAgyBridgeDrainLimitRestartsLegacyCompanion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	bin, marks := filepath.Join(dir, "agy"), filepath.Join(dir, "marks")
	writeAgy(t, bin, "v1")
	oldFind, oldCmd, oldProbe, oldDrain := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery, agyBridgeDrainMax
	t.Cleanup(func() {
		findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery, agyBridgeDrainMax = oldFind, oldCmd, oldProbe, oldDrain
	})
	agyBridgeProbeEvery = 10 * time.Millisecond
	agyBridgeDrainMax = 150 * time.Millisecond
	findAgyExecutable = func() string { return bin }
	agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, _ := runtimeNode(t)
	logs := &syncBuffer{}
	n.runtimeHost.logger.SetOutput(logs)
	n.runtimeHost.setAgyBridge(true)
	defer n.runtimeHost.setAgyBridge(false)
	waitFor(t, "the companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })

	instance := n.runtimeHost.builtinAgyInstance()
	client, hello := startAgyHello(t, ctx, n.runtimeHost, instance)
	if err := <-hello; err != nil {
		t.Fatal(err)
	}
	var builtin *runtimeConn
	waitFor(t, "the companion registered", func() bool { builtin, _ = n.runtimeHost.agyPeers(instance); return builtin != nil })
	builtin.mu.Lock()
	builtin.hello.Agent = agyAgent
	builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	builtin.mu.Unlock()

	writeAgy(t, bin, "v2")
	waitFor(t, "the restart to wait for the session", func() bool {
		return strings.Contains(logs.String(), "restarting once no agy session is working")
	})

	waitFor(t, "drain limit forced restart despite active session", func() bool {
		return slices.Contains(starts(marks), "stopped") && strings.Contains(logs.String(), "drain limit")
	})
	_ = client.Close()
}

// Timing out a runtime session.start sends rpc.cancel over the runtime socket so the companion aborts any queued start (#21106).
func TestRuntimeStartPropagatesRPCCancelOnTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, _ := runtimeNode(t)
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go n.runtimeHost.serve(ctx, server)

	cancelled := make(chan string, 1)
	peer := rpc.New("rt", client)
	peer.OnRequest = func(reqCtx context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			<-reqCtx.Done()
			cancelled <- "cancelled"
			return nil, reqCtx.Err()
		}
		return nil, &rpc.Error{Code: "unsupported", Message: method}
	}
	go peer.Serve(ctx, client)
	if err := peer.Call(ctx, "runtime.hello", map[string]any{
		"runtime":  "toy",
		"agent":    "agy",
		"launcher": "toy",
		"caps":     map[string]any{"start": true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	var h *runtimeConn
	waitFor(t, "toy runtime registered", func() bool { h = n.runtimes.launcherRuntime("toy"); return h != nil })

	startCtx, endStart := context.WithTimeout(ctx, 80*time.Millisecond)
	defer endStart()
	_, _, err := n.runtimeStartOn(startCtx, h, runtimeStartParams{Cwd: t.TempDir(), Launcher: "toy"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runtimeStartOn err = %v, want DeadlineExceeded", err)
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("runtime handler was not cancelled via rpc.cancel after session.start timeout")
	}
}

func TestAgyChannelForBaseURLOnlyInfersGeminiProvider(t *testing.T) {
	n := &Node{bin: "/usr/local/bin/personad"}
	n.setCatalog([]proto.ManagedLauncher{
		{Name: "gw-keyless", Agent: "agy", BaseURL: "https://gw-keyless.example.com", Rev: "rev-k1"},
		{Name: "gw-env-ws", Agent: "agy", Env: "GOOGLE_GEMINI_BASE_URL=https://gw-env.example.com\nPERSONA_AGY_MODEL_PROVIDER=   "},
		{Name: "oauth-proxy", Agent: "agy", Proxy: "http://127.0.0.1:7890"},
		{Name: "gw-custom", Agent: "agy", BaseURL: "https://gw-custom.example.com", Env: "PERSONA_AGY_MODEL_PROVIDER=custom"},
	})

	chKeyless, err := n.agyChannelFor(t.Context(), "gw-keyless")
	if err != nil || chKeyless == nil {
		t.Fatalf("gw-keyless channel = (%+v, %v)", chKeyless, err)
	}
	if chKeyless.AuthMode != "gemini-api-key" ||
		chKeyless.Env["PERSONA_AGY_MODEL_PROVIDER"] != "gemini" ||
		chKeyless.Env["GOOGLE_GEMINI_BASE_URL"] != "https://gw-keyless.example.com" ||
		chKeyless.Rev != "rev-k1" {
		t.Fatalf("gw-keyless spec = %+v, want gemini-api-key + PERSONA_AGY_MODEL_PROVIDER=gemini", chKeyless)
	}

	chEnvWS, err := n.agyChannelFor(t.Context(), "gw-env-ws")
	if err != nil || chEnvWS == nil {
		t.Fatalf("gw-env-ws channel = (%+v, %v)", chEnvWS, err)
	}
	if chEnvWS.AuthMode != "gemini-api-key" || chEnvWS.Env["PERSONA_AGY_MODEL_PROVIDER"] != "gemini" {
		t.Fatalf("gw-env-ws spec = %+v, want gemini-api-key + PERSONA_AGY_MODEL_PROVIDER=gemini", chEnvWS)
	}

	chProxy, err := n.agyChannelFor(t.Context(), "oauth-proxy")
	if err != nil || chProxy == nil {
		t.Fatalf("oauth-proxy channel = (%+v, %v)", chProxy, err)
	}
	if chProxy.AuthMode != "oauth" || chProxy.Env["PERSONA_AGY_MODEL_PROVIDER"] != "" {
		t.Fatalf("oauth-proxy spec = %+v, want oauth without gemini provider", chProxy)
	}

	chCustom, err := n.agyChannelFor(t.Context(), "gw-custom")
	if err != nil || chCustom == nil {
		t.Fatalf("gw-custom channel = (%+v, %v)", chCustom, err)
	}
	if chCustom.AuthMode != "oauth" || chCustom.Env["PERSONA_AGY_MODEL_PROVIDER"] != "custom" {
		t.Fatalf("gw-custom spec = %+v, want explicit custom provider preserved", chCustom)
	}
}

func TestRuntimeStartOnDeliversDiscoveredAgyWrapperChannel(t *testing.T) {
	withShellLaunchers(t)
	launcherCache.Lock()
	launcherCache.agyEnvs = map[string]map[string]string{
		agyAgent: {
			"HTTPS_PROXY": "http://127.0.0.1:7890",
			"NO_PROXY":    "localhost,127.0.0.1,::1",
		},
	}
	launcherCache.Unlock()

	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["caps"].(map[string]any)["start"] = true
	hello["caps"].(map[string]any)["supervision_policy"] = true
	hello["launchers"] = []map[string]any{{
		"name":  agyAgent,
		"agent": agyAgent,
	}}
	host := dialRuntime(t, n, hello)
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": "agy-start-1", "cwd": n.home, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	companion := n.runtimes.discoveredAgyAssistant()
	if companion == nil {
		t.Fatal("discoveredAgyAssistant() = nil, want connected agy companion")
	}
	if _, _, err := n.runtimeStartOn(t.Context(), companion, runtimeStartParams{
		Cwd:      t.TempDir(),
		Launcher: agyAgent,
		Prompt:   "hello",
	}); err != nil {
		t.Fatalf("runtimeStartOn: %v", err)
	}
	starts := host.got("session.start")
	if len(starts) != 1 {
		t.Fatalf("session.start calls = %d, want 1", len(starts))
	}
	var params map[string]any
	if err := json.Unmarshal(starts[0], &params); err != nil {
		t.Fatal(err)
	}
	ch, _ := params["channel"].(map[string]any)
	env, _ := ch["env"].(map[string]any)
	if ch["id"] != agyAgent || ch["auth_mode"] != "oauth" || env["HTTPS_PROXY"] != "http://127.0.0.1:7890" {
		t.Fatalf("session.start channel = %+v, want agy proxy wrapper channel", ch)
	}
}
