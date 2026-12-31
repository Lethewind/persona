package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

// memorySourceID is the memory_sources contribution's id (persona-extension.json).
const memorySourceID = "memory"

// standingProfile resolves the standing nucleus profile for memory.entries and ExitTrace
// compilation. Precedence (highest first):
//  1. ENKEEP_STANDING_PROFILE environment override (ops/testing, same convention as
//     ENKEEP_OVERVIEW_STANDING / ENKEEP_STANDING_AUTO_PROMOTE);
//  2. the saved Persona settings value a.cfg().StandingProfile (the manifest
//     configuration.standing_profile switch, hot-applied by app.UpdateConfig);
//  3. the safe default "legacy", which keeps the v05/v06 allocator and wire output unchanged.
//
// The receiver and its Curator are nil-safe so unit tests can call the resolver on a bare app.
func (a *app) standingProfile() string {
	if v := strings.TrimSpace(os.Getenv(memsrc.StandingProfileEnv)); v != "" {
		return memsrc.NormalizeStandingProfile(v)
	}
	if v := strings.TrimSpace(a.cfg().StandingProfile); v != "" {
		return memsrc.NormalizeStandingProfile(v)
	}
	return memsrc.StandingProfileLegacy
}

// logApplicabilityProfileWarnings emits deduplicated warnings when
// standing_profile=applicability is active while claims_read is not effective
// "on" (including automatic downgrade when applicability-corrections.jsonl is
// unreadable) or while resident_bytes remains at or below the 1400-byte default
// despite declaring standing_bytes=32768 to the hub.
func (a *app) logApplicabilityProfileWarnings(profile string, cfg curate.Config, claimsIn *sharedClaimsInput) {
	if a == nil {
		return
	}
	if profile != memsrc.StandingProfileApplicability {
		a.appWarnMu.Lock()
		a.lastAppWarnKey = ""
		a.appWarnMu.Unlock()
		return
	}
	mode := cfg.ClaimsReadMode()
	unreadable := false
	if claimsIn != nil {
		mode = claimsIn.Mode
		unreadable = claimsIn.CorrectionsUnreadable
	}
	rb := cfg.ResidentBytes
	if rb <= 0 {
		rb = memsrc.ResidentBytes
	}
	key := fmt.Sprintf("%s|%t|%d", mode, unreadable, rb)
	a.appWarnMu.Lock()
	if a.lastAppWarnKey == key {
		a.appWarnMu.Unlock()
		return
	}
	a.lastAppWarnKey = key
	a.appWarnMu.Unlock()

	if unreadable {
		log.Printf("enkeep-memory: warning: standing_profile=applicability downgraded to legacy reading because applicability-corrections.jsonl is unreadable; user-grade applicability corrections are not applied")
	} else if mode != curate.ClaimsReadOn {
		log.Printf("enkeep-memory: warning: standing_profile=applicability active with claims_read=%s (not on); user-grade applicability corrections are not applied", mode)
	}
	if rb <= memsrc.ResidentBytes {
		log.Printf("enkeep-memory: warning: standing_profile=applicability active with resident_bytes=%d (default %d) while declaring standing_bytes=%d; raise resident_bytes to use the larger budget (32768 - resident_bytes stays headroom for hub citation tails)", rb, memsrc.ResidentBytes, memsrc.ApplicabilityMaxResidentBytes)
	}
}

func isUnifiedStandingProfile(profile string) bool {
	p := memsrc.NormalizeStandingProfile(profile)
	return p == memsrc.StandingProfileApplicability || p == memsrc.StandingProfileNucleus4K
}

// standingAllocMode maps the resolved profile onto the memsrc selection mode channel that
// compileStandingWithOptions projects into ResidentOptions. Legacy returns "" so the default
// v06 allocator and any carrier alloc-mode A/B selection behave exactly as before.
func (a *app) standingAllocMode() string {
	switch a.standingProfile() {
	case memsrc.StandingProfileCore15:
		return memsrc.StandingProfileCore15
	case memsrc.StandingProfileApplicability:
		return memsrc.StandingProfileApplicability
	case memsrc.StandingProfileNucleus4K:
		return memsrc.StandingProfileNucleus4K
	default:
		return ""
	}
}

type personPortraitsCacheKey struct {
	st             *store.State
	entriesLen     int
	contactsLen    int
	mergesLen      int
	graphMerges    int
	graphNodes     int
	k14On          bool
	k15On          bool
	today          string
	focusLimit     int
	lang           string
	dualChannel    bool
	claimsRead     string
	corrLogVersion string
	gen            uint64
	liveDeltaGen   uint64
}

type extrasCacheKey struct {
	ppKey               personPortraitsCacheKey
	asOfDay             string
	ov                  *overview.State
	ovPatternsLen       int
	led                 *ledger.State
	ledRulesLen         int
	ledTombstonesLen    int
	ledUpdatedAt        string
	pt                  *portrait.Portrait
	ptGeneratedAt       string
	ptBasisHash         string
	ptTombstonesLen     int
	rbCacheVersion      uint64
	includeAllLedger    bool
	promoteMode         string // standing_auto_promote: shadow and active compile different extras
	ovStanding          string // v0.7 overview_standing: single keeps overview patterns recall-only
	ovWithState         bool   // true when overview.ExitStateFor supplies live state to overview exits
	unifiedLine         bool   // true when upstream carriers emit raw fields for unified exitline formatting
	preserveCoreProfile bool   // true under applicability standing profile so core_profile-backed ledger rules stay eligible
	pairVersion         string // active applicability-pairs.jsonl version under applicability standing profile
	claimsRead          string // off | shadow | on: isolates caches across claims_read hot-reload
	corrLogSize         int64  // applicability-corrections.jsonl byte size when claimsRead != off (0 when off)
	corrLogModNano      int64  // applicability-corrections.jsonl mtime unix nano when claimsRead != off (0 when off)
	corrLogVersion      string // corrections log version token when claimsRead == on ("" when off/shadow)
	stanceLayer         string // off | shadow | on: isolates caches across stance_layer hot-reload
	stancesGen          uint64 // published Snapshot.StancesGen when stanceLayer == on (0 otherwise)
	liveDeltaGen        uint64 // bumps on any LiveDelta append or truncation
}

type exitTraceCacheKey struct {
	extrasKey    extrasCacheKey
	room         int
	profile      string // standing profile (legacy | core15 | applicability | nucleus4k)
	wireActive   bool
	wireFoldKey  string
	activeSrcKey string
}

// carrierSnapshots bundles immutable overview, ledger, and stance snapshots
// captured once per request so alias resolution, extras rendering, and atlas
// inputs all read from the exact same immutable snapshot set.
type carrierSnapshots struct {
	ov         *overview.State
	led        *ledger.State
	stances    []entry.StanceExportView
	stancesGen uint64
}

// carrierAliasCacheKey uses the state generation and entry count rather than
// the state pointer so equivalent snapshots do not miss. It does not prove that
// differently filtered substates are interchangeable: page withdrawal passes
// the complete state explicitly because merged predecessors are absent from
// its rendering projection.
type carrierAliasCacheKey struct {
	gen          uint64
	stEntriesLen int
	corrVersion  string
	led          *ledger.State
	ledUpdatedAt string
	ledRulesLen  int
	ov           *overview.State
	ovPatterns   int
	unifiedLine  bool
}

type carrierAliasResult struct {
	aliases map[string][]settle.CorrectionAlias
	fp      string
}

// sfGroup is a lightweight stdlib-only singleflight coalescer preventing duplicate concurrent cold
// rebuilds of cachedPersonPortraits and buildExtras without introducing external dependencies.
type sfCall[V any] struct {
	wg  sync.WaitGroup
	val V
}

type sfGroup[K comparable, V any] struct {
	mu    sync.Mutex
	calls map[K]*sfCall[V]
}

func (g *sfGroup[K, V]) Do(key K, fn func() V) V {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[K]*sfCall[V])
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val
	}
	c := &sfCall[V]{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
		c.wg.Done()
	}()
	c.val = fn()
	return c.val
}

type (
	personPortraitsSF = sfGroup[personPortraitsCacheKey, []entry.PersonPortraitExport]
	extrasBuildSF     = sfGroup[extrasCacheKey, []memsrc.Extra]
	exitTraceResult   struct {
		cands  []memsrc.Candidate
		traces []entry.ExitTraceItem
	}
	exitTraceBuildSF = sfGroup[exitTraceCacheKey, exitTraceResult]
)

const defaultInvalidationLogWindow = 30 * time.Second

type invLogState struct {
	lastLogged time.Time
	suppressed int
}

type memorySourceCache struct {
	gen              uint64
	ppKey            personPortraitsCacheKey
	ppValid          bool
	ppItems          []entry.PersonPortraitExport
	ppBuilds         uint64
	memKey           extrasCacheKey
	memValid         bool
	memExtras        []memsrc.Extra
	memExtrasGen     uint64
	memBuilds        uint64
	traceExtrasKey   extrasCacheKey
	traceExtrasValid bool
	traceExtras      []memsrc.Extra
	exitKey          exitTraceCacheKey
	exitValid        bool
	exitCands        []memsrc.Candidate
	exitTraces       []entry.ExitTraceItem
	aliasKey         carrierAliasCacheKey
	aliasValid       bool
	aliases          map[string][]settle.CorrectionAlias
	aliasFP          string
	aliasBuilds      uint64
	aliasSF          sfGroup[carrierAliasCacheKey, carrierAliasResult]
	exitTraceSF      exitTraceBuildSF
	invLog           map[string]invLogState
	invLogWindow     time.Duration
	invLogf          func(string, ...any)
	invLogNow        func() time.Time
	lastReason       string
}

func normalizeInvalidationReason(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "unspecified"
	}
	if len(s) > 32 {
		return "other"
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == ':') {
			return "other"
		}
	}
	return strings.ToLower(s)
}

func ledgerStatusClass(raw string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "":
		return "empty"
	case "wrong", "active", "retired", "superseded":
		return s
	default:
		return "other"
	}
}

func (a *app) logInvalidationCoalesced(key, format string, args ...any) {
	if a == nil {
		return
	}
	a.memCacheMu.Lock()
	win := a.memCache.invLogWindow
	if win <= 0 {
		win = defaultInvalidationLogWindow
	}
	nowFn := a.memCache.invLogNow
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	if a.memCache.invLog == nil {
		a.memCache.invLog = make(map[string]invLogState, 16)
	}
	cur, ok := a.memCache.invLog[key]
	if ok && now.Sub(cur.lastLogged) < win {
		cur.suppressed++
		a.memCache.invLog[key] = cur
		a.memCacheMu.Unlock()
		return
	}
	suppressed := cur.suppressed
	logf := a.memCache.invLogf
	a.memCache.invLog[key] = invLogState{lastLogged: now}
	a.memCacheMu.Unlock()

	if logf == nil {
		logf = log.Printf
	}
	logArgs := append(append([]any(nil), args...), suppressed)
	logf(format, logArgs...)
}

func (a *app) logMemoryInvalidation(scope, rawReason string) {
	reason := normalizeInvalidationReason(rawReason)
	a.logInvalidationCoalesced(
		"inv:"+scope+":"+reason,
		"enkeep-memory: cache invalidation: scope=%s reason=%s suppressed=%d",
		scope, reason,
	)
}

func (a *app) logLedgerChangedEvent(statusClass string, rulebookEmpty bool) {
	a.logInvalidationCoalesced(
		fmt.Sprintf("ledger:%s:%t", statusClass, rulebookEmpty),
		"enkeep-memory: ledger.changed: status_class=%s rulebook_empty=%t suppressed=%d",
		statusClass, rulebookEmpty,
	)
}

// servedChanged is the only revision entry: invalidate clears projections first; refresh keeps the old set readable.
func (a *app) servedChanged(invalidate bool, reason string) uint64 {
	if a == nil {
		return 0
	}
	a.memCacheMu.Lock()
	a.memCache.gen++
	a.memCache.lastReason = normalizeInvalidationReason(reason)
	if invalidate {
		a.memCache.ppKey = personPortraitsCacheKey{}
		a.memCache.ppValid = false
		a.memCache.ppItems = nil
		a.memCache.memKey = extrasCacheKey{}
		a.memCache.memValid = false
		a.memCache.memExtras = nil
		a.memCache.traceExtrasKey = extrasCacheKey{}
		a.memCache.traceExtrasValid = false
		a.memCache.traceExtras = nil
		a.memCache.exitKey = exitTraceCacheKey{}
		a.memCache.exitValid = false
		a.memCache.exitCands = nil
		a.memCache.exitTraces = nil
		a.memCache.aliasKey = carrierAliasCacheKey{}
		a.memCache.aliasValid = false
		a.memCache.aliases = nil
		a.memCache.aliasFP = ""
		a.recallDerived.Store(nil)
	}
	a.memCacheMu.Unlock()
	if invalidate {
		if a.c != nil && a.c.St != nil {
			a.c.St.LiveDelta().ClearOverlayCache()
		}
		memsrc.ClearPagePoolCache()
		a.selfCardFreezeMu.Lock()
		a.selfCardFreezeCache = nil
		a.selfCardFreezeMu.Unlock()
		a.clearWireApplicabilityAudit()
	}
	version := a.noteServedChange(invalidate, reason)
	logChannel := "memory"
	if reason == "local" {
		logChannel = "local"
	}
	a.logMemoryInvalidation(logChannel, reason)
	a.resumeServedWorker()
	return version
}

// invalidateMemoryCaches drops local projections and then asks the hub to drop its cached read. Callers invoke
// it only after the underlying durable write (state save/publish, live-delta append, ledger/overview/portrait
// sidecar save, or an applied configuration change) has completed. The optional reason is a short stable label
// for the hub event; the first one wins. The hub notification is coalesced and asynchronous, so this stays O(1)
// and safe to call while the caller holds the store lock.
func (a *app) invalidateMemoryCaches(reason ...string) {
	if a == nil {
		return
	}
	why := ""
	if len(reason) > 0 {
		why = reason[0]
	}
	a.servedChanged(true, why)
	// All local caches are invalidated before the hub event is queued. The notifier never calls
	// Hub.Notify synchronously and never propagates a delivery failure.
	a.notifyMemoryChanged(why)
}

func (a *app) setPrePoolDiag(p *memsrc.Params, eff *store.State, start time.Time, ev0, ms0 int64) {
	a.memCacheMu.RLock()
	p.InvalidationReason = a.memCache.lastReason
	a.memCacheMu.RUnlock()
	if p.InvalidationReason == "" {
		p.InvalidationReason = "cold"
	}
	p.PrePoolDiag = [3]int64{time.Since(start).Milliseconds(), eff.EvidenceDiskReads() - ev0, eff.MemberSummaryDiskReads() - ms0}
}

func (a *app) liveDeltaGen() uint64 {
	if a == nil || a.c == nil || a.c.St == nil {
		return 0
	}
	return a.c.St.LiveDelta().Gen()
}

func (a *app) effectiveState(base *store.State) *store.State {
	if a == nil || a.c == nil || base == nil {
		return base
	}
	eff, _, _ := a.c.EffectiveState(base)
	return eff
}

// decodeMemoryParams decodes memory.entries request parameters with forward
// compatibility: unknown future fields from newer Hubs are ignored, and
// syntactically valid unknown enum values for domain/layers are accepted so
// newer Hubs never fail whole pages (they simply match zero entries when unknown).
// Type errors, oversize strings/arrays, and malformed identifiers are strictly
// rejected. Limit and after bounds are enforced by memory().
func decodeMemoryParams(raw json.RawMessage, out *memsrc.Params) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("invalid memory.entries parameters: %w", err)
	}
	out.Space = strings.TrimSpace(out.Space)
	if len(out.Space) > 128 {
		return fmt.Errorf("space at most 128 bytes")
	}
	out.Domain = strings.ToLower(strings.TrimSpace(out.Domain))
	if out.Domain != "" && !memsrc.ValidWireEnumToken(out.Domain) {
		return fmt.Errorf("invalid domain %q", out.Domain)
	}
	out.Query = strings.TrimSpace(out.Query)
	if len(out.Query) > 1024 {
		return fmt.Errorf("query at most 1024 bytes")
	}
	if len(out.Projects) > 64 {
		return fmt.Errorf("projects at most 64 items")
	}
	if len(out.Projects) > 0 {
		cleaned := make([]string, 0, len(out.Projects))
		for _, pr := range out.Projects {
			pr = strings.TrimSpace(pr)
			if len(pr) > 128 {
				return fmt.Errorf("project slug at most 128 bytes")
			}
			if pr != "" {
				cleaned = append(cleaned, pr)
			}
		}
		if len(cleaned) == 0 {
			out.Projects = nil
		} else {
			out.Projects = cleaned
		}
	}
	if len(out.Layers) > 16 {
		return fmt.Errorf("layers at most 16 items")
	}
	if len(out.Layers) > 0 {
		cleaned := make([]string, 0, len(out.Layers))
		for _, ly := range out.Layers {
			ly = strings.ToLower(strings.TrimSpace(ly))
			if ly == "" {
				continue
			}
			if !memsrc.ValidWireEnumToken(ly) {
				return fmt.Errorf("invalid layer %q", ly)
			}
			cleaned = append(cleaned, ly)
		}
		if len(cleaned) == 0 {
			out.Layers = nil
		} else {
			out.Layers = cleaned
		}
	}
	// Unified recall scene fields, all optional and hash-participating.
	out.TaskType = strings.ToLower(strings.TrimSpace(out.TaskType))
	if len(out.TaskType) > 40 || (out.TaskType != "" && !memsrc.ValidWireEnumToken(out.TaskType)) {
		return fmt.Errorf("invalid task_type %q", out.TaskType)
	}
	out.ErrorSig = strings.TrimSpace(out.ErrorSig)
	if len(out.ErrorSig) > 256 {
		return fmt.Errorf("error_sig at most 256 bytes")
	}
	if len(out.ToolScopes) > 8 {
		return fmt.Errorf("tool_scopes at most 8 items")
	}
	if len(out.ToolScopes) > 0 {
		cleaned := make([]string, 0, len(out.ToolScopes))
		for _, ts := range out.ToolScopes {
			ts = strings.ToLower(strings.TrimSpace(ts))
			if ts == "" || len(ts) > 64 {
				continue
			}
			cleaned = append(cleaned, ts)
		}
		out.ToolScopes = cleaned
	}
	if len(out.Kinds) > 8 {
		return fmt.Errorf("kinds at most 8 items")
	}
	if len(out.Kinds) > 0 {
		cleaned := make([]string, 0, len(out.Kinds))
		for _, k := range out.Kinds {
			k = strings.ToLower(strings.TrimSpace(k))
			if k == "" {
				continue
			}
			cleaned = append(cleaned, k)
		}
		out.Kinds = cleaned
	}
	return nil
}

// memory answers the hub's memory_sources calls (memory.entries, 0.2.0-beta.42): one page of the curated entries,
// read from the last published snapshot, never from the live state (a run holds the store's lock for its whole pass,
// and the call has 5 seconds). Read-only. Before the first snapshot it answers not_ready.
func (a *app) memory(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "tension_brief":
		return a.memoryTensionBrief(ctx, raw)
	case "ledger_feedback":
		return a.memoryLedgerFeedback(ctx, raw)
	case "recall":
		return a.memoryRecall(ctx, raw)
	case "entries":
	default:
		return nil, ext.UnknownMethod("memory." + method)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var p memsrc.Params
	if err := decodeMemoryParams(raw, &p); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	if p.Contribution != memorySourceID {
		return nil, ext.NoContribution(p.Contribution)
	}
	if p.Limit < 1 || p.Limit > memsrc.MaxLimit || len(p.After) > memsrc.MaxAfter {
		return nil, &ext.Error{Code: "invalid", Message: fmt.Sprintf("limit is 1 to %d, after at most %d bytes", memsrc.MaxLimit, memsrc.MaxAfter)}
	}
	a.observeHubSpaceDomain(p.Space, p.Domain, strings.TrimSpace(p.Query) == "")
	res, _, err := a.memoryPageCtx(ctx, p)
	if errors.Is(err, memsrc.ErrBadAfter) {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	return res, err
}

// exportPersonPortraitsFromStateWithClaims builds Focus Roster dual-channel exports purely from a read-only state snapshot.
// When dualChannel is false, private Channel 2 fields (PortraitSummary, Inferred, UserEvals, ReportedMentions)
// are stripped so memsrc emits only objective Channel 1 (person:fact:<id>) items.
func exportPersonPortraitsFromStateWithClaims(st *store.State, today string, focusLimit int, lang string, dualChannel bool, claimsIn sharedClaimsInput, audit *people.ClaimsFilterAudit) []entry.PersonPortraitExport {
	if st == nil || len(st.Contacts) == 0 || !entry.On(st.Switches, entry.K14People) {
		return nil
	}
	coldForPerson := st.ColdEntriesForPerson
	if loader := st.NewColdPersonLoader(); loader != nil {
		defer loader.Close()
		coldForPerson = loader.ForPerson
	}
	in := people.Input{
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
		ColdForPerson:   coldForPerson,
		ColdEntryByID:   coldEntryLookupForClaims(st, claimsIn),
		ClaimsSource:    claimsIn.Source,
		ClaimsBase:      claimsIn.Base,
		ClaimsAudit:     audit,
		PrivacyLookup:   st.PrivacyLookup(),
	}
	items := exportPersonPortraitsWithIndex(people.NewCardIndex(in), focusLimit, lang, dualChannel)
	return memsrc.AttachDerivedAliases(st, items)
}

func exportPersonPortraitsWithIndex(idx *people.CardIndex, focusLimit int, lang string, dualChannel bool) []entry.PersonPortraitExport {
	items := people.ExportPersonPortraitsWithIndex(idx, focusLimit, lang)
	if !dualChannel {
		for i := range items {
			items[i].PortraitSummary = ""
			items[i].Inferred = nil
			items[i].UserEvals = nil
			items[i].ReportedMentions = nil
		}
	}
	return items
}

func (a *app) personPortraitsKey(st *store.State, gen uint64, asOfDay string, claimsIn sharedClaimsInput) personPortraitsCacheKey {
	if st == nil {
		return personPortraitsCacheKey{gen: gen}
	}
	today := asOfDay
	if today == "" {
		today = latestActiveDay(st)
	}
	if today == "" && a.c != nil {
		today = a.localDay()
	}
	focusLimit := people.DefaultFocusLimit
	dualChannel := true
	if a.c != nil {
		cfg := a.cfg()
		focusLimit = cfg.FocusLimit()
		dualChannel = cfg.PeoplePortraitDualChannel
	}
	graphMerges := 0
	graphNodes := 0
	if st.Graph != nil {
		graphMerges = len(st.Graph.Merges)
		graphNodes = len(st.Graph.Nodes)
	} else if gh := st.GraphHotIndex(); gh != nil {
		graphMerges = gh.MergeCount
		graphNodes = gh.NodeCount
	}
	crMode := ""
	corrVer := ""
	if claimsIn.Mode == curate.ClaimsReadOn {
		crMode = claimsIn.Mode
		corrVer = claimsIn.CorrectionsVersion
	}
	return personPortraitsCacheKey{
		st:             st,
		entriesLen:     len(st.Entries),
		contactsLen:    len(st.Contacts),
		mergesLen:      len(st.PersonMerges),
		graphMerges:    graphMerges,
		graphNodes:     graphNodes,
		k14On:          entry.On(st.Switches, entry.K14People),
		k15On:          entry.On(st.Switches, entry.K15Inferred),
		today:          today,
		focusLimit:     focusLimit,
		lang:           a.prefLang(),
		dualChannel:    dualChannel,
		claimsRead:     crMode,
		corrLogVersion: corrVer,
		gen:            gen,
		liveDeltaGen:   a.liveDeltaGen(),
	}
}

func (a *app) cachedPersonPortraits(st *store.State, key personPortraitsCacheKey, claimsIn sharedClaimsInput) []entry.PersonPortraitExport {
	if st == nil || len(st.Contacts) == 0 || !key.k14On {
		return nil
	}
	a.memCacheMu.RLock()
	if a.memCache.ppValid && a.memCache.ppKey == key {
		items := a.memCache.ppItems
		a.memCacheMu.RUnlock()
		return items
	}
	a.memCacheMu.RUnlock()

	return a.ppSF.Do(key, func() []entry.PersonPortraitExport {
		a.memCacheMu.RLock()
		if a.memCache.ppValid && a.memCache.ppKey == key {
			items := a.memCache.ppItems
			a.memCacheMu.RUnlock()
			return items
		}
		a.memCacheMu.RUnlock()

		items := exportPersonPortraitsFromStateWithClaims(st, key.today, key.focusLimit, key.lang, key.dualChannel, claimsIn, nil)
		if cap(items) > len(items) {
			trimmed := make([]entry.PersonPortraitExport, len(items))
			copy(trimmed, items)
			items = trimmed
		}

		a.memCacheMu.Lock()
		// Store only if no invalidation occurred while building.
		if a.memCache.gen == key.gen {
			a.memCache.ppKey = key
			a.memCache.ppItems = items
			a.memCache.ppValid = true
			a.memCache.ppBuilds++
		}
		a.memCacheMu.Unlock()
		return items
	})
}

// rulebookCacheVersion reads the monotonic version of the in-memory Hub rulebook cache without
// initializing any Hub client or performing network/disk I/O.
func (a *app) rulebookCacheVersion() uint64 {
	if a == nil {
		return 0
	}
	a.rbMu.Lock()
	svc := a.rb
	a.rbMu.Unlock()
	if svc == nil {
		return 0
	}
	return svc.CacheVersion()
}

// cachedRulebookDedupRules projects active Hub managed rulebook entries purely from the existing
// in-memory rulebook.Cache snapshot (zero local SSOT copy, zero Hub RPCs) for pre-compile standing dedup.
func (a *app) cachedRulebookDedupRules() []memsrc.RulebookRule {
	if a == nil {
		return nil
	}
	a.rbMu.Lock()
	svc := a.rb
	a.rbMu.Unlock()
	if svc == nil {
		return nil
	}
	snaps, _ := svc.CachedActiveSnapshot()
	if len(snaps) == 0 {
		return nil
	}
	out := make([]memsrc.RulebookRule, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, memsrc.RulebookRule{
			ID:          s.ID,
			Rulebook:    s.Rulebook,
			Key:         s.Key,
			Group:       s.Group,
			Text:        s.Text,
			CompactText: s.CompactText,
			ExtID:       s.ExtID,
			Tags:        s.Tags,
		})
	}
	return out
}

func (a *app) stanceLayerMode() string {
	if a == nil || a.c == nil {
		return curate.StanceLayerOff
	}
	return a.c.Config().StanceLayerMode()
}

func (a *app) captureCarrierSnapshots() carrierSnapshots {
	if a == nil {
		return carrierSnapshots{}
	}
	var ov *overview.State
	if a.ov != nil {
		ov = a.ov.Snapshot()
	}
	var stances []entry.StanceExportView
	var stancesGen uint64
	if a.c != nil {
		stances, stancesGen = a.c.StancesSnapshot()
	}
	return carrierSnapshots{
		ov:         ov,
		led:        a.ledgerSnapshot(),
		stances:    stances,
		stancesGen: stancesGen,
	}
}

func (a *app) cachedCarrierAliases(st *store.State, memGen uint64, snaps carrierSnapshots, in sharedClaimsInput, unifiedLine bool) (map[string][]settle.CorrectionAlias, string) {
	if in.Mode != curate.ClaimsReadOn || in.Source == nil || len(in.Corrections) == 0 {
		return nil, ""
	}
	var stLen, ledLen, ovLen int
	var ledUpdated string
	if st != nil {
		stLen = len(st.Entries)
	}
	if snaps.led != nil {
		ledLen = len(snaps.led.Rules)
		ledUpdated = snaps.led.UpdatedAt
	}
	if snaps.ov != nil {
		ovLen = len(snaps.ov.Patterns)
	}
	key := carrierAliasCacheKey{
		gen:          memGen,
		stEntriesLen: stLen,
		corrVersion:  in.CorrectionsVersion,
		led:          snaps.led,
		ledUpdatedAt: ledUpdated,
		ledRulesLen:  ledLen,
		ov:           snaps.ov,
		ovPatterns:   ovLen,
		unifiedLine:  unifiedLine,
	}
	checkCache := func() (map[string][]settle.CorrectionAlias, string, bool) {
		if a == nil {
			return nil, "", false
		}
		a.memCacheMu.RLock()
		defer a.memCacheMu.RUnlock()
		if a.memCache.aliasValid && a.memCache.aliasKey == key {
			return a.memCache.aliases, a.memCache.aliasFP, true
		}
		return nil, "", false
	}
	if aliases, fp, ok := checkCache(); ok {
		return aliases, fp
	}
	compute := func() carrierAliasResult {
		if aliases, fp, ok := checkCache(); ok {
			return carrierAliasResult{aliases: aliases, fp: fp}
		}
		ovSt := overview.ExitStateFor(st, unifiedLine)
		_, aliases := resolveCarrierTransitionsAndAliases(
			in.Corrections,
			st,
			ovSt,
			offlineExitSources{Overview: snaps.ov, Ledger: snaps.led},
			in.Source.GroupOf,
			true,
		)
		fp := carrierAliasesFingerprint(aliases)
		if a != nil {
			a.memCacheMu.Lock()
			if a.memCache.gen == memGen {
				a.memCache.aliasKey = key
				a.memCache.aliasValid = true
				a.memCache.aliases = aliases
				a.memCache.aliasFP = fp
				a.memCache.aliasBuilds++
			}
			a.memCacheMu.Unlock()
		}
		return carrierAliasResult{aliases: aliases, fp: fp}
	}
	if a != nil {
		res := a.memCache.aliasSF.Do(key, compute)
		return res.aliases, res.fp
	}
	res := compute()
	return res.aliases, res.fp
}

func (a *app) buildExtrasKeyWithSnapshots(st *store.State, includeAllLedger bool, asOfDay string, unifiedLine bool, preserveCoreProfile bool, gen uint64, claimsIn sharedClaimsInput, snaps carrierSnapshots) (extrasCacheKey, *overview.State, *store.State, *ledger.State, *portrait.Portrait) {
	ppKey := a.personPortraitsKey(st, gen, asOfDay, claimsIn)
	ov := snaps.ov
	ovLen := 0
	if ov != nil {
		ovLen = len(ov.Patterns)
	}
	led := snaps.led
	ledLen := 0
	ledTombLen := 0
	ledUpdated := ""
	if led != nil {
		ledLen = len(led.Rules)
		ledTombLen = len(led.RejectedLineages)
		ledUpdated = led.UpdatedAt
	}
	pt := a.portraitLoadedSnapshot()
	ptGen := ""
	ptBasis := ""
	ptTombLen := 0
	if pt != nil {
		ptGen = pt.GeneratedAt
		ptBasis = pt.BasisHash
		ptTombLen = len(pt.RejectedLineages)
	}
	ovSt := overview.ExitStateFor(st, unifiedLine)
	crMode := claimsIn.Mode
	var corrSize, corrMod int64
	corrVer := ""
	if crMode == curate.ClaimsReadOn {
		corrSize = claimsIn.CorrectionsSize
		corrMod = claimsIn.CorrectionsModNano
		corrVer = claimsIn.CorrectionsVersion
	}
	pairVer := ""
	if unifiedLine && claimsIn.Source != nil {
		pairVer = claimsIn.Source.PairVersion
	}
	stMode := a.stanceLayerMode()
	var stancesGen uint64
	if stMode == curate.StanceLayerOn {
		stancesGen = snaps.stancesGen
	}
	key := extrasCacheKey{
		ppKey:               ppKey,
		asOfDay:             asOfDay,
		ov:                  ov,
		ovPatternsLen:       ovLen,
		led:                 led,
		ledRulesLen:         ledLen,
		ledTombstonesLen:    ledTombLen,
		ledUpdatedAt:        ledUpdated,
		pt:                  pt,
		ptGeneratedAt:       ptGen,
		ptBasisHash:         ptBasis,
		ptTombstonesLen:     ptTombLen,
		rbCacheVersion:      a.rulebookCacheVersion(),
		includeAllLedger:    includeAllLedger,
		promoteMode:         a.standingPromoteMode(),
		ovStanding:          a.overviewStandingMode(),
		ovWithState:         ovSt != nil,
		unifiedLine:         unifiedLine,
		preserveCoreProfile: preserveCoreProfile,
		pairVersion:         pairVer,
		claimsRead:          crMode,
		corrLogSize:         corrSize,
		corrLogModNano:      corrMod,
		corrLogVersion:      corrVer,
		stanceLayer:         stMode,
		stancesGen:          stancesGen,
		liveDeltaGen:        a.liveDeltaGen(),
	}
	return key, ov, ovSt, led, pt
}

func (a *app) exitQuarantineLoader() *entry.ExitQuarantineLoader {
	dir := strings.TrimSpace(a.stateDir())
	if dir == "" {
		return nil
	}
	a.exitQuarantineMu.Lock()
	defer a.exitQuarantineMu.Unlock()
	if a.exitQuarantine == nil || a.exitQuarantineDir != dir {
		a.exitQuarantine = entry.NewExitQuarantineLoader(dir)
		a.exitQuarantineDir = dir
	}
	return a.exitQuarantine
}

func (a *app) currentExitQuarantine() *entry.ExitQuarantine {
	return a.exitQuarantineLoader().Current()
}

func (a *app) stateDir() string {
	if a == nil {
		return ""
	}
	if a.c != nil && a.c.St != nil && strings.TrimSpace(a.c.St.Dir) != "" {
		return a.c.St.Dir
	}
	return a.dataDir
}

// correctionLogStat returns the (size, modTimeUnixNano) of
// applicability-corrections.jsonl ONLY when claimsRead is "on". Under "off"
// and "shadow", it performs zero filesystem syscalls and returns (0, 0).
func (a *app) correctionLogStat(claimsRead string) (int64, int64) {
	if curate.NormalizeClaimsRead(claimsRead) != curate.ClaimsReadOn {
		return 0, 0
	}
	return statCorrectionsFile(a.stateDir(), a.statCorrectionLog)
}

func (a *app) recordClaimsLogHealth(claimsIn sharedClaimsInput) {
	if a == nil {
		return
	}
	a.claimsLogMu.Lock()
	defer a.claimsLogMu.Unlock()
	if claimsIn.ConfiguredMode != curate.ClaimsReadOn {
		a.claimsLogHealth = claimsLogHealthSnapshot{}
		return
	}
	if claimsIn.CorrectionsUnreadable {
		a.claimsLogHealth = claimsLogHealthSnapshot{
			unreadable: true,
			stopped:    claimsIn.CorrectionsStopped,
			issueCount: claimsIn.CorrectionsIssueCount,
			reason:     claimsIn.CorrectionsUnreadableReason,
		}
		return
	}
	a.claimsLogHealth = claimsLogHealthSnapshot{}
}

// claimsCorrectionLogStatusLine reports unreadable applicability-corrections
// log state in enkeep_rerun_status (count, stopped flag, and content-free reason;
// never entry text) whenever claims_read=on fell back fail-closed to off.
func (a *app) claimsCorrectionLogStatusLine() string {
	if a == nil || a.c == nil || a.claimsReadMode() != curate.ClaimsReadOn {
		return ""
	}
	a.claimsLogMu.Lock()
	h := a.claimsLogHealth
	a.claimsLogMu.Unlock()
	if !h.unreadable {
		return ""
	}
	return fmt.Sprintf("Claims correction log: unreadable (issues=%d stopped=%t reason=%s); claims_read fell back to off and wire triples are withheld.",
		h.issueCount, h.stopped, h.reason)
}

// claimsInputForState builds the authoritative claims-reading input ONCE per
// request entry through the single shared buildSharedClaimsInputWithStat
// constructor also used by offline commands.
func (a *app) claimsInputForState(st *store.State) sharedClaimsInput {
	unified := a != nil && isUnifiedStandingProfile(a.standingProfile())
	return a.claimsInputForStateWithSnapshots(st, a.memCacheGeneration(), a.captureCarrierSnapshots(), unified)
}

// claimsInputForStateWithSnapshots builds the authoritative claims-reading
// input using a caller-captured (ov, led) snapshot pair so resolved carrier
// aliases and downstream extras/atlas rendering always come from the same
// snapshot. Under off, shadow, or zero transitions, CarrierAliases stays nil
// and CorrectionsVersion stays byte-identical to main.
func (a *app) claimsInputForStateWithSnapshots(st *store.State, memGen uint64, snaps carrierSnapshots, unifiedLine bool) sharedClaimsInput {
	in := buildSharedClaimsInputWithStat(st, a.stateDir(), a.claimsReadMode(), nil, nil, false, a.statCorrectionLog)
	a.recordClaimsLogHealth(in)
	if in.Mode == curate.ClaimsReadOn && in.Source != nil && len(in.Corrections) > 0 {
		aliases, fp := a.cachedCarrierAliases(st, memGen, snaps, in, unifiedLine)
		in.Source.AttachCarrierAliases(aliases, fp)
		in.CorrectionsVersion = in.Source.CorrectionsVersion
	}
	return in
}

// claimsInputForWithdrawal builds the page-action claims source for the
// filtered substate while resolving carrier aliases on the complete state.
// Merged predecessors are absent from the projection but must still be found.
func (a *app) claimsInputForWithdrawal(sub, full *store.State) sharedClaimsInput {
	memGen := a.memCacheGeneration()
	snaps := a.captureCarrierSnapshots()
	in := buildSharedClaimsInputWithStat(sub, a.stateDir(), a.claimsReadMode(), nil, nil, false, a.statCorrectionLog)
	a.recordClaimsLogHealth(in)
	if in.Mode == curate.ClaimsReadOn && in.Source != nil && len(in.Corrections) > 0 {
		aliases, fp := a.cachedCarrierAliases(full, memGen, snaps, in, false)
		in.Source.AttachCarrierAliases(aliases, fp)
		in.CorrectionsVersion = in.Source.CorrectionsVersion
	}
	return in
}

// claimsSourceForState returns the shared exitline.ClaimsSource for st.
func (a *app) claimsSourceForState(st *store.State) *exitline.ClaimsSource {
	return a.claimsInputForState(st).Source
}

// buildExtras assembles the overview L1 extras plus the v0.5 carrier Extra (ledger rules, 10-dim portrait,
// and Focus people dual-channel exports) and v0.6 read-only Hub rulebook.Cache dedup & tombstone carrier Extras,
// cached by immutable snapshot pointers so multi-page memory.entries reads and UI subpages avoid redundant O(N) rebuilds.
// asOfDay is passed explicitly all the way through ledger, Focus people, and memsrc compilation.
func (a *app) buildExtras(st *store.State, includeAllLedger bool, asOfDay string) []memsrc.Extra {
	gen := a.memCacheGeneration()
	isApp := isUnifiedStandingProfile(a.standingProfile())
	snaps := a.captureCarrierSnapshots()
	claimsIn := a.claimsInputForStateWithSnapshots(st, gen, snaps, isApp)
	if isApp {
		attachActivePairs(a.stateDir(), &claimsIn)
	}
	return a.buildExtrasWithSnapshots(st, includeAllLedger, asOfDay, isApp, isApp, gen, claimsIn, snaps)
}

// buildExtrasWithUnifiedLine builds the cached extras slice sharing a single
// overview.ExitStateFor evaluation between cache key and builder. When
// unifiedLine is true, upstream carriers (overview, ledger, portrait) emit raw
// unformatted fields so downstream memsrc formats every line once.
func (a *app) buildExtrasWithUnifiedLine(st *store.State, includeAllLedger bool, asOfDay string, unifiedLine bool) []memsrc.Extra {
	gen := a.memCacheGeneration()
	snaps := a.captureCarrierSnapshots()
	claimsIn := a.claimsInputForStateWithSnapshots(st, gen, snaps, unifiedLine)
	preserveCore := isUnifiedStandingProfile(a.standingProfile())
	if preserveCore {
		attachActivePairs(a.stateDir(), &claimsIn)
	}
	return a.buildExtrasWithSnapshots(st, includeAllLedger, asOfDay, unifiedLine, preserveCore, gen, claimsIn, snaps)
}

// buildExtrasWithClaims builds the cached extras slice using a single
// pre-captured (gen, claimsIn) snapshot so the cache key and built content
// always originate from the exact same claims_read state.
func (a *app) buildExtrasWithClaims(st *store.State, includeAllLedger bool, asOfDay string, unifiedLine bool, preserveCoreProfile bool, gen uint64, claimsIn sharedClaimsInput) []memsrc.Extra {
	return a.buildExtrasWithSnapshots(st, includeAllLedger, asOfDay, unifiedLine, preserveCoreProfile, gen, claimsIn, a.captureCarrierSnapshots())
}

func (a *app) buildExtrasWithSnapshots(st *store.State, includeAllLedger bool, asOfDay string, unifiedLine bool, preserveCoreProfile bool, gen uint64, claimsIn sharedClaimsInput, snaps carrierSnapshots) []memsrc.Extra {
	key, ov, ovSt, led, pt := a.buildExtrasKeyWithSnapshots(st, includeAllLedger, asOfDay, unifiedLine, preserveCoreProfile, gen, claimsIn, snaps)

	a.memCacheMu.RLock()
	if includeAllLedger {
		if a.memCache.traceExtrasValid && a.memCache.traceExtrasKey == key {
			cached := a.memCache.traceExtras
			a.memCacheMu.RUnlock()
			return cached
		}
	} else {
		if a.memCache.memValid && a.memCache.memKey == key {
			cached := a.memCache.memExtras
			a.memCacheMu.RUnlock()
			return cached
		}
	}
	a.memCacheMu.RUnlock()

	return a.extrasSF.Do(key, func() []memsrc.Extra {
		a.memCacheMu.RLock()
		if includeAllLedger {
			if a.memCache.traceExtrasValid && a.memCache.traceExtrasKey == key {
				cached := a.memCache.traceExtras
				a.memCacheMu.RUnlock()
				return cached
			}
		} else {
			if a.memCache.memValid && a.memCache.memKey == key {
				cached := a.memCache.memExtras
				a.memCacheMu.RUnlock()
				return cached
			}
		}
		a.memCacheMu.RUnlock()

		defer attachScopedClaimsCachesForMode(st, &claimsIn, unifiedLine)()

		var extras []memsrc.Extra
		if ov != nil {
			recallOnly := key.ovStanding == curate.OverviewStandingSingle
			if unifiedLine {
				extras = overview.ExitsWithOptions(ovSt, ov, overview.ExitOptions{
					UnifiedLine:  true,
					RecallOnly:   recallOnly,
					ClaimsCtx:    claimsIn.Base,
					ClaimsSource: claimsIn.Source,
				})
			} else if recallOnly {
				// v0.7 single source: the overview's patterns stay in recall; they stand only through the ledger and
				// the portrait they were handed to (migrate-v07).
				extras = overview.ExitsRecallOnly(ovSt, ov)
			} else {
				extras = overview.ExitsWithState(ovSt, ov)
			}
		}
		tombstones := a.sharedRejectedLineages()
		var carrier memsrc.Extra
		if led != nil {
			pol := a.ledgerPolicy()
			lOpts := ledger.ExportOptions{
				UnifiedLine:              unifiedLine,
				PreserveCoreProfileClass: preserveCoreProfile,
				ClaimsCtx:                claimsIn.Base,
				ClaimsSource:             claimsIn.Source,
				ExtraTombstones:          tombstones,
			}
			if includeAllLedger {
				carrier.LedgerItems = led.ExportAllWithOptions(st, asOfDay, pol, lOpts)
			} else {
				carrier.LedgerItems = led.ExportResidentWithOptions(st, asOfDay, pol, lOpts)
			}
			if len(tombstones) > 0 && len(carrier.LedgerItems) > 0 {
				carrier.LedgerItems = filterLedgerItemsByTombstones(carrier.LedgerItems, tombstones)
			}
		}
		if pt != nil {
			var pv entry.PortraitExportView
			if unifiedLine {
				pv = pt.ExportViewWithOptions(st, portrait.ExportOptions{UnifiedLine: true, ClaimsCtx: claimsIn.Base, ClaimsSource: claimsIn.Source})
			} else {
				pv = pt.ExportView()
			}
			if len(tombstones) > 0 && len(pv.Claims) > 0 {
				pv.Claims = filterPortraitClaimsByTombstones(pv.Claims, tombstones)
			}
			if pv.BioOverview != "" || len(pv.Claims) > 0 {
				carrier.Portrait = &pv
			}
		}
		if st != nil && len(st.Contacts) > 0 {
			carrier.PersonPortraits = a.cachedPersonPortraits(st, key.ppKey, claimsIn)
		}
		if key.stanceLayer == curate.StanceLayerOn && len(snaps.stances) > 0 {
			carrier.Stances = snaps.stances
		}
		if len(carrier.LedgerItems) > 0 || carrier.Portrait != nil || len(carrier.PersonPortraits) > 0 || len(carrier.Stances) > 0 {
			extras = append(extras, carrier)
		}
		if rbRules := a.cachedRulebookDedupRules(); len(rbRules) > 0 {
			extras = append(extras, memsrc.RulebookDedupExtras(rbRules)...)
		}
		if len(tombstones) > 0 {
			extras = append(extras, memsrc.LineageTombstoneExtras(tombstones)...)
		}
		if cap(extras) > len(extras) {
			trimmed := make([]memsrc.Extra, len(extras))
			copy(trimmed, extras)
			extras = trimmed
		}

		a.memCacheMu.Lock()
		if a.memCache.gen == key.ppKey.gen {
			if includeAllLedger {
				a.memCache.traceExtrasKey = key
				a.memCache.traceExtras = extras
				a.memCache.traceExtrasValid = true
			} else {
				a.memCache.memKey = key
				a.memCache.memExtras = extras
				a.memCache.memValid = true
				a.memCache.memBuilds++
				a.memCache.memExtrasGen++
			}
		}
		a.memCacheMu.Unlock()
		return extras
	})
}

func matchesAnyLineageTombstone(ledgerRef string, evIDs []string, texts []string, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 {
		return false
	}
	for _, ts := range tombstones {
		if ts.MatchesLineage(ledgerRef, evIDs) {
			return true
		}
		if fp := norm.Q(ts.TextFingerprint); fp != "" {
			for _, txt := range texts {
				if tq := norm.Q(txt); tq != "" && tq == fp {
					return true
				}
			}
		}
	}
	return false
}

func filterLedgerItemsByTombstones(items []entry.ResidentLedgerItem, tombstones []entry.LineageTombstone) []entry.ResidentLedgerItem {
	out, _ := filterLedgerItemsByTombstonesWithTraces(items, tombstones)
	return out
}

// filterLedgerItemsByTombstonesWithTraces applies the consumer-side rule: a confirmed-hard item is blocked
// only by an explicit rule-page retirement targeting its own ID, while other items retain lineage matching.
// Removed items are returned as text-free exit traces instead of disappearing silently.
func filterLedgerItemsByTombstonesWithTraces(items []entry.ResidentLedgerItem, tombstones []entry.LineageTombstone) ([]entry.ResidentLedgerItem, []entry.ExitTraceItem) {
	out := make([]entry.ResidentLedgerItem, 0, len(items))
	var removed []entry.ExitTraceItem
	removedWinner := false
	for _, it := range items {
		if ledgerItemTombstoned(it, tombstones) {
			if len(it.AllSupersededRuleIDs()) > 0 {
				removedWinner = true
			}
			removed = append(removed, ledger.TombstonedItemExitTrace(it))
			continue
		}
		out = append(out, it)
	}
	if removedWinner && len(out) > 0 {
		sup := entry.BuildSupersededRuleSet(out)
		for i := range out {
			stillSup := sup[strings.TrimSpace(out[i].ID)]
			wasDemoted := out[i].DemotedByConflict
			out[i].DemotedByConflict = stillSup
			if wasDemoted && !stillSup && out[i].RankScore > 0 {
				out[i].RankScore = min(1.0, out[i].RankScore*2)
			}
			if !stillSup && out[i].StandingDisqualifiedReason == entry.ExitReasonSupersededByAuthority {
				if reopenOK, reopenReason := entry.CanReopenSupersededStanding(out[i]); reopenOK {
					out[i].StandingDisqualified = false
					out[i].StandingDisqualifiedReason = ""
				} else {
					out[i].StandingDisqualified = true
					out[i].StandingDisqualifiedReason = reopenReason
				}
			}
			if !stillSup {
				out[i].ReopenStandingQualified = false
			}
		}
	}
	return out, removed
}

func ledgerItemTombstoned(it entry.ResidentLedgerItem, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 {
		return false
	}
	evIDs := append([]string{it.ID}, it.CoveredIDs...)
	for _, ts := range tombstones {
		if it.IsConfirmedHard() {
			if entry.TombstoneBlocksConfirmedHard(ts, it.ID) {
				return true
			}
			continue
		}
		if ts.MatchesLineage(it.ID, evIDs) {
			return true
		}
		if fp := norm.Q(ts.TextFingerprint); fp != "" {
			for _, txt := range []string{it.Text, it.CompactText} {
				if tq := norm.Q(txt); tq != "" && tq == fp {
					return true
				}
			}
		}
	}
	return false
}

// attachLedgerTombstoneExitTraces reconstructs the all-ledger export used by trace compilation and merges
// the pre-filter tombstone decisions into the final trace list. The standing candidates are unchanged.
func (a *app) attachLedgerTombstoneExitTraces(st *store.State, led *ledger.State, asOfDay string, unifiedLine bool, claimsIn sharedClaimsInput, traces []entry.ExitTraceItem) []entry.ExitTraceItem {
	if led == nil {
		return traces
	}
	tombstones := a.sharedRejectedLineages()
	if len(tombstones) == 0 {
		return traces
	}
	pol := a.ledgerPolicy()
	var items []entry.ResidentLedgerItem
	if unifiedLine {
		items = led.ExportAllWithOptions(st, asOfDay, pol, ledger.ExportOptions{
			UnifiedLine:              true,
			PreserveCoreProfileClass: true,
			ClaimsCtx:                claimsIn.Base,
			ClaimsSource:             claimsIn.Source,
		})
	} else {
		items = led.ExportAllWithPolicy(st, asOfDay, pol)
	}
	_, removed := filterLedgerItemsByTombstonesWithTraces(items, tombstones)
	return mergeLedgerTombstoneExitTraces(traces, removed)
}

// mergeLedgerTombstoneExitTraces merges pre-filter tombstone traces without downgrading an existing
// standing trace for the same ID.
func mergeLedgerTombstoneExitTraces(traces, removed []entry.ExitTraceItem) []entry.ExitTraceItem {
	if len(removed) == 0 {
		return traces
	}
	index := make(map[string]int, len(traces)+len(removed))
	for i := range traces {
		if traces[i].ID != "" {
			index[traces[i].ID] = i
		}
	}
	for _, tr := range removed {
		if i, ok := index[tr.ID]; ok {
			if traces[i].Disposition == entry.ExitDispStanding {
				continue
			}
			traces[i] = tr
			continue
		}
		index[tr.ID] = len(traces)
		traces = append(traces, tr)
	}
	return traces
}

func filterPortraitClaimsByTombstones(claims []entry.PortraitExportClaim, tombstones []entry.LineageTombstone) []entry.PortraitExportClaim {
	out := make([]entry.PortraitExportClaim, 0, len(claims))
	for _, cl := range claims {
		ledgerRef := ""
		for _, eid := range cl.EvidenceIDs {
			if isLedgerRuleIDStr(eid) {
				ledgerRef = eid
				break
			}
		}
		evIDs := append([]string{cl.ID}, cl.EvidenceIDs...)
		if matchesAnyLineageTombstone(ledgerRef, evIDs, []string{cl.Text}, tombstones) {
			continue
		}
		out = append(out, cl)
	}
	return out
}

// traceExtras returns the extras passed into memsrc.CompileResident / memsrc.TraceExits for ExitTrace audits.
func (a *app) traceExtras(st *store.State) []memsrc.Extra {
	return a.buildExtras(st, true, a.serviceAsOfDay())
}

func (a *app) wireFoldOptionsForState(st *store.State, asOfDay string, unifiedLine, reincluded bool, claimsIn sharedClaimsInput) (*memsrc.WireFoldOptions, string) {
	reader := a.wireReader
	readerKey := a.wireReaderKey
	if reader == nil && readerKey == "" && claimsIn.Source != nil {
		readerKey = claimsIn.Mode + "|" + claimsIn.CorrectionsVersion
	}
	if reader != nil && readerKey == "" {
		return nil, ""
	}
	placeIdx := a.wirePlaceIndexSnapshot()
	if placeIdx == nil {
		placeIdx = buildOfflineWirePlaceIndex(st, nil, nil)
	}
	wo := buildResidentWireFoldOptions(st, asOfDay, unifiedLine, reincluded, "", claimsIn, placeIdx, reader, readerKey)
	reincFlag := "0"
	if reincluded {
		reincFlag = "1"
	}
	key := reincFlag + "|" + placeIdx.Version + "|" + readerKey
	return wo, key
}

// retiredSourcesFile is the optional state-directory registry listing explicitly
// retired source paths/KB refs (either ["docs/old.md"], {"sources":["docs/old.md"]},
// or {"docs/old.md":false}). Unknown/unregistered paths are never treated as retired.
const retiredSourcesFile = curate.RetiredSourcesFile

// buildActiveSourcesForOfflineState constructs the explicit-retired map (ref -> false)
// for single-goroutine offline CLI tools that exclusively own st. Live serving paths
// never call this function; they read the immutable Snapshot.RetiredSources built
// once under the store lock in Curator.Publish().
func buildActiveSourcesForOfflineState(stateDir string, st *store.State) map[string]bool {
	var cursors map[string]string
	if st != nil {
		cursors = st.Cursors
	}
	return curate.CollectRetiredSources(stateDir, cursors)
}

func activeSourcesCacheKey(m map[string]bool) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k, active := range m {
		if !active {
			if s := strings.ToLower(strings.TrimSpace(k)); s != "" {
				keys = append(keys, s)
			}
		}
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	sum := sha256.Sum256([]byte(strings.Join(keys, "\x1f")))
	return hex.EncodeToString(sum[:8])
}

func (a *app) activeSourcesForSnapshot() map[string]bool {
	if a == nil || a.c == nil {
		return nil
	}
	return a.c.RetiredSourcesSnapshot()
}

// exitTraces compiles the current standing set and deterministic ExitTrace without taking the store lock,
// cached per immutable snapshot + resident budget so ledgerPage / ledgerRulePage return rapidly.
func (a *app) exitTraces(st *store.State) ([]memsrc.Candidate, []entry.ExitTraceItem) {
	if st == nil {
		return nil, nil
	}
	return a.exitTracesOnEffective(a.effectiveState(st))
}

func (a *app) exitTracesOnEffective(eff *store.State) ([]memsrc.Candidate, []entry.ExitTraceItem) {
	room := memsrc.ResidentBytes
	if rb := a.cfg().ResidentBytes; rb > 0 {
		room = rb
	}
	asOfDay := a.serviceAsOfDay()
	profile := a.standingProfile()
	isApp := isUnifiedStandingProfile(profile)
	room = memsrc.ClampResidentBytesForProfile(room, profile)
	memGen := a.memCacheGeneration()
	snaps := a.captureCarrierSnapshots()
	claimsIn := a.claimsInputForStateWithSnapshots(eff, memGen, snaps, isApp)
	if isApp {
		attachActivePairs(a.stateDir(), &claimsIn)
	}
	if hook := a.onAfterClaimsSnapshot; hook != nil {
		hook()
	}
	rawWireActive, reincluded := a.wireApplicabilityFlags()
	wireActive := isApp && rawWireActive
	var wireFoldOpts *memsrc.WireFoldOptions
	wireFoldKey := ""
	if wireActive {
		wireFoldOpts, wireFoldKey = a.wireFoldOptionsForState(eff, asOfDay, isApp, reincluded, claimsIn)
	}
	activeSources := a.activeSourcesForSnapshot()
	extrasKey, _, _, _, _ := a.buildExtrasKeyWithSnapshots(eff, true, asOfDay, isApp, isApp, memGen, claimsIn, snaps)
	ek := exitTraceCacheKey{extrasKey: extrasKey, room: room, profile: profile, wireActive: wireActive, wireFoldKey: wireFoldKey, activeSrcKey: activeSourcesCacheKey(activeSources)}

	a.memCacheMu.RLock()
	if a.memCache.exitValid && a.memCache.exitKey == ek {
		cands, traces := a.memCache.exitCands, a.memCache.exitTraces
		a.memCacheMu.RUnlock()
		return cands, traces
	}
	a.memCacheMu.RUnlock()

	res := a.memCache.exitTraceSF.Do(ek, func() exitTraceResult {
		a.memCacheMu.RLock()
		if a.memCache.exitValid && a.memCache.exitKey == ek {
			cands, traces := a.memCache.exitCands, a.memCache.exitTraces
			a.memCacheMu.RUnlock()
			return exitTraceResult{cands: cands, traces: traces}
		}
		a.memCacheMu.RUnlock()

		defer attachScopedClaimsCachesForMode(eff, &claimsIn, isApp)()

		extras := a.buildExtrasWithSnapshots(eff, true, asOfDay, isApp, isApp, memGen, claimsIn, snaps)
		allocMode := ""
		if profile != memsrc.StandingProfileLegacy {
			allocMode = profile
		}
		compileOpts := newResidentCompileOptions(asOfDay, allocMode, claimsIn)
		compileOpts.ActiveSources = activeSources
		compileOpts.SpaceDomains = a.hubSpaceDomainsSnapshot()
		if isApp {
			compileOpts.WireApplicabilityActive = wireActive
			if wireActive && wireFoldOpts != nil {
				// Re-bind Source to the scoped claimsIn.Source created above so
				// WireFoldOptions.Source matches compileOpts.ClaimsSource and
				// shares its per-pass read cache.
				wo := *wireFoldOpts
				wo.Source = claimsIn.Source
				compileOpts.WireFoldOptions = &wo
			}
		}
		cands, traces := memsrc.CompileResidentWithOptions(eff, extras, room, compileOpts)
		traces = a.attachLedgerTombstoneExitTraces(eff, snaps.led, asOfDay, isApp, claimsIn, traces)

		a.memCacheMu.Lock()
		if a.memCache.gen == memGen {
			a.memCache.exitKey = ek
			a.memCache.exitCands = cands
			a.memCache.exitTraces = traces
			a.memCache.exitValid = true
		}
		a.memCacheMu.Unlock()
		return exitTraceResult{cands: cands, traces: traces}
	})
	return res.cands, res.traces
}

// memoryPage is one page from the snapshot, with the pool's counts; not_ready before the first snapshot. It is the hub's
// read (memsrc.HubPageWith, 0.4.3 / 0.5.1): only the entries the hub uses, at most memsrc.HubPoolMost, so a complete read
// never passes the hub's page bound.
func (a *app) memoryPage(p memsrc.Params) (memsrc.Result, memsrc.Counts, error) {
	return a.memoryPageCtx(context.Background(), p)
}

// servedInputs is the immutable input set shared by reads and background builds.
type servedInputs struct {
	version uint64
	memGen  uint64
	snap    *curate.Snapshot
	st      *store.State
	sum     *profile.Summary
	snaps   carrierSnapshots
	claims  sharedClaimsInput
	extras  []memsrc.Extra
	params  memsrc.Params
}
type servedView struct {
	room     int
	verified bool
}

func (a *app) rememberServedView(room int, verified bool) {
	if a == nil || room <= 0 {
		return
	}
	v := servedView{room: room, verified: verified}
	a.viewMu.Lock()
	defer a.viewMu.Unlock()
	for i, old := range a.recentViews {
		if old == v {
			a.recentViews = append(a.recentViews[:i], a.recentViews[i+1:]...)
			break
		}
	}
	if len(a.recentViews) == memsrc.ServedViewSlots {
		a.recentViews = a.recentViews[1:]
	}
	a.recentViews = append(a.recentViews, v)
}

// buildServedInputs assembles state, carriers, claims, extras and applicability inputs once.
func (a *app) buildServedInputs(snap *curate.Snapshot, asOfDay string) *servedInputs {
	if a == nil || a.c == nil || snap == nil || snap.State == nil {
		return nil
	}
	memGen := a.memCacheGeneration()
	eff := a.effectiveState(snap.State)
	if asOfDay == "" {
		asOfDay = a.serviceAsOfDay()
	}
	profileName := a.standingProfile()
	room := a.cfg().ResidentBytes
	unified := isUnifiedStandingProfile(profileName)
	snaps := a.captureCarrierSnapshots()
	claimsIn := a.claimsInputForStateWithSnapshots(eff, memGen, snaps, unified)
	a.logApplicabilityProfileWarnings(profileName, a.cfg(), &claimsIn)
	if unified {
		attachActivePairs(a.stateDir(), &claimsIn)
	}
	if hook := a.onAfterClaimsSnapshot; hook != nil {
		hook()
	}
	active, reincluded := a.wireApplicabilityFlags()
	cleanup := attachScopedClaimsCachesForMode(eff, &claimsIn, unified || active)
	extras := a.buildExtrasWithSnapshots(eff, false, asOfDay, unified, unified, memGen, claimsIn, snaps)
	a.memCacheMu.RLock()
	var extrasGen uint64
	if a.memCache.memValid && len(a.memCache.memExtras) == len(extras) && (len(extras) == 0 || &a.memCache.memExtras[0] == &extras[0]) {
		extrasGen = a.memCache.memExtrasGen
	}
	a.memCacheMu.RUnlock()
	var selfCard *memsrc.SelfCardSurface
	if a.selfcardAtlasEnabled() && a.c != nil && a.c.St != nil && strings.TrimSpace(a.c.St.Dir) != "" {
		surface, err := a.frozenSelfCardSurfaceWithSnapshots(eff, asOfDay, extras, memGen, claimsIn, active, snaps)
		if err != nil {
			log.Printf("enkeep-memory: selfcard_atlas surface build failed; serving the standard standing set: %v", err)
		} else {
			selfCard = surface
		}
	}
	cleanup()
	wp := memsrc.Params{
		Contribution: memorySourceID, AsOfDay: asOfDay, StandingProfile: profileName,
		ResidentBytes: room, ExtrasGen: extrasGen, UnifiedLine: unified, Views: memsrc.NewViewSet(),
		SelfCardSurface: selfCard,
		ActiveSources:   snap.RetiredSources, WireApplicability: active,
		WireHubReincluded: reincluded, ExitQuarantine: a.currentExitQuarantine(),
		SpaceDomains: a.hubSpaceDomainsSnapshot(),
	}
	if active {
		wp.WirePlaceIndex = a.wirePlaceIndexSnapshot()
		wp.WireBase = memsrc.WireReadingBase{
			KnownProjects: claimsIn.Base.KnownProjects, KnownProjectSet: claimsIn.Base.KnownProjectSet,
			MainSpaceNames: claimsIn.Base.MainSpaceNames, MainSpaceNameSet: claimsIn.Base.MainSpaceNameSet,
			TodoClosed: claimsIn.Base.TodoClosed,
		}
		wp.WireSource = claimsIn.Source
		if a.wireReader != nil {
			wp.WireReader, wp.WireReaderKey = a.wireReader, a.wireReaderKey
		} else {
			wp.WireReaderKey = claimsIn.Mode + "|" + claimsIn.CorrectionsVersion
		}
	}
	return &servedInputs{
		memGen: memGen, snaps: snaps,
		snap: snap, st: eff, sum: a.c.ProfileForSnapshot(snap),
		claims: claimsIn, extras: extras, params: wp,
	}
}

func (a *app) loadServedForRead(ctx context.Context, requestedDay string) (*servedInputs, error) {
	a.pubMu.Lock()
	readFloor := a.servedPub.floor
	a.pubMu.Unlock()
	if s := a.publishedServed(requestedDay); s != nil {
		return s, nil
	}
	if a.c == nil || a.c.Live == nil {
		return nil, &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
	}
	if requestedDay != "" {
		if hook := a.onServedCheckpoint; hook != nil {
			hook("snapshot")
		}
		snap := a.c.Live.Snapshot()
		if snap == nil || snap.State == nil {
			return nil, &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
		}
		s := a.buildServedInputs(snap, requestedDay)
		if s == nil {
			return nil, &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
		}
		return s, nil
	}
	for {
		if s := a.publishedServed(""); s != nil {
			return s, nil
		}
		b := a.ensureServedBuild(a.serviceAsOfDay())
		var canceled <-chan struct{}
		if ctx != nil {
			canceled = ctx.Done()
		}
		select {
		case <-b.inputs:
		case <-canceled:
			return nil, ctx.Err()
		}
		if b.inputErr != nil && b.version >= readFloor {
			return nil, b.inputErr
		}
		if b.s != nil && b.version >= readFloor {
			// Later invalidations do not change this read's floor; its ViewSet merges the requested view.
			return b.s, nil
		}
	}
}

// servedParams starts from the published common inputs and restores exactly
// the fields owned by this particular request.
func (a *app) servedParams(s *servedInputs, req memsrc.Params, claimsIn sharedClaimsInput) memsrc.Params {
	p := s.params
	p.Limit, p.After = req.Limit, req.After
	p.Space, p.Domain, p.Query = req.Space, req.Domain, req.Query
	p.Projects, p.Layers = req.Projects, req.Layers
	p.TaskType, p.ToolScopes, p.ErrorSig, p.Kinds = req.TaskType, req.ToolScopes, req.ErrorSig, req.Kinds
	p.WireSystemID, p.WireAudit = req.WireSystemID, req.WireAudit
	p.NonMainEntityRecallVerified, p.SkipUnifiedMeta = req.NonMainEntityRecallVerified, req.SkipUnifiedMeta
	p.UnifiedLineSession, p.SceneScanCap = req.UnifiedLineSession, req.SceneScanCap
	if req.SelfCardSurface != nil {
		p.SelfCardSurface = req.SelfCardSurface
	}
	p.InvalidationReason, p.PrePoolDiag = req.InvalidationReason, req.PrePoolDiag
	if req.ResidentBytes > 0 {
		p.ResidentBytes = req.ResidentBytes
	}
	p.UnifiedLine = p.UnifiedLine || req.UnifiedLine
	if req.ActiveSources != nil {
		p.ActiveSources = req.ActiveSources
	}
	if req.ExitQuarantine != nil {
		p.ExitQuarantine = req.ExitQuarantine
	}
	if req.SpaceDomains != nil {
		p.SpaceDomains = req.SpaceDomains
	}
	if len(req.WireBase.KnownProjects) > 0 || len(req.WireBase.MainSpaceNames) > 0 || len(req.WireBase.TodoClosed) > 0 {
		p.WireBase = req.WireBase
	}
	if req.WirePlaceIndex != nil {
		p.WirePlaceIndex = req.WirePlaceIndex
	}
	if req.WireReader != nil {
		p.WireReader, p.WireReaderKey = req.WireReader, req.WireReaderKey
	}
	if p.WireApplicability {
		p.WireSource = claimsIn.Source
		if req.WireSource != nil {
			p.WireSource = req.WireSource
		}
	}
	p.ClaimsSource = claimsIn.Source
	return p
}

func (a *app) memoryPageCtx(ctx context.Context, p memsrc.Params) (memsrc.Result, memsrc.Counts, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return memsrc.Result{}, memsrc.Counts{}, err
		}
	}
	auditEpoch := a.wireAuditEpoch.Load()
	requestedDay := p.AsOfDay
	cached := a.publishedServed(requestedDay) != nil
	s, err := a.loadServedForRead(ctx, requestedDay)
	if err != nil {
		return memsrc.Result{}, memsrc.Counts{}, err
	}
	eff := s.st
	claimsIn := s.claims
	cleanup := attachScopedClaimsCachesForMode(eff, &claimsIn, s.params.UnifiedLine || s.params.WireApplicability)
	defer cleanup()
	if cached {
		if hook := a.onAfterClaimsSnapshot; hook != nil {
			hook()
		}
	}
	p = a.servedParams(s, p, claimsIn)
	a.rememberServedView(p.ResidentBytes, p.NonMainEntityRecallVerified)
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return memsrc.Result{}, memsrc.Counts{}, err
		}
	}
	preStart, preEv0, preMS0 := time.Now(), eff.EvidenceDiskReads(), eff.MemberSummaryDiskReads()
	a.setPrePoolDiag(&p, eff, preStart, preEv0, preMS0)
	res, counts, err := memsrc.HubPageWithContext(ctx, eff, s.sum, s.extras, p)
	if err == nil && s.params.WireApplicability && counts.WireAudit != nil {
		a.recordWireApplicabilityAudit(auditEpoch, s.snap.Seq, wireApplicabilityPoolKey(p), counts.WireAudit)
	}
	return res, counts, err
}

func (a *app) warmServedViews(s *servedInputs, b *servedBuild) (memsrc.Counts, string, error) {
	var first memsrc.Counts
	var firstKey string
	a.viewMu.Lock()
	views := slices.Clone(a.recentViews)
	a.viewMu.Unlock()
	if len(views) == 0 {
		views = []servedView{{room: s.params.ResidentBytes}}
	}
	for i, v := range views {
		a.pubMu.Lock()
		stale := b.version < a.servedPub.floor
		a.pubMu.Unlock()
		if stale {
			return first, "", errServedStale
		}
		claimsIn := s.claims
		cleanup := attachScopedClaimsCachesForMode(s.st, &claimsIn, s.params.UnifiedLine || s.params.WireApplicability)
		wp := a.servedParams(s, memsrc.Params{
			Contribution: memorySourceID, Limit: 1,
			ResidentBytes: v.room, NonMainEntityRecallVerified: v.verified,
		}, claimsIn)
		_, counts, err := memsrc.HubPageWithContext(context.Background(), s.st, s.sum, s.extras, wp)
		cleanup()
		if err != nil {
			return counts, "", err
		}
		if i == 0 {
			first, firstKey = counts, wireApplicabilityPoolKey(wp)
		}
	}
	return first, firstKey, nil
}

// memoryReading reads every page as the hub would (200 a page, at most 5 pages) and says what came back, for
// enkeep_rerun_status: entries, active, standing, tagged, and how long it took.
func (a *app) memoryReading() string {
	t0 := time.Now()
	p := memsrc.Params{Contribution: memorySourceID, Limit: 200}
	var got, active, standing, pages int
	tagged := true
	var n memsrc.Counts
	for pages < 5 {
		res, c, err := a.memoryPage(p)
		if err != nil {
			return "memory.entries: " + err.Error()
		}
		n = c
		pages++
		tagged = tagged && res.Tagged
		for _, e := range res.Entries {
			got++
			if e.Status == "active" {
				active++
			}
			if e.Standing {
				standing++
			}
		}
		if !res.HasMore || res.After == "" {
			break
		}
		p.After = res.After
	}
	return fmt.Sprintf("memory.entries: %d entr(ies) in %d page(s) of %d in the pool (%d active, %d standing), tagged %t "+
		"(%d of the pool read before the 0.2.0-beta.40 tagging rules, tagged by them on reading), in %d ms; "+
		"left out for the hub: %d candidate or dormant (the hub takes active entries only), %d past the %d-entry bound",
		got, pages, n.Entries, active, standing, tagged, n.Backfilled, time.Since(t0).Milliseconds(),
		n.Withheld, n.Capped, memsrc.HubPoolMost)
}

// --- Self-card and value-free atlas consumption-layer adapter --------------
//
// These functions are the app-layer orchestration half of selfcard_atlas: they project
// the persisted state through the shared curate slot resolver and the pure
// settle package, assemble the value-free atlas inputs, and apply the
// once-per-day freeze gate. All rendering, budgets, the value-leak substring defense and the
// exit-gate checks live in internal/memsrc as pure, tested code. The switch is
// selfcard_atlas (default false); with it off none of this runs on the read
// path.

// selfCardFlagSettleV2TransitionSeedRetired mirrors curate.flagSettleV2TransitionSeedRetired (unexported in the curate package):
// a transition seed retired by the v2 pass must never re-enter the self-card projection.
const selfCardFlagSettleV2TransitionSeedRetired = "settle_v2:w0_seed_retired"

// selfcardAtlasEnabled resolves the selfcard_atlas switch with the same nil-safe receiver
// convention as standingProfile.
func (a *app) selfcardAtlasEnabled() bool {
	if a == nil || a.c == nil {
		return false
	}
	return a.cfg().SelfcardAtlasOn()
}

// setHubCapabilities publishes an immutable copy of the Hub handshake capability
// list via atomic.Pointer so readers need no lock.
func (a *app) setHubCapabilities(caps []string) {
	if a == nil {
		return
	}
	if len(caps) == 0 {
		a.hubCaps.Store(nil)
		return
	}
	cp := append([]string(nil), caps...)
	a.hubCaps.Store(&cp)
}

// hubCapabilities returns the immutable capability slice recorded at initialize.
func (a *app) hubCapabilities() []string {
	if a == nil {
		return nil
	}
	p := a.hubCaps.Load()
	if p == nil {
		return nil
	}
	return *p
}

// hubSupportsSessionPlaces reports whether the Hub advertised the
// assistant_session_places capability during initialize.
func (a *app) hubSupportsSessionPlaces() bool {
	return memsrc.HubSupportsAssistantSessionPlaces(a.hubCapabilities())
}

// setWirePlaceIndex publishes an immutable coordinate alignment snapshot via
// atomic.Pointer so memory.entries reads never lock or issue synchronous RPCs.
func (a *app) setWirePlaceIndex(idx *memsrc.WirePlaceIndex) {
	if a == nil {
		return
	}
	a.wirePlaceIndex.Store(idx)
}

// wirePlaceIndexSnapshot returns the latest immutable coordinate alignment
// snapshot, or nil when not yet populated (HubPageWith falls back to building
// a deterministic index from st.Exits.Projects).
func (a *app) wirePlaceIndexSnapshot() *memsrc.WirePlaceIndex {
	if a == nil {
		return nil
	}
	return a.wirePlaceIndex.Load()
}

// wirePoolAuditRecord pairs one pool's deduplicated wire applicability audit
// with its pool identity (surface/profile/room) and monotonic snapshot sequence.
type wirePoolAuditRecord struct {
	Pool        string
	SnapshotSeq uint64
	Audit       memsrc.WireApplicabilityAudit
}

// wireAuditBoard is an immutable per-snapshot map of pool audits stored behind
// app.wireAudit (atomic.Pointer) so concurrent pools never overwrite each other,
// stale older snapshots or pre-invalidation in-flight reads never overwrite
// newer boards, and readers always receive deep-copied immutable values.
// Known display-only limitation: across local midnight, in-flight reads sharing
// the same (epoch, snapSeq, poolKey) with pre- vs post-midnight asOfDay can
// briefly alternate status counts until pre-midnight requests finish.
type wireAuditBoard struct {
	epoch   uint64
	snapSeq uint64
	pools   map[string]wirePoolAuditRecord
}

func wireApplicabilityPoolKey(p memsrc.Params) string {
	surface := "standard"
	if p.SelfCardSurface != nil && len(p.SelfCardSurface.Entries) > 0 {
		surface = "w2"
	}
	profile := memsrc.NormalizeStandingProfile(p.StandingProfile)
	room := memsrc.ClampResidentBytesForProfile(p.ResidentBytes, profile)
	return fmt.Sprintf("%s/%s/%dB", surface, profile, room)
}

func (a *app) clearWireApplicabilityAudit() {
	if a == nil {
		return
	}
	ep := a.wireAuditEpoch.Add(1)
	var liveSeq uint64
	if a.c != nil && a.c.Live != nil {
		if snap := a.c.Live.Snapshot(); snap != nil {
			liveSeq = snap.Seq
		}
	}
	for {
		cur := a.wireAudit.Load()
		if cur != nil && ep < cur.epoch {
			return
		}
		seq := liveSeq
		if cur != nil && cur.snapSeq > seq {
			seq = cur.snapSeq
		}
		next := &wireAuditBoard{
			epoch:   ep,
			snapSeq: seq,
			pools:   nil,
		}
		if a.wireAudit.CompareAndSwap(cur, next) {
			return
		}
	}
}

// recordWireApplicabilityAudit publishes audit for (epoch, snapSeq, poolKey) via
// a lock-free CAS loop. Older epochs (pre-invalidation/config-toggle reads) and
// older snapshots (snapSeq < current, checked unconditionally across epochs
// because Snapshot.Seq is globally monotonic) are strictly rejected so stale
// writes can never overwrite newer snapshot counts or resurrect cleared boards,
// while distinct pools on the same snapshot coexist side-by-side.
func (a *app) recordWireApplicabilityAudit(epoch, snapSeq uint64, poolKey string, audit *memsrc.WireApplicabilityAudit) {
	if a == nil || audit == nil {
		return
	}
	if epoch < a.wireAuditEpoch.Load() {
		return
	}
	cp := audit.Clone()
	for {
		cur := a.wireAudit.Load()
		if cur != nil {
			if epoch < cur.epoch || snapSeq < cur.snapSeq {
				return
			}
		}
		var nextPools map[string]wirePoolAuditRecord
		if cur != nil && cur.epoch == epoch && cur.snapSeq == snapSeq && len(cur.pools) > 0 {
			nextPools = make(map[string]wirePoolAuditRecord, len(cur.pools)+1)
			for k, v := range cur.pools {
				nextPools[k] = v
			}
		} else {
			nextPools = make(map[string]wirePoolAuditRecord, 1)
		}
		nextPools[poolKey] = wirePoolAuditRecord{
			Pool:        poolKey,
			SnapshotSeq: snapSeq,
			Audit:       cp,
		}
		next := &wireAuditBoard{
			epoch:   epoch,
			snapSeq: snapSeq,
			pools:   nextPools,
		}
		if a.wireAudit.CompareAndSwap(cur, next) {
			return
		}
	}
}

// latestWireApplicabilityPoolAudits returns the latest snapshot sequence and a
// deterministic, deep-copied slice of all recorded per-pool audits.
func (a *app) latestWireApplicabilityPoolAudits() (uint64, []wirePoolAuditRecord) {
	if a == nil {
		return 0, nil
	}
	b := a.wireAudit.Load()
	if b == nil || len(b.pools) == 0 {
		return 0, nil
	}
	keys := make([]string, 0, len(b.pools))
	for k := range b.pools {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]wirePoolAuditRecord, 0, len(keys))
	for _, k := range keys {
		rec := b.pools[k]
		rec.Audit = rec.Audit.Clone()
		out = append(out, rec)
	}
	return b.snapSeq, out
}

// latestWireApplicabilityAudit returns a deep copy of the latest snapshot's
// first recorded pool audit, or nil when wire applicability is off or no
// snapshot has been evaluated yet.
func (a *app) latestWireApplicabilityAudit() *memsrc.WireApplicabilityAudit {
	_, pools := a.latestWireApplicabilityPoolAudits()
	if len(pools) == 0 {
		return nil
	}
	cp := pools[0].Audit.Clone()
	return &cp
}

// wireApplicabilityEnabled resolves the wire_applicability switch through the
// synchronized config accessor, returning false when nil or unset.
func (a *app) wireApplicabilityEnabled() bool {
	if a == nil || a.c == nil {
		return false
	}
	return a.cfg().WireApplicabilityOn()
}

// wireApplicabilityFlags snapshots the extension switch and the Hub handshake
// capabilities in a single read so one request never observes a torn
// (active=false, reincluded=true) pair during concurrent config hot-reload.
func (a *app) wireApplicabilityFlags() (active, reincluded bool) {
	if a == nil || a.c == nil {
		return false, false
	}
	if !a.cfg().WireApplicabilityOn() {
		return false, false
	}
	caps := a.hubCapabilities()
	if !memsrc.HubSupportsWireApplicability(caps) {
		return false, false
	}
	return true, memsrc.HubSupportsWireReincluded(caps)
}

// wireApplicabilityActive reports whether memory.entries should attach folded
// where/who/when blocks.
func (a *app) wireApplicabilityActive() bool {
	active, _ := a.wireApplicabilityFlags()
	return active
}

// wireHubReincluded reports whether where.reincluded may be emitted for the
// current Hub.
func (a *app) wireHubReincluded() bool {
	_, reincluded := a.wireApplicabilityFlags()
	return reincluded
}

// wireApplicabilityStatusLine formats the latest snapshot-scoped per-pool wire
// applicability counts and omitted entry IDs (never entry text) for
// enkeep_rerun_status. Returns "" when wire_applicability is off so default
// status output stays unchanged.
func (a *app) wireApplicabilityStatusLine() string {
	if a == nil || a.c == nil || !a.cfg().WireApplicabilityOn() {
		return ""
	}
	caps := a.hubCapabilities()
	if !memsrc.HubSupportsWireApplicability(caps) {
		return "Wire applicability: enabled, inactive (hub lacks memory_applicability capability)."
	}
	reincluded := memsrc.HubSupportsWireReincluded(caps)
	snapSeq, pools := a.latestWireApplicabilityPoolAudits()
	if len(pools) == 0 {
		return fmt.Sprintf("Wire applicability: active (reincluded=%t), no snapshot evaluated yet.", reincluded)
	}
	segs := make([]string, 0, len(pools))
	for _, rec := range pools {
		au := rec.Audit
		segs = append(segs, fmt.Sprintf("%s: %s", rec.Pool, au.FormatStatusSummary()))
	}
	return fmt.Sprintf("Wire applicability: active (reincluded=%t), snapshot=%d [%s].",
		reincluded, snapSeq, strings.Join(segs, "; "))
}

// selfCardSlotEntryEligible mirrors curate.settleV2EntryEligible for the read-only
// self-card projection: deleted entries, v2-retired transition seeds, entries whose last verdict
// is wrong and non-live rows are excluded so counter-examples cannot reach the
// self card.
func selfCardSlotEntryEligible(e *entry.Entry) bool {
	if e == nil || e.Deleted {
		return false
	}
	for _, f := range e.Flags {
		if f == selfCardFlagSettleV2TransitionSeedRetired {
			return false
		}
	}
	if n := len(e.Verdicts); n > 0 && e.Verdicts[n-1].Mark == curate.ActWrong {
		return false
	}
	return e.Live()
}

// isSelfCardCoreSlot reports whether a canonical slot key is one of the locked 15
// user "self" core rows. Namespaced keys such as "person:x|career.level" stay
// isolated generic slots even when the bare attribute matches.
func isSelfCardCoreSlot(slot string) bool {
	canon := settle.CanonicalSlotKey(slot)
	ns, bare := "", canon
	if i := strings.Index(canon, "|"); i >= 0 {
		ns, bare = canon[:i], canon[i+1:]
	}
	if ns != "" && ns != "self" {
		return false
	}
	_, ok := settle.CoreSlot(bare)
	return ok
}

// selfCardCoreCorrectionSeq counts append-only freeze-breaking correction-log events
// touching the user's self core slots: explicit correct (C1), tombstone and
// untombstone governance events. Ordinary typed chat fluctuations never append
// to corrections.jsonl, so they do not advance this sequence; the companion
// memsrc.CoreCorrectionSignature narrows the content break to C0/C1 currents.
func selfCardCoreCorrectionSeq(dir string) int {
	evs, _, err := store.LoadCorrections(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, ev := range evs {
		switch ev.Type {
		case settle.CorrectionCorrect, settle.CorrectionTombstone, settle.CorrectionUntombstone:
		default:
			continue
		}
		if isSelfCardCoreSlot(ev.Slot) {
			n++
		}
	}
	return n
}

// sortedSurfaceEntryIDs returns the state's entry IDs in sorted order for
// deterministic projection.
func sortedSurfaceEntryIDs(st *store.State) []string {
	if st == nil {
		return nil
	}
	ids := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// surfaceYearPrefix returns the four-digit year prefix of a YYYY/YYYY-MM/YYYY-MM-DD
// date string, or "" when absent/malformed.
func surfaceYearPrefix(d string) string {
	d = strings.TrimSpace(d)
	if len(d) < 4 {
		return ""
	}
	for _, ch := range d[:4] {
		if ch < '0' || ch > '9' {
			return ""
		}
	}
	return d[:4]
}

// selfCardSlotInputsFromStateWithSharedClaims runs the pure settler once per locked
// core slot over the eligible slot-resolved entries, reusing
// curate.ResolveEntrySlot (the same single resolver as the daily bridge and the
// correction writer) and curate.EntryToSettleRecord*. Under claims_read=on,
// entries failing exitline.CheckSynthesisSources (expired, NoSend, user-grade
// partial exclusions, or pure-seed limited place scope) are omitted from the
// synthesized self-card regardless of wire applicability, and recorded in audit.
func selfCardSlotInputsFromStateWithSharedClaims(st *store.State, dir, day string, claimsIn sharedClaimsInput, audit *exitline.SynthesisFilterAudit) []memsrc.SelfCardSlotInput {
	corrections, _, _ := store.LoadCorrections(dir)
	useClaims := claimsIn.Mode == curate.ClaimsReadOn && claimsIn.Source != nil && claimsIn.Source.Active()
	type group struct {
		recs []settle.Record
	}
	groups := map[string]*group{}
	for _, id := range sortedSurfaceEntryIDs(st) {
		e := st.Entries[id]
		if !selfCardSlotEntryEligible(e) {
			continue
		}
		// rule/trait keep the legacy promotion channel and never project to the
		// self card; the self-card core table is identity/fact slots only.
		if e.Kind == entry.KindRule || e.Kind == entry.KindTrait {
			continue
		}
		res, ok := curate.ResolveEntrySlot(e)
		if !ok || !res.Core {
			continue
		}
		e = st.HydrateEntryView(e)
		if useClaims {
			if okSynth, _ := exitline.CheckSynthesisSources(claimsIn.Source, claimsIn.Base, day, exitline.SynthesisSourceSpec{
				ItemID:    e.ID,
				SourceIDs: []string{e.ID},
			}, audit); !okSynth {
				continue
			}
		}
		g := groups[res.Slot]
		if g == nil {
			g = &group{}
			groups[res.Slot] = g
		}
		var rec settle.Record
		if useClaims {
			rec, _ = curate.EntryToSettleRecordWithClaimsSource(e, res, day, curate.ClaimsReadOn, claimsIn.Source)
		} else {
			rec = curate.EntryToSettleRecordInState(st, e, res)
		}
		g.recs = append(g.recs, rec)
	}
	inputs := make([]memsrc.SelfCardSlotInput, 0, len(settle.CoreSlots))
	for _, spec := range settle.CoreSlots {
		key := "self|" + spec.Slot
		in := memsrc.SelfCardSlotInput{Spec: spec}
		var recs []settle.Record
		if g := groups[key]; g != nil {
			recs = g.recs
		}
		in.Decision = settle.Settle(settle.Input{
			Slot:        key,
			Spec:        spec,
			Records:     recs,
			Corrections: corrections,
			AsOf:        day,
		})
		inputs = append(inputs, in)
	}
	return inputs
}

// atlasRuleClusters groups active ledger rules into at most 10 cluster directory
// rows (cluster name + count; never rule body). Global rules group by
// guardrail/permission polarity; project/runtime-scoped rules group by scope.
func atlasRuleClusters(led *ledger.State, lang string) []memsrc.AtlasRuleCluster {
	type acc struct {
		name  string
		count int
	}
	groups := map[string]*acc{}
	var order []string
	add := func(key, name string) {
		g := groups[key]
		if g == nil {
			g = &acc{name: name}
			groups[key] = g
			order = append(order, key)
		}
		g.count++
	}
	zh := memsrc.IsZhLang(lang)
	if led != nil {
		ids := make([]string, 0, len(led.Rules))
		for id := range led.Rules {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			r := led.Rules[id]
			if r == nil || r.MergedInto != "" {
				continue
			}
			if r.Status != ledger.StatusActive && r.Status != ledger.StatusHard {
				continue
			}
			scope := strings.TrimSpace(r.Scope)
			if strings.HasPrefix(scope, "project:") {
				label := strings.TrimPrefix(scope, "project:")
				if zh {
					add("scope:"+scope, "项目规矩簇："+label)
				} else {
					add("scope:"+scope, "project rules: "+label)
				}
				continue
			}
			if strings.HasPrefix(scope, "runtime:") {
				label := strings.TrimPrefix(scope, "runtime:")
				if zh {
					add("scope:"+scope, "运行规矩簇："+label)
				} else {
					add("scope:"+scope, "runtime rules: "+label)
				}
				continue
			}
			if r.Kind == ledger.KindGuardrail || r.GuardrailExempt {
				if zh {
					add("guardrail", "防误读边界簇")
				} else {
					add("guardrail", "anti-misread guardrails")
				}
				continue
			}
			switch strings.TrimSpace(r.Polarity) {
			case ledger.PolarityAct:
				if zh {
					add("pol:act", "行动规矩簇")
				} else {
					add("pol:act", "action rules")
				}
			case ledger.PolarityCheck:
				if zh {
					add("pol:check", "核查规矩簇")
				} else {
					add("pol:check", "verification rules")
				}
			case ledger.PolarityCommunicate:
				if zh {
					add("pol:communicate", "沟通规矩簇")
				} else {
					add("pol:communicate", "communication rules")
				}
			case ledger.PolarityRoute:
				if zh {
					add("pol:route", "分派规矩簇")
				} else {
					add("pol:route", "routing rules")
				}
			default:
				if zh {
					add("general", "通用规矩簇")
				} else {
					add("general", "general rules")
				}
			}
		}
	}
	out := make([]memsrc.AtlasRuleCluster, 0, len(order))
	for _, key := range order {
		g := groups[key]
		out = append(out, memsrc.AtlasRuleCluster{Name: g.name, Count: g.count})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > memsrc.AtlasMaxRuleClusters {
		out = out[:memsrc.AtlasMaxRuleClusters]
	}
	return out
}

// buildSelfCardAtlasInput projects the value-free atlas source data from state,
// overview and ledger. Every dynamic field is counts, stable IDs/handles or
// controlled category placeholders; the memsrc builder applies the value-leak
// substring defense against the settled core values.
func buildSelfCardAtlasInput(st *store.State, ov *overview.State, led *ledger.State, lang string) memsrc.AtlasInput {
	in := memsrc.AtlasInput{Lang: lang}
	if st == nil {
		in.RuleClusters = atlasRuleClusters(led, lang)
		return in
	}

	// 1. Timeline skeleton per year.
	type yearRow struct {
		raw     int
		rec     int
		handles []string
		cats    map[string]bool
	}
	years := map[string]*yearRow{}
	var yearOrder []string
	getYear := func(y string) *yearRow {
		g := years[y]
		if g == nil {
			g = &yearRow{cats: map[string]bool{}}
			years[y] = g
			yearOrder = append(yearOrder, y)
		}
		return g
	}
	for _, id := range sortedSurfaceEntryIDs(st) {
		e := st.Entries[id]
		if e == nil || e.Deleted {
			continue
		}
		touched := map[string]bool{}
		for _, d := range []string{e.First, e.Last} {
			if y := surfaceYearPrefix(d); y != "" {
				touched[y] = true
			}
		}
		st.EntryEvidenceYearCounts(e, func(y string, n int) {
			touched[y] = true
			getYear(y).raw += n
		})
		for y := range touched {
			g := getYear(y)
			g.rec++
			if len(g.handles) < 3 {
				g.handles = append(g.handles, id)
			}
			if e.IsSensitive() {
				for _, name := range e.Cats() {
					if name = strings.TrimSpace(name); name != "" {
						g.cats[name] = true
					}
				}
			}
		}
	}
	sort.Strings(yearOrder)
	for _, y := range yearOrder {
		g := years[y]
		cats := make([]string, 0, len(g.cats))
		for c := range g.cats {
			cats = append(cats, c)
		}
		sort.Strings(cats)
		in.Timeline = append(in.Timeline, memsrc.AtlasTimelineRow{
			Year: y, RawCount: g.raw, RecordCount: g.rec, Handles: g.handles, SensitiveCategories: cats,
		})
	}

	// 2. Head entities and aliases: ranked Focus Roster contacts first, then
	// active person/org graph nodes not already named.
	seenEntity := map[string]bool{}
	for _, ct := range people.Ranked(st.Contacts) {
		if ct == nil || entry.IsGenericPersonName(ct.Name) {
			continue
		}
		name := strings.TrimSpace(ct.Name)
		if name == "" || seenEntity[strings.ToLower(name)] {
			continue
		}
		seenEntity[strings.ToLower(name)] = true
		aliases := make([]string, 0, len(ct.Aliases))
		for _, a := range ct.Aliases {
			if a = strings.TrimSpace(a); a != "" {
				aliases = append(aliases, a)
			}
		}
		in.Entities = append(in.Entities, memsrc.AtlasEntityDir{Name: name, Aliases: aliases, Kind: "contact"})
		if len(in.Entities) >= memsrc.AtlasMaxEntities {
			break
		}
	}
	if st.Graph != nil {
		nodeIDs := make([]string, 0, len(st.Graph.Nodes))
		for id := range st.Graph.Nodes {
			nodeIDs = append(nodeIDs, id)
		}
		sort.Strings(nodeIDs)
		for _, nid := range nodeIDs {
			n := st.Graph.Nodes[nid]
			if n == nil || n.MergedInto != "" || n.Status == "not_entity" {
				continue
			}
			if n.Type != "person" && n.Type != "org" && n.Type != "organization" {
				continue
			}
			name := strings.TrimSpace(n.Name)
			if name == "" || seenEntity[strings.ToLower(name)] {
				continue
			}
			seenEntity[strings.ToLower(name)] = true
			aliases := make([]string, 0, len(n.Aliases))
			for _, a := range n.Aliases {
				if an := strings.TrimSpace(a.Name); an != "" {
					aliases = append(aliases, an)
				}
			}
			kind := n.Type
			if kind == "organization" {
				kind = "org"
			}
			in.Entities = append(in.Entities, memsrc.AtlasEntityDir{Name: name, Aliases: aliases, Kind: kind})
			if len(in.Entities) >= memsrc.AtlasMaxEntities {
				break
			}
		}
	} else if gh := st.GraphHotIndex(); gh != nil && len(gh.EntityDir) > 0 {
		for _, n := range gh.EntityDir {
			if len(in.Entities) >= memsrc.AtlasMaxEntities {
				break
			}
			if n.Name == "" || seenEntity[strings.ToLower(n.Name)] {
				continue
			}
			seenEntity[strings.ToLower(n.Name)] = true
			in.Entities = append(in.Entities, memsrc.AtlasEntityDir{
				Name:    n.Name,
				Aliases: slices.Clone(n.Aliases),
				Kind:    n.Kind,
			})
		}
	}

	// 3. Projects and status counts from the KB project directory; task node
	// statuses are counted when a node carries an explicit project attribute.
	if st.Exits != nil {
		for _, p := range st.Exits.Projects {
			name := strings.TrimSpace(p.Name)
			if name == "" {
				continue
			}
			row := memsrc.AtlasProjectRow{Name: name}
			if st.Graph != nil {
				for _, n := range st.Graph.Nodes {
					if n == nil || n.Type != "task" || n.MergedInto != "" {
						continue
					}
					// Only tasks explicitly attributed to THIS project count.
					// A task without a project attribute is unattributed and must
					// not be counted into every project; tasks
					// attributed to another project are skipped too.
					proj := strings.TrimSpace(n.Attrs["project"])
					if proj == "" || !strings.EqualFold(proj, name) {
						continue
					}
					switch strings.ToLower(strings.TrimSpace(n.Attrs["status"])) {
					case "done", "archived", "dropped":
						row.Archived++
					default:
						if n.Status == "archived" {
							row.Archived++
						} else {
							row.Active++
						}
					}
				}
			} else if gh := st.GraphHotIndex(); gh != nil && len(gh.ProjectTaskCounts) > 0 {
				if c, ok := gh.ProjectTaskCounts[strings.ToLower(name)]; ok {
					row.Active = c.Active
					row.Archived = c.Archived
				}
			}
			in.Projects = append(in.Projects, row)
			if len(in.Projects) >= memsrc.AtlasMaxProjects {
				break
			}
		}
	}

	// 4. Rule-cluster directory.
	in.RuleClusters = atlasRuleClusters(led, lang)
	return in
}

// selfCardFreezeCacheEntry is the process-local dedup of one frozen self-card/atlas surface for a
// freeze key (natural day + core correction sequence + memory-cache generation).
type selfCardFreezeCacheEntry struct {
	key     string
	surface *memsrc.SelfCardSurface
}

// memCacheGeneration returns the monotonic memory-cache generation under its
// RLock. It is a cheap state-revision signal: invalidateMemoryCaches bumps it
// and clears the self-card/atlas freeze cache.
func (a *app) memCacheGeneration() uint64 {
	if a == nil {
		return 0
	}
	a.memCacheMu.RLock()
	defer a.memCacheMu.RUnlock()
	return a.memCache.gen
}

// frozenSelfCardSurface compiles the self-card/atlas surface for the current state and applies the
// once-per-day freeze gate. Concurrent memory.entries pages serialize on
// selfCardFreezeMu and reuse the process-local cache for the same freeze key, so a
// 38-page hub read compiles once instead of 38 times and cannot race the freeze
// sidecars. Only the first call per key compiles and persists; a new day, a
// new core C0/C1 correction event, or a cache invalidation is a cache miss.
func (a *app) frozenSelfCardSurface(st *store.State, day string, extras []memsrc.Extra) (*memsrc.SelfCardSurface, error) {
	memGen := a.memCacheGeneration()
	snaps := a.captureCarrierSnapshots()
	unified := a.standingProfile() == memsrc.StandingProfileApplicability
	claimsIn := a.claimsInputForStateWithSnapshots(st, memGen, snaps, unified)
	wireActive, _ := a.wireApplicabilityFlags()
	defer attachScopedClaimsCachesForMode(st, &claimsIn, unified || wireActive)()
	return a.frozenSelfCardSurfaceWithSnapshots(st, day, extras, memGen, claimsIn, wireActive, snaps)
}

func (a *app) frozenSelfCardSurfaceWithSnapshots(st *store.State, day string, extras []memsrc.Extra, memGen uint64, claimsIn sharedClaimsInput, wireActive bool, snaps carrierSnapshots) (*memsrc.SelfCardSurface, error) {
	dir := strings.TrimSpace(a.c.St.Dir)
	corrSeq := selfCardCoreCorrectionSeq(dir)
	crMode := claimsIn.Mode
	var corrSize, corrMod int64
	corrVer := ""
	wireTag := ""
	if crMode == curate.ClaimsReadOn {
		corrSize = claimsIn.CorrectionsSize
		corrMod = claimsIn.CorrectionsModNano
		corrVer = claimsIn.CorrectionsVersion
		if wireActive {
			_, reincluded := a.wireApplicabilityFlags()
			_, wfKey := a.wireFoldOptionsForState(st, day, false, reincluded, claimsIn)
			wireTag = "|w1|" + wfKey
		}
	}
	cacheKey := fmt.Sprintf("%p", st) + "|" + day + "|" + strconv.Itoa(corrSeq) + "|" + strconv.FormatUint(memGen, 10) + "|" + crMode + "|" + strconv.FormatInt(corrSize, 10) + "|" + strconv.FormatInt(corrMod, 10) + "|" + corrVer + wireTag

	a.selfCardFreezeMu.Lock()
	defer a.selfCardFreezeMu.Unlock()
	if a.selfCardFreezeCache != nil && a.selfCardFreezeCache.key == cacheKey && a.selfCardFreezeCache.surface != nil {
		return a.selfCardFreezeCache.surface, nil
	}

	served, err := a.compileAndFreezeSelfCardSurfaceWithSnapshots(st, day, extras, dir, corrSeq, claimsIn, wireActive, snaps)
	if err != nil {
		return nil, err
	}
	// Cache only if no invalidation (e.g. concurrent UpdateConfig) bumped gen
	// while this request was compiling, preventing stale surface cache poisoning.
	if a.memCacheGeneration() == memGen {
		a.selfCardFreezeCache = &selfCardFreezeCacheEntry{key: cacheKey, surface: served}
	}
	return served, nil
}

// compileAndFreezeSelfCardSurfaceWithSnapshots runs the full deterministic projection
// using the request's single pre-captured claimsIn and carrier snapshots and
// applies the durable freeze ledger/sidecar decision. The caller holds selfCardFreezeMu.
func (a *app) compileAndFreezeSelfCardSurfaceWithSnapshots(st *store.State, day string, extras []memsrc.Extra, dir string, corrSeq int, claimsIn sharedClaimsInput, wireActive bool, snaps carrierSnapshots) (*memsrc.SelfCardSurface, error) {
	lang := a.prefLang()
	slotInputs := selfCardSlotInputsFromStateWithSharedClaims(st, dir, day, claimsIn, nil)
	atlasIn := buildSelfCardAtlasInput(st, snaps.ov, snaps.led, lang)
	compileOpts := newResidentCompileOptions(day, memsrc.StandingProfileCore15, claimsIn)
	compileOpts.WireApplicabilityActive = wireActive
	if wireActive {
		_, reincluded := a.wireApplicabilityFlags()
		compileOpts.WireFoldOptions, _ = a.wireFoldOptionsForState(st, day, compileOpts.UnifiedLine, reincluded, claimsIn)
	}
	coreCands, _ := memsrc.CompileResidentWithOptions(st, extras, memsrc.Core15TotalBudgetBytes, compileOpts)
	surf := memsrc.CompileSelfCardSurface(memsrc.SurfaceCompileInput{
		AsOfDay:        day,
		Lang:           lang,
		SlotInputs:     slotInputs,
		Atlas:          atlasIn,
		CoreCandidates: coreCands,
	})
	// The same-day freeze break tracks C0/C1-grade core changes plus effective
	// claims_read mode and (when on) the applicability correction log version.
	// Under off and shadow, claims freeze fields normalize to empty so the
	// freeze key stays identical to main (no spurious re-freeze on upgrade).
	coreSig := memsrc.CoreCorrectionSignature(slotInputs)

	ledger, err := memsrc.LoadFreezeLedger(dir)
	if err != nil {
		log.Printf("enkeep-memory: load resident-freeze ledger: %v", err)
		ledger = &memsrc.FreezeLedger{}
	}
	freezeCorrVer := claimsIn.CorrectionsVersion
	if claimsIn.Mode == curate.ClaimsReadOn && wireActive {
		freezeCorrVer += "|w1"
	}
	dec := ledger.EvaluateWithClaims(day, coreSig, corrSeq, claimsIn.Mode, freezeCorrVer)
	if !dec.Publish {
		if frozen, ferr := memsrc.LoadFrozenSurface(dir); ferr == nil && frozen != nil && frozen.Day == day && len(frozen.Entries) > 0 {
			surf.Entries = frozen.Entries
			return surf, nil
		}
		// The ledger says frozen but the surface sidecar is missing/unusable:
		// republish rather than serve an empty block.
		dec = memsrc.FreezeDecision{Publish: true, Reason: memsrc.FreezeReasonInitial}
	}

	nowRFC := time.Now().UTC().Format(time.RFC3339)
	ledger.CommitWithClaims(day, coreSig, surf.SurfaceHash, nowRFC, corrSeq, dec.Reason, claimsIn.Mode, freezeCorrVer)
	if err := memsrc.SaveFreezeLedger(dir, ledger); err != nil {
		log.Printf("enkeep-memory: save resident-freeze ledger: %v", err)
	}
	if err := memsrc.SaveFrozenSurface(dir, &memsrc.FrozenSurface{Day: day, Entries: surf.Entries}); err != nil {
		log.Printf("enkeep-memory: save frozen surface: %v", err)
	}
	return surf, nil
}
