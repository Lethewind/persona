//go:build !node_shard || node_claude

package node

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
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
	n := &Node{home: home, dir: filepath.Join(home, "node"), cdirs: newClaudeDirs(), state: &stateFile{Sessions: map[string]sessionState{}}}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.setBlockedClaudeDirs([]string{"~/unused"})
	for i := range 1000 {
		n.state.Sessions[strconv.Itoa(i)] = sessionState{ConfigDir: dirs[i%len(dirs)]}
	}
	return n, dirs
}

func TestClaudeDiscoveryResolvesDistinctDirectoriesOnce(t *testing.T) {
	n, dirs := retainedClaudeDirs(t)
	for range 2 {
		calls := map[string]int{}
		got := n.discoverClaudeDirs(func(path string) (string, error) {
			calls[path]++
			return filepath.EvalSymlinks(path)
		})
		if len(got) != len(dirs) || got[0] != dirs[0] || len(calls) != len(dirs) {
			t.Fatalf("directories %v, calls %v", got, calls)
		}
		for _, dir := range dirs {
			if calls[dir] != 1 || !slices.Contains(got, dir) {
				t.Fatalf("directories %v, calls %v", got, calls)
			}
		}
	}
}

func BenchmarkClaudeDiscoveryRetainedSessions(b *testing.B) {
	n, _ := retainedClaudeDirs(b)
	b.ReportAllocs()
	for b.Loop() {
		n.claudeConfigDirs()
	}
}

func TestClaudeDiscoverySeesDirectoryChangesImmediately(t *testing.T) {
	n, dirs := retainedClaudeDirs(t)
	profile := filepath.Join(n.home, "new-profile")
	contains := func(path string, want bool) {
		t.Helper()
		if got := n.claudeConfigDirs(); slices.Contains(got, path) != want {
			t.Fatalf("contains %s: want %v, got %v", path, want, got)
		}
	}
	n.setKnownClaudeDirs([]string{profile})
	contains(profile, false)
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	contains(profile, true)
	n.setKnownClaudeDirs(nil)
	contains(profile, false)
	n.claudeStartDir.Store(&profile)
	contains(profile, true)
	n.claudeStartDir.Store(nil)
	contains(profile, false)
	n.state.put("new", sessionState{ConfigDir: profile})
	contains(profile, true)
	n.setBlockedClaudeDirs([]string{profile})
	contains(profile, false)
	n.setBlockedClaudeDirs(nil)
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
			n := &Node{home: home, dir: filepath.Join(home, "node"), cdirs: newClaudeDirs()}
			n.cdirs.scan = func() map[int]procEnv { return map[int]procEnv{pid: {ConfigDir: dir}} }
			for _, profile := range []string{first, second} {
				if err := os.Symlink(filepath.Join(profile, "subdir"), link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				got := liveSessionID(t, n, pid)
				byPID := readClaudeSessionID(n.claudeSessionFile(pid))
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
	n := &Node{home: home, dir: filepath.Join(home, "node"), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.setKnownClaudeDirs([]string{link + string(filepath.Separator) + ".."})
	n.setBlockedClaudeDirs([]string{profile})
	if got := n.claudeConfigDirs(); !slices.Equal(got, []string{home}) {
		t.Fatalf("blocking the profile should leave just the default %q, got %v", home, got)
	}
}

func TestClaudeDiscoveryMissingDefaultWithParent(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "gone") + string(filepath.Separator) + ".."
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	n := &Node{home: home, dir: filepath.Join(home, "node")}
	pid := os.Getpid()
	writeClaudeConfigSession(t, home, pid, "cccccccc")
	if got := n.claudeConfigDirs(); !slices.Equal(got, []string{dir}) {
		t.Fatalf("missing default fallback = %v, want %q", got, dir)
	}
	if got, byPID := liveSessionID(t, n, pid), readClaudeSessionID(n.claudeSessionFile(pid)); got != "" || byPID != "" {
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
	n := &Node{home: home, dir: filepath.Join(home, "node"), cdirs: newClaudeDirs(),
		state: &stateFile{Sessions: map[string]sessionState{}}}
	return n, home, tempRoot
}

func completeEmptyClaudeScan(n *Node) {
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.cdirs.scanChecked = nil
	n.cdirs.scanned = time.Time{}
}

func incompleteClaudeScan(n *Node) {
	n.cdirs.scan = nil
	n.cdirs.scanChecked = func() (map[int]procEnv, bool) { return nil, false }
	n.cdirs.scanned = time.Time{}
}

// A complete scan with no live claude expires automatic and remembered roots under temporary storage. Explicit and
// non-temporary roots stay, and discovery still resolves real paths only once.
func TestClaudeDiscoveryOmitsExpiredTemporaryRoots(t *testing.T) {
	n, home, tempRoot := temporaryClaudeDiscoveryNode(t)
	auto := claudeRoot(t, filepath.Join(tempRoot, "auto"))
	historical := claudeRoot(t, filepath.Join(tempRoot, "historical"))
	explicit := claudeRoot(t, filepath.Join(tempRoot, "explicit"))
	nonTemporary := claudeRoot(t, filepath.Join(home, "work", "claude"))
	n.cdirs.mu.Lock()
	n.cdirs.found = []string{auto}
	n.cdirs.mu.Unlock()
	n.setKnownClaudeDirsWithExplicit([]string{historical, explicit, nonTemporary}, &[]string{explicit})
	completeEmptyClaudeScan(n)

	got := n.discoverClaudeDirs(filepath.EvalSymlinks)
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

// A temporary root first hidden by a fresh scan stays hidden while that fresh snapshot is reused; after the 30-second
// window, a normal scan sees the process that started in the meantime.
func TestClaudeDiscoveryRefreshesBeforeHidingTemporaryRoot(t *testing.T) {
	n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
	root := claudeRoot(t, filepath.Join(tempRoot, "restarted"))
	n.setKnownClaudeDirsWithExplicit([]string{root}, &[]string{})
	scans, live := 0, false
	n.cdirs.scan = nil
	scan := func() (map[int]procEnv, bool) {
		scans++
		if live {
			return map[int]procEnv{4242: {ConfigDir: root}}, true
		}
		return nil, true
	}
	n.cdirs.scanChecked = scan
	n.cdirs.scanCheckedFresh = scan
	n.cdirs.scanned = time.Time{}
	listed := func() (bool, int) {
		for _, dir := range n.listClaudeDirs() {
			if sameDir(dir.Path, root) {
				return true, dir.Running
			}
		}
		return false, 0
	}
	if got := n.discoverClaudeDirs(filepath.EvalSymlinks); slices.Contains(got, root) {
		t.Fatalf("expired temporary root retained: %v", got)
	}
	if scans != 2 {
		t.Fatalf("discovery used the 30-second scan cache: scans %d", scans)
	}
	if ok, _ := listed(); ok {
		t.Fatal("settings list retained a root discovery hid")
	}

	live = true // it starts after the fresh scan, inside the fresh snapshot's cache window
	if got := n.discoverClaudeDirs(filepath.EvalSymlinks); slices.Contains(got, root) {
		t.Fatalf("the fresh scan was not reused: %v (scans %d)", got, scans)
	}
	if scans != 2 {
		t.Fatalf("a second forced scan ran inside the cache: scans %d", scans)
	}
	n.cdirs.mu.Lock()
	n.cdirs.scanned = time.Now().Add(-claudeScanEvery - time.Second)
	n.cdirs.mu.Unlock()
	if got := n.discoverClaudeDirs(filepath.EvalSymlinks); !slices.Contains(got, root) {
		t.Fatalf("the post-cache scan did not see the live temporary root: %v (scans %d)", got, scans)
	}
	if ok, running := listed(); !ok || running != 1 {
		t.Fatalf("settings list live root after cache expiry: present %v, running %d (scans %d)", ok, running, scans)
	}
}

// Forced expiration must use the fresh scanner even though production installs the normal scanner in scanChecked.
// The two results differ here: a stale normal scan would hide the root, while the fresh scan sees its live process.
func TestClaudeDiscoveryForcedExpirationUsesFreshScanner(t *testing.T) {
	n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
	root := claudeRoot(t, filepath.Join(tempRoot, "fresh"))
	n.setKnownClaudeDirsWithExplicit([]string{root}, &[]string{})
	n.cdirs.scan = nil
	normalCalls, freshCalls := 0, 0
	n.cdirs.scanChecked = func() (map[int]procEnv, bool) {
		normalCalls++
		return nil, true
	}
	n.cdirs.scanCheckedFresh = func() (map[int]procEnv, bool) {
		freshCalls++
		return map[int]procEnv{4242: {ConfigDir: root}}, true
	}
	n.cdirs.scanned = time.Time{}
	if got := n.discoverClaudeDirs(filepath.EvalSymlinks); !slices.Contains(got, root) {
		t.Fatalf("forced scan hid a root the fresh scanner saw: %v", got)
	}
	if normalCalls != 1 || freshCalls != 1 {
		t.Fatalf("normal/fresh scans = %d/%d, want 1/1", normalCalls, freshCalls)
	}
}

// A live claude naming the root through a symlink keeps it, as does an explicit configuration that uses the alias.
func TestClaudeDiscoveryKeepsLiveAndExplicitTemporaryAliases(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit bool
	}{
		{"live", false},
		{"explicit", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
			root := claudeRoot(t, filepath.Join(tempRoot, "root"))
			alias := filepath.Join(n.home, "alias")
			if err := os.Symlink(root, alias); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			var explicit []string
			if tc.explicit {
				explicit = []string{alias}
				completeEmptyClaudeScan(n)
			} else {
				n.cdirs.scan = func() map[int]procEnv {
					return map[int]procEnv{4242: {ConfigDir: alias}}
				}
				n.cdirs.scanChecked = nil
				n.cdirs.scanned = time.Time{}
			}
			n.setKnownClaudeDirsWithExplicit([]string{root}, &explicit)
			got := n.discoverClaudeDirs(filepath.EvalSymlinks)
			if !slices.Contains(got, root) && !slices.Contains(got, alias) {
				t.Fatalf("temporary root through %s omitted: %v", alias, got)
			}
		})
	}
}

// Another discovery source makes the root ambiguous, and an older hub's mixed list cannot say which roots the user
// configured: both stay.
func TestClaudeDiscoveryKeepsAmbiguousTemporaryRoots(t *testing.T) {
	t.Run("another source", func(t *testing.T) {
		n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
		root := claudeRoot(t, filepath.Join(tempRoot, "session"))
		n.state.Sessions["s"] = sessionState{ConfigDir: root}
		completeEmptyClaudeScan(n)
		if got := n.discoverClaudeDirs(filepath.EvalSymlinks); !slices.Contains(got, root) {
			t.Fatalf("session temporary root omitted: %v", got)
		}
	})
	t.Run("older hub", func(t *testing.T) {
		n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
		root := claudeRoot(t, filepath.Join(tempRoot, "remembered"))
		n.setKnownClaudeDirs([]string{root})
		completeEmptyClaudeScan(n)
		if got := n.discoverClaudeDirs(filepath.EvalSymlinks); !slices.Contains(got, root) {
			t.Fatalf("older hub's temporary root omitted: %v", got)
		}
	})
}

func TestClaudeDiscoveryKeepsTemporaryRootWhenScanIncomplete(t *testing.T) {
	n, _, tempRoot := temporaryClaudeDiscoveryNode(t)
	root := claudeRoot(t, filepath.Join(tempRoot, "unknown"))
	n.setKnownClaudeDirsWithExplicit([]string{root}, &[]string{})
	incompleteClaudeScan(n)
	if got := n.discoverClaudeDirs(filepath.EvalSymlinks); !slices.Contains(got, root) {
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
	if got := n.discoverClaudeDirs(filepath.EvalSymlinks); !slices.Contains(got, root) {
		t.Fatalf("explicit temporary root omitted: %v", got)
	}
	if _, err := request(t, n, "node.configure", map[string]any{
		"machine_id":         "m1",
		"claude_dirs":        []string{root},
		"claude_config_dirs": []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if got := n.discoverClaudeDirs(filepath.EvalSymlinks); slices.Contains(got, root) {
		t.Fatalf("automatic temporary root retained: %v", got)
	}
}
