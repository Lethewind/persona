package codexhistory

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/localpath"
)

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

// Fresh reports whether the cached value still applies to a file with this
// size and mtime. A complete header never changes; a negative result belongs
// to exactly the (size, mtime) pair that produced it.
func (m Meta) Fresh(size int64, mtime time.Time) bool {
	return m.valid || (m.negSize == size && m.negMtime.Equal(mtime))
}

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

// MetaOption configures a MetaCache.
type MetaOption func(*MetaCache)

// WithMetaOpen injects the rollout opener (zstd-aware).
func WithMetaOpen(open RolloutOpener) MetaOption {
	return func(c *MetaCache) { c.open = open }
}

// MetaCache is the node-free metadata cache shared by the node's live rollout
// scan and on-demand header reads. The node keeps scan timing, snapshot and
// list-pass orchestration; this type owns the path-keyed map, negative
// (size, mtime) entries, pruning and first-line reads. Its lock is never held
// across filesystem I/O.
type MetaCache struct {
	mu    sync.RWMutex
	metas map[string]Meta
	open  RolloutOpener
}

// NewMetaCache builds an empty metadata cache. A nil opener uses the standard
// plain/zstd file reader.
func NewMetaCache(opts ...MetaOption) *MetaCache {
	c := &MetaCache{metas: map[string]Meta{}}
	for _, opt := range opts {
		opt(c)
	}
	if c.open == nil {
		c.open = defaultOpen
	}
	return c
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

// Get returns the cached metadata for path.
func (c *MetaCache) Get(path string) (Meta, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m, ok := c.metas[path]
	return m, ok
}

// Keep stores a parsed header. The caller holds the scan or on-demand lookup
// lock that belongs to the node's cache orchestration.
func (c *MetaCache) Keep(path string, m Meta) {
	c.mu.Lock()
	c.metas[path] = m
	c.mu.Unlock()
}

// KeepNegative stores a negative result for exactly this file stamp.
func (c *MetaCache) KeepNegative(path string, size int64, mtime time.Time) {
	c.Keep(path, Meta{negSize: size, negMtime: mtime})
}

// MetaCount reports how many paths currently hold cached metadata.
func (c *MetaCache) MetaCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.metas)
}

// Prune replaces the map with the entries named by keep. Deleted and moved
// rollouts therefore do not stay cached for the life of the node. Building a
// new map also releases memory after deletions.
func (c *MetaCache) Prune(keep []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	metas := make(map[string]Meta, min(len(c.metas), len(keep)))
	for _, path := range keep {
		if m, ok := c.metas[path]; ok {
			metas[path] = m
		}
	}
	c.metas = metas
}

// Inspect applies the scan's metadata decision to one already-stat'ed file:
// reuse a fresh cached header, read a changed or missing one, and negative-cache
// an unreadable or incomplete header only once it has settled. The returned id
// is the header id when present and the filename id otherwise; ok is false for
// an ambiguous continuation whose header is still being written.
func (c *MetaCache) Inspect(path, fileID string, st os.FileInfo, now time.Time, settle time.Duration) (Meta, string, bool) {
	meta, ok := c.Get(path)
	if !ok || !meta.Fresh(st.Size(), st.ModTime()) {
		var whole bool
		if meta, whole = c.ReadMeta(path); whole && meta.Valid() {
			c.Keep(path, meta)
		} else if now.Sub(st.ModTime()) > settle {
			c.KeepNegative(path, st.Size(), st.ModTime())
		}
	}
	id := firstNonEmpty(meta.ThreadID(), fileID)
	if meta.ThreadID() == "" && !strings.HasSuffix(strings.TrimSuffix(path, ".zst"), fileID+".jsonl") {
		return Meta{}, "", false
	}
	return meta, id, true
}

var metaLineReaders = sync.Pool{
	New: func() any { return bufio.NewReaderSize(nil, 32<<10) },
}

// ReadSessionMeta reads a rollout's first line and parses its session_meta.
// whole says the line was read completely; only a complete header is valid.
// The opener supplies plain versus zstd decompression; node callers inject
// their pooled, bounded opener.
func ReadSessionMeta(path string, open RolloutOpener) (Meta, bool) {
	f, err := os.Open(path)
	if err != nil {
		return Meta{}, false
	}
	defer f.Close()
	if open == nil {
		open = defaultOpen
	}
	reader, closeReader, err := open(f)
	if err != nil {
		return Meta{}, false
	}
	defer closeReader()
	r := metaLineReaders.Get().(*bufio.Reader)
	r.Reset(io.LimitReader(reader, HeaderLineMax))
	line, err := r.ReadBytes('\n')
	r.Reset(nil)
	metaLineReaders.Put(r)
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

// ReadMeta reads one header through the cache's opener.
func (c *MetaCache) ReadMeta(path string) (Meta, bool) {
	return ReadSessionMeta(path, c.open)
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
