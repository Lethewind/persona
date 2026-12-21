//go:build !node_shard || node_claude

package node

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// fanoutTestNode builds a Node whose discovery candidates are the given roots
// (recorded as "found" config directories) with a stubbed process scan, so a
// pid absent from byPID exercises the sessions/<pid>.json fan-out without
// touching /proc.
func fanoutTestNode(t *testing.T, roots ...string) (*Node, *int) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n := &Node{home: t.TempDir(), dir: t.TempDir(), paths: map[string]string{}, cdirs: newClaudeDirs()}
	var freshScans int
	n.cdirs.scan = func() map[int]procEnv { return map[int]procEnv{} }
	n.cdirs.scanCheckedFresh = func() (map[int]procEnv, bool) {
		freshScans++
		return map[int]procEnv{}, true
	}
	n.cdirs.mu.Lock()
	n.cdirs.found = append([]string(nil), roots...)
	n.cdirs.scanned = time.Now()
	n.cdirs.scanComplete = true
	n.cdirs.mu.Unlock()
	return n, &freshScans
}

func writeFanoutSession(t *testing.T, dir string, pid int, id string, mod time.Time) string {
	t.Helper()
	sessions := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(sessions, strconv.Itoa(pid)+".json")
	if err := os.WriteFile(p, []byte(`{"sessionId":"`+id+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestClaudeSessionFileFanoutFindsSoleRoot(t *testing.T) {
	// The fixture roots are plain config roots for this lookup-mechanics test;
	// anchor the temporary-root classifier elsewhere so a completed empty scan
	// does not classify t.TempDir() roots as expired (#27065 expiry filter).
	usageTempRootsAre(t, filepath.Join(t.TempDir(), "fanout-non-temp-zone"))
	root := t.TempDir()
	first := filepath.Join(root, "cfg-a")
	second := filepath.Join(root, "cfg-b")
	for _, d := range []string{first, second} {
		if err := os.MkdirAll(filepath.Join(d, "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const pid = 424242
	want := writeFanoutSession(t, second, pid, "sess-b", time.Time{})

	n, fresh := fanoutTestNode(t, first, second)
	got := n.claudeSessionFile(pid)
	// Resolve the expectation too: on macOS t.TempDir is under /var, an alias
	// to /private/var, while the helper canonicalizes roots (#2650).
	if got != resolved(t, want) {
		t.Fatalf("claudeSessionFile = %q, want %q", got, resolved(t, want))
	}
	if *fresh != 0 {
		t.Fatalf("fan-out triggered %d force/fresh process scans; it must not", *fresh)
	}
}

func TestClaudeSessionFileFanoutPicksNewestMtime(t *testing.T) {
	usageTempRootsAre(t, filepath.Join(t.TempDir(), "fanout-non-temp-zone"))
	root := t.TempDir()
	older := filepath.Join(root, "old")
	newer := filepath.Join(root, "new")
	for _, d := range []string{older, newer} {
		if err := os.MkdirAll(filepath.Join(d, "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const pid = 777
	writeFanoutSession(t, older, pid, "old-sess", time.Now().Add(-time.Hour))
	want := writeFanoutSession(t, newer, pid, "new-sess", time.Now())

	n, _ := fanoutTestNode(t, older, newer)
	if got := n.claudeSessionFile(pid); got != resolved(t, want) {
		t.Fatalf("claudeSessionFile = %q, want newest %q", got, resolved(t, want))
	}
}

// A candidate spelling with a missing ".." component must be dropped rather
// than lexically cancelling the ".." and searching the parent directory.
func TestClaudeSessionFileFanoutSkipsUnresolvableParent(t *testing.T) {
	home := t.TempDir()
	// The decoy session really lives under <home>/sessions (one level above the
	// missing "gone" component that the ".." would cancel).
	decoy := writeFanoutSession(t, home, 9090, "home-sess", time.Time{})

	missingParent := filepath.Join(home, "gone") + string(os.PathSeparator) + ".."
	n, _ := fanoutTestNode(t, missingParent)
	n.home = home

	for _, dir := range n.claudeSessionSearchDirs() {
		if dir == home {
			t.Fatalf("unresolvable missing/.. root was resolved to %q and included", dir)
		}
	}
	if got := n.claudeSessionFile(9090); got == decoy {
		t.Fatalf("missing/.. candidate lexically cancelled and found %q", got)
	}
}
