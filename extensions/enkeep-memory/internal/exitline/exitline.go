// Package exitline implements unified exit-line formatting shared by every
// memory exit (per-turn standing lines, rule ledger, overview, and portrait).
//
// It consumes pure applicability readings from internal/settle (using the
// legacy entry adapter until persisted claims are wired) and enforces the
// unified line invariants:
//   - line order: prefix + body + protected clauses (conditions, poles,
//     exceptions, side-by-side notes) + citation tail;
//   - citation tails appear only for unstated place reach and never for
//     unlimited ("everywhere") or explicitly limited reach;
//   - same-body items merge into one line: if any active item needs no
//     citation tail at the current session, the merged line carries none;
//     differing condition clauses are written side-by-side;
//   - byte-budget enforcement trims or drops the citation tail first and
//     never truncates body, conditions, exceptions, or side-by-side notes;
//     lines still over budget are omitted whole and counted for exit audit.
package exitline

import (
	"crypto/sha256"
	"hash"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
	"weak"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// ClaimsRead switch values and environment override name shared across packages.
const (
	ClaimsReadOff    = "off"
	ClaimsReadShadow = "shadow"
	ClaimsReadOn     = "on"
	ClaimsReadEnv    = "ENKEEP_CLAIMS_READ"
)

// NormalizeClaimsRead canonicalizes raw into off | shadow | on (default off).
func NormalizeClaimsRead(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ClaimsReadShadow:
		return ClaimsReadShadow
	case ClaimsReadOn:
		return ClaimsReadOn
	default:
		return ClaimsReadOff
	}
}

// DropReason values reported on LineResult when a line is omitted.
const (
	DropEmptyBody  = "empty_body"
	DropOverBudget = "over_budget"
	DropNoSend     = "no_send"
)

// IdentityTier ranks role strength when merging same-body items within the same
// lane: Hard > Guardrail > Normal.
type IdentityTier int

const (
	IdentityNormal    IdentityTier = 0
	IdentityGuardrail IdentityTier = 1
	IdentityHard      IdentityTier = 2
)

// StatusTier ranks lifecycle strength when merging same-body items within the
// same lane (e.g. Active/Hard/Confirmed > Proposed).
type StatusTier int

const (
	StatusOther    StatusTier = 0
	StatusProposed StatusTier = 1
	StatusActive   StatusTier = 2
)

// Identity captures comparable strength for same-body primary selection across
// every exit (memsrc, ledger, overview, portrait).
type Identity struct {
	Tier   IdentityTier
	Status StatusTier
	Bucket int
}

// IdentityStronger reports whether a has strictly stronger identity than b:
// Hard > Guardrail > Normal, then Active > Proposed > Other, then Bucket rank.
func IdentityStronger(a, b Identity) bool {
	if a.Tier != b.Tier {
		return a.Tier > b.Tier
	}
	if a.Status != b.Status {
		return a.Status > b.Status
	}
	return a.Bucket > b.Bucket
}

// MergeIdentity returns the strongest combined Identity of a and b.
func MergeIdentity(a, b Identity) Identity {
	out := a
	if b.Tier > out.Tier {
		out.Tier = b.Tier
	}
	if b.Status > out.Status {
		out.Status = b.Status
	}
	if b.Bucket > out.Bucket {
		out.Bucket = b.Bucket
	}
	return out
}

// Pole is one side of a two-pole rule or pattern ("when context -> choice").
type Pole struct {
	Context string
	Choice  string
}

// Item is the unified input for one exit item across per-turn standing lines,
// rule ledger items, overview patterns, and portrait claims.
type Item struct {
	// ID identifies the source item for exit audit reporting.
	ID string
	// Lane restricts same-body merging to items sharing the same routing lane
	// or standing bucket; items in different lanes are never merged.
	Lane string
	// Identity ranks this item's strength for primary selection when merging
	// same-body items within the same Lane.
	Identity Identity
	// Prefix is an optional leading tag kept outside body normalization
	// (e.g. "[硬] ", "[界]", or a facet prefix).
	Prefix string
	// Body is the core statement (what to do, or what holds).
	Body string
	// Situation is the open-ended condition clause ("when this applies").
	Situation string
	// Exception is the open-ended exception clause ("except when ...").
	Exception string
	// ExceptionOrigin optionally states where the exception came from.
	ExceptionOrigin string
	// Poles are optional opposing context-choice pairs.
	Poles []Pole
	// SideBySideNote carries an explicit side-by-side or periodic note kept intact.
	SideBySideNote string
	// Reading is the pure applicability reading (from settle.ReadEntryClaims,
	// settle.ReadClaims, or settle.ReadClaimsMembers). When nil, no applicability
	// bounds or claims-derived citation tails are attached.
	Reading *settle.ClaimsReading
	// Corrections is the optional correction log paired with Reading, passed to
	// settle.FoldForWire when Session is nil.
	Corrections []settle.ClaimsCorrection
	// UnstatedCitations optionally provides provenance coordinates when Reading
	// is nil and the caller already knows place reach is unstated.
	UnstatedCitations []settle.Citation
	// Deadlines optionally supplies per-place deadlines computed by the caller.
	Deadlines []settle.WireDeadline
	// IsSynthesizedCarrier marks higher-level carriers synthesized over backing
	// entries (ledger rules, overview patterns, portrait claims) so carrier-level
	// situation, poles, and exception clauses are rendered once rather than
	// multiplied across backing groups.
	IsSynthesizedCarrier bool
	// ProtectedCore marks lines whose protected clauses are preserved by budget
	// compaction (hard rules, guardrails, pinned items, basic identity).
	ProtectedCore bool
	// IsConfirmedHard marks explicit user- or confirmed-seed hard ledger rules
	// that must still emit within MaxBytes even when protected clauses alone
	// exceed the cap.
	IsConfirmedHard bool
}

// Options controls unified line evaluation, merging, and formatting.
// Its zero value uses safe defaults: Chinese copy, no length cap, hidden items
// omitted, same-body items merged, and unstated tails emitted when Session is nil.
type Options struct {
	// Session, when non-nil, evaluates readings against this session via
	// settle.MatchClaims. When nil, readings are folded session-agnostically via
	// settle.FoldForWire.
	Session *settle.SessionFacts
	// Now is the deterministic current moment (YYYY, YYYY-MM, or YYYY-MM-DD)
	// used when Session is nil.
	Now string
	// HubReincluded mirrors settle.FoldForWire's hubReincluded switch when Session is nil.
	HubReincluded bool
	// Lang chooses formatting copy: "" or "zh" (default) for Chinese, "en" for English.
	Lang string
	// MaxBytes caps the rendered Unicode character (UTF-8 rune) length (<= 0 disables the cap),
	// matching the Hub wire protocol's text.maxLength contract for recall and general exits.
	// Citation tails are shortened or dropped first. When the remaining core still
	// exceeds MaxBytes runes, non-protected lines are omitted whole; protected lines
	// compact body text while preserving protected clauses, and confirmed-hard lines
	// run staged compaction so emitted text stays within MaxBytes runes.
	MaxBytes int
	// MaxUTF8Bytes optionally caps the rendered UTF-8 byte length (<= 0 disables the cap)
	// for standing compilation paths whose budget is accounted in UTF-8 bytes.
	// When a line exceeds MaxUTF8Bytes bytes while staying within MaxBytes runes,
	// it is never dropped whole: non-protected lines truncate safely on a rune
	// boundary with a truncation marker, and non-confirmed protected lines reuse
	// the same staged compaction as confirmed-hard lines.
	MaxUTF8Bytes int
	// SuppressUnstatedTail disables citation tails in session-agnostic mode
	// (Session == nil), e.g. when a downstream renderer appends tails itself.
	SuppressUnstatedTail bool
	// KeepHidden keeps items that settle.MatchClaims or settle.FoldForWire
	// marked hidden/no-send (for audit or inspection views).
	KeepHidden bool
	// NoMergeSameBody disables grouping items with identical normalized bodies.
	NoMergeSameBody bool
	// ReadCache optionally supplies a pass-scoped ClaimsReadCache so
	// session-agnostic formatting reuses cached FoldForWire results. Callers
	// must only attach a short-lived cache scoped to one immutable pass.
	ReadCache *ClaimsReadCache
	// FoldForWire optionally overrides session-agnostic folding (used only when
	// Session == nil). When nil, ReadCache.FoldForWire (if ReadCache != nil and
	// item ID is non-empty) or settle.FoldForWire is used.
	FoldForWire func(id string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, now string, hubReincluded bool) settle.WireApplicability
}

// LineResult is the rendered line and audit metadata for one emitted or dropped item/group.
type LineResult struct {
	ID                       string
	MergedIDs                []string
	Lane                     string
	Identity                 Identity
	Prefix                   string
	Body                     string
	BodyKey                  string
	Text                     string
	Dropped                  bool
	DropReason               string
	TailTrimmed              bool
	TailDropped              bool
	Cite                     bool
	Citations                []settle.Citation
	PlaceUnverified          bool
	ActorUnverified          bool
	FallbackReasons          []string
	Inexact                  []string
	Violations               []string
	NoSendReasons            []string
	HardLineCompacted        bool `json:"hard_line_compacted,omitempty"`
	HardLineProtectedTrimmed bool `json:"hard_line_protected_trimmed,omitempty"`
	OmittedProtectedCount    int  `json:"omitted_protected_count,omitempty"`
	MissingCarrierSituation  bool `json:"missing_carrier_situation,omitempty"`
}

// AuditStats summarizes unified line-formatting outcomes for exit audits.
type AuditStats struct {
	Total                        int
	Emitted                      int
	OverBudgetDropped            int
	Hidden                       int
	EmptyDropped                 int
	TailTrimmed                  int
	TailDropped                  int
	MergedGroups                 int
	MergedItems                  int
	FallbackCount                int
	DroppedIDs                   []string
	UserExclusionsOver32         int            `json:"user_exclusions_over_32,omitempty"`
	UserExclusionsOver32IDs      []string       `json:"user_exclusions_over_32_ids,omitempty"`
	FoldInexactByReason          map[string]int `json:"fold_inexact_by_reason,omitempty"`
	UserPartialExclusionByReason map[string]int `json:"user_partial_exclusion_by_reason,omitempty"`
	UserPartialExclusionIDs      []string       `json:"user_partial_exclusion_ids,omitempty"`
	HardLineCompacted            int            `json:"hard_line_compacted,omitempty"`
	OmittedProtectedClauses      int            `json:"omitted_protected_clauses,omitempty"`
	HardProtectedTrimmedIDs      []string       `json:"hard_protected_trimmed_ids,omitempty"`
	MissingCarrierSituationIDs   []string       `json:"missing_carrier_situation_ids,omitempty"`
	OverBudgetHardIDs            []string       `json:"over_budget_hard_ids,omitempty"`
	OverBudgetGuardrailIDs       []string       `json:"over_budget_guardrail_ids,omitempty"`
	OverBudgetPinnedIDs          []string       `json:"over_budget_pinned_identity_ids,omitempty"`
	OverBudgetOtherIDs           []string       `json:"over_budget_other_ids,omitempty"`
}

// Merge adds other's counters and dropped IDs into s.
func (s *AuditStats) Merge(other AuditStats) {
	if s == nil {
		return
	}
	s.Total += other.Total
	s.Emitted += other.Emitted
	s.OverBudgetDropped += other.OverBudgetDropped
	s.Hidden += other.Hidden
	s.EmptyDropped += other.EmptyDropped
	s.TailTrimmed += other.TailTrimmed
	s.TailDropped += other.TailDropped
	s.MergedGroups += other.MergedGroups
	s.MergedItems += other.MergedItems
	s.FallbackCount += other.FallbackCount
	if len(other.DroppedIDs) > 0 {
		s.DroppedIDs = append(s.DroppedIDs, other.DroppedIDs...)
	}
	s.UserExclusionsOver32 += other.UserExclusionsOver32
	if len(other.UserExclusionsOver32IDs) > 0 {
		s.UserExclusionsOver32IDs = append(s.UserExclusionsOver32IDs, other.UserExclusionsOver32IDs...)
	}
	if len(other.FoldInexactByReason) > 0 {
		if s.FoldInexactByReason == nil {
			s.FoldInexactByReason = map[string]int{}
		}
		for k, v := range other.FoldInexactByReason {
			s.FoldInexactByReason[k] += v
		}
	}
	if len(other.UserPartialExclusionByReason) > 0 {
		if s.UserPartialExclusionByReason == nil {
			s.UserPartialExclusionByReason = map[string]int{}
		}
		for k, v := range other.UserPartialExclusionByReason {
			s.UserPartialExclusionByReason[k] += v
		}
	}
	s.UserPartialExclusionIDs = appendUniqueIDs(s.UserPartialExclusionIDs, other.UserPartialExclusionIDs)
	s.HardLineCompacted += other.HardLineCompacted
	s.OmittedProtectedClauses += other.OmittedProtectedClauses
	s.HardProtectedTrimmedIDs = appendUniqueIDs(s.HardProtectedTrimmedIDs, other.HardProtectedTrimmedIDs)
	s.MissingCarrierSituationIDs = appendUniqueIDs(s.MissingCarrierSituationIDs, other.MissingCarrierSituationIDs)
	s.OverBudgetHardIDs = appendUniqueIDs(s.OverBudgetHardIDs, other.OverBudgetHardIDs)
	s.OverBudgetGuardrailIDs = appendUniqueIDs(s.OverBudgetGuardrailIDs, other.OverBudgetGuardrailIDs)
	s.OverBudgetPinnedIDs = appendUniqueIDs(s.OverBudgetPinnedIDs, other.OverBudgetPinnedIDs)
	s.OverBudgetOtherIDs = appendUniqueIDs(s.OverBudgetOtherIDs, other.OverBudgetOtherIDs)
}

func appendUniqueIDs(dst, src []string) []string {
	for _, id := range src {
		if id != "" && !slices.Contains(dst, id) {
			dst = append(dst, id)
		}
	}
	return dst
}

// ClaimsContextForEntry fills entry-derived fields on a base settle.ClaimsContext
// without computing PersonFact (left to settle's own entry-level reading).
func ClaimsContextForEntry(e *entry.Entry, base settle.ClaimsContext) settle.ClaimsContext {
	ctx := base
	if e == nil {
		return ctx
	}
	if ctx.ID == "" {
		ctx.ID = e.ID
	}
	if ctx.Seed == nil {
		ctx.Seed = e.Seed
	}
	return ctx
}

// SideBySidePair records one active contradictory entry pair whose boundary is
// unstated; both entries carry a side-by-side reminder in unified standing lines.
type SideBySidePair struct {
	A    string
	B    string
	Note string
}

// DefaultClaimsReadCacheMaxEntries bounds pass-scoped reading and fold caches
// so long read passes over large states stay bounded in memory.
const (
	DefaultClaimsReadCacheMaxEntries      = 1024
	defaultClaimsReadCacheMaxReadingBytes = 4 << 20
	defaultClaimsReadCacheMaxFoldBytes    = 1 << 20
	defaultClaimsReadCacheMaxMemberBytes  = 3 << 19 // 1.5 MiB
	// DefaultClaimsReadCacheMaxBytes is the combined cap for container-mode
	// reading LRU (4 MiB) + fold LRU (1 MiB) + member leaf cache (1.5 MiB).
	DefaultClaimsReadCacheMaxBytes = defaultClaimsReadCacheMaxReadingBytes + defaultClaimsReadCacheMaxFoldBytes + defaultClaimsReadCacheMaxMemberBytes
)

type claimsLRUNode[K comparable, V any] struct {
	key  K
	val  V
	size int
	prev *claimsLRUNode[K, V]
	next *claimsLRUNode[K, V]
}

type claimsLRU[K comparable, V any] struct {
	maxEntries int
	maxBytes   int
	curBytes   int
	items      map[K]*claimsLRUNode[K, V]
	head       *claimsLRUNode[K, V]
	tail       *claimsLRUNode[K, V]
}

func (l *claimsLRU[K, V]) get(key K) (V, bool) {
	if l.items == nil {
		var zero V
		return zero, false
	}
	node, ok := l.items[key]
	if !ok {
		var zero V
		return zero, false
	}
	l.moveToFront(node)
	return node.val, true
}

func (l *claimsLRU[K, V]) put(key K, val V, size int) {
	if l.maxEntries <= 0 {
		return
	}
	if size < 0 {
		size = 0
	}
	if l.maxBytes > 0 && size > l.maxBytes {
		return
	}
	if l.items == nil {
		l.items = make(map[K]*claimsLRUNode[K, V], min(l.maxEntries, 64))
	}
	if node, ok := l.items[key]; ok {
		l.curBytes += size - node.size
		node.val = val
		node.size = size
		l.moveToFront(node)
		l.evict()
		return
	}
	node := &claimsLRUNode[K, V]{key: key, val: val, size: size}
	l.items[key] = node
	l.curBytes += size
	l.pushFront(node)
	l.evict()
}

func (l *claimsLRU[K, V]) evict() {
	for l.tail != nil && ((l.maxEntries > 0 && len(l.items) > l.maxEntries) || (l.maxBytes > 0 && l.curBytes > l.maxBytes)) {
		old := l.tail
		l.remove(old)
		delete(l.items, old.key)
		l.curBytes -= old.size
	}
}

func (l *claimsLRU[K, V]) clear() {
	l.items = nil
	l.head = nil
	l.tail = nil
	l.curBytes = 0
}

func (l *claimsLRU[K, V]) len() int {
	return len(l.items)
}

func estimateResolvedReadingBytes(rr ResolvedReading) int {
	n := 256 + len(rr.Reading.ID) + len(rr.Reading.NoGroupReason) + len(rr.Reading.Fallback)
	n += len(rr.Reading.MemberWidensDropped) * 32
	n += len(rr.Corrections) * 256
	for i := range rr.Reading.Groups {
		g := &rr.Reading.Groups[i]
		n += 512 + len(g.Group.ID) + len(g.Group.Sit) + len(g.Group.Exc)
		n += len(g.Group.K.Sc)*48 + len(g.Group.SN)*32
		n += len(g.Group.P)*128 + len(g.Group.U)*64
		n += len(g.App.Citations) * 96
		n += (len(g.App.Place.LimitedTo) + len(g.App.Place.UsedAt) + len(g.App.Place.NotApplicableAt) + len(g.App.Place.WidenedTo)) * 128
		n += len(g.App.Place.Basis) * 24
	}
	return n
}

func estimateWireApplicabilityBytes(w settle.WireApplicability) int {
	n := 256 + len(w.NoSendReason)
	n += (len(w.Where.Places) + len(w.Where.Excluded) + len(w.Where.Reincluded) + len(w.ReadingExcluded) + len(w.ReadingReincluded)) * 96
	n += len(w.Who.Executors) * 24
	n += len(w.Deadlines) * 192
	n += (len(w.Inexact) + len(w.Violations)) * 32
	n += len(w.ReincludedParents) * 128
	return n
}

func (l *claimsLRU[K, V]) pushFront(n *claimsLRUNode[K, V]) {
	n.prev = nil
	n.next = l.head
	if l.head != nil {
		l.head.prev = n
	} else {
		l.tail = n
	}
	l.head = n
}

func (l *claimsLRU[K, V]) remove(n *claimsLRUNode[K, V]) {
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

func (l *claimsLRU[K, V]) moveToFront(n *claimsLRUNode[K, V]) {
	if l.head == n {
		return
	}
	l.remove(n)
	l.pushFront(n)
}

func isSharedOrContainerEntries(entries []*entry.Entry) bool {
	liveOrNonNil := 0
	for _, e := range entries {
		if e == nil {
			continue
		}
		liveOrNonNil++
		if liveOrNonNil > 1 || settle.EntryIsMemberContainer(e) {
			return true
		}
	}
	return false
}

const (
	maxClaimsContextDigestEntries = 64
	// smallClaimsDigestInlineLimit is the size threshold at or below which
	// slice/map context digests are computed directly on stack instead of
	// cached by header identity, avoiding stale hits on in-place updates and
	// GC address reuse for small or short-lived collections.
	smallClaimsDigestInlineLimit = 16
)

type stringSliceDigestKey struct {
	first    *string // typed pointer to &ss[0] keeps backing array live while cached
	len      int
	firstVal string
	lastVal  string
}

type cachedStringSliceDigest struct {
	digest [32]byte
	ref    []string // strong reference preventing GC address reuse while cached
}

type aliasMapDigestKey struct {
	ptr     uintptr
	len     int
	corrVer string
}

type cachedAliasMapDigest struct {
	digest [32]byte
	ref    map[string][]settle.CorrectionAlias // strong reference preventing GC address reuse while cached
}

type todoMapDigestKey struct {
	ptr uintptr
	len int
}

type cachedTodoMapDigest struct {
	digest [32]byte
	ref    map[string]string // strong reference preventing GC address reuse while cached
}

// readingDigestBox memoizes the 32-byte fold digest for one immutable cached
// ClaimsReading without retaining any reference to the reading or its Groups
// slice. All clones derived from the same cached reading share one box.
type readingDigestBox struct {
	once   sync.Once
	digest [32]byte
}

func (b *readingDigestBox) get(r settle.ClaimsReading) [32]byte {
	b.once.Do(func() {
		b.digest = settle.ClaimsReadingFoldHash(r)
	})
	return b.digest
}

// corrDigestBox memoizes the 32-byte fold digest for one immutable cached
// []ClaimsCorrection slice without retaining any strong reference to the slice.
type corrDigestBox struct {
	once   sync.Once
	digest [32]byte
}

func (b *corrDigestBox) get(cs []settle.ClaimsCorrection) [32]byte {
	b.once.Do(func() {
		b.digest = settle.ClaimsCorrectionsHash(cs)
	})
	return b.digest
}

type readingFoldDigestKey struct {
	groupsFirst   weak.Pointer[settle.ClaimGroupReading] // weak ref: zero GC retention and immune to GC address reuse (ABA)
	groupsLen     int
	id            string
	noGroupReason string
	fallback      string
	supersede     bool
	firstGroupID  string
	firstAppID    string
	firstPlaceVal settle.TriState
	firstPlaceEx  bool
	firstActorVal settle.TriState
	firstTimeVal  settle.TriState
	lastGroupID   string
	lastAppID     string
	lastPlaceVal  settle.TriState
	lastPlaceEx   bool
	lastActorVal  settle.TriState
	lastTimeVal   settle.TriState
}

type corrFoldDigestKey struct {
	first     weak.Pointer[settle.ClaimsCorrection] // weak ref: zero GC retention and immune to GC address reuse (ABA)
	len       int
	firstRead bool
	firstID   string
	firstAt   string
	firstType settle.ApplicabilityCorrectionType
	firstDim  settle.CorrectionDimension
	firstAll  bool
	lastRead  bool
	lastID    string
	lastAt    string
	lastType  settle.ApplicabilityCorrectionType
	lastDim   settle.CorrectionDimension
	lastAll   bool
}

type cachedResolvedReading struct {
	rr         ResolvedReading
	readingBox *readingDigestBox // shared across clones of this cached reading
	corrBox    *corrDigestBox    // shared across clones when len(Corrections) > 0
}

const maxClaimsFoldDigestEntries = 512

type sourceContextDigestKey struct {
	corrLoaded     bool
	corrVersion    string
	corrLen        int
	corrFirst      *settle.ApplicabilityLogEvent
	corrFirstID    string
	corrFirstAt    string
	corrFirstGroup string
	corrFirstType  settle.ApplicabilityCorrectionType
	corrLastID     string
	corrLastAt     string
	corrLastGroup  string
	corrLastType   settle.ApplicabilityCorrectionType
	corrIdx        *settle.ApplicabilityCorrectionIndex
	aliasDigest    [32]byte
	kpDigest       [32]byte
	msDigest       [32]byte
}

type cachedSourceContextDigest struct {
	sourceDigest [32]byte
	kpDigest     [32]byte
	msDigest     [32]byte
	todoDigest   [32]byte
}

// ClaimsReadCache is a short-lived, pass-scoped, concurrency-safe bounded LRU
// cache for ReadingFromEntriesResolved and FoldForWire results over one
// immutable snapshot. Callers create one per pass, attach it to a pass-local
// ClaimsSource, and discard or Clear it when the pass finishes (never sharing
// across mutating snapshots).
//
// Contract (matching settle.BoundStringSet): callers must not mutate large
// (> 16 elements) slices or maps such as KnownProjects in place while a
// ClaimsReadCache is active, nor mutate elements of returned Reading.Groups
// or Corrections slices in place (clone the slice before modifying, or call
// Clear). Fold digest caching keys on runtime weak pointers to slice backing
// elements plus length and boundary fields under this read-only pass contract,
// so fold digest entries never retain evicted readings or bypass byte budgets.
type ClaimsReadCache struct {
	mu             sync.Mutex
	maxEntries     int
	containersOnly bool
	leases         int
	clearPending   bool
	readings       claimsLRU[[32]byte, cachedResolvedReading]
	folds          claimsLRU[[32]byte, settle.WireApplicability]
	members        *settle.MemberReadCache

	digestMu           sync.RWMutex
	lastSrcValid       bool
	lastSrcKey         sourceContextDigestKey
	lastSrcVal         [32]byte
	srcDigests         map[sourceContextDigestKey][32]byte
	sliceDigests       map[stringSliceDigestKey]cachedStringSliceDigest
	aliasDigests       map[aliasMapDigestKey]cachedAliasMapDigest
	todoDigests        map[todoMapDigestKey]cachedTodoMapDigest
	readingFoldDigests map[readingFoldDigestKey]*readingDigestBox
	corrFoldDigests    map[corrFoldDigestKey]*corrDigestBox
}

// NewClaimsReadCache constructs a bounded pass-scoped LRU ClaimsReadCache.
// Non-hot callers using NewClaimsReadCache leave the member leaf cache disabled.
// maxEntries <= 0 uses DefaultClaimsReadCacheMaxEntries.
func NewClaimsReadCache(maxEntries int) *ClaimsReadCache {
	if maxEntries <= 0 {
		maxEntries = DefaultClaimsReadCacheMaxEntries
	}
	return &ClaimsReadCache{
		maxEntries: maxEntries,
		readings:   claimsLRU[[32]byte, cachedResolvedReading]{maxEntries: maxEntries},
		folds:      claimsLRU[[32]byte, settle.WireApplicability]{maxEntries: maxEntries},
	}
}

// NewContainerClaimsReadCache constructs a bounded pass-scoped LRU
// ClaimsReadCache restricted to shared multi-entry carriers and member
// containers (len(entries) > 1 or EntryIsMemberContainer, and multi-group wire
// folds), capped by both entry count (<= DefaultClaimsReadCacheMaxEntries) and
// estimated heap bytes (<= DefaultClaimsReadCacheMaxBytes) so large multi-group
// containers cannot spike transient live heap. Its resident-only member leaf
// cache scales proportionally with maxEntries (e.g. 128 -> <= 256 entries /
// 512 KiB; 1024 -> <= 2048 entries / 1.5 MiB). maxEntries <= 0 uses
// DefaultClaimsReadCacheMaxEntries.
func NewContainerClaimsReadCache(maxEntries int) *ClaimsReadCache {
	if maxEntries <= 0 {
		maxEntries = DefaultClaimsReadCacheMaxEntries
	}
	if maxEntries > DefaultClaimsReadCacheMaxEntries {
		maxEntries = DefaultClaimsReadCacheMaxEntries
	}
	return newClaimsReadCacheWithBudget(maxEntries, defaultClaimsReadCacheMaxReadingBytes, defaultClaimsReadCacheMaxFoldBytes, true)
}

func newClaimsReadCacheWithBudget(maxEntries, maxReadingBytes, maxFoldBytes int, containersOnly bool) *ClaimsReadCache {
	c := NewClaimsReadCache(maxEntries)
	c.containersOnly = containersOnly
	c.readings.maxBytes = maxReadingBytes
	c.folds.maxBytes = maxFoldBytes
	if containersOnly {
		memberEntries := min(settle.DefaultMemberReadCacheMaxEntries, maxEntries*2)
		memberBytes := min(defaultClaimsReadCacheMaxMemberBytes, memberEntries*2048)
		c.members = settle.NewMemberReadCache(memberEntries, memberBytes)
	}
	return c
}

// Retain increments the external lease count on c so a detached background
// builder can safely share c even if the initiating caller cancels and invokes
// Clear early. Callers must invoke the returned release function (safe to call
// multiple times); when the final lease releases after Clear was requested, c
// clears immediately so no transient state is retained across requests.
func (c *ClaimsReadCache) Retain() func() {
	if c == nil {
		return func() {}
	}
	c.mu.Lock()
	c.leases++
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			if c.leases > 0 {
				c.leases--
			}
			shouldClear := c.leases == 0 && c.clearPending
			if shouldClear {
				c.clearPending = false
				c.clearDataLocked()
			}
			c.mu.Unlock()
			if shouldClear {
				c.clearDigests()
			}
		})
	}
}

func (c *ClaimsReadCache) clearDataLocked() {
	c.readings.clear()
	c.folds.clear()
	if c.members != nil {
		c.members.Clear()
	}
}

func (c *ClaimsReadCache) clearDigests() {
	c.digestMu.Lock()
	c.lastSrcValid = false
	c.lastSrcKey = sourceContextDigestKey{}
	c.lastSrcVal = [32]byte{}
	c.srcDigests = nil
	c.sliceDigests = nil
	c.aliasDigests = nil
	c.todoDigests = nil
	c.readingFoldDigests = nil
	c.corrFoldDigests = nil
	c.digestMu.Unlock()
}

// MemberStats reports the current entry count and estimated bytes held in c's
// bounded sub-member reading cache.
func (c *ClaimsReadCache) MemberStats() (entries, bytes int) {
	if c == nil || c.members == nil {
		return 0, 0
	}
	return c.members.Len(), c.members.Bytes()
}

// MemberLimits reports the configured entry-count and byte caps of c's bounded
// sub-member reading cache (0, 0 when disabled).
func (c *ClaimsReadCache) MemberLimits() (maxEntries, maxBytes int) {
	if c == nil || c.members == nil {
		return 0, 0
	}
	return c.members.Limits()
}

// Bytes reports the current estimated heap bytes held by cached readings and
// folds in c.
func (c *ClaimsReadCache) Bytes() (readingsBytes, foldsBytes int) {
	if c == nil {
		return 0, 0
	}
	c.mu.Lock()
	readingsBytes = c.readings.curBytes
	foldsBytes = c.folds.curBytes
	c.mu.Unlock()
	return readingsBytes, foldsBytes
}

// Clear drops all cached readings and folds so callers can reclaim transient
// memory or invalidate after a mutation. If active Retain leases exist, the
// clear is deferred until the final lease is released.
func (c *ClaimsReadCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.leases > 0 {
		c.clearPending = true
		c.mu.Unlock()
		return
	}
	c.clearPending = false
	c.clearDataLocked()
	c.mu.Unlock()
	c.clearDigests()
}

// Len reports the number of cached readings and folded wire blocks held by c.
func (c *ClaimsReadCache) Len() (readings, folds int) {
	if c == nil {
		return 0, 0
	}
	c.mu.Lock()
	readings = c.readings.len()
	folds = c.folds.len()
	c.mu.Unlock()
	return readings, folds
}

var emptyCacheCollectionDigest = sha256.Sum256([]byte("0;"))

func appendCacheKeyStr(b []byte, s string) []byte {
	b = strconv.AppendInt(b, int64(len(s)), 10)
	b = append(b, ':')
	b = append(b, s...)
	return append(b, ';')
}

func appendCacheKeyBool(b []byte, v bool) []byte {
	if v {
		return append(b, '1', ';')
	}
	return append(b, '0', ';')
}

func appendCacheKeyInt(b []byte, v int) []byte {
	b = strconv.AppendInt(b, int64(v), 10)
	return append(b, ';')
}

func appendCacheKeyUintptr(b []byte, v uintptr) []byte {
	b = strconv.AppendUint(b, uint64(v), 16)
	return append(b, ';')
}

func computeTrimmedStringsDigest(ss []string) [32]byte {
	if len(ss) == 0 {
		return emptyCacheCollectionDigest
	}
	var h hash.Hash
	var scratch [512]byte
	buf := appendCacheKeyInt(scratch[:0], len(ss))
	flush := func() {
		if len(buf) > 0 {
			if h == nil {
				h = sha256.New()
			}
			_, _ = h.Write(buf)
			buf = buf[:0]
		}
	}
	for _, s := range ss {
		ts := strings.TrimSpace(s)
		if len(buf)+len(ts)+24 > cap(buf) {
			flush()
		}
		if len(ts)+24 > cap(buf) {
			if h == nil {
				h = sha256.New()
			}
			var hdr [24]byte
			hb := strconv.AppendInt(hdr[:0], int64(len(ts)), 10)
			hb = append(hb, ':')
			_, _ = h.Write(hb)
			_, _ = h.Write([]byte(ts))
			_, _ = h.Write([]byte{';'})
			continue
		}
		buf = appendCacheKeyStr(buf, ts)
	}
	if h == nil {
		return sha256.Sum256(buf)
	}
	flush()
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func computeCarrierAliasesDigest(aliases map[string][]settle.CorrectionAlias) [32]byte {
	if len(aliases) == 0 {
		return emptyCacheCollectionDigest
	}
	var keyBuf [smallClaimsDigestInlineLimit]string
	var keys []string
	if len(aliases) <= len(keyBuf) {
		keys = keyBuf[:0]
	} else {
		keys = make([]string, 0, len(aliases))
	}
	for k := range aliases {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var h hash.Hash
	var scratch [512]byte
	buf := appendCacheKeyInt(scratch[:0], len(aliases))
	flush := func() {
		if len(buf) > 0 {
			if h == nil {
				h = sha256.New()
			}
			_, _ = h.Write(buf)
			buf = buf[:0]
		}
	}
	writeStr := func(s string) {
		if len(buf)+len(s)+24 > cap(buf) {
			flush()
		}
		if len(s)+24 > cap(buf) {
			if h == nil {
				h = sha256.New()
			}
			var hdr [24]byte
			hb := strconv.AppendInt(hdr[:0], int64(len(s)), 10)
			hb = append(hb, ':')
			_, _ = h.Write(hb)
			_, _ = h.Write([]byte(s))
			_, _ = h.Write([]byte{';'})
			return
		}
		buf = appendCacheKeyStr(buf, s)
	}
	for _, k := range keys {
		writeStr(k)
		list := aliases[k]
		if len(buf)+24 > cap(buf) {
			flush()
		}
		buf = appendCacheKeyInt(buf, len(list))
		for _, a := range list {
			writeStr(a.From)
			writeStr(string(a.Kind))
		}
	}
	if h == nil {
		return sha256.Sum256(buf)
	}
	flush()
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func computeTodoClosedDigest(todoClosed map[string]string) [32]byte {
	if len(todoClosed) == 0 {
		return emptyCacheCollectionDigest
	}
	var keyBuf [smallClaimsDigestInlineLimit]string
	var keys []string
	if len(todoClosed) <= len(keyBuf) {
		keys = keyBuf[:0]
	} else {
		keys = make([]string, 0, len(todoClosed))
	}
	for k := range todoClosed {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var h hash.Hash
	var scratch [512]byte
	buf := appendCacheKeyInt(scratch[:0], len(todoClosed))
	flush := func() {
		if len(buf) > 0 {
			if h == nil {
				h = sha256.New()
			}
			_, _ = h.Write(buf)
			buf = buf[:0]
		}
	}
	writeStr := func(s string) {
		if len(buf)+len(s)+24 > cap(buf) {
			flush()
		}
		if len(s)+24 > cap(buf) {
			if h == nil {
				h = sha256.New()
			}
			var hdr [24]byte
			hb := strconv.AppendInt(hdr[:0], int64(len(s)), 10)
			hb = append(hb, ':')
			_, _ = h.Write(hb)
			_, _ = h.Write([]byte(s))
			_, _ = h.Write([]byte{';'})
			return
		}
		buf = appendCacheKeyStr(buf, s)
	}
	for _, k := range keys {
		writeStr(k)
		writeStr(todoClosed[k])
	}
	if h == nil {
		return sha256.Sum256(buf)
	}
	flush()
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func makeStringSliceDigestKey(ss []string) stringSliceDigestKey {
	if len(ss) == 0 {
		return stringSliceDigestKey{}
	}
	return stringSliceDigestKey{
		first:    &ss[0],
		len:      len(ss),
		firstVal: ss[0],
		lastVal:  ss[len(ss)-1],
	}
}

func makeSourceContextDigestKey(src *ClaimsSource, aliasDigest, kpDigest, msDigest [32]byte) sourceContextDigestKey {
	if src == nil {
		return sourceContextDigestKey{
			aliasDigest: aliasDigest,
			kpDigest:    kpDigest,
			msDigest:    msDigest,
		}
	}
	k := sourceContextDigestKey{
		corrLoaded:  src.CorrectionsLoaded,
		corrVersion: src.CorrectionsVersion,
		corrLen:     len(src.Corrections),
		aliasDigest: aliasDigest,
		kpDigest:    kpDigest,
		msDigest:    msDigest,
	}
	if src.CorrectionsLoaded && src.CorrectionsVersion == "" {
		if len(src.Corrections) > 0 {
			k.corrFirst = &src.Corrections[0]
			first := src.Corrections[0]
			last := src.Corrections[len(src.Corrections)-1]
			k.corrFirstID = first.ID
			k.corrFirstAt = first.At
			k.corrFirstGroup = first.Group
			k.corrFirstType = first.Type
			k.corrLastID = last.ID
			k.corrLastAt = last.At
			k.corrLastGroup = last.Group
			k.corrLastType = last.Type
		} else if src.CorrectionIndex != nil {
			k.corrIdx = src.CorrectionIndex
		}
	}
	return k
}

func (c *ClaimsReadCache) trimmedStringsDigest(ss []string) [32]byte {
	if len(ss) == 0 {
		return emptyCacheCollectionDigest
	}
	if c == nil || len(ss) <= smallClaimsDigestInlineLimit {
		return computeTrimmedStringsDigest(ss)
	}
	k := makeStringSliceDigestKey(ss)
	c.digestMu.RLock()
	if entry, ok := c.sliceDigests[k]; ok {
		c.digestMu.RUnlock()
		return entry.digest
	}
	c.digestMu.RUnlock()

	d := computeTrimmedStringsDigest(ss)
	c.digestMu.Lock()
	if c.sliceDigests == nil || len(c.sliceDigests) >= maxClaimsContextDigestEntries {
		c.sliceDigests = make(map[stringSliceDigestKey]cachedStringSliceDigest, 8)
	}
	c.sliceDigests[k] = cachedStringSliceDigest{digest: d, ref: ss}
	c.digestMu.Unlock()
	return d
}

func (c *ClaimsReadCache) carrierAliasesDigest(aliases map[string][]settle.CorrectionAlias, corrVer string) [32]byte {
	if len(aliases) == 0 {
		return emptyCacheCollectionDigest
	}
	if c == nil || len(aliases) <= smallClaimsDigestInlineLimit {
		return computeCarrierAliasesDigest(aliases)
	}
	k := aliasMapDigestKey{
		ptr:     reflect.ValueOf(aliases).Pointer(),
		len:     len(aliases),
		corrVer: corrVer,
	}
	c.digestMu.RLock()
	if entry, ok := c.aliasDigests[k]; ok {
		c.digestMu.RUnlock()
		return entry.digest
	}
	c.digestMu.RUnlock()

	d := computeCarrierAliasesDigest(aliases)
	c.digestMu.Lock()
	if c.aliasDigests == nil || len(c.aliasDigests) >= maxClaimsContextDigestEntries {
		c.aliasDigests = make(map[aliasMapDigestKey]cachedAliasMapDigest, 8)
	}
	c.aliasDigests[k] = cachedAliasMapDigest{digest: d, ref: aliases}
	c.digestMu.Unlock()
	return d
}

func (c *ClaimsReadCache) todoClosedDigest(todoClosed map[string]string) [32]byte {
	if len(todoClosed) == 0 {
		return emptyCacheCollectionDigest
	}
	if c == nil || len(todoClosed) <= smallClaimsDigestInlineLimit {
		return computeTodoClosedDigest(todoClosed)
	}
	k := todoMapDigestKey{
		ptr: reflect.ValueOf(todoClosed).Pointer(),
		len: len(todoClosed),
	}
	c.digestMu.RLock()
	if entry, ok := c.todoDigests[k]; ok {
		c.digestMu.RUnlock()
		return entry.digest
	}
	c.digestMu.RUnlock()

	d := computeTodoClosedDigest(todoClosed)
	c.digestMu.Lock()
	if c.todoDigests == nil || len(c.todoDigests) >= maxClaimsContextDigestEntries {
		c.todoDigests = make(map[todoMapDigestKey]cachedTodoMapDigest, 8)
	}
	c.todoDigests[k] = cachedTodoMapDigest{digest: d, ref: todoClosed}
	c.digestMu.Unlock()
	return d
}

func memberCacheCtxDigest(rc *ClaimsReadCache, knownProjects, mainSpaceNames []string, todoClosed map[string]string) [32]byte {
	kp := rc.trimmedStringsDigest(knownProjects)
	ms := rc.trimmedStringsDigest(mainSpaceNames)
	td := rc.todoClosedDigest(todoClosed)
	var buf [96]byte
	copy(buf[0:32], kp[:])
	copy(buf[32:64], ms[:])
	copy(buf[64:96], td[:])
	return sha256.Sum256(buf[:])
}

func (c *ClaimsReadCache) sourceContextDigest(src *ClaimsSource) cachedSourceContextDigest {
	var (
		kpDigest    = emptyCacheCollectionDigest
		msDigest    = emptyCacheCollectionDigest
		aliasDigest = emptyCacheCollectionDigest
		todoDigest  = emptyCacheCollectionDigest
	)
	if src != nil {
		kpDigest = c.trimmedStringsDigest(src.KnownProjects)
		msDigest = c.trimmedStringsDigest(src.MainSpaceNames)
		aliasDigest = c.carrierAliasesDigest(src.CarrierAliases, src.CorrectionsVersion)
		todoDigest = c.todoClosedDigest(src.TodoClosed)
	}
	sKey := makeSourceContextDigestKey(src, aliasDigest, kpDigest, msDigest)
	if c != nil {
		c.digestMu.RLock()
		if c.lastSrcValid && c.lastSrcKey == sKey {
			srcDigest := c.lastSrcVal
			c.digestMu.RUnlock()
			return cachedSourceContextDigest{
				sourceDigest: srcDigest,
				kpDigest:     kpDigest,
				msDigest:     msDigest,
				todoDigest:   todoDigest,
			}
		}
		if srcDigest, ok := c.srcDigests[sKey]; ok {
			c.digestMu.RUnlock()
			return cachedSourceContextDigest{
				sourceDigest: srcDigest,
				kpDigest:     kpDigest,
				msDigest:     msDigest,
				todoDigest:   todoDigest,
			}
		}
		c.digestMu.RUnlock()
	}

	var scratch [512]byte
	b := scratch[:0]
	if src != nil {
		b = appendCacheKeyBool(b, src.CorrectionsLoaded)
		b = appendCacheKeyStr(b, src.CorrectionsVersion)
		b = appendCacheKeyInt(b, len(src.Corrections))
		if src.CorrectionsLoaded && src.CorrectionsVersion == "" {
			if len(src.Corrections) > 0 {
				b = appendCacheKeyUintptr(b, reflect.ValueOf(src.Corrections).Pointer())
				b = appendCacheKeyStr(b, sKey.corrFirstID)
				b = appendCacheKeyStr(b, sKey.corrFirstAt)
				b = appendCacheKeyStr(b, sKey.corrFirstGroup)
				b = appendCacheKeyStr(b, string(sKey.corrFirstType))
				b = appendCacheKeyStr(b, sKey.corrLastID)
				b = appendCacheKeyStr(b, sKey.corrLastAt)
				b = appendCacheKeyStr(b, sKey.corrLastGroup)
				b = appendCacheKeyStr(b, string(sKey.corrLastType))
			} else if src.CorrectionIndex != nil {
				b = appendCacheKeyUintptr(b, reflect.ValueOf(src.CorrectionIndex).Pointer())
			}
		}
	}
	b = append(b, aliasDigest[:]...)
	b = append(b, kpDigest[:]...)
	b = append(b, msDigest[:]...)

	srcDigest := sha256.Sum256(b)
	if c != nil {
		c.digestMu.Lock()
		if c.srcDigests == nil || len(c.srcDigests) >= maxClaimsContextDigestEntries {
			c.srcDigests = make(map[sourceContextDigestKey][32]byte, 8)
		}
		c.srcDigests[sKey] = srcDigest
		c.lastSrcKey = sKey
		c.lastSrcVal = srcDigest
		c.lastSrcValid = true
		c.digestMu.Unlock()
	}
	return cachedSourceContextDigest{
		sourceDigest: srcDigest,
		kpDigest:     kpDigest,
		msDigest:     msDigest,
		todoDigest:   todoDigest,
	}
}

func trimResolvedReadingInput(rr ResolvedReading) ResolvedReading {
	if len(rr.Reading.Groups) == 0 {
		return rr
	}
	groups := make([]settle.ClaimGroupReading, len(rr.Reading.Groups))
	for i, g := range rr.Reading.Groups {
		g.Input = settle.ApplicabilityInput{
			PersonFact:       g.Input.PersonFact,
			MainSpaceNames:   g.Input.MainSpaceNames,
			MainSpaceNameSet: g.Input.MainSpaceNameSet,
		}
		groups[i] = g
	}
	rr.Reading.Groups = groups
	return rr
}

func cloneResolvedReading(rr ResolvedReading) ResolvedReading {
	if rr.Reading.Groups != nil {
		groups := make([]settle.ClaimGroupReading, len(rr.Reading.Groups))
		for i, g := range rr.Reading.Groups {
			g.Input = settle.ApplicabilityInput{
				PersonFact:       g.Input.PersonFact,
				MainSpaceNames:   g.Input.MainSpaceNames,
				MainSpaceNameSet: g.Input.MainSpaceNameSet,
			}
			groups[i] = g
		}
		rr.Reading.Groups = groups
	}
	if rr.Reading.MemberWidensDropped != nil {
		rr.Reading.MemberWidensDropped = slices.Clone(rr.Reading.MemberWidensDropped)
	}
	if rr.Corrections != nil {
		corrs := make([]settle.ClaimsCorrection, len(rr.Corrections))
		for i, c := range rr.Corrections {
			if c.Event.Place != nil {
				p := *c.Event.Place
				c.Event.Place = &p
			}
			corrs[i] = c
		}
		rr.Corrections = corrs
	}
	return rr
}

func cloneWireWhen(w settle.WireWhen) settle.WireWhen {
	if w.End != nil {
		end := *w.End
		w.End = &end
	}
	return w
}

func cloneWireApplicability(w settle.WireApplicability) settle.WireApplicability {
	w.Where.Places = slices.Clone(w.Where.Places)
	w.Where.Excluded = slices.Clone(w.Where.Excluded)
	w.Where.Reincluded = slices.Clone(w.Where.Reincluded)
	w.Who.Executors = slices.Clone(w.Who.Executors)
	w.When = cloneWireWhen(w.When)
	if w.Deadlines != nil {
		dl := make([]settle.WireDeadline, len(w.Deadlines))
		for i, d := range w.Deadlines {
			d.When = cloneWireWhen(d.When)
			dl[i] = d
		}
		w.Deadlines = dl
	}
	w.Inexact = slices.Clone(w.Inexact)
	w.Violations = slices.Clone(w.Violations)
	w.ReadingExcluded = slices.Clone(w.ReadingExcluded)
	w.ReadingReincluded = slices.Clone(w.ReadingReincluded)
	if w.ReincludedParents != nil {
		rp := make([]settle.WireReincludeParent, len(w.ReincludedParents))
		for i, p := range w.ReincludedParents {
			p.Excluded = slices.Clone(p.Excluded)
			rp[i] = p
		}
		w.ReincludedParents = rp
	}
	return w
}

func makeReadingFoldDigestKey(r settle.ClaimsReading) readingFoldDigestKey {
	first := &r.Groups[0]
	last := &r.Groups[len(r.Groups)-1]
	return readingFoldDigestKey{
		groupsFirst:   weak.Make(first),
		groupsLen:     len(r.Groups),
		id:            r.ID,
		noGroupReason: r.NoGroupReason,
		fallback:      r.Fallback,
		supersede:     r.SupersedeEnabled(),
		firstGroupID:  first.Group.ID,
		firstAppID:    first.App.ID,
		firstPlaceVal: first.App.Place.Value,
		firstPlaceEx:  first.App.Place.ExcludeAll,
		firstActorVal: first.App.Actor.Value,
		firstTimeVal:  first.App.Time.Value,
		lastGroupID:   last.Group.ID,
		lastAppID:     last.App.ID,
		lastPlaceVal:  last.App.Place.Value,
		lastPlaceEx:   last.App.Place.ExcludeAll,
		lastActorVal:  last.App.Actor.Value,
		lastTimeVal:   last.App.Time.Value,
	}
}

func makeCorrFoldDigestKey(cs []settle.ClaimsCorrection) corrFoldDigestKey {
	first := &cs[0]
	last := &cs[len(cs)-1]
	return corrFoldDigestKey{
		first:     weak.Make(first),
		len:       len(cs),
		firstRead: first.Reading,
		firstID:   first.Event.ID,
		firstAt:   first.Event.At,
		firstType: first.Event.Type,
		firstDim:  first.Event.Dimension,
		firstAll:  first.Event.All,
		lastRead:  last.Reading,
		lastID:    last.Event.ID,
		lastAt:    last.Event.At,
		lastType:  last.Event.Type,
		lastDim:   last.Event.Dimension,
		lastAll:   last.Event.All,
	}
}

func (c *ClaimsReadCache) ensureReadingFoldDigestsCapLocked() {
	if c.readingFoldDigests == nil {
		c.readingFoldDigests = make(map[readingFoldDigestKey]*readingDigestBox, 16)
		return
	}
	if len(c.readingFoldDigests) < maxClaimsFoldDigestEntries {
		return
	}
	for k := range c.readingFoldDigests {
		if k.groupsFirst.Value() == nil {
			delete(c.readingFoldDigests, k)
		}
	}
	if len(c.readingFoldDigests) >= maxClaimsFoldDigestEntries {
		c.readingFoldDigests = make(map[readingFoldDigestKey]*readingDigestBox, 16)
	}
}

func (c *ClaimsReadCache) ensureCorrFoldDigestsCapLocked() {
	if c.corrFoldDigests == nil {
		c.corrFoldDigests = make(map[corrFoldDigestKey]*corrDigestBox, 16)
		return
	}
	if len(c.corrFoldDigests) < maxClaimsFoldDigestEntries {
		return
	}
	for k := range c.corrFoldDigests {
		if k.first.Value() == nil {
			delete(c.corrFoldDigests, k)
		}
	}
	if len(c.corrFoldDigests) >= maxClaimsFoldDigestEntries {
		c.corrFoldDigests = make(map[corrFoldDigestKey]*corrDigestBox, 16)
	}
}

func (c *ClaimsReadCache) bindResolvedReadingDigests(rr ResolvedReading, readingBox *readingDigestBox, corrBox *corrDigestBox) {
	if c == nil {
		return
	}
	bindReading := readingBox != nil && len(rr.Reading.Groups) > 1
	bindCorr := corrBox != nil && len(rr.Corrections) > 0
	if !bindReading && !bindCorr {
		return
	}
	var rk readingFoldDigestKey
	if bindReading {
		rk = makeReadingFoldDigestKey(rr.Reading)
	}
	var ck corrFoldDigestKey
	if bindCorr {
		ck = makeCorrFoldDigestKey(rr.Corrections)
	}
	c.digestMu.Lock()
	if bindReading {
		c.ensureReadingFoldDigestsCapLocked()
		c.readingFoldDigests[rk] = readingBox
	}
	if bindCorr {
		c.ensureCorrFoldDigestsCapLocked()
		c.corrFoldDigests[ck] = corrBox
	}
	c.digestMu.Unlock()
}

func (c *ClaimsReadCache) readingFoldHash(r settle.ClaimsReading) [32]byte {
	if c == nil || len(r.Groups) <= 1 {
		return settle.ClaimsReadingFoldHash(r)
	}
	k := makeReadingFoldDigestKey(r)
	c.digestMu.RLock()
	if box, ok := c.readingFoldDigests[k]; ok {
		c.digestMu.RUnlock()
		return box.get(r)
	}
	c.digestMu.RUnlock()

	d := settle.ClaimsReadingFoldHash(r)
	box := &readingDigestBox{digest: d}
	box.once.Do(func() {})
	c.digestMu.Lock()
	c.ensureReadingFoldDigestsCapLocked()
	if existing, ok := c.readingFoldDigests[k]; ok {
		c.digestMu.Unlock()
		return existing.get(r)
	}
	c.readingFoldDigests[k] = box
	c.digestMu.Unlock()
	return d
}

func (c *ClaimsReadCache) correctionsFoldHash(corrections []settle.ClaimsCorrection) [32]byte {
	if len(corrections) == 0 {
		return settle.ClaimsCorrectionsHash(nil)
	}
	if c == nil {
		return settle.ClaimsCorrectionsHash(corrections)
	}
	k := makeCorrFoldDigestKey(corrections)
	c.digestMu.RLock()
	if box, ok := c.corrFoldDigests[k]; ok {
		c.digestMu.RUnlock()
		return box.get(corrections)
	}
	c.digestMu.RUnlock()

	d := settle.ClaimsCorrectionsHash(corrections)
	box := &corrDigestBox{digest: d}
	box.once.Do(func() {})
	c.digestMu.Lock()
	c.ensureCorrFoldDigestsCapLocked()
	if existing, ok := c.corrFoldDigests[k]; ok {
		c.digestMu.Unlock()
		return existing.get(corrections)
	}
	c.corrFoldDigests[k] = box
	c.digestMu.Unlock()
	return d
}

func (c *ClaimsReadCache) claimsFoldCacheKey(cacheID string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, now string, hubReincluded bool) [32]byte {
	var stackBuf [256]byte
	b := stackBuf[:0]
	b = appendCacheKeyStr(b, cacheID)
	b = appendCacheKeyStr(b, strings.TrimSpace(now))
	// hubReincluded only affects foldExcluded, which returns immediately when len(corrections) == 0.
	b = appendCacheKeyBool(b, hubReincluded && len(corrections) > 0)
	rh := c.readingFoldHash(r)
	b = append(b, rh[:]...)
	ch := c.correctionsFoldHash(corrections)
	b = append(b, ch[:]...)
	return sha256.Sum256(b)
}

// FoldForWire folds r at now using c when non-nil and cacheID is non-empty,
// falling back directly to settle.FoldForWire otherwise.
func (c *ClaimsReadCache) FoldForWire(cacheID string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, now string, hubReincluded bool) settle.WireApplicability {
	w, _ := c.FoldForWireWithHit(cacheID, r, corrections, now, hubReincluded)
	return w
}

// FoldForWireWithHit folds r at now using c when non-nil and cacheID is
// non-empty, reporting whether the result came from the cache.
func (c *ClaimsReadCache) FoldForWireWithHit(cacheID string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, now string, hubReincluded bool) (settle.WireApplicability, bool) {
	if c == nil || cacheID == "" {
		return settle.FoldForWire(r, corrections, now, hubReincluded), false
	}
	if c.containersOnly && len(r.Groups) <= 1 {
		return settle.FoldForWire(r, corrections, now, hubReincluded), false
	}
	key := c.claimsFoldCacheKey(cacheID, r, corrections, now, hubReincluded)

	c.mu.Lock()
	if w, ok := c.folds.get(key); ok {
		c.mu.Unlock()
		return cloneWireApplicability(w), true
	}
	c.mu.Unlock()

	w := settle.FoldForWire(r, corrections, now, hubReincluded)

	cloned := cloneWireApplicability(w)
	sz := estimateWireApplicabilityBytes(cloned)
	c.mu.Lock()
	c.folds.put(key, cloned, sz)
	c.mu.Unlock()
	return w, false
}

// FoldForWireCached folds r through src.ReadCache when attached, and falls
// back directly to settle.FoldForWire when src or src.ReadCache is nil.
func FoldForWireCached(src *ClaimsSource, cacheID string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, now string, hubReincluded bool) settle.WireApplicability {
	if src == nil || src.ReadCache == nil {
		return settle.FoldForWire(r, corrections, now, hubReincluded)
	}
	return src.ReadCache.FoldForWire(cacheID, r, corrections, now, hubReincluded)
}

func claimsReadingCacheKey(src *ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext) ([32]byte, bool) {
	if base.Seed != nil || len(entries) == 0 {
		return [32]byte{}, false
	}
	var rc *ClaimsReadCache
	if src != nil {
		rc = src.ReadCache
	}
	srcCtx := rc.sourceContextDigest(src)

	baseKPDigest := srcCtx.kpDigest
	if len(base.KnownProjects) > 0 && (src == nil || !sameStringSliceHeader(base.KnownProjects, src.KnownProjects)) {
		baseKPDigest = rc.trimmedStringsDigest(base.KnownProjects)
	}
	baseMSDigest := srcCtx.msDigest
	if len(base.MainSpaceNames) > 0 && (src == nil || !sameStringSliceHeader(base.MainSpaceNames, src.MainSpaceNames)) {
		baseMSDigest = rc.trimmedStringsDigest(base.MainSpaceNames)
	}
	effTodoDigest := srcCtx.todoDigest
	if len(base.TodoClosed) > 0 {
		if src != nil && len(base.TodoClosed) == len(src.TodoClosed) &&
			reflect.ValueOf(base.TodoClosed).Pointer() == reflect.ValueOf(src.TodoClosed).Pointer() {
			effTodoDigest = srcCtx.todoDigest
		} else {
			effTodoDigest = rc.todoClosedDigest(base.TodoClosed)
		}
	}

	trimmedID := strings.TrimSpace(id)
	effBaseID := ""
	if trimmedID == "" {
		effBaseID = strings.TrimSpace(base.ID)
	}

	var stackBuf [512]byte
	b := stackBuf[:0]
	b = append(b, srcCtx.sourceDigest[:]...)
	b = appendCacheKeyStr(b, trimmedID)
	b = appendCacheKeyStr(b, effBaseID)
	b = appendCacheKeyBool(b, base.PersonFact)
	b = append(b, baseKPDigest[:]...)
	b = append(b, baseMSDigest[:]...)
	b = append(b, effTodoDigest[:]...)
	nonNil := 0
	for _, e := range entries {
		if e == nil {
			continue
		}
		eid := strings.TrimSpace(e.ID)
		if eid == "" {
			return [32]byte{}, false
		}
		b = appendCacheKeyStr(b, eid)
		b = appendCacheKeyStr(b, string(e.Status))
		b = appendCacheKeyStr(b, strings.TrimSpace(e.MergedInto))
		b = appendCacheKeyBool(b, e.Deleted)
		b = appendCacheKeyStr(b, strings.TrimSpace(e.ValidFrom))
		b = appendCacheKeyStr(b, strings.TrimSpace(e.ValidTo))
		b = appendCacheKeyInt(b, len(e.Verdicts))
		if n := len(e.Verdicts); n > 0 {
			b = appendCacheKeyStr(b, e.Verdicts[n-1].Mark)
		}
		b = appendCacheKeyInt(b, len(e.Scopes))
		b = appendCacheKeyInt(b, len(e.Members))
		if len(e.Members) > 0 {
			b = appendCacheKeyUintptr(b, reflect.ValueOf(e.Members).Pointer())
		}
		evLen := len(e.Evidence)
		if src != nil && src.EntryEvidenceCount != nil {
			evLen = src.EntryEvidenceCount(e)
		}
		b = appendCacheKeyInt(b, evLen)
		b = appendCacheKeyUintptr(b, reflect.ValueOf(e.Claims).Pointer())
		if e.Claims != nil {
			b = appendCacheKeyInt(b, e.Claims.V)
			b = appendCacheKeyStr(b, e.Claims.Seen)
			b = appendCacheKeyInt(b, len(e.Claims.G))
		}
		b = appendCacheKeyUintptr(b, reflect.ValueOf(e.MemberSummary).Pointer())
		if e.MemberSummary != nil {
			b = appendCacheKeyInt(b, e.MemberSummary.ColdClaimsVersion)
			b = appendCacheKeyInt(b, len(e.MemberSummary.ColdClaims))
		} else if src != nil && src.MemberSummaryMeta != nil {
			ver, cnt := src.MemberSummaryMeta(e)
			b = appendCacheKeyInt(b, ver)
			b = appendCacheKeyInt(b, cnt)
		}
		nonNil++
	}
	if nonNil == 0 {
		return [32]byte{}, false
	}
	b = appendCacheKeyInt(b, nonNil)
	return sha256.Sum256(b), true
}

// ClaimsSource supplies explicit per-entry claims resolution inputs when
// claims_read is "on": the resolved mode for this request/pass snapshot, a
// state entry lookup for two-level member expansion, the append-only
// applicability-corrections log (plus an optional O(1) group-keyed index built
// once per snapshot/pass), the same-text group key function, known project
// names, deployment main space names, closed to-do dates, and optional active
// side-by-side contradiction pairs.
type ClaimsSource struct {
	Mode   string
	Lookup func(id string) *entry.Entry
	// HotLookup is an optional zero-I/O hot-tier-only lookup paired with
	// MemberSummary.ColdClaims so pre-aggregated containers resolve without
	// opening or scanning cold segment files.
	HotLookup func(id string) *entry.Entry
	// LookupUncached marks that Lookup is a bare uncached fallback (such as
	// store.EntryLookup) rather than a caller-supplied custom or cached lookup.
	// Scoped pass helpers wrap cold lookups in a pass-scoped EntryLookupCache
	// whenever Lookup is nil or LookupUncached is true.
	LookupUncached bool
	// LookupScoped marks that Lookup was attached by a pass-scoped
	// EntryLookupCache whose lease is released when that caller's pass returns.
	// Detached background builds that can outlive a caller's context must
	// re-acquire their own scoped lease instead of borrowing this Lookup.
	LookupScoped       bool
	Corrections        []settle.ApplicabilityLogEvent
	CorrectionIndex    *settle.ApplicabilityCorrectionIndex
	CorrectionsLoaded  bool
	CorrectionsVersion string
	GroupOf            func(id string) string
	CarrierAliases     map[string][]settle.CorrectionAlias
	KnownProjects      []string
	// KnownProjectSet is an optional normalized lookup set bound to
	// KnownProjects via settle.BindKnownProjectSet. Replacing KnownProjects
	// automatically invalidates this cache so concurrent readers rebuild
	// locally without mutating ClaimsSource. Callers must NOT mutate elements
	// of KnownProjects in place after binding; assign a new slice instead.
	KnownProjectSet settle.BoundStringSet
	MainSpaceNames  []string
	// MainSpaceNameSet is an optional normalized lookup set bound to
	// MainSpaceNames via settle.BindMainSpaceNameSet. Replacing MainSpaceNames
	// automatically invalidates this cache so concurrent readers rebuild
	// locally without mutating ClaimsSource. Callers must NOT mutate elements
	// of MainSpaceNames in place after binding; assign a new slice instead.
	MainSpaceNameSet settle.BoundStringSet
	TodoClosed       map[string]string
	Pairs            []SideBySidePair
	PairVersion      string
	// ReadCache is an optional pass-scoped read cache shared across repeated
	// ReadingFromEntriesResolved and FoldForWireCached calls over one immutable
	// snapshot. Leave nil for zero-value uncached behavior.
	ReadCache *ClaimsReadCache
	// ClaimsReadable optionally overrides entry.Claims.ReadableFor(e.Evidence)
	// so lazy-evidence states validate Claims.Seen without disk I/O.
	ClaimsReadable func(*entry.Entry, *entry.Claims) (bool, string)
	// EntryEvidence optionally loads complete evidence on demand when Claims
	// is missing or unreadable and the legacy fallback path runs.
	EntryEvidence func(*entry.Entry) []entry.Evidence
	// EntrySelfFact optionally evaluates entry.SelfFact(e) in O(1) without
	// reading the evidence sidecar on disk under lazy serve mode.
	EntrySelfFact func(*entry.Entry) bool
	// EntryEvidenceCount optionally returns e's complete evidence row count
	// in O(1) without reading the evidence sidecar on disk.
	EntryEvidenceCount func(*entry.Entry) int
	// MemberSummaryOf optionally resolves a lazily released MemberSummary from
	// disk/transient cache when e.MemberSummary is nil in serve mode.
	MemberSummaryOf func(*entry.Entry) *entry.MemberSummary
	// MemberSummaryMeta optionally returns (ColdClaimsVersion, len(ColdClaims))
	// in O(1) without disk I/O for cache keying and readiness checks.
	MemberSummaryMeta func(*entry.Entry) (int, int)
}

func (s *ClaimsSource) memberSummaryOf(e *entry.Entry) *entry.MemberSummary {
	if e == nil {
		return nil
	}
	if e.MemberSummary != nil {
		return e.MemberSummary
	}
	if s != nil && s.MemberSummaryOf != nil {
		return s.MemberSummaryOf(e)
	}
	return nil
}

func (s *ClaimsSource) coldClaimsReady(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if e.MemberSummary != nil {
		return e.MemberSummary.ColdClaimsReady()
	}
	if s != nil && s.MemberSummaryMeta != nil {
		ver, _ := s.MemberSummaryMeta(e)
		return ver == entry.ColdClaimsSummaryVersion
	}
	if ms := s.memberSummaryOf(e); ms != nil {
		return ms.ColdClaimsReady()
	}
	return false
}

// AttachCarrierAliases is the single entry point for adding resolved carrier
// or entry merge aliases to a claims source and its deterministic version.
// Callers must resolve aliases from the same render-state snapshot used for
// output and then attach them here; an empty result leaves src untouched.
func (s *ClaimsSource) AttachCarrierAliases(aliases map[string][]settle.CorrectionAlias, fingerprint string) {
	if s == nil || len(aliases) == 0 {
		return
	}
	s.CarrierAliases = aliases
	if fingerprint == "" {
		return
	}
	suffix := "|ca:" + fingerprint
	if !strings.HasSuffix(s.CorrectionsVersion, suffix) {
		s.CorrectionsVersion += suffix
	}
}

// SideBySideNoteFor returns the side-by-side contradiction reminder for id (or
// any of its backingIDs) when matched by an active pair in s.Pairs, or "".
func (s *ClaimsSource) SideBySideNoteFor(id string, backingIDs []string, lang string) string {
	if s == nil || len(s.Pairs) == 0 {
		return ""
	}
	groupOf := s.GroupOf
	if groupOf == nil {
		groupOf = settle.DefaultCorrectionGroupID
	}
	keys := make(map[string]bool, len(backingIDs)+2)
	addKey := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		keys[raw] = true
		if g := strings.TrimSpace(groupOf(raw)); g != "" {
			keys[g] = true
		}
	}
	addKey(id)
	for _, bid := range backingIDs {
		addKey(bid)
	}
	if len(keys) == 0 {
		return ""
	}
	for _, p := range s.Pairs {
		a := strings.TrimSpace(p.A)
		b := strings.TrimSpace(p.B)
		if (a != "" && (keys[a] || keys[strings.TrimSpace(groupOf(a))])) ||
			(b != "" && (keys[b] || keys[strings.TrimSpace(groupOf(b))])) {
			if note := strings.TrimSpace(p.Note); note != "" {
				return note
			}
			if normalizeLang(lang) == "en" {
				return "boundary unstated; follow the more reversible side"
			}
			return "分界没说过，按做错了更容易挽回的那条办"
		}
	}
	return ""
}

// EffectiveMode returns the normalized claims_read mode explicitly carried on
// s ("off" when s is nil or unset). There is no process-wide fallback or
// environment read here: callers resolve the mode once via the config accessor
// and pass it explicitly on ClaimsSource.
func (s *ClaimsSource) EffectiveMode() string {
	if s == nil {
		return ClaimsReadOff
	}
	return NormalizeClaimsRead(s.Mode)
}

// Active reports whether s resolves to claims_read "on".
func (s *ClaimsSource) Active() bool {
	return s.EffectiveMode() == ClaimsReadOn
}

// WithLookup returns a ClaimsSource carrying fn as Lookup (marked cached/custom)
// when s is non-nil and its Lookup is unset. When s is nil it returns nil.
func (s *ClaimsSource) WithLookup(fn func(id string) *entry.Entry) *ClaimsSource {
	if fn == nil || s == nil {
		return s
	}
	if s.Lookup != nil {
		return s
	}
	cp := *s
	cp.Lookup = fn
	cp.LookupUncached = false
	return &cp
}

// WithUncachedLookup returns a ClaimsSource carrying fn as a bare uncached
// fallback Lookup (LookupUncached=true) when s is non-nil and its Lookup is
// unset, ensuring downstream scoped cache helpers still wrap cold lookups.
func (s *ClaimsSource) WithUncachedLookup(fn func(id string) *entry.Entry) *ClaimsSource {
	if fn == nil || s == nil {
		return s
	}
	if s.Lookup != nil {
		return s
	}
	cp := *s
	cp.Lookup = fn
	cp.LookupUncached = true
	return &cp
}

// WithHotLookup returns a ClaimsSource carrying fn as HotLookup when s is
// non-nil and its HotLookup is unset.
func (s *ClaimsSource) WithHotLookup(fn func(id string) *entry.Entry) *ClaimsSource {
	if fn == nil || s == nil || s.HotLookup != nil {
		return s
	}
	cp := *s
	cp.HotLookup = fn
	return &cp
}

// ResolvedReading pairs a pure per-entry settle.ClaimsReading with the
// per-entry two-grade correction slice selected for settle.FoldForWire and an
// explicit boolean stating whether per-entry corrections were resolved.
type ResolvedReading struct {
	Reading settle.ClaimsReading
	// Corrections holds the per-entry two-grade (user vs reading)
	// applicability corrections selected for this entry/group (never a
	// page-shared slice). Nil when PerEntryCorrections is false.
	Corrections []settle.ClaimsCorrection
	// PerEntryCorrections is true if and only if claims_read resolves to "on"
	// and per-entry corrections were resolved from src (false when claims_read
	// is "off" or "shadow", or when src is nil or !src.CorrectionsLoaded).
	PerEntryCorrections bool
}

// ReadingFromEntry adapts e via the stateless legacy entry adapter (nil
// claims). Callers needing claims_read-aware reading must call
// ReadingFromEntriesResolved with an explicit ClaimsSource.
func ReadingFromEntry(e *entry.Entry, base settle.ClaimsContext) settle.ClaimsReading {
	return ReadingFromEntryWithClaims(e, nil, base)
}

// ReadingFromEntryWithClaims reads e through settle.ReadEntryClaims, using c
// when trusted and falling back to the legacy freeze otherwise.
func ReadingFromEntryWithClaims(e *entry.Entry, c *entry.Claims, base settle.ClaimsContext) settle.ClaimsReading {
	return settle.ReadEntryClaims(e, c, entry.ClaimBirthChannel(e), ClaimsContextForEntry(e, base))
}

// ReadingFromEntries adapts one or more live backing entries via the stateless
// legacy entry adapter. Callers needing claims_read-aware reading must call
// ReadingFromEntriesResolved with an explicit ClaimsSource.
func ReadingFromEntries(id string, entries []*entry.Entry, base settle.ClaimsContext) settle.ClaimsReading {
	return trimResolvedReadingInput(readingFromEntriesInternal(nil, id, entries, base, false)).Reading
}

// ReadingFromEntriesResolved resolves one or more live backing entries into a
// ResolvedReading:
//   - claims_read == "off" or "shadow": runs the legacy entry adapter
//     byte-identically with base.Corrections cleared, Corrections == nil, and
//     PerEntryCorrections == false.
//   - claims_read == "on": reads persisted e.Claims, expands class/abstract
//     live members six levels deep via settle.BuildContractMembers, uses
//     settle.NormalizeMainSpaceNames, and when src != nil &&
//     src.CorrectionsLoaded selects per-entry and per-member two-grade
//     corrections via settle.SelectClaimsCorrections (setting
//     PerEntryCorrections = true). When !PerEntryCorrections, any page-wide
//     base.Corrections is cleared so Reading never carries unselected events.
func sameStringSliceHeader(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return (a == nil) == (b == nil)
	}
	return &a[0] == &b[0]
}

func isNormalizedSingleSpaceLower(s string) bool {
	if len(s) == 0 {
		return false
	}
	if s[0] == ' ' || s[len(s)-1] == ' ' {
		return false
	}
	prevSpace := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch >= 0x80 {
			return s == strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
		}
		if ch >= 'A' && ch <= 'Z' {
			return false
		}
		if ch == ' ' {
			if prevSpace {
				return false
			}
			prevSpace = true
			continue
		}
		if ch == '\t' || ch == '\n' || ch == '\r' || ch == '\v' || ch == '\f' {
			return false
		}
		prevSpace = false
	}
	return true
}

func isNormalizedMainSpaceNames(names []string) bool {
	if len(names) == 0 {
		return false
	}
	prev := ""
	for i, s := range names {
		if !isNormalizedSingleSpaceLower(s) {
			return false
		}
		if i > 0 && s <= prev {
			return false
		}
		prev = s
	}
	return true
}

func mergeKnownProjectsForClaims(base settle.ClaimsContext, src *ClaimsSource) ([]string, settle.BoundStringSet) {
	var srcKP []string
	var srcSet settle.BoundStringSet
	if src != nil {
		srcKP = src.KnownProjects
		srcSet = src.KnownProjectSet
	}
	if len(base.KnownProjects) == 0 {
		if len(srcKP) == 0 {
			return nil, settle.BoundStringSet{}
		}
		if srcSet.ValidFor(srcKP) {
			return srcKP, srcSet
		}
	} else if len(srcKP) == 0 {
		if base.KnownProjectSet.ValidFor(base.KnownProjects) {
			return base.KnownProjects, base.KnownProjectSet
		}
	} else if sameStringSliceHeader(base.KnownProjects, srcKP) {
		if base.KnownProjectSet.ValidFor(base.KnownProjects) {
			return base.KnownProjects, base.KnownProjectSet
		}
		if srcSet.ValidFor(srcKP) {
			return srcKP, srcSet
		}
	}
	knownProjects := make([]string, 0, len(base.KnownProjects)+len(srcKP))
	seenProj := make(map[string]bool, len(base.KnownProjects)+len(srcKP))
	addProj := func(list []string) {
		for _, p := range list {
			p = strings.TrimSpace(p)
			if p == "" || seenProj[p] {
				continue
			}
			seenProj[p] = true
			knownProjects = append(knownProjects, p)
		}
	}
	addProj(base.KnownProjects)
	addProj(srcKP)
	if len(knownProjects) == 0 {
		return nil, settle.BoundStringSet{}
	}
	return knownProjects, settle.BindKnownProjectSet(knownProjects)
}

func mergeMainSpacesForClaims(base settle.ClaimsContext, src *ClaimsSource) ([]string, settle.BoundStringSet) {
	var srcMS []string
	var srcSet settle.BoundStringSet
	if src != nil {
		srcMS = src.MainSpaceNames
		srcSet = src.MainSpaceNameSet
	}
	if len(base.MainSpaceNames) == 0 && len(srcMS) > 0 && srcSet.ValidFor(srcMS) && isNormalizedMainSpaceNames(srcMS) {
		return srcMS, srcSet
	}
	if len(srcMS) == 0 && len(base.MainSpaceNames) > 0 && base.MainSpaceNameSet.ValidFor(base.MainSpaceNames) && isNormalizedMainSpaceNames(base.MainSpaceNames) {
		return base.MainSpaceNames, base.MainSpaceNameSet
	}
	if len(base.MainSpaceNames) > 0 && sameStringSliceHeader(base.MainSpaceNames, srcMS) && isNormalizedMainSpaceNames(base.MainSpaceNames) {
		if base.MainSpaceNameSet.ValidFor(base.MainSpaceNames) {
			return base.MainSpaceNames, base.MainSpaceNameSet
		}
		if srcSet.ValidFor(srcMS) {
			return srcMS, srcSet
		}
	}
	mainNames := make([]string, 0, len(base.MainSpaceNames)+len(srcMS))
	mainNames = append(mainNames, base.MainSpaceNames...)
	mainNames = append(mainNames, srcMS...)
	norm := settle.NormalizeMainSpaceNames(mainNames)
	return norm, settle.BindMainSpaceNameSet(norm)
}

// ReadingFromEntriesResolved computes (or retrieves from src.ReadCache) the
// resolved claims reading and corrections for entries under src.
//
// Pass-scoped read-only contract: when src.ReadCache is active, callers must
// treat elements of the returned Reading.Groups and Corrections slices as
// immutable for the lifetime of the pass (clone a slice before mutating any
// element in place) so cached fold digests stay exact without re-hashing every
// group on repeated FoldForWire calls.
func ReadingFromEntriesResolved(src *ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext) ResolvedReading {
	if src != nil && src.ReadCache != nil && src.EffectiveMode() == ClaimsReadOn {
		rc := src.ReadCache
		if !rc.containersOnly || isSharedOrContainerEntries(entries) {
			if key, ok := claimsReadingCacheKey(src, id, entries, base); ok {
				rc.mu.Lock()
				if cached, hit := rc.readings.get(key); hit {
					rc.mu.Unlock()
					out := cloneResolvedReading(cached.rr)
					rc.bindResolvedReadingDigests(out, cached.readingBox, cached.corrBox)
					return out
				}
				rc.mu.Unlock()

				rr := trimResolvedReadingInput(readingFromEntriesInternal(src, id, entries, base, true))

				var readingBox *readingDigestBox
				var corrBox *corrDigestBox
				if len(rr.Reading.Groups) > 1 {
					readingBox = &readingDigestBox{}
				}
				if len(rr.Corrections) > 0 {
					corrBox = &corrDigestBox{}
				}
				sz := estimateResolvedReadingBytes(rr)
				if rc.readings.maxBytes <= 0 || sz <= rc.readings.maxBytes {
					cloned := cloneResolvedReading(rr)
					rc.mu.Lock()
					rc.readings.put(key, cachedResolvedReading{
						rr:         cloned,
						readingBox: readingBox,
						corrBox:    corrBox,
					}, sz)
					rc.mu.Unlock()
				}
				rc.bindResolvedReadingDigests(rr, readingBox, corrBox)
				return rr
			}
		}
	}
	return trimResolvedReadingInput(readingFromEntriesInternal(src, id, entries, base, true))
}

func readingFromEntriesInternal(src *ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext, clearBaseCorrections bool) ResolvedReading {
	if clearBaseCorrections {
		base.Corrections = nil
	}
	if base.ClaimsReadable == nil && src != nil && src.ClaimsReadable != nil {
		base.ClaimsReadable = src.ClaimsReadable
	}
	if base.EntryEvidence == nil && src != nil && src.EntryEvidence != nil {
		base.EntryEvidence = src.EntryEvidence
	}
	if base.EntrySelfFact == nil && src != nil && src.EntrySelfFact != nil {
		base.EntrySelfFact = src.EntrySelfFact
	}
	if base.EntryEvidenceCount == nil && src != nil && src.EntryEvidenceCount != nil {
		base.EntryEvidenceCount = src.EntryEvidenceCount
	}
	if src.EffectiveMode() != ClaimsReadOn {
		var live []*entry.Entry
		for _, e := range entries {
			if e != nil && e.Live() {
				live = append(live, e)
			}
		}
		if len(live) == 0 {
			return ResolvedReading{Reading: settle.ClaimsReading{ID: id}}
		}
		return ResolvedReading{Reading: legacyReadingFromEntries(id, live, base)}
	}

	ctx := base
	ctx.KnownProjects, ctx.KnownProjectSet = mergeKnownProjectsForClaims(base, src)
	ctx.MainSpaceNames, ctx.MainSpaceNameSet = mergeMainSpacesForClaims(base, src)
	if src != nil && len(src.TodoClosed) > 0 && len(ctx.TodoClosed) == 0 {
		ctx.TodoClosed = src.TodoClosed
	}
	if src != nil && src.ReadCache != nil && src.ReadCache.members != nil && src.HotLookup != nil {
		hotLookup := src.HotLookup
		ctx.MemberCache = src.ReadCache.members
		ctx.MemberCacheCtxDigest = memberCacheCtxDigest(src.ReadCache, ctx.KnownProjects, ctx.MainSpaceNames, ctx.TodoClosed)
		ctx.MemberCacheResident = func(e *entry.Entry) bool {
			if e == nil {
				return false
			}
			eid := strings.TrimSpace(e.ID)
			return eid != "" && hotLookup(eid) == e
		}
	}

	perEntryCorr := src != nil && src.CorrectionsLoaded
	hasAnyCorr := perEntryCorr && (len(src.Corrections) > 0 || src.CorrectionIndex != nil)
	groupOf := settle.DefaultCorrectionGroupID
	if src != nil && src.GroupOf != nil {
		groupOf = src.GroupOf
	}
	var selectCorr func(string) []settle.ClaimsCorrection
	if hasAnyCorr {
		selectCorr = func(entryID string) []settle.ClaimsCorrection {
			return settle.SelectClaimsCorrectionsWithAliases(src.Corrections, src.CorrectionIndex, entryID, groupOf, src.CarrierAliases)
		}
	}
	var rawLookup func(string) *entry.Entry
	if src != nil && src.Lookup != nil {
		rawLookup = func(entryID string) *entry.Entry {
			return src.Lookup(strings.TrimSpace(entryID))
		}
	}
	var rawHotLookup func(string) *entry.Entry
	if src != nil && src.HotLookup != nil {
		rawHotLookup = func(entryID string) *entry.Entry {
			return src.HotLookup(strings.TrimSpace(entryID))
		}
	}

	var live []*entry.Entry
	var deadMembers []settle.ClaimsMember
	var seenLive map[string]bool
	if len(entries) > 1 {
		seenLive = make(map[string]bool, len(entries))
	}
	for _, e := range entries {
		if e == nil {
			continue
		}
		if e.Live() {
			if seenLive != nil {
				eid := strings.TrimSpace(e.ID)
				if eid != "" {
					if seenLive[eid] {
						continue
					}
					seenLive[eid] = true
				}
			}
			live = append(live, e)
			continue
		}
		resolved, ok := settle.ResolveEntryMergeChain(e, rawLookup)
		if ok && resolved != nil && resolved.Live() {
			if seenLive != nil {
				rid := strings.TrimSpace(resolved.ID)
				if rid != "" {
					if seenLive[rid] {
						continue
					}
					seenLive[rid] = true
				}
			}
			live = append(live, resolved)
			continue
		}
		cause := ""
		if ok && resolved != nil {
			cause = settle.DeadCauseOfEntry(resolved)
		}
		deadMembers = append(deadMembers, settle.ClaimsMember{
			ID:        strings.TrimSpace(e.ID),
			Dead:      true,
			DeadCause: cause,
		})
	}
	if len(live) == 0 {
		if len(deadMembers) == 0 {
			return ResolvedReading{Reading: settle.ClaimsReading{ID: id}}
		}
		var ownCorr []settle.ClaimsCorrection
		if selectCorr != nil {
			ownCorr = selectCorr(id)
			ctx.Corrections = ownCorr
		}
		ctx.ID = id
		return ResolvedReading{
			Reading:             settle.ReadClaimsMembers(deadMembers, ctx),
			Corrections:         ownCorr,
			PerEntryCorrections: perEntryCorr,
		}
	}

	var msOf func(*entry.Entry) *entry.MemberSummary
	if src != nil {
		msOf = src.MemberSummaryOf
	}
	// Contract flattened class/abstract + member lists so a member covered by a
	// container present in live is evaluated only under its container (inheriting
	// container exclusions) and never a second time bare.
	if len(live) > 1 {
		live = settle.ContractTopEntriesWithMemberSummary(live, rawLookup, rawHotLookup, msOf)
	}

	if len(live) == 1 && len(deadMembers) == 0 && (strings.TrimSpace(id) == "" || strings.TrimSpace(id) == strings.TrimSpace(live[0].ID)) {
		e := live[0]
		corrTarget := strings.TrimSpace(e.ID)
		if corrTarget == "" {
			corrTarget = strings.TrimSpace(id)
		}
		var ownCorr []settle.ClaimsCorrection
		if selectCorr != nil {
			ownCorr = selectCorr(corrTarget)
			ctx.Corrections = ownCorr
		}
		entryCtx := ClaimsContextForEntry(e, ctx)
		if id != "" {
			entryCtx.ID = id
		}
		if settle.EntryIsMemberContainer(e) && (rawLookup != nil || rawHotLookup != nil || src.coldClaimsReady(e)) {
			var childCorr func(string) []settle.ClaimsCorrection
			if selectCorr != nil {
				rootID := strings.TrimSpace(e.ID)
				childCorr = func(entryID string) []settle.ClaimsCorrection {
					if rootID != "" && strings.TrimSpace(entryID) == rootID {
						return nil
					}
					return selectCorr(entryID)
				}
			}
			// A class/abstract container is read exclusively from its members
			// (never from its own entry-level fields), using the same depth and
			// cycle-detection contract as multi-entry carriers.
			members := settle.BuildContractMembersWithMemberSummary([]*entry.Entry{e}, rawLookup, rawHotLookup, msOf, childCorr, entry.ClaimBirthChannel, true)
			return ResolvedReading{
				Reading:             settle.ReadClaimsMembers(members, entryCtx),
				Corrections:         ownCorr,
				PerEntryCorrections: perEntryCorr,
			}
		}
		// Top-level single non-container entries bypass MemberCache so
		// one-shot leaf reads never crowd out shared container sub-members.
		entryCtx.MemberCache = nil
		entryCtx.MemberCacheResident = nil
		return ResolvedReading{
			Reading:             settle.ReadEntryClaims(e, e.Claims, entry.ClaimBirthChannel(e), entryCtx),
			Corrections:         ownCorr,
			PerEntryCorrections: perEntryCorr,
		}
	}

	var ownCorr []settle.ClaimsCorrection
	if selectCorr != nil {
		ownCorr = selectCorr(id)
		ctx.Corrections = ownCorr
	}
	ctx.ID = id
	members := settle.BuildContractMembersWithMemberSummary(live, rawLookup, rawHotLookup, msOf, selectCorr, entry.ClaimBirthChannel, true)
	if len(deadMembers) > 0 {
		members = append(members, deadMembers...)
	}
	return ResolvedReading{
		Reading:             settle.ReadClaimsMembers(members, ctx),
		Corrections:         ownCorr,
		PerEntryCorrections: perEntryCorr,
	}
}

func legacyReadingFromEntries(id string, live []*entry.Entry, base settle.ClaimsContext) settle.ClaimsReading {
	if len(live) == 1 {
		ctx := base
		if id != "" {
			ctx.ID = id
		}
		return ReadingFromEntryWithClaims(live[0], nil, ctx)
	}
	members := make([]settle.ClaimsMember, 0, len(live))
	for _, e := range live {
		members = append(members, settle.ClaimsMember{
			Entry: e,
			Born:  entry.ClaimBirthChannel(e),
		})
	}
	ctx := base
	ctx.ID = id
	return settle.ReadClaimsMembers(members, ctx)
}

// knownLeadingTags mirrors the standing prefix tags stripped before body normalization.
var knownLeadingTags = []string{
	"[防误判]",
	"[界]",
	"[硬]",
	"[原则]",
	"[原]",
	"[契约]",
	"[契]",
	"[画像]",
	"[画]",
	"[热]",
}

// StripLeadingTag removes any known leading standing tag from s.
func StripLeadingTag(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == 0 || s[0] != '[' {
		return s
	}
	for {
		stripped := false
		for _, tag := range knownLeadingTags {
			if strings.HasPrefix(s, tag) {
				s = strings.TrimSpace(strings.TrimPrefix(s, tag))
				stripped = true
				break
			}
		}
		if !stripped || len(s) == 0 || s[0] != '[' {
			return s
		}
	}
}

// HumanScopeLabel extracts the human-readable scope name from an internal
// scope key such as "project:orchard" or "runtime:greenhouse-cli", stripping
// internal type prefixes. Empty or "global" scopes return "".
func HumanScopeLabel(scope string) string {
	s := strings.TrimSpace(scope)
	if s == "" || strings.EqualFold(s, "global") {
		return ""
	}
	for _, pfx := range []string{"project:", "runtime:", "space:", "system:", "task:", "workspace:", "scene:"} {
		if len(s) >= len(pfx) && strings.EqualFold(s[:len(pfx)], pfx) {
			s = strings.TrimSpace(s[len(pfx):])
			break
		}
	}
	if s == "" || strings.EqualFold(s, "global") {
		return ""
	}
	return s
}

// BodyKey returns the canonical grouping key for same-body merging.
func BodyKey(body string) string {
	return norm.Q(StripLeadingTag(cleanText(body)))
}

// FormatLine formats a single Item through the unified formatting pipeline
// without allocating multi-item grouping maps or bucket slices.
func FormatLine(item Item, opts Options) LineResult {
	lane := strings.TrimSpace(item.Lane)
	cleaned := cleanText(item.Body)
	stripped := StripLeadingTag(cleaned)
	key := norm.Q(stripped)
	if key == "" {
		var merged []string
		if id := strings.TrimSpace(item.ID); id != "" {
			merged = []string{id}
		}
		return LineResult{
			ID:         item.ID,
			MergedIDs:  merged,
			Lane:       lane,
			Identity:   item.Identity,
			Dropped:    true,
			DropReason: DropEmptyBody,
		}
	}
	var single [1]Item
	single[0] = item
	r, _ := formatBucketWithPrecleaned(lane, key, single[:], opts, cleaned, cleaned == stripped)
	return r
}

// FormatLines evaluates, merges same-body items, and formats a sequence of Items
// using the unified exit-line rules, returning per-line results and audit stats.
func FormatLines(items []Item, opts Options) ([]LineResult, AuditStats) {
	var stats AuditStats
	if len(items) == 0 {
		return nil, stats
	}

	type bucket struct {
		lane  string
		key   string
		items []Item
	}
	var buckets []bucket
	byKey := make(map[string]int, len(items))

	for _, it := range items {
		stats.Total++
		lane := strings.TrimSpace(it.Lane)
		key := BodyKey(it.Body)
		if key == "" {
			buckets = append(buckets, bucket{lane: lane, key: "", items: []Item{it}})
			continue
		}
		if opts.NoMergeSameBody {
			buckets = append(buckets, bucket{lane: lane, key: key, items: []Item{it}})
			continue
		}
		groupKey := lane + "\x1f" + key
		if idx, ok := byKey[groupKey]; ok {
			buckets[idx].items = append(buckets[idx].items, it)
		} else {
			byKey[groupKey] = len(buckets)
			buckets = append(buckets, bucket{lane: lane, key: key, items: []Item{it}})
		}
	}

	results := make([]LineResult, 0, len(buckets))
	for _, b := range buckets {
		if b.key == "" {
			it := b.items[0]
			r := LineResult{
				ID:         it.ID,
				MergedIDs:  nonEmptyIDs(b.items),
				Lane:       b.lane,
				Identity:   it.Identity,
				Dropped:    true,
				DropReason: DropEmptyBody,
			}
			stats.EmptyDropped++
			results = append(results, r)
			continue
		}
		r, obBucket := formatBucket(b.lane, b.key, b.items, opts)
		if len(b.items) > 1 {
			stats.MergedGroups++
			stats.MergedItems += len(b.items)
		}
		if len(r.FallbackReasons) > 0 {
			stats.FallbackCount++
		}
		if len(r.Inexact) > 0 {
			if stats.FoldInexactByReason == nil {
				stats.FoldInexactByReason = map[string]int{}
			}
			for _, reason := range r.Inexact {
				stats.FoldInexactByReason[reason]++
			}
		}
		if slices.Contains(r.NoSendReasons, settle.FoldNoSendUserExclusionsOver32) {
			stats.UserExclusionsOver32++
			stats.UserExclusionsOver32IDs = append(stats.UserExclusionsOver32IDs, dropAuditIDs(r)...)
		}
		if r.MissingCarrierSituation {
			stats.MissingCarrierSituationIDs = appendUniqueIDs(stats.MissingCarrierSituationIDs, dropAuditIDs(r))
		}
		switch {
		case !r.Dropped:
			stats.Emitted++
			if r.TailTrimmed {
				stats.TailTrimmed++
			}
			if r.TailDropped {
				stats.TailDropped++
			}
			if r.HardLineCompacted {
				stats.HardLineCompacted++
			}
			if r.HardLineProtectedTrimmed {
				stats.HardProtectedTrimmedIDs = appendUniqueIDs(stats.HardProtectedTrimmedIDs, dropAuditIDs(r))
				stats.OmittedProtectedClauses += r.OmittedProtectedCount
			}
		case r.DropReason == DropOverBudget:
			stats.OverBudgetDropped++
			ids := dropAuditIDs(r)
			stats.DroppedIDs = append(stats.DroppedIDs, ids...)
			switch obBucket {
			case overBudgetBucketHard:
				stats.OverBudgetHardIDs = appendUniqueIDs(stats.OverBudgetHardIDs, ids)
			case overBudgetBucketGuardrail:
				stats.OverBudgetGuardrailIDs = appendUniqueIDs(stats.OverBudgetGuardrailIDs, ids)
			case overBudgetBucketPinnedIdentity:
				stats.OverBudgetPinnedIDs = appendUniqueIDs(stats.OverBudgetPinnedIDs, ids)
			default:
				stats.OverBudgetOtherIDs = appendUniqueIDs(stats.OverBudgetOtherIDs, ids)
			}
		case r.DropReason == DropEmptyBody:
			stats.EmptyDropped++
		default:
			stats.Hidden++
		}
		results = append(results, r)
	}
	return results, stats
}

const (
	overBudgetBucketHard           = "hard"
	overBudgetBucketGuardrail      = "guardrail"
	overBudgetBucketPinnedIdentity = "pinned_identity"
	overBudgetBucketOther          = "other"
)

type carrierException struct {
	text   string
	origin string
}

type evaluatedItem struct {
	item              Item
	active            bool
	hideReason        string
	citeKnown         bool
	needsCite         bool
	citations         []settle.Citation
	placeUnverified   bool
	actorUnverified   bool
	fallback          string
	inexact           []string
	violations        []string
	noSendReason      string
	carrierSit        string
	missingCarrierSit bool
	itemPoles         []Pole
	itemExc           string
	itemExcOrigin     string
	variants          []conditionVariant
}

type conditionVariant struct {
	places         []string
	excludedPlaces []string
	reincluded     []string
	actors         []string
	excludedActors []string
	timeBounds     []string
	roughTime      []string
	situation      string
	exception      string
	unconditional  bool
}

func formatBucket(lane, bodyKey string, items []Item, opts Options) (LineResult, string) {
	return formatBucketWithPrecleaned(lane, bodyKey, items, opts, "", false)
}

func formatBucketWithPrecleaned(lane, bodyKey string, items []Item, opts Options, precleanedSingle string, precleanedMatchesKey bool) (LineResult, string) {
	lang := normalizeLang(opts.Lang)
	var evalsBuf [1]evaluatedItem
	var activeBuf [1]evaluatedItem
	var evals []evaluatedItem
	var active []evaluatedItem
	if len(items) <= len(evalsBuf) {
		evals = evalsBuf[:0]
		active = activeBuf[:0]
	} else {
		evals = make([]evaluatedItem, 0, len(items))
	}
	firstHide := ""

	for _, it := range items {
		ev := evaluateItem(it, opts, lang)
		evals = append(evals, ev)
		if ev.active {
			active = append(active, ev)
		} else if firstHide == "" && ev.hideReason != "" {
			firstHide = ev.hideReason
		}
	}

	res := LineResult{
		ID:        firstNonEmptyID(items),
		MergedIDs: nonEmptyIDs(items),
		Lane:      lane,
		BodyKey:   bodyKey,
	}
	res.FallbackReasons = collectFallbacks(evals)
	res.Inexact = collectInexact(evals)
	res.Violations = collectViolations(evals)
	res.NoSendReasons = collectNoSendReasons(evals)

	if len(active) == 0 {
		res.Dropped = true
		if firstHide == "" {
			firstHide = DropNoSend
		}
		res.DropReason = firstHide
		return res, ""
	}

	// Pick the primary active item by strongest Identity (Hard > Guardrail > Normal,
	// Active > Proposed, then Bucket priority), keeping first appearance on ties.
	bestIdx := 0
	mergedID := active[0].item.Identity
	for i := 1; i < len(active); i++ {
		mergedID = MergeIdentity(mergedID, active[i].item.Identity)
		if IdentityStronger(active[i].item.Identity, active[bestIdx].item.Identity) {
			bestIdx = i
		}
	}
	res.Identity = mergedID
	if id := strings.TrimSpace(active[bestIdx].item.ID); id != "" {
		res.ID = id
	} else {
		res.ID = firstActiveID(active, res.ID)
	}

	// Pick display prefix (strongest identity / highest prefix priority) and body.
	prefix := active[bestIdx].item.Prefix
	var body string
	bodyMatchesKey := false
	if len(items) == 1 && precleanedSingle != "" {
		body = precleanedSingle
		bodyMatchesKey = precleanedMatchesKey
	} else {
		body = cleanText(active[bestIdx].item.Body)
	}
	for _, ev := range active {
		prefix = preferredPrefix(prefix, ev.item.Prefix)
		if body == "" {
			body = cleanText(ev.item.Body)
			bodyMatchesKey = false
		}
	}
	// Avoid duplicating a leading tag if Prefix already provides one and Body begins with it.
	if prefix != "" && strings.HasPrefix(body, strings.TrimSpace(prefix)) {
		body = strings.TrimSpace(strings.TrimPrefix(body, strings.TrimSpace(prefix)))
		bodyMatchesKey = false
	}
	if body == "" {
		res.Dropped = true
		res.DropReason = DropEmptyBody
		return res, ""
	}
	res.Prefix = prefix
	res.Body = body

	// Same-body citation rule: only active items with a known reading (or explicit
	// unstated citations) vote on citation suppression. If ANY such item does not
	// need a citation tail at this session, the merged line carries NO citation tail.
	// Items with neither Reading nor UnstatedCitations abstain instead of suppressing.
	hasKnownCite := false
	anyKnownNoCite := false
	protectedCore := false
	isConfirmedHard := false
	missingCarrierSit := false
	var mergedCitations []settle.Citation
	var sideNotes []string
	var seenSideNotes map[string]bool
	var carrierSits []string
	var seenCarrierSits map[string]bool
	var carrierPoles []Pole
	var seenCarrierPoles map[string]bool
	var carrierExcs []carrierException
	var seenCarrierExcs map[string]int
	var allVariants []conditionVariant
	singleActive := len(active) == 1

	for _, ev := range active {
		if ev.citeKnown {
			hasKnownCite = true
			if !ev.needsCite {
				anyKnownNoCite = true
			}
		}
		if ev.item.ProtectedCore {
			protectedCore = true
		}
		if ev.item.IsConfirmedHard {
			isConfirmedHard = true
		}
		if ev.missingCarrierSit {
			missingCarrierSit = true
		}
		if ev.placeUnverified {
			res.PlaceUnverified = true
		}
		if ev.actorUnverified {
			res.ActorUnverified = true
		}
		if len(ev.citations) > 0 {
			if singleActive {
				mergedCitations = ev.citations
			} else {
				mergedCitations = append(mergedCitations, ev.citations...)
			}
		}
		if sn := cleanText(ev.item.SideBySideNote); sn != "" {
			if singleActive {
				if norm.HasCanonicalContent(sn) {
					sideNotes = append(sideNotes, sn)
				}
			} else if k := norm.Q(sn); k != "" {
				if seenSideNotes == nil {
					seenSideNotes = map[string]bool{}
				}
				if !seenSideNotes[k] {
					seenSideNotes[k] = true
					sideNotes = append(sideNotes, sn)
				}
			}
		}
		if ev.carrierSit != "" {
			if singleActive {
				if norm.HasCanonicalContent(ev.carrierSit) {
					carrierSits = append(carrierSits, ev.carrierSit)
				}
			} else if k := norm.Q(ev.carrierSit); k != "" {
				if seenCarrierSits == nil {
					seenCarrierSits = map[string]bool{}
				}
				if !seenCarrierSits[k] {
					seenCarrierSits[k] = true
					carrierSits = append(carrierSits, ev.carrierSit)
				}
			}
		}
		if len(ev.itemPoles) > 0 {
			if singleActive && len(ev.itemPoles) == 1 {
				p := ev.itemPoles[0]
				if norm.HasCanonicalContent(p.Context) || norm.HasCanonicalContent(p.Choice) {
					carrierPoles = ev.itemPoles
				}
			} else {
				if seenCarrierPoles == nil {
					seenCarrierPoles = make(map[string]bool, len(ev.itemPoles))
				}
				for _, p := range ev.itemPoles {
					k := norm.Q(p.Context) + "\x1f" + norm.Q(p.Choice)
					if k != "\x1f" && !seenCarrierPoles[k] {
						seenCarrierPoles[k] = true
						carrierPoles = append(carrierPoles, p)
					}
				}
			}
		}
		if ev.itemExc != "" {
			if singleActive {
				if norm.HasCanonicalContent(ev.itemExc) {
					carrierExcs = append(carrierExcs, carrierException{
						text:   ev.itemExc,
						origin: ev.itemExcOrigin,
					})
				}
			} else if k := norm.Q(ev.itemExc); k != "" {
				if seenCarrierExcs == nil {
					seenCarrierExcs = map[string]int{}
				}
				if idx, ok := seenCarrierExcs[k]; ok {
					if carrierExcs[idx].origin == "" && ev.itemExcOrigin != "" {
						carrierExcs[idx].origin = ev.itemExcOrigin
					}
				} else {
					seenCarrierExcs[k] = len(carrierExcs)
					carrierExcs = append(carrierExcs, carrierException{
						text:   ev.itemExc,
						origin: ev.itemExcOrigin,
					})
				}
			}
		}
		if len(ev.variants) > 0 {
			if singleActive {
				allVariants = ev.variants
			} else {
				allVariants = append(allVariants, ev.variants...)
			}
		}
	}
	res.MissingCarrierSituation = missingCarrierSit

	if hasKnownCite && !anyKnownNoCite {
		mergedCitations = dedupSortCitations(mergedCitations)
		if len(mergedCitations) > 0 {
			res.Cite = true
			res.Citations = mergedCitations
		}
	}

	knownQBody := ""
	if bodyMatchesKey {
		knownQBody = bodyKey
	}
	protected := renderProtectedBlock(body, knownQBody, allVariants, carrierSits, carrierPoles, carrierExcs, sideNotes, res.PlaceUnverified, res.ActorUnverified, protectedCore || isConfirmedHard, lang)
	core := prefix + body + protected

	var citeParts []string
	if res.Cite {
		citeParts = renderCitationParts(res.Citations)
	}
	fullTail := formatCitationTail(citeParts, false, lang)

	maxRunes := opts.MaxBytes
	maxBytes := opts.MaxUTF8Bytes
	coreRunes := utf8.RuneCountInString(core)
	tailRunes := utf8.RuneCountInString(fullTail)
	coreBytes := len(core)
	tailBytes := len(fullTail)
	if fitsLineCap(coreRunes+tailRunes, coreBytes+tailBytes, maxRunes, maxBytes) {
		res.Text = core + fullTail
		return res, ""
	}

	// Level 1: trim or drop citation tail first.
	if fullTail != "" {
		if fitsLineCap(coreRunes, coreBytes, maxRunes, maxBytes) {
			if (maxRunes > 0 && coreRunes >= maxRunes) || (maxBytes > 0 && coreBytes >= maxBytes) {
				res.Text = core
				res.TailDropped = true
				return res, ""
			}
			remRunes, remBytes := 0, 0
			if maxRunes > 0 {
				remRunes = maxRunes - coreRunes
			}
			if maxBytes > 0 {
				remBytes = maxBytes - coreBytes
			}
			if shortTail := fitCitationTailCaps(citeParts, remRunes, remBytes, lang); shortTail != "" {
				res.Text = core + shortTail
				res.TailTrimmed = true
				return res, ""
			}
			res.Text = core
			res.TailDropped = true
			return res, ""
		}
		res.TailDropped = true
	}

	// Level 2: core itself exceeds MaxBytes runes and/or MaxUTF8Bytes bytes.
	const truncMarker = "[已截断]"
	truncRunes := utf8.RuneCountInString(truncMarker)
	exceedsRunes := maxRunes > 0 && coreRunes > maxRunes
	exceedsBytes := maxBytes > 0 && coreBytes > maxBytes
	bytesOnlyOverflow := exceedsBytes && !exceedsRunes

	prefixRunes := utf8.RuneCountInString(prefix)
	protectedRunes := utf8.RuneCountInString(protected)
	remBodyRunes, remBodyBytes, okBody := subLineCap(maxRunes, maxBytes, prefixRunes+protectedRunes+truncRunes, len(prefix)+len(protected)+len(truncMarker))

	if !protectedCore {
		if !bytesOnlyOverflow {
			res.Dropped = true
			res.DropReason = DropOverBudget
			res.Text = ""
			return res, overBudgetBucketOther
		}
		// Byte-only overflow within protocol rune limit: truncate safely instead of dropping whole.
		if okBody {
			if tb := truncateToCap(body, remBodyRunes, remBodyBytes); tb != "" {
				res.Text = prefix + tb + truncMarker + protected
				return res, ""
			}
		}
		if remCoreR, remCoreB, okCore := subLineCap(maxRunes, maxBytes, truncRunes, len(truncMarker)); okCore {
			if tc := truncateToCap(core, remCoreR, remCoreB); tc != "" {
				res.Text = tc + truncMarker
				return res, ""
			}
		}
		res.Text = truncateToCap(truncMarker, maxRunes, maxBytes)
		return res, ""
	}

	useStagedCompact := isConfirmedHard || bytesOnlyOverflow
	bodyRunes := utf8.RuneCountInString(body)
	bodyTooSmall := !okBody ||
		(maxRunes > 0 && remBodyRunes < min(bodyRunes, confirmedHardMinBodyRunes)) ||
		(maxBytes > 0 && remBodyBytes < min(len(body), confirmedHardMinBodyBytes))
	preferStagedCompact := useStagedCompact && (hasAnySituation(allVariants, carrierSits) || bodyTooSmall)
	if !preferStagedCompact && okBody {
		if tb := truncateToCap(body, remBodyRunes, remBodyBytes); tb != "" {
			res.Text = prefix + tb + truncMarker + protected
			res.HardLineCompacted = true
			return res, ""
		}
	}

	if !useStagedCompact {
		res.Dropped = true
		res.DropReason = DropOverBudget
		res.Text = ""
		return res, classifyOverBudgetBucket(protectedCore, res.Identity)
	}

	text, omitted := compactConfirmedHardProtected(
		prefix, body, truncMarker, maxRunes, maxBytes,
		allVariants, carrierSits, carrierPoles, carrierExcs, sideNotes,
		res.PlaceUnverified, res.ActorUnverified, lang,
	)
	res.Text = text
	res.HardLineCompacted = true
	if omitted > 0 {
		res.HardLineProtectedTrimmed = true
		res.OmittedProtectedCount = omitted
	}
	return res, ""
}

func classifyOverBudgetBucket(protectedCore bool, ident Identity) string {
	if !protectedCore {
		return overBudgetBucketOther
	}
	switch ident.Tier {
	case IdentityHard:
		return overBudgetBucketHard
	case IdentityGuardrail:
		return overBudgetBucketGuardrail
	default:
		return overBudgetBucketPinnedIdentity
	}
}

func evaluateItem(it Item, opts Options, lang string) evaluatedItem {
	ev := evaluatedItem{item: it, active: true}
	sit := cleanText(it.Situation)
	exc := cleanText(it.Exception)
	excOrigin := cleanText(it.ExceptionOrigin)
	poles := cleanPoles(it.Poles)

	ev.itemPoles = poles
	ev.itemExc = exc
	ev.itemExcOrigin = excOrigin

	if it.Reading == nil || (opts.Session == nil && len(it.Reading.Groups) == 0 && it.Reading.NoGroupReason == settle.NoGroupNone) {
		if it.Reading != nil {
			ev.fallback = it.Reading.Fallback
		}
		if len(it.UnstatedCitations) > 0 {
			ev.citeKnown = true
			if !opts.SuppressUnstatedTail {
				ev.needsCite = true
				ev.citations = dedupSortCitations(it.UnstatedCitations)
			}
		}
		v := conditionVariant{
			timeBounds: formatWireDeadlines(it.Deadlines, lang),
		}
		applyNoGroupSituation(&ev, &v, sit, lang)
		v.unconditional = variantIsEmpty(v)
		ev.variants = []conditionVariant{v}
		return ev
	}

	r := *it.Reading
	ev.fallback = r.Fallback
	if len(r.Groups) > 0 || len(it.UnstatedCitations) > 0 {
		ev.citeKnown = true
	}

	if opts.Session != nil {
		mr := settle.MatchClaims(r, *opts.Session)
		if !mr.Shown {
			ev.hideReason = string(mr.Reason)
			if !opts.KeepHidden {
				ev.active = false
				return ev
			}
		}
		ev.needsCite = mr.Cite
		if mr.Cite {
			ev.citations = dedupSortCitations(mr.Citations)
		}
		ev.placeUnverified = mr.PlaceUnverified
		ev.actorUnverified = mr.ActorUnverified

		// Collect condition variants from the groups that count at this session.
		var matchedGroups []settle.ClaimGroupReading
		for _, g := range r.Groups {
			gm := settle.Match(g.App, *opts.Session)
			if !gm.Shown && !opts.KeepHidden {
				continue
			}
			matchedGroups = append(matchedGroups, g)
			v := variantFromGroup(g, nil, exc, lang)
			ev.variants = append(ev.variants, v)
		}
		if len(ev.variants) == 0 {
			v := conditionVariant{
				timeBounds: formatWireDeadlines(it.Deadlines, lang),
			}
			applyNoGroupSituation(&ev, &v, sit, lang)
			v.unconditional = variantIsEmpty(v)
			ev.variants = []conditionVariant{v}
			return ev
		}
		applyItemSituations(&ev, matchedGroups, sit, lang)
		return ev
	}

	// Session-agnostic mode: fold via opts.FoldForWire, opts.ReadCache, or settle.FoldForWire.
	var wire settle.WireApplicability
	switch {
	case opts.FoldForWire != nil:
		wire = opts.FoldForWire(it.ID, r, it.Corrections, opts.Now, opts.HubReincluded)
	case opts.ReadCache != nil && it.ID != "":
		wire = opts.ReadCache.FoldForWire(it.ID, r, it.Corrections, opts.Now, opts.HubReincluded)
	default:
		wire = settle.FoldForWire(r, it.Corrections, opts.Now, opts.HubReincluded)
	}
	ev.inexact = append([]string(nil), wire.Inexact...)
	ev.violations = append([]string(nil), wire.Violations...)
	ev.noSendReason = wire.NoSendReason
	if wire.NoSend {
		switch wire.NoSendReason {
		case settle.NoGroupUserRejected:
			ev.hideReason = string(settle.HideUserRejected)
		case settle.NoGroupExpired:
			ev.hideReason = string(settle.HideExpired)
		default:
			ev.hideReason = DropNoSend
		}
		if !opts.KeepHidden {
			ev.active = false
			return ev
		}
	}
	if opts.Now != "" && wireWindowExpired(wire.When, opts.Now) {
		ev.hideReason = string(settle.HideExpired)
		if !opts.KeepHidden {
			ev.active = false
			return ev
		}
	}

	// Citation tail ONLY when folded where-mode is unstated (never any/unlimited or limited).
	if wire.Where.Mode == settle.WireModeUnstated && !opts.SuppressUnstatedTail {
		cites := collectUnstatedCitations(r)
		if len(cites) == 0 && len(it.UnstatedCitations) > 0 {
			cites = dedupSortCitations(it.UnstatedCitations)
		}
		if len(cites) > 0 {
			ev.needsCite = true
			ev.citations = cites
		}
	}

	liveGroups := liveClaimGroups(r)
	for _, g := range liveGroups {
		if g.App.Place.SystemUnknown {
			ev.placeUnverified = true
		}
		v := variantFromGroup(g, it.Deadlines, exc, lang)
		ev.variants = append(ev.variants, v)
	}
	if len(ev.variants) == 0 {
		dls := wire.Deadlines
		if len(it.Deadlines) > 0 {
			dls = it.Deadlines
		}
		v := conditionVariant{
			timeBounds: formatWireDeadlines(dls, lang),
		}
		applyNoGroupSituation(&ev, &v, sit, lang)
		v.unconditional = variantIsEmpty(v)
		ev.variants = []conditionVariant{v}
		return ev
	}
	applyItemSituations(&ev, liveGroups, sit, lang)
	return ev
}

func applyNoGroupSituation(ev *evaluatedItem, v *conditionVariant, itemSit, lang string) {
	if itemSit == "" {
		return
	}
	bounded := ev.item.ProtectedCore || ev.item.IsConfirmedHard || isProhibitiveRuleBody(ev.item.Body)
	var rendered string
	if bounded {
		rendered = formatProtectedOwnSituation(itemSit, lang)
	} else {
		rendered = compactOwnSituation(itemSit, lang)
	}
	if ev.item.IsSynthesizedCarrier {
		ev.carrierSit = rendered
		return
	}
	v.situation = rendered
}

func applyItemSituations(ev *evaluatedItem, groups []settle.ClaimGroupReading, itemSit, lang string) {
	bounded := ev.item.ProtectedCore || ev.item.IsConfirmedHard || isProhibitiveRuleBody(ev.item.Body)
	formatOwn := func(sit string) string {
		if bounded {
			return formatProtectedOwnSituation(sit, lang)
		}
		return compactOwnSituation(sit, lang)
	}
	formatList := func(sits []string) string {
		if bounded {
			return formatProtectedSituations(sits, lang)
		}
		return compactSituations(sits, true, lang)
	}

	if ev.item.IsSynthesizedCarrier {
		if itemSit != "" {
			ev.carrierSit = formatOwn(itemSit)
			return
		}
		var memberSits []string
		for _, g := range groups {
			if s := cleanText(g.Group.Sit); s != "" {
				memberSits = append(memberSits, s)
			}
		}
		if len(memberSits) == 0 {
			return
		}
		ev.carrierSit = formatList(memberSits)
		if ev.item.ProtectedCore &&
			(ev.item.IsConfirmedHard ||
				ev.item.Identity.Tier == IdentityHard ||
				(ev.item.Identity.Tier == IdentityGuardrail && ev.item.Identity.Status == StatusActive)) {
			ev.missingCarrierSit = true
		}
		return
	}

	if itemSit != "" {
		ownSit := formatOwn(itemSit)
		if len(ev.variants) == 1 {
			ev.variants[0].situation = ownSit
			ev.variants[0].unconditional = variantIsEmpty(ev.variants[0])
		} else {
			ev.carrierSit = ownSit
		}
		return
	}

	var groupSits []string
	seen := map[string]bool{}
	for _, g := range groups {
		if s := cleanText(g.Group.Sit); s != "" {
			k := norm.Q(s)
			if k != "" && !seen[k] {
				seen[k] = true
				groupSits = append(groupSits, s)
			}
		}
	}
	if len(groupSits) == 0 {
		return
	}
	if len(groupSits) <= 2 && len(ev.variants) == len(groups) {
		for i, g := range groups {
			if s := cleanText(g.Group.Sit); s != "" {
				ev.variants[i].situation = formatOwn(s)
				ev.variants[i].unconditional = variantIsEmpty(ev.variants[i])
			}
		}
		return
	}
	ev.carrierSit = formatList(groupSits)
}

func situationSep(lang string) string {
	if lang == "en" {
		return "; "
	}
	return "；"
}

func formatSituationSummarySuffix(total int, lang string) string {
	if lang == "en" {
		return " (" + strconv.Itoa(total) + " situations total; see recall)"
	}
	return " 等 " + strconv.Itoa(total) + " 种情形，详见召回"
}

func formatSituationCountOnly(total int, lang string) string {
	if lang == "en" {
		return "(" + strconv.Itoa(total) + " situations total; see recall)"
	}
	return "共 " + strconv.Itoa(total) + " 种情形，详见召回"
}

func formatSituationTruncatedRecallSuffix(lang string) string {
	if lang == "en" {
		return " (see recall)"
	}
	return "（详见召回）"
}

// parseSituationSummarySuffix recognizes counted and recall-pointer suffixes
// emitted by formatProtectedSituations, compactConfirmedHardProtected, and
// compactSituations (including delta markers such as "另有 N 项" and "+N more").
func parseSituationSummarySuffix(seg string) (head string, count int, isDelta bool, truncated bool, ok bool) {
	s := strings.TrimSpace(seg)
	for _, suf := range []string{" 种情形，详见召回", " 种情形"} {
		if strings.HasSuffix(s, suf) {
			trimmed := strings.TrimSuffix(s, suf)
			if idx := strings.LastIndex(trimmed, " 等 "); idx >= 0 {
				if n, err := strconv.Atoi(trimmed[idx+len(" 等 "):]); err == nil && n > 0 {
					return strings.TrimSpace(trimmed[:idx]), n, false, false, true
				}
			}
			if strings.HasPrefix(trimmed, "共 ") {
				if n, err := strconv.Atoi(strings.TrimPrefix(trimmed, "共 ")); err == nil && n > 0 {
					return "", n, false, false, true
				}
			}
		}
	}
	for _, suf := range []string{" situations total; see recall)", " situations total)"} {
		if strings.HasSuffix(s, suf) {
			trimmed := strings.TrimSuffix(s, suf)
			if idx := strings.LastIndex(trimmed, " ("); idx >= 0 {
				if n, err := strconv.Atoi(trimmed[idx+len(" ("):]); err == nil && n > 0 {
					return strings.TrimSpace(trimmed[:idx]), n, false, false, true
				}
			}
			if strings.HasPrefix(trimmed, "(") {
				if n, err := strconv.Atoi(strings.TrimPrefix(trimmed, "(")); err == nil && n > 0 {
					return "", n, false, false, true
				}
			}
		}
	}
	if strings.HasPrefix(s, "另有 ") {
		for _, suf := range []string{" 项见召回", " 项"} {
			if strings.HasSuffix(s, suf) {
				numStr := strings.TrimSuffix(strings.TrimPrefix(s, "另有 "), suf)
				if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
					return "", n, true, false, true
				}
			}
		}
	}
	if strings.HasPrefix(s, "+") {
		for _, suf := range []string{" more in recall", " more"} {
			if strings.HasSuffix(s, suf) {
				numStr := strings.TrimSuffix(strings.TrimPrefix(s, "+"), suf)
				if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
					return "", n, true, false, true
				}
			}
		}
	}
	for _, suf := range []string{"（详见召回）", " (see recall)"} {
		if strings.HasSuffix(s, suf) {
			trimmed := strings.TrimSpace(strings.TrimSuffix(s, suf))
			return trimmed, 0, false, true, true
		}
	}
	return "", 0, false, false, false
}

// splitSituationPartsWithExtra deduplicates raw situation strings by normalized
// text, strips trailing summary/recall suffixes BEFORE semicolon splitting (so
// "; see recall)" stays intact), falls back to enumeration comma/ideographic-
// comma splitting when a single semicolon-free segment exceeds the benign byte
// cap, and takes the max hidden count across entries so overlapping merges do
// not inflate totals.
func splitSituationPartsWithExtra(raws []string) ([]string, int, bool) {
	var parts []string
	extra := 0
	anyTruncated := false
	seenRaw := map[string]bool{}
	for _, raw := range raws {
		cleaned := cleanText(raw)
		rk := norm.Q(cleaned)
		if rk == "" || seenRaw[rk] {
			continue
		}
		seenRaw[rk] = true

		body := cleaned
		trailingTotal := 0
		trailingDelta := 0
		if head, n, isDelta, trunc, ok := parseSituationSummarySuffix(body); ok && !isDelta {
			body = head
			if trunc {
				anyTruncated = true
			} else {
				trailingTotal = n
			}
		}

		segs := splitClauseParts(body)
		if len(segs) == 1 && len(segs[0]) > protectedBenignSitMaxBytes {
			var sub []string
			for _, seg := range strings.FieldsFunc(segs[0], func(r rune) bool {
				return r == '、' || r == '，' || r == ',' || r == '\n'
			}) {
				if c := cleanText(seg); c != "" {
					sub = append(sub, c)
				}
			}
			if len(sub) > 1 {
				segs = sub
			}
		}
		for len(segs) > 0 {
			lastIdx := len(segs) - 1
			head, n, isDelta, trunc, ok := parseSituationSummarySuffix(segs[lastIdx])
			if !ok {
				break
			}
			if head != "" {
				segs[lastIdx] = head
			} else {
				segs = segs[:lastIdx]
			}
			if trunc {
				anyTruncated = true
			} else if isDelta {
				trailingDelta += n
			} else if n > trailingTotal {
				trailingTotal = n
			}
		}

		hidden := trailingDelta
		if trailingTotal > len(segs) && trailingTotal-len(segs) > hidden {
			hidden = trailingTotal - len(segs)
		}
		if hidden > extra {
			extra = hidden
		}
		parts = append(parts, segs...)
	}
	return parts, extra, anyTruncated
}

func joinedByteLen(items []string, sepLen int) int {
	if len(items) == 0 {
		return 0
	}
	n := sepLen * (len(items) - 1)
	for _, s := range items {
		n += len(s)
	}
	return n
}

func formatProtectedOwnSituation(itemSit, lang string) string {
	parts, extra, anyTrunc := splitSituationPartsWithExtra([]string{itemSit})
	if len(parts) <= 1 && extra == 0 && !anyTrunc && len(itemSit) <= protectedSitTotalMaxBytes {
		return itemSit
	}
	out, summarized := formatProtectedSituationsWithFlag([]string{itemSit}, lang)
	if !summarized && extra == 0 && !anyTrunc {
		return itemSit
	}
	return out
}

// formatProtectedSituations bounds enumerated free-text situations on both
// protected and prohibitive lines while structured exceptions, exclusions, and
// scope boundaries stay untouched in their own sections. Short lists within the
// inline clause and UTF-8 byte caps stay verbatim; larger lists (such as
// multi-leaf carrier member fallbacks) keep leading restrictive clauses first,
// then the shortest representative benign clauses strictly within the byte cap
// (truncating an oversized leading clause on a rune boundary), followed by a
// counted summary suffix with an explicit recall pointer.
func formatProtectedSituations(raws []string, lang string) string {
	out, _ := formatProtectedSituationsWithFlag(raws, lang)
	return out
}

func truncateSituationClause(s string, maxBytes int) string {
	const ell = "…"
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(ell) {
		return truncateUTF8Bytes(ell, maxBytes)
	}
	base := truncateUTF8Bytes(strings.TrimSuffix(s, ell), maxBytes-len(ell))
	return strings.TrimSpace(base) + ell
}

func formatProtectedSituationsWithFlag(raws []string, lang string) (string, bool) {
	parts, extraOmitted, anyTrunc := splitSituationPartsWithExtra(raws)
	var ordered []string
	var mustKeep []string
	var benign []string
	seen := map[string]bool{}
	for _, s := range parts {
		k := norm.Q(s)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		ordered = append(ordered, s)
		if clauseHasRestrictionOrException(s) {
			mustKeep = append(mustKeep, s)
		} else {
			benign = append(benign, s)
		}
	}
	total := len(ordered) + extraOmitted
	if len(ordered) == 0 {
		if total > 0 {
			return formatSituationCountOnly(total, lang), true
		}
		return "", false
	}
	sep := situationSep(lang)
	sepLen := len(sep)
	if extraOmitted == 0 && !anyTrunc &&
		len(mustKeep) <= protectedMustKeepSitMaxClauses &&
		len(benign) <= protectedSitInlineMaxClauses &&
		joinedByteLen(ordered, sepLen) <= protectedSitTotalMaxBytes &&
		joinedByteLen(benign, sepLen) <= protectedBenignSitMaxBytes {
		return strings.Join(ordered, sep), false
	}

	kept := make([]string, 0, min(len(ordered), protectedMustKeepSitMaxClauses+protectedBenignSitCompactKeep))
	usedBytes := 0
	truncatedFirst := anyTrunc
	for _, s := range mustKeep {
		if len(kept) >= protectedMustKeepSitMaxClauses {
			break
		}
		if len(kept) == 0 && len(s) > protectedSitTotalMaxBytes {
			clipped := truncateSituationClause(s, protectedSitTotalMaxBytes)
			kept = append(kept, clipped)
			usedBytes = len(clipped)
			truncatedFirst = true
			break
		}
		add := len(s)
		if len(kept) > 0 {
			add += sepLen
		}
		if usedBytes+add > protectedSitTotalMaxBytes {
			break
		}
		kept = append(kept, s)
		usedBytes += add
	}
	if len(benign) > 1 {
		sort.Slice(benign, func(i, j int) bool {
			ri, rj := utf8.RuneCountInString(benign[i]), utf8.RuneCountInString(benign[j])
			if ri != rj {
				return ri < rj
			}
			if len(benign[i]) != len(benign[j]) {
				return len(benign[i]) < len(benign[j])
			}
			return benign[i] < benign[j]
		})
	}
	keptBenign := 0
	benignBytes := 0
	for _, s := range benign {
		if keptBenign >= protectedBenignSitCompactKeep {
			break
		}
		if len(kept) == 0 && len(s) > protectedBenignSitMaxBytes {
			clipped := truncateSituationClause(s, protectedBenignSitMaxBytes)
			kept = append(kept, clipped)
			usedBytes = len(clipped)
			benignBytes = len(clipped)
			keptBenign++
			truncatedFirst = true
			break
		}
		addTotal := len(s)
		if len(kept) > 0 {
			addTotal += sepLen
		}
		addBenign := len(s)
		if keptBenign > 0 {
			addBenign += sepLen
		}
		if usedBytes+addTotal > protectedSitTotalMaxBytes || benignBytes+addBenign > protectedBenignSitMaxBytes {
			break
		}
		kept = append(kept, s)
		usedBytes += addTotal
		benignBytes += addBenign
		keptBenign++
	}
	if len(kept) < total {
		return strings.Join(kept, sep) + formatSituationSummarySuffix(total, lang), true
	}
	if truncatedFirst {
		return strings.Join(kept, sep) + formatSituationTruncatedRecallSuffix(lang), true
	}
	return strings.Join(ordered, sep), false
}

func compactOwnSituation(itemSit, lang string) string {
	parts, extra, anyTrunc := splitSituationPartsWithExtra([]string{itemSit})
	if extra > 0 || anyTrunc {
		return formatProtectedOwnSituation(itemSit, lang)
	}
	if len(parts) <= 1 {
		if len(itemSit) > protectedSitTotalMaxBytes {
			return formatProtectedOwnSituation(itemSit, lang)
		}
		return itemSit
	}
	// Never compact short conjunctive single-item clauses when any clause
	// carries a negation, exception, or scope restriction; still bound
	// oversized lists through formatProtectedOwnSituation.
	for _, part := range parts {
		if clauseHasRestrictionOrException(part) {
			if len(itemSit) <= protectedSitTotalMaxBytes {
				return itemSit
			}
			return formatProtectedOwnSituation(itemSit, lang)
		}
	}
	return compactSituations(parts, false, lang)
}

func compactSituations(raws []string, alwaysSort bool, lang string) string {
	var mustKeep []string
	var benign []string
	seen := map[string]bool{}
	for _, raw := range raws {
		s := cleanText(raw)
		if s == "" {
			continue
		}
		k := norm.Q(s)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		if clauseHasRestrictionOrException(s) {
			mustKeep = append(mustKeep, s)
		} else {
			benign = append(benign, s)
		}
	}
	total := len(mustKeep) + len(benign)
	if total == 0 {
		return ""
	}
	sep := "；"
	if lang == "en" {
		sep = "; "
	}
	if len(mustKeep) > 0 {
		if len(mustKeep) > protectedMustKeepSitMaxClauses || joinedByteLen(mustKeep, len(sep)) > protectedSitTotalMaxBytes {
			return formatProtectedSituations(raws, lang)
		}
		if len(benign) <= 2 {
			all := make([]string, 0, total)
			all = append(all, mustKeep...)
			all = append(all, benign...)
			return strings.Join(all, sep)
		}
		sort.Slice(benign, func(i, j int) bool {
			ri, rj := utf8.RuneCountInString(benign[i]), utf8.RuneCountInString(benign[j])
			if ri != rj {
				return ri < rj
			}
			return benign[i] < benign[j]
		})
		out := make([]string, 0, len(mustKeep)+3)
		out = append(out, mustKeep...)
		out = append(out, benign[0], benign[1])
		omitted := len(benign) - 2
		if lang == "en" {
			out = append(out, "+"+strconv.Itoa(omitted)+" more")
		} else {
			out = append(out, "另有 "+strconv.Itoa(omitted)+" 项")
		}
		return strings.Join(out, sep)
	}
	if alwaysSort || len(benign) > 2 {
		sort.Slice(benign, func(i, j int) bool {
			ri, rj := utf8.RuneCountInString(benign[i]), utf8.RuneCountInString(benign[j])
			if ri != rj {
				return ri < rj
			}
			return benign[i] < benign[j]
		})
	}
	if len(benign) <= 2 {
		return strings.Join(benign, sep)
	}
	if lang == "en" {
		return benign[0] + "; " + benign[1] + " (" + strconv.Itoa(len(benign)) + " situations total)"
	}
	return benign[0] + "；" + benign[1] + " 等 " + strconv.Itoa(len(benign)) + " 种情形"
}

func splitClauseParts(s string) []string {
	var parts []string
	for _, seg := range strings.FieldsFunc(s, func(r rune) bool { return r == '；' || r == ';' }) {
		if c := cleanText(seg); c != "" {
			parts = append(parts, c)
		}
	}
	return parts
}

func liveClaimGroups(r settle.ClaimsReading) []settle.ClaimGroupReading {
	out := make([]settle.ClaimGroupReading, 0, len(r.Groups))
	for _, g := range r.Groups {
		if g.App.Place.ExcludeAll && len(g.App.Place.WidenedTo) == 0 {
			continue
		}
		if g.App.Actor.ExcludeAll && len(g.App.Actor.WidenedTo) == 0 {
			continue
		}
		out = append(out, g)
	}
	return out
}

func collectUnstatedCitations(r settle.ClaimsReading) []settle.Citation {
	var out []settle.Citation
	for _, g := range liveClaimGroups(r) {
		if g.App.Place.Value != settle.TriUnstated && !g.App.Place.SystemUnknown {
			continue
		}
		if len(g.App.Citations) > 0 {
			out = append(out, g.App.Citations...)
			continue
		}
		for _, p := range g.App.Place.UsedAt {
			if placeIsEmpty(p) {
				continue
			}
			out = append(out, settle.Citation{System: p.System, Place: p})
		}
	}
	return dedupSortCitations(out)
}

func wireWindowExpired(w settle.WireWhen, now string) bool {
	if w.Mode != settle.WireModeLimited || w.End == nil {
		return false
	}
	if strings.TrimSpace(w.End.Event) != "" || strings.TrimSpace(w.End.Date) == "" {
		return false
	}
	vt := &entry.ValidTime{F: strings.TrimSpace(w.Start), T: strings.TrimSpace(w.End.Date)}
	return !settle.Valid(vt, settle.TimePoint(strings.TrimSpace(now)))
}

func variantFromGroup(
	g settle.ClaimGroupReading,
	deadlines []settle.WireDeadline,
	itemExc string,
	lang string,
) conditionVariant {
	var v conditionVariant

	if g.App.Place.Value == settle.TriLimited {
		for _, p := range g.App.Place.LimitedTo {
			if lbl := formatPlace(p, lang); lbl != "" {
				v.places = appendUniqueStr(v.places, lbl)
			}
		}
	}
	for _, p := range g.App.Place.NotApplicableAt {
		if lbl := formatPlace(p, lang); lbl != "" {
			v.excludedPlaces = appendUniqueStr(v.excludedPlaces, lbl)
		}
	}
	if len(v.excludedPlaces) > 0 {
		for _, p := range g.App.Place.WidenedTo {
			if lbl := formatPlace(p, lang); lbl != "" {
				v.reincluded = appendUniqueStr(v.reincluded, lbl)
			}
		}
	}

	if g.App.Actor.Value == settle.TriLimited {
		for _, a := range g.App.Actor.LimitedTo {
			if lbl := formatActor(a, lang); lbl != "" {
				v.actors = appendUniqueStr(v.actors, lbl)
			}
		}
	}
	for _, a := range g.App.Actor.Excluded {
		if lbl := formatActor(a, lang); lbl != "" {
			v.excludedActors = appendUniqueStr(v.excludedActors, lbl)
		}
	}

	if tb := formatTimeApplicability(g.App.Time, lang); tb != "" {
		v.timeBounds = appendUniqueStr(v.timeBounds, tb)
	}
	for _, dl := range formatWireDeadlines(deadlines, lang) {
		v.timeBounds = appendUniqueStr(v.timeBounds, dl)
	}
	if rh := formatRoughHorizon(g.App.Time.RoughHorizon, lang); rh != "" {
		v.roughTime = appendUniqueStr(v.roughTime, rh)
	}
	if se := formatSeedExpiring(g.App.Time.SeedExpiring, lang); se != "" {
		v.roughTime = appendUniqueStr(v.roughTime, se)
	}

	// Carrier-level poles, exception, and situation are lifted out of per-group
	// variants so they render once per line instead of repeating per group.
	// Keep group-level exception only when distinct from carrier-level exception.
	if gExc := cleanText(g.Group.Exc); gExc != "" {
		if itemExc == "" || (norm.Q(gExc) != norm.Q(itemExc) && !norm.Contains(itemExc, gExc)) {
			v.exception = gExc
		}
	}
	v.unconditional = variantIsEmpty(v)
	return v
}

func variantIsEmpty(v conditionVariant) bool {
	return len(v.places) == 0 &&
		len(v.excludedPlaces) == 0 &&
		len(v.actors) == 0 &&
		len(v.excludedActors) == 0 &&
		len(v.timeBounds) == 0 &&
		len(v.roughTime) == 0 &&
		v.situation == "" &&
		v.exception == ""
}

func carrierExcCovers(excs []carrierException, text string) bool {
	qt := norm.Q(text)
	if qt == "" {
		return true
	}
	for _, ex := range excs {
		if norm.Q(ex.text) == qt || norm.Contains(ex.text, text) {
			return true
		}
	}
	return false
}

func renderProtectedBlock(
	body string,
	knownQBody string,
	rawVariants []conditionVariant,
	carrierSits []string,
	carrierPoles []Pole,
	carrierExcs []carrierException,
	sideNotes []string,
	placeUnverified bool,
	actorUnverified bool,
	protectedCore bool,
	lang string,
) string {
	excMatcher := bodyExcMatcher{
		body:       body,
		bodyClean:  true,
		qBody:      knownQBody,
		qBodyReady: knownQBody != "",
	}
	var keptCarrierExcs []carrierException
	for _, ex := range carrierExcs {
		if ex.text != "" && !excMatcher.contains(ex.text) {
			keptCarrierExcs = append(keptCarrierExcs, ex)
		}
	}

	var conditional []conditionVariant
	var seenVar map[string]bool
	hasUnconditional := false
	dedupVariants := len(rawVariants) > 1

	for _, v := range rawVariants {
		// Suppress exact exception duplicate only when body already embeds an explicit
		// exception cue + text or when carrier-level exception already covers it.
		if v.exception != "" && (excMatcher.contains(v.exception) || carrierExcCovers(keptCarrierExcs, v.exception)) {
			v.exception = ""
		}
		if variantIsEmpty(v) {
			hasUnconditional = true
			continue
		}
		if dedupVariants {
			k := variantKey(v)
			if seenVar == nil {
				seenVar = make(map[string]bool, len(rawVariants))
			} else if seenVar[k] {
				continue
			}
			seenVar[k] = true
		}
		conditional = append(conditional, v)
	}

	addCarrierExc := func(text string) {
		if text == "" || excMatcher.contains(text) || carrierExcCovers(keptCarrierExcs, text) {
			return
		}
		keptCarrierExcs = append(keptCarrierExcs, carrierException{text: text})
	}

	prohibitive := isProhibitiveRuleBody(body)
	allowCompact := !protectedCore && !prohibitive
	if allowCompact && (len(carrierSits) > 2 || (len(carrierSits) > 1 && joinedByteLen(carrierSits, len(situationSep(lang))) > protectedSitTotalMaxBytes)) {
		if compacted := compactSituations(carrierSits, true, lang); compacted != "" {
			carrierSits = []string{compacted}
		}
	} else if allowCompact && len(carrierSits) == 1 && len(carrierSits[0]) > protectedSitTotalMaxBytes {
		if bounded := formatProtectedOwnSituation(carrierSits[0], lang); bounded != "" {
			carrierSits = []string{bounded}
		}
	} else if !allowCompact && (len(carrierSits) > 1 || (len(carrierSits) == 1 && len(carrierSits[0]) > protectedSitTotalMaxBytes)) {
		if bounded := formatProtectedSituations(carrierSits, lang); bounded != "" {
			carrierSits = []string{bounded}
		}
	}

	var sections []string
	switch len(conditional) {
	case 0:
		if len(carrierSits) > 0 {
			if lang == "en" {
				sections = append(sections, "Applies: "+strings.Join(carrierSits, "; "))
			} else {
				sections = append(sections, "适用："+strings.Join(carrierSits, "；"))
			}
		}
	case 1:
		v := conditional[0]
		applies := renderAppliesParts(v, lang, allowCompact)
		if hasUnconditional {
			if len(applies) == 0 && v.exception != "" {
				if len(carrierSits) > 0 {
					if lang == "en" {
						sections = append(sections, "Applies: "+strings.Join(carrierSits, "; "))
					} else {
						sections = append(sections, "适用："+strings.Join(carrierSits, "；"))
					}
				}
				addCarrierExc(v.exception)
			} else {
				// One unconditional active claim alongside one conditional variant: keep both visible side-by-side.
				generalLbl := "通用"
				appliesLbl := "适用："
				barSep := " ｜ "
				if lang == "en" {
					generalLbl = "general"
					appliesLbl = "Applies: "
					barSep = " | "
				}
				compact := renderVariantCompact(v, lang, allowCompact)
				if compact != "" {
					sections = append(sections, appliesLbl+generalLbl+barSep+compact)
				}
				var extraSits []string
				for _, s := range carrierSits {
					if v.situation == "" || (norm.Q(s) != norm.Q(v.situation) && !norm.Contains(v.situation, s)) {
						extraSits = append(extraSits, s)
					}
				}
				if len(extraSits) > 0 {
					if lang == "en" {
						sections = append(sections, "Situation: "+strings.Join(extraSits, "; "))
					} else {
						sections = append(sections, "情境："+strings.Join(extraSits, "；"))
					}
				}
			}
		} else {
			for _, s := range carrierSits {
				if v.situation == "" || (norm.Q(s) != norm.Q(v.situation) && !norm.Contains(v.situation, s)) {
					applies = append(applies, s)
				}
			}
			if len(applies) > 0 {
				if lang == "en" {
					sections = append(sections, "Applies: "+strings.Join(applies, ", "))
				} else {
					sections = append(sections, "适用："+strings.Join(applies, "，"))
				}
			}
			if v.exception != "" {
				addCarrierExc(v.exception)
			}
		}
	default:
		// Multiple differing condition variants on the same body: render side-by-side without losing pairings.
		allOnlyException := !hasUnconditional
		for _, v := range conditional {
			if len(v.places) > 0 || len(v.excludedPlaces) > 0 || len(v.actors) > 0 || len(v.excludedActors) > 0 ||
				len(v.timeBounds) > 0 || len(v.roughTime) > 0 || v.situation != "" {
				allOnlyException = false
				break
			}
		}
		if allOnlyException {
			if len(carrierSits) > 0 {
				if lang == "en" {
					sections = append(sections, "Applies: "+strings.Join(carrierSits, "; "))
				} else {
					sections = append(sections, "适用："+strings.Join(carrierSits, "；"))
				}
			}
			for _, v := range conditional {
				addCarrierExc(v.exception)
			}
		} else {
			branches := compactConditionalBranches(hasUnconditional, conditional, lang, allowCompact)
			if len(branches) > 0 {
				if lang == "en" {
					sections = append(sections, "Applies: "+strings.Join(branches, " | "))
				} else {
					sections = append(sections, "适用："+strings.Join(branches, " ｜ "))
				}
			}
			if len(carrierSits) > 0 {
				joinedBranches := strings.Join(branches, " ")
				var extraSits []string
				for _, s := range carrierSits {
					if !norm.Contains(joinedBranches, s) {
						extraSits = append(extraSits, s)
					}
				}
				if len(extraSits) > 0 {
					if lang == "en" {
						sections = append(sections, "Situation: "+strings.Join(extraSits, "; "))
					} else {
						sections = append(sections, "情境："+strings.Join(extraSits, "；"))
					}
				}
			}
		}
	}

	if len(carrierPoles) > 0 {
		if pt := renderPoles(carrierPoles, lang); pt != "" {
			if lang == "en" {
				sections = append(sections, "Poles: "+pt)
			} else {
				sections = append(sections, "两端："+pt)
			}
		}
	}

	if len(keptCarrierExcs) > 0 {
		excParts := make([]string, 0, len(keptCarrierExcs))
		for _, ex := range keptCarrierExcs {
			excParts = append(excParts, formatExceptionText(ex.text, ex.origin, lang))
		}
		if lang == "en" {
			sections = append(sections, "Except: "+strings.Join(excParts, "; "))
		} else {
			sections = append(sections, "例外："+strings.Join(excParts, "；"))
		}
	}

	if len(sideNotes) > 0 {
		if lang == "en" {
			sections = append(sections, "Note: "+strings.Join(sideNotes, "; "))
		} else {
			sections = append(sections, "并排："+strings.Join(sideNotes, "；"))
		}
	}

	if placeUnverified {
		if lang == "en" {
			sections = append(sections, "scope unverified")
		} else {
			sections = append(sections, "适用范围待核实")
		}
	}
	if actorUnverified {
		if lang == "en" {
			sections = append(sections, "actor unverified")
		} else {
			sections = append(sections, "适用对象待核实")
		}
	}

	if len(sections) == 0 {
		return ""
	}
	if lang == "en" {
		return " (" + strings.Join(sections, "; ") + ")"
	}
	return "（" + strings.Join(sections, "；") + "）"
}

func renderVariantCompact(v conditionVariant, lang string, allowListCompact bool) string {
	parts := renderAppliesParts(v, lang, allowListCompact)
	if v.exception != "" {
		if lang == "en" {
			parts = append(parts, "except: "+v.exception)
		} else {
			parts = append(parts, "例外："+v.exception)
		}
	}
	if lang == "en" {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts, "，")
}

type protectedClauseKind int

const (
	clauseUserExclusion protectedClauseKind = iota
	clauseCarrierException
	clauseCarrierPole
	clauseOtherApplies
	clauseSideNote
)

type protectedClause struct {
	kind protectedClauseKind
	text string
}

func hasAnySituation(variants []conditionVariant, carrierSits []string) bool {
	for _, s := range carrierSits {
		if s != "" {
			return true
		}
	}
	for _, v := range variants {
		if v.situation != "" {
			return true
		}
	}
	return false
}

func formatConfirmedHardHead(prefix, body, truncMarker string, bodyRunes, bodyBytes int, hasRuneCap, hasByteCap bool) (string, bool) {
	if (hasRuneCap && bodyRunes <= 0) || (hasByteCap && bodyBytes <= 0) {
		return prefix, false
	}
	capR, capB := 0, 0
	if hasRuneCap {
		capR = bodyRunes
	}
	if hasByteCap {
		capB = bodyBytes
	}
	if fitsStringCap(body, capR, capB) {
		return prefix + body, true
	}
	remR, remB, ok := subLineCap(capR, capB, utf8.RuneCountInString(truncMarker), len(truncMarker))
	if !ok {
		return prefix + truncateToCap(truncMarker, capR, capB), false
	}
	tb := truncateToCap(body, remR, remB)
	if tb == "" {
		return prefix + truncateToCap(truncMarker, capR, capB), false
	}
	return prefix + tb + truncMarker, true
}

func compactConfirmedHardProtected(
	prefix, body, truncMarker string,
	maxRunes, maxBytes int,
	rawVariants []conditionVariant,
	carrierSits []string,
	carrierPoles []Pole,
	carrierExcs []carrierException,
	sideNotes []string,
	placeUnverified, actorUnverified bool,
	lang string,
) (string, int) {
	var clauses []protectedClause
	addClause := func(seen map[string]bool, kind protectedClauseKind, text string) {
		k := norm.Q(text)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		clauses = append(clauses, protectedClause{kind: kind, text: text})
	}

	// Priority 1: user-level exclusions (excluded places, excluded actors).
	seenExcl := map[string]bool{}
	for _, v := range rawVariants {
		for _, pl := range v.excludedPlaces {
			var s string
			if lang == "en" {
				s = "not in " + pl
				if len(v.reincluded) > 0 {
					s += " (re-included: " + strings.Join(v.reincluded, ", ") + ")"
				}
			} else {
				s = "不适用于" + pl
				if len(v.reincluded) > 0 {
					s += "（其中" + strings.Join(v.reincluded, "、") + "仍适用）"
				}
			}
			addClause(seenExcl, clauseUserExclusion, s)
		}
		for _, ac := range v.excludedActors {
			if lang == "en" {
				addClause(seenExcl, clauseUserExclusion, "not for "+ac)
			} else {
				addClause(seenExcl, clauseUserExclusion, "不用于"+ac)
			}
		}
	}

	// Priority 2: carrier exceptions (whole sub-clauses) and carrier poles.
	seenExc := map[string]bool{}
	for _, ex := range carrierExcs {
		for _, part := range splitClauseParts(ex.text) {
			if bodyAlreadyContainsException(body, part) {
				continue
			}
			addClause(seenExc, clauseCarrierException, formatExceptionText(part, ex.origin, lang))
		}
	}
	for _, v := range rawVariants {
		for _, part := range splitClauseParts(v.exception) {
			if bodyAlreadyContainsException(body, part) {
				continue
			}
			addClause(seenExc, clauseCarrierException, part)
		}
	}
	seenPole := map[string]bool{}
	for _, p := range carrierPoles {
		if pt := renderPoles([]Pole{p}, lang); pt != "" {
			addClause(seenPole, clauseCarrierPole, pt)
		}
	}

	// Priority 3: remaining protected clauses (places, actors, time, side notes).
	// Free-text situations are extracted and split separately below so a long
	// situation list shrinks to a counted summary before body text or exceptions
	// are ever truncated or omitted.
	seenOther := map[string]bool{}
	var rawSits []string
	for _, v := range rawVariants {
		if len(v.places) > 0 {
			if lang == "en" {
				addClause(seenOther, clauseOtherApplies, "only in "+strings.Join(v.places, ", "))
			} else {
				addClause(seenOther, clauseOtherApplies, "仅限"+strings.Join(v.places, "、"))
			}
		}
		if len(v.actors) > 0 {
			if lang == "en" {
				addClause(seenOther, clauseOtherApplies, "for "+strings.Join(v.actors, ", "))
			} else {
				addClause(seenOther, clauseOtherApplies, "仅限"+strings.Join(v.actors, "、"))
			}
		}
		for _, tb := range v.timeBounds {
			addClause(seenOther, clauseOtherApplies, tb)
		}
		for _, rt := range v.roughTime {
			addClause(seenOther, clauseOtherApplies, rt)
		}
		if v.situation != "" {
			rawSits = append(rawSits, v.situation)
		}
	}
	rawSits = append(rawSits, carrierSits...)
	seenNote := map[string]bool{}
	for _, sn := range sideNotes {
		addClause(seenNote, clauseSideNote, sn)
	}
	if placeUnverified {
		if lang == "en" {
			addClause(seenOther, clauseOtherApplies, "scope unverified")
		} else {
			addClause(seenOther, clauseOtherApplies, "适用范围待核实")
		}
	}
	if actorUnverified {
		if lang == "en" {
			addClause(seenOther, clauseOtherApplies, "actor unverified")
		} else {
			addClause(seenOther, clauseOtherApplies, "适用对象待核实")
		}
	}

	splitSits, extraOmittedSits, anyTruncSits := splitSituationPartsWithExtra(rawSits)
	var mustSits, benignSits []string
	seenSit := map[string]bool{}
	for _, s := range splitSits {
		k := norm.Q(s)
		if k == "" || seenSit[k] {
			continue
		}
		seenSit[k] = true
		if clauseHasRestrictionOrException(s) {
			mustSits = append(mustSits, s)
		} else {
			benignSits = append(benignSits, s)
		}
	}
	sitParts := append(mustSits, benignSits...)
	totalSits := len(sitParts) + extraOmittedSits
	sep := situationSep(lang)
	countOnlySit := ""
	if totalSits > 0 {
		countOnlySit = formatSituationCountOnly(totalSits, lang)
	}
	renderWithSit := func(cs []protectedClause, sitText string) string {
		if sitText == "" {
			return renderTrimmedProtectedClauses(cs, lang)
		}
		withSit := make([]protectedClause, len(cs)+1)
		copy(withSit, cs)
		withSit[len(cs)] = protectedClause{kind: clauseOtherApplies, text: sitText}
		return renderTrimmedProtectedClauses(withSit, lang)
	}
	renderSitSlice := func(k int) string {
		if totalSits == 0 {
			return ""
		}
		if k == len(sitParts) && extraOmittedSits == 0 {
			if anyTruncSits {
				return strings.Join(sitParts, sep) + formatSituationTruncatedRecallSuffix(lang)
			}
			return strings.Join(sitParts, sep)
		}
		if k > 0 {
			return strings.Join(sitParts[:k], sep) + formatSituationSummarySuffix(totalSits, lang)
		}
		return countOnlySit
	}

	// Stage 1: preserve full body and all non-situation protected clauses while
	// shrinking situations by sub-clause to a counted summary with recall pointer.
	// If even the count-only marker cannot fit, count the omitted situation block
	// in omitted so callers always audit the drop.
	fullHead := prefix + body
	coreBlock := renderTrimmedProtectedClauses(clauses, lang)
	if fitsStringCap(fullHead+coreBlock, maxRunes, maxBytes) {
		if totalSits > 0 {
			for k := len(sitParts); k >= 0; k-- {
				cand := fullHead + renderWithSit(clauses, renderSitSlice(k))
				if fitsStringCap(cand, maxRunes, maxBytes) {
					return cand, 0
				}
			}
			omitTail := formatOmittedProtectedTail(1, lang)
			if fitsStringCap(fullHead+coreBlock+omitTail, maxRunes, maxBytes) {
				return fullHead + coreBlock + omitTail, 1
			}
			return fullHead + coreBlock, 1
		}
		return fullHead + coreBlock, 0
	}

	hasRuneCap := maxRunes > 0
	hasByteCap := maxBytes > 0
	prefixR := utf8.RuneCountInString(prefix)
	bodyR := utf8.RuneCountInString(body)
	truncR := utf8.RuneCountInString(truncMarker)
	remAfter := func(suffix string) (int, int) {
		r, b := 0, 0
		if hasRuneCap {
			r = maxRunes - prefixR - utf8.RuneCountInString(suffix)
		}
		if hasByteCap {
			b = maxBytes - len(prefix) - len(suffix)
		}
		return r, b
	}
	fitsMinBody := func(r, b int) bool {
		if hasRuneCap && r < min(bodyR, confirmedHardMinBodyRunes+truncR) {
			return false
		}
		if hasByteCap && b < min(len(body), confirmedHardMinBodyBytes+len(truncMarker)) {
			return false
		}
		return true
	}

	// Stage 2: keep all non-situation protected clauses intact when enough room
	// remains for the body, preferring to retain countOnlySit before omitting it.
	total := len(clauses)
	if totalSits > 0 {
		coreWithSit := renderWithSit(clauses, countOnlySit)
		s2r, s2b := remAfter(coreWithSit)
		if total == 0 || fitsMinBody(s2r, s2b) {
			if head, ok := formatConfirmedHardHead(prefix, body, truncMarker, s2r, s2b, hasRuneCap, hasByteCap); ok && fitsStringCap(head+coreWithSit, maxRunes, maxBytes) {
				return head + coreWithSit, 0
			}
		}
	}
	sitOmit := 0
	if totalSits > 0 {
		sitOmit = 1
	}
	stage2Suffix := coreBlock
	if sitOmit > 0 {
		withTail := coreBlock + formatOmittedProtectedTail(sitOmit, lang)
		tr, tb := remAfter(withTail)
		if total == 0 || fitsMinBody(tr, tb) {
			if head, ok := formatConfirmedHardHead(prefix, body, truncMarker, tr, tb, hasRuneCap, hasByteCap); ok && fitsStringCap(head+withTail, maxRunes, maxBytes) {
				return head + withTail, sitOmit
			}
		}
	}
	s2r, s2b := remAfter(stage2Suffix)
	if total == 0 || fitsMinBody(s2r, s2b) {
		if head, ok := formatConfirmedHardHead(prefix, body, truncMarker, s2r, s2b, hasRuneCap, hasByteCap); ok && fitsStringCap(head+stage2Suffix, maxRunes, maxBytes) {
			return head + stage2Suffix, sitOmit
		}
	}

	// Stage 3: append countOnlySit at lowest priority so situations are either
	// explicitly summarized or counted in omitted when dropped under tight caps.
	if totalSits > 0 {
		clauses = append(clauses, protectedClause{kind: clauseOtherApplies, text: countOnlySit})
		coreBlock = renderTrimmedProtectedClauses(clauses, lang)
		total = len(clauses)
	}

	// Preserve full body text whenever it fits within the reserved share (never
	// appending truncMarker to an untruncated body), then pack whole clauses in
	// priority order and give any leftover room back to the body.
	prefR, prefB := 0, 0
	if hasRuneCap {
		prefR = min(bodyR, max(confirmedHardMinBodyRunes, maxRunes/4))
		if maxPrefixBody := max(0, maxRunes-prefixR); prefR > maxPrefixBody {
			prefR = maxPrefixBody
		}
	}
	if hasByteCap {
		prefB = min(len(body), max(confirmedHardMinBodyBytes, maxBytes/4))
		if maxPrefixBody := max(0, maxBytes-len(prefix)); prefB > maxPrefixBody {
			prefB = maxPrefixBody
		}
	}
	head, _ := formatConfirmedHardHead(prefix, body, truncMarker, prefR, prefB, hasRuneCap, hasByteCap)
	expandHead := func(block, omitTail string) string {
		rr, rb := remAfter(block + omitTail)
		if h, ok := formatConfirmedHardHead(prefix, body, truncMarker, rr, rb, hasRuneCap, hasByteCap); ok && fitsStringCap(h+block+omitTail, maxRunes, maxBytes) {
			return h + block + omitTail
		}
		return head + block + omitTail
	}

	// Check the full clause list without an omission tail first because length
	// is non-monotonic at the final step (m == total drops the omission marker).
	if total > 0 && fitsStringCap(head+coreBlock, maxRunes, maxBytes) {
		return expandHead(coreBlock, ""), 0
	}

	packed := 0
	bestBlock := ""
	bestTail := ""
	for m := 1; m < total; m++ {
		block := renderTrimmedProtectedClauses(clauses[:m], lang)
		tail := formatOmittedProtectedTail(total-m, lang)
		if fitsStringCap(head+block+tail, maxRunes, maxBytes) {
			packed = m
			bestBlock = block
			bestTail = tail
		} else {
			break
		}
	}
	if packed > 0 {
		return expandHead(bestBlock, bestTail), total - packed
	}

	if total == 0 {
		return truncateToCap(head, maxRunes, maxBytes), 0
	}

	omitTail := formatOmittedProtectedTail(total, lang)
	if fitsStringCap(head+omitTail, maxRunes, maxBytes) {
		return expandHead("", omitTail), total
	}
	ar, ab := remAfter(omitTail)
	if (!hasRuneCap || ar >= bodyR) && (!hasByteCap || ab >= len(body)) {
		return prefix + body + omitTail, total
	}
	if h, ok := formatConfirmedHardHead(prefix, body, truncMarker, ar, ab, hasRuneCap, hasByteCap); ok && fitsStringCap(h+omitTail, maxRunes, maxBytes) {
		return h + omitTail, total
	}
	if (!hasRuneCap || ar >= truncR) && (!hasByteCap || ab >= len(truncMarker)) {
		capR, capB := 0, 0
		if hasRuneCap {
			capR = ar - truncR
		}
		if hasByteCap {
			capB = ab - len(truncMarker)
		}
		if (hasRuneCap && capR <= 0) || (hasByteCap && capB <= 0) {
			return prefix + truncMarker + omitTail, total
		}
		return prefix + truncateToCap(body, capR, capB) + truncMarker + omitTail, total
	}
	return truncateToCap(head+omitTail, maxRunes, maxBytes), total
}

func renderTrimmedProtectedClauses(clauses []protectedClause, lang string) string {
	if len(clauses) == 0 {
		return ""
	}
	var excls, excs, poles, others, notes []string
	for _, c := range clauses {
		switch c.kind {
		case clauseUserExclusion:
			excls = append(excls, c.text)
		case clauseCarrierException:
			excs = append(excs, c.text)
		case clauseCarrierPole:
			poles = append(poles, c.text)
		case clauseOtherApplies:
			others = append(others, c.text)
		case clauseSideNote:
			notes = append(notes, c.text)
		}
	}

	var sections []string
	if len(excls) > 0 || len(others) > 0 {
		applies := make([]string, 0, len(excls)+len(others))
		applies = append(applies, excls...)
		applies = append(applies, others...)
		if lang == "en" {
			sections = append(sections, "Applies: "+strings.Join(applies, ", "))
		} else {
			sections = append(sections, "适用："+strings.Join(applies, "，"))
		}
	}
	if len(poles) > 0 {
		if lang == "en" {
			sections = append(sections, "Poles: "+strings.Join(poles, "; "))
		} else {
			sections = append(sections, "两端："+strings.Join(poles, "；"))
		}
	}
	if len(excs) > 0 {
		if lang == "en" {
			sections = append(sections, "Except: "+strings.Join(excs, "; "))
		} else {
			sections = append(sections, "例外："+strings.Join(excs, "；"))
		}
	}
	if len(notes) > 0 {
		if lang == "en" {
			sections = append(sections, "Note: "+strings.Join(notes, "; "))
		} else {
			sections = append(sections, "并排："+strings.Join(notes, "；"))
		}
	}
	if len(sections) == 0 {
		return ""
	}
	if lang == "en" {
		return " (" + strings.Join(sections, "; ") + ")"
	}
	return "（" + strings.Join(sections, "；") + "）"
}

func formatOmittedProtectedTail(k int, lang string) string {
	if k <= 0 {
		return ""
	}
	if lang == "en" {
		return " (" + strconv.Itoa(k) + " more clauses omitted; see rulebook)"
	}
	return "（另有 " + strconv.Itoa(k) + " 条例外未列，完整内容见规则页）"
}

func fitsLineCap(runes, bytes, maxRunes, maxBytes int) bool {
	return (maxRunes <= 0 || runes <= maxRunes) && (maxBytes <= 0 || bytes <= maxBytes)
}

func fitsStringCap(s string, maxRunes, maxBytes int) bool {
	if maxBytes > 0 && len(s) > maxBytes {
		return false
	}
	if maxRunes > 0 && utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	return true
}

func subLineCap(maxRunes, maxBytes, usedRunes, usedBytes int) (remRunes, remBytes int, ok bool) {
	if maxRunes > 0 {
		remRunes = maxRunes - usedRunes
		if remRunes <= 0 {
			return 0, 0, false
		}
	}
	if maxBytes > 0 {
		remBytes = maxBytes - usedBytes
		if remBytes <= 0 {
			return 0, 0, false
		}
	}
	return remRunes, remBytes, true
}

func truncateToCap(s string, maxRunes, maxBytes int) string {
	out := s
	if maxBytes > 0 && len(out) > maxBytes {
		out = truncateUTF8Bytes(out, maxBytes)
	}
	if maxRunes > 0 {
		count := 0
		for i := range out {
			if count == maxRunes {
				return out[:i]
			}
			count++
		}
	}
	return out
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	last := 0
	for i := range s {
		if i > maxBytes {
			return s[:last]
		}
		last = i
	}
	return s[:last]
}

const (
	maxRenderedPositiveBranches    = 3
	maxRenderedPlacesOrActors      = 3
	protectedSitInlineMaxClauses   = 5
	protectedBenignSitMaxBytes     = 240
	protectedBenignSitCompactKeep  = 3
	protectedMustKeepSitMaxClauses = 6
	protectedSitTotalMaxBytes      = 360
	confirmedHardMinBodyRunes      = 40
	confirmedHardMinBodyBytes      = 120
)

var (
	restrictionCueTokens = map[string]bool{
		"not": true, "no": true, "nor": true, "unless": true,
		"except": true, "excepting": true, "outside": true,
		"only": true, "never": true, "forbid": true, "forbids": true,
		"forbidden": true, "forbidding": true, "prohibit": true, "prohibits": true,
		"prohibited": true, "prohibiting": true, "without": true,
		"cannot": true, "avoid": true, "refuse": true, "waive": true,
		"waives": true, "waived": true, "waiving": true, "override": true,
		"overrides": true, "overridden": true, "ban": true, "banned": true,
		"exclude": true, "excluding": true, "excluded": true,
	}
	prohibitiveBodyTokens = map[string]bool{
		"never": true, "forbid": true, "forbids": true, "forbidden": true,
		"forbidding": true, "prohibit": true, "prohibits": true,
		"prohibited": true, "prohibiting": true, "cannot": true,
		"avoid": true, "ban": true, "banned": true, "refuse": true,
	}
	restrictionCueZH = []string{
		"除非", "不在", "不适用", "不用于", "除了", "除外", "以外", "之外", "例外",
		"未经", "无需", "没有", "非",
		"仅限", "仅在", "只限", "只在", "禁止", "严禁",
		"不许", "不要", "不得", "不可", "不能",
		"切勿", "请勿", "勿在", "勿用", "勿将", "勿把", "别再", "千万别",
		"避免", "免除", "豁免",
	}
	prohibitiveBodyZH = []string{
		"禁止", "严禁", "不得", "不要", "不许", "不可",
		"不能", "切勿", "请勿", "勿在", "勿用", "勿将", "勿把",
		"别再", "千万别", "杜绝", "避免", "严防",
	}
)

func normalizeApostrophes(s string) string {
	if !strings.ContainsAny(s, "\u2018\u2019") {
		return s
	}
	s = strings.ReplaceAll(s, "\u2019", "'")
	return strings.ReplaceAll(s, "\u2018", "'")
}

func hasAnyASCIIWord(s string, dict map[string]bool, matchContractionNT bool) bool {
	s = normalizeApostrophes(s)
	start := -1
	for i := 0; i <= len(s); i++ {
		var b byte
		if i < len(s) {
			b = s[i]
		}
		isWord := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '\''
		if isWord {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			tok := strings.Trim(strings.ToLower(s[start:i]), "'")
			if dict[tok] || (matchContractionNT && len(tok) >= 4 && strings.HasSuffix(tok, "n't")) {
				return true
			}
			start = -1
		}
	}
	return false
}

// clauseHasRestrictionOrException reports whether free-text s contains a
// negation, exception, or restrictive scope cue that must never be dropped or
// rewritten during compaction.
func clauseHasRestrictionOrException(s string) bool {
	if s == "" {
		return false
	}
	if hasAnyASCIIWord(s, restrictionCueTokens, true) {
		return true
	}
	if strings.Contains(strings.ToLower(s), "other than") {
		return true
	}
	for _, kw := range restrictionCueZH {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// isProhibitiveRuleBody reports whether body expresses a prohibition whose
// place/actor scope lists define the ban boundary and must never be truncated.
func isProhibitiveRuleBody(body string) bool {
	if body == "" {
		return false
	}
	if hasAnyASCIIWord(body, prohibitiveBodyTokens, true) {
		return true
	}
	lower := strings.ToLower(body)
	if strings.Contains(lower, "do not ") || strings.Contains(lower, "must not ") || strings.Contains(lower, "should not ") {
		return true
	}
	for _, kw := range prohibitiveBodyZH {
		if strings.Contains(body, kw) {
			return true
		}
	}
	return false
}

// compactConditionalBranches formats multiple condition variants side-by-side while
// keeping every exclusion/exception/restrictive branch explicit. Protected or
// prohibitive lines are never compacted.
func compactConditionalBranches(hasUnconditional bool, conditional []conditionVariant, lang string, allowCompact bool) []string {
	if !allowCompact {
		branches := make([]string, 0, 1+len(conditional))
		if hasUnconditional {
			if lang == "en" {
				branches = append(branches, "general")
			} else {
				branches = append(branches, "通用")
			}
		}
		for _, v := range conditional {
			if c := renderVariantCompact(v, lang, false); c != "" {
				branches = append(branches, c)
			}
		}
		return branches
	}
	var mustKeep []string
	var positive []string
	for _, v := range conditional {
		c := renderVariantCompact(v, lang, true)
		if c == "" {
			continue
		}
		if len(v.excludedPlaces) > 0 || len(v.excludedActors) > 0 || v.exception != "" ||
			clauseHasRestrictionOrException(v.situation) {
			mustKeep = append(mustKeep, c)
		} else {
			positive = append(positive, c)
		}
	}
	posCap := maxRenderedPositiveBranches
	if hasUnconditional {
		posCap = 2
	}
	branches := make([]string, 0, 1+len(mustKeep)+min(len(positive), posCap)+1)
	if hasUnconditional {
		if lang == "en" {
			branches = append(branches, "general")
		} else {
			branches = append(branches, "通用")
		}
	}
	if len(positive) <= posCap {
		for _, v := range conditional {
			if c := renderVariantCompact(v, lang, true); c != "" {
				branches = append(branches, c)
			}
		}
		return branches
	}
	branches = append(branches, mustKeep...)
	sort.Slice(positive, func(i, j int) bool {
		ri, rj := utf8.RuneCountInString(positive[i]), utf8.RuneCountInString(positive[j])
		if ri != rj {
			return ri < rj
		}
		return positive[i] < positive[j]
	})
	keep := min(2, len(positive))
	branches = append(branches, positive[:keep]...)
	omitted := len(positive) - keep
	if omitted > 0 {
		if lang == "en" {
			branches = append(branches, "+"+strconv.Itoa(omitted)+" more conditions")
		} else {
			branches = append(branches, "另有 "+strconv.Itoa(omitted)+" 种适用情形")
		}
	}
	return branches
}

func formatCompactPositiveList(items []string, sep, zhSuffix, enSuffix, lang string) string {
	if len(items) <= maxRenderedPlacesOrActors {
		return strings.Join(items, sep)
	}
	cp := append([]string(nil), items...)
	sort.Slice(cp, func(i, j int) bool {
		ri, rj := utf8.RuneCountInString(cp[i]), utf8.RuneCountInString(cp[j])
		if ri != rj {
			return ri < rj
		}
		return cp[i] < cp[j]
	})
	head := strings.Join(cp[:maxRenderedPlacesOrActors], sep)
	if lang == "en" {
		return head + " (" + strconv.Itoa(len(cp)) + " " + enSuffix + ")"
	}
	return head + " 等 " + strconv.Itoa(len(cp)) + " " + zhSuffix
}

func renderAppliesParts(v conditionVariant, lang string, allowListCompact bool) []string {
	var parts []string
	if len(v.places) > 0 {
		if lang == "en" {
			list := strings.Join(v.places, ", ")
			if allowListCompact {
				list = formatCompactPositiveList(v.places, ", ", "处", "places total", lang)
			}
			parts = append(parts, "only in "+list)
		} else {
			list := strings.Join(v.places, "、")
			if allowListCompact {
				list = formatCompactPositiveList(v.places, "、", "处", "places total", lang)
			}
			parts = append(parts, "仅限"+list)
		}
	}
	if len(v.excludedPlaces) > 0 {
		if lang == "en" {
			s := "not in " + strings.Join(v.excludedPlaces, ", ")
			if len(v.reincluded) > 0 {
				s += " (re-included: " + strings.Join(v.reincluded, ", ") + ")"
			}
			parts = append(parts, s)
		} else {
			s := "不适用于" + strings.Join(v.excludedPlaces, "、")
			if len(v.reincluded) > 0 {
				s += "（其中" + strings.Join(v.reincluded, "、") + "仍适用）"
			}
			parts = append(parts, s)
		}
	}
	if len(v.actors) > 0 {
		if lang == "en" {
			list := strings.Join(v.actors, ", ")
			if allowListCompact {
				list = formatCompactPositiveList(v.actors, ", ", "类对象", "actors total", lang)
			}
			parts = append(parts, "for "+list)
		} else {
			list := strings.Join(v.actors, "、")
			if allowListCompact {
				list = formatCompactPositiveList(v.actors, "、", "类对象", "actors total", lang)
			}
			parts = append(parts, "仅限"+list)
		}
	}
	if len(v.excludedActors) > 0 {
		if lang == "en" {
			parts = append(parts, "not for "+strings.Join(v.excludedActors, ", "))
		} else {
			parts = append(parts, "不用于"+strings.Join(v.excludedActors, "、"))
		}
	}
	parts = append(parts, v.timeBounds...)
	parts = append(parts, v.roughTime...)
	if v.situation != "" {
		parts = append(parts, v.situation)
	}
	return parts
}

func renderPoles(ps []Pole, lang string) string {
	var parts []string
	for _, p := range ps {
		if lang == "en" {
			parts = append(parts, p.Context+" -> "+p.Choice)
		} else {
			parts = append(parts, p.Context+"时→"+p.Choice)
		}
	}
	if lang == "en" {
		return strings.Join(parts, "; ")
	}
	return strings.Join(parts, "；")
}

func formatExceptionText(exc, origin, lang string) string {
	if origin == "" {
		return exc
	}
	if lang == "en" {
		return exc + " [from " + origin + "]"
	}
	return exc + "〔此例外出自" + origin + "〕"
}

func variantKey(v conditionVariant) string {
	var b strings.Builder
	writeSlice := func(xs []string) {
		for _, x := range xs {
			b.WriteString(norm.Q(x))
			b.WriteByte(',')
		}
		b.WriteByte('\x1f')
	}
	writeSlice(v.places)
	writeSlice(v.excludedPlaces)
	writeSlice(v.reincluded)
	writeSlice(v.actors)
	writeSlice(v.excludedActors)
	writeSlice(v.timeBounds)
	writeSlice(v.roughTime)
	b.WriteString(norm.Q(v.situation))
	b.WriteByte('\x1f')
	b.WriteString(norm.Q(v.exception))
	return b.String()
}

// toLowerASCIIFast returns strings.ToLower(s) with zero allocations when s
// contains only already-lowercase ASCII, CJK Unified Ideographs (U+4E00..U+9FFF),
// and caseless CJK/fullwidth punctuation, or performs single-pass ASCII folding
// without unicode.ToLower table lookups when no non-ASCII cased rune appears.
func toLowerASCIIFast(s string) string {
	n := len(s)
	hasUpperASCII := false
	for i := 0; i < n; {
		b := s[i]
		if b < 0x80 {
			if b >= 'A' && b <= 'Z' {
				hasUpperASCII = true
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && sz == 1 {
			return strings.ToLower(s)
		}
		if (r >= 0x4E00 && r <= 0x9FFF) ||
			(r >= 0x3000 && r <= 0x303F) ||
			(r >= 0xFF00 && r <= 0xFF20) ||
			(r >= 0xFF3B && r <= 0xFF65) {
			i += sz
			continue
		}
		return strings.ToLower(s)
	}
	if !hasUpperASCII {
		return s
	}
	buf := make([]byte, n)
	for i := 0; i < n; i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		buf[i] = b
	}
	return string(buf)
}

type bodyExcMatcher struct {
	body           string
	bodyClean      bool
	qBody          string
	qBodyReady     bool
	lowerBody      string
	lowerBodyReady bool
}

func (m *bodyExcMatcher) contains(exc string) bool {
	qExc := norm.Q(exc)
	if qExc == "" {
		return false
	}
	if !m.qBodyReady {
		m.qBody = norm.Q(m.body)
		m.qBodyReady = true
	}
	if m.qBody == qExc {
		return true
	}
	// Only suppress when the exception text directly follows a cue word (or
	// directly precedes "除外") and ends on a clause boundary. If ambiguous,
	// keep the exception intact so no genuine exception is ever dropped.
	if !m.lowerBodyReady {
		if m.bodyClean {
			m.lowerBody = toLowerASCIIFast(m.body)
		} else {
			m.lowerBody = toLowerASCIIFast(cleanText(m.body))
		}
		m.lowerBodyReady = true
	}
	lowerExc := toLowerASCIIFast(cleanText(exc))
	if lowerExc == "" {
		return false
	}
	if excMatchesAfterCue(m.lowerBody, lowerExc) {
		return true
	}
	if !strings.HasSuffix(lowerExc, "除外") && excMatchesBeforeSuffix(m.lowerBody, lowerExc, "除外") {
		return true
	}
	return false
}

func bodyAlreadyContainsException(body, exc string) bool {
	m := bodyExcMatcher{body: body}
	return m.contains(exc)
}

func isClauseBoundary(r rune) bool {
	switch r {
	case ' ', '\t', '。', '.', '，', ',', '；', ';', '）', ')', ']', '】', '〕', '!', '！':
		return true
	}
	return false
}

func isCueJoiner(r rune) bool {
	switch r {
	case ' ', '\t', ':', '：', '(', '（':
		return true
	}
	return false
}

func excMatchesAfterCue(lowerBody, lowerExc string) bool {
	cues := []string{"例外", "除非", "except", "unless"}
	for _, cue := range cues {
		search := lowerBody
		for {
			idx := strings.Index(search, cue)
			if idx < 0 {
				break
			}
			rest := search[idx+len(cue):]
			for len(rest) > 0 {
				r, sz := utf8.DecodeRuneInString(rest)
				if !isCueJoiner(r) {
					break
				}
				rest = rest[sz:]
			}
			if strings.HasPrefix(rest, lowerExc) {
				after := rest[len(lowerExc):]
				if after == "" {
					return true
				}
				r, _ := utf8.DecodeRuneInString(after)
				if isClauseBoundary(r) {
					return true
				}
			}
			search = search[idx+len(cue):]
		}
	}
	return false
}

func excMatchesBeforeSuffix(lowerBody, lowerExc, suffix string) bool {
	target := lowerExc + suffix
	search := lowerBody
	for {
		idx := strings.Index(search, target)
		if idx < 0 {
			return false
		}
		startOK := idx == 0
		if !startOK {
			r, _ := utf8.DecodeLastRuneInString(search[:idx])
			startOK = isClauseBoundary(r) || r == '（' || r == '(' || r == '：' || r == ':'
		}
		after := search[idx+len(target):]
		endOK := after == ""
		if !endOK {
			r, _ := utf8.DecodeRuneInString(after)
			endOK = isClauseBoundary(r)
		}
		if startOK && endOK {
			return true
		}
		search = search[idx+len(target):]
	}
}

func formatPlace(p settle.Place, lang string) string {
	sys := strings.TrimSpace(p.System)
	sp := strings.TrimSpace(p.Space)
	pr := strings.TrimSpace(p.Project)
	tk := strings.TrimSpace(p.Task)
	if strings.ContainsRune(sp, '\x00') || strings.ContainsRune(pr, '\x00') || strings.ContainsRune(tk, '\x00') {
		return ""
	}
	var parts []string
	if sys != "" && !strings.EqualFold(sys, settle.SystemPersona) {
		parts = append(parts, sys)
	}
	if sp != "" {
		parts = append(parts, sp)
	}
	if pr != "" {
		parts = append(parts, pr)
	}
	if tk != "" {
		parts = append(parts, tk)
	}
	if len(parts) == 0 && sys != "" {
		if strings.EqualFold(sys, settle.SystemPersona) {
			if lang == "en" {
				return "current system"
			}
			return "当前系统"
		}
		return sys
	}
	return strings.Join(parts, " / ")
}

func formatActor(r settle.ActorRole, lang string) string {
	switch r {
	case settle.ActorMain:
		if lang == "en" {
			return "main"
		}
		return "主对话"
	case settle.ActorLeader:
		if lang == "en" {
			return "leader"
		}
		return "方向主管"
	case settle.ActorWorker:
		if lang == "en" {
			return "worker"
		}
		return "执行助手"
	case settle.ActorBackground:
		if lang == "en" {
			return "background"
		}
		return "后台任务"
	default:
		return strings.TrimSpace(string(r))
	}
}

func formatTimeApplicability(t settle.TimeApplicability, lang string) string {
	var start, endDate, todoID string
	if t.Vt != nil {
		start = strings.TrimSpace(t.Vt.F)
		endDate = strings.TrimSpace(t.Vt.T)
	}
	if t.TodoEnd != nil {
		if c := strings.TrimSpace(t.TodoEnd.ResolvedAt); c != "" {
			if endDate == "" || c < endDate {
				endDate = c
			}
		} else if id := strings.TrimSpace(t.TodoEnd.TodoID); id != "" {
			todoID = id
		}
	}
	return formatWindowText(start, endDate, todoID, lang)
}

func formatWireDeadlines(dls []settle.WireDeadline, lang string) []string {
	if len(dls) == 0 {
		return nil
	}
	var out []string
	for _, dl := range dls {
		pl := formatPlace(dl.Place, lang)
		if pl == "" {
			continue
		}
		var endDate, todoID string
		if dl.When.End != nil {
			endDate = strings.TrimSpace(dl.When.End.Date)
			if dl.When.End.Event == "todo_closed" {
				todoID = strings.TrimSpace(dl.When.End.Ref)
			}
		}
		wt := formatWindowText(strings.TrimSpace(dl.When.Start), endDate, todoID, lang)
		if wt == "" {
			continue
		}
		if lang == "en" {
			out = appendUniqueStr(out, pl+": "+wt)
		} else {
			out = appendUniqueStr(out, pl+"："+wt)
		}
	}
	return out
}

func formatWindowText(start, endDate, todoID, lang string) string {
	var parts []string
	switch {
	case start != "" && endDate != "":
		if lang == "en" {
			parts = append(parts, start+" to "+endDate)
		} else {
			parts = append(parts, start+"至"+endDate+"前")
		}
	case start != "":
		if lang == "en" {
			parts = append(parts, "from "+start)
		} else {
			parts = append(parts, start+"起")
		}
	case endDate != "":
		if lang == "en" {
			parts = append(parts, "until "+endDate)
		} else {
			parts = append(parts, "截至"+endDate+"前")
		}
	}
	if todoID != "" {
		if lang == "en" {
			parts = append(parts, "until to-do "+todoID+" closes")
		} else {
			parts = append(parts, "至待办"+todoID+"关闭")
		}
	}
	if lang == "en" {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts, "，")
}

func formatRoughHorizon(h, lang string) string {
	switch strings.TrimSpace(h) {
	case entry.HorizonDays:
		if lang == "en" {
			return "rough duration: days"
		}
		return "短期（数天）"
	case entry.HorizonWeeks:
		if lang == "en" {
			return "rough duration: weeks"
		}
		return "短期（数周）"
	case entry.HorizonMonths:
		if lang == "en" {
			return "rough duration: months"
		}
		return "阶段性（数月）"
	default:
		return ""
	}
}

func formatSeedExpiring(marker, lang string) string {
	switch strings.ToLower(strings.TrimSpace(marker)) {
	case "recent":
		if lang == "en" {
			return "seed timing: recent"
		}
		return "导入时效：近期"
	case "role":
		if lang == "en" {
			return "seed timing: role-bound"
		}
		return "导入时效：角色阶段相关"
	default:
		return ""
	}
}

func dedupSortCitations(cs []settle.Citation) []settle.Citation {
	if len(cs) == 0 {
		return nil
	}
	seen := make(map[string]settle.Citation, len(cs))
	keys := make([]string, 0, len(cs))
	for _, c := range cs {
		k := formatCitationPart(c)
		if k == "" {
			continue
		}
		if _, ok := seen[k]; !ok {
			seen[k] = c
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]settle.Citation, 0, len(keys))
	for _, k := range keys {
		out = append(out, seen[k])
	}
	return out
}

func renderCitationParts(cs []settle.Citation) []string {
	parts := make([]string, 0, len(cs))
	seen := map[string]bool{}
	for _, c := range cs {
		s := formatCitationPart(c)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		parts = append(parts, s)
	}
	sort.Strings(parts)
	return parts
}

func formatCitationPart(c settle.Citation) string {
	var fields []string
	sys := strings.TrimSpace(c.System)
	if sys == "" {
		sys = strings.TrimSpace(c.Place.System)
	}
	if sys != "" {
		fields = append(fields, strings.ToLower(sys))
	} else {
		fields = append(fields, settle.SystemUnknown)
	}
	if sp := strings.TrimSpace(c.Place.Space); sp != "" {
		fields = append(fields, sp)
	}
	if pr := strings.TrimSpace(c.Place.Project); pr != "" {
		fields = append(fields, pr)
	}
	ref := strings.TrimSpace(c.Ref)
	if tk := strings.TrimSpace(c.Place.Task); tk != "" && !strings.EqualFold(tk, ref) {
		fields = append(fields, tk)
	}
	if day := strings.TrimSpace(c.Day); day != "" {
		fields = append(fields, day)
	}
	if ref != "" {
		fields = append(fields, ref)
	}
	if len(fields) == 0 {
		return ""
	}
	return strings.Join(fields, " / ")
}

func formatCitationTail(parts []string, truncated bool, lang string) string {
	if len(parts) == 0 {
		return ""
	}
	if lang == "en" {
		body := strings.Join(parts, "; ")
		if truncated {
			body += "; ..."
		}
		return " [From " + body + "]"
	}
	body := strings.Join(parts, "；")
	if truncated {
		body += "等"
	}
	return "〔出自" + body + "〕"
}

// fitCitationTail keeps the largest prefix of complete citation parts that fits
// within budget UTF-8 runes, returning "" if even one complete citation does not fit.
func fitCitationTail(parts []string, budget int, lang string) string {
	if budget <= 0 {
		return ""
	}
	return fitCitationTailCaps(parts, budget, 0, lang)
}

// fitCitationTailCaps keeps the largest prefix of complete citation parts that
// fits within both maxRunes (when > 0) and maxBytes (when > 0).
func fitCitationTailCaps(parts []string, maxRunes, maxBytes int, lang string) string {
	if len(parts) == 0 || (maxRunes <= 0 && maxBytes <= 0) {
		return ""
	}
	for n := len(parts); n >= 1; n-- {
		cand := formatCitationTail(parts[:n], n < len(parts), lang)
		if fitsStringCap(cand, maxRunes, maxBytes) {
			return cand
		}
	}
	return ""
}

func normalizeLang(lang string) string {
	if strings.EqualFold(strings.TrimSpace(lang), "en") {
		return "en"
	}
	return "zh"
}

func cleanText(s string) string {
	n := len(s)
	if n == 0 {
		return ""
	}
	// Fast zero-allocation scan: most stored lines are already single-spaced
	// trimmed text without control whitespace or consecutive spaces.
	prevSpace := true // rejects leading space too
	clean := true
	for i := 0; i < n; {
		b := s[i]
		if b < 0x80 {
			if b == ' ' {
				if prevSpace {
					clean = false
					break
				}
				prevSpace = true
			} else if b <= 0x20 || b == 0x7f {
				// \t, \n, \v, \f, \r are <= 0x20; treat other control chars conservatively via fallback only if space.
				if b == '\t' || b == '\n' || b == '\v' || b == '\f' || b == '\r' {
					clean = false
					break
				}
				prevSpace = false
			} else {
				prevSpace = false
			}
			i++
			continue
		}
		// UTF-8 multibyte: Unicode whitespace only exists under lead bytes
		// 0xC2 (U+0085, U+00A0), 0xE1 (U+1680), 0xE2 (U+2000..U+202F, U+205F),
		// and 0xE3 (U+3000). Skip common CJK bytes (0xE4..0xE9) directly.
		if b == 0xC2 || b == 0xE1 || b == 0xE2 || b == 0xE3 {
			r, sz := utf8.DecodeRuneInString(s[i:])
			if unicode.IsSpace(r) {
				clean = false
				break
			}
			prevSpace = false
			i += sz
			continue
		}
		prevSpace = false
		i++
	}
	if clean && !prevSpace {
		return s
	}
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func cleanPoles(ps []Pole) []Pole {
	if len(ps) == 0 {
		return nil
	}
	var out []Pole
	seen := map[string]bool{}
	for _, p := range ps {
		ctx := cleanText(p.Context)
		ch := cleanText(p.Choice)
		if ctx == "" || ch == "" {
			continue
		}
		k := norm.Q(ctx) + "\x1f" + norm.Q(ch)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, Pole{Context: ctx, Choice: ch})
	}
	return out
}

func combineUniqueText(a, b, lang string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	case norm.Q(a) == norm.Q(b):
		return a
	case norm.Contains(a, b):
		return a
	case norm.Contains(b, a):
		return b
	}
	if lang == "en" {
		return a + "; " + b
	}
	return a + "；" + b
}

func appendUniqueStr(xs []string, s string) []string {
	k := norm.Q(s)
	if k == "" {
		return xs
	}
	for _, x := range xs {
		if norm.Q(x) == k {
			return xs
		}
	}
	return append(xs, s)
}

func placeIsEmpty(p settle.Place) bool {
	return strings.TrimSpace(p.System) == "" &&
		strings.TrimSpace(p.Space) == "" &&
		strings.TrimSpace(p.Project) == "" &&
		strings.TrimSpace(p.Task) == ""
}

func prefixPriority(p string) int {
	t := strings.TrimSpace(p)
	switch {
	case strings.HasPrefix(t, "[硬]"):
		return 5
	case strings.HasPrefix(t, "[防误判]"), strings.HasPrefix(t, "[界]"):
		return 4
	case strings.HasPrefix(t, "[原则]"), strings.HasPrefix(t, "[原]"):
		return 3
	case strings.HasPrefix(t, "[契约]"), strings.HasPrefix(t, "[契]"):
		return 2
	case strings.HasPrefix(t, "[画像]"), strings.HasPrefix(t, "[画]"):
		return 1
	case t != "":
		return 0
	default:
		return -1
	}
}

func preferredPrefix(a, b string) string {
	if prefixPriority(b) > prefixPriority(a) {
		return b
	}
	if a != "" {
		return a
	}
	return b
}

func firstNonEmptyID(items []Item) string {
	for _, it := range items {
		if id := strings.TrimSpace(it.ID); id != "" {
			return id
		}
	}
	return ""
}

func firstActiveID(active []evaluatedItem, fallback string) string {
	for _, ev := range active {
		if id := strings.TrimSpace(ev.item.ID); id != "" {
			return id
		}
	}
	return fallback
}

func nonEmptyIDs(items []Item) []string {
	var out []string
	seen := map[string]bool{}
	for _, it := range items {
		id := strings.TrimSpace(it.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func dropAuditIDs(r LineResult) []string {
	if len(r.MergedIDs) > 0 {
		return r.MergedIDs
	}
	if r.ID != "" {
		return []string{r.ID}
	}
	return nil
}

func collectFallbacks(evals []evaluatedItem) []string {
	var out []string
	seen := map[string]bool{}
	for _, ev := range evals {
		if ev.fallback == "" || seen[ev.fallback] {
			continue
		}
		seen[ev.fallback] = true
		out = append(out, ev.fallback)
	}
	sort.Strings(out)
	return out
}

func collectInexact(evals []evaluatedItem) []string {
	var out []string
	seen := map[string]bool{}
	for _, ev := range evals {
		for _, r := range ev.inexact {
			if r == "" || seen[r] {
				continue
			}
			seen[r] = true
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

func collectViolations(evals []evaluatedItem) []string {
	var out []string
	seen := map[string]bool{}
	for _, ev := range evals {
		for _, v := range ev.violations {
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func collectNoSendReasons(evals []evaluatedItem) []string {
	var out []string
	seen := map[string]bool{}
	for _, ev := range evals {
		if ev.noSendReason == "" || seen[ev.noSendReason] {
			continue
		}
		seen[ev.noSendReason] = true
		out = append(out, ev.noSendReason)
	}
	sort.Strings(out)
	return out
}
