package profile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type fakeModel struct {
	calls  int
	resp   string
	err    error
	seen   string
	maxTok int
}

func (f *fakeModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	f.calls++
	f.seen = r.User
	f.maxTok = r.MaxTokens
	if f.err != nil {
		return model.Response{}, f.err
	}
	return model.Response{Text: f.resp}, nil
}

func sampleState() *store.State {
	return &store.State{
		Entries: map[string]*entry.Entry{
			"e-int": {
				ID: "e-int", Facet: entry.Interaction, Grain: entry.Class,
				Text: "苗床先浇根部再喷叶面", Status: entry.Stable, Count: 5, Kinds: []string{"S1", "S3"}, Last: "2026-11-23", Tagged: true, Origin: entry.Behavior,
			},
			"e-tool": {
				ID: "e-tool", Facet: entry.Tools, Grain: entry.Class, Object: "host-a",
				Text: "在图书馆后台整理借阅卡片，不在前台做", Status: entry.Stable, Count: 4, Kinds: []string{"S3"}, Last: "2026-11-22", Tagged: true, Origin: entry.Behavior,
			},
			"e-judge": {
				ID: "e-judge", Facet: entry.Judgement, Grain: entry.Abstract,
				Text: "温室换季调温优先小步试调并保留回退方案", Status: entry.Stable, Count: 6, Kinds: []string{"S1", "S8"}, Last: "2026-11-21", Tagged: true, Origin: entry.Behavior,
			},
			"e-work": {
				ID: "e-work", Facet: entry.Workflow, Grain: entry.Class, Object: "project-x",
				Text: "排查灌溉异常时先查湿度表读数再调阀门", Status: entry.Stable, Count: 4, Kinds: []string{"S1"}, Last: "2026-11-20", Tagged: true, Origin: entry.Behavior,
			},
			"e-world": {
				ID: "e-world", Facet: entry.World, Grain: entry.Action, Object: "project-x",
				Text: "负责 project-x 的架构设计与发布", Status: entry.Stable, Count: 3, Kinds: []string{"S8"}, Last: "2026-11-23", Tagged: true, Origin: entry.Behavior,
			},
			"e-person-fact": {
				ID: "e-person-fact", Facet: entry.People, Person: "person:p1", Part: entry.PartFact,
				Text: "负责发布评审", Status: entry.Stable, Count: 2, Kinds: []string{"S8"}, Last: "2026-11-22", Tagged: true, Origin: entry.Behavior,
			},
			"e-person-eval": {
				ID: "e-person-eval", Facet: entry.People, Person: "person:p1", Part: entry.PartUserEval,
				Text: "内部评价不应进侧写汇总", Status: entry.Stable, Count: 2, Kinds: []string{"S1"}, Last: "2026-11-22", Tagged: true, Origin: entry.Behavior,
			},
			"e-person-inf": {
				ID: "e-person-inf", Facet: entry.People, Person: "person:p1", Part: entry.PartInferred, Inferred: true,
				Text: "推断性格不应进侧写汇总", Status: entry.Stable, Count: 2, Kinds: []string{"S8"}, Last: "2026-11-22", Tagged: true, Origin: entry.Behavior,
			},
			"e-persona": {
				ID: "e-persona", Facet: entry.Persona, Grain: entry.Action, Type: "current_focus",
				Text: "正在推进：project-x 稳定性治理", Status: entry.Stable, Count: 2, Kinds: []string{"S1"}, Last: "2026-11-24", Tagged: true, Origin: entry.FromOnboarding,
			},
			"e-health": {
				ID: "e-health", Facet: entry.Persona, Grain: entry.Action,
				Text: "每周做三次占位训练维持占位指标", Status: entry.Stable, Count: 3, Kinds: []string{"S1"}, Last: "2026-11-23", Tagged: true, Origin: entry.Behavior,
				OriginSpace: "health", Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
			},
			"e-finance": {
				ID: "e-finance", Facet: entry.Persona, Grain: entry.Action,
				Text: "每月按占位计划存一笔", Status: entry.Stable, Count: 2, Kinds: []string{"S1"}, Last: "2026-11-20", Tagged: true, Origin: entry.Behavior,
				Categories: []entry.Category{{Name: entry.CatFinance, By: entry.ByModel}},
			},
			"e-cand": {
				ID: "e-cand", Facet: entry.Interaction, Grain: entry.Action,
				Text: "候选条目尚未稳定", Status: entry.Candidate, Count: 1, Last: "2026-11-24", Tagged: true, Origin: entry.Behavior,
			},
		},
		Contacts: map[string]*entry.Contact{
			"person:p1": {Person: "person:p1", Name: "user-a", Score: 20},
		},
	}
}

func TestBuildSixFacetsAndPrivacyIsolation(t *testing.T) {
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	sum := Build(sampleState(), now, "zh-Hans")

	if sum.CoveredCount != 6 {
		t.Fatalf("covered = %d, want 6", sum.CoveredCount)
	}
	if len(sum.Sections) != 6 {
		t.Fatalf("sections = %d, want 6", len(sum.Sections))
	}
	if sum.Overview == "" {
		t.Fatalf("expected non-empty overview")
	}
	// Sensitive items and person eval/inferred must NEVER appear in general overview or sections.
	for _, forbidden := range []string{"占位训练", "占位指标", "占位计划", "内部评价", "推断性格", "候选条目"} {
		if strings.Contains(sum.Overview, forbidden) {
			t.Errorf("overview leaked forbidden text %q: %s", forbidden, sum.Overview)
		}
		for _, sec := range sum.Sections {
			if strings.Contains(sec.Summary, forbidden) {
				t.Errorf("section %s summary leaked %q", sec.Facet, forbidden)
			}
			for _, pt := range sec.Points {
				if strings.Contains(pt.Text, forbidden) {
					t.Errorf("section %s point leaked %q", sec.Facet, forbidden)
				}
			}
		}
	}
	// World section should include person fact prefixed with contact name.
	world, ok := sum.SectionByFacet(entry.World)
	if !ok {
		t.Fatal("missing world section")
	}
	foundPersonFact := false
	for _, pt := range world.Points {
		if strings.Contains(pt.Text, "user-a：负责发布评审") {
			foundPersonFact = true
		}
	}
	if !foundPersonFact {
		t.Errorf("world section missing person fact: %+v", world.Points)
	}
	// Sensitive sections should isolate health and finance.
	if len(sum.Sensitive) != 2 {
		t.Fatalf("sensitive sections = %d, want 2: %+v", len(sum.Sensitive), sum.Sensitive)
	}
	if sum.Sensitive[0].Category != entry.CatHealth || sum.Sensitive[0].OriginSpace != "health" {
		t.Errorf("unexpected health sensitive section: %+v", sum.Sensitive[0])
	}
	if sum.Sensitive[1].Category != entry.CatFinance {
		t.Errorf("unexpected finance sensitive section: %+v", sum.Sensitive[1])
	}
	// Recent should include current_focus.
	if len(sum.Recent) == 0 || !strings.Contains(sum.Recent[0], "project-x 稳定性治理") {
		t.Errorf("recent = %v, want current_focus first", sum.Recent)
	}
}

func TestBuildBlankNewUser(t *testing.T) {
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	sum := Build(&store.State{}, now, "zh-Hans")
	if sum.CoveredCount != 0 || sum.SourceCount != 0 || sum.Overview != "" {
		t.Fatalf("blank user should have empty summary, got covered=%d sources=%d overview=%q", sum.CoveredCount, sum.SourceCount, sum.Overview)
	}
	if len(sum.Sections) != 6 {
		t.Fatalf("expected 6 empty sections, got %d", len(sum.Sections))
	}
}

func TestBuildWorkOnlyExcludesLife(t *testing.T) {
	st := &store.State{
		Onboarding: &entry.Onboarding{Use: entry.Work},
		Entries: map[string]*entry.Entry{
			"life": {ID: "life", Facet: entry.Persona, Domain: entry.Life, Text: "周末在果园修枝", Status: entry.Stable, Count: 2, Last: "2026-11-23", Tagged: true},
			"work": {ID: "work", Facet: entry.Interaction, Domain: entry.Work, Text: "嫁接先削斜面", Status: entry.Stable, Count: 2, Last: "2026-11-23", Tagged: true},
		},
	}
	sum := Build(st, time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC), "zh-Hans")
	if sum.CoveredCount != 1 || strings.Contains(sum.Overview, "修枝") {
		t.Fatalf("work-only leaked life entry: covered=%d overview=%q", sum.CoveredCount, sum.Overview)
	}
}

func TestRefreshSaveLoadAndModelFallback(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC) }
	st := sampleState()

	// 1. Model synthesis succeeds and never sees sensitive text.
	fm := &fakeModel{
		resp: `{"overview":"注重根部先浇与小步试做的占位岗位甲，当前推进 project-x 稳定性治理。","sections":{"interaction":"苗床先浇根部再喷叶面。","tools":"借阅卡片在后台整理。"}}`,
	}
	sum, err := Refresh(context.Background(), st, dir, Options{Model: fm, Tier: model.Small, Lang: "zh-Hans", Day: "2026-11-23", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if fm.calls != 1 || sum.Mode != ModeModel {
		t.Fatalf("calls=%d mode=%s", fm.calls, sum.Mode)
	}
	if strings.Contains(fm.seen, "占位训练") || strings.Contains(fm.seen, "占位计划") {
		t.Errorf("sensitive data leaked to model prompt: %s", fm.seen)
	}

	// 2. Second refresh with unchanged state skips model call.
	sum2, err := Refresh(context.Background(), st, dir, Options{Model: fm, Tier: model.Small, Lang: "zh-Hans", Day: "2026-11-24", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if fm.calls != 1 || sum2.Overview != sum.Overview {
		t.Fatalf("expected cache hit without model call, calls=%d", fm.calls)
	}

	// 3. Load from disk matches.
	loaded, err := Load(dir)
	if err != nil || loaded == nil || loaded.BasisHash != sum.BasisHash {
		t.Fatalf("load mismatch: %+v err=%v", loaded, err)
	}

	// 4. Force refresh when model errors falls back cleanly to deterministic.
	fmErr := &fakeModel{err: errors.New("model paused")}
	sum3, err := Refresh(context.Background(), st, dir, Options{Model: fmErr, Tier: model.Small, Lang: "zh-Hans", Day: "2026-11-24", Now: now, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if sum3.Mode != ModeDeterministic || sum3.CoveredCount != 6 {
		t.Fatalf("expected deterministic fallback, got mode=%s covered=%d", sum3.Mode, sum3.CoveredCount)
	}
	if !slices.Contains(sum3.Sections[1].Subjects, "host-a") {
		t.Errorf("expected host-a in tools subjects: %v", sum3.Sections[1].Subjects)
	}
}

type mockOverviewProvider struct {
	items []CandidateItem
}

func (m mockOverviewProvider) Name() string                         { return "periodic_overview" }
func (m mockOverviewProvider) Items(_ *store.State) []CandidateItem { return m.items }

func TestBuildWithCustomProvider(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	prov := mockOverviewProvider{
		items: []CandidateItem{
			{ID: "pat-1", Facet: entry.Judgement, Text: "花棚搭建优先模块化拼装而非改动主架", Last: "2026-11-24", Priority: 0, Weight: 10},
			{ID: "pat-2", Facet: entry.Workflow, Text: "换种前先小块试种再整片种", Last: "2026-11-24", Priority: 0, Weight: 9},
			{ID: "pat-3", Facet: entry.Persona, Text: "关注温室长期保温", Last: "2026-11-24", Priority: 0, Weight: 8, Categories: []string{entry.CatHealth}, OriginSpace: "health"},
		},
	}
	sum := BuildWith(nil, prov, now, "zh-Hans")
	if sum.InputSource != "periodic_overview" {
		t.Fatalf("input_source = %q, want periodic_overview", sum.InputSource)
	}
	if sum.CoveredCount != 2 || len(sum.Sensitive) != 1 {
		t.Fatalf("covered=%d sensitive=%d", sum.CoveredCount, len(sum.Sensitive))
	}
	if !strings.Contains(sum.Overview, "模块化拼装") || strings.Contains(sum.Overview, "长期保温") {
		t.Fatalf("unexpected overview: %q", sum.Overview)
	}
}

// Recent highlights are the user's own doings: a world line (a colleague's meeting, someone's rollout, a host's
// status, even in the user's own words) never makes them; a ⑥ current-work entry does. A model answer replaces them with the ones it kept about the user.
func TestRecentOnlyOwn(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	st := sampleState()
	ev := func(who string) []entry.Evidence {
		return []entry.Evidence{{Source: "S1", Ref: "chat/c1", Day: "2026-11-23", Who: who, Role: "user", Quote: "q"}}
	}
	st.Entries["w-colleague"] = &entry.Entry{ID: "w-colleague", Facet: entry.World, Grain: entry.Action,
		Text: "colleague-a 约了周四的分工会", Status: entry.Stable, Count: 2, Kinds: []string{"S1"}, Last: "2026-11-23",
		Tagged: true, Origin: entry.Behavior, Evidence: ev("person:p2")}
	st.Entries["w-rel"] = &entry.Entry{ID: "w-rel", Facet: entry.World, Grain: entry.Action, Subject: "person:p3",
		Predicate: "owns", Text: "colleague-b 在推动扩量", Status: entry.Stable, Count: 2, Kinds: []string{"S1"},
		Last: "2026-11-23", Tagged: true, Origin: entry.Behavior, Evidence: ev(entry.WhoSelf)}
	st.Entries["w-status"] = &entry.Entry{ID: "w-status", Facet: entry.World, Grain: entry.Action, Type: "status",
		Text: "host-b 上没有仓库凭据", Status: entry.Stable, Count: 2, Kinds: []string{"S3"}, Last: "2026-11-23",
		Tagged: true, Origin: entry.Behavior, Evidence: ev(entry.WhoSelf)}
	st.Entries["p-own"] = &entry.Entry{ID: "p-own", Facet: entry.Persona, Grain: entry.Action, Type: "current_work",
		Text: "在给 project-y 写迁移方案", Status: entry.Stable, Count: 2, Kinds: []string{"S1"}, Last: "2026-11-23",
		Tagged: true, Origin: entry.Behavior, Evidence: ev(entry.WhoSelf)}
	sum := Build(st, now, "zh-Hans")
	joined := strings.Join(sum.Recent, "|")
	if strings.Contains(joined, "colleague") || strings.Contains(joined, "host-b") || !strings.Contains(joined, "project-y") || !strings.Contains(joined, "稳定性治理") {
		t.Fatalf("recent = %v", sum.Recent)
	}
	fm := &fakeModel{resp: `{"overview":"o","sections":{"judgement":"j"},"recent":["在写 project-y 的迁移方案"]}`}
	out, err := Refresh(context.Background(), st, t.TempDir(), Options{Model: fm, Lang: "zh-Hans", Now: func() time.Time { return now }})
	if err != nil || len(out.Recent) != 1 || out.Recent[0] != "在写 project-y 的迁移方案" {
		t.Fatalf("%v %+v", err, out.Recent)
	}
}

// The synthesis needs enough output budget for six coherent facets, the overview, and the recent highlights in Chinese
// without truncating before the JSON reply finishes.
func TestSynthReplyBound(t *testing.T) {
	fm := &fakeModel{resp: `{"overview":"o","sections":{},"recent":[]}`}
	if _, err := Refresh(context.Background(), sampleState(), t.TempDir(), Options{Model: fm, Lang: "zh-Hans"}); err != nil {
		t.Fatal(err)
	}
	if fm.maxTok < 3500 {
		t.Fatalf("max tokens %d", fm.maxTok)
	}
}

// v0.4.0: profile summary excludes S3/S4-only persona hallucinations and S6 assistant notes, and strictly isolates
// work-methodology rules from sensitive sections (0 work rules in profile:cat:emotion or profile:cat:health).
func TestV04ProfileExcludesS3S6AndIsolatesWorkRulesFromSensitive(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"s3-sup": {
			ID: "s3-sup", Facet: entry.Persona, Origin: entry.Behavior, Status: entry.Stable,
			Text: "用户担任占位岗位甲的总负责人", Count: 5, Last: "2026-11-24", Tagged: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "ag/1", Day: "2026-11-24", Who: entry.WhoSelf, Quote: "占位岗位甲"}},
		},
		"s6-note": {
			ID: "s6-note", Facet: entry.Interaction, Origin: entry.OriginAssistantNote, Status: entry.Stable,
			Text: "助手反思笔记：切勿把番茄种在背阴处", Count: 5, Last: "2026-11-24", Tagged: true,
		},
		"work-emo-false": {
			ID: "work-emo-false", Facet: entry.Interaction, Origin: entry.Behavior, Status: entry.Stable,
			Text: "果酱熬到挂勺再关火，不要提前装瓶", Count: 4, Last: "2026-11-24", Tagged: true,
			Categories: []entry.Category{{Name: entry.CatEmotion, By: entry.ByModel}},
		},
		"work-health-false": {
			ID: "work-health-false", Facet: entry.Interaction, Origin: entry.Behavior, Status: entry.Stable,
			Text: "要的是例行方案不要一次性导出", Count: 4, Last: "2026-11-24", Tagged: true,
			OriginSpace: "health",
			Categories:  []entry.Category{{Name: entry.CatHealth, By: entry.BySpaceDefault}},
		},
		"true-health": {
			ID: "true-health", Facet: entry.Persona, Origin: entry.Behavior, Status: entry.Stable,
			Text: "近期体检提示占位健康事项，需要按医生建议复查", Count: 2, Last: "2026-11-24", Tagged: true,
			Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
			Evidence:   []entry.Evidence{{Source: entry.SrcAssistant, Ref: "c/1", Day: "2026-11-24", Who: entry.WhoSelf, Quote: "体检占位健康事项"}},
		},
	}}

	sum := Build(st, time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC), "zh-Hans")
	// 1. S3 persona hallucination and S6 assistant note must be excluded everywhere.
	for _, sec := range sum.Sections {
		for _, pt := range sec.Points {
			if pt.ID == "s3-sup" || pt.ID == "s6-note" {
				t.Errorf("forbidden entry %s leaked into profile section %s", pt.ID, sec.Facet)
			}
		}
	}
	// 2. Work rules mis-tagged emotion/health must land in general interaction section, NEVER in Sensitive.
	inter, ok := sum.SectionByFacet(entry.Interaction)
	if !ok || len(inter.Points) != 2 {
		t.Fatalf("expected 2 general interaction points (mis-tagged work rules released), got %+v", inter.Points)
	}
	for _, sens := range sum.Sensitive {
		for _, pt := range sens.Points {
			if pt.ID == "work-emo-false" || pt.ID == "work-health-false" {
				t.Errorf("work rule %s must not enter sensitive section %s", pt.ID, sens.Category)
			}
		}
	}
	// 3. Genuine health payload must still be strictly isolated into Sensitive[health].
	foundHealth := false
	for _, sens := range sum.Sensitive {
		if sens.Category == entry.CatHealth {
			for _, pt := range sens.Points {
				if pt.ID == "true-health" {
					foundHealth = true
				}
			}
		}
	}
	if !foundHealth {
		t.Fatalf("genuine health disclosure missing from Sensitive[health]: %+v", sum.Sensitive)
	}
}

// Persisted categories in state.json are the single source of truth for profile sensitive sections —
// profile.Build must NEVER resurrect cleared categories, and ops_runbook entries must never enter profile:cat:*.
func TestV04ProfileSensitiveSSOTNoResurrectionAndNoOpsRunbook(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		// Already cleared (Categories == nil): even if text contains a health/finance/legal keyword,
		// profile.Build must NOT re-run PayloadCategories to resurrect it into Sensitive.
		"released-fp-persona": {
			ID: "released-fp-persona", Facet: entry.Persona, Origin: entry.Behavior, Status: entry.Stable,
			Text: "关注占位演示心率监测的自动化看板指标", Count: 3, Last: "2026-11-24", Tagged: true,
		},
		// Work-methodology rule with cleared Categories + leftover OriginSpace: must stay general, never sensitive.
		"released-fp-work": {
			ID: "released-fp-work", Facet: entry.Workflow, Origin: entry.Behavior, Status: entry.Stable,
			Text: "体检数据汇总表按月归档输出", Count: 3, Last: "2026-11-24", Tagged: true,
			OriginSpace: "health",
		},
		// Ops runbook (tools / script / ClassOpsRunbook) even with persisted sensitive tags must NEVER enter profile:cat:*.
		"ops-tools-script": {
			ID: "ops-tools-script", Facet: entry.Tools, Origin: entry.Behavior, Status: entry.Stable,
			Text: "通过 sync.sh 同步传感器数据配额并检查 API 限流", Count: 3, Last: "2026-11-24", Tagged: true,
			OriginSpace: "health",
			Categories:  []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
		},
		"ops-class-explicit": {
			ID: "ops-class-explicit", Facet: entry.Workflow, Origin: entry.Behavior, Status: entry.Stable,
			MemoryClass: entry.ClassOpsRunbook,
			Text:        "执行合规审查脚本前先备份配置", Count: 2, Last: "2026-11-24", Tagged: true,
			Categories: []entry.Category{{Name: entry.CatLegalID, By: entry.ByModel}},
		},
		// Genuine persisted sensitive entry (ByModel on non-work facet) stays isolated in Sensitive[finance].
		"persisted-finance": {
			ID: "persisted-finance", Facet: entry.Persona, Origin: entry.Behavior, Status: entry.Stable,
			Text: "每月按占位计划存一笔作为占位储蓄", Count: 2, Last: "2026-11-24", Tagged: true,
			Categories: []entry.Category{{Name: entry.CatFinance, By: entry.ByModel}},
		},
		// Work-methodology entry with explicit ByUser sensitive tag stays isolated in Sensitive[relationships].
		"work-by-user": {
			ID: "work-by-user", Facet: entry.Interaction, Origin: entry.Behavior, Status: entry.Stable,
			Text: "周末帮邻居修剪院里的月季", Count: 2, Last: "2026-11-24", Tagged: true,
			Categories: []entry.Category{{Name: entry.CatRelationships, By: entry.ByUser}},
		},
	}}

	sum := Build(st, time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC), "zh-Hans")

	sensIDs := map[string]string{}
	for _, sec := range sum.Sensitive {
		for _, pt := range sec.Points {
			sensIDs[pt.ID] = sec.Category
		}
	}
	for _, forbidden := range []string{"released-fp-persona", "released-fp-work", "ops-tools-script", "ops-class-explicit"} {
		if cat, leaked := sensIDs[forbidden]; leaked {
			t.Errorf("entry %s must not enter profile:cat:%s (SSOT / ops_runbook violation)", forbidden, cat)
		}
	}
	if sensIDs["persisted-finance"] != entry.CatFinance {
		t.Errorf("persisted-finance expected in finance, got %+v", sensIDs)
	}
	if sensIDs["work-by-user"] != entry.CatRelationships {
		t.Errorf("work-by-user expected in relationships, got %+v", sensIDs)
	}
}

// v0.4.1: the sensitive sections hold only the user's own records (someone else's money or diet stays on their card),
// the world section leads with the user's own facts and carries at most MaxWorldPeople people lines, one per person,
// and LOW_CONFIDENCE / single one-off persona misreads never reach the profile.
func TestProfileIsolatesOthersAndMisreads(t *testing.T) {
	stable := func(e *entry.Entry) *entry.Entry {
		e.Status, e.Tagged, e.Origin = entry.Stable, true, entry.Behavior
		if e.Count == 0 {
			e.Count = 1
		}
		if e.Last == "" {
			e.Last = "2026-11-20"
		}
		if e.Kinds == nil {
			e.Kinds = []string{"S8"}
		}
		return e
	}
	fin := []entry.Category{{Name: entry.CatFinance, By: entry.ByModel}}
	st := &store.State{
		Entries: map[string]*entry.Entry{},
		Contacts: map[string]*entry.Contact{
			"person:a": {Person: "person:a", Name: "user-a", Score: 900},
			"person:b": {Person: "person:b", Name: "user-b", Score: 500},
			"person:c": {Person: "person:c", Name: "user-c", Score: 400},
			"person:d": {Person: "person:d", Name: "user-d", Score: 300},
		},
	}
	add := func(e *entry.Entry) { st.Entries[e.ID] = stable(e) }
	add(&entry.Entry{ID: "u-fin", Facet: entry.Persona, Grain: entry.Action, Text: "用户把果园本季的化肥开销记进账本", Categories: fin})
	for i, p := range []string{"person:a", "person:b", "person:c", "person:d", "person:a", "person:b", "person:c"} {
		add(&entry.Entry{ID: "p-fin-" + string(rune('a'+i)), Facet: entry.People, Person: p, Part: entry.PartFact, Count: 5,
			Text: "群友自述贷款买房的情况 " + string(rune('a'+i)), Categories: fin})
	}
	add(&entry.Entry{ID: "p-health", Facet: entry.People, Person: "person:b", Part: entry.PartFact, Count: 3, Text: "群友在减肥控制饮食",
		Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}}})
	for i := 0; i < 6; i++ {
		add(&entry.Entry{ID: "p-a-" + string(rune('0'+i)), Facet: entry.People, Person: "person:a", Part: entry.PartFact, Count: 6,
			Text: "负责工程链路第 " + string(rune('0'+i)) + " 段的落地"})
	}
	add(&entry.Entry{ID: "p-b-0", Facet: entry.People, Person: "person:b", Part: entry.PartFact, Count: 4, Text: "负责评测数据维护"})
	add(&entry.Entry{ID: "p-c-0", Facet: entry.People, Person: "person:c", Part: entry.PartFact, Count: 4, Text: "负责值班告警"})
	for i, pair := range [][2]string{{"person:a", "person:b"}, {"person:b", "person:a"}, {"person:a", "person:c"}, {"person:c", "person:a"}} {
		add(&entry.Entry{ID: "w-rel-" + string(rune('0'+i)), Facet: entry.World, Grain: entry.Class, Type: "collaborates_with",
			Subject: pair[0], Predicate: "collaborates_with", Target: pair[1], Count: 15, Text: pair[0] + " 和 " + pair[1] + " 合作"})
	}
	add(&entry.Entry{ID: "w-own-1", Facet: entry.World, Grain: entry.Class, Text: "用户给果园每一垄都挂上品种名牌"})
	add(&entry.Entry{ID: "w-own-2", Facet: entry.World, Grain: entry.Class, Text: "用户把每批果酱的熬制时间记在本子上"})
	add(&entry.Entry{ID: "u-low", Facet: entry.Persona, Grain: entry.Action, Text: "用户那天在果园摔了一跤，回想学骑车的时候",
		Flags: []string{entry.FlagLowConfidence, "standalone"}, Leverage: &entry.Leverage{Reach: entry.ReachOneOff},
		Categories: []entry.Category{{Name: entry.CatEmotion, By: entry.ByModel}}})
	add(&entry.Entry{ID: "u-oneoff", Facet: entry.Persona, Grain: entry.Action, Text: "用户那天把一筐梨临时搬到屋檐下",
		Leverage: &entry.Leverage{Reach: entry.ReachOneOff}})
	add(&entry.Entry{ID: "u-own", Facet: entry.Persona, Grain: entry.Action, Text: "用户每天清晨六点去果园巡查一遍", Count: 4})

	sum := Build(st, time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC), "zh-Hans")

	for _, ssec := range sum.Sensitive {
		for _, pt := range ssec.Points {
			if strings.HasPrefix(pt.ID, "p-") {
				t.Errorf("someone else's record %s in profile:cat:%s", pt.ID, ssec.Category)
			}
		}
	}
	var finance SensitiveSection
	ok := false
	for _, ssec := range sum.Sensitive {
		if ssec.Category == entry.CatFinance {
			finance, ok = ssec, true
		}
	}
	if !ok || len(finance.Points) != 1 || finance.Points[0].ID != "u-fin" {
		t.Fatalf("finance section should hold the user's own record only: %+v", sum.Sensitive)
	}
	world, ok := sum.SectionByFacet(entry.World)
	if !ok || len(world.Points) < 2 || !strings.HasPrefix(world.Points[0].ID, "w-own-") || !strings.HasPrefix(world.Points[1].ID, "w-own-") {
		t.Fatalf("world section should lead with the user's own facts: %+v", world.Points)
	}
	perPerson := map[string]int{}
	people := 0
	for _, pt := range world.Points {
		e := st.Entries[pt.ID]
		if e == nil {
			continue
		}
		var names []string
		switch {
		case e.Facet == entry.People:
			names = []string{e.Person}
		case strings.HasPrefix(e.Subject, "person:"):
			names = []string{e.Subject, e.Target}
		default:
			continue
		}
		people++
		for _, n := range names {
			if perPerson[n]++; perPerson[n] > 1 {
				t.Errorf("person %s holds %d world lines: %+v", n, perPerson[n], world.Points)
			}
		}
	}
	if people > MaxWorldPeople || people == 0 {
		t.Errorf("world people lines = %d, want 1..%d: %+v", people, MaxWorldPeople, world.Points)
	}
	all := sum.Overview + strings.Join(sum.Recent, "")
	for _, sec := range sum.Sections {
		for _, pt := range sec.Points {
			all += pt.ID + pt.Text
		}
	}
	for _, ssec := range sum.Sensitive {
		for _, pt := range ssec.Points {
			all += pt.ID + pt.Text
		}
	}
	for _, bad := range []string{"学骑车", "u-low", "u-oneoff", "临时搬到"} {
		if strings.Contains(all, bad) {
			t.Errorf("misread %q reached the profile", bad)
		}
	}
	if !strings.Contains(all, "u-own") {
		t.Error("the user's own persona entry is missing")
	}
}

// v0.5: Day reflects real generation date (GeneratedAt), never a historical rerun window day (recorded in DataThrough).
func TestV05RefreshDayMatchesGeneratedAtNotRerunWindow(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 11, 30, 14, 20, 0, 0, time.UTC) }
	sum, err := Refresh(context.Background(), sampleState(), dir, Options{
		Lang:      "zh-Hans",
		Day:       "2026-06-15", // historical rerun window day
		Now:       now,
		SkipModel: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Day != "2026-11-30" {
		t.Fatalf("sum.Day = %q, want real generation date 2026-11-30", sum.Day)
	}
	if sum.DataThrough != "2026-06-15" {
		t.Fatalf("sum.DataThrough = %q, want rerun window 2026-06-15", sum.DataThrough)
	}
	if !strings.HasPrefix(sum.GeneratedAt, "2026-11-30T14:20:00Z") {
		t.Fatalf("sum.GeneratedAt = %q", sum.GeneratedAt)
	}
}

// v0.5: IsWorkMethodFacet items coming from any InputProvider (e.g. OverviewBackedProvider) carrying stale
// finance/emotion/health tags or unrelated OriginSpace are cleaned back into general sections.
func TestV05WorkMethodSensitiveCleanupAndDirectHumanRelease(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	prov := mockOverviewProvider{
		items: []CandidateItem{
			{
				ID: "ov-work-fin", Facet: entry.Workflow,
				Text: "整理财务报表或提交数据前先核实原始事实再输出", Last: "2026-11-28",
				Categories: []string{entry.CatFinance}, OriginSpace: "finance",
			},
			{
				ID: "ov-tool-health", Facet: entry.Tools,
				Text: "传感器同步脚本遇到 API 限流时按配额退避重试", Last: "2026-11-28",
				Categories: []string{entry.CatHealth}, OriginSpace: "health",
			},
			{
				ID: "ov-persona-health", Facet: entry.Persona,
				Text: "近期体检提示占位健康事项需要复查", Last: "2026-11-28",
				Categories: []string{entry.CatHealth}, OriginSpace: "health",
			},
		},
	}
	sum := BuildWith(nil, prov, now, "zh-Hans")
	if len(sum.Sensitive) != 1 || sum.Sensitive[0].Category != entry.CatHealth || len(sum.Sensitive[0].Points) != 1 || sum.Sensitive[0].Points[0].ID != "ov-persona-health" {
		t.Fatalf("work-method items leaked into Sensitive: %+v", sum.Sensitive)
	}
	wf, ok := sum.SectionByFacet(entry.Workflow)
	if !ok || len(wf.Points) != 1 || wf.Points[0].ID != "ov-work-fin" {
		t.Fatalf("cleaned workflow rule missing from general workflow section: %+v", wf)
	}
	tools, ok := sum.SectionByFacet(entry.Tools)
	if !ok || len(tools.Points) != 1 || tools.Points[0].ID != "ov-tool-health" {
		t.Fatalf("cleaned tools rule missing from general tools section: %+v", tools)
	}

	// Direct-human S3 self-statement is allowed via entry.IsUntrustedAgentOnly while dispatched task stays blocked.
	st := &store.State{Entries: map[string]*entry.Entry{
		"s3-direct-human": {
			ID: "s3-direct-human", Facet: entry.Persona, Origin: entry.Behavior, Status: entry.Stable,
			Text: "用户注重果园的长期轮作与施肥记录", Count: 3, Last: "2026-11-28", Tagged: true,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Ref: "agents/host-a/ses-1", Day: "2026-11-28",
				Who: entry.WhoSelf, Role: "user", Quote: "我注重果园轮作记录",
				SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
			}},
		},
		"s3-dispatched": {
			ID: "s3-dispatched", Facet: entry.Persona, Origin: entry.Behavior, Status: entry.Stable,
			Text: "用户担任占位组乙的总负责人", Count: 5, Last: "2026-11-28", Tagged: true,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Ref: "agents/host-a/ses-2", Day: "2026-11-28",
				Who: entry.WhoSelf, Role: "user", Quote: "占位模板",
				SessionClass: entry.SessionDispatchedTask, Authority: entry.AuthAutomatedDispatch,
			}},
		},
	}}
	sum2 := Build(st, now, "zh-Hans")
	per, _ := sum2.SectionByFacet(entry.Persona)
	if len(per.Points) != 1 || per.Points[0].ID != "s3-direct-human" {
		t.Fatalf("expected only direct_human S3 entry in persona section, got %+v", per.Points)
	}
}

type seqProfileModel struct {
	resps []string
	calls int
	reqs  []model.Request
}

func (m *seqProfileModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	idx := m.calls
	m.calls++
	m.reqs = append(m.reqs, r)
	if idx < len(m.resps) {
		return model.Response{Text: m.resps[idx]}, nil
	}
	return model.Response{Text: m.resps[len(m.resps)-1]}, nil
}

// v0.5: HasScriptContamination catches stray Cyrillic/foreign bleed in profile synthesis, retries once,
// and falls back to deterministic clean output if contamination persists.
func TestV05ProfileSynthScriptContaminationRetryAndFallback(t *testing.T) {
	now := func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }

	t.Run("retry succeeds with clean Chinese", func(t *testing.T) {
		fm := &seqProfileModel{
			resps: []string{
				`{"overview":"用户偏好在后台整理卡片，不област占用前台。","sections":{"tools":"不在前台整理卡片。"},"recent":[]}`,
				`{"overview":"用户偏好根部先浇并在图书馆后台整理借阅卡片。","sections":{"tools":"借阅卡片统一放到后台整理。"},"recent":[]}`,
			},
		}
		sum, err := Refresh(context.Background(), sampleState(), t.TempDir(), Options{Model: fm, Lang: "zh-Hans", Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if fm.calls != 2 || sum.Mode != ModeModel {
			t.Fatalf("calls=%d mode=%s", fm.calls, sum.Mode)
		}
		if strings.Contains(sum.Overview, "област") || !strings.Contains(sum.Overview, "根部先浇") {
			t.Fatalf("unexpected overview after retry: %q", sum.Overview)
		}
	})

	t.Run("persistent contamination falls back to deterministic", func(t *testing.T) {
		fm := &seqProfileModel{
			resps: []string{
				`{"overview":"用户偏好不област浇叶面。","sections":{"tools":"使用област工具。"},"recent":[]}`,
				`{"overview":"用户偏好不привет浇叶面。","sections":{"tools":"使用привет工具。"},"recent":[]}`,
			},
		}
		sum, err := Refresh(context.Background(), sampleState(), t.TempDir(), Options{Model: fm, Lang: "zh-Hans", Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if fm.calls != 2 || sum.Mode != ModeDeterministic {
			t.Fatalf("expected deterministic fallback after persistent contamination, calls=%d mode=%s", fm.calls, sum.Mode)
		}
		if strings.Contains(sum.Overview, "област") || strings.Contains(sum.Overview, "привет") {
			t.Fatalf("contaminated text leaked into fallback summary: %q", sum.Overview)
		}
	})
}
