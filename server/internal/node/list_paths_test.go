package node

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestListHomeAliasRefreshesAfterExpiry(t *testing.T) {
	root := t.TempDir()
	before, after := filepath.Join(root, "before"), filepath.Join(root, "after")
	for _, dir := range []string{before, after} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(root, "home")
	pointLink := func(target string) {
		t.Helper()
		if err := os.Remove(home); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Symlink(target, home); err != nil {
			t.Fatal(err)
		}
	}
	pointLink(before)
	var cache listHomeAlias
	now := time.Now()
	calls := 0
	lookup := func(path string) string {
		calls++
		return realHome(path)
	}
	first, err := localpath.EvalPathLinks(before)
	if err != nil {
		t.Fatal(err)
	}
	second, err := localpath.EvalPathLinks(after)
	if err != nil {
		t.Fatal(err)
	}
	if got := cache.resolve(home, now, lookup); got != first {
		t.Fatalf("initial home alias = %q, want %q", got, first)
	}
	pointLink(after)
	if got := cache.resolve(home, now.Add(listHomeAliasTTL-time.Nanosecond), lookup); got != first || calls != 1 {
		t.Fatalf("home alias before expiry = %q with %d resolutions, want %q with one", got, calls, first)
	}
	if got := cache.resolve(home, now.Add(listHomeAliasTTL), lookup); got != second || calls != 2 {
		t.Fatalf("home alias at expiry = %q with %d resolutions, want %q with two", got, calls, second)
	}
}

func TestListHomeAliasCachesEmptyResolution(t *testing.T) {
	var cache listHomeAlias
	now := time.Now()
	home := t.TempDir()
	calls := 0
	lookup := func(string) string {
		calls++
		return ""
	}
	cache.resolve(home, now, lookup)
	cache.resolve(home, now.Add(time.Second), lookup)
	if calls != 1 {
		t.Fatalf("resolved an unchanged home %d times before expiry, want one", calls)
	}
}

func TestCodexListPassSkipsPathLookupsWithEmptyBlocklist(t *testing.T) {
	n := &Node{home: t.TempDir(), codices: newCodexRegistry()}
	pass := newCodexListPass()
	calls := 0
	pass.evalPath = func(path string) (string, error) {
		calls++
		return filepath.EvalSymlinks(path)
	}
	for range 3 {
		for _, home := range []string{n.codexHome(), filepath.Join(n.home, "other")} {
			if n.codexDirBlockedIn(home, pass) {
				t.Fatalf("empty blocklist denied %q", home)
			}
		}
	}
	if calls != 0 {
		t.Fatalf("empty blocklist made %d path lookups, want 0", calls)
	}
}

func TestCodexListPassRefreshesDefaultHomeBetweenRounds(t *testing.T) {
	n := &Node{home: t.TempDir(), codices: newCodexRegistry()}
	before, after, legacy := t.TempDir(), t.TempDir(), t.TempDir()
	n.codices.config.LegacyHome = canonicalCodexHome(legacy, n.home)
	n.codices.blockedDirs = []string{before, after, legacy}
	defaultHome := n.codexHome()
	pointLink := func(target string) {
		t.Helper()
		if err := os.Remove(defaultHome); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Symlink(target, defaultHome); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}
	for _, target := range []string{before, after} {
		pointLink(target)
		pass := newCodexListPass()
		calls := 0
		pass.evalPath = func(path string) (string, error) {
			if path == defaultHome {
				calls++
			}
			return filepath.EvalSymlinks(path)
		}
		for range 3 {
			for _, dir := range []string{before, after, legacy} {
				want := dir != target && dir != legacy
				if got := n.codexDirBlockedIn(dir, pass); got != want || got != n.codexDirBlocked(dir) {
					t.Fatalf("block decision for %q with default %q = %t, want %t", dir, target, got, want)
				}
			}
		}
		if calls != 1 {
			t.Fatalf("resolved the default home %d times in one round, want one", calls)
		}
	}
}

func TestListPassSharesGuestPathsAcrossSessionChecks(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	roomRoot := t.TempDir()
	const roomID = "11111111-1111-4111-8111-111111111111"
	roomCwd := filepath.Join(roomRoot, roomID)
	nestedCwd := filepath.Join(roomCwd, "nested")
	if err := os.MkdirAll(nestedCwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(n.dir, "guest-meeting")
	if err := os.Symlink(roomRoot, rootLink); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	newPass := func() *codexListPass {
		pass := newCodexListPass()
		pass.evalPath = func(path string) (string, error) {
			calls[path]++
			return filepath.EvalSymlinks(path)
		}
		return pass
	}
	pass := newPass()
	for _, cwd := range []string{roomCwd, nestedCwd, roomCwd} {
		if !n.roomStateIn(sessionState{Cwd: cwd}, pass) {
			t.Fatalf("%q was not recognized as a room", cwd)
		}
		guest, room, _, _, _ := n.guestSessionInfoLookup("", cwd, false, pass)
		if !guest || !room {
			t.Fatalf("guest lookup for %q returned guest=%t, room=%t", cwd, guest, room)
		}
	}
	for _, path := range []string{rootLink, roomCwd, nestedCwd} {
		if calls[path] != 1 {
			t.Errorf("resolved %q %d times in one pass, want one", path, calls[path])
		}
	}
	if err := os.Remove(rootLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), rootLink); err != nil {
		t.Fatal(err)
	}
	if n.roomStateIn(sessionState{Cwd: roomCwd}, newPass()) || calls[rootLink] != 2 {
		t.Fatalf("new pass did not follow the retargeted room root, resolutions: %d", calls[rootLink])
	}
}

// A session's own record is checked with the pass too: every row of the list asks for it, and without the pass each one
// resolved the state roots' links again.
func TestGuestLookupChecksTheSessionRecordWithThePass(t *testing.T) {
	n, _, home := herdrNode(t)
	roomRoot := t.TempDir()
	const roomID = "11111111-1111-4111-8111-111111111111"
	roomCwd := mkdir(t, filepath.Join(roomRoot, roomID))
	rootLink := filepath.Join(n.dir, "guest-meeting")
	if err := os.Symlink(roomRoot, rootLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	n.state.put(sidA, sessionState{Cwd: roomCwd})
	n.state.put(sidB, sessionState{Cwd: mkdir(t, filepath.Join(home, "project"))})

	pass := newCodexListPass()
	resolved := map[string]int{}
	pass.evalPath = func(path string) (string, error) {
		resolved[path]++
		return filepath.EvalSymlinks(path)
	}
	for range 3 {
		if guest, room, _, _, _ := n.guestSessionInfoLookup(sidA, "", false, pass); !guest || !room {
			t.Fatalf("room session = guest %t, room %t, want both", guest, room)
		}
		if guest, _, _, _, _ := n.guestSessionInfoLookup(sidB, "", false, pass); guest {
			t.Fatal("an ordinary session was taken for a guest")
		}
	}
	if resolved[rootLink] != 1 {
		t.Fatalf("resolved the room root %d times in one pass, want one", resolved[rootLink])
	}

	allocs := testing.AllocsPerRun(20, func() { n.guestSessionInfoLookup(sidB, "", false, pass) })
	fresh := testing.AllocsPerRun(20, func() { n.guestSessionInfoLookup(sidB, "", false, nil) })
	if allocs*4 > fresh {
		t.Fatalf("a lookup the pass has answered allocates %.0f times, %.0f without a pass: the session record is not using it", allocs, fresh)
	}
}

func BenchmarkGuestLookupInListPass(b *testing.B) {
	home := b.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState()}
	cwd := filepath.Join(home, "work", "project")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		b.Fatal(err)
	}
	n.state.put(sidB, sessionState{Cwd: cwd})
	b.ReportAllocs()
	for b.Loop() {
		pass := newCodexListPass()
		for range 300 {
			n.guestSessionInfoLookup(sidB, cwd, false, pass)
		}
	}
}

func TestListPassAssistantChecks(t *testing.T) {
	n, _, home := herdrNode(t)
	t.Setenv("PERSONA_HOME", n.dir)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, "agy"))
	cwd := mkdir(t, filepath.Join(home, "project"))
	room := mkdir(t, filepath.Join(n.dir, "guest-meeting", sidB))
	const oldID, recentID = "agy-" + agyTestID, "agy-" + agyOtherTestID
	now := time.Now()
	for _, id := range []string{oldID, recentID} {
		n.state.put(id, sessionState{Cwd: cwd, Launcher: agyAgent})
	}
	n.modes[recentID] = sessionModes{Mode: proto.ModePlan}
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID
	n.runtimes.setSessions(h, []proto.Session{
		{SessionID: oldID, Agent: agyAgent, SourceKind: proto.SourceRuntime, Cwd: cwd, Status: proto.StatusDone, UpdatedAt: now.Add(-2 * offlineWindow)},
		{SessionID: recentID, Agent: agyAgent, SourceKind: proto.SourceRuntime, Cwd: cwd, Status: proto.StatusDone, UpdatedAt: now, PermissionMode: proto.ModeBypass},
	})
	writeTranscript(t, home, cwd, sidA, now.Add(-time.Hour), `{"type":"custom-title","customTitle":"Stopped work"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`+strings.Repeat("done ", 600)+`"}]}}`)
	n.state.put(sidA, sessionState{Cwd: room})

	// A held lock makes a non-assistant row view only. Keep the external process scan out of the fixture.
	n.agyOutside.at, n.agyOutside.scan = now.Add(time.Hour), map[string]agyHolder{}
	sweep := agyPresenceLockSweep
	agyPresenceLockSweep = func(paths []string) []agyLockState {
		states := make([]agyLockState, len(paths))
		for i := range states {
			states[i] = agyLockHeld
		}
		return states
	}
	t.Cleanup(func() { agyPresenceLockSweep = sweep })

	plain := byID(n.sessionListIn(t.Context(), false, nil))
	if row := plain[recentID]; plain[oldID].SessionID != oldID || row.PermissionMode != proto.ModeBypass || row.ReadOnlyReason != proto.ReadOnlyAgyTerminal {
		t.Fatalf("nil pass did not retain the old row and project the recent runtime as view only: old=%+v, recent=%+v", plain[oldID], row)
	}
	if row := plain[sidA]; row.Status != proto.StatusOffline || row.ReadOnlyReason != "" || row.Capabilities == nil || row.Capabilities.Terminal {
		t.Fatalf("nil pass did not treat the offline row as an assistant: %+v", row)
	}

	pass := newCodexListPass()
	pass.evalPath = func(path string) (string, error) {
		if path == cwd {
			return room, nil
		}
		return filepath.EvalSymlinks(path)
	}
	// Reverse the answer for the offline row so decorateIn leaves it eligible for markStoppedIn.
	pass.guestDirs().seen[guestDirKey{name: "guest-meeting", cwd: room}] = false
	if n.runtimeAssistant(recentID) || !n.runtimeAssistantIn(recentID, pass) {
		t.Fatal("the runtime row should only be an assistant with the pass")
	}
	rows := byID(n.sessionListIn(t.Context(), false, pass))
	if _, kept := rows[oldID]; kept {
		t.Error("the old quiet assistant survived the list bound")
	}
	if mode := rows[recentID].PermissionMode; mode != proto.ModePlan {
		t.Errorf("runtime permission mode = %q, want the assistant's mode %q", mode, proto.ModePlan)
	}
	if row := rows[recentID]; row.ReadOnlyReason != "" || row.Capabilities != nil {
		t.Errorf("the exit sweep made the recent assistant view only: %+v", row)
	}
	if row := rows[sidA]; row.Status != proto.StatusOffline || row.ReadOnlyReason != stoppedReason || row.Capabilities == nil || !row.Capabilities.Terminal {
		t.Errorf("the pass's ordinary offline row did not get stopped capabilities: %+v", row)
	}
}

func TestListPassAssistantChecksResolvePathsOnce(t *testing.T) {
	n, home := testNodeBeforePrepareHome(t)
	n.hosts = herdrHosts(nil)
	t.Setenv("PERSONA_HOME", n.dir)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, "agy"))
	before, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	after := t.TempDir()
	legacy := mkdir(t, filepath.Join(home, compat.StateDir, "guest-meeting"))
	if err := os.Symlink(before, n.dir); err != nil {
		t.Fatal(err)
	}
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID
	now := time.Now()
	var runtimes, stopped []proto.Session
	paths := []string{n.dir, filepath.Dir(legacy), legacy, filepath.Join(n.dir, "guest-meeting"), filepath.Join(before, "guest-meeting")}
	for i := range 3 {
		id := fmt.Sprintf("11111111-1111-4111-8111-%012d", i)
		cwd := mkdir(t, filepath.Join(before, "guest-meeting", id))
		paths = append(paths, cwd)
		for _, sid := range []string{id, "agy-" + id} {
			n.state.put(sid, sessionState{Cwd: cwd})
		}
		runtimes = append(runtimes, proto.Session{SessionID: "agy-" + id, Agent: agyAgent, Status: proto.StatusDone, UpdatedAt: now})
		stopped = append(stopped, proto.Session{SessionID: id, Agent: "claude", Status: proto.StatusOffline})
	}
	n.runtimes.setSessions(h, runtimes)
	calls := map[string]int{}
	newPass := func() *codexListPass {
		pass := newCodexListPass()
		pass.evalPath = func(path string) (string, error) {
			calls[path]++
			return filepath.EvalSymlinks(path)
		}
		return pass
	}
	pass := newPass()
	for range 3 {
		rows := n.boundQuietAgyAssistantsIn(slices.Clone(runtimes), now, pass)
		if len(rows) != len(runtimes) {
			t.Fatalf("the quiet bound kept %d of %d recent runtime rows", len(rows), len(runtimes))
		}
		for i := range rows {
			if !n.runtimeAssistantIn(rows[i].SessionID, pass) {
				t.Fatalf("%q was not recognized as an assistant", rows[i].SessionID)
			}
			row := stopped[i]
			n.markStoppedIn(&row, pass)
			if row.Capabilities != nil {
				t.Errorf("marked the room's offline row stopped: %+v", row)
			}
		}
		n.markAgyExitedIn(rows, pass)
	}
	for _, path := range paths {
		if calls[path] != 1 {
			t.Errorf("resolved %q %d times in one pass, want once", path, calls[path])
		}
	}
	if err := os.Remove(n.dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(after, n.dir); err != nil {
		t.Fatal(err)
	}
	id := runtimes[0].SessionID
	if !n.runtimeAssistantIn(id, pass) || n.runtimeAssistantIn(id, newPass()) || calls[n.dir] != 2 {
		t.Fatalf("the new pass did not follow the retargeted state root, resolutions: %d", calls[n.dir])
	}
}

func TestListPassAssistantChecksForkableRuntime(t *testing.T) {
	n, _, home := herdrNode(t)
	t.Setenv("PERSONA_HOME", n.dir)
	room := mkdir(t, filepath.Join(n.dir, "guest-meeting", sidB))
	cwd := mkdir(t, filepath.Join(home, "project"))
	const id = "paseo-" + sidA
	now := time.Now()
	path := writeTranscript(t, home, cwd, sidA, now, `{"type":"custom-title","customTitle":"Runtime work"}`)
	n.setPath(sidA, path)
	n.state.put(id, sessionState{Cwd: room})
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, proto.EnginePaseo
	h.setTranscripts(map[string]string{id: sidA})
	n.runtimes.setSessions(h, []proto.Session{
		{SessionID: id, SourceKind: proto.SourceRuntime, Agent: "claude", Cwd: cwd, Status: proto.StatusDone, UpdatedAt: now},
	})

	if row := byID(n.sessionListIn(t.Context(), false, nil))[id]; row.SessionID != id || row.CanFork {
		t.Fatalf("nil pass should list the room runtime without fork: %+v", row)
	}
	// Make the same pass-local answer visible to the assistant check and the later guest check.
	pass := newCodexListPass()
	pass.guestDirs().seen[guestDirKey{name: "guest-meeting", cwd: room}] = false
	if row := byID(n.sessionListIn(t.Context(), false, pass))[id]; row.SessionID != id || !row.CanFork {
		t.Fatalf("the pass's ordinary transcript-backed runtime should be forkable: %+v", row)
	}
}

func TestListPassGuestDirCanFork(t *testing.T) {
	n, _, home := herdrNode(t)
	t.Setenv("PERSONA_HOME", n.dir)
	physicalHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	guestRoot := filepath.Join(physicalHome, ".persona", "guest")
	first := mkdir(t, filepath.Join(guestRoot, "First", "Work"))
	second := mkdir(t, filepath.Join(guestRoot, "Second", "Work"))
	alias := filepath.Join(guestRoot, "Alias")
	if err := os.Symlink(filepath.Dir(first), alias); err != nil {
		t.Fatal(err)
	}
	ordinary := mkdir(t, filepath.Join(home, "project"))

	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, proto.EnginePaseo
	now := time.Now()
	transcripts := map[string]string{}
	var sessions []proto.Session
	for _, tc := range []struct{ transcriptID, cwd string }{
		{sidA, filepath.Join(alias, "Work")},
		{sidB, second},
		{sidC, ordinary},
	} {
		id := "paseo-" + tc.transcriptID
		// All transcripts are ordinary, so the guest decision comes from the session's cwd.
		path := writeTranscript(t, home, ordinary, tc.transcriptID, now, `{"type":"custom-title","customTitle":"Runtime work"}`)
		n.setPath(tc.transcriptID, path)
		n.state.put(id, sessionState{Cwd: tc.cwd})
		transcripts[id] = tc.transcriptID
		sessions = append(sessions, proto.Session{
			SessionID: id, SourceKind: proto.SourceRuntime, Agent: "claude", Cwd: tc.cwd, Status: proto.StatusDone, UpdatedAt: now,
		})
	}
	h.setTranscripts(transcripts)
	n.runtimes.setSessions(h, sessions)

	plain := byID(n.sessionListIn(t.Context(), false, nil))
	pass := newCodexListPass()
	cached := byID(n.sessionListIn(t.Context(), false, pass))
	for _, s := range sessions {
		id := s.SessionID
		want := s.Cwd == ordinary
		if old, got := plain[id], cached[id]; old.SessionID != id || got.SessionID != id || old.CanFork != want || got.CanFork != want {
			t.Errorf("%s: without pass present=%t CanFork=%t, with pass present=%t CanFork=%t, want both present with CanFork=%t",
				id, old.SessionID == id, old.CanFork, got.SessionID == id, got.CanFork, want)
		}
	}
	// The clean walk stops at Alias. Only the resolved walk reaches First/Work.
	for _, key := range []struct{ dir, part string }{{guestRoot, "Alias"}, {filepath.Dir(first), filepath.Base(first)}} {
		if !pass.diskNames.Cached(key.dir, key.part) {
			t.Errorf("list pass did not memoize %q in %q", key.part, key.dir)
		}
	}
}

func TestListPassAssistantChecksDeletedTranscript(t *testing.T) {
	n, _, home := herdrNode(t)
	t.Setenv("PERSONA_HOME", n.dir)
	cwd := mkdir(t, filepath.Join(n.dir, "assistant"))
	now := time.Now()
	path := writeTranscript(t, home, cwd, sidA, now.Add(-time.Hour), `{"type":"custom-title","customTitle":"Assistant work"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`+strings.Repeat("done ", 600)+`"}]}}`)
	parent := filepath.Dir(path)
	stamp := func(at time.Time) {
		t.Helper()
		if err := os.Chtimes(parent, at, at); err != nil {
			t.Fatal(err)
		}
	}
	stamp(now.Add(-time.Hour))
	row := func(pass *codexListPass) proto.Session {
		t.Helper()
		s := byID(n.sessionListIn(t.Context(), false, pass))[sidA]
		if s.Status != proto.StatusOffline {
			t.Fatalf("expected the cached offline row, got %+v", s)
		}
		return s
	}
	at := now.Add(time.Hour) // past the directory's settle window, without waiting
	warm, _ := countedPollExistsPass(t, n, at)
	if s := row(warm); s.ReadOnlyReason != "" || s.Capabilities == nil || s.Capabilities.Terminal {
		t.Fatalf("before deletion the row should be an assistant: %+v", s)
	}
	hit, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, hit) || calls[path] != 0 {
		t.Fatalf("expected a warm existence-cache hit, got %d file probes", calls[path])
	}

	// Keep the offline inventory snapshot in place so the next list still has a stopped row to check.
	// herdrNode's cleanup resets offlineCache so the timestamp can't leak into other tests.
	offlineCache.Lock()
	offlineCache.at = at
	offlineCache.Unlock()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	stamp(now.Add(-time.Minute))
	next, calls := countedPollExistsPass(t, n, at.Add(time.Second))
	got, want := row(next), row(nil)
	if got.ReadOnlyReason != stoppedReason || got.Capabilities == nil || !got.Capabilities.Terminal || calls[path] != 1 {
		t.Fatalf("next poll did not mark the stale inventory row stopped after one file probe: row=%+v, probes=%d", got, calls[path])
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("row after deletion differs from the nil-pass list\n got %+v\nwant %+v", got, want)
	}
}

func TestListPassRefreshesScopePathsBetweenRounds(t *testing.T) {
	before, after := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(before, link); err != nil {
		t.Fatal(err)
	}
	// A missing leaf uses the existing ancestor with its link followed.
	path := filepath.Join(link, "assistant")
	pass := newCodexListPass()
	calls := map[string]int{}
	pass.evalPath = func(path string) (string, error) {
		calls[path]++
		return filepath.EvalSymlinks(path)
	}
	first := sessionScopePath(filepath.Join(before, "assistant"))
	if got := sessionScopePathIn(path, pass); got != first {
		t.Fatalf("scope path = %q, want %q", got, first)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(after, link); err != nil {
		t.Fatal(err)
	}
	if got := sessionScopePathIn(path+string(filepath.Separator), pass); got != first {
		t.Fatalf("scope path in the same pass = %q, want %q", got, first)
	}
	if got := pass.realPath(path); got != first || calls[path] != 1 || calls[link] != 1 {
		t.Fatalf("real path = %q, want %q with one lookup each of the path and its parent, got %d and %d", got, first, calls[path], calls[link])
	}
	second := sessionScopePath(filepath.Join(after, "assistant"))
	if got := sessionScopePathIn(path, newCodexListPass()); got != second {
		t.Fatalf("scope path in a new pass = %q, want %q", got, second)
	}
}

func TestCodexListPassSharesRolloutStatsWithSort(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout.jsonl")
	compressed := path + ".zst"
	older := filepath.Join(root, "older.jsonl")
	for _, file := range []string{compressed, older} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := os.Chtimes(older, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	newPass := func() *codexListPass {
		pass := newCodexListPass()
		pass.statPath = func(path string) (os.FileInfo, error) {
			calls[path]++
			return os.Stat(path)
		}
		return pass
	}
	pass := newPass()
	for range 2 {
		if got, err := resolveCodexRolloutPath(path, pass); err != nil || got != compressed {
			t.Fatalf("rollout path = %q, %v, want %q", got, err, compressed)
		}
	}
	// Stat must see the caller's spelling, including a separator that may require a directory.
	withSeparator := compressed + string(filepath.Separator)
	_, _ = pass.stat(withSeparator)
	if calls[withSeparator] != 1 {
		t.Fatalf("stat calls for %q = %d, want one", withSeparator, calls[withSeparator])
	}
	if err := os.Remove(compressed); err != nil {
		t.Fatal(err)
	}
	if got := newestFirstIn([]string{older, compressed}, pass)[0]; got != compressed {
		t.Fatalf("newest rollout = %q, want %q from the same pass", got, compressed)
	}
	for _, file := range []string{path, compressed, older} {
		if calls[file] != 1 {
			t.Errorf("stat for %q called %d times in one pass, want one", file, calls[file])
		}
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveCodexRolloutPath(path, newPass()); err != nil || got != path || calls[path] != 2 {
		t.Fatalf("rollout in a new pass = %q, %v with %d stats, want %q with two", got, err, calls[path], path)
	}
}

func TestCodexListPassSharesInitialDirectoryStamps(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "archived_sessions")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pass := newCodexListPass()
	calls := 0
	pass.statPath = func(path string) (os.FileInfo, error) {
		if path == dir {
			calls++
		}
		return os.Stat(path)
	}
	first := newMissLookIn(home, pass, false)
	if stamp := dirStampsIn([]string{dir}, pass)[0]; stamp != first.stamp[len(first.stamp)-1] || calls != 1 {
		t.Fatalf("initial stamp = %d with %d stats, want %d with one", stamp, calls, first.stamp[len(first.stamp)-1])
	}
	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(dir, at, at); err != nil {
		t.Fatal(err)
	}
	refreshed := newMissLookIn(home, pass, true)
	if stamp := refreshed.stamp[len(refreshed.stamp)-1]; stamp == first.stamp[len(first.stamp)-1] {
		t.Fatalf("renewed look reused the initial stamp %d", stamp)
	}
}
