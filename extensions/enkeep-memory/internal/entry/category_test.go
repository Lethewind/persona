package entry

import (
	"slices"
	"testing"
)

// Categories: the legacy single label reads as a category; anyone adds, only the user removes, and a category the
// user removed is not added back but by the user; a space tags its default; the resident exits take a category only
// with K22 on, and a domain space's content only as interaction or persona. Synthetic entries only.
func TestCategories(t *testing.T) {
	e := &Entry{Facet: Persona, Sensitive: SensFamily}
	if !slices.Equal(e.Cats(), []string{CatRelationships}) || !e.IsSensitive() {
		t.Fatalf("legacy label: %v", e.Cats())
	}
	if !e.AddCategory(CatLegalID, ByModel) || e.AddCategory("legal_id", ByModel) || e.AddCategory("gossip", ByModel) {
		t.Fatal("add")
	}
	if e.RemoveCategory(CatRelationships, ByModel) || !e.RemoveCategory(CatRelationships, ByUser) || e.Sensitive != "" {
		t.Fatalf("remove: %+v", e)
	}
	if e.AddCategory(SensFamily, ByModel) || !e.AddCategory(SensFamily, ByUser) {
		t.Fatal("a category the user removed came back by the model, or not by the user")
	}
	if !slices.Equal(e.Cats(), []string{CatLegalID, CatRelationships}) {
		t.Fatalf("cats: %v", e.Cats())
	}
	sw := map[string]SwitchSetting{K22Resident + "." + CatLegalID: {Value: "on", By: "user"}}
	if e.Resident(sw) {
		t.Fatal("relationships still off")
	}
	sw[K22Resident+"."+CatRelationships] = SwitchSetting{Value: "on", By: "user"}
	if !e.Resident(sw) {
		t.Fatal("both on")
	}

	// Payload-First classification: restricted-space facts (World/People/Persona) still inherit space defaults and
	// confinement, while de-shelled work-methodology rules (Interaction/Tools/Workflow/Judgement) do not.
	wFact := &Entry{Facet: World, Text: "占位体检记录存放在健康空间"}
	wFact.TagSpace("health")
	if wFact.OriginSpace != "health" || !slices.Equal(wFact.Cats(), []string{CatHealth}) || wFact.Categories[0].By != BySpaceDefault {
		t.Fatalf("world space: %+v", wFact)
	}
	if wFact.Resident(map[string]SwitchSetting{K22Resident + "." + CatHealth: {Value: "on", By: "user"}}) {
		t.Fatal("a restricted space's world fact reached the resident exits")
	}

	wGeneric := &Entry{Facet: Workflow, Text: "需要例行方案，不要一次性导出"}
	wGeneric.TagSpace("health")
	if wGeneric.OriginSpace != "" || wGeneric.IsSensitive() || !wGeneric.Resident(nil) {
		t.Fatalf("de-shelled workflow rule should not inherit health space: %+v", wGeneric)
	}

	// A work-methodology entry whose own payload contains genuine medical disclosure stays tagged and blocked.
	wMedical := &Entry{Facet: Workflow, Text: "占位健康空间里的复诊流程"}
	wMedical.TagSpace("health")
	if wMedical.OriginSpace != "health" || !slices.Equal(wMedical.Cats(), []string{CatHealth}) || wMedical.Resident(nil) {
		t.Fatalf("medical workflow payload must stay tagged and blocked: %+v", wMedical)
	}

	// Historical OriginSpace on a de-shelled general interaction rule does not block Resident.
	p := &Entry{Facet: Interaction, Text: "果园日志只记采摘天数和总筐数", OriginSpace: "health"}
	if !p.Resident(nil) || p.IsSensitive() {
		t.Fatalf("de-shelled general rule with OriginSpace should reach resident: %+v", p)
	}
	self := &Entry{Facet: Persona, Origin: SelfReport}
	self.AddCategory(CatHealth, ByModel)
	if !self.Resident(nil) {
		t.Fatal("what the user wrote about themself goes out")
	}
	k := &Entry{Facet: Persona}
	k.MergeCategories(wFact)
	if !slices.Equal(k.Cats(), []string{CatHealth}) || k.OriginSpace != "health" {
		t.Fatalf("merge non-work: %+v", k)
	}

	// MergeCategories must not unconditionally contaminate a work-methodology entry from a sensitive sighting.
	iRule := &Entry{Facet: Interaction, Text: "要的是例行方案，不要一次性导出"}
	iRule.MergeCategories(wFact)
	if iRule.IsSensitive() || iRule.OriginSpace != "" {
		t.Fatalf("work-method entry contaminated by MergeCategories: %+v", iRule)
	}
	// Explicit user-tagged categories (ByUser) are still preserved.
	userTagged := &Entry{Facet: Interaction, Categories: []Category{{Name: CatEmotion, By: ByUser}}}
	iRule.MergeCategories(userTagged)
	if !slices.Equal(iRule.Cats(), []string{CatEmotion}) {
		t.Fatalf("explicit ByUser category not preserved: %+v", iRule)
	}
}

func TestPayloadCategories(t *testing.T) {
	// Content-free false-positive regression cases: work methodology & AI interaction tone must return empty.
	nonSensitive := []struct {
		name  string
		facet Facet
		text  string
	}{
		{"repeated_questions_dissatisfied", Interaction, "反复翻动会让面团塌陷，已醒好的面团直接入炉"},
		{"convoluted_explanation_plain_words", Interaction, "嫌果酱熬得太稀，要求再收汁到能挂勺"},
		{"routine_plan_not_one_off_export", Interaction, "要的是例行方案，不要一次性导出"},
		{"health_chat_reporting_style", Workflow, "花园浇水记录只写浇水天数和总水量"},
		{"model_token_cost_awareness", Judgement, "花园改造先画好种植分区图，苗木采购不超出项目预算"},
		{"api_quota_balance_in_tools", Tools, "先检查 Claude API 可用额度与账号余额再派发批量任务"},
		{"open_source_license_and_api_token", Tools, "遵守 MIT 开源协议，API Token 放环境变量不提交仓库"},
		{"public_team_org_division", World, "成员甲负责花园浇水排班，成员乙负责面包房早班协作"},
		{"object_oriented_programming", Workflow, "修改核心对象结构时保持向后兼容"},
	}
	for _, tc := range nonSensitive {
		if got := PayloadCategories(tc.facet, tc.text); len(got) != 0 {
			t.Errorf("%s (%s): PayloadCategories = %v, want empty", tc.name, tc.facet, got)
		}
	}

	// Genuine personal privacy payloads must hit 100% accurately across all 5 categories.
	sensitive := []struct {
		name  string
		facet Facet
		text  string
		want  string
	}{
		{"health_exam_metric", Persona, "近期体检显示占位健康事项异常，正在服药观察", CatHealth},
		{"health_diagnosis_en", Persona, "Doctor diagnosed a synthetic condition and adjusted medication dosage", CatHealth},
		{"emotion_insomnia_anxiety", Persona, "占位记录：近期因个人低谷持续失眠、重度焦虑并开始心理咨询", CatEmotion},
		{"emotion_burnout_en", Persona, "Placeholder record: experiencing severe anxiety and burnout, seeing a therapist weekly", CatEmotion},
		{"finance_salary_mortgage", Persona, "占位记录：当前年薪调整后准备提前还房贷并调整家庭存款配置", CatFinance},
		{"finance_bank_en", Persona, "Placeholder record: personal savings and mortgage down payment plan for next year", CatFinance},
		{"legal_passport_visa", Persona, "占位记录：护照与签证下个月到期，同时在处理一起私人合同仲裁", CatLegalID},
		{"legal_ssn_en", Persona, "Placeholder record: need to renew passport and prepare documents for the lawsuit", CatLegalID},
		{"relationships_family", Persona, "占位记录：和伴侣在子女教育与父母同住问题上有分歧", CatRelationships},
		{"relationships_en", Persona, "Placeholder record: discussing childcare schedule with wife and parents", CatRelationships},
		{"legal_hukouben", Persona, "占位记录：需要准备户口本和身份证办理落户手续", CatLegalID},
		{"relationships_ex_girlfriend", Persona, "占位记录：提到前女友和前任伴侣的旧事", CatRelationships},
		{"legal_permit_card", Persona, "居留许可与签证占位事项甲审批通过，占位证件下周寄出", CatLegalID},
		{"legal_work_permit_approval", Persona, "工卡审批占位事项甲已通过", CatLegalID},
		{"emotion_anxiety_disorder", Persona, "占位记录：近期确诊焦虑症并持续接受心理咨询", CatEmotion},
	}
	for _, tc := range sensitive {
		got := PayloadCategories(tc.facet, tc.text)
		if !slices.Contains(got, tc.want) {
			t.Errorf("%s: PayloadCategories = %v, want to contain %q", tc.name, got, tc.want)
		}
	}

	// Cross-word Chinese false positives & Impact.Action exclusion regressions.
	crossWordFP := []struct {
		name  string
		entry *Entry
	}{
		{"dictation_summary_no_hukou", &Entry{Facet: Workflow, Text: "用户口述总结后再整理为结构化要点"}},
		{"current_task_no_ex_partner", &Entry{Facet: World, Text: "同事甲当前任务进展同步到周报"}},
		{"manual_checkpoint_no_work_card", &Entry{Facet: Judgement, Text: "果园分拣线的人工卡点可以撤掉，改用滚筒自动分拣"}},
		{"meeting_impact_action_no_dating", &Entry{
			Facet:  People,
			Text:   "同事乙约 15 分钟会议对齐接口细节",
			Impact: Impact{Moment: "reply_person", Action: "提醒用户记住这项约会承诺", Object: "约会安排"},
		}},
		{"pace_impact_action_no_anxiety", &Entry{
			Facet:  People,
			Text:   "同事丙照看的育苗盘出苗偏慢，打算分格重播",
			Impact: Impact{Moment: "reply_person", Action: "把育苗盘的节奏焦虑记进花园日志", Object: "焦虑情绪"},
		}},
	}
	for _, tc := range crossWordFP {
		if got := PayloadCategories(tc.entry.Facet, tc.entry.PayloadTexts()...); len(got) != 0 {
			t.Errorf("%s: PayloadCategories(PayloadTexts) = %v, want empty", tc.name, got)
		}
	}

	// Insomnia maps solely to health (not emotion) so sensitive and profile categorization stay consistent.
	if got := PayloadCategories(Persona, "占位用户最近失眠，晚上睡不着"); !slices.Equal(got, []string{CatHealth}) {
		t.Errorf("insomnia PayloadCategories = %v, want [health]", got)
	}

	// Ambiguous cross-word false positives + PayloadTexts work-method boundary.
	ambiguousFP := []struct {
		name  string
		entry *Entry
	}{
		{"api_diagnosis_endpoint", &Entry{Facet: Workflow, Text: "调用 hub API 或诊断端点排查问题"}},
		{"auto_diagnose_issue", &Entry{Facet: Interaction, Text: "自动诊断问题并明确诊断边界"}},
		{"service_side_effect", &Entry{Facet: Judgement, Text: "避免对服务产生脏数据或副作用"}},
		{"decide_investment_priority", &Entry{Facet: Judgement, Text: "在多项果园事项之间决定投入优先级时先看杠杆"}},
		{"add_account_auth", &Entry{Facet: Workflow, Text: "先设置 mentor 或加入账号授权再分配权限"}},
		{"interview_complained_about", &Entry{Facet: World, Text: "占位角色因改期被告状，后续被告知流程取消"}},
		{"ai_passport_product", &Entry{Facet: World, Text: "排查某示例 Passport 登录回调异常"}},
		{"domestic_visa_payment", &Entry{Facet: Workflow, Text: "测试占位商店的 visa 付款渠道与示例目录 bank、visa 配置"}},
		{"work_rejected_family_object_health", &Entry{
			Facet:    Interaction,
			Text:     "修剪绿篱时直接剪到统一高度",
			Rejected: "反面举例：只讲母亲种的那排绿篱",
			Object:   "占位心率数据看板",
		}},
	}
	for _, tc := range ambiguousFP {
		if got := PayloadCategories(tc.entry.Facet, tc.entry.PayloadTexts()...); len(got) != 0 {
			t.Errorf("%s: PayloadCategories(PayloadTexts) = %v, want empty", tc.name, got)
		}
	}

	// Tightened true positives must still hit accurately.
	tightenedTP := []struct {
		name  string
		facet Facet
		text  string
		want  string
	}{
		{"clinical_diagnosis_health", Persona, "医院确诊为合成病症，医生建议观察药物副作用", CatHealth},
		{"fund_dca_finance", Persona, "每月按占位计划定投指数基金并等工资入账后自动分账", CatFinance},
		{"lawsuit_defendant_legal", Persona, "因占位纠纷成为被告，正在准备应诉材料", CatLegalID},
		{"synth_visa_renewal_legal", Persona, "Preparing synth tourist visa renewal and passport photo", CatLegalID},
		{"renew_the_passport_legal", Workflow, "renew the passport before the trip", CatLegalID},
	}
	for _, tc := range tightenedTP {
		if got := PayloadCategories(tc.facet, tc.text); !slices.Contains(got, tc.want) {
			t.Errorf("%s: PayloadCategories = %v, want to contain %q", tc.name, got, tc.want)
		}
	}

	// Ops runbook entries never inherit non-user sensitive tags via TagSpace or MergeCategories.
	opsEntry := &Entry{Facet: Tools, Text: "在占位节点跑定时同步脚本 run.sh"}
	opsEntry.TagSpace("health")
	if opsEntry.IsSensitive() || opsEntry.OriginSpace != "" {
		t.Fatalf("ops runbook must not inherit space sensitivity: %+v", opsEntry)
	}
	sensSrc := &Entry{
		Facet:       Persona,
		Text:        "体检提示占位健康事项",
		OriginSpace: "health",
		Categories:  []Category{{Name: CatHealth, By: ByModel}},
	}
	opsEntry.MergeCategories(sensSrc)
	if opsEntry.IsSensitive() || opsEntry.OriginSpace != "" {
		t.Fatalf("ops runbook must not inherit non-user sensitivity via MergeCategories: %+v", opsEntry)
	}
}

// Sensitivity payload hygiene and guardrail-exempt regression suite (synthetic placeholder texts).
func TestV05SensitivityPayloadHygieneAndGuardrailExempt(t *testing.T) {
	// 1. Fictional character height/lore must NOT be tagged relationships.
	fictionCases := []string{
		"动漫角色设定：主角身高 178cm，剧情设定中母亲早逝",
		"小说人物人设里配角身高 165 厘米，父亲是反派角色",
		"Fictional character lore: protagonist height 180cm with missing mother",
	}
	for _, txt := range fictionCases {
		if got := PayloadCategories(Persona, txt); slices.Contains(got, CatRelationships) {
			t.Errorf("fictional character text %q wrongly tagged relationships: %v", txt, got)
		}
		if !IsFictionContext(txt) {
			t.Errorf("expected IsFictionContext(%q) = true", txt)
		}
	}

	// 2. Wearable / sensor API quota & sync errors must NOT be tagged health.
	apiQuotaCases := []string{
		"占位穿戴设备同步脚本拉取心率数据时触发 API 配额限流报错",
		"占位同步任务拉取睡眠和心率示例数据时接口返回 HTTP 429 rate limit",
		"Wearable sync script hit API quota error fetching synthetic heart rate field",
	}
	for _, txt := range apiQuotaCases {
		if got := PayloadCategories(World, txt); slices.Contains(got, CatHealth) {
			t.Errorf("health-device API quota text %q wrongly tagged health: %v", txt, got)
		}
		if !IsAPIQuotaContext(txt) || HasClinicalHealthPayload(txt) {
			t.Errorf("expected API quota context without clinical health for %q", txt)
		}
	}

	// 3. General verification methodology rules must NOT be tagged finance.
	verifyCases := []struct {
		facet Facet
		text  string
	}{
		{Interaction, "下结论前先核实账单和原始记录，不要凭空猜测"},
		{Workflow, "核对账单口径前先查证一手来源再输出结论"},
		{Judgement, "评估任何账单或报表异常时遵循先查原始数据的核实原则"},
	}
	for _, tc := range verifyCases {
		if got := PayloadCategories(tc.facet, tc.text); slices.Contains(got, CatFinance) {
			t.Errorf("general verification rule (%s) %q wrongly tagged finance: %v", tc.facet, tc.text, got)
		}
	}

	// 4. Pure interaction guardrails with GuardrailExempt=true stay general and resident-eligible.
	guard := &Entry{
		Facet:           Interaction,
		Type:            LedgerKindGuardrail,
		Text:            "修剪果园时不要把梨树新芽发红误读为焦虑或情绪不满的征兆，未见伴侣树或父母本枯萎时不要砍伐",
		GuardrailExempt: true,
		Categories:      []Category{{Name: CatEmotion, By: ByModel}, {Name: CatRelationships, By: BySpaceDefault}},
		OriginSpace:     "health",
	}
	if !CanExemptGuardrail(guard) {
		t.Fatal("expected pure meta-guardrail to satisfy CanExemptGuardrail")
	}
	if guard.IsSensitive() || len(guard.Cats()) != 0 || !guard.Resident(nil) {
		t.Fatalf("GuardrailExempt entry must stay general and resident-eligible: cats=%v resident=%v", guard.Cats(), guard.Resident(nil))
	}
	guard.TagSpace("health")
	if guard.IsSensitive() {
		t.Fatalf("GuardrailExempt entry must not inherit space defaults")
	}
	// A guardrail containing concrete private medical/financial disclosure must NOT pass CanExemptGuardrail.
	concretePriv := &Entry{
		Facet:           Interaction,
		Type:            LedgerKindGuardrail,
		Text:            "看护人确诊合成病症正在服药且背着房贷，不要让他搬重果箱",
		GuardrailExempt: true,
	}
	if CanExemptGuardrail(concretePriv) {
		t.Fatal("guardrail carrying concrete clinical/financial disclosure must not pass CanExemptGuardrail")
	}

	// 5. Genuine personal health / emotion / finance / legal_id / relationships must hit 100%.
	tpCases := []struct {
		name  string
		facet Facet
		text  string
		want  string
	}{
		{"tp_insomnia_health", Persona, "占位记录显示连续失眠且占位健康事项异常，正在服药调理", CatHealth},
		{"tp_emotion", Persona, "占位记录情绪耗竭、重度焦虑并每周做心理咨询", CatEmotion},
		{"tp_finance_assets", Persona, "占位家庭资产配置并提前偿还房贷，同时记录信用卡账单还款日", CatFinance},
		{"tp_legal_visa", Persona, "占位 visa renewal 与护照续签材料下月截止", CatLegalID},
		{"tp_family_not_fiction", Persona, "占位人物甲的母亲下周复诊，占位伴侣陪同", CatRelationships},
	}
	for _, tc := range tpCases {
		got := PayloadCategories(tc.facet, tc.text)
		if !slices.Contains(got, tc.want) {
			t.Errorf("%s: PayloadCategories(%q) = %v, want to contain %q", tc.name, tc.text, got, tc.want)
		}
	}
}
