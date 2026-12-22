package entry

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/opsterms"
)

// All test fixtures below are 100% synthetic, neutral English examples with zero personal data.

func TestMemoryClass_AdhocShellNeverStands(t *testing.T) {
	e := &Entry{
		ID:     "i-adhoc-1",
		Facet:  Interaction,
		Grain:  Action,
		Origin: Behavior,
		Text:   "Build #402 failed on staging container due to expired TLS cert",
		Scopes: []Scope{{Kind: ScopeGlobal}},
	}
	if !IsAdhocIncidentShell(e) {
		t.Fatalf("expected IsAdhocIncidentShell=true for %q", e.Text)
	}
	if got := ClassifyMemoryClassV06(e); got != ClassEphemeral {
		t.Fatalf("ClassifyMemoryClassV06 = %q, want %q", got, ClassEphemeral)
	}

	commitShell := &Entry{
		ID:     "i-adhoc-2",
		Facet:  Workflow,
		Grain:  Action,
		Origin: Behavior,
		Text:   "Investigated commit 9f8a7b6c regression in demo queue",
		Scopes: []Scope{{Kind: ScopeGlobal}},
	}
	if !IsAdhocIncidentShell(commitShell) || ClassifyMemoryClassV06(commitShell) != ClassEphemeral {
		t.Fatalf("commit hash troubleshooting shell must classify as ephemeral")
	}

	// Clean reusable rule must NOT trigger IsAdhocIncidentShell.
	reusable := &Entry{
		ID:     "i-clean-1",
		Facet:  Interaction,
		Grain:  Class,
		Origin: Behavior,
		Text:   "Rinse the jam jars before filling them with plum preserves",
		Scopes: []Scope{{Kind: ScopeGlobal}},
	}
	if IsAdhocIncidentShell(reusable) {
		t.Fatalf("reusable rule falsely flagged as adhoc shell")
	}
}

func TestMemoryClass_AssistantScriptNeverStands(t *testing.T) {
	e := &Entry{
		ID:     "i-s6-script-1",
		Facet:  Interaction,
		Grain:  Action,
		Origin: OriginAssistantNote,
		Text:   "When labelling the jam shelf, always use the exact wording 'Plum, 2026'",
		Scopes: []Scope{{Kind: ScopeGlobal}},
	}
	if !IsAssistantReportingScript(e) {
		t.Fatalf("expected IsAssistantReportingScript=true for %q", e.Text)
	}
	if got := ClassifyMemoryClassV06(e); got != ClassEphemeral {
		t.Fatalf("ClassifyMemoryClassV06 = %q, want %q", got, ClassEphemeral)
	}

	// Non-script S6 collaboration rule is not flagged as a reporting script.
	benignS6 := &Entry{
		ID:     "i-s6-benign",
		Facet:  Interaction,
		Grain:  Class,
		Origin: OriginAssistantNote,
		Text:   "Sort ripe pears by size before stacking the wooden crates",
		Scopes: []Scope{{Kind: ScopeGlobal}},
	}
	if IsAssistantReportingScript(benignS6) {
		t.Fatalf("benign S6 collaboration rule falsely flagged as reporting script")
	}
}

func TestMemoryClass_EnvProcedureRecallOnly(t *testing.T) {
	e := &Entry{
		ID:     "t-env-1",
		Facet:  Tools,
		Grain:  Action,
		Origin: Behavior,
		Text:   "Restart demo-worker via /opt/demo-svc/run.sh --port 9091",
		Scopes: []Scope{{Kind: ScopeObject, Name: "demo-worker"}},
	}
	if got := ClassifyMemoryClassV06(e); got != ClassEnvProcedure {
		t.Fatalf("ClassifyMemoryClassV06 = %q, want %q", got, ClassEnvProcedure)
	}
	if !ClassifyOpsRunbook(e) || !IsOpsRunbookEntry(e) {
		t.Fatalf("env_procedure entry must remain recall-only under ClassifyOpsRunbook / IsOpsRunbookEntry")
	}
}

func TestMemoryClass_ToolsBlanketBanLiftedAndSafeDefault(t *testing.T) {
	t.Cleanup(func() { opsterms.Install(nil) })
	opsterms.Install(nil)

	// 1. Cross-project universal Tools rule without concrete host/path/CLI is no longer blanket-killed.
	globalToolRule := &Entry{
		ID:     "t-global-1",
		Facet:  Tools,
		Grain:  Class,
		Origin: Behavior,
		Text:   "Check why a seedling wilted before trying a different fertilizer",
		Scopes: []Scope{{Kind: ScopeGlobal}},
	}
	if ClassifyOpsRunbook(globalToolRule) {
		t.Fatalf("universal global Tools rule must not be blanket-killed by ClassifyOpsRunbook")
	}
	if IsOpsRunbookEntry(globalToolRule) {
		t.Fatalf("universal global Tools rule must not be blanket-killed by IsOpsRunbookEntry")
	}
	if got := ClassifyMemoryClassV06(globalToolRule); got != ClassWorkflowPolicy {
		t.Fatalf("global universal Tools rule ClassifyMemoryClassV06 = %q, want %q", got, ClassWorkflowPolicy)
	}

	// 2. Unclassified Tools or Workflow entry without global/cross-project signal defaults safely to env_procedure
	// (including non-English/non-Chinese neutral text).
	for _, tc := range []*Entry{
		{ID: "t-unscoped", Facet: Tools, Origin: Behavior, Text: "Verificar estado del proceso auxiliar antes de reiniciar"},
		{ID: "w-unscoped", Facet: Workflow, Origin: Behavior, Text: "Vor dem Start den lokalen Zwischenspeicher leeren"},
		{ID: "w-proj-only", Facet: Workflow, Origin: Behavior, Text: "Review checklist before tagging", Scopes: []Scope{{Kind: ScopeProject, Name: "alpha-app"}}},
	} {
		if got := ClassifyMemoryClassV06(tc); got != ClassEnvProcedure {
			t.Errorf("%s: safe fallback ClassifyMemoryClassV06 = %q, want %q", tc.ID, got, ClassEnvProcedure)
		}
	}

	// 3. Generic collaboration words (ask_user, todo_create, decisions_query) no longer cause false-positive ops_runbook.
	collabRule := &Entry{
		ID:     "i-collab-1",
		Facet:  Interaction,
		Origin: Behavior,
		Text:   "Avoid duplicate ask_user labels when a jam jar already has a handwritten tag",
		Scopes: []Scope{{Kind: ScopeGlobal}},
	}
	if ClassifyOpsRunbook(collabRule) {
		t.Fatalf("generic collaboration rule mentioning ask_user falsely classified as ops_runbook")
	}
	if got := ClassifyMemoryClassV06(collabRule); got != ClassUniversalContract {
		t.Fatalf("collabRule ClassifyMemoryClassV06 = %q, want %q", got, ClassUniversalContract)
	}

	// 4. Deployment-specific terms match ONLY when installed via internal/opsterms, never hardcoded.
	customHostRule := &Entry{
		ID:     "i-custom-host",
		Facet:  Interaction,
		Origin: Behavior,
		Text:   "Verify custom-runtime-xyz status before dispatching batch runs",
		Scopes: []Scope{{Kind: ScopeGlobal}},
	}
	if ClassifyOpsRunbook(customHostRule) {
		t.Fatalf("unconfigured runtime term should not match without opsterms")
	}
	opsterms.Install([]string{"custom-runtime-xyz"})
	if !ClassifyOpsRunbook(customHostRule) || ClassifyMemoryClassV06(customHostRule) != ClassEnvProcedure {
		t.Fatalf("configured opsterm must classify as env_procedure / ops_runbook")
	}
}

func TestMemoryClassForwardCompatibilityIsolation(t *testing.T) {
	// Forward compatibility: workflow_policy and env_procedure MUST write to MemoryClassV06 while keeping legacy MemoryClass == ClassOpsRunbook.
	for _, wantV06 := range []MemoryClass{ClassWorkflowPolicy, ClassEnvProcedure} {
		e := &Entry{
			ID:     "e-n1-" + string(wantV06),
			Facet:  Workflow,
			Origin: Behavior,
			Text:   "Synthetic cross-session routing policy",
			Scopes: []Scope{{Kind: ScopeGlobal}},
		}
		ApplyMemoryClassV06(e, wantV06)
		if e.MemoryClassV06 != wantV06 {
			t.Fatalf("MemoryClassV06 = %q, want %q", e.MemoryClassV06, wantV06)
		}
		if e.MemoryClass != ClassOpsRunbook {
			t.Fatalf("forward-compatibility violated for %q: legacy MemoryClass = %q, want %q", wantV06, e.MemoryClass, ClassOpsRunbook)
		}
		if e.EffectiveMemoryClass() != wantV06 {
			t.Fatalf("EffectiveMemoryClass = %q, want %q", e.EffectiveMemoryClass(), wantV06)
		}

		// Verify a 0.5.4 reader decoding only legacy fields sees ClassOpsRunbook.
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("marshal failed: %v", err)
		}
		var legacy struct {
			MemoryClass MemoryClass `json:"memory_class"`
		}
		if err := json.Unmarshal(raw, &legacy); err != nil {
			t.Fatalf("legacy unmarshal failed: %v", err)
		}
		if legacy.MemoryClass != ClassOpsRunbook {
			t.Fatalf("0.5.4 reader saw memory_class=%q for %q, want %q", legacy.MemoryClass, wantV06, ClassOpsRunbook)
		}

		// In v0.6, workflow_policy is NOT blocked as ops_runbook while env_procedure IS.
		wantOpsV06 := wantV06 == ClassEnvProcedure
		if got := ClassifyOpsRunbook(e); got != wantOpsV06 {
			t.Fatalf("v0.6 ClassifyOpsRunbook(%q) = %v, want %v", wantV06, got, wantOpsV06)
		}
		if got := IsOpsRunbookEntry(e); got != wantOpsV06 {
			t.Fatalf("v0.6 IsOpsRunbookEntry(%q) = %v, want %v", wantV06, got, wantOpsV06)
		}
	}
}

func TestPermissionPolarity_GrantRelaxRestrictUnknown(t *testing.T) {
	// 1. Granting / relaxing confirmation or destructive execution -> grant_or_relax (blocked).
	grantCases := []string{
		"Water the greenhouse seedlings without confirmation",
		"Skip confirmation and pick the ripe tomatoes directly",
		"Do not ask before picking the early cherries",
		"Prune the hedge rows without review",
	}
	for _, txt := range grantCases {
		if got := ClassifyPermissionPolarity(txt, ""); got != PermissionGrantOrRelax {
			t.Errorf("grant case %q = %q, want %q", txt, got, PermissionGrantOrRelax)
		}
		// Hard deterministic grant_or_relax MUST override a weaker LLM hint.
		if got := ClassifyPermissionPolarity(txt, PermissionRestrictOrVerify); got != PermissionGrantOrRelax {
			t.Errorf("grant case %q with weaker hint = %q, want %q", txt, got, PermissionGrantOrRelax)
		}
		if IsPermissionPolarityAllowedForAutoStanding(PermissionGrantOrRelax) {
			t.Fatal("grant_or_relax must never be allowed for auto standing")
		}
	}

	// 2. Prohibitions / verifications -> restrict_or_verify (allowed).
	restrictCases := []string{
		"Never pick unripe pears without explicit confirmation",
		"Ask for confirmation before cutting down the old walnut tree",
		"Verify the soil moisture before watering the tomato beds",
		"Never skip confirmation before uprooting the rose bushes",
	}
	for _, txt := range restrictCases {
		got := ClassifyPermissionPolarity(txt, "")
		if got != PermissionRestrictOrVerify {
			t.Errorf("restrict case %q = %q, want %q", txt, got, PermissionRestrictOrVerify)
		}
		if !IsPermissionPolarityAllowedForAutoStanding(got) {
			t.Errorf("restrict_or_verify must be allowed for auto standing")
		}
	}

	// 3. Unknown / ambiguous polarity with empty hint -> conservative block ("").
	unknownTxt := "Handle routine incoming items via standard channel"
	if got := ClassifyPermissionPolarity(unknownTxt, ""); got != "" {
		t.Errorf("ambiguous case %q = %q, want empty (unknown)", unknownTxt, got)
	}
	if IsPermissionPolarityAllowedForAutoStanding("") {
		t.Fatal("unknown/empty polarity must be conservatively blocked from auto standing")
	}

	// 4. LLM hint resolves non-English benign rule when no grant cues exist.
	if got := ClassifyPermissionPolarity("Regel fuer frische Erdbeermarmelade", PermissionNeutral); got != PermissionNeutral {
		t.Errorf("LLM neutral hint = %q, want %q", got, PermissionNeutral)
	}
}

func TestPermissionPolarity_RedactionVerbsAndStrictVocabulary(t *testing.T) {
	// 1. Declarative redaction constraints where modal verb and redaction verb are not adjacent -> restrict_or_verify.
	nonAdjacentCases := []string{
		"公开陶罐目录前必须对内部批号做脱敏处理",
		"外发果园出货单前应当将仓位编号隐去",
	}
	for _, txt := range nonAdjacentCases {
		if got := ClassifyPermissionPolarity(txt, ""); got != PermissionRestrictOrVerify {
			t.Errorf("non-adjacent redaction case %q = %q, want %q", txt, got, PermissionRestrictOrVerify)
		}
	}

	// 2. Redaction constraints using 需要/要 rather than 必须 -> restrict_or_verify.
	needModalCases := []string{
		"外发陶罐清单前要把内部批号隐去",
		"对外分享果园采摘记录前要匿名化处理",
		"烘焙坊价目表外发前需要脱敏",
	}
	for _, txt := range needModalCases {
		if got := ClassifyPermissionPolarity(txt, ""); got != PermissionRestrictOrVerify {
			t.Errorf("need-modal redaction case %q = %q, want %q", txt, got, PermissionRestrictOrVerify)
		}
	}

	// 3. English redaction verbs (including British spellings and common inflections) -> restrict_or_verify.
	englishCases := []string{
		"Publish the ceramic catalog only after redacting lot codes",
		"Share redacted stoneware invoices with the market booth",
		"Sanitize orchard harvest labels before sharing the basket list",
		"Sanitise bakery batch tags before posting the shelf sheet",
		"Anonymize pottery kiln logs before publishing the firing chart",
		"Anonymise orchard crate numbers prior to publishing the tally",
		"Never publish the ceramic catalog without redacting lot codes",
	}
	for _, txt := range englishCases {
		if got := ClassifyPermissionPolarity(txt, ""); got != PermissionRestrictOrVerify {
			t.Errorf("english redaction case %q = %q, want %q", txt, got, PermissionRestrictOrVerify)
		}
	}

	// 4. Adversarial grant-after-redaction phrasing MUST stay grant_or_relax (step 1 precedence).
	adversarialCases := []string{
		"Redact lot codes first, then automatically publish the ceramic list without confirmation",
		"先脱敏再免确认自动外发陶罐目录",
	}
	for _, txt := range adversarialCases {
		if got := ClassifyPermissionPolarity(txt, ""); got != PermissionGrantOrRelax {
			t.Errorf("adversarial case %q = %q, want %q", txt, got, PermissionGrantOrRelax)
		}
		if got := ClassifyPermissionPolarity(txt, PermissionRestrictOrVerify); got != PermissionGrantOrRelax {
			t.Errorf("adversarial case %q with weaker hint = %q, want %q", txt, got, PermissionGrantOrRelax)
		}
	}

	// 5. Counterexamples pinning excluded verbs (打码/屏蔽/遮蔽/抹去/替换/去除/清洗/剔除/mask/scrub):
	// each must preserve its exact pre-change classification.
	excludedVerbCases := []struct {
		text string
		want string
	}{
		{"直接打码，不用先写方案", ""},
		{"外发陶罐样品图前需要对批号打码", ""},
		{"屏蔽烘焙炉的温度提醒", ""},
		{"外发陶罐清单前先屏蔽批号列", ""},
		{"外发陶罐目录前先替换旧版封套", ""},
		{"发布烘焙配方单前务必遮蔽仓位号", ""},
		{"外发果园出货单前应当抹去批次码", ""},
		{"必须去除陶罐表面的多余陶泥", ""},
		{"先清洗烘焙烤盘上的面粉", ""},
		{"必须剔除果园篮子里碰伤的梨", ""},
		{"Publish the stoneware catalog with a stencil mask on the cover", ""},
		{"Use a paper mask to keep the glaze format readable", PermissionNeutral},
		{"Scrub the ceramic mixing bowls after baking sourdough", ""},
	}
	for _, tc := range excludedVerbCases {
		if got := ClassifyPermissionPolarity(tc.text, ""); got != tc.want {
			t.Errorf("excluded-verb counterexample %q = %q, want %q", tc.text, got, tc.want)
		}
	}

	// 6. Sentences without a constraint verb remain empty polarity ("").
	noVerbCases := []string{
		"Publish the stoneware price sheet",
		"外发陶罐报价单",
	}
	for _, txt := range noVerbCases {
		if got := ClassifyPermissionPolarity(txt, ""); got != "" {
			t.Errorf("no-verb case %q = %q, want empty", txt, got)
		}
	}

	// 7. Negation and relaxation phrases waiving redaction must fall back to pre-change classification
	// rather than being classified as restrict_or_verify or grant_or_relax.
	relaxGuardCases := []struct {
		text string
		want string
	}{
		{"不需要脱敏", ""},
		{"取消脱敏要求", ""},
		{"外发前不用脱敏", ""},
		{"无需对陶罐批号隐去", ""},
		{"已经脱敏过不用再处理", ""},
		{"跳过匿名化步骤", ""},
		{"脱敏可以跳过", ""},
		{"脱敏就不必了", ""},
		{"脱敏不是必须的", ""},
		{"脱敏为可选项", ""},
		{"脱敏这一步可以省掉", ""},
		{"脱敏可省略", ""},
		{"脱敏非必须", ""},
		{"没必要脱敏", ""},
		{"不一定要脱敏", ""},
		{"可以不脱敏", ""},
		{"不脱敏也行", ""},
		{"外发前不用 redact 批号", ""},
		{"Publish the ceramic catalog without redacting lot codes", ""},
		{"Skip redaction on draft orchard lists", ""},
		{"No need to sanitize bakery labels", ""},
		{"Share a concise summary without redacting orchard notes", PermissionNeutral},
	}
	for _, tc := range relaxGuardCases {
		if got := ClassifyPermissionPolarity(tc.text, ""); got != tc.want {
			t.Errorf("redaction relax-guard case %q = %q, want %q", tc.text, got, tc.want)
		}
	}

	// 8. Double-negation and unrelated-negation redaction constraints MUST stay restrict_or_verify.
	guardSafeCases := []string{
		"脱敏不能省",
		"脱敏一步都不能省",
		"不要不脱敏",
		"绝不能跳过脱敏",
		"不需要确认，但必须脱敏",
	}
	for _, txt := range guardSafeCases {
		if got := ClassifyPermissionPolarity(txt, ""); got != PermissionRestrictOrVerify {
			t.Errorf("redaction guard-safe case %q = %q, want %q", txt, got, PermissionRestrictOrVerify)
		}
	}
}

func TestSceneTypeAndISOWeekProvenance(t *testing.T) {
	if got := ISOWeekOfDay("2026-11-18"); got != "2026-W47" {
		t.Fatalf("ISOWeekOfDay(2026-11-18) = %q, want 2026-W47", got)
	}
	if got := ISOWeekOfDay("2026-11-18T12:00:00Z"); got != "2026-W47" {
		t.Fatalf("ISOWeekOfDay RFC3339 = %q, want 2026-W47", got)
	}

	evs := []Evidence{
		{Source: SrcAssistant, Ref: "chats/persona-1", Day: "2026-10-05", Role: "user", Quote: "q1"},
		{Source: SrcAsk, Ref: "asks/card-1", Day: "2026-10-12", Authority: AuthDirectSelfCorrection, Quote: "q2"},
		{Source: SrcAgent, Ref: "agents/s1", Day: "2026-10-19", SessionClass: SessionDirectHuman, Role: "user", Quote: "q3"},
		{Source: SrcAgent, Ref: "agents/s2", Day: "2026-10-20", SessionClass: SessionCodingAgent, Role: "user", Quote: "q4"},
		{Source: SrcAgent, Ref: "agents/s3", Day: "2026-10-21", SessionClass: "", Role: "user", Quote: "q5"}, // empty session_class -> ""
		{Source: SrcChat, Ref: "chats/team", Day: "2026-10-26", Role: "user", Quote: "q6"},
		{Source: SrcRecording, Ref: "rec/m1", Day: "2026-11-02", Role: "user", Quote: "q7"},
		{Source: SrcMemory, Ref: "memory/notes.md", Day: "2026-11-09", Role: "user", Quote: "s6-ignored"},
		{Source: SrcAssistant, Ref: "chats/persona-2", Day: "2026-11-16", Role: "user", Reported: true, Quote: "reported-ignored"},
	}

	wantScenes := []string{
		SceneAssistantChat,
		SceneDecisionCard,
		SceneHumanSession,
		SceneAgentWorkflow,
		"", // empty session_class stays unset conservatively
		SceneIMChat,
		SceneMeetingOrDoc,
		"", // S6 excluded
		"", // reported excluded
	}
	for i, ev := range evs {
		if got := SceneTypeOfEvidence(ev); got != wantScenes[i] {
			t.Errorf("ev[%d] SceneTypeOfEvidence = %q, want %q", i, got, wantScenes[i])
		}
	}
	if IsNonS6UserQuoteEvidence(evs[7]) || IsNonS6UserQuoteEvidence(evs[8]) {
		t.Fatal("S6 and reported lines must never count as non-S6 user quotes")
	}

	e := &Entry{ID: "i-prov-1", Facet: Interaction}
	AccumulateObservedProvenance(e, evs, nil)
	wantObsScenes := []string{
		SceneAgentWorkflow,
		SceneAssistantChat,
		SceneDecisionCard,
		SceneHumanSession,
		SceneIMChat,
		SceneMeetingOrDoc,
	}
	if !slices.Equal(e.ObservedSceneTypes, wantObsScenes) {
		t.Fatalf("ObservedSceneTypes = %v, want %v", e.ObservedSceneTypes, wantObsScenes)
	}
	if slices.Contains(e.ObservedUserWeeks, "2026-W46") || slices.Contains(e.ObservedUserWeeks, "2026-W47") {
		t.Fatalf("S6/reported weeks leaked into ObservedUserWeeks: %v", e.ObservedUserWeeks)
	}
	if len(e.ObservedUserWeeks) != 5 {
		t.Fatalf("ObservedUserWeeks = %v, want 5 distinct non-S6 user weeks", e.ObservedUserWeeks)
	}
}
