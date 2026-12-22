package stance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

func TestValidateAndClassify_RejectsAIOperationRules(t *testing.T) {
	ctx := SpeakerContext{
		Source:          "S1",
		Ref:             "chats/session-1",
		Day:             "2026-12-10",
		SpeakerStatus:   SpeakerVerifiedSelf,
		SpeakerVerified: true,
	}

	aiCases := []Candidate{
		{
			// Layer 1: explicit model flag is_assistant_instruction=true rejects even implicit phrasing.
			Layer:                  LayerStance,
			Domain:                 DomainWork,
			Topic:                  "number formatting",
			TopicAliases:           []string{"display style"},
			StanceSummary:          "Format numbers using thousand separators",
			Quote:                  "format numbers using thousand separators",
			Confidence:             ConfidenceHigh,
			IsAssistantInstruction: true,
		},
		{
			Layer:              LayerDomainPrinciple,
			Domain:             DomainWork,
			Topic:              "reply structure",
			StanceSummary:      "The assistant must include a summary table in every reply",
			ReasoningPrinciple: "Structured replies save reading time",
			Counterexample:     "One-line acknowledgments",
			Quote:              "include a summary table in every reply",
			Confidence:         ConfidenceHigh,
		},
		{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "reply formatting",
			TopicAliases:  []string{"response format"},
			StanceSummary: "Assistant replies should omit boilerplate greetings",
			Quote:         "omit boilerplate greetings in replies",
			Confidence:    ConfidenceHigh,
		},
		{
			// Multi-sentence ASCII split (". ") + explicit reply-to-me.
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "measurement units",
			TopicAliases:  []string{"unit style"},
			StanceSummary: "Be brief. Always reply to me in metric units.",
			Quote:         "always reply to me in metric units",
			Confidence:    ConfidenceHigh,
		},
		{
			// Curly apostrophe normalization + when replying to me.
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "wording style",
			TopicAliases:  []string{"abbreviations"},
			StanceSummary: "Don’t use abbreviations when replying to me",
			Quote:         "don't use abbreviations when replying to me",
			Confidence:    ConfidenceHigh,
		},
		{
			// Second-person "you" + strict modal + format/reply action.
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "numeric formatting",
			TopicAliases:  []string{"thousand separators"},
			StanceSummary: "You should always format numbers with thousand separators when replying",
			Quote:         "format numbers with thousand separators when replying",
			Confidence:    ConfidenceHigh,
		},
		{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "数字格式",
			TopicAliases:  []string{"千分位"},
			StanceSummary: "请用千分位格式回复数字",
			Quote:         "请用千分位格式回复数字",
			Confidence:    ConfidenceHigh,
		},
		{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "回复尾注",
			TopicAliases:  []string{"天气提示"},
			StanceSummary: "助手每次回复末尾附一句天气提示",
			Quote:         "助手每次回复末尾附一句天气提示",
			Confidence:    ConfidenceHigh,
		},
		{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "措辞风格",
			TopicAliases:  []string{"缩略词"},
			StanceSummary: "你回复时不要用缩略词",
			Quote:         "你回复时不要用缩略词",
			Confidence:    ConfidenceHigh,
		},
		{
			Layer:              LayerDomainPrinciple,
			Domain:             DomainWork,
			Topic:              "回答前提",
			StanceSummary:      "AI助手必须先列出计算假设再给结果",
			ReasoningPrinciple: "便于核对前提条件",
			Counterexample:     "简单查表问题除外",
			Quote:              "AI助手必须先列出计算假设再给结果",
			Confidence:         ConfidenceHigh,
		},
	}

	for i, cand := range aiCases {
		_, reason := ValidateAndClassify(cand, ctx)
		if reason != RejectAIRule {
			t.Errorf("case %d (%q): got reject=%q, want %q", i, cand.StanceSummary, reason, RejectAIRule)
		}
	}
}

func TestIsAIOperationRule_DoesNotBlockDomainStances(t *testing.T) {
	// Real-world domain, business, clinical, engineering, and industry stances —
	// including stances mentioning AI, voice assistants, agent frameworks, robots,
	// distributors, customer service, code, tests, budgets, contracts, or reports —
	// MUST NEVER be false-positively rejected by the Go guardrail.
	domainCases := []struct {
		topic   string
		summary string
	}{
		// All 13 domain/business stances that broad wordlists must never misclassify:
		{"医疗影像", "AI 必须作为辅助诊断工具，诊断结论须由医生确认"},
		{"代码质量", "对我来说，代码可读性比极致性能更重要"},
		{"测试指标", "对我而言，测试覆盖率不是衡量质量的核心指标"},
		{"渠道报价", "代理商必须先确认库存再报价"},
		{"保险核保", "代理人必须先确认投保人身份再出单"},
		{"工业产线", "机器人必须先通过安全测试才能进入产线"},
		{"采购流程", "先确认预算再启动采购"},
		{"合同审核", "提交前必须经法务审核合同条款"},
		{"财报披露", "汇报口径应统一按季度披露"},
		{"客户服务", "回答客户投诉时先共情再给方案"},
		{"call center", "The agent must confirm the caller's identity before answering account questions"},
		{"medical screening", "AI may report false positives in screening, so radiologists must review"},
		{"clinical ai", "AI should pass the same clinical tests as radiologists before deployment"},
		// All 7 AI / voice / platform / framework business stances:
		{"医疗影像", "AI 必须作为辅助诊断工具，不得替代医生的最终判断"},
		{"智能座舱", "车载语音助手必须优先保证离线可用"},
		{"企业服务", "智能体平台应该优先支持私有化部署"},
		{"clinical ai", "AI should augment radiologists rather than replace them"},
		{"voice product", "Voice assistant adoption should be measured by weekly retention"},
		{"copilot market", "We should target mid-market accounts first"},
		{"agent ecosystem", "Agent frameworks must expose tools through open protocols"},
		// Human medical/research assistant compound guard + other domain stances:
		{"临床规范", "助手医师必须由主治医师复核处方"},
		{"内容审核", "AI在排序阶段不替代人工审核"},
		{"架构演进", "系统可扩展性必须优先于短期指标"},
		{"浏览器生态", "Browser extension growth should be measured by retention"},
		{"多模型架构", "多模型架构优先用统一路由降低维护成本"},
		{"模型选型", "模型选型先看延迟与稳定性再看理论上限"},
		{"regional failover", "Router failover should prioritize regional latency over global rebalancing"},
		{"finance ops", "Weekly financial reporting should include cashflow variance"},
		{"ux architecture", "Information architecture needs clearer navigation hierarchy"},
	}

	for _, tc := range domainCases {
		if IsAIOperationRule(tc.topic, tc.summary, "Industry trade-off", "Small prototypes") {
			t.Errorf("domain stance wrongly blocked as AI rule: topic=%q summary=%q", tc.topic, tc.summary)
		}
	}
}

func TestValidateAndClassify_AcceptsDomainPrincipleAndStance(t *testing.T) {
	ctx := SpeakerContext{
		Source:          "docs",
		Ref:             "docs/design-note-01",
		Day:             "2026-12-11",
		SpeakerStatus:   SpeakerVerifiedSelf,
		SpeakerVerified: true,
		Projects:        []string{"atlas-core"},
		UnitBody:        "Separate lifecycles belong in separate files so one experiment cannot corrupt the core state. Weekly small releases beat quarterly big-bang drops on atlas-core.",
	}

	dpCand := Candidate{
		Layer:              LayerDomainPrinciple,
		Domain:             DomainWork,
		Topic:              "storage isolation",
		StanceSummary:      "Keep independent lifecycles in physically separate state files rather than sharing one mutable store",
		ReasoningPrinciple: "Independent rollback and blast-radius isolation outweigh minor schema duplication",
		Counterexample:     "Tightly coupled transactional invariants that require single-file atomic updates",
		Quote:              "separate lifecycles belong in separate files so one experiment cannot corrupt the core state",
		Confidence:         ConfidenceHigh,
	}
	rec, reason := ValidateAndClassify(dpCand, ctx)
	if reason != RejectNone {
		t.Fatalf("domain_principle rejected unexpectedly: %s", reason)
	}
	if !strings.HasPrefix(rec.ID, "dp-") {
		t.Errorf("domain_principle ID = %q, want dp-* prefix", rec.ID)
	}
	if rec.Status != StatusActive || rec.Confidence != ConfidenceHigh || !rec.HasVerifiedSelfSource() {
		t.Errorf("unexpected status/confidence/verified: %+v", rec)
	}

	stCand := Candidate{
		Layer:              LayerStance,
		Domain:             DomainWork,
		Topic:              "release cadence",
		TopicAliases:       []string{"shipping rhythm"},
		Projects:           []string{"atlas-core"},
		StanceSummary:      "Prefer weekly small batched releases over quarterly monolith drops for atlas-core",
		ReasoningPrinciple: "Smaller batches shorten feedback loops and simplify bisecting regressions",
		Counterexample:     "Breaking wire-protocol migrations that require coordinated client upgrades",
		Quote:              "weekly small releases beat quarterly big-bang drops on atlas-core",
		Confidence:         ConfidenceMedium,
	}
	stRec, reason := ValidateAndClassify(stCand, ctx)
	if reason != RejectNone {
		t.Fatalf("stance rejected unexpectedly: %s", reason)
	}
	if !strings.HasPrefix(stRec.ID, "st-") {
		t.Errorf("stance ID = %q, want st-* prefix", stRec.ID)
	}
	if stRec.Status != StatusActive || stRec.Confidence != ConfidenceMedium {
		t.Errorf("unexpected stance status/confidence: %+v", stRec)
	}
}

func TestValidateAndClassify_QuoteVerificationAndOtherSpeakerRejection(t *testing.T) {
	t.Run("fabricated quote absent from UnitBody rejected", func(t *testing.T) {
		ctx := SpeakerContext{
			Source:          "docs",
			Ref:             "docs/rfc-01",
			Day:             "2026-12-12",
			SpeakerStatus:   SpeakerVerifiedSelf,
			SpeakerVerified: true,
			Projects:        []string{"atlas-core"},
			UnitBody:        "We decided to keep our API schemas strictly additive across minor releases.",
		}
		_, reason := ValidateAndClassify(Candidate{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "api versioning",
			Projects:      []string{"atlas-core"},
			StanceSummary: "Keep API schemas strictly additive",
			Quote:         "totally fabricated sentence that never appeared in the document",
		}, ctx)
		if reason != RejectMissingQuote {
			t.Fatalf("got %q, want %q", reason, RejectMissingQuote)
		}
	})

	t.Run("punctuation or emoji only UnitBody rejects fabricated quote", func(t *testing.T) {
		ctx := SpeakerContext{
			Source:          "docs",
			Ref:             "docs/emoji-only",
			Day:             "2026-12-12",
			SpeakerStatus:   SpeakerVerifiedSelf,
			SpeakerVerified: true,
			Projects:        []string{"atlas-core"},
			UnitBody:        "😀🎉...!!!",
		}
		_, reason := ValidateAndClassify(Candidate{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "api versioning",
			Projects:      []string{"atlas-core"},
			StanceSummary: "Keep API schemas strictly additive",
			Quote:         "fabricated quote on emoji-only body",
		}, ctx)
		if reason != RejectMissingQuote {
			t.Fatalf("got %q, want %q", reason, RejectMissingQuote)
		}
	})

	t.Run("quote attributed to OtherLines rejected as other_speaker", func(t *testing.T) {
		ctx := SpeakerContext{
			Source:          "S2",
			Ref:             "chats/group-1",
			Day:             "2026-12-12",
			SpeakerStatus:   SpeakerVerifiedSelf,
			SpeakerVerified: true,
			Projects:        []string{"atlas-core"},
			UnitBody:        "[OWNER] Keep schemas additive.\n[OTHER] Rewrite the entire service from scratch.",
			OwnerLines:      []string{"Keep schemas additive."},
			OtherLines:      []string{"Rewrite the entire service from scratch."},
		}
		_, reason := ValidateAndClassify(Candidate{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "service rewrite",
			Projects:      []string{"atlas-core"},
			StanceSummary: "Rewrite the entire service from scratch",
			Quote:         "Rewrite the entire service from scratch",
		}, ctx)
		if reason != RejectOtherSpeaker {
			t.Fatalf("got %q, want %q", reason, RejectOtherSpeaker)
		}
	})

	t.Run("unknown speaker quote downgraded to tentative_unverified with confirm tail note", func(t *testing.T) {
		ctx := SpeakerContext{
			Source:          "S2",
			Ref:             "chats/group-2",
			Day:             "2026-12-12",
			SpeakerStatus:   SpeakerVerifiedSelf,
			SpeakerVerified: true,
			Projects:        []string{"atlas-core"},
			UnitBody:        "[OWNER] Keep schemas additive.\nUnattributed note: prefer small rollout batches.",
			OwnerLines:      []string{"Keep schemas additive."},
		}
		rec, reason := ValidateAndClassify(Candidate{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "rollout size",
			Projects:      []string{"atlas-core"},
			StanceSummary: "Prefer small rollout batches for atlas-core",
			Quote:         "prefer small rollout batches",
			Confidence:    ConfidenceHigh,
		}, ctx)
		if reason != RejectNone {
			t.Fatalf("unexpected reject: %s", reason)
		}
		if rec.Status != StatusTentativeUnverified || rec.HasVerifiedSelfSource() {
			t.Fatalf("expected tentative_unverified, got status=%q verified=%v", rec.Status, rec.HasVerifiedSelfSource())
		}
		view := ExportViewFromRecord(rec)
		if !strings.Contains(view.Text, "（来源未标说话人，引用须向用户确认）") {
			t.Errorf("unverified export text missing confirmation tail note: %q", view.Text)
		}
	})
}

func TestValidateAndClassify_AnchoringAndCompletenessGates(t *testing.T) {
	ctx := SpeakerContext{
		Source:          "S1",
		Ref:             "chats/room-1",
		Day:             "2026-12-12",
		SpeakerStatus:   SpeakerVerifiedSelf,
		SpeakerVerified: true,
	}

	t.Run("stance without project/entity/alias anchor", func(t *testing.T) {
		_, reason := ValidateAndClassify(Candidate{
			Layer:         LayerStance,
			Domain:        DomainWork,
			Topic:         "remote work",
			StanceSummary: "Async written updates scale better than daily standup meetings",
			Quote:         "written updates scale better than daily meetings",
		}, ctx)
		if reason != RejectMissingAnchor {
			t.Fatalf("got %q, want %q", reason, RejectMissingAnchor)
		}
	})

	t.Run("domain_principle without counterexample", func(t *testing.T) {
		_, reason := ValidateAndClassify(Candidate{
			Layer:              LayerDomainPrinciple,
			Domain:             DomainWork,
			Topic:              "hiring bar",
			StanceSummary:      "Optimize engineering hiring for ownership and clear communication",
			ReasoningPrinciple: "High-ownership teammates reduce coordination overhead",
			Quote:              "hire for ownership and clarity over raw puzzle speed",
		}, ctx)
		if reason != RejectMissingCounterexample {
			t.Fatalf("got %q, want %q", reason, RejectMissingCounterexample)
		}
	})

	t.Run("vague personality trait", func(t *testing.T) {
		_, reason := ValidateAndClassify(Candidate{
			Layer:         LayerStance,
			Domain:        DomainGeneral,
			Topic:         "style",
			TopicAliases:  []string{"personality"},
			StanceSummary: "User is pragmatic",
			Quote:         "I try to be pragmatic",
		}, ctx)
		if reason != RejectVaguePersonality {
			t.Fatalf("got %q, want %q", reason, RejectVaguePersonality)
		}
	})

	t.Run("verbatim paraphrase of single quote", func(t *testing.T) {
		quote := "Always benchmark tail latency before changing the storage engine layout"
		_, reason := ValidateAndClassify(Candidate{
			Layer:              LayerDomainPrinciple,
			Domain:             DomainWork,
			Topic:              "performance benchmarking",
			StanceSummary:      quote,
			ReasoningPrinciple: "Tail latency regressions hide behind mean numbers",
			Counterexample:     "Throwaway prototypes",
			Quote:              quote,
		}, ctx)
		if reason != RejectParaphrase {
			t.Fatalf("got %q, want %q", reason, RejectParaphrase)
		}
	})
}

func TestValidateAndClassify_SpeakerVerifiabilityDowngrade(t *testing.T) {
	cases := []struct {
		name      string
		spkStatus string
	}{
		{"unverified_recap", SpeakerUnverifiedRecap},
		{"reported", SpeakerReported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := SpeakerContext{
				Source:          "S11",
				Ref:             "recordings/rec-200",
				Day:             "2026-12-12",
				SpeakerStatus:   tc.spkStatus,
				SpeakerVerified: false,
				Projects:        []string{"horizon-web"},
			}
			cand := Candidate{
				Layer:         LayerStance,
				Domain:        DomainWork,
				Topic:         "pricing model",
				Projects:      []string{"horizon-web"},
				StanceSummary: "Prefer usage-based tiers over flat enterprise seats for horizon-web",
				Confidence:    ConfidenceHigh,
				SourceRefs: []SourceRef{{
					Source:          "S11",
					Ref:             "recordings/rec-200",
					Day:             "2026-12-12",
					Quote:           "usage-based tiers fit horizon-web better than flat seats",
					SpeakerStatus:   SpeakerVerifiedSelf,
					SpeakerVerified: true,
				}},
			}
			rec, reason := ValidateAndClassify(cand, ctx)
			if reason != RejectNone {
				t.Fatalf("unexpected reject: %s", reason)
			}
			if rec.Status != StatusTentativeUnverified {
				t.Errorf("status = %q, want %q", rec.Status, StatusTentativeUnverified)
			}
			if rec.Confidence != ConfidenceTentative {
				t.Errorf("confidence = %q, want %q", rec.Confidence, ConfidenceTentative)
			}
			if rec.HasVerifiedSelfSource() {
				t.Errorf("HasVerifiedSelfSource() = true, want false")
			}
			view := ExportViewFromRecord(rec)
			if view.SpeakerVerified {
				t.Errorf("exported view SpeakerVerified = true, want false")
			}
			if view.Rank != RankUnverifiedMin {
				t.Errorf("exported view rank = %d, want %d", view.Rank, RankUnverifiedMin)
			}
			if !strings.HasPrefix(view.Text, "[未核实说话人·参考]") {
				t.Errorf("exported text missing unverified prefix: %q", view.Text)
			}
			if !strings.Contains(view.Text, "（来源未标说话人，引用须向用户确认）") {
				t.Errorf("exported text missing confirmation tail note: %q", view.Text)
			}
		})
	}
}

func TestModelAllowlistDenylistAndCLIValidators(t *testing.T) {
	forbidden := []string{
		"gpt-5.4", "openai/gpt-4o", "o1preview", "o1-preview", "o3", "o3@2025",
		"o3-mini", "o4mini", "o4-mini", "o5", "codex-latest", "chatgpt-4o-latest",
		"davinci-002", "babbage-002", "computer-use-preview", "omni-moderation-latest",
		"azure/my-deployment", "azure:gpt",
	}
	for _, m := range forbidden {
		if !IsForbiddenGPTModel(m) {
			t.Errorf("IsForbiddenGPTModel(%q) = false, want true", m)
		}
		if IsAllowedStanceModel(m) {
			t.Errorf("IsAllowedStanceModel(%q) = true, want false", m)
		}
	}

	// Unallowlisted custom alias fails closed even though it lacks "gpt".
	for _, unallowed := range []string{"custom-corp-alias", "my-default", "openai/gemini-2.5-flash", "azure/claude-haiku-5-5"} {
		if IsAllowedStanceModel(unallowed) {
			t.Errorf("IsAllowedStanceModel(%q) = true, want false", unallowed)
		}
	}

	for _, allowed := range []string{"gemini-2.5-flash", "google/gemini-2.5-pro", "claude-sonnet-5-5", "anthropic/claude-haiku-5-5"} {
		if !IsAllowedStanceModel(allowed) {
			t.Errorf("IsAllowedStanceModel(%q) = false, want true", allowed)
		}
	}

	// Chain post-assertion checks.
	chain := []string{"gemini-2.5-flash", "claude-haiku-5-5"}
	if !ModelMatchesAllowedChain("gemini-2.5-flash", chain) {
		t.Errorf("exact chain match failed")
	}
	if !ModelMatchesAllowedChain("google/gemini-2.5-flash-001", chain) {
		t.Errorf("versioned provider-prefixed match failed")
	}
	if ModelMatchesAllowedChain("gpt-5.4", chain) || ModelMatchesAllowedChain("claude-opus-5-5", chain) || ModelMatchesAllowedChain("", chain) {
		t.Errorf("out-of-chain or empty model wrongly matched")
	}

	// CLI provider & model-cmd validators.
	for _, badProv := range []string{"openai", "OpenAI-Proxy", "azure", "azure-openai", "codex"} {
		if err := ValidateCLIProvider(badProv); !errors.Is(err, ErrNoAllowedModel) {
			t.Errorf("ValidateCLIProvider(%q) = %v, want ErrNoAllowedModel", badProv, err)
		}
	}
	for _, okProv := range []string{"", "anthropic", "google"} {
		if err := ValidateCLIProvider(okProv); err != nil {
			t.Errorf("ValidateCLIProvider(%q) unexpected err: %v", okProv, err)
		}
	}
	for _, badCmd := range []string{"", "codex", "/usr/local/bin/codex", "openai", "custom-wrapper"} {
		if err := ValidateCLIModelCmd(badCmd); !errors.Is(err, ErrNoAllowedModel) {
			t.Errorf("ValidateCLIModelCmd(%q) = %v, want ErrNoAllowedModel", badCmd, err)
		}
	}
	for _, okCmd := range []string{"claude", "/usr/local/bin/gemini", "pi"} {
		if err := ValidateCLIModelCmd(okCmd); err != nil {
			t.Errorf("ValidateCLIModelCmd(%q) unexpected err: %v", okCmd, err)
		}
	}
}

func TestSanitizeNoGPTRoute(t *testing.T) {
	orig := &model.Route{
		Primary:   []string{"gpt-5.4", "gemini-2.5-flash", "openai/o3-mini", "custom-unknown-alias"},
		Long:      "o4mini",
		Short:     "claude-haiku-5-5",
		Fallback:  []string{"o1preview", "claude-sonnet-5-5", "codex-mini", "o3@2025"},
		LongAbove: 16000,
		Timeout:   180,
	}
	origPrimary := slices.Clone(orig.Primary)
	clean, err := SanitizeNoGPTRoute(orig)
	if err != nil {
		t.Fatalf("SanitizeNoGPTRoute failed: %v", err)
	}
	if !slices.Equal(orig.Primary, origPrimary) {
		t.Fatalf("input route Primary was mutated: %v", orig.Primary)
	}
	if !slices.Equal(clean.Primary, []string{"gemini-2.5-flash"}) {
		t.Errorf("clean.Primary = %v, want [gemini-2.5-flash]", clean.Primary)
	}
	if clean.Long != "" {
		t.Errorf("clean.Long = %q, want empty", clean.Long)
	}
	if clean.Short != "claude-haiku-5-5" {
		t.Errorf("clean.Short = %q, want claude-haiku-5-5", clean.Short)
	}
	if !slices.Equal(clean.Fallback, []string{"claude-sonnet-5-5"}) {
		t.Errorf("clean.Fallback = %v, want [claude-sonnet-5-5]", clean.Fallback)
	}

	chain, err := RouteChainForEstimate(orig, 20000)
	if err != nil {
		t.Fatalf("RouteChainForEstimate failed: %v", err)
	}
	if !slices.Equal(chain, []string{"gemini-2.5-flash", "claude-haiku-5-5", "claude-sonnet-5-5"}) {
		t.Errorf("chain = %v", chain)
	}

	gptOnly := &model.Route{
		Primary:  []string{"gpt-5.4", "openai/gpt-4o", "custom-alias"},
		Long:     "o3",
		Short:    "o5",
		Fallback: []string{"codex-latest"},
	}
	if _, err := SanitizeNoGPTRoute(gptOnly); !errors.Is(err, ErrNoAllowedModel) {
		t.Errorf("GPT-only route err = %v, want ErrNoAllowedModel", err)
	}
}

func TestStoreAtomicPersistenceAndSupersedesGuards(t *testing.T) {
	dir := t.TempDir()
	st := NewState()

	r1 := Record{
		Layer:              LayerStance,
		Domain:             DomainWork,
		Topic:              "deployment topology",
		Projects:           []string{"nova-api"},
		StanceSummary:      "Run nova-api as a single regional cluster during early rollout",
		ReasoningPrinciple: "Single cluster minimizes early ops overhead",
		Counterexample:     "Multi-region compliance mandates",
		SourceRefs: []SourceRef{{
			Source:          "docs",
			Ref:             "docs/rfc-01",
			Day:             "2026-12-05",
			Quote:           "start nova-api as a single regional cluster",
			SpeakerStatus:   SpeakerVerifiedSelf,
			SpeakerVerified: true,
		}},
		UpdatedAt:  "2026-12-05T10:00:00Z",
		Confidence: ConfidenceMedium,
		Status:     StatusActive,
	}
	r1.ID = DeterministicID(r1.Layer, r1.Domain, r1.Topic, r1.StanceSummary)

	act, err := st.Upsert(r1)
	if err != nil || act != "inserted" {
		t.Fatalf("first upsert = (%q, %v), want (inserted, nil)", act, err)
	}
	act, err = st.Upsert(r1)
	if err != nil || act != "unchanged" {
		t.Fatalf("second upsert = (%q, %v), want (unchanged, nil)", act, err)
	}

	// Guard 1: Dangling supersedes ID is cleared before persistence.
	rDangling := Record{
		Layer:         LayerStance,
		Domain:        DomainWork,
		Topic:         "logging format",
		Projects:      []string{"nova-api"},
		StanceSummary: "Emit structured JSON logs for nova-api",
		Supersedes:    "st-doesnotexist",
		SourceRefs: []SourceRef{{
			Source: "docs", Ref: "docs/rfc-log", Day: "2026-12-06",
			Quote: "emit structured JSON logs", SpeakerStatus: SpeakerVerifiedSelf, SpeakerVerified: true,
		}},
		UpdatedAt:  "2026-12-06T10:00:00Z",
		Confidence: ConfidenceMedium,
		Status:     StatusActive,
	}
	rDangling.ID = DeterministicID(rDangling.Layer, rDangling.Domain, rDangling.Topic, rDangling.StanceSummary)
	if _, err := st.Upsert(rDangling); err != nil {
		t.Fatalf("dangling supersedes upsert err: %v", err)
	}
	if st.Records[rDangling.ID].Supersedes != "" {
		t.Errorf("dangling supersedes was not cleared: %q", st.Records[rDangling.ID].Supersedes)
	}

	// Guard 2: Cross-layer or unrelated-topic supersedes cannot supersede r1.
	rWrongTopic := Record{
		Layer:         LayerStance,
		Domain:        DomainWork,
		Topic:         "unrelated billing topic",
		Projects:      []string{"nova-api"},
		StanceSummary: "Bill enterprise customers quarterly",
		Supersedes:    r1.ID,
		SourceRefs: []SourceRef{{
			Source: "docs", Ref: "docs/rfc-bill", Day: "2026-12-08",
			Quote: "bill enterprise customers quarterly", SpeakerStatus: SpeakerVerifiedSelf, SpeakerVerified: true,
		}},
		UpdatedAt:  "2026-12-08T10:00:00Z",
		Confidence: ConfidenceHigh,
		Status:     StatusActive,
	}
	rWrongTopic.ID = DeterministicID(rWrongTopic.Layer, rWrongTopic.Domain, rWrongTopic.Topic, rWrongTopic.StanceSummary)
	if _, err := st.Upsert(rWrongTopic); err != nil {
		t.Fatalf("unrelated topic upsert err: %v", err)
	}
	if st.Records[r1.ID].Status != StatusActive || st.Records[rWrongTopic.ID].Supersedes != "" {
		t.Errorf("unrelated topic wrongly superseded r1: r1.status=%q wrong.supersedes=%q",
			st.Records[r1.ID].Status, st.Records[rWrongTopic.ID].Supersedes)
	}

	// Guard 3: Older/equal UpdatedAt cannot supersede newer r1.
	rOlder := Record{
		Layer:         LayerStance,
		Domain:        DomainWork,
		Topic:         "deployment topology",
		Projects:      []string{"nova-api"},
		StanceSummary: "Backdated older topology idea",
		Supersedes:    r1.ID,
		SourceRefs: []SourceRef{{
			Source: "docs", Ref: "docs/rfc-00", Day: "2026-12-01",
			Quote: "backdated older topology idea", SpeakerStatus: SpeakerVerifiedSelf, SpeakerVerified: true,
		}},
		UpdatedAt:  "2026-12-01T10:00:00Z",
		Confidence: ConfidenceHigh,
		Status:     StatusActive,
	}
	rOlder.ID = DeterministicID(rOlder.Layer, rOlder.Domain, rOlder.Topic, rOlder.StanceSummary)
	if _, err := st.Upsert(rOlder); err != nil {
		t.Fatalf("older supersedes upsert err: %v", err)
	}
	if st.Records[r1.ID].Status != StatusActive || st.Records[rOlder.ID].Supersedes != "" {
		t.Errorf("backdated record wrongly superseded newer r1: r1.status=%q older.supersedes=%q",
			st.Records[r1.ID].Status, st.Records[rOlder.ID].Supersedes)
	}

	// Guard 4: Same-ID unverified update cannot overwrite verified r1's ReasoningPrinciple / Counterexample / Where.
	rSameIDUnverified := r1.Clone()
	rSameIDUnverified.ReasoningPrinciple = "POISONED UNVERIFIED REASONING"
	rSameIDUnverified.Counterexample = "POISONED COUNTEREXAMPLE"
	rSameIDUnverified.Where = &WhereHint{Mode: WhereModeAny}
	rSameIDUnverified.SourceRefs = []SourceRef{{
		Source: "S11", Ref: "recordings/rec-unv", Day: "2026-12-07",
		Quote: "recap says single cluster", SpeakerStatus: SpeakerUnverifiedRecap, SpeakerVerified: false,
	}}
	rSameIDUnverified.Status = StatusTentativeUnverified
	rSameIDUnverified.Confidence = ConfidenceTentative
	rSameIDUnverified.UpdatedAt = "2026-12-07T10:00:00Z"
	if _, err := st.Upsert(rSameIDUnverified); err != nil {
		t.Fatalf("same-id unverified upsert err: %v", err)
	}
	if st.Records[r1.ID].ReasoningPrinciple != "Single cluster minimizes early ops overhead" {
		t.Errorf("unverified update overwrote verified ReasoningPrinciple: %q", st.Records[r1.ID].ReasoningPrinciple)
	}
	if st.Records[r1.ID].Counterexample != "Multi-region compliance mandates" {
		t.Errorf("unverified update overwrote verified Counterexample: %q", st.Records[r1.ID].Counterexample)
	}
	if len(st.Records[r1.ID].SourceRefs) != 2 {
		t.Errorf("expected citation merge on same ID, got %d refs", len(st.Records[r1.ID].SourceRefs))
	}

	// Valid verified-self newer same-layer same-topic stance supersedes r1 cleanly.
	r2 := Record{
		Layer:         LayerStance,
		Domain:        DomainWork,
		Topic:         "deployment topology",
		Projects:      []string{"nova-api"},
		StanceSummary: "Expand nova-api to two active regions once traffic crosses the SLA threshold",
		Supersedes:    r1.ID,
		SourceRefs: []SourceRef{{
			Source: "docs", Ref: "docs/rfc-02", Day: "2026-12-10",
			Quote: "expand nova-api to two active regions after crossing the SLA threshold", SpeakerStatus: SpeakerVerifiedSelf, SpeakerVerified: true,
		}},
		UpdatedAt:  "2026-12-10T10:00:00Z",
		Confidence: ConfidenceHigh,
		Status:     StatusActive,
	}
	r2.ID = DeterministicID(r2.Layer, r2.Domain, r2.Topic, r2.StanceSummary)
	act, err = st.Upsert(r2)
	if err != nil || act != "superseded" {
		t.Fatalf("superseding upsert = (%q, %v), want (superseded, nil)", act, err)
	}
	if st.Records[r1.ID].Status != StatusSuperseded {
		t.Fatalf("r1 status = %q, want superseded", st.Records[r1.ID].Status)
	}

	// Atomic save with 0600 permissions + reload round-trip + Audit.
	if err := SaveAtomic(dir, st); err != nil {
		t.Fatalf("SaveAtomic failed: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, StateFile))
	if err != nil {
		t.Fatalf("stat saved file: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("file perm = %o, want 0600", perm)
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(loaded.Records) != len(st.Records) {
		t.Fatalf("loaded records = %d, want %d", len(loaded.Records), len(st.Records))
	}
	for _, a := range loaded.ActiveRecords() {
		if a.ID == r1.ID {
			t.Errorf("superseded record %s appeared in ActiveRecords", r1.ID)
		}
	}
	if audit := Audit(loaded); !audit.OK {
		t.Errorf("Audit not OK: %+v", audit.Findings)
	}
}

type delayedFakeModel struct {
	delay   time.Duration
	answers map[string]string
}

func (d *delayedFakeModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	if d.delay > 0 {
		time.Sleep(d.delay)
	}
	for ref, ans := range d.answers {
		if strings.Contains(r.User, ref) {
			return model.Response{Text: ans, Model: "gemini-2.5-flash"}, nil
		}
	}
	return model.Response{Text: `{"candidates":[]}`, Model: "gemini-2.5-flash"}, nil
}

func TestApplyUnitsLocked_ConcurrentDualWritersNoLostUpdates(t *testing.T) {
	dir := t.TempDir()
	rt := DefaultNoGPTRoute()

	dm := &delayedFakeModel{
		delay: 15 * time.Millisecond,
		answers: map[string]string{
			"docs/writer-a": `{"candidates":[{"layer":"stance","domain":"work","topic":"topic-alpha","projects":["atlas-core"],"stance_summary":"Alpha stance from writer A","quote":"alpha stance from writer A","confidence":"high"}]}`,
			"docs/writer-b": `{"candidates":[{"layer":"stance","domain":"work","topic":"topic-beta","projects":["nova-api"],"stance_summary":"Beta stance from writer B","quote":"beta stance from writer B","confidence":"high"}]}`,
		},
	}

	unitA := []Unit{{
		Source: "docs", Ref: "docs/writer-a", Day: "2026-12-15",
		Body: "Here is alpha stance from writer A.", HasSummaryOrBody: true,
		SpeakerStatus: SpeakerVerifiedSelf, SpeakerVerified: true, Projects: []string{"atlas-core"},
	}}
	unitB := []Unit{{
		Source: "docs", Ref: "docs/writer-b", Day: "2026-12-15",
		Body: "Here is beta stance from writer B.", HasSummaryOrBody: true,
		SpeakerStatus: SpeakerVerifiedSelf, SpeakerVerified: true, Projects: []string{"nova-api"},
	}}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _, err := ApplyUnitsLocked(context.Background(), dir, dm, rt, unitA, RunOptions{SkipProcessed: true})
		errs <- err
	}()
	go func() {
		defer wg.Done()
		_, _, err := ApplyUnitsLocked(context.Background(), dir, dm, rt, unitB, RunOptions{SkipProcessed: true})
		errs <- err
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ApplyUnitsLocked err: %v", err)
		}
	}

	final, err := Load(dir)
	if err != nil {
		t.Fatalf("Load final: %v", err)
	}
	if len(final.Records) != 2 {
		t.Fatalf("lost update detected: final records = %d, want 2", len(final.Records))
	}
	if _, ok := final.ProcessedRefs["docs/writer-a"]; !ok {
		t.Errorf("missing docs/writer-a in ProcessedRefs")
	}
	if _, ok := final.ProcessedRefs["docs/writer-b"]; !ok {
		t.Errorf("missing docs/writer-b in ProcessedRefs")
	}
	if audit := Audit(final); !audit.OK {
		t.Errorf("Audit failed: %+v", audit.Findings)
	}
}

func TestDefaultNoGPTRouteHasNoHardcodedFallbackFamily(t *testing.T) {
	rt := DefaultNoGPTRoute()
	if rt == nil || !rt.Enabled() {
		t.Fatalf("DefaultNoGPTRoute = %+v, want enabled non-nil route", rt)
	}
	if !slices.Equal(rt.Primary, []string{"gemini-2.5-flash"}) {
		t.Fatalf("Primary = %v, want [gemini-2.5-flash]", rt.Primary)
	}
	if rt.Long != "" || rt.Short != "" || len(rt.Fallback) != 0 {
		t.Fatalf("DefaultNoGPTRoute must not hardcode Long/Short/Fallback, got Long=%q Short=%q Fallback=%v",
			rt.Long, rt.Short, rt.Fallback)
	}
}
