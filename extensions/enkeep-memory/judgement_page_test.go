package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The old judgement layer, migrated, is on the 记忆 tab as entries: a pattern is a class counted from its judgements,
// and its page shows the judgements under it with the owner's own words; the legacy pages still open.
func TestJudgementTab(t *testing.T) {
	fx, err := kbsrc.LoadFixture("testdata/sample")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := st.S
	for i, day := range []string{"2026-10-28", "2026-11-04", "2026-11-05"} {
		id := "j-" + string(rune('a'+i))
		chat := []string{"chats/a", "chats/b", "chats/a"}[i]
		s.Judgements[id] = &store.Judgement{ID: id, Claim: "整片果园减产时先分地块查看", Trigger: "整片果园减产", Choice: "先按地块分开看", Why: "整片减产可能是某一块地拖的", Rejected: "直接全园补肥",
			Dimension: "决策", Chat: chat, Day: day, Pattern: "p-001", Confidence: "high",
			Evidence: []store.Evidence{{Chat: chat, Day: day, N: 4, Speaker: "我", Role: "user", Quote: "先看分地块的收成，分开没问题再全园补肥"}}}
	}
	for i, day := range []string{"2026-10-29", "2026-11-03", "2026-11-06"} {
		id := "j-s" + string(rune('a'+i))
		chat := []string{"chats/c", "chats/b", "chats/c"}[i]
		s.Judgements[id] = &store.Judgement{ID: id, Claim: "最大果子的结论要抽样", Trigger: "最大果子", Choice: "随机摘几个看整棵树", Why: "只挑大果会让估产偏", Dimension: "思考", Chat: chat, Day: day, Pattern: "p-003", Confidence: "high",
			Evidence: []store.Evidence{{Chat: chat, Day: day, N: 5, Speaker: "我", Role: "user", Quote: "随机摘几个可能是另一个样子"}}}
	}
	s.Patterns["p-003"] = &store.Pattern{ID: "p-003", Name: "先看摘样有没有偏", Dimension: "思考", Definition: "最大果子的结论要随机摘样再信"}
	s.Patterns["p-001"] = &store.Pattern{ID: "p-001", Name: "先分块再补肥", Dimension: "决策", Definition: "整片果园减产时先按地块分开看，没问题再全园补肥"}
	s.Patterns["p-002"] = &store.Pattern{ID: "p-002", Name: "种子模式", Dimension: "思考", Definition: "还没有证据", Status: "seed", Seed: true}
	s.Traits["t-001"] = &store.Trait{ID: "t-001", Name: "看树先于看果", Definition: "先查树势和土壤", Patterns: []string{"p-001", "p-003"}, Status: "candidate"}
	a := &app{c: &curate.Curator{Src: fx, St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}}}
	st.Lock()
	if _, err := a.c.Migrate(); err != nil {
		t.Fatal(err)
	}
	a.c.Recount()
	a.c.Publish()
	st.Unlock()
	ctx := context.Background()
	home := func(p page) string {
		return within(t, "the judgement tab", func() (any, error) { return a.home(ctx, uiReq(p, "")) })
	}
	list := home(page{Tab: "memory"})
	for _, want := range []string{"整片果园减产时先按地块分开看", "3 次", "稳定"} {
		if !strings.Contains(list, want) {
			t.Errorf("the tab does not show %q: %s", want, list)
		}
	}
	var pid string
	for id, e := range st.S.Entries {
		if e.Text == "整片果园减产时先按地块分开看，没问题再全园补肥" {
			pid = id
		}
	}
	page1 := home(page{Tab: "memory", Open: "e:" + pid})
	for _, want := range []string{"先看分地块的收成，分开没问题再全园补肥", "整片果园减产时先分地块查看", "同类情境出现 3 次", "3 个活跃天"} {
		if !strings.Contains(page1, want) {
			t.Errorf("the entry page does not show %q: %s", want, page1)
		}
	}
	home(page{Tab: "judgement"})
	home(page{Tab: "judgement", Open: "t-001"})
	home(page{Tab: "judgement", Open: "p-404"})
}
