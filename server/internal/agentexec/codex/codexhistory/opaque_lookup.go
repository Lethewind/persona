package codexhistory

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// OpaqueLookupTTL bounds how long a negative answer is reused when the
// directory stamps stayed identical.
const OpaqueLookupTTL = time.Minute

// OpaqueLookupMax is the bounded size of the opaque-id cache; reaching it
// clears the table (the historical behavior).
const OpaqueLookupMax = 1024

// OpaqueWindow is how many days of session day directories are stamped for a
// new rollout. It mirrors usagemeterlocal.CodexWindow without importing the
// node-side meter package.
const OpaqueWindow = 14 * 24 * time.Hour

// OpaqueEntry is one cached opaque-id lookup. A nil Paths is a cached miss;
// otherwise Paths are the matches to revalidate on every call. Fields stay
// unexported: the node root aliases this type for its historical map field and
// reaches the decision through Lookup, so the library adds no exported record
// shape.
type OpaqueEntry struct {
	homes string
	home  string
	stamp []int64
	paths []string // nil: a cached miss; otherwise the matches to revalidate
	at    time.Time
}

// OpaqueScanner returns the rollout paths globbed for one home. unavailable is
// true when the home's scan could not complete (busy index, stalled probe): the
// answer is then not cached, positive or negative.
type OpaqueScanner func(home string) (paths []string, unavailable bool)

// OpaqueThreadID resolves the authoritative thread id of a rollout path
// (session_meta header first, filename fallback). The node binds its
// header-aware reader; tests may leave it nil to use the filename identity.
type OpaqueThreadID func(home, path string) string

// OpaqueOption configures an OpaqueLookup.
type OpaqueOption func(*OpaqueLookup)

// WithOpaqueClock injects the clock used for TTL and cache stamps.
func WithOpaqueClock(now func() time.Time) OpaqueOption {
	return func(l *OpaqueLookup) { l.now = now }
}

// WithOpaqueGlob injects the rollout glob seam (tests count calls).
func WithOpaqueGlob(glob func(pattern string) ([]string, error)) OpaqueOption {
	return func(l *OpaqueLookup) { l.glob = glob }
}

// WithOpaqueStat injects the directory/file stat seam used for stamps.
func WithOpaqueStat(stat func(path string) (os.FileInfo, error)) OpaqueOption {
	return func(l *OpaqueLookup) { l.stat = stat }
}

// WithOpaqueEval injects the symlink resolution seam used by Match.
func WithOpaqueEval(eval func(path string) (string, error)) OpaqueOption {
	return func(l *OpaqueLookup) { l.eval = eval }
}

// WithOpaqueLog injects the node logger.
func WithOpaqueLog(logf func(format string, args ...any)) OpaqueOption {
	return func(l *OpaqueLookup) { l.logf = logf }
}

// WithOpaqueThreadID injects the header-aware thread id resolver.
func WithOpaqueThreadID(fn OpaqueThreadID) OpaqueOption {
	return func(l *OpaqueLookup) { l.threadID = fn }
}

// WithOpaqueSourceID injects the home-scoped source identity.
func WithOpaqueSourceID(fn func(home, raw, legacy string) string) OpaqueOption {
	return func(l *OpaqueLookup) { l.sourceID = fn }
}

// WithOpaqueValidator injects the opaque-id validator.
func WithOpaqueValidator(fn func(id string) bool) OpaqueOption {
	return func(l *OpaqueLookup) { l.validID = fn }
}

// WithOpaqueTTL overrides the one-minute cache TTL.
func WithOpaqueTTL(ttl time.Duration) OpaqueOption {
	return func(l *OpaqueLookup) { l.ttl = ttl }
}

// OpaqueLookup is the node-free opaque-transcript resolution state machine.
// It resolves an opaque identity after its rollout has aged out of discovery
// and the node restarted. This is a read lookup, not inventory: a hit must not
// register the source, which would advertise old or archived conversations.
//
// The cache map is shared with the node root's historical oldCache field via a
// type alias; mu serializes map access exactly as the node mutex did. All
// fields are unexported so the package adds no exported record shape.
type OpaqueLookup struct {
	cache    map[string]OpaqueEntry
	mu       sync.Locker
	ttl      time.Duration
	max      int
	now      func() time.Time
	glob     func(pattern string) ([]string, error)
	stat     func(path string) (os.FileInfo, error)
	eval     func(path string) (string, error)
	logf     func(format string, args ...any)
	sourceID func(home, raw, legacy string) string
	validID  func(id string) bool
	threadID OpaqueThreadID
}

// NewOpaqueLookup builds a resolver over the shared cache map. A nil cache is
// initialized on first write; a nil locker makes the resolver single-goroutine.
func NewOpaqueLookup(cache map[string]OpaqueEntry, mu sync.Locker, opts ...OpaqueOption) *OpaqueLookup {
	l := &OpaqueLookup{
		cache: cache,
		mu:    mu,
		ttl:   OpaqueLookupTTL,
		max:   OpaqueLookupMax,
		now:   time.Now,
		glob:  filepath.Glob,
		sourceID: func(home, raw, legacy string) string {
			return codexhome.SourceID(home, raw, legacy)
		},
		validID: nodeclient.ValidSessionID,
	}
	for _, opt := range opts {
		opt(l)
	}
	return l
}

func (l *OpaqueLookup) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *OpaqueLookup) log(format string, args ...any) {
	if l.logf != nil {
		l.logf(format, args...)
	}
}

func (l *OpaqueLookup) lock() {
	if l.mu != nil {
		l.mu.Lock()
	}
}

func (l *OpaqueLookup) unlock() {
	if l.mu != nil {
		l.mu.Unlock()
	}
}

// ValidOpaqueID reports whether id is the c0de-<32 hex> identity shape. The
// historical predicate additionally required len(id) == len("c0de-")+32; the
// injected validator is nodeclient.ValidSessionID in production.
func (l *OpaqueLookup) ValidOpaqueID(id string) bool {
	if len(id) != len("c0de-")+32 {
		return false
	}
	if l.validID != nil {
		return l.validID(id)
	}
	return nodeclient.ValidSessionID(id)
}

// OpaqueHomeKey builds the cache key from the legacy home and the active homes.
func OpaqueHomeKey(legacy string, homes []string) string {
	return legacy + "\x00" + strings.Join(homes, "\x00")
}

// OpaqueMissDirs are the directories a new rollout appears in: the day
// directories of the window, where a thread's rollout is created, and
// archived_sessions, where an archived one moves.
func OpaqueMissDirs(home string, now time.Time) []string {
	days := int(OpaqueWindow / (24 * time.Hour))
	out := make([]string, 0, days+2)
	for d := 0; d <= days; d++ {
		day := now.AddDate(0, 0, -d)
		out = append(out, filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
	}
	return append(out, filepath.Join(home, "archived_sessions"))
}

// OpaqueStamp returns each directory's mtime UnixNano (0 when absent).
func OpaqueStamp(dirs []string) []int64 {
	out := make([]int64, len(dirs))
	for i, dir := range dirs {
		if st, err := os.Stat(dir); err == nil {
			out[i] = st.ModTime().UnixNano()
		}
	}
	return out
}

// StampForHomes returns the stamps of every home's rollout directories.
func (l *OpaqueLookup) StampForHomes(homes []string) []int64 {
	stat := l.stat
	if stat == nil {
		stat = os.Stat
	}
	var stamp []int64
	for _, home := range homes {
		dirs := OpaqueMissDirs(home, l.clock())
		out := make([]int64, len(dirs))
		for i, dir := range dirs {
			if st, err := stat(dir); err == nil {
				out[i] = st.ModTime().UnixNano()
			}
		}
		stamp = append(stamp, out...)
	}
	return stamp
}

// ScanPatterns globs the two rollout patterns for one home and returns all
// matches. It is the default scanner; the node wraps its index-backed probe.
func (l *OpaqueLookup) ScanPatterns(home string) []string {
	var found []string
	for _, pattern := range []string{
		filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl*"),
		filepath.Join(home, "archived_sessions", "rollout-*.jsonl*"),
	} {
		p, err := l.glob(pattern)
		if err != nil {
			l.log("codex transcript lookup: %v", err)
			continue
		}
		found = append(found, p...)
	}
	return found
}

// newestFirst sorts paths by modification time newest first using the injected
// stat seam (the package default is os.Stat). It mirrors NewestFirst but keeps
// the virtual-FS oracle deterministic.
func (l *OpaqueLookup) newestFirst(paths []string) []string {
	if len(paths) < 2 {
		return paths
	}
	stat := l.stat
	if stat == nil {
		stat = os.Stat
	}
	mod := map[string]time.Time{}
	for _, p := range paths {
		if st, err := stat(p); err == nil {
			mod[p] = st.ModTime()
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return mod[paths[i]].After(mod[paths[j]]) })
	return paths
}

// Resolve finds the transcript path for id across the already-filtered active
// homes. cacheEnabled is false when a home was skipped as unavailable, which
// disables both cache reads and writes. The scanner reports per-home probe
// failure; an unavailable home leaves no cached answer.
func (l *OpaqueLookup) Resolve(id, legacy string, homes []string, scan OpaqueScanner, cacheEnabled bool) string {
	if l.cache == nil {
		l.cache = map[string]OpaqueEntry{}
	}
	key := OpaqueHomeKey(legacy, homes)
	stamp := l.StampForHomes(homes)
	if cacheEnabled {
		if path, ok := l.cached(id, key, stamp, legacy); ok {
			return path
		}
	}
	skippedUnavailable := false
	for _, home := range homes {
		paths, unavailable := scan(home)
		if unavailable {
			skippedUnavailable = true
			continue
		}
		var matches []string
		for _, path := range paths {
			if real := l.Match(home, legacy, id, path); real != "" {
				matches = append(matches, real)
			}
		}
		if len(matches) > 0 {
			l.remember(id, key, home, matches, stamp)
			return l.newestFirst(matches)[0]
		}
	}
	if cacheEnabled && !skippedUnavailable {
		l.remember(id, key, "", nil, stamp)
	}
	return ""
}

// Cached reuses a negative answer directly. A positive answer still runs every
// path check on every call; only the historical glob is skipped. The stamp
// notices normal Codex creation and archiving; the TTL also notices
// out-of-band imports into old day directories, which those stamps cannot see.
// A vanished cached match forces a fresh lookup rather than a stale answer.
func (l *OpaqueLookup) Cached(id, key string, stamp []int64, legacy string) (string, bool) {
	return l.cached(id, key, stamp, legacy)
}

func (l *OpaqueLookup) cached(id, key string, stamp []int64, legacy string) (string, bool) {
	l.lock()
	m, ok := l.cache[id]
	l.unlock()
	if !ok || m.homes != key || l.clock().Sub(m.at) >= l.ttl || !slices.Equal(m.stamp, stamp) {
		return "", false
	}
	if m.paths == nil {
		return "", true
	}
	matches := make([]string, 0, len(m.paths))
	for _, path := range m.paths {
		if real := l.Match(m.home, legacy, id, path); real != "" {
			matches = append(matches, real)
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	return l.newestFirst(matches)[0], true
}

func (l *OpaqueLookup) remember(id, key, home string, paths []string, stamp []int64) {
	l.lock()
	defer l.unlock()
	if l.cache == nil {
		l.cache = map[string]OpaqueEntry{}
	}
	if len(l.cache) >= l.max {
		clear(l.cache)
	}
	l.cache[id] = OpaqueEntry{
		homes: key,
		home:  home,
		paths: slices.Clone(paths),
		stamp: slices.Clone(stamp),
		at:    l.clock(),
	}
}

// Match applies the same symlink, home, identity and file-type checks to a
// globbed path and to a cached match. A cached path therefore cannot become a
// way to read somewhere the original lookup would have rejected.
func (l *OpaqueLookup) Match(home, legacy, id, path string) string {
	thread := codexrewrite.RolloutID(path)
	if thread == "" {
		return ""
	}
	// Configured home aliases are canonicalized, but a nested symlink must
	// not make an identity for this home read another home's file.
	eval := l.eval
	if eval == nil {
		eval = filepath.EvalSymlinks
	}
	real, err := eval(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			l.log("codex transcript lookup: %v", err)
		}
		return "" // A concurrently moved or unavailable transcript is not readable.
	}
	if codexrewrite.RolloutID(real) != thread {
		return ""
	}
	rel, err := filepath.Rel(home, real)
	if err != nil {
		l.log("codex transcript lookup: %v", err)
		return ""
	}
	if !(strings.HasPrefix(rel, "sessions"+string(filepath.Separator)) ||
		strings.HasPrefix(rel, "archived_sessions"+string(filepath.Separator))) {
		return ""
	}
	stat := l.stat
	if stat == nil {
		stat = os.Stat
	}
	st, err := stat(real)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			l.log("codex transcript lookup: %v", err)
		}
		return ""
	}
	if !st.Mode().IsRegular() {
		return ""
	}
	threadID := thread
	if l.threadID != nil {
		threadID = l.threadID(home, real)
	}
	if l.sourceID != nil {
		if l.sourceID(home, threadID, legacy) == id {
			return real
		}
		return ""
	}
	if codexhome.SourceID(home, threadID, legacy) == id {
		return real
	}
	return ""
}

// CacheEntry exposes one cached entry for white-box TTL tests.
func (l *OpaqueLookup) CacheEntry(id string) (OpaqueEntry, bool) {
	l.lock()
	defer l.unlock()
	m, ok := l.cache[id]
	return m, ok
}

// SetCacheEntry replaces one entry for white-box TTL tests.
func (l *OpaqueLookup) SetCacheEntry(id string, e OpaqueEntry) {
	l.lock()
	defer l.unlock()
	if l.cache == nil {
		l.cache = map[string]OpaqueEntry{}
	}
	l.cache[id] = e
}

// ClearCache empties the shared cache map. It keeps the historical test seam
// clear(n.oldCache) working through the alias.
func (l *OpaqueLookup) ClearCache() {
	l.lock()
	defer l.unlock()
	clear(l.cache)
}
