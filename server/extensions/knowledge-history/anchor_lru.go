package kbhistory

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

const (
	// defaultHistoryAnchorMaxEntries and defaultHistoryAnchorMaxBytes bound the in-memory
	// resident anchor working set of a disk-backed historyAnchorsCache. Evicted chats are
	// reloaded on demand from the on-disk journal using the per-chat byte-offset index
	// without losing search or import semantics.
	defaultHistoryAnchorMaxEntries = 8192
	defaultHistoryAnchorMaxBytes   = 8 << 20 // 8 MiB
)

// anchorDiskSpan locates one persisted record for a chat on disk so LRU misses read only
// that chat's byte ranges via ReadAt instead of re-decoding the entire journal.
type anchorDiskSpan struct {
	off     int64
	length  int32
	isDelta bool // false = single JSON anchor element in snapshot array; true = Format 1 delta line
}

func estimateAnchorBytes(a history.HistoryAnchor) int64 {
	n := int64(160 + len(a.Chat) + len(a.Source) + len(a.Position))
	if m := a.Message; m != nil {
		n += int64(256 + len(m.ID) + len(m.Position) + len(m.SenderID) + len(m.SenderName) +
			len(m.SenderType) + len(m.Type) + len(m.Text))
		for _, media := range m.Media {
			n += int64(16 + len(media))
		}
		for _, h := range m.SenderHandles {
			n += int64(48 + len(h.Kind) + len(h.Value))
		}
		for _, r := range m.Reactions {
			n += int64(48 + len(r.Key) + len(r.Label))
			for _, op := range r.Operators {
				n += int64(48 + len(op.UserID) + len(op.UserName))
			}
		}
	}
	return n
}

// anchorChatBucket holds all resident deduplicated anchors for one chat inside anchorChatLRU
// or inside the transient single-chat activeOversized slot.
type anchorChatBucket struct {
	chat    string
	anchors []history.HistoryAnchor
	index   map[string]int // position -> index in anchors
	bytes   int64
	prev    *anchorChatBucket
	next    *anchorChatBucket
}

func newAnchorChatBucket(chat string, anchors []history.HistoryAnchor, totalBytes int64) *anchorChatBucket {
	idx := make(map[string]int, len(anchors))
	for i, a := range anchors {
		idx[a.Position] = i
	}
	return &anchorChatBucket{
		chat:    chat,
		anchors: anchors,
		index:   idx,
		bytes:   totalBytes,
	}
}

func (b *anchorChatBucket) mergeAnchor(a history.HistoryAnchor) (merged history.HistoryAnchor, added, upgraded bool, byteDelta int64) {
	if i, ok := b.index[a.Position]; ok {
		oldBytes := estimateAnchorBytes(b.anchors[i])
		upgraded = mergeHistoryAnchor(&b.anchors[i], a)
		if upgraded {
			newBytes := estimateAnchorBytes(b.anchors[i])
			byteDelta = newBytes - oldBytes
			b.bytes += byteDelta
		}
		return b.anchors[i], false, upgraded, byteDelta
	}
	sanitizeHistoryAnchor(&a)
	sz := estimateAnchorBytes(a)
	if b.index == nil {
		b.index = make(map[string]int, 4)
	}
	b.index[a.Position] = len(b.anchors)
	b.anchors = append(b.anchors, a)
	b.bytes += sz
	return a, true, false, sz
}

// anchorChatLRU is a bounded doubly-linked-list LRU cache of per-chat anchor buckets.
// Head is most recently used; tail is least recently used and evicted first.
type anchorChatLRU struct {
	byChat         map[string]*anchorChatBucket
	head           *anchorChatBucket
	tail           *anchorChatBucket
	entries        int
	bytes          int64
	evictedEntries int64
	evictedChats   int64
}

func newAnchorChatLRU() *anchorChatLRU {
	return &anchorChatLRU{byChat: make(map[string]*anchorChatBucket)}
}

func (l *anchorChatLRU) exceeds(maxEntries int, maxBytes int64) bool {
	if l == nil {
		return false
	}
	return (maxEntries > 0 && l.entries > maxEntries) || (maxBytes > 0 && l.bytes > maxBytes)
}

func (l *anchorChatLRU) moveToFront(b *anchorChatBucket) {
	if l.head == b {
		return
	}
	l.unlink(b)
	l.pushFront(b)
}

func (l *anchorChatLRU) pushFront(b *anchorChatBucket) {
	b.prev = nil
	b.next = l.head
	if l.head != nil {
		l.head.prev = b
	} else {
		l.tail = b
	}
	l.head = b
}

func (l *anchorChatLRU) unlink(b *anchorChatBucket) {
	if b.prev != nil {
		b.prev.next = b.next
	} else if l.head == b {
		l.head = b.next
	}
	if b.next != nil {
		b.next.prev = b.prev
	} else if l.tail == b {
		l.tail = b.prev
	}
	b.prev, b.next = nil, nil
}

func (l *anchorChatLRU) removeBucket(b *anchorChatBucket) {
	l.unlink(b)
	delete(l.byChat, b.chat)
	l.entries -= len(b.anchors)
	l.bytes -= b.bytes
}

func (l *anchorChatLRU) get(chat string) *anchorChatBucket {
	if l == nil {
		return nil
	}
	b := l.byChat[chat]
	if b != nil {
		l.moveToFront(b)
	}
	return b
}

// merge merges one anchor into chat's complete resident bucket (creating it if absent) and marks it MRU.
func (l *anchorChatLRU) merge(a history.HistoryAnchor) (merged history.HistoryAnchor, added, upgraded bool) {
	b := l.byChat[a.Chat]
	if b == nil {
		b = &anchorChatBucket{
			chat:  a.Chat,
			index: make(map[string]int, 4),
		}
		l.byChat[a.Chat] = b
		l.pushFront(b)
	} else {
		l.moveToFront(b)
	}
	var delta int64
	merged, added, upgraded, delta = b.mergeAnchor(a)
	if added {
		l.entries++
	}
	l.bytes += delta
	return merged, added, upgraded
}

// putComplete installs a complete reloaded anchor slice for chat when it fits within bounds.
// If chat alone exceeds the total cache budget, any stale bucket for chat is removed and false
// is returned so the caller can keep it in the transient single-chat activeOversized slot
// without pinning long-lived LRU memory past the limit.
func (l *anchorChatLRU) putComplete(chat string, anchors []history.HistoryAnchor, totalBytes int64, maxEntries int, maxBytes int64) bool {
	if old := l.byChat[chat]; old != nil {
		l.removeBucket(old)
	}
	if (maxEntries > 0 && len(anchors) > maxEntries) || (maxBytes > 0 && totalBytes > maxBytes) {
		return false
	}
	b := newAnchorChatBucket(chat, anchors, totalBytes)
	l.byChat[chat] = b
	l.pushFront(b)
	l.entries += len(anchors)
	l.bytes += totalBytes
	l.evictToBudget(maxEntries, maxBytes, chat, nil)
	return true
}

// evictToBudget evicts LRU tail buckets until resident entries and bytes fit within limits.
// onEvict, when non-nil, is called with each evicted chat ID.
func (l *anchorChatLRU) evictToBudget(maxEntries int, maxBytes int64, protectChat string, onEvict func(chat string)) int {
	if l == nil {
		return 0
	}
	evicted := 0
	for pass := 0; pass < 2 && l.exceeds(maxEntries, maxBytes); pass++ {
		cur := l.tail
		for cur != nil && l.exceeds(maxEntries, maxBytes) {
			prev := cur.prev
			if pass == 0 && protectChat != "" && cur.chat == protectChat {
				cur = prev
				continue
			}
			n := len(cur.anchors)
			chat := cur.chat
			l.removeBucket(cur)
			l.evictedEntries += int64(n)
			l.evictedChats++
			evicted += n
			if onEvict != nil {
				onEvict(chat)
			}
			cur = prev
		}
	}
	return evicted
}

// historyAnchorsSummary is the lightweight metadata + distinct-chat projection read by
// periodic completion and job-snapshot checks without retaining anchor slices or message payloads.
type historyAnchorsSummary struct {
	Format      int
	Source      string
	Years       []historyAnchorYear
	Done        bool
	LocalSeed   *historyLocalAnchorSeed
	Since       time.Time
	UpdatedAt   time.Time
	chatSources map[string]string
	chatOrder   []string
}

func (s *historyAnchorsSummary) since() time.Time {
	if !s.Since.IsZero() || len(s.Years) == 0 {
		return s.Since
	}
	return s.Years[len(s.Years)-1].Since
}

func (s *historyAnchorsSummary) covers(cut time.Time) bool {
	return s.Done && len(s.Years) > 0 && !cut.Before(s.since())
}

// recordChat keeps the first-seen anchor's source for chat, matching legacy unlistedChats semantics.
func (s *historyAnchorsSummary) recordChat(chat, source string) {
	if chat == "" {
		return
	}
	if s.chatSources == nil {
		s.chatSources = make(map[string]string)
	}
	if _, ok := s.chatSources[chat]; ok {
		return
	}
	s.chatSources[chat] = source
	s.chatOrder = append(s.chatOrder, chat)
}

func (s *historyAnchorsSummary) unlistedChats(p Plan) []history.HistoryChat {
	return unlistedChatsFromIndex(p, s.chatOrder, s.chatSources)
}

func unlistedChatsFromIndex(p Plan, order []string, sources map[string]string) []history.HistoryChat {
	listed := make(map[string]bool, p.ChatCount())
	for c := range p.Chats() {
		listed[c.ID] = true
	}
	added := make([]history.HistoryChat, 0)
	for _, chat := range order {
		if chat == "" || listed[chat] {
			continue
		}
		filed := sources[chat]
		if filed == p.Source() {
			filed = ""
		}
		listed[chat] = true
		added = append(added, history.HistoryChat{ID: chat, Kind: Unlisted, Source: filed})
	}
	return added
}

func (c *historyAnchorsCache) entryLimit() int {
	if c.maxEntries > 0 {
		return c.maxEntries
	}
	return defaultHistoryAnchorMaxEntries
}

func (c *historyAnchorsCache) byteLimit() int64 {
	if c.maxBytes > 0 {
		return c.maxBytes
	}
	return defaultHistoryAnchorMaxBytes
}

// recordChat keeps the first-seen anchor's source for chat, matching legacy unlistedChats semantics.
func (c *historyAnchorsCache) recordChat(chat, source string) {
	if chat == "" {
		return
	}
	if c.chatSources == nil {
		c.chatSources = make(map[string]string)
	}
	if _, ok := c.chatSources[chat]; ok {
		return
	}
	c.chatSources[chat] = source
	c.chatOrder = append(c.chatOrder, chat)
}

func (c *historyAnchorsCache) recordDiskSpan(chat string, span anchorDiskSpan) {
	if chat == "" || span.length <= 0 {
		return
	}
	if c.diskSpans == nil {
		c.diskSpans = make(map[string][]anchorDiskSpan)
	}
	spans := c.diskSpans[chat]
	if span.isDelta && len(spans) > 0 {
		last := spans[len(spans)-1]
		if last.isDelta && last.off == span.off {
			return
		}
	}
	c.diskSpans[chat] = append(spans, span)
}

func (c *historyAnchorsCache) invalidateDiskIndex() {
	c.diskIndexValid = false
	c.diskSpans = nil
	c.diskIndexSize = 0
	c.diskIndexModTime = time.Time{}
}

func (c *historyAnchorsCache) releaseActiveChat() {
	c.activeOversized = nil
}

func (c *historyAnchorsCache) unlistedChats(p Plan) []history.HistoryChat {
	if c.chatSources != nil {
		return unlistedChatsFromIndex(p, c.chatOrder, c.chatSources)
	}
	return unlistedChats(p, c.Anchors)
}

func (c *historyAnchorsCache) ensureEvicted() {
	if c.evicted {
		return
	}
	c.evicted = true
	c.Anchors = nil
	c.anchorIndex = nil
}

func (c *historyAnchorsCache) enforceBounds(onEvict func(chat string)) {
	if c.backingPath == "" || c.lru == nil {
		return
	}
	maxEntries, maxBytes := c.entryLimit(), c.byteLimit()
	if !c.lru.exceeds(maxEntries, maxBytes) {
		return
	}
	c.ensureEvicted()
	c.lru.evictToBudget(maxEntries, maxBytes, "", onEvict)
}

func (c *historyAnchorsCache) residentAnchorCount() int {
	if c.lru != nil {
		return c.lru.entries
	}
	return len(c.Anchors)
}

func (c *historyAnchorsCache) residentAnchorBytes() int64 {
	if c.lru != nil {
		return c.lru.bytes
	}
	var total int64
	for _, a := range c.Anchors {
		total += estimateAnchorBytes(a)
	}
	return total
}

// anchorsForChat returns all anchors for chatID. When un-evicted, it serves directly from
// memory; when evicted, it checks the per-chat LRU and the single-chat activeOversized slot,
// then reloads only chatID's indexed byte spans on miss (falling back to a streaming scan only
// if the backing file changed externally) and merges any uncommitted pending anchors.
func (c *historyAnchorsCache) anchorsForChat(chatID string) ([]history.HistoryAnchor, error) {
	if chatID == "" {
		return nil, nil
	}
	if !c.evicted {
		if c.lru != nil {
			if b := c.lru.get(chatID); b != nil {
				return b.anchors, nil
			}
			return nil, nil
		}
		var out []history.HistoryAnchor
		for _, a := range c.Anchors {
			if a.Chat == chatID {
				out = append(out, a)
			}
		}
		return out, nil
	}

	if b := c.lru.get(chatID); b != nil {
		return b.anchors, nil
	}
	if c.activeOversized != nil && c.activeOversized.chat == chatID {
		return c.activeOversized.anchors, nil
	}

	// Switching away from a previously pinned oversized chat drops it immediately so
	// oversized chats never accumulate across turns.
	c.activeOversized = nil

	var anchors []history.HistoryAnchor
	var idx map[string]int
	var err error
	usedIndex := false
	if c.diskIndexValid {
		spans := c.diskSpans[chatID]
		if len(spans) == 0 {
			// Verify the file has not been externally replaced before treating absence as empty.
			if c.diskIndexMatchesFile() {
				idx = make(map[string]int)
				usedIndex = true
			}
		} else {
			anchors, idx, usedIndex, err = loadChatAnchorsFromIndex(c.backingPath, chatID, spans, c.diskIndexSize, c.diskIndexModTime)
			if err != nil {
				return nil, err
			}
			if usedIndex {
				c.reloadCount++
			}
		}
	}
	if !usedIndex {
		if c.diskIndexValid {
			c.invalidateDiskIndex()
		}
		c.reloadCount++
		c.fullScanReloads++
		anchors, idx, err = loadChatAnchorsFromDisk(c.backingPath, chatID)
		if err != nil {
			return nil, err
		}
	}

	for _, a := range c.pendingAnchors {
		if a.Chat != chatID || a.Position == "" {
			continue
		}
		if i, ok := idx[a.Position]; ok {
			mergeHistoryAnchor(&anchors[i], a)
			continue
		}
		sanitizeHistoryAnchor(&a)
		idx[a.Position] = len(anchors)
		anchors = append(anchors, a)
	}
	var totalBytes int64
	for _, a := range anchors {
		totalBytes += estimateAnchorBytes(a)
	}
	if c.lru == nil {
		c.lru = newAnchorChatLRU()
	}
	if !c.lru.putComplete(chatID, anchors, totalBytes, c.entryLimit(), c.byteLimit()) {
		// Oversized single chat: keep it resident only for the current active turn so
		// multi-page work on this chat does not re-read disk on every step.
		c.activeOversized = newAnchorChatBucket(chatID, anchors, totalBytes)
	}
	return anchors, nil
}

func (c *historyAnchorsCache) diskIndexMatchesFile() bool {
	if !c.diskIndexValid || c.backingPath == "" {
		return false
	}
	info, err := os.Stat(c.backingPath)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist) && c.diskIndexSize == 0
	}
	return info.Size() == c.diskIndexSize && info.ModTime().Equal(c.diskIndexModTime)
}

// loadChatAnchorsFromIndex reads only chatID's recorded byte spans via ReadAt without reading
// or decoding any other chat's records. Returns ok=false if the file metadata changed or a
// span no longer matches so the caller can fall back safely to a full streaming scan.
func loadChatAnchorsFromIndex(path, chatID string, spans []anchorDiskSpan, wantSize int64, wantMod time.Time) ([]history.HistoryAnchor, map[string]int, bool, error) {
	idx := make(map[string]int, len(spans))
	if path == "" {
		return nil, idx, true, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, idx, wantSize == 0, nil
		}
		return nil, nil, false, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, nil, false, err
	}
	if info.Size() != wantSize || !info.ModTime().Equal(wantMod) {
		return nil, nil, false, nil
	}

	var anchors []history.HistoryAnchor
	var buf []byte
	merge := func(a history.HistoryAnchor) {
		if a.Chat != chatID || a.Position == "" {
			return
		}
		if i, ok := idx[a.Position]; ok {
			mergeHistoryAnchor(&anchors[i], a)
			return
		}
		sanitizeHistoryAnchor(&a)
		idx[a.Position] = len(anchors)
		anchors = append(anchors, a)
	}

	for _, sp := range spans {
		if sp.off < 0 || sp.length <= 0 || sp.off+int64(sp.length) > info.Size() {
			return nil, nil, false, nil
		}
		if cap(buf) < int(sp.length) {
			buf = make([]byte, sp.length)
		} else {
			buf = buf[:sp.length]
		}
		if _, err := f.ReadAt(buf, sp.off); err != nil && !errors.Is(err, io.EOF) {
			return nil, nil, false, err
		}
		if sp.isDelta {
			var d historyAnchorDelta
			if err := json.Unmarshal(buf, &d); err != nil {
				return nil, nil, false, nil
			}
			for _, a := range d.Anchors {
				merge(a)
			}
			continue
		}
		raw := trimSnapshotElementPrefix(buf)
		var a history.HistoryAnchor
		if err := json.Unmarshal(raw, &a); err != nil || a.Chat != chatID {
			return nil, nil, false, nil
		}
		merge(a)
	}
	return anchors, idx, true, nil
}

func trimSnapshotElementPrefix(raw []byte) []byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == ',' {
		raw = bytes.TrimSpace(raw[1:])
	}
	return raw
}

func loadChatAnchorsFromDisk(path, chatID string) ([]history.HistoryAnchor, map[string]int, error) {
	idx := make(map[string]int)
	if path == "" {
		return nil, idx, nil
	}
	var anchors []history.HistoryAnchor
	_, _, _, err := streamAnchorFile(path,
		func(historyAnchorMeta) {},
		func(historyAnchorDelta) {},
		func(a history.HistoryAnchor, _ anchorDiskSpan) {
			if a.Chat != chatID || a.Position == "" {
				return
			}
			if i, ok := idx[a.Position]; ok {
				mergeHistoryAnchor(&anchors[i], a)
				return
			}
			sanitizeHistoryAnchor(&a)
			idx[a.Position] = len(anchors)
			anchors = append(anchors, a)
		},
	)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, idx, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return anchors, idx, nil
}
