package memsrc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func resetAllCaches() {
	ClearPagePoolCache()
}

func makeSyntheticState(n int, day string) (*store.State, *profile.Summary, []Extra) {
	st := &store.State{
		Entries: make(map[string]*entry.Entry, n),
		Types:   map[entry.Facet][]entry.TypeDef{},
		Contacts: map[string]*entry.Contact{
			"person:synthpol": {Person: "person:synthpol", Name: "SynthPol"},
		},
	}
	facets := []entry.Facet{
		entry.Interaction, entry.Tools, entry.Judgement, entry.Workflow, entry.World, entry.Persona,
	}
	statuses := []entry.Status{
		entry.Stable, entry.Candidate, entry.Dormant, entry.Shifting,
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("e-%06d", i)
		f := facets[i%len(facets)]
		s := statuses[i%len(statuses)]
		e := &entry.Entry{
			ID:      id,
			Facet:   f,
			Status:  s,
			Type:    "preference",
			Text:    fmt.Sprintf("Entry %d statement about workflow and tool usage", i),
			First:   "2026-10-01",
			Last:    day,
			Updated: day,
			Count:   1 + (i % 5),
			Tagged:  i%3 != 0,
		}
		if i%10 == 0 {
			e.Evidence = []entry.Evidence{{Who: entry.WhoSelf, Day: day, Quote: fmt.Sprintf("原话内容第 %d 条", i)}}
		}
		if i%25 == 0 {
			e.Facet = entry.Tools
			e.MemoryClass = entry.ClassOpsRunbook
			e.Last = "2026-09-01" // > 60d old ops runbook
		}
		if i%40 == 0 {
			e.Facet = entry.World
			e.Predicate = "about"
			e.Subject = "proj-a"
			e.Target = "proj-b"
		}
		if i == 1 {
			e.Pinned = true
			e.Origin = entry.SelfReport
			e.Facet = entry.Interaction
			e.Status = entry.Stable
			e.Text = "Always water the basil before the tomatoes"
		}
		st.Entries[id] = e
	}
	sum := &profile.Summary{
		SourceCount: n,
		Day:         day,
		Overview:    "Prefers terracotta pots and early-morning watering in summer.",
		Recent:      []string{"Optimizing memory.entries latency"},
		Sections: []profile.Section{
			{
				Facet:   entry.Interaction,
				Summary: "Terracotta pots and seed trays.",
				Points:  []profile.Point{{Text: "Water early"}},
			},
		},
	}
	extras := []Extra{
		{
			Entry:  Entry{ID: "ov:prof:1", Text: "Profile L1 summary", Facet: string(entry.Persona), Status: "active", Rank: 950},
			Last:   day,
			Score:  90,
			Kind:   entry.KindUnderstanding,
			L1Kind: BucketProfile,
			Body:   "Profile L1 summary",
		},
		{
			Entry:  Entry{ID: "ov:prin:1", Text: "Principle L1 summary", Facet: string(entry.Judgement), Status: "active", Rank: 940},
			Last:   day,
			Score:  88,
			Kind:   entry.KindUnderstanding,
			L1Kind: BucketPrinciple,
			Body:   "Principle L1 summary",
		},
		{
			Entry:  Entry{ID: "ov:cont:1", Text: "Contract L1 rule", Facet: string(entry.Interaction), Status: "active", Rank: 960},
			Last:   day,
			Score:  95,
			Kind:   entry.KindRules,
			L1Kind: BucketContract,
			Hard:   true,
			Body:   "Contract L1 rule",
		},
	}
	return st, sum, extras
}

func collectAllPages(t *testing.T, st *store.State, sum *profile.Summary, extras []Extra, limit, room int, resetEachPage bool) ([]Result, []Counts) {
	t.Helper()
	var results []Result
	var counts []Counts
	after := ""
	for {
		if resetEachPage {
			resetAllCaches()
		}
		res, c, err := PageWith(st, sum, extras, Params{
			Contribution:  "memory",
			Limit:         limit,
			After:         after,
			ResidentBytes: room,
		})
		if err != nil {
			t.Fatalf("PageWith(after=%q) error: %v", after, err)
		}
		results = append(results, res)
		counts = append(counts, c)
		if !res.HasMore {
			break
		}
		after = res.After
	}
	return results, counts
}

func assertPagesEqual(t *testing.T, label string, wantRes []Result, wantCnt []Counts, gotRes []Result, gotCnt []Counts) {
	t.Helper()
	if len(wantRes) != len(gotRes) {
		t.Fatalf("%s: page count mismatch: want %d, got %d", label, len(wantRes), len(gotRes))
	}
	for i := range wantRes {
		if wantCnt[i] != gotCnt[i] {
			t.Fatalf("%s page %d: counts mismatch: want %+v, got %+v", label, i, wantCnt[i], gotCnt[i])
		}
		wb, err := json.Marshal(wantRes[i])
		if err != nil {
			t.Fatal(err)
		}
		gb, err := json.Marshal(gotRes[i])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(wb, gb) {
			t.Fatalf("%s page %d: JSON mismatch:\nwant: %s\ngot:  %s", label, i, wb, gb)
		}
	}
}

func TestPagePoolCacheEquivalence(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st, sum, extras := makeSyntheticState(120, "2026-11-29")

	// 1. Multi-page traversal: cold (reset every page) vs warm (single cache build).
	coldRes, coldCnt := collectAllPages(t, st, sum, extras, 17, 4096, true)
	resetAllCaches()
	warmRes, warmCnt := collectAllPages(t, st, sum, extras, 17, 4096, false)
	assertPagesEqual(t, "multi-page 4096", coldRes, coldCnt, warmRes, warmCnt)
	if len(warmRes) < 5 {
		t.Fatalf("expected >= 5 pages, got %d", len(warmRes))
	}

	// 2. Different ResidentBytes on the same *store.State must not cross-hit.
	coldRes16k, coldCnt16k := collectAllPages(t, st, sum, extras, 25, 16384, true)
	warmRes16k, warmCnt16k := collectAllPages(t, st, sum, extras, 25, 16384, false)
	assertPagesEqual(t, "residentBytes 16384", coldRes16k, coldCnt16k, warmRes16k, warmCnt16k)

	// 3. Different sum (nil vs non-nil, and in-place mutation of sum) must not return stale data.
	coldNilSum, coldNilSumCnt := collectAllPages(t, st, nil, extras, 50, 4096, true)
	warmNilSum, warmNilSumCnt := collectAllPages(t, st, nil, extras, 50, 4096, false)
	assertPagesEqual(t, "nil sum", coldNilSum, coldNilSumCnt, warmNilSum, warmNilSumCnt)

	sum.Overview = "Updated overview text in place"
	warmMutSum, warmMutSumCnt := collectAllPages(t, st, sum, extras, 50, 4096, false)
	coldMutSum, coldMutSumCnt := collectAllPages(t, st, sum, extras, 50, 4096, true)
	assertPagesEqual(t, "mutated sum", coldMutSum, coldMutSumCnt, warmMutSum, warmMutSumCnt)

	// 4. Different extras (in-place mutation and fresh copy) must not return stale data.
	extrasCopy := append([]Extra(nil), extras...)
	warmCopyExtras, warmCopyExtrasCnt := collectAllPages(t, st, sum, extrasCopy, 50, 4096, false)
	assertPagesEqual(t, "cloned extras", coldMutSum, coldMutSumCnt, warmCopyExtras, warmCopyExtrasCnt)

	extras[2].Body = "Mutated contract body in place"
	extras[2].Entry.Text = "Mutated contract body in place"
	warmMutExtras, warmMutExtrasCnt := collectAllPages(t, st, sum, extras, 50, 4096, false)
	coldMutExtras, coldMutExtrasCnt := collectAllPages(t, st, sum, extras, 50, 4096, true)
	assertPagesEqual(t, "mutated extras", coldMutExtras, coldMutExtrasCnt, warmMutExtras, warmMutExtrasCnt)

	// 5. New *store.State replaces active cached state cleanly.
	st2, sum2, extras2 := makeSyntheticState(40, "2026-11-29")
	warmSt2, warmSt2Cnt := collectAllPages(t, st2, sum2, extras2, 15, 4096, false)
	coldSt2, coldSt2Cnt := collectAllPages(t, st2, sum2, extras2, 15, 4096, true)
	assertPagesEqual(t, "new state st2", coldSt2, coldSt2Cnt, warmSt2, warmSt2Cnt)
}

func makeSyntheticV05Extra(day string) Extra {
	return Extra{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID: "lg-cache-1", Kind: entry.LedgerKindGuardrail, Scope: "global",
				Text: "不要把发黄的罗勒叶误解为缺水", Status: entry.LedgerStatusActive,
				GuardrailExempt: true, Origin: "seed_confirmed", LastEvidenceAt: day,
			},
			{
				ID: "lr-cache-1", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				CompactText: "果酱装罐前先用温度计测一遍糖浆", Status: entry.LedgerStatusHard,
				HardReason: "user_confirmed", ViolationCount: 3, LastEvidenceAt: day,
			},
			{
				ID: "lr-cache-prop", Kind: entry.LedgerKindRule, Scope: "global",
				Text: "待确认的规则提议在 HubPageWith 中应被扣留", Status: entry.LedgerStatusProposed,
				LastEvidenceAt: day,
			},
		},
		Portrait: &entry.PortraitExportView{
			GeneratedAt: day + "T08:00:00Z",
			DataThrough: day,
			BioOverview: "注重占位课题甲与花园整理的占位人物。",
			Claims: []entry.PortraitExportClaim{
				{
					ID: "pt-cache-id", Dimension: entry.PortraitDimIdentityStage, Status: entry.PortraitStatusConfirmed,
					Text: "持续打理社区果园并修补旧自行车。", UpdatedAt: day,
				},
				{
					ID: "pt-cache-emo", Dimension: entry.PortraitDimEmotionStress, Status: entry.PortraitStatusConfirmed,
					Text: "雨季来临前倾向给果树搭起防雨棚。", Categories: []string{entry.CatEmotion}, UpdatedAt: day,
				},
			},
		},
		PersonPortraits: []entry.PersonPortraitExport{
			{
				Person:          "person:p-cache-a",
				Name:            "占位伙伴甲",
				Aliases:         []string{"PartnerA"},
				PortraitTier:    entry.PortraitTierFocus,
				Facts:           []string{"负责示例服务验收"},
				PortraitSummary: "擅长嫁接苹果树与修剪葡萄藤。",
				Inferred:        []string{"偏好用陶盆育苗"},
				UpdatedAt:       day,
			},
		},
	}
}

// TestHubPageWithV05CacheInvalidationAndBound verifies v0.5 cache invalidation and pool bounds:
//   - poolCacheKey hashes LedgerItems, Portrait, and PersonPortraits so in-place mutations invalidate cache immediately.
//   - HubPageWith strictly honors HubPoolMost and withholds non-active (proposed/candidate) entries.
func TestHubPageWithV05CacheInvalidationAndBound(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st, sum, baseExtras := makeSyntheticState(80, "2026-11-30")
	v05Carrier := makeSyntheticV05Extra("2026-11-30")
	extras := append(append([]Extra(nil), baseExtras...), v05Carrier)

	resetAllCaches()
	res1, cnt1, err := HubPageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, ResidentBytes: 16384})
	if err != nil {
		t.Fatal(err)
	}
	if cnt1.Entries > HubPoolMost {
		t.Fatalf("HubPageWith exceeded HubPoolMost: %d", cnt1.Entries)
	}
	foundByID := func(r Result, id string) (Entry, bool) {
		for _, e := range r.Entries {
			if e.ID == id {
				return e, true
			}
		}
		return Entry{}, false
	}
	if _, ok := foundByID(res1, "lr-cache-prop"); ok {
		t.Fatal("proposed ledger item must be withheld by HubPageWith")
	}
	if _, ok := foundByID(res1, "person:portrait:p-cache-a"); !ok {
		t.Fatal("missing person:portrait:p-cache-a in HubPageWith")
	}
	if _, ok := foundByID(res1, "portrait:cat:emotion:pt-cache-emo"); !ok {
		t.Fatal("missing portrait:cat:emotion:pt-cache-emo in HubPageWith")
	}

	// 1. In-place mutation of LedgerItems must invalidate cache.
	extras[len(extras)-1].LedgerItems[1].CompactText = "原地修改后的硬规则文本：果酱罐必须贴封口日期"
	resMutLedger, _, err := HubPageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, ResidentBytes: 16384})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := foundByID(resMutLedger, "lr-cache-1"); !ok || !bytes.Contains([]byte(e.Text), []byte("原地修改后的硬规则文本")) {
		t.Fatalf("in-place LedgerItems mutation served stale cache: %+v", e)
	}

	// 2. In-place mutation of Portrait must invalidate cache.
	extras[len(extras)-1].Portrait.BioOverview = "原地更新后的画像总览描述。"
	resMutPortrait, _, err := HubPageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, ResidentBytes: 16384})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := foundByID(resMutPortrait, "portrait:overview"); !ok || !bytes.Contains([]byte(e.Text), []byte("原地更新后的画像总览描述")) {
		t.Fatalf("in-place Portrait mutation served stale cache: %+v", e)
	}

	// 3. In-place mutation of PersonPortraits must invalidate cache.
	extras[len(extras)-1].PersonPortraits[0].PortraitSummary = "原地更新后的人物摘要风格。"
	resMutPerson, _, err := HubPageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, ResidentBytes: 16384})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := foundByID(resMutPerson, "person:portrait:p-cache-a"); !ok || !bytes.Contains([]byte(e.Text), []byte("原地更新后的人物摘要风格")) {
		t.Fatalf("in-place PersonPortraits mutation served stale cache: %+v", e)
	}

	// 4. HubPoolMost hard cap holds even with v0.5 extras present.
	oldMost := hubPoolMost
	hubPoolMost = 15
	t.Cleanup(func() { hubPoolMost = oldMost })
	resBound, cntBound, err := HubPageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, ResidentBytes: 16384})
	if err != nil {
		t.Fatal(err)
	}
	if len(resBound.Entries) != 15 || cntBound.Entries != 15 || cntBound.Capped == 0 {
		t.Fatalf("bounded HubPageWith failed: len=%d counts=%+v", len(resBound.Entries), cntBound)
	}
}

func TestPagePoolCacheConcurrent(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st, sum, extras := makeSyntheticState(200, "2026-11-29")
	resetAllCaches()

	// Reference single-threaded result for 4096 and 16384.
	want4k, cnt4k := collectAllPages(t, st, sum, extras, 30, 4096, false)
	want16k, cnt16k := collectAllPages(t, st, sum, extras, 30, 16384, false)

	resetAllCaches()
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			room := 4096
			wantR, wantC := want4k, cnt4k
			if id%2 == 1 {
				room = 16384
				wantR, wantC = want16k, cnt16k
			}
			after := ""
			page := 0
			for {
				res, c, err := PageWith(st, sum, extras, Params{
					Contribution:  "memory",
					Limit:         30,
					After:         after,
					ResidentBytes: room,
				})
				if err != nil {
					errCh <- fmt.Errorf("goroutine %d page %d: %w", id, page, err)
					return
				}
				if page >= len(wantR) {
					errCh <- fmt.Errorf("goroutine %d: too many pages", id)
					return
				}
				if c != wantC[page] {
					errCh <- fmt.Errorf("goroutine %d page %d: counts %+v != %+v", id, page, c, wantC[page])
					return
				}
				wb, _ := json.Marshal(wantR[page])
				gb, _ := json.Marshal(res)
				if !bytes.Equal(wb, gb) {
					errCh <- fmt.Errorf("goroutine %d page %d: JSON mismatch", id, page)
					return
				}
				if !res.HasMore {
					break
				}
				after = res.After
				page++
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func BenchmarkPageWith10K(b *testing.B) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st, sum, extras := makeSyntheticState(12000, "2026-11-29")

	b.Run("ColdFirstPage", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			resetAllCaches()
			b.StartTimer()
			res, _, err := PageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, ResidentBytes: 4096})
			if err != nil || len(res.Entries) == 0 {
				b.Fatalf("unexpected result: len=%d err=%v", len(res.Entries), err)
			}
		}
	})

	b.Run("WarmNextPages", func(b *testing.B) {
		resetAllCaches()
		first, _, err := PageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, ResidentBytes: 4096})
		if err != nil || !first.HasMore {
			b.Fatalf("warm setup failed: %v", err)
		}
		// Collect cursors for pages 2..10 so the benchmark walks real subsequent pages.
		cursors := []string{first.After}
		after := first.After
		for len(cursors) < 10 {
			r, _, err := PageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, After: after, ResidentBytes: 4096})
			if err != nil || !r.HasMore {
				break
			}
			after = r.After
			cursors = append(cursors, after)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			cur := cursors[i%len(cursors)]
			res, _, err := PageWith(st, sum, extras, Params{Contribution: "memory", Limit: 200, After: cur, ResidentBytes: 4096})
			if err != nil || len(res.Entries) == 0 {
				b.Fatalf("unexpected warm page: len=%d err=%v", len(res.Entries), err)
			}
		}
	})

	b.Run("WarmNextPagesV0516K", func(b *testing.B) {
		v05Extras := append(append([]Extra(nil), extras...), makeSyntheticV05Extra("2026-11-29"))
		resetAllCaches()
		first, _, err := HubPageWith(st, sum, v05Extras, Params{Contribution: "memory", Limit: 200, ResidentBytes: 16384})
		if err != nil || !first.HasMore {
			b.Fatalf("v05 warm setup failed: %v", err)
		}
		cursors := []string{first.After}
		after := first.After
		for len(cursors) < 10 {
			r, _, err := HubPageWith(st, sum, v05Extras, Params{Contribution: "memory", Limit: 200, After: after, ResidentBytes: 16384})
			if err != nil || !r.HasMore {
				break
			}
			after = r.After
			cursors = append(cursors, after)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			cur := cursors[i%len(cursors)]
			res, _, err := HubPageWith(st, sum, v05Extras, Params{Contribution: "memory", Limit: 200, After: cur, ResidentBytes: 16384})
			if err != nil || len(res.Entries) == 0 {
				b.Fatalf("unexpected v05 warm page: len=%d err=%v", len(res.Entries), err)
			}
		}
	})
}
