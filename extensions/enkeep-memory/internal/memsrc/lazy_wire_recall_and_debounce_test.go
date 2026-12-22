package memsrc

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestLazyWireRecall_LargePoolOLimitP1AndByteParityAcrossDroppedPages verifies
// on a 2,200+ recall corpus with cold-backed ready containers, corrections,
// interleaved NoSend items, and full-width DropEmptyBody items that:
//   - Page 1 (limit=200) calls ReadingFromEntriesResolved and FoldForWire only
//     O(standing + limit) times (never O(N) over the full recall pool);
//   - Every paginated page (including cursor refill across dropped/NoSend items)
//     matches the eager 2-pass reference 100% byte-for-byte in JSON output,
//     HasMore, After, and StandingBytes;
//   - Repeat visits to p2/p3 invoke 0 ReadingFromEntriesResolved, 0 FoldForWire,
//     0 FormatLine, 0 cold scans, and 0 cold lookups;
//   - Concurrent -race pagination over pending pages produces byte-identical
//     pages and an exact, non-double-counted WireAudit matching the eager build.
func TestLazyWireRecall_LargePoolOLimitP1AndByteParityAcrossDroppedPages(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)

	dir := t.TempDir()
	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"
	const totalRecall = 2200
	const pageLimit = 200

	makeEntry := func(id string, status entry.Status, day, proj, text, sit, exc, validTo string, pinned bool) *entry.Entry {
		ev := []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/" + id,
			Day:          day,
			N:            1,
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
			sit, exc, "chats/"+id, day, false,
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
			Status:    status,
			Origin:    entry.Behavior,
			Text:      text,
			Situation: sit,
			Exception: exc,
			First:     day,
			Last:      day,
			Count:     2,
			Pinned:    pinned,
			Evidence:  ev,
			Claims:    cl,
		}
	}

	stHandle, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stHandle.Lock()
	stHandle.S.ActiveDays = []string{oldDay, asOf}
	stHandle.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "proj-maple", Name: "project-maple"},
			{ID: "proj-cedar", Name: "project-cedar"},
		},
	}

	// Cold leaves attached to a subset of hot container recall entries.
	coldLeaves := make([]*entry.Entry, 12)
	for i := range coldLeaves {
		id := fmt.Sprintf("synth-lw-cold-%02d", i)
		proj := "project-maple"
		if i%2 == 1 {
			proj = "project-cedar"
		}
		leaf := makeEntry(id, entry.Dormant, oldDay, proj, fmt.Sprintf("Synthetic cold member leaf %02d", i), "", "", "", false)
		coldLeaves[i] = leaf
		stHandle.S.Entries[id] = leaf
	}

	// 6 standing items.
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("synth-lw-stand-%02d", i)
		e := makeEntry(id, entry.Stable, asOf, "", fmt.Sprintf("Synthetic standing guideline %02d", i), "", "", "", true)
		e.Count = 5
		stHandle.S.Entries[id] = e
	}

	// 2,200 recall entries with interleaved NoSend (user-excluded), expired,
	// full-width DropEmptyBody, project-scoped, conditional, and cold-backed containers.
	var corrLog []settle.ApplicabilityLogEvent
	for i := 0; i < totalRecall; i++ {
		id := fmt.Sprintf("synth-lw-rec-%04d", i)
		switch {
		case i%47 == 5:
			// User-excluded everywhere (NoSend -> skipped during pagination refill).
			e := makeEntry(id, entry.Stable, asOf, "project-maple", fmt.Sprintf("Synthetic excluded recall entry %04d", i), "", "", "", false)
			stHandle.S.Entries[id] = e
			corrLog = append(corrLog, settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
				At:        "2026-12-05T00:00:00Z",
				Type:      settle.ApplicabilityNotHere,
				Group:     id,
				Dimension: settle.CorrectionDimensionPlace,
				All:       true,
				By:        settle.ApplicabilityByUser,
				Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/corr-" + id, Day: "2026-12-05", N: 1},
			}))
		case i%53 == 7:
			// Expired (NoSend -> skipped during pagination refill).
			stHandle.S.Entries[id] = makeEntry(id, entry.Stable, asOf, "project-cedar", fmt.Sprintf("Synthetic expired recall entry %04d", i), "", "", "2026-11-01", false)
		case i%59 == 11:
			// Degenerate full-width standing tag body (DropEmptyBody -> skipped during pagination refill).
			stHandle.S.Entries[id] = makeEntry(id, entry.Stable, asOf, "", "【硬】---", "", "", "", false)
		case i%41 == 3:
			// Hot container referencing cold leaves (ready after Retier).
			m1 := coldLeaves[i%len(coldLeaves)].ID
			m2 := coldLeaves[(i+1)%len(coldLeaves)].ID
			stHandle.S.Entries[id] = &entry.Entry{
				ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
				Status: entry.Stable, Origin: entry.Behavior,
				Text:    fmt.Sprintf("Synthetic ready container recall rule %04d", i),
				Members: []string{m1, m2},
				First:   oldDay, Last: asOf, Count: 3,
			}
		case i%5 == 1:
			stHandle.S.Entries[id] = makeEntry(id, entry.Stable, asOf, "project-maple", fmt.Sprintf("Synthetic maple recall rule %04d", i), "", "", "", false)
		case i%5 == 2:
			stHandle.S.Entries[id] = makeEntry(id, entry.Stable, asOf, "", fmt.Sprintf("Synthetic conditional recall %04d", i), "during release check", "skip on drill", "", false)
		case i%5 == 3:
			stHandle.S.Entries[id] = makeEntry(id, entry.Stable, asOf, "project-cedar", fmt.Sprintf("Synthetic bounded cedar rule %04d", i), "", "", "2027-03-01", false)
		default:
			stHandle.S.Entries[id] = makeEntry(id, entry.Stable, asOf, "", fmt.Sprintf("Synthetic plain workflow habit %04d", i), "", "", "", false)
		}
	}

	if err := stHandle.Save(); err != nil {
		t.Fatal(err)
	}
	if err := stHandle.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	stHandle.Unlock()
	_ = stHandle.Close()

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	st := reopened.S
	if !st.HasColdStore() {
		t.Fatal("expected cold store after Retier")
	}

	var coldScans, coldLookups atomic.Int64
	st.ColdScanHook = func() { coldScans.Add(1) }
	st.ColdLookupHook = func(string) { coldLookups.Add(1) }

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
		Contribution:      "enkeep",
		Limit:             pageLimit,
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

	var readCount, foldCount, fmtCount atomic.Int64
	restoreRead := setTestReadResolvedHook(func(string) { readCount.Add(1) })
	restoreFold := setTestFoldForWireHook(func() { foldCount.Add(1) })
	restoreFmt := setTestFormatLineHook(func(string) { fmtCount.Add(1) })
	defer func() {
		restoreRead()
		restoreFold()
		restoreFmt()
	}()

	// Page 1 cold build (default p.WireAudit == nil): must scale with O(standing + limit),
	// NEVER O(2200), and Counts.WireAudit must reflect only visited slots so far.
	p1, p1Counts, err := HubPageWith(st, nil, nil, baseParams)
	if err != nil {
		t.Fatalf("p1: %v", err)
	}
	if len(p1.Entries) != pageLimit || !p1.HasMore || p1.After == "" {
		t.Fatalf("unexpected p1 shape: len=%d hasMore=%v after=%q", len(p1.Entries), p1.HasMore, p1.After)
	}
	if p1Counts.WireAudit == nil {
		t.Fatal("p1 Counts.WireAudit = nil, want non-nil incremental visited-page audit")
	}
	if p1Counts.WireAudit.Evaluated == 0 || p1Counts.WireAudit.Evaluated > 300 {
		t.Fatalf("p1 incremental Counts.WireAudit.Evaluated = %d, want in (0, 300]", p1Counts.WireAudit.Evaluated)
	}
	if gotReads := readCount.Load(); gotReads > 300 {
		t.Fatalf("p1 called ReadingFromEntriesResolved %d times for %d recall entries (limit=%d), want <= 300", gotReads, totalRecall, pageLimit)
	}
	if gotFolds := foldCount.Load(); gotFolds > 300 {
		t.Fatalf("p1 called FoldForWire %d times for %d recall entries (limit=%d), want <= 300", gotFolds, totalRecall, pageLimit)
	}
	if coldScans.Load() != 0 || coldLookups.Load() != 0 {
		t.Fatalf("p1 triggered cold I/O: scans=%d lookups=%d, want 0/0", coldScans.Load(), coldLookups.Load())
	}

	// Paginate pages 2..5 (crossing multiple NoSend + DropEmptyBody items) and verify
	// default p.WireAudit == nil accumulates Counts.WireAudit monotonically per visited page.
	lazyPages := []Result{p1}
	cursors := []string{"", p1.After}
	prevEval := p1Counts.WireAudit.Evaluated
	after := p1.After
	for pageNum := 2; pageNum <= 5; pageNum++ {
		readCount.Store(0)
		foldCount.Store(0)
		pp := baseParams
		pp.After = after
		res, pCounts, err := HubPageWith(st, nil, nil, pp)
		if err != nil {
			t.Fatalf("p%d: %v", pageNum, err)
		}
		if len(res.Entries) != pageLimit || !res.HasMore || res.After == "" {
			t.Fatalf("unexpected p%d shape: len=%d hasMore=%v", pageNum, len(res.Entries), res.HasMore)
		}
		if pCounts.WireAudit == nil || pCounts.WireAudit.Evaluated <= prevEval {
			t.Fatalf("p%d incremental Counts.WireAudit.Evaluated = %v, want > %d", pageNum, pCounts.WireAudit, prevEval)
		}
		prevEval = pCounts.WireAudit.Evaluated
		if got := foldCount.Load(); got > 260 {
			t.Fatalf("first-visit p%d called FoldForWire %d times, want <= 260", pageNum, got)
		}
		lazyPages = append(lazyPages, res)
		if pageNum < 5 {
			cursors = append(cursors, res.After)
		}
		after = res.After
	}
	if coldScans.Load() != 0 || coldLookups.Load() != 0 {
		t.Fatalf("p1..p5 triggered cold I/O: scans=%d lookups=%d, want 0/0", coldScans.Load(), coldLookups.Load())
	}

	// Repeat visits to p2 and p3 must perform 0 reads, 0 folds, 0 formats, 0 cold I/O.
	readCount.Store(0)
	foldCount.Store(0)
	fmtCount.Store(0)
	for _, idx := range []int{1, 2} {
		pp := baseParams
		pp.After = cursors[idx]
		rep, _, err := HubPageWith(st, nil, nil, pp)
		if err != nil {
			t.Fatalf("repeat p%d: %v", idx+1, err)
		}
		b1, _ := json.Marshal(lazyPages[idx])
		b2, _ := json.Marshal(rep)
		if !bytes.Equal(b1, b2) {
			t.Fatalf("repeat p%d diverged from first visit", idx+1)
		}
	}
	if readCount.Load() != 0 || foldCount.Load() != 0 || fmtCount.Load() != 0 {
		t.Fatalf("repeat p2/p3 triggered recomputation: reads=%d folds=%d formats=%d, want 0/0/0",
			readCount.Load(), foldCount.Load(), fmtCount.Load())
	}

	// Build an independent eager 2-pass reference and paginate the exact same 5 pages;
	// verify 100% byte-for-byte Result JSON equality (Entries, HasMore, After, StandingBytes).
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

	// Collect the exact ordered eager entry stream with keys to simulate pagination.
	type eagerPair struct {
		ent Entry
		k   key
	}
	eagerStream := make([]eagerPair, 0, totalRecall)
	for _, it := range view.standing {
		ent := entryOf(st, it)
		if ent, keep := applyWirePoolState(ent, eagerWire, true); keep {
			eagerStream = append(eagerStream, eagerPair{ent: ent, k: it.key()})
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
			eagerStream = append(eagerStream, eagerPair{ent: ent, k: ci.key()})
		}
	}

	streamPos := 0
	for pageIdx, gotRes := range lazyPages {
		wantRes := Result{
			Entries:       make([]Entry, 0, pageLimit),
			Tagged:        true,
			StandingBytes: ApplicabilityMaxResidentBytes,
		}
		size := 64
		for streamPos < len(eagerStream) {
			ep := eagerStream[streamPos]
			if len(wantRes.Entries) == pageLimit {
				wantRes.HasMore = true
				break
			}
			el := exactEntryJSONLen(ep.ent)
			if size+el+1 > MaxBytes && len(wantRes.Entries) > 0 {
				wantRes.HasMore = true
				break
			}
			size += el + 1
			wantRes.Entries = append(wantRes.Entries, ep.ent)
			streamPos++
		}
		if wantRes.HasMore && len(wantRes.Entries) > 0 {
			kb, _ := json.Marshal(eagerStream[streamPos-1].k)
			wantRes.After = base64.RawURLEncoding.EncodeToString(kb)
		}
		gb, _ := json.Marshal(gotRes)
		wb, _ := json.Marshal(wantRes)
		if !bytes.Equal(gb, wb) {
			t.Fatalf("page %d JSON byte mismatch vs eager 2-pass reference (got %d entries, want %d entries)", pageIdx+1, len(gotRes.Entries), len(wantRes.Entries))
		}
	}

	// Default p.WireAudit == nil incremental accumulation: after pages 1..5,
	// Counts.WireAudit must strictly lag the full-pool audit until remaining pages are visited.
	if prevEval >= eagerWire.audit.Evaluated {
		t.Fatalf("expected p1..p5 incremental audit (%d) < full-pool eager audit (%d)", prevEval, eagerWire.audit.Evaluated)
	}

	// Explicit p.WireAudit != nil materializes full-pool wire audit WITHOUT
	// expanding unvisited unified recall slots (materializeWireOnly), and its
	// NoSendIDs/AlignedNoSendIDs order must match eagerWire.audit directly
	// without any test-side sorting mask.
	ClearPagePoolCache()
	fmtCount.Store(0)
	var materializedAudit WireApplicabilityAudit
	auditParams := baseParams
	auditParams.WireAudit = &materializedAudit
	p1AuditRes, _, err := HubPageWith(st, nil, nil, auditParams)
	if err != nil {
		t.Fatalf("audit materialization call: %v", err)
	}
	if !reflect.DeepEqual(materializedAudit, eagerWire.audit) {
		t.Fatalf("materialized WireAudit mismatch (order must be deterministic without sorting):\ngot:  %+v\nwant: %+v", materializedAudit, eagerWire.audit)
	}
	if gotFmt := fmtCount.Load(); gotFmt > 300 {
		t.Fatalf("materializeWireOnly formatted %d unified lines on p1 audit call, want <= 300", gotFmt)
	}
	// Verify the exact cached room view populated by HubPageWith still holds
	// >= 1,500 unvisited unified slots in pending state while all wire slots
	// are materialized.
	pagePoolCache.mu.RLock()
	var cachedWS *wirePoolState
	if len(pagePoolCache.bases) > 0 && len(pagePoolCache.bases[0].views) > 0 {
		cachedWS = pagePoolCache.bases[0].views[0].wireState
	}
	pagePoolCache.mu.RUnlock()
	if cachedWS == nil {
		t.Fatal("expected cached wirePoolState after HubPageWith")
	}
	wirePend, unifiedPend := cachedWS.pendingCounts()
	if wirePend != 0 {
		t.Fatalf("after p.WireAudit != nil, wirePending = %d, want 0", wirePend)
	}
	if unifiedPend < 1500 {
		t.Fatalf("after materializeWireOnly, unifiedPending = %d, want >= 1500 unvisited slots still pending", unifiedPend)
	}
	// Visiting p2 and p3 after materializeWireOnly must lazily format those pending
	// unified slots and match eager 2-pass output 100% byte-for-byte.
	{
		b1, _ := json.Marshal(p1AuditRes)
		b2, _ := json.Marshal(lazyPages[0])
		if !bytes.Equal(b1, b2) {
			t.Fatal("p1 with WireAudit != nil diverged from lazy p1")
		}
		afterAudit := p1AuditRes.After
		for pageIdx := 1; pageIdx <= 2; pageIdx++ {
			pp := baseParams
			pp.After = afterAudit
			gotPage, _, err := HubPageWith(st, nil, nil, pp)
			if err != nil {
				t.Fatalf("post-wireOnly p%d: %v", pageIdx+1, err)
			}
			gb, _ := json.Marshal(gotPage)
			wb, _ := json.Marshal(lazyPages[pageIdx])
			if !bytes.Equal(gb, wb) {
				t.Fatalf("post-wireOnly p%d diverged from eager reference", pageIdx+1)
			}
			afterAudit = gotPage.After
		}
	}

	// Concurrent -race pagination over fresh pending pages must produce byte-identical
	// responses and an exact, deterministically-ordered WireAudit without double-counting.
	ClearPagePoolCache()
	freshP1, _, err := HubPageWith(st, nil, nil, baseParams)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			p2p := baseParams
			p2p.After = freshP1.After
			got2, _, err := HubPageWith(st, nil, nil, p2p)
			if err != nil {
				t.Errorf("worker %d p2 error: %v", worker, err)
				return
			}
			b1, _ := json.Marshal(got2)
			b2, _ := json.Marshal(lazyPages[1])
			if !bytes.Equal(b1, b2) {
				t.Errorf("worker %d concurrent p2 diverged", worker)
			}
		}(g)
	}
	wg.Wait()

	var concurrentAudit WireApplicabilityAudit
	auditAfterConc := baseParams
	auditAfterConc.WireAudit = &concurrentAudit
	if _, _, err := HubPageWith(st, nil, nil, auditAfterConc); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(concurrentAudit, eagerWire.audit) {
		t.Fatalf("post-concurrency WireAudit diverged (possible double-count or order drift):\ngot:  %+v\nwant: %+v", concurrentAudit, eagerWire.audit)
	}
}

// TestPaginationActivityDebouncesPostBuildScavenge verifies that consecutive
// HubPageWith calls (p1 -> p2 -> p3) pause and reset the post-build scavenge
// quiet window so forced GC never fires mid-pagination, and fires exactly once
// after pagination goes quiet.
func TestPaginationActivityDebouncesPostBuildScavenge(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)

	var scavengeRuns atomic.Int32
	doneCh := make(chan struct{}, 4)
	restore := memguard.SetPostBuildScavengeForTest(70*time.Millisecond, 10*time.Millisecond, func(string) {
		scavengeRuns.Add(1)
		select {
		case doneCh <- struct{}{}:
		default:
		}
	})
	defer restore()

	const asOf = "2026-12-14"
	// Exceed smallStateFingerprintMax (64) so pagePoolViewCtx takes the production
	// cold-build path that schedules post-build scavenging.
	st := &store.State{Entries: make(map[string]*entry.Entry, 80)}
	for i := 0; i < 80; i++ {
		id := fmt.Sprintf("synth-deb-%03d", i)
		st.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic pagination debounce entry %03d", i),
			First:  asOf,
			Last:   asOf,
			Count:  2,
		}
	}

	p1, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:  "enkeep",
		Limit:         10,
		ResidentBytes: 4096,
		AsOfDay:       asOf,
	})
	if err != nil || !p1.HasMore || p1.After == "" {
		t.Fatalf("p1 failed: err=%v hasMore=%v", err, p1.HasMore)
	}

	// Send p2 and p3 within the 70ms quiet window; scavenge must stay deferred.
	after := p1.After
	for page := 2; page <= 4; page++ {
		time.Sleep(25 * time.Millisecond)
		if got := scavengeRuns.Load(); got != 0 {
			t.Fatalf("scavenge fired %d times before page %d, want 0 during active pagination", got, page)
		}
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:  "enkeep",
			Limit:         10,
			After:         after,
			ResidentBytes: 4096,
			AsOfDay:       asOf,
		})
		if err != nil {
			t.Fatalf("p%d failed: %v", page, err)
		}
		after = res.After
	}

	if got := scavengeRuns.Load(); got != 0 {
		t.Fatalf("scavenge fired %d times immediately after p4, want 0", got)
	}

	// Once pagination stops, the quiet window expires and fires exactly once.
	select {
	case <-doneCh:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for post-build scavenge after pagination quiet window")
	}
	time.Sleep(100 * time.Millisecond)
	if got := scavengeRuns.Load(); got != 1 {
		t.Fatalf("post-build scavenge ran %d times after quiet window, want 1", got)
	}
}
