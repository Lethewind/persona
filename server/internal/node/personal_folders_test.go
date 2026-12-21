package node

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
)

// All paths here are synthetic: home is a name that does not exist, and the git caches' readers are fakes, so nothing
// below touches a real folder (#29180). A read is scheduled synchronously (lookup marks its entry pending before the
// reader's goroutine starts), and sessionWorkspaceCwd records its answer before it returns, so the cache state right
// after a call says whether a read started: no test waits.
const fakeHome = "/nonexistent-home/example"

func TestInPersonalFolder(t *testing.T) {
	for _, tc := range []struct {
		goos, path string
		want       bool
	}{
		{"darwin", fakeHome + "/Documents/project", true},
		{"darwin", fakeHome + "/Downloads", true},
		{"darwin", fakeHome + "/Desktop/a/b", true},
		{"darwin", fakeHome + "/documents/project", true}, // case-insensitive volume
		{"darwin", fakeHome + "/./Documents//project", true},
		{"darwin", fakeHome + "/DocumentsArchive/project", false},
		{"darwin", fakeHome + "/src/project", false},
		{"darwin", fakeHome, false},
		{"darwin", "/nonexistent-home/other/Documents/x", false},
		{"darwin", fakeHome + "/../other/Documents", false},
		{"darwin", "Documents/project", false},
		{"linux", fakeHome + "/Documents/project", false},
		{"windows", fakeHome + "/Documents/project", false},
	} {
		if got := inPersonalFolder(tc.goos, fakeHome, tc.path); got != tc.want {
			t.Errorf("inPersonalFolder(%q, %q) = %v, want %v", tc.goos, tc.path, got, tc.want)
		}
		// The doctor's matcher names the same folders (protectedFolderTop), so the report and the list cannot drift.
		if tc.goos == "darwin" && tc.want != (protectedFolderTop(tc.path, fakeHome) != "") {
			t.Errorf("protectedFolderTop(%q) disagrees with inPersonalFolder", tc.path)
		}
	}
	if got := protectedFolderTop(fakeHome+"/documents/x", fakeHome); got != "Documents" {
		t.Errorf("protectedFolderTop names %q, want the stable name Documents", got)
	}
	if inPersonalFolder("darwin", "", fakeHome+"/Documents") {
		t.Error("no home: nothing is a personal folder")
	}
}

// fakeGitCaches are the caches withFakeGitCaches installed; the tests inspect them through the gitops seam.
var (
	fakeGitPlaces    *gitops.PlaceCache
	fakePhysicalDirs *gitops.PlaceCache
)

// withFakeGitCaches replaces both git caches with ones whose reader counts its calls.
func withFakeGitCaches(t *testing.T) *atomic.Int32 {
	t.Helper()
	var reads atomic.Int32
	read := func(cwd string) gitops.Place {
		reads.Add(1)
		return gitops.NewPlace(cwd, cwd, "main")
	}
	fakeGitPlaces = gitops.NewPlaceCache(read)
	fakePhysicalDirs = gitops.NewPlaceCache(read)
	t.Cleanup(gitops.SwapGitPlacesForTest(fakeGitPlaces))
	t.Cleanup(gitops.SwapPhysicalDirsForTest(fakePhysicalDirs))
	return &reads
}

// noReadScheduled fails t if either git cache started a read: an active reader or a pending entry.
func noReadScheduled(t *testing.T) {
	t.Helper()
	for name, c := range map[string]*gitops.PlaceCache{"gitPlaces": fakeGitPlaces, "physicalDirs": fakePhysicalDirs} {
		active, stalled, pending, _ := c.Counts()
		if active+stalled != 0 || pending != 0 {
			t.Fatalf("%s started a read (%d active, %d pending)", name, active+stalled, pending)
		}
	}
}

func TestOfflinePersonalFolderRowStartsNoRead(t *testing.T) {
	swap(t, &listGOOS, "darwin")
	reads := withFakeGitCaches(t)
	n := &Node{home: fakeHome}
	for _, cwd := range []string{"~/Documents/project", fakeHome + "/Downloads/x", fakeHome + "/Desktop"} {
		for _, status := range []string{proto.StatusOffline, proto.StatusInterrupted} {
			s := proto.Session{SessionID: "s", Cwd: cwd, Status: status, RepoRoot: "kept-by-host"}
			filled := false
			n.enrichListedWorkspace(&s, false, func() { filled = true })
			if filled {
				t.Fatalf("%s %s: optional enrichment ran", status, cwd)
			}
			if s.Cwd != cwd || s.RepoRoot != "kept-by-host" || s.WorkspaceCwd != "" {
				t.Fatalf("%s %s: row changed: %+v", status, cwd, s)
			}
		}
	}
	noReadScheduled(t)
	if _, _, _, gitEntries := fakeGitPlaces.Counts(); gitEntries != 0 {
		t.Fatal("a git place cache entry was created")
	}
	if _, _, _, physicalEntries := fakePhysicalDirs.Counts(); physicalEntries != 0 || len(n.workspaceDirs.entries) != 0 {
		t.Fatal("a cache entry was created")
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("cache readers ran %d times", got)
	}
}

// What an earlier read left (a live session in the same folder) still labels the offline row.
func TestOfflinePersonalFolderRowUsesCachedLabels(t *testing.T) {
	swap(t, &listGOOS, "darwin")
	reads := withFakeGitCaches(t)
	cwd := fakeHome + "/Documents/project"
	fakeGitPlaces.Seed(cwd, gitops.NewPlace(cwd, cwd, "feature"), time.Now().Add(-time.Hour))
	n := &Node{home: fakeHome}
	n.workspaceDirs.entries = map[string]workspaceDirectoryEntry{cwd: {cwd: cwd, at: time.Now().Add(-time.Hour)}}

	s := proto.Session{SessionID: "s", Cwd: cwd, Status: proto.StatusOffline}
	n.enrichListedWorkspace(&s, false, func() { t.Fatal("optional enrichment ran") })
	if s.WorkspaceCwd != cwd || s.RepoRoot != cwd || s.Worktree != cwd || s.Branch != "feature" {
		t.Fatalf("cached labels not applied: %+v", s)
	}
	noReadScheduled(t) // the stale entry was not refreshed
	if got := reads.Load(); got != 0 {
		t.Fatalf("a stale entry was refreshed (%d reads)", got)
	}
}

func TestListedWorkspaceEnrichedOutsideTheRule(t *testing.T) {
	for _, tc := range []struct {
		name, goos, cwd, status string
		live                    bool
	}{
		{"live row", "darwin", fakeHome + "/Documents/p", proto.StatusOffline, true},
		{"working row", "darwin", fakeHome + "/Documents/p", proto.StatusWorking, false},
		{"idle row", "darwin", fakeHome + "/Documents/p", proto.StatusIdle, false},
		{"ordinary folder", "darwin", fakeHome + "/src/p", proto.StatusOffline, false},
		{"other platform", "linux", fakeHome + "/Documents/p", proto.StatusOffline, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			swap(t, &listGOOS, tc.goos)
			n := &Node{home: fakeHome}
			s := proto.Session{SessionID: "s", Cwd: tc.cwd, Status: tc.status}
			filled := false
			n.enrichListedWorkspace(&s, tc.live, func() { filled = true })
			if !filled {
				t.Fatal("enrichment skipped")
			}
		})
	}
}

// codexProjectRow is an offline Codex App chat whose project is dir.
func codexProjectRow(id, dir, status string) proto.Session {
	return proto.Session{SessionID: id, Cwd: dir, Status: status, SpaceID: projectSpace + dir, SpaceKind: codexAppKind,
		SpaceName: "project"}
}

// The list's folder-space pass (joinFolderSpaces, after the per-row enrichment) does not read an offline row's personal
// folder either: the row keeps the space it named, unless a cached answer places it.
func TestJoinFolderSpacesReadsNoQuietFolder(t *testing.T) {
	swap(t, &listGOOS, "darwin")
	withFakeGitCaches(t)
	n := &Node{home: fakeHome}
	dir := fakeHome + "/Documents/project"
	list := []proto.Session{codexProjectRow("off", dir, proto.StatusOffline), codexProjectRow("int", dir, proto.StatusInterrupted)}
	for i := range list {
		n.enrichListedWorkspace(&list[i], false, func() { t.Fatal("enrichment ran") })
	}
	n.joinFolderSpaces(list, nil)
	if _, ok := n.workspaceDirs.entries[dir]; ok || len(n.workspaceDirs.entries) != 0 {
		t.Fatalf("joinFolderSpaces resolved the offline rows' folder: %v", n.workspaceDirs.entries)
	}
	for _, s := range list {
		if s.SpaceID != projectSpace+dir || s.SpaceName != "project" {
			t.Fatalf("%s: space changed: %q %q", s.SessionID, s.SpaceID, s.SpaceName)
		}
	}
	noReadScheduled(t)

	// A physical path an earlier read cached (here a different spelling) places the row, still without a read.
	real := fakeHome + "/Documents/Project-real"
	n.workspaceDirs.entries = map[string]workspaceDirectoryEntry{dir: {cwd: real, at: time.Now().Add(-time.Hour)}}
	cached := []proto.Session{codexProjectRow("off", dir, proto.StatusOffline)}
	n.joinFolderSpaces(cached, nil)
	if cached[0].SpaceID != projectSpace+real {
		t.Fatalf("cached folder not used: %q", cached[0].SpaceID)
	}
	if e := n.workspaceDirs.entries[dir]; e.cwd != real || time.Since(e.at) < time.Minute {
		t.Fatalf("the stale entry was refreshed: %+v", e)
	}
}

// Live rows, rows in other folders and other platforms still resolve their folder in joinFolderSpaces.
func TestJoinFolderSpacesResolvesOutsideTheRule(t *testing.T) {
	documents, src := fakeHome+"/Documents/project", fakeHome+"/src/project"
	for _, tc := range []struct {
		name, goos, dir, status string
		live                    bool
	}{
		{"live row", "darwin", documents, proto.StatusOffline, true},
		{"idle row", "darwin", documents, proto.StatusIdle, false},
		{"ordinary folder", "darwin", src, proto.StatusOffline, false},
		{"other platform", "linux", documents, proto.StatusOffline, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			swap(t, &listGOOS, tc.goos)
			n := &Node{home: fakeHome}
			var agents map[string]host.Agent
			if tc.live {
				agents = map[string]host.Agent{"s": {}}
			}
			n.joinFolderSpaces([]proto.Session{codexProjectRow("s", tc.dir, tc.status)}, agents)
			// The path does not exist, so the answer is "", but the lookup ran and was cached.
			if _, ok := n.workspaceDirs.entries[tc.dir]; !ok {
				t.Fatal("folder not resolved")
			}
		})
	}
}
