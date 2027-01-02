package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

// indexedCard is card as it was when it opened the full index of every space.
func indexedCard(c *ctx) *wire.View {
	if len(c.b.Spaces) == 0 {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{
			Type: wire.ComponentEmpty, Title: "还没有空间",
			Detail: "选个模板就能开始记，比如读书清单、订阅续费、家里的东西",
			Button: &wire.EmptyButton{Title: "选个模板", Action: *ext.Open("start", PageUI, state{}, "空间")},
		}}}}}
	}
	var all tally
	var doing []located
	var concerns []concern
	entries := 0
	for _, sp := range c.b.Spaces {
		entries += len(sp.Entities)
		w := kernel.Open(sp)
		all.add(tallyOf(w, sp.Entities))
		concerns = append(concerns, concernsIn(sp, w, c.now, c.loc)...)
		for _, e := range sp.Entities {
			if w.Phase(e) == kernel.Doing {
				doing = append(doing, located{sp: sp, e: e})
			}
		}
	}
	sortConcerns(concerns)
	slices.SortStableFunc(doing, func(a, b located) int { return b.e.Updated.Compare(a.e.Updated) })
	pct, detail, tone := "—", "", ""
	if p, ok := all.percent(); ok {
		pct, detail, tone = fmt.Sprintf("%d%%", p), fmt.Sprintf("已完成 %d", all.done), wire.TonePositive
	}
	v := &wire.View{Sections: []wire.Section{{Items: []wire.Component{statGrid([]wire.Stat{
		{Label: "进行中", Value: strconv.Itoa(all.doing), Detail: fmt.Sprintf("%d 个空间，共 %d 条", len(c.b.Spaces), entries)},
		{Label: "待办", Value: strconv.Itoa(all.todo)},
		dueStat(concerns),
		{Label: "完成度", Value: pct, Detail: detail, Tone: tone},
	})}}}}
	items := []wire.Component{}
	listed := map[*kernel.Entity]bool{}
	for _, cn := range concerns {
		if len(items) == cardRows {
			break
		}
		items = append(items, concernRow(cn, cn.sp.Name))
		listed[cn.e] = true
	}
	title := "正在进行"
	if len(items) > 0 {
		title = "需要关注"
	}
	for _, l := range doing {
		if len(items) == cardRows {
			break
		}
		if !listed[l.e] {
			items = append(items, c.cardRow(l))
		}
	}
	if len(items) > 0 {
		v.Sections = append(v.Sections, wire.Section{Title: title, Items: items})
	}
	return v
}

// randomBase has up to three spaces that share type keys but not their flows and properties. Some records have a type
// or a status their space does not know.
func randomBase(r *rand.Rand) *kernel.Base {
	b := &kernel.Base{Format: 1}
	for s := range r.IntN(4) {
		sp := &kernel.Space{ID: fmt.Sprintf("s%d", s), Name: fmt.Sprintf("空间%d", s)}
		for k := range r.IntN(4) {
			t := &kernel.Type{Key: fmt.Sprintf("t%d", k), Name: fmt.Sprintf("类型%d", k)}
			if r.IntN(4) > 0 {
				phases := []kernel.Phase{kernel.Todo, kernel.Doing, kernel.Done, kernel.Dropped}
				for i, n := range r.Perm(len(phases)) {
					t.Flow = append(t.Flow, kernel.Stage{Name: fmt.Sprintf("状态%d", i), Phase: phases[n]})
				}
			}
			for p := range r.IntN(5) {
				t.Props = append(t.Props, []kernel.Prop{
					{Kind: kernel.KindDate}, {Kind: kernel.KindDate}, {Kind: kernel.KindText},
					{Kind: kernel.KindRelation, Target: "t0", Many: true}, {Kind: kernel.KindRollup, Via: "origin", Op: "count"},
				}[r.IntN(5)])
				t.Props[p].Key, t.Props[p].Name = fmt.Sprintf("p%d", p), fmt.Sprintf("属性%d", p)
			}
			sp.Types = append(sp.Types, t)
		}
		for i := range r.IntN(12) {
			e := &kernel.Entity{ID: fmt.Sprintf("e%d%d", s, i), Type: fmt.Sprintf("t%d", r.IntN(4)), Title: fmt.Sprintf("条目%d", i),
				Status: fmt.Sprintf("状态%d", r.IntN(5)), Values: map[string]any{}, Updated: testNow.Add(-time.Duration(r.IntN(5)) * time.Hour)}
			for p := range 5 {
				if r.IntN(3) > 0 {
					e.Values[fmt.Sprintf("p%d", p)] = day(r.IntN(24) - 8)
				} else {
					e.Values[fmt.Sprintf("p%d", p)] = []string{fmt.Sprintf("e%d0", s)}
				}
			}
			if r.IntN(3) == 0 {
				e.Origin = fmt.Sprintf("e%d0", s)
			}
			sp.Entities = append(sp.Entities, e)
		}
		b.Spaces = append(b.Spaces, sp)
	}
	return b
}

func TestCardMatchesFullIndex(t *testing.T) {
	var drawn strings.Builder
	check := func(b *kernel.Base) {
		t.Helper()
		c := &ctx{b: b, now: testNow, loc: time.FixedZone("", 8*3600)}
		got, err := json.Marshal(c.card())
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(indexedCard(c))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("card = %s\nwant %s", got, want)
		}
		drawn.Write(got)
	}
	if err := storeWith(t, true, templateKeys()...).View(func(b *kernel.Base) error { check(b); return nil }); err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		check(randomBase(r))
	}
	for _, part := range []string{"还没有空间", "正在进行", "需要关注", "已过 3 天", "今天到期", "还有 7 天", `"已完成 `} {
		if !strings.Contains(drawn.String(), part) {
			t.Errorf("no card shows %q", part)
		}
	}
}

// cardBase has the given number of spaces with n tasks each. Every task is linked to the first record and has a date.
func cardBase(spaces, n int, status func(i int) string) *kernel.Base {
	b := &kernel.Base{Format: 1}
	for s := range spaces {
		sp := &kernel.Space{ID: fmt.Sprintf("s%d", s), Name: "项目", Types: []*kernel.Type{{Key: "task", Name: "任务",
			Flow:  []kernel.Stage{{Name: "待办", Phase: kernel.Todo}, {Name: "进行中", Phase: kernel.Doing}, {Name: "完成", Phase: kernel.Done}},
			Props: []kernel.Prop{{Key: "after", Name: "前置", Kind: kernel.KindRelation, Target: "task"}, {Key: "due", Name: "截止", Kind: kernel.KindDate}}}}}
		for i := range n {
			e := &kernel.Entity{ID: fmt.Sprintf("e%d_%d", s, i), Type: "task", Title: "写周报", Status: status(i),
				Values: map[string]any{"due": day(i%60 - 5)}, Updated: testNow.Add(-time.Duration(i) * time.Minute)}
			if i > 0 {
				e.Values["after"] = []string{fmt.Sprintf("e%d_0", s)}
			}
			sp.Entities = append(sp.Entities, e)
		}
		b.Spaces = append(b.Spaces, sp)
	}
	return b
}

// Finished records are only counted, so the card must not allocate for each of them.
func TestCardAllocatesNothingPerFinishedRecord(t *testing.T) {
	allocs := func(n int) float64 {
		c := &ctx{b: cardBase(1, n, func(int) string { return "完成" }), now: testNow, loc: time.UTC}
		return testing.AllocsPerRun(20, func() { c.card() })
	}
	if few, many := allocs(20), allocs(1000); many > few+5 {
		t.Errorf("card of 1000 finished records makes %v allocations, of 20 it makes %v", many, few)
	}
}

func mixedStatus(i int) string { return []string{"待办", "进行中", "完成", "完成"}[i%4] }

func BenchmarkCard(b *testing.B) {
	for _, size := range [][2]int{{0, 0}, {50, 0}, {1, 1}, {1, 20}, {1, 1000}, {5, 200}} {
		b.Run(fmt.Sprintf("spaces=%d/records=%d", size[0], size[1]), func(b *testing.B) {
			c := &ctx{b: cardBase(size[0], size[1], mixedStatus), now: testNow, loc: time.UTC}
			b.ReportAllocs()
			for b.Loop() {
				c.card()
			}
		})
	}
}

// BenchmarkCardRequest is a whole card request, answered from a store.
func BenchmarkCardRequest(b *testing.B) {
	for _, n := range []int{20, 1000} {
		b.Run(fmt.Sprintf("records=%d", n), func(b *testing.B) {
			st := store.Open("")
			if err := st.Update(func(base *kernel.Base, _ time.Time) error {
				*base = *cardBase(1, n, mixedStatus)
				return nil
			}); err != nil {
				b.Fatal(err)
			}
			a := newApp(st)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := a.Card(context.Background(), request(5, state{}, nil, "")); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
