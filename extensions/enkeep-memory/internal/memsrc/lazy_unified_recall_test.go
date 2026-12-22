package memsrc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestLazyUnifiedRecall_ZeroNonPage1FormatLineAndByteExactParity verifies that
// buildWireAndUnifiedRecallState defers both wire folding and FormatLine on
// unvisited recall items during page 1 while remaining 100% byte-for-byte
// identical to the eager 2-pass reference across standing, page 1, page 2, and
// page 3, with zero FoldForWire/FormatLine calls on repeat continuation pages
// and race-free concurrency.
func TestLazyUnifiedRecall_ZeroNonPage1FormatLineAndByteExactParity(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)
	const asOf = "2026-12-14"

	makeEntry := func(id, proj, text, sit, exc string, pinned bool, validTo string) *entry.Entry {
		ev := []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/" + id,
			Day:          "2026-12-01",
			Workspace:    proj,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		}}
		cl := entry.NewClaims()
		var sc []entry.ClaimScope
		ss := entry.ClaimDefaulted
		if proj != "" {
			sc = []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}
			ss = entry.ClaimStated
		}
		var ct *entry.ClaimTime
		if validTo != "" {
			ct = &entry.ClaimTime{U: validTo}
		}
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: sc, Ss: ss, D: proj != "", T: ct},
			sit, exc, "chats/"+id, "2026-12-01", false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: proj, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(obs); err != nil {
			t.Fatal(err)
		}
		cl.SetSeen(ev)
		return &entry.Entry{
			ID:        id,
			Facet:     entry.Workflow,
			Kind:      entry.KindRule,
			Grain:     entry.Action,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      text,
			Situation: sit,
			Exception: exc,
			First:     "2026-12-01",
			Last:      asOf,
			Count:     3,
			Pinned:    pinned,
			Evidence:  ev,
			Claims:    cl,
		}
	}

	st := &store.State{
		Entries: make(map[string]*entry.Entry, 130),
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "project-maple", Name: "project-maple"},
				{ID: "project-cedar", Name: "project-cedar"},
			},
		},
	}

	// Standing items.
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("synth-lazy-stand-%02d", i)
		st.Entries[id] = makeEntry(id, "", fmt.Sprintf("Synthetic standing guideline %02d", i), "", "", true, "")
	}
	// Mix of plain recall, project-scoped recall, leading-tag recall, duplicate body,
	// situation/exception recall, time-bounded recall, and excluded item.
	for i := 0; i < 110; i++ {
		id := fmt.Sprintf("synth-lazy-rec-%03d", i)
		switch i % 6 {
		case 0:
			// Plain unconditional recall (eligible for zero-FormatLine fast-plain path).
			st.Entries[id] = makeEntry(id, "", fmt.Sprintf("Synthetic plain workflow habit %03d", i), "", "", false, "")
		case 1:
			// Project-limited recall (pending -> lazily formatted on its page).
			st.Entries[id] = makeEntry(id, "project-maple", fmt.Sprintf("Synthetic maple project rule %03d", i), "", "", false, "")
		case 2:
			// Leading standing tag + duplicate body pair.
			st.Entries[id] = makeEntry(id, "project-cedar", fmt.Sprintf("[硬] Synthetic tagged cedar rule %03d", i/2), "", "", false, "")
		case 3:
			// Situation + exception recall.
			st.Entries[id] = makeEntry(id, "", fmt.Sprintf("Synthetic conditional check %03d", i), "during release triage", "skip on hotfix", false, "")
		case 4:
			// Future valid-time bounded recall.
			st.Entries[id] = makeEntry(id, "project-maple", fmt.Sprintf("Synthetic bounded deadline rule %03d", i), "", "", false, "2027-06-01")
		default:
			// Multi-whitespace body.
			st.Entries[id] = makeEntry(id, "", fmt.Sprintf("  Synthetic   spaced   rule   %03d  ", i), "", "", false, "")
		}
	}
	excl := makeEntry("synth-lazy-excl-001", "project-maple", "Synthetic excluded recall rule", "", "", false, "")
	st.Entries[excl.ID] = excl

	corrLog := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-05T00:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     excl.ID,
			Dimension: settle.CorrectionDimensionPlace,
			All:       true,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-excl", Day: "2026-12-05", N: 1},
		}),
	}
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)
	known := []string{"project-maple", "project-cedar"}
	knownSet := settle.BindKnownProjectSet(known)
	placeIdx := BuildWirePlaceIndex(st.Exits.Projects, nil, nil, nil)

	src := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		HotLookup:         store.HotEntryLookup(st),
		Corrections:       corrLog,
		CorrectionIndex:   corrIdx,
		CorrectionsLoaded: true,
		KnownProjects:     known,
		KnownProjectSet:   knownSet,
	}

	baseParams := Params{
		Limit:             20,
		ResidentBytes:     ApplicabilityMaxResidentBytes,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      src,
		WireApplicability: true,
		WireHubReincluded: true,
		WirePlaceIndex:    placeIdx,
		WireBase:          WireReadingBase{KnownProjects: known, KnownProjectSet: knownSet},
		WireSource:        src,
	}

	// Track FormatLine and FoldForWire invocations during page 1.
	var fmtMu sync.Mutex
	formattedOnP1 := map[string]int{}
	restoreFmt := setTestFormatLineHook(func(id string) {
		fmtMu.Lock()
		formattedOnP1[id]++
		fmtMu.Unlock()
	})
	var p1Folds atomic.Int64
	restoreP1Fold := setTestFoldForWireHook(func() { p1Folds.Add(1) })

	p1, _, err := HubPageWith(st, nil, nil, baseParams)
	restoreP1Fold()
	restoreFmt()
	if err != nil {
		t.Fatalf("p1 error: %v", err)
	}
	if len(p1.Entries) != 20 || !p1.HasMore || p1.After == "" {
		t.Fatalf("unexpected p1: entries=%d hasMore=%v", len(p1.Entries), p1.HasMore)
	}
	// Page 1 must fold only standing + page-1 + lookahead entries (O(limit)), never all 115 recall entries.
	if got := p1Folds.Load(); got > 35 {
		t.Fatalf("page 1 triggered %d FoldForWire calls for 115 entries (limit=20), want <= 35", got)
	}

	// First visits to p2 and p3 evaluate only their own visited slots (<= 1 fold/visited slot),
	// and repeat visits to p2 and p3 must trigger 0 FoldForWire and 0 FormatLine calls.
	var warmFolds atomic.Int64
	restoreFold := setTestFoldForWireHook(func() { warmFolds.Add(1) })
	defer restoreFold()

	p2Params := baseParams
	p2Params.After = p1.After
	p2, _, err := HubPageWith(st, nil, nil, p2Params)
	if err != nil {
		t.Fatalf("p2 error: %v", err)
	}
	p3Params := baseParams
	p3Params.After = p2.After
	p3, _, err := HubPageWith(st, nil, nil, p3Params)
	if err != nil {
		t.Fatalf("p3 error: %v", err)
	}
	maxFirstVisitFolds := int64(len(p2.Entries) + len(p3.Entries) + 6)
	if got := warmFolds.Load(); got > maxFirstVisitFolds {
		t.Fatalf("first-visit p2 & p3 triggered %d FoldForWire calls, want <= %d", got, maxFirstVisitFolds)
	}

	warmFolds.Store(0)
	var repeatFormats atomic.Int64
	restoreRepeatFmt := setTestFormatLineHook(func(string) { repeatFormats.Add(1) })
	p2Repeat, _, err := HubPageWith(st, nil, nil, p2Params)
	if err != nil {
		t.Fatalf("p2 repeat error: %v", err)
	}
	p3Repeat, _, err := HubPageWith(st, nil, nil, p3Params)
	restoreRepeatFmt()
	if err != nil {
		t.Fatalf("p3 repeat error: %v", err)
	}
	if got := warmFolds.Load(); got != 0 {
		t.Fatalf("repeat p2 & p3 triggered %d FoldForWire calls, want 0", got)
	}
	if got := repeatFormats.Load(); got != 0 {
		t.Fatalf("repeat p2 & p3 triggered %d FormatLine calls, want 0", got)
	}
	for label, pair := range map[string][2]Result{"p2": {p2, p2Repeat}, "p3": {p3, p3Repeat}} {
		b1, _ := json.Marshal(pair[0])
		b2, _ := json.Marshal(pair[1])
		if !bytes.Equal(b1, b2) {
			t.Fatalf("%s repeat diverged from first visit", label)
		}
	}

	// Hard assertion: page 1 must NEVER invoke FormatLine for non-page-1 recall entries
	// (other than the single HasMore lookahead entry that starts page 2).
	p1AllowedIDs := make(map[string]bool, len(p1.Entries)+1)
	for _, ent := range p1.Entries {
		p1AllowedIDs[ent.ID] = true
	}
	if len(p2.Entries) > 0 {
		p1AllowedIDs[p2.Entries[0].ID] = true
	}
	for id, cnt := range formattedOnP1 {
		if id != "" && !p1AllowedIDs[id] && id != excl.ID {
			t.Fatalf("page 1 eagerly called FormatLine %d time(s) for non-page-1 recall entry %q", cnt, id)
		}
	}
	if len(p2.Entries) < 2 || len(p3.Entries) < 1 {
		t.Fatalf("expected populated continuation pages, got p2=%d p3=%d", len(p2.Entries), len(p3.Entries))
	}
	// Fast-plain entries on page 1 should also skip FormatLine, keeping total page-1 FormatLine calls bounded.
	if len(formattedOnP1) >= 25 {
		t.Fatalf("page 1 invoked FormatLine on %d distinct IDs, want <25 out of 110+ recall entries", len(formattedOnP1))
	}

	// Compare every emitted Entry across p1, p2, p3 byte-for-byte against the
	// eager 2-pass reference (buildWirePoolState + buildUnifiedRecallMeta).
	wireOpts := WireFoldOptions{
		Now:           asOf,
		HubReincluded: true,
		Base:          baseParams.WireBase,
		Source:        src,
		UnifiedLine:   true,
		PlaceIndex:    placeIdx,
	}
	recallUOpts := recallUnifiedLineOptions(asOf, nil)
	recallUOpts.SuppressUnstatedTail = true

	base, view := pagePoolView(st, nil, nil, ClampResidentBytesForProfile(baseParams.ResidentBytes, StandingProfileApplicability), true, asOf, 0, false, StandingProfileApplicability, true, false, nil, src, true, "", nil, true)
	eagerWire := buildWirePoolState(st, view.standing, base.items, view.baseEnd, view.promotedIDs, wireOpts)
	eagerMeta := buildUnifiedRecallMeta(base.items[:view.baseEnd], view.promotedIDs, eagerWire, recallUOpts, src, true)

	wantByID := make(map[string][]byte, len(view.standing)+view.baseEnd)
	for _, it := range view.standing {
		ent := entryOf(st, it)
		if ent, keep := applyWirePoolState(ent, eagerWire, true); keep {
			b, _ := json.Marshal(ent)
			wantByID[ent.ID] = b
		}
	}
	for i := 0; i < view.baseEnd; i++ {
		ci := base.items[i]
		if view.promotedIDs[ci.id()] {
			continue
		}
		ent, ok := entryOfCompactUnifiedFromMetaAt(st, ci, i, eagerMeta)
		if !ok {
			continue
		}
		if ent, keep := applyWirePoolStateAt(ent, eagerWire, i, true); keep {
			b, _ := json.Marshal(ent)
			wantByID[ent.ID] = b
		}
	}

	checked := 0
	for pageNum, pageRes := range []Result{p1, p2, p3} {
		for _, ent := range pageRes.Entries {
			wantBytes, ok := wantByID[ent.ID]
			if !ok {
				t.Fatalf("page %d emitted unexpected entry %q absent from eager reference", pageNum+1, ent.ID)
			}
			gotBytes, _ := json.Marshal(ent)
			if !bytes.Equal(gotBytes, wantBytes) {
				t.Fatalf("page %d entry %q byte mismatch:\ngot:  %s\nwant: %s", pageNum+1, ent.ID, gotBytes, wantBytes)
			}
			checked++
		}
	}
	if checked < 60 {
		t.Fatalf("expected >= 60 entries verified across p1/p2/p3, got %d", checked)
	}

	// Concurrent reads on the same pending page under -race must be deterministic and race-free.
	ClearPagePoolCache()
	p1Fresh, _, err := HubPageWith(st, nil, nil, baseParams)
	if err != nil {
		t.Fatal(err)
	}
	p2FreshParams := baseParams
	p2FreshParams.After = p1Fresh.After
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got2, _, err := HubPageWith(st, nil, nil, p2FreshParams)
			if err != nil {
				t.Errorf("concurrent lazy p2 error: %v", err)
				return
			}
			gb, _ := json.Marshal(got2)
			wb, _ := json.Marshal(p2)
			if !bytes.Equal(gb, wb) {
				t.Errorf("concurrent lazy p2 diverged from reference")
			}
		}()
	}
	wg.Wait()
}

// TestLazyUnifiedRecall_FullWidthStandingTagParity verifies that entries prefixed
// with full-width standing tags stripped by StripStandingTag (including degenerate
// cases whose stripped body has an empty BodyKey) never bypass FormatLine via
// isFastPlainUnifiedRecall and match the eager FormatLine path byte-for-byte.
func TestLazyUnifiedRecall_FullWidthStandingTagParity(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)
	const asOf = "2026-12-14"

	cases := []struct {
		id         string
		text       string
		wantDrop   bool
		wantSubstr string
	}{
		{id: "synth-fw-drop-punct", text: "【硬】---", wantDrop: true},
		{id: "synth-fw-drop-nested", text: "【硬】[硬]", wantDrop: true},
		{id: "synth-fw-drop-boundary", text: "【边界】...", wantDrop: true},
		{id: "synth-fw-keep-boundary", text: "【边界】Always check synthetic checksums", wantDrop: false, wantSubstr: "Always check synthetic checksums"},
		{id: "synth-fw-keep-guardrail", text: "【护栏】Synthetic guardrail boundary", wantDrop: false, wantSubstr: "Synthetic guardrail boundary"},
		{id: "synth-fw-keep-profile", text: "【画像】Synthetic profile cue", wantDrop: false, wantSubstr: "Synthetic profile cue"},
		{id: "synth-fw-keep-principle", text: "【原则】Synthetic workflow principle", wantDrop: false, wantSubstr: "Synthetic workflow principle"},
		{id: "synth-fw-keep-hard", text: "【硬】Synthetic hard guideline", wantDrop: false, wantSubstr: "Synthetic hard guideline"},
	}

	st := &store.State{
		Entries: make(map[string]*entry.Entry, len(cases)),
		Exits:   &entry.Exits{},
	}
	items := make([]compactItem, 0, len(cases))
	for _, tc := range cases {
		ev := []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/" + tc.id,
			Day:          "2026-12-01",
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		}}
		cl := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Ss: entry.ClaimDefaulted},
			"", "", "chats/"+tc.id, "2026-12-01", false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(obs); err != nil {
			t.Fatal(err)
		}
		cl.SetSeen(ev)
		e := &entry.Entry{
			ID:       tc.id,
			Facet:    entry.Workflow,
			Kind:     entry.KindRule,
			Grain:    entry.Action,
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Text:     tc.text,
			First:    "2026-12-01",
			Last:     asOf,
			Count:    2,
			Evidence: ev,
			Claims:   cl,
		}
		st.Entries[tc.id] = e
		items = append(items, compactItem{e: e, flags: compactActive})
	}

	src := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		HotLookup:         store.HotEntryLookup(st),
		CorrectionsLoaded: true,
	}
	wireOpts := &WireFoldOptions{
		Now:           asOf,
		HubReincluded: true,
		Source:        src,
		UnifiedLine:   true,
	}
	uOpts := recallUnifiedLineOptions(asOf, nil)
	uOpts.SuppressUnstatedTail = true

	// Verify isFastPlainUnifiedRecall rejects every full-width standing tag prefix.
	rawFold := settle.WireApplicability{Where: settle.WireWhere{Mode: settle.WireModeUnstated}}
	for _, ci := range items {
		rr := exitline.ReadingFromEntriesResolved(src, ci.e.ID, []*entry.Entry{ci.e}, settle.ClaimsContext{ID: ci.e.ID})
		if isFastPlainUnifiedRecall(ci.e, rr, &rawFold, uOpts, false, true, true, true) {
			t.Fatalf("isFastPlainUnifiedRecall(%q) = true, want false", ci.e.Text)
		}
	}

	lazyWire, lazyMeta := buildWireAndUnifiedRecallState(st, nil, items, len(items), nil, wireOpts, true, uOpts, src, true)
	eagerWire := buildWirePoolState(st, nil, items, len(items), nil, *wireOpts)
	eagerMeta := buildUnifiedRecallMeta(items, nil, eagerWire, uOpts, src, true)

	for i, tc := range cases {
		ci := items[i]
		gotEnt, gotOK := entryOfCompactUnifiedFromMetaAt(st, ci, i, lazyMeta)
		if gotOK {
			gotEnt, gotOK = applyWirePoolStateAt(gotEnt, lazyWire, i, true)
		}
		wantEnt, wantOK := entryOfCompactUnifiedFromMetaAt(st, ci, i, eagerMeta)
		if wantOK {
			wantEnt, wantOK = applyWirePoolStateAt(wantEnt, eagerWire, i, true)
		}
		if gotOK != wantOK {
			t.Fatalf("case %s (%q): lazy ok=%v, eager ok=%v", tc.id, tc.text, gotOK, wantOK)
		}
		if tc.wantDrop && gotOK {
			t.Fatalf("case %s (%q): expected drop, got emitted entry %+v", tc.id, tc.text, gotEnt)
		}
		if !tc.wantDrop && !gotOK {
			t.Fatalf("case %s (%q): expected emit, got dropped", tc.id, tc.text)
		}
		if gotOK {
			gb, _ := json.Marshal(gotEnt)
			wb, _ := json.Marshal(wantEnt)
			if !bytes.Equal(gb, wb) {
				t.Fatalf("case %s (%q) byte mismatch:\ngot:  %s\nwant: %s", tc.id, tc.text, gb, wb)
			}
			if tc.wantSubstr != "" && !bytes.Contains(gb, []byte(tc.wantSubstr)) {
				t.Fatalf("case %s (%q) missing %q in %s", tc.id, tc.text, tc.wantSubstr, gb)
			}
		}
	}
}
