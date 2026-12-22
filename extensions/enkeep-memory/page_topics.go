package main

// page_topics.go is the redesigned Topics tab overview: a stacked bar chart of the six
// facets' established/learning counts with a count-or-share switch, followed by clickable
// facet cards carrying exact numbers. The chart is never the only navigation: every facet
// also has a card that opens its list.

import (
	"fmt"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// chartModeCount and chartModeShare are the two chart readings stored in page.Class.
const (
	chartModeCount = "count"
	chartModeShare = "share"
)

// facetShortName is the compact axis/card label without the facet number.
func (t tr) facetShortName(f entry.Facet) string {
	switch f {
	case entry.Interaction:
		return t.s("合作方式", "Working")
	case entry.Tools:
		return t.s("工具使用", "Tools")
	case entry.Judgement:
		return t.s("判断习惯", "Judgement")
	case entry.Workflow:
		return t.s("处理方式", "Workflow")
	case entry.World:
		return t.s("项目事实", "World")
	case entry.Persona:
		return t.s("个人特征", "About")
	}
	return string(f)
}

// chartMode reports the chart reading from page state, defaulting to counts.
func chartMode(class string) string {
	if class == chartModeShare {
		return chartModeShare
	}
	return chartModeCount
}

// facetDistributionSection builds the mode switch plus the stacked bar chart.
func facetDistributionSection(t tr, counts map[entry.Facet]facetCount, mode string) wire.Section {
	choices := []wire.Choice{
		{Value: chartModeCount, Title: t.s("条数", "Count")},
		{Value: chartModeShare, Title: t.s("占比", "Share")},
	}
	established := wire.ChartSeries{Name: t.s("已确定", "Established"), Points: []wire.ChartPoint{}}
	learning := wire.ChartSeries{Name: t.s("仍在观察", "Learning"), Points: []wire.ChartPoint{}}
	for _, f := range facetsShown {
		c := counts[f]
		label := t.facetShortName(f)
		if mode == chartModeShare {
			total := c.Settled + c.Watching
			est, learn := 0.0, 0.0
			if total > 0 {
				est = float64(c.Settled) / float64(total) * 100
				learn = 100 - est
			}
			established.Points = append(established.Points, wire.ChartPoint{
				Label: label, Value: est, Display: fmt.Sprintf("%.0f%%", est),
			})
			learning.Points = append(learning.Points, wire.ChartPoint{
				Label: label, Value: learn, Display: fmt.Sprintf("%.0f%%", learn),
			})
		} else {
			established.Points = append(established.Points, wire.ChartPoint{Label: label, Value: float64(c.Settled)})
			learning.Points = append(learning.Points, wire.ChartPoint{Label: label, Value: float64(c.Watching)})
		}
	}
	chart := wire.Component{
		Type: wire.ComponentChart, Kind: wire.ChartKindBar, Stacked: true,
		Title:  t.s("六类记忆分布", "Memory across six topics"),
		Series: []wire.ChartSeries{established, learning},
	}
	if mode == chartModeShare {
		chart.Unit = "%"
		chart.Detail = t.s("每一类内部：已确定与仍在观察的占比", "Within each topic: established vs learning share")
	} else {
		chart.Unit = t.s("条", "entries")
		chart.Detail = t.s("已确定的记忆可以直接使用；仍在观察的记录需要重复出现或反例检查",
			"Established memories are usable; learning ones need repetition or counter-evidence")
	}
	seg := wire.Component{Type: wire.ComponentSegmented, Name: "chart_mode", Value: mode,
		Choices: choices, Action: &wire.Action{ID: "facet:chart"}}
	return wire.Section{Title: t.s("分布", "Distribution"), Items: []wire.Component{seg, chart}}
}

// topicsOverview links to individual topics and the collaboration summary.
func (a *app) topicsOverview(t tr, st *store.State, s page) []wire.Section {
	counts := facetCounts(st)
	mode := chartMode(s.Class)
	return []wire.Section{facetDistributionSection(t, counts, mode), facetCardsSection(t, counts), profileCard(t)}
}

// facetCardsSection is the exact-number navigation grid under the chart.
func facetCardsSection(t tr, counts map[entry.Facet]facetCount) wire.Section {
	tiles := make([]wire.Tile, 0, len(facetsShown))
	for _, f := range facetsShown {
		c := counts[f]
		total := c.Settled + c.Watching
		sub := t.f("已确定 %d · 观察中 %d", "Established %d · Learning %d", c.Settled, c.Watching)
		if total == 0 {
			sub = t.s("还没有记录", "No entries yet")
		}
		tiles = append(tiles, wire.Tile{
			Title:    t.facetShortName(f),
			Subtitle: sub,
			Value:    fmt.Sprint(total),
			Action: ext.Open("open:facet:"+string(f), "",
				page{Tab: tabFacets, Facet: string(f)}, t.facetLabel(f)),
		})
	}
	return wire.Section{Title: t.s("按分类查看", "Browse by topic"),
		Footer: t.s("点击分类卡片查看具体记忆。",
			"Select a topic card to see its entries."),
		Items: []wire.Component{{Type: wire.ComponentGrid, MaxColumns: 3, Tiles: tiles}}}
}
