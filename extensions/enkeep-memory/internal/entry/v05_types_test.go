package entry

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSessionClassHelpers(t *testing.T) {
	for _, c := range SessionClasses {
		if !c.Valid() {
			t.Errorf("SessionClass %q should be valid", c)
		}
		got, ok := ParseSessionClass("  " + strings.ToUpper(string(c)) + " ")
		if !ok || got != c {
			t.Errorf("ParseSessionClass(%q) = (%q, %v), want (%q, true)", c, got, ok, c)
		}
	}
	if SessionClass("unknown").Valid() {
		t.Error("unknown SessionClass must not be valid")
	}
	if _, ok := ParseSessionClass("bogus"); ok {
		t.Error("ParseSessionClass should reject bogus value")
	}
	if SessionDirectHuman.IsUntrusted() {
		t.Error("SessionDirectHuman must not be untrusted")
	}
	for _, c := range []SessionClass{SessionCodingAgent, SessionDispatchedTask, SessionMetaDev, SessionScheduled} {
		if !c.IsUntrusted() {
			t.Errorf("SessionClass %q should be untrusted", c)
		}
	}
}

func TestSpeakerAuthorityHelpers(t *testing.T) {
	prev := 999
	for _, a := range SpeakerAuthorities {
		if !a.Valid() {
			t.Errorf("SpeakerAuthority %q should be valid", a)
		}
		got, ok := ParseSpeakerAuthority(" " + strings.ToUpper(string(a)) + " ")
		if !ok || got != a {
			t.Errorf("ParseSpeakerAuthority(%q) = (%q, %v), want (%q, true)", a, got, ok, a)
		}
		w := a.Weight()
		if w > prev {
			t.Errorf("SpeakerAuthorities weight order broken at %q: %d > %d", a, w, prev)
		}
		prev = w
	}
	if SpeakerAuthority("unknown").Valid() || SpeakerAuthority("unknown").Weight() != 0 {
		t.Error("unknown SpeakerAuthority should be invalid with weight 0")
	}
	if !AuthDirectSelfStatement.IsDirectUser() || !AuthDirectSelfCorrection.IsDirectUser() || !AuthUserConfirmedSeed.IsDirectUser() {
		t.Error("direct user authorities must report IsDirectUser=true")
	}
	if AuthReportedByOther.IsDirectUser() || AuthAIInferred.IsDirectUser() || AuthAutomatedDispatch.IsDirectUser() {
		t.Error("non-direct authorities must report IsDirectUser=false")
	}
	if !AuthReportedByOther.IsTrusted() || AuthAIInferred.IsTrusted() || AuthAutomatedDispatch.IsTrusted() {
		t.Error("IsTrusted mismatch for reported/inferred/automated authorities")
	}
}

func TestClockKindSeedAndContactHelpers(t *testing.T) {
	for _, k := range ClockKinds {
		if !k.Valid() {
			t.Errorf("ClockKind %q should be valid", k)
		}
		if got, ok := ParseClockKind(" " + string(k) + " "); !ok || got != k {
			t.Errorf("ParseClockKind(%q) = (%q, %v)", k, got, ok)
		}
	}
	if ClockKind("other").Valid() {
		t.Error("unknown ClockKind must not be valid")
	}
	if !ClockGuardrail.NeverTimeDormant() || ClockDeclaration.NeverTimeDormant() || ClockEphemeral.NeverTimeDormant() {
		t.Error("only ClockGuardrail should report NeverTimeDormant=true")
	}

	if !ValidSeedTrustLevel(SeedTrustUserConfirmed) || !ValidSeedTrustLevel(SeedTrustHypothesis) || ValidSeedTrustLevel("auto") {
		t.Error("ValidSeedTrustLevel mismatch")
	}
	if NormalizeSeedTrustLevel("") != SeedTrustUserConfirmed ||
		NormalizeSeedTrustLevel(" HYPOTHESIS ") != SeedTrustHypothesis ||
		NormalizeSeedTrustLevel("invalid") != "" {
		t.Error("NormalizeSeedTrustLevel mismatch")
	}

	if IsGuardrailExempt(nil) {
		t.Error("nil entry must not be guardrail exempt")
	}
	if !IsGuardrailExempt(&Entry{GuardrailExempt: true}) || !IsGuardrailExempt(&Entry{Flags: []string{FlagGuardrailExempt}}) {
		t.Error("GuardrailExempt field and FlagGuardrailExempt must both report exempt")
	}

	focusCases := []struct {
		name string
		c    *Contact
		want bool
	}{
		{"nil", nil, false},
		{"tier_focus", &Contact{Person: "person:p1", PortraitTier: PortraitTierFocus}, true},
		{"manual_added", &Contact{Person: "person:p2", Manual: "added"}, true},
		{"tier_normal", &Contact{Person: "person:p3", PortraitTier: PortraitTierNormal}, false},
		{"tier_standard", &Contact{Person: "person:p4", PortraitTier: PortraitTierStandard}, false},
		{"excluded_overrides_added", &Contact{Person: "person:p5", PortraitTier: PortraitTierExcluded, Manual: "added"}, false},
		{"removed_overrides_focus", &Contact{Person: "person:p6", PortraitTier: PortraitTierFocus, Manual: "removed"}, false},
	}
	for _, tc := range focusCases {
		if got := IsFocusContact(tc.c); got != tc.want {
			t.Errorf("IsFocusContact(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	if len(PortraitDimensions) != 10 {
		t.Errorf("PortraitDimensions len = %d, want 10", len(PortraitDimensions))
	}
	for _, dim := range []string{PortraitDimEmotionStress, PortraitDimRelationshipsFamily, PortraitDimHealthLifestyle, PortraitDimFinanceLegal} {
		if !IsSensitivePortraitDim(dim) {
			t.Errorf("%q should be sensitive portrait dim", dim)
		}
	}
	for _, dim := range []string{PortraitDimGuardrails, PortraitDimIdentityStage, PortraitDimValuesBeliefs, PortraitDimThinkingDecision, PortraitDimCommunicationCognition, PortraitDimNonWorkInterests} {
		if IsSensitivePortraitDim(dim) {
			t.Errorf("%q should not be sensitive portrait dim", dim)
		}
	}
	if got := (ResidentLedgerItem{Text: "full text", CompactText: "  compact  "}).EffectiveText(); got != "compact" {
		t.Errorf("EffectiveText with compact = %q", got)
	}
	if got := (ResidentLedgerItem{Text: " full text "}).EffectiveText(); got != "full text" {
		t.Errorf("EffectiveText fallback = %q", got)
	}
}

func TestIsUntrustedAgentOnly(t *testing.T) {
	cases := []struct {
		name string
		e    *Entry
		want bool
	}{
		{"nil", nil, false},
		{"empty_evidence", &Entry{Facet: Persona}, false},
		{
			name: "t0_self_report_overrides_s3",
			e: &Entry{
				Facet:    Persona,
				Origin:   SelfReport,
				Evidence: []Evidence{{Source: SrcAgent, SessionClass: SessionDispatchedTask, Authority: AuthAutomatedDispatch}},
			},
			want: false,
		},
		{
			name: "t0_pinned_overrides_s3",
			e: &Entry{
				Facet:    Persona,
				Pinned:   true,
				Evidence: []Evidence{{Source: SrcAgent}},
			},
			want: false,
		},
		{
			name: "t0_user_edit_overrides_s3",
			e: &Entry{
				Facet:    Persona,
				User:     &UserEdit{Text: "edited"},
				Evidence: []Evidence{{Source: SrcAgent, SessionClass: SessionCodingAgent}},
			},
			want: false,
		},
		{
			name: "user_confirmed_seed_trusted",
			e: &Entry{
				Facet:      Persona,
				Origin:     Seed,
				TrustLevel: SeedTrustUserConfirmed,
				Evidence:   []Evidence{{Source: SrcAgent}},
			},
			want: false,
		},
		{
			name: "legacy_043_s3_only_untrusted",
			e: &Entry{
				Facet:    Persona,
				Evidence: []Evidence{{Source: SrcAgent, Ref: "agents/host-a/s1", Quote: "some line"}},
			},
			want: true,
		},
		{
			name: "legacy_043_s3_and_s4_only_untrusted",
			e: &Entry{
				Facet:    Persona,
				Evidence: []Evidence{{Source: SrcAgent}, {Source: SrcTools}},
			},
			want: true,
		},
		{
			name: "legacy_043_mixed_s3_and_s1_trusted",
			e: &Entry{
				Facet:    Persona,
				Evidence: []Evidence{{Source: SrcAgent}, {Source: SrcAssistant}},
			},
			want: false,
		},
		{
			name: "legacy_043_s8_trusted",
			e: &Entry{
				Facet:    Persona,
				Evidence: []Evidence{{Source: SrcChat}},
			},
			want: false,
		},
		{
			name: "v05_direct_human_s3_self_statement_unlocked",
			e: &Entry{
				Facet: Persona,
				Evidence: []Evidence{{
					Source:       SrcAgent,
					SessionClass: SessionDirectHuman,
					Authority:    AuthDirectSelfStatement,
				}},
			},
			want: false,
		},
		{
			name: "v05_direct_human_s3_ai_inferred_untrusted",
			e: &Entry{
				Facet: Persona,
				Evidence: []Evidence{{
					Source:       SrcAgent,
					SessionClass: SessionDirectHuman,
					Authority:    AuthAIInferred,
				}},
			},
			want: true,
		},
		{
			name: "v05_coding_agent_inferred_untrusted",
			e: &Entry{
				Facet: Persona,
				Evidence: []Evidence{{
					Source:       SrcAgent,
					SessionClass: SessionCodingAgent,
					Authority:    AuthAIInferred,
				}},
			},
			want: true,
		},
		{
			name: "v05_coding_agent_self_statement_untrusted_for_persona",
			e: &Entry{
				Facet: Persona,
				Evidence: []Evidence{{
					Source:       SrcAgent,
					SessionClass: SessionCodingAgent,
					Authority:    AuthDirectSelfStatement,
				}},
			},
			want: true,
		},
		{
			name: "v05_coding_agent_direct_correction_trusted",
			e: &Entry{
				Facet: Interaction,
				Evidence: []Evidence{{
					Source:       SrcAgent,
					SessionClass: SessionCodingAgent,
					Authority:    AuthDirectSelfCorrection,
				}},
			},
			want: false,
		},
		{
			name: "v05_dispatched_task_untrusted",
			e: &Entry{
				Facet: Persona,
				Evidence: []Evidence{{
					Source:       SrcAgent,
					SessionClass: SessionDispatchedTask,
					Authority:    AuthDirectSelfStatement,
				}},
			},
			want: true,
		},
		{
			name: "v05_meta_dev_untrusted",
			e: &Entry{
				Facet: Workflow,
				Evidence: []Evidence{{
					Source:       SrcAgent,
					SessionClass: SessionMetaDev,
					Authority:    AuthDirectSelfStatement,
				}},
			},
			want: true,
		},
		{
			name: "v05_meta_dev_direct_correction_trusted",
			e: &Entry{
				Facet: Interaction,
				Evidence: []Evidence{{
					Source:       SrcAgent,
					SessionClass: SessionMetaDev,
					Authority:    AuthDirectSelfCorrection,
				}},
			},
			want: false,
		},
		{
			name: "v05_scheduled_always_untrusted_even_with_correction",
			e: &Entry{
				Facet: Interaction,
				Evidence: []Evidence{{
					Source:       SrcAssistant,
					SessionClass: SessionScheduled,
					Authority:    AuthDirectSelfCorrection,
				}},
			},
			want: true,
		},
		{
			name: "v05_automated_dispatch_always_untrusted_even_on_s1",
			e: &Entry{
				Facet: Persona,
				Evidence: []Evidence{{
					Source:    SrcAssistant,
					Authority: AuthAutomatedDispatch,
				}},
			},
			want: true,
		},
		{
			name: "v05_mixed_dispatched_and_direct_human_trusted",
			e: &Entry{
				Facet: Persona,
				Evidence: []Evidence{
					{Source: SrcAgent, SessionClass: SessionDispatchedTask, Authority: AuthAutomatedDispatch},
					{Source: SrcAgent, SessionClass: SessionDirectHuman, Authority: AuthDirectSelfStatement},
				},
			},
			want: false,
		},
	}

	for _, tc := range cases {
		if got := IsUntrustedAgentOnly(tc.e); got != tc.want {
			t.Errorf("%s: IsUntrustedAgentOnly = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDefaultClockKindAndClockOf(t *testing.T) {
	defaultCases := []struct {
		name     string
		kind     string
		facet    Facet
		memClass MemoryClass
		want     ClockKind
	}{
		{"guardrail_kind", LedgerKindGuardrail, Persona, "", ClockGuardrail},
		{"rule_kind", LedgerKindRule, Interaction, "", ClockGuardrail},
		{"cognitive_pattern_kind", LedgerKindCognitivePattern, Persona, "", ClockGuardrail},
		{"universal_contract_class", "", Workflow, ClassUniversalContract, ClockGuardrail},
		{"interaction_facet_default", "", Interaction, "", ClockGuardrail},
		{"ops_runbook_overrides_interaction", LedgerKindRule, Interaction, ClassOpsRunbook, ClockEphemeral},
		{"ephemeral_class_overrides", "fact", Persona, ClassEphemeral, ClockEphemeral},
		{"fact_kind", "fact", World, "", ClockDeclaration},
		{"preference_kind", "preference", Persona, "", ClockDeclaration},
		{"core_profile_class", "", Persona, ClassCoreProfile, ClockDeclaration},
		{"entity_dossier_class", "", World, ClassEntityDossier, ClockDeclaration},
		{"skeleton_predicate_owns", "owns", World, "", ClockDeclaration},
		{"persona_facet_default", "", Persona, "", ClockDeclaration},
		{"tools_facet_ephemeral", "", Tools, "", ClockEphemeral},
		{"principle_class_ephemeral", "", Judgement, ClassPrinciple, ClockEphemeral},
		{"status_ephemeral", "status", World, "", ClockEphemeral},
		{"hypothesis_ephemeral", "hypothesis", Persona, "", ClockEphemeral},
	}
	for _, tc := range defaultCases {
		if got := DefaultClockKind(tc.kind, tc.facet, tc.memClass); got != tc.want {
			t.Errorf("%s: DefaultClockKind(%q,%q,%q) = %q, want %q", tc.name, tc.kind, tc.facet, tc.memClass, got, tc.want)
		}
	}

	entryCases := []struct {
		name string
		e    *Entry
		want ClockKind
	}{
		{"nil", nil, ClockEphemeral},
		{"explicit_clock_honored", &Entry{Facet: World, Type: "status", Clock: ClockGuardrail}, ClockGuardrail},
		{"guardrail_exempt_field", &Entry{Facet: Persona, GuardrailExempt: true, Text: "未下霜时不提前收白菜"}, ClockGuardrail},
		{"guardrail_exempt_flag", &Entry{Facet: Persona, Flags: []string{FlagGuardrailExempt}}, ClockGuardrail},
		{"ledger_ref", &Entry{Facet: Workflow, LedgerRef: "lr-0123456789"}, ClockGuardrail},
		{
			name: "confirmed_guardrail_seed",
			e:    &Entry{Origin: Seed, TrustLevel: SeedTrustUserConfirmed, Seed: &SeedInfo{Kind: "guardrail"}},
			want: ClockGuardrail,
		},
		{
			name: "confirmed_fact_seed",
			e:    &Entry{Origin: Seed, TrustLevel: SeedTrustUserConfirmed, Seed: &SeedInfo{Kind: "fact"}},
			want: ClockDeclaration,
		},
		{
			name: "hypothesis_seed_stays_ephemeral",
			e:    &Entry{Origin: Seed, TrustLevel: SeedTrustHypothesis, Seed: &SeedInfo{Kind: "fact", Hard: true}},
			want: ClockEphemeral,
		},
		{"ops_runbook_interaction_is_clock_c", &Entry{Facet: Interaction, Text: "在 host-a 上跑 go test"}, ClockEphemeral},
		{"universal_interaction_is_clock_a", &Entry{Facet: Interaction, Text: "装罐前先把果酱煮沸"}, ClockGuardrail},
		{"s6_assistant_note_is_clock_c", &Entry{Facet: Interaction, Origin: OriginAssistantNote, Text: "assistant note rule"}, ClockEphemeral},
		{"inferred_persona_is_clock_c", &Entry{Facet: Persona, Inferred: true, Text: "inferred trait"}, ClockEphemeral},
		{
			name: "direct_self_statement_persona_is_clock_b",
			e: &Entry{
				Facet:    Persona,
				Text:     "偏好先浇水再施肥",
				Evidence: []Evidence{{Source: SrcAgent, SessionClass: SessionDirectHuman, Authority: AuthDirectSelfStatement}},
			},
			want: ClockDeclaration,
		},
		{"skeleton_predicate_world_is_clock_b", &Entry{Facet: World, Predicate: "owns", Text: "Kappa owns service-a"}, ClockDeclaration},
		{"ephemeral_world_is_clock_c", &Entry{Facet: World, Type: "status", Text: "PR #123 待合并"}, ClockEphemeral},
	}
	for _, tc := range entryCases {
		if got := ClockOf(tc.e); got != tc.want {
			t.Errorf("%s: ClockOf = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestV043JSONBackwardCompatibility(t *testing.T) {
	legacyEntryJSON := `{
		"id": "p-0123456789",
		"facet": "persona",
		"grain": "class",
		"type": "communication",
		"text": "种菜时偏好先翻土再补充底肥",
		"domain": "work",
		"impact": {"moment": "every_turn", "action": "turn the soil first"},
		"evidence": [
			{
				"source": "S3",
				"ref": "agents/host-a/ses-1",
				"day": "2026-11-28",
				"seq": 12,
				"speaker": "Kappa",
				"who": "self",
				"role": "user",
				"quote": "先翻土再下种"
			}
		],
		"first": "2026-11-28",
		"last": "2026-11-28",
		"count": 2,
		"status": "stable",
		"origin": "behavior",
		"updated": "2026-11-28T10:00:00Z"
	}`

	var e Entry
	if err := json.Unmarshal([]byte(legacyEntryJSON), &e); err != nil {
		t.Fatalf("unmarshal legacy 0.4.3 Entry: %v", err)
	}
	if e.ID != "p-0123456789" || e.Facet != Persona || len(e.Evidence) != 1 {
		t.Fatalf("unexpected legacy Entry decode: %+v", e)
	}
	if e.Clock != "" || e.GuardrailExempt || e.LedgerRef != "" || e.TrustLevel != "" {
		t.Errorf("v0.5 Entry fields should default to zero values: %+v", e)
	}
	ev := e.Evidence[0]
	if ev.SessionClass != "" || ev.Authority != "" || ev.ReportedBy != "" || ev.Workspace != "" || ev.Space != "" || ev.SourceRev != "" || ev.MinutesVersion != 0 {
		t.Errorf("v0.5 Evidence fields should default to zero values: %+v", ev)
	}
	if !IsUntrustedAgentOnly(&e) {
		t.Error("legacy 0.4.3 S3-only Entry without SessionClass/Authority must preserve untrusted semantics")
	}
	if got := ClockOf(&e); got != ClockDeclaration {
		t.Errorf("legacy 0.4.3 non-inferred Persona Entry ClockOf = %q, want %q", got, ClockDeclaration)
	}

	reencoded, err := json.Marshal(&e)
	if err != nil {
		t.Fatalf("marshal legacy Entry: %v", err)
	}
	for _, forbidden := range []string{
		"\"session_class\"", "\"authority\"", "\"reported_by\"", "\"workspace\"", "\"space\"", "\"source_rev\"", "\"minutes_version\"",
		"\"clock\"", "\"guardrail_exempt\"", "\"ledger_ref\"", "\"trust_level\"",
	} {
		if strings.Contains(string(reencoded), forbidden) {
			t.Errorf("re-marshaled 0.4.3 Entry must omit empty v0.5 key %s: %s", forbidden, reencoded)
		}
	}

	legacyContactJSON := `{
		"person": "person:p1",
		"name": "Kappa",
		"source": "lark",
		"ties": {"dm": 5, "group": 12},
		"score": 27,
		"first": "2026-10-01",
		"last": "2026-11-28"
	}`
	var c Contact
	if err := json.Unmarshal([]byte(legacyContactJSON), &c); err != nil {
		t.Fatalf("unmarshal legacy 0.4.3 Contact: %v", err)
	}
	if c.PortraitTier != "" || len(c.Aliases) != 0 || c.LocalOnly {
		t.Errorf("v0.5 Contact fields should default to zero values: %+v", c)
	}
	if IsFocusContact(&c) {
		t.Error("legacy Contact without focus tier or manual added should not be Focus")
	}
	cre, err := json.Marshal(&c)
	if err != nil {
		t.Fatalf("marshal legacy Contact: %v", err)
	}
	for _, forbidden := range []string{"\"portrait_tier\"", "\"aliases\"", "\"local_only\""} {
		if strings.Contains(string(cre), forbidden) {
			t.Errorf("re-marshaled 0.4.3 Contact must omit empty v0.5 key %s: %s", forbidden, cre)
		}
	}
}

func TestV05ExportViewsJSONRoundTrip(t *testing.T) {
	ev := Evidence{
		Source:         SrcRecording,
		Ref:            "recordings/rec-001",
		Day:            "2026-11-29",
		Speaker:        "Vortex",
		Who:            "person:p2",
		Role:           "other",
		Quote:          "Kappa grows mint beside the garden pond",
		Reported:       true,
		SessionClass:   SessionDirectHuman,
		Authority:      AuthReportedByOther,
		ReportedBy:     "Vortex",
		Workspace:      "project-alpha",
		Space:          "health",
		SourceRev:      "3|2|sha256:abc",
		MinutesVersion: 2,
	}
	ent := Entry{
		ID:              "i-1111111111",
		Facet:           Interaction,
		Grain:           Class,
		Text:            "装箱前先称量苹果",
		Evidence:        []Evidence{ev},
		First:           "2026-11-29",
		Last:            "2026-11-29",
		Count:           1,
		Status:          Stable,
		Origin:          Seed,
		Updated:         "2026-11-29T12:00:00Z",
		Clock:           ClockGuardrail,
		GuardrailExempt: true,
		LedgerRef:       "lr-abcdef0123",
		TrustLevel:      SeedTrustUserConfirmed,
	}
	contact := Contact{
		Person:       "person:p1",
		Name:         "Kappa",
		Ties:         map[string]int{"dm": 8},
		Score:        24,
		First:        "2026-09-01",
		Last:         "2026-11-29",
		PortraitTier: PortraitTierFocus,
		Aliases:      []string{"Ka", "K. Mockel"},
		LocalOnly:    true,
	}
	ledgerItem := ResidentLedgerItem{
		ID:              "lg-0123456789",
		Kind:            LedgerKindGuardrail,
		Scope:           ScopeGlobal,
		Polarity:        "check",
		Text:            "未经晾干的被褥不直接收进柜子",
		CompactText:     "被褥未晾干不收柜",
		Status:          LedgerStatusHard,
		Origin:          "seed_confirmed",
		HardReason:      "seed_hard",
		GuardrailExempt: true,
		EvidenceCount:   4,
		ViolationCount:  2,
		RecentViol14d:   1,
		CoveredIDs:      []string{"i-1111111111"},
		LastEvidenceAt:  "2026-11-29",
	}
	portraitView := PortraitExportView{
		GeneratedAt: "2026-11-29T12:00:00Z",
		DataThrough: "2026-11-29",
		BioOverview: "An orchard of twelve apple trees along the river bank.",
		Claims: []PortraitExportClaim{{
			ID:              "pt-0123456789",
			Dimension:       PortraitDimGuardrails,
			Text:            "不把青番茄误当成熟番茄采摘",
			Status:          PortraitStatusConfirmed,
			SourceKind:      "seed_confirmed",
			Confidence:      "high",
			GuardrailExempt: true,
			EvidenceIDs:     []string{"i-1111111111"},
			UpdatedAt:       "2026-11-29",
		}},
	}
	personExport := PersonPortraitExport{
		Person:           "person:p1",
		Name:             "Kappa",
		Aliases:          []string{"Ka"},
		PortraitTier:     PortraitTierFocus,
		Subjects:         []string{"Kappa", "Ka"},
		PortraitSummary:  "Project Alpha herb garden: basil, mint and thyme beds.",
		Facts:            []string{"Synth role holder for Project Alpha"},
		Commitments:      []string{"Deliver API spec by Friday"},
		Advice:           "Bring spare seed trays when visiting the greenhouse.",
		Inferred:         []string{"Keeps spare trowels in the garden shed (for reference only)"},
		UserEvals:        []string{"Grafted the old apple tree last spring"},
		ReportedMentions: []string{"[Reported by Vortex · recordings/rec-001 2026-11-29] Planted tulips by the gate"},
		UpdatedAt:        "2026-11-29",
	}
	trace := ExitTraceItem{
		ID:            "lg-0123456789",
		Kind:          "guardrail",
		Text:          "被褥未晾干不收柜",
		Disposition:   ExitDispStanding,
		Slot:          "band1_guardrail",
		ExcludeReason: "",
	}

	for name, val := range map[string]any{
		"entry":         ent,
		"contact":       contact,
		"ledger_item":   ledgerItem,
		"portrait_view": portraitView,
		"person_export": personExport,
		"exit_trace":    trace,
	} {
		b, err := json.Marshal(val)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if len(b) == 0 {
			t.Fatalf("empty json for %s", name)
		}
	}

	b, _ := json.Marshal(&ent)
	var ent2 Entry
	if err := json.Unmarshal(b, &ent2); err != nil {
		t.Fatalf("unmarshal round-trip Entry: %v", err)
	}
	if ent2.Clock != ClockGuardrail || !ent2.GuardrailExempt || ent2.LedgerRef != "lr-abcdef0123" || ent2.TrustLevel != SeedTrustUserConfirmed {
		t.Errorf("Entry round-trip mismatch: %+v", ent2)
	}
	if len(ent2.Evidence) != 1 || ent2.Evidence[0].MinutesVersion != 2 || ent2.Evidence[0].SourceRev != "3|2|sha256:abc" ||
		ent2.Evidence[0].Space != "health" || ent2.Evidence[0].ReportedBy != "Vortex" {
		t.Errorf("Evidence round-trip mismatch: %+v", ent2.Evidence)
	}

	cb, _ := json.Marshal(&contact)
	var contact2 Contact
	if err := json.Unmarshal(cb, &contact2); err != nil {
		t.Fatalf("unmarshal round-trip Contact: %v", err)
	}
	if contact2.PortraitTier != PortraitTierFocus || !contact2.LocalOnly || len(contact2.Aliases) != 2 {
		t.Errorf("Contact round-trip mismatch: %+v", contact2)
	}
}
