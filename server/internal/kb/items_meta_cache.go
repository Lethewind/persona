package kb

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// itemMetaCache bounds the decoded item metadata kept by a Store. Item JSON files also carry the document body, which
// can dwarf every list field; entries therefore store an Item with Content omitted and only a compact summary of that
// string. The body itself is never retained.
//
// Defaults are deliberately generous enough for a large archive (65,536 entries, 128 MiB of estimated metadata) while
// still bounded, and can be tuned with KB_ITEM_META_CACHE_ENTRIES / KB_ITEM_META_CACHE_BYTES or
// Store.SetItemMetaCacheLimits before concurrent use. The entry and byte limits apply per shard (rounded up for entry
// count). Insertion is FIFO rather than random: a full scan whose working set fits the limits evicts nothing, and an
// oversized scan retires the oldest entries instead of randomly discarding rows from the current sweep.
const (
	itemMetaCacheShards         = 16
	defaultItemMetaCacheEntries = 65536
	defaultItemMetaCacheBytes   = int64(128 << 20)
	itemMetaCacheEstimateFixed  = int64(512)
	itemMetaCacheEnvEntries     = "KB_ITEM_META_CACHE_ENTRIES"
	itemMetaCacheEnvBytes       = "KB_ITEM_META_CACHE_BYTES"
)

type itemMetaEntry struct {
	stamp metaStamp
	item  Item // immutable after publication; readers clone it
	size  int64
	elem  *list.Element
}

type itemMetaShard struct {
	mu      sync.RWMutex
	entries map[string]*itemMetaEntry
	order   *list.List // paths, newest first; the back is the oldest insertion
	bytes   int64
}

type itemMetaCache struct {
	shards     [itemMetaCacheShards]itemMetaShard
	reads      atomic.Int64 // file opens that missed the cache (tests)
	maxEntries atomic.Int64 // 0: default
	maxBytes   atomic.Int64 // 0: default
}

func itemMetaEnvLimit(name string, fallback int64) int64 {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func (c *itemMetaCache) configureFromEnv() {
	c.maxEntries.Store(itemMetaEnvLimit(itemMetaCacheEnvEntries, defaultItemMetaCacheEntries))
	c.maxBytes.Store(itemMetaEnvLimit(itemMetaCacheEnvBytes, defaultItemMetaCacheBytes))
}

// SetItemMetaCacheLimits changes the cache bounds for this Store. Non-positive values restore the defaults. Call it
// before serving concurrent reads; changing limits does not itself evict entries, and the next insert applies them.
func (s *Store) SetItemMetaCacheLimits(entries int, maxBytes int64) {
	if entries <= 0 {
		entries = defaultItemMetaCacheEntries
	}
	if maxBytes <= 0 {
		maxBytes = defaultItemMetaCacheBytes
	}
	s.itemMeta.maxEntries.Store(int64(entries))
	s.itemMeta.maxBytes.Store(maxBytes)
}

func (c *itemMetaCache) limits() (int, int64) {
	entries := c.maxEntries.Load()
	if entries <= 0 {
		entries = defaultItemMetaCacheEntries
	}
	maxBytes := c.maxBytes.Load()
	if maxBytes <= 0 {
		maxBytes = defaultItemMetaCacheBytes
	}
	perEntries := max(1, int((entries+itemMetaCacheShards-1)/itemMetaCacheShards))
	perBytes := max(int64(1), maxBytes/itemMetaCacheShards)
	return perEntries, perBytes
}

func (c *itemMetaCache) shard(path string) *itemMetaShard {
	h := uint32(2166136261)
	for i := 0; i < len(path); i++ {
		h ^= uint32(path[i])
		h *= 16777619
	}
	return &c.shards[h&(itemMetaCacheShards-1)]
}

func cloneItemMetadata(it Item) Item {
	it.Projects = slices.Clone(it.Projects)
	it.Aliases = slices.Clone(it.Aliases)
	it.Signals = slices.Clone(it.Signals)
	it.Sources = slices.Clone(it.Sources)
	if it.Writer != nil {
		w := *it.Writer
		it.Writer = &w
	}
	it.Tagging = cloneTagging(it.Tagging)
	return it
}

// itemMetaEntryBytes estimates the retained size without reflection. It deliberately counts string/slice/map payloads
// and a fixed per-object allowance; it is an upper-bound-ish accounting estimate for the memory cap, not allocator
// instrumentation.
func itemMetaEntryBytes(path string, it *Item) int64 {
	n := itemMetaCacheEstimateFixed + int64(len(path)+len(it.Content)+len(it.Title)+len(it.URL)+len(it.Where)+
		len(it.Note)+len(it.CanonicalKey)+len(it.BodyHash)+len(it.Summary)+len(it.Category)+len(it.Source))
	addStrings := func(values []string) {
		for _, v := range values {
			n += int64(len(v))
		}
	}
	addStrings(it.Projects)
	addStrings(it.Aliases)
	addStrings(it.Signals)
	addStrings(it.Tags)
	addStrings(it.SensitiveCategories)
	addStrings(it.LockedFields)
	for _, src := range it.Sources {
		n += int64(len(src.Channel) + len(src.Binding) + len(src.Account) + len(src.Entry))
	}
	for key, values := range it.Excluded {
		n += int64(len(key))
		addStrings(values)
	}
	for key, prov := range it.Provenance {
		n += int64(len(key) + len(prov.By) + 128)
		for _, ev := range prov.Evidence {
			n += int64(len(ev.Chat) + len(ev.Day) + len(ev.Note))
		}
	}
	return n
}

func (c *itemMetaCache) get(path string, st metaStamp) (Item, bool) {
	sh := c.shard(path)
	sh.mu.RLock()
	e, ok := sh.entries[path]
	if !ok || e.stamp != st {
		sh.mu.RUnlock()
		return Item{}, false
	}
	it := e.item
	sh.mu.RUnlock()
	return cloneItemMetadata(it), true
}

func (c *itemMetaCache) removeLocked(sh *itemMetaShard, path string, e *itemMetaEntry) {
	if e == nil {
		return
	}
	if e.elem != nil {
		sh.order.Remove(e.elem)
	}
	sh.bytes -= e.size
	delete(sh.entries, path)
}

func (c *itemMetaCache) put(path string, st metaStamp, it *Item) {
	sh := c.shard(path)
	maxEntries, maxBytes := c.limits()
	cp := cloneItemMetadata(*it)
	size := itemMetaEntryBytes(path, &cp)
	if size > maxBytes {
		return // one unusually large metadata row must not evict the whole shard and then still exceed the cap
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.entries == nil {
		sh.entries = map[string]*itemMetaEntry{}
		sh.order = list.New()
	}
	if old := sh.entries[path]; old != nil {
		c.removeLocked(sh, path, old)
	}
	for sh.order.Len() > 0 && (len(sh.entries) >= maxEntries || sh.bytes+size > maxBytes) {
		oldest := sh.order.Back()
		key := oldest.Value.(string)
		c.removeLocked(sh, key, sh.entries[key])
	}
	elem := sh.order.PushFront(path)
	sh.entries[path] = &itemMetaEntry{stamp: st, item: cp, size: size, elem: elem}
	sh.bytes += size
}

func (c *itemMetaCache) drop(path string) {
	sh := c.shard(path)
	sh.mu.Lock()
	if sh.entries != nil {
		c.removeLocked(sh, path, sh.entries[path])
	}
	sh.mu.Unlock()
}

// IsCanceled reports whether err represents explicit context cancellation (as opposed to a deadline exceeded).
func IsCanceled(err error) bool { return errors.Is(err, context.Canceled) }

// ctxReader checks for cancellation before every underlying read, so a canceled list stops reading a large item body
// instead of finishing the file and moving on to the next one.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

var errItemContentJSON = errors.New("invalid item content string")

const (
	contentHashOffset = 14695981039346656037
	contentHashPrime  = 1099511628211
)

func contentHashByte(h uint64, b byte) uint64 {
	h ^= uint64(b)
	return h * contentHashPrime
}

// contentFingerprint hashes the decoded body bytes for change detection. It is not a security digest.
func contentFingerprint(s string) uint64 {
	h := uint64(contentHashOffset)
	for i := 0; i < len(s); i++ {
		h = contentHashByte(h, s[i])
	}
	return h
}

// contentScan decodes just enough of the content JSON string to reproduce the metadata normalization a full Item read
// would perform: its decoded byte length, whether its text is blank and a body-change fingerprint. It deliberately
// does not allocate a string.
type contentScan struct {
	ctx      context.Context
	length   int
	nonBlank bool
	sum      uint64
}

func (c *contentScan) UnmarshalJSON(raw []byte) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	c.sum = contentHashOffset
	if len(raw) == 4 && raw[0] == 'n' && raw[1] == 'u' && raw[2] == 'l' && raw[3] == 'l' {
		c.length, c.nonBlank = 0, false
		return nil
	}
	if len(raw) < 2 || raw[0] != '"' {
		return errItemContentJSON
	}
	n, nonBlank, sum, err := scanJSONContent(raw, c.ctx)
	if err != nil {
		return err
	}
	c.length, c.nonBlank, c.sum = n, nonBlank, sum
	return nil
}

func asciiJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\v' || b == '\f' || b == '\r'
}

func hex4(raw []byte) (rune, bool) {
	if len(raw) < 4 {
		return 0, false
	}
	var v rune
	for _, b := range raw[:4] {
		v <<= 4
		switch {
		case b >= '0' && b <= '9':
			v += rune(b - '0')
		case b >= 'a' && b <= 'f':
			v += rune(b-'a') + 10
		case b >= 'A' && b <= 'F':
			v += rune(b-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}

// scanJSONContent scans a JSON string including its quotes. next points just past an escape at i (the backslash).
func scanJSONEscape(raw []byte, i int) (r rune, next, size int, err error) {
	if i+2 > len(raw) {
		return 0, 0, 0, errItemContentJSON
	}
	switch raw[i+1] {
	case '"', '\\', '/':
		return rune(raw[i+1]), i + 2, 1, nil
	case 'b':
		return '\b', i + 2, 1, nil
	case 'f':
		return '\f', i + 2, 1, nil
	case 'n':
		return '\n', i + 2, 1, nil
	case 'r':
		return '\r', i + 2, 1, nil
	case 't':
		return '\t', i + 2, 1, nil
	case 'u':
		r1, ok := hex4(raw[i+2:])
		if !ok {
			return 0, 0, 0, errItemContentJSON
		}
		next = i + 6
		r = r1
		if utf16.IsSurrogate(r1) {
			r = utf8.RuneError // an unpaired surrogate decodes as the replacement rune
			if r1 >= 0xD800 && r1 <= 0xDBFF && i+12 <= len(raw) && raw[i+6] == '\\' && raw[i+7] == 'u' {
				if r2, ok := hex4(raw[i+8:]); ok && r2 >= 0xDC00 && r2 <= 0xDFFF {
					r = utf16.DecodeRune(r1, r2)
					next = i + 12
				}
			}
		}
		return r, next, utf8.RuneLen(r), nil
	}
	return 0, 0, 0, errItemContentJSON
}

func scanJSONContent(raw []byte, ctx context.Context) (length int, nonBlank bool, sum uint64, err error) {
	sum = contentHashOffset
	for i := 1; i < len(raw); {
		if i&0xFFFF == 0 {
			if ctx.Err() != nil {
				return 0, false, 0, ctx.Err()
			}
		}
		b := raw[i]
		switch {
		case b == '"':
			if i != len(raw)-1 {
				return 0, false, 0, errItemContentJSON
			}
			return length, nonBlank, sum, nil
		case b == '\\':
			r, next, size, escErr := scanJSONEscape(raw, i)
			if escErr != nil {
				return 0, false, 0, escErr
			}
			length += size
			if r < utf8.RuneSelf {
				sum = contentHashByte(sum, byte(r))
			} else {
				var buf [utf8.UTFMax]byte
				n := utf8.EncodeRune(buf[:], r)
				for _, encoded := range buf[:n] {
					sum = contentHashByte(sum, encoded)
				}
			}
			if !unicode.IsSpace(r) {
				nonBlank = true
			}
			i = next
		case b < 0x20:
			return 0, false, 0, errItemContentJSON
		case b < utf8.RuneSelf:
			length++
			sum = contentHashByte(sum, b)
			if !asciiJSONSpace(b) {
				nonBlank = true
			}
			i++
		default:
			r, size := utf8.DecodeRune(raw[i:])
			if r == utf8.RuneError && size == 1 {
				// encoding/json replaces an invalid UTF-8 byte with the replacement rune.
				length += 3
				var buf [3]byte
				n := utf8.EncodeRune(buf[:], utf8.RuneError)
				for _, encoded := range buf[:n] {
					sum = contentHashByte(sum, encoded)
				}
			} else {
				length += size
				for _, encoded := range raw[i : i+size] {
					sum = contentHashByte(sum, encoded)
				}
			}
			if !unicode.IsSpace(r) {
				nonBlank = true
			}
			i += size
		}
	}
	return 0, false, 0, errItemContentJSON
}

// itemMetadataWire resolves the duplicate content field at a shallower depth than the embedded Item, so every other
// stored field decodes exactly as before while content goes through the allocation-free scan above.
type itemMetadataWire struct {
	Item
	Content contentScan `json:"content"`
}

func (s *Store) itemMetadata(ctx context.Context, kind, id string) (*Item, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	path := filepath.Join(s.Dir, kind, SafeID(id)+".json")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		if errors.Is(err, os.ErrNotExist) {
			s.itemMeta.drop(path)
		}
		return nil, false, nil
	}
	return s.itemMetadataAt(ctx, path, info)
}

func (s *Store) itemMetadataAt(ctx context.Context, path string, info os.FileInfo) (*Item, bool, error) {
	st := stampOf(info)
	if it, ok := s.itemMeta.get(path, st); ok {
		return &it, true, nil
	}
	s.itemMeta.reads.Add(1)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.itemMeta.drop(path)
		}
		return nil, false, nil
	}
	defer f.Close()
	var wire itemMetadataWire
	wire.Content.ctx = ctx
	wire.Content.sum = contentHashOffset
	// Bound the decode even if the file grows after stat.
	reader := &io.LimitedReader{R: f, N: info.Size() + 1}
	dec := json.NewDecoder(ctxReader{ctx: ctx, r: reader})
	if err := dec.Decode(&wire); err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, nil // Items has always skipped unreadable or malformed files.
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, nil // trailing JSON: the same rejection json.Unmarshal would have made
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if reader.N != 1 {
		return nil, false, nil
	}
	it := wire.Item
	it.contentOmitted = true
	it.contentNonBlank = wire.Content.nonBlank
	it.contentSum = wire.Content.sum
	it.normalizeBodyLen(wire.Content.length > 0, wire.Content.length)
	it.Persisted = true
	s.itemMeta.put(path, st, &it)
	if s.itemMetaReadDone != nil {
		s.itemMetaReadDone()
	}
	return &it, true, nil
}

// Items lists a kind's stored items without decoding or retaining their Content. Callers that need the body of a
// particular item read it with Item; writes of a metadata-only copy preserve the body already on disk.
func (s *Store) Items(kind string) []*Item {
	out, _ := s.ItemsContext(context.Background(), kind)
	return out
}

// ItemsContext is Items with cancellation between files and during the streamed decode. Only context errors are
// returned; unreadable individual files are skipped exactly as in Items.
func (s *Store) ItemsContext(ctx context.Context, kind string) ([]*Item, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(kind)
	var out []*Item
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		it, ok, err := s.itemMetadata(ctx, kind, id)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			continue
		}
		if ok {
			out = append(out, it)
		}
	}
	return out, nil
}

// ItemsWithContent is the full-body form for the rare background caller that truly compares or stores bodies.
func (s *Store) ItemsWithContent(kind string) []*Item {
	var out []*Item
	for _, id := range s.IDs(kind) {
		if it, ok := s.Item(kind, id); ok {
			out = append(out, it)
		}
	}
	return out
}

// Chats lists every chat.
func (s *Store) Chats() []*Chat {
	out, _ := s.ChatsContext(context.Background())
	return out
}

// ChatsContext lists chats, stopping before the next metadata read when ctx is canceled.
func (s *Store) ChatsContext(ctx context.Context) ([]*Chat, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(KindChat)
	var out []*Chat
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if c, ok := s.Chat(id); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// People lists every person.
func (s *Store) People() []*Person {
	out, _ := s.PeopleContext(context.Background())
	return out
}

// PeopleContext lists people with cancellation between files.
func (s *Store) PeopleContext(ctx context.Context) ([]*Person, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(KindPerson)
	var out []*Person
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if p, ok := s.Person(id); ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// Projects lists every project.
func (s *Store) Projects() []*Project {
	out, _ := s.ProjectsContext(context.Background())
	return out
}

// ProjectsContext lists projects with cancellation between files.
func (s *Store) ProjectsContext(ctx context.Context) ([]*Project, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(KindProject)
	var out []*Project
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if p, ok := s.Project(id); ok {
			out = append(out, p)
		}
	}
	return out, nil
}
