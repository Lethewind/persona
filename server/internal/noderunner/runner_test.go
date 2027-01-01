package noderunner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

func TestRunnerChild(t *testing.T) {
	if os.Getenv("PERSONA_RUNNER_TEST_CHILD") != "1" {
		return
	}
	if codeStr := os.Getenv("PERSONA_RUNNER_TEST_EXIT"); codeStr != "" {
		code, err := strconv.Atoi(codeStr)
		if err != nil {
			os.Exit(8)
		}
		fmt.Fprintln(os.Stdout, "exiting")
		os.Exit(code)
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		s := sc.Text()
		if strings.HasPrefix(s, "burst:") {
			parts := strings.SplitN(s, ":", 3)
			if len(parts) != 3 {
				os.Exit(4)
			}
			count, err := strconv.Atoi(parts[1])
			if err != nil {
				os.Exit(5)
			}
			for i := 0; i < count; i++ {
				fmt.Fprintf(os.Stdout, "offline-%d\n", i)
			}
			if os.WriteFile(parts[2], []byte("ready"), 0600) != nil {
				os.Exit(6)
			}
			continue
		}
		if strings.HasPrefix(s, "large:") {
			count, err := strconv.Atoi(strings.TrimPrefix(s, "large:"))
			if err != nil || count < 0 || count > 16<<20 {
				os.Exit(7)
			}
			fmt.Fprintln(os.Stdout, strings.Repeat("x", count))
			continue
		}
		if s == "quit" {
			os.Exit(0)
		}
		if strings.HasPrefix(s, "err:") {
			fmt.Fprintln(os.Stderr, s)
		} else {
			fmt.Fprintln(os.Stdout, s)
		}
	}
	os.Exit(0)
}

// runnerDir is a data directory of its own with a path short enough for a unix socket, and an empty runners directory.
func runnerDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "nr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err = os.MkdirAll(filepath.Join(dir, "run", "runners"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func startHost(t *testing.T, orphan time.Duration) (runnerproto.Metadata, <-chan error, context.CancelFunc) {
	t.Helper()
	return startHostCommand(t, orphan, []string{os.Args[0], "-test.run=^TestRunnerChild$"})
}

// startHostCommand is startHost with command as the hosted child.
func startHostCommand(t *testing.T, orphan time.Duration, command []string) (runnerproto.Metadata, <-chan error, context.CancelFunc) {
	t.Helper()
	return startHostOptions(t, Options{command: command, orphanTimeout: orphan})
}

// startHostOptions runs a host with o in a directory of its own, as conversation "test".
func startHostOptions(t *testing.T, o Options) (runnerproto.Metadata, <-chan error, context.CancelFunc) {
	t.Helper()
	dir, err := os.MkdirTemp("", "nr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if o.environment == nil {
		o.environment = os.Environ()
	}
	// Mark the child through its own environment, not the process's: tests that start a host can run in parallel.
	o.environment = append(slices.Clip(o.environment), "PERSONA_RUNNER_TEST_CHILD=1")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		o.dataDir, o.conv = dir, "test"
		done <- Run(ctx, o)
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("host failed: %v", err)
		case <-deadline.C:
			t.Fatal("metadata timeout")
		case <-tick.C:
			m, e := ReadMetadata(filepath.Join(dir, "run", "runners", "test.json"))
			if e == nil {
				return m, done, cancel
			}
		}
	}
}
func dial(t *testing.T, m runnerproto.Metadata, last uint64) *Client {
	t.Helper()
	c, e := Dial(context.Background(), m, last)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
func next(t *testing.T, c *Client) runnerproto.Event {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	e, err := c.Next()
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func send(t *testing.T, c *Client, r runnerproto.Request) {
	t.Helper()
	if err := c.Send(r); err != nil {
		t.Fatal(err)
	}
}
func waitExit(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("runner did not exit")
	}
}
func TestStdioReconnectAndCleanup(t *testing.T) {
	m, done, _ := startHost(t, 0)
	c := dial(t, m, 0)
	for i := 1; i <= 3; i++ {
		send(t, c, runnerproto.Request{Type: "input", Data: []byte(fmt.Sprintf("line%d\n", i))})
		e := next(t, c)
		if e.Seq != uint64(i) || string(e.Data) != fmt.Sprintf("line%d", i) {
			t.Fatalf("output: %+v", e)
		}
	}
	c.Close()
	// A new controller may replay from an older applied cursor; output is ordered
	// even when concurrent input arrives during the replay-to-live transition.
	c = dial(t, m, 1)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("err:four\nfive\n")})
	for i := 2; i <= 5; i++ {
		e := next(t, c)
		if e.Type != "output" || e.Seq != uint64(i) {
			t.Fatalf("replay gap/duplicate: %+v want %d", e, i)
		}
	}
	send(t, c, runnerproto.Request{Type: "heartbeat"})
	if e := next(t, c); e.Type != "heartbeat" {
		t.Fatal(e)
	}
	send(t, c, runnerproto.Request{Type: "idle", Idle: true})
	send(t, c, runnerproto.Request{Type: "exit_idle"})
	waitExit(t, done)
	for _, path := range []string{m.Socket, strings.TrimSuffix(m.Socket, ".sock") + ".json", strings.TrimSuffix(m.Socket, ".sock") + ".events"} {
		if _, e := os.Stat(path); !os.IsNotExist(e) {
			t.Fatalf("not cleaned: %s %v", path, e)
		}
	}
}
func TestIdentityAndProtocolRejected(t *testing.T) {
	m, done, cancel := startHost(t, 0)
	for _, change := range []func(*runnerproto.Metadata){func(m *runnerproto.Metadata) { m.PID++ }, func(m *runnerproto.Metadata) { m.StartTime += "wrong" }, func(m *runnerproto.Metadata) { m.RunnerProtocol = "runner_v2" }, func(m *runnerproto.Metadata) { m.Conv = "other" }} {
		bad := m
		change(&bad)
		if c, e := Dial(context.Background(), bad, 0); e == nil {
			c.Close()
			t.Fatal("accepted mismatched identity")
		}
	}
	if c, e := Dial(context.Background(), m, 1); e == nil {
		c.Close()
		t.Fatal("accepted future cursor")
	}
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "exit_idle"})
	if e := next(t, c); e.Type != "error" {
		t.Fatal("busy child stopped", e)
	}
	cancel()
	waitExit(t, done)
}
func TestOrphanOnlyStopsIdle(t *testing.T) {
	m, done, _ := startHost(t, 40*time.Millisecond)
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "idle", Idle: true})
	send(t, c, runnerproto.Request{Type: "heartbeat"})
	next(t, c)
	c.Close()
	waitExit(t, done)
}
func TestMetadataPermissionsAndDuplicate(t *testing.T) {
	m, done, cancel := startHost(t, 0)
	for _, p := range []string{m.Socket, strings.TrimSuffix(m.Socket, ".sock") + ".json"} {
		s, e := os.Stat(p)
		if e != nil {
			t.Fatal(e)
		}
		if runtime.GOOS != "windows" && s.Mode().Perm()&0077 != 0 {
			t.Fatalf("unsafe mode %v", s.Mode())
		}
	}
	err := Run(context.Background(), Options{dataDir: filepath.Dir(filepath.Dir(filepath.Dir(m.Socket))), conv: m.Conv, command: []string{os.Args[0]}})
	if err == nil {
		t.Fatal("duplicate runner accepted")
	}
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("alive\n")})
	if string(next(t, c).Data) != "alive" {
		t.Fatal("duplicate damaged existing runner")
	}
	cancel()
	waitExit(t, done)
}
func TestJournalBounded64MiBAndReplay(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "events")
	j, e := newJournal(dir, MaxLogBytes)
	if e != nil {
		t.Fatal(e)
	}
	b := bytes.Repeat([]byte("x"), 128<<10)
	// Exercise the actual production retention budget, including JSON expansion.
	for i := 0; i < 420; i++ {
		if e = j.append("stdout", b); e != nil {
			t.Fatal(e)
		}
	}
	var size int64
	files, e := os.ReadDir(dir)
	if e != nil {
		t.Fatal(e)
	}
	for _, f := range files {
		s, e := f.Info()
		if e != nil {
			t.Fatal(e)
		}
		size += s.Size()
	}
	if size > MaxLogBytes || size < 60<<20 {
		t.Fatalf("disk bound %d", size)
	}
	if _, _, _, e = j.read(0); !errors.Is(e, ErrReplayGap) {
		t.Fatalf("eviction must report gap: %v", e)
	}
	cursor := j.segments[0].first - 1
	for cursor < j.seq {
		events, _, _, e := j.read(cursor)
		if e != nil {
			t.Fatal(e)
		}
		if len(events) == 0 {
			t.Fatal("replay stalled")
		}
		batchBytes := 0
		for _, event := range events {
			batchBytes += len(event.Data)
		}
		if batchBytes > (1<<20)+(128<<10) {
			t.Fatalf("unbounded replay batch: %d", batchBytes)
		}
		for _, event := range events {
			if event.Seq != cursor+1 {
				t.Fatal("replay discontinuity")
			}
			cursor = event.Seq
		}
	}
	if len(j.ring) > 256 {
		t.Fatal("unbounded memory ring")
	}
}
func TestDiagnosticsBounded(t *testing.T) {
	w, e := openDiagnostics(t.TempDir(), "test")
	if e != nil {
		t.Fatal(e)
	}
	defer w.Close()
	for i := 0; i < 4; i++ {
		if _, e = w.Write(bytes.Repeat([]byte("a"), 3<<20)); e != nil {
			t.Fatal(e)
		}
	}
	for _, p := range []string{w.path, w.path + ".1"} {
		s, e := os.Stat(p)
		if e != nil || s.Size() > diagnosticLimit {
			t.Fatalf("log bound: %v", e)
		}
	}
}
func TestMalformedHandshake(t *testing.T) {
	m, done, cancel := startHost(t, 0)
	c, e := net.Dial("unix", m.Socket)
	if e != nil {
		t.Fatal(e)
	}
	_ = json.NewEncoder(c).Encode(runnerproto.Request{Type: "input"})
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	var event struct {
		Type  string `json:"type"`
		Error string `json:"error"`
	}
	if e = json.NewDecoder(c).Decode(&event); e != nil || event.Type != "error" || event.Error != "runner identity or protocol mismatch" {
		t.Fatalf("legacy handshake rejection: %+v, %v", event, e)
	}
	c.Close()
	cancel()
	waitExit(t, done)
}
func TestPathsRejectUnsafeIDs(t *testing.T) {
	for _, id := range []string{"../x", "", "a/b", "a.b"} {
		if _, _, e := paths(t.TempDir(), id); e == nil {
			t.Fatal("unsafe id", id)
		}
	}
}

func TestNaturalExitAndFinalOutput(t *testing.T) {
	m, done, _ := startHost(t, 0)
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("last\nquit\n")})
	if e := next(t, c); e.Seq != 1 || string(e.Data) != "last" {
		t.Fatal(e)
	}
	if e := next(t, c); e.Type != "exit" {
		t.Fatal(e)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("natural exit timeout")
	}
}

func TestJournalDiskFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "events")
	j, e := newJournal(dir, 1024)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(dir); e != nil {
		t.Fatal(e)
	}
	if e = j.append("stdout", []byte("must not be acknowledged")); e == nil {
		t.Fatal("ignored disk failure")
	}
	if j.seq != 0 {
		t.Fatal("acknowledged unrecorded output")
	}
}

func TestUnreadOutputWhileDisconnected(t *testing.T) {
	m, done, cancel := startHost(t, 0)
	c := dial(t, m, 0)
	marker := m.Socket + ".ready"
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("burst:300:" + marker + "\n")})
	c.Close()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ready := false
	for !ready {
		select {
		case <-tick.C:
			_, e := os.Stat(marker)
			ready = e == nil
		case <-deadline.C:
			t.Fatal("disconnected child output timeout")
		}
	}
	c = dial(t, m, 0)
	for i := 0; i < 300; i++ {
		e := next(t, c)
		if e.Seq != uint64(i+1) || string(e.Data) != fmt.Sprintf("offline-%d", i) {
			t.Fatalf("unread replay: %+v at %d", e, i)
		}
	}
	send(t, c, runnerproto.Request{Type: "heartbeat"})
	if e := next(t, c); e.Type != "heartbeat" {
		t.Fatal("duplicate output", e)
	}
	cancel()
	waitExit(t, done)
}

func TestOrphanBusySurvives(t *testing.T) {
	m, done, cancel := startHost(t, 30*time.Millisecond)
	c := dial(t, m, 0)
	c.Close()
	timer := time.NewTimer(80 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
		t.Fatal("orphan hook killed busy child")
	case <-timer.C:
	}
	c = dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "heartbeat"})
	if e := next(t, c); e.Type != "heartbeat" {
		t.Fatal(e)
	}
	cancel()
	waitExit(t, done)
}

func TestCommandHostProcess(t *testing.T) {
	if os.Getenv("PERSONA_TEST_RUNNER_COMMAND") == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := Command(ctx, []string{"--data-dir", os.Getenv("PERSONA_TEST_RUNNER_DIR"), "--log-dir", os.Getenv("PERSONA_TEST_RUNNER_DIR"), "--conv", "command", "--", os.Args[0], "-test.run=^TestRunnerChild$"}, "test-version")
	if err == nil {
		os.Exit(7)
	}
	os.Exit(0)
}

func TestCommandLogsSeparateFromNode(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommandHostProcess$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_RUNNER_COMMAND=1", "PERSONA_TEST_RUNNER_DIR="+dir)
	// The child helper uses this separate switch, while the command-host switch
	// is intentionally ignored by TestRunnerChild's exact test selection.
	cmd.Env = append(cmd.Env, "PERSONA_RUNNER_TEST_CHILD=1")
	var nodeStderr bytes.Buffer
	cmd.Stderr = &nodeStderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() { _ = cmd.Process.Kill() }()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	var m runnerproto.Metadata
	ready := false
	for !ready {
		select {
		case <-tick.C:
			m, err = ReadMetadata(filepath.Join(dir, "run", "runners", "command.json"))
			ready = err == nil
		case err := <-done:
			t.Fatalf("command startup: %v %s", err, nodeStderr.String())
		case <-deadline.C:
			t.Fatal("command metadata timeout")
		}
	}
	if m.PID != cmd.Process.Pid || m.BinaryVersion != "test-version" {
		t.Fatal("wrong process metadata", m)
	}
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("roundtrip\n")})
	if e := next(t, c); string(e.Data) != "roundtrip" {
		t.Fatal(e)
	}
	send(t, c, runnerproto.Request{Type: "signal", Signal: "kill"})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("command exit timeout")
	}
	if nodeStderr.Len() != 0 {
		t.Fatalf("runner diagnostics leaked into node stderr: %q", nodeStderr.String())
	}
	log, err := os.ReadFile(filepath.Join(dir, "runner-command.log"))
	if err != nil || len(log) == 0 {
		t.Fatalf("missing runner diagnostics: %v", err)
	}
}

func TestSocketReservedUntilCleanup(t *testing.T) {
	m, done, _ := startHost(t, 0)
	pending, err := net.Dial("unix", m.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	if _, err = pending.Write([]byte("{")); err != nil {
		t.Fatal(err)
	}
	// Accept order guarantees the pending handshake is counted before this ready
	// controller; it holds the cleanup barrier while the listener is closed.
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("quit\n")})
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	closed := false
	for !closed {
		select {
		case <-tick.C:
			probe, e := net.DialTimeout("unix", m.Socket, 50*time.Millisecond)
			if e != nil {
				closed = true
			} else {
				probe.Close()
			}
		case <-deadline.C:
			t.Fatal("listener did not close")
		}
	}
	if _, err = os.Stat(m.Socket); err != nil {
		t.Fatalf("socket name released before cleanup completed: %v", err)
	}
	pending.Close()
	waitExit(t, done)
}

// Claude's existing scanner accepts 16 MiB lines. Hosting must not impose the
// old foundation's 1 MiB line limit or its 2 MiB encoded event limit.
func TestRunnerLargeClaudeLineRoundTrip(t *testing.T) {
	m, done, cancel := startHost(t, time.Hour)
	c := dial(t, m, 0)
	defer c.Close()
	const size = 2 << 20
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("large:2097152\n")})
	event := next(t, c)
	if event.Stream != "stdout" || len(event.Data) != size || event.Data[0] != 'x' || event.Data[size-1] != 'x' {
		t.Fatal("large CLI output changed or truncated")
	}
	cancel()
	waitExit(t, done)
}

func TestStopAfterChildCompletePreservesExitError(t *testing.T) {
	// Exercise Run when stop (context cancellation) races with an already-completed
	// non-zero child before the select loop consumes <-exited.
	for i := range 32 {
		dir, err := os.MkdirTemp("", "nr-stop-")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		o := Options{
			dataDir:     dir,
			conv:        "stoprace",
			command:     []string{os.Args[0], "-test.run=^TestRunnerChild$"},
			environment: append(os.Environ(), "PERSONA_RUNNER_TEST_CHILD=1", "PERSONA_RUNNER_TEST_EXIT=42"),
			ready: func(m runnerproto.Metadata) error {
				id := osproc.ProcIdentity{Start: m.ChildStartTime}
				tick := time.NewTicker(5 * time.Millisecond)
				defer tick.Stop()
				deadline := time.NewTimer(5 * time.Second)
				defer deadline.Stop()
				for id.StillIs(m.ChildPID) {
					select {
					case <-tick.C:
					case <-deadline.C:
						cancel()
						return errors.New("child exit timeout")
					}
				}
				cancel()
				return nil
			},
		}
		err = Run(ctx, o)
		cancel()
		_ = os.RemoveAll(dir)
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
			t.Fatalf("trial %d: Run returned %v, want exit code 42", i, err)
		}
	}
}

func TestHandoverReplaysFinalOutputAfterExit(t *testing.T) {
	m, done, cancel := startHost(t, 0)
	defer cancel()
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: runnerproto.RequestHeartbeat, HoldReplay: runnerproto.ReplayHoldKeep})
	if e := next(t, c); e.Type != runnerproto.EventHeartbeat {
		t.Fatal(e)
	}
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("last\nquit\n")})
	if e := next(t, c); e.Seq != 1 || string(e.Data) != "last" {
		t.Fatal(e)
	}
	if e := next(t, c); e.Type != "exit" {
		t.Fatal(e)
	}
	c.Close() // The old controller did not apply the output.
	reader := dial(t, m, 0)
	if e := next(t, reader); e.Seq != 1 || string(e.Data) != "last" {
		t.Fatal(e)
	}
	if e := next(t, reader); e.Type != "exit" {
		t.Fatal(e)
	}
	send(t, reader, runnerproto.Request{Type: runnerproto.RequestHeartbeat, HoldReplay: runnerproto.ReplayHoldRelease})
	waitExit(t, done)
}
