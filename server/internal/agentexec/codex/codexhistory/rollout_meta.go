package codexhistory

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/localpath"
)

// RolloutWindow is how many calendar days of session day directories a rollout
// scan lists as recent. It mirrors usagemeterlocal.CodexWindow without importing
// the node-side meter package.
const RolloutWindow = 14 * 24 * time.Hour

// MetaSettle is how long a negative (empty/half-written) header is cached by
// size and mtime before the file is opened again. It mirrors
// nodekit.PollExistsSettle.
const MetaSettle = 2 * time.Second

// ScanInterval is the recent-directory scan TTL. It mirrors the node root's
// rolloutScanInterval.
const ScanInterval = 5 * time.Second

// OlderRelistInterval is how often the day directories before the window and
// archived sessions are listed again.
const OlderRelistInterval = time.Minute

// RolloutIDPatternSource is the filename identity pattern for a rollout: a
// canonical UUID, optional continuation UUID segments, and the .jsonl[.zst]
// suffix. The node root and this package share the source so the two identity
// answers cannot drift.
const RolloutIDPatternSource = `([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:_[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})*\.jsonl(?:\.zst)?$`

// RolloutIDPattern matches a complete rollout filename. It uses lazyre like
// the node root's identity regex so package init does not compile the pattern.
var RolloutIDPattern = lazyre.New(RolloutIDPatternSource)

// Meta is what a rollout's first line (session_meta) says about its thread.
// Every field is unexported and the values leave through predicates, so the
// library adds no exported record shape (app-exported-record stays zero).
type Meta struct {
	threadID   string
	cwd        string
	sub        bool      // a subagent: thread_source "subagent", or a source of {"subagent": …}
	root       string    // the conversation a subagent belongs to
	forkedFrom string    // non-subagent parent thread id from session_meta.payload.forked_from_id
	valid      bool      // true once a complete session_meta line was parsed
	negSize    int64     // file size when last negative parse occurred (valid == false)
	negMtime   time.Time // file mtime when last negative parse occurred (valid == false)
}

// Cwd reports the working directory the header names.
func (m Meta) Cwd() string { return m.cwd }

// ThreadID reports the authoritative header thread id, "" when absent.
func (m Meta) ThreadID() string { return m.threadID }

// Subagent reports whether the rollout belongs to a subagent.
func (m Meta) Subagent() bool { return m.sub }

// Root reports the owning conversation of a subagent rollout.
func (m Meta) Root() string { return m.root }

// ForkedFrom reports the parent thread a non-subagent rollout forked from.
func (m Meta) ForkedFrom() string { return m.forkedFrom }

// Valid reports whether a complete session_meta line was parsed.
func (m Meta) Valid() bool { return m.valid }

// header is the session_meta payload subset the rollout rules read. It stays
// unexported: the library's app-exported-record count is zero and the parse
// rule returns the field-free Meta value instead.
type header struct {
	ID           string          `json:"id"`
	Cwd          string          `json:"cwd"`
	SessionID    string          `json:"session_id"`
	ParentThread string          `json:"parent_thread_id"`
	ForkedFrom   string          `json:"forked_from_id"`
	ThreadSource string          `json:"thread_source"`
	Source       json.RawMessage `json:"source"`
}

// ParseSessionMeta parses one rollout first line and applies the thread
// identity/subagent rules. recognized is false when the line is not a
// session_meta object. whole says whether the line was read completely; a
// complete line at EOF without a trailing newline is whole too.
func ParseSessionMeta(line []byte, whole bool) (Meta, bool) {
	var envelope struct {
		Type    string `json:"type"`
		Payload header `json:"payload"`
	}
	if json.Unmarshal(line, &envelope) != nil || envelope.Type != "session_meta" {
		return Meta{}, false
	}
	p := envelope.Payload
	m := Meta{cwd: localpath.StripWinExtendedPath(p.Cwd), valid: whole}
	if codexrewrite.IsUUID(p.ID) {
		m.threadID = p.ID
	}
	if codexrewrite.IsUUID(p.ForkedFrom) && p.ForkedFrom != p.ID {
		m.forkedFrom = p.ForkedFrom
	}
	var source map[string]json.RawMessage
	m.sub = p.ThreadSource == "subagent" || (json.Unmarshal(p.Source, &source) == nil && source["subagent"] != nil)
	if m.sub {
		for _, id := range []string{p.SessionID, p.ParentThread} {
			if id != "" && id != p.ID {
				m.root = id
				break
			}
		}
	}
	return m, true
}

// rolloutFile is a rollout's path and the thread id its name ends in.
type rolloutFile struct {
	path string
	id   string
}

// Rollout is one listed rollout: identity, path, stat time and parsed metadata.
// Fields stay unexported with predicate/accessor methods so the library adds no
// exported record shape; white-box tests in this package read the fields
// directly with the same names the node-root suite used.
type Rollout struct {
	id    string
	path  string
	mtime time.Time
	meta  Meta
}

// ID reports the authoritative thread id.
func (r Rollout) ID() string { return r.id }

// Path reports the rollout file path.
func (r Rollout) Path() string { return r.path }

// MTime reports the file modification time.
func (r Rollout) MTime() time.Time { return r.mtime }

// Metadata reports the parsed session_meta.
func (r Rollout) Metadata() Meta { return r.meta }

// MetaOption configures a MetaCache.
type MetaOption func(*MetaCache)

// WithMetaClock injects the clock used for scan/TTL decisions.
func WithMetaClock(now func() time.Time) MetaOption {
	return func(c *MetaCache) { c.now = now }
}

// WithMetaGlob injects the glob seam.
func WithMetaGlob(glob func(string) ([]string, error)) MetaOption {
	return func(c *MetaCache) { c.glob = glob }
}

// WithMetaStat injects the stat seam.
func WithMetaStat(stat func(string) (os.FileInfo, error)) MetaOption {
	return func(c *MetaCache) { c.stat = stat }
}

// WithMetaOpen injects the rollout opener (zstd-aware).
func WithMetaOpen(open RolloutOpener) MetaOption {
	return func(c *MetaCache) { c.open = open }
}

// MetaCache is the node-free rollout metadata cache and pruning/read state
// machine for one rollout home. It reproduces the node root's meta-only
// decisions (recent scan TTL, older-day relist, window filtering, negative
// size/mtime caching and map pruning) without the snapshot/list-pass
// orchestration the root cache additionally owns. All shared maps are
// initialized in the constructor and guarded by metaMu/mu.
type MetaCache struct {
	mu     sync.Mutex
	metaMu sync.RWMutex

	now  func() time.Time
	glob func(string) ([]string, error)
	stat func(string) (os.FileInfo, error)
	open RolloutOpener

	at      time.Time
	olderAt time.Time
	older   []rolloutFile
	last    []Rollout
	metas   map[string]Meta
}

// NewMetaCache builds a cache for one home. A nil clock/FS uses the real
// filesystem and wall clock.
func NewMetaCache(opts ...MetaOption) *MetaCache {
	c := &MetaCache{
		now:   time.Now,
		glob:  filepath.Glob,
		stat:  os.Stat,
		metas: map[string]Meta{},
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.open == nil {
		c.open = defaultOpen
	}
	return c
}

func (c *MetaCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *MetaCache) statOf(path string) (os.FileInfo, error) {
	if c.stat != nil {
		return c.stat(path)
	}
	return os.Stat(path)
}

func (c *MetaCache) globOf(pattern string) []string {
	if c.glob != nil {
		paths, _ := c.glob(pattern)
		return paths
	}
	paths, _ := filepath.Glob(pattern)
	return paths
}

// defaultOpen decompresses .zst with the bundled zstd decoder and passes plain
// files through unchanged.
func defaultOpen(f *os.File) (io.Reader, func(), error) {
	if !strings.HasSuffix(f.Name(), ".zst") {
		return f, func() {}, nil
	}
	dec, err := zstd.NewReader(f)
	if err != nil {
		return nil, func() {}, err
	}
	return dec, func() { dec.Close() }, nil
}

// Expire forces the next List to rescan recent days and, when older is true,
// the older day directories and archived sessions too. It mirrors the node
// test seam expireRollouts.
func (c *MetaCache) Expire(older bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = time.Time{}
	if older {
		c.olderAt = time.Time{}
	}
}

// MetaCount reports how many paths currently hold cached metadata.
func (c *MetaCache) MetaCount() int {
	c.metaMu.RLock()
	defer c.metaMu.RUnlock()
	return len(c.metas)
}

// RecentDirs returns today and each calendar day in the scan window.
func RecentDirs(home string, now time.Time) []string {
	var dirs []string
	for d := 0; d <= int(RolloutWindow/(24*time.Hour)); d++ {
		day := now.AddDate(0, 0, -d)
		dirs = append(dirs, filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
	}
	return dirs
}

// ScanPatterns returns the two rollout glob patterns for one home.
func ScanPatterns(home string) []string {
	return []string{
		filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl*"),
		filepath.Join(home, "archived_sessions", "rollout-*.jsonl*"),
	}
}

// List lists the home's in-window rollouts newest first, applying the same
// dedupe, window and header rules as the node scan. Within ScanInterval the
// last list is returned without rescanning, matching the root 5s cache.
func (c *MetaCache) List(home string) []Rollout {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if !c.at.IsZero() && now.Sub(c.at) < ScanInterval {
		return slices.Clone(c.last)
	}
	var files []rolloutFile
	recent := map[string]bool{}
	for _, dir := range RecentDirs(home, now) {
		recent[dir] = true
		for _, p := range c.globOf(filepath.Join(dir, "rollout-*.jsonl*")) {
			if id := codexrewrite.RolloutID(p); id != "" {
				files = append(files, rolloutFile{path: p, id: id})
			}
		}
	}
	if now.Sub(c.olderAt) > OlderRelistInterval {
		c.older = c.older[:0]
		for _, pattern := range ScanPatterns(home) {
			for _, p := range c.globOf(pattern) {
				dir := filepath.Dir(p)
				if id := codexrewrite.RolloutID(p); id != "" && !recent[dir] {
					c.older = append(c.older, rolloutFile{path: p, id: id})
				}
			}
		}
		c.olderAt = now
		c.pruneMetasLocked(files)
	}
	firstOlder := len(files)
	files = append(files, c.older...)
	var out []Rollout
	for i, f := range files {
		st, err := c.statOf(f.path)
		if err != nil {
			continue
		}
		if i >= firstOlder && now.Sub(st.ModTime()) > RolloutWindow {
			continue // an old-day/archive file not written within the window
		}
		meta, ok := c.metaGet(f.path)
		if !ok || (!meta.valid && (meta.negSize != st.Size() || !meta.negMtime.Equal(st.ModTime()))) {
			var whole bool
			if meta, whole = c.ReadMeta(f.path); whole && meta.valid {
				c.metaSet(f.path, meta)
			} else if now.Sub(st.ModTime()) > MetaSettle {
				c.metaSet(f.path, Meta{negSize: st.Size(), negMtime: st.ModTime()})
			}
		}
		id := firstNonEmpty(meta.threadID, f.id)
		if meta.threadID == "" && !strings.HasSuffix(strings.TrimSuffix(f.path, ".zst"), f.id+".jsonl") {
			continue // an ambiguous continuation header still being written
		}
		out = append(out, Rollout{id: id, path: f.path, mtime: st.ModTime(), meta: meta})
	}
	sort.Slice(out, func(i, j int) bool {
		return RolloutBefore(out[i].path, out[i].mtime, out[j].path, out[j].mtime)
	})
	// One physical thread may have several continuation segments; advertise
	// its newest file only.
	seen := map[string]bool{}
	unique := out[:0]
	for _, r := range out {
		if seen[r.id] {
			continue
		}
		seen[r.id] = true
		unique = append(unique, r)
	}
	out = unique
	c.at = now
	c.last = slices.Clone(out)
	return slices.Clone(out)
}

// RolloutBefore is the live index's newest-first order including the
// equal-mtime path tie-break.
func RolloutBefore(a string, at time.Time, b string, bt time.Time) bool {
	if at.Equal(bt) {
		return a > b
	}
	return at.After(bt)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// pruneMetasLocked keeps metadata for the just-listed recent files and every
// older file known. Into a new map: deleting from a map never returns memory.
func (c *MetaCache) pruneMetasLocked(recent []rolloutFile) {
	c.metaMu.Lock()
	defer c.metaMu.Unlock()
	metas := make(map[string]Meta, min(len(c.metas), len(recent)+len(c.older)))
	for _, list := range [][]rolloutFile{recent, c.older} {
		for _, f := range list {
			if m, ok := c.metas[f.path]; ok {
				metas[f.path] = m
			}
		}
	}
	c.metas = metas
}

func (c *MetaCache) metaGet(path string) (Meta, bool) {
	c.metaMu.RLock()
	defer c.metaMu.RUnlock()
	m, ok := c.metas[path]
	return m, ok
}

func (c *MetaCache) metaSet(path string, m Meta) {
	c.metaMu.Lock()
	defer c.metaMu.Unlock()
	c.metas[path] = m
}

// MetaOf returns a rollout's session_meta, reading it on demand when not
// cached. It applies the same negative-cache rule as the node metaOf.
func (c *MetaCache) MetaOf(path string) Meta {
	m, _ := c.metaOf(path)
	return m
}

func (c *MetaCache) metaOf(path string) (Meta, bool) {
	if m, ok := c.metaGet(path); ok && m.valid {
		return m, true
	}
	st, err := c.statOf(path)
	if err != nil || !st.Mode().IsRegular() {
		return Meta{}, true
	}
	if m, ok := c.metaGet(path); ok && !m.valid && m.negSize == st.Size() && m.negMtime.Equal(st.ModTime()) {
		return Meta{}, true
	}
	m, whole := c.ReadMeta(path)
	if whole && m.valid {
		c.metaSet(path, m)
		return m, true
	}
	c.metaSet(path, Meta{negSize: st.Size(), negMtime: st.ModTime()})
	return m, true
}

// ReadMeta reads a rollout's first line and parses its session_meta. whole says
// the line was read completely; only a complete header is kept as valid.
func (c *MetaCache) ReadMeta(path string) (Meta, bool) {
	f, err := os.Open(path)
	if err != nil {
		return Meta{}, false
	}
	defer f.Close()
	reader, closeReader, err := c.open(f)
	if err != nil {
		return Meta{}, false
	}
	defer closeReader()
	r := bufio.NewReaderSize(io.LimitReader(reader, HeaderLineMax), 32<<10)
	line, err := r.ReadBytes('\n')
	// Mirror the node root's exact ordering: the raw read verdict is what an
	// unrecognized line returns; the EOF upgrade applies only once the line is
	// a recognized session_meta (a complete JSON header without trailing newline).
	whole := err == nil
	m, recognized := ParseSessionMeta(line, whole)
	if !recognized {
		return Meta{}, whole
	}
	if err == io.EOF {
		whole = true
	}
	m.valid = whole
	return m, whole
}

// Path finds a session's rollout under home by id across the recent day tree
// and archived_sessions.
func (c *MetaCache) Path(home, id string) string {
	for _, pattern := range ScanPatterns(home) {
		for _, p := range c.globOf(pattern) {
			if codexrewrite.RolloutID(p) == id {
				return p
			}
		}
	}
	return ""
}

// ThreadStart reports when a rollout's thread began (its session_meta
// timestamp) and the text of its first user message, delegating the line scan
// to codexstart and binding this cache's zstd-aware opener.
func (c *MetaCache) ThreadStart(path string) (time.Time, string) {
	return codexstart.ThreadStart(path, codexstart.RolloutOpener(c.open))
}
