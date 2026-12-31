package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

func countedPollExistsPass(t *testing.T, n *Node, at time.Time) (*listRound, map[string]int) {
	t.Helper()
	if !nodekit.PollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	pass := n.newPollRound()
	pass.fs.pollExistsAt = at
	calls := map[string]int{}
	pass.fs.statPath = func(path string) (os.FileInfo, error) {
		calls[path]++
		return os.Stat(path)
	}
	pass.fs.lstatPath = func(path string) (os.FileInfo, error) {
		calls[path]++
		return os.Lstat(path)
	}
	return pass, calls
}

func TestPollListPassWiring(t *testing.T) {
	n := &Node{}
	before := time.Now()
	poll := n.newPollRound()
	after := time.Now()
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if poll.fs.pollExists != &n.pollExists || poll.fs.lstatPath == nil ||
			poll.fs.pollDirNames != &n.pollDirNames || poll.fs.readDirNames == nil {
			t.Fatal("poll pass did not attach the node's filesystem caches and readers")
		}
		// A zero pass time would make every directory look unsettled, so the cache would never answer.
		if poll.fs.pollExistsAt.Before(before) || poll.fs.pollExistsAt.After(after) {
			t.Fatalf("poll pass time = %v, want between %v and %v", poll.fs.pollExistsAt, before, after)
		}
	} else if poll.fs.pollExists != nil || poll.fs.lstatPath != nil || poll.fs.pollDirNames != nil || poll.fs.readDirNames != nil {
		t.Fatal("poll pass enabled caching on a platform without directory change times")
	}
	direct := newListRound()
	if direct.fs.pollExists != nil || direct.fs.lstatPath != nil || direct.fs.pollDirNames != nil || direct.fs.readDirNames != nil {
		t.Fatal("ordinary list pass enabled poll filesystem caching")
	}
}

func countedPollDirNamesPass(t *testing.T, n *Node, at time.Time) (*listRound, map[string]int, map[string]int) {
	t.Helper()
	pass, stats := countedPollExistsPass(t, n, at)
	reads := map[string]int{}
	pass.fs.readDirNames = func(dir string) ([]string, error) {
		if stats[dir] != 1 {
			t.Fatalf("directory read started after %d stats, want one", stats[dir])
		}
		reads[dir]++
		return nodekit.ReadDirNames(dir)
	}
	return pass, stats, reads
}

func TestSubagentMetaPathsMatchGlob(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"agent-z.meta.json", "agent-.hidden.meta.json", ".agent-hidden.meta.json", "agent-a.meta.json", "agent-a.jsonl", "other.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	nested := filepath.Join(dir, "agent-dir.meta.json")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "agent-nested.meta.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The old Glob also interpreted the directory component as a pattern, including invalid syntax.
	if err := os.Mkdir(filepath.Join(dir, "["), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "[", "agent-literal.meta.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{}
	cold, warm := n.newPollRound(), n.newPollRound()
	cold.fs.pollExistsAt = time.Now().Add(time.Hour)
	warm.fs.pollExistsAt = cold.fs.pollExistsAt.Add(time.Second)
	for _, path := range []string{dir, filepath.Join(dir, "agent-*"), filepath.Join(dir, "["), dir + string(filepath.Separator) + "."} {
		want, _ := filepath.Glob(filepath.Join(path, "agent-*.meta.json"))
		for _, pass := range []*listRound{nil, newListRound(), cold, warm} {
			if got := subagentlife.MetaPaths(path, pass.files().dirNames); !slices.Equal(got, want) {
				t.Errorf("meta paths in %q = %q, want Glob order %q", path, got, want)
			}
		}
	}
}

func BenchmarkSubagentsListPass(b *testing.B) {
	if !nodekit.PollExistsOn {
		b.Skip("the poll cache requires directory change times")
	}
	const sessionCount = 20
	const agentsPerSession = 3
	const meta = `{"agentType":"Explore"}`
	root, err := filepath.Abs(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	type session struct {
		parent, dir string
	}
	var sessions [2 * sessionCount]session
	old := time.Now().Add(-time.Hour)
	for i := range sessions {
		parent := fmt.Sprintf("00000000-0000-4000-8000-%012x", i)
		path := filepath.Join(root, parent)
		dir := filepath.Join(path, "subagents")
		sessions[i] = session{parent: parent, dir: dir}
		if err := os.Mkdir(path, 0o700); err != nil {
			b.Fatal(err)
		}
		if i >= sessionCount {
			continue // This session has no subagents directory.
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		for agent := range agentsPerSession {
			writeSubagent(b, dir, fmt.Sprintf("a%d", agent), meta, time.Minute)
		}
		if err := os.Chtimes(dir, old, old); err != nil {
			b.Fatal(err)
		}
	}
	// Chtimes also updates ctime. Start the simulated poll clock after the directory stamps have settled.
	base := time.Now().Add(nodekit.PollExistsSettle + time.Minute)
	for _, mode := range []struct {
		name  string
		cache bool
	}{{"cache", true}, {"nocache", false}} {
		b.Run(mode.name, func(b *testing.B) {
			n := &Node{}
			newPass := func(at time.Time) *listRound {
				pass := n.newPollRound()
				pass.fs.pollExistsAt = at
				if !mode.cache {
					pass.fs.pollDirNames = nil
				}
				return pass
			}

			// Warm the directory, meta and transcript caches before b.Loop starts timing.
			pass := newPass(base)
			for i, s := range sessions {
				want := 0
				if i < sessionCount {
					want = agentsPerSession
				}
				got := subagentlife.List(s.parent, s.dir, pass.files().dirNames, nil)
				if len(got) != want {
					b.Fatalf("%s: listed %d subagents, want %d", s.dir, len(got), want)
				}
				for _, agent := range got {
					if agent.StartedAt.IsZero() {
						b.Fatalf("%s: no transcript start time for %s", s.dir, agent.ID)
					}
				}
			}
			if mode.cache && n.pollDirNames.Len() != sessionCount {
				b.Fatal("the warmup did not cache all subagent directories")
			}

			// Replay seconds 1 through 50 after warmup, keeping checkedAt at the warmup time
			// so each measured pass is within the 60-second cache lifetime, even after wrapping.
			round := 0
			for b.Loop() {
				pass := newPass(base.Add(time.Duration(round%50+1) * time.Second))
				for _, s := range sessions {
					subagentlife.List(s.parent, s.dir, pass.files().dirNames, nil)
				}
				round++
			}
		})
	}
}

func TestPollDirNamesDirectReads(t *testing.T) {
	for _, pass := range []*listRound{nil, newListRound()} {
		dir := filepath.Join(t.TempDir(), "subagents")
		if _, err := pass.files().dirNames(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing directory returned %v", err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		const name = "agent-a.meta.json"
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if names, err := pass.files().dirNames(dir); err != nil || !slices.Equal(names, []string{name}) {
			t.Fatalf("directory created after the first lookup returned (%q, %v)", names, err)
		}
	}
}

func TestPollDirNamesHitAndExpiry(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	const name = "agent-a.meta.json"
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		elapsed time.Duration
		reads   int
	}{
		{0, 1},
		{time.Second, 0},
		{nodekit.PollExistsMaxAge - time.Second, 0},
		{nodekit.PollExistsMaxAge, 1},
		{nodekit.PollExistsMaxAge + time.Second, 0},
		{nodekit.PollExistsMaxAge - time.Second, 1}, // A pass older than the last read cannot use it.
	} {
		pass, stats, reads := countedPollDirNamesPass(t, n, at.Add(tc.elapsed))
		got, err := pass.files().dirNames(dir)
		if err != nil || !slices.Equal(got, []string{name}) || stats[dir] != 1 || reads[dir] != tc.reads {
			t.Fatalf("at %v: names = (%q, %v) with %d stats and %d reads, want [%q] with one stat and %d reads",
				tc.elapsed, got, err, stats[dir], reads[dir], name, tc.reads)
		}
	}
}

func TestPollDirNamesOnlyCachesCleanAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	n := &Node{}
	at := time.Now().Add(time.Hour)
	for _, path := range []string{".", dir + string(filepath.Separator) + "."} {
		for round := range 2 {
			pass, _, reads := countedPollDirNamesPass(t, n, at.Add(time.Duration(round)*time.Second))
			if names, err := pass.files().dirNames(path); err != nil || len(names) != 0 || reads[path] != 1 {
				t.Fatalf("scan of %q returned (%q, %v) with %d reads, want no entries after one read", path, names, err, reads[path])
			}
		}
	}
	if n.pollDirNames.Len() != 0 {
		t.Fatal("a relative or unclean directory path was cached")
	}
}

func TestPollDirNamesDirectoryChanges(t *testing.T) {
	const first, second = "agent-a.meta.json", "agent-b.meta.json"
	for _, tc := range []struct {
		name   string
		change func(string) error
		want   []string
	}{
		{"create", func(dir string) error { return os.WriteFile(filepath.Join(dir, second), nil, 0o600) }, []string{first, second}},
		{"delete", func(dir string) error { return os.Remove(filepath.Join(dir, first)) }, nil},
		{"rename", func(dir string) error { return os.Rename(filepath.Join(dir, first), filepath.Join(dir, second)) }, []string{second}},
		{"replace_with_symlink", func(dir string) error {
			path := filepath.Join(dir, first)
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Symlink("missing-target", path)
		}, []string{first}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &Node{}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, first), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			// Keep the mutation visible even when two changes share a timestamp tick.
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(dir, old, old); err != nil {
				t.Fatal(err)
			}
			at := time.Now().Add(time.Hour)
			check := func(at time.Time, want []string, wantReads int) {
				t.Helper()
				pass, _, reads := countedPollDirNamesPass(t, n, at)
				got, err := pass.files().dirNames(dir)
				if err != nil || !slices.Equal(got, want) || reads[dir] != wantReads {
					t.Fatalf("names = (%q, %v) with %d reads, want %q with %d reads", got, err, reads[dir], want, wantReads)
				}
			}
			check(at, []string{first}, 1)
			if err := tc.change(dir); err != nil {
				t.Fatal(err)
			}
			check(at.Add(time.Second), tc.want, 1) // The symlink has the same name, but must trigger a reread.
			check(at.Add(2*time.Second), tc.want, 0)
		})
	}
}

func TestPollDirNamesUnsettled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mtime  time.Duration
		change func(os.FileInfo) time.Time
	}{
		{"mtime", time.Hour, os.FileInfo.ModTime},
		{"ctime", -time.Hour, fileChangeTime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &Node{}
			dir := t.TempDir()
			mtime := time.Now().Add(tc.mtime)
			if err := os.Chtimes(dir, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatal(err)
			}
			changed := tc.change(info)
			check := func(age time.Duration, want []string, wantReads int) {
				t.Helper()
				pass, stats, reads := countedPollDirNamesPass(t, n, changed.Add(age))
				// Model a filesystem reporting the same directory stamp after the change.
				pass.fs.statPath = func(path string) (os.FileInfo, error) {
					stats[path]++
					return info, nil
				}
				got, err := pass.files().dirNames(dir)
				if err != nil || !slices.Equal(got, want) || reads[dir] != wantReads {
					t.Fatalf("at %v: names = (%q, %v) with %d reads, want %q with %d reads", age, got, err, reads[dir], want, wantReads)
				}
			}
			check(nodekit.PollExistsSettle/2, nil, 1)
			const name = "agent-a.meta.json"
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			check(nodekit.PollExistsSettle, []string{name}, 1)
			if n.pollDirNames.Len() != 0 {
				t.Fatal("an unsettled directory was cached")
			}
			check(nodekit.PollExistsSettle+time.Second, []string{name}, 1)
			check(nodekit.PollExistsSettle+2*time.Second, []string{name}, 0)
		})
	}
}

func TestPollDirNamesPartialRead(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	want := []string{"agent-a.meta.json", "agent-b.meta.json"}
	for _, name := range want {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(time.Hour)
	pass, _, _ := countedPollDirNamesPass(t, n, at)
	read := pass.fs.readDirNames
	pass.fs.readDirNames = func(path string) ([]string, error) {
		names, err := read(path)
		if err != nil || !slices.Equal(names, want) {
			t.Fatalf("directory fixture returned (%q, %v), want %q", names, err, want)
		}
		return names[:1], os.ErrPermission
	}
	if got, err := pass.files().dirNames(dir); !slices.Equal(got, want[:1]) || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("partial read returned (%q, %v), want %q and the read error", got, err, want[:1])
	}
	if n.pollDirNames.Len() != 0 {
		t.Fatal("a partial read was cached")
	}
	pass, _, reads := countedPollDirNamesPass(t, n, at.Add(time.Second))
	if got, err := pass.files().dirNames(dir); !slices.Equal(got, want) || err != nil || reads[dir] != 1 {
		t.Fatalf("next pass returned (%q, %v) after %d reads, want %q after one read", got, err, reads[dir], want)
	}
}

func TestPollExistsCacheMissingParentIsPassLocal(t *testing.T) {
	n := &Node{}
	dir := filepath.Join(t.TempDir(), "codex-app-history")
	path := filepath.Join(dir, "thread.jsonl")
	at := time.Now().Add(time.Hour)
	pass, calls := countedPollExistsPass(t, n, at)
	if _, err := pass.files().pathPresence(path); err != os.ErrNotExist || calls[dir] != 1 || calls[path] != 0 {
		t.Fatalf("missing parent lookup returned %v with %d parent stats and %d file probes", err, calls[dir], calls[path])
	}

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pass.files().pathPresence(path); err != os.ErrNotExist || calls[dir] != 1 || calls[path] != 0 {
		t.Fatal("the same pass did not reuse the missing parent stat")
	}
	next, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, next.files()) || calls[dir] != 1 || calls[path] != 1 {
		t.Fatalf("the next pass missed the new file or made %d parent stats and %d file probes, want one each", calls[dir], calls[path])
	}
}

func TestPollExistsCacheDirectoryChanges(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	zst := path + ".zst"
	staged := filepath.Join(t.TempDir(), "staged")
	now := time.Now()
	mtime := now.Add(-time.Hour)

	check := func(want string) {
		t.Helper()
		// Give each mutation a distinct mtime even on a filesystem with coarse timestamps.
		mtime = mtime.Add(time.Minute)
		if err := os.Chtimes(dir, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			pass, _ := countedPollExistsPass(t, n, now.Add(time.Hour))
			got, err := resolveCodexRolloutPath(path, pass.files())
			if got != want || (want == "" && !errors.Is(err, os.ErrNotExist)) || (want != "" && err != nil) {
				t.Fatalf("rollout = (%q, %v), want %q", got, err, want)
			}
		}
	}
	check("")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check(path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := os.WriteFile(staged, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, path); err != nil {
		t.Fatal(err)
	}
	check(path)
	if err := os.WriteFile(zst, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(zst)
	if err := os.Remove(zst); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestPollExistsCacheDirectoryChangeTime(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(dir, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctime := fileChangeTime(before)
	if ctime.IsZero() {
		t.Skip("directory change time is unavailable")
	}
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass.files()) {
		t.Fatal("could not warm the cache")
	}
	pass, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass.files()) || calls[path] != 0 {
		t.Fatal("the unchanged directory did not yield a cache hit")
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the directory change time to advance", func() bool {
		if err := os.Chtimes(dir, before.ModTime(), before.ModTime()); err != nil {
			t.Fatal(err)
		}
		after, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
			t.Fatal("directory identity or modification time changed")
		}
		return fileChangeTime(after).After(ctime)
	})
	pass, calls = countedPollExistsPass(t, n, at)
	if transcriptFileExistsIn(path, pass.files()) || calls[path] != 1 {
		t.Fatalf("changed ctime did not reveal deletion with one file lookup, got %d lookups", calls[path])
	}
}

func TestPollExistsCacheMaxAge(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	present := filepath.Join(dir, "present.jsonl")
	missing := filepath.Join(dir, "missing.jsonl")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	check := func(elapsed time.Duration, wantPresent, wantMissing bool, wantCalls int) {
		t.Helper()
		pass, calls := countedPollExistsPass(t, n, at.Add(elapsed))
		stat := pass.fs.statPath
		pass.fs.statPath = func(path string) (os.FileInfo, error) {
			if path == dir {
				return dirInfo, nil // Model a filesystem whose directory stamp stays fixed when entries change.
			}
			return stat(path)
		}
		if got := transcriptFileExistsIn(present, pass.files()); got != wantPresent || calls[present] != wantCalls {
			t.Errorf("at %v original file presence = %t with %d lookups, want %t with %d", elapsed, got, calls[present], wantPresent, wantCalls)
		}
		if got := transcriptFileExistsIn(missing, pass.files()); got != wantMissing || calls[missing] != wantCalls {
			t.Errorf("at %v new file presence = %t with %d lookups, want %t with %d", elapsed, got, calls[missing], wantMissing, wantCalls)
		}
	}
	check(0, true, false, 1)
	if err := os.Remove(present); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(missing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check(59*time.Second, true, false, 0)
	check(60*time.Second, false, true, 1)
	check(61*time.Second, false, true, 0)
}

func TestPollExistsCacheRacyDirectory(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	mtime := time.Now().Add(time.Hour)
	if err := os.Chtimes(dir, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := dirInfo.ModTime().Add(nodekit.PollExistsSettle / 2)
	lookup := func() bool {
		pass, _ := countedPollExistsPass(t, n, at)
		pass.fs.statPath = func(path string) (os.FileInfo, error) {
			if path == dir {
				return dirInfo, nil // Simulate a filesystem reporting the same stamp for both mutations.
			}
			return os.Stat(path)
		}
		return transcriptFileExistsIn(path, pass.files())
	}
	if lookup() {
		t.Fatal("found the file before creation")
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !lookup() {
		t.Fatal("reused a missing result from a directory that changed within the racy window")
	}
}

func TestPollExistsCacheLookupErrors(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	denied := &os.PathError{Op: "stat", Path: path, Err: os.ErrPermission}
	pass.fs.lstatPath = func(string) (os.FileInfo, error) { return nil, os.ErrPermission }
	pass.fs.statPath = func(p string) (os.FileInfo, error) {
		if p == path {
			return nil, denied
		}
		return os.Stat(p)
	}
	if got, err := resolveCodexRolloutPath(path, pass.files()); got != "" || err != denied {
		t.Fatalf("lookup after permission error = (%q, %v), want original error", got, err)
	}

	pass, _ = countedPollExistsPass(t, n, at)
	pass.fs.statPath = func(p string) (os.FileInfo, error) {
		if p == dir {
			return nil, os.ErrPermission
		}
		return os.Stat(p)
	}
	if !transcriptFileExistsIn(path, pass.files()) {
		t.Fatal("directory stat error prevented a direct file lookup")
	}
	pass, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass.files()) || calls[path] != 1 {
		t.Fatalf("lookup after the error made %d file calls, want one successful call", calls[path])
	}
}

func TestPollExistsCacheSymlinksAndDirectLookups(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	link := filepath.Join(dir, "linked.jsonl")
	target := filepath.Join(t.TempDir(), "target")
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if transcriptFileExistsIn(link, pass.files()) {
		t.Fatal("dangling link counted as a transcript")
	}
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pass, _ = countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(link, pass.files()) || !fileExists(link) {
		t.Fatal("target creation remained invisible through the link")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	pass, _ = countedPollExistsPass(t, n, at)
	if transcriptFileExistsIn(link, pass.files()) || fileExists(link) || fileExists(dir) {
		t.Fatal("a dangling link or directory counted as a transcript")
	}
	if got, err := resolveCodexRolloutPath(dir, nil); got != dir || err != nil {
		t.Fatalf("direct rollout lookup changed its directory handling: (%q, %v)", got, err)
	}

	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pass, _ = countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass.files()) {
		t.Fatal("could not warm the poll cache")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if fileExists(path) || !transcriptFileExistsIn(path, pass.files()) {
		t.Fatal("a nil pass must observe deletion independently of the memoized poll")
	}
}

func TestPollExistsCacheSymlinkParent(t *testing.T) {
	n := &Node{}
	first, second := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "dirlink")
	path := filepath.Join(link, "rollout.jsonl")
	if err := os.WriteFile(filepath.Join(first, "rollout.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass.files()) {
		t.Fatal("could not warm the cache through the symlink")
	}
	pass, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass.files()) || calls[path] != 0 {
		t.Fatal("the unchanged symlink target did not yield a cache hit")
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	pass, calls = countedPollExistsPass(t, n, at)
	if transcriptFileExistsIn(path, pass.files()) || calls[path] != 1 {
		t.Fatalf("repointed symlink did not reveal the missing file with one lookup, got %d lookups", calls[path])
	}
}

func TestPollExistsCacheBound(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	path := func(i int) string { return filepath.Join(dir, fmt.Sprintf("%d.jsonl", i)) }
	for i := range nodekit.PollExistsMax + 1 {
		if transcriptFileExistsIn(path(i), pass.files()) {
			t.Fatal("found a missing file")
		}
	}
	if got := n.pollExists.Len(); got != nodekit.PollExistsMax {
		t.Fatalf("cache has %d entries, want %d", got, nodekit.PollExistsMax)
	}
	pass, calls := countedPollExistsPass(t, n, at)
	transcriptFileExistsIn(path(nodekit.PollExistsMax), pass.files())
	transcriptFileExistsIn(path(0), pass.files())
	if calls[path(nodekit.PollExistsMax)] != 0 || calls[path(0)] != 1 {
		t.Fatalf("recent and evicted file lookups made %d and %d calls, want 0 and 1", calls[path(nodekit.PollExistsMax)], calls[path(0)])
	}
}

func TestPollExistsCacheKeepsMetadataFresh(t *testing.T) {
	n := &Node{}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass.files()) {
		t.Fatal("could not warm the existence cache")
	}
	const next = "first and second"
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	pass, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass.files()) || calls[path] != 0 {
		t.Fatalf("existence lookup made %d file calls after a content-only change, want none", calls[path])
	}
	info, err := pass.files().stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(len(next)) || calls[path] != 1 {
		t.Fatalf("metadata observed size %d with %d stats, want %d with one stat", info.Size(), calls[path], len(next))
	}
}

func TestSessionListPollExistsCache(t *testing.T) {
	if !nodekit.PollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	noFakeCodexBus(t)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n := remoteTestNode(t)
	home := canonicalCodexHome(n.codexHome(), n.home)
	cwd := t.TempDir()
	now := time.Now()
	at := now.Add(time.Hour)
	const count = 300
	sources := make([]codexSource, 0, count)
	paginated := make(map[string]appdb.Thread, count)
	historyDir := n.codexAppHistoryDir()
	dirs := map[string]bool{historyDir: true}
	for i := range count {
		id := fmt.Sprintf("019a0000-0000-7000-8000-%012x", i+1)
		day := now.AddDate(0, 0, -1-i%3)
		written := day.Add(-time.Hour + time.Duration(i)*time.Second)
		writeRollout(t, n.home, id, cwd, day, written)
		dir := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
		path := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
		n.registerCanonicalCodex(home, id, path)
		sources = append(sources, codexSource{home: home, thread: id, path: path})
		paginated[id] = appdb.Thread{ID: id, RolloutPath: path, Paginated: true}
		dirs[dir] = true
	}
	// Keep the fixture on the per-row list path. Each paginated App history projection is absent on disk.
	primeCodexHome(n.codices.index, home, true, false, time.Hour)
	list := func(pass *listRound) []proto.Session {
		pass.rollouts.paginated[home] = paginated
		return n.sessionListIn(context.Background(), false, pass)
	}

	t.Run("missing_history_directory", func(t *testing.T) {
		if _, err := os.Stat(historyDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("history directory stat returned %v, want a missing directory", err)
		}
		pass, calls := countedPollExistsPass(t, n, at)
		if rows := list(pass); len(rows) != count {
			t.Fatalf("listed %d rows, want %d", len(rows), count)
		}
		if calls[historyDir] != 1 {
			t.Fatalf("missing history directory had %d stats, want one", calls[historyDir])
		}
		for _, src := range sources {
			if got := calls[n.codexAppHistoryFile(src)]; got != 0 {
				t.Fatalf("thread %s made %d history file probes under a missing directory, want zero", src.thread, got)
			}
		}
	})

	if err := os.MkdirAll(historyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var baseline string
	for round := range 4 {
		pass, calls := countedPollExistsPass(t, n, at)
		if round == 0 {
			pass.fs.pollExists = nil
		}
		rows := list(pass)
		if len(rows) != count {
			t.Fatalf("round %d listed %d rows, want %d", round, len(rows), count)
		}
		byThread := rowsByThread(rows)
		wantHistory := 1
		if round >= 2 {
			wantHistory = 0
		}
		for _, src := range sources {
			if row := byThread[src.thread]; row.Status != proto.StatusOffline || row.Rev == 0 {
				t.Fatalf("round %d: thread %s has status %q and revision %d", round, src.thread, row.Status, row.Rev)
			}
			if rollout, history := calls[src.path], calls[n.codexAppHistoryFile(src)]; rollout != 1 || history != wantHistory {
				t.Fatalf("round %d: rollout and App-history stats = %d and %d per thread, want 1 and %d", round, rollout, history, wantHistory)
			}
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		if round == 0 {
			baseline = string(raw)
		} else if string(raw) != baseline {
			t.Fatalf("round %d: session list changed with existence caching enabled", round)
		}
	}

	// Count existence probes in isolation. The whole list still needs the rollout's size and timestamp.
	for _, warm := range []bool{false, true} {
		pass, calls := countedPollExistsPass(t, n, at)
		wantFiles := 0
		if !warm {
			pass.fs.pollExists = nil
			wantFiles = 1
		}
		pass.rollouts.paginated[home] = paginated
		for _, src := range sources {
			if got, err := resolveCodexRolloutPath(src.path, pass.files()); got != src.path || err != nil {
				t.Fatalf("rollout = (%q, %v), want %q", got, err, src.path)
			}
			if got := n.codexAppHistoryPath(src, pass.rolloutFacts()); got != "" {
				t.Fatalf("found an unprojected App history: %q", got)
			}
			if rollout, history := calls[src.path], calls[n.codexAppHistoryFile(src)]; rollout != wantFiles || history != wantFiles {
				t.Fatalf("warm=%t: rollout and App-history probes = %d and %d per thread, want %d each", warm, rollout, history, wantFiles)
			}
		}
		if warm {
			for dir := range dirs {
				if calls[dir] != 1 {
					t.Fatalf("warm parent %q had %d stats, want one", dir, calls[dir])
				}
			}
		}
	}

	t.Run("rollout_growth", func(t *testing.T) {
		src := sources[0]
		pass, _ := countedPollExistsPass(t, n, at)
		before := rowsByThread(list(pass))[src.thread].Rev
		if before == 0 {
			t.Fatal("the original rollout revision is missing")
		}
		line := event("task_complete") + "\n"
		appendFile(t, src.path, line)

		pass, calls := countedPollExistsPass(t, n, at.Add(time.Second))
		if got, err := resolveCodexRolloutPath(src.path, pass.files()); got != src.path || err != nil || calls[src.path] != 0 {
			t.Fatalf("appended rollout lookup = (%q, %v) with %d file probes, want a cache hit", got, err, calls[src.path])
		}
		after := rowsByThread(list(pass))[src.thread].Rev
		if want := before + int64(len(line)); after != want || calls[src.path] != 1 {
			t.Fatalf("appended rollout revision = %d with %d file stats, want %d with one stat", after, calls[src.path], want)
		}
	})

	t.Run("offline_claude_deletion", func(t *testing.T) {
		const id = "11111111-0000-4000-8000-000000000001"
		dir := filepath.Join(n.home, ".claude", "projects", "-src-app")
		path := filepath.Join(dir, id+".jsonl")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeClaudeTranscript(t, dir, id, "check the list", nil, time.Hour)
		mtime := now.Add(-time.Hour)
		if err := os.Chtimes(dir, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		row := func(pass *listRound) (proto.Session, bool) {
			for _, s := range list(pass) {
				if s.SessionID == id {
					return s, true
				}
			}
			return proto.Session{}, false
		}
		forgetOfflineScan()
		pass, _ := countedPollExistsPass(t, n, at)
		if s, ok := row(pass); !ok || s.Agent != "claude" || s.Status != proto.StatusOffline {
			t.Fatal("the Claude transcript did not produce an offline row")
		}
		pass, calls := countedPollExistsPass(t, n, at)
		if got := n.transcriptPathIn(id, pass); got != path || calls[path] != 0 {
			t.Fatalf("Claude transcript path = %q with %d probes, want a cache hit for %q", got, calls[path], path)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		pass, calls = countedPollExistsPass(t, n, at.Add(time.Second))
		if got := n.transcriptPathIn(id, pass); got != "" || calls[path] != 1 {
			t.Fatalf("deleted Claude transcript path = %q with %d probes, want no path after one probe", got, calls[path])
		}

		// The offline inventory has a separate directory scan cache. Refresh it without waiting for its timer.
		forgetOfflineScan()
		if _, ok := row(pass); ok {
			t.Fatal("the deleted Claude transcript still has an offline row")
		}
	})
}
