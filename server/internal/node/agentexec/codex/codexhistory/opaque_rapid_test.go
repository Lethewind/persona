package codexhistory

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"pgregory.net/rapid"
)

// memFileInfo is an in-memory os.FileInfo.
type memFileInfo struct {
	name string
	mod  time.Time
	dir  bool
}

func (i memFileInfo) Name() string { return i.name }
func (i memFileInfo) Size() int64 {
	if i.dir {
		return 4096
	}
	return 12
}
func (i memFileInfo) Mode() os.FileMode {
	if i.dir {
		return os.ModeDir | 0o755
	}
	return 0o644
}
func (i memFileInfo) ModTime() time.Time { return i.mod }
func (i memFileInfo) IsDir() bool        { return i.dir }
func (i memFileInfo) Sys() any           { return nil }

// memFS is a deterministic in-memory filesystem with a mutable clock. Directory
// stamps advance to the clock on every entry change, as a real directory mtime
// does; file mtimes stay the explicitly assigned value.
type memFS struct {
	files map[string]time.Time
	dirs  map[string]time.Time
	now   time.Time
}

func newMemFS() *memFS {
	return &memFS{files: map[string]time.Time{}, dirs: map[string]time.Time{}, now: time.Unix(1_700_000_000, 0)}
}

func (f *memFS) stat(p string) (os.FileInfo, error) {
	if m, ok := f.files[p]; ok {
		return memFileInfo{name: filepath.Base(p), mod: m}, nil
	}
	if m, ok := f.dirs[p]; ok {
		return memFileInfo{name: filepath.Base(p), mod: m, dir: true}, nil
	}
	return nil, os.ErrNotExist
}

func (f *memFS) glob(pattern string) ([]string, error) {
	var out []string
	for p := range f.files {
		if ok, _ := filepath.Match(pattern, p); ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// addRollout creates a rollout file with an explicit mtime and bumps its parent
// directory stamp to the current clock.
func (f *memFS) addRollout(p string, fileMod time.Time) {
	f.files[p] = fileMod
	f.dirs[filepath.Dir(p)] = f.now
}

func (f *memFS) remove(p string) {
	delete(f.files, p)
	f.dirs[filepath.Dir(p)] = f.now
}

func (f *memFS) stampDirs(dirs []string) []int64 {
	out := make([]int64, len(dirs))
	for i, d := range dirs {
		if m, ok := f.dirs[d]; ok {
			out[i] = m.UnixNano()
		}
	}
	return out
}

// modelEntry is the independent oracle's cache state.
type modelEntry struct {
	key   string
	stamp []int64
	paths []string // nil = miss
	at    time.Time
}

type opaqueModel struct {
	fs     *memFS
	legacy string
	home   string
	ttl    time.Duration
	cache  map[string]modelEntry
	scans  int
}

func (m *opaqueModel) stamp() []int64 {
	return m.fs.stampDirs(OpaqueMissDirs(m.home, m.fs.now))
}

func (m *opaqueModel) resolve(id string) string {
	return m.resolveWithCache(id, true)
}

func (m *opaqueModel) resolveWithCache(id string, cacheEnabled bool) string {
	key := OpaqueHomeKey(m.legacy, []string{m.home})
	stamp := m.stamp()
	if e, ok := m.cache[id]; cacheEnabled && ok && e.key == key && slices.Equal(e.stamp, stamp) {
		if age := m.fs.now.Sub(e.at); age >= 0 && age < m.ttl {
			if e.paths == nil {
				return ""
			}
			var live []string
			for _, p := range e.paths {
				if _, err := m.fs.stat(p); err == nil {
					live = append(live, p)
				}
			}
			if len(live) > 0 {
				// Same deterministic tie-break as the production newestFirst: the
				// cached paths retain glob order, and the stable sort only moves
				// strictly newer mtimes ahead.
				sort.SliceStable(live, func(i, j int) bool { return m.fs.files[live[i]].After(m.fs.files[live[j]]) })
				return live[0]
			}
		}
	}
	m.scans++
	// Collect candidates in the same two-pattern glob order the production
	// scanner uses (sessions day globs first, archived_sessions second); each
	// glob is lexicographically sorted by memFS.glob.
	var candidates []string
	for _, pattern := range []string{
		filepath.Join(m.home, "sessions", "*", "*", "*", "rollout-*.jsonl*"),
		filepath.Join(m.home, "archived_sessions", "rollout-*.jsonl*"),
	} {
		paths, _ := m.fs.glob(pattern)
		candidates = append(candidates, paths...)
	}
	var matches []string
	for _, p := range candidates {
		thread := codexrewrite.RolloutID(p)
		if thread == "" {
			continue
		}
		rel, err := filepath.Rel(m.home, p)
		if err != nil {
			continue
		}
		if !(strings.HasPrefix(rel, "sessions"+string(filepath.Separator)) ||
			strings.HasPrefix(rel, "archived_sessions"+string(filepath.Separator))) {
			continue
		}
		if codexhome.SourceID(m.home, thread, m.legacy) != id {
			continue
		}
		matches = append(matches, p)
	}
	if len(matches) > 0 {
		// Remember the raw glob order first, mirroring production
		// OpaqueLookup.Resolve which clones matches in remember before
		// newestFirst sorts them in place. The stable sort must only reorder
		// the slice returned here; an equal-mtime cache hit then keeps glob
		// order instead of the sorted order.
		m.cache[id] = modelEntry{key: key, stamp: stamp, paths: slices.Clone(matches), at: m.fs.now}
		sort.SliceStable(matches, func(i, j int) bool { return m.fs.files[matches[i]].After(m.fs.files[matches[j]]) })
		return matches[0]
	}
	if cacheEnabled {
		// An unavailable home makes a negative answer unsafe to cache. A
		// positive match was validated in a readable home and is remembered
		// regardless (see the len(matches) branch above).
		m.cache[id] = modelEntry{key: key, stamp: stamp, paths: nil, at: m.fs.now}
	}
	return ""
}

// TestRapidOpaqueTranscriptCacheOracle drives the production OpaqueLookup with
// random clock jumps, TTLs, rollout creation/deletion/archive and directory
// stamp changes and checks every answer against an independently written
// cache model. No time.Sleep: the clock is fully virtual.
func TestRapidOpaqueTranscriptCacheOracle(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "80")
	rapid.Check(t, func(rt *rapid.T) {
		ttl := time.Duration(rapid.Int64Range(1, 200).Draw(rt, "ttl-ms")) * time.Millisecond
		fs := newMemFS()
		legacy := "/node/home/.codex"
		home := "/base/home/.codex"
		rawID := "aaaaaaaa-0000-4000-8000-000000000001"
		id := codexhome.SourceID(home, rawID, legacy)
		unknownID := codexhome.SourceID(home, "bbbbbbbb-0000-4000-8000-000000000002", legacy)

		var scanCalls int
		lookup := NewOpaqueLookup(
			WithOpaqueClock(func() time.Time { return fs.now }),
			WithOpaqueTTL(ttl),
			WithOpaqueGlob(fs.glob),
			WithOpaqueStat(fs.stat),
			WithOpaqueEval(func(p string) (string, error) { return p, nil }),
		)
		model := &opaqueModel{fs: fs, legacy: legacy, home: home, ttl: ttl, cache: map[string]modelEntry{}}
		scan := func(h string) ([]string, bool) {
			scanCalls++
			return lookup.ScanPatterns(h), false
		}
		resolveProd := func(target string, cacheEnabled bool) string {
			return lookup.Resolve(target, legacy, []string{home}, scan, cacheEnabled)
		}

		steps := rapid.IntRange(1, 24).Draw(rt, "steps")
		for range steps {
			action := rapid.IntRange(0, 5).Draw(rt, "action")
			jump := time.Duration(rapid.Int64Range(-150, 400).Draw(rt, "jump-ms")) * time.Millisecond
			cacheEnabled := rapid.IntRange(0, 1).Draw(rt, "cache-enabled") == 1
			fs.now = fs.now.Add(jump)
			switch action {
			case 0: // no change, just a lookup
			case 1: // create the known rollout in a random day
				day := fs.now.AddDate(0, 0, -rapid.IntRange(0, 30).Draw(rt, "age-days"))
				p := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"),
					"rollout-"+day.Format("2006-01-02T15-04-05")+"-"+rawID+".jsonl")
				fs.addRollout(p, fs.now)
			case 2: // delete the known rollout
				for p := range fs.files {
					if codexrewrite.RolloutID(p) == rawID {
						fs.remove(p)
					}
				}
			case 3: // archive the known rollout (move into archived_sessions)
				for p, m := range fs.files {
					if codexrewrite.RolloutID(p) == rawID && !strings.Contains(p, "archived_sessions") {
						np := filepath.Join(home, "archived_sessions", filepath.Base(p))
						fs.remove(p)
						fs.addRollout(np, m)
					}
				}
			case 4: // bump a day directory stamp without touching files
				d := filepath.Join(home, "sessions", fs.now.Format("2006"), fs.now.Format("01"), fs.now.Format("02"))
				fs.dirs[d] = fs.now
			case 5: // look up the unknown id
				got := resolveProd(unknownID, cacheEnabled)
				want := model.resolveWithCache(unknownID, cacheEnabled)
				if got != want || scanCalls != model.scans {
					rt.Fatalf("unknown lookup = %q (scans=%d) want %q (scans=%d) at %s", got, scanCalls, want, model.scans, fs.now)
				}
				continue
			}
			got := resolveProd(id, cacheEnabled)
			want := model.resolveWithCache(id, cacheEnabled)
			if got != want || scanCalls != model.scans {
				rt.Fatalf("lookup = %q (scans=%d) want %q (scans=%d) at %s action=%d files=%v cache=%+v", got, scanCalls, want, model.scans, fs.now, action, fs.files, model.cache[id])
			}
		}

		// Invariant: after a settle call, one more back-to-back lookup with no
		// clock move and no mutation must not scan again (the cache bounds
		// repeated scans), while a backward clock step must force a rescan.
		resolveProd(id, true)
		settled := scanCalls
		resolveProd(id, true)
		if scanCalls != settled {
			rt.Fatalf("a fresh back-to-back lookup scanned again: %d -> %d", settled, scanCalls)
		}
		fs.now = fs.now.Add(-ttl)
		resolveProd(id, true)
		if scanCalls != settled+1 {
			rt.Fatalf("a backward clock step did not invalidate cache: %d -> %d", settled, scanCalls)
		}
	})
}

// TestOpaqueTranscriptCacheOracleEqualMtimeTieBreak pins the deterministic
// three-step counterexample behind TestRapidOpaqueTranscriptCacheOracle:
//
//  1. an old rollout outside the 14-day stamp window exists;
//  2. the current-day rollout is written one millisecond later, becomes the
//     strict newest and refreshes the cache;
//  3. the old-day file is rewritten at the same clock, so its mtime becomes
//     exactly equal to the current-day file's while its day directory is still
//     outside the watched window and the stamp therefore stays unchanged.
//
// The third lookup is a stamp/TTL-valid cache hit. With equal mtimes the stable
// tie-break must preserve glob order, which puts the old-day path first. The
// oracle must store the cache in raw glob order exactly like
// OpaqueLookup.Resolve (remember clones before newestFirst sorts); storing the
// post-sort order makes the oracle answer the other path.
func TestOpaqueTranscriptCacheOracleEqualMtimeTieBreak(t *testing.T) {
	fs := newMemFS()
	legacy := "/node/home/.codex"
	home := "/base/home/.codex"
	rawID := "aaaaaaaa-0000-4000-8000-000000000001"
	id := codexhome.SourceID(home, rawID, legacy)

	lookup := NewOpaqueLookup(
		WithOpaqueClock(func() time.Time { return fs.now }),
		WithOpaqueTTL(time.Minute),
		WithOpaqueGlob(fs.glob),
		WithOpaqueStat(fs.stat),
		WithOpaqueEval(func(p string) (string, error) { return p, nil }),
	)
	model := &opaqueModel{fs: fs, legacy: legacy, home: home, ttl: time.Minute, cache: map[string]modelEntry{}}
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }
	resolveProd := func() string { return lookup.Resolve(id, legacy, []string{home}, scan, true) }

	rolloutPath := func(day time.Time) string {
		return filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"),
			"rollout-"+day.Format("2006-01-02T15-04-05")+"-"+rawID+".jsonl")
	}
	oldPath := rolloutPath(fs.now.AddDate(0, 0, -26))

	// Step 1: only the out-of-window old-day rollout exists.
	fs.addRollout(oldPath, fs.now)
	if got, want := resolveProd(), model.resolve(id); got != want {
		t.Fatalf("step 1 lookup mismatch: prod=%q oracle=%q", got, want)
	}
	if got := resolveProd(); got != oldPath {
		t.Fatalf("step 1 prod = %q, want %q", got, oldPath)
	}

	// Step 2: the current-day rollout appears one millisecond later and is the
	// strict newest; the watched current-day stamp changes and refreshes both
	// caches.
	fs.now = fs.now.Add(time.Millisecond)
	todayPath := rolloutPath(fs.now)
	fs.addRollout(todayPath, fs.now)
	if got, want := resolveProd(), model.resolve(id); got != want {
		t.Fatalf("step 2 lookup mismatch: prod=%q oracle=%q", got, want)
	}
	if got := resolveProd(); got != todayPath {
		t.Fatalf("step 2 prod = %q, want %q", got, todayPath)
	}

	// Step 3: rewrite the old-day file at the unchanged clock. Its mtime now
	// equals today's exactly; its day directory is outside the 14-day window so
	// the stamp does not move and the lookup is served from cache.
	fs.addRollout(oldPath, fs.now)
	if got, want := resolveProd(), model.resolve(id); got != want {
		t.Fatalf("step 3 equal-mtime cache hit mismatch: prod=%q oracle=%q", got, want)
	}
	if got := resolveProd(); got != oldPath {
		t.Fatalf("step 3 equal-mtime tie-break = %q, want glob-first path %q", got, oldPath)
	}
}
