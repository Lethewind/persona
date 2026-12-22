package memsrc

import (
	"hash/fnv"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ExitReasonLineOverBudget aliases entry.ExitReasonLineOverBudget so callers
// and exit audits share the canonical entry.ExitReason* enum.
const ExitReasonLineOverBudget = entry.ExitReasonLineOverBudget

// mapUnifiedDropReason maps an exitline drop or settle reading hide reason
// onto the canonical entry.ExitReason* enum so exit audits and exits_cli share
// one closed vocabulary.
func mapUnifiedDropReason(reason string) string {
	switch reason {
	case exitline.DropOverBudget:
		return entry.ExitReasonLineOverBudget
	case exitline.DropEmptyBody:
		return entry.ExitReasonEmptyBody
	case string(settle.HideExpired):
		return entry.ExitReasonApplicabilityExpired
	case string(settle.HidePlaceMismatch):
		return entry.ExitReasonPlaceMismatch
	case string(settle.HidePlaceCorrected):
		return entry.ExitReasonPlaceCorrected
	case string(settle.HideActorMismatch):
		return entry.ExitReasonActorMismatch
	case string(settle.HideActorCorrected):
		return entry.ExitReasonActorCorrected
	case string(settle.HideUserRejected):
		return entry.ExitReasonNoGroupUserRejected
	case exitline.DropNoSend:
		return entry.ExitReasonApplicabilityNoSend
	default:
		return entry.ExitReasonApplicabilityNoSend
	}
}

// effectiveUnifiedLineOptions resolves exitline.Options for standing compilation.
// When MaxBytes is unset (0), MaxText (runes) is used; when MaxUTF8Bytes is
// unset (0) and the caller did not set a tighter rune cap, MaxText (UTF-8
// bytes) is also enforced so standing lines stay bounded in wire bytes without
// dropping multi-byte lines that fit within the protocol rune cap.
func effectiveUnifiedLineOptions(opts CompileOptions, asOfDay string) exitline.Options {
	var out exitline.Options
	callerMaxRunes := 0
	if opts.UnifiedLineOptions != nil {
		out = *opts.UnifiedLineOptions
		callerMaxRunes = out.MaxBytes
	}
	if out.Now == "" {
		out.Now = asOfDay
	}
	if out.MaxBytes <= 0 {
		out.MaxBytes = MaxText
	}
	if out.MaxUTF8Bytes <= 0 && (callerMaxRunes <= 0 || callerMaxRunes >= MaxText) {
		out.MaxUTF8Bytes = MaxText
	}
	return out
}

func recallUnifiedLineOptions(asOfDay string, session *settle.SessionFacts) exitline.Options {
	return exitline.Options{
		Session:  session,
		Now:      asOfDay,
		MaxBytes: MaxText,
	}
}

func itemLaneKey(id, lane string) string {
	return lane + "\x1f" + id
}

func candidateBucketPriority(bucket string) int {
	switch bucket {
	case BucketHot:
		return 5
	case BucketGuardrail:
		return 4
	case BucketContract:
		return 3
	case BucketPrinciple:
		return 2
	case BucketProfile:
		return 1
	default:
		return 0
	}
}

// candidateIdentity projects a standing Candidate onto the shared
// exitline.Identity ranking (Hard > Guardrail > Normal; Active > Proposed;
// bucket priority tie-breaker).
func candidateIdentity(c Candidate) exitline.Identity {
	id := exitline.Identity{
		Tier:   exitline.IdentityNormal,
		Status: exitline.StatusActive,
		Bucket: candidateBucketPriority(c.Bucket),
	}
	switch {
	case c.Hard:
		id.Tier = exitline.IdentityHard
	case c.GuardrailExempt || c.Bucket == BucketGuardrail:
		id.Tier = exitline.IdentityGuardrail
	}
	return id
}

// ResidentTextUnified formats an L0 entry through the shared exitline formatter
// using the legacy applicability adapter (settle.ReadEntryClaims with nil stored
// claims until persisted claims are wired).
func ResidentTextUnified(e *entry.Entry, prefix string, ctx settle.ClaimsContext, opts exitline.Options) exitline.LineResult {
	if e == nil {
		return exitline.LineResult{Dropped: true, DropReason: exitline.DropEmptyBody}
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = MaxText
	}
	return exitline.FormatLine(entryToExitItem(e, "", prefix, exitline.Identity{}, ctx), opts)
}

var testFoldHook atomic.Pointer[func()]

func setTestFoldForWireHook(fn func()) func() {
	var next *func()
	if fn != nil {
		f := fn
		next = &f
	}
	prev := testFoldHook.Swap(next)
	return func() {
		testFoldHook.Store(prev)
	}
}

func recordFoldForWire(n int) {
	if n <= 0 {
		return
	}
	fp := testFoldHook.Load()
	if fp != nil && *fp != nil {
		fn := *fp
		for i := 0; i < n; i++ {
			fn()
		}
	}
}

func memsrcFoldForWire(src *exitline.ClaimsSource, cacheID string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, now string, hubReincluded bool) settle.WireApplicability {
	if src != nil && src.ReadCache != nil && cacheID != "" {
		w, hit := src.ReadCache.FoldForWireWithHit(cacheID, r, corrections, now, hubReincluded)
		if !hit {
			recordFoldForWire(1)
		}
		return w
	}
	recordFoldForWire(1)
	return settle.FoldForWire(r, corrections, now, hubReincluded)
}

func wrapFormatLineOpts(opts exitline.Options) exitline.Options {
	if opts.Session != nil || opts.FoldForWire != nil || testFoldHook.Load() == nil {
		return opts
	}
	rc := opts.ReadCache
	opts.FoldForWire = func(id string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, now string, hubReincluded bool) settle.WireApplicability {
		if rc != nil && id != "" {
			w, hit := rc.FoldForWireWithHit(id, r, corrections, now, hubReincluded)
			if !hit {
				recordFoldForWire(1)
			}
			return w
		}
		recordFoldForWire(1)
		return settle.FoldForWire(r, corrections, now, hubReincluded)
	}
	return opts
}

var testReadResolvedHook atomic.Pointer[func(string)]

func setTestReadResolvedHook(fn func(string)) func() {
	var next *func(string)
	if fn != nil {
		f := fn
		next = &f
	}
	prev := testReadResolvedHook.Swap(next)
	return func() {
		testReadResolvedHook.Store(prev)
	}
}

func memsrcReadingFromEntriesResolved(src *exitline.ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext) exitline.ResolvedReading {
	if fp := testReadResolvedHook.Load(); fp != nil && *fp != nil {
		(*fp)(id)
	}
	return exitline.ReadingFromEntriesResolved(src, id, entries, base)
}

var testFormatLineHook atomic.Pointer[func(string)]

func setTestFormatLineHook(fn func(string)) func() {
	var next *func(string)
	if fn != nil {
		f := fn
		next = &f
	}
	prev := testFormatLineHook.Swap(next)
	return func() {
		testFormatLineHook.Store(prev)
	}
}

func memsrcFormatLine(it exitline.Item, opts exitline.Options) exitline.LineResult {
	if fp := testFormatLineHook.Load(); fp != nil && *fp != nil {
		(*fp)(it.ID)
	}
	return exitline.FormatLine(it, wrapFormatLineOpts(opts))
}

func memsrcFormatLines(items []exitline.Item, opts exitline.Options) ([]exitline.LineResult, exitline.AuditStats) {
	return exitline.FormatLines(items, wrapFormatLineOpts(opts))
}

func bindStateClaimsContext(st *store.State, ctx settle.ClaimsContext) settle.ClaimsContext {
	if st == nil || !st.HasLazyEvidence() {
		return ctx
	}
	if ctx.EntryEvidence == nil {
		ctx.EntryEvidence = st.EntryEvidence
	}
	if ctx.EntrySelfFact == nil {
		ctx.EntrySelfFact = st.EntrySelfFact
	}
	if ctx.EntryEvidenceCount == nil {
		ctx.EntryEvidenceCount = st.EntryEvidenceCount
	}
	return ctx
}

func memsrcClaimsSource(st *store.State, src *exitline.ClaimsSource) *exitline.ClaimsSource {
	if st == nil {
		return src
	}
	out := src.WithUncachedLookup(store.EntryLookup(st)).WithHotLookup(store.HotEntryLookup(st))
	if out != nil {
		needKP := len(out.KnownProjects) == 0 && st.Exits != nil && len(st.Exits.Projects) > 0
		needKPSet := (needKP || len(out.KnownProjects) > 0) && !out.KnownProjectSet.ValidFor(out.KnownProjects)
		needMSSet := len(out.MainSpaceNames) > 0 && !out.MainSpaceNameSet.ValidFor(out.MainSpaceNames)
		needReadable := out.ClaimsReadable == nil && st.HasLazyEvidence()
		needEvidence := out.EntryEvidence == nil && st.HasLazyEvidence()
		needSelfFact := out.EntrySelfFact == nil && st.HasLazyEvidence()
		needEvCount := out.EntryEvidenceCount == nil && st.HasLazyEvidence()
		needMS := out.MemberSummaryOf == nil && st.HasLazyMemberSummary()
		needMSMeta := out.MemberSummaryMeta == nil && st.HasLazyMemberSummary()
		if needKP || needKPSet || needMSSet || needReadable || needEvidence || needSelfFact || needEvCount || needMS || needMSMeta {
			cp := *out
			if needKP {
				cp.KnownProjects = settle.KnownProjectsFromKB(st.Exits.Projects)
			}
			if len(cp.KnownProjects) > 0 && !cp.KnownProjectSet.ValidFor(cp.KnownProjects) {
				cp.KnownProjectSet = settle.BindKnownProjectSet(cp.KnownProjects)
			}
			if len(cp.MainSpaceNames) > 0 && !cp.MainSpaceNameSet.ValidFor(cp.MainSpaceNames) {
				cp.MainSpaceNameSet = settle.BindMainSpaceNameSet(cp.MainSpaceNames)
			}
			if needReadable {
				cp.ClaimsReadable = st.ClaimsReadable
			}
			if needEvidence {
				cp.EntryEvidence = st.EntryEvidence
			}
			if needSelfFact {
				cp.EntrySelfFact = st.EntrySelfFact
			}
			if needEvCount {
				cp.EntryEvidenceCount = st.EntryEvidenceCount
			}
			if needMS {
				cp.MemberSummaryOf = st.MemberSummaryOf
			}
			if needMSMeta {
				cp.MemberSummaryMeta = st.EntryColdClaimsMeta
			}
			out = &cp
		}
	}
	return out
}

// withScopedReadCaches attaches a pass-scoped container ClaimsReadCache (when
// claims_read=on) and a pass-scoped EntryLookupCache (when st has an unloaded
// cold tier and the caller did not supply an explicit custom Lookup) onto a
// shallow copy of the resolved ClaimsSource without mutating the caller's
// ClaimsSource or leaking caches into long-lived pool structures. Callers must
// defer the returned cleanup function.
func withScopedReadCaches(st *store.State, src *exitline.ClaimsSource) (*exitline.ClaimsSource, func()) {
	return withScopedReadCachesForMode(st, src, st != nil && st.HasColdStore())
}

func withScopedReadCachesForSize(st *store.State, src *exitline.ClaimsSource, _ int) (*exitline.ClaimsSource, func()) {
	return withScopedReadCachesForMode(st, src, st != nil && st.HasColdStore())
}

// withScopedReadCachesForMode decouples EntryLookupCache lease attachment from
// ClaimsReadCache: whenever st has a cold tier and needColdLookup (unifiedLine
// or wireBacking) or claims_read=on is active (including claims_read=shadow or
// fail-closed off under applicability or wire applicability), a shared
// ref-counted EntryLookupCache is mounted and released on defer, while
// ClaimsReadCache is attached only when claims_read=on and bounded to a small
// container LRU.
func withScopedReadCachesForMode(st *store.State, src *exitline.ClaimsSource, needColdLookup bool) (*exitline.ClaimsSource, func()) {
	eff := memsrcClaimsSource(st, src)
	claimsActive := eff != nil && eff.Active()
	if !needColdLookup && !claimsActive {
		return eff, func() {}
	}
	needReadCache := claimsActive && eff.ReadCache == nil
	needLookupCache := st != nil && st.HasColdStore() && (src == nil || src.Lookup == nil || src.LookupUncached)
	if !needReadCache && !needLookupCache {
		return eff, func() {}
	}
	var cp exitline.ClaimsSource
	if eff != nil {
		cp = *eff
	} else {
		cp = exitline.ClaimsSource{
			Mode:    exitline.ClaimsReadOff,
			GroupOf: settle.DefaultCorrectionGroupID,
		}
	}
	if cp.HotLookup == nil && st != nil {
		cp.HotLookup = store.HotEntryLookup(st)
	}
	if st != nil && st.HasLazyMemberSummary() {
		if cp.MemberSummaryOf == nil {
			cp.MemberSummaryOf = st.MemberSummaryOf
		}
		if cp.MemberSummaryMeta == nil {
			cp.MemberSummaryMeta = st.EntryColdClaimsMeta
		}
	}
	var rc *exitline.ClaimsReadCache
	if needReadCache {
		rc = exitline.NewContainerClaimsReadCache(exitline.DefaultClaimsReadCacheMaxEntries)
		cp.ReadCache = rc
	}
	var releaseLC func()
	if needLookupCache {
		var lc *store.EntryLookupCache
		lc, releaseLC = store.AcquireScopedEntryLookupCache(st)
		cp.Lookup = lc.Func()
		cp.LookupUncached = false
		cp.LookupScoped = true
	}
	return &cp, func() {
		if rc != nil {
			rc.Clear()
		}
		if releaseLC != nil {
			releaseLC()
		}
	}
}

// detachScopedLookupForBackground strips only caller-owned LookupScoped
// EntryLookupCache bindings while keeping a caller-retained bounded
// ClaimsReadCache attached so multi-phase cold builds share one read cache
// without borrowing OS cold-FD leases across caller cancellation.
func detachScopedLookupForBackground(st *store.State, src *exitline.ClaimsSource) *exitline.ClaimsSource {
	if src == nil || !src.LookupScoped {
		return src
	}
	cp := *src
	if cp.HotLookup == nil && st != nil {
		cp.HotLookup = store.HotEntryLookup(st)
	}
	if st != nil && st.HasLazyMemberSummary() {
		if cp.MemberSummaryOf == nil {
			cp.MemberSummaryOf = st.MemberSummaryOf
		}
		if cp.MemberSummaryMeta == nil {
			cp.MemberSummaryMeta = st.EntryColdClaimsMeta
		}
	}
	cp.Lookup = store.EntryLookup(st)
	cp.LookupUncached = cp.Lookup != nil
	cp.LookupScoped = false
	return &cp
}

// detachScopedCachesForBackground strips caller-owned pass-scoped ReadCache and
// LookupScoped EntryLookupCache bindings from src so a detached singleflight
// background build acquires and releases its own independent lease lifecycle
// even if the initiating caller cancels its context early.
func detachScopedCachesForBackground(st *store.State, src *exitline.ClaimsSource) *exitline.ClaimsSource {
	if src == nil {
		return nil
	}
	if src.ReadCache == nil && !src.LookupScoped {
		return src
	}
	cp := *src
	cp.ReadCache = nil
	if cp.HotLookup == nil && st != nil {
		cp.HotLookup = store.HotEntryLookup(st)
	}
	if st != nil && st.HasLazyMemberSummary() {
		if cp.MemberSummaryOf == nil {
			cp.MemberSummaryOf = st.MemberSummaryOf
		}
		if cp.MemberSummaryMeta == nil {
			cp.MemberSummaryMeta = st.EntryColdClaimsMeta
		}
	}
	if cp.LookupScoped {
		cp.Lookup = store.EntryLookup(st)
		cp.LookupUncached = cp.Lookup != nil
		cp.LookupScoped = false
	}
	return &cp
}

func lookupFromSource(st *store.State, src *exitline.ClaimsSource) func(string) *entry.Entry {
	if src != nil && src.Lookup != nil {
		return src.Lookup
	}
	return store.EntryLookup(st)
}

func isAlreadyCleanPlainText(s string) bool {
	n := len(s)
	if n == 0 {
		return false
	}
	prevSpace := true
	for i := 0; i < n; {
		b := s[i]
		if b < 0x80 {
			if b == ' ' {
				if prevSpace {
					return false
				}
				prevSpace = true
			} else if b == '\t' || b == '\n' || b == '\v' || b == '\f' || b == '\r' {
				return false
			} else {
				prevSpace = false
			}
			i++
			continue
		}
		if b == 0xC2 || b == 0xE1 || b == 0xE2 || b == 0xE3 {
			r, sz := utf8.DecodeRuneInString(s[i:])
			if unicode.IsSpace(r) {
				return false
			}
			prevSpace = false
			i += sz
			continue
		}
		prevSpace = false
		i++
	}
	return !prevSpace
}

func cleanPlainWhitespace(s string) string {
	if s == "" {
		return ""
	}
	if isAlreadyCleanPlainText(s) {
		return s
	}
	return strings.Join(strings.Fields(s), " ")
}

func hasNonPunctWordChar(s string) bool {
	for i := 0; i < len(s); {
		b := s[i]
		if b < 0x80 {
			if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
				return true
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
		i += sz
	}
	return false
}

func entryBasePlainBody(e *entry.Entry) string {
	if e == nil {
		return ""
	}
	line := strings.TrimSpace(recall.Head(e))
	sit := strings.TrimSpace(e.Situation)
	if p := e.Principle(); p != "" && entry.KindOf(e) == entry.KindUnderstanding && e.User == nil && e.Facet != entry.Persona {
		ex := strings.TrimSpace(e.Choice)
		if sit != "" && ex != "" {
			ex = sit + "：" + ex
		}
		if ex == "" {
			ex = line
		}
		line = "原则：" + strings.TrimRight(p, "。.") + "（如 " + strings.TrimRight(ex, "。.") + "）"
	}
	return cleanPlainWhitespace(StripStandingTag(line))
}

func entryToExitItem(e *entry.Entry, lane, prefix string, identity exitline.Identity, ctx settle.ClaimsContext) exitline.Item {
	return entryToExitItemWithSource(nil, e, lane, prefix, identity, ctx, nil)
}

func entryToExitItemWithSource(st *store.State, e *entry.Entry, lane, prefix string, identity exitline.Identity, ctx settle.ClaimsContext, src *exitline.ClaimsSource) exitline.Item {
	return entryToExitItemWithResolvedSource(e, lane, prefix, identity, bindStateClaimsContext(st, ctx), memsrcClaimsSource(st, src))
}

func entryToExitItemWithResolvedSource(e *entry.Entry, lane, prefix string, identity exitline.Identity, ctx settle.ClaimsContext, effSrc *exitline.ClaimsSource) exitline.Item {
	res := exitline.ReadingFromEntriesResolved(effSrc, e.ID, []*entry.Entry{e}, ctx)
	return entryToExitItemWithResolvedReading(e, lane, prefix, identity, res)
}

func entryToExitItemWithResolvedReading(e *entry.Entry, lane, prefix string, identity exitline.Identity, res exitline.ResolvedReading) exitline.Item {
	line := strings.TrimSpace(recall.Head(e))
	sit := strings.TrimSpace(e.Situation)
	if p := e.Principle(); p != "" && entry.KindOf(e) == entry.KindUnderstanding && e.User == nil && e.Facet != entry.Persona {
		ex := strings.TrimSpace(e.Choice)
		if sit != "" && ex != "" {
			ex = sit + "：" + ex
			sit = ""
		}
		if ex == "" {
			ex = line
		}
		line = "原则：" + strings.TrimRight(p, "。.") + "（如 " + strings.TrimRight(ex, "。.") + "）"
	}
	exc := strings.TrimSpace(e.Exception)
	if e.User != nil || (e.Export != nil && e.Export.User != "") {
		exc = ""
	}
	return exitline.Item{
		ID:                   e.ID,
		Lane:                 lane,
		Identity:             identity,
		Prefix:               prefix,
		Body:                 StripStandingTag(line),
		Situation:            sit,
		Exception:            exc,
		Reading:              &res.Reading,
		Corrections:          res.Corrections,
		IsSynthesizedCarrier: false,
		ProtectedCore:        e.Pinned,
		IsConfirmedHard:      false,
	}
}

func backingEntriesOf(st *store.State, ids []string) []*entry.Entry {
	return backingEntriesOfWithLookup(st, ids, nil)
}

func coldClaimMembersHaveCycle(ms []entry.ColdClaimMember) bool {
	for i := range ms {
		if ms[i].CycleRef || (len(ms[i].Members) > 0 && coldClaimMembersHaveCycle(ms[i].Members)) {
			return true
		}
	}
	return false
}

func backingEntriesOfWithLookup(st *store.State, ids []string, lookup func(string) *entry.Entry) []*entry.Entry {
	if st == nil || len(ids) == 0 {
		return nil
	}
	if lookup == nil {
		lookup = store.EntryLookup(st)
	}
	// Pre-collect non-hot descendant IDs already covered by live, cycle-free
	// hot containers in ids whose MemberSummary.ColdClaims projection is ready,
	// avoiding redundant cold segment reads for descendants that downstream
	// ContractTopEntriesWithHotLookup contracts away.
	var coveredCold map[string]bool
	if len(ids) > 1 && st.HasColdStore() {
		var markColdDescendants func(ms []entry.ColdClaimMember)
		markColdDescendants = func(ms []entry.ColdClaimMember) {
			for i := range ms {
				cm := &ms[i]
				if ref := strings.TrimSpace(cm.MemberRefID()); ref != "" && st.Entries[ref] == nil {
					coveredCold[ref] = true
				}
				if cid := strings.TrimSpace(cm.ID); cid != "" && st.Entries[cid] == nil {
					coveredCold[cid] = true
				}
				if len(cm.Members) > 0 {
					markColdDescendants(cm.Members)
				}
			}
		}
		for _, rawID := range ids {
			id := strings.TrimSpace(rawID)
			if id == "" {
				continue
			}
			he := st.Entries[id]
			if he == nil || !he.Live() || !st.EntryColdClaimsReady(he) {
				continue
			}
			hms := st.MemberSummaryOf(he)
			if hms == nil || coldClaimMembersHaveCycle(hms.ColdClaims) {
				continue
			}
			for _, rawMid := range he.Members {
				mid := strings.TrimSpace(rawMid)
				if mid != "" && st.Entries[mid] == nil {
					if coveredCold == nil {
						coveredCold = make(map[string]bool, len(he.Members))
					}
					coveredCold[mid] = true
				}
			}
			if len(hms.ColdClaims) > 0 {
				if coveredCold == nil {
					coveredCold = make(map[string]bool, len(hms.ColdClaims))
				}
				markColdDescendants(hms.ColdClaims)
			}
		}
	}
	out := make([]*entry.Entry, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if coveredCold[id] {
			continue
		}
		if e := lookup(id); e != nil && e.Live() {
			out = append(out, e)
		}
	}
	return out
}

func ledgerItemIdentity(r entry.ResidentLedgerItem, bucket string) exitline.Identity {
	id := exitline.Identity{
		Tier:   exitline.IdentityNormal,
		Status: exitline.StatusOther,
		Bucket: candidateBucketPriority(bucket),
	}
	status := strings.ToLower(strings.TrimSpace(r.Status))
	kind := strings.ToLower(strings.TrimSpace(r.Kind))
	switch {
	case status == entry.LedgerStatusHard:
		id.Tier = exitline.IdentityHard
	case r.GuardrailExempt || kind == entry.LedgerKindGuardrail || bucket == BucketGuardrail:
		id.Tier = exitline.IdentityGuardrail
	}
	switch status {
	case entry.LedgerStatusHard, entry.LedgerStatusActive:
		id.Status = exitline.StatusActive
	case entry.LedgerStatusProposed:
		id.Status = exitline.StatusProposed
	}
	return id
}

func ledgerItemToExitItem(st *store.State, id, lane, prefix string, r entry.ResidentLedgerItem, coveredIDs []string, ctx settle.ClaimsContext) exitline.Item {
	return ledgerItemToExitItemWithSource(st, id, lane, prefix, r, coveredIDs, ctx, nil)
}

func ledgerItemToExitItemWithSource(st *store.State, id, lane, prefix string, r entry.ResidentLedgerItem, coveredIDs []string, ctx settle.ClaimsContext, src *exitline.ClaimsSource) exitline.Item {
	return ledgerItemToExitItemWithResolvedSource(st, id, lane, prefix, r, coveredIDs, ctx, memsrcClaimsSource(st, src))
}

func ledgerItemToExitItemWithResolvedSource(st *store.State, id, lane, prefix string, r entry.ResidentLedgerItem, coveredIDs []string, ctx settle.ClaimsContext, effSrc *exitline.ClaimsSource) exitline.Item {
	body := r.CanonicalText()
	item := exitline.Item{
		ID:                   id,
		Lane:                 lane,
		Identity:             ledgerItemIdentity(r, lane),
		Prefix:               prefix,
		Body:                 StripStandingTag(body),
		Exception:            strings.TrimSpace(r.Exception),
		Poles:                ledgerItemPoles(r.Poles),
		IsSynthesizedCarrier: true,
		ProtectedCore:        r.Status == entry.LedgerStatusHard || r.Kind == entry.LedgerKindGuardrail,
		IsConfirmedHard:      r.IsConfirmedHard(),
	}
	if backing := backingEntriesOfWithLookup(st, coveredIDs, lookupFromSource(st, effSrc)); len(backing) > 0 {
		res := exitline.ReadingFromEntriesResolved(effSrc, id, backing, bindStateClaimsContext(st, ctx))
		item.Reading = &res.Reading
		item.Corrections = res.Corrections
	} else if sc := exitline.HumanScopeLabel(r.Scope); sc != "" {
		item.Situation = sc
	}
	return item
}

func ledgerItemPoles(ps []entry.LedgerPole) []exitline.Pole {
	var out []exitline.Pole
	for _, p := range ps {
		w, c := strings.TrimSpace(p.When), strings.TrimSpace(p.Choice)
		if w != "" && c != "" {
			out = append(out, exitline.Pole{Context: w, Choice: c})
		}
	}
	return out
}

func portraitClaimToExitItem(st *store.State, id, lane, prefix string, cl entry.PortraitExportClaim, evidenceIDs []string, ctx settle.ClaimsContext) exitline.Item {
	return portraitClaimToExitItemWithSource(st, id, lane, prefix, cl, evidenceIDs, ctx, nil)
}

func portraitClaimToExitItemWithSource(st *store.State, id, lane, prefix string, cl entry.PortraitExportClaim, evidenceIDs []string, ctx settle.ClaimsContext, src *exitline.ClaimsSource) exitline.Item {
	return portraitClaimToExitItemWithResolvedSource(st, id, lane, prefix, cl, evidenceIDs, ctx, memsrcClaimsSource(st, src))
}

func portraitClaimToExitItemWithResolvedSource(st *store.State, id, lane, prefix string, cl entry.PortraitExportClaim, evidenceIDs []string, ctx settle.ClaimsContext, effSrc *exitline.ClaimsSource) exitline.Item {
	ident := exitline.Identity{
		Tier:   exitline.IdentityNormal,
		Status: exitline.StatusActive,
		Bucket: candidateBucketPriority(lane),
	}
	if cl.GuardrailExempt || lane == BucketGuardrail {
		ident.Tier = exitline.IdentityGuardrail
	}
	if strings.EqualFold(strings.TrimSpace(cl.Status), entry.PortraitStatusProposed) {
		ident.Status = exitline.StatusProposed
	}
	item := exitline.Item{
		ID:                   id,
		Lane:                 lane,
		Identity:             ident,
		Prefix:               prefix,
		Body:                 StripStandingTag(strings.TrimSpace(cl.Text)),
		IsSynthesizedCarrier: true,
		ProtectedCore:        (lane == BucketGuardrail && cl.Status == entry.PortraitStatusConfirmed) || cl.Dimension == entry.PortraitDimIdentityStage,
		IsConfirmedHard:      false,
	}
	if backing := backingEntriesOfWithLookup(st, evidenceIDs, lookupFromSource(st, effSrc)); len(backing) > 0 {
		res := exitline.ReadingFromEntriesResolved(effSrc, id, backing, bindStateClaimsContext(st, ctx))
		item.Reading = &res.Reading
		item.Corrections = res.Corrections
	}
	return item
}

func overviewExtraToExitItem(st *store.State, id, lane, prefix string, x Extra, coveredIDs []string, ctx settle.ClaimsContext) exitline.Item {
	return overviewExtraToExitItemWithSource(st, id, lane, prefix, x, coveredIDs, ctx, nil)
}

func overviewExtraToExitItemWithSource(st *store.State, id, lane, prefix string, x Extra, coveredIDs []string, ctx settle.ClaimsContext, src *exitline.ClaimsSource) exitline.Item {
	return overviewExtraToExitItemWithResolvedSource(st, id, lane, prefix, x, coveredIDs, ctx, memsrcClaimsSource(st, src))
}

func overviewExtraToExitItemWithResolvedSource(st *store.State, id, lane, prefix string, x Extra, coveredIDs []string, ctx settle.ClaimsContext, effSrc *exitline.ClaimsSource) exitline.Item {
	ident := exitline.Identity{
		Tier:   exitline.IdentityNormal,
		Status: exitline.StatusActive,
		Bucket: candidateBucketPriority(lane),
	}
	switch {
	case x.Hard:
		ident.Tier = exitline.IdentityHard
	case x.GuardrailExempt || lane == BucketGuardrail:
		ident.Tier = exitline.IdentityGuardrail
	}
	body := strings.TrimSpace(x.Body)
	if body == "" {
		body = strings.TrimSpace(x.Entry.Text)
	}
	sit := strings.TrimSpace(x.Situation)
	exc := strings.TrimSpace(x.Exception)
	poles := slices.Clone(x.Poles)
	if exc == "" && len(poles) == 0 && strings.TrimSpace(x.Suffix) != "" {
		exc, poles = splitLegacyOverviewSuffix(x.Suffix)
	}
	item := exitline.Item{
		ID:                   id,
		Lane:                 lane,
		Identity:             ident,
		Prefix:               prefix,
		Body:                 StripStandingTag(body),
		Situation:            sit,
		Exception:            exc,
		Poles:                poles,
		IsSynthesizedCarrier: true,
		ProtectedCore:        x.Hard || x.GuardrailExempt,
		IsConfirmedHard:      false,
	}
	if backing := backingEntriesOfWithLookup(st, coveredIDs, lookupFromSource(st, effSrc)); len(backing) > 0 {
		res := exitline.ReadingFromEntriesResolved(effSrc, id, backing, bindStateClaimsContext(st, ctx))
		item.Reading = &res.Reading
		item.Corrections = res.Corrections
	}
	return item
}

// splitLegacyOverviewSuffix recovers an exception or pole pair from a legacy
// overview suffix ("（例外：...）" / "（两端：...）") when raw fields are absent.
func splitLegacyOverviewSuffix(suffix string) (string, []exitline.Pole) {
	s := strings.TrimSpace(suffix)
	if s == "" {
		return "", nil
	}
	if strings.HasPrefix(s, "（例外：") && strings.HasSuffix(s, "）") {
		inner := strings.TrimSuffix(strings.TrimPrefix(s, "（例外："), "）")
		return strings.TrimSpace(inner), nil
	}
	if strings.HasPrefix(s, "（两端：") && strings.HasSuffix(s, "）") {
		inner := strings.TrimSuffix(strings.TrimPrefix(s, "（两端："), "）")
		var poles []exitline.Pole
		for _, part := range strings.Split(inner, "；") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			for _, sep := range []string{"时→", "时，", "→"} {
				if idx := strings.Index(part, sep); idx > 0 {
					ctx := strings.TrimSpace(part[:idx])
					ch := strings.TrimSpace(part[idx+len(sep):])
					if ctx != "" && ch != "" {
						poles = append(poles, exitline.Pole{Context: ctx, Choice: ch})
					}
					break
				}
			}
		}
		if len(poles) > 0 {
			return "", poles
		}
	}
	return "", nil
}

func formatOverviewRecallUnified(st *store.State, x Extra, opts exitline.Options) (string, bool) {
	return formatOverviewRecallUnifiedWithSource(st, x, opts, nil)
}

func formatOverviewRecallUnifiedWithSource(st *store.State, x Extra, opts exitline.Options, src *exitline.ClaimsSource) (string, bool) {
	return formatOverviewRecallUnifiedWithResolvedSource(st, x, opts, memsrcClaimsSource(st, src))
}

func formatOverviewRecallUnifiedWithResolvedSource(st *store.State, x Extra, opts exitline.Options, effSrc *exitline.ClaimsSource) (string, bool) {
	if strings.TrimSpace(x.Body) == "" && strings.TrimSpace(x.Entry.Text) == "" {
		return "", false
	}
	if opts.ReadCache == nil && effSrc != nil && effSrc.ReadCache != nil {
		opts.ReadCache = effSrc.ReadCache
	}
	rawIDs := mergeUniqueStrings(x.CoveredIDs, x.Evidence)
	covIDs := expandLineageIDs(st, rawIDs)
	itemBacking := covIDs
	if effSrc.Active() {
		itemBacking = normalizeLineageIDsForClaims(st, rawIDs)
	}
	it := overviewExtraToExitItemWithResolvedSource(st, x.Entry.ID, "", x.Prefix, x, itemBacking, settle.ClaimsContext{}, effSrc)
	if effSrc != nil && len(effSrc.Pairs) > 0 {
		it.SideBySideNote = effSrc.SideBySideNoteFor(x.Entry.ID, covIDs, opts.Lang)
	}
	res := memsrcFormatLine(it, opts)
	if res.Dropped || res.Text == "" {
		return "", false
	}
	return res.Text, true
}

func formatLedgerRecallUnified(st *store.State, id string, r entry.ResidentLedgerItem, opts exitline.Options) (string, bool) {
	return formatLedgerRecallUnifiedWithSource(st, id, r, opts, nil)
}

func formatLedgerRecallUnifiedWithSource(st *store.State, id string, r entry.ResidentLedgerItem, opts exitline.Options, src *exitline.ClaimsSource) (string, bool) {
	txt, _, ok := formatLedgerRecallUnifiedReading(st, id, r, opts, src)
	return txt, ok
}

func formatLedgerRecallUnifiedReading(st *store.State, id string, r entry.ResidentLedgerItem, opts exitline.Options, src *exitline.ClaimsSource) (string, *settle.ClaimsReading, bool) {
	return formatLedgerRecallUnifiedReadingResolved(st, id, r, opts, memsrcClaimsSource(st, src))
}

func formatLedgerRecallUnifiedReadingResolved(st *store.State, id string, r entry.ResidentLedgerItem, opts exitline.Options, effSrc *exitline.ClaimsSource) (string, *settle.ClaimsReading, bool) {
	if opts.ReadCache == nil && effSrc != nil && effSrc.ReadCache != nil {
		opts.ReadCache = effSrc.ReadCache
	}
	covIDs := expandLineageIDs(st, r.CoveredIDs)
	itemBacking := covIDs
	if effSrc.Active() {
		itemBacking = normalizeLineageIDsForClaims(st, r.CoveredIDs)
	}
	it := ledgerItemToExitItemWithResolvedSource(st, id, "", "", r, itemBacking, settle.ClaimsContext{}, effSrc)
	if effSrc != nil && len(effSrc.Pairs) > 0 {
		it.SideBySideNote = effSrc.SideBySideNoteFor(id, covIDs, opts.Lang)
	}
	res := memsrcFormatLine(it, opts)
	if res.Dropped || res.Text == "" {
		return "", nil, false
	}
	logHardLineProtectedTrimmed(res)
	return res.Text, it.Reading, true
}

func logHardLineProtectedTrimmed(res exitline.LineResult) {
	if !res.HardLineProtectedTrimmed || strings.TrimSpace(res.ID) == "" {
		return
	}
	isHard := res.Identity.Tier == exitline.IdentityHard
	log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
		Layer:      "memsrc",
		ID:         res.ID,
		Op:         "hard_line_protected_trimmed",
		HardBefore: isHard,
		HardAfter:  isHard,
		Reason:     "protected_clauses_exceed_4096",
	}))
}

func formatPortraitClaimRecallUnified(st *store.State, cl entry.PortraitExportClaim, opts exitline.Options) (string, bool) {
	return formatPortraitClaimRecallUnifiedWithSource(st, cl, opts, nil)
}

func formatPortraitClaimRecallUnifiedWithSource(st *store.State, cl entry.PortraitExportClaim, opts exitline.Options, src *exitline.ClaimsSource) (string, bool) {
	return formatPortraitClaimRecallUnifiedWithResolvedSource(st, cl, opts, memsrcClaimsSource(st, src))
}

func formatPortraitClaimRecallUnifiedWithResolvedSource(st *store.State, cl entry.PortraitExportClaim, opts exitline.Options, effSrc *exitline.ClaimsSource) (string, bool) {
	if opts.ReadCache == nil && effSrc != nil && effSrc.ReadCache != nil {
		opts.ReadCache = effSrc.ReadCache
	}
	evIDs := expandLineageIDs(st, cl.EvidenceIDs)
	itemBacking := evIDs
	if effSrc.Active() {
		itemBacking = normalizeLineageIDsForClaims(st, cl.EvidenceIDs)
	}
	it := portraitClaimToExitItemWithResolvedSource(st, cl.ID, "", "", cl, itemBacking, settle.ClaimsContext{}, effSrc)
	res := memsrcFormatLine(it, opts)
	if res.Dropped || res.Text == "" {
		return "", false
	}
	return res.Text, true
}

// unifiedRecallEntryMeta holds the unpacked delta between an entry's plain
// in-memory body (entryBasePlainBody) and its unified-line formatted
// representation, plus any project subjects derived from its applicability
// reading. Retained storage uses the compact pointer-free slot table on
// unifiedRecallMeta.
type unifiedRecallEntryMeta struct {
	dropped      bool
	suffix       string
	overrideText string
	extraBare    []string
	extraScoped  []string
}

const (
	unifiedSlotDropped        uint8 = 1 << 0
	unifiedSlotOverride       uint8 = 1 << 1
	unifiedSlotPending        uint8 = 1 << 2
	unifiedSlotUseWireFold    uint8 = 1 << 3
	unifiedSlotUseWireBase    uint8 = 1 << 4
	unifiedSlotUniversalPlace uint8 = 1 << 5
)

// unifiedRecallSlot is a 12-byte, pointer-free descriptor parallel to
// unifiedRecallMeta.baseRef (zero GC scan pointers):
//   - suffixIdx == 0 means no suffix; otherwise suffixes[suffixIdx-1]
//   - projIdx == 0 means no extra project subjects; otherwise projSets[projIdx-1]
//   - flags marks dropped items, sparse non-prefix override texts, and
//     per-page lazily evaluated entries (unifiedSlotPending).
type unifiedRecallSlot struct {
	suffixIdx uint32
	projIdx   uint32
	flags     uint8
}

// unifiedLazyContext holds lightweight, cache-detached read-only state needed
// to resolve unifiedSlotPending recall entries lazily on demand when a page
// actually emits them (200 items/page instead of eagerly formatting 20K+ items
// during page 1 pool construction).
type unifiedLazyContext struct {
	st                *store.State
	opts              exitline.Options
	effSrc            *exitline.ClaimsSource
	hasPairs          bool
	enrichAppSubjects bool
	wireState         *wirePoolState
	wireBase          WireReadingBase
	canFuseBase       bool
	pendingRawFolds   map[int32]settle.WireApplicability

	// Intern tables owned under unifiedRecallMeta.lazyMu for lazily resolved slots.
	suffixIdx map[string]uint32
	projIdx   map[string]uint32
	strIntern map[string]string
}

// unifiedRecallMeta is a compact table attached to a cached poolRoomView when
// unified-line formatting is active. Plain entries resolve in O(1) without
// formatting; conditional or complex recall entries marked unifiedSlotPending
// are formatted lazily per page and memoized into slots under lazyMu without
// retaining pass-scoped caches or open cold file handles.
type unifiedRecallMeta struct {
	slots     []unifiedRecallSlot
	baseRef   []compactItem
	suffixes  []string
	projSets  [][]string
	overrides map[int32]string

	lazyMu sync.Mutex
	lazy   *unifiedLazyContext
	fused  *fusedRecallLazy
}

type unifiedMetaBuilder struct {
	meta      *unifiedRecallMeta
	items     []compactItem
	suffixIdx map[string]uint32
	projIdx   map[string]uint32
	strIntern map[string]string
}

func newUnifiedMetaBuilder(items []compactItem) *unifiedMetaBuilder {
	return &unifiedMetaBuilder{
		meta:  &unifiedRecallMeta{},
		items: items,
	}
}

func (b *unifiedMetaBuilder) ensureSlots() {
	if b.meta.slots == nil && len(b.items) > 0 {
		b.meta.slots = make([]unifiedRecallSlot, len(b.items))
		b.meta.baseRef = b.items
	}
}

func (b *unifiedMetaBuilder) internStr(s string) string {
	if s == "" {
		return ""
	}
	if existing, ok := b.strIntern[s]; ok {
		return existing
	}
	if b.strIntern == nil {
		b.strIntern = make(map[string]string, 32)
	}
	cp := strings.Clone(s)
	b.strIntern[cp] = cp
	return cp
}

func (b *unifiedMetaBuilder) internSuffix(s string) uint32 {
	if s == "" {
		return 0
	}
	if idx, ok := b.suffixIdx[s]; ok {
		return idx
	}
	if b.suffixIdx == nil {
		b.suffixIdx = make(map[string]uint32, 64)
	}
	cp := strings.Clone(s)
	b.meta.suffixes = append(b.meta.suffixes, cp)
	idx := uint32(len(b.meta.suffixes))
	b.suffixIdx[cp] = idx
	return idx
}

func (b *unifiedMetaBuilder) internProjSet(bare []string) uint32 {
	if len(bare) == 0 {
		return 0
	}
	key := lengthPrefixedStringsKey(bare)
	if idx, ok := b.projIdx[key]; ok {
		return idx
	}
	if b.projIdx == nil {
		b.projIdx = make(map[string]uint32, 32)
	}
	interned := make([]string, len(bare))
	for i, p := range bare {
		interned[i] = b.internStr(p)
	}
	interned = interned[:len(interned):len(interned)]
	b.meta.projSets = append(b.meta.projSets, interned)
	idx := uint32(len(b.meta.projSets))
	b.projIdx[key] = idx
	return idx
}

func (b *unifiedMetaBuilder) finish() *unifiedRecallMeta {
	if b == nil || b.meta == nil {
		return &unifiedRecallMeta{}
	}
	m := b.meta
	if m.lazy == nil && m.fused == nil {
		if len(m.suffixes) > 0 {
			m.suffixes = slices.Clip(m.suffixes)
		}
		if len(m.projSets) > 0 {
			m.projSets = slices.Clip(m.projSets)
		}
	}
	if m.lazy != nil {
		m.lazy.suffixIdx = b.suffixIdx
		m.lazy.projIdx = b.projIdx
		m.lazy.strIntern = b.strIntern
	}
	return m
}

func (b *unifiedMetaBuilder) markPending(idx int, useWireBase, useWireFold bool, rawFold *settle.WireApplicability, ws *wirePoolState, id string) {
	if idx < 0 || idx >= len(b.items) {
		return
	}
	b.ensureSlots()
	flags := unifiedSlotPending
	if useWireBase {
		flags |= unifiedSlotUseWireBase
	}
	if useWireFold && rawFold != nil {
		flags |= unifiedSlotUseWireFold
		if b.meta.lazy != nil && !rawFoldCanReconstructFromPalette(ws, idx, id, *rawFold) {
			if b.meta.lazy.pendingRawFolds == nil {
				b.meta.lazy.pendingRawFolds = make(map[int32]settle.WireApplicability, 16)
			}
			b.meta.lazy.pendingRawFolds[int32(idx)] = *rawFold
		}
	}
	b.meta.slots[idx] = unifiedRecallSlot{flags: flags}
}

func wireWhenEqual(a, b settle.WireWhen) bool {
	if a.Mode != b.Mode || a.Start != b.Start {
		return false
	}
	if (a.End == nil) != (b.End == nil) {
		return false
	}
	if a.End != nil && *a.End != *b.End {
		return false
	}
	return true
}

func rawFoldCanReconstructFromPalette(ws *wirePoolState, baseIdx int, id string, rawFold settle.WireApplicability) bool {
	if ws == nil || rawFold.NoSend || len(rawFold.Deadlines) > 0 {
		return false
	}
	code, wa, _, _ := ws.lookupSlot(baseIdx, id, false)
	if code == wireTripleNone || code == wireTripleNoSend || code == wireTriplePending {
		return false
	}
	var gotWhereMode string
	if wa.where != nil {
		gotWhereMode = wa.where.Mode
	}
	if gotWhereMode != rawFold.Where.Mode {
		return false
	}
	var gotWhen settle.WireWhen
	if wa.when != nil {
		gotWhen = *wa.when
	}
	return wireWhenEqual(gotWhen, rawFold.When)
}

func reconstructWireFoldForSlot(lz *unifiedLazyContext, slotIdx int, id string) (settle.WireApplicability, bool) {
	if lz == nil {
		return settle.WireApplicability{}, false
	}
	if len(lz.pendingRawFolds) > 0 {
		if raw, ok := lz.pendingRawFolds[int32(slotIdx)]; ok {
			return raw, true
		}
	}
	if lz.wireState == nil {
		return settle.WireApplicability{}, false
	}
	code, wa, _, _ := lz.wireState.lookupSlot(slotIdx, id, false)
	if code == wireTripleNone || code == wireTripleNoSend || code == wireTriplePending {
		return settle.WireApplicability{}, false
	}
	var out settle.WireApplicability
	if wa.where != nil {
		out.Where.Mode = wa.where.Mode
	}
	if wa.when != nil {
		out.When = *wa.when
	}
	return out, true
}

// isFastPlainUnifiedRecall conservatively detects recall entries that are
// mathematically guaranteed to format with zero suffix, zero override, zero
// extra project subjects, and Dropped==false, avoiding FormatLine/BodyKey
// allocation during page-1 pool construction AND on warm pagination.
func isFastPlainUnifiedRecall(
	e *entry.Entry,
	rr exitline.ResolvedReading,
	rawFold *settle.WireApplicability,
	opts exitline.Options,
	hasPairs bool,
	enrichAppSubjects bool,
	canReuseFoldBase bool,
	wireHubReincluded bool,
) bool {
	if e == nil || !e.Live() || hasPairs || opts.Session != nil || !canReuseFoldBase || rawFold == nil {
		return false
	}
	if opts.HubReincluded != wireHubReincluded && len(rr.Corrections) > 0 {
		return false
	}
	if rawFold.NoSend || len(rawFold.Deadlines) > 0 {
		return false
	}
	if opts.Now != "" && rawFold.When.End != nil {
		return false
	}
	if !opts.SuppressUnstatedTail && rawFold.Where.Mode == settle.WireModeUnstated {
		return false
	}
	if rawFold.Where.Mode == settle.WireModeAny && entryHasInferredProjectCandidate(e) {
		return false
	}
	if strings.TrimSpace(e.Situation) != "" {
		return false
	}
	if e.User == nil && (e.Export == nil || e.Export.User == "") && strings.TrimSpace(e.Exception) != "" {
		return false
	}
	if e.Principle() != "" && entry.KindOf(e) == entry.KindUnderstanding && e.User == nil && e.Facet != entry.Persona {
		return false
	}
	for i := range rr.Reading.Groups {
		g := &rr.Reading.Groups[i]
		if g.App.Place.SystemUnknown || g.App.Place.ExcludeAll ||
			len(g.App.Place.LimitedTo) > 0 || len(g.App.Place.NotApplicableAt) > 0 {
			return false
		}
		if g.App.Actor.ExcludeAll || len(g.App.Actor.LimitedTo) > 0 || len(g.App.Actor.Excluded) > 0 {
			return false
		}
		if g.App.Time.Vt != nil || g.App.Time.TodoEnd != nil ||
			strings.TrimSpace(g.App.Time.RoughHorizon) != "" ||
			strings.TrimSpace(g.App.Time.SeedExpiring) != "" {
			return false
		}
		if strings.TrimSpace(g.Group.Sit) != "" || strings.TrimSpace(g.Group.Exc) != "" {
			return false
		}
	}
	if enrichAppSubjects {
		// Already guaranteed len(LimitedTo) == 0 for every group above.
	}
	rawLine := recall.Head(e)
	if len(rawLine) == 0 || rawLine[0] == '[' || StripStandingTag(rawLine) != rawLine {
		return false
	}
	if opts.MaxBytes > 0 && len(rawLine) > opts.MaxBytes {
		return false
	}
	if !isAlreadyCleanPlainText(rawLine) || !hasNonPunctWordChar(rawLine) {
		return false
	}
	return true
}

func entryHasUnreadyColdMembers(st *store.State, e *entry.Entry) bool {
	if st == nil || !st.HasColdStore() || e == nil || len(e.Members) == 0 {
		return false
	}
	return !st.EntryColdClaimsReady(e)
}

func (m *unifiedRecallMeta) internStrMapLocked(strIntern *map[string]string, s string) string {
	if s == "" {
		return ""
	}
	if existing, ok := (*strIntern)[s]; ok {
		return existing
	}
	if *strIntern == nil {
		*strIntern = make(map[string]string, 32)
	}
	cp := strings.Clone(s)
	(*strIntern)[cp] = cp
	return cp
}

func (m *unifiedRecallMeta) internSuffixMapLocked(suffixIdx *map[string]uint32, s string) uint32 {
	if s == "" {
		return 0
	}
	if idx, ok := (*suffixIdx)[s]; ok {
		return idx
	}
	if *suffixIdx == nil {
		*suffixIdx = make(map[string]uint32, 64)
	}
	cp := strings.Clone(s)
	m.suffixes = append(m.suffixes, cp)
	idx := uint32(len(m.suffixes))
	(*suffixIdx)[cp] = idx
	return idx
}

func (m *unifiedRecallMeta) internProjSetMapLocked(projIdx *map[string]uint32, strIntern *map[string]string, bare []string) uint32 {
	if len(bare) == 0 {
		return 0
	}
	key := lengthPrefixedStringsKey(bare)
	if idx, ok := (*projIdx)[key]; ok {
		return idx
	}
	if *projIdx == nil {
		*projIdx = make(map[string]uint32, 32)
	}
	interned := make([]string, len(bare))
	for i, p := range bare {
		interned[i] = m.internStrMapLocked(strIntern, p)
	}
	interned = interned[:len(interned):len(interned)]
	m.projSets = append(m.projSets, interned)
	idx := uint32(len(m.projSets))
	(*projIdx)[key] = idx
	return idx
}

func (m *unifiedRecallMeta) commitSlotViewLocked(
	slotIdx int,
	computed resolvedUnifiedSlotView,
	suffixIdx *map[string]uint32,
	projIdx *map[string]uint32,
	strIntern *map[string]string,
) unifiedRecallSlot {
	var newSlot unifiedRecallSlot
	if computed.dropped {
		newSlot.flags = unifiedSlotDropped
	} else {
		if computed.useOverride {
			newSlot.flags |= unifiedSlotOverride
			if m.overrides == nil {
				m.overrides = make(map[int32]string)
			}
			m.overrides[int32(slotIdx)] = computed.overrideText
		} else if computed.suffix != "" {
			newSlot.suffixIdx = m.internSuffixMapLocked(suffixIdx, computed.suffix)
		}
		if len(computed.projBare) > 0 {
			newSlot.projIdx = m.internProjSetMapLocked(projIdx, strIntern, computed.projBare)
		}
		if computed.universalPlace {
			newSlot.flags |= unifiedSlotUniversalPlace
		}
	}
	m.slots[slotIdx] = newSlot
	return newSlot
}

func formatUnifiedSlotView(e *entry.Entry, it exitline.Item, opts exitline.Options, enrichAppSubjects bool) resolvedUnifiedSlotView {
	res := memsrcFormatLine(it, opts)
	var computed resolvedUnifiedSlotView
	if res.Dropped || res.Text == "" {
		computed.dropped = true
		return computed
	}
	base := entryBasePlainBody(e)
	if res.Text != base {
		if strings.HasPrefix(res.Text, base) {
			computed.suffix = res.Text[len(base):]
		} else {
			computed.useOverride = true
			computed.overrideText = res.Text
		}
	}
	if enrichAppSubjects {
		bare, _ := extractRecallProjectSubjects(it.Reading)
		computed.projBare = bare
	}
	if readingIsUniversalPlace(it.Reading) && entryHasInferredProjectCandidate(e) {
		computed.universalPlace = true
	}
	return computed
}

type resolvedUnifiedSlotView struct {
	dropped        bool
	useOverride    bool
	universalPlace bool
	overrideText   string
	suffix         string
	projBare       []string
}

func (m *unifiedRecallMeta) hasLazy() bool {
	return m != nil && (m.lazy != nil || m.fused != nil)
}

func (m *unifiedRecallMeta) isSlotPending(slotIdx int) bool {
	if m == nil || slotIdx < 0 || slotIdx >= len(m.slots) {
		return false
	}
	if m.fused != nil {
		return m.fused.isSlotPending(slotIdx)
	}
	if m.lazy == nil {
		return false
	}
	m.lazyMu.Lock()
	pending := m.slots[slotIdx].flags&unifiedSlotPending != 0
	m.lazyMu.Unlock()
	return pending
}

func (m *unifiedRecallMeta) resolveSlotView(slotIdx int, e *entry.Entry) resolvedUnifiedSlotView {
	return m.resolveSlotViewWithCache(slotIdx, e, nil)
}

func (m *unifiedRecallMeta) resolveSlotViewWithCache(slotIdx int, e *entry.Entry, pageCache *exitline.ClaimsReadCache) resolvedUnifiedSlotView {
	if m == nil || slotIdx < 0 || slotIdx >= len(m.slots) {
		return resolvedUnifiedSlotView{}
	}
	if m.fused != nil {
		m.fused.mu.Lock()
		slot := m.slots[slotIdx]
		if slot.flags&unifiedSlotPending == 0 {
			v := m.extractSlotViewLocked(slotIdx, slot)
			m.fused.mu.Unlock()
			return v
		}
		m.fused.mu.Unlock()

		m.fused.resolveSlot(slotIdx, pageCache)

		m.fused.mu.Lock()
		v := m.extractSlotViewLocked(slotIdx, m.slots[slotIdx])
		m.fused.mu.Unlock()
		return v
	}
	if m.lazy == nil {
		return m.extractSlotViewLocked(slotIdx, m.slots[slotIdx])
	}
	m.lazyMu.Lock()
	slot := m.slots[slotIdx]
	if slot.flags&unifiedSlotPending == 0 {
		v := m.extractSlotViewLocked(slotIdx, slot)
		m.lazyMu.Unlock()
		return v
	}
	lz := m.lazy
	useWireFold := slot.flags&unifiedSlotUseWireFold != 0
	useWireBase := slot.flags&unifiedSlotUseWireBase != 0
	m.lazyMu.Unlock()

	// Compute unified-line formatting outside lazyMu so concurrent page readers
	// do not serialize on formatting work.
	var ctx settle.ClaimsContext
	if useWireBase {
		ctx = lz.wireBase.claimsContext(e.ID)
	}
	ctx = bindStateClaimsContext(lz.st, ctx)
	localSrc := attachPageReadCache(lz.effSrc, pageCache)
	it := entryToExitItemWithResolvedSource(e, "", "", exitline.Identity{}, ctx, localSrc)
	if lz.hasPairs && localSrc != nil {
		it.SideBySideNote = localSrc.SideBySideNoteFor(e.ID, nil, lz.opts.Lang)
	}
	uOpts := lz.opts
	if pageCache != nil && uOpts.ReadCache == nil {
		uOpts.ReadCache = pageCache
	}
	if useWireFold {
		if folded, ok := reconstructWireFoldForSlot(lz, slotIdx, e.ID); ok {
			uOpts.FoldForWire = func(_ string, _ settle.ClaimsReading, _ []settle.ClaimsCorrection, _ string, _ bool) settle.WireApplicability {
				return folded
			}
		}
	}
	computed := formatUnifiedSlotView(e, it, uOpts, lz.enrichAppSubjects)

	m.lazyMu.Lock()
	if cur := m.slots[slotIdx]; cur.flags&unifiedSlotPending == 0 {
		v := m.extractSlotViewLocked(slotIdx, cur)
		m.lazyMu.Unlock()
		return v
	}
	newSlot := m.commitSlotViewLocked(slotIdx, computed, &m.lazy.suffixIdx, &m.lazy.projIdx, &m.lazy.strIntern)
	v := m.extractSlotViewLocked(slotIdx, newSlot)
	m.lazyMu.Unlock()
	return v
}

func (m *unifiedRecallMeta) extractSlotViewLocked(slotIdx int, slot unifiedRecallSlot) resolvedUnifiedSlotView {
	if slot.flags&unifiedSlotDropped != 0 {
		return resolvedUnifiedSlotView{dropped: true}
	}
	var v resolvedUnifiedSlotView
	if slot.flags&unifiedSlotOverride != 0 {
		v.useOverride = true
		v.overrideText = m.overrides[int32(slotIdx)]
	} else if slot.suffixIdx > 0 && int(slot.suffixIdx) <= len(m.suffixes) {
		v.suffix = m.suffixes[slot.suffixIdx-1]
	}
	if slot.projIdx > 0 && int(slot.projIdx) <= len(m.projSets) {
		v.projBare = m.projSets[slot.projIdx-1]
	}
	v.universalPlace = slot.flags&unifiedSlotUniversalPlace != 0
	return v
}

func (m *unifiedRecallMeta) indexOf(ci compactItem) int {
	if m == nil || len(m.slots) == 0 || ci.e == nil {
		return -1
	}
	for i := range m.baseRef {
		if m.baseRef[i].e == ci.e || (m.baseRef[i].e != nil && m.baseRef[i].e.ID == ci.e.ID) {
			return i
		}
	}
	return -1
}

func (m *unifiedRecallMeta) materializeMap() map[string]unifiedRecallEntryMeta {
	return m.materializeMapWithIndex(nil)
}

func (m *unifiedRecallMeta) materializeMapWithIndex(idx *projectSlugIndex) map[string]unifiedRecallEntryMeta {
	if m == nil || len(m.slots) == 0 {
		return nil
	}
	var out map[string]unifiedRecallEntryMeta
	for i := range m.slots {
		if i >= len(m.baseRef) || m.baseRef[i].e == nil {
			continue
		}
		v := m.resolveSlotView(i, m.baseRef[i].e)
		if !v.dropped && !v.useOverride && v.suffix == "" && len(v.projBare) == 0 {
			continue
		}
		var em unifiedRecallEntryMeta
		if v.dropped {
			em.dropped = true
		} else {
			if v.useOverride {
				em.overrideText = v.overrideText
			} else if v.suffix != "" {
				em.suffix = v.suffix
			}
			if len(v.projBare) > 0 {
				em.extraBare, em.extraScoped = recallProjectSubjectsFromNames(v.projBare, idx)
			}
			if !v.useOverride && v.suffix == "" && len(em.extraBare) == 0 && len(em.extraScoped) == 0 {
				continue
			}
		}
		if out == nil {
			out = make(map[string]unifiedRecallEntryMeta)
		}
		out[m.baseRef[i].e.ID] = em
	}
	return out
}

func scopedSubjectsForProjects(bare []string) []string {
	return scopedSubjectsForProjectsWithIndex(bare, nil)
}

func scopedSubjectsForProjectsWithIndex(bare []string, idx *projectSlugIndex) []string {
	if len(bare) == 0 {
		return nil
	}
	scoped := make([]string, 0, len(bare))
	for _, proj := range bare {
		canonical := canonicalRegisteredProjectSlug(proj, idx)
		if canonical == "" {
			continue
		}
		if ps := ProjectScopeSubject(canonical); ps != "" && !slices.Contains(scoped, ps) {
			scoped = append(scoped, ps)
		}
	}
	if len(scoped) == 0 {
		return nil
	}
	return scoped
}

func recordUnifiedRecallEntry(b *unifiedMetaBuilder, idx int, e *entry.Entry, it exitline.Item, opts exitline.Options, effSrc *exitline.ClaimsSource, hasPairs, enrichAppSubjects bool) {
	if hasPairs {
		it.SideBySideNote = effSrc.SideBySideNoteFor(e.ID, nil, opts.Lang)
	}
	res := memsrcFormatLine(it, opts)
	if res.Dropped || res.Text == "" {
		b.ensureSlots()
		if idx >= 0 && idx < len(b.meta.slots) {
			b.meta.slots[idx] = unifiedRecallSlot{flags: unifiedSlotDropped}
		}
		return
	}
	base := entryBasePlainBody(e)
	var slot unifiedRecallSlot
	var overrideText string
	if res.Text != base {
		if strings.HasPrefix(res.Text, base) {
			slot.suffixIdx = b.internSuffix(res.Text[len(base):])
		} else {
			slot.flags |= unifiedSlotOverride
			overrideText = res.Text
		}
	}
	if enrichAppSubjects {
		bare, _ := extractRecallProjectSubjects(it.Reading)
		if len(bare) > 0 {
			slot.projIdx = b.internProjSet(bare)
		}
	}
	if readingIsUniversalPlace(it.Reading) && entryHasInferredProjectCandidate(e) {
		slot.flags |= unifiedSlotUniversalPlace
	}
	if slot != (unifiedRecallSlot{}) {
		b.ensureSlots()
		if idx >= 0 && idx < len(b.meta.slots) {
			b.meta.slots[idx] = slot
			if slot.flags&unifiedSlotOverride != 0 {
				if b.meta.overrides == nil {
					b.meta.overrides = make(map[int32]string)
				}
				b.meta.overrides[int32(idx)] = overrideText
			}
		}
	}
}

func buildUnifiedRecallMeta(items []compactItem, promotedIDs map[string]bool, wireState *wirePoolState, opts exitline.Options, effSrc *exitline.ClaimsSource, enrichAppSubjects bool) *unifiedRecallMeta {
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = MaxText
	}
	if opts.ReadCache == nil && effSrc != nil && effSrc.ReadCache != nil {
		opts.ReadCache = effSrc.ReadCache
	}
	builder := newUnifiedMetaBuilder(items)
	hasPairs := effSrc != nil && len(effSrc.Pairs) > 0
	for i := range items {
		ci := items[i]
		if ci.cx != nil || ci.e == nil {
			continue
		}
		if len(promotedIDs) > 0 && promotedIDs[ci.e.ID] {
			continue
		}
		if wireState != nil && wireState.isNoSendAt(i, ci.e.ID) {
			continue
		}
		it := entryToExitItemWithResolvedSource(ci.e, "", "", exitline.Identity{}, settle.ClaimsContext{}, effSrc)
		recordUnifiedRecallEntry(builder, i, ci.e, it, opts, effSrc, hasPairs, enrichAppSubjects)
	}
	return builder.finish()
}

func entryOfCompactUnifiedFromMeta(st *store.State, ci compactItem, meta *unifiedRecallMeta) (Entry, bool) {
	return entryOfCompactUnifiedFromMetaAtWithCtx(st, ci, -1, meta, nil)
}

func entryOfCompactUnifiedFromMetaWithCtx(st *store.State, ci compactItem, meta *unifiedRecallMeta, renderCtx *pageRenderCtx) (Entry, bool) {
	return entryOfCompactUnifiedFromMetaAtWithCtx(st, ci, -1, meta, renderCtx)
}

func entryOfCompactUnifiedFromMetaAt(st *store.State, ci compactItem, baseIdx int, meta *unifiedRecallMeta) (Entry, bool) {
	return entryOfCompactUnifiedFromMetaAtWithCtx(st, ci, baseIdx, meta, nil)
}

func buildUnifiedRecallMetaLazy(st *store.State, items []compactItem, promotedIDs map[string]bool, wireState *wirePoolState, opts exitline.Options, effSrc *exitline.ClaimsSource, enrichAppSubjects bool) *unifiedRecallMeta {
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = MaxText
	}
	detachedOpts := opts
	detachedOpts.ReadCache = nil
	detachedOpts.FoldForWire = nil
	detachedSrc := detachScopedCachesForBackground(st, effSrc)
	hasPairs := effSrc != nil && len(effSrc.Pairs) > 0

	builder := newUnifiedMetaBuilder(items)
	builder.meta.lazy = &unifiedLazyContext{
		st:                st,
		opts:              detachedOpts,
		effSrc:            detachedSrc,
		hasPairs:          hasPairs,
		enrichAppSubjects: enrichAppSubjects,
		wireState:         wireState,
	}
	eagerOpts := opts
	if eagerOpts.ReadCache == nil && effSrc != nil && effSrc.ReadCache != nil {
		eagerOpts.ReadCache = effSrc.ReadCache
	}
	hasPending := false
	for i := range items {
		ci := items[i]
		if ci.cx != nil || ci.e == nil {
			continue
		}
		if len(promotedIDs) > 0 && promotedIDs[ci.e.ID] {
			continue
		}
		if wireState != nil && wireState.isNoSendAt(i, ci.e.ID) {
			continue
		}
		if entryHasUnreadyColdMembers(st, ci.e) {
			it := entryToExitItemWithResolvedSource(ci.e, "", "", exitline.Identity{}, bindStateClaimsContext(st, settle.ClaimsContext{}), effSrc)
			recordUnifiedRecallEntry(builder, i, ci.e, it, eagerOpts, effSrc, hasPairs, enrichAppSubjects)
			continue
		}
		builder.markPending(i, false, false, nil, wireState, ci.e.ID)
		hasPending = true
	}
	if !hasPending {
		builder.meta.lazy = nil
	}
	return builder.finish()
}

func entryOfCompactUnifiedFromMetaAtWithCtx(st *store.State, ci compactItem, baseIdx int, meta *unifiedRecallMeta, renderCtx *pageRenderCtx) (Entry, bool) {
	return entryOfCompactUnifiedFromMetaAtWithCtxCache(st, ci, baseIdx, meta, renderCtx, nil)
}

func entryOfCompactUnifiedFromMetaAtWithCtxCache(st *store.State, ci compactItem, baseIdx int, meta *unifiedRecallMeta, renderCtx *pageRenderCtx, pageCache *exitline.ClaimsReadCache) (Entry, bool) {
	if ci.cx != nil {
		return ci.cx.x, true
	}
	if ci.e == nil {
		return Entry{}, false
	}
	slotIdx := -1
	if meta != nil && len(meta.slots) > 0 {
		if baseIdx >= 0 && baseIdx < len(meta.slots) && baseIdx < len(meta.baseRef) && meta.baseRef[baseIdx].e == ci.e {
			slotIdx = baseIdx
		} else {
			slotIdx = meta.indexOf(ci)
		}
	}
	var view resolvedUnifiedSlotView
	if slotIdx >= 0 {
		view = meta.resolveSlotViewWithCache(slotIdx, ci.e, pageCache)
	}
	if view.dropped {
		return Entry{}, false
	}
	var text string
	if view.useOverride {
		text = view.overrideText
	} else {
		text = entryBasePlainBody(ci.e)
		if view.suffix != "" {
			text += view.suffix
		}
	}
	if text == "" {
		return Entry{}, false
	}
	ent := entryOfWithCtxOpts(st, item{
		e:           ci.e,
		rank:        int(ci.rank),
		text:        text,
		forceActive: ci.flags&compactActive != 0,
	}, renderCtx, !view.universalPlace)
	if len(view.projBare) > 0 {
		var projIdx *projectSlugIndex
		if st != nil {
			projIdx = renderCtx.projectIndex(st)
		}
		bare, scoped := recallProjectSubjectsFromNames(view.projBare, projIdx)
		if len(bare) > 0 || len(scoped) > 0 {
			ent.Subjects = collectBoundedSubjects(ent.Subjects, bare, scoped)
		}
	}
	return ent, true
}

func entryOfCompactUnified(st *store.State, ci compactItem, opts exitline.Options) (Entry, bool) {
	return entryOfCompactUnifiedWithSource(st, ci, opts, nil)
}

func entryOfCompactUnifiedWithSource(st *store.State, ci compactItem, opts exitline.Options, src *exitline.ClaimsSource) (Entry, bool) {
	return entryOfCompactUnifiedWithProfile(st, ci, opts, src, false)
}

func entryOfCompactUnifiedWithProfile(st *store.State, ci compactItem, opts exitline.Options, src *exitline.ClaimsSource, enrichAppSubjects bool) (Entry, bool) {
	return entryOfCompactUnifiedWithProfileCtx(st, ci, opts, src, enrichAppSubjects, nil)
}

func entryOfCompactUnifiedWithProfileCtx(st *store.State, ci compactItem, opts exitline.Options, src *exitline.ClaimsSource, enrichAppSubjects bool, renderCtx *pageRenderCtx) (Entry, bool) {
	if ci.cx != nil {
		return ci.cx.x, true
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = MaxText
	}
	it := entryToExitItemWithSource(st, ci.e, "", "", exitline.Identity{}, settle.ClaimsContext{}, src)
	if src != nil && len(src.Pairs) > 0 {
		it.SideBySideNote = src.SideBySideNoteFor(ci.e.ID, nil, opts.Lang)
	}
	res := memsrcFormatLine(it, opts)
	if res.Dropped || res.Text == "" {
		return Entry{}, false
	}
	ent := entryOfWithCtxOpts(st, item{
		e:           ci.e,
		rank:        int(ci.rank),
		text:        res.Text,
		forceActive: ci.flags&compactActive != 0,
	}, renderCtx, !readingIsUniversalPlace(it.Reading))
	if enrichAppSubjects && readingHasLimitedProject(it.Reading) {
		var projIdx *projectSlugIndex
		if st != nil {
			projIdx = renderCtx.projectIndex(st)
		}
		ent = enrichRecallProjectSubjectsWithIndex(ent, it.Reading, projIdx)
	}
	return ent, true
}

// mergeUnifiedCandidates runs all collected standing candidates through the
// shared exitline.FormatLines pass:
//   - same-body merging happens strictly within the same Bucket (Lane);
//   - primary selection uses exitline.IdentityStronger (Hard > Guardrail > Normal,
//     Active > Proposed, then bucket priority);
//   - dropped lines record distinct trace exclude reasons (ExitReasonLineOverBudget
//     for oversized lines, or the exact reading HideReason/DropNoSend for hidden
//     lines, never collapsing them into budget_full or recall_only).
func mergeUnifiedCandidates(
	cands []Candidate,
	itemsByKey map[string]exitline.Item,
	effOpts CompileOptions,
	asOfDay string,
	recordPre func(entry.ExitTraceItem),
) []Candidate {
	if len(cands) == 0 {
		return cands
	}
	uOpts := effectiveUnifiedLineOptions(effOpts, asOfDay)
	if uOpts.ReadCache == nil && effOpts.ClaimsSource != nil && effOpts.ClaimsSource.ReadCache != nil {
		uOpts.ReadCache = effOpts.ClaimsSource.ReadCache
	}
	effProfile := effectiveStandingProfile(effOpts)
	isAppProfile := effProfile == StandingProfileApplicability || effProfile == StandingProfileNucleus4K
	stripNucleusScope := effProfile == StandingProfileNucleus4K && effOpts.WireApplicabilityActive && uOpts.Session == nil
	if isAppProfile && effOpts.WireApplicabilityActive && uOpts.Session == nil {
		uOpts.SuppressUnstatedTail = true
	}
	omitPartial := effOpts.ClaimsSource.Active() && !effOpts.WireApplicabilityActive && uOpts.Session == nil

	uniqueItems := make([]exitline.Item, 0, len(cands))
	seenKey := make(map[string]bool, len(cands))
	partialDropped := make(map[string]string)
	for i := range cands {
		c := cands[i]
		if c.ID == "" {
			continue
		}
		k := itemLaneKey(c.ID, c.Bucket)
		if seenKey[k] {
			continue
		}
		seenKey[k] = true
		var it exitline.Item
		if existing, ok := itemsByKey[k]; ok {
			it = existing
			it.Lane = c.Bucket
			if exitline.IdentityStronger(candidateIdentity(c), it.Identity) {
				it.Identity = candidateIdentity(c)
			}
		} else {
			it = exitline.Item{
				ID:                   c.ID,
				Lane:                 c.Bucket,
				Identity:             candidateIdentity(c),
				Body:                 StripStandingTag(c.Text),
				IsSynthesizedCarrier: c.L1 || c.FromLedger,
				ProtectedCore:        c.Hard || c.Pinned || c.BasicIdentity || (c.Bucket == BucketGuardrail && (c.UserOwned || c.SeedConfirmed || c.GuardrailExempt)),
				IsConfirmedHard:      c.IsConfirmedHard(),
			}
		}
		if omitPartial && it.Reading != nil {
			if hasPartial, _ := settle.ReadingHasUserPartialExclusion(*it.Reading, it.Corrections, asOfDay); hasPartial {
				partialDropped[k] = entry.ExitReasonApplicabilityNoSend
				continue
			}
		}
		if it.SideBySideNote == "" && effOpts.ClaimsSource != nil && len(effOpts.ClaimsSource.Pairs) > 0 {
			backingIDs := mergeUniqueStrings(c.ReadingIDs, mergeUniqueStrings(c.CoveredIDs, c.EvidenceIDs))
			if note := effOpts.ClaimsSource.SideBySideNoteFor(c.ID, backingIDs, uOpts.Lang); note != "" {
				it.SideBySideNote = note
			}
		}
		itemsByKey[k] = it
		uniqueItems = append(uniqueItems, it)
	}

	results, stats := memsrcFormatLines(uniqueItems, uOpts)
	uniqueItems = nil
	if effOpts.UnifiedLineAudit != nil {
		effOpts.UnifiedLineAudit.Merge(stats)
	}

	emittedText := make(map[string]string, len(results))
	emittedIdentity := make(map[string]exitline.Identity, len(results))
	absorbedInto := make(map[string]string)
	absorbedPrimaryID := make(map[string]string)
	droppedReason := make(map[string]string, len(partialDropped))
	for k, reason := range partialDropped {
		droppedReason[k] = reason
	}
	for _, r := range results {
		if r.Dropped {
			for _, id := range r.MergedIDs {
				droppedReason[itemLaneKey(id, r.Lane)] = r.DropReason
			}
			if r.ID != "" {
				droppedReason[itemLaneKey(r.ID, r.Lane)] = r.DropReason
			}
			continue
		}
		pk := itemLaneKey(r.ID, r.Lane)
		logHardLineProtectedTrimmed(r)
		lineText := r.Text
		if stripNucleusScope {
			lineText = exitline.StripStandingScopeParens(lineText, r.Prefix+r.Body)
		}
		emittedText[pk] = lineText
		emittedIdentity[pk] = r.Identity
		for _, id := range r.MergedIDs {
			if id != "" && id != r.ID {
				ak := itemLaneKey(id, r.Lane)
				absorbedInto[ak] = pk
				absorbedPrimaryID[ak] = r.ID
			}
		}
	}

	primaryUpdates := make(map[string]*Candidate)
	for i := range cands {
		c := &cands[i]
		k := itemLaneKey(c.ID, c.Bucket)
		if _, ok := emittedText[k]; ok {
			if _, exists := primaryUpdates[k]; !exists {
				cp := *c
				primaryUpdates[k] = &cp
			}
		}
	}
	for i := range cands {
		c := &cands[i]
		k := itemLaneKey(c.ID, c.Bucket)
		pk, absorbed := absorbedInto[k]
		if !absorbed {
			continue
		}
		if p, ok := primaryUpdates[pk]; ok {
			p.CoveredIDs = mergeUniqueStrings(p.CoveredIDs, c.CoveredIDs)
			p.EvidenceIDs = mergeUniqueStrings(p.EvidenceIDs, c.EvidenceIDs)
			p.Subjects = mergeUniqueStrings(p.Subjects, c.Subjects)
			p.Hard = p.Hard || c.Hard
			p.UserOwned = p.UserOwned || c.UserOwned
			p.SeedConfirmed = p.SeedConfirmed || c.SeedConfirmed
			p.GuardrailExempt = p.GuardrailExempt || c.GuardrailExempt
			if c.Score > p.Score {
				p.Score = c.Score
			}
			if c.Last > p.Last {
				p.Last = c.Last
			}
			attachShortFallback(p, *c)
			if c.FallbackShort != nil {
				attachShortFallback(p, *c.FallbackShort)
			}
		}
	}

	tracedDrop := make(map[string]bool)
	out := make([]Candidate, 0, len(cands))
	for i := range cands {
		c := cands[i]
		k := itemLaneKey(c.ID, c.Bucket)
		if reason, dropped := droppedReason[k]; dropped {
			if !tracedDrop[c.ID] {
				tracedDrop[c.ID] = true
				recordPre(entry.ExitTraceItem{
					ID:            c.ID,
					Kind:          c.TraceKind,
					Text:          tracePreview(c.Text),
					Disposition:   entry.ExitDispExcluded,
					ExcludeReason: mapUnifiedDropReason(reason),
				})
			}
			continue
		}
		if primaryID, absorbed := absorbedPrimaryID[k]; absorbed {
			if !tracedDrop[c.ID] && recordPre != nil {
				tracedDrop[c.ID] = true
				recordPre(entry.ExitTraceItem{
					ID:          c.ID,
					Kind:        c.TraceKind,
					Text:        tracePreview(c.Text),
					Disposition: entry.ExitDispCoveredByStanding,
					CoveredBy:   primaryID,
				})
			}
			continue
		}
		text, ok := emittedText[k]
		if !ok || text == "" {
			continue
		}
		if up, exists := primaryUpdates[k]; exists {
			c.CoveredIDs = slices.Clone(up.CoveredIDs)
			c.EvidenceIDs = slices.Clone(up.EvidenceIDs)
			c.Subjects = slices.Clone(up.Subjects)
			c.Hard = up.Hard
			c.UserOwned = up.UserOwned
			c.SeedConfirmed = up.SeedConfirmed
			c.GuardrailExempt = up.GuardrailExempt
			c.Score = up.Score
			c.Last = up.Last
			if up.FallbackShort != nil {
				cp := *up.FallbackShort
				c.FallbackShort = &cp
			}
		}
		if ident, exists := emittedIdentity[k]; exists {
			if ident.Tier == exitline.IdentityHard {
				c.Hard = true
			} else if ident.Tier == exitline.IdentityGuardrail {
				c.GuardrailExempt = true
			}
		}
		if it, ok := itemsByKey[k]; ok && it.Reading != nil {
			c.ApplicabilityReading = it.Reading
			c.ApplicabilityCorrections = it.Corrections
		}
		c.Text = text
		out = append(out, c)
	}
	return out
}

func sessionCacheKey(f *settle.SessionFacts) string {
	if f == nil {
		return ""
	}
	mainFlag := "0"
	if f.MainConversation {
		mainFlag = "1"
	}
	return strings.Join([]string{
		f.Place.System,
		f.Place.Space,
		f.Place.Project,
		f.Place.Task,
		mainFlag,
		string(f.Actor),
		f.Now,
	}, "\x1f")
}

// claimsSourceCacheKey isolates memsrc caches (pagePoolCache, poolRoomView,
// standingCache) by claims_read mode and loaded correction/deployment inputs.
// Returns "" when claims_read is off or shadow so legacy cache keys are unchanged.
func claimsSourceCacheKey(src *exitline.ClaimsSource) string {
	if !src.Active() {
		return ""
	}
	if src == nil {
		return "cr=on"
	}
	var b strings.Builder
	b.WriteString("cr=on|cl=")
	if src.CorrectionsLoaded {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	if src.CorrectionsVersion != "" {
		b.WriteString("|cv=")
		b.WriteString(src.CorrectionsVersion)
	}
	b.WriteString("|cn=")
	b.WriteString(strconv.Itoa(len(src.Corrections)))
	if len(src.Corrections) > 0 {
		h := fnv.New64a()
		for _, ev := range src.Corrections {
			_, _ = h.Write([]byte(ev.ID))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(ev.At))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(ev.Type))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(ev.Group))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(ev.Dimension))
			_, _ = h.Write([]byte{0})
			if ev.Place != nil {
				_, _ = h.Write([]byte(ev.Place.System))
				_, _ = h.Write([]byte{0})
				_, _ = h.Write([]byte(ev.Place.Space))
				_, _ = h.Write([]byte{0})
				_, _ = h.Write([]byte(ev.Place.Project))
				_, _ = h.Write([]byte{0})
				_, _ = h.Write([]byte(ev.Place.Task))
			}
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(ev.Actor))
			_, _ = h.Write([]byte{0})
			if ev.All {
				_, _ = h.Write([]byte{'1'})
			}
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(ev.Revokes))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(ev.By))
			_, _ = h.Write([]byte{0})
		}
		b.WriteString("|ch=")
		b.WriteString(strconv.FormatUint(h.Sum64(), 16))
	}
	if len(src.KnownProjects) > 0 {
		kp := append([]string(nil), src.KnownProjects...)
		sort.Strings(kp)
		b.WriteString("|kp=")
		b.WriteString(strings.Join(kp, ","))
	}
	if len(src.MainSpaceNames) > 0 {
		b.WriteString("|ms=")
		b.WriteString(strings.Join(settle.NormalizeMainSpaceNames(src.MainSpaceNames), ","))
	}
	if len(src.TodoClosed) > 0 {
		ks := make([]string, 0, len(src.TodoClosed))
		for k := range src.TodoClosed {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		b.WriteString("|tc=")
		for i, k := range ks {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(src.TodoClosed[k])
		}
	}
	return b.String()
}

func unifiedAndClaimsCacheKey(unifiedLine bool, session *settle.SessionFacts, src *exitline.ClaimsSource) string {
	uk := unifiedLineCacheKey(unifiedLine, session)
	if unifiedLine && src != nil && src.PairVersion != "" {
		uk += "|pv=" + src.PairVersion
	}
	ck := claimsSourceCacheKey(src)
	if ck == "" {
		return uk
	}
	return uk + "|" + ck
}

// filterClaimsCandidates applies per-group claims reading visibility filtering
// to standing candidates when claims_read is "on" and UnifiedLine is false.
// When claims_read is "off" or "shadow", this function is never called.
func filterClaimsCandidates(
	st *store.State,
	cands []Candidate,
	effOpts CompileOptions,
	asOfDay string,
	recordPre func(entry.ExitTraceItem),
) []Candidate {
	if len(cands) == 0 || st == nil {
		return cands
	}
	effSrc, cleanup := withScopedReadCaches(st, effOpts.ClaimsSource)
	defer cleanup()
	lookup := lookupFromSource(st, effSrc)
	var sess *settle.SessionFacts
	if effOpts.UnifiedLineOptions != nil {
		sess = effOpts.UnifiedLineOptions.Session
	}
	omitPartial := !effOpts.WireApplicabilityActive
	tracedDrop := make(map[string]bool)
	out := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		var backing []*entry.Entry
		if e := st.Entries[c.ID]; e != nil && e.Live() {
			backing = []*entry.Entry{e}
		} else if len(c.ReadingIDs) > 0 {
			backing = backingEntriesOfWithLookup(st, c.ReadingIDs, lookup)
		} else if ids := mergeUniqueStrings(c.CoveredIDs, c.EvidenceIDs); len(ids) > 0 {
			backing = backingEntriesOfWithLookup(st, ids, lookup)
		}
		if len(backing) == 0 {
			out = append(out, c)
			continue
		}
		res := exitline.ReadingFromEntriesResolved(effSrc, c.ID, backing, bindStateClaimsContext(st, effOpts.UnifiedLineContext))
		dropReason := claimsDropReasonWithSource(effSrc, res, asOfDay, sess, omitPartial, effOpts.UnifiedLineAudit, c.ID)
		if dropReason != "" {
			if !tracedDrop[c.ID] {
				tracedDrop[c.ID] = true
				recordPre(entry.ExitTraceItem{
					ID:            c.ID,
					Kind:          c.TraceKind,
					Text:          tracePreview(c.Text),
					Disposition:   entry.ExitDispExcluded,
					ExcludeReason: dropReason,
				})
			}
			continue
		}
		out = append(out, c)
	}
	return out
}

func claimsDropReason(res exitline.ResolvedReading, asOfDay string, sess *settle.SessionFacts, omitPartialUserExcl bool, audit *exitline.AuditStats, id string) string {
	return claimsDropReasonWithSource(nil, res, asOfDay, sess, omitPartialUserExcl, audit, id)
}

func claimsDropReasonWithSource(effSrc *exitline.ClaimsSource, res exitline.ResolvedReading, asOfDay string, sess *settle.SessionFacts, omitPartialUserExcl bool, audit *exitline.AuditStats, id string) string {
	if sess != nil {
		m := settle.MatchClaims(res.Reading, *sess)
		if !m.Shown {
			return mapUnifiedDropReason(string(m.Reason))
		}
		return ""
	}
	if expired, notYet := settle.ClaimsAllExpired(res.Reading, res.Corrections, asOfDay); expired || notYet {
		return entry.ExitReasonApplicabilityExpired
	}
	w := memsrcFoldForWire(effSrc, id, res.Reading, res.Corrections, asOfDay, false)
	if audit != nil {
		if w.NoSendReason == settle.FoldNoSendUserExclusionsOver32 {
			audit.UserExclusionsOver32++
			if id != "" {
				audit.UserExclusionsOver32IDs = append(audit.UserExclusionsOver32IDs, id)
			}
		}
		if len(w.Inexact) > 0 {
			if audit.FoldInexactByReason == nil {
				audit.FoldInexactByReason = map[string]int{}
			}
			for _, reason := range w.Inexact {
				audit.FoldInexactByReason[reason]++
			}
		}
	}
	if w.NoSend {
		if w.NoSendReason == settle.NoGroupUserRejected {
			return entry.ExitReasonNoGroupUserRejected
		}
		if w.NoSendReason == settle.NoGroupExpired {
			return entry.ExitReasonApplicabilityExpired
		}
		return entry.ExitReasonApplicabilityNoSend
	}
	if omitPartialUserExcl {
		if hasPartial, reason := settle.ReadingHasUserPartialExclusion(res.Reading, res.Corrections, asOfDay); hasPartial {
			if audit != nil {
				if audit.UserPartialExclusionByReason == nil {
					audit.UserPartialExclusionByReason = map[string]int{}
				}
				audit.UserPartialExclusionByReason[reason]++
				if id != "" && !slices.Contains(audit.UserPartialExclusionIDs, id) {
					audit.UserPartialExclusionIDs = append(audit.UserPartialExclusionIDs, id)
				}
			}
			return entry.ExitReasonApplicabilityNoSend
		}
	}
	return ""
}

func claimsRecallAllowEntry(st *store.State, e *entry.Entry, asOfDay string, sess *settle.SessionFacts, src *exitline.ClaimsSource) bool {
	return claimsRecallAllowEntryResolved(e, asOfDay, sess, memsrcClaimsSource(st, src))
}

func claimsRecallAllowEntryResolved(e *entry.Entry, asOfDay string, sess *settle.SessionFacts, effSrc *exitline.ClaimsSource) bool {
	if e == nil || !effSrc.Active() {
		return true
	}
	res := exitline.ReadingFromEntriesResolved(effSrc, e.ID, []*entry.Entry{e}, settle.ClaimsContext{})
	return claimsDropReasonWithSource(effSrc, res, asOfDay, sess, true, nil, e.ID) == ""
}

func claimsRecallAllowBacking(st *store.State, id string, ids []string, asOfDay string, sess *settle.SessionFacts, src *exitline.ClaimsSource) bool {
	return claimsRecallAllowBackingResolved(st, id, ids, asOfDay, sess, memsrcClaimsSource(st, src))
}

func claimsRecallAllowBackingResolved(st *store.State, id string, ids []string, asOfDay string, sess *settle.SessionFacts, effSrc *exitline.ClaimsSource) bool {
	if st == nil || !effSrc.Active() {
		return true
	}
	backing := backingEntriesOfWithLookup(st, ids, lookupFromSource(st, effSrc))
	if len(backing) == 0 {
		return true
	}
	res := exitline.ReadingFromEntriesResolved(effSrc, id, backing, bindStateClaimsContext(st, settle.ClaimsContext{}))
	return claimsDropReasonWithSource(effSrc, res, asOfDay, sess, true, nil, id) == ""
}

// WireUnavailableDropAudit accumulates count- and ID-only telemetry (never raw
// entry text) for memory.entries candidates that would be omitted under
// claims_read=on when wire applicability triples cannot be delivered to the Hub.
// Callers running an existing pass over st.Entries (such as curate.AuditClaimsState)
// can feed each live entry into RecordEntry and then call FinishExtras to avoid
// a redundant second full scan of st.Entries.
type WireUnavailableDropAudit struct {
	st       *store.State
	asOfDay  string
	src      *exitline.ClaimsSource
	total    int
	byReason map[string]int
	ids      []string
	seen     map[string]bool
}

// NewWireUnavailableDropAudit initializes a single-pass wire-unavailable drop
// accumulator over st at asOfDay.
func NewWireUnavailableDropAudit(st *store.State, asOfDay string, src *exitline.ClaimsSource) *WireUnavailableDropAudit {
	return &WireUnavailableDropAudit{
		st:       st,
		asOfDay:  asOfDay,
		src:      src,
		byReason: map[string]int{},
		seen:     map[string]bool{},
	}
}

func (a *WireUnavailableDropAudit) active() bool {
	return a != nil && a.st != nil && a.src != nil && a.src.Active()
}

func (a *WireUnavailableDropAudit) record(reason, id string) {
	id = strings.TrimSpace(id)
	if id == "" || a.seen[id] {
		return
	}
	a.seen[id] = true
	a.byReason[reason]++
	a.ids = append(a.ids, id)
	a.total++
}

// RecordEntry evaluates one live st.Entries item using an already-computed
// reading, own corrections, wire fold, and user partial-exclusion verdict from
// a caller's primary pass. The drop audit always applies the hubReincluded=false
// assumption; when the supplied fold used a different assumption, it is recomputed.
func (a *WireUnavailableDropAudit) RecordEntry(e *entry.Entry, reading settle.ClaimsReading, ownCorr []settle.ClaimsCorrection, w settle.WireApplicability, hubReincluded bool, hasPartial bool, partialReason string) {
	if !a.active() || e == nil || !Pageable(a.st, e) || !idRe.MatchString(e.ID) {
		return
	}
	if strings.TrimSpace(recall.Line(e)) == "" {
		return
	}
	id := strings.TrimSpace(e.ID)
	if id == "" || a.seen[id] {
		return
	}
	if exp, notYet := settle.ClaimsAllExpired(reading, ownCorr, a.asOfDay); exp || notYet {
		a.record(string(settle.HideExpired), e.ID)
		return
	}
	if hubReincluded {
		w = memsrcFoldForWire(a.src, e.ID, reading, ownCorr, a.asOfDay, false)
	}
	if w.NoSend {
		reason := w.NoSendReason
		if reason == "" {
			reason = settle.FoldNoSendExcludedEverywhere
		}
		a.record(reason, e.ID)
		return
	}
	if hasPartial {
		a.record(partialReason, e.ID)
	}
}

// FinishExtras evaluates only extras, ledger rules, and portrait claims and
// returns the merged, sorted count- and ID-only audit results.
func (a *WireUnavailableDropAudit) FinishExtras(extras []Extra) (total int, byReason map[string]int, ids []string) {
	if !a.active() {
		return 0, nil, nil
	}
	effSrc, cleanup := withScopedReadCaches(a.st, a.src)
	defer cleanup()
	lookup := lookupFromSource(a.st, effSrc)
	check := func(id string, backing []*entry.Entry) {
		if len(backing) == 0 || a.seen[strings.TrimSpace(id)] {
			return
		}
		res := exitline.ReadingFromEntriesResolved(effSrc, id, backing, bindStateClaimsContext(a.st, settle.ClaimsContext{}))
		if exp, notYet := settle.ClaimsAllExpired(res.Reading, res.Corrections, a.asOfDay); exp || notYet {
			a.record(string(settle.HideExpired), id)
			return
		}
		w := memsrcFoldForWire(effSrc, id, res.Reading, res.Corrections, a.asOfDay, false)
		if w.NoSend {
			reason := w.NoSendReason
			if reason == "" {
				reason = settle.FoldNoSendExcludedEverywhere
			}
			a.record(reason, id)
			return
		}
		if hasPartial, reason := settle.ReadingHasUserPartialExclusion(res.Reading, res.Corrections, a.asOfDay); hasPartial {
			a.record(reason, id)
		}
	}
	views := collectV05Views(extras)
	for _, x := range extras {
		if strings.TrimSpace(x.Entry.ID) == "" {
			continue
		}
		check(x.Entry.ID, backingEntriesOfWithLookup(a.st, mergeUniqueStrings(x.CoveredIDs, x.Evidence), lookup))
	}
	for _, r := range views.ledger {
		if id := strings.TrimSpace(r.ID); id != "" {
			check(id, backingEntriesOfWithLookup(a.st, r.CoveredIDs, lookup))
		}
	}
	for _, pv := range views.portrait {
		if pv == nil {
			continue
		}
		for _, cl := range pv.Claims {
			if id := strings.TrimSpace(cl.ID); id != "" {
				check(id, backingEntriesOfWithLookup(a.st, cl.EvidenceIDs, lookup))
			}
		}
	}
	sort.Strings(a.ids)
	if len(a.byReason) == 0 {
		return a.total, nil, a.ids
	}
	return a.total, a.byReason, a.ids
}

// AuditWireUnavailableDrops reports count- and ID-only telemetry (never raw
// entry text) for all memory.entries candidates (curated entries, overview
// extras, ledger rules, and portrait claims) that would be omitted under
// claims_read=on when wire applicability triples cannot be delivered to the
// Hub (including user-grade partial exclusions in where, who, or when).
func AuditWireUnavailableDrops(st *store.State, extras []Extra, asOfDay string, src *exitline.ClaimsSource) (total int, byReason map[string]int, ids []string) {
	if st == nil || src == nil || !src.Active() {
		return 0, nil, nil
	}
	effSrc, cleanup := withScopedReadCaches(st, src)
	defer cleanup()
	acc := NewWireUnavailableDropAudit(st, asOfDay, effSrc)
	entryIDs := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		entryIDs = append(entryIDs, id)
	}
	sort.Strings(entryIDs)
	for _, id := range entryIDs {
		e := st.Entries[id]
		if e == nil || !Pageable(st, e) || !idRe.MatchString(e.ID) {
			continue
		}
		if strings.TrimSpace(recall.Line(e)) == "" {
			continue
		}
		if acc.seen[strings.TrimSpace(e.ID)] {
			continue
		}
		res := exitline.ReadingFromEntriesResolved(effSrc, e.ID, []*entry.Entry{e}, bindStateClaimsContext(st, settle.ClaimsContext{}))
		if exp, notYet := settle.ClaimsAllExpired(res.Reading, res.Corrections, asOfDay); exp || notYet {
			acc.record(string(settle.HideExpired), e.ID)
			continue
		}
		w := memsrcFoldForWire(effSrc, e.ID, res.Reading, res.Corrections, asOfDay, false)
		var hasPartial bool
		var partialReason string
		if !w.NoSend {
			hasPartial, partialReason = settle.ReadingHasUserPartialExclusion(res.Reading, res.Corrections, asOfDay)
		}
		acc.RecordEntry(e, res.Reading, res.Corrections, w, false, hasPartial, partialReason)
	}
	return acc.FinishExtras(extras)
}

// AuditSynthesisDrops evaluates profile summaries and portrait views through
// the exact same claims_read=on synthesis filter used by HubPageWith, returning
// pure count- and ID-only telemetry for offline exit-audit reporting.
func AuditSynthesisDrops(st *store.State, sum *profile.Summary, extras []Extra, asOfDay string, src *exitline.ClaimsSource) exitline.SynthesisFilterAudit {
	var audit exitline.SynthesisFilterAudit
	if st == nil || src == nil || !src.Active() {
		return audit
	}
	effSrc, cleanup := withScopedReadCaches(st, src)
	defer cleanup()
	tombstones := collectRejectedLineages(extras)
	_ = profileItems(st, sum, extras, tombstones, asOfDay, effSrc, &audit)
	views := collectV05Views(extras)
	_ = portraitPoolItemsWithAudit(st, views.portrait, nil, nil, false, exitline.Options{}, asOfDay, nil, effSrc, false, &audit)
	return audit
}
