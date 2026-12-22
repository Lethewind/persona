package curate

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// claimsMaxAuditGroups is the group-count threshold tracked by exit audits.
const claimsMaxAuditGroups = 16

// BuildClaimsSource constructs the shared exitline.ClaimsSource used by
// curate, overview, and export so every reader shares one entry lookup
// (hot+cold via store.EntryLookup), one correction grouping rule
// (settle.DefaultCorrectionGroupID, matching the writer), one project list
// projection (settle.KnownProjectsFromKB), one main-space normalization, and
// one pre-built O(1) correction index.
func BuildClaimsSource(
	st *store.State,
	mode string,
	corrLog []settle.ApplicabilityLogEvent,
	corrIdx *settle.ApplicabilityCorrectionIndex,
	corrLoaded bool,
	mainSpaceNames []string,
	todoClosed map[string]string,
) *exitline.ClaimsSource {
	normMode := NormalizeClaimsRead(mode)
	if normMode != ClaimsReadOn {
		return &exitline.ClaimsSource{Mode: normMode}
	}
	if corrIdx == nil && corrLoaded && len(corrLog) > 0 {
		corrIdx = settle.NewApplicabilityCorrectionIndex(corrLog)
	}
	known := stateKnownProjects(st)
	mains := settle.NormalizeMainSpaceNames(mainSpaceNames)
	var readable func(*entry.Entry, *entry.Claims) (bool, string)
	var entryEvidence func(*entry.Entry) []entry.Evidence
	var entrySelfFact func(*entry.Entry) bool
	var entryEvCount func(*entry.Entry) int
	var msOf func(*entry.Entry) *entry.MemberSummary
	var msMeta func(*entry.Entry) (int, int)
	if st != nil && st.HasLazyEvidence() {
		readable = st.ClaimsReadable
		entryEvidence = st.EntryEvidence
		entrySelfFact = st.EntrySelfFact
		entryEvCount = st.EntryEvidenceCount
	}
	if st != nil && st.HasLazyMemberSummary() {
		msOf = st.MemberSummaryOf
		msMeta = st.EntryColdClaimsMeta
	}
	return &exitline.ClaimsSource{
		Mode:               ClaimsReadOn,
		Lookup:             store.EntryLookup(st),
		HotLookup:          store.HotEntryLookup(st),
		LookupUncached:     st != nil,
		Corrections:        corrLog,
		CorrectionIndex:    corrIdx,
		CorrectionsLoaded:  corrLoaded,
		GroupOf:            settle.DefaultCorrectionGroupID,
		KnownProjects:      known,
		KnownProjectSet:    settle.BindKnownProjectSet(known),
		MainSpaceNames:     mains,
		MainSpaceNameSet:   settle.BindMainSpaceNameSet(mains),
		TodoClosed:         todoClosed,
		ClaimsReadable:     readable,
		EntryEvidence:      entryEvidence,
		EntrySelfFact:      entrySelfFact,
		EntryEvidenceCount: entryEvCount,
		MemberSummaryOf:    msOf,
		MemberSummaryMeta:  msMeta,
	}
}

// ReadStateEntryClaimsWithSource reads e through the single shared
// exitline.ReadingFromEntriesResolved entry point using src.
func ReadStateEntryClaimsWithSource(
	src *exitline.ClaimsSource,
	e *entry.Entry,
) (settle.ClaimsReading, []settle.ClaimsCorrection) {
	if e == nil {
		return settle.ClaimsReading{}, nil
	}
	rr := exitline.ReadingFromEntriesResolved(src, e.ID, []*entry.Entry{e}, settle.ClaimsContext{})
	return rr.Reading, rr.Corrections
}

func stateKnownProjects(st *store.State) []string {
	if st == nil || st.Exits == nil {
		return nil
	}
	return settle.KnownProjectsFromKB(st.Exits.Projects)
}

// ClaimsAuditOptions configures AuditClaimsState. All outputs carry counts and
// entry/event IDs only (never raw entry text or quotes).
// CarrierAliasAttacher is installed by the extension's main package. It
// resolves carrier/entry transition aliases through the one shared resolver
// and attaches them to src, so daily static exits and online reads cannot
// silently use different correction groups.
type CarrierAliasAttacher func(src *exitline.ClaimsSource, dir string, st *store.State, corrLog []settle.ApplicabilityLogEvent, unifiedLine bool)

// DefaultCarrierAliasAttacher is set once at extension startup. It is nil in
// isolated curate package tests that do not link the main package.
var DefaultCarrierAliasAttacher CarrierAliasAttacher

type ClaimsAuditOptions struct {
	Now            string
	MainSpaceNames []string
	TodoClosed     map[string]string
	HubReincluded  bool
	HubSystemID    string
	GroupOf        func(string) string
	// CarrierAliases and CarrierAliasFingerprint come from the same shared
	// resolver and render-state snapshot as the rest of the audit.
	CarrierAliases          map[string][]settle.CorrectionAlias
	CarrierAliasFingerprint string
	// ClaimsSource optionally supplies a pre-built, pass-scoped ClaimsSource
	// (with its own EntryLookupCache and ClaimsReadCache) shared across
	// multiple read-only audit stages over one immutable snapshot.
	ClaimsSource *exitline.ClaimsSource
	// OnEntryEvaluated, when non-nil, is invoked once per live entry in
	// st.Entries with its resolved reading, own corrections, folded wire
	// applicability, the hubReincluded assumption used for that fold, and user
	// partial-exclusion decision so callers can reuse the single pass without
	// rescanning st.Entries. Consumers that require one fixed fold assumption
	// must refold when hubReincluded does not match it.
	OnEntryEvaluated func(e *entry.Entry, reading settle.ClaimsReading, ownCorr []settle.ClaimsCorrection, wire settle.WireApplicability, hubReincluded bool, hasPartial bool, partialReason string)
}

// ClaimsAuditSummary summarizes per-group claims health, fold audit counters,
// and legacy-vs-claims shadow differences across a store snapshot.
type ClaimsAuditSummary struct {
	TotalLiveEntries int `json:"total_live_entries"`

	HubSystemMismatch bool `json:"hub_system_mismatch,omitempty"`

	FoldInexactCount          int            `json:"fold_inexact_count"`
	FoldInexactByReason       map[string]int `json:"fold_inexact_by_reason,omitempty"`
	UserExclusionsOver32Count int            `json:"user_exclusions_over_32_count"`
	UserExclusionsOver32IDs   []string       `json:"user_exclusions_over_32_ids,omitempty"`
	NoSendCount               int            `json:"no_send_count"`
	NoSendIDs                 []string       `json:"no_send_ids,omitempty"`

	GroupsOver16Count          int            `json:"groups_over_16_count"`
	GroupsOver16IDs            []string       `json:"groups_over_16_ids,omitempty"`
	VersionOrSeenMismatchCount int            `json:"version_or_seen_mismatch_count"`
	VersionOrSeenMismatchIDs   []string       `json:"version_or_seen_mismatch_ids,omitempty"`
	RejectedClaimsCount        int            `json:"rejected_claims_count"`
	RejectedClaimsIDs          []string       `json:"rejected_claims_ids,omitempty"`
	MalformedGroupsCount       int            `json:"malformed_groups_count"`
	MalformedGroupsIDs         []string       `json:"malformed_groups_ids,omitempty"`
	FallbackByReason           map[string]int `json:"fallback_by_reason,omitempty"`

	MemberExclusionFoldDiffCount        int                 `json:"member_exclusion_fold_diff_count"`
	MemberExclusionFoldDiffIDs          []string            `json:"member_exclusion_fold_diff_ids,omitempty"`
	MemberWidensDropped                 map[string][]string `json:"member_widens_dropped,omitempty"`
	LegacyMainSpaceExclusionMissedCount int                 `json:"legacy_main_space_exclusion_missed_count"`
	LegacyMainSpaceExclusionMissedIDs   []string            `json:"legacy_main_space_exclusion_missed_ids,omitempty"`

	ShownDiffCount int      `json:"shown_diff_count"`
	ShownDiffIDs   []string `json:"shown_diff_ids,omitempty"`
	CiteDiffCount  int      `json:"cite_diff_count"`
	CiteDiffIDs    []string `json:"cite_diff_ids,omitempty"`

	SettleV2VtMismatchCount int      `json:"settle_v2_vt_mismatch_count,omitempty"`
	SettleV2VtMismatchIDs   []string `json:"settle_v2_vt_mismatch_ids,omitempty"`

	UserPartialExclusionCount    int            `json:"user_partial_exclusion_count,omitempty"`
	UserPartialExclusionByReason map[string]int `json:"user_partial_exclusion_by_reason,omitempty"`
	UserPartialExclusionIDs      []string       `json:"user_partial_exclusion_ids,omitempty"`
}

// ClaimsShadowEntryDiff is the single-entry legacy-vs-claims comparison result
// produced offline by AuditClaimsState under shadow and on modes.
type ClaimsShadowEntryDiff struct {
	EntryID                        string
	ShownDiff                      bool
	CiteDiff                       bool
	MemberExclusionFoldDiff        bool
	LegacyMainSpaceExclusionMissed bool
	MemberWidensDropped            []string
	Wire                           settle.WireApplicability
}

func compareEntryClaimsShadowWithReading(
	st *store.State,
	src *exitline.ClaimsSource,
	e *entry.Entry,
	reading settle.ClaimsReading,
	ownCorr []settle.ClaimsCorrection,
	corrIdx *settle.ApplicabilityCorrectionIndex,
	groupOf func(string) string,
	mainNames []string,
	mainNameSet settle.BoundStringSet,
	knownProjects []string,
	knownProjectSet settle.BoundStringSet,
	opts ClaimsAuditOptions,
) ClaimsShadowEntryDiff {
	diff := ClaimsShadowEntryDiff{EntryID: e.ID}
	if len(reading.MemberWidensDropped) > 0 {
		diff.MemberWidensDropped = slices.Clone(reading.MemberWidensDropped)
	}
	diff.Wire = exitline.FoldForWireCached(src, e.ID, reading, ownCorr, opts.Now, opts.HubReincluded)

	var legacyCorr []settle.ApplicabilityCorrection
	if len(ownCorr) > 0 {
		legacyCorr = make([]settle.ApplicabilityCorrection, len(ownCorr))
		for i, c := range ownCorr {
			legacyCorr[i] = c.Event
		}
	}
	legacyIn := settle.ApplicabilityFromEntryWithEvidence(e, st.EntryEvidence(e), EntryLegacyDefaultGlobalInState(st, e), legacyCorr, knownProjects)
	legacyIn.KnownProjectSet = knownProjectSet
	legacyIn.MainSpaceNames = mainNames
	legacyIn.MainSpaceNameSet = mainNameSet
	legacyApp := settle.ComputeApplicability(legacyIn)

	var lookup func(string) *entry.Entry
	if src != nil {
		lookup = src.Lookup
	}
	sessions := shadowProbeSessions(st, lookup, e, corrIdx, opts.CarrierAliases, groupOf, opts.Now)
	mainSess := settle.SessionFacts{
		Place:            settle.Place{System: settle.SystemPersona},
		MainConversation: true,
		Actor:            settle.ActorMain,
		Now:              opts.Now,
	}
	legacyMain := settle.Match(legacyApp, mainSess)
	claimsMain := settle.MatchClaims(reading, mainSess)
	if legacyMain.Shown && !claimsMain.Shown && legacyExcludesMainSpace(legacyApp.Place, mainNames) {
		diff.LegacyMainSpaceExclusionMissed = true
	}

	hasMemberExcl := entryHasMemberUserExclusions(st, lookup, e, corrIdx, opts.CarrierAliases, groupOf)
	for _, f := range sessions {
		leg := settle.Match(legacyApp, f)
		cl := settle.MatchClaims(reading, f)
		if leg.Shown != cl.Shown {
			diff.ShownDiff = true
		} else if leg.Shown && leg.Cite != cl.Cite {
			diff.CiteDiff = true
		}
		if hasMemberExcl {
			wShown := settle.WireMatch(diff.Wire, f)
			if cl.Shown != wShown || (cl.Shown && wShown && cl.Cite != settle.WireCite(diff.Wire, f)) {
				diff.MemberExclusionFoldDiff = true
			}
		}
	}
	return diff
}

// AuditClaimsState runs a deterministic, read-only claims health and
// legacy-vs-claims shadow audit across every live entry in st.
func AuditClaimsState(st *store.State, corrLog []settle.ApplicabilityLogEvent, opts ClaimsAuditOptions) ClaimsAuditSummary {
	sum := ClaimsAuditSummary{
		HubSystemMismatch:            settle.CheckHubSystemMapping(opts.HubSystemID) != nil,
		FoldInexactByReason:          map[string]int{},
		FallbackByReason:             map[string]int{},
		MemberWidensDropped:          map[string][]string{},
		UserPartialExclusionByReason: map[string]int{},
	}
	if st == nil {
		return sum
	}
	groupOf := opts.GroupOf
	if groupOf == nil {
		groupOf = settle.DefaultCorrectionGroupID
	}
	mainNames := settle.NormalizeMainSpaceNames(opts.MainSpaceNames)
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)
	var src *exitline.ClaimsSource
	if opts.ClaimsSource != nil && opts.ClaimsSource.Active() {
		src = opts.ClaimsSource
		if src.CorrectionIndex != nil && len(corrLog) == 0 {
			corrIdx = src.CorrectionIndex
		}
		if opts.GroupOf == nil && src.GroupOf != nil {
			groupOf = src.GroupOf
		}
		if len(opts.CarrierAliases) == 0 && len(src.CarrierAliases) > 0 {
			opts.CarrierAliases = src.CarrierAliases
		}
	} else {
		src = BuildClaimsSource(st, ClaimsReadOn, corrLog, corrIdx, true, mainNames, opts.TodoClosed)
		src.GroupOf = groupOf
		src.AttachCarrierAliases(opts.CarrierAliases, opts.CarrierAliasFingerprint)
		lookupCache := store.NewEntryLookupCache(st)
		defer lookupCache.Close()
		readCache := exitline.NewClaimsReadCache(0)
		defer readCache.Clear()
		src.Lookup = lookupCache.Func()
		src.LookupUncached = false
		src.ReadCache = readCache
	}
	ids := sortedKeys(st.Entries)
	for _, id := range ids {
		e := st.Entries[id]
		if e == nil || !e.Live() {
			continue
		}
		sum.TotalLiveEntries++

		reading, ownCorr := ReadStateEntryClaimsWithSource(src, e)
		if e.Claims != nil && len(e.Claims.G) > claimsMaxAuditGroups {
			sum.GroupsOver16Count++
			sum.GroupsOver16IDs = append(sum.GroupsOver16IDs, id)
		} else if len(reading.Groups) > claimsMaxAuditGroups {
			sum.GroupsOver16Count++
			sum.GroupsOver16IDs = append(sum.GroupsOver16IDs, id)
		}

		// Record persisted claims readability status directly from e.Claims
		// while counting each fallback entry at most once in FallbackByReason.
		if len(e.Members) == 0 {
			ok, why := st.ClaimsReadable(e, e.Claims)
			if !ok {
				switch why {
				case entry.ClaimsUnreadableVersion, entry.ClaimsUnreadableSeen:
					sum.VersionOrSeenMismatchCount++
					sum.VersionOrSeenMismatchIDs = append(sum.VersionOrSeenMismatchIDs, id)
				case entry.ClaimsUnreadableRejected:
					sum.RejectedClaimsCount++
					sum.RejectedClaimsIDs = append(sum.RejectedClaimsIDs, id)
				case entry.ClaimsUnreadableGroups:
					sum.MalformedGroupsCount++
					sum.MalformedGroupsIDs = append(sum.MalformedGroupsIDs, id)
				}
			}
			if reading.Fallback != "" {
				sum.FallbackByReason[reading.Fallback]++
			} else if !ok && why != "" {
				sum.FallbackByReason[why]++
			}
		}

		d := compareEntryClaimsShadowWithReading(st, src, e, reading, ownCorr, corrIdx, groupOf, src.MainSpaceNames, src.MainSpaceNameSet, src.KnownProjects, src.KnownProjectSet, opts)
		if len(d.MemberWidensDropped) > 0 {
			sum.MemberWidensDropped[id] = d.MemberWidensDropped
		}
		var hasPartial bool
		var partialReason string
		if d.Wire.NoSend {
			sum.NoSendCount++
			sum.NoSendIDs = append(sum.NoSendIDs, id)
		} else if hasPartial, partialReason = settle.ReadingHasUserPartialExclusion(reading, ownCorr, opts.Now); hasPartial {
			sum.UserPartialExclusionCount++
			sum.UserPartialExclusionByReason[partialReason]++
			sum.UserPartialExclusionIDs = append(sum.UserPartialExclusionIDs, id)
		}
		if opts.OnEntryEvaluated != nil {
			opts.OnEntryEvaluated(e, reading, ownCorr, d.Wire, opts.HubReincluded, hasPartial, partialReason)
		}
		if d.Wire.NoSendReason == settle.FoldNoSendUserExclusionsOver32 {
			sum.UserExclusionsOver32Count++
			sum.UserExclusionsOver32IDs = append(sum.UserExclusionsOver32IDs, id)
		}
		if len(d.Wire.Inexact) > 0 {
			sum.FoldInexactCount++
			for _, r := range d.Wire.Inexact {
				sum.FoldInexactByReason[r]++
			}
		}
		if d.MemberExclusionFoldDiff {
			sum.MemberExclusionFoldDiffCount++
			sum.MemberExclusionFoldDiffIDs = append(sum.MemberExclusionFoldDiffIDs, id)
		}
		if d.LegacyMainSpaceExclusionMissed {
			sum.LegacyMainSpaceExclusionMissedCount++
			sum.LegacyMainSpaceExclusionMissedIDs = append(sum.LegacyMainSpaceExclusionMissedIDs, id)
		}
		if d.ShownDiff {
			sum.ShownDiffCount++
			sum.ShownDiffIDs = append(sum.ShownDiffIDs, id)
		}
		if d.CiteDiff {
			sum.CiteDiffCount++
			sum.CiteDiffIDs = append(sum.CiteDiffIDs, id)
		}
		if e.Kind != entry.KindRule && e.Kind != entry.KindTrait {
			if res, ok := ResolveEntrySlot(e); ok && (res.Core || e.Kind == entry.KindState || e.Kind == entry.KindEvent || e.Kind == entry.KindPlan) {
				claimsVt, _, _ := settle.ClaimsEffectiveValidTime(reading, ownCorr, opts.Now)
				if !validTimeBoundsEqual(e.Vt, claimsVt) {
					sum.SettleV2VtMismatchCount++
					sum.SettleV2VtMismatchIDs = append(sum.SettleV2VtMismatchIDs, id)
				}
			}
		}
	}
	if len(sum.FoldInexactByReason) == 0 {
		sum.FoldInexactByReason = nil
	}
	if len(sum.FallbackByReason) == 0 {
		sum.FallbackByReason = nil
	}
	if len(sum.MemberWidensDropped) == 0 {
		sum.MemberWidensDropped = nil
	}
	if len(sum.UserPartialExclusionByReason) == 0 {
		sum.UserPartialExclusionByReason = nil
	}
	return sum
}

func legacyExcludesMainSpace(pa settle.PlaceApplicability, mainNames []string) bool {
	if len(pa.NotApplicableAt) == 0 {
		return false
	}
	mains := make(map[string]bool, len(mainNames))
	for _, n := range mainNames {
		mains[strings.ToLower(strings.TrimSpace(n))] = true
	}
	for _, x := range pa.NotApplicableAt {
		if strings.ToLower(strings.TrimSpace(x.System)) != settle.SystemPersona {
			continue
		}
		if strings.TrimSpace(x.Project) != "" || strings.TrimSpace(x.Task) != "" {
			continue
		}
		if mains[strings.ToLower(strings.TrimSpace(x.Space))] {
			return true
		}
	}
	return false
}

func entryHasMemberUserExclusions(st *store.State, lookup func(string) *entry.Entry, e *entry.Entry, corrIdx *settle.ApplicabilityCorrectionIndex, aliases map[string][]settle.CorrectionAlias, groupOf func(string) string) bool {
	if st == nil || e == nil || len(e.Members) == 0 || corrIdx == nil {
		return false
	}
	if lookup == nil {
		lookup = store.EntryLookup(st)
	}
	visited := map[string]bool{e.ID: true}
	hasUserExcl := func(id string) bool {
		for _, c := range corrIdx.SelectWithAliases(id, groupOf, aliases) {
			if !c.Reading && c.Event.Type == settle.ApplicabilityNotHere {
				return true
			}
		}
		return false
	}
	var walkCold func(members []entry.ColdClaimMember, depth int) bool
	var walk func(parent *entry.Entry, depth int) bool
	walkCold = func(members []entry.ColdClaimMember, depth int) bool {
		if depth > 2 {
			return false
		}
		for i := range members {
			cm := &members[i]
			// RefID != "" means the direct member was non-live and resolved via
			// merge chain; legacy lookup skips !m.Live() directly without chasing
			// MergedInto, so stay 100% equivalent across ColdClaimsVersion 0 and 1.
			if cm.Dead || cm.CycleRef || cm.RefID != "" {
				continue
			}
			if cm.HotRefID != "" {
				hid := strings.TrimSpace(cm.HotRefID)
				if hid == "" || visited[hid] {
					continue
				}
				visited[hid] = true
				he := st.Entries[hid]
				if he == nil || !he.Live() {
					continue
				}
				if hasUserExcl(he.ID) {
					return true
				}
				if len(he.Members) > 0 && walk(he, depth+1) {
					return true
				}
				continue
			}
			cid := strings.TrimSpace(cm.ID)
			if cid == "" || visited[cid] {
				continue
			}
			visited[cid] = true
			if hasUserExcl(cid) {
				return true
			}
			if len(cm.Members) > 0 && walkCold(cm.Members, depth+1) {
				return true
			}
		}
		return false
	}
	walk = func(parent *entry.Entry, depth int) bool {
		if parent == nil || depth > 2 {
			return false
		}
		useCold := st.EntryColdClaimsReady(parent)
		var parentMS *entry.MemberSummary
		if useCold {
			parentMS = st.MemberSummaryOf(parent)
		}
		for _, id := range parent.Members {
			id = strings.TrimSpace(id)
			if id == "" || visited[id] {
				continue
			}
			if useCold {
				visited[id] = true
				if he := st.Entries[id]; he != nil {
					if !he.Live() {
						continue
					}
					if hasUserExcl(he.ID) {
						return true
					}
					if len(he.Members) > 0 && walk(he, depth+1) {
						return true
					}
					continue
				}
				if cm := parentMS.ColdClaimByRef(id); cm != nil {
					if cm.Dead || cm.CycleRef || cm.RefID != "" {
						continue
					}
					if cm.HotRefID != "" {
						he := st.Entries[strings.TrimSpace(cm.HotRefID)]
						if he == nil || !he.Live() {
							continue
						}
						if hasUserExcl(he.ID) {
							return true
						}
						if len(he.Members) > 0 && walk(he, depth+1) {
							return true
						}
						continue
					}
					cid := strings.TrimSpace(cm.ID)
					if cid != "" {
						visited[cid] = true
						if hasUserExcl(cid) {
							return true
						}
						if len(cm.Members) > 0 && walkCold(cm.Members, depth+1) {
							return true
						}
					}
				}
				continue
			}
			visited[id] = true
			m := lookup(id)
			if m == nil || !m.Live() {
				continue
			}
			if hasUserExcl(m.ID) {
				return true
			}
			if len(m.Members) > 0 && walk(m, depth+1) {
				return true
			}
		}
		return false
	}
	return walk(e, 1)
}

func shadowProbeSessions(st *store.State, lookup func(string) *entry.Entry, e *entry.Entry, corrIdx *settle.ApplicabilityCorrectionIndex, aliases map[string][]settle.CorrectionAlias, groupOf func(string) string, now string) []settle.SessionFacts {
	seen := map[string]bool{}
	var places []settle.Place
	addPlace := func(p settle.Place) {
		if strings.TrimSpace(p.System) == "" {
			p.System = settle.SystemPersona
		}
		k := strings.Join([]string{strings.ToLower(p.System), strings.ToLower(p.Space), strings.ToLower(p.Project), strings.ToLower(p.Task)}, "\x1f")
		if !seen[k] {
			seen[k] = true
			places = append(places, p)
		}
	}
	addPlace(settle.Place{System: settle.SystemPersona, Project: "\x00probe-unrelated"})
	for _, ev := range entryEffectiveEvidence(st, e) {
		sys := settle.SystemOfSource(ev.Source, ev.Ref)
		if sys == "" {
			sys = settle.SystemPersona
		}
		if strings.TrimSpace(ev.Workspace) != "" || strings.TrimSpace(ev.Space) != "" {
			addPlace(settle.Place{System: sys, Space: strings.TrimSpace(ev.Space), Project: strings.TrimSpace(ev.Workspace)})
		}
	}
	for _, sc := range e.Scopes {
		if sc.Kind == entry.ScopeProject && strings.TrimSpace(sc.Name) != "" {
			addPlace(settle.Place{System: settle.SystemPersona, Project: strings.TrimSpace(sc.Name)})
		}
	}
	addCorrPlaces := func(id string) {
		for _, c := range corrIdx.SelectWithAliases(id, groupOf, aliases) {
			if c.Event.Place != nil {
				addPlace(*c.Event.Place)
			}
		}
	}
	addCorrPlaces(e.ID)
	if st != nil && len(e.Members) > 0 {
		if lookup == nil {
			lookup = store.EntryLookup(st)
		}
		visited := map[string]bool{e.ID: true}
		var walkCold func(members []entry.ColdClaimMember, depth int)
		var walk func(parent *entry.Entry, depth int)
		walkCold = func(members []entry.ColdClaimMember, depth int) {
			if depth > 2 {
				return
			}
			for i := range members {
				cm := &members[i]
				if cm.Dead || cm.CycleRef || cm.RefID != "" {
					continue
				}
				if cm.HotRefID != "" {
					hid := strings.TrimSpace(cm.HotRefID)
					if hid == "" || visited[hid] {
						continue
					}
					visited[hid] = true
					he := st.Entries[hid]
					if he == nil || !he.Live() {
						continue
					}
					addCorrPlaces(he.ID)
					if len(he.Members) > 0 {
						walk(he, depth+1)
					}
					continue
				}
				cid := strings.TrimSpace(cm.ID)
				if cid == "" || visited[cid] {
					continue
				}
				visited[cid] = true
				addCorrPlaces(cid)
				if len(cm.Members) > 0 {
					walkCold(cm.Members, depth+1)
				}
			}
		}
		walk = func(parent *entry.Entry, depth int) {
			if parent == nil || depth > 2 {
				return
			}
			useCold := st.EntryColdClaimsReady(parent)
			var parentMS *entry.MemberSummary
			if useCold {
				parentMS = st.MemberSummaryOf(parent)
			}
			for _, mid := range parent.Members {
				mid = strings.TrimSpace(mid)
				if mid == "" || visited[mid] {
					continue
				}
				if useCold {
					visited[mid] = true
					if he := st.Entries[mid]; he != nil {
						if !he.Live() {
							continue
						}
						addCorrPlaces(he.ID)
						if len(he.Members) > 0 {
							walk(he, depth+1)
						}
						continue
					}
					if cm := parentMS.ColdClaimByRef(mid); cm != nil {
						if cm.Dead || cm.CycleRef || cm.RefID != "" {
							continue
						}
						if cm.HotRefID != "" {
							he := st.Entries[strings.TrimSpace(cm.HotRefID)]
							if he == nil || !he.Live() {
								continue
							}
							addCorrPlaces(he.ID)
							if len(he.Members) > 0 {
								walk(he, depth+1)
							}
							continue
						}
						cid := strings.TrimSpace(cm.ID)
						if cid != "" {
							visited[cid] = true
							addCorrPlaces(cid)
							if len(cm.Members) > 0 {
								walkCold(cm.Members, depth+1)
							}
						}
					}
					continue
				}
				visited[mid] = true
				m := lookup(mid)
				if m == nil || !m.Live() {
					continue
				}
				addCorrPlaces(m.ID)
				if len(m.Members) > 0 {
					walk(m, depth+1)
				}
			}
		}
		walk(e, 1)
	}
	sort.Slice(places, func(i, j int) bool {
		ki := places[i].System + "\x1f" + places[i].Space + "\x1f" + places[i].Project + "\x1f" + places[i].Task
		kj := places[j].System + "\x1f" + places[j].Space + "\x1f" + places[j].Project + "\x1f" + places[j].Task
		return ki < kj
	})
	out := []settle.SessionFacts{
		{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: now},
	}
	for _, p := range places {
		out = append(out, settle.SessionFacts{Place: p, Actor: settle.ActorWorker, Now: now})
	}
	return out
}
