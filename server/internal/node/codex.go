package node

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/usagezst"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Codex support: herdr reports Codex panes as agent "codex"; their conversations are rollouts under
// ~/.codex/sessions/YYYY/MM/DD/rollout-<time>-<session id>.jsonl (parsed by transcript/codex.go). Compatible Codex
// variants use the same layout in their own data directories. herdr's Codex integration reports the session id when
// Codex starts; a Codex started before that integration has none. Codex puts
// the thread's name in the terminal title ("<name> | <directory>"). Until a herdr pane identifies its thread, it
// has its own waiting row (codex_waiting.go). Its working directory can contain rollouts from many earlier panes.
//
// Subagents write rollouts of their own next to the conversation, in the same directory: Codex's thread_spawn helpers
// and the compatible CLI's guardian, which reviews each tool call before it runs. A pane never shows one: they are skipped when
// guessing, and a subagent's id maps to the conversation it belongs to (rolloutMeta).

const codexWindow = usagemeterlocal.CodexWindow
const rolloutScanInterval = 5 * time.Second

type codexRollout struct {
	id    string
	path  string
	mtime time.Time
	rolloutMeta
}

// rolloutMeta is what a rollout's first line (session_meta) says about its thread.
type rolloutMeta struct {
	threadID   string
	cwd        string
	sub        bool      // a subagent: thread_source "subagent", or a source of {"subagent": …}
	root       string    // the conversation a subagent belongs to (session_id, else parent_thread_id); "" when not given
	forkedFrom string    // non-subagent parent thread id from session_meta.payload.forked_from_id
	valid      bool      // true once a complete session_meta line was parsed (never changes after)
	negSize    int64     // file size when last negative parse occurred (valid == false)
	negMtime   time.Time // file mtime when last negative parse occurred (valid == false)
}

// rolloutCache is one rollout home's scan (Codex: ~/.codex, a compatible CLI: the CLI-specific data directory — the same layout).
type rolloutCache struct {
	mu             sync.Mutex // protects rollout data while the filesystem may be waiting for access
	holder         atomic.Pointer[rolloutLockHolder]
	at             time.Time
	completed      *rolloutSnapshot
	published      atomic.Pointer[rolloutSnapshot] // the last completed snapshot, readable without mu
	refresh        atomic.Pointer[rolloutRefresh]  // non-nil only while the holder of mu is scanning rollouts
	unavailableLog struct {
		sync.Mutex
		last       time.Time
		suppressed int
	}
	older         []rolloutFile // rollouts in day directories before the window and archived ones, listed once a minute
	olderAt       time.Time
	olderStaleZst nodekit.StaleZstDirCache // settled older dir -> compressed .jsonl.zst paths already past codexWindow
	// misses are the ids rolloutPath globbed for and found nowhere: a thread with no rollout (an app-server thread that
	// never wrote one, an App chat whose rollout Codex deleted) was globbed across all of
	// history every second. A miss holds while the directories a new rollout appears in (missDirs) are unchanged; when
	// they changed, while no rollout name in them has the thread's id (recentNames). A rollout put into an older day
	// directory is seen when rollouts lists the older days again (a minute), which lets that thread's miss go.
	misses map[string]rolloutMiss
	// hits are the paths rolloutPath found for an id with that missLook's stamp. Their file and header are checked again
	// on every call; a recentNames look without the id or the next older-day relist keeps the hit from going stale. A
	// rollout Codex compressed to .jsonl.zst (#17768) is a hit, not a miss.
	hits map[string]rolloutHit
	// recentNames are the rollout names in missDirs when their missStamp was recentStamp ("\n" after each name): listed
	// again only when a directory changes.
	recentNames string
	recentStamp []int64
	relistedAt  time.Time              // when the look of the last relistMisses was taken
	metaMu      sync.RWMutex           // protects cached metadata readers while a refresh holds mu; never held across I/O
	metas       map[string]rolloutMeta // path → its session_meta (never changes once written); gone paths leave it once a minute
	titles      threadTitleCache
}

type rolloutLockHolder struct {
	site    string
	started time.Time
}

func (c *rolloutCache) lock(site string) {
	c.mu.Lock()
	c.holder.Store(&rolloutLockHolder{site: site, started: time.Now()})
}

func (c *rolloutCache) tryLock(site string) bool {
	if !c.mu.TryLock() {
		return false
	}
	c.holder.Store(&rolloutLockHolder{site: site, started: time.Now()})
	return true
}

func (c *rolloutCache) unlock() {
	c.holder.Store(nil)
	c.mu.Unlock()
}

func (c *rolloutCache) lockHolder() (string, time.Duration) {
	if holder := c.holder.Load(); holder != nil {
		return holder.site, time.Since(holder.started)
	}
	return "", 0
}

// publishCompleted runs with mu held. Readers must treat the published snapshot as immutable.
func (c *rolloutCache) publishCompleted(snapshot *rolloutSnapshot) {
	c.completed = snapshot
	c.published.Store(snapshot)
}

// The slice and index are built anew each scan. Segments also include older files of a continued thread.
type rolloutSnapshot struct {
	rollouts     []codexRollout
	byID         map[string]string
	byForkParent map[string][]string
	segments     []codexRollout
}

type rolloutRefresh struct {
	started  time.Time
	previous *rolloutSnapshot
	titles   *threadTitleSnapshot
	indexRun *codexHomeRun // the home index run performing this refresh, if any
}

var rolloutCaches = struct {
	sync.Mutex
	byHome map[string]*rolloutCache
}{byHome: map[string]*rolloutCache{}}

var rolloutIDRe = lazyre.New(codexhistory.RolloutIDPatternSource)

// rolloutFile is a rollout's path and the thread id its name ends in.
type rolloutFile struct {
	path string
	id   string
}

func rolloutID(path string) string { return codexrewrite.RolloutID(path) }
func rolloutUUID(id string) bool   { return codexrewrite.IsUUID(id) }

func (n *Node) codexHome() string {
	if n.sessionScope != nil {
		return n.sessionScope.codex
	}
	return filepath.Join(n.home, ".codex")
}

func (n *Node) legacyCodexHome() string {
	if n.codices != nil {
		n.codices.mu.Lock()
		home := n.codices.config.LegacyHome
		n.codices.mu.Unlock()
		if home != "" {
			return home
		}
	}
	return n.codexHome()
}

func (n *Node) codexPath(id string) string {
	return n.codexPathIn(id, nil)
}
func (n *Node) codexPathIn(id string, pass *codexListPass) string {
	if s, ok := n.codexSource(id); ok {
		return rolloutPathIn(s.home, s.thread, pass)
	}
	return rolloutPathIn(n.legacyCodexHome(), id, pass)
}
func (n *Node) codexTitle(id string) string {
	title, _ := n.codexTitleIn(id, nil)
	return title
}
func (n *Node) codexTitleIn(id string, pass *codexListPass) (string, bool) {
	if s, ok := n.codexSource(id); ok {
		return threadTitleIn(s.home, s.thread, pass)
	}
	return threadTitleIn(n.codexHome(), id, pass)
}

func cacheFor(home string) *rolloutCache {
	c := rolloutCaches.byHome[home]
	if c == nil {
		c = &rolloutCache{metas: map[string]rolloutMeta{}}
		rolloutCaches.byHome[home] = c
	}
	return c
}

// rolloutCacheFor takes the shared map lock only to look up a home. Filesystem work uses that home's lock.
func rolloutCacheFor(home string) *rolloutCache {
	rolloutCaches.Lock()
	defer rolloutCaches.Unlock()
	return cacheFor(home)
}

// tryLockRolloutCache returns the locked cache or a completed snapshot for this list pass.
func (c *rolloutCache) tryLockRolloutCache(home string, pass *codexListPass, site string) (*rolloutCache, *rolloutSnapshot) {
	if pass == nil {
		c.lock(site)
		return c, nil
	}
	if pass.homeUnavailable(home) {
		return nil, nil
	}
	if snapshot := pass.rolloutSnapshots[home]; snapshot != nil {
		return nil, snapshot
	}
	if c.tryLock(site) {
		return c, nil
	}
	return nil, c.useRolloutSnapshotOnContention(home, pass)
}

// useRolloutSnapshotOnContention handles a failed TryLock without joining the holder's work.
func (c *rolloutCache) useRolloutSnapshotOnContention(home string, pass *codexListPass) *rolloutSnapshot {
	if pass == nil {
		return nil
	}
	holder, held := c.lockHolder()
	refresh := c.refresh.Load()
	failure := pass.useRolloutRefresh(home, refresh)
	if failure.reason == "" {
		return refresh.previous
	}
	// The mutex can be held before its holder is recorded or after the record is cleared.
	if refresh == nil {
		if snapshot := c.published.Load(); snapshot != nil && pass.index.canUseRolloutSnapshotForBusyCache(home, held) {
			pass.pinRolloutSnapshot(home, snapshot, c.titles.published.Load())
			return snapshot
		}
	}
	failure.holder, failure.held = holder, held
	pass.markHomeUnavailable(home, failure)
	return nil
}

// rollouts lists a home's rollouts written in the last two weeks, newest first; cached for 5s. A rollout lives in the
// directory of the day its thread started (<home>/sessions/YYYY/MM/DD) and grows there for as long as the thread is
// resumed: one started six weeks earlier and in use every day was not found at all (2026-10-31), so the older days
// are listed too, once a minute, and kept when written lately. Every older rollout is still looked at on each refresh,
// so a thread resumed after weeks shows within 5 seconds.
func rollouts(home string) []codexRollout {
	list, _ := rolloutsIn(home, nil)
	return list
}

func rolloutsIn(home string, pass *codexListPass) ([]codexRollout, bool) {
	list, _, ok := rolloutsWithIndexIn(home, pass)
	return list, ok
}

func rolloutsWithIndexIn(home string, pass *codexListPass) ([]codexRollout, map[string]string, bool) {
	return scanRollouts(home, pass, nil)
}

func scanRollouts(home string, pass *codexListPass, indexRun *codexHomeRun) ([]codexRollout, map[string]string, bool) {
	snap, ok := scanRolloutsSnapshot(home, pass, indexRun)
	if !ok || snap == nil {
		return nil, nil, false
	}
	return snap.rollouts, snap.byID, true
}

func scanRolloutsSnapshot(home string, pass *codexListPass, indexRun *codexHomeRun) (*rolloutSnapshot, bool) {
	c, snapshot := rolloutCacheFor(home).tryLockRolloutCache(home, pass, "scanRollouts")
	if snapshot != nil {
		return snapshot, true
	}
	if c == nil {
		return nil, false
	}
	defer c.unlock()
	now := time.Now()
	if c.completed != nil && now.Sub(c.at) < rolloutScanInterval {
		return c.completed, true
	}
	c.refresh.Store(&rolloutRefresh{started: now, previous: c.completed, titles: c.titles.published.Load(), indexRun: indexRun})
	defer c.refresh.Store(nil)
	var files []rolloutFile
	recent := map[string]bool{}
	for _, dir := range usagemeterlocal.RecentRolloutDirs(home, now) {
		recent[dir] = true
		paths, _ := filepath.Glob(filepath.Join(dir, "rollout-*.jsonl*"))
		for _, p := range paths {
			if id := rolloutID(p); id != "" {
				files = append(files, rolloutFile{path: p, id: id})
			}
		}
	}
	if now.Sub(c.olderAt) > time.Minute {
		look := newMissLook(home) // before listing: a rollout written meanwhile moves a directory past this stamp
		all, _ := rolloutRefreshGlob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl*"))
		archived, _ := rolloutRefreshGlob(filepath.Join(home, "archived_sessions", "rollout-*.jsonl*"))
		all = append(all, archived...)
		c.older = c.older[:0]
		olderDirs := map[string]bool{}
		for _, p := range all {
			dir := filepath.Dir(p)
			if id := rolloutID(p); id != "" && !recent[dir] {
				c.older = append(c.older, rolloutFile{path: p, id: id})
				olderDirs[dir] = true
			}
		}
		c.olderStaleZst.Prune(olderDirs)
		c.olderAt = now
		c.relistMisses(all, look)
		c.pruneMetas(files)
	}
	firstOlder := len(files)
	files = append(files, c.older...)
	staleZst := c.olderStaleZst.NewPass(now, codexWindow)
	var out []codexRollout
	for i, f := range files {
		if i >= firstOlder && staleZst.Skip(f.path) {
			continue
		}
		st, err := os.Stat(f.path)
		if err != nil {
			continue
		}
		if i >= firstOlder && now.Sub(st.ModTime()) > codexWindow {
			// Compressed .jsonl.zst archives are never appended to in place; once settled outside codexWindow
			// in an unchanged settled parent directory, skip re-statting them on 5s rescans until the dir changes.
			staleZst.Record(f.path)
			continue
		}
		meta, ok := c.metas[f.path]
		if !ok || (!meta.valid && (meta.negSize != st.Size() || !meta.negMtime.Equal(st.ModTime()))) {
			var whole bool
			if meta, whole = readRolloutMeta(f.path); whole && meta.valid {
				c.keepMeta(f.path, meta)
			} else if now.Sub(st.ModTime()) > pollExistsSettle {
				// Negative-cache settled invalid/empty files by (size, mtime) so they are not re-opened every scan,
				// while active brand-new rollouts always re-read immediately.
				c.keepMeta(f.path, rolloutMeta{negSize: st.Size(), negMtime: st.ModTime()})
			}
		}
		id := firstNonEmpty(meta.threadID, f.id)
		if meta.threadID == "" && !strings.HasSuffix(strings.TrimSuffix(f.path, ".zst"), f.id+".jsonl") {
			continue // an ambiguous continuation header is still being written
		}
		out = append(out, codexRollout{id: id, path: f.path, mtime: st.ModTime(), rolloutMeta: meta})
	}
	sort.Slice(out, func(i, j int) bool {
		return usagemeterlocal.RolloutBefore(out[i].path, out[i].mtime, out[j].path, out[j].mtime)
	})
	// A continuation is another physical rollout for the same logical thread. As with resumed
	// transcript copies, follow its newest file; do not advertise each segment as a new session.
	segments := slices.Clone(out)
	seen := map[string]bool{}
	unique := out[:0]
	byID := make(map[string]string, len(out))
	var byForkParent map[string][]string
	for _, r := range out {
		if !seen[r.id] {
			seen[r.id] = true
			byID[r.id] = r.path
			unique = append(unique, r)
			if !r.sub && r.forkedFrom != "" && r.forkedFrom != r.id {
				if byForkParent == nil {
					byForkParent = map[string][]string{}
				}
				byForkParent[r.forkedFrom] = append(byForkParent[r.forkedFrom], r.id)
			}
		}
	}
	out = unique
	c.at = now
	snap := &rolloutSnapshot{rollouts: out, byID: byID, byForkParent: byForkParent, segments: segments}
	c.publishCompleted(snap)
	return snap, true
}

var rolloutRefreshGlob = filepath.Glob // the older-day and archive scan, replaceable in tests

// rolloutSegments is every rollout file rollouts lists (written in the last two weeks), each segment of a continued
// thread too, newest first: the token usage meter reads them all (usage_adapters.go), the session list a thread's
// newest.
func rolloutSegments(home string) []codexRollout {
	rollouts(home)
	c := rolloutCacheFor(home)
	c.lock("rolloutSegments")
	defer c.unlock()
	if c.completed == nil {
		return nil
	}
	return slices.Clone(c.completed.segments)
}

// pruneMetas keeps the session_meta of the rollouts just listed (recent and older), so a deleted or moved rollout
// does not stay for the life of the node. Into a new map: deleting from a map never gives its memory back.
func (c *rolloutCache) pruneMetas(recent []rolloutFile) {
	metas := make(map[string]rolloutMeta, min(len(c.metas), len(recent)+len(c.older)))
	for _, list := range [][]rolloutFile{recent, c.older} {
		for _, f := range list {
			if m, ok := c.metas[f.path]; ok {
				metas[f.path] = m
			}
		}
	}
	c.metaMu.Lock()
	c.metas = metas
	c.metaMu.Unlock()
}

// keepMeta is called with mu held. Snapshot readers take only metaMu, including
// when the refresh is waiting on a different file's header.
func (c *rolloutCache) keepMeta(path string, m rolloutMeta) {
	c.metaMu.Lock()
	c.metas[path] = m
	c.metaMu.Unlock()
}

const codexHeaderLineMax = usagemeterlocal.CodexHeaderLineMax

var codexLineReaders = sync.Pool{
	New: func() any { return bufio.NewReaderSize(nil, 32<<10) },
}

func codexRolloutReader(f *os.File) (io.Reader, func(), error) { return usagezst.OpenFile(f) }

// readRolloutMeta reads a rollout's first line (session_meta, tens of KB of instructions); whole says that line was all
// written, and only then is what it says worth keeping. Codex 0.167 creates the file empty and writes the line 8–19 ms
// later: a meta read in between and kept left the thread without a directory for good, and a start in that directory
// never found its thread (#2351).
func readRolloutMeta(path string) (m rolloutMeta, whole bool) {
	f, err := os.Open(path)
	if err != nil {
		return rolloutMeta{}, false
	}
	defer f.Close()
	reader, closeReader, err := codexRolloutReader(f)
	if err != nil {
		return rolloutMeta{}, false
	}
	defer closeReader()
	r := codexLineReaders.Get().(*bufio.Reader)
	r.Reset(io.LimitReader(reader, codexHeaderLineMax))
	line, err := r.ReadBytes('\n')
	r.Reset(nil)
	codexLineReaders.Put(r)
	whole = err == nil
	// Classification (UUID identity, extended-path strip, fork/subagent/root
	// rules) is the node-free rule shared with codexhistory.MetaCache.
	meta, recognized := codexhistory.ParseSessionMeta(line, whole)
	if !recognized {
		return rolloutMeta{}, whole
	}
	if err == io.EOF {
		whole = true // complete JSON session_meta at EOF without trailing newline (consistent with readCodexOriginIn)
	}
	m = rolloutMeta{
		threadID:   meta.ThreadID(),
		cwd:        meta.Cwd(),
		sub:        meta.Subagent(),
		root:       meta.Root(),
		forkedFrom: meta.ForkedFrom(),
		valid:      whole,
	}
	return m, whole
}

// metaOf is a rollout's session_meta, read once it is all written (rollouts older than the scan window are read on
// demand).
func metaOf(home, path string) rolloutMeta {
	m, _ := metaOfIn(home, path, nil)
	return m
}

func metaOfIn(home, path string, pass *codexListPass) (rolloutMeta, bool) {
	cache := rolloutCacheFor(home)
	c, snapshot := cache.tryLockRolloutCache(home, pass, "metaOfIn.lookup")
	if snapshot != nil {
		cache.metaMu.RLock()
		m, ok := cache.metas[path]
		cache.metaMu.RUnlock()
		if !m.valid {
			return rolloutMeta{}, ok
		}
		return m, true
	}
	if c == nil {
		return rolloutMeta{}, false
	}
	m, cached := c.metas[path]
	c.unlock()
	if cached && m.valid {
		return m, true
	}
	st, statErr := pass.stat(path)
	if statErr != nil || !st.Mode().IsRegular() {
		return rolloutMeta{}, true
	}
	if cached && m.negSize == st.Size() && m.negMtime.Equal(st.ModTime()) {
		return rolloutMeta{}, true
	}
	m, whole := readRolloutMeta(path)
	if whole && m.valid {
		if c, _ := cache.tryLockRolloutCache(home, pass, "metaOfIn.keepMeta"); c != nil {
			c.keepMeta(path, m)
			c.unlock()
		}
	} else {
		if c, _ := cache.tryLockRolloutCache(home, pass, "metaOfIn.keepNegative"); c != nil {
			if cur, exists := c.metas[path]; !exists || !cur.valid {
				c.keepMeta(path, rolloutMeta{negSize: st.Size(), negMtime: st.ModTime()})
			}
			c.unlock()
		}
	}
	return m, true
}

// rolloutThreadID uses the header as the authority; the filename is a fallback while a header is incomplete.
func rolloutThreadID(home, path string) string {
	return rolloutThreadIDIn(home, path, nil)
}

func rolloutThreadIDIn(home, path string, pass *codexListPass) string {
	m, ok := metaOfIn(home, path, pass)
	if !ok {
		return ""
	}
	if m.threadID != "" {
		return m.threadID
	}
	if id := rolloutID(path); id != "" && strings.HasSuffix(strings.TrimSuffix(path, ".zst"), id+".jsonl") {
		return id
	}
	return ""
}

// mainThread maps a subagent's thread to the conversation it belongs to; any other thread maps to itself.
func mainThread(home, id string) string {
	thread, _ := mainThreadRollout(home, id)
	return thread
}

func mainThreadRollout(home, id string) (string, string) {
	p := rolloutPath(home, id)
	if p == "" {
		return id, ""
	}
	if m := metaOf(home, p); m.sub && m.root != "" {
		if root := rolloutPath(home, m.root); root != "" {
			return m.root, root
		}
	}
	return id, p
}

// rolloutGlob is what rolloutPath globs with (a test counts the globs).
var rolloutGlob = filepath.Glob

// rolloutPath finds a session's rollout under a home by id.
func rolloutPath(home, id string) string { return rolloutPathIn(home, id, nil) }

// rolloutPathIn is rolloutPath with the look at the directories a miss depends on (missLook) taken once per home in a
// list pass (codexListPass): the list asks for every thread with no rollout each second, most of them twice.
func rolloutPathIn(home, id string, pass *codexListPass) string {
	_, byID, ok := rolloutsWithIndexIn(home, pass)
	if !ok {
		return ""
	}
	if p := byID[id]; p != "" && fileExistsIn(p, pass) {
		return p
	}
	if !validID(id) {
		return ""
	}
	if pass.refreshingRollouts(home) {
		// A miss in the completed rollout index says nothing about files the refresh has yet to see.
		return ""
	}
	look := pass.missLook(home)
	if look == nil {
		return ""
	}
	c, _ := rolloutCacheFor(home).tryLockRolloutCache(home, pass, "rolloutPathIn")
	if c == nil {
		return ""
	}
	hit, hitOK := c.hits[id]
	missed, ok := c.misses[id]
	if ok && look.at.Sub(missed.asked) > missAskedEvery {
		missed.asked = look.at
		c.misses[id] = missed
	}
	c.unlock()
	if hitOK {
		var matches []string
		if slices.Equal(dirStampsIn(hit.dirs, pass), hit.dirStamp) {
			matches = rolloutMatchesIn(home, id, hit.paths, pass)
			if pass.homeUnavailable(home) || pass.refreshingRollouts(home) {
				return ""
			}
		}
		if len(matches) > 0 {
			if slices.Equal(hit.stamp, look.stamp) {
				return newestFirstIn(matches, pass)[0]
			}
			// Another thread's recent rollout does not invalidate this one. A name for this thread may be its move or
			// continuation: look across history again, as the original lookup did.
			recent := look.recentNames()
			if pass.homeUnavailable(home) || pass.refreshingRollouts(home) {
				return ""
			}
			if !strings.Contains(recent, "-"+id) {
				look.keepHit(id, matches)
				return newestFirstIn(matches, pass)[0]
			}
		}
	}
	if ok && slices.Equal(missed.stamp, look.stamp) {
		return ""
	}
	// A directory changed since the miss, but no rollout name in them has this id: no glob across all of history (each
	// new rollout made every thread with none glob it again, 528 of them for 14 s of CPU).
	if ok {
		recent := look.recentNames()
		if pass.homeUnavailable(home) || pass.refreshingRollouts(home) {
			return ""
		}
		if !strings.Contains(recent, "-"+id) {
			look.keepMiss(id)
			return ""
		}
	}
	if pass.homeUnavailable(home) || pass.refreshingRollouts(home) {
		return ""
	}
	matches, _ := rolloutGlob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+id+"*.jsonl*"))
	matches = slices.DeleteFunc(matches, func(path string) bool { return rolloutID(path) == "" || rolloutThreadIDIn(home, path, pass) != id })
	if pass.homeUnavailable(home) || pass.refreshingRollouts(home) {
		return ""
	}
	if len(matches) == 0 {
		matches, _ = rolloutGlob(filepath.Join(home, "archived_sessions", "rollout-*-"+id+"*.jsonl*"))
		matches = slices.DeleteFunc(matches, func(path string) bool { return rolloutID(path) == "" || rolloutThreadIDIn(home, path, pass) != id })
		if pass.homeUnavailable(home) || pass.refreshingRollouts(home) {
			return ""
		}
	}
	if len(matches) == 0 {
		// A rollout moved between the two globs (unarchived from archived_sessions into an older day) is in neither.
		// The move changed a directory the look stamped: no miss on this look, so the next one globs again.
		if slices.Equal(dirStamps(look.dirs), look.stamp) {
			look.keepMiss(id)
		}
		return ""
	}
	look.keepHit(id, matches)
	return newestFirstIn(matches, pass)[0]
}

// rolloutMatches revalidates cached paths without holding rolloutCaches' lock: rolloutThreadID's metadata cache takes
// that lock itself. A vanished file or a header that no longer names id is not a hit, and forces a fresh glob.
func rolloutMatches(home, id string, paths []string) []string {
	return rolloutMatchesIn(home, id, paths, nil)
}

func rolloutMatchesIn(home, id string, paths []string, pass *codexListPass) []string {
	matches := make([]string, 0, len(paths))
	for _, path := range paths {
		if pass.homeUnavailable(home) {
			return nil
		}
		if fileExistsIn(path, pass) && rolloutThreadIDIn(home, path, pass) == id {
			matches = append(matches, path)
		}
	}
	return matches
}

// rolloutMiss is a thread rolloutPath found no rollout of: the missStamp it holds for, and when it was last asked about
// (to within missAskedEvery). One not asked about for missKeptFor is let go when the older days are listed, so the
// misses kept are those of threads still asked about.
type rolloutMiss struct {
	stamp []int64
	asked time.Time
}

// rolloutHit is a thread's matching paths at one missLook. Unlike a miss it is checked against the files on every call;
// several continuation segments stay together so newestFirst still picks among all of them. Their parent directories'
// stamps notice a new segment in the same old day directory immediately, without waiting for the minute listing.
type rolloutHit struct {
	paths    []string
	dirs     []string
	stamp    []int64
	dirStamp []int64
}

const (
	missAskedEvery = 10 * time.Second
	missKeptFor    = 2 * time.Minute
)

// missLook is one look at the directories a new rollout appears in (missDirs): their missStamp, when it was taken and,
// once asked for, the rollout names in them.
type missLook struct {
	home  string
	at    time.Time
	dirs  []string
	stamp []int64
	names *string
	pass  *codexListPass
}

func newMissLook(home string) *missLook { return newMissLookIn(home, nil, false) }

func newMissLookIn(home string, pass *codexListPass, refresh bool) *missLook {
	now := time.Now()
	dirs := missDirs(home, now)
	// A renewed look after a relist or timeout needs fresh stamps, as do the checks after globbing.
	stampPass := pass
	if refresh {
		stampPass = nil
	}
	if _, err := stampPass.stat(home); errors.Is(err, os.ErrNotExist) {
		return &missLook{home: home, at: now, dirs: dirs, stamp: make([]int64, len(dirs)), pass: pass}
	}
	return &missLook{home: home, at: now, dirs: dirs, stamp: dirStampsIn(dirs, stampPass), pass: pass}
}

// settled: no directory changed in the second before the look. One changed within it may change again within its
// mtime's granularity (a coarse clock tick) without its mtime moving, so nothing seen then is kept for later looks.
func (l *missLook) settled() bool { return slices.Max(l.stamp) < l.at.Add(-time.Second).UnixNano() }

// relistedSince: a listing of every directory of home (relistMisses) began after at.
func relistedSince(home string, at time.Time) bool {
	relisted, _ := relistedSinceIn(home, at, nil)
	return relisted
}

func relistedSinceIn(home string, at time.Time, pass *codexListPass) (bool, bool) {
	c, _ := rolloutCacheFor(home).tryLockRolloutCache(home, pass, "relistedSinceIn")
	if c == nil {
		return false, false
	}
	defer c.unlock()
	return c.relistedAt.After(at), true
}

// keepHit records the paths found for id as of the look, under the same settled and relist safeguards as a miss. A hit
// and a miss for one id cannot coexist. The older-day listing lets a hit go when it names a rollout of the thread the
// hit does not have (a continuation in another old day directory), and the next lookup reads the current set once.
func (l *missLook) keepHit(id string, paths []string) {
	if l.pass.refreshingRollouts(l.home) || !l.settled() {
		return
	}
	dirs := rolloutMatchDirs(paths)
	dirStamp := dirStamps(dirs)
	if slices.Max(dirStamp) >= l.at.Add(-time.Second).UnixNano() {
		return // a segment was added or moved in the old directory just now: the next look checks it again
	}
	c, _ := rolloutCacheFor(l.home).tryLockRolloutCache(l.home, l.pass, "missLook.keepHit")
	if c == nil {
		return
	}
	defer c.unlock()
	if c.relistedAt.After(l.at) {
		return
	}
	if c.hits == nil {
		c.hits = map[string]rolloutHit{}
	}
	delete(c.misses, id)
	c.hits[id] = rolloutHit{paths: slices.Clone(paths), dirs: dirs, stamp: slices.Clone(l.stamp), dirStamp: dirStamp}
}

func rolloutMatchDirs(paths []string) []string {
	dirs := make([]string, 0, len(paths))
	for _, path := range paths {
		if dir := filepath.Dir(path); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return dirs
}

// keepMiss records that id has no rollout as of the look, unless it is not settled, or a listing of every directory
// began after it: that listing knows more, and may just have let this miss go for a rollout written meanwhile into an
// older day. The next look decides then.
func (l *missLook) keepMiss(id string) {
	if !l.settled() {
		return
	}
	c, _ := rolloutCacheFor(l.home).tryLockRolloutCache(l.home, l.pass, "missLook.keepMiss")
	if c == nil {
		return
	}
	defer c.unlock()
	if c.relistedAt.After(l.at) {
		return
	}
	if c.misses == nil {
		c.misses = map[string]rolloutMiss{}
	}
	delete(c.hits, id)
	asked := l.at
	if m, ok := c.misses[id]; ok && m.asked.After(asked) {
		asked = m.asked
	}
	c.misses[id] = rolloutMiss{stamp: l.stamp, asked: asked}
}

// recentNames are the rollout names in the look's directories, "\n" after each: listed once per look, and kept for
// later looks while the directories stay as they were when the look was settled. A name with "-<id>" in it may be the
// thread's rollout, which only rolloutPath's glob and the rollout's header tell; a name without it is not.
func (l *missLook) recentNames() string {
	if l.names != nil {
		return *l.names
	}
	cache := rolloutCacheFor(l.home)
	c, _ := cache.tryLockRolloutCache(l.home, l.pass, "missLook.recentNames.lookup")
	if c == nil {
		return ""
	}
	names, ok := c.recentNames, c.recentStamp != nil && slices.Equal(c.recentStamp, l.stamp)
	c.unlock()
	if !ok {
		var paths []string
		for _, dir := range l.dirs {
			found, _ := rolloutGlob(filepath.Join(dir, "rollout-*.jsonl*"))
			paths = append(paths, found...)
		}
		names = rolloutNames(paths)
		// Kept only when no directory changed while they were listed: a rollout moved between two of them meanwhile
		// may be in neither list.
		if l.settled() && slices.Equal(dirStamps(l.dirs), l.stamp) {
			if c, _ := cache.tryLockRolloutCache(l.home, l.pass, "missLook.recentNames.keep"); c != nil {
				c.recentNames, c.recentStamp = names, l.stamp
				c.unlock()
			}
		}
	}
	l.names = &names
	return names
}

func rolloutNames(paths []string) string {
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(filepath.Base(p))
		b.WriteByte('\n')
	}
	return b.String()
}

// relistMisses checks the misses against every rollout on disk (all, listed after look was taken). A thread whose id
// is in no name has no rollout anywhere: its miss holds, from now on for look's stamp when look is settled. One whose
// id is in a name is let go, to be globbed (and the rollout's header read) at its next look, and so is one not asked
// about for missKeptFor. A hit is let go when this listing names a rollout of its thread it does not have (a
// continuation in another old day directory, a copy), and kept otherwise (relistHits). Into new maps: deleting from a
// map never gives its memory back.
func (c *rolloutCache) relistMisses(all []string, look *missLook) {
	c.relistedAt = look.at
	c.relistHits(all)
	if len(c.misses) == 0 {
		return
	}
	names := rolloutNames(all)
	settled := look.settled()
	kept := make(map[string]rolloutMiss, len(c.misses))
	for id, m := range c.misses {
		switch {
		case look.at.Sub(m.asked) > missKeptFor || strings.Contains(names, "-"+id):
		case settled:
			kept[id] = rolloutMiss{stamp: look.stamp, asked: m.asked}
		default:
			kept[id] = m
		}
	}
	c.misses = kept
}

// relistHits keeps the hits whose thread the listing (all) names in exactly the paths the hit has. Threads whose
// rollout Codex compressed (.jsonl.zst, #17768) are hits outside the window, hundreds of them on a long-used computer;
// letting every hit go each minute globbed each of them across all of history again (#17809), as the misses did before
// relistMisses kept them (528 threads, 14 s of CPU every minute).
func (c *rolloutCache) relistHits(all []string) {
	if len(c.hits) == 0 {
		return
	}
	listed := make(map[string][]string, len(c.hits))
	for _, p := range all {
		if id := rolloutID(p); id != "" {
			if _, ok := c.hits[id]; ok {
				listed[id] = append(listed[id], p)
			}
		}
	}
	kept := make(map[string]rolloutHit, len(c.hits))
	for id, h := range c.hits {
		paths := listed[id]
		if len(paths) == len(h.paths) && !slices.ContainsFunc(paths, func(p string) bool { return !slices.Contains(h.paths, p) }) {
			kept[id] = h
		}
	}
	c.hits = kept
}

// missDirs are the directories a new rollout appears in: the day directories of the window, where a thread's rollout
// is created, and archived_sessions, where an archived one moves.
func missDirs(home string, now time.Time) []string {
	days := int(codexWindow / (24 * time.Hour))
	out := make([]string, 0, days+2)
	for d := 0; d <= days; d++ {
		day := now.AddDate(0, 0, -d)
		out = append(out, filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
	}
	return append(out, filepath.Join(home, "archived_sessions"))
}

// missStamp is when the directories a new rollout appears in (missDirs) were last changed (0: not there). A file
// created or moved into one changes its mtime.
func missStamp(home string) []int64 { return dirStamps(missDirs(home, time.Now())) }

func dirStamps(dirs []string) []int64 {
	return dirStampsIn(dirs, nil)
}

func dirStampsIn(dirs []string, pass *codexListPass) []int64 {
	out := make([]int64, len(dirs))
	var parentMissing map[string]bool
	for i, dir := range dirs {
		if pass != nil && nodekit.CleanAbsolutePollPath(dir) {
			parent := nodekit.PollParentDir(dir)
			missing, checked := parentMissing[parent]
			if !checked {
				_, perr := pass.stat(parent)
				missing = errors.Is(perr, os.ErrNotExist)
				if parentMissing == nil {
					parentMissing = make(map[string]bool, 4)
				}
				parentMissing[parent] = missing
			}
			if missing {
				continue
			}
		}
		st, err := pass.stat(dir)
		if err == nil {
			out[i] = st.ModTime().UnixNano()
		}
	}
	return out
}

func fileExistsIn(path string, pass *codexListPass) bool {
	_, err := pass.stat(path)
	return err == nil
}

// codexSession is the last fallback for other hosts: the newest unclaimed conversation in the pane's directory.
func (n *Node) codexSession(a host.Agent, taken map[string]host.Agent) string {
	if strings.LastIndex(a.Title, " | ") > 0 {
		return "" // a named thread could not be identified: never substitute another conversation from its directory
	}
	cwd := a.ForegroundCwd
	if cwd == "" {
		cwd = a.Cwd
	}
	home := n.codexPaneHome(a.PaneID)
	for _, r := range rollouts(home) {
		id := n.codexPublicID(home, r.id)
		if _, used := taken[id]; !used && !r.sub && r.cwd != "" && (r.cwd == cwd || r.cwd == a.Cwd) {
			return id
		}
	}
	return ""
}

func codexTitleName(title string) (string, func(string) bool, bool) {
	return codexrewrite.TitleName(title)
}

// codexByTitle finds the thread a Codex pane shows by the name in its title (codexTitleName). Of several threads with
// that name it keeps prefer (what the host or a start said). A herdr pane with an ambiguous title waits for stronger
// evidence. claimed prevents keeping a stale id when a uniquely matching thread is already taken.
func (n *Node) codexByTitle(home string, a host.Agent, prefer string, taken map[string]host.Agent) (bestID string, claimed bool) {
	_, match, ok := codexTitleName(a.Title)
	if !ok {
		return "", false
	}
	var best string
	var bestAt time.Time
	matches := 0
	for _, id := range threadsNamed(home, match) {
		p := rolloutPath(home, id)
		if p != "" && metaOf(home, p).sub {
			continue // a pane shows its conversation, never a subagent's thread
		}
		matches++
		public := n.codexPublicID(home, id)
		if _, used := taken[public]; used {
			claimed = true
			continue
		}
		if id == prefer || public == prefer {
			return id, claimed
		}
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && (best == "" || st.ModTime().After(bestAt)) {
			best, bestAt = id, st.ModTime()
		}
	}
	kind := host.ParsePane(a.PaneID).Kind
	if matches > 1 && (kind == host.Herdr || kind == host.HerdrCore) {
		return "", false // an ambiguous name neither identifies a thread nor contradicts a reported id
	}
	return best, claimed
}

// threadTitle is the name the agent gave the thread (<home>/session_index.jsonl, last entry wins); re-read on change.
func threadTitle(home, id string) string {
	title, _ := threadTitleIn(home, id, nil)
	return title
}

func threadTitleIn(home, id string, pass *codexListPass) (string, bool) {
	if pass == nil {
		return rolloutCacheFor(home).titles.reload(home).title(id), true
	}
	if pass.homeUnavailable(home) {
		return "", false
	}
	titles, ok := pass.titles[home]
	if !ok {
		titles = rolloutCacheFor(home).titles.published.Load()
		pass.titles[home] = titles
	}
	return titles.title(id), true
}

// threadFormerlyNamed says whether session_index.jsonl gave thread id a name that passes match before its latest one:
// the thread was renamed, and a title that still shows the earlier name is that same thread's.
func threadFormerlyNamed(home, id string, match func(string) bool) bool {
	titles := rolloutCacheFor(home).titles.reload(home)
	for _, t := range titles.former[id] {
		if match(t) {
			return true
		}
	}
	return false
}

// threadsNamed lists the threads whose name passes match.
func threadsNamed(home string, match func(string) bool) []string {
	titles := rolloutCacheFor(home).titles.reload(home)
	var out []string
	for id, t := range titles.byID {
		if match(t) {
			out = append(out, id)
		}
	}
	return out
}

type threadTitleCache struct {
	mu        sync.Mutex
	parsed    *threadTitleSnapshot // retained under mu so a reappearing index with the same mtime can be reused
	published atomic.Pointer[threadTitleSnapshot]
}

// The maps and former-name slices are immutable after publication.
type threadTitleSnapshot struct {
	byID   map[string]string
	former map[string][]string
	mtime  time.Time
}

var emptyThreadTitleSnapshot threadTitleSnapshot

func (s *threadTitleSnapshot) title(id string) string {
	if s == nil {
		return ""
	}
	return s.byID[id]
}

func (c *threadTitleCache) reload(home string) *threadTitleSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reloadLocked(home)
}

// reloadLocked reads a home's session_index.jsonl when it changed. The title mutex serializes publication.
func (c *threadTitleCache) reloadLocked(home string) *threadTitleSnapshot {
	path := filepath.Join(home, "session_index.jsonl")
	st, err := os.Stat(path)
	if err != nil {
		// A missing index supplies neither a title nor evidence of a rename.
		c.published.Store(&emptyThreadTitleSnapshot)
		return &emptyThreadTitleSnapshot
	}
	if c.parsed == nil || !st.ModTime().Equal(c.parsed.mtime) {
		titles, former := readThreadTitleIndex(path)
		c.parsed = &threadTitleSnapshot{byID: titles, former: former, mtime: st.ModTime()}
	}
	c.published.Store(c.parsed)
	return c.parsed
}

// Tests can block or count title index opens, including opens on index workers.
var openThreadTitleIndex atomic.Pointer[func(string) (*os.File, error)]

func readThreadTitleIndex(path string) (map[string]string, map[string][]string) {
	var open func(string) (*os.File, error)
	if hook := openThreadTitleIndex.Load(); hook != nil {
		open = *hook
	}
	return codexrewrite.ReadThreadTitleIndex(path, open)
}
