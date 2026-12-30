//go:build !node_shard || node_claude

package node

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func retainedClaudeDirs(t testing.TB) (*Node, []string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	dirs := []string{filepath.Join(home, ".claude"), filepath.Join(home, "profile1"), filepath.Join(home, "profile2")}
	for _, dir := range dirs {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	n := &Node{home: home, dir: filepath.Join(home, "node"), state: &stateFile{Sessions: map[string]sessionState{}}}

	n.claudeDirs = newTestClaudeDirs(n)
	testSetScan(n, func() map[int]claude.ProcEnv { return nil })
	testSetBlocked(n, []string{"~/unused"})
	for i := range 1000 {
		n.state.Sessions[strconv.Itoa(i)] = sessionState{ConfigDir: dirs[i%len(dirs)]}
	}
	return n, dirs
}

func TestClaudeDiscoveryResolvesDistinctDirectoriesOnce(t *testing.T) {
	n, dirs := retainedClaudeDirs(t)
	for range 2 {
		got := n.claudeDirsOwner().ExistingDirs()
		if len(got) != len(dirs) || got[0] != dirs[0] {
			t.Fatalf("directories %v, want %v", got, dirs)
		}
		for _, dir := range dirs {
			if !slices.Contains(got, dir) {
				t.Fatalf("directories %v missing %v", got, dir)
			}
		}
	}
}

func BenchmarkClaudeDiscoveryRetainedSessions(b *testing.B) {
	n, _ := retainedClaudeDirs(b)
	b.ReportAllocs()
	for b.Loop() {
		n.claudeDirsOwner().ConfigDirs()
	}
}

func TestClaudeDiscoverySeesDirectoryChangesImmediately(t *testing.T) {
	n, dirs := retainedClaudeDirs(t)
	profile := filepath.Join(n.home, "new-profile")
	contains := func(path string, want bool) {
		t.Helper()
		if got := n.claudeDirsOwner().ConfigDirs(); slices.Contains(got, path) != want {
			t.Fatalf("contains %s: want %v, got %v", path, want, got)
		}
	}
	testSetKnown(n, []string{profile})
	contains(profile, false)
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	contains(profile, true)
	testSetKnown(n, nil)
	contains(profile, false)
	n.claudeStartDir.Store(&profile)
	contains(profile, true)
	n.claudeStartDir.Store(nil)
	contains(profile, false)
	n.state.put("new", sessionState{ConfigDir: profile})
	contains(profile, true)
	testSetBlocked(n, []string{profile})
	contains(profile, false)
	testSetBlocked(n, nil)
	contains(profile, true)
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	contains(profile, false)
	contains(dirs[0], true)
}

func TestClaudeDiscoveryResolvesParentAfterSymlink(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	pid := os.Getpid()
	first, second := filepath.Join(home, "aaaaaaaa"), filepath.Join(home, "bbbbbbbb")
	for _, profile := range []string{first, second} {
		if err := os.MkdirAll(filepath.Join(profile, "subdir"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeClaudeConfigSession(t, profile, pid, filepath.Base(profile))
	}
	// A lexical join would read this session instead of following the link first.
	writeClaudeConfigSession(t, home, pid, "cccccccc")
	for _, tc := range []struct{ name, spelling string }{{"absolute", filepath.Join(home, "link")}, {"tilde", "~/link"}} {
		t.Run(tc.name, func(t *testing.T) {
			link := filepath.Join(home, "link")
			dir := tc.spelling + string(filepath.Separator) + ".."
			n := &Node{home: home, dir: filepath.Join(home, "node")}

			n.claudeDirs = newTestClaudeDirs(n)

			testSetScan(n, func() map[int]claude.ProcEnv { return map[int]claude.ProcEnv{pid: {ConfigDir: dir}} })
			for _, profile := range []string{first, second} {
				if err := os.Symlink(filepath.Join(profile, "subdir"), link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				got := liveSessionID(t, n, pid)
				byPID := readClaudeSessionID(n.claudeDirsOwner().SessionFile(pid))
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				if want := filepath.Base(profile); got != want || byPID != want {
					t.Fatalf("with %q pointing to %q, session list returned %q and PID lookup returned %q", dir, profile, got, byPID)
				}
			}
		})
	}
}

// The default remains eligible. A different profile whose spelling cleans to the same path can still be blocked.
func TestClaudeDiscoveryBlocksDistinctParentSpelling(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	profile := filepath.Join(home, "profile")
	subdir := filepath.Join(profile, "subdir")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "link")
	if err := os.Symlink(subdir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	n := &Node{home: home, dir: filepath.Join(home, "node")}

	n.claudeDirs = newTestClaudeDirs(n)

	testSetScan(n, func() map[int]claude.ProcEnv { return nil })
	testSetKnown(n, []string{link + string(filepath.Separator) + ".."})
	testSetBlocked(n, []string{profile})
	if got := n.claudeDirsOwner().ConfigDirs(); !slices.Equal(got, []string{home}) {
		t.Fatalf("blocking the profile should leave just the default %q, got %v", home, got)
	}
}

func TestClaudeDiscoveryMissingDefaultWithParent(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "gone") + string(filepath.Separator) + ".."
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	n := &Node{home: home, dir: filepath.Join(home, "node")}

	n.claudeDirs = newTestClaudeDirs(n)

	pid := os.Getpid()
	writeClaudeConfigSession(t, home, pid, "cccccccc")
	if got := n.claudeDirsOwner().ConfigDirs(); !slices.Equal(got, []string{dir}) {
		t.Fatalf("missing default fallback = %v, want %q", got, dir)
	}
	if got, byPID := liveSessionID(t, n, pid), readClaudeSessionID(n.claudeDirsOwner().SessionFile(pid)); got != "" || byPID != "" {
		t.Fatalf("missing default: live list returned %q and PID lookup returned %q", got, byPID)
	}
}

func temporaryClaudeDiscoveryNode(t *testing.T) (*Node, string, string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	tempRoot := filepath.Join(home, "tmp")
	for _, dir := range []string{tempRoot, filepath.Join(home, ".claude", "projects")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	usageTempRootsAre(t, tempRoot)
	n := &Node{home: home, dir: filepath.Join(home, "node"),
		state: &stateFile{Sessions: map[string]sessionState{}}}
	return n, home, tempRoot
}

func completeEmptyClaudeScan(n *Node) {
	testSetScan(n, func() map[int]claude.ProcEnv { return nil })
	testSetScanChecked(n, nil)

}

func incompleteClaudeScan(n *Node) {
	testSetScan(n, nil)
	testSetScanChecked(n, func() (map[int]claude.ProcEnv, bool) { return nil, false })

}

// A complete scan with no live claude expires automatic and remembered roots under temporary storage. Explicit and
// non-temporary roots stay, and discovery still resolves real paths only once.
func TestClaudeDiscoveryOmitsExpiredTemporaryRoots(t *testing.T) {
	n, home, tempRoot := temporaryClaudeDiscoveryNode(t)
	auto := claudeRoot(t, filepath.Join(tempRoot, "auto"))
	historical := claudeRoot(t, filepath.Join(tempRoot, "historical"))
	explicit := claudeRoot(t, filepath.Join(tempRoot, "explicit"))
	nonTemporary := claudeRoot(t, filepath.Join(home, "work", "claude"))
	testSeedFound(n, []string{auto})
	testSetKnown(n, []string{historical, explicit, nonTemporary}, &[]string{explicit})
	completeEmptyClaudeScan(n)

	got := n.claudeDirsOwner().ExistingDirs()
	for _, gone := range []string{auto, historical} {
		if slices.Contains(got, gone) {
			t.Fatalf("expired temporary root %s retained in %v", gone, got)
		}
	}
	for _, kept := range []string{explicit, nonTemporary} {
		if !slices.Contains(got, kept) {
			t.Fatalf("root %s omitted from %v", kept, got)
		}
	}
}

// A live claude naming the root through a symlink keeps it, as does an explicit configuration that uses the alias.

// Another discovery source makes the root ambiguous, and an older hub's mixed list cannot say which roots the user
// configured: both stay.
func TestClaudeDiscoveryKeepsAmbiguousTemporaryRoots(t *testing.T) {
	t.Run("another source", func(t *testing.T) {
		n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
		root := claudeRoot(t, filepath.Join(tempRoot, "session"))
		n.state.Sessions["s"] = sessionState{ConfigDir: root}
		completeEmptyClaudeScan(n)
		if got := n.claudeDirsOwner().ExistingDirs(); !slices.Contains(got, root) {
			t.Fatalf("session temporary root omitted: %v", got)
		}
	})
	t.Run("older hub", func(t *testing.T) {
		n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
		root := claudeRoot(t, filepath.Join(tempRoot, "remembered"))
		testSetKnown(n, []string{root})
		completeEmptyClaudeScan(n)
		if got := n.claudeDirsOwner().ExistingDirs(); !slices.Contains(got, root) {
			t.Fatalf("older hub's temporary root omitted: %v", got)
		}
	})
}

func TestClaudeDiscoveryKeepsTemporaryRootWhenScanIncomplete(t *testing.T) {
	n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
	root := claudeRoot(t, filepath.Join(tempRoot, "unknown"))
	testSetKnown(n, []string{root}, &[]string{})
	incompleteClaudeScan(n)
	if got := n.claudeDirsOwner().ExistingDirs(); !slices.Contains(got, root) {
		t.Fatalf("root omitted on an incomplete scan: %v", got)
	}
}

// node.configure carries the new explicit subset additively: an explicit temporary root stays, while the same mixed
// list with an empty explicit subset is filtered after a complete scan.
func TestNodeConfigureCarriesExplicitClaudeDirs(t *testing.T) {
	n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
	root := claudeRoot(t, filepath.Join(tempRoot, "configured"))
	completeEmptyClaudeScan(n)
	if _, err := request(t, n, "node.configure", map[string]any{
		"machine_id":         "m1",
		"claude_dirs":        []string{root},
		"claude_config_dirs": []string{root},
	}); err != nil {
		t.Fatal(err)
	}
	if got := n.claudeDirsOwner().ExistingDirs(); !slices.Contains(got, root) {
		t.Fatalf("explicit temporary root omitted: %v", got)
	}
	if _, err := request(t, n, "node.configure", map[string]any{
		"machine_id":         "m1",
		"claude_dirs":        []string{root},
		"claude_config_dirs": []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if got := n.claudeDirsOwner().ExistingDirs(); slices.Contains(got, root) {
		t.Fatalf("automatic temporary root retained: %v", got)
	}
}

// A partial node.configure leaves every omitted section untouched, while an explicit
// empty list clears the section. The same pointer and omission semantics as a full handoff.
func TestPartialConfigureKeepsEarlierSettings(t *testing.T) {
	n, _ := testNode(t)
	testHarness(n)
	dir := filepath.Join(t.TempDir(), "blocked")
	filters := []proto.AgentFilter{{Extension: "ext-a"}}

	if _, err := request(t, n, "node.configure", map[string]any{
		"agent_filters":       filters,
		"agent_dirs_blocked":  []string{dir},
		"claude_live_replies": true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(n.listPolicy.Filters()) != 1 || n.listPolicy.Filters()[0].Extension != "ext-a" {
		t.Fatalf("agent filters = %+v, want ext-a", n.listPolicy.Filters())
	}
	if !n.claudeDirsOwner().AgentPathBlocked(dir) {
		t.Fatalf("blocked agent dirs do not include %s", dir)
	}

	// A later partial call names one unrelated section; the earlier sections stay.
	if _, err := request(t, n, "node.configure", map[string]any{
		"claude_start_dir": filepath.Join(t.TempDir(), "claude"),
	}); err != nil {
		t.Fatal(err)
	}
	if len(n.listPolicy.Filters()) != 1 || n.listPolicy.Filters()[0].Extension != "ext-a" {
		t.Fatalf("omitted agent_filters were reset: %+v", n.listPolicy.Filters())
	}
	if !n.claudeDirsOwner().AgentPathBlocked(dir) {
		t.Fatalf("omitted agent_dirs_blocked were reset: %s is not blocked", dir)
	}

	// An explicit empty list is a clear, not an omission.
	if _, err := request(t, n, "node.configure", map[string]any{
		"agent_filters": []proto.AgentFilter{},
	}); err != nil {
		t.Fatal(err)
	}
	if len(n.listPolicy.Filters()) != 0 {
		t.Fatalf("explicit empty agent_filters = %+v, want cleared", n.listPolicy.Filters())
	}
	if !n.claudeDirsOwner().AgentPathBlocked(dir) {
		t.Fatalf("an omitted agent_dirs_blocked changed after another section cleared filters: %s is not blocked", dir)
	}
}

// Changing the machine id revokes the connection's terminal output and only then publishes
// the new id through the transcript machine value. Removing the RevokeAll call leaves the
// reserved viewer attached and fails this test.
func TestMachineChangeDetachesOutputViewers(t *testing.T) {
	n, _ := testNode(t)
	oldMachine := "m-old"
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": oldMachine}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transcript.LocalMachine.Store("") })

	u := outputLease(n, localOutputSecret(3))
	n.peer = rpc.New("n", io.Discard)
	installLocalOutputWatch(t.Context(), n, u.WatchID)
	viewer := localOutputSocket(t, t.Context(), n, u.Nonce)
	viewer.pending(t)
	// Repeating the same machine id changes nothing and leaves the viewer attached.
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": oldMachine}); err != nil {
		t.Fatal(err)
	}
	if !applyTerminalOutput(t.Context(), n, u, true) {
		t.Fatal("same machine id detached the output viewer")
	}
	viewer.admitted(t, u)

	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "m-new"}); err != nil {
		t.Fatal(err)
	}

	viewer.closed(t) // the terminal output viewer does not stay attached after the machine id changed
	if got, _ := transcript.LocalMachine.Load().(string); got != "m-new" {
		t.Fatalf("transcript machine = %q, want m-new after the change", got)
	}
}
