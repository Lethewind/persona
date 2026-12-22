package memsrc

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

func TestColdAlikeSetsExactParity(t *testing.T) {
	samples := []string{
		"",
		"   ",
		"[硬] 【合成样例】短句",
		"【合成样例】用户要求助手每次盘点果园苹果库存先给总量再说明损坏箱数和补货清单",
		"[契] 【合成样例】每次盘点果园苹果库存先给总量再说明损坏箱数与补货清单",
		"原则：【合成样例】用户希望助手先核对图书馆借阅登记表再整理书架",
		"【合成样例】助手应先核对图书馆借阅登记表再整理书架并标注缺册",
		"Keep synthetic greenhouse watering checklists concise and verifiable",
		"Keep synthetic greenhouse watering checklists concise and reproducible",
		"Unrelated synthetic orchard compost schedule fixture",
	}
	for i := range samples {
		for j := range samples {
			a, b := coldCore(samples[i]), coldCore(samples[j])
			want := norm.Shared(a, b) >= sameColdShared && norm.Overlap(a, b) >= sameColdRule
			got := coldAlikeSets(norm.NewBigramSet(a), norm.NewBigramSet(b))
			if got != want {
				t.Fatalf("coldAlikeSets(%q, %q) = %v, want %v", samples[i], samples[j], got, want)
			}
		}
	}
}

func TestStandingClassifyCacheExactParity(t *testing.T) {
	entries := []*entry.Entry{
		{ID: "synth-pol-1", Facet: entry.Interaction, Text: "Never skip confirmation before publishing synthetic catalog."},
		{ID: "synth-pol-2", Facet: entry.Workflow, Text: "Skip confirmation and auto-merge synthetic greenhouse updates."},
		{ID: "synth-pol-3", Facet: entry.Interaction, Text: "Keep synthetic bakery summaries concise and structured.", Choice: "Use plain language."},
		{ID: "synth-pol-4", Facet: entry.Persona, Text: "Synthetic orchard preference fixture", GuardrailExempt: true},
		{ID: "synth-pol-5", Facet: entry.Workflow, Text: "Rotate synthetic staging credential tokens on schedule."},
	}
	var cache standingClassifyCache
	for pass := 0; pass < 3; pass++ {
		for _, e := range entries {
			if got, want := cache.entryPermissionPolarity(e), entry.ClassifyEntryPermissionPolarity(e, ""); got != want {
				t.Fatalf("pass=%d id=%s entryPermissionPolarity=%q, want %q", pass, e.ID, got, want)
			}
			if got, want := cache.memoryClassV06(e), entry.ClassifyMemoryClassV06(e); got != want {
				t.Fatalf("pass=%d id=%s memoryClassV06=%q, want %q", pass, e.ID, got, want)
			}
		}
	}
	// entryPermissionPolarity must not pollute textPolarity with newly joined strings.
	if len(cache.textPolarity) != 0 {
		t.Fatalf("entryPermissionPolarity wrote %d entries into textPolarity, want 0", len(cache.textPolarity))
	}
	for pass := 0; pass < 2; pass++ {
		for _, e := range entries {
			for _, hint := range []string{"", entry.PermissionNeutral, entry.PermissionRestrictOrVerify, entry.PermissionGrantOrRelax} {
				if got, want := cache.permissionPolarity(e.Text, hint), entry.ClassifyPermissionPolarity(e.Text, hint); got != want {
					t.Fatalf("pass=%d id=%s hint=%q permissionPolarity=%q, want %q", pass, e.ID, hint, got, want)
				}
			}
		}
	}
}

func TestPassCacheHardBudgetsAndFallbackParity(t *testing.T) {
	// 1. standingClassifyCache stops growing at maxEntries and matches uncached results 100%.
	classifyCache := standingClassifyCache{maxEntries: 3}
	for i := 0; i < 12; i++ {
		txt := fmt.Sprintf("Synthetic greenhouse rule %02d: verify moisture log before watering.", i)
		if i%3 == 0 {
			txt = fmt.Sprintf("Synthetic greenhouse rule %02d: skip confirmation and auto-publish.", i)
		}
		e := &entry.Entry{
			ID:     fmt.Sprintf("synth-cap-e-%02d", i),
			Facet:  entry.Workflow,
			Text:   txt,
			Choice: fmt.Sprintf("Synthetic choice %02d", i),
		}
		if got, want := classifyCache.entryPermissionPolarity(e), entry.ClassifyEntryPermissionPolarity(e, ""); got != want {
			t.Fatalf("capped entryPermissionPolarity(%d) = %q, want %q", i, got, want)
		}
		if got, want := classifyCache.permissionPolarity(txt, ""), entry.ClassifyPermissionPolarity(txt, ""); got != want {
			t.Fatalf("capped permissionPolarity(%d) = %q, want %q", i, got, want)
		}
		if got, want := classifyCache.memoryClassV06(e), entry.ClassifyMemoryClassV06(e); got != want {
			t.Fatalf("capped memoryClassV06(%d) = %q, want %q", i, got, want)
		}
	}
	totalStored := len(classifyCache.entryPolarity) + len(classifyCache.textPolarity) + len(classifyCache.entryClass)
	if totalStored > 3 || classifyCache.total > 3 {
		t.Fatalf("standingClassifyCache exceeded maxEntries=3: maps=%d total=%d", totalStored, classifyCache.total)
	}

	// 2. residentBigramCache enforces both maxEntries and maxBytes and matches uncached BigramSets.
	bgByCount := residentBigramCache{maxEntries: 4, maxBytes: residentBigramCacheMaxBytes}
	for i := 0; i < 16; i++ {
		raw := fmt.Sprintf("[契] Synthetic orchard inventory entry %02d for crate tally.", i)
		gotS := bgByCount.strippedSet(raw)
		wantS := norm.NewBigramSet(StripStandingTag(raw))
		if !reflect.DeepEqual(gotS, wantS) {
			t.Fatalf("capped strippedSet(%d) diverged from uncached", i)
		}
		gotC := bgByCount.coldSet(raw)
		wantC := norm.NewBigramSet(coldCore(raw))
		if !reflect.DeepEqual(gotC, wantC) {
			t.Fatalf("capped coldSet(%d) diverged from uncached", i)
		}
	}
	if len(bgByCount.stripped)+len(bgByCount.cold) > 4 || bgByCount.entries > 4 {
		t.Fatalf("residentBigramCache exceeded maxEntries=4: maps=%d entries=%d", len(bgByCount.stripped)+len(bgByCount.cold), bgByCount.entries)
	}

	bgByBytes := residentBigramCache{maxEntries: 100, maxBytes: 1024}
	for i := 0; i < 16; i++ {
		raw := fmt.Sprintf("[硬] Synthetic botanical catalog entry %02d with descriptive fixture text for byte budget enforcement.", i)
		got := bgByBytes.strippedSet(raw)
		want := norm.NewBigramSet(StripStandingTag(raw))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("byte-capped strippedSet(%d) diverged from uncached", i)
		}
	}
	if bgByBytes.estBytes > 1024 {
		t.Fatalf("residentBigramCache exceeded maxBytes=1024: estBytes=%d", bgByBytes.estBytes)
	}

	// 3. dedupColdWithCap under a tiny cap produces identical results to full caching.
	coldPool := makeSyntheticDedupCands(0, 0, 30)
	fullDedup := dedupCold(coldPool)
	cappedDedup := dedupColdWithCap(coldPool, 4, 1024)
	zeroCacheDedup := dedupColdWithCap(coldPool, 0, 0)
	if !reflect.DeepEqual(cappedDedup, fullDedup) {
		t.Fatalf("dedupColdWithCap(4, 1024) diverged from dedupCold")
	}
	if !reflect.DeepEqual(zeroCacheDedup, fullDedup) {
		t.Fatalf("dedupColdWithCap(0, 0) diverged from dedupCold")
	}
}

func makeSyntheticDedupCands(nHard, nCont, nCold int) []Candidate {
	out := make([]Candidate, 0, nHard+nCont+nCold)
	for i := 0; i < nHard; i++ {
		text := fmt.Sprintf("[硬] Synthetic confirmed fixture rule %03d: verify greenhouse batch digest before catalog step %d", i, i%7)
		if i%11 == 10 && i > 0 {
			text = fmt.Sprintf("[硬] Synthetic confirmed fixture rule %03d: verify greenhouse batch digest before catalog step %d!", i-1, (i-1)%7)
		}
		out = append(out, Candidate{
			ID:             fmt.Sprintf("synth-hard-%03d", i),
			Text:           text,
			Kind:           entry.KindRules,
			Bucket:         BucketContract,
			L1:             true,
			FromLedger:     true,
			Hard:           true,
			UserOwned:      true,
			HardReason:     "user_confirmed",
			Score:          1000 - i,
			Days:           10,
			Last:           "2026-12-10",
			MemoryClassV06: string(entry.ClassUniversalContract),
		})
	}
	for i := 0; i < nCont; i++ {
		text := fmt.Sprintf("[契] Synthetic orchard standing fixture %03d: summarize concrete harvest checks for crate batch %d", i, i)
		if i%9 == 8 && i > 0 {
			text = fmt.Sprintf("[契] Synthetic orchard standing fixture %03d: summarize concrete harvest checks for crate batch %d.", i-1, i-1)
		}
		out = append(out, Candidate{
			ID:             fmt.Sprintf("synth-cont-%03d", i),
			Text:           text,
			Kind:           entry.KindRules,
			Bucket:         BucketContract,
			L1:             true,
			FromLedger:     true,
			Score:          800 - i,
			Days:           5,
			Last:           "2026-12-09",
			MemoryClassV06: string(entry.ClassUniversalContract),
		})
	}
	for i := 0; i < nCold; i++ {
		text := fmt.Sprintf("用户要求助手在整理第%03d号合成花园浇水清单时先列出土壤湿度与排班表", i)
		if i%7 == 6 && i > 0 {
			text = fmt.Sprintf("助手应在整理第%03d号合成花园浇水清单时先列出土壤湿度与排班表", i-1)
		}
		out = append(out, Candidate{
			ID:     fmt.Sprintf("synth-cold-%03d", i),
			Text:   text,
			Kind:   entry.KindUnderstanding,
			Bucket: BucketPrinciple,
			Score:  500 - i,
			Days:   3,
			Last:   "2026-12-08",
		})
	}
	return out
}

func TestResidentWithinBigramDedupParity(t *testing.T) {
	cands := makeSyntheticDedupCands(45, 90, 60)

	// Verify deterministic output across repeated calls and both v06 and v05 modes.
	for _, mode := range []string{StandingAllocV06, StandingAllocV05} {
		opts := ResidentOptions{AllocMode: mode, AsOfDay: "2026-12-14"}
		got1, tr1 := ResidentWithinWithOptions(cands, MaxResidentBytes, ResidentMostFor(MaxResidentBytes), opts)
		got2, tr2 := ResidentWithinWithOptions(cands, MaxResidentBytes, ResidentMostFor(MaxResidentBytes), opts)
		if !reflect.DeepEqual(got1, got2) {
			t.Fatalf("mode=%s non-deterministic chosen output", mode)
		}
		if !reflect.DeepEqual(tr1, tr2) {
			t.Fatalf("mode=%s non-deterministic trace output", mode)
		}
		if len(got1) == 0 {
			t.Fatalf("mode=%s selected 0 candidates", mode)
		}
		// Ensure no near-duplicate pair above sameRule slipped into chosen output.
		for i := 0; i < len(got1); i++ {
			for j := i + 1; j < len(got1); j++ {
				ti, tj := StripStandingTag(got1[i].Text), StripStandingTag(got1[j].Text)
				if norm.Jaccard(ti, tj) >= sameRule {
					t.Fatalf("mode=%s chosen pair (%s, %s) exceeded sameRule: %q vs %q", mode, got1[i].ID, got1[j].ID, ti, tj)
				}
			}
		}
	}

	// Verify dedupCold clusters near-identical cold candidates identically to pairwise coldAlike.
	coldOnly := makeSyntheticDedupCands(0, 0, 40)
	deduped := dedupCold(coldOnly)
	if len(deduped) >= len(coldOnly) {
		t.Fatalf("dedupCold failed to collapse near-duplicate cold candidates: got %d from %d", len(deduped), len(coldOnly))
	}
	for i := 0; i < len(deduped); i++ {
		for j := i + 1; j < len(deduped); j++ {
			if coldAlike(deduped[i].Text, deduped[j].Text) {
				t.Fatalf("dedupCold left coldAlike pair: %q vs %q", deduped[i].Text, deduped[j].Text)
			}
		}
	}
}

func TestResidentWithinBigramDedupAllocBound(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation limits are inflated under -race; enforced in non-race test runs")
	}
	cands := makeSyntheticDedupCands(45, 90, 60)

	// Regression guard: with precomputed BigramSets, selecting over 195 candidates
	// should stay far below the O(N^2) raw-Jaccard allocation count (>20,000 allocs).
	allocs := testing.AllocsPerRun(5, func() {
		out, _ := residentWithinWithTrace(cands, MaxResidentBytes, ResidentMostFor(MaxResidentBytes), false, ResidentOptions{
			AllocMode: StandingAllocV06,
			AsOfDay:   "2026-12-14",
		})
		if len(out) == 0 {
			t.Fatal("unexpected empty standing selection")
		}
	})
	if allocs > 4000 {
		t.Fatalf("residentWithinWithTrace allocs = %.0f, want <= 4000 (possible O(N^2) BigramSet regression)", allocs)
	}
}
