package node

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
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
	started    time.Time // thread creation timestamp from session_meta.timestamp (zero when absent)
	sub        bool      // a subagent: thread_source "subagent", or a source of {"subagent": …}
	root       string    // the conversation a subagent belongs to (session_id, else parent_thread_id); "" when not given
	forkedFrom string    // non-subagent parent thread id from session_meta.payload.forked_from_id
	valid      bool      // true once a complete session_meta line was parsed (never changes after)
}

// rolloutCache is one rollout home's scan (Codex: ~/.codex, a compatible CLI: the CLI-specific data directory — the same layout).
type rolloutCache struct {
	mu             sync.Mutex // protects rollout data while the filesystem may be waiting for access
	holder         atomic.Pointer[rolloutLockHolder]
	at             time.Time
	completed      *rolloutSnapshot
	published      atomic.Pointer[rolloutSnapshot] // the last completed snapshot, readable without mu
	refresh        atomic.Pointer[rolloutRefresh]  // non-nil only while the holder of mu is scanning rollouts
	unavailableLog codexhome.UnavailableLogGate
	scanner        *codexhistory.RolloutScanner
	olderStaleZst  nodekit.StaleZstDirCache // settled older dir -> compressed .jsonl.zst paths already past codexWindow
	lookups        codexhistory.LookupCache
	titles         codexhistory.TitleCache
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
	titles   *codexhistory.TitleSnapshot
	indexRun *codexhome.ScanRun // the home index run performing this refresh, if any
}

var rolloutCaches = struct {
	sync.Mutex
	byHome map[string]*rolloutCache
}{byHome: map[string]*rolloutCache{}}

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
func (n *Node) codexPathIn(id string, pass *rolloutRound) string {
	if s, ok := n.codexSource(id); ok {
		return rolloutPathIn(s.home, s.thread, pass)
	}
	return rolloutPathIn(n.legacyCodexHome(), id, pass)
}
func (n *Node) codexTitleIn(id string, pass *rolloutRound) (string, bool) {
	if s, ok := n.codexSource(id); ok {
		return threadTitleIn(s.home, s.thread, pass)
	}
	return threadTitleIn(n.codexHome(), id, pass)
}

func cacheFor(home string) *rolloutCache {
	c := rolloutCaches.byHome[home]
	if c == nil {
		c = &rolloutCache{scanner: codexhistory.NewRolloutScanner(codexhistory.NewMetaCache(codexhistory.WithMetaOpen(codexRolloutReader)))}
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
func (c *rolloutCache) tryLockRolloutCache(home string, pass *rolloutRound, site string) (*rolloutCache, *rolloutSnapshot) {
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
func (c *rolloutCache) useRolloutSnapshotOnContention(home string, pass *rolloutRound) *rolloutSnapshot {
	if pass == nil {
		return nil
	}
	holder, held := c.lockHolder()
	refresh := c.refresh.Load()
	failure := pass.useRolloutRefresh(home, refresh)
	if failure.Reason() == "" {
		return refresh.previous
	}
	// The mutex can be held before its holder is recorded or after the record is cleared.
	if refresh == nil {
		if snapshot := c.published.Load(); snapshot != nil && pass.index.CanUseSnapshotForBusyCache(home, held) {
			pass.pinRolloutSnapshot(home, snapshot, c.titles.Published())
			return snapshot
		}
	}
	failure = failure.WithLock(holder, held)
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

func rolloutsIn(home string, pass *rolloutRound) ([]codexRollout, bool) {
	list, _, ok := scanRollouts(home, pass, nil)
	return list, ok
}

func scanRollouts(home string, pass *rolloutRound, indexRun *codexhome.ScanRun) ([]codexRollout, map[string]string, bool) {
	snap, ok := scanRolloutsSnapshot(home, pass, indexRun)
	if !ok || snap == nil {
		return nil, nil, false
	}
	return snap.rollouts, snap.byID, true
}

func scanRolloutsSnapshot(home string, pass *rolloutRound, indexRun *codexhome.ScanRun) (*rolloutSnapshot, bool) {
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
	c.refresh.Store(&rolloutRefresh{started: now, previous: c.completed, titles: c.titles.Published(), indexRun: indexRun})
	defer c.refresh.Store(nil)
	var look *missLook
	staleZst := c.olderStaleZst.NewPass(now, usagemeterlocal.CodexWindow)
	index := c.scanner.Scan(
		home, now, usagemeterlocal.CodexWindow, time.Minute, nodekit.PollExistsSettle,
		usagemeterlocal.RecentRolloutDirs(home, now),
		filepath.Glob, rolloutRefreshGlob, rolloutID, staleZst,
		func() { look = newMissLookIn(home, nil, false) }, // before listing: a rollout written meanwhile moves a directory past this stamp
		func(all []string, olderDirs map[string]bool) {
			c.olderStaleZst.Prune(olderDirs)
			c.lookups.Relist(all, look.at, look.stamp, look.settled(), rolloutID)
		},
	)
	out := make([]codexRollout, 0, len(index.Rollouts))
	for _, r := range index.Rollouts {
		out = append(out, codexRollout{id: r.ID, path: r.Path, mtime: r.Mtime, rolloutMeta: nodeRolloutMeta(r.Meta)})
	}
	segments := make([]codexRollout, 0, len(index.Segments))
	for _, r := range index.Segments {
		segments = append(segments, codexRollout{id: r.ID, path: r.Path, mtime: r.Mtime, rolloutMeta: nodeRolloutMeta(r.Meta)})
	}
	c.at = now
	snap := &rolloutSnapshot{rollouts: out, byID: index.ByID, byForkParent: index.ByForkParent, segments: segments}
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

func codexRolloutReader(f *os.File) (io.Reader, func(), error) { return usagezst.OpenFile(f) }

// readRolloutMeta reads a rollout's first line (session_meta, tens of KB of instructions); whole says that line was all
// written, and only then is what it says worth keeping. Codex 0.167 creates the file empty and writes the line 8–19 ms
// later: a meta read in between and kept left the thread without a directory for good, and a start in that directory
// never found its thread (#2351).
func readRolloutMeta(path string) (m rolloutMeta, whole bool) {
	meta, whole := codexhistory.ReadSessionMeta(path, codexRolloutReader)
	return nodeRolloutMeta(meta), whole
}

// nodeRolloutMeta adapts the shared library value to the root's embedded
// record, whose fields dozens of node call sites read directly.
func nodeRolloutMeta(m codexhistory.Meta) rolloutMeta {
	return rolloutMeta{
		threadID:   m.ThreadID(),
		cwd:        m.Cwd(),
		started:    m.StartedAt(),
		sub:        m.Subagent(),
		root:       m.Root(),
		forkedFrom: m.ForkedFrom(),
		valid:      m.Valid(),
	}
}

// metaOf is a rollout's session_meta, read once it is all written (rollouts older than the scan window are read on
// demand).
func metaOf(home, path string) rolloutMeta {
	m, _ := metaOfIn(home, path, nil)
	return m
}

func metaOfIn(home, path string, pass *rolloutRound) (rolloutMeta, bool) {
	cache := rolloutCacheFor(home)
	metas := cache.scanner.Metas()
	c, snapshot := cache.tryLockRolloutCache(home, pass, "metaOfIn.lookup")
	if snapshot != nil {
		m, ok := metas.Get(path)
		if !m.Valid() {
			return rolloutMeta{}, ok
		}
		return nodeRolloutMeta(m), true
	}
	if c == nil {
		return rolloutMeta{}, false
	}
	m, cached := metas.Get(path)
	c.unlock()
	if cached && m.Valid() {
		return nodeRolloutMeta(m), true
	}
	st, statErr := pass.files().stat(path)
	if statErr != nil || !st.Mode().IsRegular() {
		return rolloutMeta{}, true
	}
	if cached && m.Fresh(st.Size(), st.ModTime()) {
		return rolloutMeta{}, true
	}
	m, whole := metas.ReadMeta(path)
	if whole && m.Valid() {
		if c, _ := cache.tryLockRolloutCache(home, pass, "metaOfIn.keepMeta"); c != nil {
			metas.Keep(path, m)
			c.unlock()
		}
	} else {
		if c, _ := cache.tryLockRolloutCache(home, pass, "metaOfIn.keepNegative"); c != nil {
			if cur, exists := metas.Get(path); !exists || !cur.Valid() {
				metas.KeepNegative(path, st.Size(), st.ModTime())
			}
			c.unlock()
		}
	}
	return nodeRolloutMeta(m), true
}

func rolloutThreadID(home, path string) string { return rolloutThreadIDIn(home, path, nil) }
func rolloutThreadIDIn(home, path string, pass *rolloutRound) string {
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

func rolloutPathIn(home, id string, pass *rolloutRound) string {
	_, byID, ok := scanRollouts(home, pass, nil)
	if !ok {
		return ""
	}
	if p := byID[id]; p != "" && fileExistsIn(p, pass.files()) {
		return p
	}
	if !validID(id) || pass.refreshingRollouts(home) {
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
	hit, hitOK, missStamp, missOK := c.lookups.Lookup(id, look.at)
	c.unlock()
	return codexhistory.ResolvePath(
		home, id, look.stamp, hit, hitOK, missStamp, missOK,
		func() bool { return pass.homeUnavailable(home) || pass.refreshingRollouts(home) },
		func(dirs []string, usePass bool) []int64 {
			if usePass {
				return dirStampsIn(dirs, pass.files())
			}
			return dirStampsIn(dirs, nil)
		},
		func(paths []string) []string { return rolloutMatchesIn(home, id, paths, pass) },
		func(matches []string) string { return newestFirstIn(matches, pass.files())[0] },
		look.recentNames,
		rolloutGlob,
		func(matches []string) []string {
			return slices.DeleteFunc(matches, func(path string) bool { return rolloutID(path) == "" || rolloutThreadIDIn(home, path, pass) != id })
		},
		func(matches []string) { look.keepHit(id, matches) },
		func() { look.keepMiss(id) },
		look.dirs,
	)
}

// rolloutMatchesIn revalidates cached paths without holding rolloutCaches' lock: rolloutThreadIDIn's metadata cache takes
// that lock itself. A vanished file or a header that no longer names id is not a hit, and forces a fresh glob.
func rolloutMatchesIn(home, id string, paths []string, pass *rolloutRound) []string {
	matches := make([]string, 0, len(paths))
	for _, path := range paths {
		if pass.homeUnavailable(home) {
			return nil
		}
		if fileExistsIn(path, pass.files()) && rolloutThreadIDIn(home, path, pass) == id {
			matches = append(matches, path)
		}
	}
	return matches
}

// missLook is one look at the directories a new rollout appears in (missDirs): their missStamp, when it was taken and,
// once asked for, the rollout names in them.
type missLook struct {
	home  string
	at    time.Time
	dirs  []string
	stamp []int64
	names *string
	pass  *rolloutRound
}

func newMissLookIn(home string, pass *rolloutRound, refresh bool) *missLook {
	now := time.Now()
	dirs := codexhistory.MissDirs(home, now, usagemeterlocal.CodexWindow)
	// A renewed look after a relist or timeout needs fresh stamps, as do the checks after globbing.
	stamps := pass.files()
	if refresh {
		stamps = nil
	}
	if _, err := stamps.stat(home); errors.Is(err, os.ErrNotExist) {
		return &missLook{home: home, at: now, dirs: dirs, stamp: make([]int64, len(dirs)), pass: pass}
	}
	return &missLook{home: home, at: now, dirs: dirs, stamp: dirStampsIn(dirs, stamps), pass: pass}
}

func (l *missLook) settled() bool { return slices.Max(l.stamp) < l.at.Add(-time.Second).UnixNano() }

func relistedSinceIn(home string, at time.Time, pass *rolloutRound) (bool, bool) {
	c, _ := rolloutCacheFor(home).tryLockRolloutCache(home, pass, "relistedSinceIn")
	if c == nil {
		return false, false
	}
	defer c.unlock()
	return c.lookups.RelistedSince(at), true
}

func (l *missLook) keepHit(id string, paths []string) {
	if l.pass.refreshingRollouts(l.home) || !l.settled() {
		return
	}
	dirs := codexhistory.MatchDirs(paths)
	dirStamp := dirStampsIn(dirs, nil)
	if slices.Max(dirStamp) >= l.at.Add(-time.Second).UnixNano() {
		return
	}
	c, _ := rolloutCacheFor(l.home).tryLockRolloutCache(l.home, l.pass, "missLook.keepHit")
	if c == nil {
		return
	}
	defer c.unlock()
	c.lookups.KeepHit(id, l.at, paths, dirs, l.stamp, dirStamp)
}

func (l *missLook) keepMiss(id string) {
	if !l.settled() {
		return
	}
	c, _ := rolloutCacheFor(l.home).tryLockRolloutCache(l.home, l.pass, "missLook.keepMiss")
	if c == nil {
		return
	}
	defer c.unlock()
	c.lookups.KeepMiss(id, l.at, l.stamp)
}

func (l *missLook) recentNames() string {
	if l.names != nil {
		return *l.names
	}
	cache := rolloutCacheFor(l.home)
	c, _ := cache.tryLockRolloutCache(l.home, l.pass, "missLook.recentNames.lookup")
	if c == nil {
		return ""
	}
	names, ok := c.lookups.RecentNames(l.stamp)
	c.unlock()
	if !ok {
		var paths []string
		for _, dir := range l.dirs {
			found, _ := rolloutGlob(filepath.Join(dir, "rollout-*.jsonl*"))
			paths = append(paths, found...)
		}
		names = codexhistory.RolloutNames(paths)
		if l.settled() && slices.Equal(dirStampsIn(l.dirs, nil), l.stamp) {
			if c, _ := cache.tryLockRolloutCache(l.home, l.pass, "missLook.recentNames.keep"); c != nil {
				c.lookups.SetRecentNames(names, l.stamp)
				c.unlock()
			}
		}
	}
	l.names = &names
	return names
}

func dirStampsIn(dirs []string, pass *listFS) []int64 {
	if pass == nil {
		return codexhistory.DirStamps(dirs, os.Stat, nil)
	}
	var parentMissing map[string]bool
	return codexhistory.DirStamps(dirs, pass.stat, func(dir string) bool {
		if !nodekit.CleanAbsolutePollPath(dir) {
			return false
		}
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
		return missing
	})
}

func fileExistsIn(path string, pass *listFS) bool {
	_, err := pass.stat(path)
	return err == nil
}

// codexSession is the last fallback for other hosts: the newest unclaimed conversation in the pane's directory.
func (n *Node) codexSession(a host.Agent, taken map[string]host.Agent) string {
	return n.codexSessionWith(codexhome.PaneUpdate{}, a, taken)
}

func (n *Node) codexSessionWith(update codexhome.PaneUpdate, a host.Agent, taken map[string]host.Agent) string {
	if strings.LastIndex(a.Title, " | ") > 0 {
		return "" // a named thread could not be identified: never substitute another conversation from its directory
	}
	cwd := a.ForegroundCwd
	if cwd == "" {
		cwd = a.Cwd
	}
	home := n.codexPaneHome(a.PaneID)
	postStartup := !n.codexPanes.AppearedAtFrom(update, a.PaneID).IsZero()
	matched := ""
	for _, r := range rollouts(home) {
		id := n.codexPublicID(home, r.id)
		if !n.codexPanes.AllowRolloutGuessWith(update, a.PaneID, id, r.started) {
			continue
		}
		if _, used := taken[id]; !used && !r.sub && r.cwd != "" && (r.cwd == cwd || r.cwd == a.Cwd) {
			if !postStartup {
				return id
			}
			if matched != "" && matched != id {
				return "" // ambiguous post-startup candidates: refuse to guess
			}
			matched = id
		}
	}
	return matched
}

// codexByTitle finds the thread a Codex pane shows by the name in its title (codexrewrite.TitleName). Of several threads with
// that name it keeps prefer (what the host or a start said). A herdr pane with an ambiguous title waits for stronger
// evidence. claimed prevents keeping a stale id when a uniquely matching thread is already taken.
func (n *Node) codexByTitle(home string, a host.Agent, prefer string, taken map[string]host.Agent) (bestID string, claimed bool) {
	_, match, ok := codexrewrite.TitleName(a.Title)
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

func threadTitleIn(home, id string, pass *rolloutRound) (string, bool) {
	if pass == nil {
		return rolloutCacheFor(home).titles.Reload(home).Title(id), true
	}
	if pass.homeUnavailable(home) {
		return "", false
	}
	titles, ok := pass.titles[home]
	if !ok {
		titles = rolloutCacheFor(home).titles.Published()
		pass.titles[home] = titles
	}
	return titles.Title(id), true
}

// threadFormerlyNamed says whether session_index.jsonl gave thread id a name that passes match before its latest one:
// the thread was renamed, and a title that still shows the earlier name is that same thread's.
func threadFormerlyNamed(home, id string, match func(string) bool) bool {
	return rolloutCacheFor(home).titles.Reload(home).FormerlyNamed(id, match)
}

// threadsNamed lists the threads whose name passes match.
func threadsNamed(home string, match func(string) bool) []string {
	return rolloutCacheFor(home).titles.Reload(home).ThreadsNamed(match)
}
