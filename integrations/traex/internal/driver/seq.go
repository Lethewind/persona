package driver

import (
	"hash/fnv"
	"sync"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// seqBook is the single authoritative sequence counter for one session's
// pushed items. Live app-server events and disk rollout tails both assign
// through it, so the two sources can never hand out overlapping or regressing
// sequences and the same stable item is pushed once.
//
// A book is seeded from the disk projection (stable key -> canonical seq) when
// a rollout is first observed. New live items that match a seeded key reuse the
// canonical seq; genuinely new items take the next monotonic seq above the
// disk high-water mark. The high-water mark only moves forward.
//
// Identity prefers the stable item/turn id shared by the app-server event and
// the rollout record. Items without an id use a content fingerprint; such items
// are indistinguishable when their content is identical, so fingerprinting is
// only a fallback for legacy/lifecycle records, never a replacement for ids.
type seqBook struct {
	mu      sync.Mutex
	high    int64
	seen    map[string]int64
	history string
}

func newSeqBook() *seqBook {
	return &seqBook{seen: map[string]int64{}}
}

// historyToken returns the rollout generation token last recorded for this book.
func (b *seqBook) historyToken() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.history
}

// setHistory records the rollout generation token for this book.
func (b *seqBook) setHistory(token string) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.history = token
}

// resetDisk replaces the book's sequence state after a rollout rewrite or
// truncation so canonical sequence numbering restarts from the new generation
// and matches Store.ReadPage.
func (b *seqBook) resetDisk(items []runtimesdk.SessionItem, history string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.high = 0
	b.seen = make(map[string]int64, len(items))
	for _, it := range items {
		seq := it.Seq
		if seq <= 0 {
			seq = b.high + 1
		}
		if seq > b.high {
			b.high = seq
		}
		if key := itemKey(it); key != "" {
			if _, exists := b.seen[key]; !exists {
				b.seen[key] = seq
			}
		}
	}
	if history != "" {
		b.history = history
	}
}

// seedDisk registers the canonical disk projection. It raises the high-water
// mark to the largest canonical seq and records each item's stable key at its
// canonical seq. It never lowers an already-assigned live sequence and never
// overwrites a key the live path already claimed.
func (b *seqBook) seedDisk(items []runtimesdk.SessionItem) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range items {
		if it.Seq > b.high {
			b.high = it.Seq
		}
		key := itemKey(it)
		if key == "" {
			continue
		}
		if _, exists := b.seen[key]; !exists {
			b.seen[key] = it.Seq
		}
	}
}

// adoptCount raises the high-water mark to at least n without registering
// keys. Used when only a projected count is available.
func (b *seqBook) adoptCount(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > b.high {
		b.high = n
	}
}

// assignItem returns the seq for an item. If its stable key was already
// assigned it returns the existing seq and dup=true. Otherwise it allocates
// the next monotonic seq and records the key. An empty key always allocates a
// fresh seq (such items cannot be deduplicated).
func (b *seqBook) assignItem(it runtimesdk.SessionItem) (seq int64, dup bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := itemKey(it)
	if key != "" {
		if existing, ok := b.seen[key]; ok {
			return existing, true
		}
	}
	b.high++
	if key != "" {
		b.seen[key] = b.high
	}
	return b.high, false
}

// highWater returns the current highest assigned seq.
func (b *seqBook) highWater() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.high
}

// itemKey is the stable identity used to deduplicate one projected item across
// the live app-server stream and the disk rollout tail. It prefers the
// rollout/app-server item id; items without one fall back to a content
// fingerprint so identical lifecycle markers still collapse.
func itemKey(it runtimesdk.SessionItem) string {
	if it.ID != "" {
		return "id:" + it.ID
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(it.Kind))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(it.Role))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(it.ToolName))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(it.ToolUseID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(it.Text))
	return "fp:" + u64Hex(h.Sum64())
}

func u64Hex(v uint64) string {
	const digits = "0123456789abcdef"
	var buf [16]byte
	for i := 15; i >= 0; i-- {
		buf[i] = digits[v&0xf]
		v >>= 4
	}
	return string(buf[:])
}
