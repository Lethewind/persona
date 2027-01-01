//go:build !windows

package noderunner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

// TestReclaimRunnerProcess is the runner of the reclaim tests, in a process of its own as `personad runner` is:
// Reclaim stops and kills runners by their process identity, never the test's own.
func TestReclaimRunnerProcess(t *testing.T) {
	dir, conv := os.Getenv("PERSONA_TEST_RECLAIM_DIR"), os.Getenv("PERSONA_TEST_RECLAIM_CONV")
	if dir == "" || conv == "" {
		return
	}
	if err := Run(context.Background(), Options{dataDir: dir, conv: conv, command: []string{os.Args[0], "-test.run=^TestRunnerChild$"}}); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func runIn(t *testing.T, dir, conv string) (runnerproto.Metadata, <-chan error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestReclaimRunnerProcess$")
	cmd.Env = append(os.Environ(), "PERSONA_RUNNER_TEST_CHILD=1", "PERSONA_TEST_RECLAIM_DIR="+dir, "PERSONA_TEST_RECLAIM_CONV="+conv)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	waited := make(chan struct{})
	go func() { done <- cmd.Wait(); close(waited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-waited:
		case <-time.After(5 * time.Second):
		}
	})
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("runner failed: %v", err)
		case <-deadline.C:
			t.Fatal("metadata timeout")
		case <-tick.C:
			_, meta, err := paths(dir, conv)
			if err != nil {
				t.Fatal(err)
			}
			if m, e := ReadMetadata(meta); e == nil {
				if m.PID != cmd.Process.Pid {
					t.Fatalf("runner pid %d, process %d", m.PID, cmd.Process.Pid)
				}
				return m, done
			}
		}
	}
}

// staleSocket leaves a socket file at path that nobody accepts on, as a process killed outright does.
func staleSocket(t *testing.T, path string) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if _, err = os.Lstat(path); err != nil {
		t.Fatal(err)
	}
}

// deadIdentity is the exact identity of a process that has ended and been reaped.
func deadIdentity(t *testing.T) (int, string) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "exec sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	id := osproc.Identify(cmd.Process.Pid)
	if id.Start == "" {
		t.Fatal("no identity")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return cmd.Process.Pid, id.Start
}

func assertGone(t *testing.T, dir, conv string) {
	t.Helper()
	root := filepath.Join(dir, "run", "runners")
	for _, name := range []string{".sock", ".json", ".events", ".sock.boot", ".gate"} {
		if _, err := os.Lstat(filepath.Join(root, conv+name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s%s left behind: %v", conv, name, err)
		}
	}
}

func TestReclaimWithNothingLeft(t *testing.T) {
	dir := runnerDir(t)
	r, err := Reclaim(context.Background(), dir, "fresh")
	if err != nil || r != ReclaimNone {
		t.Fatalf("got %q, %v", r, err)
	}
	if _, err = Reclaim(context.Background(), dir, "../escape"); err == nil {
		t.Fatal("invalid conversation id accepted")
	}
	if got, err := ReclaimAll(context.Background(), filepath.Join(dir, "absent")); err != nil || len(got) != 0 {
		t.Fatalf("absent directory: %v, %v", got, err)
	}
}

// A busy runner whose node died is never stopped by the orphan hook, and its names block every later launch for
// the conversation. Reclaim stops it through runner_v1 and frees the names for a new runner.
func TestReclaimStopsOrphanedBusyRunner(t *testing.T) {
	dir := runnerDir(t)
	m, done := runIn(t, dir, "orphan")
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("working\n")})
	if string(next(t, c).Data) != "working" {
		t.Fatal("runner did not answer")
	}
	c.Close() // the node is gone: no controller, never marked idle
	if err := Run(context.Background(), Options{dataDir: dir, conv: "orphan", command: []string{os.Args[0]}}); err == nil {
		t.Fatal("a second runner started beside the orphan")
	}
	r, err := Reclaim(context.Background(), dir, "orphan")
	if err != nil || r != ReclaimStopped {
		t.Fatalf("got %q, %v", r, err)
	}
	waitExit(t, done)
	if (osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) {
		t.Fatal("runner still running")
	}
	if m.ChildPID > 1 && (osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID) {
		t.Fatal("orphaned CLI still running")
	}
	assertGone(t, dir, "orphan")
	m2, done2 := runIn(t, dir, "orphan")
	c2 := dial(t, m2, 0)
	send(t, c2, runnerproto.Request{Type: "input", Data: []byte("quit\n")})
	c2.Close()
	waitExit(t, done2)
}

// A runner killed outright leaves its socket, metadata and spill directory with no owner; a node that died during a
// launch leaves its bootstrap rendezvous and gate socket. Each one alone makes the next launch fail.
func TestReclaimRemovesNamesWithoutOwner(t *testing.T) {
	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	socket := filepath.Join(root, "stale.sock")
	pid, start := deadIdentity(t)
	meta, _ := json.Marshal(runnerproto.Metadata{Conv: "stale", PID: pid, StartTime: start, RunnerProtocol: runnerproto.Protocol, Socket: socket})
	if err := os.WriteFile(filepath.Join(root, "stale.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "stale.events"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "stale.events", "000001.jsonl"), []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, socket)
	staleSocket(t, socket+".boot")
	staleSocket(t, filepath.Join(root, "stale.gate"))
	if err := Run(context.Background(), Options{dataDir: dir, conv: "stale", command: []string{os.Args[0]}}); err == nil {
		t.Fatal("runner started over stale names")
	}
	r, err := Reclaim(context.Background(), dir, "stale")
	if err != nil || r != ReclaimStale {
		t.Fatalf("got %q, %v", r, err)
	}
	assertGone(t, dir, "stale")
	m, done := runIn(t, dir, "stale")
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("quit\n")})
	c.Close()
	waitExit(t, done)
}

// A listener answering on the conversation's socket without metadata is a launch in progress: nothing is removed.
func TestReclaimLeavesLaunchInProgress(t *testing.T) {
	dir := runnerDir(t)
	socket := filepath.Join(dir, "run", "runners", "busy.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	r, err := Reclaim(context.Background(), dir, "busy")
	if !errors.Is(err, ErrEndpointInUse) || r != ReclaimStale {
		t.Fatalf("got %q, %v", r, err)
	}
	if _, err = os.Lstat(socket); err != nil {
		t.Fatalf("live socket removed: %v", err)
	}
	boot := filepath.Join(dir, "run", "runners", "boot.sock.boot")
	bl, err := net.Listen("unix", boot)
	if err != nil {
		t.Fatal(err)
	}
	defer bl.Close()
	if _, err = Reclaim(context.Background(), dir, "boot"); !errors.Is(err, ErrEndpointInUse) {
		t.Fatalf("live bootstrap: %v", err)
	}
	if _, err = os.Lstat(boot); err != nil {
		t.Fatalf("live bootstrap removed: %v", err)
	}
}

// Metadata naming a live process that does not answer runner_v1 (a wedged runner) is stopped by its exact identity.
func TestReclaimKillsUnresponsiveRunner(t *testing.T) {
	old := reclaimStopWait
	reclaimStopWait = 100 * time.Millisecond
	t.Cleanup(func() { reclaimStopWait = old })
	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	cmd := exec.Command("sh", "-c", "exec sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
	id := osproc.Identify(cmd.Process.Pid)
	socket := filepath.Join(root, "wedged.sock")
	meta, _ := json.Marshal(runnerproto.Metadata{Conv: "wedged", PID: cmd.Process.Pid, StartTime: id.Start, RunnerProtocol: runnerproto.Protocol, Socket: socket})
	if err := os.WriteFile(filepath.Join(root, "wedged.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, socket)
	r, err := Reclaim(context.Background(), dir, "wedged")
	if err != nil || r != ReclaimStopped {
		t.Fatalf("got %q, %v", r, err)
	}
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("wedged runner not killed")
	}
	assertGone(t, dir, "wedged")
}

// Metadata whose pid was reused by an unrelated process never gets that process killed.
func TestReclaimNeverKillsReusedPID(t *testing.T) {
	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	cmd := exec.Command("sh", "-c", "exec sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	socket := filepath.Join(root, "reused.sock")
	meta, _ := json.Marshal(runnerproto.Metadata{Conv: "reused", PID: cmd.Process.Pid, StartTime: "1", ChildPID: cmd.Process.Pid, ChildStartTime: "1", RunnerProtocol: runnerproto.Protocol, Socket: socket})
	if err := os.WriteFile(filepath.Join(root, "reused.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Reclaim(context.Background(), dir, "reused")
	if err != nil || r != ReclaimStale {
		t.Fatalf("got %q, %v", r, err)
	}
	if !osproc.Identify(cmd.Process.Pid).StillIs(cmd.Process.Pid) {
		t.Fatal("unrelated process with a reused pid was killed")
	}
	assertGone(t, dir, "reused")
}

func TestReclaimAllSweepsEveryConversation(t *testing.T) {
	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	m, done := runIn(t, dir, "live")
	staleSocket(t, filepath.Join(root, "gone.sock.boot"))
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ReclaimAll(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["live"] != ReclaimStopped || got["gone"] != ReclaimStale {
		t.Fatalf("swept %v", got)
	}
	waitExit(t, done)
	if (osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) {
		t.Fatal("runner still running")
	}
	assertGone(t, dir, "live")
	assertGone(t, dir, "gone")
	if _, err = os.Stat(filepath.Join(root, "notes.txt")); err != nil {
		t.Fatal("unrelated file removed")
	}
}

// Once a live runner's bounded journal has evicted segment 0, Reclaim must still attach
// without replaying history and stop the runner cleanly through runner_v1 instead of
// stalling for reclaimStopWait and resorting to SIGKILL.
func TestReclaimGracefullyStopsRunnerAfterJournalEviction(t *testing.T) {
	old := reclaimStopWait
	reclaimStopWait = 2 * time.Second
	t.Cleanup(func() { reclaimStopWait = old })

	dir := runnerDir(t)
	m, done := runIn(t, dir, "evicted")
	marker := filepath.Join(dir, "evicted.marker")
	c := dial(t, m, 0)
	// Deliver one small sentinel line followed by 55 x 1 MiB lines (~73 MiB as base64 JSONL,
	// exceeding MaxLogBytes = 64 MiB) and a burst marker, then close c right after the sentinel
	// so the host journals locally without streaming 73 MiB back over the test socket.
	var payload strings.Builder
	payload.WriteString("started\n")
	for range 55 {
		payload.WriteString("large:1048576\n")
	}
	payload.WriteString("burst:1:")
	payload.WriteString(marker)
	payload.WriteByte('\n')
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte(payload.String())})
	if ev := next(t, c); ev.Type != runnerproto.EventOutput || string(ev.Data) != "started" {
		t.Fatalf("sentinel event: type=%q data=%q", ev.Type, string(ev.Data))
	}
	_ = c.Close()

	// Wait for the child to finish writing all lines and for the host journal to evict segment 0.
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		if _, err := os.Stat(marker); err == nil {
			c0, err := Dial(context.Background(), m, 0)
			if err == nil {
				_ = c0.Close()
			} else if strings.Contains(err.Error(), ErrReplayGap.Error()) {
				break
			}
		}
		select {
		case runErr := <-done:
			t.Fatalf("runner exited before eviction completed: %v", runErr)
		case <-deadline.C:
			t.Fatal("timed out waiting for journal eviction")
		case <-tick.C:
		}
	}

	r, err := Reclaim(context.Background(), dir, "evicted")
	if err != nil || r != ReclaimStopped {
		t.Fatalf("got %q, %v", r, err)
	}

	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("runner did not exit")
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) && exitErr.ExitCode() == -1 {
		t.Fatalf("runner was force-killed after journal eviction instead of stopping through runner_v1: %v", runErr)
	}
	assertGone(t, dir, "evicted")
}

// A pre-upgrade runner ignores NoReplay and refuses LastSeq 0 once segment 0 is evicted.
// Reclaim must fall back to a retained cursor from the events directory so the runner still
// stops gracefully through runner_v1.
func TestReclaimStopsPreUpgradeEvictedRunner(t *testing.T) {
	old := reclaimStopWait
	reclaimStopWait = 500 * time.Millisecond
	t.Cleanup(func() { reclaimStopWait = old })

	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	conv := "legacy-evicted"
	socket := filepath.Join(root, conv+".sock")
	eventsDir := filepath.Join(root, conv+".events")
	if err := os.Mkdir(eventsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seg := filepath.Join(eventsDir, "00000000000000000100.jsonl")
	segData := `{"type":"output","seq":100,"stream":"stdout","data":"b2s="}` + "\n" +
		`{"type":"output","seq":101,"stream":"stdout","data":"b2s="}` + "\n"
	if err := os.WriteFile(seg, []byte(segData), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", "-c", "read _ || true")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() {
		waited <- cmd.Wait()
		close(waited) // the test takes the one result: without this the cleanup below waits out its whole timeout
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		select {
		case <-waited:
		case <-time.After(5 * time.Second):
		}
	})

	id := osproc.Identify(cmd.Process.Pid)
	meta, err := json.Marshal(runnerproto.Metadata{
		Conv:           conv,
		PID:            cmd.Process.Pid,
		StartTime:      id.Start,
		RunnerProtocol: runnerproto.Protocol,
		Socket:         socket,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, conv+".json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var stopOnce sync.Once
	stopFake := func() {
		stopOnce.Do(func() {
			_ = ln.Close()
			_ = stdin.Close()
		})
	}
	t.Cleanup(stopFake)

	var gotTerm atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(conn net.Conn) {
				defer wg.Done()
				defer conn.Close()
				dec := json.NewDecoder(conn)
				var hello struct {
					Conv      string `json:"conv"`
					PID       int    `json:"pid"`
					StartTime string `json:"start_time"`
					Protocol  string `json:"protocol"`
					LastSeq   uint64 `json:"last_seq"`
				}
				if err := dec.Decode(&hello); err != nil {
					return
				}
				// Emulate a pre-upgrade host: ignore no_replay and require LastSeq >= 99 && <= 101.
				if hello.LastSeq < 99 || hello.LastSeq > 101 {
					_ = json.NewEncoder(conn).Encode(runnerproto.Event{Type: runnerproto.EventError, Message: ErrReplayGap.Error()})
					return
				}
				if err := json.NewEncoder(conn).Encode(runnerproto.Event{Type: runnerproto.EventReady, Seq: 101}); err != nil {
					return
				}
				sc := bufio.NewScanner(io.MultiReader(dec.Buffered(), conn))
				for sc.Scan() {
					line := sc.Bytes()
					if len(line) == 0 {
						continue
					}
					var req runnerproto.Request
					if json.Unmarshal(line, &req) != nil {
						continue
					}
					switch req.Type {
					case runnerproto.RequestSignal:
						if req.Signal == "term" {
							gotTerm.Store(true)
							stopFake()
						}
					case runnerproto.RequestHeartbeat:
						_ = json.NewEncoder(conn).Encode(runnerproto.Event{Type: runnerproto.EventHeartbeat})
					}
				}
			}(c)
		}
	}()
	t.Cleanup(func() {
		stopFake()
		wg.Wait()
	})

	r, err := Reclaim(context.Background(), dir, conv)
	if err != nil || r != ReclaimStopped {
		t.Fatalf("got %q, %v", r, err)
	}
	if !gotTerm.Load() {
		t.Fatal("pre-upgrade runner with evicted journal never received RequestSignal term")
	}
	select {
	case runErr := <-waited:
		if runErr != nil {
			t.Fatalf("expected graceful exit, got %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("process did not exit")
	}
	assertGone(t, dir, conv)
}
