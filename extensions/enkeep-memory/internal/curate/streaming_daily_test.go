package curate

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthTieredAction(f entry.Facet, typ, text, sit, choice, obj, ref, day string, st entry.Status) *entry.Entry {
	id := EntryID(f, entry.Action, text, "")
	return &entry.Entry{
		ID:         id,
		Facet:      f,
		Grain:      entry.Action,
		Type:       typ,
		Text:       text,
		Situation:  sit,
		Choice:     choice,
		Object:     obj,
		Status:     st,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Count:      1,
		Chances:    1,
		Sessions:   1,
		First:      day,
		Last:       day,
		ActiveDays: []string{day},
		Kinds:      []string{entry.SrcAssistant},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant,
			Ref:    ref,
			Day:    day,
			N:      1,
			Who:    entry.WhoSelf,
			Role:   "user",
			Quote:  "synthetic quote " + ref,
		}},
	}
}

func synthTieredClass(f entry.Facet, typ, text, sit, choice, obj string, st entry.Status, day string, count int) *entry.Entry {
	id := EntryID(f, entry.Class, text, "")
	return &entry.Entry{
		ID:         id,
		Facet:      f,
		Grain:      entry.Class,
		Type:       typ,
		Text:       text,
		Situation:  sit,
		Choice:     choice,
		Object:     obj,
		Status:     st,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Count:      count,
		Chances:    count,
		Sessions:   count,
		First:      day,
		Last:       day,
		ActiveDays: []string{day},
		Kinds:      []string{entry.SrcAssistant},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
	}
}

// TestStreamingRecallAndReadOnlyPassEqualFullAcrossBatches verifies that recallStreamingBatch and
// SimulateDailyReadOnlyPassDetailed produce 100% bit-for-bit identical candidates, match counts, and
// HitSetSHA256 compared to full AcquireCold across multiple streaming batches (> 1,100 cold entries,
// > recallAll=60 candidates per action, mixed types/objects/origins/scopes/facets).
func TestStreamingRecallAndReadOnlyPassEqualFullAcrossBatches(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := "2026-12-02"
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", "2026-12-01", asOf}

	// Build > 1,100 cold classes across multiple types & facets (> 2 streaming batches of 512),
	// plus hot classes and pending actions across facets.
	types := []string{"review", "release", "testing", "reporting", "tooling", "planning"}
	for i := 0; i < 650; i++ {
		typ := types[i%len(types)]
		obj := ""
		if i%11 == 0 {
			obj = "garden-shed"
		}
		cls := synthTieredClass(
			entry.Workflow, typ,
			fmt.Sprintf("workflow cold class %04d verify %s checks", i, typ),
			fmt.Sprintf("during %s phase %d", typ, i%7),
			"run deterministic check", obj,
			entry.Dormant, "2026-08-01", 1+(i%9),
		)
		st.S.Entries[cls.ID] = cls
	}
	for i := 0; i < 500; i++ {
		act := synthTieredAction(
			entry.Tools, "machine",
			fmt.Sprintf("cold tool pending action %04d on garden-shed", i),
			"potting seedlings", "use the shed bench", "garden-shed",
			fmt.Sprintf("chats/tool-%04d", i), "2026-08-01", entry.Dormant,
		)
		st.S.Entries[act.ID] = act
	}
	// Hot classes (including SelfReport bonus and scope-filtered entries).
	for i := 0; i < 30; i++ {
		typ := types[i%len(types)]
		cls := synthTieredClass(
			entry.Workflow, typ,
			fmt.Sprintf("workflow hot class %02d verify %s checks", i, typ),
			"during review phase", "check diffs first", "garden-shed",
			entry.Stable, asOf, 4+i,
		)
		if i%5 == 0 {
			cls.Origin = entry.SelfReport
		}
		if i%4 == 0 {
			cls.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}}
		}
		st.S.Entries[cls.ID] = cls
	}
	// World facts (subject + date ordering) and People classes (person filtering).
	wOld := synthTieredAction(entry.World, "status", "project-alpha uses Go 1.25", "", "", "", "chats/w1", "2026-08-01", entry.Dormant)
	wOld.Subject = "project:alpha"
	wNew := synthTieredAction(entry.World, "status", "project-alpha migrated to Go 1.25.2", "", "", "", "chats/w2", asOf, entry.Candidate)
	wNew.Subject = "project:alpha"
	wNew.Flags = []string{"durable"}
	pCls := synthTieredClass(entry.People, "style", "user-b prefers tulips in the front bed", "", "", "", entry.Dormant, "2026-08-01", 2)
	pCls.Person = "person:user-b"
	pAct := synthTieredAction(entry.People, "style", "user-b asked for tulip bulbs for the front bed", "", "", "", "chats/p1", asOf, entry.Candidate)
	pAct.Person = "person:user-b"
	pAct.Flags = []string{"durable"}

	// Pending hot actions in Workflow that exceed recallAll (60) candidates across hot + cold.
	var probeActions []*entry.Entry
	for i := 0; i < 6; i++ {
		a := synthTieredAction(
			entry.Workflow, types[i],
			fmt.Sprintf("verify %s checks before merging batch %d", types[i], i),
			fmt.Sprintf("during %s phase 0", types[i]),
			"run deterministic check", "garden-shed",
			fmt.Sprintf("chats/wf-pend-%d", i), asOf, entry.Candidate,
		)
		a.Flags = []string{"durable"}
		if i%2 == 1 {
			a.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}}
		}
		st.S.Entries[a.ID] = a
		probeActions = append(probeActions, a)
	}
	for _, e := range []*entry.Entry{wOld, wNew, pCls, pAct} {
		st.S.Entries[e.ID] = e
	}
	probeActions = append(probeActions, wNew, pAct)

	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	// 1. Streaming path (cold unloaded).
	reS, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reS.Lock()
	streamPass := SimulateDailyReadOnlyPassDetailed(reS.S, asOf)
	streamRecalled := recallStreamingBatch(reS.S, probeActions, recallTop)
	if reS.ColdLoaded() {
		t.Fatal("streaming pass loaded cold tier")
	}
	reS.Unlock()

	if !streamPass.Streaming || streamPass.ColdBatchesRead < 4 {
		t.Fatalf("expected multi-batch streaming pass, got %+v", streamPass)
	}
	if streamPass.MaxBatchEntries > store.DefaultColdStreamBatchSize {
		t.Fatalf("MaxBatchEntries=%d exceeded %d", streamPass.MaxBatchEntries, store.DefaultColdStreamBatchSize)
	}

	// 2. Full AcquireCold reference path.
	reF, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reF.Lock()
	rel, err := reF.AcquireCold()
	if err != nil {
		t.Fatal(err)
	}
	fullPass := SimulateDailyReadOnlyPassDetailed(reF.S, asOf)
	for _, a := range probeActions {
		got := streamRecalled[a.ID]
		want := recall(reF.S, a, recallTop)
		gotIDs := make([]string, len(got))
		for i, e := range got {
			gotIDs[i] = e.ID
		}
		wantIDs := make([]string, len(want))
		for i, e := range want {
			wantIDs[i] = e.ID
		}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("recall mismatch for %s (%s):\nstream=%v\nfull  =%v", a.ID, a.Facet, gotIDs, wantIDs)
		}
	}
	rel()
	reF.Unlock()

	if streamPass.PendingActions != fullPass.PendingActions ||
		streamPass.CandidateMatches != fullPass.CandidateMatches ||
		streamPass.HitSetSHA256 != fullPass.HitSetSHA256 {
		t.Fatalf("SimulateDailyReadOnlyPass mismatch:\nstream=%+v\nfull  =%+v", streamPass, fullPass)
	}
}

// TestStreamingConsolidateEqualsFullAcquireCold constructs identical tiered corpora covering:
//   - cross-tier filing (hot action -> cold class promoting it to Stable; cold action -> hot class with cold members)
//   - fuzzy hard-merge via sameClass (bigram Jaccard >= 0.85 against a cold class)
//   - counter-example counting pushing a hot class with cold members into Shifting
//   - replacement/invalidation of a cold class
//   - retirement of a bad cold World relation (cleanRelations) + dormancy settling of an old cold candidate
//   - multiple streaming cold batches (> 600 cold entries)
//
// It asserts that the streaming Daily consolidation + RetierStreaming path produces 100% identical run counts,
// final entries, ActiveDays/Types, and 4K/16K compiled exits compared to full AcquireCold consolidation.
func TestStreamingConsolidateEqualsFullAcquireCold(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	baseDay := "2026-08-01"
	day := "2026-12-02"
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)

	// Build 100 active days so an old candidate from 2026-08-01 crosses dormantActiveDays (90) on 2026-12-02.
	var activeDays []string
	startDate := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 100; d++ {
		activeDays = append(activeDays, startDate.AddDate(0, 0, d).Format("2006-01-02"))
	}
	activeDays = append(activeDays, "2026-11-30", "2026-12-01", day)

	seedDir := func(dir string) (ids map[string]string) {
		t.Helper()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Lock()
		st.S.ActiveDays = slices.Clone(activeDays)
		ids = map[string]string{}

		// 1. Hot Stable class whose 3 existing members are cold (Dormant/old actions).
		hotCls := synthTieredClass(entry.Judgement, "priority", "prefer minimal reversible patches first", "scoping fixes", "small reversible steps", "", entry.Stable, "2026-11-29", 3)
		for i, md := range []string{"2026-11-27", "2026-11-28", "2026-11-29"} {
			m := synthTieredAction(entry.Judgement, "priority", fmt.Sprintf("kept fix %d small and reversible", i+1), "scoping fixes", "small reversible steps", "", fmt.Sprintf("chats/rev-%d", i+1), md, entry.Dormant)
			m.Parent = hotCls.ID
			hotCls.Members = append(hotCls.Members, m.ID)
			st.S.Entries[m.ID] = m
		}
		recount(st.S, hotCls)
		hotCls.Status = entry.Stable
		st.S.Entries[hotCls.ID] = hotCls
		ids["hotCls"] = hotCls.ID

		// 2. Cold Candidate class with 1 existing cold member; filing a 2nd recent hot action promotes it to Stable!
		coldPromoCls := synthTieredClass(entry.Workflow, "testing", "always water seedlings from the rain barrel", "watering seedlings", "rain barrel watering", "rain-barrel", entry.Candidate, "2026-10-15", 1)
		cm1 := synthTieredAction(entry.Workflow, "testing", "watered seedlings from the rain barrel", "watering seedlings", "rain barrel watering", "rain-barrel", "chats/water-1", "2026-10-15", entry.Candidate)
		cm1.Parent = coldPromoCls.ID
		coldPromoCls.Members = []string{cm1.ID}
		recount(st.S, coldPromoCls)
		coldPromoCls.Status = entry.Candidate
		st.S.Entries[coldPromoCls.ID] = coldPromoCls
		st.S.Entries[cm1.ID] = cm1
		ids["coldPromoCls"] = coldPromoCls.ID

		// 3. Cold class targeted by fuzzy sameClass hard-merge (Jaccard >= 0.85).
		coldFuzzyCls := synthTieredClass(entry.Interaction, "reporting", "label jam jars with the boiling date before pantry shelving", "pantry shelving", "date labels first", "", entry.Candidate, "2026-10-20", 1)
		fm1 := synthTieredAction(entry.Interaction, "reporting", "asked for jam jar date labels before shelving", "pantry shelving", "date labels first", "", "chats/fuz-1", "2026-10-20", entry.Candidate)
		fm1.Parent = coldFuzzyCls.ID
		coldFuzzyCls.Members = []string{fm1.ID}
		recount(st.S, coldFuzzyCls)
		st.S.Entries[coldFuzzyCls.ID] = coldFuzzyCls
		st.S.Entries[fm1.ID] = fm1
		ids["coldFuzzyCls"] = coldFuzzyCls.ID

		// 4. Cold class to be invalidated/replaced by a newer action.
		coldReplaceCls := synthTieredClass(entry.Tools, "runtime", "legacy build host uses node 18 runtime", "building frontend", "use node 18", "build-host", entry.Candidate, "2026-10-10", 1)
		rm1 := synthTieredAction(entry.Tools, "runtime", "used node 18 on build host", "building frontend", "use node 18", "build-host", "chats/rep-1", "2026-10-10", entry.Candidate)
		rm1.Parent = coldReplaceCls.ID
		coldReplaceCls.Members = []string{rm1.ID}
		recount(st.S, coldReplaceCls)
		st.S.Entries[coldReplaceCls.ID] = coldReplaceCls
		st.S.Entries[rm1.ID] = rm1
		ids["coldReplaceCls"] = coldReplaceCls.ID

		// 5. Cold old candidate that should settle to Dormant after > 90 quiet active days (standalone so not pending).
		coldAging := synthTieredAction(entry.Workflow, "misc", "old one-off workflow action that should go dormant", "", "", "", "chats/age-1", baseDay, entry.Candidate)
		coldAging.Flags = []string{flagStandalone}
		st.S.Entries[coldAging.ID] = coldAging
		ids["coldAging"] = coldAging.ID

		// 6. Cold bad World relation involving a bot that cleanRelations must retire.
		badRel := synthTieredClass(entry.World, "", "alert-bot owns deploy-pipeline", "", "", "", entry.Candidate, "2026-10-01", 1)
		badRel.Subject = "person:alert-bot"
		badRel.Predicate = "owns"
		badRel.Target = "project:deploy-pipeline"
		badRel.Evidence = []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/bot-1", Day: "2026-10-01", N: 1, Role: "bot", Who: "person:alert-bot", Quote: "alert-bot owns deploy-pipeline"}}
		st.S.Entries[badRel.ID] = badRel
		ids["badRel"] = badRel.ID

		// 7. Pending actions:
		// a) Hot action filing into coldPromoCls -> promotes coldPromoCls to Stable
		aPromo := synthTieredAction(entry.Workflow, "testing", "watered every seedling tray from the rain barrel", "watering seedlings", "rain barrel watering", "rain-barrel", "chats/water-2", day, entry.Candidate)
		aPromo.Flags = []string{"durable"}
		// b) Hot action countering hotCls -> moves hotCls to Shifting (1 recent counter / 4 recent chances = 25%)
		aCounter := synthTieredAction(entry.Judgement, "priority", "did a large rewrite all at once instead of small steps", "scoping fixes", "big rewrite", "", "chats/rev-neg", day, entry.Candidate)
		aCounter.Flags = []string{"durable"}
		// c) Hot action whose model asks "new" with near-identical wording to coldFuzzyCls -> hard-merged!
		aFuzzy := synthTieredAction(entry.Interaction, "reporting", "give jam jars the boiling date label before pantry shelving please", "pantry shelving", "date labels first", "", "chats/fuz-2", day, entry.Candidate)
		aFuzzy.Flags = []string{"durable"}
		// d) Hot action replacing coldReplaceCls -> invalidates coldReplaceCls + creates new class
		aReplace := synthTieredAction(entry.Tools, "runtime", "build host upgraded to node 24 runtime", "building frontend", "use node 24", "build-host", "chats/rep-2", day, entry.Candidate)
		aReplace.Flags = []string{"durable"}
		// e) Cold pending action (Dormant) filing into hotCls (or marked standalone) across batch boundary
		aColdPend := synthTieredAction(entry.Workflow, "misc", "cold pending action standalone check", "", "", "", "chats/cold-p1", "2026-10-12", entry.Candidate)

		for _, e := range []*entry.Entry{aPromo, aCounter, aFuzzy, aReplace, aColdPend} {
			st.S.Entries[e.ID] = e
		}
		ids["aPromo"] = aPromo.ID
		ids["aCounter"] = aCounter.ID
		ids["aFuzzy"] = aFuzzy.ID
		ids["aReplace"] = aReplace.ID
		ids["aColdPend"] = aColdPend.ID

		// 8. > 600 standalone cold filler entries so streaming crosses multiple 512-entry batches.
		for i := 0; i < 620; i++ {
			f := synthTieredAction(entry.Workflow, "filler", fmt.Sprintf("synthetic standalone filler %04d", i), "", "", "", fmt.Sprintf("chats/fill-%04d", i), baseDay, entry.Dormant)
			f.Flags = []string{flagStandalone}
			st.S.Entries[f.ID] = f
		}

		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
		if err := st.Retier(day); err != nil {
			t.Fatal(err)
		}
		st.Unlock()
		return ids
	}

	makeModel := func() *funcModel {
		return &funcModel{answer: func(step string, in map[string]any) any {
			its, texts := items(in)
			var ds []map[string]any
			for _, it := range its {
				id := it["id"].(string)
				txt := it["text"].(string)
				cands := it["candidates"].([]any)
				switch {
				case strings.Contains(txt, "watered every seedling tray"):
					for _, c := range cands {
						if strings.Contains(texts[c.(string)], "always water seedlings from") {
							ds = append(ds, map[string]any{"item": id, "action": "file", "entry": c, "reason": "same testing rule"})
							break
						}
					}
				case strings.Contains(txt, "large rewrite all at once"):
					for _, c := range cands {
						if strings.Contains(texts[c.(string)], "minimal reversible patches") {
							ds = append(ds, map[string]any{"item": id, "action": "counter", "entry": c, "reason": "counter example"})
							break
						}
					}
				case strings.Contains(txt, "give jam jars the boiling date"):
					// Propose a "new" class whose text has >= 0.85 bigram Jaccard with coldFuzzyCls to trigger hard-merge.
					ds = append(ds, map[string]any{
						"item": id, "action": "new", "reason": "new reporting class",
						"new": map[string]any{
							"key":  "k-fuzzy",
							"type": "reporting",
							"text": "label jam jars with the boiling date before pantry shelf",
						},
					})
				case strings.Contains(txt, "upgraded to node 24"):
					for _, c := range cands {
						if strings.Contains(texts[c.(string)], "node 18 runtime") {
							ds = append(ds, map[string]any{"item": id, "action": "replaces", "entry": c, "reason": "runtime upgraded"})
							break
						}
					}
				default:
					ds = append(ds, map[string]any{"item": id, "action": "none", "reason": "one-off"})
				}
			}
			return map[string]any{"decisions": ds}
		}}
	}

	dirStream := t.TempDir()
	dirFull := t.TempDir()
	ids := seedDir(dirStream)
	seedDir(dirFull)

	runPath := func(dir string, streaming bool) (*store.Run, *store.State) {
		t.Helper()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		c := &Curator{St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }, Live: &Live{}, Workers: 2}
		run := &store.Run{ID: "daily-eq", Counts: map[string]int{}}
		st.Lock()
		var rel func()
		if !streaming {
			rel, err = st.AcquireCold()
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Consolidate(context.Background(), makeModel(), day, run); err != nil {
			t.Fatalf("streaming=%v Consolidate: %v", streaming, err)
		}
		if streaming {
			if st.ColdLoaded() {
				t.Fatal("streaming Consolidate loaded full cold tier into memory")
			}
			if err := st.RetierStreaming(day); err != nil {
				t.Fatalf("RetierStreaming: %v", err)
			}
		} else {
			rel()
			if err := st.ColdErr(); err != nil {
				t.Fatalf("full retier: %v", err)
			}
		}
		st.Unlock()
		loaded, err := store.Load(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		return run, loaded
	}

	runS, stateS := runPath(dirStream, true)
	runF, stateF := runPath(dirFull, false)

	// 1. Verify expected semantic outcomes actually occurred in both paths.
	if stateS.Entries[ids["coldPromoCls"]].Status != entry.Stable {
		t.Fatalf("expected coldPromoCls promoted to Stable, got %s", stateS.Entries[ids["coldPromoCls"]].Status)
	}
	if stateS.Entries[ids["hotCls"]].Status != entry.Shifting {
		t.Fatalf("expected hotCls shifted by counter-example, got %s (count=%d chances=%d)",
			stateS.Entries[ids["hotCls"]].Status, stateS.Entries[ids["hotCls"]].Count, stateS.Entries[ids["hotCls"]].Chances)
	}
	if runS.Counts["consolidate_hard_merged"] != 1 {
		t.Fatalf("expected 1 fuzzy hard-merge against cold class, got %v", runS.Counts)
	}
	if stateS.Entries[ids["coldReplaceCls"]].ValidTo != day {
		t.Fatalf("expected coldReplaceCls invalidated on %s, got %q", day, stateS.Entries[ids["coldReplaceCls"]].ValidTo)
	}
	if stateS.Entries[ids["coldAging"]].Status != entry.Dormant {
		t.Fatalf("expected coldAging settled to Dormant, got %s", stateS.Entries[ids["coldAging"]].Status)
	}
	if stateS.Entries[ids["badRel"]].Status != entry.Retired {
		t.Fatalf("expected badRel retired by cleanRelations, got %s", stateS.Entries[ids["badRel"]].Status)
	}

	// 2. Assert 100% equivalence between Streaming and Full AcquireCold paths!
	if !reflect.DeepEqual(runS.Counts, runF.Counts) {
		t.Fatalf("run.Counts mismatch:\nstream=%v\nfull  =%v", runS.Counts, runF.Counts)
	}
	if !slices.Equal(stateS.ActiveDays, stateF.ActiveDays) {
		t.Fatalf("ActiveDays mismatch:\nstream=%v\nfull  =%v", stateS.ActiveDays, stateF.ActiveDays)
	}
	if !reflect.DeepEqual(stateS.Types, stateF.Types) {
		t.Fatalf("Types mismatch:\nstream=%+v\nfull  =%+v", stateS.Types, stateF.Types)
	}
	if len(stateS.Entries) != len(stateF.Entries) {
		t.Fatalf("entry count mismatch: stream=%d full=%d", len(stateS.Entries), len(stateF.Entries))
	}
	for id, es := range stateS.Entries {
		ef := stateF.Entries[id]
		if !reflect.DeepEqual(es, ef) {
			t.Fatalf("entry %s mismatch:\nstream=%+v\nfull  =%+v", id, es, ef)
		}
	}

	// 3. Assert 4K & 16K resident + HubPageWith exits on re-opened tiered states are byte-for-byte identical.
	openS, err := store.Open(dirStream)
	if err != nil {
		t.Fatal(err)
	}
	openF, err := store.Open(dirFull)
	if err != nil {
		t.Fatal(err)
	}
	for _, budget := range []int{4096, 16384} {
		rsS, _ := memsrc.CompileResidentWithOptions(openS.S, nil, budget, memsrc.CompileOptions{AsOfDay: day})
		rsF, _ := memsrc.CompileResidentWithOptions(openF.S, nil, budget, memsrc.CompileOptions{AsOfDay: day})
		if !reflect.DeepEqual(rsS, rsF) {
			t.Fatalf("resident(%d) exit mismatch:\nstream=%+v\nfull  =%+v", budget, rsS, rsF)
		}
		pgS, cntS, err := memsrc.HubPageWith(openS.S, nil, nil, memsrc.Params{Contribution: "enkeep", Limit: 500, ResidentBytes: budget, AsOfDay: day})
		if err != nil {
			t.Fatal(err)
		}
		pgF, cntF, err := memsrc.HubPageWith(openF.S, nil, nil, memsrc.Params{Contribution: "enkeep", Limit: 500, ResidentBytes: budget, AsOfDay: day})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(pgS, pgF) || cntS != cntF {
			t.Fatalf("HubPageWith(%d) mismatch: cntS=%+v cntF=%+v", budget, cntS, cntF)
		}
	}
}

// TestObserveAndRunDailyStreamingKeepsColdUnloaded verifies that Observe merges into an existing cold entry
// without loading the whole cold tier and that RunDaily commits cleanly in streaming mode.
func TestObserveAndRunDailyStreamingKeepsColdUnloaded(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	day := "2026-12-02"
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)

	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", day}
	coldObs := synthTieredAction(entry.Interaction, "correction", "keep deployment checklists short", "", "", "", "chats/obs-1", "2026-08-01", entry.Dormant)
	coldRet := synthTieredAction(entry.Interaction, "correction", "retired obsolete checklist rule", "", "", "", "chats/ret-1", "2026-08-01", entry.Retired)
	hotKeep := synthTieredClass(entry.Interaction, "reporting", "stack jam jars with labels facing out", "", "", "", entry.Stable, day, 3)
	for _, e := range []*entry.Entry{coldObs, coldRet, hotKeep} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(day); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	re, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: fx, St: re, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }, Live: &Live{}}
	re.Lock()
	if re.ColdLoaded() {
		t.Fatal("expected cold unloaded on open")
	}
	// Observing same text as a retired cold entry must not resurrect it and must not load cold tier.
	if got := c.Observe(synthTieredAction(entry.Interaction, "correction", "retired obsolete checklist rule", "", "", "", "chats/ret-2", day, entry.Candidate), "r1"); got != "" {
		t.Fatalf("retired cold entry was resurrected: %q", got)
	}
	if re.S.Entries[coldRet.ID] != nil || re.ColdLoaded() {
		t.Fatalf("retired cold entry entered hot or loaded cold: hot=%v loaded=%v", re.S.Entries[coldRet.ID] != nil, re.ColdLoaded())
	}
	// Observing same text as a live cold entry must merge its sighting into the existing cold entry.
	mergedID := c.Observe(synthTieredAction(entry.Interaction, "correction", "keep deployment checklists short", "", "", "", "chats/obs-2", day, entry.Candidate), "r1")
	if mergedID != coldObs.ID {
		t.Fatalf("got id=%q want %q", mergedID, coldObs.ID)
	}
	if re.ColdLoaded() {
		t.Fatal("Observe loaded the entire cold tier")
	}
	if e := re.S.Entries[coldObs.ID]; e == nil || len(e.Evidence) != 2 || e.Count != 2 {
		t.Fatalf("cold entry did not merge cleanly: %+v", e)
	}
	re.Unlock()

	// RunDaily (0 sources, 0 model) runs streaming consolidate + RetierStreaming while keeping cold unloaded.
	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	re.Lock()
	loaded := re.ColdLoaded()
	re.Unlock()
	if loaded {
		t.Fatal("RunDaily left full cold tier loaded in memory")
	}
	full, err := store.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Entries) != 3 {
		t.Fatalf("entries=%d want 3", len(full.Entries))
	}
	if full.Entries[coldObs.ID].Count != 2 || len(full.Entries[coldObs.ID].Evidence) != 2 {
		t.Fatalf("merged sighting lost after RunDaily RetierStreaming: %+v", full.Entries[coldObs.ID])
	}
}

func TestSettleSubsetStreamingRecordsClaimsShadowDiffWithoutPayload(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")
	t.Setenv(ApplicabilityMergeEnv, "")
	t.Setenv("ENKEEP_COLD_TIER", "on")
	const (
		today = "2026-12-15"
		id    = "synth-shadow-streaming"
		text  = "SYNTHETIC-CLAIMS-SHADOW-TEXT-STREAMING"
	)
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	target := newClaimsShadowDiffExpiringEntry(t, id, text)
	coldRetired := &entry.Entry{
		ID: "synth-shadow-cold-retired", Facet: entry.Workflow, Grain: entry.Action,
		Text: "SYNTHETIC-COLD-RETIRED", Status: entry.Retired, Origin: entry.Behavior,
		First: "2026-01-01", Last: "2026-01-02", Count: 1,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/synth-shadow-cold", Day: "2026-01-01",
			Who: entry.WhoSelf, Role: "user",
		}},
	}
	st.S.Entries[id] = target
	st.S.Entries[coldRetired.ID] = coldRetired
	st.S.ActiveDays = []string{"2026-12-01", today}
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("save before cold tier: %v", err)
	}
	if err := st.Retier(today); err != nil {
		st.Unlock()
		t.Fatalf("retier: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("close after retier: %v", err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen cold store: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	if !st2.S.HasColdStore() {
		t.Fatal("test setup did not produce a cold store")
	}
	e := st2.S.Entries[id]
	if e == nil {
		t.Fatalf("target entry %q is not in the hot state", id)
	}

	cfg := Defaults()
	cfg.ClaimsRead = ClaimsReadShadow
	cfg.ApplicabilityMerge = ApplicabilityMergeOff
	c := &Curator{St: st2, Cfg: cfg}
	oldDec, _ := SettleWithMode(st2.S, e, tally(st2.S, e), today, ApplicabilityMergeOff)
	if oldDec.Status != entry.Stable {
		t.Fatalf("legacy fixture status = %q, want stable", oldDec.Status)
	}
	newDec := Decision{Status: entry.Retired, Why: "all claim groups expired"}
	run := &store.Run{ID: "run-shadow-streaming", Counts: map[string]int{}}
	logs := captureClaimsShadowDiffLog(t)

	func() {
		st2.Lock()
		defer st2.Unlock()
		c.settleSubsetStreaming(today, run, nil)
	}()

	assertClaimsShadowDiffRecorded(t, run, logs.String(), id, text, oldDec, newDec, "claims_expired")
}
