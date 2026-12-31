package memsrc

import (
	"log"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Standing slot labels recorded in entry.ExitTraceItem.Slot.
const (
	SlotBand0Hot       = "band0_hot"
	SlotBand1Guardrail = "band1_guardrail"
	SlotBand1Profile   = "band1_profile"
	SlotBand2Hard      = "band2_hard"
	SlotBand2Contract  = "band2_contract"
	SlotBand3Principle = "band3_principle"
)

// Trace item kind labels recorded in entry.ExitTraceItem.Kind.
const (
	TraceKindEntry          = "entry"
	TraceKindLedgerRule     = "ledger_rule"
	TraceKindGuardrail      = "guardrail"
	TraceKindPortraitClaim  = "portrait_claim"
	TraceKindPersonPortrait = "person_portrait"
)

// Sub-budgets for Band 1B portrait standing slices.
const (
	portraitIdentityMaxItems = 4
	portraitIdentityMaxBytes = 400
	portraitCommMaxItems     = 3
	portraitCommMaxBytes     = 350
)

// CompileOptions configures optional v0.6 standing compilation gates and allocator selection
// (Hub rulebook.Cache snapshot dedup, shared lineage tombstones, AllocMode v05|v06, and decay clock).
type CompileOptions = ResidentOptions

// CompileResident compiles the standing set for st and extras within room bytes and returns both the selected
// standing Candidates and the complete deterministic ExitTrace for every important rule, guardrail, portrait claim,
// person portrait, L1 pattern, and important L0 entry.
func CompileResident(st *store.State, extras []Extra, room int) ([]Candidate, []entry.ExitTraceItem) {
	return compileStandingWithOptions(st, extras, ClampResidentBytes(room), true, CompileOptions{})
}

// CompileResidentWithOptions is CompileResident with explicit CompileOptions (merged with any carrier Extras).
func CompileResidentWithOptions(st *store.State, extras []Extra, room int, opts CompileOptions) ([]Candidate, []entry.ExitTraceItem) {
	return compileStandingWithOptions(st, extras, ClampResidentBytesForProfile(room, effectiveStandingProfile(opts)), true, opts)
}

// TraceExits returns the deterministic ExitTrace for all important memory items compiled for st and extras within room.
func TraceExits(st *store.State, extras []Extra, room int) []entry.ExitTraceItem {
	_, traces := compileStandingWithOptions(st, extras, ClampResidentBytes(room), true, CompileOptions{})
	return traces
}

// TopExcludedTraces selects up to limit (default 20) non-standing ExitTraceItems ordered by audit priority
// (guardrails > ledger rules > portrait claims > person portraits > entries; explicitly excluded/recall-only before
// covered_by_standing; then ID) for status commands, review bundles, and memory health UI.
func TopExcludedTraces(traces []entry.ExitTraceItem, limit int) []entry.ExitTraceItem {
	if limit <= 0 {
		limit = 20
	}
	var out []entry.ExitTraceItem
	for _, tr := range traces {
		if tr.Disposition == entry.ExitDispStanding {
			continue
		}
		out = append(out, tr)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ki, kj := traceKindPriority(out[i].Kind), traceKindPriority(out[j].Kind)
		if ki != kj {
			return ki > kj
		}
		di, dj := traceDispPriority(out[i].Disposition), traceDispPriority(out[j].Disposition)
		if di != dj {
			return di > dj
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func traceKindPriority(k string) int {
	switch k {
	case TraceKindGuardrail:
		return 5
	case TraceKindLedgerRule:
		return 4
	case TraceKindPortraitClaim:
		return 3
	case TraceKindPersonPortrait:
		return 2
	default:
		return 1
	}
}

func traceDispPriority(d string) int {
	switch d {
	case entry.ExitDispExcluded:
		return 4
	case entry.ExitDispUIOnly:
		return 3
	case entry.ExitDispRecallOnly:
		return 2
	case entry.ExitDispCoveredByStanding:
		return 1
	default:
		return 0
	}
}

func tracePreview(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if utf8.RuneCountInString(s) <= 80 {
		return s
	}
	r := []rune(s)
	return string(r[:80])
}

type v05Views struct {
	ledger      []entry.ResidentLedgerItem
	portrait    []*entry.PortraitExportView
	people      []entry.PersonPortraitExport
	stances     []entry.StanceExportView
	hubRulebook []RulebookRule
	tombstones  []entry.LineageTombstone
	allocMode   string
}

func collectV05Views(extras []Extra) v05Views {
	var v v05Views
	for i := range extras {
		x := &extras[i]
		if len(x.LedgerItems) > 0 {
			v.ledger = append(v.ledger, x.LedgerItems...)
		}
		if x.Portrait != nil {
			v.portrait = append(v.portrait, x.Portrait)
		}
		if len(x.PersonPortraits) > 0 {
			v.people = append(v.people, x.PersonPortraits...)
		}
		if len(x.Stances) > 0 {
			v.stances = append(v.stances, x.Stances...)
		}
		if strings.TrimSpace(x.Entry.ID) == "" {
			switch x.L1Kind {
			case extraKindRulebookDedup:
				extID := ""
				if len(x.CoveredIDs) > 0 {
					extID = strings.TrimSpace(x.CoveredIDs[0])
				}
				v.hubRulebook = append(v.hubRulebook, RulebookRule{
					ID:          strings.TrimSpace(x.Last),
					Rulebook:    strings.TrimSpace(x.Suffix),
					Key:         strings.TrimSpace(x.Group),
					Group:       strings.TrimSpace(x.Dimension),
					Text:        strings.TrimSpace(x.Entry.Text),
					CompactText: strings.TrimSpace(x.Body),
					ExtID:       extID,
					Tags:        slices.Clone(x.Entry.Subjects),
				})
			case extraKindStandingAlloc:
				v.allocMode = NormalizeStandingAllocMode(x.Group)
			case extraKindTombstone:
				ts := entry.LineageTombstone{
					LedgerRef:       strings.TrimSpace(x.Group),
					EvidenceIDs:     normalizeBaseLineageIDs(x.CoveredIDs),
					TextFingerprint: strings.TrimSpace(x.Body),
					MarkedBy:        strings.TrimSpace(x.Dimension),
					MarkedAt:        strings.TrimSpace(x.Last),
					Reason:          strings.TrimSpace(x.Suffix),
				}.Canonical()
				if !ts.Empty() {
					v.tombstones = append(v.tombstones, ts)
				}
			}
		}
	}
	return v
}

// normalizeLineageIDsForClaims strips "@ref@day" sighting suffixes and
// deduplicates raw IDs without flattening LIVE hot containers (so claims_read=on
// expands them through MemberSummary.ColdClaims with zero cold I/O). For any
// dead (!Live()) hot container directly named in raw, it retains 1-hop member
// expansion so live children under a dead container stay reachable just like
// expandLineageIDs.
func normalizeLineageIDsForClaims(st *store.State, raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	add := func(id string) {
		if b := baseLineageID(id); b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	for _, r := range raw {
		b := baseLineageID(r)
		if b == "" {
			continue
		}
		add(b)
		if st != nil {
			if e := st.Entries[b]; e != nil && !e.Live() {
				if ref := strings.TrimSpace(e.LedgerRef); ref != "" {
					add(ref)
				}
				for _, mid := range e.Members {
					add(mid)
				}
			}
		}
	}
	return out
}

// expandLineageIDs normalizes raw IDs (stripping "@ref@day" sighting suffixes) and performs 1-hop
// abstract->members expansion against st.Entries so lineage coverage penetrates consolidated L0 entries.
func expandLineageIDs(st *store.State, raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	add := func(id string) {
		if b := baseLineageID(id); b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	for _, r := range raw {
		b := baseLineageID(r)
		if b == "" {
			continue
		}
		add(b)
		if st != nil {
			if e := st.Entries[b]; e != nil {
				if ref := strings.TrimSpace(e.LedgerRef); ref != "" {
					add(ref)
				}
				for _, mid := range e.Members {
					add(mid)
				}
			}
		}
	}
	return out
}

func extractLedgerRefFromIDs(ids []string) string {
	for _, raw := range ids {
		b := baseLineageID(raw)
		if strings.HasPrefix(b, "lg-") || strings.HasPrefix(b, "lr-") {
			return b
		}
	}
	return ""
}

func sanitizeIDToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == ':' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	s := strings.TrimLeft(b.String(), "._:-")
	if len(s) > 100 {
		s = s[:100]
	}
	return s
}

func ledgerItemID(st *store.State, r entry.ResidentLedgerItem) string {
	id := strings.TrimSpace(r.ID)
	if idRe.MatchString(id) && !strings.HasPrefix(id, "profile:") && (st == nil || st.Entries[id] == nil) {
		return id
	}
	tok := sanitizeIDToken(id)
	if tok == "" {
		return ""
	}
	cand := "ledger:" + tok
	if idRe.MatchString(cand) {
		return cand
	}
	return ""
}

func portraitClaimID(st *store.State, c entry.PortraitExportClaim) string {
	id := strings.TrimSpace(c.ID)
	if idRe.MatchString(id) && !strings.HasPrefix(id, "profile:") && (st == nil || st.Entries[id] == nil) {
		return id
	}
	tok := sanitizeIDToken(id)
	if tok == "" {
		return ""
	}
	cand := "portrait:claim:" + tok
	if idRe.MatchString(cand) {
		return cand
	}
	return ""
}

func personExportRawID(p entry.PersonPortraitExport) string {
	raw := strings.TrimSpace(p.Person)
	raw = strings.TrimPrefix(raw, "person:")
	raw = strings.TrimPrefix(raw, "people:")
	return sanitizeIDToken(raw)
}

func isLedgerOpsRunbook(r entry.ResidentLedgerItem) bool {
	if r.IsConfirmedHard() && strings.EqualFold(strings.TrimSpace(r.Kind), entry.LedgerKindRule) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Kind), "ops_runbook") {
		return true
	}
	mc := strings.ToLower(strings.TrimSpace(r.MemoryClassV06))
	if mc == string(entry.ClassEnvProcedure) || mc == string(entry.ClassOpsRunbook) {
		return true
	}
	scope := strings.ToLower(strings.TrimSpace(r.Scope))
	if strings.HasPrefix(scope, "runtime:") {
		return true
	}
	if r.GuardrailExempt {
		return false
	}
	text := r.EffectiveText()
	if text == "" {
		return false
	}
	return entry.ClassifyOpsRunbook(&entry.Entry{Facet: entry.Interaction, Text: text})
}

func ledgerEffectiveCategories(r entry.ResidentLedgerItem) []string {
	if r.GuardrailExempt {
		return nil
	}
	var out []string
	add := func(c string) {
		if cn := entry.CategoryOf(c); cn != "" && !slices.Contains(out, cn) {
			out = append(out, cn)
		}
	}
	if strings.EqualFold(strings.TrimSpace(r.Kind), entry.LedgerKindRule) {
		for _, c := range entry.PayloadCategories(entry.Interaction, r.EffectiveText(), r.Exception, r.Situation) {
			add(c)
		}
		return out
	}
	for _, c := range r.Categories {
		add(c)
	}
	facet := entry.Interaction
	if strings.EqualFold(strings.TrimSpace(r.Kind), entry.LedgerKindCognitivePattern) {
		facet = entry.Persona
	}
	for _, c := range entry.PayloadCategories(facet, r.EffectiveText(), r.Exception) {
		add(c)
	}
	return out
}

func ledgerHasPrivateBackingCategory(st *store.State, ids []string, lookup func(string) *entry.Entry) []string {
	var out []string
	for _, e := range backingEntriesOfWithLookup(st, ids, lookup) {
		for _, c := range e.Categories {
			cn := entry.CategoryOf(c.Name)
			if (cn == entry.CatEmotion || cn == entry.CatHealth || cn == entry.CatRelationships) && !slices.Contains(out, cn) {
				out = append(out, cn)
			}
		}
	}
	return out
}

func ledgerEffectiveOriginSpace(r entry.ResidentLedgerItem) string {
	if r.GuardrailExempt || strings.EqualFold(strings.TrimSpace(r.Kind), entry.LedgerKindRule) {
		return ""
	}
	return validSpace(r.OriginSpace)
}

// hasVerifiedDirectOwnerEvidenceDays reports whether backing entries (hot or cold,
// including merged lineage entries unless deleted/wrong) carry >= minDays distinct
// days of ProfileStrict verified direct owner self-corrections from S1/S2/S11 channels.
func hasVerifiedDirectOwnerEvidenceDays(st *store.State, ids []string, lookup func(string) *entry.Entry, minDays int) bool {
	if st == nil || len(ids) == 0 || minDays <= 0 {
		return false
	}
	if lookup == nil {
		lookup = store.EntryLookup(st)
	}
	days := make(map[string]struct{}, minDays)
	seen := make(map[string]bool, len(ids))
	for _, rawID := range ids {
		id := baseLineageID(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		e := lookup(id)
		if e == nil || e.Deleted || (len(e.Verdicts) > 0 && e.Verdicts[len(e.Verdicts)-1].Mark == "wrong") {
			continue
		}
		for _, ev := range st.EntryEvidence(e) {
			if (ev.Source != entry.SrcAssistant && ev.Source != entry.SrcAsk && ev.Source != entry.SrcRecording) ||
				strings.HasPrefix(strings.TrimSpace(ev.Ref), "agents/") ||
				ev.Authority != entry.AuthDirectSelfCorrection ||
				!entry.IsVerifiedOwnerEvidenceResolved(ev, st.QuoteHint(ev.Ref), st.QuoteOf(ev), true) {
				continue
			}
			if day := clipDay(ev.Day); day != "" {
				days[day] = struct{}{}
				if len(days) >= minDays {
					return true
				}
			}
		}
	}
	return false
}

func ledgerExceptionSuffix(ex string) string {
	ex = strings.TrimRight(strings.TrimSpace(ex), "。.；;")
	if ex == "" {
		return ""
	}
	return "（例外：" + ex + "）"
}

func portraitCandidateSubjects(dim string, base []string) []string {
	out := slices.Clone(base)
	if meta, ok := portraitDimMeta[dim]; ok && len(meta.recallExtras) > 0 {
		out = mergeUniqueStrings(out, meta.recallExtras)
	}
	return out
}

func portraitClaimCategories(c entry.PortraitExportClaim) []string {
	dim := strings.ToLower(strings.TrimSpace(c.Dimension))
	if c.GuardrailExempt && !entry.IsSensitivePortraitDim(dim) {
		return nil
	}
	var out []string
	add := func(cat string) {
		if cn := entry.CategoryOf(cat); cn != "" && !slices.Contains(out, cn) {
			out = append(out, cn)
		}
	}
	for _, cat := range c.Categories {
		add(cat)
	}
	for _, cat := range entry.PayloadCategories(entry.Persona, c.Text) {
		add(cat)
	}
	switch dim {
	case entry.PortraitDimEmotionStress:
		add(entry.CatEmotion)
	case entry.PortraitDimRelationshipsFamily:
		add(entry.CatRelationships)
	case entry.PortraitDimHealthLifestyle:
		add(entry.CatHealth)
	case entry.PortraitDimFinanceLegal:
		if !slices.Contains(out, entry.CatFinance) && !slices.Contains(out, entry.CatLegalID) {
			add(entry.CatFinance)
		}
	}
	return out
}

func ledgerScore(r entry.ResidentLedgerItem) int {
	sovBonus := 0
	if r.UserEdited || strings.EqualFold(r.Origin, "user_authored") || strings.EqualFold(r.Origin, "seed_confirmed") {
		sovBonus = 20
	}
	rankBonus := 0
	if r.RankScore > 0 {
		rankBonus = int(math.Round(r.RankScore * 20))
	}
	var base int
	switch strings.ToLower(strings.TrimSpace(r.Kind)) {
	case entry.LedgerKindGuardrail:
		base = 140 + min(20, r.EvidenceCount*3) + sovBonus + rankBonus
	case entry.LedgerKindCognitivePattern:
		base = 125 + min(20, r.EvidenceCount*3) + sovBonus + rankBonus
	case entry.LedgerKindPrinciple:
		base = 110 + min(20, r.EvidenceCount*3) + sovBonus + rankBonus
	default:
		if strings.EqualFold(strings.TrimSpace(r.Status), entry.LedgerStatusHard) {
			base = 120 + min(30, r.ViolationCount*5) + min(20, r.RecentViol14d*8) + min(20, r.EvidenceCount*2) + sovBonus + rankBonus
		} else {
			base = 85 + min(25, r.ViolationCount*5) + min(20, r.EvidenceCount*3) + sovBonus + rankBonus
		}
	}
	if r.DemotedByConflict {
		base /= 2
	}
	return base
}

func isImportantL0Entry(e *entry.Entry) bool {
	if e == nil || !e.Live() {
		return false
	}
	if entry.IsTrueUserOwned(e) || entry.IsGuardrailExempt(e) || isSeedConfirmedEntry(e) || isSeedHypothesisEntry(e) {
		return true
	}
	if e.Count >= 5 && (e.Status == entry.Stable || e.Status == entry.Shifting) {
		return true
	}
	return false
}

func compileStanding(st *store.State, extras []Extra, room int, wantTrace bool) ([]Candidate, []entry.ExitTraceItem) {
	return compileStandingWithOptions(st, extras, room, wantTrace, CompileOptions{})
}

func compileStandingWithOptions(st *store.State, extras []Extra, room int, wantTrace bool, opts CompileOptions) ([]Candidate, []entry.ExitTraceItem) {
	if st == nil {
		st = &store.State{Entries: map[string]*entry.Entry{}}
	}
	var (
		hotCands    []Candidate
		guardCands  []Candidate
		l1Cands     []Candidate
		coldCands   []Candidate
		preTraces   []entry.ExitTraceItem
		preProbes   = map[string]Candidate{}
		inCands     = map[string]bool{}
		seenLedger  = map[string]bool{}
		seenClaim   = map[string]bool{}
		seenPerson  = map[string]bool{}
		absorbed    = map[string]bool{}
		contractTxt []string
		// Pass-scoped contract bigram cache (bounded by contractBigramCacheMaxEntries / residentBigramCacheMaxBytes).
		contractSets      []norm.BigramSet
		contractSetsBytes int
		contractSetsFull  bool
		// Strictly pass-scoped polarity and class cache; discarded on return.
		classifyCache standingClassifyCache
		// Tracks confirmed-hard ledger items excluded before resident selection so runtime absence alerts fire once.
		confirmedHardPreExcluded = map[string]entry.ExitTraceItem{}
	)
	recordPre := func(tr entry.ExitTraceItem) {
		if wantTrace && tr.ID != "" {
			preTraces = append(preTraces, tr)
		}
	}

	if st != nil && st.HasLazyEvidence() {
		defer st.AcquireEvidenceTransient()()
	}

	tpl := st.TemplateQuotes()
	views := collectV05Views(extras)

	effOpts := CompileOptions{
		AllocMode:                   opts.AllocMode,
		StandingProfile:             opts.StandingProfile,
		AsOfDay:                     strings.TrimSpace(opts.AsOfDay),
		HubRulebook:                 append(slices.Clone(views.hubRulebook), opts.HubRulebook...),
		Tombstones:                  append(slices.Clone(views.tombstones), opts.Tombstones...),
		UnifiedLine:                 opts.UnifiedLine,
		UnifiedLineOptions:          opts.UnifiedLineOptions,
		UnifiedLineContext:          bindStateClaimsContext(st, opts.UnifiedLineContext),
		UnifiedLineAudit:            opts.UnifiedLineAudit,
		ClaimsSource:                opts.ClaimsSource,
		WireApplicabilityActive:     opts.WireApplicabilityActive,
		NonMainEntityRecallVerified: opts.NonMainEntityRecallVerified,
		YieldStats:                  opts.YieldStats,
		ActiveSources:               opts.ActiveSources,
		classifyCache:               &classifyCache,
		wireBackingFn:               opts.wireBackingFn,
		wirePreExcludeAudit:         opts.wirePreExcludeAudit,
		ExitQuarantine:              opts.ExitQuarantine,
	}
	supersededLedger := buildNonTombstonedSupersededSet(views.ledger, effOpts.Tombstones)
	if effOpts.AllocMode == "" {
		effOpts.AllocMode = views.allocMode
	}
	effOpts.AllocMode = NormalizeStandingAllocMode(effOpts.AllocMode)
	effProfile := effectiveStandingProfile(effOpts)
	isAppProfile := effProfile == StandingProfileApplicability || effProfile == StandingProfileNucleus4K
	if effProfile == StandingProfileApplicability {
		effOpts.StandingProfile = StandingProfileApplicability
		effOpts.AllocMode = StandingProfileApplicability
		effOpts.UnifiedLine = true
		room = ClampResidentBytesForProfile(room, StandingProfileApplicability)
	} else if effProfile == StandingProfileNucleus4K {
		effOpts.StandingProfile = StandingProfileNucleus4K
		effOpts.AllocMode = StandingProfileNucleus4K
		effOpts.UnifiedLine = true
		room = ClampResidentBytesForProfile(room, StandingProfileNucleus4K)
	}
	asOfDay, now := resolveAsOf(effOpts.AsOfDay)
	effOpts.AsOfDay = asOfDay
	effSrc, cleanupCaches := withScopedReadCaches(st, effOpts.ClaimsSource)
	defer cleanupCaches()
	effOpts.ClaimsSource = effSrc
	lookup := lookupFromSource(st, effSrc)
	if opts.WireFoldOptions != nil {
		wo := *opts.WireFoldOptions
		if wo.Source == nil || wo.Source == opts.ClaimsSource {
			wo.Source = effSrc
		}
		effOpts.WireFoldOptions = &wo
		if effOpts.wireBackingFn == nil {
			effOpts.wireBackingFn = func(c Candidate) []*entry.Entry {
				if !c.L1 && !c.FromLedger {
					e := lookup(c.ID)
					if e != nil && e.Live() {
						return []*entry.Entry{e}
					}
					return nil
				}
				var ids []string
				if c.wireBackingSet {
					ids = c.wireBackingIDs
				} else {
					ids = c.ReadingIDs
					if len(ids) == 0 {
						ids = mergeUniqueStrings(c.CoveredIDs, c.EvidenceIDs)
					}
				}
				if len(ids) == 0 {
					return nil
				}
				resolved := backingEntriesOfWithLookup(st, ids, lookup)
				live := resolved[:0]
				for _, e := range resolved {
					if e != nil && e.Live() {
						live = append(live, e)
					}
				}
				return live
			}
		}
	}

	var unifiedItems map[string]exitline.Item
	var prelimUnifiedOpts exitline.Options
	if effOpts.UnifiedLine {
		unifiedItems = make(map[string]exitline.Item)
		if !isAppProfile {
			prelimUnifiedOpts = effectiveUnifiedLineOptions(effOpts, asOfDay)
			prelimUnifiedOpts.MaxBytes = 0
			prelimUnifiedOpts.MaxUTF8Bytes = 0
			prelimUnifiedOpts.KeepHidden = true
		}
	}

	hasMainProfile, hasMainPrinciple, hasMainContract := false, false, false
	l1LatestDay := ""
	portraitCovered := map[string]bool{}

	// 1. Compile v0.5/v0.6 LedgerItems (ResidentLedgerItem) -> Band 0, Band 1A ([界]), Band 1B ([画]), Band 2 ([硬]/[契]).
	for _, r := range views.ledger {
		id := ledgerItemID(st, r)
		if id == "" || seenLedger[id] {
			continue
		}
		seenLedger[id] = true
		rawText := r.EffectiveText()
		kind := strings.ToLower(strings.TrimSpace(r.Kind))
		status := strings.ToLower(strings.TrimSpace(r.Status))
		traceKind := TraceKindLedgerRule
		if kind == entry.LedgerKindGuardrail || r.GuardrailExempt {
			traceKind = TraceKindGuardrail
		}
		if rawText == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(r.Origin), "seed_hypothesis") {
			recordPre(entry.ExitTraceItem{
				ID: id, Kind: traceKind, Text: tracePreview(rawText),
				Disposition: entry.ExitDispUIOnly, ExcludeReason: entry.ExitReasonPendingUserConfirm,
			})
			continue
		}
		switch status {
		case entry.LedgerStatusProposed:
			if !r.HotSlotEligible {
				recordPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(rawText),
					Disposition: entry.ExitDispUIOnly, ExcludeReason: entry.ExitReasonPendingUserConfirm,
				})
				continue
			}
		case entry.LedgerStatusDemoted, entry.LedgerStatusRetired:
			recordPre(entry.ExitTraceItem{
				ID: id, Kind: traceKind, Text: tracePreview(rawText),
				Disposition: entry.ExitDispExcluded, ExcludeReason: entry.ExitReasonDemotedByCounter,
			})
			continue
		case entry.LedgerStatusActive, entry.LedgerStatusHard:
		default:
			continue
		}
		isConfirmedHard := r.IsConfirmedHard()
		directEvOK := false
		if status == entry.LedgerStatusHard && !isConfirmedHard {
			directEvOK = hasVerifiedDirectOwnerEvidenceDays(st, expandLineageIDs(st, r.CoveredIDs), lookup, 2)
			isConfirmedHard = directEvOK
		}
		isAutoHard := status == entry.LedgerStatusHard && !isConfirmedHard
		recordLedgerPre := func(tr entry.ExitTraceItem) {
			recordPre(tr)
			if isConfirmedHard && tr.ID != "" {
				confirmedHardPreExcluded[tr.ID] = tr
			}
		}
		rawID := strings.TrimSpace(r.ID)
		stillSuperseded := supersededLedger[rawID] || supersededLedger[id]
		if entry.IsResidentLedgerItemSuperseded(r, supersededLedger) {
			if len(effOpts.Tombstones) == 0 || stillSuperseded {
				recordLedgerPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(rawText),
					Disposition: entry.ExitDispExcluded, ExcludeReason: entry.ExitReasonSupersededByAuthority,
				})
				continue
			}
			// Winner was removed by an external tombstone; clear stale conflict demotion
			// and restore the 0.5x conflict-demoted RankScore before re-evaluating ordinary
			// standing eligibility below.
			if r.DemotedByConflict {
				r.DemotedByConflict = false
				if r.RankScore > 0 {
					r.RankScore = min(1.0, r.RankScore*2)
				}
			}
		}
		effMemoryClass := strings.TrimSpace(r.MemoryClassV06)
		isEphemeralClass := strings.EqualFold(effMemoryClass, string(entry.ClassEphemeral))
		if isAppProfile && isEphemeralClass && !entry.IsAdhocIncidentShellText(rawText) && ledgerBackedOnlyByCoreProfileWithLookup(st, r.CoveredIDs, lookup) {
			isEphemeralClass = false
			effMemoryClass = string(entry.ClassCoreProfile)
		}
		if !isConfirmedHard && (isEphemeralClass || entry.IsAdhocIncidentShellText(rawText)) {
			reason := entry.ExitReasonEphemeralExpired
			if isAutoHard {
				reason = entry.ExitReasonAutoHardSafetyBlocked
			}
			recordLedgerPre(entry.ExitTraceItem{
				ID: id, Kind: traceKind, Text: tracePreview(rawText),
				Disposition: entry.ExitDispExcluded, ExcludeReason: reason,
			})
			continue
		}
		if !isConfirmedHard && entry.IsAssistantReportingScriptText(rawText) {
			reason := entry.ExitReasonUntrustedAgentOnly
			if isAutoHard {
				reason = entry.ExitReasonAutoHardSafetyBlocked
			}
			recordLedgerPre(entry.ExitTraceItem{
				ID: id, Kind: traceKind, Text: tracePreview(rawText),
				Disposition: entry.ExitDispExcluded, ExcludeReason: reason,
			})
			continue
		}
		if isLedgerOpsRunbook(r) {
			recordLedgerPre(entry.ExitTraceItem{
				ID: id, Kind: traceKind, Text: tracePreview(rawText),
				Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonOpsRunbookRecallOnly,
			})
			continue
		}
		allowScopedLedger := isAppProfile && (effOpts.WireApplicabilityActive || (effOpts.UnifiedLineOptions != nil && effOpts.UnifiedLineOptions.Session != nil))
		if scope := strings.TrimSpace(r.Scope); scope != "" && !strings.EqualFold(scope, "global") && !allowScopedLedger {
			recordLedgerPre(entry.ExitTraceItem{
				ID: id, Kind: traceKind, Text: tracePreview(rawText),
				Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonOpsRunbookRecallOnly,
			})
			continue
		}
		if !r.GuardrailExempt {
			if len(ledgerEffectiveCategories(r)) > 0 || len(ledgerHasPrivateBackingCategory(st, r.CoveredIDs, lookup)) > 0 || ledgerEffectiveOriginSpace(r) != "" {
				recordLedgerPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(rawText),
					Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonSensitiveSceneGated,
				})
				continue
			}
		}

		bucket := BucketContract
		maxBytes := ContractTextMost
		if isConfirmedHard {
			maxBytes = MaxText
		}
		facet := string(entry.Interaction)
		candKind := entry.KindRules
		switch kind {
		case entry.LedgerKindGuardrail:
			bucket = BucketGuardrail
			maxBytes = GuardrailTextMost
			facet = string(entry.Persona)
			candKind = entry.KindRules
		case entry.LedgerKindCognitivePattern:
			bucket = BucketProfile
			maxBytes = ProfileTextMost
			facet = string(entry.Persona)
			candKind = entry.KindUnderstanding
		case entry.LedgerKindPrinciple:
			// v0.7 single source: cross-event principles the overview handed to the ledger stand in Band 3 [原].
			bucket = BucketPrinciple
			maxBytes = PrincipleTextMost
			facet = string(entry.Judgement)
			candKind = entry.KindUnderstanding
		default:
			if r.GuardrailExempt && kind != entry.LedgerKindRule {
				bucket = BucketGuardrail
				maxBytes = GuardrailTextMost
				facet = string(entry.Persona)
			}
		}
		prefix := StandingPrefix(bucket, status == entry.LedgerStatusHard, r.Polarity)
		excSuffix := ledgerExceptionSuffix(r.Exception)
		line := ""
		prelimDropped := false
		var expandedCov []string
		readingIDs := slices.Clone(r.CoveredIDs)
		if effOpts.UnifiedLine {
			expandedCov = expandLineageIDs(st, r.CoveredIDs)
			itemBacking := expandedCov
			if effOpts.ClaimsSource.Active() {
				itemBacking = readingIDs
			}
			it := ledgerItemToExitItemWithResolvedSource(st, id, bucket, prefix, r, itemBacking, effOpts.UnifiedLineContext, effSrc)
			if directEvOK {
				it.IsConfirmedHard = true
			}
			if effProfile == StandingProfileNucleus4K {
				it.Body = StripStandingTag(nucleus4KStandingLedgerBody(r))
			}
			if strings.TrimSpace(it.Body) == "" {
				recordLedgerPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(rawText),
					Disposition: entry.ExitDispExcluded, ExcludeReason: entry.ExitReasonLineOverBudget,
				})
				continue
			}
			unifiedItems[itemLaneKey(id, bucket)] = it
			if exitline.BodyKey(it.Body) == "" {
				prelimDropped = true
				line = prefix + StripStandingTag(rawText)
			} else {
				line = it.Prefix + it.Body
			}
		} else {
			if !isConfirmedHard && room <= CompactModeMaxBudget && strings.TrimSpace(r.CompactText) == "" {
				compactCap := min(maxBytes, len(prefix)+CompactBodyMaxBytes+len(excSuffix))
				line = FormatResidentLine(prefix+StripStandingTag(rawText), excSuffix, compactCap)
			}
			if line == "" {
				line = FormatResidentLine(prefix+StripStandingTag(rawText), excSuffix, maxBytes)
			}
		}
		if line == "" {
			recordLedgerPre(entry.ExitTraceItem{
				ID: id, Kind: traceKind, Text: tracePreview(rawText),
				Disposition: entry.ExitDispExcluded, ExcludeReason: entry.ExitReasonLineOverBudget,
			})
			continue
		}
		lastDay := r.LastEvidenceAt
		if r.LastViolationAt > lastDay {
			lastDay = r.LastViolationAt
		}
		if len(lastDay) > 10 {
			lastDay = lastDay[:10]
		}
		if lastDay > l1LatestDay {
			l1LatestDay = lastDay
		}
		isUserOrSeed := r.UserEdited || strings.EqualFold(r.Origin, "user_authored") || strings.EqualFold(r.Origin, "seed_confirmed")
		effPermPol := classifyCache.permissionPolarity(rawText, r.PermissionPolarity)
		if (r.GuardrailExempt || bucket == BucketGuardrail) && effPermPol == "" {
			effPermPol = entry.PermissionNeutral
		}
		if !effOpts.UnifiedLine {
			expandedCov = expandLineageIDs(st, r.CoveredIDs)
		}
		cand := Candidate{
			ID:                      id,
			Text:                    line,
			Kind:                    candKind,
			Bucket:                  bucket,
			Facet:                   facet,
			L1:                      true,
			FromLedger:              true,
			UserOwned:               r.UserEdited || strings.EqualFold(r.Origin, "user_authored"),
			UserEdited:              r.UserEdited,
			SeedConfirmed:           strings.EqualFold(r.Origin, "seed_confirmed"),
			Hard:                    status == entry.LedgerStatusHard,
			Polarity:                strings.ToLower(strings.TrimSpace(r.Polarity)),
			Score:                   ledgerScore(r),
			Days:                    max(1, r.EvidenceCount),
			Last:                    lastDay,
			CoveredIDs:              expandedCov,
			ReadingIDs:              readingIDs,
			wireBackingIDs:          r.CoveredIDs,
			wireBackingSet:          true,
			ViolationCount:          r.ViolationCount,
			RecentViol14d:           r.RecentViol14d,
			GuardrailExempt:         r.GuardrailExempt || bucket == BucketGuardrail,
			HardReason:              r.HardReason,
			ConfirmedBy:             r.ConfirmedBy,
			Origin:                  r.Origin,
			DirectEvidenceConfirmed: directEvOK,
			TraceKind:               traceKind,
			LedgerRef:               id,
			EvidenceIDs:             expandedCov,
			Subjects:                slices.Clone(r.Subjects),
			MemoryClassV06:          effMemoryClass,
			PermissionPolarity:      effPermPol,
			RankScore:               r.RankScore,
			DemotedByConflict:       r.DemotedByConflict,
			Scope:                   strings.TrimSpace(r.Scope),
			LedgerStatus:            status,
			ruleExecutors:           slices.Clone(r.Executors),
		}
		hotPermOK := effPermPol != entry.PermissionGrantOrRelax && (isUserOrSeed || isConfirmedHard || entry.IsPermissionPolarityAllowedForAutoStanding(effPermPol))
		// Legacy StatusActive rules failing strict promotion (or proposed Band 0 hot-slot corrections)
		// carry StandingDisqualified=true so they never enter permanent standing, while still competing for
		// Band 0 Hot Slot ONLY when HotSlotEligible=true and passing the full hot-slot gate suite (including
		// polarity, tombstone, and Hub rulebook dedup enforced inside residentWithinWithTrace).
		disqReason := strings.TrimSpace(r.StandingDisqualifiedReason)
		reopenedOK := false
		effectiveDisqReason := disqReason
		if len(effOpts.Tombstones) > 0 && disqReason == entry.ExitReasonSupersededByAuthority && !stillSuperseded {
			reopenedOK, effectiveDisqReason = entry.CanReopenSupersededStanding(r)
		}
		directStandingOK := reopenedOK || (directEvOK && effectiveDisqReason != entry.ExitReasonLedgerTombstoned && effectiveDisqReason != entry.ExitReasonAutoHardSafetyBlocked && effectiveDisqReason != "inactive")
		if r.StandingDisqualified && !directStandingOK {
			if r.HotSlotEligible && hotPermOK {
				inCands[id] = true
				hc := cand
				hc.Bucket = BucketHot
				if effOpts.UnifiedLine {
					hotIt := unifiedItems[itemLaneKey(id, bucket)]
					hotIt.Lane = BucketHot
					hotIt.Identity = candidateIdentity(hc)
					unifiedItems[itemLaneKey(id, BucketHot)] = hotIt
				}
				hotCands = append(hotCands, hc)
			} else {
				reason := effectiveDisqReason
				if reason == "" {
					reason = entry.ExitReasonPendingUserConfirm
				}
				recordLedgerPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(rawText),
					Disposition: entry.ExitDispRecallOnly, ExcludeReason: reason,
				})
			}
			continue
		}
		// Rules with grant_or_relax polarity never enter permanent standing without explicit user/seed confirmation.
		if !isUserOrSeed && !isConfirmedHard && effPermPol == entry.PermissionGrantOrRelax {
			reason := entry.ExitReasonPendingUserConfirm
			if isAutoHard {
				reason = entry.ExitReasonAutoHardSafetyBlocked
			}
			recordLedgerPre(entry.ExitTraceItem{
				ID: id, Kind: traceKind, Text: tracePreview(rawText),
				Disposition: entry.ExitDispRecallOnly, ExcludeReason: reason,
			})
			continue
		}
		inCands[id] = true
		switch bucket {
		case BucketGuardrail:
			guardCands = append(guardCands, cand)
		case BucketProfile:
			if !prelimDropped {
				hasMainProfile = true
			}
			l1Cands = append(l1Cands, cand)
		case BucketPrinciple:
			if !prelimDropped {
				hasMainPrinciple = true
			}
			l1Cands = append(l1Cands, cand)
		default:
			if !prelimDropped {
				hasMainContract = true
			}
			l1Cands = append(l1Cands, cand)
			suppressedByGate := (len(effOpts.Tombstones) > 0 && matchesLineageTombstone(cand, effOpts.Tombstones)) ||
				(len(effOpts.HubRulebook) > 0 && func() bool { ok, _ := matchesHubRulebook(cand, effOpts.HubRulebook); return ok }())
			if !suppressedByGate && !prelimDropped {
				for _, cid := range expandedCov {
					absorbed[cid] = true
				}
				contractTxt = append(contractTxt, line)
			}
			// Band 0 Hot Slot: the ledger's HotSlotEligible already applies the shadow switch; the
			// RecentViol14d >= 2 shortcut is kept only for user/seed-confirmed rules, so in shadow mode an automatic
			// rule never reaches Band 0 through its violation count alone.
			confirmedHot := isUserOrSeed || isConfirmedHard || r.HardReason == "user_confirmed" || r.HardReason == "seed_hard"
			if (r.HotSlotEligible || (r.RecentViol14d >= 2 && confirmedHot)) && hotPermOK {
				hc := cand
				hc.Bucket = BucketHot
				hotCap := HotTextMost
				if isConfirmedHard {
					hotCap = MaxText
				}
				if hc.Hard && !strings.HasPrefix(hc.Text, hardTagPrefix) {
					if effOpts.UnifiedLine {
						hotIt := unifiedItems[itemLaneKey(id, bucket)]
						hotIt.Lane = BucketHot
						hotIt.Prefix = hardTagPrefix
						hotIt.Identity = candidateIdentity(hc)
						unifiedItems[itemLaneKey(id, BucketHot)] = hotIt
						if exitline.BodyKey(hotIt.Body) != "" {
							hc.Text = hotIt.Prefix + hotIt.Body
						}
					} else if hotLine := FormatResidentLine(hardTagPrefix+StripStandingTag(rawText), excSuffix, hotCap); hotLine != "" {
						hc.Text = hotLine
					}
				} else if effOpts.UnifiedLine {
					hotIt := unifiedItems[itemLaneKey(id, bucket)]
					hotIt.Lane = BucketHot
					hotIt.Identity = candidateIdentity(hc)
					unifiedItems[itemLaneKey(id, BucketHot)] = hotIt
				}
				hotCands = append(hotCands, hc)
			}
		}
	}

	// 2. Compile v0.5 PortraitExportView claims -> Band 1A ([界] guardrails) and Band 1B ([画] identity_stage + communication_cognition).
	identityUsedBytes, identityUsedCount := 0, 0
	commUsedBytes, commUsedCount := 0, 0
	for _, pv := range views.portrait {
		if pv == nil {
			continue
		}
		for _, cl := range pv.Claims {
			id := portraitClaimID(st, cl)
			if id == "" || seenClaim[id] {
				continue
			}
			seenClaim[id] = true
			text := strings.TrimSpace(cl.Text)
			if text == "" {
				continue
			}
			dim := strings.ToLower(strings.TrimSpace(cl.Dimension))
			status := strings.ToLower(strings.TrimSpace(cl.Status))
			traceKind := TraceKindPortraitClaim
			if dim == entry.PortraitDimGuardrails {
				traceKind = TraceKindGuardrail
			}
			switch status {
			case entry.PortraitStatusProposed:
				recordPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(text),
					Disposition: entry.ExitDispUIOnly, ExcludeReason: entry.ExitReasonPendingUserConfirm,
				})
				continue
			case entry.PortraitStatusRejected:
				recordPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(text),
					Disposition: entry.ExitDispExcluded, ExcludeReason: entry.ExitReasonDemotedByCounter,
				})
				continue
			case entry.PortraitStatusConfirmed:
			default:
				continue
			}
			// Hard privacy iron law: sensitive 4 portrait dimensions NEVER enter global standing.
			if entry.IsSensitivePortraitDim(dim) {
				recordPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(text),
					Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonSensitiveSceneGated,
				})
				continue
			}
			claimEvIDs := expandLineageIDs(st, cl.EvidenceIDs)
			claimReadingIDs := normalizeLineageIDsForClaims(st, cl.EvidenceIDs)
			claimItemBacking := claimEvIDs
			if effOpts.ClaimsSource.Active() {
				claimItemBacking = claimReadingIDs
			}
			claimLedgerRef := strings.TrimSpace(cl.LedgerRef)
			if claimLedgerRef == "" {
				claimLedgerRef = extractLedgerRefFromIDs(cl.EvidenceIDs)
			}
			if claimLedgerRef == "" && st != nil {
				probe := Candidate{Text: text}
				for _, raw := range cl.EvidenceIDs {
					if e := st.Entries[baseLineageID(raw)]; e != nil && strings.TrimSpace(e.LedgerRef) != "" && l0MatchesPortraitClaim(e, probe) {
						claimLedgerRef = strings.TrimSpace(e.LedgerRef)
						break
					}
				}
			}
			claimSourceKind := strings.ToLower(strings.TrimSpace(cl.SourceKind))
			if dim == entry.PortraitDimGuardrails {
				exempt := cl.GuardrailExempt || entry.CanExemptGuardrail(&entry.Entry{Facet: entry.Persona, Type: entry.LedgerKindGuardrail, Text: text, GuardrailExempt: true})
				if !exempt || (!cl.GuardrailExempt && (len(cl.Categories) > 0 || strings.TrimSpace(cl.OriginSpace) != "")) {
					recordPre(entry.ExitTraceItem{
						ID: id, Kind: traceKind, Text: tracePreview(text),
						Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonSensitiveSceneGated,
					})
					continue
				}
				var line string
				if effOpts.UnifiedLine {
					it := portraitClaimToExitItemWithResolvedSource(st, id, BucketGuardrail, GuardrailTag, cl, claimItemBacking, effOpts.UnifiedLineContext, effSrc)
					if strings.TrimSpace(it.Body) == "" {
						continue
					}
					unifiedItems[itemLaneKey(id, BucketGuardrail)] = it
					if exitline.BodyKey(it.Body) == "" {
						line = GuardrailTag + StripStandingTag(text)
					} else {
						line = it.Prefix + it.Body
					}
				} else {
					line = FormatResidentLine(GuardrailTag+StripStandingTag(text), "", GuardrailTextMost)
				}
				if line == "" {
					continue
				}
				lastDay := cl.UpdatedAt
				if len(lastDay) > 10 {
					lastDay = lastDay[:10]
				}
				inCands[id] = true
				guardCands = append(guardCands, Candidate{
					ID:                 id,
					Text:               line,
					Kind:               entry.KindRules,
					Bucket:             BucketGuardrail,
					Facet:              string(entry.Persona),
					L1:                 true,
					UserOwned:          cl.UserEdited || claimSourceKind == "user_edited" || claimSourceKind == "self_statement",
					UserEdited:         cl.UserEdited || claimSourceKind == "user_edited",
					SeedConfirmed:      claimSourceKind == "seed_confirmed",
					Score:              138,
					Days:               max(1, len(cl.EvidenceIDs)),
					Last:               lastDay,
					ReadingIDs:         claimReadingIDs,
					wireBackingIDs:     cl.EvidenceIDs,
					wireBackingSet:     true,
					CoveredIDs:         claimEvIDs,
					EvidenceIDs:        claimEvIDs,
					LedgerRef:          claimLedgerRef,
					Subjects:           slices.Clone(cl.Subjects),
					GuardrailExempt:    true,
					TraceKind:          TraceKindGuardrail,
					PortraitSourceKind: claimSourceKind,
				})
				continue
			}
			// Check sensitivity on non-guardrail dimensions (e.g. non_work_interests carrying a sensitive tag).
			if cats := portraitClaimCategories(cl); len(cats) > 0 || strings.TrimSpace(cl.OriginSpace) != "" {
				recordPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(text),
					Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonSensitiveSceneGated,
				})
				continue
			}
			if entry.ClassifyOpsRunbook(&entry.Entry{Facet: entry.Persona, Text: text}) {
				recordPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(text),
					Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonOpsRunbookRecallOnly,
				})
				continue
			}
			claimProbe := Candidate{
				ID:          id,
				Text:        text,
				LedgerRef:   claimLedgerRef,
				EvidenceIDs: claimEvIDs,
				CoveredIDs:  claimEvIDs,
				Subjects:    slices.Clone(cl.Subjects),
				TraceKind:   traceKind,
			}
			if isAppProfile {
				// Under StandingProfileApplicability, basic identity stays standing and
				// confirmed non-sensitive personal details remain standing until non-main
				// entity recall is verified (without legacy 400 B / 350 B micro-caps).
				it := portraitClaimToExitItemWithResolvedSource(st, id, BucketProfile, ProfileTag, cl, claimItemBacking, effOpts.UnifiedLineContext, effSrc)
				if strings.TrimSpace(it.Body) == "" {
					continue
				}
				unifiedItems[itemLaneKey(id, BucketProfile)] = it
				prelimDropped := exitline.BodyKey(it.Body) == ""
				line := it.Prefix + it.Body
				if prelimDropped || line == "" {
					line = ProfileTag + StripStandingTag(text)
				}
				if line == "" {
					continue
				}
				if !prelimDropped {
					hasMainProfile = true
				}
				lastDay := cl.UpdatedAt
				if len(lastDay) > 10 {
					lastDay = lastDay[:10]
				}
				for _, cid := range claimEvIDs {
					portraitCovered[cid] = true
				}
				inCands[id] = true
				isBasicID := dim == entry.PortraitDimIdentityStage
				score := 120
				if isBasicID {
					score = 135
				} else if dim == entry.PortraitDimCommunicationCognition {
					score = 125
				}
				l1Cands = append(l1Cands, Candidate{
					ID:                 id,
					Text:               line,
					Kind:               entry.KindUnderstanding,
					Bucket:             BucketProfile,
					Facet:              string(entry.Persona),
					Dimension:          dim,
					L1:                 true,
					UserOwned:          cl.UserEdited || claimSourceKind == "user_edited" || claimSourceKind == "self_statement",
					UserEdited:         cl.UserEdited || claimSourceKind == "user_edited",
					SeedConfirmed:      claimSourceKind == "seed_confirmed",
					Score:              score,
					Days:               max(1, len(cl.EvidenceIDs)),
					Last:               lastDay,
					ReadingIDs:         claimReadingIDs,
					wireBackingIDs:     cl.EvidenceIDs,
					wireBackingSet:     true,
					CoveredIDs:         claimEvIDs,
					EvidenceIDs:        claimEvIDs,
					LedgerRef:          claimLedgerRef,
					Subjects:           portraitCandidateSubjects(dim, cl.Subjects),
					TraceKind:          TraceKindPortraitClaim,
					BasicIdentity:      isBasicID,
					PersonalDetail:     !isBasicID,
					PortraitSourceKind: claimSourceKind,
				})
				continue
			}

			// Only identity_stage (<=4 items, <=400 B) and communication_cognition (<=3 items, <=350 B) enter Band 1B.
			switch dim {
			case entry.PortraitDimIdentityStage:
				var line string
				prelimDropped := false
				if effOpts.UnifiedLine {
					it := portraitClaimToExitItemWithResolvedSource(st, id, BucketProfile, ProfileTag, cl, claimItemBacking, effOpts.UnifiedLineContext, effSrc)
					if strings.TrimSpace(it.Body) == "" {
						continue
					}
					unifiedItems[itemLaneKey(id, BucketProfile)] = it
					prelim := memsrcFormatLine(it, prelimUnifiedOpts)
					if prelim.Dropped || prelim.Text == "" {
						prelimDropped = true
						line = ProfileTag + StripStandingTag(text)
					} else {
						line = prelim.Text
					}
				} else {
					line = FormatResidentLine(ProfileTag+StripStandingTag(text), "", ProfileTextMost)
				}
				if line == "" {
					continue
				}
				if !prelimDropped {
					sz := len(line) + residentOverhead
					if identityUsedCount >= portraitIdentityMaxItems || (identityUsedCount > 0 && identityUsedBytes+sz > portraitIdentityMaxBytes) {
						preProbes[id] = claimProbe
						recordPre(entry.ExitTraceItem{
							ID: id, Kind: traceKind, Text: tracePreview(text),
							Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonBudgetFull,
						})
						continue
					}
					identityUsedCount++
					identityUsedBytes += sz
					hasMainProfile = true
				}
				lastDay := cl.UpdatedAt
				if len(lastDay) > 10 {
					lastDay = lastDay[:10]
				}
				inCands[id] = true
				l1Cands = append(l1Cands, Candidate{
					ID:                 id,
					Text:               line,
					Kind:               entry.KindUnderstanding,
					Bucket:             BucketProfile,
					Facet:              string(entry.Persona),
					L1:                 true,
					UserOwned:          cl.UserEdited || claimSourceKind == "user_edited" || claimSourceKind == "self_statement",
					UserEdited:         cl.UserEdited || claimSourceKind == "user_edited",
					SeedConfirmed:      claimSourceKind == "seed_confirmed",
					Score:              135 - identityUsedCount,
					Days:               max(1, len(cl.EvidenceIDs)),
					Last:               lastDay,
					ReadingIDs:         claimReadingIDs,
					wireBackingIDs:     cl.EvidenceIDs,
					wireBackingSet:     true,
					CoveredIDs:         claimEvIDs,
					EvidenceIDs:        claimEvIDs,
					LedgerRef:          claimLedgerRef,
					Subjects:           portraitCandidateSubjects(dim, cl.Subjects),
					TraceKind:          TraceKindPortraitClaim,
					PortraitSourceKind: claimSourceKind,
				})
			case entry.PortraitDimCommunicationCognition:
				var line string
				prelimDropped := false
				if effOpts.UnifiedLine {
					it := portraitClaimToExitItemWithResolvedSource(st, id, BucketProfile, ProfileTag, cl, claimItemBacking, effOpts.UnifiedLineContext, effSrc)
					if strings.TrimSpace(it.Body) == "" {
						continue
					}
					unifiedItems[itemLaneKey(id, BucketProfile)] = it
					prelim := memsrcFormatLine(it, prelimUnifiedOpts)
					if prelim.Dropped || prelim.Text == "" {
						prelimDropped = true
						line = ProfileTag + StripStandingTag(text)
					} else {
						line = prelim.Text
					}
				} else {
					line = FormatResidentLine(ProfileTag+StripStandingTag(text), "", ProfileTextMost)
				}
				if line == "" {
					continue
				}
				if !prelimDropped {
					sz := len(line) + residentOverhead
					if commUsedCount >= portraitCommMaxItems || (commUsedCount > 0 && commUsedBytes+sz > portraitCommMaxBytes) {
						preProbes[id] = claimProbe
						recordPre(entry.ExitTraceItem{
							ID: id, Kind: traceKind, Text: tracePreview(text),
							Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonBudgetFull,
						})
						continue
					}
					commUsedCount++
					commUsedBytes += sz
					hasMainProfile = true
				}
				lastDay := cl.UpdatedAt
				if len(lastDay) > 10 {
					lastDay = lastDay[:10]
				}
				inCands[id] = true
				l1Cands = append(l1Cands, Candidate{
					ID:                 id,
					Text:               line,
					Kind:               entry.KindUnderstanding,
					Bucket:             BucketProfile,
					Facet:              string(entry.Persona),
					L1:                 true,
					UserOwned:          cl.UserEdited || claimSourceKind == "user_edited" || claimSourceKind == "self_statement",
					UserEdited:         cl.UserEdited || claimSourceKind == "user_edited",
					SeedConfirmed:      claimSourceKind == "seed_confirmed",
					Score:              125 - commUsedCount,
					Days:               max(1, len(cl.EvidenceIDs)),
					Last:               lastDay,
					ReadingIDs:         claimReadingIDs,
					wireBackingIDs:     cl.EvidenceIDs,
					wireBackingSet:     true,
					CoveredIDs:         claimEvIDs,
					EvidenceIDs:        claimEvIDs,
					LedgerRef:          claimLedgerRef,
					Subjects:           portraitCandidateSubjects(dim, cl.Subjects),
					TraceKind:          TraceKindPortraitClaim,
					PortraitSourceKind: claimSourceKind,
				})
			default:
				// values_beliefs, thinking_decision, non_work_interests stay in on-demand recall (portrait:<dim>).
				preProbes[id] = claimProbe
				recordPre(entry.ExitTraceItem{
					ID: id, Kind: traceKind, Text: tracePreview(text),
					Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonBudgetFull,
				})
			}
		}
	}

	// 3. Record ExitTrace for PersonPortraits (hard privacy iron law: 0 person portraits ever enter global standing).
	if wantTrace {
		for _, pp := range views.people {
			rawID := personExportRawID(pp)
			if rawID == "" || seenPerson[rawID] {
				continue
			}
			seenPerson[rawID] = true
			disp := entry.ExitDispRecallOnly
			if strings.EqualFold(strings.TrimSpace(pp.PortraitTier), entry.PortraitTierExcluded) {
				disp = entry.ExitDispExcluded
			}
			preview := strings.TrimSpace(pp.PortraitSummary)
			if preview == "" {
				preview = strings.TrimSpace(pp.Name)
			}
			recordPre(entry.ExitTraceItem{
				ID:            "person:portrait:" + rawID,
				Kind:          TraceKindPersonPortrait,
				Text:          tracePreview(preview),
				Disposition:   disp,
				ExcludeReason: entry.ExitReasonSensitiveSceneGated,
			})
		}
	}

	// 4. Collect regular L1 overview Extras across bands and track covered L0 IDs.
	for _, x := range extras {
		e := x.Entry
		if strings.TrimSpace(e.ID) == "" || st.Entries[e.ID] != nil || !idRe.MatchString(e.ID) {
			continue
		}
		if inCands[e.ID] {
			continue
		}
		if e.Facet == string(entry.Tools) || strings.HasPrefix(e.ID, "ov:runbook:") {
			recordPre(entry.ExitTraceItem{
				ID: e.ID, Kind: TraceKindEntry, Text: tracePreview(e.Text),
				Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonOpsRunbookRecallOnly,
			})
			continue
		}
		if !x.GuardrailExempt && (len(e.Categories) > 0 || e.OriginSpace != "") {
			recordPre(entry.ExitTraceItem{
				ID: e.ID, Kind: TraceKindEntry, Text: tracePreview(e.Text),
				Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonSensitiveSceneGated,
			})
			continue
		}
		if x.Kind == "" || entry.TemplateBackedWithEvidence(st.Entries, st.EntryEvidence, x.Evidence, tpl, st.QuoteOf) {
			continue
		}
		if x.Last > l1LatestDay {
			l1LatestDay = x.Last
		}
		bucket := BucketPrinciple
		maxBytes := PrincipleTextMost
		switch x.L1Kind {
		case BucketGuardrail:
			bucket = BucketGuardrail
			maxBytes = GuardrailTextMost
		case BucketProfile:
			bucket = BucketProfile
			maxBytes = ProfileTextMost
		case BucketContract:
			bucket = BucketContract
			maxBytes = ContractTextMost
		case BucketPrinciple:
			bucket = BucketPrinciple
			maxBytes = PrincipleTextMost
		default:
			if x.GuardrailExempt {
				bucket = BucketGuardrail
				maxBytes = GuardrailTextMost
			} else if x.Kind == entry.KindRules {
				bucket = BucketContract
				maxBytes = ContractTextMost
			}
		}
		prefix := StandingPrefix(bucket, x.Hard, x.Polarity)
		text := ""
		prelimDropped := false
		var covIDs []string
		readingIDs := mergeUniqueStrings(x.CoveredIDs, x.Evidence)
		if effOpts.UnifiedLine {
			covIDs = expandLineageIDs(st, readingIDs)
			itemBacking := covIDs
			if effOpts.ClaimsSource.Active() {
				itemBacking = readingIDs
			}
			it := overviewExtraToExitItemWithResolvedSource(st, e.ID, bucket, prefix, x, itemBacking, effOpts.UnifiedLineContext, effSrc)
			if strings.TrimSpace(it.Body) == "" {
				continue
			}
			unifiedItems[itemLaneKey(e.ID, bucket)] = it
			if exitline.BodyKey(it.Body) == "" {
				prelimDropped = true
				text = prefix + StripStandingTag(it.Body)
			} else {
				text = it.Prefix + it.Body
			}
		} else if strings.TrimSpace(x.Body) != "" {
			text = FormatResidentLine(prefix+strings.TrimSpace(x.Body), x.Suffix, maxBytes)
		} else {
			text = FormatResidentLine(prefix+strings.TrimSpace(e.Text), "", maxBytes)
		}
		if text == "" {
			continue
		}
		quotes := x.Quotes
		if quotes <= 0 {
			quotes = len(x.Evidence)
		}
		if !effOpts.UnifiedLine {
			covIDs = expandLineageIDs(st, mergeUniqueStrings(x.CoveredIDs, x.Evidence))
		}
		traceKind := TraceKindEntry
		if bucket == BucketGuardrail || x.GuardrailExempt {
			traceKind = TraceKindGuardrail
		}
		cand := Candidate{
			ID:              e.ID,
			Text:            text,
			Kind:            x.Kind,
			Bucket:          bucket,
			Facet:           e.Facet,
			L1:              true,
			Hard:            x.Hard,
			Score:           x.Score,
			Days:            quotes,
			Last:            x.Last,
			Polarity:        x.Polarity,
			ReadingIDs:      readingIDs,
			wireBackingIDs:  x.Evidence,
			wireBackingSet:  true,
			Dimension:       x.Dimension,
			Group:           x.Group,
			CoveredIDs:      covIDs,
			EvidenceIDs:     covIDs,
			LedgerRef:       extractLedgerRefFromIDs(covIDs),
			Subjects:        slices.Clone(e.Subjects),
			ViolationCount:  x.ViolationCount,
			GuardrailExempt: x.GuardrailExempt || bucket == BucketGuardrail,
			TraceKind:       traceKind,
		}
		inCands[e.ID] = true
		switch bucket {
		case BucketGuardrail:
			guardCands = append(guardCands, cand)
		case BucketProfile:
			if !prelimDropped {
				hasMainProfile = true
			}
			l1Cands = append(l1Cands, cand)
		case BucketContract:
			if !prelimDropped {
				hasMainContract = true
				for _, id := range covIDs {
					absorbed[id] = true
				}
				contractTxt = append(contractTxt, text)
			}
			l1Cands = append(l1Cands, cand)
		default:
			if !prelimDropped {
				hasMainPrinciple = true
			}
			l1Cands = append(l1Cands, cand)
		}
	}

	// 5. Collect Band 0 Hot Slot, Band 1A Guardrail L0, uncovered high-priority sovereign/seed L0 fallback (L1 semantic
	// coverage), and cold-start ordinary L0 candidates.
	entryIDs := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		entryIDs = append(entryIDs, id)
	}
	if wantTrace || effOpts.UnifiedLine {
		sort.Strings(entryIDs)
	}
	needCold := !hasMainProfile || !hasMainPrinciple || !hasMainContract
	var deferredImportant []*entry.Entry
	pendingBlockReasons := map[string]string{}

	for _, id := range entryIDs {
		e := st.Entries[id]
		if e == nil || !idRe.MatchString(e.ID) {
			continue
		}
		pending := effProfile == StandingProfileNucleus4K && entry.IsPendingDisposition(e)
		hc, blockReason := hotSlotCandidateCached(st, e, tpl, now, &classifyCache, pending)
		ok := blockReason == ""
		if pending && !ok {
			pendingBlockReasons[e.ID] = blockReason
		}
		if !ok && !pending && hasMainContract && l1LatestDay != "" {
			hc, ok = unabsorbedRuleHotCandidateCached(st, e, tpl, l1LatestDay, now, &classifyCache)
		}
		if ok {
			if pending {
				hc.Pending = true
				hc.PersonalDetail = isPersonalDetailEntry(st, e)
				rc := pageRenderCtx{spaceDomains: effOpts.SpaceDomains}
				hc.Subjects = subjectsWithCtx(st, e, false, &rc)
				hc.Domain = deriveWireDomainWithSpaces(e, Entry{OriginSpace: e.OriginSpace, Subjects: hc.Subjects}, effOpts.SpaceDomains)
				if isLifeSpace(e.OriginSpace, effOpts.SpaceDomains) && hc.Domain != WireDomainHealth {
					hc.Domain = WireDomainLife
				}
			}
			if effOpts.UnifiedLine {
				it := entryToExitItemWithResolvedSource(e, hc.Bucket, "", candidateIdentity(hc), effOpts.UnifiedLineContext, effSrc)
				unifiedItems[itemLaneKey(e.ID, hc.Bucket)] = it
				if exitline.BodyKey(it.Body) != "" {
					hc.Text = it.Prefix + it.Body
				}
			}
			if !hc.Pinned && !hc.Pending {
				refAbsorbed := e.LedgerRef != "" && inCands[strings.TrimSpace(e.LedgerRef)]
				textAbsorbed := false
				if !absorbed[baseLineageID(e.ID)] && !refAbsorbed && len(contractTxt) > 0 {
					for !contractSetsFull && len(contractSets) < len(contractTxt) {
						if len(contractSets) >= contractBigramCacheMaxEntries {
							contractSetsFull = true
							break
						}
						bs := norm.NewBigramSet(StripStandingTag(contractTxt[len(contractSets)]))
						sz := estimateBigramSetBytes("", bs)
						if contractSetsBytes+sz > residentBigramCacheMaxBytes {
							contractSetsFull = true
							break
						}
						contractSets = append(contractSets, bs)
						contractSetsBytes += sz
					}
					hcSet := norm.NewBigramSet(StripStandingTag(hc.Text))
					for i := range contractSets {
						if norm.JaccardSetsAtLeast(contractSets[i], hcSet, sameRule) {
							textAbsorbed = true
							break
						}
					}
					if !textAbsorbed && len(contractSets) < len(contractTxt) {
						for i := len(contractSets); i < len(contractTxt); i++ {
							if norm.JaccardSetsAtLeast(norm.NewBigramSet(StripStandingTag(contractTxt[i])), hcSet, sameRule) {
								textAbsorbed = true
								break
							}
						}
					}
				}
				if absorbed[baseLineageID(e.ID)] || refAbsorbed || textAbsorbed {
					if wantTrace {
						deferredImportant = append(deferredImportant, e)
					}
					continue // absorbed by L1/ledger contract
				}
			}
			inCands[e.ID] = true
			hotCands = append(hotCands, hc)
			continue
		}

		// High-priority sovereign / confirmed-seed / guardrail-exempt L0 entries are ALWAYS passed to ResidentWithin
		// so L1 semantic coverage can verify whether they are actually covered and supplement uncovered ones.
		isGuard := entry.IsGuardrailExempt(e) && entry.CanExemptGuardrail(e)
		isHighPri := entry.IsTrueUserOwned(e) || isSeedConfirmedEntry(e) || isGuard
		if isHighPri {
			if c, ok := curatedCandidateWithModeCached(st, e, tpl, effOpts.UnifiedLine, &classifyCache); ok {
				if isAppProfile && c.Bucket == BucketProfile {
					if portraitCovered[baseLineageID(e.ID)] {
						continue
					}
					c.BasicIdentity = isBasicIdentityEntry(st, e)
					c.PersonalDetail = !c.BasicIdentity && isPersonalDetailEntry(st, e)
				}
				if effOpts.UnifiedLine {
					pfx := ""
					if c.Bucket == BucketGuardrail {
						pfx = GuardrailTag
					}
					it := entryToExitItemWithResolvedSource(e, c.Bucket, pfx, candidateIdentity(c), effOpts.UnifiedLineContext, effSrc)
					unifiedItems[itemLaneKey(e.ID, c.Bucket)] = it
					if exitline.BodyKey(it.Body) != "" {
						c.Text = it.Prefix + it.Body
					}
				}
				inCands[e.ID] = true
				if c.Bucket == BucketGuardrail {
					guardCands = append(guardCands, c)
				} else {
					coldCands = append(coldCands, c)
				}
				continue
			}
		}

		// Under StandingProfileApplicability, non-sensitive confirmed personal-detail
		// L0 entries not already covered by a portrait claim participate in the
		// personal-detail retention gate even when hasMainProfile is true.
		if isAppProfile && !portraitCovered[baseLineageID(e.ID)] && isPersonalDetailEntry(st, e) && (e.Status == entry.Stable || entry.IsTrueUserOwned(e) || isSeedConfirmedEntry(e)) {
			if c, ok := curatedCandidateWithModeCached(st, e, tpl, true, &classifyCache); ok {
				c.BasicIdentity = isBasicIdentityEntry(st, e)
				c.PersonalDetail = !c.BasicIdentity
				it := entryToExitItemWithResolvedSource(e, c.Bucket, "", candidateIdentity(c), effOpts.UnifiedLineContext, effSrc)
				unifiedItems[itemLaneKey(e.ID, c.Bucket)] = it
				if exitline.BodyKey(it.Body) != "" {
					c.Text = it.Prefix + it.Body
				}
				inCands[e.ID] = true
				coldCands = append(coldCands, c)
				continue
			}
		}

		if needCold {
			coldOK := entry.ColdStartEligible(e) ||
				(e.Facet == entry.Persona && (entry.IsTrueUserOwned(e) || (e.Status == entry.Stable && e.Count >= 2))) ||
				(e.Facet == entry.Interaction && (entry.IsTrueUserOwned(e) || (e.Status == entry.Stable && e.Count >= 2)) && !entry.IsOpsRunbookEntry(e))
			if coldOK {
				if c, ok := curatedCandidateWithModeCached(st, e, tpl, effOpts.UnifiedLine, &classifyCache); ok {
					if (c.Bucket == BucketProfile && !hasMainProfile) ||
						(c.Bucket == BucketPrinciple && !hasMainPrinciple) ||
						(c.Bucket == BucketContract && !hasMainContract) ||
						c.Bucket == BucketGuardrail {
						if effOpts.UnifiedLine {
							pfx := ""
							if c.Bucket == BucketGuardrail {
								pfx = GuardrailTag
							}
							it := entryToExitItemWithResolvedSource(e, c.Bucket, pfx, candidateIdentity(c), effOpts.UnifiedLineContext, effSrc)
							unifiedItems[itemLaneKey(e.ID, c.Bucket)] = it
							if exitline.BodyKey(it.Body) != "" {
								c.Text = it.Prefix + it.Body
							}
						}
						inCands[e.ID] = true
						if c.Bucket == BucketGuardrail {
							guardCands = append(guardCands, c)
						} else {
							coldCands = append(coldCands, c)
						}
						continue
					}
				}
			}
		}

		if wantTrace && (pending || isImportantL0Entry(e)) && !inCands[e.ID] {
			deferredImportant = append(deferredImportant, e)
		}
	}

	cands := make([]Candidate, 0, len(hotCands)+len(guardCands)+len(l1Cands)+len(coldCands))
	cands = append(cands, hotCands...)
	cands = append(cands, guardCands...)
	cands = append(cands, l1Cands...)
	cands = append(cands, coldCands...)
	hotCands, guardCands, l1Cands, coldCands = nil, nil, nil, nil

	var consolidatedTraces []deferredConsolidationTrace
	if isAppProfile || effOpts.UnifiedLine {
		cands, consolidatedTraces = consolidateCanonicalLineageCarriers(st, cands, unifiedItems, effOpts, asOfDay)
	}

	if effOpts.UnifiedLine {
		cands = mergeUnifiedCandidates(cands, unifiedItems, effOpts, asOfDay, recordPre)
		unifiedItems = nil
	} else if effOpts.ClaimsSource.Active() {
		cands = filterClaimsCandidates(st, cands, effOpts, asOfDay, recordPre)
	}

	chosen, resTraces := residentWithinWithTrace(cands, room, ResidentMostFor(room), wantTrace, effOpts)
	if len(confirmedHardPreExcluded) > 0 {
		chosenIDs := make(map[string]bool, len(chosen))
		for _, c := range chosen {
			chosenIDs[c.ID] = true
		}
		preIDs := make([]string, 0, len(confirmedHardPreExcluded))
		for id := range confirmedHardPreExcluded {
			preIDs = append(preIDs, id)
		}
		sort.Strings(preIDs)
		for _, id := range preIDs {
			if chosenIDs[id] {
				continue
			}
			tr := confirmedHardPreExcluded[id]
			if !isAllowedConfirmedHardAbsence(tr.Disposition, tr.ExcludeReason, tr.CoveredBy) {
				log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
					Layer:      "memsrc",
					ID:         id,
					Op:         "hard_absent_alert",
					HardBefore: true,
					HardAfter:  true,
					Reason:     tr.ExcludeReason,
					CoveredBy:  tr.CoveredBy,
				}))
			}
		}
	}
	if !wantTrace {
		return chosen, nil
	}

	// Build final deduplicated trace list combining resident compiler traces, pre-filtered traces (upgrading any
	// false budget_full whose lineage is covered by standing or Hub rulebook), and deferred important L0 entries.
	byID := map[string]entry.ExitTraceItem{}
	order := make([]string, 0, len(resTraces)+len(preTraces)+len(deferredImportant))
	addTrace := func(tr entry.ExitTraceItem) {
		if tr.ID == "" {
			return
		}
		if prev, exists := byID[tr.ID]; exists {
			if prev.Disposition == entry.ExitDispStanding {
				return
			}
			byID[tr.ID] = tr
			return
		}
		byID[tr.ID] = tr
		order = append(order, tr.ID)
	}
	resTraceByID := make(map[string]entry.ExitTraceItem, len(resTraces))
	for _, tr := range resTraces {
		addTrace(tr)
		if tr.ID != "" {
			resTraceByID[tr.ID] = tr
		}
	}
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		if c.ID != "" {
			chosenIDs[c.ID] = true
		}
	}
	for _, dt := range consolidatedTraces {
		tr := dt.item
		target := dt.coveredBy
		// Follow selection-time deduplication transitively if the carrier was
		// itself folded into another standing item.
		for steps := 0; steps < 8 && target != "" && !chosenIDs[target]; steps++ {
			rt, ok := resTraceByID[target]
			if !ok || rt.Disposition != entry.ExitDispCoveredByStanding || rt.CoveredBy == "" || rt.CoveredBy == target {
				break
			}
			target = rt.CoveredBy
		}
		if chosenIDs[target] {
			tr.Disposition = entry.ExitDispCoveredByStanding
			tr.CoveredBy = target
			if dt.supersededByHard {
				tr.ExcludeReason = entry.ExitReasonSupersededByHard
			} else {
				tr.ExcludeReason = ""
			}
		} else {
			tr.Disposition = entry.ExitDispRecallOnly
			tr.CoveredBy = ""
			tr.ExcludeReason = nucleus4KRecallReason(effOpts.StandingProfile)
		}
		addTrace(tr)
	}
	chosenIdx := newStandingCoverageIndexFromSlice(chosen)
	for _, tr := range preTraces {
		if tr.ExcludeReason == entry.ExitReasonBudgetFull {
			if probe, ok := preProbes[tr.ID]; ok {
				if len(effOpts.Tombstones) > 0 && matchesLineageTombstone(probe, effOpts.Tombstones) {
					tr.Disposition = entry.ExitDispExcluded
					tr.ExcludeReason = entry.ExitReasonDemotedByCounter
				} else if cov, covID := chosenIdx.coveredBy(probe); cov {
					tr.Disposition = entry.ExitDispCoveredByStanding
					tr.CoveredBy = covID
					tr.ExcludeReason = ""
				} else if len(effOpts.HubRulebook) > 0 {
					if matched, rbRef := matchesHubRulebook(probe, effOpts.HubRulebook); matched {
						tr.Disposition = entry.ExitDispCoveredByStanding
						tr.CoveredBy = rbRef
						tr.ExcludeReason = ""
					}
				}
			}
		}
		addTrace(tr)
	}
	for _, e := range deferredImportant {
		if _, exists := byID[e.ID]; exists {
			continue
		}
		if reason := pendingBlockReasons[e.ID]; reason != "" {
			disp := entry.ExitDispExcluded
			if reason == entry.ExitReasonOpsRunbookRecallOnly || reason == entry.ExitReasonSensitiveSceneGated || reason == entry.ExitReasonUntrustedAgentOnly {
				disp = entry.ExitDispRecallOnly
			}
			addTrace(entry.ExitTraceItem{ID: e.ID, Kind: TraceKindEntry, Text: tracePreview(recall.Head(e)), Disposition: disp, ExcludeReason: reason})
			continue
		}
		addTrace(classifyExcludedL0Trace(st, e, chosenIdx, effOpts))
	}

	outTraces := make([]entry.ExitTraceItem, 0, len(order))
	for _, id := range order {
		outTraces = append(outTraces, byID[id])
	}
	return chosen, outTraces
}

func classifyExcludedL0Trace(st *store.State, e *entry.Entry, chosenIdx *standingCoverageIndex, opts CompileOptions) entry.ExitTraceItem {
	kind := TraceKindEntry
	if entry.IsGuardrailExempt(e) {
		kind = TraceKindGuardrail
	}
	preview := tracePreview(recall.Head(e))
	if isSeedHypothesisEntry(e) {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispUIOnly, ExcludeReason: entry.ExitReasonPendingUserConfirm,
		}
	}
	if entry.IsOpsRunbookEntry(e) || e.Facet == entry.Tools {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonOpsRunbookRecallOnly,
		}
	}
	if entry.IsEphemeral(e) || entry.IsAdhocIncidentShell(e) {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispExcluded, ExcludeReason: entry.ExitReasonEphemeralExpired,
		}
	}
	if entry.IsAssistantNote(e.Origin) || entry.IsAssistantReportingScript(e) {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonUntrustedAgentOnly,
		}
	}
	if e.Facet == entry.Persona && st.EntryIsUntrustedAgentOnly(e) {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispExcluded, ExcludeReason: entry.ExitReasonUntrustedAgentOnly,
		}
	}
	if e.Facet == entry.People {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonSensitiveSceneGated,
		}
	}
	if !(entry.IsGuardrailExempt(e) && entry.CanExemptGuardrail(e)) {
		cats, space, _ := Tags(st, e)
		if len(cats) > 0 || (space != "" && !entry.IsWorkMethodFacet(e.Facet)) {
			return entry.ExitTraceItem{
				ID: e.ID, Kind: kind, Text: preview,
				Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonSensitiveSceneGated,
			}
		}
	}
	if cov := entry.CoveredBy(e); cov != "" && coverLive(st, e) {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispCoveredByStanding, CoveredBy: cov,
		}
	}
	rawEvIDs := append([]string{e.ID}, e.Members...)
	if ms := st.MemberSummaryOf(e); ms != nil && len(ms.GrandLineageIDs) > 0 {
		rawEvIDs = append(rawEvIDs, ms.GrandLineageIDs...)
	}
	evIDs := expandLineageIDs(st, rawEvIDs)
	probe := Candidate{
		ID:          e.ID,
		Text:        ResidentText(e),
		LedgerRef:   strings.TrimSpace(e.LedgerRef),
		EvidenceIDs: evIDs,
		CoveredIDs:  evIDs,
	}
	if len(opts.Tombstones) > 0 && matchesLineageTombstone(probe, opts.Tombstones) {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispExcluded, ExcludeReason: entry.ExitReasonDemotedByCounter,
		}
	}
	if cov, covID := chosenIdx.coveredBy(probe); cov {
		return entry.ExitTraceItem{
			ID: e.ID, Kind: kind, Text: preview,
			Disposition: entry.ExitDispCoveredByStanding, CoveredBy: covID,
		}
	}
	if len(opts.HubRulebook) > 0 {
		if matched, rbRef := matchesHubRulebook(probe, opts.HubRulebook); matched {
			return entry.ExitTraceItem{
				ID: e.ID, Kind: kind, Text: preview,
				Disposition: entry.ExitDispCoveredByStanding, CoveredBy: rbRef,
			}
		}
	}
	return entry.ExitTraceItem{
		ID: e.ID, Kind: kind, Text: preview,
		Disposition: entry.ExitDispRecallOnly, ExcludeReason: nucleus4KRecallReason(opts.StandingProfile),
	}
}

type deferredConsolidationTrace struct {
	item             entry.ExitTraceItem
	coveredBy        string
	supersededByHard bool
}

func isPortraitClaimCandidate(c Candidate) bool {
	if c.FromLedger {
		return false
	}
	return c.TraceKind == TraceKindPortraitClaim ||
		strings.HasPrefix(c.ID, "pt-") ||
		c.PortraitSourceKind != ""
}

func canonicalCarrierEligible(c Candidate, unifiedItems map[string]exitline.Item, opts CompileOptions, asOfDay string) bool {
	if strings.TrimSpace(c.ID) == "" {
		return false
	}
	if len(opts.Tombstones) > 0 && matchesLineageTombstone(c, opts.Tombstones) {
		return false
	}
	if len(opts.HubRulebook) > 0 {
		if matched, _ := matchesHubRulebook(c, opts.HubRulebook); matched {
			return false
		}
	}
	if unifiedItems != nil {
		if it, ok := unifiedItems[itemLaneKey(c.ID, c.Bucket)]; ok && it.Reading != nil {
			if isExcludedEverywhereReading(it.Reading, it.Corrections, asOfDay) ||
				isForeignSystemOnlyReading(it.Reading, it.Corrections, asOfDay) {
				return false
			}
		}
	}
	return true
}

func canonicalLedgerCarrierRank(c Candidate) int {
	switch {
	case c.IsConfirmedHard():
		return 5
	case c.IsAutoHard():
		return 4
	case c.Hard:
		return 3
	case c.UserEdited:
		return 2
	case c.UserOwned || c.SeedConfirmed:
		return 2
	default:
		return 1
	}
}

func candidateBackingIDSet(c Candidate) map[string]bool {
	out := make(map[string]bool, len(c.CoveredIDs)+len(c.EvidenceIDs))
	selfBase := baseLineageID(c.ID)
	add := func(ids []string) {
		for _, raw := range ids {
			bid := baseLineageID(raw)
			if bid == "" || bid == selfBase {
				continue
			}
			out[bid] = true
		}
	}
	add(c.CoveredIDs)
	add(c.EvidenceIDs)
	return out
}

// evidenceCoverageRatio returns the fraction of sec's non-empty backing IDs
// that appear in carrier's CoveredIDs/EvidenceIDs.
func evidenceCoverageRatio(sec, carrier Candidate) float64 {
	secIDs := candidateBackingIDSet(sec)
	if len(secIDs) == 0 {
		return 0
	}
	carIDs := candidateBackingIDSet(carrier)
	if len(carIDs) == 0 {
		return 0
	}
	hit := 0
	for id := range secIDs {
		if carIDs[id] {
			hit++
		}
	}
	return float64(hit) / float64(len(secIDs))
}

func candidatesTextSimilarForLineage(a, b Candidate) bool {
	ta := StripStandingTag(a.Text)
	tb := StripStandingTag(b.Text)
	if qa, qb := norm.Q(ta), norm.Q(tb); qa != "" && qa == qb {
		return true
	}
	if numericSignature(a.Text) != numericSignature(b.Text) {
		return false
	}
	if !hotSlotPolarityCompatible(a, b) {
		return false
	}
	if !standingSemanticEntityCompatible(a, b) {
		return false
	}
	ca := newCoverText(ta)
	cb := newCoverText(tb)
	if norm.JaccardSetsAtLeast(ca.strippedSet, cb.strippedSet, sameRule) {
		return true
	}
	if norm.JaccardSetsAtLeast(ca.coreSet, cb.coreSet, sameRule) {
		return true
	}
	return norm.SharedSets(ca.coreSet, cb.coreSet) >= sameCoverageShared &&
		norm.OverlapSets(ca.coreSet, cb.coreSet) >= sameCoverageOverlap
}

func l0MatchesPortraitClaim(e *entry.Entry, c Candidate) bool {
	if e == nil {
		return false
	}
	cText := StripStandingTag(c.Text)
	cCanon := norm.Q(cText)
	for _, raw := range []string{recall.Head(e), e.Text} {
		t := StripStandingTag(raw)
		if q := norm.Q(t); q != "" && q == cCanon {
			return true
		}
		if t != "" && cText != "" && norm.Jaccard(t, cText) >= sameRule {
			return true
		}
	}
	return false
}

type originKey struct {
	key string
	// anchored is true when derived directly from claim text/LedgerRef or a
	// backing L0 that textually matches this claim.
	anchored bool
}

func portraitGuardrailOriginKeys(st *store.State, c Candidate) (staleRefs []originKey, textFPs []originKey) {
	addKey := func(dst *[]originKey, k string, anchored bool) {
		if k == "" {
			return
		}
		for i := range *dst {
			if (*dst)[i].key == k {
				if anchored {
					(*dst)[i].anchored = true
				}
				return
			}
		}
		*dst = append(*dst, originKey{key: k, anchored: anchored})
	}
	addRef := func(raw string, anchored bool) {
		if bid := baseLineageID(raw); bid != "" {
			addKey(&staleRefs, bid, anchored)
		}
	}
	addFP := func(raw string, anchored bool) {
		if q := norm.Q(StripStandingTag(raw)); q != "" && utf8.RuneCountInString(q) >= 8 {
			addKey(&textFPs, q, anchored)
		}
	}
	addRef(c.LedgerRef, true)
	addFP(c.Text, true)
	if st == nil || len(st.Entries) == 0 {
		return staleRefs, textFPs
	}
	// Resolve backing L0 entries. Keys inherited from a backing L0 are marked
	// anchored ONLY when l0MatchesPortraitClaim(e, c) holds; a sole backing L0
	// whose text does not match c is recorded as unanchored and can only form an
	// equivalence class with a claim that IS anchored to that same L0.
	backing := candidateBackingIDSet(c)
	soleBacking := len(backing) == 1
	for bid := range backing {
		e := st.Entries[bid]
		if e == nil {
			continue
		}
		matched := l0MatchesPortraitClaim(e, c)
		if !matched && !soleBacking {
			continue
		}
		addRef(e.LedgerRef, matched)
		addFP(recall.Head(e), matched)
		addFP(e.Text, matched)
	}
	return staleRefs, textFPs
}

// consolidateCanonicalLineageCarriers enforces the Single Canonical Carrier
// invariant before mergeUnifiedCandidates:
//   - Pass 1: Active/hard ledger rules (lr-*/lg-*/lp-*) and explicitly linked
//     portrait claims share one canonical carrier. A UserEdited portrait claim
//     overrides a non-ConfirmedHard, non-UserEdited ledger rule ("user > extension")
//     by taking over as canonical carrier and absorbing the extracted ledger rule;
//     a non-ledger_synced UserOwned/self_statement/SeedConfirmed portrait claim
//     likewise takes over from a non-ConfirmedHard, non-user-sovereign extracted
//     ledger rule. ConfirmedHard ledger rules always take precedence (folding the
//     portrait mirror with superseded_by_hard); when both sides are UserEdited
//     (or both are UserOwned), the ledger carrier remains canonical so one carrier
//     per lineage is emitted. Evidence-overlap fallback without an explicit
//     LedgerRef never applies to self_statement or user_edited claims and requires
//     >= 80% backing coverage plus text, polarity, and entity compatibility.
//   - Pass 1.5: Surviving guardrail portrait claims sharing a stale LedgerRef
//     or backing L0 text fingerprint collapse into one canonical equivalence-class
//     carrier ONLY when at least one side's key is text-anchored to the backing L0
//     (never merging two unrelated guardrails that merely share one unanchored L0);
//     UserEdited/UserOwned/self_statement claims require exact canonical wording
//     or candidatesTextSimilarForLineage before being absorbed.
//   - Pass 2: Surviving standalone portrait claims absorb their backing
//     non-pinned L0 entries.
//
// attachShortFallback records sec on dst.FallbackShort when sec is a strictly
// shorter valid user-sovereign/confirmed carrier from the same canonical lineage.
// When dst exceeds tight standing budgets, the allocator can fall back to
// dst.FallbackShort while leaving the full long carrier in dynamic recall.
func attachShortFallback(dst *Candidate, sec Candidate) {
	if dst == nil || strings.TrimSpace(sec.Text) == "" {
		return
	}
	if !(sec.UserOwned || sec.SeedConfirmed || sec.UserEdited || sec.IsConfirmedHard() || entry.HasConfirmedBy(sec.ConfirmedBy)) {
		return
	}
	if len(sec.Text) >= len(dst.Text) {
		return
	}
	if dst.FallbackShort != nil && len(dst.FallbackShort.Text) <= len(sec.Text) {
		return
	}
	cp := sec
	cp.FallbackShort = nil
	dst.FallbackShort = &cp
}

// Deferred traces are resolved transitively through reverse-absorptions and
// emitted as covered_by_standing only when the final winning carrier enters the
// standing set.
func consolidateCanonicalLineageCarriers(
	st *store.State,
	cands []Candidate,
	unifiedItems map[string]exitline.Item,
	opts CompileOptions,
	asOfDay string,
) ([]Candidate, []deferredConsolidationTrace) {
	if len(cands) < 2 {
		return cands, nil
	}

	var ledgerIdx []int
	for i := range cands {
		c := cands[i]
		if !c.FromLedger || c.Bucket == BucketHot {
			continue
		}
		activeStatus := c.LedgerStatus == entry.LedgerStatusHard || c.LedgerStatus == entry.LedgerStatusActive || c.Hard
		if !activeStatus {
			continue
		}
		if !canonicalCarrierEligible(c, unifiedItems, opts, asOfDay) {
			continue
		}
		ledgerIdx = append(ledgerIdx, i)
	}
	sort.SliceStable(ledgerIdx, func(i, j int) bool {
		a, b := cands[ledgerIdx[i]], cands[ledgerIdx[j]]
		ra, rb := canonicalLedgerCarrierRank(a), canonicalLedgerCarrierRank(b)
		if ra != rb {
			return ra > rb
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.ID < b.ID
	})

	ledgerByID := make(map[string]int, len(ledgerIdx))
	ledgerByCovered := make(map[string]int, len(ledgerIdx)*2)
	ledgerIndicesByCovered := make(map[string][]int, len(ledgerIdx)*2)
	for _, idx := range ledgerIdx {
		c := cands[idx]
		if bid := baseLineageID(c.ID); bid != "" {
			if _, exists := ledgerByID[bid]; !exists {
				ledgerByID[bid] = idx
			}
		}
		recordCov := func(ids []string) {
			for _, raw := range ids {
				if bid := baseLineageID(raw); bid != "" {
					if _, exists := ledgerByCovered[bid]; !exists {
						ledgerByCovered[bid] = idx
					}
					if !slices.Contains(ledgerIndicesByCovered[bid], idx) {
						ledgerIndicesByCovered[bid] = append(ledgerIndicesByCovered[bid], idx)
					}
				}
			}
		}
		recordCov(c.CoveredIDs)
		recordCov(c.EvidenceIDs)
	}

	absorbedByIdx := make([]int, len(cands))
	for i := range absorbedByIdx {
		absorbedByIdx[i] = -1
	}
	absorbedSupersededHard := make([]bool, len(cands))
	reversedTo := make(map[int]int) // ledgerIdx -> user portraitIdx when user wording takes over
	mergeInto := func(canonIdx int, sec Candidate) {
		canonID := cands[canonIdx].ID
		extraIDs := make([]string, 0, 1+len(sec.CoveredIDs)+len(sec.EvidenceIDs))
		if sec.ID != "" {
			extraIDs = append(extraIDs, sec.ID)
		}
		extraIDs = append(extraIDs, sec.CoveredIDs...)
		extraIDs = append(extraIDs, sec.EvidenceIDs...)
		applyTo := func(dst *Candidate) {
			dst.CoveredIDs = mergeUniqueStrings(dst.CoveredIDs, extraIDs)
			dst.EvidenceIDs = mergeUniqueStrings(dst.EvidenceIDs, extraIDs)
			dst.Subjects = mergeUniqueStrings(dst.Subjects, sec.Subjects)
			attachShortFallback(dst, sec)
			if sec.FallbackShort != nil {
				attachShortFallback(dst, *sec.FallbackShort)
			}
		}
		applyTo(&cands[canonIdx])
		for k := range cands {
			if k != canonIdx && cands[k].ID == canonID {
				applyTo(&cands[k])
			}
		}
	}

	resolveCarrier := func(idx int) int {
		cur := idx
		for steps := 0; steps < len(cands); steps++ {
			if target, ok := reversedTo[cur]; ok && target >= 0 && target != cur {
				cur = target
				continue
			}
			if next := absorbedByIdx[cur]; next >= 0 && next != cur {
				cur = next
				continue
			}
			break
		}
		return cur
	}

	// Pass 1: Active/hard ledger rules and explicitly linked portrait claims / L0 entries.
	if len(ledgerIdx) > 0 {
		// Pass 1a: Portrait claims linked to ledger rules (including UserEdited and
		// UserOwned/self_statement reverse-absorption over extracted ledger rules).
		for j := range cands {
			if absorbedByIdx[j] >= 0 {
				continue
			}
			sec := cands[j]
			if sec.ID == "" || sec.FromLedger || !isPortraitClaimCandidate(sec) {
				continue
			}
			explicitLedgerIdx := -1
			if ref := baseLineageID(sec.LedgerRef); ref != "" {
				if idx, ok := ledgerByID[ref]; ok {
					explicitLedgerIdx = idx
				}
			}
			if explicitLedgerIdx < 0 {
				for _, raw := range sec.CoveredIDs {
					if idx, ok := ledgerByID[baseLineageID(raw)]; ok {
						explicitLedgerIdx = idx
						break
					}
				}
			}
			if explicitLedgerIdx < 0 {
				for _, raw := range sec.EvidenceIDs {
					if idx, ok := ledgerByID[baseLineageID(raw)]; ok {
						explicitLedgerIdx = idx
						break
					}
				}
			}
			if explicitLedgerIdx >= 0 {
				canonIdx := resolveCarrier(explicitLedgerIdx)
				carrier := cands[canonIdx]
				if carrier.ID == sec.ID {
					continue
				}
				// UserEdited portrait wording overrides non-ConfirmedHard, non-UserEdited
				// ledger rules; UserOwned/self_statement/SeedConfirmed non-mirror portrait
				// claims override non-ConfirmedHard, non-user-sovereign extracted ledger rules.
				userEditedTakeover := sec.UserEdited &&
					carrier.FromLedger && !carrier.IsConfirmedHard() && !carrier.UserEdited
				userOwnedTakeover := (sec.UserOwned || sec.SeedConfirmed) &&
					sec.PortraitSourceKind != "ledger_synced" &&
					carrier.FromLedger && !carrier.IsConfirmedHard() &&
					!carrier.UserEdited && !carrier.UserOwned && !carrier.SeedConfirmed
				if (userEditedTakeover || userOwnedTakeover) &&
					canonicalCarrierEligible(sec, unifiedItems, opts, asOfDay) {
					absorbedByIdx[canonIdx] = j
					reversedTo[canonIdx] = j
					mergeInto(j, carrier)
					continue
				}
				// Otherwise, ConfirmedHard takes precedence (superseded_by_hard), or both
				// sides are user-authored/user-edited for the same lineage and the ledger
				// carrier stays canonical so one carrier per lineage is emitted.
				absorbedByIdx[j] = canonIdx
				if carrier.IsConfirmedHard() {
					absorbedSupersededHard[j] = true
				}
				mergeInto(canonIdx, sec)
				continue
			}

			// Evidence-overlap fallback: NEVER applies to self_statement / user_edited claims;
			// requires >= 80% backing evidence coverage AND text/polarity/entity compatibility.
			if sec.UserEdited || sec.PortraitSourceKind == "self_statement" || sec.PortraitSourceKind == "user_edited" {
				continue
			}
			if sec.PortraitSourceKind != "ledger_synced" && isUserSovereignStanding(sec) {
				continue
			}
			if sec.PortraitSourceKind != "ledger_synced" && sec.Bucket != BucketGuardrail && !sec.GuardrailExempt {
				continue
			}
			secBacking := candidateBackingIDSet(sec)
			if len(secBacking) == 0 {
				continue
			}
			checkedCarriers := map[int]bool{}
			matchedIdx := -1
			for bid := range secBacking {
				for _, lidx := range ledgerIndicesByCovered[bid] {
					cidx := resolveCarrier(lidx)
					if checkedCarriers[cidx] || absorbedByIdx[cidx] >= 0 {
						continue
					}
					checkedCarriers[cidx] = true
					carrier := cands[cidx]
					if carrier.ID == sec.ID {
						continue
					}
					if sec.PortraitSourceKind != "ledger_synced" &&
						carrier.Bucket != BucketGuardrail && !carrier.GuardrailExempt {
						continue
					}
					if evidenceCoverageRatio(sec, carrier) < 0.80 {
						continue
					}
					if !candidatesTextSimilarForLineage(sec, carrier) {
						continue
					}
					matchedIdx = cidx
					break
				}
				if matchedIdx >= 0 {
					break
				}
			}
			if matchedIdx >= 0 {
				absorbedByIdx[j] = matchedIdx
				if cands[matchedIdx].IsConfirmedHard() {
					absorbedSupersededHard[j] = true
				}
				mergeInto(matchedIdx, sec)
			}
		}

		// Pass 1b: Covered L0 entries (including high-priority seed entries) fold into
		// their canonical ledger (or reverse-absorbed user portrait) carrier.
		for j := range cands {
			if absorbedByIdx[j] >= 0 {
				continue
			}
			sec := cands[j]
			if sec.ID == "" || sec.FromLedger || sec.L1 || sec.Pending || isPortraitClaimCandidate(sec) {
				continue
			}
			rawIdx := -1
			if ref := baseLineageID(sec.LedgerRef); ref != "" {
				if idx, ok := ledgerByID[ref]; ok {
					rawIdx = idx
				}
			}
			if rawIdx < 0 {
				if idx, ok := ledgerByCovered[baseLineageID(sec.ID)]; ok {
					rawIdx = idx
				}
			}
			if rawIdx < 0 {
				continue
			}
			canonIdx := resolveCarrier(rawIdx)
			if cands[canonIdx].ID == sec.ID {
				continue
			}
			if sec.Pinned && !cands[canonIdx].IsConfirmedHard() {
				continue
			}
			absorbedByIdx[j] = canonIdx
			if cands[canonIdx].IsConfirmedHard() {
				absorbedSupersededHard[j] = true
			}
			mergeInto(canonIdx, sec)
		}
	}

	// Pass 1.5: Collapse same-origin guardrail portrait twins via stale LedgerRef
	// or backing L0 text fingerprint equivalence classes ONLY when at least one
	// side is text-anchored to that backing L0 (preventing false merges of two
	// unrelated guardrails sharing one sole backing L0), while preserving
	// UserEdited/UserOwned/self_statement protection.
	var guardPortraitIdx []int
	for i := range cands {
		if absorbedByIdx[i] >= 0 {
			continue
		}
		c := cands[i]
		if !isPortraitClaimCandidate(c) || (c.Bucket != BucketGuardrail && !c.GuardrailExempt) {
			continue
		}
		if !canonicalCarrierEligible(c, unifiedItems, opts, asOfDay) {
			continue
		}
		guardPortraitIdx = append(guardPortraitIdx, i)
	}
	if len(guardPortraitIdx) > 1 {
		type originEntry struct {
			idx      int
			anchored bool
		}
		sort.SliceStable(guardPortraitIdx, func(i, j int) bool {
			a, b := cands[guardPortraitIdx[i]], cands[guardPortraitIdx[j]]
			if a.UserEdited != b.UserEdited {
				return a.UserEdited
			}
			if a.SeedConfirmed != b.SeedConfirmed {
				return a.SeedConfirmed
			}
			if a.UserOwned != b.UserOwned {
				return a.UserOwned
			}
			if a.Score != b.Score {
				return a.Score > b.Score
			}
			if a.Days != b.Days {
				return a.Days > b.Days
			}
			return a.ID < b.ID
		})
		byStaleRef := make(map[string]originEntry, len(guardPortraitIdx))
		byTextFP := make(map[string]originEntry, len(guardPortraitIdx)*2)
		for _, idx := range guardPortraitIdx {
			c := cands[idx]
			staleRefs, textFPs := portraitGuardrailOriginKeys(st, c)
			winnerIdx := -1
			for _, ref := range staleRefs {
				if w, ok := byStaleRef[ref.key]; ok && w.idx != idx && absorbedByIdx[w.idx] < 0 {
					// At least one side must be text-anchored to the backing L0 / explicit LedgerRef.
					if w.anchored || ref.anchored {
						winnerIdx = w.idx
						break
					}
				}
			}
			if winnerIdx < 0 {
				for _, fp := range textFPs {
					if w, ok := byTextFP[fp.key]; ok && w.idx != idx && absorbedByIdx[w.idx] < 0 {
						if w.anchored || fp.anchored {
							winnerIdx = w.idx
							break
						}
					}
				}
			}
			if winnerIdx >= 0 {
				winner := cands[winnerIdx]
				sameCanon := norm.Q(StripStandingTag(c.Text)) != "" &&
					norm.Q(StripStandingTag(c.Text)) == norm.Q(StripStandingTag(winner.Text))
				// Protect UserEdited / UserOwned / self_statement / SeedConfirmed claims
				// from being absorbed without exact canonical wording or lineage text similarity.
				userProtected := c.UserEdited || c.UserOwned || c.SeedConfirmed || c.PortraitSourceKind == "self_statement"
				userGuardOK := !userProtected || sameCanon || (!c.UserEdited && candidatesTextSimilarForLineage(c, winner))
				if userGuardOK &&
					numericSignature(c.Text) == numericSignature(winner.Text) &&
					hotSlotPolarityCompatible(c, winner) &&
					normalizeStandingScope(c.Scope) == normalizeStandingScope(winner.Scope) &&
					slices.Equal(candidateProjectScopes(c), candidateProjectScopes(winner)) {
					absorbedByIdx[idx] = winnerIdx
					mergeInto(winnerIdx, c)
					for _, ref := range staleRefs {
						if prev, exists := byStaleRef[ref.key]; !exists {
							byStaleRef[ref.key] = originEntry{idx: winnerIdx, anchored: ref.anchored}
						} else if ref.anchored && !prev.anchored {
							prev.anchored = true
							byStaleRef[ref.key] = prev
						}
					}
					for _, fp := range textFPs {
						if prev, exists := byTextFP[fp.key]; !exists {
							byTextFP[fp.key] = originEntry{idx: winnerIdx, anchored: fp.anchored}
						} else if fp.anchored && !prev.anchored {
							prev.anchored = true
							byTextFP[fp.key] = prev
						}
					}
					continue
				}
			}
			for _, ref := range staleRefs {
				if prev, exists := byStaleRef[ref.key]; !exists {
					byStaleRef[ref.key] = originEntry{idx: idx, anchored: ref.anchored}
				} else if ref.anchored && !prev.anchored {
					byStaleRef[ref.key] = originEntry{idx: idx, anchored: true}
				}
			}
			for _, fp := range textFPs {
				if prev, exists := byTextFP[fp.key]; !exists {
					byTextFP[fp.key] = originEntry{idx: idx, anchored: fp.anchored}
				} else if fp.anchored && !prev.anchored {
					byTextFP[fp.key] = originEntry{idx: idx, anchored: true}
				}
			}
		}
	}

	// Pass 2: Surviving standalone portrait claims (e.g. self_statement) act as
	// canonical carriers and absorb their backing non-pinned L0 entries.
	var portraitIdx []int
	for i := range cands {
		if absorbedByIdx[i] >= 0 {
			continue
		}
		c := cands[i]
		if !isPortraitClaimCandidate(c) {
			continue
		}
		if !canonicalCarrierEligible(c, unifiedItems, opts, asOfDay) {
			continue
		}
		portraitIdx = append(portraitIdx, i)
	}
	if len(portraitIdx) > 0 {
		sort.SliceStable(portraitIdx, func(i, j int) bool {
			a, b := cands[portraitIdx[i]], cands[portraitIdx[j]]
			if a.Score != b.Score {
				return a.Score > b.Score
			}
			return a.ID < b.ID
		})
		portraitByBacking := make(map[string]int, len(portraitIdx)*2)
		for _, idx := range portraitIdx {
			c := cands[idx]
			for _, raw := range c.CoveredIDs {
				if bid := baseLineageID(raw); bid != "" {
					if _, exists := portraitByBacking[bid]; !exists {
						portraitByBacking[bid] = idx
					}
				}
			}
			for _, raw := range c.EvidenceIDs {
				if bid := baseLineageID(raw); bid != "" {
					if _, exists := portraitByBacking[bid]; !exists {
						portraitByBacking[bid] = idx
					}
				}
			}
		}
		for j := range cands {
			if absorbedByIdx[j] >= 0 {
				continue
			}
			sec := cands[j]
			if sec.ID == "" || sec.L1 || sec.FromLedger || sec.Pinned {
				continue
			}
			ptIdx, ok := portraitByBacking[baseLineageID(sec.ID)]
			if !ok || cands[ptIdx].ID == sec.ID {
				continue
			}
			pt := cands[ptIdx]
			compat := pt.Bucket == sec.Bucket ||
				(pt.Bucket == BucketGuardrail && (sec.Bucket == BucketGuardrail || sec.Bucket == BucketContract))
			if !compat {
				continue
			}
			absorbedByIdx[j] = ptIdx
			mergeInto(ptIdx, sec)
		}
	}

	anyAbsorbed := false
	for _, cidx := range absorbedByIdx {
		if cidx >= 0 {
			anyAbsorbed = true
			break
		}
	}
	if !anyAbsorbed {
		return cands, nil
	}

	out := make([]Candidate, 0, len(cands))
	var deferred []deferredConsolidationTrace
	traced := make(map[string]bool)
	for j, sec := range cands {
		if rawTarget := absorbedByIdx[j]; rawTarget >= 0 {
			finalIdx := resolveCarrier(rawTarget)
			cid := cands[finalIdx].ID
			if unifiedItems != nil {
				delete(unifiedItems, itemLaneKey(sec.ID, sec.Bucket))
			}
			if sec.ID != "" && !traced[sec.ID] {
				traced[sec.ID] = true
				kind := sec.TraceKind
				if kind == "" {
					switch {
					case sec.Bucket == BucketGuardrail || sec.GuardrailExempt:
						kind = TraceKindGuardrail
					case sec.FromLedger:
						kind = TraceKindLedgerRule
					default:
						kind = TraceKindEntry
					}
				}
				item := entry.ExitTraceItem{
					ID:   sec.ID,
					Kind: kind,
					Text: tracePreview(sec.Text),
				}
				deferred = append(deferred, deferredConsolidationTrace{
					item:             item,
					coveredBy:        cid,
					supersededByHard: absorbedSupersededHard[j] || cands[finalIdx].IsConfirmedHard(),
				})
			}
			continue
		}
		out = append(out, sec)
	}
	return out, deferred
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	seen := make(map[string]bool, len(a)+len(b))
	for _, s := range a {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range b {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func ledgerItemMatchesTombstone(r entry.ResidentLedgerItem, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 {
		return false
	}
	id := strings.TrimSpace(r.ID)
	if r.IsConfirmedHard() {
		for _, ts := range tombstones {
			if id != "" && entry.TombstoneBlocksConfirmedHard(ts, id) {
				return true
			}
		}
		return false
	}
	fp1 := norm.Q(StripStandingTag(r.EffectiveText()))
	fp2 := norm.Q(StripStandingTag(r.Text))
	for _, ts := range tombstones {
		if ts.MatchesLineage(id, r.CoveredIDs) {
			return true
		}
		if tfp := norm.Q(ts.TextFingerprint); tfp != "" && (tfp == fp1 || tfp == fp2) {
			return true
		}
	}
	return false
}

func buildNonTombstonedSupersededSet(items []entry.ResidentLedgerItem, tombstones []entry.LineageTombstone) map[string]bool {
	if len(items) == 0 {
		return nil
	}
	if len(tombstones) == 0 {
		return entry.BuildSupersededRuleSet(items)
	}
	live := make([]entry.ResidentLedgerItem, 0, len(items))
	for _, it := range items {
		if ledgerItemMatchesTombstone(it, tombstones) {
			continue
		}
		live = append(live, it)
	}
	return entry.BuildSupersededRuleSet(live)
}

// reconcileLedgerItemsForTombstones removes tombstoned ledger items and, when a
// conflict winner is removed, recomputes supersession and ordinary standing
// eligibility on the surviving items so pool/standing projections stay aligned
// with compileStandingWithOptions.
func reconcileLedgerItemsForTombstones(items []entry.ResidentLedgerItem, tombstones []entry.LineageTombstone) []entry.ResidentLedgerItem {
	if len(items) == 0 || len(tombstones) == 0 {
		return items
	}
	out := make([]entry.ResidentLedgerItem, 0, len(items))
	removedWinner := false
	for _, it := range items {
		if ledgerItemMatchesTombstone(it, tombstones) {
			if len(it.AllSupersededRuleIDs()) > 0 {
				removedWinner = true
			}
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
	return out
}
