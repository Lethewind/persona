//go:build !node_shard || node_agy

package node

import (
	"context"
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
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func startAgyDesktopHello(t *testing.T, ctx context.Context, host *RuntimeHost, runtimeID, instance string) (net.Conn, <-chan error) {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go host.serve(ctx, server)
	peer := rpc.New("test", client)
	go peer.Serve(ctx, client)
	hello := make(chan error, 1)
	go func() {
		hello <- peer.Call(ctx, "runtime.hello", map[string]any{
			"runtime":  runtimeID,
			"agent":    agyDesktopRuntimeID,
			"name":     agyDesktopStandIn,
			"instance": instance,
		}, nil)
	}()
	return client, hello
}

func TestReadLiveAgyDesktopHub(t *testing.T) {
	dir := t.TempDir()
	// Missing daemon directory returns false.
	if _, ok := readLiveAgyDesktopHub(dir); ok {
		t.Fatal("missing daemon dir reported live hub")
	}

	daemonDir := filepath.Join(dir, "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	livePort := ln.Addr().(*net.TCPAddr).Port

	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := deadLn.Addr().(*net.TCPAddr).Port
	_ = deadLn.Close()

	writeHub := func(name string, body string, mode os.FileMode) string {
		p := filepath.Join(daemonDir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Chmod(p, mode); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	// Invalid / unsafe / stale descriptors must all be rejected.
	writeHub(fmt.Sprintf("hub_%d.json", deadPort), fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"tok-dead"}`, os.Getpid(), deadPort), 0o600)
	writeHub("hub_1234.json", fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"tok-mismatch"}`, os.Getpid(), livePort), 0o600)
	writeHub("hub_1235.json", fmt.Sprintf(`{"pid":1,"httpPort":1235,"csrfToken":"tok-pid1"}`), 0o600)
	writeHub("hub_1236.json", fmt.Sprintf(`{"pid":%d,"httpPort":1236,"csrfToken":""}`, os.Getpid()), 0o600)
	writeHub("hub_1237.json", "{not-json", 0o600)
	writeHub("hub_1238.json", strings.Repeat("a", 17000), 0o600)
	if runtime.GOOS != "windows" {
		target := filepath.Join(dir, "outside.json")
		if err := os.WriteFile(target, []byte(fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"tok-sym"}`, os.Getpid(), livePort)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", livePort))); err != nil {
			t.Fatal(err)
		}
		if _, ok := readLiveAgyDesktopHub(dir); ok {
			t.Fatal("accepted symlinked hub descriptor")
		}
		_ = os.Remove(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", livePort)))

		// Group/world-readable file must be rejected on Unix.
		writeHub(fmt.Sprintf("hub_%d.json", livePort), fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"tok-perm"}`, os.Getpid(), livePort), 0o644)
		if _, ok := readLiveAgyDesktopHub(dir); ok {
			t.Fatal("accepted non-0600 hub descriptor")
		}
		_ = os.Remove(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", livePort)))
	}

	if _, ok := readLiveAgyDesktopHub(dir); ok {
		t.Fatal("accepted stale or invalid hub descriptors")
	}

	// A valid 0600 descriptor for a live process listening on loopback is accepted alongside stale siblings.
	writeHub(fmt.Sprintf("hub_%d.json", livePort), fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"tok-live"}`, os.Getpid(), livePort), 0o600)
	got, ok := readLiveAgyDesktopHub(dir)
	if !ok {
		t.Fatal("did not detect valid live hub descriptor")
	}
	if got.Dir != dir || got.PID != os.Getpid() || got.HTTPPort != livePort {
		t.Fatalf("got hub %+v, want {Dir:%q PID:%d HTTPPort:%d}", got, dir, os.Getpid(), livePort)
	}

	// Platform gating and ANTIGRAVITY_APP_DATA_DIR handling in findAgyDesktopHub.
	oldPlat := agyDesktopBridgePlatform
	t.Cleanup(func() { agyDesktopBridgePlatform = oldPlat })
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", dir)

	for _, plat := range []string{"linux", "windows"} {
		agyDesktopBridgePlatform = plat
		if _, ok := findAgyDesktopHub(); ok {
			t.Fatalf("findAgyDesktopHub returned true on %s", plat)
		}
	}
	agyDesktopBridgePlatform = "darwin"
	if got, ok := findAgyDesktopHub(); !ok || got.HTTPPort != livePort {
		t.Fatalf("findAgyDesktopHub on darwin = %+v, %v; want port %d", got, ok, livePort)
	}

	// Once the listener closes (Desktop exited), detection immediately reports false.
	_ = ln.Close()
	if _, ok := readLiveAgyDesktopHub(dir); ok {
		t.Fatal("still reported live hub after listener closed")
	}
}

func writeAgyDesktopHubDescriptor(t *testing.T, dir string, port int, modified time.Time) {
	t.Helper()
	daemonDir := filepath.Join(dir, "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", port))
	body := fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"test-token"}`, os.Getpid(), port)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func TestFindAgyDesktopHubDataDirs(t *testing.T) {
	oldPlat, oldAlive := agyDesktopBridgePlatform, agyDesktopHubAlive
	t.Cleanup(func() { agyDesktopBridgePlatform, agyDesktopHubAlive = oldPlat, oldAlive })
	agyDesktopBridgePlatform = "darwin"
	agyDesktopHubAlive = func(pid, port int) bool { return pid == os.Getpid() && port != 41003 }
	for _, tt := range []struct {
		name     string
		primary  int
		fallback int
		override bool
		explicit int
		wantDir  string
	}{
		{name: "ide_fallback", fallback: 41002, wantDir: "antigravity-ide"},
		{name: "dead_primary", primary: 41003, fallback: 41002, wantDir: "antigravity-ide"},
		{name: "primary_first", primary: 41001, fallback: 41002, wantDir: "antigravity"},
		{name: "explicit_only", primary: 41001, fallback: 41002, override: true, explicit: 41004, wantDir: "custom"},
		{name: "missing_explicit", primary: 41001, fallback: 41002, override: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
			if tt.override {
				t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(home, ".gemini", "custom"))
			}
			for name, port := range map[string]int{"antigravity": tt.primary, "antigravity-ide": tt.fallback, "custom": tt.explicit} {
				if port != 0 {
					writeAgyDesktopHubDescriptor(t, filepath.Join(home, ".gemini", name), port, time.Unix(1700000000, 0))
				}
			}
			got, ok := findAgyDesktopHub()
			if tt.wantDir == "" {
				if ok {
					t.Fatalf("unexpected hub: %+v", got)
				}
			} else if want := filepath.Join(home, ".gemini", tt.wantDir); !ok || got.Dir != want {
				t.Fatalf("got %+v, %v; want live hub in %q", got, ok, want)
			}
		})
	}
}

func TestReadLiveAgyDesktopHubNewest(t *testing.T) {
	oldAlive := agyDesktopHubAlive
	t.Cleanup(func() { agyDesktopHubAlive = oldAlive })
	agyDesktopHubAlive = func(pid, port int) bool { return pid == os.Getpid() && port != 41003 }
	base := time.Unix(1700000000, 0)
	for _, tt := range []struct {
		name       string
		firstTime  time.Time
		secondTime time.Time
		wantPort   int
	}{
		{"newer_higher_port", base, base.Add(time.Minute), 41002},
		{"newer_lower_port", base.Add(time.Minute), base, 41001},
		{"equal_mtime_higher_port", base, base, 41002},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeAgyDesktopHubDescriptor(t, dir, 41001, tt.firstTime)
			writeAgyDesktopHubDescriptor(t, dir, 41002, tt.secondTime)
			writeAgyDesktopHubDescriptor(t, dir, 41003, base.Add(time.Hour))
			got, ok := readLiveAgyDesktopHub(dir)
			if !ok || got.Dir != dir || got.PID != os.Getpid() || got.HTTPPort != tt.wantPort {
				t.Fatalf("got %+v, %v; want live hub on port %d", got, ok, tt.wantPort)
			}
		})
	}
}

func TestAgyDesktopBridgeDisabledOnNonMacOSAndWhenDesktopAbsent(t *testing.T) {
	oldPlat, oldFind, oldCmd, oldProbe := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeProbeEvery
	t.Cleanup(func() {
		agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeProbeEvery = oldPlat, oldFind, oldCmd, oldProbe
	})
	agyDesktopBridgeProbeEvery = 30 * time.Second

	for _, plat := range []string{"linux", "windows"} {
		t.Run(plat, func(t *testing.T) {
			agyDesktopBridgePlatform = plat
			var probed atomic.Int32
			findAgyDesktopHub = func() (agyDesktopHub, bool) {
				probed.Add(1)
				return agyDesktopHub{Dir: "/tmp/desktop", PID: 42, HTTPPort: 51234}, true
			}
			started := make(chan struct{}, 1)
			agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
				started <- struct{}{}
				return nil, errors.New("should not start")
			}
			synctest.Test(t, func(t *testing.T) {
				host := testRuntimeHost(t, "test", "runtime.sock")
				host.setAgyDesktopBridge(true)
				defer host.setAgyDesktopBridge(false)
				synctest.Wait()
				if probed.Load() != 0 {
					t.Fatalf("probed %d times on %s, want 0", probed.Load(), plat)
				}
				select {
				case <-started:
					t.Fatalf("started desktop companion on %s", plat)
				default:
				}
			})
		})
	}

	t.Run("darwin_without_desktop", func(t *testing.T) {
		agyDesktopBridgePlatform = "darwin"
		var probed atomic.Int32
		findAgyDesktopHub = func() (agyDesktopHub, bool) {
			probed.Add(1)
			return agyDesktopHub{}, false
		}
		started := make(chan struct{}, 1)
		agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
			started <- struct{}{}
			return nil, errors.New("should not start")
		}
		synctest.Test(t, func(t *testing.T) {
			host := testRuntimeHost(t, "test", "runtime.sock")
			host.setAgyDesktopBridge(true)
			defer host.setAgyDesktopBridge(false)
			synctest.Wait()
			if probed.Load() == 0 {
				t.Fatal("did not probe for Antigravity Desktop on darwin")
			}
			select {
			case <-started:
				t.Fatal("started desktop companion when Antigravity Desktop was absent")
			default:
			}
		})
	})
}

func TestAgyDesktopBridgeEnableAutoCompanionsSwitch(t *testing.T) {
	oldPlat, oldFind, oldCmd, oldAgyFind, oldOpenFind, oldSettle := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, findAgyExecutable, findOpencodeExecutable, agyDesktopBridgeStartSettle
	t.Cleanup(func() {
		agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeStartSettle = oldPlat, oldFind, oldCmd, oldSettle
		findAgyExecutable, findOpencodeExecutable = oldAgyFind, oldOpenFind
	})
	agyDesktopBridgeStartSettle = 0
	findAgyExecutable = func() string { return "" }
	findOpencodeExecutable = func() string { return "" }
	findAgyDesktopHub = func() (agyDesktopHub, bool) {
		return agyDesktopHub{Dir: "/tmp/desktop", PID: 42, HTTPPort: 51234}, true
	}

	runListen := func(t *testing.T, plat string, enable bool) bool {
		t.Helper()
		agyDesktopBridgePlatform = plat
		started := make(chan struct{}, 1)
		agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			return nil, errors.New("test stop")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", filepath.Join(shortTempDir(t), "runtime.sock")) // a unix socket path stays short
		if enable {
			host.EnableAutoCompanions()
		}
		if err := listenTestRuntime(ctx, host); err != nil {
			t.Fatal(err)
		}
		defer host.setAgyDesktopBridge(false)
		defer host.setAgyBridge(false)
		defer host.setOpencodeBridge(false)
		if enable && plat == "darwin" {
			select {
			case <-started:
				return true
			case <-time.After(2 * time.Second):
				return false
			}
		}
		host.agyDesktop().mu.Lock()
		active := host.agyDesktop().cancel != nil
		host.agyDesktop().mu.Unlock()
		return active
	}

	if runListen(t, "darwin", false) {
		t.Fatal("started desktop bridge without EnableAutoCompanions")
	}
	if runListen(t, "linux", true) {
		t.Fatal("started desktop bridge on linux with EnableAutoCompanions")
	}
	if !runListen(t, "darwin", true) {
		t.Fatal("did not start desktop bridge on darwin with EnableAutoCompanions")
	}
}

func TestAgyDesktopBridgeCommandExtractsAndPassesFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	pkgRoot := filepath.Join(dir, "pkgs", agyPackage)
	for rel, body := range map[string]string{
		"antigravity/package.json":    `{"type":"module"}`,
		"antigravity/companion.mjs":   "console.log('ok')\n",
		"antigravity/desktop.mjs":     "console.log('desktop')\n",
		"antigravity/mcp-proxy.mjs":   "export {}\n",
		"antigravity/media-guard.mjs": "export {}\n",
		"antigravity/lib/desktop.js":  "export {}\n",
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
	externalDesktop := filepath.Join(externalStore, externalVersion, "antigravity", "desktop.mjs")
	if err := os.MkdirAll(filepath.Dir(externalDesktop), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(externalDesktop, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(dir, "state", "runtime.sock")
	rh := testRuntimeHost(t, "test", sock)
	desktopDir := filepath.Join(dir, "desktop-data")
	cmd, err := agyDesktopBridgeCommand(context.Background(), rh, agyDesktopHub{Dir: desktopDir, PID: 1234, HTTPPort: 51234}, "builtin-agydesktop-1-1")
	if err != nil {
		t.Fatalf("agyDesktopBridgeCommand: %v", err)
	}
	builtinStore := filepath.Join(dir, "state", "runtime-packages", agyPackage+"-builtin")
	if !strings.HasPrefix(cmd.Dir, builtinStore+string(filepath.Separator)) {
		t.Fatalf("cmd.Dir = %q, want prefix %q", cmd.Dir, builtinStore)
	}
	if _, err := os.Stat(filepath.Join(cmd.Dir, "antigravity", "desktop.mjs")); err != nil {
		t.Fatalf("unpacked desktop.mjs missing: %v", err)
	}
	reservation := filepath.Join(builtinStore, ".active", filepath.Base(cmd.Dir), fmt.Sprintf("%d-0000000000000000", os.Getpid()))
	if _, err := os.Stat(reservation); err != nil {
		t.Fatalf("startup reservation missing: %v", err)
	}
	if got, err := os.ReadFile(externalDesktop); err != nil || string(got) != "external\n" {
		t.Fatalf("external store changed: data=%q err=%v", got, err)
	}
	for _, flag := range []string{"--socket", sock, "--desktop-dir", desktopDir, "--parent-stdin", "--instance", "builtin-agydesktop-1-1"} {
		if !slices.Contains(cmd.Args, flag) {
			t.Fatalf("cmd.Args %v missing %q", cmd.Args, flag)
		}
	}
	if !slices.Contains(cmd.Env, "PERSONA_RUNTIME_SOCKET="+sock) {
		t.Fatalf("cmd.Env missing PERSONA_RUNTIME_SOCKET=%s", sock)
	}
}

func TestAgyDesktopBridgeWakesOnExternalDisconnect(t *testing.T) {
	oldPlat, oldFind, oldCmd, oldProbe := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeProbeEvery
	t.Cleanup(func() {
		agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeProbeEvery = oldPlat, oldFind, oldCmd, oldProbe
	})
	agyDesktopBridgePlatform = "darwin"
	agyDesktopBridgeProbeEvery = 30 * time.Second
	findAgyDesktopHub = func() (agyDesktopHub, bool) {
		return agyDesktopHub{Dir: "/tmp/desktop", PID: 1001, HTTPPort: 51001}, true
	}

	synctest.Test(t, func(t *testing.T) {
		start := make(chan struct{}, 1)
		agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
			start <- struct{}{}
			return nil, errors.New("test companion")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", "runtime.sock")
		client, hello := startAgyDesktopHello(t, ctx, host, agyDesktopRuntimeID, "external")
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		host.setAgyDesktopBridge(true)
		defer host.setAgyDesktopBridge(false)
		synctest.Wait()
		select {
		case <-start:
			t.Fatal("started while external antigravity-desktop companion was connected")
		default:
		}
		_ = client.Close()
		select {
		case <-start:
		case <-time.After(100 * time.Millisecond):
			t.Fatal("builtin antigravity-desktop did not resume within 100ms of external disconnect")
		}
	})
}

func TestAgyDesktopBridgeSupervisesExitAndRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "starts")
	oldPlat, oldFind, oldCmd, oldMin, oldProbe, oldSettle := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeRestartMin, agyDesktopBridgeProbeEvery, agyDesktopBridgeStartSettle
	t.Cleanup(func() {
		agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeStartSettle = oldPlat, oldFind, oldCmd, oldSettle
		agyDesktopBridgeRestartMin, agyDesktopBridgeProbeEvery = oldMin, oldProbe
	})
	agyDesktopBridgePlatform = "darwin"
	agyDesktopBridgeStartSettle = 0
	agyDesktopBridgeRestartMin, agyDesktopBridgeProbeEvery = 10*time.Millisecond, 15*time.Millisecond

	var hubMu sync.Mutex
	curHub := agyDesktopHub{Dir: dir, PID: 1001, HTTPPort: 51001}
	hubLive := true
	var transientMiss atomic.Bool
	var probeCount atomic.Int32
	findAgyDesktopHub = func() (agyDesktopHub, bool) {
		probeCount.Add(1)
		if transientMiss.CompareAndSwap(true, false) {
			return agyDesktopHub{}, false
		}
		hubMu.Lock()
		defer hubMu.Unlock()
		if !hubLive {
			return agyDesktopHub{}, false
		}
		return curHub, true
	}

	instances := make(chan string, 8)
	agyDesktopBridgeCommand = func(ctx context.Context, rh *RuntimeHost, hub agyDesktopHub, instance string) (*exec.Cmd, error) {
		instances <- instance
		script := fmt.Sprintf("trap 'echo stop-%d >> %q; exit 0' TERM; echo start-%d-%d >> %q; while :; do sleep 0.02; done",
			hub.PID, marks, hub.PID, hub.HTTPPort, marks)
		return exec.Command("/bin/sh", "-c", script), nil
	}

	n, hub := runtimeNode(t)
	assistantHub(hub)
	n.runtimeHost.setAgyDesktopBridge(true)
	defer n.runtimeHost.setAgyDesktopBridge(false)

	inst1 := <-instances
	waitFor(t, "built-in desktop companion started", func() bool { return len(starts(marks)) == 1 })
	if got := starts(marks); got[0] != "start-1001-51001" {
		t.Fatalf("unexpected start mark: %v", got)
	}
	conn1 := dialRuntime(t, n, map[string]any{
		"runtime": agyDesktopRuntimeID, "agent": agyDesktopRuntimeID,
		"name": agyDesktopStandIn, "launcher": agyDesktopRuntimeID, "instance": inst1,
	})
	defer conn1.conn.Close()

	// A single transient missing probe must NOT stop the companion.
	transientMiss.Store(true)
	beforeProbes := probeCount.Load()
	waitFor(t, "transient miss probed and recovered", func() bool { return !transientMiss.Load() && probeCount.Load() >= beforeProbes+2 })
	if got := starts(marks); len(got) != 1 {
		t.Fatalf("single transient miss stopped companion: %v", got)
	}

	// Antigravity Desktop restarts on a new PID and port: supervisor stops old companion and starts a fresh one.
	hubMu.Lock()
	curHub = agyDesktopHub{Dir: dir, PID: 1002, HTTPPort: 51002}
	hubMu.Unlock()

	inst2 := <-instances
	waitWithin(t, 2*time.Second, "companion restarted for new desktop hub", func() bool {
		got := starts(marks)
		return len(got) == 3 && got[1] == "stop-1001" && got[2] == "start-1002-51002"
	})
	waitWithin(t, time.Second, "old built-in conn evicted on restart", func() bool {
		select {
		case <-conn1.peer.Done():
			return true
		default:
			return false
		}
	})
	conn2 := dialRuntime(t, n, map[string]any{
		"runtime": agyDesktopRuntimeID, "agent": agyDesktopRuntimeID,
		"name": agyDesktopStandIn, "launcher": agyDesktopRuntimeID, "instance": inst2,
	})
	defer conn2.conn.Close()

	// Antigravity Desktop exits: after 2 consecutive missing probes, companion stops cleanly and stays idle.
	hubMu.Lock()
	hubLive = false
	hubMu.Unlock()
	waitWithin(t, 2*time.Second, "companion stopped after desktop exit", func() bool {
		got := starts(marks)
		return len(got) == 4 && got[3] == "stop-1002"
	})
	waitWithin(t, time.Second, "built-in conn evicted on desktop exit", func() bool {
		select {
		case <-conn2.peer.Done():
			return true
		default:
			return false
		}
	})
	idleProbes := probeCount.Load()
	waitFor(t, "stays idle while desktop exited", func() bool { return probeCount.Load() >= idleProbes+2 })
	if got := starts(marks); len(got) != 4 {
		t.Fatalf("companion restarted while desktop was exited: %v", got)
	}

	// Antigravity Desktop launches again later: supervisor starts companion automatically.
	hubMu.Lock()
	curHub = agyDesktopHub{Dir: dir, PID: 1003, HTTPPort: 51003}
	hubLive = true
	hubMu.Unlock()
	<-instances
	waitWithin(t, 2*time.Second, "companion started again after desktop relaunch", func() bool {
		got := starts(marks)
		return len(got) == 5 && got[4] == "start-1003-51003"
	})

	n.runtimeHost.setAgyDesktopBridge(false)
	if got := starts(marks); len(got) != 6 || got[5] != "stop-1003" {
		t.Fatalf("companion did not stop cleanly on shutdown: %v", got)
	}
}

func TestAgyDesktopBridgeYieldsToExternalAndCustomRuntime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "starts")
	oldPlat, oldFind, oldCmd, oldMin, oldProbe, oldSettle := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeRestartMin, agyDesktopBridgeProbeEvery, agyDesktopBridgeStartSettle
	t.Cleanup(func() {
		agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeStartSettle = oldPlat, oldFind, oldCmd, oldSettle
		agyDesktopBridgeRestartMin, agyDesktopBridgeProbeEvery = oldMin, oldProbe
	})
	agyDesktopBridgePlatform = "darwin"
	agyDesktopBridgeStartSettle = 0
	agyDesktopBridgeRestartMin, agyDesktopBridgeProbeEvery = 10*time.Millisecond, 10*time.Millisecond

	var probes atomic.Int32
	findAgyDesktopHub = func() (agyDesktopHub, bool) {
		probes.Add(1)
		return agyDesktopHub{Dir: dir, PID: 2001, HTTPPort: 52001}, true
	}
	instances := make(chan string, 8)
	agyDesktopBridgeCommand = func(ctx context.Context, rh *RuntimeHost, hub agyDesktopHub, instance string) (*exec.Cmd, error) {
		instances <- instance
		return markedUntilTerm(marks, "start"), nil
	}

	n, hub := runtimeNode(t)
	assistantHub(hub)
	n.runtimeHost.setAgyDesktopBridge(true)
	defer n.runtimeHost.setAgyDesktopBridge(false)

	inst1 := <-instances
	waitFor(t, "built-in desktop companion started", func() bool { return len(starts(marks)) == 1 })
	builtin1 := dialRuntime(t, n, map[string]any{
		"runtime": agyDesktopRuntimeID, "agent": agyDesktopRuntimeID,
		"name": agyDesktopStandIn, "launcher": agyDesktopRuntimeID, "instance": inst1,
	})
	defer builtin1.conn.Close()

	// Hold an in-flight RPC call on built-in while an external default companion connects: handoff drains it cleanly.
	n.runtimeHost.reg.mu.Lock()
	handle := n.runtimeHost.reg.byRuntime(agyDesktopRuntimeID)
	n.runtimeHost.reg.mu.Unlock()
	callCtx, cancelCall := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancelCall()
	reply, callDone := holdAgyCall(t, callCtx, builtin1, handle)

	extDefault, extHello := startAgyDesktopHello(t, callCtx, n.runtimeHost, agyDesktopRuntimeID, "manual-default")
	waitWithin(t, time.Second, "builtin desktop suspended new calls during handoff", func() bool {
		err := handle.peer.Call(callCtx, "test.probe", nil, nil)
		if errors.Is(err, rpc.ErrSuspended) {
			return true
		}
		if err != nil {
			t.Fatalf("builtin desktop disconnected during pending call: %v", err)
		}
		return false
	})
	close(reply)
	if err := <-callDone; err != nil {
		t.Fatalf("pending builtin call interrupted: %v", err)
	}
	if err := <-extHello; err != nil {
		t.Fatalf("external desktop registration failed: %v", err)
	}
	waitWithin(t, time.Second, "built-in desktop yielded and stopped", func() bool {
		got := starts(marks)
		return len(got) == 2 && got[1] == "stopped"
	})
	waitWithin(t, time.Second, "yielded built-in desktop conn closed", func() bool {
		select {
		case <-builtin1.peer.Done():
			return true
		default:
			return false
		}
	})

	// While external stays connected, built-in does not restart.
	probesBefore := probes.Load()
	waitFor(t, "probed while external desktop connected", func() bool { return probes.Load() >= probesBefore+2 })
	if got := starts(marks); len(got) != 2 {
		t.Fatalf("built-in restarted while external desktop connected: %v", got)
	}

	// External leaves -> built-in resumes.
	_ = extDefault.Close()
	inst2 := <-instances
	waitWithin(t, time.Second, "built-in resumed after external disconnect", func() bool { return len(starts(marks)) == 3 })
	builtin2 := dialRuntime(t, n, map[string]any{
		"runtime": agyDesktopRuntimeID, "agent": agyDesktopRuntimeID,
		"name": agyDesktopStandIn, "launcher": agyDesktopRuntimeID, "instance": inst2,
	})
	defer builtin2.conn.Close()

	// A manually started companion with a custom --runtime id (still agent antigravity-desktop) also causes built-in to yield.
	extCustom, customHello := startAgyDesktopHello(t, callCtx, n.runtimeHost, "antigravity-desktop-alt", "manual-custom")
	if err := <-customHello; err != nil {
		t.Fatalf("custom external desktop registration failed: %v", err)
	}
	waitWithin(t, time.Second, "built-in yielded to custom-id desktop companion", func() bool {
		got := starts(marks)
		return len(got) == 4 && got[3] == "stopped"
	})
	waitWithin(t, time.Second, "built-in conn evicted for custom-id desktop companion", func() bool {
		select {
		case <-builtin2.peer.Done():
			return true
		default:
			return false
		}
	})

	_ = extCustom.Close()
	<-instances
	waitWithin(t, time.Second, "built-in resumed after custom external disconnect", func() bool { return len(starts(marks)) == 5 })
	n.runtimeHost.setAgyDesktopBridge(false)
	if got := starts(marks); len(got) != 6 || got[5] != "stopped" {
		t.Fatalf("resumed built-in desktop companion was not stopped cleanly: %v", got)
	}
}

type fakeAgyDesktopClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func useFakeAgyDesktopClock(t *testing.T) *fakeAgyDesktopClock {
	t.Helper()
	c := &fakeAgyDesktopClock{now: time.Unix(1_700_000_000, 0)}
	oldNow, oldAfter := agyDesktopBridgeNow, agyDesktopBridgeAfter
	t.Cleanup(func() { agyDesktopBridgeNow, agyDesktopBridgeAfter = oldNow, oldAfter })
	agyDesktopBridgeNow = func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.now
	}
	agyDesktopBridgeAfter = func(d time.Duration) <-chan time.Time {
		c.mu.Lock()
		c.now = c.now.Add(d)
		c.waits = append(c.waits, d)
		fired := make(chan time.Time, 1)
		fired <- c.now
		c.mu.Unlock()
		return fired
	}
	return c
}

func (c *fakeAgyDesktopClock) recorded() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.waits)
}

func TestAgyDesktopBridgeCrashBackoff(t *testing.T) {
	oldSettle := agyDesktopBridgeStartSettle
	t.Cleanup(func() { agyDesktopBridgeStartSettle = oldSettle })
	agyDesktopBridgeStartSettle = 0

	t.Run("never_connects_caps_at_hour", func(t *testing.T) {
		oldPlat, oldFind, oldCmd := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand
		t.Cleanup(func() {
			agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand = oldPlat, oldFind, oldCmd
		})
		agyDesktopBridgePlatform = "darwin"
		findAgyDesktopHub = func() (agyDesktopHub, bool) {
			return agyDesktopHub{Dir: "/tmp/desktop", PID: 3001, HTTPPort: 53001}, true
		}
		clock := useFakeAgyDesktopClock(t)

		const runs = 16
		startedAt := make(chan time.Time, 64)
		agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
			select {
			case startedAt <- agyDesktopBridgeNow():
			default:
			}
			if runtime.GOOS == "windows" {
				return exec.Command("cmd", "/c", "exit 1"), nil
			}
			return exec.Command("/bin/sh", "-c", "exit 1"), nil
		}

		host := testRuntimeHost(t, "test", "runtime.sock")
		host.logger = log.New(io.Discard, "", 0)
		host.setAgyDesktopBridge(true)
		var starts []time.Time
		for len(starts) < runs {
			select {
			case at := <-startedAt:
				starts = append(starts, at)
			case <-time.After(10 * time.Second):
				t.Fatalf("only %d companion starts", len(starts))
			}
		}
		host.setAgyDesktopBridge(false)

		waits := clock.recorded()
		if len(waits) < runs-1 || waits[runs-2] != time.Hour {
			t.Fatalf("waits did not reach an hour: %v", waits)
		}
	})

	t.Run("connected_crash_caps_at_minute", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX shell script fixture")
		}
		oldPlat, oldFind, oldCmd := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand
		t.Cleanup(func() {
			agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand = oldPlat, oldFind, oldCmd
		})
		agyDesktopBridgePlatform = "darwin"
		findAgyDesktopHub = func() (agyDesktopHub, bool) {
			return agyDesktopHub{Dir: "/tmp/desktop", PID: 3002, HTTPPort: 53002}, true
		}
		clock := useFakeAgyDesktopClock(t)

		dir := t.TempDir()
		instances := make(chan string, 1)
		agyDesktopBridgeCommand = func(_ context.Context, _ *RuntimeHost, _ agyDesktopHub, instance string) (*exec.Cmd, error) {
			instances <- instance
			gate := filepath.Join(dir, instance)
			return exec.Command("/bin/sh", "-c", fmt.Sprintf("while [ ! -f %q ]; do sleep 0.01; done; exit 1", gate)), nil
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", "runtime.sock")
		host.logger = log.New(io.Discard, "", 0)
		host.setAgyDesktopBridge(true)
		defer host.setAgyDesktopBridge(false)

		const runs = 9
		for range runs {
			var instance string
			select {
			case instance = <-instances:
			case <-time.After(10 * time.Second):
				t.Fatal("companion not started")
			}
			client, hello := startAgyDesktopHello(t, ctx, host, agyDesktopRuntimeID, instance)
			if err := <-hello; err != nil {
				t.Fatal(err)
			}
			_ = client.Close()
			waitFor(t, "companion connection gone", func() bool {
				host.reg.mu.Lock()
				defer host.reg.mu.Unlock()
				return len(host.reg.conns) == 0
			})
			if err := os.WriteFile(filepath.Join(dir, instance), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		host.setAgyDesktopBridge(false)

		waits := clock.recorded()
		if len(waits) < runs-1 {
			t.Fatalf("only %d restarts: %v", len(waits), waits)
		}
		if last := waits[len(waits)-1]; last != time.Minute || slices.Max(waits) != time.Minute {
			t.Fatalf("connected companion waits %v, want capped at 1m", waits)
		}
	})

	t.Run("missing_nodejs_logged_once", func(t *testing.T) {
		oldPlat, oldFind, oldCmd := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand
		t.Cleanup(func() {
			agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand = oldPlat, oldFind, oldCmd
		})
		agyDesktopBridgePlatform = "darwin"
		findAgyDesktopHub = func() (agyDesktopHub, bool) {
			return agyDesktopHub{Dir: "/tmp/desktop", PID: 3003, HTTPPort: 53003}, true
		}
		_ = useFakeAgyDesktopClock(t)

		var attempts atomic.Int32
		done := make(chan struct{})
		agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
			if attempts.Add(1) == 4 {
				close(done)
			}
			return nil, errors.New("no Node.js found (set PERSONA_NODEJS)")
		}
		host := testRuntimeHost(t, "test", "runtime.sock")
		logs := &lockedLog{}
		host.logger = log.New(logs, "", 0)
		host.setAgyDesktopBridge(true)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d attempts", attempts.Load())
		}
		host.setAgyDesktopBridge(false)

		if got := strings.Count(logs.String(), "no Node.js found"); got != 1 {
			t.Fatalf("logged missing Node.js %d times, want 1:\n%s", got, logs.String())
		}
	})
}

func TestAgyDesktopBridgeBackoffResetsAfterOffline(t *testing.T) {
	oldPlat, oldFind, oldCmd, oldProbe, oldSettle := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeProbeEvery, agyDesktopBridgeStartSettle
	t.Cleanup(func() {
		agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeProbeEvery, agyDesktopBridgeStartSettle = oldPlat, oldFind, oldCmd, oldProbe, oldSettle
	})
	agyDesktopBridgePlatform = "darwin"
	agyDesktopBridgeStartSettle = 0
	agyDesktopBridgeProbeEvery = 10 * time.Millisecond
	clock := useFakeAgyDesktopClock(t)

	var phase atomic.Int32 // 0: online (crash 3x), 1: offline briefly, 2: online again (crash 1x)
	var crashes atomic.Int32
	offlineSeen := make(chan struct{}, 1)
	fourthCrash := make(chan struct{}, 1)
	findAgyDesktopHub = func() (agyDesktopHub, bool) {
		if phase.Load() == 1 {
			select {
			case offlineSeen <- struct{}{}:
			default:
			}
			return agyDesktopHub{}, false
		}
		return agyDesktopHub{Dir: "/tmp/desktop", PID: 4001, HTTPPort: 54001}, true
	}
	agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
		n := crashes.Add(1)
		if n == 3 {
			phase.Store(1)
		} else if n == 4 {
			select {
			case fourthCrash <- struct{}{}:
			default:
			}
		}
		return nil, errors.New("boom")
	}

	host := testRuntimeHost(t, "test", "runtime.sock")
	host.logger = log.New(&lockedLog{}, "", 0)
	host.setAgyDesktopBridge(true)
	defer host.setAgyDesktopBridge(false)

	select {
	case <-offlineSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("never entered offline phase")
	}
	// Backoff grew across the first 3 crashes: 1s, 2s, 4s.
	beforeReset := clock.recorded()
	if len(beforeReset) < 3 || beforeReset[0] != time.Second || beforeReset[1] != 2*time.Second || beforeReset[2] != 4*time.Second {
		t.Fatalf("unexpected initial backoff waits: %v", beforeReset)
	}
	// Relaunch Desktop: wait must have reset to 1s.
	phase.Store(2)
	host.wakeAgyDesktopBridge()
	select {
	case <-fourthCrash:
	case <-time.After(5 * time.Second):
		t.Fatal("did not start after desktop returned")
	}
	waitFor(t, "fourth wait recorded", func() bool { return len(clock.recorded()) >= 4 })
	host.setAgyDesktopBridge(false)
	waits := clock.recorded()
	if waits[3] != time.Second {
		t.Fatalf("backoff after desktop relaunch = %s, want 1s (all waits: %v)", waits[3], waits)
	}
}

func TestAgyDesktopBridgeStartSettleWindow(t *testing.T) {
	oldPlat, oldFind, oldCmd, oldProbe, oldSettle := agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeProbeEvery, agyDesktopBridgeStartSettle
	t.Cleanup(func() {
		agyDesktopBridgePlatform, findAgyDesktopHub, agyDesktopBridgeCommand, agyDesktopBridgeProbeEvery, agyDesktopBridgeStartSettle = oldPlat, oldFind, oldCmd, oldProbe, oldSettle
	})
	agyDesktopBridgePlatform = "darwin"
	agyDesktopBridgeProbeEvery = 30 * time.Second
	agyDesktopBridgeStartSettle = 2 * time.Second
	findAgyDesktopHub = func() (agyDesktopHub, bool) {
		return agyDesktopHub{Dir: "/tmp/desktop", PID: 5001, HTTPPort: 55001}, true
	}

	t.Run("external_connects_before_settle_avoids_spawn", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{}, 1)
			agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
				started <- struct{}{}
				return nil, errors.New("should not spawn")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			host := testRuntimeHost(t, "test", "runtime.sock")
			host.setAgyDesktopBridge(true)
			defer host.setAgyDesktopBridge(false)
			synctest.Wait()

			<-time.After(500 * time.Millisecond)
			synctest.Wait()
			select {
			case <-started:
				t.Fatal("built-in spawned before startup settle window elapsed")
			default:
			}

			_, hello := startAgyDesktopHello(t, ctx, host, agyDesktopRuntimeID, "external-launchagent")
			if err := <-hello; err != nil {
				t.Fatal(err)
			}
			synctest.Wait()

			<-time.After(5 * time.Second)
			synctest.Wait()
			select {
			case <-started:
				t.Fatal("built-in spawned despite external connecting during settle window")
			default:
			}
		})
	})

	t.Run("spawns_after_settle_when_no_external_connects", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{}, 1)
			agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
				select {
				case started <- struct{}{}:
				default:
				}
				return nil, errors.New("test stop")
			}
			host := testRuntimeHost(t, "test", "runtime.sock")
			host.setAgyDesktopBridge(true)
			defer host.setAgyDesktopBridge(false)
			synctest.Wait()

			<-time.After(time.Second)
			synctest.Wait()
			select {
			case <-started:
				t.Fatal("built-in spawned before settle window elapsed")
			default:
			}

			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("built-in did not spawn after settle window elapsed")
			}
		})
	})

	t.Run("cancelled_during_settle_stops_without_spawn", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{}, 1)
			agyDesktopBridgeCommand = func(context.Context, *RuntimeHost, agyDesktopHub, string) (*exec.Cmd, error) {
				started <- struct{}{}
				return nil, errors.New("should not spawn")
			}
			host := testRuntimeHost(t, "test", "runtime.sock")
			host.setAgyDesktopBridge(true)
			synctest.Wait()
			host.setAgyDesktopBridge(false)
			select {
			case <-started:
				t.Fatal("built-in spawned despite cancellation during settle window")
			default:
			}
		})
	})
}
