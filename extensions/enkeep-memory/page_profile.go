package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// profileSnapshot returns the profile summary for the page without taking the store's lock.
func (a *app) profileSnapshot(st *store.State) *profile.Summary {
	if snap := a.c.Live.Snapshot(); snap != nil && snap.Profile != nil {
		return snap.Profile
	}
	lang := a.cfg().Language
	if lang == "" {
		lang = a.c.Lang
	}
	return profile.BuildWith(st, a.c.ProfileInput, time.Now(), lang)
}

// profileCard keeps the collaboration summary reachable from Topics.
func profileCard(t tr) wire.Section {
	title := t.s("协作偏好", "Collaboration preferences")
	return wire.Section{Items: []wire.Component{
		row(title, t.s("查看或刷新协作偏好汇总", "View or refresh the summary"), nil,
			ext.Open("open:profile", "", page{Tab: tabFacets, Open: "profile"}, title)),
	}}
}

// Points shown under a facet's description, and the characters of a point's one-line title.
const (
	profilePointsShown = 4
	profilePointTitle  = 26
)

// profilePage renders the mobile-friendly collaboration preferences & six-facet overview subpage (Open: "profile").
func (a *app) profilePage(t tr, st *store.State, sum *profile.Summary) *wire.View {
	if sum == nil {
		sum = profile.BuildWith(st, a.c.ProfileInput, time.Now(), a.c.Lang)
	}
	v := &wire.View{Title: t.s("协作偏好与六面概览", "Collaboration preferences & six-facet overview")}

	// Header meta & refresh button (shows real sum.Day).
	updated := t.s("尚未生成", "not generated yet")
	if len(sum.GeneratedAt) >= 16 {
		updated = strings.Replace(sum.GeneratedAt[:16], "T", " ", 1) + " UTC"
	}
	modeLabel := t.s("条目直出", "entry summary")
	if sum.Mode == profile.ModeModel {
		modeLabel = t.s("每日整理归纳", "daily synthesis")
	}
	dayPart := ""
	if strings.TrimSpace(sum.Day) != "" {
		dayPart = t.f("数据日期 %s · ", "data day %s · ", sum.Day)
	}
	headItems := []wire.Component{
		secondary(dayPart + t.f("覆盖 %d/6 个方面 · 来源 %d 条稳定条目 · %s · 更新于 %s",
			"%d/6 facets covered · %d settled entries · %s · updated %s",
			sum.CoveredCount, sum.SourceCount, modeLabel, updated)),
		button(t.s("立即刷新汇总", "Refresh summary"), "profile:refresh", ""),
	}
	v.Sections = append(v.Sections, wire.Section{Items: headItems})

	// Blank new user empty state.
	if sum.CoveredCount == 0 && len(sum.Sensitive) == 0 {
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("协作偏好与六面概览", "Collaboration preferences & six-facet overview"),
			Items: []wire.Component{
				empty(t.s("还没有足够的稳定条目来生成六面概览", "Not enough settled entries for a six-facet overview yet")),
				secondary(t.s("空白新用户无需导入外部画像：随着日常对话、Agent 协作或在「管理记忆」的「初始偏好」中回答三个问题，六个方面的协作偏好会自动长出来。",
					"No external profile seed is needed: as you chat, work with agents, or answer the questions in Manage memory → Initial preferences, all six facets fill in by themselves.")),
			},
		})
		return v
	}

	// Overview + Recent section.
	var ovItems []wire.Component
	if sum.Overview != "" {
		ovItems = append(ovItems, text(sum.Overview))
	}
	if len(sum.Recent) > 0 {
		ovItems = append(ovItems, secondary(t.s("近况：", "Recently: ")+strings.Join(sum.Recent, t.s("；", "; "))))
	}
	if len(ovItems) > 0 {
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("协作偏好总览", "Collaboration overview"),
			Footer: t.s("汇总六面非敏感稳定条目并同步给助手按需召回；「我是谁」与防误读边界请见「我的画像」。",
				"Summarizes non-sensitive settled entries across six facets for memory.entries recall; see \"My portrait\" for who you are and anti-misread guardrails."),
			Items: ovItems,
		})
	}

	// Six facets in order, each in its own mobile-readable vertical section.
	for _, sec := range sum.Sections {
		groupTag := t.s("用平台更丝滑", "Smoother platform use")
		if sec.Group == "understanding" {
			groupTag = t.s("理解更准", "Deeper understanding")
		}
		secTitle := fmt.Sprintf("%s · %s", t.facetLabel(sec.Facet), groupTag)
		var items []wire.Component
		if len(sec.Points) == 0 {
			items = append(items, secondary(t.s("这一面还没有稳定条目，空着不用泛泛默认画像填。",
				"No settled entries in this facet yet; left empty instead of using generic defaults.")))
		} else {
			if sec.Summary != "" {
				items = append(items, text(sec.Summary))
			}
			// The description above carries the facet; the points under it are its sources, one short line each (a
			// row's title is one line on a phone): a cross-event pattern opens the periodic overview, an entry its page.
			for i, pt := range sec.Points {
				if i >= profilePointsShown {
					break
				}
				sub := ""
				if pt.Last != "" {
					sub = t.s("最近 ", "last ") + pt.Last
				}
				act := ext.Open("open:"+pt.ID, "", page{Tab: tabFacets, Facet: string(sec.Facet), Open: "e:" + pt.ID}, short(pt.Text, 20))
				if pt.Pattern {
					sub = strings.TrimSuffix(t.s("跨事模式 · ", "Cross-event pattern · ")+sub, " · ")
					act = ext.Open("open:ov:"+pt.ID, "", page{Tab: tabStart, Open: "overview"}, t.s("定期总览", "Periodic overview"))
				}
				items = append(items, row(short(pt.Text, profilePointTitle), sub, nil, act))
			}
		}
		items = append(items, row(
			t.f("查看「%s」全部条目（%d）", "See all \"%s\" entries (%d)", t.facetLabel(sec.Facet), sec.SourceCount),
			"",
			nil,
			ext.Open("open:facet:"+string(sec.Facet), "", page{Tab: tabFacets, Facet: string(sec.Facet)}, t.facetLabel(sec.Facet)),
		))
		v.Sections = append(v.Sections, wire.Section{Title: secTitle, Items: items})
	}

	// Sensitive sections, isolated by category with explicit scene notice.
	if len(sum.Sensitive) > 0 {
		var sensItems []wire.Component
		for _, sens := range sum.Sensitive {
			label := t.categoryLabels([]string{sens.Category})
			sub := sens.Summary
			if sens.OriginSpace != "" {
				sub = fmt.Sprintf("[%s] %s", sens.OriginSpace, sub)
			}
			sensItems = append(sensItems, row(
				label,
				sub,
				&wire.Badge{Text: t.f("%d 条", "%d", sens.SourceCount), Tone: wire.ToneCaution},
				nil,
			))
		}
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("受控敏感侧写（按场景分级）", "Sensitive profile sections (scene-gated)"),
			Footer: t.s("以上分类与通用侧写严格隔离，保留完整分类与来源空间标签；在锁屏、外发、派活与第三方场景中不出。",
				"Kept strictly separate from the general summary with full category and origin_space tags; withheld on lockscreen, outbound, dispatch, and third-party scenes."),
			Items: sensItems,
		})
	}

	return v
}
