package store

// Serve-mode memory slimming for v5 split stores:
//   - Lazy MemberSummary release (msLazy + memberSummarySidecar EKIX point lookup + transient batch cache)
//   - Cold-field trimming on hot entries (coldLazy + hotEntriesSidecar EKIX point lookup + transient batch cache)
//
// Invariants (extending the lazy-evidence CoW contract):
//  1. Every lazy map entry records the exact *entry.Entry pointer it applies to (meta.ptr == e), so
//     LiveDelta overlay clones or newly mutated entries never misread stale disk metadata.
//  2. Unloaded MemberSummary and stripped cold fields are NEVER overwritten by Save() or compaction:
//     sidecar diff/compaction preserves their committed disk records verbatim until MutateEntry or
//     HydrateAllEntriesLocked materializes them.
//  3. MutateEntry and cold-tier demotion hydrate all lazy parts (evidence, MemberSummary, cold fields)
//     into a single CoW clone before mutation or serialization.
//  4. Post-commit / lease-release dehydration freezes committed pointers via publishedGen++ and only
//     dehydrates entries whose live pointer strictly matches the committed snapshot pointer.

import (
	"fmt"
	"log"
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// msLazyMeta records lightweight O(1) metadata for an entry whose MemberSummary was released from
// memory and remains persisted in entries/member-summary-gen-N.jsonl.
type msLazyMeta struct {
	ptr               *entry.Entry
	coldClaimsVersion int
	coldClaimsLen     int
}

func makeMSLazyMeta(e *entry.Entry, ms *entry.MemberSummary) msLazyMeta {
	if ms == nil {
		return msLazyMeta{ptr: e}
	}
	return msLazyMeta{
		ptr:               e,
		coldClaimsVersion: ms.ColdClaimsVersion,
		coldClaimsLen:     len(ms.ColdClaims),
	}
}

func entryIsMSLazy(e *entry.Entry, m map[string]msLazyMeta) (msLazyMeta, bool) {
	if e == nil || len(m) == 0 || e.MemberSummary != nil {
		return msLazyMeta{}, false
	}
	meta, ok := m[e.ID]
	if !ok || meta.ptr != e {
		return msLazyMeta{}, false
	}
	return meta, true
}

// coldLazyMeta records lightweight O(1) metadata for an entry whose serve-slimmed cold fields were stripped
// from RAM in serve mode and remain persisted in entries/hot-entries-gen-N.jsonl.
type coldLazyMeta struct {
	ptr             *entry.Entry
	activeDaysLen   int
	hasObserved     bool
	hasImpactAction bool
	hasPitfallFix   bool
	hasLeverageHint bool
}

func entryIsColdLazy(e *entry.Entry, m map[string]coldLazyMeta) (coldLazyMeta, bool) {
	if e == nil || len(m) == 0 {
		return coldLazyMeta{}, false
	}
	meta, ok := m[e.ID]
	if !ok || meta.ptr != e {
		return coldLazyMeta{}, false
	}
	return meta, true
}

// coldEntryFields is a slim projection of the cold fields accessed during batch read passes
// (Publish / overview / ledger), avoiding retaining full *entry.Entry trees in the transient cache.
type coldEntryFields struct {
	activeDays         []string
	observedUserWeeks  []string
	observedSceneTypes []string
	impactAction       string
	pitfall            string
	fix                string
	leverageHint       string
}

func projectColdEntryFields(e *entry.Entry) coldEntryFields {
	if e == nil {
		return coldEntryFields{}
	}
	var hint string
	if e.Leverage != nil {
		hint = e.Leverage.Hint
	}
	return coldEntryFields{
		activeDays:         e.ActiveDays,
		observedUserWeeks:  e.ObservedUserWeeks,
		observedSceneTypes: e.ObservedSceneTypes,
		impactAction:       e.Impact.Action,
		pitfall:            e.Pitfall,
		fix:                e.Fix,
		leverageHint:       hint,
	}
}

// serveTransientEvCap bounds per-scope lazy evidence memo entries so an unexpected full-pool
// point scan cannot retain unbounded heap during a transient batch lease.
const serveTransientEvCap = 8192

// serveTransientCache holds a reference-counted, short-lived batch map of MemberSummaries,
// lightweight cold-field projections, and on-demand lazy evidence slices during batch passes
// (such as Publish pool/index construction or overview/portrait refresh).
// Releasing the final lease drops all references so GC immediately reclaims the cache while
// preserving the published *State pointer identity.
type serveTransientCache struct {
	mu     sync.RWMutex
	refs   int
	evRefs int
	loaded bool
	ms     map[string]*entry.MemberSummary
	cold   map[string]coldEntryFields
	ev     map[string][]entry.Evidence
}

func (c *serveTransientCache) lookupMS(id string) (*entry.MemberSummary, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	if c.refs <= 0 || c.ms == nil {
		c.mu.RUnlock()
		return nil, false
	}
	ms, ok := c.ms[id]
	c.mu.RUnlock()
	return ms, ok
}

func (c *serveTransientCache) lookupCold(id string) (coldEntryFields, bool) {
	if c == nil {
		return coldEntryFields{}, false
	}
	c.mu.RLock()
	if c.refs <= 0 || c.cold == nil {
		c.mu.RUnlock()
		return coldEntryFields{}, false
	}
	f, ok := c.cold[id]
	c.mu.RUnlock()
	return f, ok
}

func (c *serveTransientCache) lookupEv(id string) ([]entry.Evidence, bool) {
	if c == nil || id == "" {
		return nil, false
	}
	c.mu.RLock()
	if (c.refs <= 0 && c.evRefs <= 0) || c.ev == nil {
		c.mu.RUnlock()
		return nil, false
	}
	ev, ok := c.ev[id]
	c.mu.RUnlock()
	return ev, ok
}

func (c *serveTransientCache) storeEv(id string, ev []entry.Evidence) {
	if c == nil || id == "" {
		return
	}
	capped := ev[:len(ev):len(ev)]
	c.mu.Lock()
	if c.refs > 0 || c.evRefs > 0 {
		if c.ev == nil {
			c.ev = make(map[string][]entry.Evidence, 64)
		}
		if _, exists := c.ev[id]; exists || len(c.ev) < serveTransientEvCap {
			c.ev[id] = capped
		}
	}
	c.mu.Unlock()
}

func (c *serveTransientCache) storeEvBatch(batch map[string][]entry.Evidence) {
	if c == nil || len(batch) == 0 {
		return
	}
	c.mu.Lock()
	if c.refs > 0 || c.evRefs > 0 {
		if c.ev == nil {
			c.ev = make(map[string][]entry.Evidence, min(len(batch), serveTransientEvCap))
		}
		for id, ev := range batch {
			if _, exists := c.ev[id]; exists || len(c.ev) < serveTransientEvCap {
				c.ev[id] = ev[:len(ev):len(ev)]
			}
		}
	}
	c.mu.Unlock()
}

// AcquireEvidenceTransient enables scoped memoization of lazy evidence lookups on s without
// loading MemberSummary or cold-field projections. Call the returned release function when the
// pass finishes so GC immediately reclaims the temporary cache with zero resident heap growth.
func (s *State) AcquireEvidenceTransient() func() {
	if s == nil || len(s.evLazy) == 0 || s.evSidecar == nil {
		return func() {}
	}
	tc := s.transient
	if tc == nil {
		return func() {}
	}
	tc.mu.Lock()
	tc.evRefs++
	tc.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			tc.mu.Lock()
			if tc.evRefs > 0 {
				tc.evRefs--
			}
			if tc.refs == 0 && tc.evRefs == 0 {
				tc.ev = nil
			}
			tc.mu.Unlock()
		})
	}
}

// PrefetchEvidenceTransient coalesces lazy evidence sidecar lookups for ids into a single file
// open and block-merged scan when a serve/evidence transient lease is active on s. Safe to call
// concurrently; does nothing when s has no lazy evidence or no active transient lease.
func (s *State) PrefetchEvidenceTransient(ids []string) {
	if s == nil || len(ids) == 0 || len(s.evLazy) == 0 || s.evSidecar == nil {
		return
	}
	tc := s.transient
	if tc == nil {
		return
	}
	tc.mu.RLock()
	active := tc.refs > 0 || tc.evRefs > 0
	if !active || len(tc.ev) >= serveTransientEvCap {
		tc.mu.RUnlock()
		return
	}
	room := serveTransientEvCap - len(tc.ev)
	var missing []string
	seen := make(map[string]struct{}, min(len(ids), room))
	for _, id := range ids {
		if len(missing) >= room {
			break
		}
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		e := s.Entries[id]
		if meta, lazy := entryIsLazy(e, s.evLazy); !lazy || meta.count <= len(e.Evidence) {
			continue
		}
		if tc.ev != nil {
			if _, ok := tc.ev[id]; ok {
				continue
			}
		}
		seen[id] = struct{}{}
		missing = append(missing, id)
	}
	tc.mu.RUnlock()
	if len(missing) == 0 {
		return
	}
	batch, err := s.evSidecar.lookupBatch(missing)
	if err != nil {
		log.Printf("enkeep-memory: evidence sidecar prefetch batch (%d ids) failed: %v", len(missing), err)
	}
	if len(batch) == 0 {
		return
	}
	tc.storeEvBatch(batch)
}

// AcquireServeTransient temporarily streams unloaded MemberSummary and cold-field projections and
// activates scoped lazy-evidence memoization for batch read passes (such as Publish pool/index
// building) without mutating s or its *entry.Entry pointers. Call the returned release function
// when the batch pass completes so GC can reclaim the cache.
func (s *State) AcquireServeTransient() func() {
	if s == nil {
		return func() {}
	}
	needMS := len(s.msLazy) > 0 && s.msSidecar != nil
	needCold := false
	if len(s.coldLazy) > 0 && s.hotSidecar != nil {
		for _, meta := range s.coldLazy {
			if meta.activeDaysLen > 0 || meta.hasObserved || meta.hasImpactAction || meta.hasPitfallFix || meta.hasLeverageHint {
				needCold = true
				break
			}
		}
	}
	needEv := len(s.evLazy) > 0 && s.evSidecar != nil
	if !needMS && !needCold && !needEv {
		return func() {}
	}
	tc := s.transient
	if tc == nil {
		return func() {}
	}
	tc.mu.Lock()
	tc.refs++
	if !tc.loaded {
		if needMS {
			msMap := make(map[string]*entry.MemberSummary, len(s.msLazy))
			if err := s.msSidecar.streamAll(func(id string, m *entry.MemberSummary) {
				if _, want := s.msLazy[id]; want && m != nil {
					msMap[id] = m
				}
			}); err == nil {
				tc.ms = msMap
			}
		}
		if needCold {
			coldMap := make(map[string]coldEntryFields, len(s.coldLazy)/4+16)
			if err := s.hotSidecar.streamAll(func(id string, e *entry.Entry) {
				if meta, want := s.coldLazy[id]; want && e != nil &&
					(meta.activeDaysLen > 0 || meta.hasObserved || meta.hasImpactAction || meta.hasPitfallFix || meta.hasLeverageHint) {
					coldMap[id] = projectColdEntryFields(e)
				}
			}); err == nil {
				tc.cold = coldMap
			}
		}
		tc.loaded = true
	}
	tc.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			tc.mu.Lock()
			if tc.refs > 0 {
				tc.refs--
			}
			if tc.refs == 0 {
				tc.ms = nil
				tc.cold = nil
				tc.loaded = false
				if tc.evRefs == 0 {
					tc.ev = nil
				}
			}
			tc.mu.Unlock()
		})
	}
}

// MemberSummaryOf returns e's MemberSummary, resolving it from the active serve transient cache or
// via an EKIX sparse-index point lookup when lazy MemberSummary release is active. Safe for concurrent readers.
func (s *State) MemberSummaryOf(e *entry.Entry) *entry.MemberSummary {
	if e == nil {
		return nil
	}
	if e.MemberSummary != nil {
		return e.MemberSummary
	}
	if s == nil || len(s.msLazy) == 0 || s.msSidecar == nil {
		return nil
	}
	if _, lazy := entryIsMSLazy(e, s.msLazy); !lazy {
		return nil
	}
	if ms, ok := s.transient.lookupMS(e.ID); ok {
		return ms
	}
	ms, ok, err := s.msSidecar.lookup(e.ID)
	if err != nil || !ok {
		return nil
	}
	return ms
}

// HasLazyMemberSummary reports whether s has lazily released MemberSummary projections on disk.
func (s *State) HasLazyMemberSummary() bool {
	return s != nil && len(s.msLazy) > 0
}

// EntryColdClaimsMeta returns (ColdClaimsVersion, len(ColdClaims)) in O(1) without disk I/O.
func (s *State) EntryColdClaimsMeta(e *entry.Entry) (int, int) {
	if e == nil {
		return 0, 0
	}
	if e.MemberSummary != nil {
		return e.MemberSummary.ColdClaimsVersion, len(e.MemberSummary.ColdClaims)
	}
	if s != nil && len(s.msLazy) > 0 {
		if meta, lazy := entryIsMSLazy(e, s.msLazy); lazy {
			return meta.coldClaimsVersion, meta.coldClaimsLen
		}
	}
	return 0, 0
}

// HasMemberSummary reports whether e has a MemberSummary (either in memory or lazily persisted on
// disk) in O(1) without touching disk.
func (s *State) HasMemberSummary(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if e.MemberSummary != nil {
		return true
	}
	if s == nil || len(s.msLazy) == 0 {
		return false
	}
	_, lazy := entryIsMSLazy(e, s.msLazy)
	return lazy
}

// EntryColdClaimsVersion returns e's MemberSummary.ColdClaimsVersion in O(1) without disk I/O.
func (s *State) EntryColdClaimsVersion(e *entry.Entry) int {
	if e == nil {
		return 0
	}
	if e.MemberSummary != nil {
		return e.MemberSummary.ColdClaimsVersion
	}
	if s == nil || len(s.msLazy) == 0 {
		return 0
	}
	if meta, lazy := entryIsMSLazy(e, s.msLazy); lazy {
		return meta.coldClaimsVersion
	}
	return 0
}

// EntryColdClaimsReady reports whether e carries a current-version ColdClaims summary in O(1)
// without touching disk.
func (s *State) EntryColdClaimsReady(e *entry.Entry) bool {
	return s.EntryColdClaimsVersion(e) == entry.ColdClaimsSummaryVersion
}

// EntryColdClaimsLen returns len(e.MemberSummary.ColdClaims) in O(1) without touching disk.
func (s *State) EntryColdClaimsLen(e *entry.Entry) int {
	if e == nil {
		return 0
	}
	if e.MemberSummary != nil {
		return len(e.MemberSummary.ColdClaims)
	}
	if s == nil || len(s.msLazy) == 0 {
		return 0
	}
	if meta, lazy := entryIsMSLazy(e, s.msLazy); lazy {
		return meta.coldClaimsLen
	}
	return 0
}

func (s *State) lookupColdFields(e *entry.Entry) (coldEntryFields, bool) {
	if s == nil || e == nil || s.hotSidecar == nil {
		return coldEntryFields{}, false
	}
	if cached, ok := s.transient.lookupCold(e.ID); ok {
		return cached, true
	}
	diskE, ok, err := s.hotSidecar.lookup(e.ID)
	if err != nil || !ok || diskE == nil {
		return coldEntryFields{}, false
	}
	return projectColdEntryFields(diskE), true
}

func (s *State) lookupFullDiskEntry(e *entry.Entry) *entry.Entry {
	if s == nil || e == nil || s.hotSidecar == nil {
		return nil
	}
	diskE, ok, err := s.hotSidecar.lookup(e.ID)
	if err != nil || !ok {
		return nil
	}
	return diskE
}

// EntryActiveDaysCount returns len(e.ActiveDays) in O(1) without touching disk.
func (s *State) EntryActiveDaysCount(e *entry.Entry) int {
	if e == nil {
		return 0
	}
	if len(e.ActiveDays) > 0 {
		return len(e.ActiveDays)
	}
	if s != nil {
		if meta, slim := entryIsColdLazy(e, s.coldLazy); slim {
			return meta.activeDaysLen
		}
	}
	return 0
}

// EntryActiveDays returns e.ActiveDays, resolving via the serve transient cache or EKIX lookup when
// stripped in serve mode.
func (s *State) EntryActiveDays(e *entry.Entry) []string {
	if e == nil {
		return nil
	}
	if len(e.ActiveDays) > 0 {
		return e.ActiveDays
	}
	if s == nil {
		return nil
	}
	meta, slim := entryIsColdLazy(e, s.coldLazy)
	if !slim || meta.activeDaysLen == 0 {
		return nil
	}
	if f, ok := s.lookupColdFields(e); ok {
		return f.activeDays
	}
	return nil
}

// EntryObservedProvenance returns e's (ObservedUserWeeks, ObservedSceneTypes), resolving via the
// serve transient cache or EKIX lookup when stripped in serve mode.
func (s *State) EntryObservedProvenance(e *entry.Entry) ([]string, []string) {
	if e == nil {
		return nil, nil
	}
	if len(e.ObservedUserWeeks) > 0 || len(e.ObservedSceneTypes) > 0 {
		return e.ObservedUserWeeks, e.ObservedSceneTypes
	}
	if s == nil {
		return nil, nil
	}
	meta, slim := entryIsColdLazy(e, s.coldLazy)
	if !slim || !meta.hasObserved {
		return nil, nil
	}
	if f, ok := s.lookupColdFields(e); ok {
		return f.observedUserWeeks, f.observedSceneTypes
	}
	return nil, nil
}

// EntryImpactAction returns e.Impact.Action, resolving via the serve transient cache or EKIX lookup
// when stripped in serve mode.
func (s *State) EntryImpactAction(e *entry.Entry) string {
	if e == nil {
		return ""
	}
	if e.Impact.Action != "" {
		return e.Impact.Action
	}
	if s == nil {
		return ""
	}
	meta, slim := entryIsColdLazy(e, s.coldLazy)
	if !slim || !meta.hasImpactAction {
		return ""
	}
	if f, ok := s.lookupColdFields(e); ok {
		return f.impactAction
	}
	return ""
}

// EntryPitfallFix returns (e.Pitfall, e.Fix), resolving via the serve transient cache or EKIX lookup
// when stripped on work-methodology or non-live entries in serve mode.
func (s *State) EntryPitfallFix(e *entry.Entry) (string, string) {
	if e == nil {
		return "", ""
	}
	if e.Pitfall != "" || e.Fix != "" {
		return e.Pitfall, e.Fix
	}
	if s == nil {
		return "", ""
	}
	meta, slim := entryIsColdLazy(e, s.coldLazy)
	if !slim || !meta.hasPitfallFix {
		return "", ""
	}
	if f, ok := s.lookupColdFields(e); ok {
		return f.pitfall, f.fix
	}
	return "", ""
}

// EntryLeverageHint returns e.Leverage.Hint, resolving via the serve transient cache or EKIX lookup
// when stripped in serve mode.
func (s *State) EntryLeverageHint(e *entry.Entry) string {
	if e == nil || e.Leverage == nil {
		return ""
	}
	if e.Leverage.Hint != "" {
		return e.Leverage.Hint
	}
	if s == nil {
		return ""
	}
	meta, slim := entryIsColdLazy(e, s.coldLazy)
	if !slim || !meta.hasLeverageHint {
		return ""
	}
	if f, ok := s.lookupColdFields(e); ok {
		return f.leverageHint
	}
	return ""
}

// HydrateEntryView returns a read-only view of e with all lazy fields (serve-slimmed cold fields,
// MemberSummary, and complete evidence) restored via EKIX point lookups. When e has no lazy fields
// on s, e itself is returned with zero allocation.
func (s *State) HydrateEntryView(e *entry.Entry) *entry.Entry {
	if e == nil || s == nil {
		return e
	}
	_, evLazy := entryIsLazy(e, s.evLazy)
	_, msLazy := entryIsMSLazy(e, s.msLazy)
	_, coldLazy := entryIsColdLazy(e, s.coldLazy)
	if !evLazy && !msLazy && !coldLazy {
		return e
	}
	cp := e.Clone()
	if coldLazy && s.hotSidecar != nil {
		if diskE := s.lookupFullDiskEntry(e); diskE != nil {
			restoreEntryColdFieldsInPlace(cp, diskE)
		}
	}
	if msLazy {
		cp.MemberSummary = s.MemberSummaryOf(e)
	}
	if evLazy {
		cp.Evidence = s.EntryEvidence(e)
	}
	return cp
}

// stripEntryColdFieldsInPlace strips serve-slimmed cold fields from a writable entry e in place and returns
// its coldLazyMeta and whether any field was actually removed.
func stripEntryColdFieldsInPlace(e *entry.Entry) (coldLazyMeta, bool) {
	if e == nil {
		return coldLazyMeta{}, false
	}
	meta := coldLazyMeta{
		ptr:             e,
		activeDaysLen:   len(e.ActiveDays),
		hasObserved:     len(e.ObservedUserWeeks) > 0 || len(e.ObservedSceneTypes) > 0,
		hasImpactAction: e.Impact.Action != "",
		hasPitfallFix:   e.Pitfall != "" || e.Fix != "",
		hasLeverageHint: e.Leverage != nil && e.Leverage.Hint != "",
	}
	stripped := false

	if e.Default != "" {
		e.Default = ""
		stripped = true
	}
	if e.OriginVersion != "" {
		e.OriginVersion = ""
		stripped = true
	}
	if e.IngestedAt != "" {
		e.IngestedAt = ""
		stripped = true
	}
	if e.Qual != "" {
		e.Qual = ""
		stripped = true
	}
	if len(e.ActiveDays) > 0 {
		e.ActiveDays = nil
		stripped = true
	}
	if len(e.ObservedUserWeeks) > 0 {
		e.ObservedUserWeeks = nil
		stripped = true
	}
	if len(e.ObservedSceneTypes) > 0 {
		e.ObservedSceneTypes = nil
		stripped = true
	}
	if e.Impact.Action != "" {
		e.Impact.Action = ""
		stripped = true
	}
	if e.Leverage != nil && e.Leverage.Hint != "" {
		lv := *e.Leverage
		lv.Hint = ""
		e.Leverage = &lv
		stripped = true
	}
	if e.Seed != nil && (e.Seed.Text != "" || e.Seed.Imported != "") {
		sd := *e.Seed
		sd.Text = ""
		sd.Imported = ""
		e.Seed = &sd
		stripped = true
	}
	if e.Export != nil && e.Export.At != "" {
		ex := *e.Export
		ex.At = ""
		e.Export = &ex
		stripped = true
	}
	if len(e.Verdicts) > 0 {
		needVerdictTrim := false
		for i := range e.Verdicts {
			if e.Verdicts[i].Note != "" || e.Verdicts[i].At != "" {
				needVerdictTrim = true
				break
			}
		}
		if needVerdictTrim {
			vs := make([]entry.Verdict, len(e.Verdicts))
			for i, v := range e.Verdicts {
				vs[i] = entry.Verdict{Mark: v.Mark, By: v.By}
			}
			e.Verdicts = vs
			stripped = true
		}
	}
	if entry.IsWorkMethodFacet(e.Facet) {
		if e.Why != "" {
			e.Why = ""
			stripped = true
		}
		if e.Pitfall != "" {
			e.Pitfall = ""
			stripped = true
		}
		if e.Fix != "" {
			e.Fix = ""
			stripped = true
		}
	}
	if !e.Live() {
		if e.Situation != "" {
			e.Situation = ""
			stripped = true
		}
		if len(e.Situations) > 0 {
			e.Situations = nil
			stripped = true
		}
		if e.Choice != "" {
			e.Choice = ""
			stripped = true
		}
		if e.Rejected != "" {
			e.Rejected = ""
			stripped = true
		}
		if e.Why != "" {
			e.Why = ""
			stripped = true
		}
		if e.Pitfall != "" {
			e.Pitfall = ""
			stripped = true
		}
		if e.Fix != "" {
			e.Fix = ""
			stripped = true
		}
		if e.Exception != "" {
			e.Exception = ""
			stripped = true
		}
	}
	return meta, stripped
}

// restoreEntryColdFieldsInPlace restores all serve-slimmed cold fields from full on-disk entry src into
// writable entry dst without overwriting hot fields that may have been updated independently.
func restoreEntryColdFieldsInPlace(dst, src *entry.Entry) {
	if dst == nil || src == nil {
		return
	}
	dst.Default = src.Default
	dst.OriginVersion = src.OriginVersion
	dst.IngestedAt = src.IngestedAt
	dst.Qual = src.Qual
	dst.ActiveDays = slices.Clone(src.ActiveDays)
	dst.ObservedUserWeeks = slices.Clone(src.ObservedUserWeeks)
	dst.ObservedSceneTypes = slices.Clone(src.ObservedSceneTypes)
	dst.Impact.Action = src.Impact.Action
	if src.Leverage != nil {
		if dst.Leverage != nil {
			lv := *dst.Leverage
			lv.Hint = src.Leverage.Hint
			dst.Leverage = &lv
		} else {
			lv := *src.Leverage
			dst.Leverage = &lv
		}
	}
	if src.Seed != nil {
		if dst.Seed != nil {
			sd := *dst.Seed
			sd.Text = src.Seed.Text
			sd.Imported = src.Seed.Imported
			dst.Seed = &sd
		} else {
			sd := *src.Seed
			dst.Seed = &sd
		}
	}
	if src.Export != nil {
		if dst.Export != nil {
			ex := *dst.Export
			ex.At = src.Export.At
			dst.Export = &ex
		} else {
			ex := *src.Export
			dst.Export = &ex
		}
	}
	if len(src.Verdicts) > 0 && len(dst.Verdicts) == len(src.Verdicts) {
		vs := make([]entry.Verdict, len(dst.Verdicts))
		for i := range dst.Verdicts {
			vs[i] = dst.Verdicts[i]
			if vs[i].Note == "" {
				vs[i].Note = src.Verdicts[i].Note
			}
			if vs[i].At == "" {
				vs[i].At = src.Verdicts[i].At
			}
		}
		dst.Verdicts = vs
	} else if len(src.Verdicts) > 0 && len(dst.Verdicts) == 0 {
		dst.Verdicts = slices.Clone(src.Verdicts)
	}
	if entry.IsWorkMethodFacet(dst.Facet) {
		if dst.Why == "" {
			dst.Why = src.Why
		}
		if dst.Pitfall == "" {
			dst.Pitfall = src.Pitfall
		}
		if dst.Fix == "" {
			dst.Fix = src.Fix
		}
	}
	if !dst.Live() {
		if dst.Situation == "" {
			dst.Situation = src.Situation
		}
		if len(dst.Situations) == 0 && len(src.Situations) > 0 {
			dst.Situations = slices.Clone(src.Situations)
		}
		if dst.Choice == "" {
			dst.Choice = src.Choice
		}
		if dst.Rejected == "" {
			dst.Rejected = src.Rejected
		}
		if dst.Why == "" {
			dst.Why = src.Why
		}
		if dst.Pitfall == "" {
			dst.Pitfall = src.Pitfall
		}
		if dst.Fix == "" {
			dst.Fix = src.Fix
		}
		if dst.Exception == "" {
			dst.Exception = src.Exception
		}
	}
}

// --- Store-level unified hydration, dehydration, and lazy-map CoW maintenance ---

func (s *Store) HotEntriesReadCount() int64 {
	if s == nil || s.S == nil || s.S.hotSidecar == nil {
		return 0
	}
	return s.S.hotSidecar.ReadCount()
}

func (s *Store) MemberSummaryReadCount() int64 {
	if s == nil || s.S == nil || s.S.msSidecar == nil {
		return 0
	}
	return s.S.msSidecar.ReadCount()
}

func (s *Store) anyServeLazyActive() bool {
	return s != nil && s.split != nil && (s.openOpts.LazyEvidence || s.openOpts.LazyMemberSummary || s.openOpts.SlimServeEntries)
}

func (s *Store) deleteMSLazyKeyLocked(id string) {
	if s == nil || s.S == nil || len(s.S.msLazy) == 0 {
		return
	}
	if _, ok := s.S.msLazy[id]; !ok {
		return
	}
	if s.publishedGen > 0 && s.msLazyGen <= s.publishedGen {
		s.S.msLazy = maps.Clone(s.S.msLazy)
		s.msLazyGen = s.publishedGen + 1
	}
	delete(s.S.msLazy, id)
	if len(s.S.msLazy) == 0 {
		s.S.msLazy = nil
	}
}

func (s *Store) deleteColdLazyKeyLocked(id string) {
	if s == nil || s.S == nil || len(s.S.coldLazy) == 0 {
		return
	}
	if _, ok := s.S.coldLazy[id]; !ok {
		return
	}
	if s.publishedGen > 0 && s.coldLazyGen <= s.publishedGen {
		s.S.coldLazy = maps.Clone(s.S.coldLazy)
		s.coldLazyGen = s.publishedGen + 1
	}
	delete(s.S.coldLazy, id)
	if len(s.S.coldLazy) == 0 {
		s.S.coldLazy = nil
	}
}

func (s *Store) clearMSLazyLocked() {
	if s == nil || s.S == nil {
		return
	}
	s.S.msLazy = nil
	if s.publishedGen > 0 {
		s.msLazyGen = s.publishedGen + 1
	}
}

func (s *Store) clearColdLazyLocked() {
	if s == nil || s.S == nil {
		return
	}
	s.S.coldLazy = nil
	if s.publishedGen > 0 {
		s.coldLazyGen = s.publishedGen + 1
	}
}

func (s *Store) deleteEntryLazyKeysLocked(id string) {
	s.deleteEvLazyKeyLocked(id)
	s.deleteMSLazyKeyLocked(id)
	s.deleteColdLazyKeyLocked(id)
}

// propagateEntryLazyPtrLocked updates evLazy, msLazy, and coldLazy pointer bindings when an entry is cloned
// for partial hydration or CoW mutation while keeping other dimensions lazy.
func (s *Store) propagateEntryLazyPtrLocked(id string, oldPtr, newPtr *entry.Entry) {
	if s == nil || s.S == nil || oldPtr == nil || newPtr == nil || oldPtr == newPtr {
		return
	}
	if meta, ok := s.S.evLazy[id]; ok && meta.ptr == oldPtr {
		if s.publishedGen > 0 && s.evLazyGen <= s.publishedGen {
			s.S.evLazy = maps.Clone(s.S.evLazy)
			s.evLazyGen = s.publishedGen + 1
		}
		meta.ptr = newPtr
		s.S.evLazy[id] = meta
	}
	if meta, ok := s.S.msLazy[id]; ok && meta.ptr == oldPtr {
		if s.publishedGen > 0 && s.msLazyGen <= s.publishedGen {
			s.S.msLazy = maps.Clone(s.S.msLazy)
			s.msLazyGen = s.publishedGen + 1
		}
		meta.ptr = newPtr
		s.S.msLazy[id] = meta
	}
	if meta, ok := s.S.coldLazy[id]; ok && meta.ptr == oldPtr {
		if s.publishedGen > 0 && s.coldLazyGen <= s.publishedGen {
			s.S.coldLazy = maps.Clone(s.S.coldLazy)
			s.coldLazyGen = s.publishedGen + 1
		}
		meta.ptr = newPtr
		s.S.coldLazy[id] = meta
	}
}

// HydrateEntryFullLocked materializes all lazy fields of id (complete evidence, MemberSummary, and
// serve-slimmed cold fields) into a single CoW-safe entry pointer. On any sidecar read error or
// missing record, the corresponding lazy key is NEVER deleted and s.hydrateErr is set fail-closed
// so a subsequent Save() refuses to overwrite on-disk cold fields or emit false tombstones.
// Call with s.mu held.
func (s *Store) HydrateEntryFullLocked(id string) {
	if s == nil || s.S == nil {
		return
	}
	e := s.S.Entries[id]
	if e == nil {
		return
	}
	evMeta, evLazy := entryIsLazy(e, s.S.evLazy)
	_, msLazy := entryIsMSLazy(e, s.S.msLazy)
	_, coldLazy := entryIsColdLazy(e, s.S.coldLazy)
	if !evLazy && !msLazy && !coldLazy {
		return
	}

	var (
		ev      []entry.Evidence
		evOK    bool
		ms      *entry.MemberSummary
		msOK    bool
		diskE   *entry.Entry
		coldOK  bool
		failErr error
	)
	recordFail := func(err error) {
		if failErr == nil {
			failErr = err
		}
		if s.hydrateErr == nil {
			s.hydrateErr = err
		}
		log.Printf("enkeep-memory: store hydrate %s failed (save blocked until reload): %v", id, err)
	}
	if evLazy {
		if s.S.evSidecar == nil {
			recordFail(fmt.Errorf("evidence sidecar missing for lazy entry %s", id))
		} else if got, ok, err := s.S.evSidecar.lookup(id); err != nil {
			recordFail(fmt.Errorf("evidence sidecar read %s: %w", id, err))
		} else if !ok || len(got) == 0 {
			recordFail(fmt.Errorf("evidence sidecar missing record %s", id))
		} else {
			ev = got
			evOK = true
		}
	}
	if msLazy {
		if s.S.msSidecar == nil {
			recordFail(fmt.Errorf("member summary sidecar missing for lazy entry %s", id))
		} else if got, ok, err := s.S.msSidecar.lookup(id); err != nil {
			recordFail(fmt.Errorf("member summary sidecar read %s: %w", id, err))
		} else if !ok || got == nil {
			recordFail(fmt.Errorf("member summary sidecar missing record %s", id))
		} else {
			ms = got
			msOK = true
		}
	}
	if coldLazy {
		if s.S.hotSidecar == nil {
			recordFail(fmt.Errorf("hot entries sidecar missing for lazy entry %s", id))
		} else if got, ok, err := s.S.hotSidecar.lookup(id); err != nil {
			recordFail(fmt.Errorf("hot entries sidecar read %s: %w", id, err))
		} else if !ok || got == nil {
			recordFail(fmt.Errorf("hot entries sidecar missing record %s", id))
		} else {
			diskE = got
			coldOK = true
		}
	}
	if !evOK && !msOK && !coldOK {
		return
	}

	if s.publishedGen > 0 && e.Gen() <= s.publishedGen {
		orig := e
		cp := e.Clone()
		cp.SetGen(s.publishedGen + 1)
		s.S.Entries[id] = cp
		s.propagateEntryLazyPtrLocked(id, orig, cp)
		e = cp
	}
	if evOK {
		e.Evidence = ev
		if len(e.Evidence) >= evMeta.count {
			s.deleteEvLazyKeyLocked(id)
		}
	}
	if msOK {
		e.MemberSummary = ms
		s.deleteMSLazyKeyLocked(id)
	}
	if coldOK {
		restoreEntryColdFieldsInPlace(e, diskE)
		s.deleteColdLazyKeyLocked(id)
	}
}

// HydrateAllEntriesLocked materializes all lazy evidence, MemberSummaries, and serve-slimmed cold fields back
// into s.S.Entries in streaming order (e.g. before source-forget scrubs, secret redaction, write
// passes, or split rehydration). When ledger leases are held, freshly hydrated committed pointers
// are frozen and recorded in pendingDehydrateEntries so ReleaseLedger re-dehydrates untouched
// entries automatically. Call with s.mu held.
func (s *Store) HydrateAllEntriesLocked() error {
	if s == nil || s.S == nil {
		return nil
	}
	s.hydrateAllCount.Add(1)
	needEv := len(s.S.evLazy) > 0 && s.S.evSidecar != nil
	needMS := len(s.S.msLazy) > 0 && s.S.msSidecar != nil
	needCold := len(s.S.coldLazy) > 0 && s.S.hotSidecar != nil
	if !needEv && !needMS && !needCold {
		return nil
	}

	nextGen := uint64(0)
	if s.publishedGen > 0 {
		nextGen = s.publishedGen + 1
	}
	trackPending := s.anyServeLazyActive() && !s.TxnActive() && s.totalLedgerRefs() > 0
	var hydrated map[string]*entry.Entry
	ensureWritable := func(id string, e *entry.Entry) *entry.Entry {
		if nextGen > 0 && e.Gen() <= s.publishedGen {
			cp := e.Clone()
			cp.SetGen(nextGen)
			s.S.Entries[id] = cp
			s.propagateEntryLazyPtrLocked(id, e, cp)
			e = cp
		}
		if trackPending {
			if hydrated == nil {
				hydrated = make(map[string]*entry.Entry, max(len(s.S.evLazy), max(len(s.S.msLazy), len(s.S.coldLazy))))
			}
			hydrated[id] = e
		}
		return e
	}

	if needCold {
		if err := s.S.hotSidecar.streamAll(func(id string, diskE *entry.Entry) {
			e := s.S.Entries[id]
			if e == nil || diskE == nil {
				return
			}
			if _, slim := entryIsColdLazy(e, s.S.coldLazy); !slim {
				return
			}
			e = ensureWritable(id, e)
			restoreEntryColdFieldsInPlace(e, diskE)
		}); err != nil {
			return err
		}
		s.clearColdLazyLocked()
	}

	if needMS {
		if err := s.S.msSidecar.streamAll(func(id string, m *entry.MemberSummary) {
			e := s.S.Entries[id]
			if e == nil || m == nil {
				return
			}
			if _, lazy := entryIsMSLazy(e, s.S.msLazy); !lazy {
				return
			}
			e = ensureWritable(id, e)
			e.MemberSummary = m
		}); err != nil {
			return err
		}
		s.clearMSLazyLocked()
	}

	if needEv {
		es := s.S.evSidecar
		es.ioMu.RLock()
		gen, size := es.gen, es.size
		var err error
		if gen > 0 {
			_, err = loadEvidenceSidecar(s.Dir, gen, size, func(id string, ev []entry.Evidence) {
				e := s.S.Entries[id]
				if e == nil {
					return
				}
				if _, lazy := entryIsLazy(e, s.S.evLazy); !lazy {
					return
				}
				e = ensureWritable(id, e)
				e.Evidence = ev
			})
		}
		es.ioMu.RUnlock()
		if err != nil {
			return err
		}
		s.clearEvLazyLocked()
	}

	if len(hydrated) > 0 {
		s.publishedGen++
		if s.pendingDehydrateEntries == nil {
			s.pendingDehydrateEntries = hydrated
		} else {
			maps.Copy(s.pendingDehydrateEntries, hydrated)
		}
	}
	return nil
}

// dehydrateServeEntriesImpl dehydrates enabled lazy dimensions (evidence, MemberSummary, serve-slimmed cold
// fields) in at most one CoW clone per entry. When committed != nil, ONLY entries whose current
// pointer in s.S.Entries strictly equals committed[id] are dehydrated.
func (s *Store) dehydrateServeEntriesImpl(committed map[string]*entry.Entry) {
	if s == nil || s.S == nil || s.split == nil {
		return
	}
	doEv := s.openOpts.LazyEvidence && s.S.evSidecar != nil
	doMS := s.openOpts.LazyMemberSummary && s.S.msSidecar.hasGen()
	doCold := s.openOpts.SlimServeEntries && s.S.hotSidecar.hasGen()
	if !doEv && !doMS && !doCold {
		return
	}
	if committed == nil {
		s.pendingDehydrateEntries = nil
	}
	nextGen := uint64(0)
	if s.publishedGen > 0 {
		nextGen = s.publishedGen + 1
	}

	var evMap map[string]lazyEvidenceMeta
	var msMap map[string]msLazyMeta
	var coldMap map[string]coldLazyMeta
	evChanged, msChanged, coldChanged := false, false, false

	for id, e := range s.S.Entries {
		if e == nil {
			continue
		}
		if committed != nil {
			snapE, ok := committed[id]
			if !ok || snapE != e {
				continue
			}
		}

		wantEv := false
		if doEv && evidenceExternal(e) {
			if _, already := entryIsLazy(e, s.S.evLazy); !already {
				wantEv = true
			}
		}
		wantMS := doMS && e.MemberSummary != nil
		wantCold := false
		if doCold {
			if _, already := entryIsColdLazy(e, s.S.coldLazy); !already {
				wantCold = true
			}
		}
		if !wantEv && !wantMS && !wantCold {
			continue
		}

		// Quick pre-check for wantCold when neither wantEv nor wantMS needs a clone, so entries
		// with no cold fields populated do not incur an unnecessary Clone().
		if !wantEv && !wantMS && wantCold && !entryHasStrippableColdFields(e) {
			continue
		}

		orig := e
		if nextGen > 0 && e.Gen() <= s.publishedGen {
			cp := e.Clone()
			cp.SetGen(nextGen)
			s.S.Entries[id] = cp
			e = cp
		}

		// If e was cloned, keep any already-lazy pointers bound to the new pointer.
		if e != orig {
			if meta, ok := s.S.evLazy[id]; ok && meta.ptr == orig {
				if evMap == nil {
					evMap = make(map[string]lazyEvidenceMeta, len(s.S.evLazy)+64)
					maps.Copy(evMap, s.S.evLazy)
				}
				meta.ptr = e
				evMap[id] = meta
				evChanged = true
			}
			if meta, ok := s.S.msLazy[id]; ok && meta.ptr == orig {
				if msMap == nil {
					msMap = make(map[string]msLazyMeta, len(s.S.msLazy)+64)
					maps.Copy(msMap, s.S.msLazy)
				}
				meta.ptr = e
				msMap[id] = meta
				msChanged = true
			}
			if meta, ok := s.S.coldLazy[id]; ok && meta.ptr == orig {
				if coldMap == nil {
					coldMap = make(map[string]coldLazyMeta, len(s.S.coldLazy)+64)
					maps.Copy(coldMap, s.S.coldLazy)
				}
				meta.ptr = e
				coldMap[id] = meta
				coldChanged = true
			}
		}

		if wantEv {
			meta := makeLazyEvidenceMeta(e, e.Evidence)
			// Allocate a fresh 1-element slice to disconnect the backing array of the full evidence slice.
			e.Evidence = []entry.Evidence{e.Evidence[len(e.Evidence)-1]}
			if evMap == nil {
				evMap = make(map[string]lazyEvidenceMeta, len(s.S.evLazy)+256)
				maps.Copy(evMap, s.S.evLazy)
			}
			evMap[id] = meta
			evChanged = true
		}
		if wantMS {
			meta := makeMSLazyMeta(e, e.MemberSummary)
			e.MemberSummary = nil
			if msMap == nil {
				msMap = make(map[string]msLazyMeta, len(s.S.msLazy)+256)
				maps.Copy(msMap, s.S.msLazy)
			}
			msMap[id] = meta
			msChanged = true
		}
		if wantCold {
			if meta, stripped := stripEntryColdFieldsInPlace(e); stripped {
				if coldMap == nil {
					coldMap = make(map[string]coldLazyMeta, len(s.S.coldLazy)+256)
					maps.Copy(coldMap, s.S.coldLazy)
				}
				coldMap[id] = meta
				coldChanged = true
			}
		}
	}

	// Prune orphan lazy keys whose entries are no longer present in s.S.Entries (CoW-safe).
	if len(s.S.evLazy) > 0 {
		for id := range s.S.evLazy {
			if s.S.Entries[id] == nil {
				if evMap == nil {
					evMap = make(map[string]lazyEvidenceMeta, len(s.S.evLazy))
					maps.Copy(evMap, s.S.evLazy)
				}
				delete(evMap, id)
				evChanged = true
			}
		}
	}
	if len(s.S.msLazy) > 0 {
		for id := range s.S.msLazy {
			if s.S.Entries[id] == nil {
				if msMap == nil {
					msMap = make(map[string]msLazyMeta, len(s.S.msLazy))
					maps.Copy(msMap, s.S.msLazy)
				}
				delete(msMap, id)
				msChanged = true
			}
		}
	}
	if len(s.S.coldLazy) > 0 {
		for id := range s.S.coldLazy {
			if s.S.Entries[id] == nil {
				if coldMap == nil {
					coldMap = make(map[string]coldLazyMeta, len(s.S.coldLazy))
					maps.Copy(coldMap, s.S.coldLazy)
				}
				delete(coldMap, id)
				coldChanged = true
			}
		}
	}

	if evChanged {
		if len(evMap) == 0 {
			evMap = nil
		}
		s.S.evLazy = evMap
		if nextGen > 0 {
			s.evLazyGen = nextGen
		}
	}
	if msChanged {
		if len(msMap) == 0 {
			msMap = nil
		}
		s.S.msLazy = msMap
		if nextGen > 0 {
			s.msLazyGen = nextGen
		}
	}
	if coldChanged {
		if len(coldMap) == 0 {
			coldMap = nil
		}
		s.S.coldLazy = coldMap
		if nextGen > 0 {
			s.coldLazyGen = nextGen
		}
	}
}

func entryHasStrippableColdFields(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if e.Default != "" || e.OriginVersion != "" || e.IngestedAt != "" || e.Qual != "" ||
		len(e.ActiveDays) > 0 || len(e.ObservedUserWeeks) > 0 || len(e.ObservedSceneTypes) > 0 ||
		e.Impact.Action != "" {
		return true
	}
	if e.Leverage != nil && e.Leverage.Hint != "" {
		return true
	}
	if e.Seed != nil && (e.Seed.Text != "" || e.Seed.Imported != "") {
		return true
	}
	if e.Export != nil && e.Export.At != "" {
		return true
	}
	for i := range e.Verdicts {
		if e.Verdicts[i].Note != "" || e.Verdicts[i].At != "" {
			return true
		}
	}
	if entry.IsWorkMethodFacet(e.Facet) && (e.Why != "" || e.Pitfall != "" || e.Fix != "") {
		return true
	}
	if !e.Live() && (e.Situation != "" || len(e.Situations) > 0 || e.Choice != "" || e.Rejected != "" ||
		e.Why != "" || e.Pitfall != "" || e.Fix != "" || e.Exception != "") {
		return true
	}
	return false
}

// DehydrateServeEntriesLocked dehydrates all enabled serve-mode lazy entry dimensions (evidence,
// MemberSummary, serve-slimmed cold fields) strictly after a full commit. Call with s.mu held.
func (s *Store) DehydrateServeEntriesLocked() {
	s.dehydrateServeEntriesImpl(nil)
}

// dehydrateCommittedServeEntriesLocked dehydrates only entries whose current pointer strictly
// matches committed[id]. Call with s.mu held.
func (s *Store) dehydrateCommittedServeEntriesLocked(committed map[string]*entry.Entry) {
	if len(committed) == 0 {
		return
	}
	s.dehydrateServeEntriesImpl(committed)
}
