package tuisubmittest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Output synchronizes writes from the bridge and exec's output copy.
type Output struct {
	mu  sync.Mutex
	buf bytes.Buffer
	// Close the print-mode stdin only after its answer, not while startup may still fail.
	CloseAt string
	Closer  io.Closer
}

func (o *Output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, err := o.buf.Write(p)
	if o.Closer != nil && strings.Contains(o.buf.String(), o.CloseAt) {
		_ = o.Closer.Close()
		o.Closer = nil
	}
	return n, err
}

func (o *Output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

func (o *Output) Len() int { return len(o.String()) }

func PrintCommand(t *testing.T, unavailableJournal bool) (dir, printer, journal string) {
	t.Helper()
	dir = t.TempDir()
	// The print-mode stand-in echoes each line and exits 7 when stdin ends.
	printer = fakeexe.Write(t, filepath.Join(dir, "print"), "#!/bin/sh\nwhile IFS= read -r l; do printf 'got %s\\n' \"$l\"; done\nexit 7\n")
	t.Setenv("PATH", dir)
	if unavailableJournal {
		journal = filepath.Join(printer, "inputs.json") // The parent is a file.
	}
	return dir, printer, journal
}

func CheckPrintFallback(t *testing.T, unavailableJournal bool, tuiFallbackSubtype string, spec []byte, run func([]string, io.Reader, io.Writer, io.Writer) int) {
	t.Helper()
	in := string(spec) + "\n" + `{"type":"user","message":{"content":[{"type":"text","text":"hi"}]}}` + "\n"
	r, w := io.Pipe()
	out, errb := Output{CloseAt: "got ", Closer: w}, Output{} // stdin stays open while the start fails, as the node's does
	defer time.AfterFunc(10*time.Second, func() { _ = w.Close() }).Stop()
	go func() { _, _ = io.WriteString(w, in) }()
	status := run(nil, r, &out, &errb)
	if status != 7 {
		t.Fatalf("status %d, stderr %s", status, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if unavailableJournal {
		if len(lines) != 3 || !strings.Contains(lines[0], "persona_input_recovery_warning") {
			t.Fatalf("expected one recovery warning before fallback: %q", lines)
		}
		lines = lines[1:]
	}
	if len(lines) != 2 || !strings.Contains(lines[0], tuiFallbackSubtype) || !strings.Contains(lines[0], "tmux is not installed") ||
		lines[1] != `got {"type":"user","message":{"content":[{"type":"text","text":"hi"}]}}` {
		t.Fatalf("output:\n%s", out.String())
	}
	if !strings.Contains(errb.String(), "running claude -p instead") {
		t.Fatalf("stderr: %s", errb.String())
	}
}

// CheckStopBeforeWrite sends a delayed owner message through a real node after Stop. It is reported cancelled, starts no
// turn and leaves the conversation stopped (wrong says what is not so). The next message goes in once.
func CheckStopBeforeWrite(t *testing.T, id, path, dest string, cooldown bool, stop func() int64, call func(string, []byte) error, wrong func() string, write func(io.WriteCloser) error) {
	t.Helper()
	hub := time.Now().Add(5 * time.Second)
	raw, _ := json.Marshal(map[string]any{"session_id": id, "interactive": true, "hub_input_at": hub})
	if err := call("session.interrupt", raw); err != nil {
		t.Fatal(err)
	}
	send := func(msg string, at time.Time) {
		raw, _ := json.Marshal(map[string]any{"session_id": id, "text": msg, "client_msg_id": msg, "recover_owner_input": true, "claude_interactive": true, "hub_input_at": at})
		if err := call("session.send", raw); err != nil {
			t.Fatal(err)
		}
	}
	send("delayed", hub.Add(-time.Second))
	if data, err := os.ReadFile(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected print input %s, error %v", data, err)
	}
	if text := wrong(); text != "" {
		t.Fatalf("after a cancelled message: %s", text)
	}
	// last is what the node wrote last to the process it has.
	last := func() ([]byte, error) {
		var buf bytes.Buffer
		err := write(orderWriter{&buf})
		return buf.Bytes(), err
	}
	if line, err := last(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("a process was left running: %s, %v", line, err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) { // settled once the process is gone
		if raw, _ := os.ReadFile(path); bytes.Contains(raw, []byte(`"status":"cancelled"`)) && bytes.Contains(raw, []byte(`"id":"delayed"`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing reported the cancelled message")
		}
	}
	if send("fresh", hub.Add(time.Second)); wrong() == "" {
		t.Fatal("the message after Stop did not lift it")
	}
	if cooldown {
		data, err := os.ReadFile(dest)
		if err != nil || !bytes.Contains(data, []byte("fresh")) || bytes.Contains(data, []byte("delayed")) {
			t.Fatalf("print input %q, error %v", data, err)
		}
		return
	}
	line, err := last()
	if err != nil {
		t.Fatal(err)
	}
	j, err := tuisubmit.OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	_, typed, err := j.StageLine(line, "", tuisubmit.InputPane{}, false)
	j.Close()
	if !typed || err != nil || !bytes.Contains(line, []byte(`"client_msg_id":"fresh"`)) {
		t.Fatalf("the message after Stop: sent=%v err=%v %s", typed, err, line)
	}
	// A stopped message that still finds a process goes to its bridge, which cancels it. It does not lift the Stop that
	// has yet to end that process.
	again := hub.Add(3 * time.Second)
	if err := tuisubmit.StopInputsAtHub(path, time.Unix(0, stop()), again); err != nil {
		t.Fatal(err)
	}
	send("late", hub.Add(2*time.Second))
	if line, err := last(); err != nil || !bytes.Contains(line, []byte(`"client_msg_id":"late"`)) || wrong() != "" {
		t.Fatalf("a stopped message with a process: %v, %q %s", err, wrong(), line)
	}
}

type orderWriter struct{ *bytes.Buffer }

func (orderWriter) Close() error { return nil }
