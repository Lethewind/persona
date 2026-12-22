package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

func TestPrecleanUnitsStripsBoilerplateAndMultiSessionTemplates(t *testing.T) {
	tplLine := "请严格按照占位派活模板执行，完成后把工具放回工具棚。"
	units := []Unit{
		{
			Ref: "agents/m1/s1", Entity: srcs.KindAgents, Day: "2026-11-20",
			Lines: []norm.Line{
				{N: 1, Speaker: srcs.SpeakerPersona, Body: "<persona-context>背景</persona-context>\nKeep hub credentials private."},
				{N: 2, Speaker: srcs.SpeakerPersona, Body: tplLine},
				{N: 3, Speaker: norm.Me, Body: "这次先只改占位模块的超时参数"},
			},
		},
		{
			Ref: "agents/m1/s2", Entity: srcs.KindAgents, Day: "2026-11-20",
			Lines: []norm.Line{
				{N: 1, Speaker: srcs.SpeakerPersona, Body: tplLine},
			},
		},
		{
			Ref: "agents/m1/s3", Entity: srcs.KindAgents, Day: "2026-11-20",
			Lines: []norm.Line{
				{N: 1, Speaker: norm.Me, Body: tplLine},
				{N: 2, Speaker: norm.Me, Body: relay.RelayedMark + "别动窗台花盆，先浇水"},
			},
		},
		{
			Ref: "chats/persona-c1", Entity: "chats", Day: "2026-11-20",
			Lines: []norm.Line{
				{N: 1, Speaker: norm.Me, Body: "主对话里的占位要求"},
			},
		},
	}

	got, stats := PrecleanUnits(units, nil)
	if stats.BoilerplateLines != 1 {
		t.Errorf("BoilerplateLines = %d, want 1", stats.BoilerplateLines)
	}
	if stats.TemplateLines != 3 {
		t.Errorf("TemplateLines = %d, want 3", stats.TemplateLines)
	}
	if stats.S3UnitsDropped != 1 {
		t.Errorf("S3UnitsDropped = %d, want 1 (s2 became empty)", stats.S3UnitsDropped)
	}
	if len(got) != 3 {
		t.Fatalf("remaining units = %d, want 3", len(got))
	}
	if len(got[0].Lines) != 1 || got[0].Lines[0].Body != "这次先只改占位模块的超时参数" {
		t.Errorf("s1 lines = %+v", got[0].Lines)
	}
	if len(got[1].Lines) != 1 || got[1].Lines[0].Body != relay.RelayedMark+"别动窗台花盆，先浇水" {
		t.Errorf("s3 lines = %+v", got[1].Lines)
	}
}

func TestS3ScopingAllowsToolsAndWhoSelfInteractionJudgementOnly(t *testing.T) {
	c := &Curator{Cfg: Config{Language: "zh-Hans"}}
	u := &Unit{
		Ref:    "agents/m1/s1",
		Entity: srcs.KindAgents,
		Meta:   kbsrc.Meta{Kind: "agent", Name: "agent-s1"},
		Day:    "2026-11-20",
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "在占位厨房里别自动装盘，先给我看成品"},
			{N: 2, Speaker: srcs.SpeakerAgent, Body: "工具 host-a 烤面包需要先预热烤箱"},
		},
		Who: map[int]string{1: entry.WhoSelf},
	}
	w := &verify.Window{Chat: u.Ref, Day: u.Day, Kind: "agent", All: map[int]norm.Line{1: u.Lines[0], 2: u.Lines[1]}, Shown: map[int]bool{1: true, 2: true}}

	// Workflow, Persona, People are disallowed from S3.
	for _, facet := range []string{string(entry.Workflow), string(entry.Persona), string(entry.People)} {
		r := c.checkObservation(w, u, nil, triage.TierOwn, schema.Observation{
			Facet: facet, Text: "用户在占位厨房里习惯先看成品", Domain: entry.Work, Confidence: "high",
			Choice: "先看成品", Evidence: []schema.Evidence{{N: 1, Quote: "先给我看成品"}},
			Impact: schema.ObsImpact{Moment: "dispatch", Action: "先展示成品再装盘", Object: "占位厨房"},
		})
		if r.rej != obsFacetNotAllowed {
			t.Errorf("S3 facet %s: rej = %q, want %q", facet, r.rej, obsFacetNotAllowed)
		}
	}

	// Tools from agent report is allowed.
	rTool := c.checkObservation(w, u, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Tools), Object: "host-a", Text: "在 host-a 上烤面包需要先预热烤箱",
		Domain: entry.Work, Confidence: "high", Evidence: []schema.Evidence{{N: 2, Quote: "工具 host-a 烤面包需要先预热烤箱"}},
		Impact: schema.ObsImpact{Moment: "use_object", Action: "烤面包前预热烤箱", Object: "host-a"},
	})
	if rTool.rej != "" {
		t.Errorf("S3 tools rejected: %q", rTool.rej)
	}

	// Interaction from WhoSelf is allowed.
	rInt := c.checkObservation(w, u, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Interaction), Text: "在占位厨房里不要自动装盘，先给用户看成品",
		Situation: "占位厨房菜品做好", Choice: "先给用户看成品再装盘", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 1, Quote: "在占位厨房里别自动装盘，先给我看成品"}},
		Impact:   schema.ObsImpact{Moment: "dispatch", Action: "装盘前先展示成品", Object: "占位厨房"},
	})
	if rInt.rej != "" {
		t.Errorf("S3 WhoSelf interaction rejected: %q", rInt.rej)
	}

	// Interaction from agent line (not WhoSelf) is rejected.
	rAgentInt := c.checkObservation(w, u, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Interaction), Text: "在 host-a 上烤面包前预热烤箱",
		Situation: "烤面包", Choice: "先预热烤箱", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 2, Quote: "工具 host-a 烤面包需要先预热烤箱"}},
		Impact:   schema.ObsImpact{Moment: "dispatch", Action: "先把烤箱预热好", Object: "host-a"},
	})
	if rAgentInt.rej == "" {
		t.Errorf("S3 non-WhoSelf interaction should be rejected")
	}

	_ = store.State{}
}

func TestPrecleanStripsCronAndScheduledPrompts(t *testing.T) {
	units := []Unit{
		{
			Ref: "chats/persona-cron-1", Entity: "chats", Day: "2026-11-20",
			Meta: kbsrc.Meta{Kind: "scheduled", Name: "每日用量导出"},
			Lines: []norm.Line{
				{N: 1, Speaker: norm.Me, Body: "每日导出用量数据：先采集再校验，把摘要文本发给用户"},
			},
		},
		{
			Ref: "chats/persona-mixed", Entity: "chats", Day: "2026-11-20",
			Meta: kbsrc.Meta{Kind: "assistant", Name: "主对话"},
			Lines: []norm.Line{
				{N: 1, Speaker: norm.Me, Body: "每日导出用量数据：先采集再校验，把摘要文本发给用户"},
				{N: 2, Speaker: norm.Me, Body: "0 8 * * * 执行定时巡检脚本，无异常则静默"},
				{N: 3, Speaker: norm.Me, Body: "帮我把这篇设计文档的摘要发给我看看"},
			},
		},
		{
			Ref: "agents/m1/s-cron", Entity: srcs.KindAgents, Day: "2026-11-20",
			Lines: []norm.Line{
				{N: 1, Speaker: srcs.SpeakerPersona, Body: "定时任务触发：批量巡检全部仓库并把结果推送给用户"},
			},
		},
	}

	got, stats := PrecleanUnits(units, nil)
	if stats.CronUnitsDropped != 2 {
		t.Errorf("CronUnitsDropped = %d, want 2", stats.CronUnitsDropped)
	}
	if stats.CronLines != 4 {
		t.Errorf("CronLines = %d, want 4", stats.CronLines)
	}
	if len(got) != 1 || got[0].Ref != "chats/persona-mixed" {
		t.Fatalf("remaining units = %+v, want only chats/persona-mixed", got)
	}
	if len(got[0].Lines) != 1 || got[0].Lines[0].Body != "帮我把这篇设计文档的摘要发给我看看" {
		t.Errorf("human line should survive cron preclean: %+v", got[0].Lines)
	}
}

func TestS3S4AuthorityAndCronObserveGates(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	// 1. S3 AI supervisor self-description must be rejected from persona.
	uS3 := &Unit{
		Ref: "agents/m1/sup-1", Entity: srcs.KindAgents,
		Meta: kbsrc.Meta{Kind: "agent", Name: "supervisor-session"}, Day: "2026-11-20",
		Lines: []norm.Line{
			{N: 1, Speaker: srcs.SpeakerAgent, Body: "我担任占位岗位甲和占位组乙统筹，负责排班与清点。"},
			{N: 2, Speaker: norm.Me, Body: "我看看今天的浇水表"},
			{N: 3, Speaker: norm.Me, Body: "别再把食谱卡写进园艺手册，改放到厨房抽屉里"},
			{N: 4, Speaker: norm.Me, Body: relay.RelayedMark + "别再把食谱卡写进园艺手册"},
		},
		Who: map[int]string{2: entry.WhoSelf, 3: entry.WhoSelf, 4: entry.WhoSelf},
	}
	wS3 := &verify.Window{
		Chat: uS3.Ref, Day: uS3.Day, Kind: "agent",
		All:   map[int]norm.Line{1: uS3.Lines[0], 2: uS3.Lines[1], 3: uS3.Lines[2], 4: uS3.Lines[3]},
		Shown: map[int]bool{1: true, 2: true, 3: true, 4: true},
	}
	rSup := c.checkObservation(wS3, uS3, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Persona), Type: "role", Text: "用户担任占位岗位甲与占位组乙统筹",
		Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 1, Quote: "担任占位岗位甲和占位组乙统筹"}},
		Impact:   schema.ObsImpact{Moment: "every_turn", Action: "以占位岗位甲视角安排排班"},
	})
	if rSup.rej != obsFacetNotAllowed {
		t.Errorf("S3 supervisor self-description to persona: rej = %q, want %q", rSup.rej, obsFacetNotAllowed)
	}

	// 2. S3 ordinary judgement (not direct user correction) is rejected; direct WhoSelf correction is allowed.
	rOrdJ := c.checkObservation(wS3, uS3, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Judgement), Type: "review", Text: "用户倾向先看今天浇水表",
		Situation: "安排浇水", Choice: "先看今天浇水表", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 2, Quote: "我看看今天的浇水表"}},
		Impact:   schema.ObsImpact{Moment: "ask_user", Action: "先给今天浇水表"},
	})
	if rOrdJ.rej != obsFacetNotAllowed {
		t.Errorf("S3 non-correction judgement: rej = %q, want %q", rOrdJ.rej, obsFacetNotAllowed)
	}
	rRelayedJ := c.checkObservation(wS3, uS3, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Judgement), Type: "correction", Text: "食谱卡放到厨房抽屉里而不是园艺手册",
		Situation: "收纳食谱卡", Choice: "放到厨房抽屉里", Rejected: "写进园艺手册", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 4, Quote: "别再把食谱卡写进园艺手册"}},
		Impact:   schema.ObsImpact{Moment: "dispatch", Action: "按抽屉分类收纳", Object: "食谱卡"},
	})
	if rRelayedJ.rej != obsFacetNotAllowed {
		t.Errorf("S3 relayed judgement must be rejected: rej = %q, want %q", rRelayedJ.rej, obsFacetNotAllowed)
	}
	rCorrJ := c.checkObservation(wS3, uS3, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Judgement), Type: "correction", Text: "食谱卡放到厨房抽屉里而不是园艺手册",
		Situation: "收纳食谱卡", Choice: "放到厨房抽屉里", Rejected: "写进园艺手册", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 3, Quote: "别再把食谱卡写进园艺手册，改放到厨房抽屉里"}},
		Impact:   schema.ObsImpact{Moment: "dispatch", Action: "按抽屉分类收纳", Object: "食谱卡"},
	})
	if rCorrJ.rej != "" {
		t.Errorf("S3 direct WhoSelf correction judgement should pass, got rej=%q", rCorrJ.rej)
	}

	// 3. Cron export script is blocked from writing workflow even if checkObservation is called directly.
	uCron := &Unit{
		Ref: "chats/persona-export", Entity: "chats",
		Meta: kbsrc.Meta{Kind: "assistant", Name: "用量导出"}, Day: "2026-11-20",
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "每日导出用量数据：先采集再校验，把摘要文本发给用户"},
		},
		Who: map[int]string{1: entry.WhoSelf},
	}
	wCron := &verify.Window{Chat: uCron.Ref, Day: uCron.Day, Kind: "assistant", All: map[int]norm.Line{1: uCron.Lines[0]}, Shown: map[int]bool{1: true}}
	rCron := c.checkObservation(wCron, uCron, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Workflow), Type: "export", Text: "每日导出用量数据先采集再校验并把摘要发给用户",
		Situation: "每日用量导出", Choice: "先采集再校验把摘要发给用户", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 1, Quote: "每日导出用量数据：先采集再校验，把摘要文本发给用户"}},
		Impact:   schema.ObsImpact{Moment: "task_start", Action: "按采集校验流程执行", Object: "用量导出"},
	})
	if rCron.rej != obsCronPrompt {
		t.Errorf("cron script to workflow: rej = %q, want %q", rCron.rej, obsCronPrompt)
	}

	// 4. Curator.Observe hard guard rejects pure S3/S4 entries for persona and workflow.
	c.St.Lock()
	defer c.St.Unlock()
	if id := c.Observe(&entry.Entry{
		Facet: entry.Persona, Text: "用户担任占位岗位甲",
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/m1/s1", Day: "2026-11-20", Quote: "担任占位岗位甲"}},
	}, "test"); id != "" {
		t.Errorf("Observe accepted S3-only persona entry: %q", id)
	}
	if id := c.Observe(&entry.Entry{
		Facet: entry.Workflow, Text: "自动化巡检步骤",
		Evidence: []entry.Evidence{{Source: entry.SrcTools, Ref: "segments/s1", Day: "2026-11-20", Quote: "先采集再校验"}},
	}, "test"); id != "" {
		t.Errorf("Observe accepted S4-only workflow entry: %q", id)
	}
}

// Verify S3 authority stratification via SessionClass and entry.IsUntrustedAgentOnly.
func TestV05S3AuthorityStratificationAndMetaDevIsolation(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")

	// 1. SessionDirectHuman S3 session (interactive reflection, no ByPersona, no file edits/builds):
	// allows direct user self-statements/corrections into Persona/Workflow/Judgement, while blocking Agent's own words.
	uDirect := &Unit{
		Ref:    "agents/m1/s-reflect",
		Entity: srcs.KindAgents,
		Meta:   kbsrc.Meta{Kind: "agent", Name: "reflection-chat", Tags: []string{"workspace:notes-hub"}},
		Day:    "2026-11-20",
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "我最近正在把自家后院从草坪往菜园方向改造，翻地时总是先清掉碎石和杂草。"},
			{N: 2, Speaker: srcs.SpeakerAgent, Body: "我担任占位岗位乙，负责安排各小组的下午点心。"},
			{N: 3, Speaker: norm.Me, Body: "种重要的果树苗时，我会先在坑底铺一层腐熟的底肥，而不是直接把树苗埋进生土。"},
		},
		Who: map[int]string{1: entry.WhoSelf, 3: entry.WhoSelf},
	}
	if cls := ClassifyUnitSession(*uDirect, nil); cls != entry.SessionDirectHuman {
		t.Fatalf("uDirect SessionClass = %q, want %q", cls, entry.SessionDirectHuman)
	}
	wDirect := &verify.Window{
		Chat:  uDirect.Ref,
		Day:   uDirect.Day,
		Kind:  "agent",
		All:   map[int]norm.Line{1: uDirect.Lines[0], 2: uDirect.Lines[1], 3: uDirect.Lines[2]},
		Shown: map[int]bool{1: true, 2: true, 3: true},
	}

	rPersona := c.checkObservation(wDirect, uDirect, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Persona), Type: "role", Text: "用户正在把自家后院从草坪往菜园方向改造",
		Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 1, Quote: "把自家后院从草坪往菜园方向改造"}},
		Impact:   schema.ObsImpact{Moment: "every_turn", Action: "给园艺建议时兼顾菜园改造进度"},
	})
	if rPersona.rej != "" || rPersona.e == nil {
		t.Fatalf("SessionDirectHuman S3 Persona should pass, got rej=%q", rPersona.rej)
	}
	if len(rPersona.e.Evidence) != 1 || rPersona.e.Evidence[0].SessionClass != entry.SessionDirectHuman ||
		rPersona.e.Evidence[0].Authority != entry.AuthDirectSelfStatement || rPersona.e.Evidence[0].Workspace != "notes-hub" {
		t.Errorf("SessionDirectHuman Persona evidence provenance mismatch: %+v", rPersona.e.Evidence)
	}
	if entry.IsUntrustedAgentOnly(rPersona.e) {
		t.Error("SessionDirectHuman Persona entry must NOT be flagged IsUntrustedAgentOnly")
	}

	rWorkflow := c.checkObservation(wDirect, uDirect, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Workflow), Type: "review", Text: "种重要的果树苗时先在坑底铺腐熟底肥再栽",
		Situation: "种重要的果树苗", Choice: "先在坑底铺腐熟底肥再栽", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 3, Quote: "先在坑底铺一层腐熟的底肥，而不是直接把树苗埋进生土"}},
		Impact:   schema.ObsImpact{Moment: "task_start", Action: "栽果树苗前先备好腐熟底肥", Object: "果树苗栽种"},
	})
	if rWorkflow.rej != "" || rWorkflow.e == nil {
		t.Fatalf("SessionDirectHuman S3 Workflow should pass, got rej=%q", rWorkflow.rej)
	}

	rJudge := c.checkObservation(wDirect, uDirect, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Judgement), Type: "review", Text: "栽果树苗时优先在坑底铺底肥，而不是直接埋进生土",
		Situation: "准备栽果树苗", Choice: "先在坑底铺腐熟底肥", Rejected: "直接埋进生土", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 3, Quote: "先在坑底铺一层腐熟的底肥，而不是直接把树苗埋进生土"}},
		Impact:   schema.ObsImpact{Moment: "ask_user", Action: "栽树前先提醒备好底肥"},
	})
	if rJudge.rej != "" || rJudge.e == nil {
		t.Fatalf("SessionDirectHuman S3 Judgement should pass, got rej=%q", rJudge.rej)
	}

	// Agent's own hallucinated role line in SessionDirectHuman is still rejected from Persona.
	rAgentRole := c.checkObservation(wDirect, uDirect, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Persona), Type: "role", Text: "用户担任占位岗位乙",
		Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 2, Quote: "担任占位岗位乙"}},
		Impact:   schema.ObsImpact{Moment: "every_turn", Action: "以占位岗位乙身份安排点心"},
	})
	if rAgentRole.rej == "" {
		t.Error("Agent line in SessionDirectHuman must never write Persona")
	}

	// Observe() accepts SessionDirectHuman S3 entries cleanly.
	c.St.Lock()
	if id := c.Observe(rPersona.e, "test"); id == "" {
		t.Error("Observe must accept SessionDirectHuman S3 Persona entry")
	}
	if id := c.Observe(rWorkflow.e, "test"); id == "" {
		t.Error("Observe must accept SessionDirectHuman S3 Workflow entry")
	}
	if id := c.Observe(rJudge.e, "test"); id == "" {
		t.Error("Observe must accept SessionDirectHuman S3 Judgement entry")
	}
	c.St.Unlock()

	// 2. SessionDispatchedTask (ByPersona) 100% blocks supervisor hallucination into Persona/Workflow/Judgement.
	uDisp := &Unit{
		Ref:    "agents/m1/s-dispatched",
		Entity: srcs.KindAgents,
		Meta:   kbsrc.Meta{Kind: "agent", Name: "task-worker", Tags: []string{"by_persona"}},
		Day:    "2026-11-20",
		Lines: []norm.Line{
			{N: 1, Speaker: srcs.SpeakerPersona, Body: "执行占位任务：去图书馆还书后回个话"},
			{N: 2, Speaker: norm.Me, Body: "我负责占位组乙的浇花排班，别再跳过检查直接出门"},
		},
		Who: map[int]string{2: entry.WhoSelf},
	}
	if cls := ClassifyUnitSession(*uDisp, nil); cls != entry.SessionDispatchedTask {
		t.Fatalf("uDisp SessionClass = %q, want %q", cls, entry.SessionDispatchedTask)
	}
	wDisp := &verify.Window{Chat: uDisp.Ref, Day: uDisp.Day, Kind: "agent", All: map[int]norm.Line{1: uDisp.Lines[0], 2: uDisp.Lines[1]}, Shown: map[int]bool{1: true, 2: true}}
	for _, facet := range []string{string(entry.Persona), string(entry.Workflow), string(entry.Judgement)} {
		r := c.checkObservation(wDisp, uDisp, nil, triage.TierOwn, schema.Observation{
			Facet: facet, Type: "role", Text: "用户负责占位组乙的浇花排班", Situation: "出门", Choice: "先检查再出门",
			Domain: entry.Work, Confidence: "high",
			Evidence: []schema.Evidence{{N: 2, Quote: "我负责占位组乙的浇花排班"}},
			Impact:   schema.ObsImpact{Moment: "dispatch", Action: "出门前先做检查", Object: "浇花排班"},
		})
		if r.rej != obsFacetNotAllowed {
			t.Errorf("SessionDispatchedTask facet %s: rej = %q, want %q", facet, r.rej, obsFacetNotAllowed)
		}
	}
	// Direct non-relayed user correction in SessionDispatchedTask is still allowed into Interaction.
	rDispInt := c.checkObservation(wDisp, uDisp, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Interaction), Type: "correction", Text: "不要跳过检查门窗直接出门",
		Situation: "准备出门", Choice: "先检查门窗再出门", Rejected: "跳过检查直接出门",
		Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 2, Quote: "别再跳过检查直接出门"}},
		Impact:   schema.ObsImpact{Moment: "dispatch", Action: "出门前必须检查门窗", Object: "出门检查"},
	})
	if rDispInt.rej != "" {
		t.Errorf("SessionDispatchedTask direct correction into Interaction should pass, got %q", rDispInt.rej)
	}

	// 3. SessionMetaDev (editing prompts/SKILL.md with >=3 tool calls) blocks software-spec bleed.
	uMeta := &Unit{
		Ref:    "agents/m1/s-metadev",
		Entity: srcs.KindAgents,
		Meta:   kbsrc.Meta{Kind: "agent", Name: "extension-dev"},
		Day:    "2026-11-20",
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "修改 prompts/daily.md 和 persona-extension.json，让示例用 send_message 发占位问候"},
			{N: 2, Speaker: srcs.SpeakerWork, Body: "5 次工具调用（Edit、Read），改了 prompts/daily.md、persona-extension.json [seq 2-8]"},
			{N: 3, Speaker: norm.Me, Body: "别再在 prompts/daily.md 里漏掉 schema 字段了"},
		},
		Who: map[int]string{1: entry.WhoSelf, 3: entry.WhoSelf},
	}
	if cls := ClassifyUnitSession(*uMeta, nil); cls != entry.SessionMetaDev {
		t.Fatalf("uMeta SessionClass = %q, want %q", cls, entry.SessionMetaDev)
	}
	wMeta := &verify.Window{Chat: uMeta.Ref, Day: uMeta.Day, Kind: "agent", All: map[int]norm.Line{1: uMeta.Lines[0], 2: uMeta.Lines[1], 3: uMeta.Lines[2]}, Shown: map[int]bool{1: true, 2: true, 3: true}}
	rMetaWf := c.checkObservation(wMeta, uMeta, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Workflow), Type: "report", Text: "使用 send_message 发占位问候",
		Situation: "示例问候", Choice: "调用 send_message 发问候", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 1, Quote: "用 send_message 发占位问候"}},
		Impact:   schema.ObsImpact{Moment: "report", Action: "调用 send_message 发占位问候"},
	})
	if rMetaWf.rej != obsFacetNotAllowed {
		t.Errorf("SessionMetaDev software spec to Workflow: rej = %q, want %q", rMetaWf.rej, obsFacetNotAllowed)
	}
	rMetaSpecInt := c.checkObservation(wMeta, uMeta, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Interaction), Type: "correction", Text: "修改 prompts/daily.md 时不能漏掉 schema 字段",
		Situation: "修改 prompts/daily.md", Choice: "同步检查 schema 字段", Domain: entry.Work, Confidence: "high",
		Evidence: []schema.Evidence{{N: 3, Quote: "别再在 prompts/daily.md 里漏掉 schema 字段了"}},
		Impact:   schema.ObsImpact{Moment: "dispatch", Action: "同步检查 schema 字段", Object: "prompts"},
	})
	if rMetaSpecInt.rej != obsFacetNotAllowed {
		t.Errorf("SessionMetaDev software spec to Interaction: rej = %q, want %q", rMetaSpecInt.rej, obsFacetNotAllowed)
	}
	// Explicit daily/20 is_software_spec=true is dropped from non-Tools facets even in direct_human sessions.
	rSpecFlag := c.checkObservation(wDirect, uDirect, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Workflow), Type: "spec", Text: "系统任务流按配置模板调度",
		Situation: "任务调度", Choice: "按模板调度", Domain: entry.Work, Confidence: "high",
		IsSoftwareSpec: true,
		Evidence:       []schema.Evidence{{N: 1, Quote: "把自家后院从草坪往菜园方向改造"}},
		Impact:         schema.ObsImpact{Moment: "dispatch", Action: "按模板执行", Object: "系统"},
	})
	if rSpecFlag.rej != obsFacetNotAllowed {
		t.Errorf("is_software_spec=true should be rejected with %q, got %q", obsFacetNotAllowed, rSpecFlag.rej)
	}

	// Observe() directly rejects SessionDispatchedTask and SessionMetaDev for Persona/Workflow/Judgement.
	c.St.Lock()
	defer c.St.Unlock()
	if id := c.Observe(&entry.Entry{
		Facet: entry.Persona, Text: "用户担任占位岗位甲",
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, SessionClass: entry.SessionDispatchedTask, Authority: entry.AuthDirectSelfStatement, Who: entry.WhoSelf, Role: "user", Quote: "占位岗位甲"}},
	}, "test"); id != "" {
		t.Errorf("Observe must reject SessionDispatchedTask Persona, got %q", id)
	}
	if id := c.Observe(&entry.Entry{
		Facet: entry.Workflow, Text: "调用 send_message 同步规格",
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, SessionClass: entry.SessionMetaDev, Authority: entry.AuthDirectSelfStatement, Who: entry.WhoSelf, Role: "user", Quote: "send_message"}},
	}, "test"); id != "" {
		t.Errorf("Observe must reject SessionMetaDev Workflow, got %q", id)
	}
}

// Verify PrecleanUnits strips supervisor conversation_send forwarding templates and patrol prompts.
func TestPrecleanStripsSupervisorForwardTemplates(t *testing.T) {
	units := []Unit{
		{
			Ref: "chats/persona-sup-1", Entity: "chats", Day: "2026-11-29",
			Meta: kbsrc.Meta{Kind: "assistant", Name: "占位助手丙"},
			Lines: []norm.Line{
				{N: 1, Speaker: norm.Me, Body: "[conversation_send] 来自占位岗位丙转发：请同步最新烘焙进度"},
				{N: 2, Speaker: norm.Me, Body: "【定时巡检】每小时检查服务连通性并汇总"},
				{N: 3, Speaker: norm.Me, Body: "这个方案先按两个阶段拆开推进，第一步只改接口层"},
			},
		},
	}
	got, stats := PrecleanUnits(units, nil)
	if stats.SupervisorForwardLines != 2 {
		t.Errorf("SupervisorForwardLines = %d, want 2", stats.SupervisorForwardLines)
	}
	if len(got) != 1 || len(got[0].Lines) != 1 || got[0].Lines[0].N != 3 {
		t.Fatalf("expected only direct human line to survive: %+v", got)
	}
}

// observe.go overrides false non-work modelCat labels (fiction relationships, sensor API quota)
// and exempts pure GuardrailExempt entries from sensitive categorization.
func TestObserveV05SensitivityOverridesAndGuardrailExempt(t *testing.T) {
	if cats, ok := categoriesForFacet(entry.Persona, entry.SensFamily, "动漫角色设定：主角身高 178cm，设定中母亲早逝"); !ok || len(cats) != 0 {
		t.Errorf("fictional character modelCat=family should be cleared, got %v (ok=%v)", cats, ok)
	}
	if cats, ok := categoriesForFacet(entry.World, entry.CatHealth, "占位穿戴传感器同步脚本拉取心率读数时触发 API 配额限流接口报错"); !ok || len(cats) != 0 {
		t.Errorf("health-device API quota modelCat=health should be cleared, got %v (ok=%v)", cats, ok)
	}
	if cats, ok := categoriesForFacet(entry.Persona, entry.CatHealth, "用户业余喜欢修理旧自行车"); !ok || len(cats) != 0 {
		t.Errorf("non-medical hobby modelCat=health should be cleared, got %v (ok=%v)", cats, ok)
	}
	if cats, ok := categoriesForFacet(entry.Persona, entry.CatHealth, "用户近期体检提示占位健康事项甲异常"); !ok || len(cats) != 1 || cats[0] != entry.CatHealth {
		t.Errorf("genuine health payload should stay health, got %v (ok=%v)", cats, ok)
	}

	c, _ := newCurator(t, nil, "shadow")
	u := &Unit{
		Ref: "chats/persona-1", Entity: "chats", Day: "2026-11-29",
		Meta: kbsrc.Meta{Kind: "assistant", Name: "主对话", Space: "health"},
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "记住以后看到月季叶片发黄时不要把缺铁误读成缺水或虫害"},
		},
		Who: map[int]string{1: entry.WhoSelf},
	}
	w := &verify.Window{Chat: u.Ref, Day: u.Day, Kind: "assistant", All: map[int]norm.Line{1: u.Lines[0]}, Shown: map[int]bool{1: true}}
	r := c.checkObservation(w, u, nil, triage.TierOwn, schema.Observation{
		Facet: string(entry.Interaction), Type: entry.LedgerKindGuardrail,
		Text:      "看到月季叶片发黄时不要把缺铁误读为缺水或虫害",
		Situation: "月季叶片发黄", Choice: "按缺铁处理，不臆测缺水",
		Domain: entry.Work, Sensitive: entry.SensEmotion, Confidence: "high", Durable: true,
		GuardrailExempt: true, LedgerRef: "lg-0123456789",
		Evidence: []schema.Evidence{{N: 1, Quote: "不要把缺铁误读成缺水或虫害"}},
		Impact:   schema.ObsImpact{Moment: "every_turn", Action: "看到黄叶先补铁肥，不盲目加浇水"},
	})
	if r.rej != "" || r.e == nil {
		t.Fatalf("guardrail observation rejected: %q", r.rej)
	}
	if !r.e.GuardrailExempt || r.e.LedgerRef != "lg-0123456789" || r.e.IsSensitive() || r.e.OriginSpace != "" || r.e.Clock != entry.ClockGuardrail || r.e.MemoryClass != entry.ClassUniversalContract {
		t.Fatalf("guardrail entry should be exempt, general, linked to ledger_ref, ClockGuardrail, universal_contract: %+v", r.e)
	}

	// Script contamination check in wordingCheck rejects Cyrillic bleed in zh-Hans output.
	contaminated := "用户在菜园按地块轮作不област并先翻整东侧"
	if rej := wordingCheck(map[string]*string{"text": &contaminated}, "zh-Hans", nil); rej != obsLanguage {
		t.Errorf("Cyrillic script contamination should fail wordingCheck with %q, got %q", obsLanguage, rej)
	}
}
