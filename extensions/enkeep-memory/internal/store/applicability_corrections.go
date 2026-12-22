package store

// applicability-corrections.jsonl is the append-only log of the two
// applicability correction kinds ("not applicable here", "applies here too")
// and their revokes; applicability-pairs.jsonl is the append-only record of
// side-by-side pairs. Both are separate from corrections.jsonl: this file never
// opens the fact correction log, so its bytes and every reader of it stay as
// they are. The event format and validation of the correction log live in
// internal/settle; this file owns durable I/O, locking, deduplication by id,
// and the small pair record.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// IsSyntheticCarrierID reports whether id belongs to a colon-namespaced
// synthetic carrier domain (overview, profile, portrait, person, or ledger
// fallback) synthesized from other artifacts and never stored as a native
// curated entry in the cold segment store.
func IsSyntheticCarrierID(id string) bool {
	return strings.HasPrefix(id, "ov:") ||
		strings.HasPrefix(id, "profile:") ||
		strings.HasPrefix(id, "portrait:") ||
		strings.HasPrefix(id, "person:") ||
		strings.HasPrefix(id, "ledger:")
}

// EntryLookup returns the single canonical hot+cold entry lookup for st,
// shared across exits, retirement, slot settlement, overview promotion, and
// offline audits so live member expansion always sees the same entries.
func EntryLookup(st *State) func(string) *entry.Entry {
	if st == nil {
		return nil
	}
	return func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if e := st.Entries[id]; e != nil {
			return e
		}
		if IsSyntheticCarrierID(id) {
			return nil
		}
		return st.ColdEntryByID(id)
	}
}

// HotEntryLookup returns a zero-I/O hot-tier-only entry lookup for st.
// Online readers pair this with MemberSummary.ColdClaims so hot containers
// whose cold members are pre-aggregated never touch cold segment files, even
// when a member reference is dangling or missing.
func HotEntryLookup(st *State) func(string) *entry.Entry {
	if st == nil {
		return nil
	}
	return func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		return st.Entries[id]
	}
}

const (
	defaultEntryLookupCacheCap        = 16384
	defaultEntryLookupMissCap         = 32768
	summaryEntryLookupCacheMaxEntries = 4096
	summaryEntryLookupCacheMaxBytes   = 4 << 20 // 4 MiB primary byte cap for MemberSummary rebuild passes
)

type entryLookupLRUNode struct {
	key   string
	val   *entry.Entry
	bytes int
	prev  *entryLookupLRUNode
	next  *entryLookupLRUNode
}

type entryLookupMissNode struct {
	key  string
	prev *entryLookupMissNode
	next *entryLookupMissNode
}

// trimColdEntryForLookupCache produces a lightweight read-only projection of a
// cold entry for EntryLookupCache, retaining every field consumed by claims
// reading, merge-chain resolution, sensitivity/category checks, valid-time
// backfills, exit-audit condition checks (including Situations), and evidence
// provenance/digest verification while dropping large unused prose fields and
// redundant quote text copies. When stripInlineQuotes is true and an evidence
// row carries an inline Quote without a QuoteRef, QuoteRef is backfilled with
// entry.QuoteRefFor(Quote) before clearing Quote so ev.HasQuote() and
// entry.SelfFact(e) remain invariant.
func trimColdEntryForLookupCache(e *entry.Entry, stripInlineQuotes bool) *entry.Entry {
	if e == nil {
		return nil
	}
	cp := *e
	cp.Export = nil
	cp.ObservedSceneTypes = nil
	cp.ObservedUserWeeks = nil
	cp.MemberSummary = nil
	cp.ActiveDays = nil
	cp.Rejected = ""
	cp.Why = ""
	cp.Pitfall = ""
	cp.Fix = ""
	cp.Default = ""
	if len(cp.Evidence) > 0 {
		needEvCopy := false
		for i := range cp.Evidence {
			if cp.Evidence[i].Quote != "" && (stripInlineQuotes || cp.Evidence[i].QuoteRef != "") {
				needEvCopy = true
				break
			}
		}
		if needEvCopy {
			evs := make([]entry.Evidence, len(cp.Evidence))
			copy(evs, cp.Evidence)
			for i := range evs {
				if evs[i].Quote != "" && (stripInlineQuotes || evs[i].QuoteRef != "") {
					if evs[i].QuoteRef == "" {
						evs[i].QuoteRef = entry.QuoteRefFor(evs[i].Quote)
					}
					evs[i].Quote = ""
				}
			}
			cp.Evidence = evs
		}
	}
	return &cp
}

// trimColdEntryForSummaryCache produces a targeted read-only projection of a
// cold entry for MemberSummary rebuild passes. It drops fields never read by
// buildEntryMemberSummaryWith and its sub-builders, drops prose fields skipped
// by PayloadTexts/summaryBackfill for work-method facets or tagged leaves, and
// deduplicates inline Evidence quotes already resolvable through st.quotes,
// while preserving every field required for 100% MemberSummary parity.
func trimColdEntryForSummaryCache(st *State, e *entry.Entry) *entry.Entry {
	if e == nil {
		return nil
	}
	cp := *e
	cp.Export = nil
	cp.MemberSummary = nil
	cp.Default = ""
	cp.Situations = nil
	cp.Commitment = nil
	cp.Subject = ""
	cp.Predicate = ""
	cp.Target = ""
	cp.Impact = entry.Impact{}
	cp.Counters = nil
	cp.Kinds = nil
	cp.OriginVersion = ""
	cp.Updated = ""
	cp.IngestedAt = ""
	cp.Qual = ""
	cp.Parent = ""
	if entry.IsWorkMethodFacet(cp.Facet) || (cp.Tagged && len(cp.Members) == 0) {
		cp.Why = ""
		cp.Pitfall = ""
		cp.Fix = ""
		cp.Rejected = ""
		cp.Object = ""
	}
	if len(cp.Evidence) > 0 && st != nil && st.quotes != nil {
		needEvCopy := false
		for i := range cp.Evidence {
			ev := cp.Evidence[i]
			if ev.Quote != "" && ev.QuoteRef != "" {
				needEvCopy = true
				break
			}
		}
		if needEvCopy {
			evs := make([]entry.Evidence, len(cp.Evidence))
			copy(evs, cp.Evidence)
			for i := range evs {
				if evs[i].Quote != "" && evs[i].QuoteRef != "" {
					if st.quotes.IsRedacted(evs[i].QuoteRef) {
						if evs[i].QuoteRef == entry.QuoteRefFor(evs[i].Quote) {
							evs[i].Quote = ""
						}
					} else if q, ok, err := st.quotes.Lookup(evs[i].QuoteRef); err == nil && ok && q == evs[i].Quote {
						evs[i].Quote = ""
					}
				}
			}
			cp.Evidence = evs
		}
	}
	return &cp
}

func estimateEntryCacheBytes(e *entry.Entry) int {
	if e == nil {
		return 0
	}
	// Exact Entry struct size + LRU node + map slot overhead + retained string/slice payloads.
	n := int(unsafe.Sizeof(entry.Entry{})) + 96 +
		len(e.ID) + len(e.Facet) + len(e.Grain) + len(e.Text) +
		len(e.Situation) + len(e.Choice) + len(e.Rejected) + len(e.Why) +
		len(e.Exception) + len(e.Object) + len(e.Pitfall) + len(e.Fix) +
		len(e.Default) + len(e.Person) + len(e.Part) + len(e.OriginSpace) +
		len(e.First) + len(e.Last) + len(e.Status) + len(e.StatusAt) +
		len(e.Effective) + len(e.ValidFrom) + len(e.ValidTo) + len(e.Origin) +
		len(e.MergedInto) + len(e.LedgerRef) + len(e.Sensitive) + len(e.Domain) +
		len(e.Type) + len(e.Kind) + len(e.Clock) + len(e.MemoryClass) +
		len(e.MemoryClassV06) + len(e.TrustLevel)
	if e.User != nil {
		n += int(unsafe.Sizeof(entry.UserEdit{})) + len(e.User.Text) + len(e.User.At)
	}
	if e.Seed != nil {
		n += int(unsafe.Sizeof(entry.SeedInfo{})) +
			len(e.Seed.Source) + len(e.Seed.ID) + len(e.Seed.Kind) +
			len(e.Seed.Category) + len(e.Seed.Confirmed) + len(e.Seed.Effective) +
			len(e.Seed.Expiring) + len(e.Seed.Imported) + len(e.Seed.Text)
	}
	if e.Vt != nil {
		n += int(unsafe.Sizeof(entry.ValidTime{})) +
			len(e.Vt.F) + len(e.Vt.T) + len(e.Vt.P) + len(e.Vt.B)
	}
	if e.Leverage != nil {
		n += int(unsafe.Sizeof(entry.Leverage{})) +
			len(e.Leverage.Reach) + len(e.Leverage.Horizon) + len(e.Leverage.Principle) +
			len(e.Leverage.Dimension) + len(e.Leverage.Hint)
	}
	for _, s := range e.Members {
		n += 16 + len(s)
	}
	for _, s := range e.Counters {
		n += 16 + len(s)
	}
	for _, s := range e.Flags {
		n += 16 + len(s)
	}
	for _, s := range e.ActiveDays {
		n += 16 + len(s)
	}
	for _, s := range e.ObservedUserWeeks {
		n += 16 + len(s)
	}
	for _, s := range e.ObservedSceneTypes {
		n += 16 + len(s)
	}
	for _, sc := range e.Scopes {
		n += int(unsafe.Sizeof(entry.Scope{})) + len(sc.Kind) + len(sc.Name)
	}
	for _, c := range e.Categories {
		n += int(unsafe.Sizeof(entry.Category{})) + len(c.Name) + len(c.By)
	}
	for _, s := range e.CatsRemoved {
		n += 16 + len(s)
	}
	for _, v := range e.Verdicts {
		n += int(unsafe.Sizeof(entry.Verdict{})) + len(v.By) + len(v.Mark) + len(v.At) + len(v.Note)
	}
	for _, ev := range e.Evidence {
		n += int(unsafe.Sizeof(entry.Evidence{})) +
			len(ev.Source) + len(ev.Ref) + len(ev.Day) + len(ev.Speaker) +
			len(ev.Who) + len(ev.Role) + len(ev.Quote) + len(ev.QuoteRef) +
			len(ev.SessionClass) + len(ev.Authority) + len(ev.ReportedBy) +
			len(ev.Workspace) + len(ev.Space) + len(ev.SourceRev) +
			len(ev.Ch) + len(ev.Era)
	}
	if e.Claims != nil {
		n += 48 + len(e.Claims.Seen)
		for _, g := range e.Claims.G {
			n += 160 + len(g.ID) + len(g.Sit) + len(g.Exc) + len(g.K.Ss) + len(g.K.B) + len(g.K.R) + len(g.K.C)
			for _, sc := range g.K.Sc {
				n += 32 + len(sc.K) + len(sc.N)
			}
			for _, s := range g.K.To {
				n += 16 + len(s)
			}
			for _, s := range g.SN {
				n += 16 + len(s)
			}
			if g.K.T != nil {
				n += 80 + len(g.K.T.F) + len(g.K.T.U) + len(g.K.T.Todo) + len(g.K.T.H)
			}
			for _, p := range g.P {
				n += 144 + len(p.S) + len(p.RK) + len(p.T) + len(p.Sp) + len(p.Ws) +
					len(p.Cls) + len(p.Au) + len(p.Ro) + len(p.Era)
			}
			for _, u := range g.U {
				n += 48 + len(u.R) + len(u.C)
				for _, x := range u.X {
					n += 24 + len(x.D)
				}
			}
		}
	}
	return n
}

// EntryLookupCache is a short-lived, pass-scoped, concurrency-safe hot+cold
// entry lookup backed by a ColdEntryBatchLookup offset index and bounded LRU
// decoded-entry / negative caches. Always call Close when the pass finishes to
// release open file handles and transient index memory.
type EntryLookupCache struct {
	st                *State
	batch             *ColdEntryBatchLookup
	ownsBatch         bool
	maxEntries        int
	maxBytes          int
	maxMisses         int
	stripInlineQuotes bool
	summaryTrim       bool

	mu       sync.Mutex
	closed   atomic.Bool
	curBytes int
	hits     map[string]*entryLookupLRUNode
	hitHead  *entryLookupLRUNode
	hitTail  *entryLookupLRUNode
	misses   map[string]*entryLookupMissNode
	missHead *entryLookupMissNode
	missTail *entryLookupMissNode
}

// NewEntryLookupCache creates a pass-scoped hot+cold lookup cache owning its
// own ColdEntryBatchLookup. Call Close when the pass ends.
func NewEntryLookupCache(st *State) *EntryLookupCache {
	return NewEntryLookupCacheWithCap(st, defaultEntryLookupCacheCap)
}

// NewEntryLookupCacheWithCap creates a pass-scoped hot+cold lookup cache with
// the given LRU hit capacity (defaulting to defaultEntryLookupCacheCap when
// maxEntries <= 0). Call Close when the pass ends.
func NewEntryLookupCacheWithCap(st *State, maxEntries int) *EntryLookupCache {
	if st == nil {
		return nil
	}
	if maxEntries <= 0 {
		maxEntries = defaultEntryLookupCacheCap
	}
	return &EntryLookupCache{
		st:         st,
		batch:      st.NewColdEntryBatchLookup(),
		ownsBatch:  true,
		maxEntries: maxEntries,
		maxMisses:  defaultEntryLookupMissCap,
	}
}

func newScopedEntryLookupCache(st *State) *EntryLookupCache {
	c := NewEntryLookupCache(st)
	if c != nil {
		c.stripInlineQuotes = true
	}
	return c
}

// newSummaryEntryLookupCache creates a pass-scoped hot+cold lookup cache with
// targeted field trimming and strict entry + byte budgets for MemberSummary
// rebuild passes.
func newSummaryEntryLookupCache(st *State) *EntryLookupCache {
	return newSummaryEntryLookupCacheWithBudget(st, summaryEntryLookupCacheMaxEntries, summaryEntryLookupCacheMaxBytes)
}

func newSummaryEntryLookupCacheWithBudget(st *State, maxEntries, maxBytes int) *EntryLookupCache {
	if maxEntries <= 0 {
		maxEntries = summaryEntryLookupCacheMaxEntries
	}
	if maxBytes <= 0 {
		maxBytes = summaryEntryLookupCacheMaxBytes
	}
	c := NewEntryLookupCacheWithCap(st, maxEntries)
	if c != nil {
		c.maxBytes = maxBytes
		c.summaryTrim = true
	}
	return c
}

// Bytes returns the estimated heap bytes currently retained by cached hit entries.
func (c *EntryLookupCache) Bytes() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	b := c.curBytes
	c.mu.Unlock()
	return b
}

// Len returns the number of decoded cold entries currently cached.
func (c *EntryLookupCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	n := len(c.hits)
	c.mu.Unlock()
	return n
}

type scopedLookupLease struct {
	cache *EntryLookupCache
	refs  int
}

var (
	scopedLookupLeasesMu sync.Mutex
	scopedLookupLeases   = map[*State]*scopedLookupLease{}
)

// AcquireScopedEntryLookupCache borrows a reference-counted, pass-scoped
// EntryLookupCache shared across concurrent readers of the same immutable
// State snapshot. The underlying cold offset index is built at most once while
// any lease is active; when the last borrower calls release, the cache is
// closed immediately so open file handles and transient index memory are freed
// with zero steady-state heap retention.
func AcquireScopedEntryLookupCache(st *State) (*EntryLookupCache, func()) {
	if st == nil {
		return nil, func() {}
	}
	scopedLookupLeasesMu.Lock()
	lease, ok := scopedLookupLeases[st]
	if !ok {
		lease = &scopedLookupLease{cache: newScopedEntryLookupCache(st)}
		scopedLookupLeases[st] = lease
	}
	lease.refs++
	cache := lease.cache
	scopedLookupLeasesMu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			var toClose *EntryLookupCache
			scopedLookupLeasesMu.Lock()
			if cur, exists := scopedLookupLeases[st]; exists && cur == lease {
				cur.refs--
				if cur.refs <= 0 {
					delete(scopedLookupLeases, st)
					toClose = cur.cache
				}
			}
			scopedLookupLeasesMu.Unlock()
			if toClose != nil {
				toClose.Close()
			}
		})
	}
	return cache, release
}

// ScopedEntryLookupLeaseRefs reports the current active lease count for st
// (0 when no pass holds a scoped lookup cache for st).
func ScopedEntryLookupLeaseRefs(st *State) int {
	if st == nil {
		return 0
	}
	scopedLookupLeasesMu.Lock()
	defer scopedLookupLeasesMu.Unlock()
	if lease := scopedLookupLeases[st]; lease != nil {
		return lease.refs
	}
	return 0
}

// EntryLookupWithBatch returns a hot+cold lookup function backed by batch
// (which remains owned by the caller) with bounded per-pass decoded-entry and
// negative LRU caches.
func EntryLookupWithBatch(st *State, batch *ColdEntryBatchLookup) func(string) *entry.Entry {
	if st == nil {
		return nil
	}
	c := &EntryLookupCache{
		st:         st,
		batch:      batch,
		ownsBatch:  false,
		maxEntries: defaultEntryLookupCacheCap,
		maxMisses:  defaultEntryLookupMissCap,
	}
	return c.Lookup
}

// Func returns c.Lookup as a lookup callback, or nil when c is nil.
func (c *EntryLookupCache) Func() func(string) *entry.Entry {
	if c == nil {
		return nil
	}
	return c.Lookup
}

func (c *EntryLookupCache) pushHitFrontLocked(n *entryLookupLRUNode) {
	n.prev = nil
	n.next = c.hitHead
	if c.hitHead != nil {
		c.hitHead.prev = n
	} else {
		c.hitTail = n
	}
	c.hitHead = n
}

func (c *EntryLookupCache) removeHitLocked(n *entryLookupLRUNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		c.hitHead = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		c.hitTail = n.prev
	}
	n.prev = nil
	n.next = nil
}

func (c *EntryLookupCache) moveHitToFrontLocked(n *entryLookupLRUNode) {
	if c.hitHead == n {
		return
	}
	c.removeHitLocked(n)
	c.pushHitFrontLocked(n)
}

func (c *EntryLookupCache) putHitLocked(id string, e *entry.Entry) {
	if c.maxEntries <= 0 {
		return
	}
	entryBytes := 0
	if c.maxBytes > 0 {
		entryBytes = estimateEntryCacheBytes(e)
		if entryBytes > c.maxBytes {
			if old, ok := c.hits[id]; ok {
				c.removeHitLocked(old)
				delete(c.hits, id)
				c.curBytes -= old.bytes
			}
			return
		}
	}
	if c.hits == nil {
		c.hits = make(map[string]*entryLookupLRUNode, min(c.maxEntries, 128))
	}
	if node, ok := c.hits[id]; ok {
		c.curBytes -= node.bytes
		node.val = e
		node.bytes = entryBytes
		c.curBytes += entryBytes
		c.moveHitToFrontLocked(node)
	} else {
		node := &entryLookupLRUNode{key: id, val: e, bytes: entryBytes}
		c.hits[id] = node
		c.curBytes += entryBytes
		c.pushHitFrontLocked(node)
	}
	for (len(c.hits) > c.maxEntries || (c.maxBytes > 0 && c.curBytes > c.maxBytes)) && c.hitTail != nil {
		old := c.hitTail
		c.removeHitLocked(old)
		delete(c.hits, old.key)
		c.curBytes -= old.bytes
	}
}

func (c *EntryLookupCache) pushMissFrontLocked(n *entryLookupMissNode) {
	n.prev = nil
	n.next = c.missHead
	if c.missHead != nil {
		c.missHead.prev = n
	} else {
		c.missTail = n
	}
	c.missHead = n
}

func (c *EntryLookupCache) removeMissLocked(n *entryLookupMissNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		c.missHead = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		c.missTail = n.prev
	}
	n.prev = nil
	n.next = nil
}

func (c *EntryLookupCache) moveMissToFrontLocked(n *entryLookupMissNode) {
	if c.missHead == n {
		return
	}
	c.removeMissLocked(n)
	c.pushMissFrontLocked(n)
}

func (c *EntryLookupCache) putMissLocked(id string) {
	if c.maxMisses <= 0 {
		return
	}
	if c.misses == nil {
		c.misses = make(map[string]*entryLookupMissNode, min(c.maxMisses, 128))
	}
	if node, ok := c.misses[id]; ok {
		c.moveMissToFrontLocked(node)
		return
	}
	node := &entryLookupMissNode{key: id}
	c.misses[id] = node
	c.pushMissFrontLocked(node)
	for len(c.misses) > c.maxMisses && c.missTail != nil {
		old := c.missTail
		c.removeMissLocked(old)
		delete(c.misses, old.key)
	}
}

// Lookup resolves id hot-first from st.Entries, then from c's bounded cold
// hit/miss LRU caches, falling back to the pass's O(1) ColdEntryBatchLookup.
func (c *EntryLookupCache) Lookup(id string) *entry.Entry {
	if c == nil || c.st == nil || c.closed.Load() {
		return nil
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if e := c.st.Entries[id]; e != nil {
		return e
	}
	if IsSyntheticCarrierID(id) {
		return nil
	}
	c.mu.Lock()
	if c.closed.Load() {
		c.mu.Unlock()
		return nil
	}
	if node, ok := c.hits[id]; ok {
		c.moveHitToFrontLocked(node)
		val := node.val
		c.mu.Unlock()
		return val
	}
	if node, missed := c.misses[id]; missed {
		c.moveMissToFrontLocked(node)
		c.mu.Unlock()
		return nil
	}
	batch := c.batch
	stripQuotes := c.stripInlineQuotes
	c.mu.Unlock()

	var e *entry.Entry
	if batch != nil {
		e = batch.Lookup(id)
	} else if c.st.HasColdStore() {
		e = c.st.ColdEntryByID(id)
	}
	if e != nil {
		if c.summaryTrim {
			e = trimColdEntryForSummaryCache(c.st, e)
		} else {
			e = trimColdEntryForLookupCache(e, stripQuotes)
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed.Load() {
		return nil
	}
	if e != nil {
		c.putHitLocked(id, e)
		return e
	}
	c.putMissLocked(id)
	return nil
}

// Close releases all cached references and closes the underlying
// ColdEntryBatchLookup when owned by c. Subsequent Lookup calls return nil.
func (c *EntryLookupCache) Close() {
	if c == nil {
		return
	}
	c.closed.Store(true)
	c.mu.Lock()
	c.curBytes = 0
	c.hits = nil
	c.hitHead = nil
	c.hitTail = nil
	c.misses = nil
	c.missHead = nil
	c.missTail = nil
	batch := c.batch
	owns := c.ownsBatch
	c.batch = nil
	c.mu.Unlock()
	if owns && batch != nil {
		batch.Close()
	}
}

// ApplicabilityCorrectionsFile is the applicability correction log inside the
// state directory.
const ApplicabilityCorrectionsFile = "applicability-corrections.jsonl"

// ApplicabilityCorrectionsPreImportBackupFile is the automatic pre-import
// backup created before appending the first origin="import" line when the live
// log currently contains zero origin="import" lines.
const ApplicabilityCorrectionsPreImportBackupFile = "applicability-corrections.pre-import.bak.jsonl"

const (
	applicabilityPreImportBackupRotatedPrefix = "applicability-corrections.pre-import.bak."
	applicabilityPreImportBackupRotatedSuffix = ".jsonl"
	maxApplicabilityPreImportBackups          = 3
	maxLiveFileLockRetries                    = 8
)

var applicabilityRotatedBackupRE = regexp.MustCompile(`^applicability-corrections\.pre-import\.bak\.(\d{8}T\d{6}Z)(?:-(\d{3}))?\.jsonl$`)

// ApplicabilityPairsFile is the side-by-side pair record inside the state
// directory.
const ApplicabilityPairsFile = "applicability-pairs.jsonl"

// ApplicabilityCorrectionsPath returns the applicability correction log path.
func ApplicabilityCorrectionsPath(dir string) string {
	return filepath.Join(dir, ApplicabilityCorrectionsFile)
}

// ApplicabilityPairsPath returns the pair record path.
func ApplicabilityPairsPath(dir string) string {
	return filepath.Join(dir, ApplicabilityPairsFile)
}

// AppendApplicabilityCorrections validates every event first (nothing is
// written when any event is invalid), drops events whose id is already in the
// batch or in the file, and appends the rest under one lock. A reading revoke
// of a user line (in the file or earlier in the batch) refuses the whole
// batch. The file is created 0600 and an existing file is tightened to 0600.
// It returns the ids written and the ids skipped as already present, in input
// order.
func AppendApplicabilityCorrections(dir string, evs []settle.ApplicabilityLogEvent) (written, skipped []string, err error) {
	written, skipped = []string{}, []string{}
	if len(evs) == 0 {
		return written, skipped, nil
	}
	for i, ev := range evs {
		if reason := settle.ValidateApplicabilityLogAppend(ev); reason != "" {
			return written, skipped, fmt.Errorf("store: applicability correction %d invalid: %s", i, reason)
		}
	}
	batch := make([]jsonlLine, len(evs))
	for i, ev := range evs {
		var buf bytes.Buffer
		if err := settle.EncodeApplicabilityLogEvent(&buf, ev); err != nil {
			return written, skipped, err
		}
		batch[i] = jsonlLine{id: ev.ID, by: ev.By, line: buf.Bytes()}
		if ev.Type == settle.ApplicabilityRevoke {
			batch[i].revokes = ev.Revokes
		}
	}
	return appendJSONLDedup(dir, ApplicabilityCorrectionsFile, batch, applicabilityCorrectionIndex)
}

// AppendApplicabilityCorrectionsWithPreImportBackup behaves identically to
// AppendApplicabilityCorrections, except that when at least one newly written
// event carries origin="import" and the live log currently contains zero
// origin="import" lines, it creates (or rotates and prunes to at most three)
// applicability-corrections.pre-import.bak.jsonl under the exact same file
// lock immediately before appending.
func AppendApplicabilityCorrectionsWithPreImportBackup(dir string, evs []settle.ApplicabilityLogEvent, now time.Time) (written, skipped []string, backup ApplicabilityBackupResult, err error) {
	written, skipped = []string{}, []string{}
	if len(evs) == 0 {
		return written, skipped, backup, nil
	}
	hasImport := false
	for i, ev := range evs {
		if reason := settle.ValidateApplicabilityLogAppend(ev); reason != "" {
			return written, skipped, backup, fmt.Errorf("store: applicability correction %d invalid: %s", i, reason)
		}
		if strings.EqualFold(strings.TrimSpace(ev.Origin), settle.OriginImport) {
			hasImport = true
		}
	}
	batch := make([]jsonlLine, len(evs))
	for i, ev := range evs {
		var buf bytes.Buffer
		if err := settle.EncodeApplicabilityLogEvent(&buf, ev); err != nil {
			return written, skipped, backup, err
		}
		batch[i] = jsonlLine{
			id:     ev.ID,
			by:     ev.By,
			origin: ev.Origin,
			line:   buf.Bytes(),
		}
		if ev.Type == settle.ApplicabilityRevoke {
			batch[i].revokes = ev.Revokes
		}
	}
	var hook func(abs string, f *os.File, writing []jsonlLine) error
	if hasImport {
		hook = func(abs string, f *os.File, writing []jsonlLine) error {
			needBackup := false
			for _, ln := range writing {
				if strings.EqualFold(strings.TrimSpace(ln.origin), settle.OriginImport) {
					needBackup = true
					break
				}
			}
			if !needBackup {
				return nil
			}
			res, berr := backupOpenLogLocked(abs, f, now)
			if berr != nil {
				return berr
			}
			backup = res
			return nil
		}
	}
	written, skipped, err = appendJSONLDedupWithHook(dir, ApplicabilityCorrectionsFile, batch, applicabilityCorrectionIndex, hook)
	return written, skipped, backup, err
}

// LoadApplicabilityCorrections reads the log in append order. A missing file
// returns empty slices without error; unreadable lines are skipped and
// reported.
func LoadApplicabilityCorrections(dir string) ([]settle.ApplicabilityLogEvent, []settle.ApplicabilityLogIssue, error) {
	f, err := os.Open(ApplicabilityCorrectionsPath(dir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []settle.ApplicabilityLogEvent{}, []settle.ApplicabilityLogIssue{}, nil
		}
		return nil, nil, fmt.Errorf("store: open %s: %w", ApplicabilityCorrectionsFile, err)
	}
	defer f.Close()
	events, issues := settle.DecodeApplicabilityLog(f)
	return events, issues, nil
}

// LoadApplicabilityCorrectionsStrict reads the correction log fail-closed: a
// missing file or a clean complete read to EOF returns (events, nil, true, nil);
// any open/read error or any malformed, truncated, or stopped line returns
// (nil, issues, false, err) and never exposes a partial prefix of the log.
func LoadApplicabilityCorrectionsStrict(dir string) ([]settle.ApplicabilityLogEvent, []settle.ApplicabilityLogIssue, bool, error) {
	events, issues, err := LoadApplicabilityCorrections(dir)
	if err != nil {
		return nil, []settle.ApplicabilityLogIssue{{Line: 0, Reason: err.Error(), Stopped: true}}, false, err
	}
	if len(issues) > 0 {
		return nil, issues, false, nil
	}
	return events, nil, true, nil
}

// FormatApplicabilityLogIssues returns content-free issue counts and a short first
// reason suitable for status lines and reports (never carrying entry text).
func FormatApplicabilityLogIssues(issues []settle.ApplicabilityLogIssue, err error) (count int, stopped bool, reason string) {
	count = len(issues)
	for _, is := range issues {
		if is.Stopped {
			stopped = true
		}
		if reason == "" {
			if is.Line > 0 {
				reason = fmt.Sprintf("line %d: %s", is.Line, strings.TrimSpace(is.Reason))
			} else {
				reason = strings.TrimSpace(is.Reason)
			}
		}
	}
	if err != nil {
		stopped = true
		if count == 0 {
			count = 1
		}
		if reason == "" {
			reason = err.Error()
		}
	}
	return count, stopped, reason
}

// applicabilityCorrectionIndex maps every readable line's id to its grade. A
// read that stopped early is an error: the ids after it are unknown, so
// neither deduplication nor the grade check could be trusted.
func applicabilityCorrectionIndex(r io.Reader) (map[string]settle.ApplicabilityLogBy, error) {
	events, issues := settle.DecodeApplicabilityLog(r)
	if err := stoppedRead(issues); err != nil {
		return nil, err
	}
	idx := make(map[string]settle.ApplicabilityLogBy, len(events))
	for _, ev := range events {
		if _, ok := idx[strings.TrimSpace(ev.ID)]; !ok {
			idx[strings.TrimSpace(ev.ID)] = ev.By
		}
	}
	return idx, nil
}

func stoppedRead(issues []settle.ApplicabilityLogIssue) error {
	for _, is := range issues {
		if is.Stopped {
			return fmt.Errorf("line %d: %s", is.Line, is.Reason)
		}
	}
	return nil
}

// Pair record types.
const (
	ApplicabilityPairType       = "pair"
	ApplicabilityPairRevokeType = "revoke_pair"
	// ApplicabilityPairIDPrefix prefixes every content-derived pair id.
	ApplicabilityPairIDPrefix = "ap-"
)

// ApplicabilityPairEvent is one append-only line of applicability-pairs.jsonl:
// two same-text groups that are shown side by side, or the revoke of such a
// pair. A pair references the two groups only; neither entry nor its evidence
// is touched. A and B are kept in sorted order so the id does not depend on
// input order.
type ApplicabilityPairEvent struct {
	V       int                       `json:"v"`
	ID      string                    `json:"id"`
	At      string                    `json:"at"`
	Type    string                    `json:"type"`
	A       string                    `json:"a,omitempty"`
	B       string                    `json:"b,omitempty"`
	Revokes string                    `json:"revokes,omitempty"`
	By      settle.ApplicabilityLogBy `json:"by"`
	Basis   settle.ApplicabilityBasis `json:"basis"`
	Reason  string                    `json:"reason,omitempty"`
}

// ApplicabilityPairEventID derives the content id from every field except id
// and at.
func ApplicabilityPairEventID(ev ApplicabilityPairEvent) string {
	ev.ID = ""
	ev.At = ""
	if ev.V == 0 {
		ev.V = settle.ApplicabilityLogVersion
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return ApplicabilityPairIDPrefix + hex.EncodeToString(sum[:16])
}

// FinalizeApplicabilityPairEvent trims every string, sorts the pair, fills
// the version and the content id.
func FinalizeApplicabilityPairEvent(ev ApplicabilityPairEvent) ApplicabilityPairEvent {
	if ev.V == 0 {
		ev.V = settle.ApplicabilityLogVersion
	}
	ev.At = strings.TrimSpace(ev.At)
	ev.Type = strings.TrimSpace(ev.Type)
	ev.A, ev.B = strings.TrimSpace(ev.A), strings.TrimSpace(ev.B)
	if ev.B < ev.A {
		ev.A, ev.B = ev.B, ev.A
	}
	ev.Revokes = strings.TrimSpace(ev.Revokes)
	ev.Reason = strings.TrimSpace(ev.Reason)
	ev.Basis.Kind = strings.TrimSpace(ev.Basis.Kind)
	ev.Basis.Source = strings.TrimSpace(ev.Basis.Source)
	ev.Basis.Ref = strings.TrimSpace(ev.Basis.Ref)
	ev.Basis.Day = strings.TrimSpace(ev.Basis.Day)
	ev.ID = ApplicabilityPairEventID(ev)
	return ev
}

// ValidateApplicabilityPairEvent checks the line format of a pair line. It
// returns a reason, or "" when valid.
func ValidateApplicabilityPairEvent(ev ApplicabilityPairEvent) string {
	switch {
	case ev.V == 0:
		return "missing required field: v"
	case ev.V < 0 || ev.V > settle.ApplicabilityLogVersion:
		return fmt.Sprintf("unsupported version %d", ev.V)
	}
	if ev.ID != strings.TrimSpace(ev.ID) || !strings.HasPrefix(ev.ID, ApplicabilityPairIDPrefix) || len(ev.ID) == len(ApplicabilityPairIDPrefix) {
		return fmt.Sprintf("id must be %q followed by a key", ApplicabilityPairIDPrefix)
	}
	if strings.TrimSpace(ev.At) == "" {
		return "missing required field: at"
	}
	if ev.By != settle.ApplicabilityByUser && ev.By != settle.ApplicabilityByReading {
		return fmt.Sprintf("unknown or unwritable by %q", ev.By)
	}
	if reason := settle.ValidateApplicabilityBasis(ev.By, ev.Basis); reason != "" {
		return reason
	}
	if n := utf8.RuneCountInString(ev.Reason); n > settle.MaxApplicabilityReasonRunes {
		return fmt.Sprintf("reason exceeds %d runes (got %d)", settle.MaxApplicabilityReasonRunes, n)
	}
	switch ev.Type {
	case ApplicabilityPairType:
		if ev.A == "" || ev.B == "" {
			return "a pair names two groups"
		}
		if ev.A == ev.B {
			return "a pair names two different groups"
		}
		if ev.B < ev.A {
			return "a pair keeps its groups in sorted order"
		}
		if ev.Revokes != "" {
			return "only revoke_pair carries revokes"
		}
	case ApplicabilityPairRevokeType:
		if strings.TrimSpace(ev.Revokes) == "" {
			return "revoke_pair requires revokes"
		}
		if ev.A != "" || ev.B != "" {
			return "revoke_pair names no groups"
		}
	default:
		return fmt.Sprintf("unknown type %q", ev.Type)
	}
	return ""
}

// DecodeApplicabilityPairs parses applicability-pairs.jsonl tolerantly: valid
// lines in file order plus one issue per unreadable line.
func DecodeApplicabilityPairs(r io.Reader) ([]ApplicabilityPairEvent, []settle.ApplicabilityLogIssue) {
	events := make([]ApplicabilityPairEvent, 0)
	issues := make([]settle.ApplicabilityLogIssue, 0)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), settle.MaxApplicabilityLogLineBytes)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var ev ApplicabilityPairEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			issues = append(issues, settle.ApplicabilityLogIssue{Line: lineNo, Reason: "invalid JSON: " + err.Error()})
			continue
		}
		if reason := ValidateApplicabilityPairEvent(ev); reason != "" {
			issues = append(issues, settle.ApplicabilityLogIssue{Line: lineNo, Reason: reason})
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		issues = append(issues, settle.ApplicabilityLogIssue{Line: lineNo + 1, Reason: "scanner error: " + err.Error(), Stopped: true})
	}
	return events, issues
}

// AppendApplicabilityPairs validates every pair line first, then appends the
// ones whose id is not yet present, like AppendApplicabilityCorrections; a
// reading revoke_pair of a user line refuses the whole batch.
func AppendApplicabilityPairs(dir string, evs []ApplicabilityPairEvent) (written, skipped []string, err error) {
	written, skipped = []string{}, []string{}
	if len(evs) == 0 {
		return written, skipped, nil
	}
	batch := make([]jsonlLine, len(evs))
	for i, ev := range evs {
		if reason := ValidateApplicabilityPairEvent(ev); reason != "" {
			return written, skipped, fmt.Errorf("store: applicability pair %d invalid: %s", i, reason)
		}
		if FinalizeApplicabilityPairEvent(ev) != ev {
			return written, skipped, fmt.Errorf("store: applicability pair %d is not in canonical form or its id does not match its content", i)
		}
		b, err := json.Marshal(ev)
		if err != nil {
			return written, skipped, fmt.Errorf("store: encode applicability pair %d: %w", i, err)
		}
		line := append(b, '\n')
		if len(line) > settle.MaxApplicabilityLogLineBytes {
			return written, skipped, fmt.Errorf("store: applicability pair %d line exceeds %d bytes (got %d)", i, settle.MaxApplicabilityLogLineBytes, len(line))
		}
		batch[i] = jsonlLine{id: ev.ID, by: ev.By, line: line}
		if ev.Type == ApplicabilityPairRevokeType {
			batch[i].revokes = ev.Revokes
		}
	}
	return appendJSONLDedup(dir, ApplicabilityPairsFile, batch, applicabilityPairIndex)
}

// LoadApplicabilityPairs reads the pair record in append order. A missing file
// returns empty slices without error.
func LoadApplicabilityPairs(dir string) ([]ApplicabilityPairEvent, []settle.ApplicabilityLogIssue, error) {
	f, err := os.Open(ApplicabilityPairsPath(dir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []ApplicabilityPairEvent{}, []settle.ApplicabilityLogIssue{}, nil
		}
		return nil, nil, fmt.Errorf("store: open %s: %w", ApplicabilityPairsFile, err)
	}
	defer f.Close()
	events, issues := DecodeApplicabilityPairs(f)
	return events, issues, nil
}

// ActiveApplicabilityPairs folds the pair record in file order: pair lines
// minus the ones an effective revoke_pair after them names, deduplicated by
// id, in first-appearance order. Revokes resolve from the end like the
// correction replay, so a revoke of a revoke brings its pair back. A reading
// revoke of a user line has no effect.
func ActiveApplicabilityPairs(evs []ApplicabilityPairEvent) []ApplicabilityPairEvent {
	indices := make(map[string][]int, len(evs))
	byOf := make(map[string]settle.ApplicabilityLogBy, len(evs))
	for i, ev := range evs {
		id := strings.TrimSpace(ev.ID)
		if id == "" {
			continue
		}
		indices[id] = append(indices[id], i)
		if _, ok := byOf[id]; !ok {
			byOf[id] = ev.By
		}
	}
	revoked := map[int]bool{}
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if ev.Type != ApplicabilityPairRevokeType || revoked[i] {
			continue
		}
		target := strings.TrimSpace(ev.Revokes)
		if ev.By == settle.ApplicabilityByReading && byOf[target] == settle.ApplicabilityByUser {
			continue
		}
		for _, ti := range indices[target] {
			if ti < i {
				revoked[ti] = true
			}
		}
	}
	seen := map[string]bool{}
	out := make([]ApplicabilityPairEvent, 0)
	for i, ev := range evs {
		id := strings.TrimSpace(ev.ID)
		if ev.Type != ApplicabilityPairType || revoked[i] || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, ev)
	}
	return out
}

func applicabilityPairIndex(r io.Reader) (map[string]settle.ApplicabilityLogBy, error) {
	events, issues := DecodeApplicabilityPairs(r)
	if err := stoppedRead(issues); err != nil {
		return nil, err
	}
	idx := make(map[string]settle.ApplicabilityLogBy, len(events))
	for _, ev := range events {
		if _, ok := idx[strings.TrimSpace(ev.ID)]; !ok {
			idx[strings.TrimSpace(ev.ID)] = ev.By
		}
	}
	return idx, nil
}

// jsonlLine is one encoded line of a batch with what the append checks need:
// its id, its grade, and the id it revokes ("" when it is not a revoke).
type jsonlLine struct {
	id      string
	by      settle.ApplicabilityLogBy
	revokes string
	origin  string
	line    []byte
}

// applicabilityAppendWrite writes the batch to the open file; tests replace it
// to simulate a failing write.
var applicabilityAppendWrite = func(f *os.File, b []byte) (int, error) { return f.Write(b) }

// applicabilityFlock wraps syscall.Flock on the production locking path so
// concurrent rename-vs-append tests can deterministically synchronize right
// after open and before lock acquisition without sleeps. Production always
// uses syscall.Flock.
var applicabilityFlock = func(fd int, how int) error { return syscall.Flock(fd, how) }

// openAndLockLiveFile opens path with flags (0600), acquires an exclusive
// advisory flock on the open descriptor, and verifies via os.SameFile that
// path still resolves to the locked inode. If a concurrent atomic rename
// replaced the file while waiting for the lock, the stale descriptor is
// unlocked/closed and open+lock retries up to maxLiveFileLockRetries times.
func openAndLockLiveFile(path string, flags int) (*os.File, os.FileInfo, error) {
	for attempt := 0; attempt < maxLiveFileLockRetries; attempt++ {
		f, err := os.OpenFile(path, flags, 0o600)
		if err != nil {
			return nil, nil, err
		}
		if err := applicabilityFlock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			_ = f.Close()
			return nil, nil, err
		}
		fdInfo, fErr := f.Stat()
		pathInfo, pErr := os.Stat(path)
		if fErr == nil && pErr == nil && os.SameFile(fdInfo, pathInfo) {
			return f, fdInfo, nil
		}
		_ = applicabilityFlock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		if fErr != nil {
			return nil, nil, fErr
		}
	}
	return nil, nil, fmt.Errorf("store: %s replaced concurrently more than %d times while acquiring lock", filepath.Base(path), maxLiveFileLockRetries)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// writeFileAtomic0600 writes data to a 0600 temporary file inside dir, fsyncs
// the temporary file, atomically renames it to targetPath, and fsyncs dir. Any
// temporary file is removed on error.
func writeFileAtomic0600(dir, targetPath string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".applicability-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if len(data) > 0 {
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			cleanup()
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		cleanup()
		return err
	}
	return syncDir(dir)
}

// ApplicabilityBackupResult reports whether an automatic pre-import backup
// created a new pre-import backup and rotated or pruned older backup files.
type ApplicabilityBackupResult struct {
	Created       bool     `json:"created"`
	Path          string   `json:"path,omitempty"`
	RotatedTo     string   `json:"rotated_to,omitempty"`
	PrunedBackups []string `json:"pruned_backups,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
}

func backupOpenLogLocked(abs string, f *os.File, now time.Time) (ApplicabilityBackupResult, error) {
	var res ApplicabilityBackupResult
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return res, fmt.Errorf("store: rewind %s: %w", ApplicabilityCorrectionsFile, err)
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return res, fmt.Errorf("store: read %s for backup: %w", ApplicabilityCorrectionsFile, err)
	}
	evs, _ := settle.DecodeApplicabilityLog(bytes.NewReader(raw))
	// A malformed existing line must not make -apply fail after a dry run that
	// only reports log_issues. The backup is a byte-for-byte snapshot, so it is
	// still useful for recovery; valid decoded events only decide whether an
	// origin="import" line is already present.
	for _, ev := range evs {
		if strings.EqualFold(strings.TrimSpace(ev.Origin), settle.OriginImport) {
			return res, nil
		}
	}

	bakPath := filepath.Join(abs, ApplicabilityCorrectionsPreImportBackupFile)
	if _, statErr := os.Stat(bakPath); statErr == nil {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		rotatedPath, rErr := uniqueRotatedBackupPath(abs, now.UTC())
		if rErr != nil {
			return res, fmt.Errorf("store: choose rotated backup path: %w", rErr)
		}
		if err := os.Rename(bakPath, rotatedPath); err != nil {
			return res, fmt.Errorf("store: rotate existing pre-import backup: %w", err)
		}
		if err := syncDir(abs); err != nil {
			return res, fmt.Errorf("store: sync dir after backup rotation: %w", err)
		}
		res.RotatedTo = rotatedPath
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return res, fmt.Errorf("store: stat pre-import backup: %w", statErr)
	}

	if err := writeFileAtomic0600(abs, bakPath, raw); err != nil {
		return res, fmt.Errorf("store: write pre-import backup: %w", err)
	}
	res.Created = true
	res.Path = bakPath
	pruned, err := pruneRotatedPreImportBackups(abs, maxApplicabilityPreImportBackups-1)
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("pre-import backup was written but pruning older backups failed: %v", err))
		return res, nil
	}
	res.PrunedBackups = pruned
	return res, nil
}

func uniqueRotatedBackupPath(abs string, ts time.Time) (string, error) {
	stamp := ts.Format("20060102T150405Z")
	base := applicabilityPreImportBackupRotatedPrefix + stamp + applicabilityPreImportBackupRotatedSuffix
	cand := filepath.Join(abs, base)
	if _, err := os.Stat(cand); errors.Is(err, os.ErrNotExist) {
		return cand, nil
	} else if err != nil {
		return "", err
	}
	for i := 1; i <= 999; i++ {
		name := fmt.Sprintf("%s%s-%03d%s", applicabilityPreImportBackupRotatedPrefix, stamp, i, applicabilityPreImportBackupRotatedSuffix)
		cand = filepath.Join(abs, name)
		if _, err := os.Stat(cand); errors.Is(err, os.ErrNotExist) {
			return cand, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errors.New("exhausted unique rotated backup filenames for timestamp " + stamp)
}

func pruneRotatedPreImportBackups(abs string, keepRotated int) ([]string, error) {
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	type rotatedBackup struct {
		name string
		when time.Time
		seq  int
	}
	var rotated []rotatedBackup
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if name == ApplicabilityCorrectionsPreImportBackupFile {
			continue
		}
		m := applicabilityRotatedBackupRE.FindStringSubmatch(name)
		if m == nil {
			// Manually named backups are outside the automatic rotation quota.
			continue
		}
		when, err := time.Parse("20060102T150405Z", m[1])
		if err != nil {
			continue
		}
		seq := 0
		if m[2] != "" {
			_, _ = fmt.Sscanf(m[2], "%d", &seq)
		}
		rotated = append(rotated, rotatedBackup{name: name, when: when, seq: seq})
	}
	sort.Slice(rotated, func(i, j int) bool {
		if !rotated[i].when.Equal(rotated[j].when) {
			return rotated[i].when.Before(rotated[j].when)
		}
		if rotated[i].seq != rotated[j].seq {
			return rotated[i].seq < rotated[j].seq
		}
		return rotated[i].name < rotated[j].name
	})
	if len(rotated) <= keepRotated {
		return nil, nil
	}
	dropCount := len(rotated) - keepRotated
	var pruned []string
	for _, item := range rotated[:dropCount] {
		full := filepath.Join(abs, item.name)
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return pruned, err
		}
		pruned = append(pruned, full)
	}
	if len(pruned) > 0 {
		if err := syncDir(abs); err != nil {
			return pruned, err
		}
	}
	return pruned, nil
}

// ApplicabilityStripUserWarning warns operators that stripping imported lines
// also removes any user-grade whole-system exclusions written with origin="import".
const ApplicabilityStripUserWarning = "stripping imported lines also removes user-grade whole-system exclusions listed in stripped_user_by_group; older versions will no longer enforce those exclusions"

// ApplicabilityStripReport summarizes a preview or applied strip of
// origin="import" events (and transitive revokes pointing at them) from
// applicability-corrections.jsonl.
type ApplicabilityStripReport struct {
	Command             string         `json:"command"`
	Mode                string         `json:"mode"`
	LogPath             string         `json:"log_path"`
	TotalLines          int            `json:"total_lines"`
	KeptLines           int            `json:"kept_lines"`
	StrippedTotal       int            `json:"stripped_total"`
	StrippedImported    int            `json:"stripped_imported"`
	StrippedRevokes     int            `json:"stripped_revokes"`
	StrippedUserTotal   int            `json:"stripped_user_total"`
	StrippedUserByGroup map[string]int `json:"stripped_user_by_group,omitempty"`
	StrippedIDs         []string       `json:"stripped_ids,omitempty"`
	Warning             string         `json:"warning,omitempty"`
	Written             bool           `json:"written,omitempty"`
}

// StripImportedApplicabilityCorrections previews (apply=false) or atomically
// rewrites (apply=true) applicability-corrections.jsonl to remove all lines
// carrying origin="import" together with any revoke_applicability lines that
// transitively reference a stripped event ID. Kept lines retain their exact
// original raw JSON bytes and content-derived IDs. Any unreadable or truncated
// log line fails closed without touching disk.
func StripImportedApplicabilityCorrections(dir string, apply bool) (*ApplicabilityStripReport, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("store: state directory is empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("store: resolve state dir %q: %w", dir, err)
	}
	path := filepath.Join(abs, ApplicabilityCorrectionsFile)
	mode := "dry_run"
	if apply {
		mode = "apply"
	}
	rep := &ApplicabilityStripReport{
		Command: "applicability-strip-import",
		Mode:    mode,
		LogPath: path,
	}

	var raw []byte
	if !apply {
		raw, err = os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return rep, nil
			}
			return nil, fmt.Errorf("store: read %s: %w", ApplicabilityCorrectionsFile, err)
		}
	} else {
		mu := correctionsLockFor(path)
		mu.Lock()
		defer mu.Unlock()
		f, _, lerr := openAndLockLiveFile(path, os.O_RDWR)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				return rep, nil
			}
			return nil, fmt.Errorf("store: open/lock %s for strip: %w", ApplicabilityCorrectionsFile, lerr)
		}
		defer func() {
			_ = applicabilityFlock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		}()
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, fmt.Errorf("store: rewind %s: %w", ApplicabilityCorrectionsFile, err)
		}
		raw, err = io.ReadAll(f)
		if err != nil {
			return nil, fmt.Errorf("store: read %s: %w", ApplicabilityCorrectionsFile, err)
		}
	}

	evs, issues := settle.DecodeApplicabilityLog(bytes.NewReader(raw))
	if len(issues) > 0 {
		cnt, stopped, reason := FormatApplicabilityLogIssues(issues, nil)
		return nil, fmt.Errorf("store: %s has %d unreadable line(s) (stopped=%t reason=%s); refusing to strip", ApplicabilityCorrectionsFile, cnt, stopped, reason)
	}
	rawLines, err := scanNonBlankRawLines(raw)
	if err != nil {
		return nil, fmt.Errorf("store: scan %s: %w", ApplicabilityCorrectionsFile, err)
	}
	if len(rawLines) != len(evs) {
		return nil, fmt.Errorf("store: %s raw line count (%d) disagrees with decoded event count (%d); refusing to strip", ApplicabilityCorrectionsFile, len(rawLines), len(evs))
	}

	stripIdx := make([]bool, len(evs))
	strippedSet := map[string]bool{}
	for i, ev := range evs {
		if strings.EqualFold(strings.TrimSpace(ev.Origin), settle.OriginImport) {
			stripIdx[i] = true
			if id := strings.TrimSpace(ev.ID); id != "" {
				strippedSet[id] = true
			}
		}
	}
	for {
		changed := false
		for i, ev := range evs {
			if stripIdx[i] || ev.Type != settle.ApplicabilityRevoke {
				continue
			}
			if strippedSet[strings.TrimSpace(ev.Revokes)] {
				stripIdx[i] = true
				if id := strings.TrimSpace(ev.ID); id != "" {
					strippedSet[id] = true
				}
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	rep.TotalLines = len(evs)
	var keptBuf bytes.Buffer
	for i, ev := range evs {
		if !stripIdx[i] {
			rep.KeptLines++
			keptBuf.Write(rawLines[i])
			keptBuf.WriteByte('\n')
			continue
		}
		rep.StrippedTotal++
		if strings.EqualFold(strings.TrimSpace(ev.Origin), settle.OriginImport) {
			rep.StrippedImported++
		} else {
			rep.StrippedRevokes++
		}
		if id := strings.TrimSpace(ev.ID); id != "" {
			rep.StrippedIDs = append(rep.StrippedIDs, id)
		}
		if ev.By == settle.ApplicabilityByUser {
			rep.StrippedUserTotal++
			if rep.StrippedUserByGroup == nil {
				rep.StrippedUserByGroup = map[string]int{}
			}
			rep.StrippedUserByGroup[strings.TrimSpace(ev.Group)]++
		}
	}
	if rep.StrippedUserTotal > 0 {
		rep.Warning = ApplicabilityStripUserWarning
	}
	if !apply || rep.StrippedTotal == 0 {
		return rep, nil
	}

	if err := writeFileAtomic0600(abs, path, keptBuf.Bytes()); err != nil {
		rep.Warning = joinApplicabilityStripWarning(rep.Warning, "strip apply failed; inspect the live log and directory before restoring a backup")
		return rep, fmt.Errorf("store: rewrite %s: %w", ApplicabilityCorrectionsFile, err)
	}
	rep.Written = true
	// A new writer may append to the replacement inode immediately after the
	// rename. Verify only the prefix this rewrite wrote, not the final line
	// count, so a concurrent valid append cannot turn the self-check into a
	// false failure after the command has already replaced the file.
	if keptBuf.Len() > 0 {
		f, err := os.Open(path)
		if err != nil {
			rep.Warning = joinApplicabilityStripWarning(rep.Warning, "strip rewrite was written but post-write verification could not reopen the log; inspect it before restoring a backup")
			return rep, fmt.Errorf("store: reopen rewritten %s: %w", ApplicabilityCorrectionsFile, err)
		}
		prefix := make([]byte, keptBuf.Len())
		_, readErr := io.ReadFull(f, prefix)
		_ = f.Close()
		if readErr != nil || !bytes.Equal(prefix, keptBuf.Bytes()) {
			rep.Warning = joinApplicabilityStripWarning(rep.Warning, "strip rewrite was written but its prefix did not verify; inspect the live log before restoring a backup")
			return rep, fmt.Errorf("store: post-strip prefix verification failed for %s (read err=%v)", ApplicabilityCorrectionsFile, readErr)
		}
	}
	return rep, nil
}

func joinApplicabilityStripWarning(existing, extra string) string {
	if strings.TrimSpace(existing) == "" {
		return extra
	}
	return existing + " " + extra
}

func scanNonBlankRawLines(raw []byte) ([][]byte, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), settle.MaxApplicabilityLogLineBytes)
	var out [][]byte
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		out = append(out, bytes.Clone(line))
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// appendJSONLDedup appends the lines whose id is neither earlier in the batch
// nor already in the file. The in-process mutex (keyed by the absolute file
// path) and an advisory flock on the file serialize writers, so concurrent
// appends never lose or interleave lines and the id check sees every earlier
// write. Under the same lock a reading revoke of a user line, in the file or
// earlier in the batch, refuses the whole batch. A file whose last line was
// left without its newline by an interrupted writer gets one before the batch,
// and a failed write is cut back to the size the file had, so a torn line
// never swallows a valid one.
func appendJSONLDedup(dir, name string, batch []jsonlLine, index func(io.Reader) (map[string]settle.ApplicabilityLogBy, error)) (written, skipped []string, err error) {
	return appendJSONLDedupWithHook(dir, name, batch, index, nil)
}

func appendJSONLDedupWithHook(dir, name string, batch []jsonlLine, index func(io.Reader) (map[string]settle.ApplicabilityLogBy, error), beforeWrite func(abs string, f *os.File, writing []jsonlLine) error) (written, skipped []string, err error) {
	written, skipped = []string{}, []string{}
	if strings.TrimSpace(dir) == "" {
		return written, skipped, errors.New("store: state directory is empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return written, skipped, fmt.Errorf("store: resolve state dir %q: %w", dir, err)
	}
	path := filepath.Join(abs, name)
	mu := correctionsLockFor(path)
	mu.Lock()
	defer mu.Unlock()

	if err := os.MkdirAll(abs, 0o700); err != nil {
		return written, skipped, fmt.Errorf("store: create state dir %q: %w", abs, err)
	}
	f, info, err := openAndLockLiveFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND)
	if err != nil {
		return written, skipped, fmt.Errorf("store: open/lock %s for append: %w", name, err)
	}
	defer func() {
		_ = applicabilityFlock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()
	if err := f.Chmod(0o600); err != nil {
		return written, skipped, fmt.Errorf("store: chmod %s: %w", name, err)
	}
	origSize := info.Size()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return written, skipped, fmt.Errorf("store: rewind %s: %w", name, err)
	}
	present, err := index(f)
	if err != nil {
		return written, skipped, fmt.Errorf("store: read %s: %w", name, err)
	}

	known := make(map[string]settle.ApplicabilityLogBy, len(present)+len(batch))
	for id, by := range present {
		known[id] = by
	}
	for i, ln := range batch {
		if ln.revokes != "" && ln.by == settle.ApplicabilityByReading && known[strings.TrimSpace(ln.revokes)] == settle.ApplicabilityByUser {
			return written, skipped, fmt.Errorf("store: %s line %d: a reading cannot revoke a user line; nothing was written", name, i)
		}
		if _, ok := known[ln.id]; !ok {
			known[ln.id] = ln.by
		}
	}

	var out bytes.Buffer
	var writing []jsonlLine
	seen := make(map[string]bool, len(batch))
	for _, ln := range batch {
		if _, ok := present[ln.id]; ok || seen[ln.id] {
			skipped = append(skipped, ln.id)
			continue
		}
		seen[ln.id] = true
		out.Write(ln.line)
		writing = append(writing, ln)
		written = append(written, ln.id)
	}
	if out.Len() == 0 {
		return written, skipped, nil
	}
	if beforeWrite != nil {
		if err := beforeWrite(abs, f, writing); err != nil {
			return []string{}, skipped, err
		}
	}
	payload := out.Bytes()
	if origSize > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, origSize-1); err != nil {
			return []string{}, skipped, fmt.Errorf("store: read the end of %s: %w", name, err)
		}
		if last[0] != '\n' {
			payload = append([]byte{'\n'}, payload...)
		}
	}
	if _, err := applicabilityAppendWrite(f, payload); err != nil {
		if terr := f.Truncate(origSize); terr != nil {
			return []string{}, skipped, fmt.Errorf("store: append %s: %w (cutting back the partial write failed: %v)", name, err, terr)
		}
		return []string{}, skipped, fmt.Errorf("store: append %s: %w", name, err)
	}
	if err := f.Sync(); err != nil {
		return written, skipped, fmt.Errorf("store: sync %s: %w", name, err)
	}
	return written, skipped, nil
}
