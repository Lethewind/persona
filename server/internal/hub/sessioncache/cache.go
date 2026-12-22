// Package sessioncache keeps the hub's bounded, in-memory hot tail of Agent-session items. A read of a session
// whose latest tail was pushed or read is answered from this cache without asking the session's computer again,
// and while that computer is offline or asleep the cached tail is served marked stale and read-only. Assistant
// conversations are not stored here: their durable history is the assistant manager's (internal/assistant/
// durablehistory), backed by Postgres.
//
// Entries are fenced by (machine_id, session_id, history, rev, clear_floor_seq). Any rewrite, clear, delete or
// rewind invalidates the entry at once, and a different rev never matches a fresh read. Deliveries with strict
// reads, user-input indexes, clear-boundary reads, fold ranges or missing history bypass the cache.
//
//persona:layer library
package sessioncache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/timelinewire"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// MaxSessions bounds how many conversations keep a hot tail.
	MaxSessions = 256
	// MaxItemsPerSession bounds one conversation's cached tail.
	MaxItemsPerSession = 2000
	// MaxBytesPerSession bounds one conversation's cached tail.
	MaxBytesPerSession = 4 << 20
	// MaxBytes bounds the whole cache.
	MaxBytes = 32 << 20

	maxAfterItems    = 500
	maxTurns         = 10
	maxTurnsItems    = 2000
	defaultPageLimit = 80
	maxPageLimit     = 500
)

// Key identifies one conversation.
type Key struct {
	machineID string
	sessionID string
}

// NewKey builds a cache key for one conversation.
func NewKey(machineID, sessionID string) Key { return Key{machineID: machineID, sessionID: sessionID} }

// Session is what the hub's session list says of the requested conversation at the time of the read.
type Session struct {
	listed    bool
	assistant bool // Assistant conversations (Assistant && PaneID == "") belong to durable history.
	deleted   bool
	rev       int64
}

// NewSession describes the session list's row for a read or a push.
func NewSession(listed, assistant, deleted bool, rev int64) Session {
	return Session{listed: listed, assistant: assistant, deleted: deleted, rev: rev}
}

// Span is the transcript position a node reports with a page or push.
type Span struct {
	history       string
	fromSeq       *int
	toSeq         *int
	clearFloorSeq *int
}

// NewSpan builds a transcript position span.
func NewSpan(history string, fromSeq, toSeq, clearFloorSeq *int) Span {
	return Span{history: history, fromSeq: fromSeq, toSeq: toSeq, clearFloorSeq: clearFloorSeq}
}

// Page is a session.items response or the answer served from the cache. Its JSON fields match the hub's items
// response, so an older client that does not know stale ignores it.
type Page struct {
	items                                []proto.Item
	tailBranches                         []proto.BranchSummary
	hasMore, moreAfter, more             bool
	strictRead, partial, fallback, stale bool
	nextBeforeSeq                        int
	committedToSeq                       *int
	timelineEntries                      []timelinewire.TimelineEntryMeta
	span                                 Span
}

// Items is the page's items.
func (p Page) Items() []proto.Item { return p.items }

// SetItems replaces the page's items.
func (p *Page) SetItems(items []proto.Item) { p.items = items }

// HasMore reports whether older items exist before the page.
func (p Page) HasMore() bool { return p.hasMore }

// NextBeforeSeq is the exclusive before_seq for an empty bounded turn page, when present.
func (p Page) NextBeforeSeq() int { return p.nextBeforeSeq }

// MoreAfter reports whether after_seq has more items beyond this page.
func (p Page) MoreAfter() bool { return p.moreAfter }

// More reports whether a fold's lines continue after this page.
func (p Page) More() bool { return p.more }

// StrictRead reports whether the node acknowledged a strict source read.
func (p Page) StrictRead() bool { return p.strictRead }

// Partial reports missing coverage or an uncertain end.
func (p Page) Partial() bool { return p.partial }

// Fallback reports a degraded answer that may lag behind live items.
func (p Page) Fallback() bool { return p.fallback }

// Stale reports cached read-only history served while the computer was offline or asleep.
func (p Page) Stale() bool { return p.stale }

// History is the transcript generation token.
func (p Page) History() string { return p.span.history }

// FromSeq is the continuation cursor before this page, when present.
func (p Page) FromSeq() *int { return p.span.fromSeq }

// ToSeq is the last transcript line this page covers, when present.
func (p Page) ToSeq() *int { return p.span.toSeq }

// ClearFloorSeq is the exclusive lower bound after a clear, when present.
func (p Page) ClearFloorSeq() *int { return p.span.clearFloorSeq }

// CommittedToSeq is the durable persisted watermark when a live projection extends past disk, or nil.
func (p Page) CommittedToSeq() *int { return cloneInt(p.committedToSeq) }

// UnmarshalJSON reads the hub/node items wire shape.
func (p *Page) UnmarshalJSON(raw []byte) error {
	var w struct {
		Items           []proto.Item                     `json:"items"`
		TailBranches    []proto.BranchSummary            `json:"tail_branches,omitempty"`
		HasMore         bool                             `json:"has_more"`
		NextBeforeSeq   int                              `json:"next_before_seq,omitempty"`
		MoreAfter       bool                             `json:"more_after,omitempty"`
		More            bool                             `json:"more,omitempty"`
		StrictRead      bool                             `json:"strict_read,omitempty"`
		Partial         bool                             `json:"partial,omitempty"`
		Fallback        bool                             `json:"fallback,omitempty"`
		Stale           bool                             `json:"stale,omitempty"`
		CommittedToSeq  *int                             `json:"committed_to_seq,omitempty"`
		History         string                           `json:"history,omitempty"`
		FromSeq         *int                             `json:"from_seq,omitempty"`
		ToSeq           *int                             `json:"to_seq,omitempty"`
		ClearFloorSeq   *int                             `json:"clear_floor_seq,omitempty"`
		TimelineEntries []timelinewire.TimelineEntryMeta `json:"timeline_entries,omitempty"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return err
	}
	*p = Page{
		items: w.Items, tailBranches: w.TailBranches, hasMore: w.HasMore, moreAfter: w.MoreAfter,
		more: w.More, strictRead: w.StrictRead, partial: w.Partial, fallback: w.Fallback, stale: w.Stale, nextBeforeSeq: w.NextBeforeSeq,
		committedToSeq:  w.CommittedToSeq,
		timelineEntries: w.TimelineEntries,
		span:            Span{history: w.History, fromSeq: w.FromSeq, toSeq: w.ToSeq, clearFloorSeq: w.ClearFloorSeq},
	}
	return nil
}

// MarshalJSON writes the hub/node items wire shape, including the additive stale marker, without HTML escaping.
func (p Page) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(struct {
		Items           []proto.Item                     `json:"items"`
		TailBranches    []proto.BranchSummary            `json:"tail_branches,omitempty"`
		HasMore         bool                             `json:"has_more"`
		NextBeforeSeq   int                              `json:"next_before_seq,omitempty"`
		MoreAfter       bool                             `json:"more_after,omitempty"`
		More            bool                             `json:"more,omitempty"`
		StrictRead      bool                             `json:"strict_read,omitempty"`
		Partial         bool                             `json:"partial,omitempty"`
		Fallback        bool                             `json:"fallback,omitempty"`
		Stale           bool                             `json:"stale,omitempty"`
		CommittedToSeq  *int                             `json:"committed_to_seq,omitempty"`
		History         string                           `json:"history,omitempty"`
		FromSeq         *int                             `json:"from_seq,omitempty"`
		ToSeq           *int                             `json:"to_seq,omitempty"`
		ClearFloorSeq   *int                             `json:"clear_floor_seq,omitempty"`
		TimelineEntries []timelinewire.TimelineEntryMeta `json:"timeline_entries,omitempty"`
	}{
		Items: p.items, TailBranches: p.tailBranches, HasMore: p.hasMore, MoreAfter: p.moreAfter,
		More: p.more, StrictRead: p.strictRead, Partial: p.partial, Fallback: p.fallback, Stale: p.stale, NextBeforeSeq: p.nextBeforeSeq,
		CommittedToSeq: p.committedToSeq, History: p.span.history, FromSeq: p.span.fromSeq, ToSeq: p.span.toSeq,
		ClearFloorSeq: p.span.clearFloorSeq, TimelineEntries: p.timelineEntries,
	}); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Query is the cache-relevant part of a session.items HTTP query.
type Query struct {
	strict             bool
	userInputs         bool
	includeBeforeClear bool
	foldRange          bool
	after              bool
	afterSeq           int
	beforeSeq          int
	turns              int
	limit              int
	foldWork           bool
	foldBackground     bool
	timelineMeta       bool
	foldClasses        string
	lazyImages         bool
}

// QueryFrom parses the cache-relevant session.items query parameters.
func QueryFrom(q url.Values) Query {
	return Query{
		strict:             q.Get("strict") == "1",
		userInputs:         q.Get("user_inputs") == "1",
		includeBeforeClear: q.Get("include_before_clear") == "1",
		foldRange:          q.Has("through_seq") && atoi(q.Get("through_seq")) > 0,
		after:              q.Has("after_seq"),
		afterSeq:           atoi(q.Get("after_seq")),
		beforeSeq:          atoi(q.Get("before_seq")),
		turns:              atoi(q.Get("turns")),
		limit:              atoi(q.Get("limit")),
		foldWork:           q.Get("fold_work") == "1",
		foldBackground:     q.Get("fold_background") == "1",
		timelineMeta:       q.Get(timelinewire.MetaQuery) == "1",
		foldClasses:        q.Get(timelinewire.FoldClassesQuery),
		lazyImages:         q.Get("lazy_images") == "1",
	}
}

// cacheable reports whether the query may be answered from or stored in the hot tail cache. A background fold is a
// turns-only, latest-page projection with its own compressed shape, so it is cached under its own foldBackground
// identity but never mixed with raw or fold_work entries.
func (q Query) cacheable() bool {
	return !q.strict && !q.userInputs && !q.includeBeforeClear && !q.foldRange && !q.timelineMeta && q.foldClasses == ""
}

// Kind names which read q is, the way telemetry sends it as persona.items.read (navigation reads, which never reach the
// cache, are named by their caller).
func (q Query) Kind() string {
	switch {
	case q.strict:
		return "strict"
	case q.userInputs:
		return "user_inputs"
	case q.includeBeforeClear:
		return "before_clear"
	case q.foldRange:
		return "fold_range"
	case q.timelineMeta || q.foldClasses != "":
		return "timeline"
	case q.foldBackground:
		return "fold_background"
	case q.after:
		return "after"
	case q.beforeSeq > 0:
		return "before"
	}
	return "latest"
}

// Answer is how the cache answered a read (Cache.Answer): from the cache (AnswerHit, AnswerStale), or why not. Its
// String is what telemetry sends as persona.items.cache. The zero Answer is none of these and never returned.
type Answer struct{ name string }

var (
	AnswerHit          = Answer{"hit"}           // a fresh page from the cache
	AnswerStale        = Answer{"stale"}         // the computer is offline: the cached tail, marked stale
	AnswerAbsent       = Answer{"absent"}        // nothing cached for the conversation (or it was deleted)
	AnswerRev          = Answer{"rev"}           // cached at another transcript size (rev) than the list's now
	AnswerImages       = Answer{"images"}        // cached without its images, and this read wants them
	AnswerRange        = Answer{"range"}         // the cached span does not cover what this read asks
	AnswerAssistant    = Answer{"assistant"}     // an assistant conversation, which the cache never holds
	AnswerNotCacheable = Answer{"not_cacheable"} // a strict, user-input, before-clear or fold-range read
)

// String is the answer's name.
func (a Answer) String() string { return a.name }

// Served says whether the cache answered the read.
func (a Answer) Served() bool { return a == AnswerHit || a == AnswerStale }

// backgroundFoldQuery reports whether the query is exactly the supported background-fold shape: opt-in, latest page,
// turn-windowed, with no after/before/range cursor and no strict read.
func (q Query) backgroundFoldQuery() bool {
	return q.foldBackground && q.turns > 0 && !q.after && q.beforeSeq == 0 && !q.foldRange && !q.strict
}

// atoi matches the hub's query parsing: leading decimal digits, zero when there are none.
func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

type clearFloor struct {
	value int
	set   bool
}

func clearOf(p *int) clearFloor {
	if p == nil {
		return clearFloor{}
	}
	return clearFloor{value: *p, set: true}
}

func (c clearFloor) same(o clearFloor) bool { return c == o }

func (c clearFloor) ptr() *int {
	if !c.set {
		return nil
	}
	v := c.value
	return &v
}

type entry struct {
	key                   Key
	history               string
	rev                   int64
	clear                 clearFloor
	items                 []proto.Item
	coveredFrom           int
	coveredTo             int
	older                 bool // there is transcript content before the cached window
	atEnd                 bool // coveredTo is the transcript's current end
	imagesLazy            bool // items may carry image placeholders without the full bytes
	folded                bool // items came from a node fold_work response
	foldBackground        bool // items came from a node fold_background response
	foldTurns             int  // the folded request's turn count (0 for a limit page)
	foldLimit             int  // the folded request's normalized limit
	rereadThrough         *int // end of the last capped page of a safe projected-tail reread
	rereadFloor           int  // original watermark lower bound of the capped reread in progress
	projectionFrontier    int  // cache-owned seq through which projected items are replaced; valid when set
	projectionFrontierSet bool // whether projectionFrontier tracks unreplaced projections
	tailBranches          []proto.BranchSummary
	committedToSeq        *int
	bytes                 int
	lastUsed              time.Time
}

// Ticket is a per-session read fence minted before a remote read. A clear, rewind, delete or structural history
// switch for the same key bumps the key's epoch (and Clear bumps the cache-wide generation), so a late write-back
// or an offline fallback carrying a stale ticket is rejected. The epoch lives in fences independently of the
// entries map, so evicting or deleting the cached entry does not forget the invalidation.
type Ticket struct {
	key    Key
	epoch  uint64
	global uint64
}

// fenceState records the latest invalidation epoch for one key and when it happened, so the fence map can be
// bounded without forgetting an invalidation that a still-running read could observe.
type fenceState struct {
	epoch uint64
	at    time.Time
}

// maxFenceKeys bounds the separate invalidation map. A remote read is bounded by the hub's 30s call timeout, so a
// fence older than fenceTTL cannot belong to an in-flight read; the TTL sweep reclaims such keys once the map is
// large.
const (
	maxFenceKeys = 4096
	fenceTTL     = 10 * time.Minute
)

// Cache is the hub's hot-tail session message cache. Its zero value is ready to use.
type Cache struct {
	mu      sync.Mutex
	entries map[Key]*entry
	// fences is the independent invalidation record keyed by conversation. It must never be cleared by entry
	// eviction: a late read's ticket is validated against it even after its entry is gone.
	fences map[Key]fenceState
	// generation is bumped by a cache-wide Clear and fences every ticket minted before it.
	generation uint64
	total      int
	clock      int64
	reads      readFlights
}

// BeginRead mints the ticket a remote read must carry back to StoreRead / StaleRead.
func (c *Cache) BeginRead(key Key) Ticket {
	if c == nil {
		return Ticket{key: key}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return Ticket{key: key, epoch: c.fenceEpochLocked(key), global: c.generation}
}

// TicketValid reports whether t is still the current fence for its key.
func (c *Cache) TicketValid(key Key, t Ticket) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ticketValidLocked(t) && t.key == key
}

func (c *Cache) fenceEpochLocked(key Key) uint64 {
	if f, ok := c.fences[key]; ok {
		return f.epoch
	}
	return 0
}

func (c *Cache) ticketValidLocked(t Ticket) bool {
	return c.generation == t.global && c.fenceEpochLocked(t.key) == t.epoch
}

// bumpFenceLocked invalidates every ticket minted for key before this moment.
func (c *Cache) bumpFenceLocked(key Key) {
	if c.fences == nil {
		c.fences = map[Key]fenceState{}
	}
	f := c.fences[key]
	f.epoch++
	f.at = time.Now()
	c.fences[key] = f
	c.pruneFencesLocked()
}

// pruneFencesLocked bounds the fence map. It first drops TTL-expired keys; if the map is still over cap it drops
// the oldest records. Every pruned record is far older than the bounded remote-read lifetime.
func (c *Cache) pruneFencesLocked() {
	if len(c.fences) <= maxFenceKeys {
		return
	}
	cutoff := time.Now().Add(-fenceTTL)
	for k, f := range c.fences {
		if f.at.Before(cutoff) {
			delete(c.fences, k)
		}
	}
	if len(c.fences) <= maxFenceKeys {
		return
	}
	type aged struct {
		key Key
		at  time.Time
	}
	oldest := make([]aged, 0, len(c.fences))
	for k, f := range c.fences {
		oldest = append(oldest, aged{k, f.at})
	}
	slices.SortFunc(oldest, func(a, b aged) int { return a.at.Compare(b.at) })
	// Hard-cap eviction removes records that may still be inside a bounded read's lifetime. Dropping a key's
	// record would make fenceEpochLocked return 0 and resurrect an epoch-0 ticket minted before its invalidation.
	// Fail closed by advancing the cache-wide generation, which invalidates every pre-overflow ticket; tickets
	// minted afterwards carry the new generation and behave normally.
	c.generation++
	for _, a := range oldest[:len(oldest)-maxFenceKeys] {
		delete(c.fences, a.key)
	}
}

// Invalidate forgets one conversation immediately and invalidates every read ticket still in flight for it.
func (c *Cache) Invalidate(machineID, sessionID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	k := Key{machineID: machineID, sessionID: sessionID}
	c.bumpFenceLocked(k)
	c.deleteLocked(k)
}

// InvalidateMachine forgets every conversation of one computer and invalidates their in-flight tickets.
func (c *Cache) InvalidateMachine(machineID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := map[Key]struct{}{}
	for k := range c.entries {
		if k.machineID == machineID {
			seen[k] = struct{}{}
		}
	}
	for k := range c.fences {
		if k.machineID == machineID {
			seen[k] = struct{}{}
		}
	}
	for k := range seen {
		c.bumpFenceLocked(k)
		c.deleteLocked(k)
	}
}

// Clear forgets every conversation and invalidates every read ticket, including tickets for keys that currently have
// no entry and no per-key fence.
func (c *Cache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.entries = nil
	c.fences = nil
	c.total = 0
}

// Len is how many conversations are cached.
func (c *Cache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *Cache) deleteLocked(k Key) {
	if e, ok := c.entries[k]; ok {
		c.total -= e.bytes
		delete(c.entries, k)
	}
}

func (c *Cache) stampLocked() time.Time {
	c.clock++
	return time.Unix(0, c.clock)
}

func itemBytes(it proto.Item) int {
	n := 256 + len(it.ID) + len(it.Text) + len(it.ToolInput) + len(it.ToolUseID) + len(it.ToolName)
	if it.Image != nil {
		n += 256 + len(it.Image.Data) + len(it.Image.Mime)
	}
	if it.Fold != nil {
		n += foldBytes(it.Fold)
	}
	if it.Task != nil {
		n += 128 + len(it.Task.Detail) + len(it.Task.Title)
	}
	return n
}

// foldBytes estimates the in-memory size of a folded run's string-heavy lists. The fold's change list and task
// snapshots can be large and must count toward the per-session byte budget so trimming and eviction stay honest.
func foldBytes(f *proto.Fold) int {
	if f == nil {
		return 0
	}
	n := 256
	if f.LatestThinking != nil {
		n += len(f.LatestThinking.Text) + len(f.LatestThinking.ID)
	}
	for _, name := range f.ToolNames {
		n += len(name)
	}
	for _, ch := range f.Changes {
		n += len(ch.Path)
	}
	for _, src := range f.Sources {
		n += len(src.URL) + len(src.Title)
	}
	for _, snap := range f.Tasks {
		n += len(snap.Replace) + len(snap.FallbackStatus) + len(snap.SourceItemID) + len(snap.SourceToolUseID)
		for _, tk := range snap.Entries {
			n += len(tk.ID)
			if tk.Subject != nil {
				n += len(*tk.Subject)
			}
			if tk.Description != nil {
				n += len(*tk.Description)
			}
		}
	}
	return n
}

// branchesBytes estimates the retained tail-branch summaries, which live outside the item slice and must be
// included in the entry's byte accounting.
func branchesBytes(branches []proto.BranchSummary) int {
	n := 0
	for _, b := range branches {
		n += 128 + len(b.BranchID) + len(b.GroupID) + len(b.AnchorItemID) + len(b.Preview) + len(b.Source)
	}
	return n
}

// entryBytes is the complete in-memory footprint of an entry: items plus the non-item tail branches.
func entryBytes(e *entry) int {
	return sumItems(e.items) + branchesBytes(e.tailBranches) + 256
}

func sumItems(items []proto.Item) int {
	n := 0
	for _, it := range items {
		n += itemBytes(it)
	}
	return n
}

func cloneItems(items []proto.Item) []proto.Item {
	if items == nil {
		return nil
	}
	return slices.Clone(items)
}

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func intOf(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func cloneBranches(in []proto.BranchSummary) []proto.BranchSummary {
	if in == nil {
		return nil
	}
	return slices.Clone(in)
}

func imagesComplete(items []proto.Item) bool {
	for _, it := range items {
		if it.Image != nil && (it.Image.Lazy || it.Image.Data == "") {
			return false
		}
	}
	return true
}

func limitOf(q Query) int {
	limit := q.limit
	if limit <= 0 || limit > maxPageLimit {
		limit = defaultPageLimit
	}
	return limit
}

func maxSeq(items []proto.Item) int {
	n := 0
	for _, it := range items {
		if it.Seq > n {
			n = it.Seq
		}
	}
	return n
}

func sortItems(items []proto.Item) {
	slices.SortStableFunc(items, func(a, b proto.Item) int { return a.Seq - b.Seq })
}

// mergeItems combines existing and incoming items, keeping one item per ID. Existing entries in the replaced
// range are overwritten by incoming ones; items outside the range (other than the same ID) stay.
func mergeItems(existing, incoming []proto.Item, replaceThrough int) []proto.Item {
	out := make([]proto.Item, 0, len(existing)+len(incoming))
	index := make(map[string]int, len(existing)+len(incoming))
	for _, it := range existing {
		if it.ID != "" {
			index[it.ID] = len(out)
		}
		out = append(out, it)
	}
	for _, it := range incoming {
		if i, ok := index[it.ID]; ok && it.ID != "" {
			if it.Seq > replaceThrough && out[i].Seq <= replaceThrough {
				// An item beyond the replaced range is kept when the incoming copy is older.
				continue
			}
			out[i] = it
			continue
		}
		if it.ID != "" {
			index[it.ID] = len(out)
		}
		out = append(out, it)
	}
	sortItems(out)
	return out
}

// trimLocked enforces the per-conversation item and byte bounds, dropping whole oldest seq groups (every block
// sharing a seq moves together) and moving the coverage floor with them so after_seq reads never claim a gap.
func trimLocked(e *entry) {
	e.bytes = entryBytes(e)
	for len(e.items) > 0 && (len(e.items) > MaxItemsPerSession || e.bytes > MaxBytesPerSession) {
		dropSeq := e.items[0].Seq
		i := 0
		for i < len(e.items) && e.items[i].Seq == dropSeq {
			e.bytes -= itemBytes(e.items[i])
			i++
		}
		e.items = slices.Delete(e.items, 0, i)
		if dropSeq > e.coveredFrom {
			e.coveredFrom = dropSeq
		}
		e.older = true
	}
}

// insertLocked puts e into the cache (handling both new inserts and in-place updates of an
// existing entry pointer), trimming e, updating total byte accounting, and evicting least
// recently used conversations to stay within bounds.
func (c *Cache) insertLocked(e *entry) {
	if c.entries == nil {
		c.entries = map[Key]*entry{}
	}
	if old, ok := c.entries[e.key]; ok {
		c.total -= old.bytes
		delete(c.entries, e.key)
	}
	trimLocked(e)
	e.imagesLazy = !imagesComplete(e.items)
	if e.bytes > MaxBytes {
		return
	}
	// Trimming empties the item slice only when a single seq group is itself larger than the per-session budget.
	// Such an entry cannot answer any window: retaining it would serve an empty cache hit (notably a folded
	// limit page) instead of falling back to the source. A zero-top empty entry is a legitimate empty-history
	// proof and is kept.
	if len(e.items) == 0 && e.coveredTo > 0 {
		return
	}
	e.lastUsed = c.stampLocked()
	c.entries[e.key] = e
	c.total += e.bytes
	for len(c.entries) > MaxSessions || c.total > MaxBytes {
		var oldest Key
		var at time.Time
		found := false
		for k, v := range c.entries {
			if k == e.key && len(c.entries) == 1 {
				break
			}
			if !found || v.lastUsed.Before(at) {
				oldest, at, found = k, v.lastUsed, true
			}
		}
		if !found {
			break
		}
		c.deleteLocked(oldest)
	}
}

func (c *Cache) touchLocked(e *entry) {
	e.lastUsed = c.stampLocked()
}

// recountLocked recomputes an in-map entry's footprint after an in-place metadata change (such as tail branches)
// that bypasses insertLocked, keeping c.total exact.
func (c *Cache) recountLocked(e *entry) {
	old := e.bytes
	e.bytes = entryBytes(e)
	c.total += e.bytes - old
}

// Answer serves q from the cache the way the hub's items read asks it first: while the computer cannot be reached
// (offline) the cached tail, marked stale; otherwise a fresh page (Lookup). It also says how it answered.
func (c *Cache) Answer(key Key, session Session, q Query, offline bool) (Page, Answer) {
	if offline {
		if p, ok := c.Stale(key, session, q); ok {
			return p, AnswerStale
		}
	}
	return c.lookup(key, session, q)
}

// Lookup returns the fresh cached page for q, if the entry matches the session's current rev and fence.
func (c *Cache) Lookup(key Key, session Session, q Query) (Page, bool) {
	p, a := c.lookup(key, session, q)
	return p, a == AnswerHit
}

func (c *Cache) lookup(key Key, session Session, q Query) (Page, Answer) {
	switch {
	case c == nil || !q.cacheable():
		return Page{}, AnswerNotCacheable
	case session.assistant:
		return Page{}, AnswerAssistant
	case session.deleted:
		return Page{}, AnswerAbsent
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	switch {
	case e == nil || e.history == "":
		return Page{}, AnswerAbsent
	case e.rev != session.rev:
		return Page{}, AnswerRev
	case !q.lazyImages && e.imagesLazy:
		return Page{}, AnswerImages
	}
	p, ok := serveLocked(e, q)
	if !ok {
		return Page{}, AnswerRange
	}
	c.touchLocked(e)
	return p, AnswerHit
}

// Stale serves the cached tail when the computer is offline or asleep. The answer is marked stale, fallback and
// partial; it is never served for strict or user-input reads and never ignores a fence change already observed.
func (c *Cache) Stale(key Key, session Session, q Query) (Page, bool) {
	return c.stale(key, session, q, nil)
}

// StaleRead is Stale for a remote read carrying ticket. A ticket invalidated by a clear, rewind, delete or
// structural switch refuses the fallback so cleared history cannot leak through the offline path.
func (c *Cache) StaleRead(key Key, session Session, q Query, ticket Ticket) (Page, bool) {
	return c.stale(key, session, q, &ticket)
}

func (c *Cache) stale(key Key, session Session, q Query, ticket *Ticket) (Page, bool) {
	if c == nil || session.assistant || session.deleted || !q.cacheable() {
		return Page{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ticket != nil && !c.ticketValidLocked(*ticket) {
		return Page{}, false
	}
	e := c.entries[key]
	if e == nil || e.history == "" {
		return Page{}, false
	}
	if !q.lazyImages && e.imagesLazy {
		return Page{}, false
	}
	p, ok := serveStaleLocked(e, q)
	if !ok {
		return Page{}, false
	}
	p.stale, p.fallback, p.partial = true, true, true
	return p, true
}

// NodeUnavailable reports whether an error from the node call may be answered with stale cached history rather
// than a refusal: offline, asleep, dropped or timed out connections. A definite protocol refusal is not.
func NodeUnavailable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "conversation_deleted", "not_found", "bad_request", "invalid_params", "unsupported", "node_outdated",
			"forbidden", "bad_password", "history_changed", "conflict", "clear_unsupported", "not_loaded":
			return false
		}
	}
	return true
}

// Store writes a node's session.items answer through to the cache.
func (c *Cache) Store(key Key, session Session, q Query, p Page) {
	c.commit(key, session, q, p, nil)
}

// StoreRead writes a remote read's answer only when its ticket is still current. It returns false when the ticket
// was invalidated (a clear / rewind / delete / structural switch landed during the read) or the page is not
// storable, in which case the cache is left untouched.
func (c *Cache) StoreRead(key Key, ticket Ticket, session Session, q Query, p Page) bool {
	return c.commit(key, session, q, p, &ticket)
}

func (c *Cache) commit(key Key, session Session, q Query, p Page, ticket *Ticket) bool {
	if c == nil || session.assistant || session.deleted || !q.cacheable() || p.strictRead || p.partial || p.fallback || p.stale || p.span.history == "" {
		return false
	}
	items := cloneItems(p.items)
	if p.span.toSeq == nil && len(items) == 0 {
		return false
	}
	to := intOf(p.span.toSeq)
	if p.span.toSeq == nil {
		to = maxSeq(items)
	}
	clear := clearOf(p.span.clearFloorSeq)
	c.mu.Lock()
	defer c.mu.Unlock()
	if ticket != nil && !c.ticketValidLocked(*ticket) {
		return false
	}
	if q.after {
		c.storeAfterLocked(key, session, q, p, items, to, clear)
		return true
	}
	if q.beforeSeq > 0 {
		return true
	}
	if q.foldBackground && !q.backgroundFoldQuery() {
		return false
	}
	c.storeLatestLocked(key, session, q, p, items, to, clear)
	return true
}

func (c *Cache) storeLatestLocked(key Key, session Session, q Query, p Page, items []proto.Item, to int, clear clearFloor) {
	from := 0
	older := p.hasMore
	if p.hasMore {
		if len(items) == 0 {
			return
		}
		from = items[0].Seq - 1
		if from < 0 {
			from = 0
		}
	}
	next := &entry{
		key: key, history: p.span.history, rev: session.rev, clear: clear,
		items: items, coveredFrom: from, coveredTo: to, older: older || from > 0, atEnd: true,
		folded: q.foldWork, foldBackground: q.foldBackground, foldTurns: q.turns, foldLimit: limitOf(q),
		tailBranches: cloneBranches(p.tailBranches), committedToSeq: cloneInt(p.committedToSeq),
		imagesLazy: !imagesComplete(items),
	}
	if p.committedToSeq != nil {
		next.projectionFrontier, next.projectionFrontierSet = *p.committedToSeq, true
	}
	if e := c.entries[key]; e != nil {
		if e.history != next.history || e.rev != next.rev || !e.clear.same(next.clear) {
			// A structural generation switch invalidates every older in-flight ticket; this write is already
			// authorized by its own ticket (checked in commit).
			c.bumpFenceLocked(key)
			c.deleteLocked(key)
		} else if e.folded != next.folded || e.foldBackground != next.foldBackground {
			// Folded, background-folded and unfolded items cannot be mixed; keep whichever answer is newer.
			if e.coveredTo > next.coveredTo {
				return
			}
			c.deleteLocked(key)
		} else if e.coveredTo > next.coveredTo {
			if e.folded || e.foldBackground {
				return
			}
			// A push advanced the cache while this read was in flight: keep the newer tail and refresh
			// the items this page covers.
			if p.hasMore && next.coveredFrom > e.coveredTo {
				return
			}
			e.items = mergeItems(e.items, items, next.coveredTo)
			if p.hasMore && next.coveredFrom < e.coveredFrom {
				e.coveredFrom = next.coveredFrom
			}
			e.older = e.older || older
			sortItems(e.items)
			c.insertLocked(e)
			return
		} else if e.coveredTo >= next.coveredFrom {
			// Overlapping coverage: keep the older cached items the new page did not carry and extend.
			// Folded responses are authoritative for their exact window; replacing them avoids mixing
			// windows folded for different pages.
			if !e.folded && !e.foldBackground && e.coveredFrom < next.coveredFrom && e.newPageCoversPendingProjection(next) {
				olderItems := make([]proto.Item, 0)
				for _, it := range e.items {
					if it.Seq <= next.coveredFrom {
						olderItems = append(olderItems, it)
					}
				}
				next.items = mergeItems(olderItems, items, next.coveredTo)
				next.coveredFrom = e.coveredFrom
				next.older = e.older
			}
			// When the new page does not re-cover the old entry's unreplaced projected interval, keep only the
			// new window (next already carries its own paging frontier: coveredFrom and older from hasMore).
			// Carrying the old rows here would freeze superseded projections and drop the watermark.
		}
	}
	c.insertLocked(next)
}

// newPageCoversPendingProjection reports whether the incoming latest window (seq (coveredFrom, coveredTo]) fully
// re-covers the old entry's unreplaced projected interval (frontier, coveredTo]. Only then may the old rows be
// inherited as authoritative; otherwise the caller stores the new window alone and keeps backward paging.
func (e *entry) newPageCoversPendingProjection(next *entry) bool {
	floor, top, pending := e.unreplacedProjectionRange()
	if !pending {
		return true
	}
	return next.coveredFrom <= floor && next.coveredTo >= top
}

// unreplacedProjectionRange returns the (frontier, coveredTo] interval whose rows are still unconfirmed live
// projections. The four projection concepts stay distinct: committedToSeq is the server watermark,
// projectionFrontier is the cache-owned replaced position, rereadFloor is the reread origin and rereadThrough is
// the capped-page paging progress. An entry that never carried a watermark has no known projections.
func (e *entry) unreplacedProjectionRange() (floor, top int, pending bool) {
	if !e.projectionFrontierSet && e.committedToSeq == nil {
		return 0, 0, false
	}
	floor = unreplacedFrontier(e)
	if floor < e.coveredTo {
		return floor, e.coveredTo, true
	}
	return 0, 0, false
}

func unreplacedFrontier(e *entry) int {
	if e.projectionFrontierSet {
		return e.projectionFrontier
	}
	if e.committedToSeq != nil {
		return *e.committedToSeq
	}
	return 0
}

// startAfterReread decides whether a nonempty after_seq response can reread the projected tail from the
// cache-owned unreplaced frontier (or continues an unfinished anchored reread). It returns the floor above which
// superseded projected items must be dropped and the original reread base retained across capped pages. stop
// reports a response that must leave the cached state unchanged: a complete answer ending below the cached tip,
// a request that starts above the unreplaced frontier without continuing the last capped page, or a non-reread
// response that raises the server watermark above the cache frontier (raisedWatermark then carries the new
// metadata-only watermark).
func startAfterReread(e *entry, p Page, from, to int) (reread bool, floor, base int, stop bool, raisedWatermark *int) {
	if e.committedToSeq == nil {
		return false, 0, 0, false, nil
	}
	committed := *e.committedToSeq
	frontier := unreplacedFrontier(e)
	active := e.rereadThrough != nil
	if active || frontier < committed {
		if from > frontier && (e.rereadThrough == nil || from > *e.rereadThrough) {
			return false, 0, 0, true, nil
		}
		if !p.moreAfter && to < max(e.coveredTo, committed) {
			return false, 0, 0, true, nil
		}
		if len(p.items) == 0 {
			return false, 0, 0, false, nil
		}
		if active {
			base = e.rereadFloor
		} else {
			base = frontier
		}
		return true, max(base, from), base, false, nil
	}
	if from > committed {
		if p.committedToSeq != nil && *p.committedToSeq > frontier && from > frontier {
			// A non-reread page may report a newer server watermark, but the cache's unreplaced projection
			// frontier stays where it was and its uncropped rows are not merged.
			return false, 0, 0, true, p.committedToSeq
		}
		return false, 0, 0, false, nil
	}
	if !p.moreAfter && to < max(e.coveredTo, committed) {
		return false, 0, 0, true, nil
	}
	if len(p.items) == 0 {
		return false, 0, 0, false, nil
	}
	base = committed
	return true, max(base, from), base, false, nil
}

func dropProjectedTail(items []proto.Item, floor, through int) []proto.Item {
	return slices.DeleteFunc(items, func(it proto.Item) bool { return it.Seq > floor && it.Seq <= through })
}

func finishAfterReread(e *entry, p Page, reread bool, to, oldCoveredTo, base int) {
	frontier := unreplacedFrontier(e)
	if reread {
		if to > frontier {
			provenDurableTo := to
			if p.committedToSeq != nil && *p.committedToSeq < provenDurableTo {
				provenDurableTo = *p.committedToSeq
			}
			if provenDurableTo > frontier {
				frontier = provenDurableTo
			}
		}
		e.projectionFrontier, e.projectionFrontierSet = frontier, true
		if p.moreAfter {
			value := to
			e.rereadThrough = &value
			e.rereadFloor = base
		} else {
			e.rereadThrough = nil
			e.rereadFloor = 0
		}
	}
	if p.committedToSeq != nil {
		e.committedToSeq = cloneInt(p.committedToSeq)
		if !e.projectionFrontierSet {
			e.projectionFrontier, e.projectionFrontierSet = *p.committedToSeq, true
		}
	} else if reread && !p.moreAfter && to >= oldCoveredTo && (e.committedToSeq == nil || to >= *e.committedToSeq) {
		e.committedToSeq = nil
	}
	if e.committedToSeq == nil {
		e.rereadThrough = nil
		e.rereadFloor = 0
		e.projectionFrontier, e.projectionFrontierSet = 0, false
	}
}

func (c *Cache) storeAfterLocked(key Key, session Session, q Query, p Page, items []proto.Item, to int, clear clearFloor) {
	from := q.afterSeq
	atEnd := !p.moreAfter
	older := from > 0
	if e := c.entries[key]; e != nil {
		if e.history != p.span.history || e.rev != session.rev || !e.clear.same(clear) {
			c.bumpFenceLocked(key)
			c.deleteLocked(key)
		} else if e.folded || e.foldBackground {
			if len(items) == 0 {
				return
			}
			// Raw after_seq rows facing a folded entry replace it as an unfolded entry.
			c.bumpFenceLocked(key)
			c.deleteLocked(key)
		} else if from >= e.coveredFrom && from <= e.coveredTo {
			oldCoveredTo := e.coveredTo
			reread, floor, base, stop, raised := startAfterReread(e, p, from, to)
			if stop {
				if raised != nil {
					e.committedToSeq = cloneInt(raised)
					if p.tailBranches != nil {
						e.tailBranches = cloneBranches(p.tailBranches)
						c.recountLocked(e)
					}
				}
				return
			}
			if reread {
				e.items = dropProjectedTail(e.items, floor, to)
			}
			e.items = mergeItems(e.items, items, intOf(p.span.toSeq))
			if to >= e.coveredTo {
				e.coveredTo = to
				e.atEnd = atEnd
			}
			if from < e.coveredFrom {
				e.coveredFrom = from
			}
			e.older = e.coveredFrom > 0 && (e.older || older)
			if p.tailBranches != nil {
				e.tailBranches = cloneBranches(p.tailBranches)
			}
			finishAfterReread(e, p, reread, to, oldCoveredTo, base)
			sortItems(e.items)
			c.insertLocked(e)
			return
		} else if from > e.coveredTo {
			// A forward gap cannot be merged: reset and seed from this page, and fence older reads.
			c.bumpFenceLocked(key)
			c.deleteLocked(key)
		} else if to < e.coveredFrom {
			// A capped reread page before the cached window still advances the continuation cursor so the page
			// that later reaches the cached tail can prune superseded projections and settle the watermark.
			oldCoveredTo := e.coveredTo
			reread, _, base, stop, raised := startAfterReread(e, p, from, to)
			if stop {
				if raised != nil {
					e.committedToSeq = cloneInt(raised)
					if p.tailBranches != nil {
						e.tailBranches = cloneBranches(p.tailBranches)
						c.recountLocked(e)
					}
				}
				return
			}
			if reread {
				finishAfterReread(e, p, true, to, oldCoveredTo, base)
			}
			return
		} else {
			// The read starts before the cached window and reaches into it: absorb the newer tail.
			oldCoveredTo := e.coveredTo
			reread, floor, base, stop, raised := startAfterReread(e, p, from, to)
			if stop {
				if raised != nil {
					e.committedToSeq = cloneInt(raised)
					if p.tailBranches != nil {
						e.tailBranches = cloneBranches(p.tailBranches)
						c.recountLocked(e)
					}
				}
				return
			}
			if reread {
				e.items = dropProjectedTail(e.items, floor, to)
			}
			e.items = mergeItems(e.items, items, e.coveredTo)
			e.coveredFrom = from
			e.older = e.older || older
			if to >= e.coveredTo {
				e.coveredTo = to
				e.atEnd = atEnd
			}
			if p.tailBranches != nil {
				e.tailBranches = cloneBranches(p.tailBranches)
			}
			finishAfterReread(e, p, reread, to, oldCoveredTo, base)
			sortItems(e.items)
			c.insertLocked(e)
			return
		}
	}
	created := &entry{
		key: key, history: p.span.history, rev: session.rev, clear: clear,
		items: items, coveredFrom: from, coveredTo: to, older: older, atEnd: atEnd,
		tailBranches: cloneBranches(p.tailBranches), committedToSeq: cloneInt(p.committedToSeq),
		imagesLazy: !imagesComplete(items),
	}
	if p.committedToSeq != nil {
		created.projectionFrontier, created.projectionFrontierSet = *p.committedToSeq, true
	}
	c.insertLocked(created)
}

// ApplyPush writes a live session.items push frame through to the cache. A changed history or clear floor, a
// from_seq=0 replay, or a non-contiguous gap invalidates the old tail immediately.
func (c *Cache) ApplyPush(key Key, session Session, span Span, moreAfter bool, items []proto.Item) {
	c.ApplyPushFrame(key, session, span, moreAfter, false, nil, items)
}

// ApplyPushFrame is ApplyPush with the separated batch-continuation and commit-watermark evidence. batchMore is
// the internal signal that the runtime catch-up loop still has another page; committedToSeq is the source's
// durable watermark.
func (c *Cache) ApplyPushFrame(key Key, session Session, span Span, moreAfter, batchMore bool, committedToSeq *int, items []proto.Item) {
	if c == nil || session.assistant || session.deleted || span.history == "" {
		return
	}
	raw := sliceItems(items)
	to := intOf(span.toSeq)
	if span.toSeq == nil {
		if len(raw) == 0 {
			return
		}
		to = maxSeq(raw)
	}
	clear := clearOf(span.clearFloorSeq)
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	from := intOf(span.fromSeq)
	if span.fromSeq == nil && e != nil && e.history == span.history && e.clear.same(clear) {
		from = e.coveredTo
	} else if span.fromSeq == nil {
		from = 0
	}
	if e == nil && span.fromSeq != nil && *span.fromSeq == 0 {
		// An explicit from_seq=0 replay is a structural reset even when no entry is live (it may have been evicted):
		// fence every in-flight read ticket. The frame still seeds below; a nil from_seq is the ordinary initial seed
		// and keeps the default semantics.
		c.bumpFenceLocked(key)
	}
	if e != nil {
		if e.history != span.history || !e.clear.same(clear) || from == 0 {
			// A changed generation/clear floor or a from_seq=0 replay is a structural reset: fence older reads.
			c.bumpFenceLocked(key)
			c.deleteLocked(key)
			return
		}
		if e.folded || e.foldBackground {
			// Raw push rows cannot join a folded tail; drop it and seed an unfolded push tail.
			c.bumpFenceLocked(key)
			c.deleteLocked(key)
			e = nil
		} else if from > e.coveredTo {
			c.bumpFenceLocked(key)
			c.deleteLocked(key)
			e = nil
		} else if to < e.coveredFrom {
			return
		}
	}
	endProven := !moreAfter && !batchMore
	if e == nil {
		kept := make([]proto.Item, 0, len(raw))
		for _, it := range raw {
			if it.Seq > from && it.Seq <= to {
				kept = append(kept, it)
			}
		}
		sortItems(kept)
		seed := &entry{
			key: key, history: span.history, rev: session.rev, clear: clear,
			items: kept, coveredFrom: from, coveredTo: to, older: from > 0, atEnd: endProven,
			imagesLazy: !imagesComplete(kept),
		}
		applyPushCommitLocked(seed, committedToSeq)
		c.insertLocked(seed)
		return
	}
	newer := intOf(span.toSeq)
	if span.toSeq == nil {
		newer = to
	}
	oldCoveredTo := e.coveredTo
	e.items = mergeItems(e.items, raw, e.coveredTo)
	if newer > e.coveredTo {
		e.coveredTo = newer
	}
	// Only a terminal frame may claim the end. An intermediate catch-up frame (BatchMore) or a frame advertising
	// more after keeps the entry non-complete even when it advances the tip. A frame behind the cached tip does
	// not regress a completion a later frame already proved.
	if newer >= oldCoveredTo {
		e.atEnd = endProven
	} else if !endProven {
		e.atEnd = false
	}
	if from < e.coveredFrom {
		e.coveredFrom = from
	}
	e.older = e.older || e.coveredFrom > 0
	applyPushCommitLocked(e, committedToSeq)
	sortItems(e.items)
	c.insertLocked(e)
}

// applyPushCommitLocked records a push's durable watermark monotonically without disturbing an in-progress
// projected-tail reread. Raising committedToSeq above projectionFrontier makes serveAfterLocked return to source
// until the frontier catches up, so a push never promotes a live projection to committed history.
func applyPushCommitLocked(e *entry, committed *int) {
	if committed == nil {
		return
	}
	if e.committedToSeq == nil || *committed > *e.committedToSeq {
		e.committedToSeq = cloneInt(committed)
	}
	if !e.projectionFrontierSet {
		e.projectionFrontier = *e.committedToSeq
		e.projectionFrontierSet = true
	}
}

func sliceItems(items []proto.Item) []proto.Item {
	if items == nil {
		return nil
	}
	return slices.Clone(items)
}

func serveLocked(e *entry, q Query) (Page, bool) {
	if !q.lazyImages && e.imagesLazy {
		return Page{}, false
	}
	if q.after {
		return serveAfterLocked(e, q)
	}
	return servePageLocked(e, q)
}

func entryPage(e *entry, items []proto.Item, hasMore bool, to int) Page {
	return Page{
		items: items, tailBranches: cloneBranches(e.tailBranches), committedToSeq: cloneInt(e.committedToSeq),
		hasMore: hasMore, span: Span{history: e.history, toSeq: &to, clearFloorSeq: e.clear.ptr()},
	}
}

func serveStaleLocked(e *entry, q Query) (Page, bool) {
	if p, ok := serveLocked(e, q); ok {
		return p, true
	}
	if q.after || q.foldBackground || e.folded || e.foldBackground || !q.lazyImages && e.imagesLazy {
		return Page{}, false
	}
	if q.foldWork {
		if q.beforeSeq > 0 {
			return Page{}, false
		}
		// Never refold raw cached rows on the hub: serve the bounded unfolded tail;
		// outer stale() marks it stale=true, fallback=true, partial=true.
		qWithoutFold := q
		qWithoutFold.foldWork = false
		if p, ok := servePageLocked(e, qWithoutFold); ok {
			return p, true
		}
		items, truncated := sliceTailItems(e.items, qWithoutFold)
		return entryPage(e, items, truncated || e.older || e.coveredFrom > 0, e.coveredTo), true
	}
	all := e.items
	to := e.coveredTo
	if q.beforeSeq > 0 {
		all = filterBefore(all, q.beforeSeq)
		to = q.beforeSeq - 1
	}
	items, truncated := sliceTailItems(all, q)
	return entryPage(e, items, truncated || e.older || e.coveredFrom > 0, to), true
}

// sliceTailItems returns the bounded latest tail of all matching q.turns
// (capped by maxTurns/maxTurnsItems) or limitOf(q), keeping complete Seq groups.
func sliceTailItems(all []proto.Item, q Query) ([]proto.Item, bool) {
	end := len(all)
	if end == 0 {
		return cloneItems(all), false
	}
	var start int
	if q.turns > 0 {
		turns := min(q.turns, maxTurns)
		start = end
		seen := 0
		for start > 0 && seen < turns && end-start < maxTurnsItems {
			start--
			if transcript.IsPagePrompt(all[start]) {
				seen++
			}
		}
	} else {
		start = max(end-limitOf(q), 0)
	}
	for start > 0 && start < end && all[start].Seq == all[start-1].Seq {
		start--
	}
	return cloneItems(all[start:end]), start > 0
}

func filterBefore(items []proto.Item, before int) []proto.Item {
	out := make([]proto.Item, 0, len(items))
	for _, it := range items {
		if it.Seq < before {
			out = append(out, it)
		}
	}
	return out
}

func serveAfterLocked(e *entry, q Query) (Page, bool) {
	n := q.afterSeq
	if e.committedToSeq != nil {
		if n <= *e.committedToSeq {
			return Page{}, false
		}
		if e.rereadThrough != nil || unreplacedFrontier(e) < *e.committedToSeq {
			// An unfinished projected-tail reread or a server watermark above the cache frontier must reach
			// the authoritative source so Store can prune superseded items and settle the watermark.
			return Page{}, false
		}
	}
	if !e.atEnd {
		return Page{}, false
	}
	if n < e.coveredFrom || n > e.coveredTo {
		return Page{}, false
	}
	if e.folded || e.foldBackground {
		for _, it := range e.items {
			if it.Kind == proto.KindFold && (it.Seq > n || it.Fold != nil && it.Fold.ThroughSeq > n) {
				return Page{}, false
			}
		}
	}
	all := make([]proto.Item, 0, len(e.items))
	for _, it := range e.items {
		if it.Seq > n {
			all = append(all, it)
		}
	}
	moreAfter := false
	if len(all) > maxAfterItems {
		end := maxAfterItems
		for end < len(all) && all[end].Seq == all[end-1].Seq {
			end++
		}
		moreAfter = end < len(all)
		all = all[:end]
	}
	to := max(e.coveredTo, n)
	if moreAfter && len(all) > 0 {
		to = all[len(all)-1].Seq
	}
	from := n
	return Page{
		items: all, tailBranches: cloneBranches(e.tailBranches), committedToSeq: cloneInt(e.committedToSeq),
		hasMore: false, moreAfter: moreAfter,
		span: Span{history: e.history, fromSeq: &from, toSeq: &to, clearFloorSeq: e.clear.ptr()},
	}, true
}

func servePageLocked(e *entry, q Query) (Page, bool) {
	if !e.atEnd {
		return Page{}, false
	}
	if q.backgroundFoldQuery() {
		if !e.foldBackground || q.turns <= 0 {
			return Page{}, false
		}
		// A background page is cached with one exact fold_work identity: fold_work=0 and fold_work=1 pages must
		// never reuse each other (the latter additionally carries nested in-turn work folds).
		if e.folded != q.foldWork {
			return Page{}, false
		}
		if e.foldTurns != q.turns {
			return Page{}, false
		}
		pageItems := cloneItems(e.items)
		if len(pageItems) == 0 {
			return Page{}, false
		}
		hasMore := e.older || e.coveredFrom > 0
		return entryPage(e, pageItems, hasMore, e.coveredTo), true
	}
	if q.foldBackground {
		return Page{}, false
	}
	if q.foldWork {
		if !e.folded || e.foldBackground || q.beforeSeq > 0 {
			return Page{}, false
		}
		if q.turns > 0 {
			if e.foldTurns != q.turns {
				return Page{}, false
			}
			all := e.items
			turns := min(q.turns, maxTurns)
			end := len(all)
			start, seen := end, 0
			for start > 0 && seen < turns && end-start < maxTurnsItems {
				start--
				if transcript.IsPagePrompt(all[start]) {
					seen++
				}
			}
			for start > 0 && start < len(all) && all[start].Seq == all[start-1].Seq {
				start--
			}
			if seen < turns && start == 0 && (e.older || e.coveredFrom > 0) {
				return Page{}, false
			}
			pageItems := cloneItems(all[start:end])
			if len(pageItems) == 0 {
				// Trimming or a broken window left no rows: miss to source rather than answer an empty fold hit.
				return Page{}, false
			}
			hasMore := start > 0 || e.older || e.coveredFrom > 0
			return entryPage(e, pageItems, hasMore, e.coveredTo), true
		}
		if e.foldTurns > 0 || e.foldLimit != limitOf(q) {
			return Page{}, false
		}
		limit := limitOf(q)
		start := max(len(e.items)-limit, 0)
		for start > 0 && start < len(e.items) && e.items[start].Seq == e.items[start-1].Seq {
			start--
		}
		pageItems := cloneItems(e.items[start:])
		if len(pageItems) == 0 {
			return Page{}, false
		}
		return entryPage(e, pageItems, start > 0 || e.older || e.coveredFrom > 0, e.coveredTo), true
	}
	if e.folded || e.foldBackground {
		return Page{}, false
	}
	all := e.items
	if q.beforeSeq > 0 {
		if q.beforeSeq > e.coveredTo+1 {
			return Page{}, false
		}
		all = filterBefore(all, q.beforeSeq)
	}
	to := e.coveredTo
	if q.beforeSeq > 0 {
		to = q.beforeSeq - 1
	}
	if q.turns > 0 {
		turns := min(q.turns, maxTurns)
		end := len(all)
		start, seen := end, 0
		for start > 0 && seen < turns && end-start < maxTurnsItems {
			start--
			if transcript.IsPagePrompt(all[start]) {
				seen++
			}
		}
		for start > 0 && start < len(all) && all[start].Seq == all[start-1].Seq {
			start--
		}
		if seen < turns && start == 0 && (e.older || e.coveredFrom > 0) {
			return Page{}, false
		}
		pageItems := cloneItems(all[start:end])
		hasMore := start > 0 || e.older || e.coveredFrom > 0
		return entryPage(e, pageItems, hasMore, to), true
	}
	limit := limitOf(q)
	end := len(all)
	start := max(end-limit, 0)
	for start > 0 && all[start].Seq == all[start-1].Seq {
		start--
	}
	if end-start < limit && (e.older || e.coveredFrom > 0) {
		return Page{}, false
	}
	pageItems := cloneItems(all[start:end])
	hasMore := start > 0 || e.older || e.coveredFrom > 0
	return entryPage(e, pageItems, hasMore, to), true
}
