//go:build !windows && (!node_shard || node_launcher)

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// A startup file can leave a worker running in the shell's own process group (Powerlevel10k's gitstatus does, #42682).
// Every read-only one-shot command starts in a session of its own, never the node's, and leaves nobody in it.
func TestReadOnlyCommandsLeaveNothingRunning(t *testing.T) {
	home := zshHome(t)
	emptyLauncherCache(t)
	n, _, _ := herdrNode(t)
	started, bin := filepath.Join(home, "started"), t.TempDir()
	leave := "sleep 300 >/dev/null 2>&1 &\necho $! $(cut -d' ' -f5,6 /proc/$$/stat 2>/dev/null || ps -o pgid= -o sess= -p $$) >> " + shellQuote(started) + "\n"
	writeFile(t, filepath.Join(home, ".zshrc"), leave+"mine() { claude; }\n")
	if err := os.WriteFile(filepath.Join(bin, "cursor-agent"), []byte("#!/bin/sh\n"+leave), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("CURSOR_API_KEY", "")
	ownSession, _ := unix.Getsid(0)
	for name, run := range map[string]func(context.Context){
		// These six had no session of their own.
		"claude config dir":   func(ctx context.Context) { shellClaudeConfigDir(ctx) },
		"switch config dir":   func(ctx context.Context) { loginShellConfigDir(ctx) },
		"launcher definition": func(ctx context.Context) { _, _ = n.launcherDefinition(ctx, "mine") },
		"start check":         func(ctx context.Context) { _, _ = n.workSessionOptions(ctx, "claude", "", "", false, false) },
		"lark login PATH":     func(ctx context.Context) { larkShellOutput(ctx, "true") },
		"herdr path":          func(ctx context.Context) { herdr.Binary(ctx, "no-such-herdr", herdrBinaryDeps{}) },
		"shell environment":   func(ctx context.Context) { _, _ = mprobe.ShellEnvProbe(ctx, runLoginShellOutput) },
		"launcher probe":      func(ctx context.Context) { _, _ = n.launcherProbe(ctx, "mine") },
		"codex run probe":     func(ctx context.Context) { _, _ = n.codexRunProbe(ctx, "codex") },
		"codex path":          func(ctx context.Context) { n.codexStartCLI(ctx, []string{"codex"}, nil, nil, home) },
		"launcher list":       func(ctx context.Context) { _, _ = scanLaunchers(ctx) },
		"claude sign-in":      func(ctx context.Context) { _, _ = n.claudeAuthStatusRun(ctx, "claude", "claude", "", false) },
		"codex sign-in": func(ctx context.Context) {
			_, _ = codex.LoginStatusDetail(ctx, proto.OwnServiceState{}, runtime.GOOS, runLoginShellScript)
		},
		"cursor sign-in": func(ctx context.Context) { n.cursorNativeNotLoggedIn(ctx) },
		"claude version": func(ctx context.Context) { claudeProbe(ctx) },
		"shell proxy":    func(ctx context.Context) { readShellProxy(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(started)
			run(t.Context())
			b, _ := os.ReadFile(started)
			for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
				var worker, group, session int
				if _, err := fmt.Sscan(line, &worker, &group, &session); err != nil {
					t.Fatalf("started %q: %v", b, err)
				}
				if group == syscall.Getpgrp() || (runtime.GOOS == "linux" && session == ownSession) {
					t.Errorf("ran in the node's own group %d, session %d", group, session)
				}
				if osproc.Alive(worker) {
					_ = osproc.Kill(worker)
					t.Errorf("left process %d of group %d running", worker, group)
				}
			}
		})
	}
}

// A ~/.zshrc that leaves something running in the background, holding the shell's output open (#10952): the launcher
// list comes back once the shell is done, not when that child is (the hub gives up on the computer after 30 s, and
// every ask after it waited behind this one), and it is cached for the next ask within the minute.
func TestLaunchersDoNotWaitForWhatTheRcFileLeavesRunning(t *testing.T) {
	emptyLauncherCache(t)
	home := zshHome(t)
	pidFile := filepath.Join(home, "pid")
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("sleep 300 &\necho $! > "+pidFile+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	killPidFileAtCleanup(t, pidFile)

	type answer struct {
		list []proto.Launcher
		err  error
	}
	ask := func() (answer, time.Duration) {
		t.Helper()
		began := time.Now()
		done := make(chan answer, 1)
		go func() {
			ls, err := (&Node{}).launchers(context.Background())
			done <- answer{ls, err}
		}()
		select {
		case a := <-done:
			return a, time.Since(began)
		case <-time.After(15 * time.Second):
			t.Fatal("the launcher list still waits for the rc file's background child after 15 s")
			return answer{}, 0
		}
	}
	a, took := ask()
	t.Logf("first ask: %d launchers in %v (error %v)", len(a.list), took, a.err)
	if a.err != nil || len(a.list) == 0 {
		t.Fatalf("launchers %v, error %v; want the list (nothing at all: plain claude)", a.list, a.err)
	}
	if took > 10*time.Second {
		t.Errorf("first ask took %v, want within ~3 s of the shell finishing", took)
	}
	if again, took := ask(); took > time.Second || len(again.list) != len(a.list) {
		t.Errorf("second ask: %d launchers in %v, want the cached %d at once", len(again.list), took, len(a.list))
	}
}

// isolatedZshHome creates a temporary HOME/ZDOTDIR with only zsh and extraBins symlinked on PATH.
func isolatedZshHome(t *testing.T, extraBins ...string) (home, rc string) {
	t.Helper()
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	home = t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(zsh, filepath.Join(bin, "zsh")); err != nil {
		t.Fatal(err)
	}
	for _, name := range extraBins {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Skip("no " + name)
		}
		if err := os.Symlink(p, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("SHELL", zsh)
	t.Setenv("PATH", bin)
	return home, filepath.Join(home, ".zshrc")
}

func TestLaunchersRefreshReplacesTheCachedList(t *testing.T) {
	emptyLauncherCache(t)
	_, rc := isolatedZshHome(t)
	writeFile(t, rc, "alias custom-a='claude'\n")

	n := &Node{}

	first, err := n.launchers(context.Background())
	if err != nil || byName(first)["custom-a"].Name != "custom-a" {
		t.Fatalf("initial discovery: %v, %v", first, err)
	}
	writeFile(t, rc, "alias custom-b='claude'\n")
	cached, err := n.launchers(context.Background())
	if err != nil || !slices.Equal(cached, first) {
		t.Fatalf("ordinary read did not use the cache: %v, %v", cached, err)
	}
	refreshed, err := n.launchers(context.Background(), true)
	if names := byName(refreshed); err != nil || names["custom-b"].Name != "custom-b" || names["custom-a"].Name != "" {
		t.Fatalf("refresh did not replace discovery: %v, %v", refreshed, err)
	}
	cached, err = n.launchers(context.Background())
	if err != nil || !slices.Equal(cached, refreshed) {
		t.Fatalf("refreshed list was not cached: %v, %v", cached, err)
	}
}

func TestLaunchersQueuedRefreshUsesDiscoveryCompletedWhileWaiting(t *testing.T) {
	emptyLauncherCache(t)
	home, rc := isolatedZshHome(t, "sleep")
	writeFile(t, rc, "alias custom-a='claude'\n")

	n, _ := testNode(t)
	if _, err := n.launchers(context.Background()); err != nil {
		t.Fatal(err)
	}
	tkAgeDiscovery(mprobe.DiscoveryListTTL + time.Minute)
	started, release := filepath.Join(home, "discovery-started"), filepath.Join(home, "discovery-release")
	gated := "alias custom-b='claude'\nprint -r -- started > \"$HOME/discovery-started\"\n" +
		"while [[ ! -f \"$HOME/discovery-release\" ]]; do sleep 0.02; done\n"
	writeFile(t, rc, gated)
	t.Cleanup(func() { _ = os.WriteFile(release, []byte("release\n"), 0o600) })
	type answer struct {
		list []proto.Launcher
		err  error
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstDone := make(chan answer, 1)
	go func() {
		list, err := n.launchers(ctx, true)
		firstDone <- answer{list: list, err: err}
	}()
	waitFor(t, "the first discovery to start", func() bool {
		if _, err := os.Stat(started); err == nil {
			return true
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return false
	})
	// A cache-only request must avoid desktop executable discovery as well as launcher discovery.
	desktop, _ := useDesktopDirs(t)
	if err := os.MkdirAll(filepath.Join(desktop, "claude-code-sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	hideMachineAgents(t)
	t.Setenv("PERSONA_NODEJS", "")
	snapshotDone := make(chan answer, 1)
	go func() {
		raw, err := nodeCall(t, n, "launchers.list", map[string]any{"cache_only": true})
		var listed struct {
			Launchers []proto.Launcher `json:"launchers"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &listed)
		}
		snapshotDone <- answer{list: listed.Launchers, err: err}
	}()
	select {
	case got := <-snapshotDone:
		names := byName(got.list)
		if got.err != nil || names["custom-a"].Name != "custom-a" || names[claudeDesktopLauncher].Name != "" {
			t.Errorf("snapshot during refresh = %v, %v; want the previous shell launchers", got.list, got.err)
		}
	case <-time.After(time.Second):
		t.Error("snapshot waited for the unfinished discovery")
	}
	cancel() // The RPC caller may give up; node discovery deliberately finishes and publishes its result.
	writeFile(t, rc, "alias custom-c='claude'\n")
	secondDone := make(chan answer, 1)
	queued := make(chan struct{})
	secondCtx := context.WithValue(context.Background(), launcherFetchObserverKey{}, func() { close(queued) })
	go func() {
		list, err := n.launchers(secondCtx, true)
		secondDone <- answer{list: list, err: err}
	}()
	// Keep the first shell blocked until the queued refresh has recorded the old generation and joined the shared scan.
	select {
	case <-queued:
	case <-time.After(5 * time.Second):
		t.Fatal("the second refresh did not queue for discovery")
	}
	writeFile(t, release, "release\n")
	select {
	case got := <-firstDone:
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("canceled first discovery = %v, %v; want context.Canceled", got.list, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled first discovery did not return")
	}
	// The queued forced refresh arrived after custom-c was written and scan #1 had already started,
	// so it must run a new discovery after scan #1 finishes and observe custom-c.
	select {
	case got := <-secondDone:
		if names := byName(got.list); got.err != nil || names["custom-c"].Name != "custom-c" || names["custom-b"].Name != "" {
			t.Fatalf("queued refresh = %v, %v; want custom-c from a scan started after refresh arrived", got.list, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queued refresh did not finish")
	}
}

func TestLaunchersRejectUnframedDiscovery(t *testing.T) {
	for _, exit := range []string{"0", "7"} {
		t.Run("exit-"+exit, func(t *testing.T) {
			saveAndRestoreNodeLauncherState(t)
			_, rc := isolatedZshHome(t)
			// Exiting from the rc file prevents launcherScript from printing even its begin marker.
			writeFile(t, rc, "print -r -- unframed\nexit "+exit+"\n")
			tkSetDiscoveryLoaded(true)
			tkSetDiscoveryList([]proto.Launcher{{Name: "custom-a"}})

			got, err := (&Node{}).launchers(context.Background(), true)
			if err == nil || got != nil {
				t.Fatalf("unframed discovery was published: %v, %v", got, err)
			}
			cached := mprobe.DefaultDiscovery.List()
			if len(cached) != 1 || cached[0].Name != "custom-a" {
				t.Fatalf("failed discovery replaced the cache: %v", cached)
			}
		})
	}
}

func TestLaunchersCanceledQueuedRefreshDoesNotStartAnotherShell(t *testing.T) {
	emptyLauncherCache(t)
	home, rcPath := isolatedZshHome(t, "sleep")
	started, release := filepath.Join(home, "discovery-started"), filepath.Join(home, "discovery-release")
	starts := filepath.Join(home, "discovery-starts")
	rc := "print -r -- started > \"$HOME/discovery-started\"\nprint -r -- start >> \"$HOME/discovery-starts\"\n" +
		"while [[ ! -f \"$HOME/discovery-release\" ]]; do sleep 0.02; done\nprint -r -- done > \"$HOME/discovery-done\"\nexit 7\n"
	writeFile(t, rcPath, rc)
	t.Cleanup(func() {
		_ = os.WriteFile(release, []byte("release\n"), 0o600)
		if _, err := os.Stat(started); err != nil {
			return
		}
		// Wait for the shell before HOME is removed so it does not spin until timeout.
		waitFor(t, "the first discovery's shell to end", func() bool { _, err := os.Stat(filepath.Join(home, "discovery-done")); return err == nil })
	})

	n := &Node{}

	firstDone := make(chan error, 1)
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	go func() {
		_, err := n.launchers(firstCtx, true)
		firstDone <- err
	}()
	waitFor(t, "the first discovery to start", func() bool {
		if _, err := os.Stat(started); err == nil {
			return true
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return false
	})
	cancelFirst() // this discovery still finishes, but fails without publishing a generation
	secondCtx, cancelSecond := context.WithCancel(context.Background())
	queued := make(chan struct{})
	secondCtx = context.WithValue(secondCtx, launcherFetchObserverKey{}, func() { close(queued) })
	secondDone := make(chan error, 1)
	go func() {
		_, err := n.launchers(secondCtx, true)
		secondDone <- err
	}()
	select {
	case <-queued:
	case <-time.After(5 * time.Second):
		t.Fatal("the second refresh did not queue for discovery")
	}
	cancelSecond()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled first discovery err = %v, want context.Canceled", err)
	}
	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled queued refresh started another discovery: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled queued refresh did not return")
	}
	writeFile(t, release, "release\n")
	out, err := os.ReadFile(starts)
	if err != nil || string(out) != "start\n" {
		t.Fatalf("shell starts = %q, %v; want only the first discovery", out, err)
	}
}

func TestLaunchersListShellDiscoveryErrorWithRuntimeOnlyWhenForced(t *testing.T) {
	n, _ := runtimeNode(t)
	dialRuntime(t, n, dshHello())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "bash")
	t.Setenv("PATH", home) // neither zsh nor bash can be found, so shell discovery fails immediately
	emptyLauncherCache(t)
	for _, cacheOnly := range []bool{false, true} {
		if _, err := nodeCall(t, n, "launchers.list", map[string]any{"refresh": true, "cache_only": cacheOnly}); err == nil {
			t.Fatalf("cache_only=%v: forced shell discovery should report its failure", cacheOnly)
		}
		raw, err := nodeCall(t, n, "launchers.list", map[string]any{"cache_only": cacheOnly})
		if err != nil {
			t.Fatalf("cache_only=%v: picker lost its independently usable runtime: %v", cacheOnly, err)
		}
		var listed struct {
			Launchers []proto.Launcher `json:"launchers"`
			Partial   bool             `json:"partial"`
		}
		if err := json.Unmarshal(raw, &listed); err != nil {
			t.Fatal(err)
		}
		if _, ok := byName(listed.Launchers)["dsh"]; !ok || !listed.Partial {
			t.Fatalf("cache_only=%v: got partial=%v, want dsh with partial=true: %s", cacheOnly, listed.Partial, raw)
		}
	}
}

// A read of the login shell that ends before the script runs (a slow rc file cut off by the cap, an rc file that exits)
// prints only what the rc files print on the way. That is no launcher list: an ordinary read keeps the last one instead
// of plain claude alone for a minute (#11580); with no list yet, the read is an error. Forced recovery reads are covered
// separately above and must return the error even when an older list exists.
func TestLaunchersKeepTheLastListWhenTheShellEndsBeforeListing(t *testing.T) {
	emptyLauncherCache(t)
	home := zshHome(t)
	rc := filepath.Join(home, ".zshrc")
	write := func(defs string) {
		t.Helper()
		writeFile(t, rc, defs)
	}
	n, _ := runtimeNode(t)
	ctx := context.Background()
	ending := "echo 'Welcome back'\nexit 1\n"

	for _, defs := range []string{ending, "_claude_launchers() { echo 'Starting discovery'; exit 0; }\n"} {
		write(defs)
		if ls, err := n.launchers(ctx); err == nil {
			t.Fatalf("no list yet and the shell ended before completing the list: launchers %v, want an error", ls)
		}
	}

	write("_claude_launchers() { printf '%-26s%-40s%s\\n' mycc - demo-model; }\n")
	ls, err := n.launchers(ctx)
	if err != nil || !slices.ContainsFunc(ls, func(l proto.Launcher) bool { return l.Name == "mycc" }) {
		t.Fatalf("launchers %v, error %v; want mycc", ls, err)
	}

	invalidateLauncherCache()
	write(ending)
	ls, err = n.launchers(ctx)
	if err != nil || !slices.ContainsFunc(ls, func(l proto.Launcher) bool { return l.Name == "mycc" }) {
		t.Fatalf("after a read that ended before listing: launchers %v, error %v; want the last list with mycc", ls, err)
	}
	if !n.knownLauncher(ctx, "mycc") {
		t.Error("mycc is unknown after a read that ended before listing; want it still known")
	}

	write("alias recovered='claude --model new-model'\n")
	if got := launchersFor(t, n, "").names(); !slices.Contains(got, "mycc/") || slices.Contains(got, "recovered/zshrc") {
		t.Fatalf("ordinary launcher list after fallback = %v, want cached mycc", got)
	}
	raw, err := nodeCall(t, n, "launchers.list", map[string]any{"refresh": true})
	if err != nil {
		t.Fatal(err)
	}
	var refreshed listedLaunchers
	if err := json.Unmarshal(raw, &refreshed); err != nil {
		t.Fatal(err)
	}
	if got := refreshed.names(); !slices.Contains(got, "recovered/zshrc") || slices.Contains(got, "mycc/") || strings.Contains(string(raw), `"partial"`) {
		t.Fatalf("refreshed launcher list = %v (%s), want recovered without mycc or partial", got, raw)
	}
}

// killPidFileAtCleanup kills the pid the script writes to pidFile when the test ends, even one that failed before
// reading it.
func killPidFileAtCleanup(t *testing.T, pidFile string) {
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
}
