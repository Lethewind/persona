package memsrc

import (
	"context"
	"fmt"
	"hash/fnv"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// HubSupportsWireApplicability reports whether the Hub advertised the
// memory_applicability capability during initialize.
func HubSupportsWireApplicability(caps []string) bool {
	return slices.Contains(caps, wire.HubCapabilityMemoryApplicability)
}

// HubSupportsWireReincluded reports whether the Hub advertised the
// memory_applicability_reincluded capability during initialize.
func HubSupportsWireReincluded(caps []string) bool {
	return slices.Contains(caps, wire.HubCapabilityMemoryApplicabilityReincluded)
}

// HubSupportsAssistantSessionPlaces reports whether the Hub advertised the
// assistant_session_places capability during initialize.
func HubSupportsAssistantSessionPlaces(caps []string) bool {
	return slices.Contains(caps, wire.HubCapabilityAssistantSessionPlaces)
}

// Wire applicability audit thresholds and Hub memory.entries validation bounds:
//   - where.mode / who.mode / when.mode: closed enum {limited, any, unstated}
//   - where.places / where.excluded / where.reincluded: each len <= 32
//   - place.kind: closed enum {system, space, project, task}
//   - place.id: opaque string; valid UTF-8, 1..128 runes, at least one
//     non-whitespace character, and no Unicode control characters (Cc)
//   - place.name: utf8.RuneCountInString <= 128
//   - who.executors: len <= 4, each in closed enum {main, leader, worker, background}
//   - when.start / when.end.date: empty or real calendar date matching YYYY, YYYY-MM, or YYYY-MM-DD
//   - when.end (when non-nil): at least one of date or event set; event empty or "todo_closed";
//     ref and label each utf8.RuneCountInString <= 128.
const (
	// WireClaimsGroupSoftLimit is the per-entry group count above which the
	// wire applicability audit records an over-limit warning count.
	WireClaimsGroupSoftLimit = 16

	wirePlacesMax    = 32
	wireExecutorsMax = 4
	wirePlaceIDMax   = 128
	wirePlaceNameMax = 128
	wireWhenRefMax   = 128
	wireWhenLabelMax = 128
)

// Wire omission and degradation reason codes recorded on WireApplicabilityAudit.
// Fold-originated NoSend entries record settle's WireApplicability.NoSendReason
// verbatim (no_groups, excluded_everywhere, user_exclusions_over_32) without
// remapping; the WireNoSend* constants below are reserved for wire-boundary
// omissions and never collide with settle's FoldNoSend* or FoldViolation* keys.
const (
	// WireNoSendFold is the defensive fallback when settle.FoldForWire sets
	// NoSend without populating NoSendReason.
	WireNoSendFold = "fold_no_send"
	// WireNoSendExcludedWhereBounds marks an entry omitted whole because its where
	// block failed Hub bounds or system-mapping validation while carrying active
	// exclusions; degrading where to unstated would silently drop those exclusions.
	WireNoSendExcludedWhereBounds = "excluded_where_bounds"
	// WireNoSendExclusionNotExpressible marks an entry omitted whole because
	// folding dropped a place exclusion that the Hub could not express (for
	// example, an exclusion with a reopened descendant when the Hub lacks the
	// memory_applicability_reincluded capability).
	WireNoSendExclusionNotExpressible = settle.FoldInexactExclusionDrop
	// WireNoSendActorExclusionNotExpressible marks an entry omitted whole because
	// folding dropped a user-grade actor exclusion that the Hub wire contract
	// cannot express.
	WireNoSendActorExclusionNotExpressible = settle.FoldInexactActorExclusion
	// WireNoSendEndDateUnderflow marks an entry omitted whole because subtracting
	// one calendar day from its exclusive end date underflows before 0001-01-01.
	WireNoSendEndDateUnderflow = "end_date_underflow"
	// WireNoSendEndDateInvalid marks an entry omitted whole because its exclusive
	// end date is not a valid calendar date and cannot be converted safely without
	// widening the entry's time window.
	WireNoSendEndDateInvalid = "end_date_invalid"
	// WireNoSendDeadlinesClauseOverflow marks an entry omitted whole because its
	// per-place differing-deadlines condition clause cannot fit within MaxText
	// even after shortening body text; condition clauses are never truncated and
	// user-grade differing deadlines are never emitted bare under the widest window.
	WireNoSendDeadlinesClauseOverflow = "deadlines_clause_over_max_text"

	WireDegradeInvalidTaskPlaceID    = "invalid_task_place_id"
	WireDegradeInvalidProjectPlaceID = "invalid_project_place_id"
	WireDegradeInvalidOtherPlaceID   = "invalid_other_place_id"
	WireDegradePlacesOver32          = "places_over_32"
	WireDegradeReincludedOver32      = "reincluded_over_32"
	WireDegradeWhereOtherBounds      = "where_other_bounds"
	WireDegradeWhoBounds             = "who_bounds"
	WireDegradeWhenBounds            = "when_bounds"
	WireDegradeSystemMapping         = "system_mapping_mismatch"
)

var wireWhenDateRe = regexp.MustCompile(`^[0-9]{4}(-[0-9]{2})?(-[0-9]{2})?$`)

// WireReadingBase carries read-only deployment context shared across a page
// (never per-entry corrections, which must come from the per-entry reader).
type WireReadingBase struct {
	KnownProjects []string
	// KnownProjectSet is an optional lookup set bound to KnownProjects via
	// settle.BindKnownProjectSet. Callers must NOT mutate elements of
	// KnownProjects in place after binding; assign a new slice instead.
	KnownProjectSet settle.BoundStringSet
	MainSpaceNames  []string
	// MainSpaceNameSet is an optional lookup set bound to MainSpaceNames via
	// settle.BindMainSpaceNameSet. Callers must NOT mutate elements of
	// MainSpaceNames in place after binding; assign a new slice instead.
	MainSpaceNameSet settle.BoundStringSet
	TodoClosed       map[string]string
}

func (b WireReadingBase) claimsContext(id string) settle.ClaimsContext {
	return settle.ClaimsContext{
		ID:               id,
		KnownProjects:    b.KnownProjects,
		KnownProjectSet:  b.KnownProjectSet,
		MainSpaceNames:   b.MainSpaceNames,
		MainSpaceNameSet: b.MainSpaceNameSet,
		TodoClosed:       b.TodoClosed,
	}
}

// WireEntriesReader loads one wire item's applicability reading together with
// its per-entry correction log and reports whether per-entry corrections were
// actually supplied. When nil, callers default to exitline.ReadingFromEntriesResolved.
type WireEntriesReader func(src *exitline.ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext) exitline.ResolvedReading

// WireApplicabilityAudit holds snapshot-scoped, deduplicated counters produced
// while folding a pool snapshot into wire applicability blocks for Hub delivery.
// Only counts, reason codes, and omitted entry IDs (never entry text) are recorded.
type WireApplicabilityAudit struct {
	Evaluated               int            `json:"evaluated"`
	Attached                int            `json:"attached"`
	NoSend                  int            `json:"no_send"`
	NoSendIDs               []string       `json:"no_send_ids,omitempty"`
	NoSendReasons           map[string]int `json:"no_send_reasons,omitempty"`
	UserExclusionsOver32    int            `json:"user_exclusions_over_32,omitempty"`
	UserExclusionsOver32IDs []string       `json:"user_exclusions_over_32_ids,omitempty"`
	NoBacking               int            `json:"no_backing,omitempty"`
	InactiveNoCorrections   bool           `json:"inactive_no_corrections,omitempty"`
	SkippedNoCorrections    int            `json:"skipped_no_corrections,omitempty"`
	DegradedEntries         int            `json:"degraded_entries,omitempty"`
	GroupsOver16            int            `json:"groups_over_16,omitempty"`
	SystemMappingMismatch   int            `json:"system_mapping_mismatch,omitempty"`
	DegradedReasons         map[string]int `json:"degraded_reasons,omitempty"`
	UnreadableClaims        map[string]int `json:"unreadable_claims,omitempty"`
	Inexact                 map[string]int `json:"inexact,omitempty"`
	Violations              map[string]int `json:"violations,omitempty"`
	AlignedExact            int            `json:"aligned_exact,omitempty"`
	AlignedCoarsened        int            `json:"aligned_coarsened,omitempty"`
	AlignedCoarsenedReasons map[string]int `json:"aligned_coarsened_reasons,omitempty"`
	AlignedDegraded         int            `json:"aligned_degraded,omitempty"`
	AlignedNoSend           int            `json:"aligned_no_send,omitempty"`
	AlignedNoSendIDs        []string       `json:"aligned_no_send_ids,omitempty"`
	AlignedUnalignedAgents  int            `json:"aligned_unaligned_agent_sessions,omitempty"`
}

func (a *WireApplicabilityAudit) recordNoSend(entryID, reason string) {
	if reason == "" {
		a.recordNoSendReasons(entryID)
		return
	}
	a.recordNoSendReasons(entryID, reason)
}

func insertSortedUniqueString(dst []string, id string) []string {
	if id == "" {
		return dst
	}
	idx, found := slices.BinarySearch(dst, id)
	if found {
		return dst
	}
	return slices.Insert(dst, idx, id)
}

func (a *WireApplicabilityAudit) recordNoSendReasons(entryID string, reasons ...string) {
	if a == nil {
		return
	}
	a.NoSend++
	id := strings.TrimSpace(entryID)
	if id != "" {
		a.NoSendIDs = insertSortedUniqueString(a.NoSendIDs, id)
	}
	seen := make(map[string]bool, len(reasons))
	for _, reason := range reasons {
		if reason == "" || seen[reason] {
			continue
		}
		seen[reason] = true
		if a.NoSendReasons == nil {
			a.NoSendReasons = make(map[string]int)
		}
		a.NoSendReasons[reason]++
	}
}

func (a *WireApplicabilityAudit) recordUserExclusionsOver32(entryID string) {
	if a == nil {
		return
	}
	a.UserExclusionsOver32++
	id := strings.TrimSpace(entryID)
	if id != "" {
		a.UserExclusionsOver32IDs = insertSortedUniqueString(a.UserExclusionsOver32IDs, id)
	}
}

func (a *WireApplicabilityAudit) recordAlignedNoSend(entryID string) {
	if a == nil {
		return
	}
	a.AlignedNoSend++
	id := strings.TrimSpace(entryID)
	if id != "" {
		a.AlignedNoSendIDs = insertSortedUniqueString(a.AlignedNoSendIDs, id)
	}
}

func (a *WireApplicabilityAudit) addAlignedCoarsenedReason(reason string) {
	if a == nil || reason == "" {
		return
	}
	if a.AlignedCoarsenedReasons == nil {
		a.AlignedCoarsenedReasons = make(map[string]int)
	}
	a.AlignedCoarsenedReasons[reason]++
}

func (a *WireApplicabilityAudit) addDegraded(reason string) {
	if a == nil || reason == "" {
		return
	}
	if a.DegradedReasons == nil {
		a.DegradedReasons = make(map[string]int)
	}
	a.DegradedReasons[reason]++
}

func (a *WireApplicabilityAudit) addUnreadable(reason string) {
	if a == nil || reason == "" || reason == entry.ClaimsUnreadableAbsent {
		return
	}
	if a.UnreadableClaims == nil {
		a.UnreadableClaims = make(map[string]int)
	}
	a.UnreadableClaims[reason]++
}

func (a *WireApplicabilityAudit) addInexact(reason string) {
	if a == nil || reason == "" {
		return
	}
	if a.Inexact == nil {
		a.Inexact = make(map[string]int)
	}
	a.Inexact[reason]++
}

func (a *WireApplicabilityAudit) addViolation(reason string) {
	if a == nil || reason == "" {
		return
	}
	if a.Violations == nil {
		a.Violations = make(map[string]int)
	}
	a.Violations[reason]++
}

// DegradedRatio returns DegradedEntries / Evaluated (0 when Evaluated is 0)
// so exit audits can read the degraded-entry share directly.
func (a *WireApplicabilityAudit) DegradedRatio() float64 {
	if a == nil || a.Evaluated <= 0 {
		return 0
	}
	return float64(a.DegradedEntries) / float64(a.Evaluated)
}

// TotalInexact returns the sum of all recorded fold inexactness counts.
func (a *WireApplicabilityAudit) TotalInexact() int {
	if a == nil {
		return 0
	}
	total := 0
	for _, n := range a.Inexact {
		total += n
	}
	return total
}

// TotalViolations returns the sum of all recorded fold violation counts.
func (a *WireApplicabilityAudit) TotalViolations() int {
	if a == nil {
		return 0
	}
	total := 0
	for _, n := range a.Violations {
		total += n
	}
	return total
}

// TotalUnreadable returns the sum of all recorded unreadable persisted-claims
// counts (version mismatch, seen digest mismatch, rejected key, corrupt groups).
func (a *WireApplicabilityAudit) TotalUnreadable() int {
	if a == nil {
		return 0
	}
	total := 0
	for _, n := range a.UnreadableClaims {
		total += n
	}
	return total
}

// FormatStatusSummary renders a compact, deterministic status summary containing
// only counts, reason codes, and omitted entry IDs (never entry text).
func (a *WireApplicabilityAudit) FormatStatusSummary() string {
	if a == nil {
		return "no snapshot evaluated yet"
	}
	if a.InactiveNoCorrections && a.Evaluated == 0 {
		return fmt.Sprintf("inactive on wire (reader lacks per-entry corrections; skipped=%d, no_backing=%d)",
			a.SkippedNoCorrections, a.NoBacking)
	}
	parts := []string{
		fmt.Sprintf("evaluated=%d", a.Evaluated),
		fmt.Sprintf("attached=%d", a.Attached),
		fmt.Sprintf("no_send=%d", a.NoSend),
		fmt.Sprintf("degraded=%d", a.DegradedEntries),
	}
	if a.NoBacking > 0 {
		parts = append(parts, fmt.Sprintf("no_backing=%d", a.NoBacking))
	}
	if a.SkippedNoCorrections > 0 {
		parts = append(parts, fmt.Sprintf("skipped_no_corrections=%d", a.SkippedNoCorrections))
	}
	if a.UserExclusionsOver32 > 0 {
		parts = append(parts, fmt.Sprintf("user_exclusions_over_32=%d", a.UserExclusionsOver32))
	}
	if a.GroupsOver16 > 0 {
		parts = append(parts, fmt.Sprintf("groups_over_16=%d", a.GroupsOver16))
	}
	if a.SystemMappingMismatch > 0 {
		parts = append(parts, fmt.Sprintf("system_mapping_mismatch=%d", a.SystemMappingMismatch))
	}
	if a.AlignedExact > 0 || a.AlignedCoarsened > 0 || a.AlignedDegraded > 0 || a.AlignedNoSend > 0 {
		parts = append(parts, fmt.Sprintf("aligned={exact:%d,coarsened:%d,degraded:%d,no_send:%d}",
			a.AlignedExact, a.AlignedCoarsened, a.AlignedDegraded, a.AlignedNoSend))
	}
	if s := formatAuditCountMap(a.AlignedCoarsenedReasons); s != "" {
		parts = append(parts, "aligned_coarsened_reasons="+s)
	}
	if a.AlignedUnalignedAgents > 0 {
		parts = append(parts, fmt.Sprintf("aligned_unaligned_agent_sessions=%d", a.AlignedUnalignedAgents))
	}
	if s := formatAuditCountMap(a.NoSendReasons); s != "" {
		parts = append(parts, "no_send_reasons="+s)
	}
	if s := formatAuditCountMap(a.DegradedReasons); s != "" {
		parts = append(parts, "degraded_reasons="+s)
	}
	if s := formatAuditCountMap(a.Violations); s != "" {
		parts = append(parts, "violations="+s)
	}
	if len(a.NoSendIDs) > 0 {
		parts = append(parts, "no_send_ids=["+strings.Join(a.NoSendIDs, ",")+"]")
	}
	if len(a.AlignedNoSendIDs) > 0 {
		parts = append(parts, "aligned_no_send_ids=["+strings.Join(a.AlignedNoSendIDs, ",")+"]")
	}
	if len(a.UserExclusionsOver32IDs) > 0 {
		parts = append(parts, "user_exclusions_over_32_ids=["+strings.Join(a.UserExclusionsOver32IDs, ",")+"]")
	}
	return strings.Join(parts, ", ")
}

func formatAuditCountMap(m map[string]int) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k, v := range m {
		if v > 0 {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	items := make([]string, 0, len(keys))
	for _, k := range keys {
		items = append(items, k+":"+strconv.Itoa(m[k]))
	}
	return "{" + strings.Join(items, ",") + "}"
}

// Clone returns a deep copy of the audit counters.
func (a *WireApplicabilityAudit) Clone() WireApplicabilityAudit {
	if a == nil {
		return WireApplicabilityAudit{}
	}
	out := *a
	if len(a.NoSendIDs) > 0 {
		out.NoSendIDs = slices.Clone(a.NoSendIDs)
		if len(out.NoSendIDs) > 1 {
			slices.Sort(out.NoSendIDs)
		}
	}
	if len(a.NoSendReasons) > 0 {
		out.NoSendReasons = make(map[string]int, len(a.NoSendReasons))
		for k, v := range a.NoSendReasons {
			out.NoSendReasons[k] = v
		}
	}
	if len(a.UserExclusionsOver32IDs) > 0 {
		out.UserExclusionsOver32IDs = slices.Clone(a.UserExclusionsOver32IDs)
		if len(out.UserExclusionsOver32IDs) > 1 {
			slices.Sort(out.UserExclusionsOver32IDs)
		}
	}
	if len(a.DegradedReasons) > 0 {
		out.DegradedReasons = make(map[string]int, len(a.DegradedReasons))
		for k, v := range a.DegradedReasons {
			out.DegradedReasons[k] = v
		}
	}
	if len(a.UnreadableClaims) > 0 {
		out.UnreadableClaims = make(map[string]int, len(a.UnreadableClaims))
		for k, v := range a.UnreadableClaims {
			out.UnreadableClaims[k] = v
		}
	}
	if len(a.Inexact) > 0 {
		out.Inexact = make(map[string]int, len(a.Inexact))
		for k, v := range a.Inexact {
			out.Inexact[k] = v
		}
	}
	if len(a.Violations) > 0 {
		out.Violations = make(map[string]int, len(a.Violations))
		for k, v := range a.Violations {
			out.Violations[k] = v
		}
	}
	if len(a.AlignedCoarsenedReasons) > 0 {
		out.AlignedCoarsenedReasons = make(map[string]int, len(a.AlignedCoarsenedReasons))
		for k, v := range a.AlignedCoarsenedReasons {
			out.AlignedCoarsenedReasons[k] = v
		}
	}
	if len(a.AlignedNoSendIDs) > 0 {
		out.AlignedNoSendIDs = slices.Clone(a.AlignedNoSendIDs)
		if len(out.AlignedNoSendIDs) > 1 {
			slices.Sort(out.AlignedNoSendIDs)
		}
	}
	return out
}

// Merge adds all counters and omitted entry IDs from other into a, keeping all
// ID slices deterministically sorted independent of slot visit order.
func (a *WireApplicabilityAudit) Merge(other *WireApplicabilityAudit) {
	if a == nil || other == nil {
		return
	}
	a.Evaluated += other.Evaluated
	a.Attached += other.Attached
	a.NoSend += other.NoSend
	if len(other.NoSendIDs) > 0 {
		for _, id := range other.NoSendIDs {
			if id != "" && !slices.Contains(a.NoSendIDs, id) {
				a.NoSendIDs = append(a.NoSendIDs, id)
			}
		}
		if len(a.NoSendIDs) > 1 {
			slices.Sort(a.NoSendIDs)
		}
	}
	for k, v := range other.NoSendReasons {
		if a.NoSendReasons == nil {
			a.NoSendReasons = make(map[string]int)
		}
		a.NoSendReasons[k] += v
	}
	a.UserExclusionsOver32 += other.UserExclusionsOver32
	if len(other.UserExclusionsOver32IDs) > 0 {
		for _, id := range other.UserExclusionsOver32IDs {
			if id != "" && !slices.Contains(a.UserExclusionsOver32IDs, id) {
				a.UserExclusionsOver32IDs = append(a.UserExclusionsOver32IDs, id)
			}
		}
		if len(a.UserExclusionsOver32IDs) > 1 {
			slices.Sort(a.UserExclusionsOver32IDs)
		}
	}
	a.NoBacking += other.NoBacking
	if other.InactiveNoCorrections {
		a.InactiveNoCorrections = true
	}
	a.SkippedNoCorrections += other.SkippedNoCorrections
	a.DegradedEntries += other.DegradedEntries
	a.GroupsOver16 += other.GroupsOver16
	a.SystemMappingMismatch += other.SystemMappingMismatch
	for k, v := range other.DegradedReasons {
		if a.DegradedReasons == nil {
			a.DegradedReasons = make(map[string]int)
		}
		a.DegradedReasons[k] += v
	}
	for k, v := range other.UnreadableClaims {
		if a.UnreadableClaims == nil {
			a.UnreadableClaims = make(map[string]int)
		}
		a.UnreadableClaims[k] += v
	}
	for k, v := range other.Inexact {
		if a.Inexact == nil {
			a.Inexact = make(map[string]int)
		}
		a.Inexact[k] += v
	}
	for k, v := range other.Violations {
		if a.Violations == nil {
			a.Violations = make(map[string]int)
		}
		a.Violations[k] += v
	}
	a.AlignedExact += other.AlignedExact
	a.AlignedCoarsened += other.AlignedCoarsened
	for k, v := range other.AlignedCoarsenedReasons {
		if a.AlignedCoarsenedReasons == nil {
			a.AlignedCoarsenedReasons = make(map[string]int)
		}
		a.AlignedCoarsenedReasons[k] += v
	}
	a.AlignedDegraded += other.AlignedDegraded
	a.AlignedNoSend += other.AlignedNoSend
	a.AlignedUnalignedAgents += other.AlignedUnalignedAgents
	if len(other.AlignedNoSendIDs) > 0 {
		for _, id := range other.AlignedNoSendIDs {
			if id != "" && !slices.Contains(a.AlignedNoSendIDs, id) {
				a.AlignedNoSendIDs = append(a.AlignedNoSendIDs, id)
			}
		}
		if len(a.AlignedNoSendIDs) > 1 {
			slices.Sort(a.AlignedNoSendIDs)
		}
	}
}

// WireFoldOptions configures how entries are folded into the Hub's optional
// where/who/when blocks via settle.FoldForWire.
type WireFoldOptions struct {
	// State optionally supplies the store.State for lazy-evidence lookups when
	// aligning wire place coordinates from backing entry evidence.
	State *store.State
	// Now is the evaluation day (YYYY-MM-DD) passed to settle.FoldForWire.
	Now string
	// HubReincluded mirrors settle.FoldForWire's hubReincluded parameter.
	// Driven by wire.HubCapabilityMemoryApplicabilityReincluded; false by default.
	HubReincluded bool
	// ExpectedHubSystemID, when non-empty, is compared against settle.HubSystemPersona.
	// A mismatch is counted under SystemMappingMismatch; entries carrying exclusions
	// are omitted whole (NoSend), while entries without exclusions degrade where to
	// bare unstated.
	ExpectedHubSystemID string
	// Base supplies read-only shared deployment context (KnownProjects, MainSpaceNames,
	// TodoClosed); never carries page-wide corrections.
	Base WireReadingBase
	// Source optionally passes the shared exitline.ClaimsSource to
	// exitline.ReadingFromEntriesResolved (or opts.Reader).
	Source *exitline.ClaimsSource
	// Reader loads each item's applicability reading and per-entry corrections.
	// Nil defaults to exitline.ReadingFromEntriesResolved (PerEntryCorrections=false
	// until per-entry correction wiring lands).
	Reader WireEntriesReader
	// ReaderKey optionally identifies a deterministic non-nil Reader in the
	// poolRoomView cache key so multi-page snapshot reads reuse one pool build.
	ReaderKey string
	// PlaceIndex optionally supplies the immutable deterministic coordinate
	// alignment index for AlignWireWhereForHub (zero RPCs on hot path).
	PlaceIndex *WirePlaceIndex
	// UnifiedLine reports whether the caller already formats per-group deadlines
	// through exitline (so the non-unified deadlines clause append does not run).
	UnifiedLine bool

	// skipFoldCache bypasses ClaimsReadCache.FoldForWireWithHit (and its SHA-256
	// reading hash + cache clone) for unique per-slot lazy resolutions whose
	// folded output is cached directly on the slot, while keeping container
	// ReadingFromEntriesResolved caching intact on Source.ReadCache.
	skipFoldCache bool
}

// WireFoldResult is the output of folding one entry or reading for wire delivery.
type WireFoldResult struct {
	Where         *settle.WireWhere
	Who           *settle.WireWho
	When          *settle.WireWhen
	NoSend        bool
	Degraded      bool
	UserDeadlines bool
	Raw           settle.WireApplicability
}

// CheckWireSystemMapping reports whether expectedHubSystemID matches the
// extension's folded Hub system identifier (settle.HubSystemPersona). An empty
// expectedHubSystemID means no external check was requested and returns true.
func CheckWireSystemMapping(expectedHubSystemID string) bool {
	want := strings.TrimSpace(expectedHubSystemID)
	if want == "" {
		return true
	}
	return strings.EqualFold(want, settle.HubSystemPersona)
}

// wireApplicabilityCacheKey returns "" when wire applicability is disabled so
// off-mode pool cache keys stay identical to the legacy path.
func wireApplicabilityCacheKey(enabled, hubReincluded, unifiedLine bool, expectedSystemID string, base WireReadingBase, readerKey string, placeIndexVersion string) string {
	if !enabled {
		return ""
	}
	h := fnv.New64a()
	writeStr := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	if hubReincluded {
		writeStr("r")
	} else {
		writeStr("0")
	}
	if unifiedLine {
		writeStr("u1")
	} else {
		writeStr("u0")
	}
	writeStr(strings.ToLower(strings.TrimSpace(expectedSystemID)))
	writeStr(readerKey)
	writeStr(placeIndexVersion)
	for _, p := range base.KnownProjects {
		writeStr("kp:" + p)
	}
	for _, s := range base.MainSpaceNames {
		writeStr("ms:" + s)
	}
	if len(base.TodoClosed) > 0 {
		ks := make([]string, 0, len(base.TodoClosed))
		for k := range base.TodoClosed {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			writeStr("tc:" + k + "=" + base.TodoClosed[k])
		}
	}
	return "wa:" + strconv.FormatUint(h.Sum64(), 16)
}

// WireEndDateInclusive converts the extension's half-open exclusive valid-time
// end date (YYYY, YYYY-MM, or YYYY-MM-DD) into the Hub's inclusive calendar end
// date (YYYY-MM-DD) by subtracting one calendar day from the first excluded day:
//   - YYYY-MM-DD: previous calendar day (handles month starts, leap years, and year starts)
//   - YYYY-MM: day before YYYY-MM-01 (matches settle.Valid exclusive month semantics)
//   - YYYY: day before YYYY-01-01 (matches settle.Valid exclusive year semantics)
//
// Empty input returns ("", false, true). Malformed or non-calendar dates return
// ("", false, false) so the boundary validator handles and counts them. Dates at
// or before 0001-01-01 cannot subtract one day within positive 4-digit calendar
// years and return ("", true, true) so the caller omits the entry rather than
// widening its window.
func WireEndDateInclusive(raw string) (inclusive string, underflow bool, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false, true
	}
	if !wireWhenDateRe.MatchString(s) {
		return "", false, false
	}
	var layout string
	switch len(s) {
	case 10:
		layout = "2006-01-02"
	case 7:
		layout = "2006-01"
	case 4:
		layout = "2006"
	default:
		return "", false, false
	}
	parsed, err := time.Parse(layout, s)
	if err != nil {
		return "", false, false
	}
	prev := parsed.AddDate(0, 0, -1)
	if prev.Year() < 1 {
		return "", true, true
	}
	return prev.Format("2006-01-02"), false, true
}

func foldReadingForWire(entryID string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, backing []*entry.Entry, opts WireFoldOptions, audit *WireApplicabilityAudit, recordReadingFallback bool) WireFoldResult {
	id := strings.TrimSpace(entryID)
	if id == "" {
		id = strings.TrimSpace(r.ID)
	}
	if audit != nil {
		audit.Evaluated++
		if recordReadingFallback && r.Fallback != "" && r.Fallback != entry.ClaimsUnreadableAbsent {
			audit.addUnreadable(r.Fallback)
		}
	}
	var w settle.WireApplicability
	if opts.skipFoldCache {
		recordFoldForWire(1)
		w = settle.FoldForWire(r, corrections, opts.Now, opts.HubReincluded)
	} else {
		w = memsrcFoldForWire(opts.Source, id, r, corrections, opts.Now, opts.HubReincluded)
	}
	exclDropUserGrade := false
	if !w.NoSend && len(w.Violations) == 0 && slices.Contains(w.Inexact, settle.FoldInexactExclusionDrop) {
		exclDropUserGrade = droppedPlaceExclusionIsUserGrade(r, corrections, opts, w)
	}
	return finalizeFoldedWireWithContext(id, r, corrections, w, backing, exclDropUserGrade, opts, audit)
}

// droppedPlaceExclusionIsUserGrade reports whether a FoldInexactExclusionDrop
// notice from settle.FoldForWire dropped at least one user-grade place
// exclusion (rather than purely reading-grade exclusions). Runs only on the
// rare path where FoldInexactExclusionDrop is present.
func droppedPlaceExclusionIsUserGrade(r settle.ClaimsReading, corrections []settle.ClaimsCorrection, opts WireFoldOptions, folded settle.WireApplicability) bool {
	if len(corrections) == 0 {
		// Without raw corrections we cannot distinguish grade; conservatively
		// treat as user-grade so user exclusions are never silently dropped.
		return true
	}
	var userOnly []settle.ClaimsCorrection
	for _, c := range corrections {
		if !c.Reading {
			userOnly = append(userOnly, c)
		}
	}
	if len(userOnly) == 0 {
		return false
	}
	wUser := settle.FoldForWire(r, userOnly, opts.Now, opts.HubReincluded)
	if wUser.NoSend || slices.Contains(wUser.Inexact, settle.FoldInexactExclusionDrop) {
		return true
	}
	if len(wUser.Where.Excluded) == 0 {
		return false
	}
	surviving := make(map[string]bool, len(folded.Where.Excluded))
	for _, ex := range folded.Where.Excluded {
		surviving[wirePlaceKey(ex)] = true
	}
	for _, uex := range wUser.Where.Excluded {
		if !surviving[wirePlaceKey(uex)] {
			return true
		}
	}
	return false
}

func finalizeFoldedWireWithContext(id string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, w settle.WireApplicability, backing []*entry.Entry, exclDropUserGrade bool, opts WireFoldOptions, audit *WireApplicabilityAudit) WireFoldResult {
	if audit != nil {
		for _, reason := range w.Inexact {
			audit.addInexact(reason)
		}
		for _, violation := range w.Violations {
			audit.addViolation(violation)
		}
	}

	if w.NoSend || len(w.Violations) > 0 {
		if audit != nil {
			var reasons []string
			if w.NoSend {
				reason := strings.TrimSpace(w.NoSendReason)
				if reason == "" {
					reason = WireNoSendFold
				}
				reasons = append(reasons, reason)
				if reason == settle.FoldNoSendUserExclusionsOver32 {
					audit.recordUserExclusionsOver32(id)
				}
			}
			for _, v := range w.Violations {
				if v != "" && !slices.Contains(reasons, v) {
					reasons = append(reasons, v)
				}
			}
			audit.recordNoSendReasons(id, reasons...)
		}
		return WireFoldResult{
			NoSend: true,
			Raw:    w,
		}
	}

	where := cloneWireWhere(w.Where)
	who := cloneWireWho(w.Who)
	when := cloneWireWhen(w.When)
	meta := newWireWhereGradeMeta(w)

	// Convert exclusive valid-time end date into the Hub's inclusive end date at
	// the wire boundary without modifying settle.FoldForWire. Underflow and
	// invalid calendar end dates omit the entry whole rather than widening its
	// time window.
	if when != nil && when.End != nil && strings.TrimSpace(when.End.Date) != "" {
		inc, underflow, ok := WireEndDateInclusive(when.End.Date)
		if underflow {
			if audit != nil {
				audit.recordNoSend(id, WireNoSendEndDateUnderflow)
			}
			return WireFoldResult{
				NoSend: true,
				Raw:    w,
			}
		}
		if !ok {
			if audit != nil {
				audit.recordNoSend(id, WireNoSendEndDateInvalid)
			}
			return WireFoldResult{
				NoSend: true,
				Raw:    w,
			}
		}
		when.End.Date = inc
	}

	var issues wireWhereIssues
	alignedRan := false
	var alignStats wireAlignStats
	if opts.PlaceIndex != nil {
		alignedRan = true
		where, meta, issues, alignStats = alignWireWhereForHub(opts.State, where, meta, backing, opts.PlaceIndex)
	}
	if alignedRan && alignStats.unalignedAgentSession && audit != nil {
		audit.AlignedUnalignedAgents++
	}

	if !CheckWireSystemMapping(opts.ExpectedHubSystemID) {
		if audit != nil {
			audit.SystemMappingMismatch++
		}
		issues.addWholeReason(WireDegradeSystemMapping, false)
	}
	if slices.Contains(w.Inexact, settle.FoldInexactExclusionDrop) {
		if exclDropUserGrade {
			issues.droppedUserExclusions = append(issues.droppedUserExclusions, WireNoSendExclusionNotExpressible)
		} else {
			issues.droppedReadingExclusions = append(issues.droppedReadingExclusions, WireDegradeReadingExclusionNotExpressible)
		}
	}
	if slices.Contains(w.Inexact, settle.FoldInexactActorExclusion) {
		issues.droppedUserExclusions = append(issues.droppedUserExclusions, WireNoSendActorExclusionNotExpressible)
	}

	var guardNoSend, degraded, alignDegraded, whenDegraded bool
	where, who, when, guardNoSend, degraded, alignDegraded, whenDegraded = applyWireBoundaryGuardWithMeta(id, where, who, when, meta, issues, audit)
	if guardNoSend {
		return WireFoldResult{
			NoSend: true,
			Raw:    w,
		}
	}
	// Check EVERY user-grade partial exclusion dimension (where, who, when) and
	// pure-seed limited place scope individually rather than stopping at the
	// first hit: if ANY active dimension cannot be enforced by the attached wire
	// block, omit whole and record every unenforced reason. When differing
	// per-place deadlines are present (len(w.Deadlines) > 0), wire delivery
	// sends the widest window on `when` and appends per-place deadlines in the
	// condition clause unless `when` itself was degraded by Hub validation.
	if partialReasons := settle.ReadingUserPartialExclusionReasons(r, corrections, opts.Now); len(partialReasons) > 0 {
		var unenforced []string
		for _, partialReason := range partialReasons {
			enforced := true
			switch partialReason {
			case settle.UserPartialExclusionWhere:
				enforced = where != nil && (len(where.Excluded) > 0 || where.Mode == settle.WireModeLimited)
			case settle.SeedLimitedScopeWhere:
				enforced = where != nil && where.Mode == settle.WireModeLimited
			case settle.UserPartialExclusionWho:
				enforced = who != nil && who.Mode == settle.WireModeLimited
			case settle.UserPartialExclusionWhen:
				if len(w.Deadlines) > 0 {
					enforced = when != nil && !whenDegraded
				} else {
					enforced = when != nil && when.Mode == settle.WireModeLimited && !whenDegraded
				}
			}
			if !enforced {
				unenforced = append(unenforced, partialReason)
			}
		}
		if len(unenforced) > 0 {
			if audit != nil {
				audit.recordNoSendReasons(id, unenforced...)
				if alignedRan && alignDegraded &&
					(slices.Contains(unenforced, settle.UserPartialExclusionWhere) ||
						slices.Contains(unenforced, settle.SeedLimitedScopeWhere)) {
					audit.recordAlignedNoSend(id)
				}
			}
			return WireFoldResult{
				NoSend: true,
				Raw:    w,
			}
		}
	}

	// Differing per-place deadlines on the non-unified wire path append a
	// canonical condition clause to ent.Text in applyWirePoolState. Condition
	// clauses are NEVER truncated: if the clause itself cannot fit within
	// MaxText even after shortening body text, user-grade deadlines omit whole
	// with WireNoSendDeadlinesClauseOverflow; reading-grade-only deadlines omit
	// the clause and record an inexact reason.
	userDeadlines := len(w.Deadlines) > 0 && settle.ReadingHasUserGradeDeadline(r)
	if len(w.Deadlines) > 0 && !opts.UnifiedLine {
		if clause := exitline.FormatWireDeadlinesClause(w.Deadlines, ""); clause != "" && utf8.RuneCountInString(clause) >= MaxText {
			if userDeadlines {
				if audit != nil {
					audit.recordNoSend(id, WireNoSendDeadlinesClauseOverflow)
				}
				return WireFoldResult{
					NoSend: true,
					Raw:    w,
				}
			}
			if audit != nil {
				audit.addInexact(WireNoSendDeadlinesClauseOverflow)
			}
			w.Deadlines = nil
		}
	}

	if degraded && audit != nil {
		audit.DegradedEntries++
	}
	if alignedRan && audit != nil {
		switch {
		case alignDegraded:
			audit.AlignedDegraded++
		case alignStats.coarsened:
			audit.AlignedCoarsened++
			for _, reason := range alignStats.coarsenedReasons {
				audit.addAlignedCoarsenedReason(reason)
			}
		default:
			audit.AlignedExact++
		}
	}
	if audit != nil {
		audit.Attached++
	}
	return WireFoldResult{
		Where:         where,
		Who:           who,
		When:          when,
		Degraded:      degraded,
		UserDeadlines: userDeadlines,
		Raw:           w,
	}
}

func dropWireExcludedKeys(where *settle.WireWhere, meta *wireWhereGradeMeta, dropKeys map[string]bool) {
	if where == nil || len(dropKeys) == 0 {
		return
	}
	if len(where.Excluded) > 0 {
		kept := where.Excluded[:0]
		for _, x := range where.Excluded {
			xk := wirePlaceKey(x)
			if dropKeys[xk] {
				if meta != nil && meta.readingExcluded != nil {
					delete(meta.readingExcluded, xk)
				}
				continue
			}
			kept = append(kept, x)
		}
		if len(kept) == 0 {
			where.Excluded = nil
		} else {
			where.Excluded = kept
		}
	}
	if len(where.Reincluded) == 0 {
		return
	}
	if len(where.Excluded) == 0 {
		where.Reincluded = nil
		if meta != nil {
			meta.readingReincluded = nil
			meta.reincludedParents = nil
		}
		return
	}
	keptReinc := where.Reincluded[:0]
	for _, r := range where.Reincluded {
		rk := wirePlaceKey(r)
		if meta != nil && len(meta.reincludedParents[rk]) > 0 {
			orig := meta.reincludedParents[rk]
			surv := make([]string, 0, len(orig))
			for _, pk := range orig {
				if !dropKeys[pk] {
					surv = append(surv, pk)
				}
			}
			if len(surv) == 0 {
				delete(meta.reincludedParents, rk)
				if meta.readingReincluded != nil {
					delete(meta.readingReincluded, rk)
				}
				continue // drop orphan reincluded node
			}
			meta.reincludedParents[rk] = surv
		}
		keptReinc = append(keptReinc, r)
	}
	if len(keptReinc) == 0 {
		where.Reincluded = nil
	} else {
		where.Reincluded = keptReinc
	}
}

func dropWireReincludedKeys(where *settle.WireWhere, meta *wireWhereGradeMeta, dropKeys map[string]bool) {
	if where == nil || len(dropKeys) == 0 || len(where.Reincluded) == 0 {
		return
	}
	kept := where.Reincluded[:0]
	for _, r := range where.Reincluded {
		rk := wirePlaceKey(r)
		if dropKeys[rk] {
			if meta != nil {
				if meta.readingReincluded != nil {
					delete(meta.readingReincluded, rk)
				}
				if meta.reincludedParents != nil {
					delete(meta.reincludedParents, rk)
				}
			}
			continue
		}
		kept = append(kept, r)
	}
	if len(kept) == 0 {
		where.Reincluded = nil
	} else {
		where.Reincluded = kept
	}
}

func survivingWireKeySet(places []settle.WirePlace) map[string]bool {
	if len(places) == 0 {
		return nil
	}
	m := make(map[string]bool, len(places))
	for _, p := range places {
		m[wirePlaceKey(p)] = true
	}
	return m
}

func whereHasUserGradeExclusion(where *settle.WireWhere, meta wireWhereGradeMeta) bool {
	if where == nil {
		return false
	}
	for _, x := range where.Excluded {
		if !meta.isReadingExcluded(wirePlaceKey(x)) {
			return true
		}
	}
	return false
}

// resolveWireWhereIssue is the single wire-boundary disposal function for all
// where-dimension failures from both Hub pre-check validation and node-ID
// alignment (bounds/opaque ID validation, places or reincluded over 32,
// system-mapping mismatch, dropped non-expressible exclusions, unaligned
// nodes, and many-to-one cross-set collisions).
//
// Grade invariant: user-grade exclusions and reinclusions are never broken
// (any failing user-grade node, dropped user-grade exclusion, user x user
// collision, or whole-where failure while carrying surviving user-grade
// exclusions omits the entry whole with ID only). Reading-grade failures widen
// cleanly (dropping failing reading-grade nodes and any orphaned reincluded
// nodes, or dropping reading-grade exclusions alongside whole-where unstated
// degradation) so the entry still emits.
func resolveWireWhereIssue(entryID string, where *settle.WireWhere, meta wireWhereGradeMeta, issues wireWhereIssues, audit *WireApplicabilityAudit) (*settle.WireWhere, bool, bool, bool) {
	hasCapOverflow := where != nil && (len(where.Excluded) > wirePlacesMax || len(where.Reincluded) > wirePlacesMax)
	if issues.empty() && !hasCapOverflow {
		return where, false, false, false
	}
	degraded := false
	alignDegraded := false

	// Step A: dropped non-expressible exclusions from FoldForWire.
	if len(issues.droppedUserExclusions) > 0 {
		if audit != nil {
			audit.recordNoSendReasons(entryID, issues.droppedUserExclusions...)
		}
		return nil, true, false, false
	}
	if len(issues.droppedReadingExclusions) > 0 {
		degraded = true
		if audit != nil {
			for _, reason := range issues.droppedReadingExclusions {
				audit.addDegraded(reason)
			}
		}
	}

	// Step B: individual failing nodes in where.Excluded (alignment or Hub pre-check).
	if len(issues.badExcluded) > 0 && where != nil && len(where.Excluded) > 0 {
		exclKeys := survivingWireKeySet(where.Excluded)
		var userReasons []string
		anyAlignNoSend := false
		dropReading := make(map[string]bool)
		var readingDropReasons []string
		for _, f := range issues.badExcluded {
			if !exclKeys[f.key] {
				continue
			}
			if !meta.isReadingExcluded(f.key) {
				r := f.reason
				if r == "" {
					r = WireNoSendExcludedWhereBounds
				}
				if !slices.Contains(userReasons, r) {
					userReasons = append(userReasons, r)
				}
				if f.fromAlign {
					anyAlignNoSend = true
				}
				continue
			}
			dropReading[f.key] = true
			if f.fromAlign {
				alignDegraded = true
				if !slices.Contains(readingDropReasons, WireDegradeUnalignedReadingExclusionDropped) {
					readingDropReasons = append(readingDropReasons, WireDegradeUnalignedReadingExclusionDropped)
				}
			} else if !slices.Contains(readingDropReasons, WireDegradeReadingExclusionBoundsDropped) {
				readingDropReasons = append(readingDropReasons, WireDegradeReadingExclusionBoundsDropped)
			}
		}
		if len(userReasons) > 0 {
			if audit != nil {
				audit.recordNoSendReasons(entryID, userReasons...)
				if anyAlignNoSend {
					audit.recordAlignedNoSend(entryID)
				}
			}
			return nil, true, false, false
		}
		if len(dropReading) > 0 {
			dropWireExcludedKeys(where, &meta, dropReading)
			degraded = true
			if audit != nil {
				for _, r := range readingDropReasons {
					audit.addDegraded(r)
				}
			}
		}
	}

	// Step C: individual failing nodes in where.Reincluded (alignment or Hub pre-check).
	if len(issues.badReincluded) > 0 && where != nil && len(where.Reincluded) > 0 {
		reincKeys := survivingWireKeySet(where.Reincluded)
		var userReasons []string
		anyAlignNoSend := false
		var readingFailures []wireNodeFailure
		for _, f := range issues.badReincluded {
			if !reincKeys[f.key] {
				continue
			}
			if !meta.isReadingReincluded(f.key) {
				r := f.reason
				if r == "" {
					r = WireNoSendExcludedWhereBounds
				}
				if !slices.Contains(userReasons, r) {
					userReasons = append(userReasons, r)
				}
				if f.fromAlign {
					anyAlignNoSend = true
				}
				continue
			}
			readingFailures = append(readingFailures, f)
		}
		if len(userReasons) > 0 {
			if audit != nil {
				audit.recordNoSendReasons(entryID, userReasons...)
				if anyAlignNoSend {
					audit.recordAlignedNoSend(entryID)
				}
			}
			return nil, true, false, false
		}
		if len(readingFailures) > 0 {
			exclKeys := survivingWireKeySet(where.Excluded)
			dropReinc := make(map[string]bool, len(readingFailures))
			dropReadingParents := make(map[string]bool)
			var readingDropReasons []string
			for _, f := range readingFailures {
				dropReinc[f.key] = true
				var survParents []string
				for _, pk := range meta.reincludedParents[f.key] {
					if exclKeys[pk] {
						survParents = append(survParents, pk)
					}
				}
				allReadingParents := len(survParents) > 0
				for _, pk := range survParents {
					if !meta.isReadingExcluded(pk) {
						allReadingParents = false
						break
					}
				}
				if allReadingParents {
					for _, pk := range survParents {
						dropReadingParents[pk] = true
					}
				}
				if f.fromAlign {
					alignDegraded = true
					if !slices.Contains(readingDropReasons, WireDegradeUnalignedReadingReincludedDropped) {
						readingDropReasons = append(readingDropReasons, WireDegradeUnalignedReadingReincludedDropped)
					}
				} else if !slices.Contains(readingDropReasons, WireDegradeReadingReincludedBoundsDropped) {
					readingDropReasons = append(readingDropReasons, WireDegradeReadingReincludedBoundsDropped)
				}
			}
			dropWireReincludedKeys(where, &meta, dropReinc)
			if len(dropReadingParents) > 0 {
				dropWireExcludedKeys(where, &meta, dropReadingParents)
			}
			degraded = true
			if audit != nil {
				for _, r := range readingDropReasons {
					audit.addDegraded(r)
				}
			}
		}
	}

	// Step D: cross-set alignment collisions (same normalized (kind, id) in
	// both where.Excluded and where.Reincluded).
	if len(issues.collisions) > 0 && where != nil && len(where.Excluded) > 0 && len(where.Reincluded) > 0 {
		for _, ck := range issues.collisions {
			exclKeys := survivingWireKeySet(where.Excluded)
			reincKeys := survivingWireKeySet(where.Reincluded)
			if !exclKeys[ck] || !reincKeys[ck] {
				continue
			}
			xReading := meta.isReadingExcluded(ck)
			rReading := meta.isReadingReincluded(ck)
			switch {
			case !xReading && !rReading:
				// User exclusion x user reinclusion: omitting whole preserves both.
				if audit != nil {
					audit.recordNoSendReasons(entryID, WireNoSendAlignCollisionUser)
					audit.recordAlignedNoSend(entryID)
				}
				return nil, true, false, false
			case !xReading && rReading:
				// User exclusion wins over reading-grade reinclusion.
				dropWireReincludedKeys(where, &meta, map[string]bool{ck: true})
			case xReading && !rReading:
				// User reinclusion wins over reading-grade exclusion (orphan cleanup
				// also drops ck from Reincluded if no other parent exclusion remains).
				dropWireExcludedKeys(where, &meta, map[string]bool{ck: true})
			default:
				// Reading x reading: widen by dropping both.
				dropWireReincludedKeys(where, &meta, map[string]bool{ck: true})
				dropWireExcludedKeys(where, &meta, map[string]bool{ck: true})
			}
			degraded = true
			alignDegraded = true
			if audit != nil {
				audit.addDegraded(WireDegradeAlignCollisionReadingDropped)
			}
		}
	}

	// Step E: enforce Hub <= 32 cap on surviving Excluded and Reincluded.
	if where != nil && len(where.Excluded) > wirePlacesMax {
		dropReading := make(map[string]bool)
		remaining := len(where.Excluded)
		for i := len(where.Excluded) - 1; i >= 0 && remaining > wirePlacesMax; i-- {
			xk := wirePlaceKey(where.Excluded[i])
			if meta.isReadingExcluded(xk) {
				dropReading[xk] = true
				remaining--
			}
		}
		if len(dropReading) > 0 {
			dropWireExcludedKeys(where, &meta, dropReading)
			degraded = true
			if audit != nil {
				audit.addDegraded(WireDegradeReadingExclusionBoundsDropped)
			}
		}
		if len(where.Excluded) > wirePlacesMax {
			if audit != nil {
				audit.recordNoSendReasons(entryID, WireNoSendExcludedWhereBounds)
			}
			return nil, true, false, false
		}
	}
	if where != nil && len(where.Reincluded) > wirePlacesMax {
		dropReinc := make(map[string]bool)
		dropParents := make(map[string]bool)
		exclKeys := survivingWireKeySet(where.Excluded)
		remaining := len(where.Reincluded)
		for i := len(where.Reincluded) - 1; i >= 0 && remaining > wirePlacesMax; i-- {
			rk := wirePlaceKey(where.Reincluded[i])
			if !meta.isReadingReincluded(rk) {
				continue
			}
			dropReinc[rk] = true
			remaining--
			var survParents []string
			for _, pk := range meta.reincludedParents[rk] {
				if exclKeys[pk] {
					survParents = append(survParents, pk)
				}
			}
			allReading := len(survParents) > 0
			for _, pk := range survParents {
				if !meta.isReadingExcluded(pk) {
					allReading = false
					break
				}
			}
			if allReading {
				for _, pk := range survParents {
					dropParents[pk] = true
				}
			}
		}
		if len(dropReinc) > 0 {
			dropWireReincludedKeys(where, &meta, dropReinc)
			if len(dropParents) > 0 {
				dropWireExcludedKeys(where, &meta, dropParents)
			}
			degraded = true
			if audit != nil {
				audit.addDegraded(WireDegradeReadingReincludedBoundsDropped)
			}
		}
		if len(where.Reincluded) > wirePlacesMax {
			issues.addWholeReason(WireDegradeReincludedOver32, false)
		}
	}

	// Step F: whole-where failures (limited positive Places invalid/unaligned/>32,
	// unstated Places Hub syntax error, system_mapping_mismatch, invalid Mode,
	// or user-grade reincluded > 32).
	if len(issues.wholeWhereReasons) > 0 {
		if whereHasUserGradeExclusion(where, meta) {
			if audit != nil {
				audit.recordNoSendReasons(entryID, WireNoSendExcludedWhereBounds)
				if issues.wholeWhereFromAlign {
					audit.recordAlignedNoSend(entryID)
				}
			}
			return nil, true, false, false
		}
		if audit != nil {
			if where != nil && len(where.Excluded) > 0 {
				if issues.wholeWhereFromAlign {
					audit.addDegraded(WireDegradeUnalignedReadingExclusionDropped)
				} else {
					audit.addDegraded(WireDegradeReadingExclusionBoundsDropped)
				}
			}
			for _, reason := range issues.wholeWhereReasons {
				audit.addDegraded(reason)
			}
		}
		return &settle.WireWhere{Mode: settle.WireModeUnstated}, false, true, alignDegraded || issues.wholeWhereFromAlign
	}

	// Step G: enforce zero-orphan reincluded invariant.
	if where != nil && len(where.Excluded) == 0 {
		where.Reincluded = nil
	}
	return where, false, degraded, alignDegraded
}

func invalidWirePlaceIDReason(kind string) string {
	switch kind {
	case settle.WirePlaceTask:
		return WireDegradeInvalidTaskPlaceID
	case settle.WirePlaceProject:
		return WireDegradeInvalidProjectPlaceID
	default:
		return WireDegradeInvalidOtherPlaceID
	}
}

func collectWireWhereBoundsIssues(where *settle.WireWhere, issues *wireWhereIssues) {
	if where == nil || issues == nil {
		return
	}
	if !validWireMode(where.Mode) {
		issues.addWholeReason(WireDegradeWhereOtherBounds, false)
	}
	if len(where.Places) > wirePlacesMax {
		issues.addWholeReason(WireDegradePlacesOver32, false)
	}
	for _, p := range where.Places {
		if !validWirePlaceKind(p.Kind) || utf8.RuneCountInString(p.Name) > wirePlaceNameMax {
			issues.addWholeReason(WireDegradeWhereOtherBounds, false)
		}
		if !validWirePlaceID(p.ID) {
			issues.addWholeReason(invalidWirePlaceIDReason(p.Kind), false)
		}
	}
	for _, x := range where.Excluded {
		if !validWirePlaceKind(x.Kind) || utf8.RuneCountInString(x.Name) > wirePlaceNameMax || !validWirePlaceID(x.ID) {
			issues.addBadExcluded(wirePlaceKey(x), WireNoSendExcludedWhereBounds, false)
		}
	}
	for _, r := range where.Reincluded {
		if !validWirePlaceKind(r.Kind) || utf8.RuneCountInString(r.Name) > wirePlaceNameMax || !validWirePlaceID(r.ID) {
			issues.addBadReincluded(wirePlaceKey(r), WireNoSendExcludedWhereBounds, false)
		}
	}
}

// applyWireBoundaryGuardWithMeta runs the single where-bounds collector and
// who/when validators, dispatching all where-dimension issues and
// dropped-exclusion checks through resolveWireWhereIssue. Failing who or when
// dimensions are degraded independently to explicit mode "unstated".
func applyWireBoundaryGuardWithMeta(entryID string, where *settle.WireWhere, who *settle.WireWho, when *settle.WireWhen, meta wireWhereGradeMeta, issues wireWhereIssues, audit *WireApplicabilityAudit) (*settle.WireWhere, *settle.WireWho, *settle.WireWhen, bool, bool, bool, bool) {
	collectWireWhereBoundsIssues(where, &issues)
	whoReasons, whenReasons := validateWireWhoWhenForHub(who, when)
	var whereNoSend, whereDegraded, alignDegraded bool
	where, whereNoSend, whereDegraded, alignDegraded = resolveWireWhereIssue(entryID, where, meta, issues, audit)
	if whereNoSend {
		return nil, nil, nil, true, false, false, false
	}
	degraded := whereDegraded
	if len(whoReasons) > 0 {
		degraded = true
		if audit != nil {
			for _, reason := range whoReasons {
				audit.addDegraded(reason)
			}
		}
		who = &settle.WireWho{Mode: settle.WireModeUnstated}
	}
	whenDegraded := len(whenReasons) > 0
	if whenDegraded {
		degraded = true
		if audit != nil {
			for _, reason := range whenReasons {
				audit.addDegraded(reason)
			}
		}
		when = &settle.WireWhen{Mode: settle.WireModeUnstated}
	}
	return where, who, when, false, degraded, alignDegraded, whenDegraded
}

// FoldResolvedReadingForWire folds a pre-resolved exitline.ResolvedReading for
// wire delivery. When rr.PerEntryCorrections is false, it stays inert (nil
// blocks, NoSend=false) so wire output remains byte-for-byte identical to off
// mode rather than emitting entries without user exclusions.
func FoldResolvedReadingForWire(id string, rr exitline.ResolvedReading, opts WireFoldOptions, audit *WireApplicabilityAudit) WireFoldResult {
	return foldResolvedReadingForWire(id, rr, nil, opts, audit, true)
}

func foldResolvedReadingForWire(id string, rr exitline.ResolvedReading, backing []*entry.Entry, opts WireFoldOptions, audit *WireApplicabilityAudit, recordReadingFallback bool) WireFoldResult {
	if !rr.PerEntryCorrections {
		if audit != nil {
			audit.InactiveNoCorrections = true
			audit.SkippedNoCorrections++
		}
		return WireFoldResult{}
	}
	return foldReadingForWire(id, rr.Reading, rr.Corrections, backing, opts, audit, recordReadingFallback)
}

// FoldEntriesForWire reads live backing entries' applicability and per-entry
// corrections through opts.Reader (defaulting to exitline.ReadingFromEntriesResolved)
// and folds the resolved reading through FoldResolvedReadingForWire.
//
// When no live backing entries exist, it leaves the wire blocks nil without
// marking NoSend so purely synthetic entries stay unaffected.
//
// When the shared reader reports PerEntryCorrections=false (per-entry corrections
// not yet wired), FoldEntriesForWire stays inert (nil blocks, NoSend=false) so
// wire output remains byte-for-byte identical to off mode rather than emitting
// entries without user exclusions.
func FoldEntriesForWire(id string, entries []*entry.Entry, opts WireFoldOptions, audit *WireApplicabilityAudit) WireFoldResult {
	var live []*entry.Entry
	for _, e := range entries {
		if e != nil && e.Live() {
			live = append(live, e)
		}
	}
	if len(live) == 0 {
		if audit != nil {
			audit.NoBacking++
		}
		return WireFoldResult{}
	}

	reader := opts.Reader
	if reader == nil {
		reader = memsrcReadingFromEntriesResolved
	}
	rr := reader(opts.Source, id, live, bindStateClaimsContext(opts.State, opts.Base.claimsContext(id)))
	if !rr.PerEntryCorrections {
		return foldResolvedReadingForWire(id, rr, live, opts, audit, true)
	}

	inspectedClaims := inspectEntriesClaimsHealth(opts.State, live, opts.Source, audit)
	return foldResolvedReadingForWire(id, rr, live, opts, audit, !inspectedClaims)
}

type wirePoolDeadlines struct {
	deadlines     []settle.WireDeadline
	userDeadlines bool
}

type wirePoolAttached struct {
	where *settle.WireWhere
	who   *settle.WireWho
	when  *settle.WireWhen
}

const (
	wireTripleNone    uint32 = 0
	wireTriplePending uint32 = ^uint32(0) - 1
	wireTripleNoSend  uint32 = ^uint32(0)
)

// wirePoolState holds the snapshot-scoped, palette-compacted wire applicability
// folding results and audit counts built once per pool snapshot. Base pool
// entries are indexed by position in the pointer-free baseTriples slice
// (4 B/entry, 0 GC scan pointers), while standing items use standingIdx.
// Palette triples and all nested WirePlace/WireWhen strings are interned during
// build so steady-state heap stays compact while serialized JSON remains
// byte-identical. When lazy is non-nil, unvisited recall slots marked
// wireTriplePending are resolved lazily per page together with unifiedRecallMeta
// under lazy.mu so page 1 avoids folding tens of thousands of unvisited items.
type wirePoolState struct {
	palette       []wirePoolAttached
	baseTriples   []uint32
	baseRef       []compactItem
	basePopulated bool
	standingIdx   map[string]uint32
	deadlines     map[string]wirePoolDeadlines
	audit         WireApplicabilityAudit
	lazy          *fusedRecallLazy
}

func newWirePoolState(baseItems []compactItem, baseEnd int) *wirePoolState {
	ws := &wirePoolState{}
	if baseEnd > 0 && baseEnd <= len(baseItems) {
		ws.baseRef = baseItems[:baseEnd]
		ws.baseTriples = make([]uint32, baseEnd)
	}
	return ws
}

func (ws *wirePoolState) finish() {
	if ws == nil {
		return
	}
	if !ws.basePopulated && ws.lazy == nil {
		ws.baseTriples = nil
		ws.baseRef = nil
	} else if cap(ws.baseTriples) > len(ws.baseTriples) {
		trimmed := make([]uint32, len(ws.baseTriples))
		copy(trimmed, ws.baseTriples)
		ws.baseTriples = trimmed
	}
	if ws.lazy == nil {
		if cap(ws.palette) > len(ws.palette) {
			trimmed := make([]wirePoolAttached, len(ws.palette))
			copy(trimmed, ws.palette)
			ws.palette = trimmed
		}
		if cap(ws.audit.NoSendIDs) > len(ws.audit.NoSendIDs) {
			trimmed := make([]string, len(ws.audit.NoSendIDs))
			copy(trimmed, ws.audit.NoSendIDs)
			ws.audit.NoSendIDs = trimmed
		}
		if cap(ws.audit.AlignedNoSendIDs) > len(ws.audit.AlignedNoSendIDs) {
			trimmed := make([]string, len(ws.audit.AlignedNoSendIDs))
			copy(trimmed, ws.audit.AlignedNoSendIDs)
			ws.audit.AlignedNoSendIDs = trimmed
		}
		if cap(ws.audit.UserExclusionsOver32IDs) > len(ws.audit.UserExclusionsOver32IDs) {
			trimmed := make([]string, len(ws.audit.UserExclusionsOver32IDs))
			copy(trimmed, ws.audit.UserExclusionsOver32IDs)
			ws.audit.UserExclusionsOver32IDs = trimmed
		}
	}
}

func (ws *wirePoolState) hasLazy() bool {
	return ws != nil && ws.lazy != nil
}

func (ws *wirePoolState) isSlotPending(baseIdx int) bool {
	if ws == nil || ws.lazy == nil {
		return false
	}
	return ws.lazy.isSlotPending(baseIdx)
}

func (ws *wirePoolState) cloneAudit() WireApplicabilityAudit {
	if ws == nil {
		return WireApplicabilityAudit{}
	}
	if ws.lazy != nil {
		ws.lazy.mu.Lock()
		cp := ws.audit.Clone()
		ws.lazy.mu.Unlock()
		return cp
	}
	return ws.audit.Clone()
}

func (ws *wirePoolState) materializeAll(pageCache *exitline.ClaimsReadCache) {
	if ws == nil || ws.lazy == nil {
		return
	}
	for i := range ws.baseRef {
		ws.lazy.resolveSlot(i, pageCache)
	}
}

// materializeWireOnly evaluates only pending wire triples and full-pool
// WireAudit without expanding or pinning unvisited unified recall slots.
func (ws *wirePoolState) materializeWireOnly(pageCache *exitline.ClaimsReadCache) {
	if ws == nil || ws.lazy == nil {
		return
	}
	for i := range ws.baseRef {
		ws.lazy.resolveWireOnly(i, pageCache)
	}
}

func (ws *wirePoolState) pendingCounts() (wirePending, unifiedPending int) {
	if ws == nil || ws.lazy == nil {
		return 0, 0
	}
	ws.lazy.mu.Lock()
	for _, code := range ws.baseTriples {
		if code == wireTriplePending {
			wirePending++
		}
	}
	if ws.lazy.meta != nil {
		for _, sl := range ws.lazy.meta.slots {
			if sl.flags&unifiedSlotPending != 0 {
				unifiedPending++
			}
		}
	}
	ws.lazy.mu.Unlock()
	return wirePending, unifiedPending
}

func (ws *wirePoolState) lookupSlot(baseIdx int, id string, needDeadlines bool) (code uint32, wa wirePoolAttached, wd wirePoolDeadlines, hasDL bool) {
	if ws == nil {
		return wireTripleNone, wirePoolAttached{}, wirePoolDeadlines{}, false
	}
	if ws.lazy == nil {
		code = ws.tripleCodeAtUnlocked(baseIdx, id)
		if code != wireTripleNone && code != wireTripleNoSend && int(code) <= len(ws.palette) {
			wa = ws.palette[code-1]
		}
		if needDeadlines && len(ws.deadlines) > 0 {
			wd, hasDL = ws.deadlines[id]
		}
		return code, wa, wd, hasDL
	}

	slotIdx := -1
	if baseIdx >= 0 && baseIdx < len(ws.baseTriples) && baseIdx < len(ws.baseRef) && ws.baseRef[baseIdx].id() == id {
		slotIdx = baseIdx
	} else {
		if len(ws.standingIdx) > 0 {
			if c, ok := ws.standingIdx[id]; ok {
				code = c
			}
		}
		if code == wireTripleNone && len(ws.baseTriples) > 0 {
			for i := range ws.baseRef {
				if ws.baseRef[i].id() == id {
					slotIdx = i
					break
				}
			}
		}
	}

	if slotIdx >= 0 {
		ws.lazy.mu.Lock()
		pending := ws.baseTriples[slotIdx] == wireTriplePending
		ws.lazy.mu.Unlock()
		if pending {
			ws.lazy.resolveSlot(slotIdx, nil)
		}
	}

	ws.lazy.mu.Lock()
	if slotIdx >= 0 {
		code = ws.baseTriples[slotIdx]
		if code == wireTripleNone && len(ws.standingIdx) > 0 {
			if c, ok := ws.standingIdx[id]; ok {
				code = c
			}
		}
	}
	if code != wireTripleNone && code != wireTripleNoSend && code != wireTriplePending && int(code) <= len(ws.palette) {
		wa = ws.palette[code-1]
	}
	if needDeadlines && len(ws.deadlines) > 0 {
		wd, hasDL = ws.deadlines[id]
	}
	ws.lazy.mu.Unlock()
	return code, wa, wd, hasDL
}

func (ws *wirePoolState) tripleCodeAtUnlocked(baseIdx int, id string) uint32 {
	if ws == nil {
		return wireTripleNone
	}
	if baseIdx >= 0 && baseIdx < len(ws.baseTriples) && baseIdx < len(ws.baseRef) && ws.baseRef[baseIdx].id() == id {
		if code := ws.baseTriples[baseIdx]; code != wireTripleNone {
			return code
		}
		if len(ws.standingIdx) > 0 {
			if code, ok := ws.standingIdx[id]; ok {
				return code
			}
		}
		return wireTripleNone
	}
	if len(ws.standingIdx) > 0 {
		if code, ok := ws.standingIdx[id]; ok {
			return code
		}
	}
	if len(ws.baseTriples) > 0 {
		for i := range ws.baseRef {
			if ws.baseRef[i].id() == id {
				return ws.baseTriples[i]
			}
		}
	}
	return wireTripleNone
}

func (ws *wirePoolState) tripleCodeAt(baseIdx int, id string) uint32 {
	code, _, _, _ := ws.lookupSlot(baseIdx, id, false)
	return code
}

func (ws *wirePoolState) isNoSendAt(baseIdx int, id string) bool {
	return ws.tripleCodeAt(baseIdx, id) == wireTripleNoSend
}

func (ws *wirePoolState) isNoSend(id string) bool {
	return ws.tripleCodeAt(-1, id) == wireTripleNoSend
}

func (ws *wirePoolState) lookupAttached(id string) (wirePoolAttached, bool) {
	code, wa, _, _ := ws.lookupSlot(-1, id, false)
	if code == wireTripleNone || code == wireTripleNoSend || code == wireTriplePending {
		return wirePoolAttached{}, false
	}
	return wa, true
}

func (ws *wirePoolState) setCode(baseIdx int, id string, code uint32) {
	if baseIdx >= 0 && baseIdx < len(ws.baseTriples) {
		ws.baseTriples[baseIdx] = code
		ws.basePopulated = true
		return
	}
	if ws.standingIdx == nil {
		ws.standingIdx = make(map[string]uint32, 32)
	}
	ws.standingIdx[id] = code
}

// Package-level immutable singletons for the dominant mode-only wire blocks.
// Callers must never mutate these pointers; applyWirePoolState clones before
// returning per-page Entry values.
var (
	wireWhereUnstated = &settle.WireWhere{Mode: settle.WireModeUnstated}
	wireWhereAny      = &settle.WireWhere{Mode: settle.WireModeAny}
	wireWhoUnstated   = &settle.WireWho{Mode: settle.WireModeUnstated}
	wireWhoAny        = &settle.WireWho{Mode: settle.WireModeAny}
	wireWhenUnstated  = &settle.WireWhen{Mode: settle.WireModeUnstated}
	wireWhenAny       = &settle.WireWhen{Mode: settle.WireModeAny}
)

// wirePoolInterner deduplicates repeated immutable WireWhere/WireWho/WireWhen
// values, nested strings, and combined palette triples across wirePoolState
// slot resolution without retaining any scratch builder buffer on heap.
type wirePoolInterner struct {
	where   map[string]*settle.WireWhere
	who     map[string]*settle.WireWho
	when    map[string]*settle.WireWhen
	triples map[wirePoolAttached]uint32
	strs    map[string]string
}

func newWirePoolInterner() *wirePoolInterner {
	return &wirePoolInterner{}
}

func (in *wirePoolInterner) internStr(s string) string {
	if in == nil || s == "" {
		return s
	}
	if existing, ok := in.strs[s]; ok {
		return existing
	}
	if in.strs == nil {
		in.strs = make(map[string]string, 64)
	}
	cp := strings.Clone(s)
	in.strs[cp] = cp
	return cp
}

func (in *wirePoolInterner) internTriple(ws *wirePoolState, wa wirePoolAttached) uint32 {
	if in != nil {
		if idx, ok := in.triples[wa]; ok {
			return idx
		}
		if in.triples == nil {
			in.triples = make(map[wirePoolAttached]uint32, 32)
		}
	}
	ws.palette = append(ws.palette, wa)
	idx := uint32(len(ws.palette))
	if in != nil {
		in.triples[wa] = idx
	}
	return idx
}

func appendInternField(b *strings.Builder, s string) {
	b.WriteString(strconv.Itoa(len(s)))
	b.WriteByte(':')
	b.WriteString(s)
	b.WriteByte(';')
}

func appendInternPlaces(b *strings.Builder, places []settle.WirePlace) {
	b.WriteString(strconv.Itoa(len(places)))
	b.WriteByte('[')
	for _, p := range places {
		appendInternField(b, p.Kind)
		appendInternField(b, p.ID)
		appendInternField(b, p.Name)
	}
	b.WriteByte(']')
}

func (in *wirePoolInterner) internWhere(w *settle.WireWhere) *settle.WireWhere {
	if w == nil {
		return nil
	}
	if len(w.Places) == 0 && len(w.Excluded) == 0 && len(w.Reincluded) == 0 {
		switch w.Mode {
		case settle.WireModeUnstated:
			return wireWhereUnstated
		case settle.WireModeAny:
			return wireWhereAny
		}
	}
	if in == nil {
		return w
	}
	var buf strings.Builder
	appendInternField(&buf, w.Mode)
	appendInternPlaces(&buf, w.Places)
	appendInternPlaces(&buf, w.Excluded)
	appendInternPlaces(&buf, w.Reincluded)
	key := buf.String()
	if existing, ok := in.where[key]; ok {
		return existing
	}
	if in.where == nil {
		in.where = make(map[string]*settle.WireWhere)
	}
	cp := cloneWireWhere(*w)
	cp.Mode = in.internStr(cp.Mode)
	for i := range cp.Places {
		cp.Places[i].Kind = in.internStr(cp.Places[i].Kind)
		cp.Places[i].ID = in.internStr(cp.Places[i].ID)
		cp.Places[i].Name = in.internStr(cp.Places[i].Name)
	}
	for i := range cp.Excluded {
		cp.Excluded[i].Kind = in.internStr(cp.Excluded[i].Kind)
		cp.Excluded[i].ID = in.internStr(cp.Excluded[i].ID)
		cp.Excluded[i].Name = in.internStr(cp.Excluded[i].Name)
	}
	for i := range cp.Reincluded {
		cp.Reincluded[i].Kind = in.internStr(cp.Reincluded[i].Kind)
		cp.Reincluded[i].ID = in.internStr(cp.Reincluded[i].ID)
		cp.Reincluded[i].Name = in.internStr(cp.Reincluded[i].Name)
	}
	in.where[key] = cp
	return cp
}

func (in *wirePoolInterner) internWho(w *settle.WireWho) *settle.WireWho {
	if w == nil {
		return nil
	}
	if len(w.Executors) == 0 {
		switch w.Mode {
		case settle.WireModeUnstated:
			return wireWhoUnstated
		case settle.WireModeAny:
			return wireWhoAny
		}
	}
	if in == nil {
		return w
	}
	var buf strings.Builder
	appendInternField(&buf, w.Mode)
	buf.WriteString(strconv.Itoa(len(w.Executors)))
	buf.WriteByte('[')
	for _, ex := range w.Executors {
		appendInternField(&buf, ex)
	}
	buf.WriteByte(']')
	key := buf.String()
	if existing, ok := in.who[key]; ok {
		return existing
	}
	if in.who == nil {
		in.who = make(map[string]*settle.WireWho)
	}
	cp := cloneWireWho(*w)
	cp.Mode = in.internStr(cp.Mode)
	for i := range cp.Executors {
		cp.Executors[i] = in.internStr(cp.Executors[i])
	}
	in.who[key] = cp
	return cp
}

func (in *wirePoolInterner) internWhen(w *settle.WireWhen) *settle.WireWhen {
	if w == nil {
		return nil
	}
	if w.Start == "" && w.End == nil {
		switch w.Mode {
		case settle.WireModeUnstated:
			return wireWhenUnstated
		case settle.WireModeAny:
			return wireWhenAny
		}
	}
	if in == nil {
		return w
	}
	var buf strings.Builder
	appendInternField(&buf, w.Mode)
	appendInternField(&buf, w.Start)
	if w.End != nil {
		buf.WriteByte('1')
		appendInternField(&buf, w.End.Date)
		appendInternField(&buf, w.End.Event)
		appendInternField(&buf, w.End.Ref)
		appendInternField(&buf, w.End.Label)
	} else {
		buf.WriteByte('0')
	}
	key := buf.String()
	if existing, ok := in.when[key]; ok {
		return existing
	}
	if in.when == nil {
		in.when = make(map[string]*settle.WireWhen)
	}
	cp := cloneWireWhen(*w)
	cp.Mode = in.internStr(cp.Mode)
	cp.Start = in.internStr(cp.Start)
	if cp.End != nil {
		cp.End.Date = in.internStr(cp.End.Date)
		cp.End.Event = in.internStr(cp.End.Event)
		cp.End.Ref = in.internStr(cp.End.Ref)
		cp.End.Label = in.internStr(cp.End.Label)
	}
	in.when[key] = cp
	return cp
}

type selfCardWireCacheKey struct {
	selfCardHash [16]byte
	wireAppKey   string
}

type selfCardWireCacheEntry struct {
	key   selfCardWireCacheKey
	state *wirePoolState
}

func selfCardSurfaceFingerprint(selfCardSurface *SelfCardSurface) [16]byte {
	h := fnv.New128a()
	if selfCardSurface != nil {
		hashString(h, selfCardSurface.AsOf)
		hashInt(h, len(selfCardSurface.Entries))
		for i := range selfCardSurface.Entries {
			hashString(h, selfCardSurface.Entries[i].ID)
		}
	}
	var out [16]byte
	h.Sum(out[:0])
	return out
}

func (v *poolRoomView) lookupSelfCardWireState(ck selfCardWireCacheKey) (*wirePoolState, bool) {
	if v == nil {
		return nil, false
	}
	p := v.selfCardWireCache.Load()
	if p == nil {
		return nil, false
	}
	for i := range *p {
		if (*p)[i].key == ck {
			return (*p)[i].state, true
		}
	}
	return nil, false
}

func (v *poolRoomView) getOrBuildSelfCardWireState(ck selfCardWireCacheKey, build func() *wirePoolState) *wirePoolState {
	ws, _ := v.getOrBuildSelfCardWireStateCtx(context.Background(), ck, build)
	return ws
}

func (v *poolRoomView) getOrBuildSelfCardWireStateCtx(ctx context.Context, ck selfCardWireCacheKey, build func() *wirePoolState) (*wirePoolState, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if v == nil {
		return build(), nil
	}
	if ws, ok := v.lookupSelfCardWireState(ck); ok {
		return ws, nil
	}
	return v.selfCardWireSF.DoCtx(ctx, ck, func() *wirePoolState {
		if ws, ok := v.lookupSelfCardWireState(ck); ok {
			return ws
		}
		ws := build()
		for {
			curPtr := v.selfCardWireCache.Load()
			var cur []selfCardWireCacheEntry
			if curPtr != nil {
				cur = *curPtr
				for i := range cur {
					if cur[i].key == ck {
						return cur[i].state
					}
				}
			}
			var next []selfCardWireCacheEntry
			if len(cur) >= maxPoolCache {
				next = make([]selfCardWireCacheEntry, len(cur))
				copy(next, cur[1:])
				next[len(next)-1] = selfCardWireCacheEntry{key: ck, state: ws}
			} else {
				next = make([]selfCardWireCacheEntry, len(cur)+1)
				copy(next, cur)
				next[len(cur)] = selfCardWireCacheEntry{key: ck, state: ws}
			}
			if v.selfCardWireCache.CompareAndSwap(curPtr, &next) {
				return ws
			}
		}
	})
}

func recordWirePoolNoSend(ws *wirePoolState, baseIdx int, id string) {
	ws.setCode(baseIdx, id, wireTripleNoSend)
}

func recordWirePoolAttached(ws *wirePoolState, baseIdx int, id string, res WireFoldResult, unifiedLine bool, intern *wirePoolInterner) {
	wa := wirePoolAttached{
		where: intern.internWhere(res.Where),
		who:   intern.internWho(res.Who),
		when:  intern.internWhen(res.When),
	}
	ws.setCode(baseIdx, id, intern.internTriple(ws, wa))
	if !unifiedLine && len(res.Raw.Deadlines) > 0 {
		if ws.deadlines == nil {
			ws.deadlines = make(map[string]wirePoolDeadlines)
		}
		ws.deadlines[id] = wirePoolDeadlines{
			deadlines:     slices.Clone(res.Raw.Deadlines),
			userDeadlines: res.UserDeadlines,
		}
	}
}

// wirePersonColdLookup lazily opens a pass-scoped ColdPersonLoader so wire
// folding for person:fact:* / person:portrait:* backing IDs resolves cold
// person entries in O(1) from cold/person_index instead of scanning the full
// cold entries/evidence segments.
type wirePersonColdLookup struct {
	mu     sync.Mutex
	st     *store.State
	inited bool
	loader *store.ColdPersonLoader
}

func (w *wirePersonColdLookup) lookup(id string) *entry.Entry {
	if w == nil || w.st == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.inited {
		w.inited = true
		w.loader = w.st.NewColdPersonLoader()
	}
	if w.loader == nil {
		return nil
	}
	return w.loader.LookupByID(id)
}

func (w *wirePersonColdLookup) close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.loader != nil {
		w.loader.Close()
		w.loader = nil
	}
}

// evalWirePoolItemCore is the single shared evaluation core used by serial
// pool building, concurrent standing wire evaluation, and lazy recall slot
// resolution. Callers handle committing the returned outcome into wirePoolState
// (or merging local audit deltas in deterministic order).
func evalWirePoolItemCore(st *store.State, id string, direct *entry.Entry, backingIDs []string, opts WireFoldOptions, personCold *wirePersonColdLookup, audit *WireApplicabilityAudit) (noSend, attached bool, res WireFoldResult) {
	var backing []*entry.Entry
	if direct != nil {
		backing = []*entry.Entry{direct}
	} else if len(backingIDs) > 0 {
		lookup := lookupFromSource(st, opts.Source)
		if personCold != nil && st != nil && st.HasColdStore() &&
			(strings.HasPrefix(id, "person:fact:") || strings.HasPrefix(id, "person:portrait:")) {
			baseLookup := lookup
			lookup = func(eid string) *entry.Entry {
				eid = strings.TrimSpace(eid)
				if eid == "" {
					return nil
				}
				if e := st.Entries[eid]; e != nil {
					return e
				}
				if e := personCold.lookup(eid); e != nil {
					return e
				}
				if baseLookup != nil {
					return baseLookup(eid)
				}
				return nil
			}
		}
		backing = backingEntriesOfWithLookup(st, backingIDs, lookup)
	}
	if len(backing) == 0 {
		audit.NoBacking++
		return false, false, WireFoldResult{}
	}
	res = FoldEntriesForWire(id, backing, opts, audit)
	if res.NoSend {
		return true, false, WireFoldResult{}
	}
	if res.Where != nil || res.Who != nil || res.When != nil {
		return false, true, res
	}
	// If claims_read=on and this item could not carry wire triples for any
	// reason (e.g. a reader withheld per-entry corrections), never let an entry
	// with user-grade exclusions go out bare without triples.
	if opts.Source != nil && opts.Source.Active() {
		effSrc := memsrcClaimsSource(st, opts.Source)
		rr := memsrcReadingFromEntriesResolved(effSrc, id, backing, bindStateClaimsContext(st, opts.Base.claimsContext(id)))
		if evalWirePoolUnavailableFallbackToAudit(id, rr, opts, effSrc, audit) {
			return true, false, WireFoldResult{}
		}
	}
	return false, false, WireFoldResult{}
}

type standingWireTask struct {
	id         string
	direct     *entry.Entry
	backingIDs []string
}

type standingWireEvalResult struct {
	noSend   bool
	attached bool
	foldRes  WireFoldResult
	audit    WireApplicabilityAudit
}

// evalStandingWireItems evaluates unique standing items using up to
// min(4, GOMAXPROCS) workers when default concurrency-safe readers are active,
// then commits results and audit deltas in exact deterministic standing order
// so output bytes and WireAudit match the serial baseline identically.
func evalStandingWireItems(st *store.State, standing []item, seen map[string]int, opts WireFoldOptions, ws *wirePoolState, intern *wirePoolInterner, personCold *wirePersonColdLookup) {
	evalStandingWireItemsWithOptions(st, standing, seen, opts, ws, intern, personCold, opts.Reader == nil)
}

func evalStandingWireItemsWithOptions(st *store.State, standing []item, seen map[string]int, opts WireFoldOptions, ws *wirePoolState, intern *wirePoolInterner, personCold *wirePersonColdLookup, allowConcurrent bool) {
	if len(standing) == 0 {
		return
	}
	if opts.State == nil {
		opts.State = st
	}
	tasks := make([]standingWireTask, 0, len(standing))
	for _, it := range standing {
		id := it.id()
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = -1
		tasks = append(tasks, standingWireTask{
			id:         id,
			direct:     it.e,
			backingIDs: it.backingIDs,
		})
	}
	if len(tasks) == 0 {
		return
	}
	workers := 1
	if allowConcurrent && len(tasks) >= 4 {
		workers = min(4, runtime.GOMAXPROCS(0))
		if workers > len(tasks) {
			workers = len(tasks)
		}
	}
	if workers <= 1 {
		for _, t := range tasks {
			evalWirePoolItem(st, t.id, -1, t.direct, t.backingIDs, opts, ws, intern, personCold)
		}
		return
	}

	results := make([]standingWireEvalResult, len(tasks))
	var next atomic.Int64
	var panickedFlag atomic.Bool
	var panicMu sync.Mutex
	var panicked bool
	var panicVal any
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					panickedFlag.Store(true)
					func() {
						panicMu.Lock()
						defer panicMu.Unlock()
						if !panicked {
							panicked = true
							panicVal = r
						}
					}()
				}
				wg.Done()
			}()
			for {
				if panickedFlag.Load() {
					return
				}
				k := int(next.Add(1) - 1)
				if k >= len(tasks) {
					return
				}
				t := tasks[k]
				res := &results[k]
				res.noSend, res.attached, res.foldRes = evalWirePoolItemCore(st, t.id, t.direct, t.backingIDs, opts, personCold, &res.audit)
			}
		}()
	}
	wg.Wait()
	if panicked {
		panic(panicVal)
	}
	for i, t := range tasks {
		res := &results[i]
		ws.audit.Merge(&res.audit)
		if res.noSend {
			recordWirePoolNoSend(ws, -1, t.id)
		} else if res.attached {
			recordWirePoolAttached(ws, -1, t.id, res.foldRes, opts.UnifiedLine, intern)
		}
	}
}

func evalWirePoolItem(st *store.State, id string, baseIdx int, direct *entry.Entry, backingIDs []string, opts WireFoldOptions, ws *wirePoolState, intern *wirePoolInterner, personCold *wirePersonColdLookup) {
	noSend, attached, res := evalWirePoolItemCore(st, id, direct, backingIDs, opts, personCold, &ws.audit)
	if noSend {
		recordWirePoolNoSend(ws, baseIdx, id)
	} else if attached {
		recordWirePoolAttached(ws, baseIdx, id, res, opts.UnifiedLine, intern)
	}
}

func evalWirePoolUnavailableFallbackToAudit(id string, rr exitline.ResolvedReading, opts WireFoldOptions, effSrc *exitline.ClaimsSource, audit *WireApplicabilityAudit) bool {
	if !rr.PerEntryCorrections {
		return false
	}
	if exp, notYet := settle.ClaimsAllExpired(rr.Reading, rr.Corrections, opts.Now); exp || notYet {
		audit.recordNoSend(id, string(settle.HideExpired))
		return true
	}
	var w settle.WireApplicability
	if opts.skipFoldCache {
		recordFoldForWire(1)
		w = settle.FoldForWire(rr.Reading, rr.Corrections, opts.Now, opts.HubReincluded)
	} else {
		w = memsrcFoldForWire(effSrc, id, rr.Reading, rr.Corrections, opts.Now, opts.HubReincluded)
	}
	if w.NoSend {
		reason := w.NoSendReason
		if reason == "" {
			reason = WireNoSendFold
		}
		audit.recordNoSend(id, reason)
		return true
	}
	if reasons := settle.ReadingUserPartialExclusionReasons(rr.Reading, rr.Corrections, opts.Now); len(reasons) > 0 {
		audit.recordNoSendReasons(id, reasons...)
		return true
	}
	return false
}

func evalWirePoolUnavailableFallback(id string, baseIdx int, rr exitline.ResolvedReading, opts WireFoldOptions, effSrc *exitline.ClaimsSource, ws *wirePoolState) bool {
	if !evalWirePoolUnavailableFallbackToAudit(id, rr, opts, effSrc, &ws.audit) {
		return false
	}
	recordWirePoolNoSend(ws, baseIdx, id)
	return true
}

func evalWirePoolItemLocal(st *store.State, id string, direct *entry.Entry, backingIDs []string, opts WireFoldOptions, audit *WireApplicabilityAudit) (noSend, attached bool, res WireFoldResult) {
	return evalWirePoolItemCore(st, id, direct, backingIDs, opts, nil, audit)
}

func attachPageReadCache(src *exitline.ClaimsSource, cache *exitline.ClaimsReadCache) *exitline.ClaimsSource {
	if src == nil || cache == nil || !src.Active() || src.ReadCache != nil {
		return src
	}
	cp := *src
	cp.ReadCache = cache
	return &cp
}

func extraHasColdOrUnreadyBacking(st *store.State, backingIDs []string) bool {
	if st == nil || !st.HasColdStore() || len(backingIDs) == 0 {
		return false
	}
	for _, rawID := range backingIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || store.IsSyntheticCarrierID(id) {
			continue
		}
		e := st.Entries[id]
		if e == nil || !e.Live() || entryHasUnreadyColdMembers(st, e) {
			return true
		}
	}
	return false
}

// fusedRecallLazy coordinates per-page lazy evaluation for BOTH wirePoolState
// and unifiedRecallMeta under a single mutex mu (deadlock-free, -race-safe).
// Detached read-only source handles avoid retaining pass caches or cold FDs,
// while each page optionally supplies a short-lived pageReadCache cleared on
// page return.
type fusedRecallLazy struct {
	mu                sync.Mutex
	st                *store.State
	ws                *wirePoolState
	meta              *unifiedRecallMeta
	wireOpts          WireFoldOptions
	effSrc            *exitline.ClaimsSource
	uOpts             exitline.Options
	hasPairs          bool
	enrichAppSubjects bool
	canFuseBase       bool
	canReuseFoldBase  bool
	dupOf             map[int]int

	intern             *wirePoolInterner
	suffixIdx          map[string]uint32
	projIdx            map[string]uint32
	strIntern          map[string]string
	testOnCommitLocked func(slotIdx int) // test-only hook invoked while holding mu during commit
}

func (f *fusedRecallLazy) isSlotPending(slotIdx int) bool {
	if f == nil || slotIdx < 0 || slotIdx >= len(f.ws.baseTriples) {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	pending := f.ws.baseTriples[slotIdx] == wireTriplePending
	if !pending && f.meta != nil && slotIdx < len(f.meta.slots) {
		pending = f.meta.slots[slotIdx].flags&unifiedSlotPending != 0
	}
	return pending
}

func (f *fusedRecallLazy) commitWireSlotLocked(slotIdx int, id string, wireNoSend, wireHasAttach bool, wireFoldRes WireFoldResult, localAudit *WireApplicabilityAudit) {
	if f.ws.baseTriples[slotIdx] != wireTriplePending {
		return
	}
	f.ws.audit.Merge(localAudit)
	if wireNoSend {
		f.ws.baseTriples[slotIdx] = wireTripleNoSend
		return
	}
	if wireHasAttach {
		wa := wirePoolAttached{
			where: f.intern.internWhere(wireFoldRes.Where),
			who:   f.intern.internWho(wireFoldRes.Who),
			when:  f.intern.internWhen(wireFoldRes.When),
		}
		f.ws.baseTriples[slotIdx] = f.intern.internTriple(f.ws, wa)
		if !f.wireOpts.UnifiedLine && len(wireFoldRes.Raw.Deadlines) > 0 {
			if f.ws.deadlines == nil {
				f.ws.deadlines = make(map[string]wirePoolDeadlines)
			}
			f.ws.deadlines[id] = wirePoolDeadlines{
				deadlines:     slices.Clone(wireFoldRes.Raw.Deadlines),
				userDeadlines: wireFoldRes.UserDeadlines,
			}
		}
		return
	}
	f.ws.baseTriples[slotIdx] = wireTripleNone
}

// resolveWireOnly evaluates only the wire triple and audit delta for slotIdx,
// leaving any unvisited unified recall slot pending so full-pool audit queries
// do not expand or pin unified line metadata for unvisited pages.
func (f *fusedRecallLazy) resolveWireOnly(slotIdx int, pageCache *exitline.ClaimsReadCache) {
	if f == nil || slotIdx < 0 || slotIdx >= len(f.ws.baseRef) {
		return
	}

	needDup := -1
	stillPending := func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if dupFirst, isDup := f.dupOf[slotIdx]; isDup && dupFirst >= 0 && dupFirst < len(f.ws.baseTriples) {
			if f.ws.baseTriples[dupFirst] == wireTriplePending {
				needDup = dupFirst
				return false
			}
			if f.ws.baseTriples[slotIdx] == wireTriplePending {
				f.ws.baseTriples[slotIdx] = f.ws.baseTriples[dupFirst]
			}
		}
		return f.ws.baseTriples[slotIdx] == wireTriplePending
	}()
	if needDup >= 0 {
		f.resolveWireOnly(needDup, pageCache)
		stillPending = func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.ws.baseTriples[slotIdx] == wireTriplePending {
				f.ws.baseTriples[slotIdx] = f.ws.baseTriples[needDup]
			}
			return f.ws.baseTriples[slotIdx] == wireTriplePending
		}()
	}
	if !stillPending {
		return
	}

	ci := f.ws.baseRef[slotIdx]
	id := ci.id()
	localEffSrc := attachPageReadCache(f.effSrc, pageCache)
	localWireOpts := f.wireOpts
	localWireOpts.skipFoldCache = true
	if f.wireOpts.Source == f.effSrc {
		localWireOpts.Source = localEffSrc
	} else {
		localWireOpts.Source = attachPageReadCache(f.wireOpts.Source, pageCache)
	}

	var (
		localAudit    WireApplicabilityAudit
		wireNoSend    bool
		wireHasAttach bool
		wireFoldRes   WireFoldResult
	)
	if f.canFuseBase && ci.cx == nil && ci.e != nil && ci.e.Live() {
		live := []*entry.Entry{ci.e}
		rr := memsrcReadingFromEntriesResolved(localEffSrc, ci.e.ID, live, bindStateClaimsContext(f.st, localWireOpts.Base.claimsContext(ci.e.ID)))
		var res WireFoldResult
		if !rr.PerEntryCorrections {
			res = foldResolvedReadingForWire(ci.e.ID, rr, live, localWireOpts, &localAudit, true)
		} else {
			inspectedClaims := inspectEntriesClaimsHealth(f.st, live, localEffSrc, &localAudit)
			res = foldResolvedReadingForWire(ci.e.ID, rr, live, localWireOpts, &localAudit, !inspectedClaims)
		}
		if res.NoSend {
			wireNoSend = true
		} else if res.Where != nil || res.Who != nil || res.When != nil {
			wireHasAttach = true
			wireFoldRes = res
		} else if localWireOpts.Source != nil && localWireOpts.Source.Active() {
			wEff := memsrcClaimsSource(f.st, localWireOpts.Source)
			if evalWirePoolUnavailableFallbackToAudit(ci.e.ID, rr, localWireOpts, wEff, &localAudit) {
				wireNoSend = true
			}
		}
	} else {
		var backingIDs []string
		if ci.cx != nil {
			backingIDs = ci.cx.backingIDs
		}
		wireNoSend, wireHasAttach, wireFoldRes = evalWirePoolItemLocal(f.st, id, ci.e, backingIDs, localWireOpts, &localAudit)
	}

	func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.testOnCommitLocked != nil {
			f.testOnCommitLocked(slotIdx)
		}
		f.commitWireSlotLocked(slotIdx, id, wireNoSend, wireHasAttach, wireFoldRes, &localAudit)
	}()
}

func (f *fusedRecallLazy) resolveSlot(slotIdx int, pageCache *exitline.ClaimsReadCache) {
	if f == nil || slotIdx < 0 || slotIdx >= len(f.ws.baseRef) {
		return
	}

	var (
		needDup     = -1
		wireCode    uint32
		wantWire    bool
		wantUnified bool
	)
	readSlotState := func(allowDup bool) (pending bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if dupFirst, isDup := f.dupOf[slotIdx]; isDup && dupFirst >= 0 && dupFirst < len(f.ws.baseTriples) {
			if f.ws.baseTriples[dupFirst] == wireTriplePending {
				if allowDup {
					needDup = dupFirst
					return false
				}
			} else if f.ws.baseTriples[slotIdx] == wireTriplePending {
				f.ws.baseTriples[slotIdx] = f.ws.baseTriples[dupFirst]
			}
		}
		wireCode = f.ws.baseTriples[slotIdx]
		wantWire = wireCode == wireTriplePending
		wantUnified = f.meta != nil && slotIdx < len(f.meta.slots) && f.meta.slots[slotIdx].flags&unifiedSlotPending != 0
		return wantWire || wantUnified
	}
	hasWork := readSlotState(true)
	if needDup >= 0 {
		f.resolveSlot(needDup, pageCache)
		needDup = -1
		hasWork = readSlotState(false)
	}
	if !hasWork {
		return
	}

	ci := f.ws.baseRef[slotIdx]
	id := ci.id()
	localEffSrc := attachPageReadCache(f.effSrc, pageCache)
	localWireOpts := f.wireOpts
	if f.wireOpts.Source == f.effSrc {
		localWireOpts.Source = localEffSrc
	} else {
		localWireOpts.Source = attachPageReadCache(f.wireOpts.Source, pageCache)
	}
	localUOpts := f.uOpts
	if pageCache != nil && localUOpts.ReadCache == nil {
		localUOpts.ReadCache = pageCache
	}

	var (
		localAudit      WireApplicabilityAudit
		wireHasResult   bool
		wireNoSend      bool
		wireHasAttach   bool
		wireFoldRes     WireFoldResult
		computedUnified bool
		unifiedView     resolvedUnifiedSlotView
	)

	if wantWire && wantUnified && f.canFuseBase && ci.cx == nil && ci.e != nil && ci.e.Live() {
		// Unique recall slot results are cached directly on the slot and rawFold is
		// passed straight into unified formatting below, so bypass fold-cache SHA-256
		// hashing while keeping container ReadingFromEntriesResolved caching on localEffSrc.
		localWireOpts.skipFoldCache = true
		live := []*entry.Entry{ci.e}
		rr := memsrcReadingFromEntriesResolved(localEffSrc, ci.e.ID, live, bindStateClaimsContext(f.st, localWireOpts.Base.claimsContext(ci.e.ID)))
		var res WireFoldResult
		if !rr.PerEntryCorrections {
			res = foldResolvedReadingForWire(ci.e.ID, rr, live, localWireOpts, &localAudit, true)
		} else {
			inspectedClaims := inspectEntriesClaimsHealth(f.st, live, localEffSrc, &localAudit)
			res = foldResolvedReadingForWire(ci.e.ID, rr, live, localWireOpts, &localAudit, !inspectedClaims)
		}
		wireHasResult = true
		var rawFold *settle.WireApplicability
		if res.NoSend {
			wireNoSend = true
		} else if res.Where != nil || res.Who != nil || res.When != nil {
			wireHasAttach = true
			wireFoldRes = res
			raw := res.Raw
			rawFold = &raw
		} else if localWireOpts.Source != nil && localWireOpts.Source.Active() {
			wEff := memsrcClaimsSource(f.st, localWireOpts.Source)
			if evalWirePoolUnavailableFallbackToAudit(ci.e.ID, rr, localWireOpts, wEff, &localAudit) {
				wireNoSend = true
			}
		}

		computedUnified = true
		if !wireNoSend && !isFastPlainUnifiedRecall(ci.e, rr, rawFold, localUOpts, f.hasPairs, f.enrichAppSubjects, f.canReuseFoldBase, localWireOpts.HubReincluded) {
			it := entryToExitItemWithResolvedReading(ci.e, "", "", exitline.Identity{}, rr)
			if f.hasPairs && localEffSrc != nil {
				it.SideBySideNote = localEffSrc.SideBySideNoteFor(ci.e.ID, nil, localUOpts.Lang)
			}
			uOpts := localUOpts
			uOpts.ReadCache = nil
			useWireFold := f.canReuseFoldBase && rawFold != nil && (localUOpts.HubReincluded == localWireOpts.HubReincluded || len(rr.Corrections) == 0)
			if useWireFold {
				folded := *rawFold
				uOpts.FoldForWire = func(_ string, _ settle.ClaimsReading, _ []settle.ClaimsCorrection, _ string, _ bool) settle.WireApplicability {
					return folded
				}
			}
			unifiedView = formatUnifiedSlotView(ci.e, it, uOpts, f.enrichAppSubjects)
		}
	} else {
		if wantWire {
			if !wantUnified || ci.e == nil {
				localWireOpts.skipFoldCache = true
			}
			var backingIDs []string
			if ci.cx != nil {
				backingIDs = ci.cx.backingIDs
			}
			wireNoSend, wireHasAttach, wireFoldRes = evalWirePoolItemLocal(f.st, id, ci.e, backingIDs, localWireOpts, &localAudit)
			wireHasResult = true
		}
		isNoSend := wireNoSend
		if !wantWire {
			isNoSend = wireCode == wireTripleNoSend || (wireCode == wireTripleNone && len(f.ws.standingIdx) > 0 && f.ws.standingIdx[id] == wireTripleNoSend)
		}
		if wantUnified {
			computedUnified = true
			if !isNoSend && ci.e != nil {
				claimsCtx := settle.ClaimsContext{}
				if f.canFuseBase {
					claimsCtx = localWireOpts.Base.claimsContext(ci.e.ID)
				}
				claimsCtx = bindStateClaimsContext(f.st, claimsCtx)
				it := entryToExitItemWithResolvedSource(ci.e, "", "", exitline.Identity{}, claimsCtx, localEffSrc)
				if f.hasPairs && localEffSrc != nil {
					it.SideBySideNote = localEffSrc.SideBySideNoteFor(ci.e.ID, nil, localUOpts.Lang)
				}
				uOpts := localUOpts
				if !wantWire {
					uOpts.ReadCache = nil
				}
				unifiedView = formatUnifiedSlotView(ci.e, it, uOpts, f.enrichAppSubjects)
			}
		}
	}

	func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.testOnCommitLocked != nil {
			f.testOnCommitLocked(slotIdx)
		}
		if wireHasResult {
			f.commitWireSlotLocked(slotIdx, id, wireNoSend, wireHasAttach, wireFoldRes, &localAudit)
		}
		if computedUnified && f.meta != nil && slotIdx < len(f.meta.slots) && f.meta.slots[slotIdx].flags&unifiedSlotPending != 0 {
			f.meta.commitSlotViewLocked(slotIdx, unifiedView, &f.suffixIdx, &f.projIdx, &f.strIntern)
		}
	}()
}

// prefetchPageWindow resolves pending recall slots within the current page's
// bounded candidate window [start, end) (at most maxSlots non-promoted entries)
// using up to min(4, GOMAXPROCS) workers so first-visit pagination parallelizes
// independent slot folds without eagerly expanding unvisited pages.
func (f *fusedRecallLazy) prefetchPageWindow(ctx context.Context, start, end int, promotedIDs map[string]bool, maxSlots int, ensurePageCache func() *exitline.ClaimsReadCache) {
	if f == nil || maxSlots <= 1 || start >= end {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	workers := min(4, runtime.GOMAXPROCS(0))
	if workers <= 1 {
		return
	}

	limitEnd := min(end, len(f.ws.baseRef))
	var pending []int
	func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		scanned := 0
		for i := start; i < limitEnd && scanned < maxSlots; i++ {
			ci := f.ws.baseRef[i]
			if len(promotedIDs) > 0 && promotedIDs[ci.id()] {
				continue
			}
			scanned++
			if _, isDup := f.dupOf[i]; isDup {
				continue
			}
			if f.ws.baseTriples[i] == wireTriplePending ||
				(f.meta != nil && i < len(f.meta.slots) && f.meta.slots[i].flags&unifiedSlotPending != 0) {
				if pending == nil {
					pending = make([]int, 0, min(maxSlots, 64))
				}
				pending = append(pending, i)
			}
		}
	}()

	if len(pending) < 4 {
		return
	}
	var pageCache *exitline.ClaimsReadCache
	if ensurePageCache != nil {
		pageCache = ensurePageCache()
	}
	if workers > len(pending) {
		workers = len(pending)
	}
	var next atomic.Int64
	var panickedFlag atomic.Bool
	var panicMu sync.Mutex
	var panicked bool
	var panicVal any
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					panickedFlag.Store(true)
					func() {
						panicMu.Lock()
						defer panicMu.Unlock()
						if !panicked {
							panicked = true
							panicVal = r
						}
					}()
				}
				wg.Done()
			}()
			for {
				if panickedFlag.Load() || (ctx != nil && ctx.Err() != nil) {
					return
				}
				k := int(next.Add(1) - 1)
				if k >= len(pending) {
					return
				}
				f.resolveSlot(pending[k], pageCache)
			}
		}()
	}
	wg.Wait()
	if panicked {
		panic(panicVal)
	}
}

// evalWirePoolItemWithReading folds an already-resolved live entry reading once
// for wirePoolState and returns whether the item was suppressed (noSend) along
// with a pointer to the raw FoldForWire output when computed, so single-pass
// callers can reuse both rr and rawFold without pinning readings in a full-pool
// cache.
func evalWirePoolItemWithReading(st *store.State, id string, baseIdx int, live []*entry.Entry, rr exitline.ResolvedReading, opts WireFoldOptions, ws *wirePoolState, intern *wirePoolInterner) (noSend bool, rawFold *settle.WireApplicability) {
	var res WireFoldResult
	if !rr.PerEntryCorrections {
		res = foldResolvedReadingForWire(id, rr, live, opts, &ws.audit, true)
	} else {
		inspectedClaims := inspectEntriesClaimsHealth(st, live, opts.Source, &ws.audit)
		res = foldResolvedReadingForWire(id, rr, live, opts, &ws.audit, !inspectedClaims)
	}
	if res.NoSend {
		recordWirePoolNoSend(ws, baseIdx, id)
		return true, nil
	}
	if res.Where != nil || res.Who != nil || res.When != nil {
		recordWirePoolAttached(ws, baseIdx, id, res, opts.UnifiedLine, intern)
		raw := res.Raw
		return false, &raw
	}
	if opts.Source != nil && opts.Source.Active() {
		effSrc := memsrcClaimsSource(st, opts.Source)
		if evalWirePoolUnavailableFallback(id, baseIdx, rr, opts, effSrc, ws) {
			return true, nil
		}
	}
	return false, nil
}

func sameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func wireBaseMatchesSource(base WireReadingBase, src *exitline.ClaimsSource) bool {
	if len(base.KnownProjects) == 0 && len(base.MainSpaceNames) == 0 && len(base.TodoClosed) == 0 {
		return true
	}
	if src == nil {
		return false
	}
	if len(base.KnownProjects) > 0 && !slices.Equal(base.KnownProjects, src.KnownProjects) {
		return false
	}
	if len(base.MainSpaceNames) > 0 && !slices.Equal(base.MainSpaceNames, src.MainSpaceNames) {
		return false
	}
	if len(base.TodoClosed) > 0 && !sameStringMap(base.TodoClosed, src.TodoClosed) {
		return false
	}
	return true
}

// buildWireAndUnifiedRecallState fuses buildWirePoolState and
// buildUnifiedRecallMeta into a single streaming pass over standing and
// baseItems[:baseEnd]. For each curated recall entry, ReadingFromEntriesResolved
// is evaluated once, immediately folded into wirePoolState (interned) and
// formatted into the sparse unifiedRecallMeta, then discarded so transient
// ResolvedReading trees are collected in the young generation instead of being
// pinned across two full-pool traversals.
func buildWireAndUnifiedRecallState(
	st *store.State,
	standing []item,
	baseItems []compactItem,
	baseEnd int,
	promotedIDs map[string]bool,
	wireOpts *WireFoldOptions,
	buildUnified bool,
	recallUOpts exitline.Options,
	effSrc *exitline.ClaimsSource,
	enrichAppSubjects bool,
) (*wirePoolState, *unifiedRecallMeta) {
	if wireOpts == nil && !buildUnified {
		return nil, nil
	}
	if wireOpts == nil {
		return nil, buildUnifiedRecallMetaLazy(st, baseItems[:baseEnd], promotedIDs, nil, recallUOpts, effSrc, enrichAppSubjects)
	}
	if !buildUnified {
		return buildWirePoolState(st, standing, baseItems, baseEnd, promotedIDs, *wireOpts), nil
	}

	if recallUOpts.MaxBytes <= 0 {
		recallUOpts.MaxBytes = MaxText
	}
	if recallUOpts.ReadCache == nil && effSrc != nil && effSrc.ReadCache != nil {
		recallUOpts.ReadCache = effSrc.ReadCache
	}
	hasPairs := effSrc != nil && len(effSrc.Pairs) > 0
	wireBaseEmpty := len(wireOpts.Base.KnownProjects) == 0 && len(wireOpts.Base.MainSpaceNames) == 0 && len(wireOpts.Base.TodoClosed) == 0
	canFuseBase := wireOpts.Reader == nil && wireOpts.Source == effSrc &&
		((effSrc != nil && effSrc.Active() && wireBaseMatchesSource(wireOpts.Base, effSrc)) || wireBaseEmpty)
	canReuseFoldBase := recallUOpts.Session == nil && recallUOpts.FoldForWire == nil && wireOpts.UnifiedLine && strings.TrimSpace(recallUOpts.Now) == strings.TrimSpace(wireOpts.Now)

	ws := newWirePoolState(baseItems, baseEnd)
	intern := newWirePoolInterner()
	personCold := wirePersonColdLookup{st: st}
	defer personCold.close()
	seen := make(map[string]int, len(standing)+baseEnd)
	metaBuilder := newUnifiedMetaBuilder(baseItems[:baseEnd])
	var dupOf map[int]int
	hasPending := false

	evalStandingWireItems(st, standing, seen, *wireOpts, ws, intern, &personCold)

	for i := 0; i < baseEnd; i++ {
		ci := baseItems[i]
		id := ci.id()
		if len(promotedIDs) > 0 && promotedIDs[id] {
			continue
		}
		firstIdx, alreadySeen := seen[id]
		wantWire := id != "" && !alreadySeen
		wantUnified := ci.cx == nil && ci.e != nil
		if wantWire {
			seen[id] = i
		} else if alreadySeen && firstIdx >= 0 && firstIdx < len(ws.baseTriples) && i < len(ws.baseTriples) {
			if prevCode := ws.baseTriples[firstIdx]; prevCode == wireTriplePending {
				if dupOf == nil {
					dupOf = make(map[int]int)
				}
				dupOf[i] = firstIdx
				ws.baseTriples[i] = wireTriplePending
				ws.basePopulated = true
				hasPending = true
			} else if prevCode != wireTripleNone {
				ws.baseTriples[i] = prevCode
				ws.basePopulated = true
			}
		}

		// Evaluate eagerly only items that require pass-scoped cold lookups or a
		// custom caller-supplied WireReader. All hot-ready recall entries stay
		// pending and are resolved lazily in a single fused wire+unified pass on
		// the page that actually visits them (O(limit) instead of O(N) on page 1).
		mustEager := wireOpts.Reader != nil
		if !mustEager {
			if ci.cx == nil && ci.e != nil {
				mustEager = !ci.e.Live() || entryHasUnreadyColdMembers(st, ci.e)
			} else if ci.cx != nil {
				mustEager = len(ci.cx.backingIDs) == 0 || extraHasColdOrUnreadyBacking(st, ci.cx.backingIDs)
			} else {
				mustEager = true
			}
		}
		if !mustEager && (wantWire || wantUnified) {
			if wantWire {
				ws.baseTriples[i] = wireTriplePending
				ws.basePopulated = true
			}
			if wantUnified {
				wireKnownNoSend := !wantWire && (ws.baseTriples[i] == wireTripleNoSend ||
					(alreadySeen && firstIdx == -1 && len(ws.standingIdx) > 0 && ws.standingIdx[id] == wireTripleNoSend))
				if !wireKnownNoSend {
					metaBuilder.ensureSlots()
					metaBuilder.meta.slots[i] = unifiedRecallSlot{flags: unifiedSlotPending}
				}
			}
			hasPending = true
			continue
		}

		if wantWire && wantUnified && canFuseBase && ci.e.Live() {
			live := []*entry.Entry{ci.e}
			rr := memsrcReadingFromEntriesResolved(effSrc, ci.e.ID, live, bindStateClaimsContext(st, wireOpts.Base.claimsContext(ci.e.ID)))
			noSend, rawFold := evalWirePoolItemWithReading(st, ci.e.ID, i, live, rr, *wireOpts, ws, intern)
			if noSend {
				continue
			}
			if isFastPlainUnifiedRecall(ci.e, rr, rawFold, recallUOpts, hasPairs, enrichAppSubjects, canReuseFoldBase, wireOpts.HubReincluded) {
				continue
			}
			useWireFold := canReuseFoldBase && rawFold != nil && (recallUOpts.HubReincluded == wireOpts.HubReincluded || len(rr.Corrections) == 0)
			it := entryToExitItemWithResolvedReading(ci.e, "", "", exitline.Identity{}, rr)
			uOpts := recallUOpts
			if useWireFold {
				folded := *rawFold
				uOpts.FoldForWire = func(_ string, _ settle.ClaimsReading, _ []settle.ClaimsCorrection, _ string, _ bool) settle.WireApplicability {
					return folded
				}
			}
			recordUnifiedRecallEntry(metaBuilder, i, ci.e, it, uOpts, effSrc, hasPairs, enrichAppSubjects)
			continue
		}

		if wantWire {
			var backingIDs []string
			if ci.cx != nil {
				backingIDs = ci.cx.backingIDs
			}
			evalWirePoolItem(st, id, i, ci.e, backingIDs, *wireOpts, ws, intern, &personCold)
		}
		if wantUnified && !ws.isNoSendAt(i, ci.e.ID) {
			it := entryToExitItemWithResolvedSource(ci.e, "", "", exitline.Identity{}, bindStateClaimsContext(st, settle.ClaimsContext{}), effSrc)
			recordUnifiedRecallEntry(metaBuilder, i, ci.e, it, recallUOpts, effSrc, hasPairs, enrichAppSubjects)
		}
	}
	if hasPending {
		detachedEffSrc := detachScopedCachesForBackground(st, effSrc)
		detachedWireOpts := *wireOpts
		if wireOpts.Source == effSrc {
			detachedWireOpts.Source = detachedEffSrc
		} else {
			detachedWireOpts.Source = detachScopedCachesForBackground(st, wireOpts.Source)
		}
		detachedUOpts := recallUOpts
		detachedUOpts.ReadCache = nil
		detachedUOpts.FoldForWire = nil
		fused := &fusedRecallLazy{
			st:                st,
			ws:                ws,
			meta:              metaBuilder.meta,
			wireOpts:          detachedWireOpts,
			effSrc:            detachedEffSrc,
			uOpts:             detachedUOpts,
			hasPairs:          hasPairs,
			enrichAppSubjects: enrichAppSubjects,
			canFuseBase:       canFuseBase,
			canReuseFoldBase:  canReuseFoldBase,
			dupOf:             dupOf,
			intern:            intern,
			suffixIdx:         metaBuilder.suffixIdx,
			projIdx:           metaBuilder.projIdx,
			strIntern:         metaBuilder.strIntern,
		}
		ws.lazy = fused
		metaBuilder.meta.fused = fused
	}
	ws.finish()
	return ws, metaBuilder.finish()
}

// buildWirePoolState evaluates every unique item in a poolRoomView snapshot
// exactly once so multi-page reads and repeated Hub requests share one
// deduplicated audit and one folded table without recounting entries.
func buildWirePoolState(st *store.State, standing []item, baseItems []compactItem, baseEnd int, promotedIDs map[string]bool, opts WireFoldOptions) *wirePoolState {
	if opts.State == nil {
		opts.State = st
	}
	seen := make(map[string]int, len(standing)+baseEnd)
	ws := newWirePoolState(baseItems, baseEnd)
	intern := newWirePoolInterner()
	personCold := wirePersonColdLookup{st: st}
	defer personCold.close()

	evalStandingWireItems(st, standing, seen, opts, ws, intern, &personCold)
	for i := 0; i < baseEnd; i++ {
		ci := baseItems[i]
		id := ci.id()
		if id == "" || (len(promotedIDs) > 0 && promotedIDs[id]) {
			continue
		}
		if firstIdx, dup := seen[id]; dup {
			if firstIdx >= 0 && firstIdx < len(ws.baseTriples) && i < len(ws.baseTriples) {
				if code := ws.baseTriples[firstIdx]; code != wireTripleNone {
					ws.baseTriples[i] = code
					ws.basePopulated = true
				}
			}
			continue
		}
		seen[id] = i
		var backingIDs []string
		if ci.cx != nil {
			backingIDs = ci.cx.backingIDs
		}
		evalWirePoolItem(st, id, i, ci.e, backingIDs, opts, ws, intern, &personCold)
	}
	ws.finish()
	return ws
}

// buildSelfCardWirePoolState evaluates every unique item in a self-card surface + base pool
// snapshot once, producing the same deduplicated audit semantics as buildWirePoolState.
func buildSelfCardWirePoolState(st *store.State, selfCardItems []item, baseItems []compactItem, baseEnd int, skipBase func(string) bool, opts WireFoldOptions) *wirePoolState {
	seen := make(map[string]int, len(selfCardItems)+baseEnd)
	ws := newWirePoolState(baseItems, baseEnd)
	intern := newWirePoolInterner()
	personCold := wirePersonColdLookup{st: st}
	defer personCold.close()

	for _, it := range selfCardItems {
		id := it.id()
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = -1
		var direct *entry.Entry
		if st != nil {
			direct = st.Entries[id]
		}
		evalWirePoolItem(st, id, -1, direct, it.backingIDs, opts, ws, intern, &personCold)
	}
	for i := 0; i < baseEnd; i++ {
		ci := baseItems[i]
		id := ci.id()
		if id == "" || (skipBase != nil && skipBase(id)) {
			continue
		}
		if firstIdx, dup := seen[id]; dup {
			if firstIdx >= 0 && firstIdx < len(ws.baseTriples) && i < len(ws.baseTriples) {
				if code := ws.baseTriples[firstIdx]; code != wireTripleNone {
					ws.baseTriples[i] = code
					ws.basePopulated = true
				}
			}
			continue
		}
		seen[id] = i
		var backingIDs []string
		if ci.cx != nil {
			backingIDs = ci.cx.backingIDs
		}
		evalWirePoolItem(st, id, i, ci.e, backingIDs, opts, ws, intern, &personCold)
	}
	ws.finish()
	return ws
}

func applyWirePoolState(ent Entry, ws *wirePoolState, unifiedLine bool) (Entry, bool) {
	return applyWirePoolStateAt(ent, ws, -1, unifiedLine)
}

func applyWirePoolStateAt(ent Entry, ws *wirePoolState, baseIdx int, unifiedLine bool) (Entry, bool) {
	if ws == nil {
		return ent, true
	}
	code, wa, wd, hasDL := ws.lookupSlot(baseIdx, ent.ID, !unifiedLine)
	if code == wireTripleNoSend {
		return Entry{}, false
	}
	if code == wireTripleNone || code == wireTriplePending {
		return ent, true
	}
	if wa.where != nil {
		ent.Where = cloneWireWhere(*wa.where)
	}
	if wa.who != nil {
		ent.Who = cloneWireWho(*wa.who)
	}
	if wa.when != nil {
		ent.When = cloneWireWhen(*wa.when)
	}
	// When occasions carry differing deadlines (Raw.Deadlines non-empty) on the
	// non-unified path, append the canonical per-place deadlines condition
	// clause so the widest wire `when` block is paired with explicit per-place
	// cutoff dates in ent.Text. Condition clauses are never truncated; only body
	// text is shortened to fit MaxText, and user-grade clause overflow omits the
	// entry whole (already guarded in finalizeFoldedWire and enforced defensively
	// here). UnifiedLine already renders per-group deadlines.
	if !unifiedLine && hasDL && len(wd.deadlines) > 0 {
		if clause := exitline.FormatWireDeadlinesClause(wd.deadlines, ""); clause != "" {
			if !strings.Contains(ent.Text, clause) {
				budget := MaxText - utf8.RuneCountInString(clause)
				if budget <= 0 {
					if wd.userDeadlines {
						return Entry{}, false
					}
				} else {
					ent.Text = clip(ent.Text, budget) + clause
				}
			}
		}
	}
	return ent, true
}

// inspectEntriesClaimsHealth checks persisted Entry.Claims on live backing
// entries for audit counters (group count above WireClaimsGroupSoftLimit and
// unreadable version/seen/rejected/corrupt states). It returns true if any
// backing entry carried a non-nil Claims store.
func inspectEntriesClaimsHealth(st *store.State, entries []*entry.Entry, src *exitline.ClaimsSource, audit *WireApplicabilityAudit) bool {
	if audit == nil {
		return false
	}
	var readable func(*entry.Entry, *entry.Claims) (bool, string)
	if src != nil {
		readable = src.ClaimsReadable
	}
	if readable == nil && st != nil {
		readable = st.ClaimsReadable
	}
	anyClaims := false
	over16 := false
	seenUnreadable := map[string]bool{}
	for _, e := range entries {
		if e == nil || e.Claims == nil {
			continue
		}
		anyClaims = true
		if len(e.Claims.G) > WireClaimsGroupSoftLimit {
			over16 = true
		}
		var ok bool
		var reason string
		if readable != nil {
			ok, reason = readable(e, e.Claims)
		} else {
			ok, reason = e.Claims.ReadableFor(st.EntryEvidence(e))
		}
		if !ok && reason != entry.ClaimsUnreadableAbsent {
			seenUnreadable[reason] = true
		}
	}
	if over16 {
		audit.GroupsOver16++
	}
	for reason := range seenUnreadable {
		audit.addUnreadable(reason)
	}
	return anyClaims
}

func cloneWireWhere(in settle.WireWhere) *settle.WireWhere {
	out := &settle.WireWhere{
		Mode: in.Mode,
	}
	if len(in.Places) > 0 {
		out.Places = slices.Clone(in.Places)
	}
	if len(in.Excluded) > 0 {
		out.Excluded = slices.Clone(in.Excluded)
	}
	if len(in.Reincluded) > 0 {
		out.Reincluded = slices.Clone(in.Reincluded)
	}
	return out
}

func cloneWireWho(in settle.WireWho) *settle.WireWho {
	out := &settle.WireWho{
		Mode: in.Mode,
	}
	if len(in.Executors) > 0 {
		out.Executors = slices.Clone(in.Executors)
	}
	return out
}

func cloneWireWhen(in settle.WireWhen) *settle.WireWhen {
	out := &settle.WireWhen{
		Mode:  in.Mode,
		Start: in.Start,
	}
	if in.End != nil {
		cp := *in.End
		out.End = &cp
	}
	return out
}

// validateWireWhoWhenForHub validates the who and when wire applicability
// dimensions against Hub entry-validation rules (where bounds are validated
// solely by collectWireWhereBoundsIssues and resolveWireWhereIssue):
//   - who: mode in {limited, any, unstated}; len(executors)<=4; each executor
//     in {main, leader, worker, background}.
//   - when: mode in {limited, any, unstated}; start empty or a real calendar
//     date in YYYY, YYYY-MM, or YYYY-MM-DD; when end != nil: end.date empty or
//     a real calendar date, at least one of end.date or end.event set,
//     end.event empty or "todo_closed", and rune counts of end.ref and
//     end.label <= 128.
//
// Each dimension is validated independently and returns deduplicated reason
// codes when any Hub rule fails; empty slices indicate the dimension satisfies
// every Hub entry-validation rule.
func validateWireWhoWhenForHub(who *settle.WireWho, when *settle.WireWhen) (whoReasons, whenReasons []string) {
	appendUnique := func(dst []string, reason string) []string {
		if slices.Contains(dst, reason) {
			return dst
		}
		return append(dst, reason)
	}
	if who != nil {
		if !validWireMode(who.Mode) || len(who.Executors) > wireExecutorsMax {
			whoReasons = appendUnique(whoReasons, WireDegradeWhoBounds)
		}
		for _, role := range who.Executors {
			if !validWireExecutor(role) {
				whoReasons = appendUnique(whoReasons, WireDegradeWhoBounds)
			}
		}
	}
	if when != nil {
		if !validWireMode(when.Mode) || !validWireDate(when.Start) {
			whenReasons = appendUnique(whenReasons, WireDegradeWhenBounds)
		}
		if when.End != nil {
			end := when.End
			if !validWireDate(end.Date) ||
				utf8.RuneCountInString(end.Ref) > wireWhenRefMax ||
				utf8.RuneCountInString(end.Label) > wireWhenLabelMax ||
				(end.Date == "" && end.Event == "") ||
				(end.Event != "" && end.Event != "todo_closed") {
				whenReasons = appendUnique(whenReasons, WireDegradeWhenBounds)
			}
		}
	}
	return whoReasons, whenReasons
}

// normalizeWirePlaceID mirrors Hub place-coordinate normalization: trim
// outer whitespace, collapse inner whitespace runs to a single space, and
// fold to lower case.
func normalizeWirePlaceID(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func hasWireControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// validWirePlaceID matches Hub's opaque MemoryPlaceID rule (placeIDOK and
// memory.schema.json): 1..128 Unicode code points before normalization, at
// least one non-whitespace character, and no Unicode control characters (Cc).
// Leading and trailing whitespace are allowed and emitted verbatim; the hub's
// placeCoord owns normalization. Checking utf8.ValidString is an intentional
// stricter pre-check than Hub's Go placeIDOK: invalid UTF-8 bytes would be
// coerced to U+FFFD by json.Marshal on the wire, whereas rejecting them fails
// conservatively so user-grade exclusions never weaken.
func validWirePlaceID(s string) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > wirePlaceIDMax || strings.TrimSpace(s) == "" {
		return false
	}
	return !hasWireControlChar(s)
}

func validWireMode(m string) bool {
	switch m {
	case settle.WireModeLimited, settle.WireModeAny, settle.WireModeUnstated:
		return true
	default:
		return false
	}
}

func validWirePlaceKind(k string) bool {
	switch k {
	case settle.WirePlaceSystem, settle.WirePlaceSpace, settle.WirePlaceProject, settle.WirePlaceTask:
		return true
	default:
		return false
	}
}

func validWireExecutor(role string) bool {
	switch role {
	case "main", "leader", "worker", "background":
		return true
	default:
		return false
	}
}

func validWireDate(s string) bool {
	if s == "" {
		return true
	}
	if !wireWhenDateRe.MatchString(s) {
		return false
	}
	for _, layout := range []string{"2006-01-02", "2006-01", "2006"} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}
