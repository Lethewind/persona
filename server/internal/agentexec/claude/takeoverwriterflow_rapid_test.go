package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// fakeWriterPort is a scripted TakeoverWriterPort for deterministic state tests.
type fakeWriterPort struct {
	stopSupported bool
	alive         map[int]bool
	aliveMine     map[int]bool
	marks         map[int]string
	gone          map[int]bool
	argv          map[int][]string
	claudeCmd     map[int]bool
	same          map[int]bool
}

func newFakeWriterPort() *fakeWriterPort {
	return &fakeWriterPort{
		stopSupported: true,
		alive:         map[int]bool{},
		aliveMine:     map[int]bool{},
		marks:         map[int]string{},
		gone:          map[int]bool{},
		argv:          map[int][]string{},
		claudeCmd:     map[int]bool{},
		same:          map[int]bool{},
	}
}

func (f *fakeWriterPort) StopSupported() bool { return f.stopSupported }
func (f *fakeWriterPort) Alive(pid int) bool  { return f.alive[pid] }
func (f *fakeWriterPort) AliveMine(pid int) bool {
	return f.aliveMine[pid]
}

func (f *fakeWriterPort) ReadProcess(path string) (TakeoverProcess, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return TakeoverProcess{}, err
	}
	var c struct {
		SessionID   string `json:"sessionId"`
		Entrypoint  string `json:"entrypoint"`
		Spare       bool   `json:"spare"`
		ParkedJobID string `json:"parkedJobId"`
		Kind        string `json:"kind"`
		ProcStart   string `json:"procStart"`
		StartedAt   int64  `json:"startedAt"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return TakeoverProcess{}, err
	}
	return NewTakeoverProcess(c.SessionID, c.Entrypoint, c.Spare, c.ParkedJobID,
		c.Kind, c.ProcStart, c.StartedAt), nil
}

func (f *fakeWriterPort) StartMark(pid int) string { return f.marks[pid] }
func (f *fakeWriterPort) ProcGone(pid int, _ string) bool {
	return f.gone[pid]
}
func (f *fakeWriterPort) FileStart(procStart string) string     { return procStart }
func (f *fakeWriterPort) ProcessArgv(pid int) ([]string, error) { return f.argv[pid], nil }
func (f *fakeWriterPort) IsClaudeCmd(argv []string) bool {
	_ = argv
	return f.claudeCmd[0]
}
func (f *fakeWriterPort) SameProcess(pid int, _ string) bool        { return f.same[pid] }
func (f *fakeWriterPort) Sleep(context.Context, time.Duration) bool { return true }

// TestTakeoverWriterCanStopDecision is a rapid property over the identity
// conjunction: CanStop is true exactly when every gate passes.
func TestTakeoverWriterCanStopDecision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		port := newFakeWriterPort()
		port.stopSupported = rapid.Bool().Draw(rt, "stopSupported")
		pid := rapid.IntRange(2, 1<<20).Draw(rt, "pid")
		port.aliveMine[pid] = rapid.Bool().Draw(rt, "aliveMine")
		port.claudeCmd[0] = rapid.Bool().Draw(rt, "claudeCmd")
		port.same[pid] = rapid.Bool().Draw(rt, "same")

		w := NewTakeoverWriter(
			pid,
			rapid.StringMatching(`[0-9a-z:.]+`).Draw(rt, "start"),
			"cli",
			rapid.Bool().Draw(rt, "interactive"),
			rapid.Bool().Draw(rt, "matches"),
		)
		// The self-PID gate cannot be modelled with a random pid unless it equals
		// os.Getpid; draw pid away from it for the conjunction property.
		if pid == int(os.Getpid()) {
			t.Skip("pid collided with self")
		}
		got := w.CanStop(port)
		want := port.stopSupported && w.Interactive() && w.Matches() &&
			w.Entrypoint() == "cli" && port.AliveMine(pid) &&
			port.claudeCmd[0] && port.same[pid]
		if got != want {
			t.Fatalf("CanStop = %v, want %v (w=%+v)", got, want, w)
		}
	})
}

// TestTakeoverWriterGoneMarkTransition exercises the two gone signals: a kernel
// gone report, or a changed start mark.
func TestTakeoverWriterGoneMarkTransition(t *testing.T) {
	port := newFakeWriterPort()
	w := NewTakeoverWriter(4242, "mark-a", "cli", true, true)

	// Alive and no mark change: not gone.
	port.alive[4242] = true
	port.marks[4242] = "mark-a"
	if w.Gone(port) {
		t.Fatal("writer with same mark and alive must not be gone")
	}
	// A different mark means the PID was reused.
	port.marks[4242] = "mark-b"
	if !w.Gone(port) {
		t.Fatal("changed start mark must report gone")
	}
	// A platform gone report also ends it. On macOS ProcGone is !AliveMine and Gone also needs Alive false.
	port.marks[4242] = "mark-a"
	port.alive[4242] = false
	port.gone[4242] = true
	if !w.Gone(port) {
		t.Fatal("ProcGone must report gone")
	}
}

func writeRegistry(t *testing.T, dir, name string, rec map[string]any) {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestScanTakeoverWritersSelection drives the scan state machine through a
// temp profile with a scripted port, covering session filter, start-mark
// mismatch, the duplicate-writer refusal and the single happy writer.
func TestScanTakeoverWritersSelection(t *testing.T) {
	profile := t.TempDir()
	sess := filepath.Join(profile, "sessions")
	if err := os.MkdirAll(sess, 0o755); err != nil {
		t.Fatal(err)
	}
	port := newFakeWriterPort()
	port.alive[1001] = true
	port.alive[1002] = true
	port.alive[1003] = true
	port.marks[1001] = "mark-1"
	port.marks[1002] = "mark-2"
	port.marks[1003] = "mark-3"

	base := map[string]any{"entrypoint": "cli", "kind": "interactive"}
	// Wrong session: ignored.
	writeRegistry(t, sess, "1001.json", mergeRec(base, map[string]any{"sessionId": "other", "procStart": "mark-1"}))
	// Same session but a mismatched file/kernel start: skipped.
	writeRegistry(t, sess, "1002.json", mergeRec(base, map[string]any{"sessionId": "sid", "procStart": "file-2"}))
	// The one matching writer (file mark equals the kernel mark).
	writeRegistry(t, sess, "1003.json", mergeRec(base, map[string]any{"sessionId": "sid", "procStart": "mark-3", "startedAt": 7}))

	w, err := ScanTakeoverWriters("sid", profile, port)
	if err != nil {
		t.Fatalf("ScanTakeoverWriters: %v", err)
	}
	if w.PID() != 1003 || !w.Interactive() || !w.Matches() {
		t.Fatalf("unexpected writer %+v", w)
	}

	// A second matching live writer is a fork-only refusal.
	port.alive[1004] = true
	port.marks[1004] = "mark-4"
	writeRegistry(t, sess, "1004.json", mergeRec(base, map[string]any{"sessionId": "sid", "procStart": "mark-4"}))
	if _, err := ScanTakeoverWriters("sid", profile, port); err != ErrTakeoverForkOnly {
		t.Fatalf("second writer err = %v, want ErrTakeoverForkOnly", err)
	}
}

func mergeRec(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
