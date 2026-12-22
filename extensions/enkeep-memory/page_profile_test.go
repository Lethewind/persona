package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
)

func TestProfilePageBlankUser(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()

	// The home page keeps the About-me entry; the collaboration preferences page remains
	// reachable through the profile route even though the old hero row moved off home.
	_, rawStart := render(t, a, page{Tab: tabStart}, "zh-Hans")
	if !strings.Contains(rawStart, "我的画像") || !strings.Contains(rawStart, "助手规则") {
		t.Fatalf("start page missing the two primary entries: %s", rawStart)
	}
	_, rawProfile := render(t, a, page{Tab: tabStart, Open: "profile"}, "zh-Hans")
	if !strings.Contains(rawProfile, "协作偏好与六面概览") {
		t.Fatalf("profile page lost its title: %s", rawProfile)
	}

	// Subpage renders cleanly in both zh-Hans and en.
	_, rawZh := render(t, a, page{Tab: tabStart, Open: "profile"}, "zh-Hans")
	if !strings.Contains(rawZh, "无需导入外部画像") {
		t.Errorf("blank profile page missing new-user guidance: %s", rawZh)
	}
	_, rawEn := render(t, a, page{Tab: tabStart, Open: "profile"}, "en")
	if !strings.Contains(rawEn, "No external profile seed is needed") {
		t.Errorf("blank en profile page missing guidance: %s", rawEn)
	}
}

func TestProfilePageSixFacetsSensitiveAndRefresh(t *testing.T) {
	a := v4App(t)
	seed(a)
	// Add stable entries for all 6 facets plus one sensitive entry.
	a.c.St.Lock()
	a.c.Observe(&entry.Entry{
		Facet: entry.Judgement, Grain: entry.Class, Text: "变更先灰度再全量", Status: entry.Stable,
		Count: 3, Last: "2026-11-23", Tagged: true,
		Impact:   entry.Impact{Moment: "ask_user", Action: "suggest canary"},
		Evidence: ev(entry.SrcAssistant, "2026-11-23", "先灰度"),
	}, "test")
	a.c.Observe(&entry.Entry{
		Facet: entry.Workflow, Grain: entry.Class, Text: "播种前先翻土并浇透水", Status: entry.Stable,
		Count: 3, Last: "2026-11-23", Tagged: true,
		Impact:   entry.Impact{Moment: "task_start", Action: "prepare soil"},
		Evidence: ev(entry.SrcAssistant, "2026-11-23", "先翻土"),
	}, "test")
	a.c.Observe(&entry.Entry{
		Facet: entry.Persona, Grain: entry.Action, Text: "每晚给鱼缸换一次滤棉", Status: entry.Stable,
		Count: 3, Last: "2026-11-23", Tagged: true, OriginSpace: "health",
		Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
		Impact:     entry.Impact{Moment: "every_turn", Action: "change the filter"},
		Evidence:   ev(entry.SrcAssistant, "2026-11-23", "换滤棉"),
	}, "test")
	a.c.Publish()
	a.c.St.Unlock()

	_, raw := render(t, a, page{Tab: tabStart, Open: "profile"}, "zh-Hans")
	for _, want := range []string{
		"协作偏好与六面概览",
		"覆盖 6/6 个方面",
		"协作偏好总览",
		"用平台更丝滑",
		"理解更准",
		"受控敏感侧写（按场景分级）",
		"锁屏、外发、派活与第三方场景中不出",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("profile subpage missing %q", want)
		}
	}

	// Trigger profile:refresh action and verify profile-summary.json is saved.
	res, _ := act(t, a, page{Tab: tabStart, Open: "profile"}, "profile:refresh", nil, "zh-Hans")
	if res == nil || !strings.Contains(res.Toast, "已按当前稳定条目刷新六面概览") {
		t.Fatalf("unexpected refresh result: %+v", res)
	}
	loaded, err := profile.Load(a.c.St.Dir)
	if err != nil || loaded == nil || loaded.CoveredCount != 6 {
		t.Fatalf("profile-summary.json not persisted cleanly: %+v err=%v", loaded, err)
	}
}
