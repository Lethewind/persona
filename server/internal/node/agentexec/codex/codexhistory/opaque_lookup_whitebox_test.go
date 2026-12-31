package codexhistory

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
)

// opaqueRemoteRaw mirrors node.remoteRaw used by the root transcript suites.
const opaqueRemoteRaw = "11111111-2222-3333-4444-555555555555"

// writeOpaqueRollout writes one rollout under <home>/sessions/YYYY/MM/DD with
// the same session_meta first line and timestamps as the node-root helper.
func writeOpaqueRollout(t *testing.T, home, id, cwd string, day, written time.Time, events ...string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `"}}`}
	lines = append(lines, events...)
	p := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, written, written); err != nil {
		t.Fatal(err)
	}
}

// opaqueTestHomes reproduces the root test's legacy/other-home layout: the
// node's legacy home is <nodeHome>/.codex while the configured home is
// <base>/.codex, a different path, so its identity is the opaque c0de- form.
func opaqueTestHomes(t *testing.T) (legacy, home string) {
	t.Helper()
	resolveDir := func(dir string) string {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return real
		}
		return dir
	}
	nodeHome := resolveDir(t.TempDir())
	base := resolveDir(t.TempDir())
	legacy = codexhome.CanonicalHome(filepath.Join(nodeHome, ".codex"), nodeHome, nil)
	home = codexhome.CanonicalHome(filepath.Join(base, ".codex"), nodeHome, nil)
	return legacy, home
}

func newOpaqueTestLookup(clock func() time.Time, glob func(string) ([]string, error)) (*OpaqueLookup, map[string]opaqueEntry) {
	opts := []OpaqueOption{}
	if clock != nil {
		opts = append(opts, WithOpaqueClock(clock))
	}
	if glob != nil {
		opts = append(opts, WithOpaqueGlob(glob))
	}
	lookup := NewOpaqueLookup(opts...)
	return lookup, lookup.cache
}

func opaqueRolloutPath(t *testing.T, home, id string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range matches {
		if codexrewrite.RolloutID(p) == id {
			return p
		}
	}
	return ""
}

// TestOldCodexOpaqueTranscriptArchiveInvalidatesMiss is the exact-name move of
// the node-root test; only the *Node assembly is replaced by the typed lookup.
func TestOldCodexOpaqueTranscriptArchiveInvalidatesMiss(t *testing.T) {
	legacy, home := opaqueTestHomes(t)
	const raw = "aaaaaaaa-0000-4000-8000-000000000001"
	id := codexhome.SourceID(home, raw, legacy)
	lookup, _ := newOpaqueTestLookup(nil, nil)
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }
	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != "" {
		t.Fatalf("missing lookup = %q", got)
	}

	// Creating this file in an old day does not change the recent-day stamps. Moving it into archived_sessions does.
	old := time.Now().AddDate(0, 0, -30)
	writeOpaqueRollout(t, home, raw, "/wanted", old, old)
	from := opaqueRolloutPath(t, home, raw)
	if from == "" {
		t.Fatal("written rollout not globbed")
	}
	archived := filepath.Join(home, "archived_sessions", filepath.Base(from))
	if err := os.MkdirAll(filepath.Dir(archived), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, archived); err != nil {
		t.Fatal(err)
	}
	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != archived {
		t.Fatalf("lookup after archiving = %q, want %q", got, archived)
	}
}

func TestOldCodexOpaqueTranscriptHitCacheBoundsRepeatedScans(t *testing.T) {
	legacy, home := opaqueTestHomes(t)
	old := time.Now().AddDate(0, 0, -30)
	writeOpaqueRollout(t, home, opaqueRemoteRaw, "/wanted", old, old)
	path := opaqueRolloutPath(t, home, opaqueRemoteRaw)
	id := codexhome.SourceID(home, opaqueRemoteRaw, legacy)

	calls := 0
	realGlob := filepath.Glob
	lookup, _ := newOpaqueTestLookup(nil, func(pattern string) ([]string, error) {
		calls++
		return realGlob(pattern)
	})
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }

	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != path {
		t.Fatalf("first lookup = %q, want %q", got, path)
	}
	first := calls
	if first == 0 {
		t.Fatal("the first hit did not inspect the home")
	}
	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != path {
		t.Fatalf("cached lookup = %q, want %q", got, path)
	}
	if calls != first {
		t.Fatalf("unchanged hit globbed again: %d -> %d", first, calls)
	}

	// A cached path is still checked on every call. Its disappearance triggers a fresh lookup, not a stale answer.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != "" {
		t.Fatalf("lookup after removing the cached path = %q, want missing", got)
	}
	if calls <= first {
		t.Fatal("a missing cached path did not trigger a fresh lookup")
	}
}

func TestResolveCacheDisabledBypassesReadsAndStillRemembersPositiveHit(t *testing.T) {
	legacy, home := opaqueTestHomes(t)
	old := time.Now().AddDate(0, 0, -30)
	writeOpaqueRollout(t, home, opaqueRemoteRaw, "/wanted", old, old)
	path := opaqueRolloutPath(t, home, opaqueRemoteRaw)
	if path == "" {
		t.Fatal("written rollout not globbed")
	}
	id := codexhome.SourceID(home, opaqueRemoteRaw, legacy)

	calls := 0
	realGlob := filepath.Glob
	lookup, cache := newOpaqueTestLookup(nil, func(pattern string) ([]string, error) {
		calls++
		return realGlob(pattern)
	})
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }

	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != path {
		t.Fatalf("warm-up lookup = %q, want %q", got, path)
	}
	warm := calls
	if got := lookup.Resolve(id, legacy, []string{home}, scan, false); got != path {
		t.Fatalf("lookup with cache reads disabled = %q, want %q", got, path)
	}
	if calls == warm {
		t.Fatal("cacheEnabled=false reused the cached positive answer")
	}
	if _, ok := cache[id]; !ok {
		t.Fatal("a positive hit must be remembered even when cache reads are disabled")
	}
	afterDisabled := calls
	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != path {
		t.Fatalf("lookup after the disabled-cache hit = %q, want %q", got, path)
	}
	if calls != afterDisabled {
		t.Fatal("the positive entry written while cache was disabled was not reused")
	}

	missing := codexhome.SourceID(home, "aaaaaaaa-0000-4000-8000-000000000000", legacy)
	if got := lookup.Resolve(missing, legacy, []string{home}, scan, false); got != "" {
		t.Fatalf("missing lookup with cache disabled = %q", got)
	}
	if _, ok := cache[missing]; ok {
		t.Fatal("cacheEnabled=false stored a negative answer")
	}
}

func TestResolveUnavailableHomeSuppressesMissButRemembersLaterPositiveHit(t *testing.T) {
	legacy, good := opaqueTestHomes(t)
	bad := t.TempDir()
	old := time.Now().AddDate(0, 0, -30)
	writeOpaqueRollout(t, good, opaqueRemoteRaw, "/wanted", old, old)
	path := opaqueRolloutPath(t, good, opaqueRemoteRaw)
	if path == "" {
		t.Fatal("written rollout not globbed")
	}
	id := codexhome.SourceID(good, opaqueRemoteRaw, legacy)
	missing := codexhome.SourceID(good, "aaaaaaaa-0000-4000-8000-000000000000", legacy)

	cases := []struct {
		name       string
		homes      []string
		enabled    bool
		failInScan bool
	}{
		// The node omits a home it skipped before the lookup, so only the later
		// available home remains and cacheEnabled is false.
		{name: "skipped before scan", homes: []string{good}, enabled: false},
		// A home can also fail while the scanner probes it; later homes are
		// still searched.
		{name: "fails during scan", homes: []string{bad, good}, enabled: true, failInScan: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookup, cache := newOpaqueTestLookup(nil, nil)
			badScanned := false
			scan := func(h string) ([]string, bool) {
				if tc.failInScan && h == bad {
					badScanned = true
					return nil, true
				}
				return lookup.ScanPatterns(h), false
			}

			if got := lookup.Resolve(id, legacy, tc.homes, scan, tc.enabled); got != path {
				t.Fatalf("later-home hit = %q, want %q", got, path)
			}
			if _, ok := cache[id]; !ok {
				t.Fatal("the later-home positive hit was not cached")
			}
			if got := lookup.Resolve(missing, legacy, tc.homes, scan, tc.enabled); got != "" {
				t.Fatalf("missing lookup = %q", got)
			}
			if _, ok := cache[missing]; ok {
				t.Fatal("a home was unavailable, so the negative answer must not be cached")
			}
			if tc.failInScan && !badScanned {
				t.Fatal("the unavailable home was not scanned")
			}
		})
	}
}

func TestOldCodexOpaqueTranscriptMissCacheBoundsRepeatedScans(t *testing.T) {
	legacy, home := opaqueTestHomes(t)
	id := codexhome.SourceID(home, opaqueRemoteRaw, legacy)

	calls := 0
	realGlob := filepath.Glob
	lookup, cache := newOpaqueTestLookup(nil, func(pattern string) ([]string, error) {
		calls++
		return realGlob(pattern)
	})
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }

	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != "" {
		t.Fatalf("missing lookup = %q", got)
	}
	first := calls
	if first == 0 {
		t.Fatal("the first miss did not inspect the home")
	}
	if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != "" {
		t.Fatalf("cached missing lookup = %q", got)
	}
	if calls != first {
		t.Fatalf("unchanged miss globbed again: %d -> %d", first, calls)
	}
	other := filepath.Join(t.TempDir(), "other-codex")
	homes := []string{home, other}
	_ = lookup.Resolve(id, legacy, homes, scan, true)
	if calls <= first {
		t.Fatal("a different home set reused the old miss")
	}
	first = calls
	_ = lookup.Resolve(id, legacy, homes, scan, true)
	if calls != first {
		t.Fatalf("the new home set did not settle its miss: %d -> %d", first, calls)
	}

	// Creating a rollout in a recent day invalidates the negative answer immediately.
	now := time.Now()
	writeOpaqueRollout(t, home, opaqueRemoteRaw, "/wanted", now, now)
	path := opaqueRolloutPath(t, home, opaqueRemoteRaw)
	if got := lookup.Resolve(id, legacy, homes, scan, true); got != path {
		t.Fatalf("lookup after a recent rollout = %q, want %q", got, path)
	}
	if calls <= first {
		t.Fatal("a new recent rollout did not invalidate the miss")
	}
	// The node-root assertion that the lookup registers no inventory source has
	// no registry in this node-free package: the equivalent typed guarantee is
	// that only the bounded cache entry is written (Resolve returns the path,
	// never mutating any source registry).
	if _, ok := cache[id]; !ok {
		t.Fatal("the cache did not keep the resolved entry")
	}

	// The one-minute bound also expires a miss whose directory stamps stayed identical.
	missing := codexhome.SourceID(home, "aaaaaaaa-0000-4000-8000-000000000000", legacy)
	_ = lookup.Resolve(missing, legacy, homes, scan, true)
	before := calls
	_ = lookup.Resolve(missing, legacy, homes, scan, true)
	if calls != before {
		t.Fatalf("second independent miss globbed again: %d -> %d", before, calls)
	}
	entry := cache[missing]
	entry.at = time.Now().Add(-2 * OpaqueLookupTTL)
	cache[missing] = entry
	_ = lookup.Resolve(missing, legacy, homes, scan, true)
	if calls <= before {
		t.Fatal("an expired miss was not checked again")
	}
}

func TestMatchResolvesSymlinkedHomeAndRejectsNestedEscape(t *testing.T) {
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	legacy := filepath.Join(root, "legacy", ".codex")
	realBase := filepath.Join(root, "real-base")
	realHome := filepath.Join(realBase, ".codex")
	aliasBase := filepath.Join(root, "alias-base")
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBase, aliasBase); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	aliasHome := filepath.Join(aliasBase, ".codex")

	old := time.Now().AddDate(0, 0, -30)
	writeOpaqueRollout(t, realHome, opaqueRemoteRaw, "/wanted", old, old)
	wantPath := opaqueRolloutPath(t, realHome, opaqueRemoteRaw)
	if wantPath == "" {
		t.Fatal("written rollout not globbed")
	}

	id := codexhome.SourceID(aliasHome, opaqueRemoteRaw, legacy)
	lookup, _ := newOpaqueTestLookup(nil, nil)
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }
	if got := lookup.Resolve(id, legacy, []string{aliasHome}, scan, true); got != wantPath {
		t.Fatalf("Resolve with symlinked home = %q, want %q", got, wantPath)
	}

	// A nested symlink inside the symlinked home pointing to another home must still be rejected.
	otherHome := filepath.Join(root, "other", ".codex")
	const escapedRaw = "22222222-3333-4444-5555-666666666666"
	writeOpaqueRollout(t, otherHome, escapedRaw, "/other", old, old)
	escapedTarget := opaqueRolloutPath(t, otherHome, escapedRaw)
	if escapedTarget == "" {
		t.Fatal("escaped rollout not globbed")
	}
	nestedLink := filepath.Join(realHome, "archived_sessions", filepath.Base(escapedTarget))
	if err := os.MkdirAll(filepath.Dir(nestedLink), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(escapedTarget, nestedLink); err != nil {
		t.Fatal(err)
	}
	escapedID := codexhome.SourceID(aliasHome, escapedRaw, legacy)
	if got := lookup.Resolve(escapedID, legacy, []string{aliasHome}, scan, true); got != "" {
		t.Fatalf("nested symlink escaping home resolved to %q, want empty", got)
	}
}

func TestScanPatternsEscapesGlobMetaInHome(t *testing.T) {
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	legacy := filepath.Join(root, "legacy", ".codex")
	old := time.Now().AddDate(0, 0, -30)

	for _, dirName := range []string{"work[1]", "work[unclosed"} {
		t.Run(dirName, func(t *testing.T) {
			home := filepath.Join(root, dirName, ".codex")
			writeOpaqueRollout(t, home, opaqueRemoteRaw, "/wanted", old, old)
			dayDir := filepath.Join(home, "sessions", old.Format("2006"), old.Format("01"), old.Format("02"))
			wantPath := filepath.Join(dayDir, "rollout-"+old.Format("2006-01-02T15-04-05")+"-"+opaqueRemoteRaw+".jsonl")

			var logged []string
			lookup := NewOpaqueLookup(WithOpaqueLog(func(format string, args ...any) {
				logged = append(logged, format)
			}))
			scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }
			id := codexhome.SourceID(home, opaqueRemoteRaw, legacy)

			if got := lookup.Resolve(id, legacy, []string{home}, scan, true); got != wantPath {
				t.Fatalf("Resolve(%q) = %q, want %q (logs=%v)", home, got, wantPath, logged)
			}
			if len(logged) != 0 {
				t.Fatalf("unexpected glob errors logged: %v", logged)
			}
		})
	}
}

func TestCachedInvalidatesOnBackwardClockStep(t *testing.T) {
	legacy, home := opaqueTestHomes(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -30)
	writeOpaqueRollout(t, home, opaqueRemoteRaw, "/wanted", old, old)
	wantPath := opaqueRolloutPath(t, home, opaqueRemoteRaw)
	if wantPath == "" {
		t.Fatal("written rollout not globbed")
	}
	hitID := codexhome.SourceID(home, opaqueRemoteRaw, legacy)
	missID := codexhome.SourceID(home, "aaaaaaaa-0000-4000-8000-000000000000", legacy)

	calls := 0
	realGlob := filepath.Glob
	lookup, _ := newOpaqueTestLookup(func() time.Time { return now }, func(pattern string) ([]string, error) {
		calls++
		return realGlob(pattern)
	})
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }

	if got := lookup.Resolve(hitID, legacy, []string{home}, scan, true); got != wantPath {
		t.Fatalf("initial hit = %q, want %q", got, wantPath)
	}
	if got := lookup.Resolve(missID, legacy, []string{home}, scan, true); got != "" {
		t.Fatalf("initial miss = %q, want empty", got)
	}
	afterWarm := calls

	// Same clock serves both entries from cache.
	if got := lookup.Resolve(hitID, legacy, []string{home}, scan, true); got != wantPath {
		t.Fatalf("cached hit = %q, want %q", got, wantPath)
	}
	if got := lookup.Resolve(missID, legacy, []string{home}, scan, true); got != "" {
		t.Fatalf("cached miss = %q, want empty", got)
	}
	if calls != afterWarm {
		t.Fatalf("cached lookups scanned again: %d -> %d", afterWarm, calls)
	}

	// Stepping the clock backward must invalidate both cached hit and cached miss.
	now = now.Add(-10 * time.Second)
	if got := lookup.Resolve(hitID, legacy, []string{home}, scan, true); got != wantPath {
		t.Fatalf("post-backward-step hit = %q, want %q", got, wantPath)
	}
	if calls <= afterWarm {
		t.Fatalf("backward clock step reused cached hit: calls=%d", calls)
	}
	afterHit := calls
	if got := lookup.Resolve(missID, legacy, []string{home}, scan, true); got != "" {
		t.Fatalf("post-backward-step miss = %q, want empty", got)
	}
	if calls <= afterHit {
		t.Fatalf("backward clock step reused cached miss: calls=%d", calls)
	}
}

func TestOpaqueLookupResolveNilCacheConcurrentRace(t *testing.T) {
	legacy, home := opaqueTestHomes(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -30)
	writeOpaqueRollout(t, home, opaqueRemoteRaw, "/wanted", old, old)
	wantPath := opaqueRolloutPath(t, home, opaqueRemoteRaw)
	if wantPath == "" {
		t.Fatal("written rollout not globbed")
	}
	hitID := codexhome.SourceID(home, opaqueRemoteRaw, legacy)
	missID := codexhome.SourceID(home, "bbbbbbbb-0000-4000-8000-000000000000", legacy)

	lookup := NewOpaqueLookup(WithOpaqueClock(func() time.Time { return now }))
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }

	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			id := hitID
			want := wantPath
			if idx%2 == 1 {
				id = missID
				want = ""
			}
			if got := lookup.Resolve(id, legacy, []string{home}, scan, idx%3 != 0); got != want {
				errs <- got
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for got := range errs {
		t.Fatalf("unexpected concurrent Resolve result: %q", got)
	}
}
