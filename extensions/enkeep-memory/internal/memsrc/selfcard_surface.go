package memsrc

// Self-card and atlas consumption surface and exit gate. CompileSelfCardSurface is
// the single deterministic assembly of the frozen first block from three
// already-computed pure projections:
//
//   - SelfCard  : BuildSelfCard over settle.Decision per projected core slot;
//   - Atlas     : BuildAtlasMap over the value-free library skeleton;
//   - CoreRules : the SelectCore15 output (<=15 rules, 1600 B segment).
//
// The assembled wire Entries carry the locked rank order self card (1000..989)
// > core nucleus (988..974) > atlas (973 downward), all Standing=true, and the
// whole surface is capped by construction at well under the 8192 B outer
// limit. RunExitGate evaluates the four deterministic hard checks on the
// compiled surface. pageWithSelfCardSurface is the memory.entries page path used only when
// the app passes a compiled SelfCardSurface on Params; a nil surface keeps the legacy
// path byte-identical.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Self-card and atlas rank bands (see selfcard.go / atlas.go for the top bands).
const (
	// SurfaceCoreRankBase starts the core-nucleus band at 988 (15 lines -> 988..974).
	SurfaceCoreRankBase = 988

	// Gate limits (locked thresholds).
	GateResidentBytesLimit = 8192
	GateResidentRulesLimit = Core15MaxRules // 15
	GateAtlasLeakLimit     = 0
	GateSelfCardLabelLimit = 0
	GateFailureDetailsMax  = 50
)

// Segment identifiers used in reports/tests.
const (
	SurfaceSegmentSelfCard = "selfcard"
	SurfaceSegmentCore     = "core"
	SurfaceSegmentAtlas    = "atlas"
)

// CoreSlotValue is one adjudicated confirmed current core-slot value and its
// bare slot name; it forms the leak-defense set with provenance for reports.
type CoreSlotValue struct {
	Slot  string `json:"slot"`
	Value string `json:"value"`
}

// SelfCardSurface is the compiled self-card and atlas first block.
type SelfCardSurface struct {
	AsOf       string          `json:"as_of"`
	Lang       string          `json:"lang"`
	SelfCard   *SelfCard       `json:"selfcard"`
	Atlas      *AtlasMap       `json:"atlas"`
	CoreRules  []Candidate     `json:"core_rules,omitempty"`
	CoreValues []CoreSlotValue `json:"core_values"`
	Entries    []Entry         `json:"entries"`
	// SegmentBytes is the wire measure per segment: selfcard, core, atlas.
	SegmentBytes  [3]int `json:"segment_bytes"`
	ResidentBytes int    `json:"resident_bytes"`
	CoreSig       string `json:"core_sig"`
	SurfaceHash   string `json:"surface_hash"`
}

// SurfaceCompileInput is the assembly input. The adapter runs settlement and the
// core15 compiler; this type stays data-only so the surface is pure.
type SurfaceCompileInput struct {
	AsOfDay        string
	Lang           string
	SlotInputs     []SelfCardSlotInput
	Atlas          AtlasInput
	CoreCandidates []Candidate
}

// CompileSelfCardSurface assembles the self-card and atlas first block. It never performs I/O.
func CompileSelfCardSurface(in SurfaceCompileInput) *SelfCardSurface {
	lang := strings.TrimSpace(in.Lang)
	if lang == "" {
		lang = "en"
	}
	card := BuildSelfCard(in.SlotInputs, lang)

	// The leak-defense set is EVERY confirmed current core value regardless of Era
	// (all 15 rows, including non-projected sensitive family slots and history-era
	// fills), so neither live nor history-filled core values can leak into the
	// atlas directory. Self-card display and freeze signatures separately exclude
	// history-era fills via confirmedCurrents.
	coreValues := make([]CoreSlotValue, 0, len(in.SlotInputs))
	atlasValues := make([]string, 0, len(in.SlotInputs))
	seen := map[string]bool{}
	for _, si := range in.SlotInputs {
		bare := strings.ToLower(strings.TrimSpace(settle.StripNamespace(si.Spec.Slot)))
		for _, cv := range si.Decision.Current {
			if !cv.Confirmed {
				continue
			}
			v := strings.TrimSpace(cv.Value)
			if v == "" {
				continue
			}
			key := bare + "\x00" + strings.ToLower(v)
			if seen[key] {
				continue
			}
			seen[key] = true
			coreValues = append(coreValues, CoreSlotValue{Slot: bare, Value: v})
			atlasValues = append(atlasValues, v)
		}
	}

	atlasIn := in.Atlas
	atlasIn.Lang = lang
	atlasIn.SlotValues = atlasValues
	atlas := BuildAtlasMap(atlasIn)

	coreRules := append([]Candidate(nil), in.CoreCandidates...)
	coreEntries := make([]Entry, 0, len(coreRules))
	for i, c := range coreRules {
		text := strings.TrimSpace(c.Text)
		if text == "" {
			continue
		}
		coreEntries = append(coreEntries, Entry{
			ID:       c.ID,
			Text:     text,
			Facet:    c.Facet,
			Status:   "active",
			Standing: true,
			Rank:     SurfaceCoreRankBase - i,
			Subjects: Core15WeldSubjects(c.Subjects, c.AnchorTerms),
		})
	}

	selfEntries := make([]Entry, 0, len(card.Lines))
	for _, l := range card.Lines {
		selfEntries = append(selfEntries, Entry{
			ID:          "w2:selfcard:" + l.Slot,
			Text:        l.Text,
			Facet:       string(entry.Persona),
			Status:      "active",
			Standing:    true,
			Rank:        l.Rank,
			PrivacyTier: entry.PrivacyWorkOrGeneral,
		})
	}

	atlasEntries := make([]Entry, 0, len(atlas.Lines))
	for i, l := range atlas.Lines {
		atlasEntries = append(atlasEntries, Entry{
			ID:          fmt.Sprintf("w2:atlas:%s:%02d", l.Section, i),
			Text:        l.Text,
			Facet:       "overview",
			Status:      "active",
			Standing:    true,
			Rank:        AtlasRankBase - i,
			PrivacyTier: entry.PrivacyWorkOrGeneral,
		})
	}

	entries := make([]Entry, 0, len(selfEntries)+len(coreEntries)+len(atlasEntries))
	entries = append(entries, selfEntries...)
	entries = append(entries, coreEntries...)
	entries = append(entries, atlasEntries...)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Rank > entries[j].Rank })
	// Deterministic outer 8192 B backstop. The per-segment caps
	// (self 1200, core 1600 via SelectCore15, atlas 4096) already keep the
	// normal assembly under the limit; this trims lowest-priority tails if a
	// future input ever exceeds the outer cap: atlas non-tool rows first
	// (the two data-guide lines are preserved), then core tail rows.
	entries = enforceSurfaceOuterCap(entries)

	var seg [3]int
	total := 0
	for _, e := range entries {
		sz := len(e.Text) + residentOverhead
		total += sz
		switch {
		case strings.HasPrefix(e.ID, "w2:selfcard:"):
			seg[0] += sz
		case strings.HasPrefix(e.ID, "w2:atlas:"):
			seg[2] += sz
		default:
			seg[1] += sz
		}
	}

	surf := &SelfCardSurface{
		AsOf:          strings.TrimSpace(in.AsOfDay),
		Lang:          lang,
		SelfCard:      &card,
		Atlas:         atlas,
		CoreRules:     coreRules,
		CoreValues:    coreValues,
		Entries:       entries,
		SegmentBytes:  seg,
		ResidentBytes: total,
		CoreSig:       CoreSlotSignature(in.SlotInputs),
	}
	surf.SurfaceHash = hashSelfCardSurface(surf)
	return surf
}

// selfCardAtlasEntrySection parses the section tag from an atlas entry ID of the
// form "w2:atlas:<section>:<nn>".
func selfCardAtlasEntrySection(id string) string {
	rest, ok := strings.CutPrefix(id, "w2:atlas:")
	if !ok {
		return ""
	}
	section, _, _ := strings.Cut(rest, ":")
	return section
}

// enforceSurfaceOuterCap trims rank-sorted surface entries from the lowest-priority tail
// until the wire measure is at most GateResidentBytesLimit. Removal order:
// atlas non-tool rows (newest/lowest atlas ranks first), then core rows, then
// any remaining atlas rows (including the two tool guides), then self-card
// rows as a last resort. It never removes an entry while the total already
// fits.
func enforceSurfaceOuterCap(entries []Entry) []Entry {
	wire := func(es []Entry) int {
		n := 0
		for _, e := range es {
			n += len(e.Text) + residentOverhead
		}
		return n
	}
	for wire(entries) > GateResidentBytesLimit && len(entries) > 0 {
		idx := -1
		// 1. Last atlas entry that is not a tool-guide line.
		for i := len(entries) - 1; i >= 0; i-- {
			id := entries[i].ID
			if strings.HasPrefix(id, "w2:atlas:") && selfCardAtlasEntrySection(id) != "tools" {
				idx = i
				break
			}
		}
		// 2. Last core entry (core IDs are raw rule/entry ids without the w2: prefix).
		if idx < 0 {
			for i := len(entries) - 1; i >= 0; i-- {
				if !strings.HasPrefix(entries[i].ID, "w2:") {
					idx = i
					break
				}
			}
		}
		// 3. Any remaining tail entry (atlas tools, then self card).
		if idx < 0 {
			idx = len(entries) - 1
		}
		entries = append(entries[:idx], entries[idx+1:]...)
	}
	return entries
}

// hashSelfCardSurface fingerprints the emitted wire entries (id + text + rank).
func hashSelfCardSurface(s *SelfCardSurface) string {
	h := sha256.New()
	for _, e := range s.Entries {
		h.Write([]byte(e.ID))
		h.Write([]byte{0})
		h.Write([]byte(e.Text))
		h.Write([]byte{0})
		fmt.Fprintf(h, "%d", e.Rank)
		h.Write([]byte{0xff})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// GateCheck is one deterministic hard check result.
type GateCheck struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Pass     bool     `json:"pass"`
	Limit    int      `json:"limit"`
	Actual   int      `json:"actual"`
	Message  string   `json:"message,omitempty"`
	Failures []string `json:"failures,omitempty"`
}

// ExitGateReport is the structured exit-gate audit result. Pass is true iff all
// four hard checks pass.
type ExitGateReport struct {
	Schema               string      `json:"schema"`
	AsOf                 string      `json:"as_of"`
	Pass                 bool        `json:"pass"`
	ClaimsRead           string      `json:"claims_read,omitempty"`
	ClaimsReadSource     string      `json:"claims_read_source,omitempty"`
	ResidentBytes        int         `json:"resident_bytes"`
	ResidentBytesLimit   int         `json:"resident_bytes_limit"`
	ResidentRuleCount    int         `json:"resident_rule_count"`
	ResidentRuleLimit    int         `json:"resident_rule_limit"`
	AtlasLineCount       int         `json:"atlas_line_count"`
	AtlasBytes           int         `json:"atlas_bytes"`
	MapSlotValueLeaks    int         `json:"map_slot_value_leaks"`
	SelfCardLineCount    int         `json:"selfcard_line_count"`
	SelfCardLabelMissing int         `json:"selfcard_label_missing"`
	Checks               []GateCheck `json:"checks"`
}

// scanCoreValueLeaks scans atlas lines against the named core values and
// attaches the slot name to each hit.
func scanCoreValueLeaks(atlas *AtlasMap, cvs []CoreSlotValue) []LeakHit {
	var hits []LeakHit
	for i, ln := range atlas.Lines {
		for _, cv := range cvs {
			if slotMatcher(ln.Text, cv.Value) {
				hits = append(hits, LeakHit{Line: i, Section: ln.Section, Slot: cv.Slot, Value: cv.Value, Match: cv.Value})
			}
		}
	}
	return hits
}

func capFailureDetails(in []string) []string {
	if len(in) <= GateFailureDetailsMax {
		return in
	}
	out := append([]string(nil), in[:GateFailureDetailsMax]...)
	out = append(out, fmt.Sprintf("…(%d more)", len(in)-GateFailureDetailsMax))
	return out
}

// RunExitGate evaluates the four deterministic hard checks against a
// compiled self-card and atlas surface:
//  1. total resident bytes <= 8192;
//  2. resident rule count <= 15;
//  3. atlas substring leaks of any core slot current value == 0;
//  4. every self-card line carries qual and source label (missing == 0).
func RunExitGate(surf *SelfCardSurface) ExitGateReport {
	rep := ExitGateReport{
		Schema:             "enkeep-exit-gate/1",
		AsOf:               surf.AsOf,
		ResidentBytes:      surf.ResidentBytes,
		ResidentBytesLimit: GateResidentBytesLimit,
		ResidentRuleCount:  len(surf.CoreRules),
		ResidentRuleLimit:  GateResidentRulesLimit,
		AtlasLineCount:     len(surf.Atlas.Lines),
		AtlasBytes:         surf.Atlas.Bytes,
		SelfCardLineCount:  len(surf.SelfCard.Lines),
		Checks:             []GateCheck{},
	}

	// Check 1: total resident bytes.
	bc := GateCheck{ID: "resident_bytes", Name: "resident total bytes <= 8192", Limit: GateResidentBytesLimit, Actual: surf.ResidentBytes}
	if surf.ResidentBytes <= GateResidentBytesLimit {
		bc.Pass = true
		bc.Message = fmt.Sprintf("selfcard %d B + core %d B + atlas %d B = %d B",
			surf.SegmentBytes[0], surf.SegmentBytes[1], surf.SegmentBytes[2], surf.ResidentBytes)
	} else {
		bc.Failures = []string{fmt.Sprintf("resident total %d B exceeds %d B (selfcard=%d core=%d atlas=%d)",
			surf.ResidentBytes, GateResidentBytesLimit, surf.SegmentBytes[0], surf.SegmentBytes[1], surf.SegmentBytes[2])}
	}
	rep.Checks = append(rep.Checks, bc)

	// Check 2: resident rule count.
	rc := GateCheck{ID: "resident_rules", Name: "resident rule count <= 15", Limit: GateResidentRulesLimit, Actual: len(surf.CoreRules)}
	if len(surf.CoreRules) <= GateResidentRulesLimit {
		rc.Pass = true
	} else {
		details := make([]string, 0, len(surf.CoreRules))
		for _, c := range surf.CoreRules {
			details = append(details, c.ID)
		}
		rc.Failures = capFailureDetails(append([]string{fmt.Sprintf("resident rule count %d exceeds cap %d", len(surf.CoreRules), GateResidentRulesLimit)}, details...))
	}
	rep.Checks = append(rep.Checks, rc)

	// Check 3: atlas slot-value leaks.
	leaks := scanCoreValueLeaks(surf.Atlas, surf.CoreValues)
	rep.MapSlotValueLeaks = len(leaks)
	lc := GateCheck{ID: "atlas_slot_leaks", Name: "atlas substring leaks of core slot values == 0", Limit: GateAtlasLeakLimit, Actual: len(leaks)}
	if len(leaks) == 0 {
		lc.Pass = true
	} else {
		details := make([]string, 0, len(leaks))
		for _, h := range leaks {
			details = append(details, fmt.Sprintf("line %d [%s] leaks core slot %q value %q", h.Line, h.Section, h.Slot, truncateGateDetail(h.Match, 40)))
		}
		lc.Failures = capFailureDetails(details)
	}
	rep.Checks = append(rep.Checks, lc)

	// Check 4: self-card qual + source labels.
	missing := 0
	var details []string
	for _, l := range surf.SelfCard.Lines {
		var absent []string
		if strings.TrimSpace(l.Qual) == "" {
			absent = append(absent, "qual")
		} else if !strings.Contains(l.Text, strings.TrimSpace(l.Qual)) {
			// The structured field is present but the rendered wire line lost
			// it to truncation.
			absent = append(absent, "qual_in_text")
		}
		if strings.TrimSpace(l.SourceLabel) == "" {
			absent = append(absent, "source_label")
		} else if !strings.Contains(l.Text, strings.TrimSpace(l.SourceLabel)) {
			absent = append(absent, "source_label_in_text")
		}
		if len(absent) > 0 {
			missing++
			details = append(details, fmt.Sprintf("self-card slot %s missing %s", l.Slot, strings.Join(absent, "+")))
		}
	}
	rep.SelfCardLabelMissing = missing
	sc := GateCheck{ID: "selfcard_labels", Name: "every self-card line has qual and source label", Limit: GateSelfCardLabelLimit, Actual: missing}
	if missing == 0 {
		sc.Pass = true
	} else {
		sc.Failures = capFailureDetails(details)
	}
	rep.Checks = append(rep.Checks, sc)

	rep.Pass = true
	for _, c := range rep.Checks {
		if !c.Pass {
			rep.Pass = false
			break
		}
	}
	return rep
}

func truncateGateDetail(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

// pageWithSelfCardSurface serves a memory.entries page whose standing prefix is the frozen
// self-card and atlas surface instead of the allocator-selected standing set. Non-standing pool
// items come from the same cached base view as the legacy path, skipping both
// the legacy promoted IDs and the surface IDs (the surface core segment reuses rule
// candidate IDs that may also be promoted by the underlying view).
func pageWithSelfCardSurface(ctx context.Context, st *store.State, base *poolBase, view *poolRoomView, p Params, selfCardSurface *SelfCardSurface, hub bool, wireOpts *WireFoldOptions, selfCardWireKey string) (Result, Counts, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Result{}, Counts{}, err
		}
	}
	var from *key
	if p.After != "" {
		b, err := base64.RawURLEncoding.DecodeString(p.After)
		if err != nil || json.Unmarshal(b, &from) != nil || from.I == "" {
			return Result{}, Counts{}, ErrBadAfter
		}
	}
	limit := min(max(p.Limit, 1), MaxLimit)
	effectiveUnified := p.UnifiedLine || NormalizeStandingProfile(p.StandingProfile) == StandingProfileApplicability
	res := Result{Entries: make([]Entry, 0, min(limit, 64)), Tagged: true, StandingBytes: Core15TotalBudgetBytes}

	selfCardItems := make([]item, 0, len(selfCardSurface.Entries))
	selfCardIDs := make(map[string]bool, len(selfCardSurface.Entries))
	for _, e := range selfCardSurface.Entries {
		if p.ExitQuarantine.Has(e.ID) {
			continue
		}
		ee := e
		ee.Standing = true
		selfCardIDs[ee.ID] = true
		selfCardItems = append(selfCardItems, item{x: &ee, standing: true, rank: ee.Rank, last: selfCardSurface.AsOf})
	}
	sort.Slice(selfCardItems, func(i, j int) bool { return before(selfCardItems[i].key(), selfCardItems[j].key()) })

	size := 64
	emittedKeys := make([]key, 0, min(limit, 64))
	emit := func(x Entry, k key) bool {
		if hub {
			x.Subjects = Core15WeldSubjects(x.Subjects)
		}
		if len(res.Entries) == limit {
			res.HasMore = true
			return false
		}
		entryLen := exactEntryJSONLen(x)
		if size+entryLen+1 > MaxBytes && len(res.Entries) > 0 {
			res.HasMore = true
			return false
		}
		size += entryLen + 1
		res.Entries = append(res.Entries, x)
		emittedKeys = append(emittedKeys, k)
		return true
	}

	skipBase := func(id string) bool {
		if selfCardIDs[id] {
			return true
		}
		return len(view.promotedIDs) > 0 && view.promotedIDs[id]
	}

	var wireState *wirePoolState
	if wireOpts != nil {
		buildWire := func() *wirePoolState {
			effWire := *wireOpts
			wSrc, wCleanup := withScopedReadCachesForMode(st, detachScopedCachesForBackground(st, effWire.Source), true)
			defer wCleanup()
			effWire.Source = wSrc
			return buildSelfCardWirePoolState(st, selfCardItems, base.items, view.baseEnd, skipBase, effWire)
		}
		if selfCardWireKey != "" {
			ck := selfCardWireCacheKey{selfCardHash: selfCardSurfaceFingerprint(selfCardSurface), wireAppKey: selfCardWireKey}
			var err error
			wireState, err = view.getOrBuildSelfCardWireStateCtx(ctx, ck, wireOpts.PlaceIndex, buildWire)
			if err != nil {
				return Result{}, Counts{}, err
			}
		} else {
			wireState = buildWire()
		}
	}

	renderCtx := newPageRenderCtx(base)
	renderCtx.spaceDomains = p.SpaceDomains
	if from == nil || from.S {
		startStand := 0
		if from != nil {
			startStand = sort.Search(len(selfCardItems), func(i int) bool { return before(*from, selfCardItems[i].key()) })
		}
		for i := startStand; i < len(selfCardItems); i++ {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return Result{}, Counts{}, err
				}
			}
			it := selfCardItems[i]
			ent := entryOfWithCtx(st, it, &renderCtx)
			if wireState != nil {
				var keep bool
				ent, keep = applyWirePoolState(ent, wireState, effectiveUnified)
				if !keep {
					continue
				}
			}
			if !emit(ent, it.key()) {
				goto done
			}
		}
		for i := 0; i < view.baseEnd; i++ {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return Result{}, Counts{}, err
				}
			}
			ci := base.items[i]
			if skipBase(ci.id()) || p.ExitQuarantine.Has(ci.id()) {
				continue
			}
			ent := entryOfCompactWithCtx(st, ci, &renderCtx)
			if wireState != nil {
				var keep bool
				ent, keep = applyWirePoolStateAt(ent, wireState, i, effectiveUnified)
				if !keep {
					continue
				}
			}
			if !emit(ent, ci.key()) {
				goto done
			}
		}
	} else {
		startBase := sort.Search(view.baseEnd, func(i int) bool { return before(*from, base.items[i].key()) })
		for i := startBase; i < view.baseEnd; i++ {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return Result{}, Counts{}, err
				}
			}
			ci := base.items[i]
			if skipBase(ci.id()) || p.ExitQuarantine.Has(ci.id()) {
				continue
			}
			ent := entryOfCompactWithCtx(st, ci, &renderCtx)
			if wireState != nil {
				var keep bool
				ent, keep = applyWirePoolStateAt(ent, wireState, i, effectiveUnified)
				if !keep {
					continue
				}
			}
			if !emit(ent, ci.key()) {
				goto done
			}
		}
	}
done:
	if !res.HasMore {
		res.After = ""
	} else {
		for i := len(emittedKeys) - 1; i >= 0; i-- {
			kb, _ := json.Marshal(emittedKeys[i])
			if a := base64.RawURLEncoding.EncodeToString(kb); len(a) <= MaxAfter {
				res.After = a
				break
			}
		}
	}

	var n Counts
	for _, it := range selfCardItems {
		n.Entries++
		n.Standing++
		if it.statusInState(st) == "active" {
			n.Active++
		}
	}
	for i := 0; i < view.baseEnd; i++ {
		ci := base.items[i]
		if skipBase(ci.id()) {
			continue
		}
		if hub && n.Entries >= hubPoolMost {
			n.Capped++
			continue
		}
		n.Entries++
		if ci.flags&compactActive != 0 {
			n.Active++
		}
		if ci.flags&compactBackfilled != 0 {
			n.Backfilled++
		}
	}
	if hub {
		n.Withheld = view.counts.Withheld
	}
	if wireState != nil {
		snapAudit := wireState.audit.Clone()
		n.WireAudit = &snapAudit
		if p.WireAudit != nil {
			*p.WireAudit = snapAudit.Clone()
		}
	}
	return res, n, nil
}
