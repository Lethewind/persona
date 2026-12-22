package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func guideRender(t *testing.T, a *app, p wire.UIParams) wire.View {
	t.Helper()
	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: p})
	if err != nil {
		t.Fatalf("ui.render: %v", err)
	}
	raw, err := json.Marshal(v)
	requireStoreOK(t, err)
	var out wire.View
	requireStoreOK(t, json.Unmarshal(raw, &out))
	requireStoreOK(t, checkDSLVersion(out, p.UIVersion))
	return out
}

func guideActResult(t *testing.T, a *app, p wire.UIParams, prev wire.View, action string, values map[string]string) wire.ActionResult {
	t.Helper()
	p.Action, p.State, p.Values = action, prev.State, values
	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: p})
	if err != nil {
		t.Fatalf("ui.action(%s): %v", action, err)
	}
	if res == nil {
		t.Fatalf("ui.action(%s) returned nil", action)
	}
	raw, err := json.Marshal(res)
	requireStoreOK(t, err)
	var out wire.ActionResult
	requireStoreOK(t, json.Unmarshal(raw, &out))
	if out.View != nil {
		requireStoreOK(t, checkDSLVersion(*out.View, p.UIVersion))
	}
	return out
}

func guideAct(t *testing.T, a *app, p wire.UIParams, prev wire.View, action string, values map[string]string) wire.View {
	t.Helper()
	res := guideActResult(t, a, p, prev, action, values)
	if res.Push != nil {
		p.Action, p.State, p.Values = "", res.Push.State, nil
		return guideRender(t, a, p)
	}
	if res.View == nil {
		t.Fatalf("ui.action(%s) returned neither Push nor View: %+v", action, res)
	}
	return *res.View
}

func guidePopBack(t *testing.T, a *app, p wire.UIParams, top, underneath wire.View) wire.View {
	t.Helper()
	res := guideActResult(t, a, p, top, "back", nil)
	if !res.Pop || res.View != nil || res.Push != nil {
		t.Fatalf("expected Back to pop host stack, got %+v", res)
	}
	p.Action, p.State, p.Values = "", underneath.State, nil
	return guideRender(t, a, p)
}

func richGuideFixture(appID uint32) guide.Guide {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	return guide.Guide{
		AppID:     appID,
		GameName:  "Slay the Spire",
		Revision:  1,
		UpdatedAt: now,
		Content: guide.Content{
			Subtitle: "铁甲战士与静默猎手分阶段活攻略",
			Tags:     []string{"Roguelike", "Deckbuilder"},
			Stages: []guide.Stage{
				{ID: "act1", Title: "第一章 · 塔底探索"},
				{ID: "act2", Title: "第二章 · 城市进阶"},
				{ID: "act3", Title: "第三章 · 终局心脏"},
			},
			Chapters: []guide.Chapter{
				{
					ID:         "chap-act1-start",
					Stage:      "act1",
					Kind:       "guide",
					Title:      "开局路线与精英准备",
					Body:       "优先挑选前 3 场普通战斗拿**高伤单卡**，在遇到第一个精英前至少保留 1 瓶爆发药水。\n\n- 优先升级核心输出牌\n- 路线尽量经过 1 个篝火再进精英",
					EntryIDs:   []string{"mech_vulnerable", "boss_gremlin_nob"},
					SourceRefs: []string{"src_patch_23"},
					UpdatedAt:  now,
				},
				{
					ID:        "chap-act1-boss",
					Stage:     "act1",
					Kind:      "boss",
					Title:     "第一章关底 Boss 应对",
					Body:      "根据地图顶端图标提前准备针对牌：面对史莱姆老大需优先压低分裂血线。",
					EntryIDs:  []string{"mech_vulnerable"},
					UpdatedAt: now,
				},
				{
					ID:        "chap-act2-intro",
					Stage:     "act2",
					Kind:      "guide",
					Title:     "第二章过渡与群体防御",
					Body:      "第二章小怪伤害显著抬升，必须补足 AOE 与稳定格挡循环。",
					UpdatedAt: now,
				},
				{
					ID:        "chap-act3-heart",
					Stage:     "act3",
					Kind:      "secret",
					Title:     "隐藏终局心脏破盾路线",
					Body:      "SecretHeartPhase: 绝密终局剧情与心脏三连击剧透内容。",
					UpdatedAt: now,
				},
			},
			Entries: []guide.Entry{
				{
					ID:              "mech_vulnerable",
					Kind:            guide.Mechanic,
					Title:           "易伤机制",
					Aliases:         []string{"易伤", "Vulnerable", "增伤50"},
					Summary:         "目标受到的攻击伤害提高 50%，是第一章破精英的核心倍率。",
					Body:            "### 触发与叠加\n\n- 基础倍率 **1.5x**（配合纸蛙遗物提升至 1.75x）。\n- 回合结束时层数减 1，多个来源直接叠加持续回合。",
					Stage:           "act1",
					RelatedIDs:      []string{"build_bash_strength", "boss_gremlin_nob", "boss_secret_heart"},
					SourceRefs:      []string{"src_patch_23"},
					VerifiedVersion: "v2.3.4",
					Revision:        1,
				},
				{
					ID:              "boss_gremlin_nob",
					Kind:            guide.Boss,
					Title:           "地精大块头",
					Aliases:         []string{"大块头", "Gremlin Nob"},
					Summary:         "每次打出技能牌都会触发激怒加力量，切忌盲目叠防。",
					Body:            "### 应对策略\n\n- 除关键易伤外尽量只打攻击牌，3 回合内结束战斗。\n- 第二回合必施加易伤，血线不足时可提前喝药水。",
					Stage:           "act1",
					RelatedIDs:      []string{"mech_vulnerable", "build_bash_strength"},
					SourceRefs:      []string{"src_patch_23"},
					VerifiedVersion: "v2.3.4",
					Revision:        1,
				},
				{
					ID:              "item_paper_phrog",
					Kind:            guide.Item,
					Title:           "纸蛙遗物",
					Aliases:         []string{"Paper Phrog", "青蛙"},
					Summary:         "将易伤增伤从 50% 提升至 75%，极高性价比的输出遗物。",
					Body:            "商店遇到时优先级极高，与痛击+或震荡波形成稳定爆发。",
					Stage:           "act1",
					RelatedIDs:      []string{"mech_vulnerable", "build_bash_strength"},
					SourceRefs:      []string{"src_patch_23"},
					VerifiedVersion: "v2.3.4",
					Revision:        1,
				},
				{
					ID:              "boss_secret_heart",
					Kind:            guide.Boss,
					Title:           "SecretCorruptHeart",
					Aliases:         []string{"SecretFinalBoss"},
					Summary:         "SecretHeartSummary 不应泄露到第一章视图。",
					Body:            "SecretHeartBody 终局心脏机制剧透。",
					Stage:           "act3",
					RelatedIDs:      []string{"mech_vulnerable"},
					SourceRefs:      []string{"src_secret_endgame"},
					VerifiedVersion: "v2.3.4",
					Revision:        1,
				},
			},
			Builds: []guide.Build{
				{
					ID:           "build_bash_strength",
					Name:         "力量易伤爆发流",
					Stage:        "act1",
					Idea:         "通过稳定易伤配合力量成长，在 2–3 回合内击穿第一章与第二章高威胁精英。",
					Requirements: []string{"痛击+ 或 震荡波", "至少 1 张稳定力量来源（燃烧 / 活动肌肉）"},
					Alternatives: []string{"无纸蛙时可用双发+重刃替代", "缺力量时可用剑柄打击补过牌"},
					Priority:     "优先升级痛击，其次补低费多段攻击牌（双持 / 连续拳）",
					Rotation:     "先手挂易伤 -> 叠力量 -> 多段攻击收割",
					Weaknesses:   []string{"防御偏薄，惧怕长线消耗战", "起手卡手时掉血偏快"},
					AvoidWhen:    "牌库超过 25 张且缺乏滤牌手段时不要硬转",
					EntryIDs:     []string{"mech_vulnerable", "item_paper_phrog", "boss_secret_heart"},
					Version:      "v2.3.4",
				},
				{
					ID:    "build_secret_endgame",
					Name:  "SecretHeartInfinite",
					Stage: "act3",
					Idea:  "SecretInfiniteIdea 绝密构筑。",
				},
			},
			Tables: []guide.ReferenceTable{
				{
					ID:      "act1_elites_compare",
					Stage:   "act1",
					Title:   "第一章精英与关键机制速查表",
					Columns: []string{"名称", "威胁类型", "核心对策", "推荐准备"},
					Rows: []guide.ReferenceRow{
						{ID: "row_nob", EntryRef: "boss_gremlin_nob", Cells: []string{"地精大块头", "技能惩罚", "少打技能全打攻击", "2 张高伤单卡"}},
						{ID: "row_vuln", EntryRef: "mech_vulnerable", Cells: []string{"易伤机制", "伤害放大", "首回合挂易伤+爆发", "优先升级痛击"}},
						{ID: "row_secret", EntryRef: "boss_secret_heart", Cells: []string{"SecretRowTitle", "绝密", "绝密", "绝密"}},
					},
				},
			},
			Sources: []guide.Source{
				{
					ID:          "src_patch_23",
					Stage:       "act1",
					URL:         "https://store.steampowered.com/news/app/646570/view/123456",
					Title:       "Steam 官方 2.3.4 平衡性更新日志",
					Note:        "核对易伤与地精大块头数值",
					PublishedAt: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
					Version:     "v2.3.4",
				},
				{
					ID:          "src_secret_endgame",
					Stage:       "act3",
					URL:         "https://store.steampowered.com/news/app/646570/view/999999",
					Title:       "SecretEndgameSourceTitle",
					PublishedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
					Version:     "v2.3.4",
				},
			},
		},
		ReaderState: guide.ReaderState{
			CurrentStage:  "act1",
			SpoilerPolicy: guide.CurrentStageOnly,
			LastChapterID: "chap-act1-start",
			LastReadAt:    now,
			FavoriteIDs:   []string{"mech_vulnerable"},
			Pinned:        true,
		},
		PersonalNotes: []guide.PersonalNote{
			{ID: "note_act1_1", ChapterID: "chap-act1-start", Body: "实测先升痛击打大块头最稳，别贪防御牌。"},
			{ID: "note_secret_locked", EntryID: "boss_secret_heart", Body: "SecretLockedPersonalNote 不该在第一章泄露。"},
		},
	}
}

func seedRichGuide(t *testing.T, application *app, appID uint32) (workspace.Scope, workspace.ObjectRef) {
	t.Helper()
	scope, err := workspace.AccountScope(fixtureID)
	requireStoreOK(t, err)
	target, err := guideRef(scope, appID)
	requireStoreOK(t, err)
	_, committed, err := application.guideStore().Create(scope, target, "seed-rich", richGuideFixture(appID))
	if err != nil || !committed {
		t.Fatalf("seed rich guide: committed=%v err=%v", committed, err)
	}
	return scope, target
}

func TestGuideLibraryMountAndFourTopTabsPreserved(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	host := startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)

	for _, version := range []int{12, 14, 15, 16} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			nav := dslNav(version, "zh-Hans")
			overview := viewAnswer(t, host, nav)
			requireStoreOK(t, checkDSLVersion(overview, version))
			if overview.Tabs == nil || len(overview.Tabs.Items) != 4 {
				t.Fatalf("expected 4 top-level tabs, got %+v", overview.Tabs)
			}
			lib := act(t, host, nav, overview, tabAction, map[string]string{tabField: tabLibrary})
			requireStoreOK(t, checkDSLVersion(lib, version))
			if lib.Tabs == nil || len(lib.Tabs.Items) != 4 || lib.Tabs.Value != tabLibrary {
				t.Fatalf("library tab broke top-level 4-tab bar: %+v", lib.Tabs)
			}
			if !hasActionButton(lib, guideHubAction) {
				t.Fatal("expected living guide entry button mounted under Library tab")
			}

			hub := pushedView(t, host, nav, actionResult(t, host, nav, lib, guideHubAction, nil))
			requireStoreOK(t, checkDSLVersion(hub, version))
			if findComponentByKey(hub, "guides-hub-header") == nil {
				t.Fatalf("expected living guide hub header, got %+v", hub.Sections)
			}
			back := popTo(t, host, nav, hub, lib)
			if back.State != lib.State {
				t.Fatalf("expected Back from Guides Hub to restore Library state")
			}
		})
	}
}

func TestGuideAIFreeCreationAndResumeFlow(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	dir := t.TempDir()
	startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)

	nav := dslNav(15, "zh-Hans")
	lib := guideAct(t, application, nav, guideRender(t, application, nav), tabAction, map[string]string{tabField: tabLibrary})
	hub := guideAct(t, application, nav, lib, guideHubAction, nil)

	// Open an unbuilt game via custom AppID form (no AI involved)
	createView := guideAct(t, application, nav, hub, guideStartCustomAction, map[string]string{
		guideCustomAppIDField: "https://store.steampowered.com/app/646570/Slay_the_Spire/",
	})
	if findComponentByKey(createView, "guide-create-stage") == nil || findComponentByKey(createView, "guide-create-spoiler") == nil {
		t.Fatal("expected AI-free stage & spoiler preference creation form")
	}
	// Ensure zero fake AI drawer buttons exist
	rawCreate, _ := json.Marshal(createView)
	if strings.Contains(string(rawCreate), "persona://compose") || strings.Contains(string(rawCreate), "copilot") {
		t.Fatalf("unexpected AI drawer/compose link in AI-free guide creation view: %s", rawCreate)
	}

	// Submit creation form and verify immediate persisted skeleton + resume workspace
	created := guideAct(t, application, nav, createView, guideCreateSubmitAction, map[string]string{
		guideStagePresetField: guidePresetMidProgress,
		guideSpoilerField:     string(guide.CurrentStageOnly),
		guideFocusGoalField:   "先稳过第二章双精英路线",
	})
	if findComponentByKey(created, "guide-resume-card-646570") == nil {
		t.Fatal("expected resume-reading hero card after creating guide")
	}
	if created.Model == nil || findComponentByKey(created, "guide-subview") == nil {
		t.Fatal("expected v15 control_bar and local DataModel on built guide")
	}

	// Re-open hub and confirm the created guide now appears under Continue Reading
	hubAfter := guideAct(t, application, nav, lib, guideHubAction, nil)
	if findComponentByKey(hubAfter, "guide-hub-item-646570") == nil {
		t.Fatal("expected created guide to appear in Guides Hub continue-reading section")
	}
}

func TestGuideOfflineVanityDoesNotImportOrWritePublic(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	fake.reply(vanityPath, http.StatusServiceUnavailable, "offline")
	application := &app{}
	startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureVanity), time.Now)
	_, err := application.stores.topics.Upsert(exampleTopicUpdate(42), time.Now())
	requireStoreOK(t, err)
	nav := dslNav(15, "en")
	nav.State = ext.EncodeState(pageState{GuideHub: true})
	hub := guideRender(t, application, nav)
	if !hasAction(hub, "refresh") || findComponentByKey(hub, "guide-hub-item-42") != nil {
		t.Error("unresolved account should show a retry instead of importing guides")
	}
	nav.State = ext.EncodeState(pageState{GuideAppID: 43})
	detail := guideRender(t, application, nav)
	if !hasAction(detail, "refresh") || hasAction(detail, guideCreateSubmitAction) {
		t.Error("unresolved account offered a new guide")
	}
	nav.Action = guideCreateSubmitAction
	if _, err := application.action(t.Context(), &ext.UIRequest{UIParams: nav}); err == nil || !strings.Contains(err.Error(), "Steam account") {
		t.Errorf("offline submit: %v", err)
	}
	for _, appID := range []uint32{42, 43} {
		ref, err := guideRef(workspace.PublicScope(), appID)
		requireStoreOK(t, err)
		if _, _, err := application.guideStore().Read(ref.Scope(), ref); !errors.Is(err, workspace.ErrNotFound) {
			t.Errorf("unexpected public guide %d: %v", appID, err)
		}
	}
	fake.reply(vanityPath, http.StatusOK, fmt.Sprintf(`{"response":{"success":1,"steamid":%q}}`, fixtureID))
	recovered := guideAct(t, application, nav, hub, "refresh", nil)
	if findComponentByKey(recovered, "guide-hub-item-42") == nil {
		t.Fatal("retry did not recover the legacy guide")
	}
	owner, err := workspace.AccountScope(fixtureID)
	requireStoreOK(t, err)
	ref, err := guideRef(owner, 42)
	requireStoreOK(t, err)
	_, _, err = application.guideStore().Read(owner, ref)
	requireStoreOK(t, err)
}

func TestGuideLegacyTopicsMigrationIsLossless(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	dir := t.TempDir()
	startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)

	// Seed a legacy topic in game-topics.json
	legacy := exampleTopicUpdate(646570)
	legacy.GameName = new("Slay the Spire")
	_, err := application.stores.topics.Upsert(legacy, time.Now().UTC())
	requireStoreOK(t, err)
	requireStoreOK(t, application.stores.topics.setPinned(646570, true))

	nav := dslNav(15, "en")
	lib := guideAct(t, application, nav, guideRender(t, application, nav), tabAction, map[string]string{tabField: tabLibrary})
	hub := guideAct(t, application, nav, lib, guideHubAction, nil)
	if findComponentByKey(hub, "guide-hub-item-646570") == nil {
		t.Fatal("expected legacy topic from game-topics.json to be auto-imported into Guides Hub")
	}

	detail := guideAct(t, application, nav, hub, guideOpenPrefix+"646570", nil)
	raw, _ := json.Marshal(detail)
	if !strings.Contains(string(raw), "Slay the Spire") {
		t.Fatalf("expected migrated guide content to render cleanly: %s", raw)
	}
}

func TestGuideMigrationWarningPreservesOtherGuides(t *testing.T) {
	application := workspaceFixture(t, t.TempDir(), fixtureID)
	_, err := application.stores.topics.Upsert(exampleTopicUpdate(42), time.Now())
	requireStoreOK(t, err)
	requireStoreOK(t, application.stores.topics.file.Update(func(entries map[string]gameTopicRecord) (bool, error) {
		entries["43"] = gameTopicRecord{Topic: &GameTopic{AppID: 43}}
		entries["44"] = gameTopicRecord{Topic: &GameTopic{AppID: 44}}
		return true, nil
	}))
	nav := dslNav(15, "en")
	nav.State = ext.EncodeState(pageState{GuideHub: true})
	hub := guideRender(t, application, nav)
	raw, err := json.Marshal(hub)
	requireStoreOK(t, err)
	if strings.Count(string(raw), "could not be imported") != 1 || findComponentByKey(hub, "guide-hub-item-42") == nil {
		t.Error("expected one migration warning alongside the successfully imported guide")
	}
	nav.State = ext.EncodeState(pageState{GuideAppID: 43})
	detail := guideRender(t, application, nav)
	raw, err = json.Marshal(detail)
	requireStoreOK(t, err)
	contains(t, string(raw), "could not be imported")
	if hasAction(detail, guideCreateSubmitAction) || !hasAction(detail, "refresh") {
		t.Fatal("failed migration must offer retry, not a new guide")
	}
}

func TestGuideSpoilerProtectionZeroLeakAndWikiBackStack(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	dir := t.TempDir()
	startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	seedRichGuide(t, application, 646570)

	// Cache an official update whose title mentions the locked final boss!
	post := gameNewsItem{
		AppID:   646570,
		GID:     "9001",
		Date:    time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC).Unix(),
		Title:   "Balance Patch mentioning SecretCorruptHeart and Vulnerable",
		Excerpt: "Adjusted 易伤机制 and 地精大块头 damage scaling.",
		URL:     "https://store.steampowered.com/news/app/646570/view/9001",
	}
	application.publicData.news.Read(t.Context(), "646570/true/false", newsTTL, true, func(context.Context) (*[]gameNewsItem, problem) {
		return &[]gameNewsItem{post}, ""
	})

	nav := dslNav(15, "zh-Hans")
	lib := guideAct(t, application, nav, guideRender(t, application, nav), tabAction, map[string]string{tabField: tabLibrary})
	hub := guideAct(t, application, nav, lib, guideHubAction, nil)
	guideView := guideAct(t, application, nav, hub, guideOpenPrefix+"646570", nil)

	// Strict byte-level spoiler assertion: NO locked stage, boss, chapter, build, table row, source, or note may appear in View JSON!
	assertNoSpoilers := func(label string, v wire.View) {
		t.Helper()
		raw, err := json.Marshal(v)
		requireStoreOK(t, err)
		body := string(raw)
		for _, forbidden := range []string{
			"SecretCorruptHeart",
			"SecretFinalBoss",
			"SecretHeartSummary",
			"SecretHeartBody",
			"SecretHeartPhase",
			"SecretHeartInfinite",
			"SecretInfiniteIdea",
			"SecretRowTitle",
			"SecretEndgameSourceTitle",
			"SecretLockedPersonalNote",
			"终局心脏",
			"第二章 · 城市进阶",
		} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s leaked locked spoiler %q into View JSON!", label, forbidden)
			}
		}
	}
	assertNoSpoilers("guide hub", hub)
	assertNoSpoilers("guide workspace act1", guideView)

	// Search by alias ("Vulnerable") + category ("mechanic") -> hits mech_vulnerable, NOT locked boss
	searched := guideAct(t, application, nav, guideView, guideWikiSearchAction, map[string]string{
		guideWikiQueryField: "Vulnerable",
		guideWikiKindField:  string(guide.Mechanic),
	})
	assertNoSpoilers("wiki alias search", searched)
	if findComponentByKey(searched, "wiki-hit-mech_vulnerable") == nil {
		t.Fatal("expected alias search for Vulnerable to hit mech_vulnerable")
	}

	// Searching locked spoiler keyword returns 0 matches and leaks zero locked entry details
	lockedSearch := guideAct(t, application, nav, searched, guideWikiSearchAction, map[string]string{
		guideWikiQueryField: "SecretCorruptHeart",
		guideWikiKindField:  "",
	})
	rawLocked, _ := json.Marshal(lockedSearch)
	for _, forbidden := range []string{"boss_secret_heart", "SecretFinalBoss", "SecretHeartSummary", "SecretHeartBody", "SecretHeartPhase"} {
		if strings.Contains(string(rawLocked), forbidden) {
			t.Fatalf("locked keyword search leaked %q into View JSON!", forbidden)
		}
	}
	if findSectionByKey(lockedSearch, "guide-wiki-empty") == nil || findSectionByKey(lockedSearch, "guide-wiki-results") != nil {
		t.Fatal("expected locked spoiler query to return empty state with zero hits")
	}

	// Open entry deep-read from alias search -> jump to related build -> Back -> Back restores original search & category!
	entryView := guideAct(t, application, nav, searched, guideEntryOpenPrefix+"mech_vulnerable", nil)
	assertNoSpoilers("entry detail", entryView)
	if findComponentByKey(entryView, "guide-rel-build_bash_strength") == nil {
		t.Fatal("expected related build jump on entry detail")
	}
	buildView := guideAct(t, application, nav, entryView, guideBuildOpenPrefix+"build_bash_strength", nil)
	assertNoSpoilers("build detail", buildView)

	backToEntry := guidePopBack(t, application, nav, buildView, entryView)
	if backToEntry.State != entryView.State {
		t.Fatal("first Back did not return to Wiki entry detail")
	}
	backToSearch := guidePopBack(t, application, nav, backToEntry, searched)
	var restored pageState
	requireStoreOK(t, json.Unmarshal([]byte(backToSearch.State), &restored))
	if restored.GuideWikiQuery != "Vulnerable" || restored.GuideWikiKind != string(guide.Mechanic) || restored.GuideTab != guideTabWiki {
		t.Fatalf("second Back lost Wiki search & category context: %+v", restored)
	}
}

func TestGuideE34BuildsAndResponsiveTablesDesktopVsMobile(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	dir := t.TempDir()
	startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	seedRichGuide(t, application, 646570)

	// Desktop (Web v15): renders split layout + sortable ComponentTable + structured build card fields
	desktopNav := dslNav(15, "zh-Hans")
	desktopNav.Platform = wire.PlatformWeb
	desktopNav.State = `{"ga":646570,"gt":"builds"}`
	desktopView := guideRender(t, application, desktopNav)
	if desktopView.Layout != wire.LayoutSplit {
		t.Fatalf("expected desktop split layout, got %q", desktopView.Layout)
	}
	tbl := findComponentByKey(desktopView, "guide-table-grid-act1_elites_compare")
	if tbl == nil || tbl.Type != wire.ComponentTable || !tbl.Sortable {
		t.Fatalf("expected sortable desktop ComponentTable, got %+v", tbl)
	}
	for _, key := range []string{
		"build-head-build_bash_strength",
		"build-req-build_bash_strength",
		"build-alt-build_bash_strength",
		"build-prio-build_bash_strength",
		"build-rot-build_bash_strength",
		"build-weak-build_bash_strength",
		"build-avoid-build_bash_strength",
	} {
		if findComponentByKey(desktopView, key) == nil {
			t.Fatalf("missing structured build card component %q", key)
		}
	}

	// Mobile native (iOS compact): no wide ComponentTable, layered rows keyed by stable row IDs!
	mobileNav := dslNav(15, "zh-Hans")
	mobileNav.Platform = wire.PlatformIos
	mobileNav.Size = wire.SizeCompact
	mobileNav.State = `{"ga":646570,"gt":"builds"}`
	mobileView := guideRender(t, application, mobileNav)
	if mobileView.Layout == wire.LayoutSplit {
		t.Fatal("mobile compact view should not use desktop split layout")
	}
	if findComponentByKey(mobileView, "guide-table-grid-act1_elites_compare") != nil {
		t.Fatal("mobile compact view should render layered cards instead of wide ComponentTable")
	}
	if findComponentByKey(mobileView, "tbl-act1_elites_compare-row-row_nob") == nil {
		t.Fatal("expected stable row-ID layered card on mobile")
	}
}

func TestGuideE35NotesFavoritesProgressAndSpoilerHonestNotice(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	dir := t.TempDir()
	startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	scope, target := seedRichGuide(t, application, 646570)

	nav := dslNav(15, "zh-Hans")
	nav.State = `{"ga":646570,"gt":"mine"}`
	v := guideRender(t, application, nav)

	// Ownership notice visible
	ownerNotice := findComponentByKey(v, "guide-notes-ownership")
	if ownerNotice == nil || !strings.Contains(ownerNotice.Text, "AI 修订") {
		t.Fatalf("missing personal note ownership notice: %+v", ownerNotice)
	}

	// Add a personal note without bumping content Revision
	v = guideAct(t, application, nav, v, guideNoteSaveAction, map[string]string{
		guideNoteTargetField: "entry:mech_vulnerable",
		guideNoteBodyField:   "我的私人备忘：痛击升级优先度最高。",
	})
	bookAfterNote, _, err := application.guideStore().Read(scope, target)
	requireStoreOK(t, err)
	if bookAfterNote.Revision != 1 {
		t.Fatalf("personal note should not bump content revision, got %d", bookAfterNote.Revision)
	}
	rawNotes, _ := json.Marshal(v)
	if !strings.Contains(string(rawNotes), "我的私人备忘") {
		t.Fatal("saved personal note did not render in Mine tab")
	}

	// Toggle favorite on item_paper_phrog
	v = guideAct(t, application, nav, v, guideFavTogglePrefix+"item_paper_phrog", nil)
	if findComponentByKey(v, "guide-fav-item_paper_phrog") == nil {
		t.Fatal("favorited entry did not appear in favorites list")
	}

	// Advance stage ("我到下一阶段了") -> unlocks act2
	v = guideAct(t, application, nav, v, guideStageAdvanceAction, nil)
	bookAdv, _, err := application.guideStore().Read(scope, target)
	requireStoreOK(t, err)
	if bookAdv.ReaderState.CurrentStage != "act2" {
		t.Fatalf("expected stage advance to act2, got %q", bookAdv.ReaderState.CurrentStage)
	}

	// Switch to Unrestricted, then switch back to CurrentStageOnly -> triggers honest warning!
	v = guideAct(t, application, nav, v, guideSpoilerSaveAction, map[string]string{
		guideSpoilerField: string(guide.Unrestricted),
	})
	if findComponentByKey(v, "guide-spoiler-honest-row") != nil {
		t.Fatal("honest notice should not appear when switching TO unrestricted")
	}
	resBack := guideActResult(t, application, nav, v, guideSpoilerSaveAction, map[string]string{
		guideSpoilerField: string(guide.CurrentStageOnly),
	})
	if resBack.View == nil {
		t.Fatal("expected updated view on spoiler policy save")
	}
	honest := findComponentByKey(*resBack.View, "guide-spoiler-honest-row")
	if honest == nil || !strings.Contains(honest.Subtitle, "既有聊天记录") {
		t.Fatalf("expected honest spoiler switch notice when returning from unrestricted, got %+v", honest)
	}
}

func guideModelTab(t *testing.T, v wire.View) string {
	t.Helper()
	if v.Model == nil {
		t.Fatal("expected v15 DataModel on guide detail view")
	}
	raw, ok := v.Model.AdditionalProperties[guideTabModelKey]
	if !ok {
		t.Fatalf("missing %q in view model: %+v", guideTabModelKey, v.Model.AdditionalProperties)
	}
	var tab string
	requireStoreOK(t, json.Unmarshal(raw, &tab))
	return tab
}

func TestGuideSpoilerNoticeDoesNotHijackSubsequentWikiSearch(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	dir := t.TempDir()
	startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	seedRichGuide(t, application, 646570)

	nav := dslNav(15, "zh-Hans")
	nav.State = `{"ga":646570,"gt":"mine"}`
	v := guideRender(t, application, nav)

	// Switch to Unrestricted, then switch back to strict spoiler mode.
	v = guideAct(t, application, nav, v, guideSpoilerSaveAction, map[string]string{
		guideSpoilerField: string(guide.Unrestricted),
	})
	resBack := guideActResult(t, application, nav, v, guideSpoilerSaveAction, map[string]string{
		guideSpoilerField: string(guide.CurrentStageOnly),
	})
	if resBack.View == nil {
		t.Fatal("expected updated view on spoiler policy save")
	}
	afterSwitch := *resBack.View
	honest := findComponentByKey(afterSwitch, "guide-spoiler-honest-row")
	if honest == nil || !strings.Contains(honest.Subtitle, "既有聊天记录") {
		t.Fatalf("expected honest spoiler notice on immediate render, got %+v", honest)
	}
	if got := guideModelTab(t, afterSwitch); got != guideTabMine {
		t.Fatalf("expected immediate render on %q tab, got %q", guideTabMine, got)
	}
	var savedState pageState
	requireStoreOK(t, json.Unmarshal([]byte(afterSwitch.State), &savedState))
	if savedState.GuideSpoilerNotice {
		t.Fatalf("expected one-shot GuideSpoilerNotice to be cleared in encoded state, got %s", afterSwitch.State)
	}

	// On v15, switching locally to Wiki does not trigger legacy guideTabAction.
	// Submitting a Wiki search directly must land on the Wiki tab with results
	// instead of being hijacked back to Mine.
	wikiView := guideAct(t, application, nav, afterSwitch, guideWikiSearchAction, map[string]string{
		guideWikiQueryField: "纸蛙",
		guideWikiKindField:  "",
	})
	if got := guideModelTab(t, wikiView); got != guideTabWiki {
		t.Fatalf("expected Wiki search to stay on %q tab, got %q", guideTabWiki, got)
	}
	if findComponentByKey(wikiView, "wiki-hit-item_paper_phrog") == nil {
		t.Fatal("expected Wiki search result item_paper_phrog to render")
	}
	if findComponentByKey(wikiView, "guide-spoiler-honest-row") != nil {
		t.Fatal("one-shot spoiler notice should not linger on subsequent Wiki search")
	}
	var wikiState pageState
	requireStoreOK(t, json.Unmarshal([]byte(wikiView.State), &wikiState))
	if wikiState.GuideTab != guideTabWiki || wikiState.GuideSpoilerNotice {
		t.Fatalf("unexpected encoded state after Wiki search: %s", wikiView.State)
	}

	// Defensive check: even a stale client state carrying gsn=true must not
	// hijack an explicit Wiki search back to Mine.
	stale := wire.View{State: `{"ga":646570,"gt":"mine","gsn":true}`}
	staleWiki := guideAct(t, application, nav, stale, guideWikiSearchAction, map[string]string{
		guideWikiQueryField: "纸蛙",
		guideWikiKindField:  "",
	})
	if got := guideModelTab(t, staleWiki); got != guideTabWiki {
		t.Fatalf("expected stale gsn state not to hijack Wiki search, got tab %q", got)
	}
	if findComponentByKey(staleWiki, "wiki-hit-item_paper_phrog") == nil {
		t.Fatal("expected Wiki search result item_paper_phrog with stale gsn state")
	}
	if findComponentByKey(staleWiki, "guide-spoiler-honest-row") != nil {
		t.Fatal("stale gsn flag should not render spoiler notice on non-Mine tab")
	}
	var staleAfter pageState
	requireStoreOK(t, json.Unmarshal([]byte(staleWiki.State), &staleAfter))
	if staleAfter.GuideSpoilerNotice {
		t.Fatalf("expected stale gsn to be cleared after render, got %s", staleWiki.State)
	}
}

func TestGuideE36PatchStatusImpactTrackingAndItemReview(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	dir := t.TempDir()
	startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	scope, target := seedRichGuide(t, application, 646570)

	// Revise mech_vulnerable once so its entry revision > 1 (distinguishing 已修订 vs 已核实)
	entry := richGuideFixture(646570).Entries[0]
	entry.VerifiedVersion = "v2.3.5"
	_, _, err := application.guideStore().Apply(scope, target, workspace.Edit[guide.Patch]{
		ExpectedRevision: 1,
		RequestID:        "revise-vuln",
		Operation:        guide.Patch{Entries: []guide.Entry{entry}},
	})
	requireStoreOK(t, err)

	// Seed cached official update mentioning both visible (Vulnerable, Gremlin Nob) and locked (SecretCorruptHeart) entries
	post := gameNewsItem{
		AppID:   646570,
		GID:     "778899",
		Date:    time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC).Unix(),
		Title:   "Patch 2.3.5: Vulnerable & Gremlin Nob & SecretCorruptHeart adjustment",
		Excerpt: "Updated Vulnerable and Gremlin Nob timings.",
		URL:     "https://store.steampowered.com/news/app/646570/view/778899",
	}
	application.publicData.news.Read(t.Context(), "646570/true/false", newsTTL, true, func(context.Context) (*[]gameNewsItem, problem) {
		return &[]gameNewsItem{post}, ""
	})

	nav := dslNav(15, "zh-Hans")
	nav.State = `{"ga":646570,"gt":"updates"}`
	v := guideRender(t, application, nav)

	// Before tracking: detects new official update without leaking locked title
	if findComponentByKey(v, "guide-patch-track-btn") == nil {
		t.Fatal("expected check-impact button for untracked cached official update")
	}
	rawBefore, _ := json.Marshal(v)
	if strings.Contains(string(rawBefore), "SecretCorruptHeart") {
		t.Fatal("untracked patch view leaked locked boss name from cached news title")
	}

	// Track impact -> mech_vulnerable and boss_gremlin_nob become Pending (待核实)
	v = guideAct(t, application, nav, v, guidePatchTrackAction, nil)
	pendingRow := findComponentByKey(v, "guide-patch-pending-mech_vulnerable")
	if pendingRow == nil || pendingRow.Badge == nil || pendingRow.Badge.Text != "待核实" {
		t.Fatalf("expected pending badge for mech_vulnerable after tracking, got %+v", pendingRow)
	}

	// Mark mech_vulnerable reviewed -> 已修订 (Revision > 1), boss_gremlin_nob -> 已核实 (Revision == 1)
	v = guideAct(t, application, nav, v, guideReviewEntryPrefix+"mech_vulnerable", nil)
	doneRevised := findComponentByKey(v, "guide-patch-done-mech_vulnerable")
	if doneRevised == nil || doneRevised.Badge == nil || !strings.Contains(doneRevised.Badge.Text, "已修订") {
		t.Fatalf("expected revised badge for reviewed entry with revision>1, got %+v", doneRevised)
	}
	v = guideAct(t, application, nav, v, guideReviewEntryPrefix+"boss_gremlin_nob", nil)
	doneVerified := findComponentByKey(v, "guide-patch-done-boss_gremlin_nob")
	if doneVerified == nil || doneVerified.Badge == nil || !strings.Contains(doneVerified.Badge.Text, "已核实") {
		t.Fatalf("expected verified badge for reviewed entry with revision==1, got %+v", doneVerified)
	}

	// Because SecretCorruptHeart is still unreviewed in locked stage, overall status must NOT falsely claim full completion!
	if findComponentByKey(v, "guide-patch-locked-note") == nil {
		t.Fatal("expected non-spoiler locked-pending note when locked stage candidates remain unreviewed")
	}
	rawAfter, _ := json.Marshal(v)
	if strings.Contains(string(rawAfter), "SecretCorruptHeart") {
		t.Fatal("reviewed patch view leaked locked boss name")
	}
}

func TestGuideDSLCompatMatrixV12V14V15V16(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	dir := t.TempDir()
	host := startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	seedRichGuide(t, application, 646570)

	for _, version := range []int{12, 14, 15, 16} {
		for _, locale := range []string{"zh-Hans", "en"} {
			t.Run(fmt.Sprintf("v%d-%s", version, locale), func(t *testing.T) {
				nav := dslNav(version, locale)
				nav.State = `{"ga":646570}`
				var v wire.View
				if version < 15 {
					v = viewAnswer(t, host, nav)
					requireStoreOK(t, checkDSLVersion(v, version))
				} else {
					v = guideRender(t, application, nav)
				}
				if version >= 15 {
					if v.Model == nil {
						t.Fatal("v15+ guide view missing local DataModel")
					}
					bar := findComponentByKey(v, "guide-subview")
					if bar == nil || bar.Type != wire.ComponentControlBar {
						t.Fatalf("v15+ guide view missing control_bar: %+v", bar)
					}
					for _, tab := range []string{guideTabGuide, guideTabWiki, guideTabBuilds, guideTabMine, guideTabUpdates} {
						visible := 0
						for _, sec := range v.Sections {
							if sec.Visible == nil {
								continue
							}
							val, err := wire.EvalExpr(*sec.Visible, map[string]any{guideTabModelKey: tab})
							if err != nil {
								t.Fatalf("eval visible for %s: %v", tab, err)
							}
							if show, _ := val.(bool); show {
								visible++
							}
						}
						if visible == 0 {
							t.Fatalf("v%d tab %q rendered 0 visible sections", version, tab)
						}
					}
				} else {
					seg := findComponentByKey(v, "guide-subview")
					if seg == nil || seg.Type != wire.ComponentSegmented {
						t.Fatalf("v%d fallback missing server-backed segmented control: %+v", version, seg)
					}
					switched := act(t, host, nav, v, guideTabAction, map[string]string{guideTabField: guideTabWiki})
					requireStoreOK(t, checkDSLVersion(switched, version))
					if findComponentByKey(switched, "wiki-hit-mech_vulnerable") == nil {
						t.Fatalf("v%d fallback failed to switch to Wiki tab", version)
					}
				}
			})
		}
	}
}
