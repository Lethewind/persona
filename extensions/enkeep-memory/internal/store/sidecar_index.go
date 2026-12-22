package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/redact"
)

// byteSpan records the exact byte offset and length of one JSON value or JSONL record on disk.
type byteSpan struct {
	off    int64
	length int32
}

// fileOffsetIndex maps string keys to on-disk byte spans and auto-invalidates whenever the underlying
// file's size, mtime, or identity (inode/dev via os.SameFile on atomic rename) changes.
type fileOffsetIndex struct {
	fi      os.FileInfo
	size    int64
	modTime time.Time
	spans   map[string]byteSpan
}

func (idx *fileOffsetIndex) matches(fi os.FileInfo) bool {
	if idx == nil || fi == nil {
		return false
	}
	return fi.Size() == idx.size && fi.ModTime().Equal(idx.modTime) && os.SameFile(fi, idx.fi)
}

// ---- Lightweight JSON object byte-span scanner (for items-v3.json) ----

type byteOffsetReader struct {
	br  *bufio.Reader
	off int64
}

func (r *byteOffsetReader) readByte() (byte, error) {
	b, err := r.br.ReadByte()
	if err == nil {
		r.off++
	}
	return b, err
}

func (r *byteOffsetReader) unreadByte() error {
	if err := r.br.UnreadByte(); err != nil {
		return err
	}
	r.off--
	return nil
}

func (r *byteOffsetReader) skipWS() error {
	for {
		b, err := r.readByte()
		if err != nil {
			return err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return r.unreadByte()
		}
	}
}

func (r *byteOffsetReader) readJSONString(scratch *[]byte) (string, error) {
	b, err := r.readByte()
	if err != nil {
		return "", err
	}
	if b != '"' {
		return "", fmt.Errorf("expected '\"', got %q", b)
	}
	buf := (*scratch)[:0]
	buf = append(buf, '"')
	escaped := false
	hasEscape := false
	for {
		c, err := r.readByte()
		if err != nil {
			return "", err
		}
		buf = append(buf, c)
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			hasEscape = true
			continue
		}
		if c == '"' {
			break
		}
	}
	*scratch = buf
	if !hasEscape {
		return string(buf[1 : len(buf)-1]), nil
	}
	var decoded string
	if err := json.Unmarshal(buf, &decoded); err != nil {
		return "", err
	}
	return decoded, nil
}

func (r *byteOffsetReader) skipJSONStringAfterQuote() error {
	escaped := false
	for {
		c, err := r.readByte()
		if err != nil {
			return err
		}
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			return nil
		}
	}
}

func (r *byteOffsetReader) skipJSONValue() error {
	b, err := r.readByte()
	if err != nil {
		return err
	}
	switch b {
	case '"':
		return r.skipJSONStringAfterQuote()
	case '{', '[':
		depth := 1
		inStr := false
		escaped := false
		for depth > 0 {
			c, err := r.readByte()
			if err != nil {
				return err
			}
			if inStr {
				if escaped {
					escaped = false
				} else if c == '\\' {
					escaped = true
				} else if c == '"' {
					inStr = false
				}
				continue
			}
			switch c {
			case '"':
				inStr = true
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
		return nil
	default:
		for {
			c, err := r.readByte()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			switch c {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				return r.unreadByte()
			}
		}
	}
}

// scanJSONObjectSpans streams a top-level JSON object and records exact byte offsets/lengths of each
// member value without materializing values on the heap.
func scanJSONObjectSpans(r io.Reader) (map[string]byteSpan, error) {
	br := &byteOffsetReader{br: bufio.NewReaderSize(r, 64*1024)}
	if err := br.skipWS(); err != nil {
		if errors.Is(err, io.EOF) {
			return map[string]byteSpan{}, nil
		}
		return nil, err
	}
	first, err := br.readByte()
	if errors.Is(err, io.EOF) {
		return map[string]byteSpan{}, nil
	}
	if err != nil {
		return nil, err
	}
	if first == 'n' {
		// Top-level "null"
		if err := br.unreadByte(); err != nil {
			return nil, err
		}
		if err := br.skipJSONValue(); err != nil {
			return nil, err
		}
		return map[string]byteSpan{}, nil
	}
	if first != '{' {
		return nil, fmt.Errorf("items-v3.json: expected object, got %q", first)
	}

	spans := map[string]byteSpan{}
	scratch := make([]byte, 0, 128)
	expectCommaOrEnd := false
	for {
		if err := br.skipWS(); err != nil {
			return nil, err
		}
		b, err := br.readByte()
		if err != nil {
			return nil, err
		}
		if b == '}' {
			return spans, nil
		}
		if expectCommaOrEnd {
			if b != ',' {
				return nil, fmt.Errorf("items-v3.json: expected ',' or '}', got %q", b)
			}
			if err := br.skipWS(); err != nil {
				return nil, err
			}
		} else {
			if err := br.unreadByte(); err != nil {
				return nil, err
			}
		}
		key, err := br.readJSONString(&scratch)
		if err != nil {
			return nil, fmt.Errorf("items-v3.json key: %w", err)
		}
		if err := br.skipWS(); err != nil {
			return nil, err
		}
		colon, err := br.readByte()
		if err != nil {
			return nil, err
		}
		if colon != ':' {
			return nil, fmt.Errorf("items-v3.json: expected ':', got %q", colon)
		}
		if err := br.skipWS(); err != nil {
			return nil, err
		}
		valStart := br.off
		if err := br.skipJSONValue(); err != nil {
			return nil, fmt.Errorf("items-v3.json value %q: %w", key, err)
		}
		valEnd := br.off
		if valEnd < valStart || valEnd-valStart > math.MaxInt32 {
			return nil, fmt.Errorf("items-v3.json value %q exceeds indexable span", key)
		}
		spans[key] = byteSpan{off: valStart, length: int32(valEnd - valStart)}
		expectCommaOrEnd = true
	}
}

// lookupItemIndexed resolves one v3 Item from items-v3.json via an auto-validated byte-offset index and ReadAt.
func lookupItemIndexed(path string, mu *sync.RWMutex, idxPtr **fileOffsetIndex, id string) (*Item, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}

	mu.RLock()
	cur := *idxPtr
	if cur.matches(fi) {
		span, ok := cur.spans[id]
		mu.RUnlock()
		if !ok {
			return nil, false, nil
		}
		return readItemAtSpan(f, span)
	}
	mu.RUnlock()

	mu.Lock()
	if cur := *idxPtr; cur.matches(fi) {
		span, ok := cur.spans[id]
		mu.Unlock()
		if !ok {
			return nil, false, nil
		}
		return readItemAtSpan(f, span)
	}
	fi2, err := f.Stat()
	if err != nil {
		mu.Unlock()
		return nil, false, err
	}
	if cur := *idxPtr; cur.matches(fi2) {
		span, ok := cur.spans[id]
		mu.Unlock()
		if !ok {
			return nil, false, nil
		}
		return readItemAtSpan(f, span)
	}
	spans, err := scanJSONObjectSpans(f)
	if err != nil {
		mu.Unlock()
		return nil, false, err
	}
	fresh := &fileOffsetIndex{
		fi:      fi2,
		size:    fi2.Size(),
		modTime: fi2.ModTime(),
		spans:   spans,
	}
	*idxPtr = fresh
	span, ok := fresh.spans[id]
	mu.Unlock()
	if !ok {
		return nil, false, nil
	}
	return readItemAtSpan(f, span)
}

func readItemAtSpan(f *os.File, span byteSpan) (*Item, bool, error) {
	if span.length <= 0 {
		return nil, false, nil
	}
	buf := make([]byte, span.length)
	if _, err := io.ReadFull(io.NewSectionReader(f, span.off, int64(span.length)), buf); err != nil {
		return nil, false, err
	}
	trimmed := bytes.TrimSpace(buf)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false, nil
	}
	var it Item
	if err := json.Unmarshal(trimmed, &it); err != nil {
		return nil, false, err
	}
	return &it, true, nil
}

// ---- Quotes sidecar (quotes-v3.jsonl) with lightweight byte-offset index ----

// QuoteRecord is one JSONL record in quotes-v3.jsonl.
type QuoteRecord struct {
	K string `json:"k"`
	Q string `json:"q"`
}

// QuoteRedactionTombstone marks a legacy quote reference as redacted without rewriting quotes-v3.jsonl
// or state.json in place. No raw secret or quote text is ever persisted here.
type QuoteRedactionTombstone struct {
	QuoteRef string `json:"quote_ref"`
	Reason   string `json:"reason,omitempty"`
	Redacted bool   `json:"redacted"`
	At       string `json:"at,omitempty"`
}

const (
	quoteSidecarStatInterval     = time.Second
	quoteSidecarLRUMaxEntries    = 4096
	quoteSidecarLRUMaxBytes      = 1280 * 1024 // < 1.5 MiB total including map/node overhead
	quoteSidecarLRUMaxValueBytes = 64 * 1024
	quoteSidecarMissMaxEntries   = 4096
	quoteRefCompactKeyLen        = 12
)

// quoteOffsetIndex stores on-disk byte spans for quotes-v3.jsonl using a
// pointer-free [12]byte map key for standard QuoteRefFor keys (zero heap string
// allocations and zero GC pointer scanning) plus a string fallback map for any
// variable-length keys so arbitrary keys stay lossless and collision-free.
type quoteOffsetIndex struct {
	fi         os.FileInfo
	size       int64
	modTime    time.Time
	spans12    map[[quoteRefCompactKeyLen]byte]byteSpan
	spansOther map[string]byteSpan
}

func (idx *quoteOffsetIndex) matches(fi os.FileInfo) bool {
	if idx == nil || fi == nil {
		return false
	}
	return fi.Size() == idx.size && fi.ModTime().Equal(idx.modTime) && os.SameFile(fi, idx.fi)
}

func (idx *quoteOffsetIndex) get(ref string) (byteSpan, bool) {
	if idx == nil {
		return byteSpan{}, false
	}
	if len(ref) == quoteRefCompactKeyLen {
		var k [quoteRefCompactKeyLen]byte
		copy(k[:], ref)
		span, ok := idx.spans12[k]
		return span, ok
	}
	span, ok := idx.spansOther[ref]
	return span, ok
}

func (idx *quoteOffsetIndex) set(ref string, span byteSpan) {
	if idx == nil {
		return
	}
	if len(ref) == quoteRefCompactKeyLen {
		if idx.spans12 == nil {
			idx.spans12 = make(map[[quoteRefCompactKeyLen]byte]byteSpan)
		}
		var k [quoteRefCompactKeyLen]byte
		copy(k[:], ref)
		idx.spans12[k] = span
		return
	}
	if idx.spansOther == nil {
		idx.spansOther = make(map[string]byteSpan)
	}
	idx.spansOther[ref] = span
}

type quoteLRUNode struct {
	key  string
	val  string
	size int
	prev *quoteLRUNode
	next *quoteLRUNode
}

// quoteLRU is a bounded, concurrency-safe LRU cache for QuoteSidecar lookups.
// Lock order invariant: quoteLRU.mu is strictly a leaf lock.
type quoteLRU struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int
	curBytes   int
	items      map[string]*quoteLRUNode
	head       *quoteLRUNode
	tail       *quoteLRUNode
}

func (l *quoteLRU) get(key string) (string, bool) {
	l.mu.Lock()
	node := l.items[key]
	if node == nil {
		l.mu.Unlock()
		return "", false
	}
	l.moveToFrontLocked(node)
	val := node.val
	l.mu.Unlock()
	return val, true
}

func (l *quoteLRU) put(key, val string) {
	sz := len(key) + len(val)
	if sz > quoteSidecarLRUMaxValueBytes {
		return
	}
	l.mu.Lock()
	if l.items == nil {
		l.items = make(map[string]*quoteLRUNode)
	}
	if node := l.items[key]; node != nil {
		l.curBytes += sz - node.size
		node.val = val
		node.size = sz
		l.moveToFrontLocked(node)
		l.evictLocked()
		l.mu.Unlock()
		return
	}
	node := &quoteLRUNode{key: key, val: val, size: sz}
	l.items[key] = node
	l.curBytes += sz
	l.pushFrontLocked(node)
	l.evictLocked()
	l.mu.Unlock()
}

func (l *quoteLRU) delete(key string) {
	l.mu.Lock()
	if node := l.items[key]; node != nil {
		l.removeLocked(node)
		delete(l.items, key)
		l.curBytes -= node.size
	}
	l.mu.Unlock()
}

func (l *quoteLRU) clear() {
	l.mu.Lock()
	l.items = nil
	l.head = nil
	l.tail = nil
	l.curBytes = 0
	l.mu.Unlock()
}

func (l *quoteLRU) len() int {
	l.mu.Lock()
	n := len(l.items)
	l.mu.Unlock()
	return n
}

func (l *quoteLRU) pushFrontLocked(n *quoteLRUNode) {
	n.prev = nil
	n.next = l.head
	if l.head != nil {
		l.head.prev = n
	} else {
		l.tail = n
	}
	l.head = n
}

func (l *quoteLRU) removeLocked(n *quoteLRUNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		l.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		l.tail = n.prev
	}
	n.prev = nil
	n.next = nil
}

func (l *quoteLRU) moveToFrontLocked(n *quoteLRUNode) {
	if l.head == n {
		return
	}
	l.removeLocked(n)
	l.pushFrontLocked(n)
}

func (l *quoteLRU) evictLocked() {
	for l.tail != nil && ((l.maxEntries > 0 && len(l.items) > l.maxEntries) || (l.maxBytes > 0 && l.curBytes > l.maxBytes)) {
		old := l.tail
		l.removeLocked(old)
		delete(l.items, old.key)
		l.curBytes -= old.size
	}
}

// QuoteSidecar provides concurrency-safe, sub-millisecond ReadAt lookups and low-allocation appends
// for externalized entry.Evidence quotes stored in quotes-v3.jsonl without pinning quote texts on the heap.
// It reuses a single read-only *os.File (POSIX ReadAt is concurrency-safe), throttles os.Stat change detection
// to 1s (actively refreshed on AppendBatch), and keeps a bounded 4,096-entry (<1.5 MiB) LRU cache.
type QuoteSidecar struct {
	path          string
	redactionPath string
	mu            sync.RWMutex
	idx           *quoteOffsetIndex
	idxGen        uint64
	file          *os.File
	lastStat      time.Time
	statInterval  time.Duration
	nowFn         func() time.Time
	openCount     atomic.Int64
	statCount     atomic.Int64
	missGen       uint64
	misses        map[string]struct{}

	lru quoteLRU

	redMu     sync.RWMutex
	redLoaded bool
	redRefs   map[string]bool
}

// NewQuoteSidecar creates a QuoteSidecar backed by path (quotes-v3.jsonl) and a companion
// append-only quote-redactions.jsonl tombstone sidecar in the same directory.
func NewQuoteSidecar(path string) *QuoteSidecar {
	redPath := ""
	if path != "" {
		redPath = filepath.Join(filepath.Dir(path), "quote-redactions.jsonl")
	}
	qs := &QuoteSidecar{
		path:          path,
		redactionPath: redPath,
		statInterval:  quoteSidecarStatInterval,
		lru: quoteLRU{
			maxEntries: quoteSidecarLRUMaxEntries,
			maxBytes:   quoteSidecarLRUMaxBytes,
		},
	}
	runtime.SetFinalizer(qs, func(q *QuoteSidecar) { _ = q.Close() })
	return qs
}

func (qs *QuoteSidecar) now() time.Time {
	if qs != nil && qs.nowFn != nil {
		return qs.nowFn()
	}
	return time.Now()
}

func (qs *QuoteSidecar) closeHandleLocked() error {
	if qs.file == nil {
		return nil
	}
	err := qs.file.Close()
	qs.file = nil
	return err
}

func (qs *QuoteSidecar) clearMissesLocked() {
	qs.misses = nil
	qs.missGen = qs.idxGen
}

func (qs *QuoteSidecar) recordMissLocked(ref string) {
	if qs.missGen != qs.idxGen {
		qs.misses = nil
		qs.missGen = qs.idxGen
	}
	if qs.misses == nil {
		qs.misses = make(map[string]struct{})
	}
	if len(qs.misses) >= quoteSidecarMissMaxEntries {
		// Bounded reset keeps negative cache memory strictly O(quoteSidecarMissMaxEntries).
		qs.misses = make(map[string]struct{}, 64)
	}
	qs.misses[ref] = struct{}{}
}

func (qs *QuoteSidecar) isCachedMissLocked(ref string) bool {
	if qs.misses == nil || qs.missGen != qs.idxGen {
		return false
	}
	_, ok := qs.misses[ref]
	return ok
}

// Close releases the reused read-only file handle and clears the in-memory index and LRU cache.
// Safe to call multiple times or concurrently; subsequent Lookups lazily reopen on demand.
func (qs *QuoteSidecar) Close() error {
	if qs == nil {
		return nil
	}
	qs.mu.Lock()
	err := qs.closeHandleLocked()
	qs.idx = nil
	qs.idxGen++
	qs.clearMissesLocked()
	qs.lastStat = time.Time{}
	qs.lru.clear()
	qs.mu.Unlock()
	return err
}

func (qs *QuoteSidecar) openHandles() int {
	if qs == nil {
		return 0
	}
	qs.mu.RLock()
	n := 0
	if qs.file != nil {
		n = 1
	}
	qs.mu.RUnlock()
	return n
}

// Path returns the underlying quotes-v3.jsonl file path.
func (qs *QuoteSidecar) Path() string {
	if qs == nil {
		return ""
	}
	return qs.path
}

// RedactionPath returns the companion quote-redactions.jsonl tombstone path.
func (qs *QuoteSidecar) RedactionPath() string {
	if qs == nil {
		return ""
	}
	return qs.redactionPath
}

// Invalidate drops the cached file handle, byte-offset index, LRU cache, and redaction-tombstone
// index so the next read re-opens and re-scans disk.
func (qs *QuoteSidecar) Invalidate() {
	if qs == nil {
		return
	}
	qs.mu.Lock()
	_ = qs.closeHandleLocked()
	qs.idx = nil
	qs.idxGen++
	qs.clearMissesLocked()
	qs.lastStat = time.Time{}
	qs.lru.clear()
	qs.mu.Unlock()

	qs.redMu.Lock()
	qs.redLoaded = false
	qs.redRefs = nil
	qs.redMu.Unlock()
}

func (qs *QuoteSidecar) ensureRedactionsLoaded() {
	if qs == nil || qs.redactionPath == "" {
		return
	}
	qs.redMu.RLock()
	loaded := qs.redLoaded
	qs.redMu.RUnlock()
	if loaded {
		return
	}
	qs.redMu.Lock()
	defer qs.redMu.Unlock()
	if qs.redLoaded {
		return
	}
	refs := map[string]bool{}
	f, err := os.Open(qs.redactionPath)
	if err == nil {
		br := bufio.NewReaderSize(f, 32*1024)
		for {
			line, rerr := readRawLine(br)
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var rec QuoteRedactionTombstone
				if json.Unmarshal(trimmed, &rec) == nil && rec.Redacted && strings.TrimSpace(rec.QuoteRef) != "" {
					refs[strings.TrimSpace(rec.QuoteRef)] = true
				}
			}
			if errors.Is(rerr, io.EOF) || rerr != nil {
				break
			}
		}
		_ = f.Close()
	}
	qs.redRefs = refs
	qs.redLoaded = true
}

// IsRedacted reports whether ref has an active redaction tombstone in quote-redactions.jsonl.
func (qs *QuoteSidecar) IsRedacted(ref string) bool {
	if qs == nil || ref == "" {
		return false
	}
	qs.ensureRedactionsLoaded()
	qs.redMu.RLock()
	hit := qs.redRefs[ref]
	qs.redMu.RUnlock()
	return hit
}

// RedactedRefs returns a copy of all tombstoned quote references currently recorded.
func (qs *QuoteSidecar) RedactedRefs() map[string]bool {
	out := map[string]bool{}
	if qs == nil {
		return out
	}
	qs.ensureRedactionsLoaded()
	qs.redMu.RLock()
	for k := range qs.redRefs {
		out[k] = true
	}
	qs.redMu.RUnlock()
	return out
}

// AppendRedactions durably appends new redaction tombstones to quote-redactions.jsonl without touching
// quotes-v3.jsonl. Already-tombstoned quote_refs are skipped idempotently.
func (qs *QuoteSidecar) AppendRedactions(tombstones []QuoteRedactionTombstone) (int, error) {
	if qs == nil || qs.redactionPath == "" || len(tombstones) == 0 {
		return 0, nil
	}
	qs.ensureRedactionsLoaded()
	qs.redMu.Lock()
	defer qs.redMu.Unlock()

	if qs.redRefs == nil {
		qs.redRefs = map[string]bool{}
	}
	var fresh []QuoteRedactionTombstone
	seen := map[string]bool{}
	for _, ts := range tombstones {
		ref := strings.TrimSpace(ts.QuoteRef)
		if ref == "" || qs.redRefs[ref] || seen[ref] {
			continue
		}
		seen[ref] = true
		ts.QuoteRef = ref
		ts.Redacted = true
		fresh = append(fresh, ts)
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	sort.Slice(fresh, func(i, j int) bool { return fresh[i].QuoteRef < fresh[j].QuoteRef })

	if err := os.MkdirAll(filepath.Dir(qs.redactionPath), 0o700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(qs.redactionPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriterSize(f, 32*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	for _, ts := range fresh {
		if err := enc.Encode(ts); err != nil {
			_ = f.Close()
			return 0, err
		}
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	for _, ts := range fresh {
		qs.redRefs[ts.QuoteRef] = true
		qs.lru.delete(ts.QuoteRef)
	}
	qs.redLoaded = true
	return len(fresh), nil
}

// scanJSONLQuoteSpans streams a quotes-v3.jsonl file and builds a compact
// key -> byteSpan index using zero-pointer [12]byte keys for standard quote
// refs and a string fallback map for non-12-byte keys.
func scanJSONLQuoteSpans(r io.Reader) (map[[quoteRefCompactKeyLen]byte]byteSpan, map[string]byteSpan, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	var spans12 map[[quoteRefCompactKeyLen]byte]byteSpan
	var spansOther map[string]byteSpan
	var off int64
	for {
		line, err := readRawLine(br)
		if len(line) > 0 {
			lineStart := off
			off += int64(len(line))
			// Trim leading/trailing ASCII whitespace while tracking exact start offset.
			start := 0
			end := len(line)
			for start < end && isASCIIWS(line[start]) {
				start++
			}
			for end > start && isASCIIWS(line[end-1]) {
				end--
			}
			trimmed := line[start:end]
			if len(trimmed) > 0 && len(trimmed) <= math.MaxInt32 {
				span := byteSpan{off: lineStart + int64(start), length: int32(len(trimmed))}
				if rawKey, ok := extractQuoteRecordKeyBytes(trimmed); ok && len(rawKey) > 0 {
					if len(rawKey) == quoteRefCompactKeyLen {
						if spans12 == nil {
							spans12 = make(map[[quoteRefCompactKeyLen]byte]byteSpan)
						}
						var k [quoteRefCompactKeyLen]byte
						copy(k[:], rawKey)
						spans12[k] = span
					} else {
						if spansOther == nil {
							spansOther = make(map[string]byteSpan)
						}
						spansOther[string(rawKey)] = span
					}
				} else if key, ok := extractQuoteRecordKey(trimmed); ok && key != "" {
					if len(key) == quoteRefCompactKeyLen {
						if spans12 == nil {
							spans12 = make(map[[quoteRefCompactKeyLen]byte]byteSpan)
						}
						var k [quoteRefCompactKeyLen]byte
						copy(k[:], key)
						spans12[k] = span
					} else {
						if spansOther == nil {
							spansOther = make(map[string]byteSpan)
						}
						spansOther[key] = span
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return spans12, spansOther, nil
		}
		if err != nil {
			return nil, nil, err
		}
	}
}

func readRawLine(br *bufio.Reader) ([]byte, error) {
	frag, err := br.ReadSlice('\n')
	if err != bufio.ErrBufferFull {
		return frag, err
	}
	var full []byte
	full = append(full, frag...)
	for err == bufio.ErrBufferFull {
		frag, err = br.ReadSlice('\n')
		full = append(full, frag...)
	}
	return full, err
}

func isASCIIWS(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

// extractQuoteRecordKeyBytes fast-parses `{"k":"<ascii-key>",...}` without
// allocating a string or running json.Unmarshal.
func extractQuoteRecordKeyBytes(trimmed []byte) ([]byte, bool) {
	const prefix = `{"k":"`
	if len(trimmed) > len(prefix) && bytes.HasPrefix(trimmed, []byte(prefix)) && trimmed[len(trimmed)-1] == '}' {
		rest := trimmed[len(prefix):]
		for i := 0; i < len(rest); i++ {
			if rest[i] == '\\' {
				return nil, false
			}
			if rest[i] == '"' {
				return rest[:i], true
			}
		}
	}
	return nil, false
}

// extractQuoteRecordKey fast-parses `{"k":"<ascii-key>",...}` without full JSON decoding,
// falling back to json.Unmarshal when the line format differs.
func extractQuoteRecordKey(trimmed []byte) (string, bool) {
	if raw, ok := extractQuoteRecordKeyBytes(trimmed); ok {
		return string(raw), true
	}
	var rec QuoteRecord
	if json.Unmarshal(trimmed, &rec) == nil && rec.K != "" {
		return rec.K, true
	}
	return "", false
}

// Lookup fetches the original quote text for ref using the bounded LRU cache, reused read-only *os.File,
// throttled 1s os.Stat change check, generation-bound negative miss cache, and byte-offset index with
// concurrent-safe POSIX ReadAt.
// Tombstoned quote references (quote-redactions.jsonl) are suppressed and return ("", false, nil).
func (qs *QuoteSidecar) Lookup(ref string) (string, bool, error) {
	if qs == nil || qs.path == "" || ref == "" {
		return "", false, nil
	}
	if qs.IsRedacted(ref) {
		return "", false, nil
	}
	now := qs.now()
	interval := qs.statInterval
	if interval <= 0 {
		interval = quoteSidecarStatInterval
	}

	// Fast path under RLock: within the 1s stat throttle window, serve from LRU, concurrent ReadAt,
	// or the idxGen-scoped negative miss cache without upgrading to a write lock or calling os.Stat.
	qs.mu.RLock()
	if qs.file != nil && qs.idx != nil && !qs.lastStat.IsZero() && now.Sub(qs.lastStat) < interval {
		if q, ok := qs.lru.get(ref); ok {
			qs.mu.RUnlock()
			return q, true, nil
		}
		if span, ok := qs.idx.get(ref); ok {
			gen := qs.idxGen
			buf, rerr := readSpanBytes(qs.file, span)
			qs.mu.RUnlock()
			if rerr != nil {
				return "", false, rerr
			}
			return qs.decodeAndCacheQuote(ref, buf, gen)
		}
		if qs.isCachedMissLocked(ref) {
			qs.mu.RUnlock()
			return "", false, nil
		}
	}
	qs.mu.RUnlock()

	// Slow path: initial open, >= 1s stat refresh, or uncached span miss (detects out-of-band file creation/replacement).
	qs.mu.Lock()
	if qs.file != nil && qs.idx != nil && !qs.lastStat.IsZero() && now.Sub(qs.lastStat) < interval {
		if q, ok := qs.lru.get(ref); ok {
			qs.mu.Unlock()
			return q, true, nil
		}
		if span, ok := qs.idx.get(ref); ok {
			gen := qs.idxGen
			buf, rerr := readSpanBytes(qs.file, span)
			qs.mu.Unlock()
			if rerr != nil {
				return "", false, rerr
			}
			return qs.decodeAndCacheQuote(ref, buf, gen)
		}
		if qs.isCachedMissLocked(ref) {
			qs.mu.Unlock()
			return "", false, nil
		}
	}

	qs.statCount.Add(1)
	fi, err := os.Stat(qs.path)
	if errors.Is(err, os.ErrNotExist) {
		_ = qs.closeHandleLocked()
		qs.idx = nil
		qs.idxGen++
		qs.clearMissesLocked()
		qs.lastStat = now
		qs.lru.clear()
		qs.mu.Unlock()
		return "", false, nil
	}
	if err != nil {
		qs.mu.Unlock()
		return "", false, err
	}

	if qs.file != nil && qs.idx.matches(fi) {
		qs.lastStat = now
		if q, ok := qs.lru.get(ref); ok {
			qs.mu.Unlock()
			return q, true, nil
		}
		span, ok := qs.idx.get(ref)
		if !ok {
			qs.recordMissLocked(ref)
			qs.mu.Unlock()
			return "", false, nil
		}
		gen := qs.idxGen
		buf, rerr := readSpanBytes(qs.file, span)
		qs.mu.Unlock()
		if rerr != nil {
			return "", false, rerr
		}
		return qs.decodeAndCacheQuote(ref, buf, gen)
	}

	nf, err := os.Open(qs.path)
	if errors.Is(err, os.ErrNotExist) {
		_ = qs.closeHandleLocked()
		qs.idx = nil
		qs.idxGen++
		qs.clearMissesLocked()
		qs.lastStat = now
		qs.lru.clear()
		qs.mu.Unlock()
		return "", false, nil
	}
	if err != nil {
		qs.mu.Unlock()
		return "", false, err
	}
	qs.openCount.Add(1)

	fi2, err := nf.Stat()
	if err != nil {
		_ = nf.Close()
		qs.mu.Unlock()
		return "", false, err
	}
	spans12, spansOther, err := scanJSONLQuoteSpans(nf)
	if err != nil {
		_ = nf.Close()
		qs.mu.Unlock()
		return "", false, err
	}
	sameFile := qs.idx != nil && os.SameFile(fi2, qs.idx.fi) && fi2.Size() >= qs.idx.size
	_ = qs.closeHandleLocked()
	qs.file = nf
	qs.idx = &quoteOffsetIndex{
		fi:         fi2,
		size:       fi2.Size(),
		modTime:    fi2.ModTime(),
		spans12:    spans12,
		spansOther: spansOther,
	}
	qs.idxGen++
	qs.clearMissesLocked()
	qs.lastStat = now
	if !sameFile {
		qs.lru.clear()
	}
	span, ok := qs.idx.get(ref)
	if !ok {
		qs.recordMissLocked(ref)
		qs.mu.Unlock()
		return "", false, nil
	}
	gen := qs.idxGen
	buf, rerr := readSpanBytes(qs.file, span)
	qs.mu.Unlock()
	if rerr != nil {
		return "", false, rerr
	}
	return qs.decodeAndCacheQuote(ref, buf, gen)
}

func readSpanBytes(f *os.File, span byteSpan) ([]byte, error) {
	if span.length <= 0 {
		return nil, nil
	}
	buf := make([]byte, span.length)
	if _, err := io.ReadFull(io.NewSectionReader(f, span.off, int64(span.length)), buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func (qs *QuoteSidecar) decodeAndCacheQuote(ref string, buf []byte, gen uint64) (string, bool, error) {
	if len(buf) == 0 {
		return "", false, nil
	}
	var rec QuoteRecord
	if err := json.Unmarshal(buf, &rec); err != nil {
		return "", false, err
	}
	qs.mu.RLock()
	if qs.idxGen == gen {
		qs.lru.put(ref, rec.Q)
	}
	qs.mu.RUnlock()
	return rec.Q, true, nil
}

// AppendBatch durably appends only quotes whose keys are not yet present in quotes-v3.jsonl,
// keeping extra heap allocations O(new quotes) and skipping disk writes completely when all keys already exist.
func (qs *QuoteSidecar) AppendBatch(quotes map[string]string) (int, error) {
	if qs == nil || qs.path == "" || len(quotes) == 0 {
		return 0, nil
	}
	qs.mu.Lock()
	defer qs.mu.Unlock()

	// Refresh index from disk if needed so already-persisted keys are never duplicated.
	if fi, err := os.Stat(qs.path); err == nil {
		if !qs.idx.matches(fi) {
			f, oerr := os.Open(qs.path)
			if oerr != nil {
				return 0, oerr
			}
			qs.openCount.Add(1)
			fi2, serr := f.Stat()
			if serr != nil {
				_ = f.Close()
				return 0, serr
			}
			spans12, spansOther, serr := scanJSONLQuoteSpans(f)
			if serr != nil {
				_ = f.Close()
				return 0, serr
			}
			sameFile := qs.idx != nil && os.SameFile(fi2, qs.idx.fi) && fi2.Size() >= qs.idx.size
			_ = qs.closeHandleLocked()
			qs.file = f
			qs.idx = &quoteOffsetIndex{
				fi:         fi2,
				size:       fi2.Size(),
				modTime:    fi2.ModTime(),
				spans12:    spans12,
				spansOther: spansOther,
			}
			qs.idxGen++
			qs.clearMissesLocked()
			qs.lastStat = qs.now()
			if !sameFile {
				qs.lru.clear()
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	} else {
		_ = qs.closeHandleLocked()
		qs.idx = nil
		qs.idxGen++
		qs.clearMissesLocked()
		qs.lastStat = time.Time{}
		qs.lru.clear()
	}

	var toAdd []string
	for k, q := range quotes {
		if k == "" || q == "" {
			continue
		}
		if qs.idx != nil {
			if _, exists := qs.idx.get(k); exists {
				continue
			}
		}
		toAdd = append(toAdd, k)
	}
	if len(toAdd) == 0 {
		return 0, nil
	}
	sort.Strings(toAdd)

	dir := filepath.Dir(qs.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(qs.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	fiBefore, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return 0, err
	}
	curOff := fiBefore.Size()
	bw := bufio.NewWriterSize(f, 64*1024)
	var lineBuf bytes.Buffer
	lineBuf.Grow(512)
	enc := json.NewEncoder(&lineBuf)
	enc.SetEscapeHTML(false)

	type addedSpan struct {
		k    string
		span byteSpan
	}
	addedSpans := make([]addedSpan, 0, len(toAdd))
	for _, k := range toAdd {
		lineBuf.Reset()
		rec := QuoteRecord{K: k, Q: redact.Redact(quotes[k])}
		if err := enc.Encode(&rec); err != nil {
			_ = f.Close()
			return 0, err
		}
		b := lineBuf.Bytes()
		if _, err := bw.Write(b); err != nil {
			_ = f.Close()
			return 0, err
		}
		// Record exact trimmed span (excluding trailing '\n').
		trimmedLen := len(b)
		if trimmedLen > 0 && b[trimmedLen-1] == '\n' {
			trimmedLen--
		}
		if trimmedLen > 0 && trimmedLen <= math.MaxInt32 {
			addedSpans = append(addedSpans, addedSpan{
				k:    k,
				span: byteSpan{off: curOff, length: int32(trimmedLen)},
			})
		}
		curOff += int64(len(b))
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	fiAfter, statErr := f.Stat()
	if err := f.Close(); err != nil {
		return 0, err
	}

	if statErr == nil && qs.idx != nil && os.SameFile(fiAfter, qs.idx.fi) {
		for _, as := range addedSpans {
			qs.idx.set(as.k, as.span)
			if qs.misses != nil {
				delete(qs.misses, as.k)
			}
		}
		qs.idx.fi = fiAfter
		qs.idx.size = fiAfter.Size()
		qs.idx.modTime = fiAfter.ModTime()
		needReopen := qs.file == nil
		if !needReopen {
			if curFI, cerr := qs.file.Stat(); cerr != nil || !os.SameFile(curFI, fiAfter) {
				needReopen = true
			}
		}
		if needReopen {
			_ = qs.closeHandleLocked()
			if nf, oerr := os.Open(qs.path); oerr == nil {
				qs.file = nf
				qs.openCount.Add(1)
			}
		}
		qs.lastStat = qs.now()
	} else if statErr == nil && fiBefore.Size() == 0 {
		idx := &quoteOffsetIndex{
			fi:      fiAfter,
			size:    fiAfter.Size(),
			modTime: fiAfter.ModTime(),
		}
		for _, as := range addedSpans {
			idx.set(as.k, as.span)
		}
		_ = qs.closeHandleLocked()
		if nf, oerr := os.Open(qs.path); oerr == nil {
			qs.file = nf
			qs.openCount.Add(1)
		}
		qs.idx = idx
		qs.idxGen++
		qs.clearMissesLocked()
		qs.lru.clear()
		qs.lastStat = qs.now()
	} else {
		// Newly created or replaced file: let next Lookup lazily reopen and index cleanly.
		_ = qs.closeHandleLocked()
		qs.idx = nil
		qs.idxGen++
		qs.clearMissesLocked()
		qs.lru.clear()
		qs.lastStat = time.Time{}
	}
	return len(toAdd), nil
}
