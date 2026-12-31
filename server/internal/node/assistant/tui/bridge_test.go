//go:build !node_shard || node_assistant

package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit/tuisubmittest"
)

// runAssistant is the tuisubmittest run callback for the bridge entry.
func runAssistant(match StartDialogMatcher) func([]string, io.Reader, io.Writer, io.Writer) int {
	return func(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
		return AssistantTUI(match, args, stdin, stdout, stderr)
	}
}

// A print-mode fallback that exits at once is reported with its own status; the node entry treats that as a failed start.
func TestFallbackThatDiesExitsOne(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir) // no tmux or host claude
	printer := filepath.Join(dir, "print")
	if err := os.WriteFile(printer, []byte("#!/bin/sh\necho 'the launcher refused to start' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(Spec{specWire: specWire{Session: "s1", Cwd: dir, TUI: []string{"claude"}, Print: []string{printer}}})
	r, w := io.Pipe()
	defer w.Close() // stdin stays open while the start fails, as the node's does
	out, errb := tuisubmittest.Output{}, tuisubmittest.Output{}
	go func() { _, _ = io.WriteString(w, string(spec)+"\n") }()
	if status := AssistantTUI(nil, nil, r, &out, &errb); status != 1 {
		t.Fatalf("status %d, output %s", status, out.String())
	}
	if !strings.Contains(out.String(), FallbackSubtype) || !strings.Contains(errb.String(), "the launcher refused to start") {
		t.Fatalf("out=%q stderr=%q", out.String(), errb.String())
	}
}

func TestBridgeFallsBackToPrintModeVisibly(t *testing.T) {
	testBridgePrintFallback(t, false)
	t.Run("unavailable_journal", func(t *testing.T) { testBridgePrintFallback(t, true) })
}

func testBridgePrintFallback(t *testing.T, unavailableJournal bool) {
	dir, printer, journal := tuisubmittest.PrintCommand(t, unavailableJournal)
	spec, _ := json.Marshal(Spec{specWire: specWire{Session: "s1", Cwd: dir, TUI: []string{"claude"}, Print: []string{printer}, InputJournal: journal}})
	tuisubmittest.CheckPrintFallback(t, unavailableJournal, FallbackSubtype, spec, runAssistant(nil))
}

// A message contributes its texts and image files without treating its first character as a mode switch.
// The mode line keeps a process whose shell still runs.
func TestTUIInitializeReportsUnchangedBackgroundTasks(t *testing.T) {
	const screen = "bypass permissions on · 1 shell"
	var out bytes.Buffer
	b := &bridge{out: tuisubmit.NewStream(&out), tr: tuisubmit.NewTranslator()}
	b.screenState(screen)
	out.Reset()
	b.control(context.Background(), []byte(`{"type":"control_request","request_id":"r","request":{"subtype":"initialize"}}`), true)
	b.screenState(screen)
	if !bytes.Contains(out.Bytes(), []byte(`"subtype":"background_tasks_changed"`)) {
		t.Fatalf("initialize did not re-emit the unchanged snapshot: %s", out.Bytes())
	}
}

// An untypeable message fails its turn and the messages behind it; one found during a turn fails that turn at its end.
func TestUndeliveredMessagesFailTheirTurn(t *testing.T) {
	tuisubmittest.CheckUndelivered(t, func(out io.Writer, dir string, typeText func(context.Context, string) error) tuisubmittest.UndeliveredBridge {
		b := &bridge{out: tuisubmit.NewStream(out), stderr: io.Discard, dir: dir, tr: tuisubmit.NewTranslator(), typeText: typeText}
		return tuisubmittest.UndeliveredBridge{Mu: &b.mu, Out: b.out, Tr: b.tr, Loop: b.submitLoop}
	})
}

// Control requests during startup are answered by the bridge; only queued messages reach the print-mode fallback.
func TestFallbackForwardsOnlyMessages(t *testing.T) {
	dir, printer, _ := tuisubmittest.PrintCommand(t, false)
	// This tmux -D exits after 1s and other commands fail at once; slower failures made retries race the 10s wait.
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n[ \"$1\" = -D ] && /bin/sleep 1\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(Spec{specWire: specWire{Session: "s1", Cwd: dir, TUI: []string{"claude"}, Print: []string{printer}}})
	control := `{"type":"control_request","request_id":"r1","request":{"subtype":"set_permission_mode","mode":"acceptEdits"}}`
	message := `{"type":"user","message":{"content":[{"type":"text","text":"hi"}]}}`
	r, w := io.Pipe()
	out, errb := tuisubmittest.Output{CloseAt: "got ", Closer: w}, tuisubmittest.Output{}
	defer time.AfterFunc(10*time.Second, func() { _ = w.Close() }).Stop()
	go func() { _, _ = io.WriteString(w, string(spec)+"\n"+control+"\n"+message+"\n") }()
	if status := AssistantTUI(nil, nil, r, &out, &errb); status != 7 {
		t.Fatalf("status %d, stderr %s", status, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"request_id":"r1"`) || !strings.Contains(lines[1], FallbackSubtype) ||
		lines[2] != "got "+message {
		t.Fatalf("output:\n%s", out.String())
	}
}

// A print-mode command that cannot even be run gets no fallback notice: the bridge exits 1 having printed nothing.
func TestFallbackThatCannotRunSaysNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir) // no tmux
	spec, _ := json.Marshal(Spec{specWire: specWire{Session: "s1", Cwd: dir, TUI: []string{"claude"}, Print: []string{filepath.Join(dir, "missing")}}})
	r, w := io.Pipe()
	defer w.Close() // stdin stays open while the start fails, as the node's does
	go func() { _, _ = io.WriteString(w, string(spec)+"\n") }()
	var out, errb tuisubmittest.Output
	if status := AssistantTUI(nil, nil, r, &out, &errb); status != 1 || out.Len() != 0 {
		t.Fatalf("status %d, output %q", status, out.String())
	}
	if !strings.Contains(errb.String(), "start claude -p") {
		t.Fatalf("stderr: %s", errb.String())
	}
}

func requireTmuxForeground(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}
	if out, err := exec.Command(bin, "-V").CombinedOutput(); err == nil {
		ver := strings.TrimSpace(string(out))
		s := strings.TrimPrefix(strings.TrimPrefix(ver, "tmux "), "next-")
		var major, minor int
		if n, _ := fmt.Sscanf(s, "%d.%d", &major, &minor); n == 2 && (major < 3 || (major == 3 && minor < 2)) {
			t.Skipf("interactive Claude Code requires tmux 3.2 or later (-D); found %s", ver)
		}
	}
	return bin
}

// A start command over tmux's 16 KB limit must still run in tmux instead of falling back.
func TestALongInteractiveCommandStartsInTmux(t *testing.T) {
	requireTmuxForeground(t)
	long := strings.Repeat("a'b ", 10000) // 40 KB, quotes included
	b := &bridge{spec: Spec{specWire: specWire{Cwd: t.TempDir(),
		TUI: []string{"/bin/sh", "-c", `printf 'persona-long-ok %s\n' "${#1}"; exec sleep 30`, "sh", long}}}}
	if err := b.launch(); err != nil {
		t.Fatal(err)
	}
	defer b.shutdown()
	var plain string
	defer func() {
		if t.Failed() {
			t.Logf("screen %q, tmux printed %q", plain, b.clientOut.lines(3))
		}
	}()
	waitWithin(t, 10*time.Second, "the long command to run in tmux", func() bool {
		plain, _, _ = b.screens(context.Background())
		return strings.Contains(plain, "persona-long-ok 40000")
	})
}

// A tmux start failure reports its own output in the node log and execution report.
func TestATmuxThatRefusesToStartSaysWhy(t *testing.T) {
	dir := t.TempDir()
	fake := "#!/bin/sh\ncase \"$1\" in\n-D) echo 'tmux: unknown option -- D' >&2; exit 1;;\n" +
		"*) echo \"no server running on $2\" >&2; exit 1;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	b := &bridge{spec: Spec{specWire: specWire{Cwd: dir, TUI: []string{"claude"}}}}
	defer b.shutdown()
	err := b.launch()
	if err == nil || !strings.Contains(err.Error(), "tmux exited before Claude Code was ready (status 1): tmux: unknown option -- D") {
		t.Fatalf("start failed with %v", err)
	}
}

// The pane gets claude -p's PWD, not the symlinked folder tmux was told to use.
func TestTheInteractivePaneGetsThePrintModePWD(t *testing.T) {
	requireTmuxForeground(t)
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pwd  string
		set  bool
		want string
	}{{"", false, physical}, {link, true, link}} {
		t.Setenv("PWD", c.pwd)
		if !c.set {
			os.Unsetenv("PWD") // claude -p from a node with no PWD: its shell takes the folder's real path
		}
		got := filepath.Join(real, "pwd")
		b := &bridge{spec: Spec{specWire: specWire{Cwd: link, TUI: []string{"/bin/sh", "-c", `printf '%s' "$PWD" > "$1.tmp"; mv "$1.tmp" "$1"; exec sleep 30`, "sh", got}}}}
		if err := b.launch(); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		waitFor(t, "the pane's PWD", func() bool { raw, err = os.ReadFile(got); return err == nil })
		b.shutdown()
		if string(raw) != c.want {
			t.Fatalf("PWD set %v (%q): the pane has %q, claude -p %q", c.set, c.pwd, raw, c.want)
		}
		os.Remove(got)
	}
}

// The fallback gets the node's claude -p environment (PWD here), not exec's folder-derived PWD.
func TestFallbackGetsThePrintModePWD(t *testing.T) {
	dir := t.TempDir()
	real := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	printer := filepath.Join(dir, "print")
	if err := os.WriteFile(printer, []byte("#!/bin/sh\nprintf 'pwd %s\\n' \"$PWD\"\nwhile IFS= read -r l; do :; done\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir) // no tmux
	t.Setenv("PWD", "")
	os.Unsetenv("PWD")
	spec, _ := json.Marshal(Spec{specWire: specWire{Session: "s1", Cwd: link, TUI: []string{"claude"}, Print: []string{printer}}})
	r, w := io.Pipe()
	out, errb := tuisubmittest.Output{CloseAt: "pwd ", Closer: w}, tuisubmittest.Output{}
	defer time.AfterFunc(10*time.Second, func() { _ = w.Close() }).Stop()
	go func() { _, _ = io.WriteString(w, string(spec)+"\n"+`{"type":"user","message":{"content":"hi"}}`+"\n") }()
	if status := AssistantTUI(nil, nil, r, &out, &errb); status != 7 {
		t.Fatalf("status %d, stderr %s", status, errb.String())
	}
	if !strings.Contains(out.String(), "pwd "+physical+"\n") {
		t.Fatalf("the fallback's PWD, want %q:\n%s", physical, out.String())
	}
}

// waitFor polls ready until it reports true or the deadline expires.
func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if ready() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// waitWithin polls until ready or d elapses.
func waitWithin(t *testing.T, d time.Duration, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		if ready() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-time.After(10 * time.Millisecond):
		}
	}
}
