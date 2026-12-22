package main

// page_manage.go is the low-frequency home: preferences, accuracy checks, sources,
// rulebooks, insights, run records and diagnostics. The four top-level tabs keep the
// high-frequency tasks; this page collects everything the old home page stacked at once.

import (
	"context"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// manageTile is one entry in the manage grid.
type manageTile struct {
	title, sub string
	action     *wire.Action
	badge      *wire.Badge
}

// managePage draws the management hub. The grid only carries navigation entries; the
// source and delivery diagnostics keep their existing full sections below, so no detail
// was removed from the old start page.
func (a *app) managePage(ctx context.Context, t tr, st *store.State) *wire.View {
	v := &wire.View{Title: t.s("管理记忆", "Manage memory")}
	tiles := a.manageTiles(ctx, t, st)
	grid := wire.Component{Type: wire.ComponentGrid, MaxColumns: 3, Tiles: make([]wire.Tile, 0, len(tiles))}
	for _, x := range tiles {
		grid.Tiles = append(grid.Tiles, wire.Tile{Title: x.title, Subtitle: x.sub, Badge: x.badge, Action: x.action})
	}
	v.Sections = append(v.Sections, wire.Section{Title: t.s("设置与检查", "Settings and checks"), Items: []wire.Component{grid}})

	// Run history and the legacy pages stay as ordinary rows: they are lists, not cards.
	more := []wire.Component{
		row(t.s("整理记录", "Run history"), t.s("每次日跑和周跑的报告", "Daily and weekly run reports"), nil,
			ext.Open("open:tab:reports", "", page{Tab: tabReports}, t.s("整理记录", "Run history"))),
		row(t.s("旧版记忆", "Older pages"), t.s("旧版整理结果，仅供查看", "Earlier curation results, for reference"), nil,
			ext.Open("open:tab:older", "", page{Tab: tabOlder}, t.s("旧版记忆", "Older pages"))),
	}
	v.Sections = append(v.Sections, wire.Section{Title: t.s("记录与历史", "Records and history"), Items: more})

	// Sources and delivery diagnostics were on the old home; they remain available here
	// with their full wording and badges.
	v.Sections = append(v.Sections, a.sourcesSection(ctx, t, st)...)
	v.Sections = append(v.Sections, a.exitsSection(ctx, t, st))
	return v
}

// manageTiles builds the grid entries. The rulebook catalog is read with its bounded
// timeout only here, never on the home page.
func (a *app) manageTiles(ctx context.Context, t tr, st *store.State) []manageTile {
	open := func(id, title string, p page) *wire.Action {
		return ext.Open(id, "", p, title)
	}
	tiles := []manageTile{
		{
			title:  t.s("初始偏好", "Initial preferences"),
			sub:    t.s("用途和三个问题的答案", "Use and the three questions"),
			action: open("open:onboarding", t.s("初始偏好", "Initial preferences"), page{Tab: tabStart, Open: "onboarding"}),
		},
		{
			title:  t.s("自动整理与使用范围", "Auto-curation and scope"),
			sub:    t.s("整理开关、来源和私人信息范围", "Curation switches, sources and private-data scope"),
			action: open("open:tab:switches", t.s("自动整理与使用范围", "Memory settings"), page{Tab: tabSwitches}),
		},
		{
			title:  t.s("抽查记忆是否准确", "Check accuracy"),
			sub:    t.s("对照原话抽查记忆", "Compare memories against the original words"),
			action: open("open:tab:check", t.s("抽查记忆是否准确", "Check accuracy"), page{Tab: tabCheck}),
		},
		{
			title:  t.s("近期回顾", "Recent insights"),
			sub:    t.s("每周归纳的变化和规律", "Weekly changes and patterns"),
			action: open("open:overview", t.s("近期回顾", "Recent insights"), page{Tab: tabStart, Open: "overview"}),
		},
		{
			title:  t.s("助手规则", "Assistant rules"),
			sub:    t.s("必须遵守和日常要求", "Required and everyday rules"),
			action: open("open:ledger", t.s("助手规则", "Assistant rules"), page{Tab: tabStart, Open: "ledger"}),
		},
		{
			title:  t.s("托管规则集", "Managed rulebooks"),
			sub:    t.s("单独维护的规则集", "Separately maintained rule sets"),
			action: open("open:rulebooks", t.s("托管规则集", "Managed rulebooks"), page{Tab: tabStart, Open: tabRulebooks}),
		},
	}
	// The health contribution is a separate extension page declared in the manifest.
	tiles = append(tiles, manageTile{
		title:  t.s("记忆体检", "Memory health"),
		sub:    t.s("整理状态、运行问题和诊断", "Run status, problems and diagnostics"),
		action: ext.Open("open:health", "enkeep-memory-health", page{}, t.s("记忆体检", "Memory health")),
	})
	return tiles
}
