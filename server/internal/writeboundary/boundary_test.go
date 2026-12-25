package writeboundary

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

type fixture struct {
	home, assistant, memory, extra, repo string
}

func setup(t *testing.T) fixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the boundary filesystem policy supports Darwin and Linux")
	}
	home := t.TempDir()
	f := fixture{
		home: home, assistant: filepath.Join(home, ".persona", "assistant"),
		memory: filepath.Join(home, ".persona", "conversation", "memory"),
		extra:  filepath.Join(home, "extra"), repo: filepath.Join(home, "code", "project"),
	}
	for _, dir := range []string{f.assistant, f.memory, f.extra, f.repo} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, dest := range map[string]string{
		filepath.Join(f.assistant, "outside"):  f.repo,
		filepath.Join(f.assistant, "dangling"): filepath.Join(f.repo, "new-parent", "file"),
		filepath.Join(f.assistant, "loop"):     "loop",
		filepath.Join(f.extra, "notes.md"):     filepath.Join(f.repo, "notes.md"),
		filepath.Join(f.home, "alias"):         f.assistant,
	} {
		if err := os.Symlink(dest, link); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(f.repo, "hardlink-target")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(f.assistant, "hardlink")); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) boundary(mode string) Boundary {
	return New(mode, f.home, []string{"~/.persona/assistant", f.memory, f.extra})
}

func TestNativeWriteToolsAndCanonicalRoots(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)
	cases := []struct {
		tool, cwd string
		input     any
		want      Action
	}{
		{"Edit", f.repo, map[string]string{"file_path": f.assistant + "/notes.md"}, Allow},
		{"Write", f.repo, map[string]string{"file_path": "~/.persona/assistant/notes.md"}, Allow},
		{"MultiEdit", f.memory, map[string]any{"file_path": "notes.md", "edits": []map[string]string{{"old_string": "a", "new_string": "b"}}}, Allow},
		{"MultiEdit", f.memory, map[string]any{"files": []map[string]string{{"path": "notes.md"}, {"path": f.repo + "/README.md"}}}, Deny},
		{"NotebookEdit", f.extra, map[string]string{"notebook_path": "new.ipynb"}, Allow},
		{"write_file", f.repo, map[string]string{"AbsolutePath": f.assistant + "/new.md"}, Allow},
		{"edit_file", f.repo, map[string]string{"path": "a.cc"}, Deny},
		{"Edit", f.repo, map[string]string{"path": f.assistant + "/outside/new.md"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/dangling"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/loop"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/hardlink"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/outside/../new.md"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.home + "/alias/notes.md"}, Allow},
		{"Write", f.repo, map[string]string{"path": " " + f.assistant + "/notes.md"}, Deny},
		{"Write", f.repo, map[string]string{}, Deny},
		// Without OS sandbox confinement, shell tools fail closed in enforce mode.
		{"Bash", f.repo, map[string]string{"command": "python3 -c 'print(1)'"}, Deny},
		{"run_command", f.repo, map[string]string{"command": "git status"}, Deny},
		{"PowerShell", f.repo, map[string]string{"command": "Set-Content -Path outside.txt -Value x"}, Deny},
		{"mcp__lark__larkx_send", f.repo, map[string]string{"path": f.repo + "/notes.md"}, Pass},
		{"larkx_send", f.repo, map[string]string{"path": f.repo + "/notes.md"}, Pass},
		{"Read", f.repo, map[string]string{"file_path": "a.cc"}, Pass},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.input)
		if err != nil {
			t.Fatal(err)
		}
		if got := b.CheckTool(tc.tool, tc.cwd, raw); got.Action() != tc.want {
			t.Errorf("%s %s: got %+v, want action %v", tc.tool, raw, got, tc.want)
		}
	}
	roots := CanonicalRoots(f.home, []string{"~/alias", f.assistant, "/", f.assistant + "/loop", f.extra + "/pending"})
	if len(roots) != 2 || roots[0] == roots[1] || filepath.Base(roots[0]) != "assistant" || filepath.Base(roots[1]) != "pending" {
		t.Errorf("canonical roots: %v", roots)
	}
	if got := b.CheckPaths(f.memory, []string{"index.md", "../outside.md"}); got.Action() != Deny {
		t.Errorf("Codex multi-path check got %+v", got)
	}
	if got := (Boundary{}).CheckTool("Edit", f.repo, []byte("{broken JSON")); got != (Decision{}) {
		t.Errorf("zero boundary evaluated tool input: %+v", got)
	}
}

func TestShellConfinementFallbackAcrossModesAndPlatforms(t *testing.T) {
	f := setup(t)
	shellRaw := []byte(`{"command":"echo hi > outside.txt"}`)
	fileRaw, _ := json.Marshal(map[string]string{"file_path": filepath.Join(f.repo, "outside.txt")})
	for _, tc := range []struct {
		mode               string
		osOK, confined     bool
		wantShell, wantFil Action
	}{
		{ModeOff, false, false, Pass, Pass}, {ModeEnforce, true, false, Deny, Deny}, {ModeConfirm, true, false, Confirm, Confirm},
		{ModeEnforce, true, true, Pass, Deny}, {ModeConfirm, true, true, Pass, Confirm},
		{ModeEnforce, false, true, Deny, Deny}, {ModeConfirm, false, true, Confirm, Confirm},
	} {
		restore := ossandbox.SetSupportedForTest(func() bool { return tc.osOK })
		b := f.boundary(tc.mode).WithOSConfinement(tc.confined)
		if got := b.CheckTool("Write", f.repo, fileRaw); got.Action() != tc.wantFil {
			restore()
			t.Fatalf("%+v Write: %+v", tc, got)
		}
		for _, tool := range []string{"Bash", "run_command", "PowerShell"} {
			if got := b.CheckTool(tool, f.repo, shellRaw); got.Action() != tc.wantShell || (tc.wantShell != Pass && (got.Kind() != "shell write boundary requires OS sandbox confinement" || !strings.Contains(got.Reason(), "task_plan"))) {
				restore()
				t.Fatalf("%+v %s: %+v", tc, tool, got)
			}
		}
		restore()
	}
}

// TestOutsideRootsReasonNamesWritableRoots checks that a refused write says which directories are
// writable, so the model can move the write or delegate it instead of retrying the same path.
func TestOutsideRootsReasonNamesWritableRoots(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)
	reason := b.CheckPaths(f.home, []string{filepath.Join(f.repo, "notes.md")}).Reason()
	for _, want := range []string{"file write outside writable roots", "Use agent_send to ask an existing Agent or task_plan to delegate the work.", "Writable directories: ", f.assistant, f.memory, f.extra} {
		if !strings.Contains(reason, want) {
			t.Errorf("refusal does not mention %q:\n%s", want, reason)
		}
	}
	// Only the list is checked: the refusal also quotes the refused path, which lies under f.repo.
	if listed := reason[strings.Index(reason, "Writable directories: "):]; strings.Contains(listed, f.repo) {
		t.Errorf("refusal lists the refused directory %q as writable:\n%s", f.repo, reason)
	}
	// The other refusals keep their wording: they are not about where the writable roots are.
	if got := b.CheckTool("bash", f.home, json.RawMessage(`{}`)).Reason(); strings.Contains(got, "Writable directories") {
		t.Errorf("an unrelated refusal lists writable directories:\n%s", got)
	}
}

func TestOutsideRootsReasonBoundsTheList(t *testing.T) {
	home := t.TempDir()
	var roots []string
	for i := 0; i < 12; i++ {
		roots = append(roots, filepath.Join(home, "root", strings.Repeat("长", 120), fmt.Sprint(i)))
	}
	b := New(ModeEnforce, home, roots)
	b.roots = roots
	reason := b.CheckPaths(home, []string{filepath.Join(home, "elsewhere", "file")}).Reason()
	if !utf8.ValidString(reason) {
		t.Fatalf("refusal is not valid UTF-8:\n%q", reason)
	}
	const prefix, suffix = "Writable directories: ", " and 4 more."
	_, after, ok := strings.Cut(reason, prefix)
	if !ok {
		t.Fatalf("refusal missing writable directory list:\n%s", reason)
	}
	body, hasMore := strings.CutSuffix(after, suffix)
	if !hasMore {
		t.Fatalf("refusal does not say how many writable directories were left out:\n%s", reason)
	}
	parts := strings.Split(body, ", ")
	if len(parts) != 8 {
		t.Errorf("refusal lists %d writable directories, want 8:\n%s", len(parts), reason)
	}
	for _, item := range parts {
		if !strings.HasSuffix(item, "…") || len(item) > 200+len("…") || strings.Contains(item, strings.Repeat("长", 70)) {
			t.Errorf("listed root was not trimmed to 200 bytes: len=%d item=%q", len(item), item)
		}
	}
	b.roots = nil
	if got := b.CheckPaths(home, []string{filepath.Join(home, "elsewhere", "file")}).Reason(); strings.Contains(got, "Writable directories") {
		t.Errorf("refusal without writable roots still names a list:\n%s", got)
	}
}
