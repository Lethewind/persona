package overview

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic fixtures only.

type v05StubModel struct {
	fn func(r model.Request) (any, error)
}

func (m *v05StubModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	ans, err := m.fn(r)
	if err != nil {
		return model.Response{}, err
	}
	b, _ := json.Marshal(ans)
	return model.Response{Text: string(b), Model: "stub-v05"}, nil
}

func v05Runner(m model.Model) *Runner {
	return &Runner{
		M:     m,
		Long:  "stub-long",
		Short: "stub-short",
		Lang:  "zh-Hans",
		Now:   func() time.Time { return time.Date(2026, 11, 25, 4, 0, 0, 0, time.UTC) },
	}
}

// Full-cycle historical bootstrap sharding: short histories (<=84d) keep 1 shard; multi-month histories
// (>84d, e.g. March..November) split chronologically into 84-day shards so Weekly() covers early history
// instead of silently truncating everything older than 84 days.
func TestFullCycleHistoricalBootstrapSharding(t *testing.T) {
	// 1. Short history -> 1 shard.
	stShort := &store.State{
		ActiveDays: []string{"2026-10-01", "2026-11-20"},
		Entries:    map[string]*entry.Entry{},
	}
	if shards := bootstrapShards(stShort, "2026-11-23", ""); len(shards) != 1 {
		t.Fatalf("short history expected 1 shard, got %+v", shards)
	}

	// 2. Long 240-day history (March..November) -> multiple chronological shards covering BOTH March and November.
	mkJudge := func(id, day, proj, text, quote string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Judgement, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: text, Situation: "方案选型", Choice: text, Domain: entry.Work, Count: 2,
			First: day, Last: day, Updated: day + "T00:00:00Z",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: proj}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/p-" + id, Day: day, Who: entry.WhoSelf, Quote: quote,
			}},
		}
	}
	stLong := &store.State{
		ActiveDays: []string{"2026-03-15", "2026-03-25", "2026-04-05", "2026-11-01", "2026-11-10", "2026-11-18"},
		Entries: map[string]*entry.Entry{
			"j-mar-1": mkJudge("j-mar-1", "2026-03-15", "alpha", "先写接口契约再分工实现", "先把接口定死再开发"),
			"j-mar-2": mkJudge("j-mar-2", "2026-03-25", "beta", "先定契约避免并行返工", "先定契约再并行"),
			"j-mar-3": mkJudge("j-mar-3", "2026-04-05", "gamma", "跨模块改动必须先冻结协议", "跨模块先冻结协议"),
			"j-nov-1": mkJudge("j-nov-1", "2026-11-01", "alpha", "上线前必须验证可回滚路径", "上线先看回滚方案"),
			"j-nov-2": mkJudge("j-nov-2", "2026-11-10", "beta", "高风险变更必须保留回滚脚本", "先留回滚脚本"),
			"j-nov-3": mkJudge("j-nov-3", "2026-11-18", "gamma", "发布前先预演失败恢复步骤", "先预演回滚恢复"),
		},
	}

	shards := bootstrapShards(stLong, "2026-11-23", "")
	if len(shards) < 3 {
		t.Fatalf("240-day history expected >=3 bootstrap shards, got %+v", shards)
	}
	if shards[0].from != "2026-03-15" || shards[len(shards)-1].until != "" {
		t.Fatalf("shards should span from earliest day to unbounded end: %+v", shards)
	}

	seenSynthItems := map[string]bool{}
	m := &v05StubModel{fn: func(r model.Request) (any, error) {
		switch r.Step {
		case "overview_synth":
			var in synthInput
			_ = json.Unmarshal([]byte(r.User), &in)
			var ids []string
			for _, it := range in.Items {
				seenSynthItems[it.Text] = true
				ids = append(ids, it.ID)
			}
			return synthOutput{Patterns: []synthProposal{{
				Text:            "综合判断原则：" + in.Items[0].Text,
				Situation:       "方案选型",
				Choice:          in.Items[0].Text,
				DefaultContrast: "直接写代码不先定边界",
				Dimension:       "decision",
				Members:         ids,
				Reason:          "multi-shard bootstrap",
			}}}, nil
		case "overview_counter":
			return counterOutput{}, nil
		case "overview_reconcile":
			return reconcileOutput{}, nil
		default:
			return map[string]any{}, nil
		}
	}}

	ov := newState()
	run, err := v05Runner(m).Weekly(context.Background(), stLong, ov, "2026-W47", "")
	if err != nil {
		t.Fatalf("Weekly failed: %v", err)
	}
	if run.Counts["bootstrap_shards"] < 3 {
		t.Fatalf("expected bootstrap_shards >= 3 in run counts, got %+v", run.Counts)
	}
	if !seenSynthItems["先写接口契约再分工实现"] || !seenSynthItems["上线前必须验证可回滚路径"] {
		t.Fatalf("bootstrap sharding missed either March or November entries; seen=%v", seenSynthItems)
	}
}

// Overview replaces duplicate isS3S4Only checks with Stage 0 entry.IsUntrustedAgentOnly:
// SessionDirectHuman with AuthDirectSelfStatement on SrcAgent IS admitted, while SessionDispatchedTask and
// legacy untagged SrcAgent remain blocked.
func TestOverviewUsesIsUntrustedAgentOnly(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"p-direct-human": {
				ID: "p-direct-human", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
				Text: "偏好先给番茄苗搭架再浇定根水", Domain: entry.Work, Count: 3,
				First: "2026-11-01", Last: "2026-11-18", Updated: "2026-11-18T00:00:00Z",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "alpha"}, {Kind: entry.ScopeProject, Name: "beta"}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAgent, Ref: "agents/m1/s1", Day: "2026-11-01", Who: entry.WhoSelf, Quote: "我习惯先给番茄搭架", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
					{Source: entry.SrcAgent, Ref: "agents/m1/s2", Day: "2026-11-10", Who: entry.WhoSelf, Quote: "先把番茄架搭起来", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
					{Source: entry.SrcAgent, Ref: "agents/m1/s3", Day: "2026-11-18", Who: entry.WhoSelf, Quote: "还是先搭架子再浇水", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
				},
			},
			"p-dispatched": {
				ID: "p-dispatched", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
				Text: "派发任务会话产出的画像噪声", Domain: entry.Work, Count: 3,
				First: "2026-11-01", Last: "2026-11-18", Updated: "2026-11-18T00:00:00Z",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "alpha"}, {Kind: entry.ScopeProject, Name: "beta"}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAgent, Ref: "agents/m1/d1", Day: "2026-11-01", Who: entry.WhoSelf, Quote: "派活任务", SessionClass: entry.SessionDispatchedTask},
					{Source: entry.SrcAgent, Ref: "agents/m1/d2", Day: "2026-11-10", Who: entry.WhoSelf, Quote: "派活任务2", SessionClass: entry.SessionDispatchedTask},
				},
			},
			"p-legacy-s3": {
				ID: "p-legacy-s3", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
				Text: "旧版无分类 S3 画像条目", Domain: entry.Work, Count: 3,
				First: "2026-11-01", Last: "2026-11-18", Updated: "2026-11-18T00:00:00Z",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "alpha"}, {Kind: entry.ScopeProject, Name: "beta"}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAgent, Ref: "agents/m1/old1", Day: "2026-11-01", Who: entry.WhoSelf, Quote: "旧记录1"},
					{Source: entry.SrcAgent, Ref: "agents/m1/old2", Day: "2026-11-10", Who: entry.WhoSelf, Quote: "旧记录2"},
				},
			},
		},
	}

	pc := profileCoreCandidates(st, "")
	pcIDs := make([]string, 0, len(pc))
	for _, c := range pc {
		pcIDs = append(pcIDs, c.e.ID)
	}
	if !slices.Contains(pcIDs, "p-direct-human") {
		t.Fatalf("SessionDirectHuman Persona entry must enter profileCoreCandidates, got %v", pcIDs)
	}
	if slices.Contains(pcIDs, "p-dispatched") || slices.Contains(pcIDs, "p-legacy-s3") {
		t.Fatalf("untrusted dispatched/legacy S3 entries must be excluded from profileCoreCandidates, got %v", pcIDs)
	}

	wc := candidates(st, entry.Persona, "2026-10-01", "", nil)
	wcIDs := make([]string, 0, len(wc))
	for _, c := range wc {
		wcIDs = append(wcIDs, c.e.ID)
	}
	if !slices.Contains(wcIDs, "p-direct-human") || slices.Contains(wcIDs, "p-dispatched") || slices.Contains(wcIDs, "p-legacy-s3") {
		t.Fatalf("candidates() IsUntrustedAgentOnly filter mismatch: got %v", wcIDs)
	}
}

// Guardrail exemption & user-confirmed seeds: pure guardrails enter profile_core, stay exempt from sensitive
// eviction and ops_runbook diversion, and never auto-drift in settle(); user_confirmed seed facts immediately
// feed profile_core without waiting 2 weeks.
func TestOverviewGuardrailExemptionAndConfirmedSeeds(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"g-exempt": {
				ID: "g-exempt", Facet: entry.Interaction, Grain: entry.Class, Type: "guardrail",
				Status: entry.Stable, Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed,
				GuardrailExempt: true, Flags: []string{entry.FlagGuardrailExempt},
				Text: "不要把卷曲发黄的南瓜藤叶误读为缺水缺肥", Domain: entry.Work, Count: 1,
				First: "2026-11-15", Last: "2026-11-15", Updated: "2026-11-15T00:00:00Z",
				Categories: []entry.Category{{Name: entry.CatEmotion, By: entry.ByModel}}, // stale tag must be cleared
				Seed:       &entry.SeedInfo{Source: "notes", ID: "g1", Kind: "guardrail", Confirmed: "2026-11-15", Text: "不要把卷曲发黄的南瓜藤叶误读为缺水缺肥"},
				Evidence:   []entry.Evidence{{Source: "seed", Ref: "seed/notes/g1", Day: "2026-11-15", Who: entry.WhoSelf, Quote: "不要把卷曲发黄的南瓜藤叶误读为缺水缺肥", Authority: entry.AuthUserConfirmedSeed}},
			},
			"f-seed-confirmed": {
				ID: "f-seed-confirmed", Facet: entry.Persona, Grain: entry.Class, Type: "fact",
				Status: entry.Stable, Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed,
				Text: "当前阶段聚焦 B 区果园与自行车修理工坊建设", Domain: entry.Work, Count: 1,
				First: "2026-11-15", Last: "2026-11-15", Updated: "2026-11-15T00:00:00Z",
				Seed:     &entry.SeedInfo{Source: "notes", ID: "f1", Kind: "fact", Confirmed: "2026-11-15", Text: "当前阶段聚焦 B 区果园与自行车修理工坊建设"},
				Evidence: []entry.Evidence{{Source: "seed", Ref: "seed/notes/f1", Day: "2026-11-15", Who: entry.WhoSelf, Quote: "聚焦 B 区果园与自行车修理工坊建设", Authority: entry.AuthUserConfirmedSeed}},
			},
			"c-counter-1": {
				ID: "c-counter-1", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
				Text: "反例1", Last: "2026-11-20", First: "2026-11-20",
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/c1", Day: "2026-11-20", Who: entry.WhoSelf, Quote: "q1"}},
			},
			"c-counter-2": {
				ID: "c-counter-2", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
				Text: "反例2", Last: "2026-11-21", First: "2026-11-21",
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/c2", Day: "2026-11-21", Who: entry.WhoSelf, Quote: "q2"}},
			},
		},
	}

	cands := profileCoreCandidates(st, "")
	var ids []string
	for _, c := range cands {
		ids = append(ids, c.e.ID)
	}
	if !slices.Contains(ids, "g-exempt") || !slices.Contains(ids, "f-seed-confirmed") {
		t.Fatalf("expected guardrail-exempt and confirmed seed fact in profileCoreCandidates, got %v", ids)
	}

	// SyncProfileCore clears stale categories on guardrail-exempt boundary and promotes both to Core.
	m := &v05StubModel{fn: func(r model.Request) (any, error) {
		switch r.Step {
		case "overview_profile_core":
			var in profileCoreInput
			_ = json.Unmarshal([]byte(r.User), &in)
			var items []profileCoreProposal
			for _, it := range in.Items {
				kind := "identity"
				if strings.Contains(it.Text, "误读") {
					kind = "boundary"
				}
				items = append(items, profileCoreProposal{Kind: kind, Text: it.Text, Members: []string{it.ID}, Reason: "confirmed"})
			}
			return profileCoreOutput{Items: items}, nil
		case "overview_reconcile":
			// Even if model tries to reclassify a guardrail-exempt contract to ops_runbook, Reconcile must refuse.
			var in reconcileInput
			_ = json.Unmarshal([]byte(r.User), &in)
			var recs []reconcileReclassify
			for _, p := range in.Patterns {
				recs = append(recs, reconcileReclassify{ID: p.ID, TargetKind: KindOpsRunbook, Reason: "test attempt"})
			}
			return reconcileOutput{Reclassify: recs}, nil
		default:
			return map[string]any{}, nil
		}
	}}

	ov := newState()
	run := &Run{Counts: map[string]int{}}
	touched, err := v05Runner(m).SyncProfileCore(context.Background(), st, ov, run, "", "2026-11-25T00:00:00Z")
	if err != nil || len(touched) != 2 {
		t.Fatalf("SyncProfileCore: touched=%v err=%v", touched, err)
	}
	for _, id := range touched {
		p := ov.Patterns[id]
		if p.Lifecycle != Core || len(p.Categories) != 0 || p.OriginSpace != "" {
			t.Fatalf("profile_core pattern %s should be Core with empty categories: %+v", id, p)
		}
	}

	// Guardrail-exempt contract must NOT be auto-drifted in settle() and must NOT be reclassified to ops_runbook.
	pGuard := &Pattern{
		ID: "ov:guard1", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "不要把卷曲发黄的南瓜藤叶误读为缺水缺肥", EvidenceIDs: []string{"g-exempt"},
	}
	settle(st, pGuard, []string{"c-counter-1", "c-counter-2"}, "", false, "", "2026-11-25", "", true)
	if pGuard.Lifecycle != Core || len(pGuard.Categories) != 0 {
		t.Fatalf("guardrail-exempt pattern must stay Core with clean categories in settle(), got %+v", pGuard)
	}

	ov.Patterns[pGuard.ID] = pGuard
	ov.Patterns["ov:other"] = &Pattern{
		ID: "ov:other", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "熬果酱先撇净浮沫再分装", EvidenceIDs: []string{"f-seed-confirmed"},
	}
	if _, err := v05Runner(m).Reconcile(context.Background(), st, ov, run, "", "2026-11-25T00:00:00Z"); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
	if ov.Patterns[pGuard.ID].Kind != KindContract {
		t.Fatalf("guardrail-exempt contract must NOT be reclassified to ops_runbook, got %s", ov.Patterns[pGuard.ID].Kind)
	}
}

// Script contamination guard: model output containing foreign Cyrillic script ("不област") is rejected across
// overview synthesis / profile_core / contracts and counted in run.Counts["script_contaminated"].
func TestOverviewScriptContaminationGuard(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"p1": {
				ID: "p1", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable, Origin: entry.SelfReport,
				Text: "注重果园土壤与灌溉水渠", Domain: entry.Work, Count: 1,
				First: "2026-11-10", Last: "2026-11-10", Updated: "2026-11-10T00:00:00Z",
				Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-10", Who: entry.WhoSelf, Quote: "注重果园土壤"}},
			},
		},
	}
	m := &v05StubModel{fn: func(r model.Request) (any, error) {
		if r.Step == "overview_profile_core" {
			return profileCoreOutput{Items: []profileCoreProposal{{
				Kind: "identity", Text: "注重果园土壤与不област灌溉水渠", Members: []string{"i1"}, Reason: "dirty",
			}}}, nil
		}
		return map[string]any{}, nil
	}}
	ov := newState()
	run := &Run{Counts: map[string]int{}}
	touched, err := v05Runner(m).SyncProfileCore(context.Background(), st, ov, run, "", "2026-11-25T00:00:00Z")
	if err != nil {
		t.Fatalf("SyncProfileCore err: %v", err)
	}
	if len(touched) != 0 || run.Counts["script_contaminated"] != 1 {
		t.Fatalf("expected contaminated output dropped and counted: touched=%v counts=%+v", touched, run.Counts)
	}
}
