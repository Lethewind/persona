package main

// PR 1 redesign regression tests: the four-tab information architecture, legacy route
// compatibility, the manage page, the topics chart/cards, and the compact overview card.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func findChart(v *wire.View) *wire.Component {
	for _, sec := range v.Sections {
		for i := range sec.Items {
			if sec.Items[i].Type == wire.ComponentChart {
				return &sec.Items[i]
			}
		}
	}
	return nil
}

func findGrid(v *wire.View, maxColumns int) *wire.Component {
	for _, sec := range v.Sections {
		for i := range sec.Items {
			c := &sec.Items[i]
			if c.Type == wire.ComponentGrid && c.MaxColumns == maxColumns {
				return c
			}
		}
	}
	return nil
}

// The top bar has exactly the four PR 1 sections and never carries a count badge.
func TestPR1BarTabsFourWithoutBadges(t *testing.T) {
	for _, loc := range []string{"zh-Hans", "en"} {
		tabs := barTabs(trOf(loc, ""))
		if len(tabs) != 4 {
			t.Fatalf("barTabs(%s) = %d tabs, want 4", loc, len(tabs))
		}
		want := []string{tabStart, tabFacets, tabPeople, tabReview}
		for i, w := range want {
			if tabs[i].Value != w {
				t.Errorf("tab %d = %q, want %q", i, tabs[i].Value, w)
			}
			if tabs[i].Badge != "" {
				t.Errorf("tab %s must not carry a badge, got %q", w, tabs[i].Badge)
			}
		}
	}
}

// Every legacy route value still resolves to a real page after the IA change.
func TestPR1LegacyRoutesStayReachable(t *testing.T) {
	a := v4App(t)
	seed(a)
	routes := []page{
		{Tab: tabCheck},
		{Tab: tabSwitches},
		{Tab: tabReports},
		{Tab: tabOlder},
		{Tab: tabRulebooks},
		{Tab: tabStart, Open: "rulebooks"},
		{Tab: tabStart, Open: "manage"},
		{Tab: tabStart, Open: "overview"},
		{Tab: tabStart, Open: "ledger"},
		{Tab: tabStart, Open: "profile"},
		{Tab: tabStart, Open: "onboarding"},
	}
	for _, p := range routes {
		v, _ := render(t, a, p, "zh-Hans")
		if v.Title == "不见了" {
			t.Errorf("route %+v rendered the gone page", p)
		}
	}
}

// The home page carries the header and the two visual entry cards, keeps the review-first
// row and manage entry, and never hosts the managed-rulebook card or the old jargon.
func TestPR1HomeStructureAndCopy(t *testing.T) {
	a := v4App(t)
	seed(a)
	a.c.St.Lock()
	a.c.St.S.Proposals = append(a.c.St.S.Proposals, &store.Proposal{ID: "p-pr1-1", Status: "pending", Risk: "high"})
	a.c.St.Unlock()
	v, zh := render(t, a, page{Tab: tabStart}, "zh-Hans")
	if v.Tabs == nil || len(v.Tabs.Items) != 4 {
		t.Fatalf("home must draw the four-tab bar, got %+v", v.Tabs)
	}
	grid := findGrid(v, 2)
	if grid == nil || len(grid.Tiles) != 2 {
		t.Fatalf("home must have a 2-column grid with two entry tiles: %+v", grid)
	}
	titles := map[string]bool{}
	for _, tile := range grid.Tiles {
		titles[tile.Title] = true
		if tile.Action == nil || tile.Action.Push == nil {
			t.Errorf("entry tile %q must carry a push action", tile.Title)
		}
	}
	if !titles["我的画像"] || !titles["助手规则"] {
		t.Fatalf("home entry tiles = %v, want 我的画像 and 助手规则", titles)
	}
	for _, want := range []string{"助手如何理解我", "建议先看", "管理记忆", "近期回顾"} {
		if !strings.Contains(zh, want) {
			t.Errorf("home missing %q", want)
		}
	}
	for _, gone := range []string{"托管规则集", "硬规则", "违规待转硬", "影子模式"} {
		if strings.Contains(zh, gone) {
			t.Errorf("home must not show %q", gone)
		}
	}
	for _, tb := range v.Tabs.Items {
		if tb.Badge != "" {
			t.Errorf("home tab %s carries badge %q", tb.Value, tb.Badge)
		}
	}
}

// The manage page gathers every low-frequency area and keeps a working action per tile.
func TestPR1ManagePageEntries(t *testing.T) {
	a := v4App(t)
	seed(a)
	v, zh := render(t, a, page{Tab: tabStart, Open: "manage"}, "zh-Hans")
	for _, want := range []string{
		"初始偏好", "自动整理与使用范围", "抽查记忆是否准确", "近期回顾",
		"助手规则", "托管规则集", "记忆体检", "整理记录", "旧版记忆",
	} {
		if !strings.Contains(zh, want) {
			t.Errorf("manage page missing %q", want)
		}
	}
	grid := findGrid(v, 3)
	if grid == nil || len(grid.Tiles) < 7 {
		t.Fatalf("manage first grid must hold at least seven tiles, got %+v", grid)
	}
	for _, tile := range grid.Tiles {
		if tile.Action == nil {
			t.Errorf("manage tile %q has no action", tile.Title)
		}
	}
	// Source and delivery diagnostics stay reachable from manage.
	for _, want := range []string{"来源", "送到助手那里了没有"} {
		if !strings.Contains(zh, want) {
			t.Errorf("manage page must preserve diagnostics section %q", want)
		}
	}
}

// The topics landing shows a stacked two-series bar chart in count mode plus exact-number
// cards that independently navigate to each facet.
func TestPR1TopicsChartAndCards(t *testing.T) {
	a := v4App(t)
	seed(a)
	v, zh := render(t, a, page{Tab: tabFacets}, "zh-Hans")
	chart := findChart(v)
	if chart == nil {
		t.Fatal("topics overview has no chart")
	}
	if chart.Kind != wire.ChartKindBar || !chart.Stacked {
		t.Fatalf("chart must be a stacked bar, got kind=%s stacked=%v", chart.Kind, chart.Stacked)
	}
	if len(chart.Series) != 2 {
		t.Fatalf("chart must have two series, got %d", len(chart.Series))
	}
	if chart.Series[0].Name != "已确定" || chart.Series[1].Name != "仍在观察" {
		t.Fatalf("unexpected series names %q / %q", chart.Series[0].Name, chart.Series[1].Name)
	}
	if len(chart.Series[0].Points) != len(facetsShown) {
		t.Fatalf("chart points = %d, want %d facets", len(chart.Series[0].Points), len(facetsShown))
	}
	if !strings.Contains(zh, "按分类查看") {
		t.Fatal("topics overview missing card section title")
	}
	cards := findGrid(v, 3)
	if cards == nil || len(cards.Tiles) != len(facetsShown) {
		t.Fatalf("facet card grid must have %d tiles, got %+v", len(facetsShown), cards)
	}
	for _, tile := range cards.Tiles {
		if tile.Action == nil || tile.Action.Push == nil {
			t.Errorf("facet card %q must navigate", tile.Title)
		}
	}
}

// Switching the chart to share mode stores the mode and renders percentages.
func TestPR1ChartModeSwitch(t *testing.T) {
	a := v4App(t)
	a.c.St.S.Entries = map[string]*entry.Entry{
		"one":   {ID: "one", Facet: entry.Interaction, Status: entry.Stable},
		"two":   {ID: "two", Facet: entry.Interaction, Status: entry.Candidate},
		"three": {ID: "three", Facet: entry.Interaction, Status: entry.Candidate},
		"four":  {ID: "four", Facet: entry.Interaction, Status: entry.Candidate},
	}
	_, next := act(t, a, page{Tab: tabFacets}, "facet:chart", map[string]string{"chart_mode": "share"}, "zh-Hans")
	if next.Class != chartModeShare {
		t.Fatalf("next.Class = %q, want share", next.Class)
	}
	v, _ := render(t, a, next, "zh-Hans")
	chart := findChart(v)
	if chart == nil || chart.Unit != "%" {
		t.Fatalf("share chart must use percent unit, got %+v", chart)
	}
	if len(chart.Series) != 2 {
		t.Fatalf("share series: %+v", chart.Series)
	}
	for i, series := range chart.Series {
		if len(series.Points) != len(facetsShown) {
			t.Fatalf("missing topics: %+v", series)
		}
		for j, point := range series.Points {
			want := 0.0
			if facetsShown[j] == entry.Interaction {
				want = []float64{25, 75}[i]
			}
			if point.Value != want || point.Display != fmt.Sprintf("%.0f%%", want) {
				t.Errorf("%s / %s = %+v, want %.0f%%", series.Name, point.Label, point, want)
			}
		}
	}
	if got := chartMode("bogus"); got != chartModeCount {
		t.Fatalf("chartMode(bogus) = %q, want count", got)
	}
}

// The overview card stays within the host's two-section / twelve-component cap. The last
// updated value comes from a real daily run or persisted summary, never from a summary
// built on demand with today's date.
func TestPR1TodayCardLimitsAndDate(t *testing.T) {
	a := v4App(t)
	st := a.c.St
	st.Lock()
	a.c.Publish()
	st.Unlock()
	snap := a.c.Live.Snapshot()
	if snap == nil || snap.Profile == nil || snap.Profile.Day == "" {
		t.Fatal("expected an on-demand summary on startup")
	}
	home, _ := render(t, a, page{Tab: tabStart}, "zh-Hans")
	for _, sec := range home.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentHeader && len(item.Facts) > 0 {
				t.Fatalf("unexpected startup date: %+v", item.Facts)
			}
		}
	}
	card, err := a.today(t.Context(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(card); err != nil {
		t.Fatalf("today card fails CheckView: %v", err)
	}
	items := 0
	for _, sec := range card.Sections {
		items += len(sec.Items)
	}
	if len(card.Sections) > 2 || items > 12 {
		t.Fatalf("card cap exceeded: sections=%d items=%d", len(card.Sections), items)
	}
	raw, _ := json.Marshal(card)
	if !strings.Contains(string(raw), "还没运行") {
		t.Fatalf("card without runs should say not run yet: %s", raw)
	}

	if err := profile.Save(st.Dir, &profile.Summary{Day: "2026-11-29"}); err != nil {
		t.Fatal(err)
	}
	if got := a.lastUpdatedDay(st.S); got != "2026-11-29" {
		t.Fatalf("persisted summary day = %q", got)
	}
	st.S.Runs = []*store.Run{
		{Kind: "daily", Period: "2026-11-30", Finished: "2026-12-01T00:00:00Z"},
		{Kind: "daily", Period: "2026-12-01", Finished: "2026-12-02T00:00:00Z", DryRun: true},
		{Kind: "daily", Period: "2026-12-02"},
	}
	card2 := a.todayCard(trOf("zh-Hans", ""), st.S, 6)
	raw2, _ := json.Marshal(card2)
	if !strings.Contains(string(raw2), "2026-11-30") {
		t.Fatalf("card must show the newest daily run day: %s", raw2)
	}
}

// badge() is safe without a hub (the clear event is best-effort and never panics).
func TestPR1BadgeClearWithoutHub(t *testing.T) {
	a := &app{}
	a.badge()
}

func pr1Item(t *testing.T, v *wire.View, id string) wire.Component {
	t.Helper()
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			if item.Action != nil && item.Action.ID == id {
				return item
			}
		}
	}
	t.Fatalf("missing action %q in %q", id, v.Title)
	return wire.Component{}
}

func pr1Destination(t *testing.T, v *wire.View, id string) page {
	t.Helper()
	push := pr1Item(t, v, id).Action.Push
	if push == nil {
		t.Fatalf("%q has no push", id)
	}
	var dst page
	if err := json.Unmarshal([]byte(push.State), &dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestPR1TopicsOpenProfile(t *testing.T) {
	a := v4App(t)
	seed(a)
	for _, loc := range []string{"zh-Hans", "en"} {
		tr := trOf(loc)
		topics, _ := render(t, a, page{Tab: tabFacets}, loc)
		if link := pr1Item(t, topics, "open:profile"); link.Title != tr.s("协作偏好", "Collaboration preferences") {
			t.Fatalf("profile link: %q", link.Title)
		}
		dst := pr1Destination(t, topics, "open:profile")
		v, raw := render(t, a, dst, loc)
		if dst.Open != "profile" || !strings.Contains(v.Title, tr.s("协作偏好", "Collaboration preferences")) || !strings.Contains(raw, tr.s("稳定条目", "settled entries")) {
			t.Fatalf("profile content missing: %s", raw)
		}
		if b := pr1Item(t, v, "profile:refresh"); b.Type != wire.ComponentButton || b.Title != tr.s("立即刷新汇总", "Refresh summary") {
			t.Fatalf("refresh button: %+v", b)
		}
	}
}

func TestPR1BadgeClearEvent(t *testing.T) {
	a := v4App(t)
	a.c.St.S.Proposals = []*store.Proposal{{ID: "K-1", Status: "pending"}}
	prog := program(a)
	prog.Init = func(_ context.Context, _ *ext.Init, hub *ext.Hub) (map[string]any, error) {
		a.hub = hub
		a.badge()
		return nil, nil
	}
	h := exttest.Start(t, manifest, exttest.Serve(t, prog))
	for _, event := range h.Events() {
		if event.Name != "ui.badge" {
			continue
		}
		var badge wire.BadgeEvent
		if err := json.Unmarshal(event.Params, &badge); err != nil {
			t.Fatal(err)
		}
		if badge.Contribution != "enkeep-memory" || badge.Text != "" || badge.Tone != "" {
			t.Fatalf("unexpected badge %s", event.Params)
		}
		return
	}
	t.Fatal("no ui.badge event")
}

func pr1Host(t *testing.T, a *app) *exttest.Host {
	t.Helper()
	prog := program(a)
	prog.Init = nil // Use the fixture store without starting scheduled jobs.
	return exttest.Start(t, manifest, exttest.Serve(t, prog))
}

func TestPR1LegacySDKNavigation(t *testing.T) {
	h := pr1Host(t, v4App(t))
	for _, tc := range []struct {
		src         page
		cols, count int
	}{
		{page{Tab: tabStart}, 2, 2}, {page{Tab: tabFacets}, 3, 6}, {page{Tab: tabStart, Open: "manage"}, 3, 7},
	} {
		params := wire.UIParams{Contribution: "enkeep-memory", Placement: wire.PlacementNavPage, Size: wire.SizeFull, Locale: "zh-Hans", State: ext.EncodeState(tc.src), UIVersion: 3}
		var modern wire.View
		if err := h.Call("ui.render", params, &modern); err != nil {
			t.Fatal(err)
		}
		grid := findGrid(&modern, tc.cols)
		if grid == nil || len(grid.Tiles) != tc.count {
			t.Fatalf("v3 grid for %+v: %+v", tc.src, grid)
		}
		for _, version := range []int{1, 2} {
			params.UIVersion = version
			var legacy wire.View
			if err := h.Call("ui.render", params, &legacy); err != nil {
				t.Fatal(err)
			}
			rows := map[string]*wire.Action{}
			for _, sec := range legacy.Sections {
				for _, item := range sec.Items {
					if item.Type == wire.ComponentGrid {
						t.Fatalf("grid in UI v%d", version)
					}
					if item.Type == wire.ComponentRow {
						rows[item.Title] = item.Action
					}
				}
			}
			for _, tile := range grid.Tiles {
				if tile.Action == nil || tile.Action.Push == nil {
					t.Fatalf("no modern push on %s", tile.Title)
				}
				action := rows[tile.Title]
				if action == nil || !strings.HasPrefix(action.ID, "ext.push.") {
					t.Fatalf("UI v%d missing SDK action for %s", version, tile.Title)
				}
				tap := params
				tap.Action = action.ID
				var res wire.ActionResult
				if err := h.Call("ui.action", tap, &res); err != nil {
					t.Fatalf("v%d %s: %v", version, tile.Title, err)
				}
				if res.View == nil || len(res.View.Sections) == 0 || res.View.Title == "不见了" {
					t.Fatalf("v%d %s did not open", version, tile.Title)
				}
				if tile.Title == "记忆体检" {
					if tile.Action.Push.UI != "enkeep-memory-health" || action.Push == nil || action.Push.UI != "" {
						t.Fatalf("unexpected health targets: modern=%+v legacy=%+v", tile.Action.Push, action.Push)
					}
					if res.View.Title != "记忆体检" {
						t.Fatalf("wrong health page: %q", res.View.Title)
					}
				} else if res.View.State != tile.Action.Push.State {
					t.Fatalf("v%d %s: state %q, want %q", version, tile.Title, res.View.State, tile.Action.Push.State)
				}
			}
		}
	}
}

func TestPR1PriorityOnlyMarksDisplayedProposals(t *testing.T) {
	a := v4App(t)
	st := a.c.St.S
	st.Proposals = []*store.Proposal{{ID: "K-later", Status: "later", Kind: "portrait_fact", Risk: "high"}}
	for i := 0; i < 101; i++ {
		st.Proposals = append(st.Proposals, &store.Proposal{ID: fmt.Sprintf("K-normal-%03d", i), Status: "pending", Risk: "low"})
	}
	for i := 0; i < 100; i++ {
		st.Proposals = append(st.Proposals, &store.Proposal{ID: fmt.Sprintf("K-risk-%03d", i), Status: "pending", Risk: "high"})
	}
	st.Proposals = append(st.Proposals, &store.Proposal{ID: "K-kind", Status: "pending", Kind: "portrait_fact", Risk: "low"})
	home, _ := render(t, a, page{Tab: tabStart}, "en")
	if st.Proposal("K-risk-000").Shown != "" {
		t.Fatal("home started expiry")
	}
	// Home opens the priority group through a pushed row (a legal one-level push).
	priorityState := pr1Destination(t, home, "open:review")
	first, raw := render(t, a, priorityState, "en")
	if first.Title != "Review first" || strings.Contains(raw, "review:batch_high_leverage") || strings.Contains(raw, "K-normal") || strings.Contains(raw, "K-later") || strings.Contains(raw, "K-kind") {
		t.Fatal("unexpected first page or global batch action")
	}
	for _, p := range st.Proposals {
		if (p.Shown != "") != strings.HasPrefix(p.ID, "K-risk-") {
			t.Fatalf("first page %s shown=%q", p.ID, p.Shown)
		}
	}
	// PR 2 paging is an in-place action carrying the group forward.
	_, nextState := act(t, a, priorityState, "review:next", nil, "en")
	if nextState.Show != reviewPriority || nextState.Sub != "100" {
		t.Fatalf("paging lost priority: %+v", nextState)
	}
	next, _ := render(t, a, nextState, "en")
	detail := pr1Destination(t, next, "open:K-kind")
	if detail.Show != "priority" || detail.Sub != "100" || st.Proposal("K-kind").Shown == "" {
		t.Fatalf("paging lost priority: %+v", detail)
	}
	back, _ := act(t, a, detail, "back", nil, "en")
	if back.View == nil || back.View.Title != "Review first" {
		t.Fatal("back lost priority filter")
	}
	for _, p := range st.Proposals {
		if (p.Status == "later" || strings.HasPrefix(p.ID, "K-normal")) && p.Shown != "" {
			t.Fatalf("unrelated %s marked shown", p.ID)
		}
	}
	_, switched := act(t, a, nextState, "tab", map[string]string{"tab": tabStart}, "en")
	if switched.Show != "" || switched.Sub != "" {
		t.Fatalf("tab retained priority state: %+v", switched)
	}
	// The priority page's "view all" row now switches groups in place.
	_, allState := act(t, a, nextState, reviewGroupAction+":"+reviewGroupAll, nil, "en")
	allView, raw := render(t, a, allState, "en")
	if allState.Tab != tabReview || allState.Show != reviewGroupAll || allState.Sub != "" || !strings.Contains(raw, "K-normal-000") {
		t.Fatalf("cannot return to all: %+v", allState)
	}
	if allView.Title != "Review" {
		t.Fatalf("all group title = %q", allView.Title)
	}
}

func TestPR1BilingualGuidanceAndLedgerLimit(t *testing.T) {
	a, _, _ := v05UIApp(t)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		for i := 0; i < 21; i++ {
			r := *ls.Rules["lr-prop-1"]
			r.ID = fmt.Sprintf("lr-extra-%d", i)
			r.Text = fmt.Sprintf("Test preference %d", i)
			ls.Rules[r.ID] = &r
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, loc := range []string{"zh-Hans", "en"} {
		tr := trOf(loc)
		res, _ := act(t, a, page{Tab: tabStart}, "ob:skip", nil, loc)
		if !strings.Contains(res.Toast, tr.s("管理记忆 → 初始偏好", "Manage memory → Initial preferences")) {
			t.Errorf("skip: %q", res.Toast)
		}
		_, topics := render(t, a, page{Tab: tabFacets}, loc)
		if !strings.Contains(topics, tr.s("点击分类卡片", "Select a topic card")) {
			t.Errorf("missing topic instructions in %s", loc)
		}
		v, _ := render(t, a, page{Tab: tabStart, Open: "ledger"}, loc)
		section := v.Sections[len(v.Sections)-1]
		if len(section.Items) != 20 || !strings.Contains(section.Title, tr.s("已展示 20 条", "showing 20")) {
			t.Fatalf("ledger: %q, %d rows", section.Title, len(section.Items))
		}
	}
}

// Legacy navigation replaces the current view. The original contribution and the
// last returned state must be used for the next tap, even after opening Health.
type pr1Client struct {
	host   *exttest.Host
	params wire.UIParams
	view   *wire.View
}

func pr1Home(t *testing.T, a *app, version int) *pr1Client {
	t.Helper()
	c := &pr1Client{host: pr1Host(t, a), params: wire.UIParams{
		Contribution: "enkeep-memory", Placement: wire.PlacementNavPage, Size: wire.SizeFull, Locale: "zh-Hans", UIVersion: version,
	}}
	if err := c.host.Call("ui.render", c.params, &c.view); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *pr1Client) tap(t *testing.T, title string, values map[string]string) string {
	t.Helper()
	p := c.params
	p.State, p.Values = c.view.State, values
	if tab := c.view.Tabs; title == "tab" && tab != nil && p.UIVersion >= 2 {
		p.Action = tab.Action.ID
	} else {
		for _, sec := range c.view.Sections {
			for _, item := range sec.Items {
				if item.Title == title && item.Action != nil && (item.Type == wire.ComponentRow || item.Type == wire.ComponentButton) {
					p.Action = item.Action.ID
				}
			}
		}
	}
	if p.Action == "" {
		t.Fatalf("v%d missing %q on %s", p.UIVersion, title, p.State)
	}
	var result wire.ActionResult
	if err := c.host.Call("ui.action", p, &result); err != nil {
		t.Fatalf("v%d %q: %v", p.UIVersion, title, err)
	}
	if result.View != nil {
		c.view = result.View
	}
	return result.Toast
}

func (c *pr1Client) want(t *testing.T, want page) {
	t.Helper()
	var got page
	if err := json.Unmarshal([]byte(c.view.State), &got); err != nil {
		t.Fatalf("v%d %s: %v", c.params.UIVersion, c.view.Title, err)
	}
	if got != want || c.view.Title == "不见了" {
		t.Fatalf("v%d got %+v, want %+v", c.params.UIVersion, got, want)
	}
}

func TestPR1ModernTopicsUseNativeBack(t *testing.T) {
	for _, version := range []int{3, 6} {
		c := pr1Home(t, v4App(t), version)
		c.tap(t, "tab", map[string]string{"tab": tabFacets})
		grid := findGrid(c.view, 3)
		if grid == nil || len(grid.Tiles) != len(facetsShown) {
			t.Fatalf("v%d missing topics grid", version)
		}
		for i, tile := range grid.Tiles {
			if tile.Action == nil || tile.Action.Push == nil {
				t.Fatalf("v%d missing push on %s", version, tile.Title)
			}
			p := c.params
			p.State = tile.Action.Push.State
			var list wire.View
			if err := c.host.Call("ui.render", p, &list); err != nil {
				t.Fatal(err)
			}
			if list.Filter == nil || list.Filter.Value != string(facetsShown[i]) {
				t.Fatalf("v%d did not open topic %s", version, tile.Title)
			}
			for _, action := range wire.Actions(&list) {
				if action.ID == "back" {
					t.Errorf("v%d topic %s overrides native back", version, tile.Title)
				}
			}
		}
	}
}

func TestPR1LegacyTopicsRoundTrip(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			c := pr1Home(t, v4App(t), version)
			if version == 1 {
				for _, tab := range []wire.Tab{{Title: "人物", Value: tabPeople}, {Title: "待确认", Value: tabReview}} {
					c.tap(t, tab.Title, nil)
					c.want(t, page{Tab: tab.Value})
					c.tap(t, "返回首页", nil)
					c.want(t, page{Tab: tabStart})
				}
				c.tap(t, "分类", nil)
			} else {
				c.tap(t, "tab", map[string]string{"tab": tabFacets})
			}
			c.want(t, page{Tab: tabFacets})
			c.tap(t, "合作方式", nil)
			c.want(t, page{Tab: tabFacets, Facet: string(entry.Interaction)})
			c.tap(t, "返回分类概览", nil)
			c.want(t, page{Tab: tabFacets})
			if version == 1 {
				c.tap(t, "返回首页", nil)
				c.want(t, page{Tab: tabStart})
			} else {
				c.tap(t, "工具使用", nil)
				c.want(t, page{Tab: tabFacets, Facet: string(entry.Tools)})
				c.tap(t, "tab", map[string]string{"tab": tabStart})
				c.want(t, page{Tab: tabStart})
				c.tap(t, "tab", map[string]string{"tab": tabFacets})
				c.want(t, page{Tab: tabFacets})
				if findChart(c.view) == nil {
					t.Fatal("topic overview not restored")
				}
			}
		})
	}
}

func TestPR1LegacyManageRoundTrip(t *testing.T) {
	for _, version := range []int{1, 2} {
		c := pr1Home(t, v4App(t), version)
		for _, tc := range []struct{ title, tab string }{
			{"抽查记忆是否准确", tabCheck}, {"自动整理与使用范围", tabSwitches}, {"整理记录", tabReports}, {"旧版记忆", tabOlder},
		} {
			c.tap(t, "管理记忆", nil)
			c.tap(t, tc.title, nil)
			c.want(t, page{Tab: tc.tab})
			c.tap(t, "返回首页", nil)
			c.want(t, page{Tab: tabStart})
		}
		c.tap(t, "管理记忆", nil)
		c.tap(t, "托管规则集", nil)
		c.want(t, page{Tab: tabStart, Open: tabRulebooks})
		c.tap(t, "返回", nil)
		c.want(t, page{Tab: tabStart})

		// Previously saved rulebook links also use tab=rulebooks without open.
		p := c.params
		p.State = ext.EncodeState(page{Tab: tabRulebooks})
		var saved wire.View
		if err := c.host.Call("ui.render", p, &saved); err != nil {
			t.Fatal(err)
		}
		c.view = &saved
		c.tap(t, "返回首页", nil)
		c.want(t, page{Tab: tabStart})
	}
}

func pr1HasResult(v *wire.View, result string) bool {
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentText && item.Text == result {
				return true
			}
		}
	}
	return false
}

func TestPR1LegacyHealthRoundTrip(t *testing.T) {
	for _, version := range []int{1, 2} {
		a := v4App(t)
		a.c.Model = &stub.Model{}
		a.SetPauseBackground(true)
		c := pr1Home(t, a, version)
		c.tap(t, "管理记忆", nil)
		c.tap(t, "记忆体检", nil)
		for _, title := range []string{"现在跑一次日级（昨天）", "现在跑一次周级（上周）"} {
			if toast := c.tap(t, title, nil); !strings.Contains(toast, "pause_background") {
				t.Fatalf("v%d missing health action response for %s: %q", version, title, toast)
			}
		}
		a.SetPauseBackground(false)
		toast := c.tap(t, "试跑这一天", map[string]string{"day": "2026-11-03"})
		waitUntilIdle(t, a, 20*time.Second)
		if !strings.Contains(toast, "开始试跑 2026-11-03") || !strings.Contains(a.lastTrial, "试跑 2026-11-03") {
			t.Fatalf("v%d trial: %q, %q, %q", version, toast, a.lastTrial, a.lastErr)
		}
		c.want(t, page{Tab: tabStart, Open: "health"})
		c.tap(t, "刷新结果", nil)
		c.want(t, page{Tab: tabStart, Open: "health"})
		if !pr1HasResult(c.view, a.lastTrial) {
			t.Fatalf("v%d missing trial summary after refresh", version)
		}
		a.mu.Lock()
		a.lastTrial, a.lastErr = "", "试跑 2026-11-04：示例错误"
		a.mu.Unlock()
		c.tap(t, "刷新结果", nil)
		if !pr1HasResult(c.view, "试跑 2026-11-04：示例错误") {
			t.Fatalf("v%d missing trial error after refresh", version)
		}
		c.tap(t, "返回", nil)
		c.want(t, page{Tab: tabStart, Open: "manage"})
		c.tap(t, "返回", nil)
		c.want(t, page{Tab: tabStart})
	}
}

func TestPR1OverviewCardByUIVersion(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	var opens string
	for _, ui := range m.Contributes.UI {
		if ui.ID == "enkeep-memory-today" && ui.Placement == wire.PlacementOverviewCard {
			opens = ui.Opens
		}
	}
	if opens != "enkeep-memory" {
		t.Fatalf("manifest opens=%q", opens)
	}
	h := pr1Host(t, v4App(t))
	for _, version := range []int{1, 2, 3, 6} {
		p := wire.UIParams{Contribution: "enkeep-memory-today", Placement: wire.PlacementOverviewCard, Size: wire.SizeCompact, Locale: "zh-Hans", UIVersion: version}
		var card wire.View
		if err := h.Call("ui.render", p, &card); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, sec := range card.Sections {
			n += len(sec.Items)
		}
		if len(card.Sections) > 2 || n > 12 || n < 2 {
			t.Fatalf("v%d card has %d sections, %d components", version, len(card.Sections), n)
		}
		if version < 3 {
			if actions := wire.Actions(&card); len(actions) != 0 {
				t.Errorf("v%d unexpected inline actions: %+v", version, actions)
			}
		} else if action := pr1Item(t, &card, "open:home").Action; action.Push == nil || action.Push.UI != opens {
			t.Errorf("v%d missing Home push", version)
		}
	}
}
