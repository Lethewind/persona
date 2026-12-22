package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func synthColdEntry(id string, f entry.Facet, g entry.Grain, text string, st entry.Status, day string) *entry.Entry {
	return &entry.Entry{
		ID:         id,
		Facet:      f,
		Grain:      g,
		Text:       text,
		Status:     st,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Count:      1,
		First:      day,
		Last:       day,
		ActiveDays: []string{day},
		Kinds:      []string{entry.SrcAssistant},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant,
			Ref:    "chats/synth-" + id,
			Day:    day,
			N:      1,
			Who:    entry.WhoSelf,
			Role:   "user",
			Quote:  "synthetic user quote for " + id,
		}},
	}
}

func TestStreamColdEntryBatchesBoundariesAndHotWins(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := "2026-12-02"
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", asOf}
	st.S.Entries["i-hot-0001"] = synthColdEntry("i-hot-0001", entry.Interaction, entry.Class, "always verify hashes", entry.Stable, asOf)
	const totalCold = 1150 // spans 3 batches at DefaultColdStreamBatchSize=512
	for i := 0; i < totalCold; i++ {
		id := fmt.Sprintf("i-cold-%04d", i)
		st.S.Entries[id] = synthColdEntry(id, entry.Interaction, entry.Action, fmt.Sprintf("cold action item %04d", i), entry.Dormant, "2026-08-01")
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re.Lock()
	defer re.Unlock()
	if !re.HasColdTier() || re.ColdLoaded() {
		t.Fatalf("expected unloaded cold tier, has=%v loaded=%v", re.HasColdTier(), re.ColdLoaded())
	}

	// Shadow one cold entry with a hot version to verify hot-wins skipping during streaming.
	shadow := synthColdEntry("i-cold-0050", entry.Interaction, entry.Action, "hot shadow text", entry.Stable, asOf)
	re.PutNewEntry(shadow)

	for _, batchSize := range []int{7, 64, DefaultColdStreamBatchSize} {
		var seen []string
		batches := 0
		maxBatch := 0
		if err := re.S.StreamColdEntryBatches(batchSize, false, func(batch []*entry.Entry) error {
			batches++
			if len(batch) > maxBatch {
				maxBatch = len(batch)
			}
			for _, e := range batch {
				if len(e.Evidence) != 0 {
					t.Fatalf("withEvidence=false should not decode evidence for %s", e.ID)
				}
				seen = append(seen, e.ID)
			}
			return nil
		}); err != nil {
			t.Fatalf("batchSize=%d: %v", batchSize, err)
		}
		if len(seen) != totalCold-1 {
			t.Fatalf("batchSize=%d: got %d cold entries, want %d", batchSize, len(seen), totalCold-1)
		}
		if slices.Contains(seen, "i-cold-0050") {
			t.Fatalf("batchSize=%d: hot-shadowed entry leaked from cold stream", batchSize)
		}
		if maxBatch > batchSize {
			t.Fatalf("batchSize=%d: maxBatch=%d exceeded limit", batchSize, maxBatch)
		}
		wantBatches := (totalCold - 1 + batchSize - 1) / batchSize
		if batches != wantBatches {
			t.Fatalf("batchSize=%d: batches=%d want %d", batchSize, batches, wantBatches)
		}
	}

	// Verify withEvidence=true attaches evidence without loading the cold tier.
	evCount := 0
	if err := re.S.StreamColdEntryBatches(200, true, func(batch []*entry.Entry) error {
		for _, e := range batch {
			if len(e.Evidence) != 1 {
				t.Fatalf("expected 1 evidence on %s, got %d", e.ID, len(e.Evidence))
			}
			evCount++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if evCount != totalCold-1 || re.ColdLoaded() {
		t.Fatalf("evCount=%d loaded=%v", evCount, re.ColdLoaded())
	}
}

func TestSelectColdStreamingEqualsFull(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := "2026-12-02"
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", "2026-11-28", "2026-11-30", asOf}

	// Mix of hot/cold statuses, upward closures (Parent, MergedInto, CoveredBy), Hard & SelfFact evidence checks.
	hotCls := synthColdEntry("w-cls-hot", entry.Workflow, entry.Class, "always run tests before merge", entry.Stable, asOf)
	coldChild := synthColdEntry("w-act-child", entry.Workflow, entry.Action, "ran tests before merge", entry.Dormant, "2026-08-01")
	coldChild.Parent = hotCls.ID
	hotCls.Members = []string{coldChild.ID}

	parentRefTarget := synthColdEntry("i-parent-ref", entry.Interaction, entry.Class, "dormant parent referenced by hot child", entry.Dormant, "2026-08-01")
	hotChildWithColdParent := synthColdEntry("i-child-hot", entry.Interaction, entry.Action, "pinned child pointing upward", entry.Candidate, asOf)
	hotChildWithColdParent.Pinned = true
	hotChildWithColdParent.Parent = parentRefTarget.ID

	mergedTarget := synthColdEntry("j-merge-target", entry.Judgement, entry.Class, "dormant merge target", entry.Dormant, "2026-08-01")
	hotMerged := synthColdEntry("j-merged-src", entry.Judgement, entry.Class, "pinned merged source", entry.Candidate, asOf)
	hotMerged.Pinned = true
	hotMerged.MergedInto = mergedTarget.ID

	coveredTarget := synthColdEntry("t-cover-target", entry.Tools, entry.Class, "dormant covered target", entry.Dormant, "2026-08-01")
	hotCovered := synthColdEntry("t-covered-src", entry.Tools, entry.Class, "stable covered rule", entry.Stable, asOf)
	hotCovered.Flags = []string{entry.FlagCoveredBy + coveredTarget.ID}

	hardCand := synthColdEntry("i-hard-cand", entry.Interaction, entry.Action, "never push unverified builds", entry.Candidate, "2026-11-28")
	hardCand.Type = "correction"
	hardCand.Last = "2026-11-30"
	hardCand.Evidence = []entry.Evidence{
		{Source: entry.SrcAssistant, Ref: "chats/h1", Day: "2026-11-28", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "do not push unverified"},
		{Source: entry.SrcAssistant, Ref: "chats/h2", Day: "2026-11-30", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "again do not push unverified"},
	}

	selfFactCand := synthColdEntry("u-selffact", entry.Persona, entry.Action, "works in a synth role", entry.Candidate, "2026-11-25")
	selfFactCand.Type = "role"
	selfFactCand.Last = "2026-11-25"

	sidecarTarget := synthColdEntry("w-sidecar-keep", entry.Workflow, entry.Action, "old candidate kept by sidecar", entry.Candidate, "2026-08-01")
	retiredEnt := synthColdEntry("p-retired", entry.People, entry.Action, "retired person fact", entry.Retired, "2026-08-01")
	retiredEnt.Person = "person:synthpol"
	lowSigRecent := synthColdEntry("w-low-recent", entry.Workflow, entry.Action, "low signal recent action", entry.Candidate, "2026-11-29")
	oldCand := synthColdEntry("w-old-cand", entry.Workflow, entry.Action, "old candidate action", entry.Candidate, "2026-08-05")

	for _, e := range []*entry.Entry{
		hotCls, coldChild, parentRefTarget, hotChildWithColdParent,
		mergedTarget, hotMerged, coveredTarget, hotCovered,
		hardCand, selfFactCand, sidecarTarget, retiredEnt, lowSigRecent, oldCand,
	} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	// Initial retier with empty keep so sidecarTarget starts cold.
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	keep := map[string]bool{sidecarTarget.ID: true}

	// 1. Streaming SelectColdStreaming on unloaded cold tier.
	reStream, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reStream.Lock()
	selStream, err := SelectColdStreaming(reStream.S, asOf, keep)
	reStream.Unlock()
	if err != nil {
		t.Fatalf("SelectColdStreaming: %v", err)
	}
	if reStream.ColdLoaded() {
		t.Fatal("SelectColdStreaming loaded cold tier into memory")
	}

	// 2. Reference SelectCold after AcquireCold.
	reFull, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reFull.Lock()
	rel, err := reFull.AcquireCold()
	if err != nil {
		t.Fatal(err)
	}
	selFull := SelectCold(reFull.S, asOf, keep)
	rel()
	reFull.Unlock()

	if !reflect.DeepEqual(selStream, selFull) {
		t.Fatalf("SelectColdStreaming != SelectCold:\nstream=%+v\nfull  =%+v", selStream, selFull)
	}
}

func TestRetierStreamingEqualsFullRetierAndRehydrate(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	asOf := "2026-12-02"
	asOfNext := "2026-12-03"

	setup := func(dir string) *Store {
		t.Helper()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Lock()
		st.S.ActiveDays = []string{"2026-08-01", asOf, asOfNext}
		cls := synthColdEntry("w-cls-1", entry.Workflow, entry.Class, "verify checksums after copy", entry.Stable, asOf)
		m1 := synthColdEntry("w-act-1", entry.Workflow, entry.Action, "checked sha256 on copy", entry.Dormant, "2026-08-01")
		m1.Parent = cls.ID
		c1 := synthColdEntry("w-cnt-1", entry.Workflow, entry.Action, "skipped checksum once", entry.Dormant, "2026-08-02")
		cls.Members = []string{m1.ID}
		cls.Counters = []string{c1.ID}

		coldPromo := synthColdEntry("i-promo", entry.Interaction, entry.Class, "keep seed packets dry", entry.Dormant, "2026-08-01")
		hotDemote := synthColdEntry("i-demote", entry.Interaction, entry.Class, "older rule becoming dormant", entry.Stable, "2026-08-01")
		pCold := synthColdEntry("p-longtail", entry.People, entry.Action, "rho keeps bees by the pond", entry.Dormant, "2026-08-01")
		pCold.Person = "person:rho"

		for _, e := range []*entry.Entry{cls, m1, c1, coldPromo, hotDemote, pCold} {
			st.S.Entries[e.ID] = e
		}
		st.S.Digests["chats/d1@2026-08-01"] = &Digest{
			Chat: "chats/d1", Day: "2026-08-01", Key: "k1",
			Points: []Point{{Text: "old digest point"}}, Items: []string{"it-1"},
		}
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
		if err := st.Retier(asOf); err != nil {
			t.Fatal(err)
		}
		st.Unlock()
		return st
	}

	dirStream := t.TempDir()
	dirFull := t.TempDir()
	setup(dirStream)
	setup(dirFull)

	// Apply identical mutations on both:
	// - add a new hot action and file it into cls
	// - promote coldPromo (becomes Stable)
	// - demote hotDemote (becomes Dormant)
	// - add a new digest body
	applyMutations := func(st *Store, streaming bool) {
		t.Helper()
		st.Lock()
		defer st.Unlock()
		var rel func()
		if !streaming {
			var err error
			rel, err = st.AcquireCold()
			if err != nil {
				t.Fatal(err)
			}
		} else {
			if err := st.FaultInClosure([]string{"w-cls-1", "i-promo"}); err != nil {
				t.Fatal(err)
			}
		}
		m2 := synthColdEntry("w-act-2", entry.Workflow, entry.Action, "verified checksum on backup", entry.Candidate, "2026-08-03")
		m2.Parent = "w-cls-1"
		st.PutNewEntry(m2)
		cls := st.MutateEntry("w-cls-1")
		cls.Members = append(cls.Members, m2.ID)
		cls.Count = 2

		promo := st.MutateEntry("i-promo")
		promo.Status = entry.Stable
		promo.Last = asOfNext

		demote := st.MutateEntry("i-demote")
		demote.Status = entry.Dormant

		st.S.Digests["chats/d2@2026-12-03"] = &Digest{
			Chat: "chats/d2", Day: asOfNext, Key: "k2",
			Points: []Point{{Text: "new digest point"}}, Items: []string{"it-2"},
		}

		if streaming {
			if st.ColdLoaded() {
				t.Fatal("streaming path unexpectedly loaded whole cold tier")
			}
			if err := st.RetierStreaming(asOfNext); err != nil {
				t.Fatalf("RetierStreaming: %v", err)
			}
		} else {
			rel()
			if err := st.ColdErr(); err != nil {
				t.Fatalf("full retier: %v", err)
			}
			if err := st.Retier(asOfNext); err != nil {
				t.Fatalf("full Retier(asOfNext): %v", err)
			}
		}
	}

	stS, err := Open(dirStream)
	if err != nil {
		t.Fatal(err)
	}
	stF, err := Open(dirFull)
	if err != nil {
		t.Fatal(err)
	}
	applyMutations(stS, true)
	applyMutations(stF, false)

	// Compare manifests (segments SHA256/Bytes/Records + Counts).
	manS := stS.ColdManifest()
	manF := stF.ColdManifest()
	if manS == nil || manF == nil {
		t.Fatalf("missing manifests: stream=%v full=%v", manS, manF)
	}
	if !reflect.DeepEqual(manS.Counts, manF.Counts) {
		t.Fatalf("manifest counts mismatch:\nstream=%+v\nfull  =%+v", manS.Counts, manF.Counts)
	}
	if len(manS.Segments) != len(manF.Segments) {
		t.Fatalf("segment count mismatch: %d vs %d", len(manS.Segments), len(manF.Segments))
	}
	for i := range manS.Segments {
		a, b := manS.Segments[i], manF.Segments[i]
		if a.Kind != b.Kind || a.SHA256 != b.SHA256 || a.Bytes != b.Bytes || a.Records != b.Records {
			t.Fatalf("segment[%d] mismatch:\nstream=%+v\nfull  =%+v", i, a, b)
		}
	}

	// Compare hot entries including MemberSummary and MinReaderVersion.
	reS, err := Open(dirStream)
	if err != nil {
		t.Fatal(err)
	}
	reF, err := Open(dirFull)
	if err != nil {
		t.Fatal(err)
	}
	if reS.S.MinReaderVersion != CurrentReaderVersion || reS.S.MinReaderVersion != reF.S.MinReaderVersion {
		t.Fatalf("MinReaderVersion mismatch: stream=%d full=%d", reS.S.MinReaderVersion, reF.S.MinReaderVersion)
	}
	if !reflect.DeepEqual(reS.S.Entries, reF.S.Entries) {
		t.Fatalf("hot entries (incl MemberSummary) mismatch between RetierStreaming and Retier")
	}

	// Verify lossless Rehydrate round-trip after RetierStreaming.
	reS.Lock()
	if err := reS.Rehydrate(); err != nil {
		t.Fatalf("Rehydrate after RetierStreaming: %v", err)
	}
	reS.Unlock()
	loadedS, err := Load(filepath.Join(dirStream, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	loadedF, err := Load(filepath.Join(dirFull, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loadedS.Entries, loadedF.Entries) {
		t.Fatalf("full loaded entries after Rehydrate differ from reference")
	}
	if !reflect.DeepEqual(loadedS.Digests, loadedF.Digests) {
		t.Fatalf("full loaded digests after Rehydrate differ from reference")
	}
}

func TestFaultInClosurePreservesPublishedCoWProjection(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := "2026-12-02"
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", asOf}
	cls := synthColdEntry("w-cls-cow", entry.Workflow, entry.Class, "always check build logs", entry.Stable, asOf)
	child := synthColdEntry("w-act-cow", entry.Workflow, entry.Action, "checked build logs", entry.Dormant, "2026-08-01")
	child.Parent = cls.ID
	cls.Members = []string{child.ID}
	otherCold := synthColdEntry("w-other-cold", entry.Workflow, entry.Action, "unrelated cold entry", entry.Dormant, "2026-08-01")
	for _, e := range []*entry.Entry{cls, child, otherCold} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	proj := st.ReadProjection(time.Now())
	if proj.Entries[cls.ID].MemberSummary == nil {
		t.Fatal("expected MemberSummary on published hot class")
	}
	if err := st.FaultInClosure([]string{cls.ID}); err != nil {
		t.Fatal(err)
	}
	if st.ColdLoaded() {
		t.Fatal("FaultInClosure must not load the whole cold tier")
	}
	if st.S.Entries[child.ID] == nil {
		t.Fatal("expected cold member faulted into hot state")
	}
	if st.S.Entries[otherCold.ID] != nil {
		t.Fatal("unrelated cold entry must remain unloaded")
	}
	if st.S.Entries[cls.ID].MemberSummary != nil {
		t.Fatal("expected MemberSummary cleared on live mutated class")
	}
	if proj.Entries[cls.ID].MemberSummary == nil {
		t.Fatal("FaultInClosure mutated published CoW projection in place")
	}
	st.Unlock()
}
