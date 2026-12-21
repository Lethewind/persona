package node

import (
	"context"
	"errors"
	"log"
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

	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// stubKiroBridge points the bridge at a fake kiro-cli and restores the real lookups when the test ends.
func stubKiroBridge(t *testing.T, bin string, cmd func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error)) {
	t.Helper()
	oldFind, oldCmd, oldMin, oldProbe := findKiroExecutable, kiroBridgeCommand, kiroBridgeRestartMin, kiroBridgeProbeEvery
	t.Cleanup(func() {
		findKiroExecutable, kiroBridgeCommand = oldFind, oldCmd
		kiroBridgeRestartMin, kiroBridgeProbeEvery = oldMin, oldProbe
	})
	t.Setenv("PERSONA_BUILTIN_KIRO", "")
	findKiroExecutable = func() string { return bin }
	kiroBridgeCommand = cmd
}

func kiroHello(t *testing.T, ctx context.Context, host *RuntimeHost, instance string) (func(), <-chan error) {
	t.Helper()
	client, hello := startOpencodeHello(t, ctx, host, kiroRuntimeID, instance)
	return func() { _ = client.Close() }, hello
}

func TestFindKiroExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable mode fixture")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	localBin := filepath.Join(home, ".local", "bin", "kiro-cli")
	envBin := filepath.Join(dir, "custom-kiro")
	altBin := filepath.Join(dir, "alt-kiro")
	for _, p := range []string{localBin, envBin, altBin} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(dir, "empty-path"))
	t.Setenv("PERSONA_KIRO_BIN", envBin)
	t.Setenv("KIRO_BIN", altBin)
	if got := findKiroExecutable(); got != envBin {
		t.Fatalf("PERSONA_KIRO_BIN: got %q, want %q", got, envBin)
	}
	t.Setenv("PERSONA_KIRO_BIN", "")
	if got := findKiroExecutable(); got != altBin {
		t.Fatalf("KIRO_BIN: got %q, want %q", got, altBin)
	}
	t.Setenv("KIRO_BIN", "")
	if got := findKiroExecutable(); got != localBin {
		t.Fatalf("~/.local/bin/kiro-cli: got %q, want %q", got, localBin)
	}
}

// Without kiro-cli, or with PERSONA_BUILTIN_KIRO=0, the node starts nothing.
func TestKiroBridgeStartsNothingWithoutKiroOrWhenSwitchedOff(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T){
		"no kiro-cli": func(t *testing.T) { findKiroExecutable = func() string { return "" } },
		"switch off":  func(t *testing.T) { t.Setenv("PERSONA_BUILTIN_KIRO", "0") },
	} {
		t.Run(name, func(t *testing.T) {
			started := make(chan struct{}, 1)
			stubKiroBridge(t, "kiro-cli", func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
				started <- struct{}{}
				return nil, errors.New("should not start")
			})
			setup(t)
			synctest.Test(t, func(t *testing.T) {
				host := testRuntimeHost(t, "test", "runtime.sock")
				host.setKiroBridge(true)
				defer host.setKiroBridge(false)
				synctest.Wait()
				select {
				case <-started:
					t.Fatal("the built-in Kiro companion started")
				default:
				}
			})
		})
	}
}

// An external companion already connected keeps the built-in one from starting; once it leaves, the built-in starts.
func TestKiroBridgeLeavesExternalCompanionAlone(t *testing.T) {
	start := make(chan struct{}, 1)
	stubKiroBridge(t, "kiro-cli", func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		start <- struct{}{}
		return nil, errors.New("test companion")
	})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", "runtime.sock")
		leave, hello := kiroHello(t, ctx, host, "external")
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		host.setKiroBridge(true)
		defer host.setKiroBridge(false)
		synctest.Wait()
		select {
		case <-start:
			t.Fatal("started while an external Kiro companion was connected")
		default:
		}
		leave()
		select {
		case <-start:
		case <-time.After(100 * time.Millisecond):
			t.Fatal("the built-in Kiro companion did not start after the external one left")
		}
	})
}

// The node supervises the companion, an external one takes over (the built-in stops and its connection closes), and
// the built-in comes back once the external one disconnects.
func TestKiroBridgeSupervisesAndYieldsToExternal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	marks := filepath.Join(t.TempDir(), "starts")
	instances := make(chan string, 4)
	stubKiroBridge(t, "/opt/agent/bin/kiro-cli", func(ctx context.Context, rh *RuntimeHost, kiroBin, instance string) (*exec.Cmd, error) {
		instances <- instance
		return markedUntilTerm(marks, kiroBin), nil
	})
	var probes atomic.Int32
	findKiroExecutable = func() string {
		probes.Add(1)
		return "/opt/agent/bin/kiro-cli"
	}
	kiroBridgeRestartMin, kiroBridgeProbeEvery = 10*time.Millisecond, 10*time.Millisecond

	n, _ := runtimeNode(t)
	n.runtimeHost.setKiroBridge(true)
	defer n.runtimeHost.setKiroBridge(false)

	builtinInstance := <-instances
	waitFor(t, "built-in Kiro companion started", func() bool { return len(starts(marks)) == 1 })
	if got := starts(marks); got[0] != "/opt/agent/bin/kiro-cli" {
		t.Fatalf("unexpected kiro-cli: %v", got)
	}
	caps := map[string]any{"start": true, "send": true, "interrupt": true}
	builtin := dialRuntime(t, n, map[string]any{"runtime": "kiro", "name": "Kiro CLI", "launcher": "kiro", "instance": builtinInstance, "caps": caps})
	defer builtin.conn.Close()
	waitFor(t, "built-in hello noted", func() bool {
		n.runtimeHost.kiro().mu.Lock()
		defer n.runtimeHost.kiro().mu.Unlock()
		return n.runtimeHost.kiro().hello.received
	})

	external := dialRuntime(t, n, map[string]any{"runtime": "kiro", "name": "Kiro CLI", "launcher": "kiro", "instance": "external-1", "caps": caps})
	waitWithin(t, time.Second, "built-in Kiro companion yielded", func() bool {
		got := starts(marks)
		return len(got) == 2 && got[1] == "stopped"
	})
	waitWithin(t, time.Second, "yielded built-in Kiro connection closed", func() bool {
		select {
		case <-builtin.peer.Done():
			return true
		default:
			return false
		}
	})
	if active, ok := n.runtimeHost.reg.activeInstance(kiroRuntimeID); !ok || active != "external-1" {
		t.Fatalf("active Kiro instance %q, want the external one", active)
	}
	before := probes.Load()
	waitFor(t, "probed while the external companion is connected", func() bool { return probes.Load() >= before+2 })
	if got := starts(marks); len(got) != 2 {
		t.Fatalf("built-in restarted while the external companion was connected: %v", got)
	}

	_ = external.conn.Close()
	waitFor(t, "built-in Kiro companion resumed", func() bool { return len(starts(marks)) == 3 })
	n.runtimeHost.setKiroBridge(false)
	if got := starts(marks); len(got) != 4 || got[3] != "stopped" {
		t.Fatalf("resumed Kiro companion was not stopped cleanly: %v", got)
	}
}

// The node writes out the embedded package and hands the companion its endpoint, kiro-cli, its instance and
// --parent-stdin: nothing has to be passed by hand, on Windows included.
func TestKiroBridgeCommandExtractsAndPassesFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	pkgRoot := filepath.Join(dir, "pkgs", kiroPackage)
	for rel, body := range map[string]string{
		"kiro/package.json":        `{"type":"module"}`,
		"kiro/companion.mjs":       "console.log('ok')\n",
		"kiro/lib/runtime.js":      "export {}\n",
		"runtime-sdk/package.json": `{"type":"module"}`,
		"runtime-sdk/index.js":     "export {}\n",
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
	program := filepath.Join(dir, "home", ".persona", "bin", "persona-node")
	oldSelf := selfProgram
	selfProgram = func(string, string) (string, string, error) { return program, program, nil }
	t.Cleanup(func() { selfProgram = oldSelf })

	sock := filepath.Join(dir, "state", "runtime.sock")
	rh := testRuntimeHost(t, "test", sock)
	cmd, err := kiroBridgeCommand(context.Background(), rh, "/usr/local/bin/kiro-cli", "builtin-kiro-1-1")
	if err != nil {
		t.Fatalf("kiroBridgeCommand: %v", err)
	}
	wantPrefix := filepath.Join(dir, "state", "runtime-packages", kiroPackage) + string(filepath.Separator)
	if !strings.HasPrefix(cmd.Dir, wantPrefix) {
		t.Fatalf("cmd.Dir = %q, want prefix %q", cmd.Dir, wantPrefix)
	}
	if cmd.Args[1] != filepath.Join(cmd.Dir, "kiro", "companion.mjs") {
		t.Fatalf("cmd.Args[1] = %q", cmd.Args[1])
	}
	if _, err := os.Stat(cmd.Args[1]); err != nil {
		t.Fatalf("unpacked companion.mjs missing: %v", err)
	}
	for _, flag := range []string{"--socket", rh.dialPath(), "--kiro-bin", "/usr/local/bin/kiro-cli", "--parent-stdin", "--instance", "builtin-kiro-1-1"} {
		if !slices.Contains(cmd.Args, flag) {
			t.Fatalf("cmd.Args %v missing %q", cmd.Args, flag)
		}
	}
	if i := slices.Index(cmd.Args, "--personad-bin"); i < 0 || i+1 >= len(cmd.Args) || cmd.Args[i+1] != program {
		t.Fatalf("cmd.Args %v: want --personad-bin %s", cmd.Args, program)
	}
	if !slices.Contains(cmd.Env, "PERSONA_RUNTIME_SOCKET="+rh.dialPath()) {
		t.Fatal("PERSONA_RUNTIME_SOCKET not set for the companion")
	}
}

// The companion is told the node's own program, which serves its chats' Persona tools (`<program> mcp`): a Persona
// Link install calls it persona-node, and the companion's lookup by name found only personad (#14582, #35857).
func TestKiroBridgeArgsPassTheNodeProgram(t *testing.T) {
	program := filepath.Join(t.TempDir(), "home", ".persona", "bin", "persona-node")
	oldSelf := selfProgram
	selfProgram = func(string, string) (string, string, error) { return program, program, nil }
	t.Cleanup(func() { selfProgram = oldSelf })
	args := kiroBridgeArgs(filepath.Join(t.TempDir(), "pkg"), "/tmp/runtime.sock", "/usr/local/bin/kiro-cli", "builtin-kiro-1-1")
	i := slices.Index(args, "--personad-bin")
	if i < 0 || i+1 >= len(args) || args[i+1] != program {
		t.Fatalf("args %v: want --personad-bin %s", args, program)
	}
}

// A companion that exits before it ever connects is logged and retried with a wait that doubles up to an hour.
func TestKiroBridgeBacksOffCompanionThatNeverConnects(t *testing.T) {
	startedAt := make(chan struct{}, 64)
	stubKiroBridge(t, "kiro-cli", func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		select {
		case startedAt <- struct{}{}:
		default:
		}
		if runtime.GOOS == "windows" {
			return exec.Command("cmd", "/c", "exit 0"), nil
		}
		return exec.Command("/bin/sh", "-c", "exit 0"), nil
	})
	var waits []time.Duration
	oldNow, oldAfter := kiroBridgeNow, kiroBridgeAfter
	t.Cleanup(func() { kiroBridgeNow, kiroBridgeAfter = oldNow, oldAfter })
	waitCh := make(chan time.Duration, 64)
	kiroBridgeAfter = func(d time.Duration) <-chan time.Time {
		waitCh <- d
		fired := make(chan time.Time, 1)
		fired <- time.Now()
		return fired
	}

	host := testRuntimeHost(t, "test", "runtime.sock")
	logs := &lockedLog{}
	host.logger = log.New(logs, "", 0)
	host.setKiroBridge(true)
	for len(waits) < 14 {
		select {
		case d := <-waitCh:
			waits = append(waits, d)
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d restarts: %v", len(waits), waits)
		}
	}
	host.setKiroBridge(false)
	if got := logs.String(); !strings.Contains(got, "kiro runtime: companion exited (exit status 0) after ") || !strings.Contains(got, "without connecting to runtime.sock") {
		t.Fatalf("no log for the companion that exited without connecting:\n%s", got)
	}
	if waits[0] != time.Second || waits[1] != 2*time.Second || waits[13] != time.Hour {
		t.Fatalf("waits %v, want doubling from 1s capped at an hour", waits)
	}
}

// Another runtime never counts as an external Kiro companion.
func TestKiroPeersIgnoreOtherRuntimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := testRuntimeHost(t, "test", "runtime.sock")
		client, hello := startOpencodeHello(t, ctx, host, "opencode", "x")
		defer client.Close()
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		if host.kiroConnected() {
			t.Fatal("an opencode runtime counted as a Kiro companion")
		}
	})
}
