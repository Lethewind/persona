package main

import (
	"fmt"
	"hash/fnv"
	stdlog "log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Offline claims_read resolution source labels reported in CLI output.
const (
	claimsReadSourceFlag    = "flag"
	claimsReadSourceEnv     = "env"
	claimsReadSourceDefault = "default"
)

func parseStrictClaimsReadMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case curate.ClaimsReadOff:
		return curate.ClaimsReadOff, true
	case curate.ClaimsReadShadow:
		return curate.ClaimsReadShadow, true
	case curate.ClaimsReadOn:
		return curate.ClaimsReadOn, true
	default:
		return "", false
	}
}

// resolveOfflineClaimsReadFlag resolves the claims_read mode and its provenance
// for offline commands with strict validation (no silent fallback on unknown
// values): -claims-read flag > ENKEEP_CLAIMS_READ env > command default.
func resolveOfflineClaimsReadFlag(flagVal, defaultMode string) (mode, source string, err error) {
	if raw := strings.TrimSpace(flagVal); raw != "" {
		m, ok := parseStrictClaimsReadMode(raw)
		if !ok {
			return "", "", fmt.Errorf("-claims-read %q: want %s, %s, or %s",
				flagVal, curate.ClaimsReadOff, curate.ClaimsReadShadow, curate.ClaimsReadOn)
		}
		return m, claimsReadSourceFlag, nil
	}
	if raw := strings.TrimSpace(os.Getenv(curate.ClaimsReadEnv)); raw != "" {
		m, ok := parseStrictClaimsReadMode(raw)
		if !ok {
			return "", "", fmt.Errorf("%s=%q: want %s, %s, or %s",
				curate.ClaimsReadEnv, raw, curate.ClaimsReadOff, curate.ClaimsReadShadow, curate.ClaimsReadOn)
		}
		return m, claimsReadSourceEnv, nil
	}
	m, ok := parseStrictClaimsReadMode(defaultMode)
	if !ok {
		return "", "", fmt.Errorf("invalid default claims_read %q", defaultMode)
	}
	return m, claimsReadSourceDefault, nil
}

// offlineExitSources are the sidecars an offline command reads beside the
// state to assemble the per-turn extras: the overview, the rule ledger and
// the portrait. A missing sidecar reads as empty.
type offlineExitSources struct {
	Overview *overview.State
	Ledger   *ledger.State
	Portrait *portrait.Portrait
}

// loadOfflineExitSources reads the sidecars of one state directory.
func loadOfflineExitSources(dir string) (offlineExitSources, error) {
	ovHolder, err := overview.Open(dir)
	if err != nil {
		return offlineExitSources{}, fmt.Errorf("open overview: %w", err)
	}
	ls, err := ledger.LoadState(dir)
	if err != nil {
		return offlineExitSources{}, fmt.Errorf("load ledger: %w", err)
	}
	pt, err := portrait.LoadExisting(dir)
	if err != nil {
		return offlineExitSources{}, fmt.Errorf("load portrait: %w", err)
	}
	return offlineExitSources{Overview: ovHolder.Snapshot(), Ledger: ls, Portrait: pt}, nil
}

// coldEntryLookupForClaims returns the claims source's lookup callback when
// available (allowing callers to share a pass-scoped EntryLookupCache), falling
// back to st.ColdEntryByID.
func coldEntryLookupForClaims(st *store.State, claimsIn sharedClaimsInput) func(string) *entry.Entry {
	if claimsIn.Source != nil && claimsIn.Source.Lookup != nil {
		return claimsIn.Source.Lookup
	}
	if st == nil {
		return nil
	}
	return st.ColdEntryByID
}

// attachScopedClaimsCaches attaches a pass-scoped EntryLookupCache (when st has
// an unloaded cold tier and Lookup is not already cached) and a bounded
// container ClaimsReadCache (when claims_read is active) onto a shallow copy of
// claimsIn.Source. Callers must defer the returned cleanup function so
// transient cold offset indexes, open file handles, and read caches are
// released as soon as the pass finishes without retaining steady-state heap
// memory.
func attachScopedClaimsCaches(st *store.State, claimsIn *sharedClaimsInput) func() {
	return attachScopedClaimsCachesForMode(st, claimsIn, false)
}

// attachScopedClaimsCachesForMode decouples shared EntryLookupCache lease
// attachment from ClaimsReadCache: whenever st has a cold tier and
// needColdLookup (unifiedLine or wireApplicability) or claims_read=on is active
// (including claims_read=shadow or fail-closed off under applicability or wire
// applicability), a shared ref-counted EntryLookupCache is attached and
// released via defer, while ClaimsReadCache is attached only when
// claims_read=on and bounded to a small container LRU.
func attachScopedClaimsCachesForMode(st *store.State, claimsIn *sharedClaimsInput, needColdLookup bool) func() {
	if claimsIn == nil {
		return func() {}
	}
	orig := claimsIn.Source
	claimsActive := orig != nil && orig.Active()
	if !needColdLookup && !claimsActive {
		return func() {}
	}
	needLookup := st != nil && st.HasColdStore() && (orig == nil || orig.Lookup == nil || orig.LookupUncached)
	needRead := claimsActive && orig.ReadCache == nil
	if !needLookup && !needRead {
		return func() {}
	}
	var cp exitline.ClaimsSource
	if orig != nil {
		cp = *orig
	} else {
		cp = exitline.ClaimsSource{
			Mode:             claimsIn.Mode,
			GroupOf:          settle.DefaultCorrectionGroupID,
			KnownProjects:    claimsIn.Base.KnownProjects,
			KnownProjectSet:  claimsIn.Base.KnownProjectSet,
			MainSpaceNames:   claimsIn.Base.MainSpaceNames,
			MainSpaceNameSet: claimsIn.Base.MainSpaceNameSet,
			TodoClosed:       claimsIn.Base.TodoClosed,
		}
	}
	if cp.HotLookup == nil && st != nil {
		cp.HotLookup = store.HotEntryLookup(st)
	}
	if st != nil && st.HasLazyEvidence() {
		if cp.ClaimsReadable == nil {
			cp.ClaimsReadable = st.ClaimsReadable
		}
		if cp.EntryEvidence == nil {
			cp.EntryEvidence = st.EntryEvidence
		}
		if cp.EntrySelfFact == nil {
			cp.EntrySelfFact = st.EntrySelfFact
		}
		if cp.EntryEvidenceCount == nil {
			cp.EntryEvidenceCount = st.EntryEvidenceCount
		}
	}
	if st != nil && st.HasLazyMemberSummary() {
		if cp.MemberSummaryOf == nil {
			cp.MemberSummaryOf = st.MemberSummaryOf
		}
		if cp.MemberSummaryMeta == nil {
			cp.MemberSummaryMeta = st.EntryColdClaimsMeta
		}
	}
	var releaseLC func()
	if needLookup {
		var lc *store.EntryLookupCache
		lc, releaseLC = store.AcquireScopedEntryLookupCache(st)
		cp.Lookup = lc.Func()
		cp.LookupUncached = false
		cp.LookupScoped = true
	}
	var rc *exitline.ClaimsReadCache
	if needRead {
		rc = exitline.NewContainerClaimsReadCache(exitline.DefaultClaimsReadCacheMaxEntries)
		cp.ReadCache = rc
	}
	claimsIn.Source = &cp
	return func() {
		claimsIn.Source = orig
		if rc != nil {
			rc.Clear()
		}
		if releaseLC != nil {
			releaseLC()
		}
	}
}

// offlinePeopleInputWithClaims is the people card input an offline command
// builds from the state.
func offlinePeopleInputWithClaims(st *store.State, today string, claimsIn sharedClaimsInput, audit *people.ClaimsFilterAudit) people.Input {
	return people.Input{
		Entries:         st.Entries,
		Contacts:        st.Contacts,
		Merges:          st.PersonMerges,
		GraphMerges:     graph.PersonMergesFromGraph(st),
		Switches:        st.Switches,
		Rhythm:          st.Rhythm,
		QuoteOf:         st.QuoteOf,
		EvidenceOf:      st.EntryEvidence,
		MemberSummaryOf: st.MemberSummaryOf,
		QuoteHint:       st.QuoteHintLookup(),
		Today:           today,
		ColdForPerson:   st.ColdEntriesForPerson,
		ColdEntryByID:   coldEntryLookupForClaims(st, claimsIn),
		ClaimsSource:    claimsIn.Source,
		ClaimsBase:      claimsIn.Base,
		ClaimsAudit:     audit,
	}
}

// offlinePersonPortraitsWithClaims are the Focus people exports an offline
// compile carries: none unless the state has contacts and the people switch is
// on. idx is the caller's card index, or nil to build one only when needed.
func offlinePersonPortraitsWithClaims(st *store.State, idx *people.CardIndex, today, lang string, claimsIn sharedClaimsInput, audit *people.ClaimsFilterAudit) []entry.PersonPortraitExport {
	if len(st.Contacts) == 0 || !entry.On(st.Switches, entry.K14People) {
		return nil
	}
	if idx == nil {
		in := offlinePeopleInputWithClaims(st, today, claimsIn, audit)
		if loader := st.NewColdPersonLoader(); loader != nil {
			defer loader.Close()
			in.ColdForPerson = loader.ForPerson
		}
		idx = people.NewCardIndex(in)
	}
	return exportPersonPortraitsWithIndex(idx, people.DefaultFocusLimit, lang, true)
}

// offlineExitExtras assembles the per-turn compile's extras from the
// extension's own state, for every offline command that compiles the
// per-turn set (exit-gate, exit-audit, the review bundle): the overview
// exits, then one carrier with the resident ledger items, the portrait view
// and the person portraits when any of them is set. The service path also
// merges the hub's rulebook cache and shared tombstones, which an offline
// read does not see.
func offlineExitExtras(st *store.State, src offlineExitSources, persons []entry.PersonPortraitExport, today string, pol ledger.Policy) []memsrc.Extra {
	return offlineExitExtrasWithOptions(st, src, persons, today, pol, false, false, sharedClaimsInput{})
}

// offlineExitExtrasWithOptions mirrors memory_source.go's unifiedLine and
// preserveCoreProfile toggles for offline commands: when both are false it
// produces byte-identical legacy extras; when unifiedLine is true upstream
// carriers emit raw fields so downstream memsrc formats every line once.
func offlineExitExtrasWithOptions(st *store.State, src offlineExitSources, persons []entry.PersonPortraitExport, today string, pol ledger.Policy, unifiedLine, preserveCoreProfile bool, claimsIn sharedClaimsInput) []memsrc.Extra {
	var extras []memsrc.Extra
	if unifiedLine {
		extras = overview.ExitsWithOptions(overview.ExitStateFor(st, true), src.Overview, overview.ExitOptions{
			UnifiedLine:  true,
			ClaimsCtx:    claimsIn.Base,
			ClaimsSource: claimsIn.Source,
		})
	} else {
		extras = overview.ExitsWithState(overview.ExitStateFor(st, false), src.Overview)
	}
	var carrier memsrc.Extra
	if src.Ledger != nil {
		if unifiedLine {
			lOpts := ledger.ExportOptions{
				UnifiedLine:              true,
				PreserveCoreProfileClass: preserveCoreProfile,
				ClaimsCtx:                claimsIn.Base,
				ClaimsSource:             claimsIn.Source,
			}
			if items := src.Ledger.ExportResidentWithOptions(st, today, pol, lOpts); len(items) > 0 {
				carrier.LedgerItems = items
			}
		} else if items := src.Ledger.ExportResidentWithPolicy(st, today, pol); len(items) > 0 {
			carrier.LedgerItems = items
		}
	}
	if src.Portrait != nil {
		var pv entry.PortraitExportView
		if unifiedLine {
			pv = src.Portrait.ExportViewWithOptions(st, portrait.ExportOptions{
				UnifiedLine:  true,
				ClaimsCtx:    claimsIn.Base,
				ClaimsSource: claimsIn.Source,
			})
		} else {
			pv = src.Portrait.ExportView()
		}
		if pv.BioOverview != "" || len(pv.Claims) > 0 {
			carrier.Portrait = &pv
		}
	}
	if len(persons) > 0 {
		carrier.PersonPortraits = persons
	}
	if len(carrier.LedgerItems) > 0 || carrier.Portrait != nil || len(carrier.PersonPortraits) > 0 {
		extras = append(extras, carrier)
	}
	return extras
}

// sharedClaimsInput bundles the single authoritative set of applicability
// reading inputs constructed identically for both live service paths
// (memory.entries, exitTraces, self-card and atlas surface, recall, static export) and offline
// commands (exit-audit, exit-gate, exits, review-bundle, applicability-import).
type sharedClaimsInput struct {
	// ConfiguredMode is the normalized requested mode (off|shadow|on).
	ConfiguredMode string
	// Mode is the effective mode for this snapshot; when ConfiguredMode is "on"
	// and the correction log is unreadable or incomplete, Mode falls back
	// fail-closed to "off".
	Mode                        string
	Base                        settle.ClaimsContext
	Source                      *exitline.ClaimsSource
	Corrections                 []settle.ApplicabilityLogEvent
	CorrectionsIndex            *settle.ApplicabilityCorrectionIndex
	CorrectionsIssues           []settle.ApplicabilityLogIssue
	CorrectionsLoaded           bool
	CorrectionsVersion          string
	CorrectionsSize             int64
	CorrectionsModNano          int64
	CorrectionsErr              error
	CorrectionsUnreadable       bool
	CorrectionsStopped          bool
	CorrectionsIssueCount       int
	CorrectionsUnreadableReason string
}

// stateKnownProjects extracts KnownProjects from st.Exits.Projects through the
// shared settle.KnownProjectsFromKB projection so live production paths and
// offline audits never diverge.
func stateKnownProjects(st *store.State) []string {
	if st == nil || st.Exits == nil {
		return nil
	}
	return settle.KnownProjectsFromKB(st.Exits.Projects)
}

func correctionsDigest(evs []settle.ApplicabilityLogEvent) string {
	h := fnv.New64a()
	for _, ev := range evs {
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
	return strconv.FormatUint(h.Sum64(), 16)
}

func statCorrectionsFile(dir string, statFn func(string) (os.FileInfo, error)) (int64, int64) {
	if strings.TrimSpace(dir) == "" {
		return 0, 0
	}
	if statFn == nil {
		statFn = os.Stat
	}
	info, err := statFn(filepath.Join(dir, store.ApplicabilityCorrectionsFile))
	if err != nil {
		return 0, 0
	}
	return info.Size(), info.ModTime().UnixNano()
}

// buildSharedClaimsInput is the single constructor shared by production
// (memory_source.go) and offline commands (exit-audit, exit-gate, exits,
// review-bundle) to derive KnownProjects, MainSpaceNames, Lookup, GroupOf,
// Corrections, CorrectionsIndex, and CorrectionsVersion from the same source.
//
// Fail-closed guarantee: when loading the correction log encounters any read
// error or any malformed/truncated/stopped line (LoadApplicabilityCorrectionsStrict
// returns ok=false), Corrections and CorrectionsIndex stay nil, CorrectionsLoaded
// is false, Mode falls back to "off", PerEntryCorrections is false, wire triples
// are withheld, and the unreadable issue summary is populated for status/audit.
//
// Zero-waste guarantee: when alwaysLoadLog is false and claimsRead != "on"
// (both "off" and "shadow"), zero filesystem reads or os.Stat calls occur.
func buildSharedClaimsInput(
	st *store.State,
	dir, claimsRead string,
	mainSpaceNames []string,
	todoClosed map[string]string,
	alwaysLoadLog bool,
) sharedClaimsInput {
	return buildSharedClaimsInputWithStat(st, dir, claimsRead, mainSpaceNames, todoClosed, alwaysLoadLog, nil)
}

func buildSharedClaimsInputWithStat(
	st *store.State,
	dir, claimsRead string,
	mainSpaceNames []string,
	todoClosed map[string]string,
	alwaysLoadLog bool,
	statFn func(string) (os.FileInfo, error),
) sharedClaimsInput {
	reqMode := curate.NormalizeClaimsRead(claimsRead)
	known := stateKnownProjects(st)
	knownSet := settle.BindKnownProjectSet(known)
	mains := settle.NormalizeMainSpaceNames(mainSpaceNames)
	mainSet := settle.BindMainSpaceNameSet(mains)
	base := settle.ClaimsContext{
		KnownProjects:    known,
		KnownProjectSet:  knownSet,
		MainSpaceNames:   mains,
		MainSpaceNameSet: mainSet,
		TodoClosed:       todoClosed,
	}
	out := sharedClaimsInput{
		ConfiguredMode: reqMode,
		Mode:           reqMode,
		Base:           base,
	}
	lookup := store.EntryLookup(st)
	if (reqMode == curate.ClaimsReadOn || alwaysLoadLog) && strings.TrimSpace(dir) != "" {
		sz, mt := statCorrectionsFile(dir, statFn)
		out.CorrectionsSize = sz
		out.CorrectionsModNano = mt
		evs, issues, ok, err := store.LoadApplicabilityCorrectionsStrict(dir)
		out.CorrectionsIssues = issues
		out.CorrectionsErr = err
		if ok {
			out.Corrections = evs
			out.CorrectionsIndex = settle.NewApplicabilityCorrectionIndex(evs)
			out.CorrectionsLoaded = true
			out.CorrectionsVersion = fmt.Sprintf("v1:%d:%d:%d:%s", sz, mt, len(evs), correctionsDigest(evs))
		} else {
			cnt, stopped, reason := store.FormatApplicabilityLogIssues(issues, err)
			out.CorrectionsUnreadable = true
			out.CorrectionsIssueCount = cnt
			out.CorrectionsStopped = stopped
			out.CorrectionsUnreadableReason = reason
			out.CorrectionsVersion = fmt.Sprintf("unreadable:%d:%d:%d", sz, mt, cnt)
			// Fail closed: never activate claims_read=on with a partial or unreadable log.
			if reqMode == curate.ClaimsReadOn {
				out.Mode = curate.ClaimsReadOff
			}
		}
	}
	var readable func(*entry.Entry, *entry.Claims) (bool, string)
	var entryEv func(*entry.Entry) []entry.Evidence
	var entrySelfFact func(*entry.Entry) bool
	var entryEvCount func(*entry.Entry) int
	var msOf func(*entry.Entry) *entry.MemberSummary
	var msMeta func(*entry.Entry) (int, int)
	if st != nil && st.HasLazyEvidence() {
		readable = st.ClaimsReadable
		entryEv = st.EntryEvidence
		entrySelfFact = st.EntrySelfFact
		entryEvCount = st.EntryEvidenceCount
	}
	if st != nil && st.HasLazyMemberSummary() {
		msOf = st.MemberSummaryOf
		msMeta = st.EntryColdClaimsMeta
	}
	if out.Mode != curate.ClaimsReadOn {
		out.Source = &exitline.ClaimsSource{
			Mode:               out.Mode,
			Lookup:             lookup,
			HotLookup:          store.HotEntryLookup(st),
			LookupUncached:     lookup != nil,
			GroupOf:            settle.DefaultCorrectionGroupID,
			KnownProjects:      known,
			KnownProjectSet:    knownSet,
			MainSpaceNames:     mains,
			MainSpaceNameSet:   mainSet,
			TodoClosed:         todoClosed,
			ClaimsReadable:     readable,
			EntryEvidence:      entryEv,
			EntrySelfFact:      entrySelfFact,
			EntryEvidenceCount: entryEvCount,
			MemberSummaryOf:    msOf,
			MemberSummaryMeta:  msMeta,
		}
		return out
	}
	out.Source = &exitline.ClaimsSource{
		Mode:               exitline.ClaimsReadOn,
		Lookup:             lookup,
		HotLookup:          store.HotEntryLookup(st),
		LookupUncached:     lookup != nil,
		Corrections:        out.Corrections,
		CorrectionIndex:    out.CorrectionsIndex,
		CorrectionsLoaded:  out.CorrectionsLoaded,
		CorrectionsVersion: out.CorrectionsVersion,
		GroupOf:            settle.DefaultCorrectionGroupID,
		KnownProjects:      known,
		KnownProjectSet:    knownSet,
		MainSpaceNames:     mains,
		MainSpaceNameSet:   mainSet,
		TodoClosed:         todoClosed,
		ClaimsReadable:     readable,
		EntryEvidence:      entryEv,
		EntrySelfFact:      entrySelfFact,
		EntryEvidenceCount: entryEvCount,
		MemberSummaryOf:    msOf,
		MemberSummaryMeta:  msMeta,
	}
	return out
}

// buildSharedClaimsInputFromLog constructs the same sharedClaimsInput from an
// already-loaded correction event slice (used by applicability-import to compare
// before/after in-memory logs through the identical ReadingFromEntriesResolved
// pipeline).
func buildSharedClaimsInputFromLog(
	st *store.State,
	claimsRead string,
	log []settle.ApplicabilityLogEvent,
	mainSpaceNames []string,
	todoClosed map[string]string,
) sharedClaimsInput {
	mode := curate.NormalizeClaimsRead(claimsRead)
	known := stateKnownProjects(st)
	knownSet := settle.BindKnownProjectSet(known)
	mains := settle.NormalizeMainSpaceNames(mainSpaceNames)
	mainSet := settle.BindMainSpaceNameSet(mains)
	base := settle.ClaimsContext{
		KnownProjects:    known,
		KnownProjectSet:  knownSet,
		MainSpaceNames:   mains,
		MainSpaceNameSet: mainSet,
		TodoClosed:       todoClosed,
	}
	ver := fmt.Sprintf("v1:0:0:%d:%s", len(log), correctionsDigest(log))
	idx := settle.NewApplicabilityCorrectionIndex(log)
	lookup := store.EntryLookup(st)
	out := sharedClaimsInput{
		ConfiguredMode:     mode,
		Mode:               mode,
		Base:               base,
		Corrections:        log,
		CorrectionsIndex:   idx,
		CorrectionsLoaded:  true,
		CorrectionsVersion: ver,
	}
	var readable func(*entry.Entry, *entry.Claims) (bool, string)
	var entryEv func(*entry.Entry) []entry.Evidence
	var entrySelfFact func(*entry.Entry) bool
	var entryEvCount func(*entry.Entry) int
	var msOf func(*entry.Entry) *entry.MemberSummary
	var msMeta func(*entry.Entry) (int, int)
	if st != nil && st.HasLazyEvidence() {
		readable = st.ClaimsReadable
		entryEv = st.EntryEvidence
		entrySelfFact = st.EntrySelfFact
		entryEvCount = st.EntryEvidenceCount
	}
	if st != nil && st.HasLazyMemberSummary() {
		msOf = st.MemberSummaryOf
		msMeta = st.EntryColdClaimsMeta
	}
	if mode != curate.ClaimsReadOn {
		out.Source = &exitline.ClaimsSource{
			Mode:               mode,
			Lookup:             lookup,
			HotLookup:          store.HotEntryLookup(st),
			LookupUncached:     lookup != nil,
			GroupOf:            settle.DefaultCorrectionGroupID,
			KnownProjects:      known,
			KnownProjectSet:    knownSet,
			MainSpaceNames:     mains,
			MainSpaceNameSet:   mainSet,
			TodoClosed:         todoClosed,
			ClaimsReadable:     readable,
			EntryEvidence:      entryEv,
			EntrySelfFact:      entrySelfFact,
			EntryEvidenceCount: entryEvCount,
			MemberSummaryOf:    msOf,
			MemberSummaryMeta:  msMeta,
		}
		return out
	}
	out.Source = &exitline.ClaimsSource{
		Mode:               exitline.ClaimsReadOn,
		Lookup:             lookup,
		HotLookup:          store.HotEntryLookup(st),
		LookupUncached:     lookup != nil,
		Corrections:        log,
		CorrectionIndex:    idx,
		CorrectionsLoaded:  true,
		CorrectionsVersion: ver,
		GroupOf:            settle.DefaultCorrectionGroupID,
		KnownProjects:      known,
		KnownProjectSet:    knownSet,
		MainSpaceNames:     mains,
		MainSpaceNameSet:   mainSet,
		TodoClosed:         todoClosed,
		ClaimsReadable:     readable,
		EntryEvidence:      entryEv,
		EntrySelfFact:      entrySelfFact,
		EntryEvidenceCount: entryEvCount,
		MemberSummaryOf:    msOf,
		MemberSummaryMeta:  msMeta,
	}
	return out
}

// attachCarrierAliasesToClaimsInput resolves aliases with the same render
// state selected by the caller's unified-line mode and is the only main-package
// path that attaches them to a shared claims input.
func attachCarrierAliasesToClaimsInput(in *sharedClaimsInput, st *store.State, src offlineExitSources, unifiedLine, runtimeOnly bool) {
	if in == nil || in.Mode != curate.ClaimsReadOn || in.Source == nil || len(in.Corrections) == 0 {
		return
	}
	ovSt := overview.ExitStateFor(st, unifiedLine)
	_, aliases := resolveCarrierTransitionsAndAliases(in.Corrections, st, ovSt, src, in.Source.GroupOf, runtimeOnly)
	fp := carrierAliasesFingerprint(aliases)
	in.Source.AttachCarrierAliases(aliases, fp)
	in.CorrectionsVersion = in.Source.CorrectionsVersion
}

func init() {
	curate.DefaultCarrierAliasAttacher = attachStaticExitCarrierAliases
}

// attachStaticExitCarrierAliases feeds daily static exit compilation through
// the same resolver and attachment method as runtime reads.
func attachStaticExitCarrierAliases(src *exitline.ClaimsSource, dir string, st *store.State, log []settle.ApplicabilityLogEvent, unifiedLine bool) {
	if src == nil || len(log) == 0 {
		return
	}
	offline, err := loadOfflineExitSources(dir)
	if err != nil {
		stdlog.Printf("enkeep-memory: static exits: overview or ledger sidecar unavailable; using entry transition aliases only")
		offline = offlineExitSources{}
	}
	ovSt := overview.ExitStateFor(st, unifiedLine)
	_, aliases := resolveCarrierTransitionsAndAliases(log, st, ovSt, offline, settle.DefaultCorrectionGroupID, true)
	src.AttachCarrierAliases(aliases, carrierAliasesFingerprint(aliases))
}

// attachActivePairs loads active side-by-side pair records from dir and
// attaches them onto claimsIn.Source. Called only when StandingProfileApplicability
// is active so legacy and core15 incur zero extra disk reads.
func attachActivePairs(dir string, claimsIn *sharedClaimsInput) {
	if claimsIn == nil || strings.TrimSpace(dir) == "" {
		return
	}
	evs, _, err := store.LoadApplicabilityPairs(dir)
	if err != nil || len(evs) == 0 {
		return
	}
	active := store.ActiveApplicabilityPairs(evs)
	if len(active) == 0 {
		return
	}
	pairs := make([]exitline.SideBySidePair, 0, len(active))
	h := fnv.New64a()
	for _, ev := range active {
		pairs = append(pairs, exitline.SideBySidePair{
			A:    ev.A,
			B:    ev.B,
			Note: ev.Reason,
		})
		_, _ = h.Write([]byte(ev.ID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(ev.A))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(ev.B))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(ev.Reason))
		_, _ = h.Write([]byte{0})
	}
	if claimsIn.Source == nil {
		claimsIn.Source = &exitline.ClaimsSource{
			Mode:             claimsIn.Mode,
			GroupOf:          settle.DefaultCorrectionGroupID,
			KnownProjects:    claimsIn.Base.KnownProjects,
			KnownProjectSet:  claimsIn.Base.KnownProjectSet,
			MainSpaceNames:   claimsIn.Base.MainSpaceNames,
			MainSpaceNameSet: claimsIn.Base.MainSpaceNameSet,
			TodoClosed:       claimsIn.Base.TodoClosed,
		}
	}
	claimsIn.Source.Pairs = pairs
	claimsIn.Source.PairVersion = fmt.Sprintf("p1:%d:%s", len(pairs), strconv.FormatUint(h.Sum64(), 16))
}

// newResidentCompileOptions constructs memsrc.CompileOptions from the shared
// claims input so live service paths (exitTraces, self-card and atlas surface) and offline
// commands (exit-audit, exit-gate) pass identical UnifiedLineContext and
// ClaimsSource into memsrc.CompileResidentWithOptions.
func newResidentCompileOptions(asOfDay, allocMode string, claimsIn sharedClaimsInput) memsrc.CompileOptions {
	opts := memsrc.CompileOptions{
		AsOfDay:            asOfDay,
		AllocMode:          allocMode,
		UnifiedLineContext: claimsIn.Base,
		ClaimsSource:       claimsIn.Source,
	}
	if p := memsrc.NormalizeStandingProfile(allocMode); p != memsrc.StandingProfileLegacy {
		opts.StandingProfile = p
		if p == memsrc.StandingProfileApplicability || p == memsrc.StandingProfileNucleus4K {
			opts.UnifiedLine = true
		}
	}
	return opts
}

// buildOfflineWirePlaceIndex constructs a deterministic WirePlaceIndex from the
// saved project list (or st.Exits.Projects when projectsOverride is nil) and an
// optional offline wire-places sidecar snapshot.
func buildOfflineWirePlaceIndex(st *store.State, projectsOverride []entry.KBProject, sidecar *wirePlacesSidecar) *memsrc.WirePlaceIndex {
	projects := projectsOverride
	if projects == nil && st != nil && st.Exits != nil {
		projects = st.Exits.Projects
	}
	var sessions map[string]memsrc.WireSessionPlace
	var conversations map[string]memsrc.WireConversationPlace
	if sidecar != nil {
		sessions = sidecar.Sessions
		conversations = sidecar.Conversations
	}
	return memsrc.BuildWirePlaceIndex(projects, nil, sessions, conversations)
}

// buildResidentWireFoldOptions constructs memsrc.WireFoldOptions matching the
// Hub memory.entries paging path so exitTraces, offline CLI exits, exit-audit,
// and self-card compilation share identical wire NoSend pre-exclusion inputs.
func buildResidentWireFoldOptions(st *store.State, asOfDay string, unifiedLine, hubReincluded bool, expectedSystemID string, claimsIn sharedClaimsInput, placeIndex *memsrc.WirePlaceIndex, reader memsrc.WireEntriesReader, readerKey string) *memsrc.WireFoldOptions {
	if placeIndex == nil {
		placeIndex = buildOfflineWirePlaceIndex(st, nil, nil)
	}
	return &memsrc.WireFoldOptions{
		State:               st,
		Now:                 asOfDay,
		HubReincluded:       hubReincluded,
		ExpectedHubSystemID: expectedSystemID,
		Base: memsrc.WireReadingBase{
			KnownProjects:    claimsIn.Base.KnownProjects,
			KnownProjectSet:  claimsIn.Base.KnownProjectSet,
			MainSpaceNames:   claimsIn.Base.MainSpaceNames,
			MainSpaceNameSet: claimsIn.Base.MainSpaceNameSet,
			TodoClosed:       claimsIn.Base.TodoClosed,
		},
		Source:      claimsIn.Source,
		Reader:      reader,
		ReaderKey:   readerKey,
		UnifiedLine: unifiedLine,
		PlaceIndex:  placeIndex,
	}
}
