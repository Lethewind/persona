package recall

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic entries only (占位, host-a).
func TestSearchPoolAndRanking(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}, Onboarding: &entry.Onboarding{Use: entry.Work}}
	add := func(id string, f entry.Facet, s entry.Status, text string) *entry.Entry {
		e := &entry.Entry{ID: id, Facet: f, Status: s, Text: text, Count: 1, Last: "2026-01-02"}
		st.Entries[id] = e
		return e
	}
	add("t-1", entry.Tools, entry.Stable, "连 host-a 要走占位跳板").Object = "host-a"
	add("t-2", entry.Tools, entry.Dormant, "host-a 以前用占位旧端口").Object = "host-a"
	add("t-3", entry.Tools, entry.Retired, "host-a 退役的占位说法")
	add("t-4", entry.Tools, entry.Stable, "host-a 的占位敏感事项").Sensitive = entry.SensFamily
	add("t-5", entry.Tools, entry.Stable, "host-a 周末占位生活安排").Domain = entry.Life
	inf := add("p-1", entry.People, entry.Stable, "推断 host-a 的机房夜里偏冷（占位）")
	inf.Part = entry.PartInferred
	ed := add("w-1", entry.Workflow, entry.Stable, "原文")
	ed.Export = &entry.ExportText{Text: "改写过的占位 host-a 做法"}

	res := Search(st, Query{Text: "host-a"})
	var ids []string
	for _, h := range res.Hits {
		ids = append(ids, h.ID)
	}
	got := strings.Join(ids, ",")
	if !strings.HasPrefix(got, "t-1") || !strings.Contains(got, "t-2") || !strings.Contains(got, "w-1") {
		t.Fatalf("hits %s", got)
	}
	for _, not := range []string{"t-3", "t-4", "t-5", "p-1"} {
		if strings.Contains(got, not) {
			t.Errorf("%s returned", not)
		}
	}
	for _, h := range res.Hits {
		if h.ID == "w-1" && h.Text != "改写过的占位 host-a 做法" {
			t.Errorf("exit wording not used: %q", h.Text)
		}
	}
	if r := Search(st, Query{Text: "host-a", Facets: []entry.Facet{entry.Workflow}}); len(r.Hits) != 1 {
		t.Errorf("facet filter: %+v", r.Hits)
	}
	// Scene 3: an entry in a category only for a look-up that names it (all of its categories); never an inference.
	named := Search(st, Query{Text: "host-a", Categories: []string{"relationships"}})
	var t4 *Hit
	for i, h := range named.Hits {
		if h.ID == "t-4" {
			t4 = &named.Hits[i]
		}
		if h.ID == "p-1" {
			t.Error("an inference returned for a named category")
		}
	}
	if t4 == nil || !strings.Contains(Format(*t4), "分类 relationships") {
		t.Errorf("named category: %+v", named.Hits)
	}
	if r := Search(st, Query{Text: "host-a", Categories: []string{"health"}}); slices.ContainsFunc(r.Hits, func(h Hit) bool { return h.ID == "t-4" }) {
		t.Error("another category's name returned it")
	}
	if r := Search(st, Query{Text: "   "}); len(r.Hits) != 0 {
		t.Error("an empty query found something")
	}
	if !strings.Contains(Format(res.Hits[0]), "[机器和工具·稳定]") || !strings.Contains(Format(res.Hits[0]), "id:t-1") {
		t.Errorf("format: %q", Format(res.Hits[0]))
	}
}

// A rule's line carries when it does not hold (0.2.6); a fact's and the user's own wording do not.
func TestLineException(t *testing.T) {
	e := &entry.Entry{Facet: entry.Interaction, Text: "浇完一排不要停下等雨。", Exception: "只有遇到冰雹、大风时才停。"}
	if got := Line(e); got != "浇完一排不要停下等雨。（例外：只有遇到冰雹、大风时才停）" {
		t.Errorf("line %q", got)
	}
	e.User = &entry.UserEdit{Text: "the user's words"}
	if got := Line(e); got != "the user's words" {
		t.Errorf("the user's own line %q", got)
	}
	if got := Line(&entry.Entry{Facet: entry.World, Text: "t", Exception: "x"}); got != "t" {
		t.Errorf("a fact %q", got)
	}
}

func refApplyDecisionSupersedeDemotion(st *store.State, cs []searchCand) {
	if len(cs) < 2 {
		return
	}
	isDec := make([]bool, len(cs))
	topics := make([]map[string]bool, len(cs))
	for i := range cs {
		isDec[i] = isDecisionOrDurable(cs[i].e, cs[i].text)
		topics[i] = topicEntityKeys(st, cs[i].e)
	}
	for i := range cs {
		if cs[i].e.Pinned || cs[i].e.Last == "" {
			continue
		}
		demoted := false
		for j := range cs {
			if i == j || !isDec[j] || cs[j].e.Last == "" || cs[j].e.Last <= cs[i].e.Last {
				continue
			}
			sameEntity := shareAnyTopicKey(topics[i], topics[j])
			sameTopic := false
			if sameEntity {
				sameTopic = norm.Shared(cs[i].text, cs[j].text) >= 2 || norm.Overlap(cs[i].text, cs[j].text) >= 0.20
			} else {
				sameTopic = norm.Overlap(cs[i].text, cs[j].text) >= 0.35 || norm.Jaccard(cs[i].text, cs[j].text) >= 0.25
			}
			if sameTopic {
				demoted = true
				break
			}
		}
		if demoted {
			cs[i].score *= decisionSupersedeFactor
		}
	}
}

func refFoldNearDuplicates(cs []searchCand) []searchCand {
	if len(cs) < 2 {
		return cs
	}
	kept := make([]searchCand, 0, len(cs))
	for _, c := range cs {
		merged := false
		for i := range kept {
			if kept[i].text == c.text || norm.Jaccard(kept[i].text, c.text) >= recallNearDupJaccard {
				if preferDupWinner(c, kept[i]) {
					kept[i] = c
				}
				merged = true
				break
			}
		}
		if !merged {
			kept = append(kept, c)
		}
	}
	return kept
}

func TestFoldNearDuplicatesAndSupersedeLargePoolParityAndSpeed(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	baseDays := []string{
		"2026-08-01", "2026-08-15", "2026-09-01", "2026-09-20",
		"2026-10-05", "2026-10-18", "2026-11-02", "2026-11-25",
	}

	// Build 400 synthetic candidates (including >64 decisions to cover the inverted-index path,
	// >=200 distinct clusters to exercise maxKept=128 early-stop & replacement-only paths,
	// flat-score tie bands, and higher-authority / newer near-duplicate replacements).
	verbs := []string{"verify", "compact", "rotate", "audit", "throttle", "isolate", "mirror", "prune", "shard", "rebalance", "snapshot", "replay", "flush"}
	nouns := []string{"manifest", "ledger", "cache", "queue", "index", "socket", "broker", "worker", "cursor", "buffer", "checkpoint", "journal", "budget", "quorum", "router", "codec", "sandbox"}
	adjs := []string{"cold", "hot", "async", "atomic", "staged", "bounded", "canary", "strict", "quiet", "durable", "ephemeral"}
	const parityN = 400
	var orig []searchCand
	for i := 0; i < parityN; i++ {
		day := baseDays[i%len(baseDays)]
		topicGroup := i % 40
		e := &entry.Entry{
			ID:      fmt.Sprintf("p-%04d", i),
			Facet:   entry.Workflow,
			Status:  entry.Stable,
			Count:   1 + (i % 5),
			Kinds:   []string{entry.SrcChat},
			Last:    day,
			Subject: fmt.Sprintf("project:svc-%02d", topicGroup),
		}
		if i%5 == 0 {
			e.Type = "decision" // 80 decisions -> exercises inverted index (>64)
		}
		var text string
		switch {
		case i%7 == 0:
			// Near-duplicate cluster around a shared template with slight suffix variation.
			text = fmt.Sprintf("deploy cluster-%02d must %s %s checksum before rollout", i%25, verbs[i%len(verbs)], nouns[i%len(nouns)])
		case i%7 == 1:
			prev := i - 1
			text = fmt.Sprintf("deploy cluster-%02d must %s %s checksum before rollout!", prev%25, verbs[prev%len(verbs)], nouns[prev%len(nouns)])
		case i == 11 || i == 19:
			text = "" // exercise empty canonical text edge case
		default:
			// Distinct synthetic phrases so non-dup candidates form 200+ independent clusters.
			text = fmt.Sprintf("%s %s %s %s x%03dq%02d",
				adjs[i%len(adjs)], verbs[(i*3+1)%len(verbs)], nouns[(i*5+2)%len(nouns)], nouns[(i*7+4)%len(nouns)], i, topicGroup)
		}
		e.Text = text
		// Create flat-score bands with deliberate 0.25-window overlaps and varying authority.
		score := 1.5 - float64(i/60)*0.20
		auth := 60
		if i%11 == 0 {
			auth = 100
			e.Pinned = (i%22 == 0)
		} else if i%3 == 0 {
			auth = 30
		}
		st.Entries[e.ID] = e
		orig = append(orig, searchCand{e: e, score: score, text: text, auth: auth})
	}

	refCands := slices.Clone(orig)
	optCands := slices.Clone(orig)

	refApplyDecisionSupersedeDemotion(st, refCands)
	applyDecisionSupersedeDemotion(st, optCands)
	for i := range refCands {
		if math.Abs(refCands[i].score-optCands[i].score) > 1e-12 {
			t.Fatalf("supersede score mismatch at %s: opt=%v ref=%v", refCands[i].e.ID, optCands[i].score, refCands[i].score)
		}
	}

	sortSearchCands(refCands)
	sortSearchCands(optCands)

	refFolded := refFoldNearDuplicates(refCands)
	sortSearchCands(refFolded)

	for _, limit := range []int{12, 30} {
		optCopy := slices.Clone(optCands)
		optFolded := foldNearDuplicatesLimit(optCopy, limit)
		sortSearchCands(optFolded)
		if len(optFolded) < limit || len(refFolded) < limit {
			t.Fatalf("expected at least %d folded hits, got opt=%d ref=%d", limit, len(optFolded), len(refFolded))
		}
		for k := 0; k < limit; k++ {
			if optFolded[k].e.ID != refFolded[k].e.ID || math.Abs(optFolded[k].score-refFolded[k].score) > 1e-12 {
				t.Fatalf("limit=%d Top-K mismatch at rank %d: opt=(%s, %.4f) ref=(%s, %.4f)",
					limit, k, optFolded[k].e.ID, optFolded[k].score, refFolded[k].e.ID, refFolded[k].score)
			}
		}
	}

	// Large-pool broad query speed & determinism regression (3,000 matching entries).
	largeSt := &store.State{
		Entries:    make(map[string]*entry.Entry, 3000),
		ActiveDays: []string{"2026-11-30"},
	}
	for i := 0; i < 3000; i++ {
		day := baseDays[i%len(baseDays)]
		e := &entry.Entry{
			ID:     fmt.Sprintf("lg-%04d", i),
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Count:  1 + (i % 7),
			Kinds:  []string{entry.SrcChat},
			Last:   day,
		}
		if i%10 == 0 {
			e.Type = "decision"
		}
		if i%8 == 0 {
			e.Text = fmt.Sprintf("deploy pipeline cluster-%02d checks artifact digest before rollout", i%30)
		} else {
			e.Text = fmt.Sprintf("deploy pipeline %s %s %s %s n%04d",
				adjs[i%len(adjs)], verbs[(i*3+2)%len(verbs)], nouns[(i*5+1)%len(nouns)], nouns[(i*7+3)%len(nouns)], i)
		}
		largeSt.Entries[e.ID] = e
	}

	start := time.Now()
	r1 := Search(largeSt, Query{Text: "deploy pipeline", Limit: DefaultLimit, Today: "2026-11-30"})
	elapsed := time.Since(start)
	r2 := Search(largeSt, Query{Text: "deploy pipeline", Limit: DefaultLimit, Today: "2026-11-30"})

	if len(r1.Hits) != DefaultLimit {
		t.Fatalf("expected %d hits, got %d", DefaultLimit, len(r1.Hits))
	}
	for i := range r1.Hits {
		if r1.Hits[i].ID != r2.Hits[i].ID || r1.Hits[i].Score != r2.Hits[i].Score {
			t.Fatalf("non-deterministic recall hit at %d: %+v vs %+v", i, r1.Hits[i], r2.Hits[i])
		}
	}
	// Sub-second target with 2s headroom. Under -race the instrumented code is several times slower, so
	// the limit is checked by scripts/ci.sh's run of this test without -race instead.
	if raceEnabled {
		t.Logf("race detector on: broad recall Search took %v; the 2s limit is checked without -race", elapsed)
	} else if elapsed > 2*time.Second {
		t.Fatalf("broad recall Search on 3000 candidates took too long: %v", elapsed)
	}
}

func TestSearchRestoresExternalizedQuotes(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-11-30"}
	st.S.Entries["e-q1"] = &entry.Entry{
		ID: "e-q1", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text:  "always verify canary rollout metrics before promotion",
		Count: 2, Kinds: []string{entry.SrcChat}, Last: "2026-11-29", Updated: "2026-11-29T00:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/team-a", Day: "2026-11-29", N: 4,
			Who: entry.WhoSelf, Quote: "check canary metrics first before promoting",
		}},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CompactState("2026-11-30", false); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	re, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	res := Search(re.S, Query{Text: "canary rollout", Limit: 5, Today: "2026-11-30"})
	if len(res.Hits) != 1 || res.Hits[0].ID != "e-q1" {
		t.Fatalf("unexpected recall hits: %+v", res.Hits)
	}
	if len(res.Hits[0].Quotes) != 1 || !strings.Contains(res.Hits[0].Quotes[0], "check canary metrics first before promoting") {
		t.Fatalf("recall Search did not transparently restore externalized quote: %+v", res.Hits[0].Quotes)
	}
}
