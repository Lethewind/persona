package ledger

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The ref functions are the implementations these tests compare against, as they were before the change.

func refRuleOwnHasGrantPolarity(r *LedgerRule) bool {
	if NormalizePermissionPolarity(r.PermissionPolarity) == PermissionGrantOrRelax {
		return true
	}
	for _, field := range []string{r.Text, r.CompactText, r.Exception, r.Situation} {
		if strings.TrimSpace(field) != "" && entry.ClassifyPermissionPolarity(field, "") == PermissionGrantOrRelax {
			return true
		}
	}
	return false
}

func refBackingEntryHasGrantPolarity(st *store.State, e *entry.Entry) bool {
	if entry.ClassifyEntryPermissionPolarity(e, "") == PermissionGrantOrRelax {
		return true
	}
	for _, field := range []string{e.Exception, e.Situation, st.EntryImpactAction(e)} {
		if strings.TrimSpace(field) != "" && entry.ClassifyPermissionPolarity(field, "") == PermissionGrantOrRelax {
			return true
		}
	}
	for _, sit := range e.Situations {
		if strings.TrimSpace(sit) != "" && entry.ClassifyPermissionPolarity(sit, "") == PermissionGrantOrRelax {
			return true
		}
	}
	return false
}

func refFindRuleByText(s *State, text string, kind RuleKind, scope string) *LedgerRule {
	if text == "" {
		return nil
	}
	q := norm.Q(text)
	var best *LedgerRule
	bestSim := SameRuleTextJaccard
	for _, r := range s.Sorted(nil) {
		if r.MergedInto != "" || r.Status == StatusRetired || r.Kind != kind {
			continue
		}
		if normalizeScope(r.Scope) != scope {
			continue
		}
		if q != "" && (norm.Q(r.Text) == q || (r.CompactText != "" && norm.Q(r.CompactText) == q)) {
			return r
		}
		sim := norm.Jaccard(r.Text, text)
		if r.CompactText != "" {
			if cs := norm.Jaccard(r.CompactText, text); cs > sim {
				sim = cs
			}
		}
		if sim >= bestSim {
			best, bestSim = r, sim
		}
	}
	return best
}

func refSortAutoPromotionRules(rules []*LedgerRule) {
	originRank := func(r *LedgerRule) int {
		if r.UserEdited || r.Origin == OriginUserAuthored || r.ConfirmedBy == "user" || r.HardReason == HardUserConfirmed {
			return 0
		}
		if IsUserOrSeedConfirmed(r) {
			return 1
		}
		if r.Origin != OriginCorroboratedClue {
			return 2
		}
		return 3
	}
	polarityRank := func(r *LedgerRule) int {
		if EffectivePermissionPolarity(r) == PermissionRestrictOrVerify {
			return 0
		}
		return 1
	}
	sort.Slice(rules, func(i, j int) bool {
		a, b := rules[i], rules[j]
		if oa, ob := originRank(a), originRank(b); oa != ob {
			return oa < ob
		}
		if pa, pb := polarityRank(a), polarityRank(b); pa != pb {
			return pa < pb
		}
		if a.EvidenceCount != b.EvidenceCount {
			return a.EvidenceCount > b.EvidenceCount
		}
		fa, fb := strings.TrimSpace(a.FirstSeen), strings.TrimSpace(b.FirstSeen)
		if fa != fb {
			if fa == "" {
				return false
			}
			if fb == "" {
				return true
			}
			return fa < fb
		}
		return a.ID < b.ID
	})
}

func pick[T any](r *rand.Rand, xs ...T) T { return xs[r.Intn(len(xs))] }

// randPermText mixes grant, restrict, neutral and sensitive wording with empty, blank and malformed pieces.
func randPermText(r *rand.Rand) string {
	var b strings.Builder
	for k := r.Intn(4); k > 0; k-- {
		b.WriteString(pick(r, "Never force-push without confirmation", "no need to ask before merging", "skip confirmation",
			"可以直接提交代码", "不用确认", "禁止跳过确认", "不要直接删除", "直接推送", "必须先确认", "脱敏后再发", "不用脱敏",
			"You may delete branches directly", "always ask first", "don't ask again", "keep replies short", "先给结论",
			"production token", "默认允许", "除非我同意", "ſkip confirmation", "", " ", "\u3000", "\n", "\xff\xfe"))
		b.WriteString(pick(r, "", " ", "，", "。", "; "))
	}
	return b.String()
}

func TestGrantPolarityMatchesFullClassification(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	st := &store.State{}
	field := func() string {
		return pick(r, "", " \u3000\n", randPermText(r))
	}
	seen := map[string]int{}
	for i := 0; i < 4000; i++ {
		ru := &LedgerRule{Text: field(), CompactText: field(), Exception: field(), Situation: field(),
			Kind: pick(r, KindRule, KindGuardrail), PermissionPolarity: pick(r, "", "", PermissionNeutral, PermissionRestrictOrVerify, " Grant_Or_Relax ")}
		want := refRuleOwnHasGrantPolarity(ru)
		if got := ruleOwnHasGrantPolarity(ru); got != want {
			t.Fatalf("rule %+v: got %v want %v", ru, got, want)
		}
		seen[fmt.Sprint("rule ", want)]++
		e := &entry.Entry{Facet: pick(r, entry.Interaction, entry.Workflow, entry.World), Grain: entry.Action, Text: field(),
			Choice: field(), Exception: field(), Situation: field(), Situations: []string{field(), field()}, Impact: entry.Impact{Action: field()}}
		want = refBackingEntryHasGrantPolarity(st, e)
		if got := backingEntryHasGrantPolarity(st, e); got != want {
			t.Fatalf("entry %+v: got %v want %v", e, got, want)
		}
		seen[fmt.Sprint("entry ", want)]++
	}
	for _, k := range []string{"rule true", "rule false", "entry true", "entry false"} {
		if seen[k] < 500 {
			t.Fatalf("too few samples: %v", seen)
		}
	}
}

func TestFindTargetRuleMatchesPairwiseComparison(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	// Texts that differ only in the last rune are equally similar to each other, which produces ties above the threshold.
	const long = "check the release notes and the rollback plan before every deploy to the shared cluster "
	text := func() string {
		switch r.Intn(4) {
		case 0:
			return pick(r, "", " ", "…", "!", "\u200b", "a", "Ａ", "确")
		case 1:
			return pick(r, "Always", "部署之前", "ＡＢＣ") + pick(r, "", " ", "!") + pick(r, "check", "确认", "abc")
		default:
			return long + pick(r, "a", "b", "c", "d", "e", "f", "g", "h")
		}
	}
	var exact, near, blank, tied int
	for round := 0; round < 3000; round++ {
		s := NewState()
		for i := r.Intn(14); i >= 0; i-- {
			ru := &LedgerRule{ID: fmt.Sprintf("lr-%02d", i), Kind: pick(r, KindRule, KindRule, KindGuardrail),
				Scope: pick(r, "", "global", "GLOBAL", " project:a "), Text: text(), EvidenceCount: r.Intn(2),
				Status: pick(r, StatusHard, StatusActive, StatusProposed, StatusDemoted, StatusRetired)}
			if r.Intn(2) == 0 {
				ru.CompactText = text()
			}
			if r.Intn(8) == 0 {
				ru.MergedInto = "lr-00"
			}
			s.Rules[ru.ID] = ru
		}
		for k := 0; k < 4; k++ {
			ev := ObservationEvent{Text: text()}
			scope := normalizeScope(pick(r, "global", "project:a"))
			got, want := findTargetRule(s, ev, KindRule, scope), refFindRuleByText(s, ev.Text, KindRule, scope)
			if got != want {
				t.Fatalf("round %d event %q: got %+v want %+v", round, ev.Text, got, want)
			}
			if want == nil {
				continue
			}
			switch q := norm.Q(ev.Text); {
			case q == "":
				blank++
			case norm.Q(want.Text) == q || norm.Q(want.CompactText) == q:
				exact++
			default:
				near++
				same := 0
				for _, o := range s.Rules {
					if o.MergedInto == "" && o.Status != StatusRetired && o.Kind == KindRule && normalizeScope(o.Scope) == scope &&
						norm.Jaccard(o.Text, ev.Text) == norm.Jaccard(want.Text, ev.Text) {
						same++
					}
				}
				if same > 1 {
					tied++
				}
			}
		}
	}
	if exact < 100 || near < 100 || blank < 100 || tied < 50 {
		t.Fatalf("too few samples: exact %d near %d blank %d tied %d", exact, near, blank, tied)
	}
}

func TestSortAutoPromotionRulesKeepsPermutation(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	for round := 0; round < 100; round++ {
		got := make([]*LedgerRule, r.Intn(50))
		before := make([]LedgerRule, len(got))
		for i := range got {
			// Few distinct IDs, so many rules compare equal and only the same comparisons give the same order.
			got[i] = &LedgerRule{ID: pick(r, "lr-1", "lr-2"), Kind: pick(r, KindRule, KindGuardrail), EvidenceCount: r.Intn(2),
				Text:      pick(r, "Never delete without confirmation", "可以直接提交", "先给结论", "must verify before deploy", "misc", " "),
				Origin:    pick(r, OriginExtracted, OriginUserAuthored, OriginSeedConfirmed, OriginCorroboratedClue),
				FirstSeen: pick(r, "", " ", "2026-10-01", "2026-11-01"), PermissionPolarity: pick(r, "", "", PermissionRestrictOrVerify, PermissionGrantOrRelax)}
			before[i] = *got[i]
		}
		in := slices.Clone(got)
		want := slices.Clone(got)
		refSortAutoPromotionRules(want)
		sortAutoPromotionRules(got)
		if !slices.Equal(got, want) {
			t.Fatalf("round %d: order differs for %d rules", round, len(got))
		}
		for i, ru := range in {
			if !reflect.DeepEqual(*ru, before[i]) {
				t.Fatalf("round %d: sorting changed rule %+v", round, before[i])
			}
		}
	}
}

func ledgerRulesText(r *rand.Rand, i int) string {
	en := []string{"Always", "never", "check", "deploy", "branch", "review", "before", "merging", "release", "notes", "tests", "config", "rollback", "plan", "summary", "table", "short", "reply", "schema", "migration", "latency", "alert", "draft", "verify", "source", "links"}
	zh := []string{"先给结论", "不要", "直接", "提交", "代码", "之前", "必须", "确认", "测试", "结果", "文档", "保持", "简短", "表格", "上线", "回滚", "方案", "说明", "原因", "数据", "来源", "核对", "项目", "用中文", "回复", "避免", "重复", "风险"}
	var b strings.Builder
	for k := 8 + r.Intn(8); k > 0; k-- {
		if i%3 == 0 {
			b.WriteString(pick(r, en...) + " ")
			continue
		}
		b.WriteString(pick(r, zh...))
		if k%4 == 0 {
			b.WriteString("，")
		}
	}
	return fmt.Sprintf("%s(case %d)", b.String(), i)
}

// ledgerRulesLibrary builds a synthetic store and a ledger whose rules are backed by part of its entries.
func ledgerRulesLibrary(nEntries, nRules int) (*State, *store.State) {
	r := rand.New(rand.NewSource(7))
	st := &store.State{Entries: make(map[string]*entry.Entry, nEntries)}
	s := NewState()
	day := func(k int) string {
		return time.Date(2026, 6, 1+k%180, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	}
	id := func(i int) string { return fmt.Sprintf("e-%06d", i%nEntries) }
	for i := 0; i < nEntries; i++ {
		e := &entry.Entry{ID: id(i), Facet: []entry.Facet{entry.Interaction, entry.Workflow, entry.Tools, entry.World}[i%4], Grain: entry.Action,
			Text: ledgerRulesText(r, i), Status: entry.Stable, Origin: entry.Behavior, First: day(i), Last: day(i + 20), Count: 1 + i%4, Tagged: true,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}
		if i%3 == 1 {
			e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: fmt.Sprintf("project-%d", i%12)}}
		}
		if i%9 == 0 {
			e.Situation = ledgerRulesText(r, i+1)
		}
		for k := 0; k <= i%4; k++ {
			e.Evidence = append(e.Evidence, entry.Evidence{Source: entry.SrcChat, Ref: fmt.Sprintf("chats/chat-%d", (i*3+k)%900), Day: day(i + k*6), Who: entry.WhoSelf, Role: "user", Quote: e.Text})
		}
		st.Entries[e.ID] = e
	}
	statuses := []RuleStatus{StatusProposed, StatusProposed, StatusActive, StatusProposed, StatusHard, StatusRetired, StatusProposed, StatusDemoted}
	for i := 0; i < nRules; i++ {
		e := st.Entries[id(i*5)]
		kind, scope := []RuleKind{KindRule, KindRule, KindRule, KindGuardrail, KindCognitivePattern}[i%5], "global"
		if e.Scopes[0].Kind == entry.ScopeProject {
			scope = "project:" + e.Scopes[0].Name
		}
		ru := &LedgerRule{ID: RuleID(kind, scope, e.Text), Kind: kind, Scope: scope, Text: e.Text, Status: statuses[i%8], Origin: OriginExtracted, FirstSeen: e.First, LastEvidenceAt: e.Last}
		if i%3 == 0 {
			ru.CompactText = clipRunes(e.Text, 40)
		}
		for k := 0; k <= i%5; k++ {
			ru.EvidenceIDs = append(ru.EvidenceIDs, CanonicalSightingID(id((i+k)*5), day(i+k*9), fmt.Sprintf("chats/chat-%d", (i+k)%900)))
			ru.DistinctDays = append(ru.DistinctDays, day(i+k*9))
		}
		ru.EvidenceCount = len(ru.EvidenceIDs)
		e.LedgerRef = ru.ID
		s.Rules[ru.ID] = ru
	}
	return s, st
}

func benchLedgerRules(b *testing.B, run func(b *testing.B, s *State, st *store.State)) {
	for _, z := range []struct{ entries, rules int }{{2000, 200}, {10000, 800}} {
		s, st := ledgerRulesLibrary(z.entries, z.rules)
		b.Run(fmt.Sprintf("entries=%d/rules=%d", z.entries, z.rules), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				c := s.Clone()
				b.StartTimer()
				run(b, c, st)
			}
		})
	}
}

func BenchmarkLedgerRulesExport(b *testing.B) {
	benchLedgerRules(b, func(b *testing.B, s *State, st *store.State) {
		s.ExportResidentWithPolicy(st, "2026-12-10", DefaultPolicy())
	})
}

func BenchmarkLedgerRulesMap(b *testing.B) {
	benchLedgerRules(b, func(b *testing.B, s *State, st *store.State) {
		if _, err := Map(context.Background(), st, s, MapOptions{AsOfDay: "2026-12-10", Force: true, ReadOnlyEntries: true}); err != nil {
			b.Fatal(err)
		}
	})
}

// BenchmarkLedgerRulesRecord records eight new observations, as the daily pass does for one unit.
func BenchmarkLedgerRulesRecord(b *testing.B) {
	r := rand.New(rand.NewSource(11))
	var evs []ObservationEvent
	for i := 0; i < 8; i++ {
		text := ledgerRulesText(r, 900000+i)
		evs = append(evs, ObservationEvent{EntryID: CanonicalSightingID(fmt.Sprintf("e-new-%d", i), "2026-12-10", "chats/chat-3"), Kind: KindRule, Scope: "global",
			Text: text, Day: "2026-12-10", Scene: "chats/chat-3", Quote: text, Origin: OriginExtracted})
	}
	benchLedgerRules(b, func(b *testing.B, s *State, st *store.State) {
		for _, ev := range evs {
			RecordWithStorePolicy(s, st, ev, "2026-12-10", DefaultPolicy())
		}
	})
}
