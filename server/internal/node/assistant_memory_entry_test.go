package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	assistantmemory "github.com/nwverse/persona/server/internal/node/assistant/memory"
	"github.com/nwverse/persona/server/internal/node/localext"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// oneMemoryNode is a node in a temporary home with the assistant's directory, the Health space's, the default Claude
// profile (~/.claude) and Persona's private one (profiles/claude). Nothing outside the temporary home is touched.
type oneMemoryNode struct {
	*Node
	cwd, health      string
	shared, private  string // the assistant's memory in ~/.claude, and the private profile's copy
	privateProfile   string
	healthInProfile  string
	healthInDefaults string
}

func newOneMemoryNode(t *testing.T) oneMemoryNode {
	t.Helper()
	home := t.TempDir()
	n := userSetupNode(t, home)
	f := oneMemoryNode{Node: n, cwd: filepath.Join(n.dir, "assistant"), health: filepath.Join(n.dir, "health")}
	for _, d := range []string{f.cwd, f.health} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.privateProfile = filepath.Join(n.dir, "profiles", "claude")
	f.shared = filepath.Join(home, ".claude", "projects", localext.MemoryKey(f.cwd), "memory")
	f.private = filepath.Join(f.privateProfile, "projects", localext.MemoryKey(f.cwd), "memory")
	f.healthInDefaults = filepath.Join(home, ".claude", "projects", localext.MemoryKey(f.health), "memory")
	f.healthInProfile = filepath.Join(f.privateProfile, "projects", localext.MemoryKey(f.health), "memory")
	return f
}

func writeNote(t *testing.T, dir, name, content string, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func readNote(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func noteMissing(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return os.IsNotExist(err)
}

// dirState is every file below dir with its bytes and modification time, to show a directory was left alone.
func dirState(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[path] = info.ModTime().UTC().Format(time.RFC3339Nano) + "\n" + string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameState(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// memoryMergeRootPath is the owner's merge run root for cwd; the root package only needs its path in entry assertions.
func memoryMergeRootPath(n *Node, cwd string) string {
	dir := n.dir
	if dir == "" {
		dir = filepath.Join(n.home, ".persona")
	}
	return filepath.Join(dir, "memory-merge", localext.MemoryKey(cwd))
}

func mergeRunDirs(t *testing.T, n oneMemoryNode) []string {
	t.Helper()
	root := memoryMergeRootPath(n.Node, n.cwd)
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, filepath.Join(root, e.Name()))
	}
	return out
}

// Every way the assistant reaches its memory names one directory, whichever Claude profile a conversation runs in
// and whichever directories exist: the Claude start's settings, Codex and the
// other runtimes, the Memory page and dreaming.
func TestAssistantMemoryIsOneDirectoryInEveryProfile(t *testing.T) {
	n := newOneMemoryNode(t)
	// Only the private profile has the project so far: the old rule ("the first directory that has it") would pick it.
	writeNote(t, n.private, "side.md", "from a side conversation\n", time.Time{})
	if got := n.memoryOwner().Dir(n.cwd); got != n.shared {
		t.Fatalf("memory directory %s, want the default profile's %s", got, n.shared)
	}

	for _, profile := range []string{"", "default", n.privateProfile, filepath.Join(n.home, "elsewhere")} {
		s := writtenSettings(t, n.Node, n.cwd, "", profile)
		if got, _ := s["autoMemoryDirectory"].(string); got != n.shared {
			t.Errorf("a conversation in profile %q is told %q, want %s", profile, got, n.shared)
		}
	}
	real, err := filepath.EvalSymlinks(n.shared)
	if err != nil {
		t.Fatal(err)
	}
	if _, mem := n.codexDirs(n.cwd); mem != real {
		t.Errorf("Codex gets %s, want %s", mem, real)
	}
	if got := n.memoryOwner().ForUse(n.cwd); got != n.shared { // what a runtime's turn carries as memory_dir
		t.Errorf("a runtime gets %s, want %s", got, n.shared)
	}
	res, err := n.memoryOwner().Handle(localext.MemoryOp{Op: "list", Cwd: n.cwd})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.(map[string]any)["dir"]; got != n.shared {
		t.Errorf("the Memory page lists %v, want %s", got, n.shared)
	}
	if files := res.(map[string]any)["files"].([]assistantmemory.MemoryFile); len(files) != 2 || files[1].Name != "side.md" {
		t.Errorf("the Memory page does not show the side conversation's note: %+v", files)
	}
	snapshot, err := n.memoryOwner().Handle(localext.MemoryOp{Op: "dream-read", Cwd: n.cwd})
	if err != nil {
		t.Fatal(err)
	}
	index, _ := snapshot.(map[string]any)["index"].(string)
	if !strings.Contains(index, "(side.md)") {
		t.Errorf("dreaming reads an index without the side conversation's note: %q", index)
	}
	if _, err := n.memoryOwner().Handle(localext.MemoryOp{Op: "dream-write", Cwd: n.cwd, PreviousIndex: index, Content: "Prefers tea."}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readNote(t, n.shared, localext.DreamNoteName), "Prefers tea.") || !noteMissing(n.private, localext.DreamNoteName) {
		t.Error("dreaming did not write the one memory")
	}
}

// The boundaries stay: a guest and a meeting's room get no memory directory and keep auto memory off, and the Health
// space keeps its own memory where Claude Code puts it, with no new setting and no merge.
func TestOneMemoryLeavesGuestsAndHealthAlone(t *testing.T) {
	n := newOneMemoryNode(t)
	writeNote(t, n.private, "side.md", "from a side conversation\n", time.Time{})

	recordtest.Put(n.state, "guest-1", recordtest.Row{Launcher: "claude", Guest: []string{"lark_agent_reply"}})
	recordtest.Put(n.state, "room-1", recordtest.Row{Launcher: "claude", Guest: []string{"meeting_lines"}, GuestKind: sessionassistant.GuestMeeting})
	for _, id := range []string{"guest-1", "room-1"} {
		start, err := n.assistantCompactionSettings(id, n.cwd, "", assistantCompaction{profile: n.privateProfile})
		if err != nil {
			t.Fatal(err)
		}
		if s, err := readLauncherSettings(start, n.cwd, n.home); err != nil || s["autoMemoryDirectory"] != nil {
			t.Errorf("%s: the start's settings name a memory directory: %v %v", id, s["autoMemoryDirectory"], err)
		}
		path, err := n.isolatedSettingsFile(id, n.cwd, n.privateProfile, start, false, false)
		if err != nil {
			t.Fatal(err)
		}
		s, err := readLauncherSettings(path, n.cwd, n.home)
		if err != nil {
			t.Fatal(err)
		}
		env, _ := s["env"].(map[string]any)
		if s["autoMemoryDirectory"] != nil || env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
			t.Errorf("%s: settings %v", id, s)
		}
	}
	if runs := mergeRunDirs(t, n); len(runs) != 0 {
		t.Errorf("a guest's start merged the memory: %v", runs)
	}

	// Health: only the private profile has its project, so that is its memory, as before. Nothing is merged for it.
	writeNote(t, n.healthInProfile, "sleep.md", "health note\n", time.Time{})
	if got := n.memoryOwner().Dir(n.health); got != n.healthInProfile {
		t.Errorf("health memory %s, want %s", got, n.healthInProfile)
	}
	writeNote(t, n.healthInDefaults, "weight.md", "another health note\n", time.Time{})
	if got := n.memoryOwner().Dir(n.health); got != n.healthInDefaults { // the default directory first, as before
		t.Errorf("health memory %s, want %s", got, n.healthInDefaults)
	}
	before := dirState(t, filepath.Join(n.home, ".claude", "projects", localext.MemoryKey(n.health)))
	if s := writtenSettings(t, n.Node, n.health, "", n.privateProfile); s["autoMemoryDirectory"] != nil {
		t.Errorf("a Health conversation is told a memory directory: %v", s["autoMemoryDirectory"])
	}
	res, err := n.memoryOwner().Handle(localext.MemoryOp{Op: "list", Cwd: n.health})
	if err != nil {
		t.Fatal(err)
	}
	if files := res.(map[string]any)["files"].([]assistantmemory.MemoryFile); len(files) != 1 || files[0].Name != "weight.md" {
		t.Errorf("health memory lists %+v", files)
	}
	if _, mem := n.codexDirs(n.health); !strings.HasSuffix(mem, filepath.Join(localext.MemoryKey(n.health), "memory")) || strings.Contains(mem, localext.MemoryKey(n.cwd)+string(filepath.Separator)) {
		t.Errorf("Codex in the Health space gets %s", mem)
	}
	if !sameState(before, dirState(t, filepath.Join(n.home, ".claude", "projects", localext.MemoryKey(n.health)))) || !noteMissing(n.healthInDefaults, "sleep.md") {
		t.Error("the Health space's memory was merged")
	}
	if _, err := os.Stat(memoryMergeRootPath(n.Node, n.health)); !os.IsNotExist(err) {
		t.Errorf("a merge was recorded for the Health space: %v", err)
	}
	// And the main memory holds no health note, nor the other way round.
	n.memoryOwner().ForUse(n.cwd)
	if !noteMissing(n.shared, "sleep.md") || !noteMissing(n.shared, "weight.md") || !noteMissing(n.healthInDefaults, "side.md") {
		t.Error("notes crossed between the main memory and the Health space's")
	}
}
