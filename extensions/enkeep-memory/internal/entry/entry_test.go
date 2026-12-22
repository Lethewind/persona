package entry

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/opsterms"
)

func TestIsTrueUserOwned(t *testing.T) {
	cases := []struct {
		name string
		e    *Entry
		want bool
	}{
		{"nil", nil, false},
		{"self_report", &Entry{Origin: SelfReport}, true},
		{"onboarding", &Entry{Origin: FromOnboarding}, true},
		{"pinned", &Entry{Origin: Behavior, Pinned: true}, true},
		{"user_edit", &Entry{Origin: Behavior, User: &UserEdit{Text: "user revised rule"}}, true},
		{"blank_user_edit", &Entry{Origin: Behavior, User: &UserEdit{Text: "   "}}, false},
		{"s6_assistant_note", &Entry{Origin: OriginAssistantNote, Status: Stable}, false},
		{"s6_legacy_handwritten", &Entry{Origin: Handwritten, Status: Stable}, false},
		{"behavior", &Entry{Origin: Behavior, Status: Stable}, false},
		{"seed", &Entry{Origin: Seed, Status: Stable}, false},
		{"s6_with_explicit_pin", &Entry{Origin: OriginAssistantNote, Pinned: true}, true},
		{"s6_with_user_edit", &Entry{Origin: OriginAssistantNote, User: &UserEdit{Text: "edited by user"}}, true},
	}
	for _, tc := range cases {
		if got := IsTrueUserOwned(tc.e); got != tc.want {
			t.Errorf("%s: IsTrueUserOwned = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestClassifyOpsRunbook(t *testing.T) {
	opsCases := []struct {
		name string
		e    *Entry
	}{
		{"tools_facet", &Entry{Facet: Tools, Text: "use jump host"}},
		{"explicit_class", &Entry{Facet: Interaction, MemoryClass: ClassOpsRunbook, Text: "any text"}},
		{"object_scope", &Entry{Facet: Interaction, Scopes: []Scope{{Kind: ScopeObject, Name: "host-a"}}, Text: "prefer alias"}},
		{"host_cli", &Entry{Facet: Interaction, Text: "占位示例：在 host-a 上跑 go test"}},
		{"agent_engine", &Entry{Facet: Interaction, Text: "占位示例里提到 Codex 和 Claude Code"}},
		{"vps_deployment", &Entry{Facet: Workflow, Text: "把 web 服务部署到 VPS 上"}},
		{"cdn_key", &Entry{Facet: Interaction, Text: "在 CDN 后台不要点击轮换密钥"}},
		{"cli_git_pr", &Entry{Facet: Workflow, Text: "占位示例：gh pr list 对照 origin/main"}},
		{"merge_script", &Entry{Facet: Workflow, Text: "图书目录先存草稿，核对后再用合并脚本归档"}},
		{"draft_pr_squash_en", &Entry{Facet: Interaction, Text: "Placeholder example that mentions a squash merge"}},
		{"quota_routing", &Entry{Facet: Interaction, Text: "占位示例：触发 API 限流时按规则退避或分流"}},
	}
	for _, tc := range opsCases {
		if !ClassifyOpsRunbook(tc.e) {
			t.Errorf("ops case %s: ClassifyOpsRunbook = false, want true (%+v)", tc.name, tc.e)
		}
	}

	universalCases := []struct {
		name string
		e    *Entry
	}{
		{"nil", nil},
		{"verify_first", &Entry{Facet: Interaction, Text: "给盆栽换土前先看根系，不要直接拔出"}},
		{"context_split", &Entry{Facet: Judgement, Text: "晴天直接在院子里晾被子，阴天先挪进玻璃棚"}},
		{"concise_summary", &Entry{Facet: Interaction, Text: "整理菜谱卡片时先写一句主料，不要抄大段做法"}},
		{"plain_language", &Entry{Facet: Interaction, Text: "用粗麻绳把番茄藤绑上竹竿，不要只绕一圈细线"}},
		{"model_tier_principle", &Entry{Facet: Judgement, Text: "果酱装罐前先把玻璃瓶放进沸水里烫一遍"}},
		{"world_fact_not_ops", &Entry{Facet: World, Text: "占位社区的 host-a 旁边有一家面包房"}},
		{"people_not_ops", &Entry{Facet: People, Text: "同事负责维护 docker 镜像"}},
		{"routine_export_methodology", &Entry{Facet: Interaction, Text: "要的是每季轮换的种植表，而不是一次性清单"}},
		// Tightened universal_contract cases (must NOT be misclassified as ops_runbook):
		{"progress_reporting_general", &Entry{Facet: Interaction, Text: "占位示例：花园浇水的定时任务中定期查看水压，不让苗床积水"}},
		{"authorized_execution_general", &Entry{Facet: Interaction, Text: "占位示例：果园采摘遇到能自行清理的落枝就顺手捡走再继续"}},
		{"pr_review_goal_general", &Entry{Facet: Workflow, Text: "占位示例：审查合并 PR 时核对占位目标是否达成"}},
		{"communication_guardrail", &Entry{Facet: Interaction, GuardrailExempt: true, Text: "面包房货架上的法棍按出炉时间从左往右摆放"}},
		{"non_infra_object_scope", &Entry{Facet: Interaction, Scopes: []Scope{{Kind: ScopeObject, Name: "苗圃轮作"}}, Text: "苗圃每季轮换种植豆类和叶菜"}},
		{"explicit_universal_contract", &Entry{Facet: Interaction, MemoryClass: ClassUniversalContract, Scopes: []Scope{{Kind: ScopeGlobal}}, Text: "苗床浇水必须先摸土壤湿度，禁止凭感觉"}},
	}
	for _, tc := range universalCases {
		if ClassifyOpsRunbook(tc.e) {
			t.Errorf("universal case %s: ClassifyOpsRunbook = true, want false (%+v)", tc.name, tc.e)
		}
	}
}

// A deployment's own host and service names are not built in: they classify as ops only through the local term list.
func TestClassifyOpsRunbookLocalTerms(t *testing.T) {
	t.Cleanup(func() { opsterms.Install(nil) })
	text := &Entry{Facet: Interaction, Text: "check service-alpha queue before a release"}
	scoped := &Entry{Facet: Interaction, Scopes: []Scope{{Kind: ScopeObject, Name: "lighthouse"}}, Text: "prefer the short alias"}
	plain := &Entry{Facet: Interaction, Text: "label the seed trays before the sowing"}
	opsterms.Install(nil)
	for _, e := range []*Entry{text, scoped, plain} {
		if ClassifyOpsRunbook(e) {
			t.Errorf("without local terms %q must not be ops", e.Text)
		}
	}
	opsterms.Install([]string{"service-alpha", "lighthouse"})
	if !ClassifyOpsRunbook(text) || !ClassifyOpsRunbook(scoped) {
		t.Error("configured local terms must classify the text and the object scope as ops")
	}
	if ClassifyOpsRunbook(plain) {
		t.Error("configured local terms must not touch unrelated entries")
	}
}
