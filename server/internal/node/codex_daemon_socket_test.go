//go:build !node_shard || node_codex

package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// codexDaemonHome is a Codex home whose 0.163 control alias points where Codex puts the daemon's socket (nothing is
// there: the test never makes it).
func codexDaemonHome(t *testing.T, home string) {
	t.Helper()
	ctl := filepath.Join(home, ".codex", "app-server-control")
	if err := os.MkdirAll(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	parent, _ := filepath.EvalSymlinks(ctl)
	tmp, _ := filepath.EvalSymlinks("/tmp")
	sum := sha256.Sum256([]byte(filepath.Join(parent, "app-server-control.sock")))
	target := filepath.Join(tmp, "codex-daemon-"+strconv.Itoa(os.Geteuid()), hex.EncodeToString(sum[:]))
	if err := os.Symlink(target, filepath.Join(ctl, "app-server-control.sock")); err != nil {
		t.Fatal(err)
	}
	daemon := filepath.Join(home, ".codex", "app-server-daemon")
	if err := os.MkdirAll(daemon, 0o700); err != nil {
		t.Fatal(err)
	}
}

// A daemon that runs while its control socket is gone takes no new Codex: the start and the check say so and name
// the fix, instead of a minute's wait and the tail of the daemon's old log (2026-11-14). A stopped daemon (codex
// starts a new one), no daemon at all and a managed launcher (its own process) are left alone.
func TestCodexDaemonSocketGone(t *testing.T) {
	n, home := testNode(t)
	n.codexDaemonRestart = func(context.Context, string) error { return errors.New("fixture restart unavailable") }
	codex := filepath.Join(home, ".codex")
	if err := codexDaemonSocketGone(codex); err != nil {
		t.Fatalf("no daemon: %v", err)
	}
	codexDaemonHome(t, home)
	writeFile(t, filepath.Join(codex, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d,"processStartTime":"x"}`, os.Getpid()))
	err := codexDaemonSocketGone(codex)
	if err == nil || refusalCode(err) != "codex_daemon_socket_gone" || !strings.Contains(err.Error(), "codex app-server daemon restart") {
		t.Fatalf("running daemon without its socket: %v", err)
	}
	if c := n.launcherCheck(context.Background(), "codex"); c.OK || c.Agent != "codex" || !strings.Contains(c.Error, "codex app-server daemon restart") {
		t.Fatalf("check %+v", c)
	}
	if _, err := n.startCodex(context.Background(), nil, home, "codex", []string{"codex"}, modelExecution{}, "hi", "", "", ""); refusalCode(err) != "codex_daemon_socket_gone" {
		t.Fatalf("start: %v", err)
	}
	if n.codexOnSharedDaemon([]string{"codex", "-c", `model="x"`}) || n.codexOnSharedDaemon([]string{"codex", "--remote", "ws://127.0.0.1:1"}) {
		t.Fatal("a Codex in its own process or on its own app-server is not on the shared daemon")
	}
	n.bin = "/opt/persona/personad"
	if n.codexOnSharedDaemon([]string{n.bin, "launch", "gw"}) {
		t.Fatal("a managed launcher runs in its own process")
	}

	if err := os.WriteFile(filepath.Join(codex, "app-server-daemon", "daemon.pid"), []byte(`{"pid":2147483600}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := codexDaemonSocketGone(codex); err != nil {
		t.Fatalf("stopped daemon: %v", err)
	}
}

func danglingCodexNode(t *testing.T) (*Node, string) {
	t.Helper()
	t.Setenv("CODEX_HOME", "")
	n := remoteTestNode(t)
	codexDaemonHome(t, n.home)
	home := realPath(n.codexHome())
	writeFile(t, filepath.Join(home, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d}`, os.Getpid()))
	return n, home
}

func TestCodexDaemonIdleHealingAndReconnect(t *testing.T) {
	n, home := danglingCodexNode(t)
	f, old := connectRemoteFixture(t, n, home, "daemon", remoteRaw)
	n.configureCodex(proto.CodexConfig{Servers: []proto.CodexServer{old.spec}})
	n.codices.checked = func() ([]codexProcess, bool) { return nil, false }
	calls, scans := 0, 0
	n.codices.scan = func() []codexProcess { scans++; return nil }
	n.codexDaemonRestart = func(ctx context.Context, got string) error {
		calls++
		if got != home {
			t.Fatalf("restart home = %q", got)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 10*time.Second {
			t.Fatal("unbounded restart")
		}
		// Removing the daemon record models a successful restart; a subsequent CLI can start its replacement.
		return os.Remove(filepath.Join(home, "app-server-daemon", "daemon.pid"))
	}
	if err := n.healCodexDaemonSocket(context.Background(), home); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || scans != 0 {
		t.Fatalf("restarts=%d discoveries=%d", calls, scans)
	}
	select {
	case <-old.done:
	default:
		t.Fatal("stale remote was retained")
	}
	select {
	case <-n.codices.reconnect:
	default:
		t.Fatal("connection loop was not woken")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.configured()
	done := make(chan struct{})
	go func() { defer close(done); n.runCodex(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "healed daemon reconnected", func() bool {
		n.codices.mu.Lock()
		c := n.codices.remotes[old.spec.ID]
		n.codices.mu.Unlock()
		if c == nil || c == old {
			return false
		}
		c.mu.Lock()
		ready := c.ready
		c.mu.Unlock()
		return ready
	})
	n.codices.mu.Lock()
	replacement := n.codices.remotes[old.spec.ID]
	n.codices.mu.Unlock()
	t.Cleanup(func() { replacement.close(); replacement.refreshWG.Wait() })
	f.mu.Lock()
	accepted := f.accepted
	f.mu.Unlock()
	if accepted < 2 {
		t.Fatalf("accepted %d connections", accepted)
	}
}

func TestCodexDaemonHealingRefusesActiveTurns(t *testing.T) {
	for _, kind := range []string{"quiet unverified rollout", "turn id", "working", "starting", "pending ask", "blocked hook", "working hook", "quiet live hook", "closed hook", "subagent", "live rollout", "unindexed rollout", "rollout metadata", "closed rollout", "other home"} {
		t.Run(kind, func(t *testing.T) {
			n, home := danglingCodexNode(t)
			activeHome := home
			if kind == "other home" {
				activeHome = t.TempDir()
			}
			id := n.registerCodex(activeHome, remoteRaw, "")
			calls := 0
			n.codexDaemonRestart = func(context.Context, string) error { calls++; return errors.New("fixture failure") }
			switch kind {
			case "quiet unverified rollout":
				n.codices.checked = func() ([]codexProcess, bool) { return nil, false }
				at := time.Now().Add(-2 * codexFreshWorking)
				writeRollout(t, n.home, remoteRaw, n.home, at, at, activeRolloutEvent(at, "task_started"))
			case "pending ask":
				n.codices.remotes["active"] = &codexRemote{spec: proto.CodexServer{Home: home}, asks: map[string]*remoteAsk{"ask": {}}}
			case "turn id", "working", "starting", "other home":
				thread := remoteThread{id: remoteRaw}
				if kind == "working" {
					thread.status = proto.StatusWorking
				} else if kind == "starting" {
					thread.startingPersonaTurn = true
				} else {
					thread.turn = "turn-1"
				}
				n.codices.remotes["active"] = &codexRemote{spec: proto.CodexServer{Home: activeHome}, threads: map[string]remoteThread{remoteRaw: thread}}
			case "blocked hook", "working hook", "quiet live hook", "closed hook", "subagent":
				status := proto.StatusWorking
				if kind == "blocked hook" {
					status = proto.StatusBlocked
				}
				if kind == "subagent" {
					status = ""
				}
				if kind == "closed hook" {
					status = proto.StatusDone
				}
				n.codexHooks = map[string]codexHookState{id: {codexHookReport: codexHookReport{Home: activeHome, At: time.Now(), Event: codexHookSubagentStart}, status: status, subagent: kind == "subagent"}}
				if kind == "quiet live hook" {
					hook := n.codexHooks[id]
					hook.At, hook.ParentPID = time.Now().Add(-20*time.Minute), os.Getpid()
					n.codexHooks[id] = hook
					n.pruneCodexHooks(time.Now())
				}
			case "live rollout", "unindexed rollout", "rollout metadata", "closed rollout":
				at := time.Now().UTC()
				events := activeRolloutEvent(at, "task_started")
				if kind == "closed rollout" {
					events += "\n" + activeRolloutEvent(at, "task_complete")
				}
				writeRollout(t, n.home, remoteRaw, n.home, at, at, events)
				if kind == "rollout metadata" {
					path := rolloutPath(home, remoteRaw)
					st, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					n.metas[path] = quickMeta{size: st.Size(), mtime: st.ModTime(), readAt: time.Now(), turnOpen: true}
					n.codexDesktopTurn(path)
					codexTurnMarks.Store(path, codexTurnMark{size: st.Size(), mtime: st.ModTime(), status: proto.StatusDone})
					t.Cleanup(func() { codexTurnMarks.Delete(path) })
				}
				if kind == "live rollout" || kind == "rollout metadata" {
					n.codices.liveRollouts = map[string]string{id: codexHolderCLI}
				} else {
					delete(n.codices.threads, id)
				}
			}
			if err := n.healCodexDaemonSocket(context.Background(), home); refusalCode(err) != "codex_daemon_socket_gone" {
				t.Fatalf("refusal = %v", err)
			}
			want := 0
			if kind == "other home" || kind == "closed hook" || kind == "closed rollout" {
				want = 1
			}
			if calls != want {
				t.Fatalf("restart calls = %d, want %d", calls, want)
			}
		})
	}
}

func TestCodexDaemonHealingRateLimitAndFailure(t *testing.T) {
	n, home := danglingCodexNode(t)
	calls := 0
	n.codexDaemonRestart = func(context.Context, string) error { calls++; return errors.New("fixture restart failed") }
	for range 3 {
		if err := n.healCodexDaemonSocket(context.Background(), home); refusalCode(err) != "codex_daemon_socket_gone" {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("restart loop: %d attempts", calls)
	}
	alias := filepath.Join(t.TempDir(), "codex-home")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	if err := n.healCodexDaemonSocket(context.Background(), alias); refusalCode(err) != "codex_daemon_socket_gone" || calls != 1 {
		t.Fatalf("home alias bypassed rate limit: %v calls=%d", err, calls)
	}
	n.codices.mu.Lock()
	n.codices.daemonRestarts[home] = time.Now().Add(-codexDaemonRestartInterval - time.Second)
	n.codices.mu.Unlock()
	n.discoverCodex()
	if calls != 2 {
		t.Fatalf("periodic idle recovery attempts = %d", calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := n.healCodexDaemonSocket(ctx, home); refusalCode(err) != "codex_daemon_socket_gone" || calls != 2 {
		t.Fatalf("canceled restart: %v calls=%d", err, calls)
	}
}

func TestCodexDaemonHealingConcurrentAttempts(t *testing.T) {
	n, home := danglingCodexNode(t)
	var calls atomic.Int32
	n.codexDaemonRestart = func(context.Context, string) error { calls.Add(1); return errors.New("fixture unavailable") }
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := n.healCodexDaemonSocket(context.Background(), home); refusalCode(err) != "codex_daemon_socket_gone" {
				t.Errorf("refusal: %v", err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("concurrent restart attempts = %d", calls.Load())
	}
	other := t.TempDir()
	codexDaemonHome(t, other)
	other = filepath.Join(other, ".codex")
	writeFile(t, filepath.Join(other, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d}`, os.Getpid()))
	if err := n.healCodexDaemonSocket(context.Background(), other); refusalCode(err) != "codex_daemon_socket_gone" || calls.Load() != 2 {
		t.Fatalf("another home's rate limit: %v attempts=%d", err, calls.Load())
	}
}

func TestCodexDaemonSocketGoneStandalone(t *testing.T) {
	for _, tc := range []struct {
		name, primary, standalone string
		wantHint                  bool
	}{
		{name: "standalone only", standalone: fmt.Sprintf(`{"pid":%d,"processStartTime":"x"}`, os.Getpid()), wantHint: true},
		{name: "invalid primary", primary: "{", standalone: fmt.Sprintf(`{"pid":%d}`, os.Getpid()), wantHint: true},
		{name: "dead standalone", standalone: `{"pid":2147483600}`},
		{name: "invalid standalone", standalone: `{"pid":4294967296}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			codexDaemonHome(t, home)
			codex := filepath.Join(home, ".codex")
			state := filepath.Join(codex, "app-server-daemon")
			if tc.primary != "" {
				writeFile(t, filepath.Join(state, "daemon.pid"), tc.primary)
			}
			writeFile(t, filepath.Join(state, "app-server.pid"), tc.standalone)
			if err := codexDaemonSocketGone(codex); (err != nil) != tc.wantHint || (err != nil && refusalCode(err) != "codex_daemon_socket_gone") {
				t.Fatalf("restart hint = %v, want hint %t", err, tc.wantHint)
			}
		})
	}
}
