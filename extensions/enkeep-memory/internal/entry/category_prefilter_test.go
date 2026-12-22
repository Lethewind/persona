package entry

import (
	"slices"
	"testing"
)

func TestPayloadCategoriesPrefilterDifferentialEquivalence(t *testing.T) {
	facets := []Facet{Workflow, Tools, Interaction, Judgement, World, People, Persona}

	cases := []struct {
		name  string
		texts []string
	}{
		// Pure work/technical negatives (prefilter fast path: mask == 0).
		{"empty", []string{"", "   \t\n  "}},
		{"plain_work_zh", []string{"每次提交代码前先跑单测并检查边界条件", "保持接口向后兼容与日志结构化"}},
		{"plain_work_en", []string{"Always run unit tests and verify deterministic output before tagging a release."}},
		{"mixed_work_tokens", []string{"Configure reverse proxy timeout and retry backoff on staging nodes."}},

		// Health positives, negatives, and API quota guard.
		{"health_zh_basic", []string{"上周体检发现血糖偏高，需要按时吃药复诊"}},
		{"health_zh_metrics", []string{"昨晚失眠且静息心率偏高，血氧和HRV波动明显"}},
		{"health_zh_dental_bmi", []string{"预约下周牙科拔牙，同时记录BMI与体脂率变化"}},
		{"health_en_case", []string{"DOCTOR'S VISIT confirmed chronic disease and adjusted DOSAGE."}},
		{"health_en_hospital", []string{"Hospitalization after minor surgery; follow-up visit scheduled."}},
		{"health_en_pregnant", []string{"Pregnancy checkup and lab result reviewed at clinic."}},
		{"health_en_word_boundary_neg", []string{"reclinic and nondiagnosis should not match word boundary"}},
		{"health_api_quota_guard_suppressed", []string{"同步脚本拉取心率和HRV字段时遇到API限流报错HTTP 429"}},
		{"health_api_quota_with_clinical", []string{"同步脚本API报错但医生诊断高血压且住院吃药"}},

		// Finance strict, soft, cross-word licai, and work/engineering guards.
		{"finance_strict_zh", []string{"今年年薪与年终奖调整后准备提前还房贷"}},
		{"finance_strict_card_short", []string{"每月固定核对信用卡账和银行卡扣款"}},
		{"finance_strict_card_full", []string{"信用卡账单在还款日自动转账扣款"}},
		{"finance_strict_en", []string{"Annual Income and RSU Vesting schedule plus 401K tax return."}},
		{"finance_strict_paystub", []string{"Keep each PAYSTUB and pay stub for direct deposit checks."}},
		{"finance_crossword_licai_neg", []string{"负责整理财务报表和处理财务对账流程"}},
		{"finance_crossword_licai_neg2", []string{"管理财务和梳理财务口径属于例行工作"}},
		{"finance_true_licai_pos", []string{"个人每月定投理财并配置股票持仓"}},
		{"finance_soft_work_eng_guard", []string{"API配额与Claude模型token账户余额及账单统计"}},
		{"finance_soft_work_verify_guard", []string{"核实账单口径前先查原始记录并做fact-check"}},
		{"finance_soft_personal_pos", []string{"Check account balance and statement is ready for savings."}},
		{"finance_soft_statement_short", []string{"Monthly statement ready for review."}},

		// Relationships positives, fiction negative guard, and self-family override.
		{"rel_zh_basic", []string{"周末和配偶以及父母一起商量孩子上学的事"}},
		{"rel_zh_ex", []string{"和前任女友分手后保持边界"}},
		{"rel_en_fiance", []string{"My FIANCÉE and in-laws are visiting next month."}},
		{"rel_en_ex_wife", []string{"Discussed custody schedule with ex-wife after divorce."}},
		{"rel_fiction_suppressed", []string{"动漫小说主角人设设定集：身高172cm，有父母与姐姐角色剧情"}},
		{"rel_fiction_with_self_family", []string{"看小说时想到我的母亲和家里老人最近的情况"}},

		// Emotion positives and case/punctuation variants.
		{"emotion_zh", []string{"近期精神内耗严重，出现持续焦虑和情绪耗竭"}},
		{"emotion_en_hyphen", []string{"Struggling with self-doubt and feeling overwhelmed after burnout."}},
		{"emotion_en_space", []string{"Persistent self doubt and emotionally drained with PTSD trauma."}},
		{"emotion_en_suicid", []string{"Severe depression and suicidal thoughts require immediate therapy."}},

		// Legal ID positives and non-matching word boundaries.
		{"legal_zh_id_short", []string{"办理居住证需要携带身份证和护照原件"}},
		{"legal_zh_id_full", []string{"补办身份证号变更与户口簿迁移以及购房合同公证"}},
		{"legal_zh_ead", []string{"提交EAD工卡审批并等待居留许可和律师函回复"}},
		{"legal_en_visa_h1b", []string{"Track H-1B visa extension and visa interview date."}},
		{"legal_en_visa_b1b2", []string{"Prepare B1/B2 visa application and passport renewal."}},
		{"legal_en_passport_my", []string{"Renew my passport photo and update driver's licence."}},
		{"legal_en_driver_us", []string{"Update drivers license and social security number records."}},
		{"legal_en_visa_card_neg", []string{"Use domestic Visa card for store payment without travel."}},

		// Multi-text accumulation across separate payload slots.
		{"multi_slot_all_five", []string{
			"体检血压偏高",
			"年薪与房贷",
			"与伴侣结婚纪念日",
			"持续焦虑和抑郁",
			"更新护照号和签证",
		}},

		// Unicode (?i) ASCII-folding edge cases: U+017F (ſ -> s) and U+212A (K -> k).
		{"unicode_long_s_health", []string{"Experiencing mild \u017fymptom and in\u017fomnia lately."}},
		{"unicode_kelvin_finance", []string{"Contributing to 401\u212a plan and ban\u212a account."}},
		{"unicode_long_s_legal", []string{"Pending law\u017fuit and vi\u017fa status review."}},
		{"unicode_plain_cjk_no_match", []string{"测试纯中文工作规范，包含全角标点：（）【】、。；"}},
	}

	for _, facet := range facets {
		for _, tc := range cases {
			got := PayloadCategories(facet, tc.texts...)
			want := payloadCategoriesRegexOnly(facet, tc.texts...)
			if !slices.Equal(got, want) {
				t.Fatalf("facet=%s case=%s: PayloadCategories=%v, regexOnly=%v (texts=%q)", facet, tc.name, got, want, tc.texts)
			}
		}
	}
}

func BenchmarkPayloadCategoriesPrefilterNonSensitive(b *testing.B) {
	texts := []string{
		"Prefer small focused commits with deterministic regression tests before merging.",
		"Always validate pagination cursors and cache invalidation epochs on snapshot reload.",
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if cats := PayloadCategories(Workflow, texts...); len(cats) != 0 {
			b.Fatalf("unexpected cats: %v", cats)
		}
	}
}
