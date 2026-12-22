package history

import (
	"strings"
	"testing"
)

// Deterministic event-word scanner and four-level ranking tests. All text is
// synthetic and generic; no personal names or actual events.

func TestEventLexiconInventory(t *testing.T) {
	if len(eventLexicon) < 60 {
		t.Fatalf("event lexicon has %d words, want at least 60", len(eventLexicon))
	}
	seen := map[string]bool{}
	validCat := map[string]bool{
		EventCategoryCareer: true, EventCategoryEducation: true,
		EventCategoryMigration: true, EventCategoryFamily: true, EventCategoryLife: true,
	}
	langCount := map[string]int{}
	for _, w := range eventLexicon {
		if strings.TrimSpace(w.Surface) == "" {
			t.Fatal("empty lexicon surface")
		}
		if !validCat[w.Category] {
			t.Fatalf("word %q has invalid category %q", w.Surface, w.Category)
		}
		if w.Language != "en" && w.Language != "zh" {
			t.Fatalf("word %q has invalid language %q", w.Surface, w.Language)
		}
		if seen[w.Surface] {
			t.Fatalf("duplicate lexicon surface %q", w.Surface)
		}
		seen[w.Surface] = true
		langCount[w.Language]++
		if w.Language == "en" && countLatinSurface(" "+w.Surface+" ", w.Surface) != 1 {
			t.Fatalf("English word %q must match itself at word boundaries", w.Surface)
		}
		if w.Language == "zh" && !strings.Contains(" "+w.Surface+" ", w.Surface) {
			t.Fatalf("Chinese word %q must be a substring of itself", w.Surface)
		}
	}
	if langCount["en"] < 40 || langCount["zh"] < 30 {
		t.Fatalf("bilingual coverage too thin: %+v", langCount)
	}
}

func TestScanEventSignalsEnglishMilestones(t *testing.T) {
	text := "In 1901 I graduated from a synthetic university with a degree, and in 1902 I joined Example Corp as placeholder role A; I got promoted in 1903 and moved to a new city in 1904."
	sig := ScanEventSignals(text)
	if sig.HitCount == 0 {
		t.Fatal("expected event word hits")
	}
	cats := map[string]bool{}
	for _, h := range sig.Hits {
		cats[h.Category] = true
	}
	for _, wantCat := range []string{EventCategoryEducation, EventCategoryCareer, EventCategoryMigration} {
		if !cats[wantCat] {
			t.Errorf("expected category %s in hits %+v", wantCat, sig.Hits)
		}
	}
	if !sig.FirstPerson {
		t.Error("expected first-person detection")
	}
	if !sig.HasDate {
		t.Error("expected date/year detection")
	}
	if !sig.Strong {
		t.Error("event + first-person/date should be strong")
	}
	// Determinism.
	if ScanEventSignals(text).HitCount != sig.HitCount {
		t.Error("scan not deterministic")
	}
}

func TestScanEventSignalsChineseMilestones(t *testing.T) {
	text := "我1905年入职一家合成公司，1906年升职，1907年结婚，后来搬家到另一座城市定居。"
	sig := ScanEventSignals(text)
	words := strings.Join(sig.HitWords, ",")
	for _, want := range []string{"入职", "升职", "结婚", "搬家", "定居"} {
		if !strings.Contains(words, want) {
			t.Errorf("expected Chinese trigger %q in %s", want, words)
		}
	}
	if !sig.FirstPerson || !sig.HasDate || !sig.Strong {
		t.Errorf("Chinese signals incomplete: %+v", sig)
	}
}

func TestScanEventSignalsNegative(t *testing.T) {
	text := "The quick brown fox jumps over the lazy dog. The build is green and the tests pass."
	sig := ScanEventSignals(text)
	if sig.HitCount != 0 {
		t.Fatalf("generic non-milestone text produced hits: %+v", sig.Hits)
	}
	if sig.Strong {
		t.Error("non-event text must not be strong")
	}
}

func TestScanCorrectionConflictCues(t *testing.T) {
	positives := []string{
		"Wait, that is wrong — I meant the other value.",
		"Actually the correct number is different; not that one.",
		"不对，我是说另一个方案，应该是周二。",
		"搞错了，改成从周三开始。",
	}
	for _, p := range positives {
		if !ScanCorrectionConflict(p) {
			t.Errorf("expected correction cue in %q", p)
		}
	}
	negatives := []string{
		"We had a regular meeting about the project timeline.",
		"今天天气不错，我们正常推进计划。",
	}
	for _, n := range negatives {
		if ScanCorrectionConflict(n) {
			t.Errorf("unexpected correction cue in %q", n)
		}
	}
}

func TestUnitCoreVacancy(t *testing.T) {
	vacant := map[string]bool{"career.level": true, "bio.hometown": true}
	if !UnitCoreVacancy("I got promoted to a new job level last year.", vacant) {
		t.Error("career.level cue should match a vacant slot")
	}
	if !UnitCoreVacancy("My hometown is a small synthetic town.", vacant) {
		t.Error("bio.hometown cue should match a vacant slot")
	}
	if UnitCoreVacancy("The team discussed the quarterly plan.", vacant) {
		t.Error("generic team talk must not bind a vacant career.team slot (not vacant anyway)")
	}
	if UnitCoreVacancy("I got promoted.", map[string]bool{}) {
		t.Error("empty vacancy set must match nothing")
	}
	// Fully-qualified vacancy keys are accepted.
	if !UnitCoreVacancy("job level changed", map[string]bool{"self|career.level": true}) {
		t.Error("fully-qualified vacant key should be normalized")
	}
}

func TestRankQueueFourTiers(t *testing.T) {
	items := []QueueItem{
		{Chat: "c-uniform", Day: "2020-01-01", Fingerprint: "f4"},
		{Chat: "c-event", Day: "2019-01-01", Fingerprint: "f3"},
		{Chat: "c-vacancy", Day: "2018-01-01", Fingerprint: "f2"},
		{Chat: "c-correction", Day: "2017-01-01", Fingerprint: "f1"},
	}
	sig := func(it QueueItem) QueuePrioritySignal {
		switch it.Chat {
		case "c-correction":
			return QueuePrioritySignal{CorrectionConflict: true}
		case "c-vacancy":
			return QueuePrioritySignal{CoreSlotVacancy: true}
		case "c-event":
			return QueuePrioritySignal{EventHits: 3}
		default:
			return QueuePrioritySignal{}
		}
	}
	ranked := RankQueueItems(items, sig, true)
	got := []string{ranked[0].Chat, ranked[1].Chat, ranked[2].Chat, ranked[3].Chat}
	want := []string{"c-correction", "c-vacancy", "c-event", "c-uniform"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tier order = %v, want %v", got, want)
	}
	detailed := RankQueueDetailed(items, sig, true)
	wantTiers := []PriorityTier{TierCorrectionConflict, TierCoreVacancy, TierEventLexicon, TierUniform}
	for i, r := range detailed {
		if r.Tier != wantTiers[i] {
			t.Errorf("item %s tier = %d, want %d", r.Item.Chat, r.Tier, wantTiers[i])
		}
	}

	// Switch off: pure uniform/baseline order is the input order unchanged.
	off := RankQueueItems(items, sig, false)
	for i := range items {
		if off[i].Chat != items[i].Chat {
			t.Fatalf("priority disabled must return baseline order unchanged at %d", i)
		}
	}
	offDetailed := RankQueueDetailed(items, sig, false)
	for _, r := range offDetailed {
		if r.Tier != TierUniform {
			t.Fatalf("disabled ranking must label every item uniform, got %d for %s", r.Tier, r.Item.Chat)
		}
	}
}

func TestRankQueueStableWithinTier(t *testing.T) {
	items := []QueueItem{
		{Chat: "a", Day: "2020-01-01", Fingerprint: "1"},
		{Chat: "b", Day: "2019-01-01", Fingerprint: "2"},
		{Chat: "c", Day: "2018-01-01", Fingerprint: "3"},
	}
	// All uniform: stable order must preserve input.
	ranked := RankQueueItems(items, func(QueueItem) QueuePrioritySignal { return QueuePrioritySignal{} }, true)
	for i := range items {
		if ranked[i].Chat != items[i].Chat {
			t.Fatalf("within-tier order not stable: %v", ranked)
		}
	}
}
