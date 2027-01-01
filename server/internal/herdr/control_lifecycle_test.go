package herdr

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

func openTestFIFO(t *testing.T, name string) (string, *os.File) {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if out, err := exec.Command("mkfifo", p).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo %s: %v (%s)", p, err, out)
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return p, f
}

func waitFIFO(t *testing.T, f *os.File, label string) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		var buf [1]byte
		_, err := f.Read(buf[:])
		done <- err
	}()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("wait %s: %v", label, err)
		}
	case <-timer.C:
		_ = f.Close()
		t.Fatalf("timed out waiting for %s", label)
	}
}

type errWriteCloser struct {
	writeErr error
	written  chan []byte
	closed   chan struct{}
	closeCnt atomic.Int32
}

func (w *errWriteCloser) Write(p []byte) (int, error) {
	if w.written != nil {
		cp := append([]byte(nil), p...)
		select {
		case w.written <- cp:
		default:
		}
	}
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return len(p), nil
}

func (w *errWriteCloser) Close() error {
	if w.closeCnt.Add(1) == 1 && w.closed != nil {
		close(w.closed)
	}
	return nil
}

// CloseAt must still close the control session even if writeLoop already exited on an stdin write error;
// otherwise CloseAt queues the resize + nil sentinel into an unread buffered channel and leaks the child process.
func TestControlCloseAtClosesWhenWriteLoopExited(t *testing.T) {
	in := &errWriteCloser{
		writeErr: errors.New("broken pipe"),
		written:  make(chan []byte, 4),
		closed:   make(chan struct{}),
	}
	s := &Control{
		in:        in,
		writes:    make(chan []byte, 1024),
		writeDone: make(chan struct{}),
		done:      make(chan struct{}),
		cols:      80,
		rows:      24,
	}
	defer close(s.done)

	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		s.writeLoop()
	}()

	if err := s.Input("hello"); err != nil {
		t.Fatalf("initial Input: %v", err)
	}
	select {
	case <-loopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("writeLoop did not exit after write error")
	}

	s.CloseAt(120, 40)

	select {
	case <-in.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("CloseAt leaked session: stdin was never closed after writeLoop exited")
	}

	if err := s.Input("after-write-error"); err == nil {
		t.Fatal("Input after writeLoop exit unexpectedly succeeded")
	}
}

// StartControl must never deliver a frame to fn after returning an error due to context cancellation.
func TestStartControlCancelBeforeFrameNeverCallsFn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in herdr is a shell script")
	}
	dir := t.TempDir()
	startedPath, startedFIFO := openTestFIFO(t, "started.fifo")
	donePath, doneFIFO := openTestFIFO(t, "done.fifo")
	bin := filepath.Join(dir, "herdr")
	// Signal startup, block until stdin closes (from abortStart -> s.Close()), then emit a frame on stdout.
	script := "#!/bin/sh\n" +
		"printf x > " + startedPath + "\n" +
		"cat >/dev/null\n" +
		"printf '{\"type\":\"terminal.frame\",\"seq\":1,\"full\":true,\"width\":80,\"height\":24,\"bytes\":\"aGk=\"}\\n'\n" +
		"printf x > " + donePath + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		var buf [1]byte
		if _, err := startedFIFO.Read(buf[:]); err == nil {
			cancel()
		}
	}()

	var called atomic.Int32
	c := &Client{Bin: bin}
	s, err := c.StartControl(ctx, "w1:p1", 80, 24, false, func(Frame) {
		called.Add(1)
	})
	if err == nil || s != nil {
		if s != nil {
			s.Close()
		}
		t.Fatalf("StartControl with canceled ctx = (%v, %v), want (nil, error)", s, err)
	}

	waitFIFO(t, doneFIFO, "stand-in herdr exit")
	if n := called.Load(); n != 0 {
		t.Fatalf("fn was called %d times after StartControl returned error", n)
	}
}

// When ctx cancels while fn is running the first frame, StartControl must wait for fn to finish before
// returning an error and must not invoke fn for subsequent frames.
func TestStartControlCancelDuringFirstFrameWaitsAndSuppressesLater(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in herdr is a shell script")
	}
	dir := t.TempDir()
	stdinClosedPath, stdinClosedFIFO := openTestFIFO(t, "stdin-closed.fifo")
	donePath, doneFIFO := openTestFIFO(t, "done.fifo")
	bin := filepath.Join(dir, "herdr")
	// Emit frame 1 immediately, wait for stdin EOF (from abortStart -> s.Close()), signal FIFO, emit frame 2.
	script := "#!/bin/sh\n" +
		"printf '{\"type\":\"terminal.frame\",\"seq\":1,\"full\":true,\"width\":80,\"height\":24,\"bytes\":\"aGk=\"}\\n'\n" +
		"cat >/dev/null\n" +
		"printf x > " + stdinClosedPath + "\n" +
		"printf '{\"type\":\"terminal.frame\",\"seq\":2,\"full\":false,\"width\":80,\"height\":24,\"bytes\":\"aGk=\"}\\n'\n" +
		"printf x > " + donePath + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var returned atomic.Bool
	var seq1AfterReturn atomic.Bool
	var seq2Calls atomic.Int32
	var plainCount int

	c := &Client{Bin: bin}
	s, err := c.StartControl(ctx, "w1:p1", 80, 24, false, func(f Frame) {
		if f.Seq == 1 {
			cancel()
			// Wait until abortStart closes stdin (proving StartControl took the cancel path).
			waitFIFO(t, stdinClosedFIFO, "stdin close during first frame")
			if returned.Load() {
				seq1AfterReturn.Store(true)
			}
			plainCount++
			return
		}
		seq2Calls.Add(1)
		plainCount++
	})
	returned.Store(true)
	gotCount := plainCount
	if err == nil || s != nil {
		if s != nil {
			s.Close()
		}
		t.Fatalf("StartControl = (%v, %v), want (nil, canceled error)", s, err)
	}
	if seq1AfterReturn.Load() {
		t.Fatal("StartControl returned error while first-frame fn was still running")
	}
	if gotCount != 1 {
		t.Fatalf("plainCount = %d, want 1", gotCount)
	}
	waitFIFO(t, doneFIFO, "stand-in herdr frame-2 exit")
	if n := seq2Calls.Load(); n != 0 {
		t.Fatalf("subsequent frame delivered %d times after StartControl returned error", n)
	}
}

// When `herdr session list --json` returns an empty list (no default session entry yet), starting the
// default herdr server creates <configDir>/herdr.sock outside sessions/, which must invalidate listMemo.
func TestSessionListEmptyMemoInvalidatesWhenDefaultServerStarts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in herdr is a shell script")
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg")
	t.Setenv("XDG_CONFIG_HOME", cfg)
	config := filepath.Join(cfg, "herdr")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	defSock := filepath.Join(config, "herdr.sock")
	execs := filepath.Join(dir, "execs")
	bin := filepath.Join(dir, "herdr")
	script := "#!/bin/sh\n" +
		"echo x >> " + execs + "\n" +
		"if [ -e " + defSock + " ]; then\n" +
		"  printf '{\"sessions\":[{\"default\":true,\"name\":\"default\",\"running\":true,\"session_dir\":\"" + config + "\",\"socket_path\":\"" + defSock + "\"}]}\\n'\n" +
		"else\n" +
		"  printf '{\"sessions\":[]}\\n'\n" +
		"fi\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	c := &Client{Bin: bin}
	for range 3 {
		got, err := c.ListSessions(context.Background())
		if err != nil || len(got) != 0 {
			t.Fatalf("initial ListSessions = %+v, %v", got, err)
		}
	}
	b, _ := os.ReadFile(execs)
	if n := strings.Count(string(b), "x"); n != 1 {
		t.Fatalf("expected 1 herdr invocation while empty, got %d", n)
	}

	// Default server starts and creates <configDir>/herdr.sock.
	if err := os.WriteFile(defSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := c.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("ListSessions after default server start: %v", err)
	}
	if len(got) != 1 || !got[0].Default || !got[0].Running {
		t.Fatalf("ListSessions returned stale memo %+v, want running default session", got)
	}
}

func TestControlTerminatesChildOnOversizedLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in herdr is a shell script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "herdr")
	// Emit one valid frame so StartControl succeeds, then exec dd to stream >maxLine bytes without a newline.
	script := "#!/bin/sh\n" +
		"printf '{\"bytes\":\"eA==\",\"encoding\":\"ansi\",\"full\":true,\"height\":24,\"seq\":1,\"type\":\"terminal.frame\",\"width\":80}\\n'\n" +
		"exec dd if=/dev/zero bs=1048576 count=66 2>/dev/null\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctrl, err := (&Client{Bin: bin}).StartControl(context.Background(), "w1:p2", 80, 24, false, func(Frame) {})
	if err != nil {
		t.Fatalf("StartControl: %v", err)
	}
	t.Cleanup(func() {
		ctrl.Close()
		if ctrl.cmd != nil && ctrl.cmd.Process != nil {
			_ = ctrl.cmd.Process.Kill()
		}
		<-ctrl.Done()
	})
	// 15 s: the reader takes in 64 MB before it can call the line too long. 0.1 s alone and up to 0.73 s with 16 copies
	// on one core each here; an overloaded hosted runner took past 3 s (#28260). A reader stuck in cmd.Wait() never ends.
	select {
	case <-ctrl.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("StartControl reader deadlocked in cmd.Wait() after oversized line")
	}
	if err := ctrl.Err(); err == nil || !strings.Contains(err.Error(), "response line over") {
		t.Fatalf("ctrl.Err() = %v, want oversized line error", err)
	}
}

func readDescendantPID(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid descendant pid %q in %s: %v", string(b), path, err)
	}
	t.Cleanup(func() { _ = osproc.Kill(pid) })
	return pid
}

func waitProcessDead(t *testing.T, pid int) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for osproc.Alive(pid) {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("descendant pid %d is still alive", pid)
		}
	}
}

// Canceling StartControl must kill the child's entire process group and wait for the session
// goroutine (and process exit) to finish before returning, so retries see a clean slate.
func TestStartControlCancelKillsDescendantProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in herdr is a shell script")
	}

	dir := t.TempDir()
	startedPath, startedFIFO := openTestFIFO(t, "started.fifo")
	pidPath := filepath.Join(dir, "desc.pid")
	slotPath := filepath.Join(dir, "slot.taken")
	bin := filepath.Join(dir, "herdr")
	// First run spawns a descendant holding stdout/stderr and ignores stdin EOF; second run acts healthy.
	script := "#!/bin/sh\n" +
		"if [ ! -e " + slotPath + " ]; then\n" +
		"  : > " + slotPath + "\n" +
		"  sleep 15 &\n" +
		"  echo $! > " + pidPath + "\n" +
		"  printf x > " + startedPath + "\n" +
		"  wait\n" +
		"fi\n" +
		"printf '{\"type\":\"terminal.frame\",\"seq\":1,\"full\":true,\"width\":80,\"height\":24,\"bytes\":\"aGk=\"}\\n'\n" +
		"cat >/dev/null\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Parallel() // after the script is written: another test's fork could hold it open and make its exec fail

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var descPIDVal atomic.Int64
	go func() {
		var buf [1]byte
		if _, err := startedFIFO.Read(buf[:]); err == nil {
			if b, err := os.ReadFile(pidPath); err == nil {
				if pid, convErr := strconv.Atoi(strings.TrimSpace(string(b))); convErr == nil {
					descPIDVal.Store(int64(pid))
				}
			}
		}
		cancel()
	}()

	c := &Client{Bin: bin}
	start := time.Now()
	s, err := c.StartControl(ctx, "w1:p1", 80, 24, false, func(Frame) {})
	elapsed := time.Since(start)
	descPID := int(descPIDVal.Load())
	if descPID > 0 {
		t.Cleanup(func() { _ = osproc.Kill(descPID) })
	}
	if s != nil || !errors.Is(err, context.Canceled) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("StartControl = (%v, %v), want (nil, context.Canceled)", s, err)
	}
	if descPID <= 0 {
		t.Fatalf("failed to capture descendant pid: %d", descPID)
	}
	if elapsed >= 6*time.Second {
		t.Fatalf("StartControl cancel took %v, want < 6s", elapsed)
	}
	waitProcessDead(t, descPID)

	// Subsequent attach must succeed immediately.
	s2, err := c.StartControl(context.Background(), "w1:p1", 80, 24, false, func(Frame) {})
	if err != nil || s2 == nil {
		t.Fatalf("subsequent StartControl = (%v, %v), want success", s2, err)
	}
	s2.Close()
	select {
	case <-s2.Done():
	case <-time.After(6 * time.Second):
		t.Fatal("subsequent control session did not finish after Close")
	}
}

// Control.Close must kill process-group descendants holding stderr after the stdin-EOF grace window
// instead of blocking cmd.Wait() indefinitely.
func TestControlCloseKillsDescendantHoldingStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in herdr is a shell script")
	}

	dir := t.TempDir()
	pidPath := filepath.Join(dir, "desc.pid")
	bin := filepath.Join(dir, "herdr")
	// Descendant closes stdout (>/dev/null) so only stderr stays open after sh exits on stdin EOF.
	script := "#!/bin/sh\n" +
		"sleep 15 >/dev/null &\n" +
		"echo $! > " + pidPath + "\n" +
		"printf '{\"type\":\"terminal.frame\",\"seq\":1,\"full\":true,\"width\":80,\"height\":24,\"bytes\":\"aGk=\"}\\n'\n" +
		"cat >/dev/null\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Parallel() // after the script is written: another test's fork could hold it open and make its exec fail

	ctrl, err := (&Client{Bin: bin}).StartControl(context.Background(), "w1:p1", 80, 24, false, func(Frame) {})
	if err != nil {
		t.Fatalf("StartControl: %v", err)
	}
	descPID := readDescendantPID(t, pidPath)
	t.Cleanup(ctrl.Close)

	if !osproc.Alive(descPID) {
		t.Fatalf("descendant pid %d is not alive before Close", descPID)
	}

	start := time.Now()
	ctrl.Close()
	select {
	case <-ctrl.Done():
	case <-time.After(6 * time.Second):
		t.Fatal("ctrl.Done() blocked with descendant holding stderr")
	}
	if elapsed := time.Since(start); elapsed >= 6*time.Second {
		t.Fatalf("ctrl.Close took %v, want < 6s", elapsed)
	}
	waitProcessDead(t, descPID)
}
