package analogy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

type synthAnalogyModel struct {
	calls        atomic.Int32
	frameReplyFn func(req model.Request) (model.Response, error)
	rulerReplyFn func(req model.Request) (model.Response, error)
}

func (m *synthAnalogyModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	m.calls.Add(1)
	if !req.StrictModels {
		return model.Response{}, errors.New("StrictModels must be true")
	}
	for _, mid := range req.Models {
		if !stance.IsAllowedStanceModel(mid) {
			return model.Response{}, stance.ErrNoAllowedModel
		}
	}
	if req.Step == rulerInduceModelStep && m.rulerReplyFn != nil {
		return m.rulerReplyFn(req)
	}
	if m.frameReplyFn != nil {
		return m.frameReplyFn(req)
	}
	return model.Response{Text: `{"skip":true,"skip_reason":"no_fixture"}`, Model: "gemini-2.5-flash"}, nil
}

func validSyntheticWorkFrame(id, posID, proj, month, ref string) Frame {
	f := Frame{
		FrameID:           id,
		PositionID:        posID,
		Domain:            DomainWork,
		OriginSpace:       "eng-ops",
		OriginProjects:    []string{proj},
		OriginMonth:       month,
		Actors:            []string{"service-owner", "external-vendor", "compliance-auditor"},
		TensionA:          "faster rollout via external managed pipeline",
		TensionB:          "retaining direct auditability and rollback control",
		BindingConstraint: "regulatory audit trail cannot be delegated to an external vendor",
		Move:              "keep core data path in-house behind explicit rollback gates",
		Because:           "external-vendor custody breaks the regulatory audit trail required by compliance-auditor and leaves service-owner unable to execute rollbacks.",
		WouldFlipIf:       "compliance-auditor certifies sovereign vendor telemetry with deterministic rollback SLA",
		Outcome:           OutcomeHeld,
		Soft: SoftFeatures{
			Reversibility:     ReversibilityCostly,
			IncentiveMismatch: SoftYes,
			ProxyMetricRisk:   SoftUnknown,
			TimeHorizon:       HorizonLong,
			TensionTerms:      []string{"custody", "rollback", "auditability"},
		},
		CompactSummary: "Keep core path in-house when vendor custody breaks auditability",
		SourceRefs:     []string{ref},
		Status:         FrameStatusActive,
		CreatedAt:      month + "-10T08:00:00Z",
		UpdatedAt:      month + "-10T08:00:00Z",
	}
	if f.FrameID == "" {
		f.FrameID = DeterministicFrameID(f)
	}
	return f
}

func TestFrameGuard_AntiBoilerplateAndDeEntity(t *testing.T) {
	baseSrc := SourceContext{
		PositionID:          "pos2-001",
		PositionDomain:      DomainWork,
		PositionTopic:       "data pipeline outsourcing",
		PositionProposition: "Do not outsource core billing ingestion due to regulatory audit and irreversible migration lock-in.",
		PositionCondition:   "unless external compliance certification is verified",
		OriginSpace:         "space-orion-ops",
		OriginProjects:      []string{"proj-orion"},
		Entities:            []string{"AcmeVendor", "Jordan"},
		OriginMonth:         "2026-12",
		SourceRefs:          []string{"chats/srca-dm1"},
		PrivateKeywords:     []string{"confidential-salary-band"},
	}

	t.Run("valid_frame_passes_with_hard_constraint_and_multi_slot_because", func(t *testing.T) {
		cand := validSyntheticWorkFrame("", "pos2-001", "proj-orion", "2026-12", "chats/srca-dm1")
		out := GuardFrame(cand, baseSrc)
		if !out.Accepted {
			t.Fatalf("expected valid frame accepted, got reject=%s detail=%s", out.Reason, out.Details)
		}
		if out.LinkedSlots < 2 {
			t.Fatalf("expected >=2 linked actor/constraint slots, got %d", out.LinkedSlots)
		}
		if len(out.Frame.CompactSummary) > MaxCompactSummaryBytes {
			t.Fatalf("CompactSummary exceeded %d bytes: %d", MaxCompactSummaryBytes, len(out.Frame.CompactSummary))
		}
		if out.Frame.FrameID == "" {
			t.Fatalf("expected deterministic FrameID assigned")
		}
	})

	t.Run("boilerplate_platitudes_rejected", func(t *testing.T) {
		cases := []string{
			"Resources are limited so we must focus on what matters most.",
			"因为资源有限所以聚焦核心目标，权衡利弊后决定先做重点。",
			"This choice balances pros and cons cleanly across general execution priorities.",
			"External-vendor looks slightly better for general execution quality overall.", // links only 1 slot
		}
		for _, badBecause := range cases {
			cand := validSyntheticWorkFrame("", "pos2-001", "proj-orion", "2026-12", "chats/srca-dm1")
			cand.Because = badBecause
			out := GuardFrame(cand, baseSrc)
			if out.Accepted || out.Reason != RejectBoilerplate {
				t.Errorf("because=%q -> accepted=%v reason=%s, want RejectBoilerplate", badBecause, out.Accepted, out.Reason)
			}
		}
	})

	t.Run("dropped_hard_constraint_rejected", func(t *testing.T) {
		cand := validSyntheticWorkFrame("", "pos2-001", "proj-orion", "2026-12", "chats/srca-dm1")
		cand.BindingConstraint = "team schedule preference for next quarter"
		cand.Because = "service-owner prefers internal ownership while external-vendor waits for schedule alignment."
		out := GuardFrame(cand, baseSrc)
		if out.Accepted || out.Reason != RejectMissingHardConstraint {
			t.Fatalf("expected RejectMissingHardConstraint when regulatory/irreversible constraint washed out, got accepted=%v reason=%s", out.Accepted, out.Reason)
		}

		candNone := validSyntheticWorkFrame("", "pos2-001", "proj-orion", "2026-12", "chats/srca-dm1")
		candNone.BindingConstraint = "none"
		outNone := GuardFrame(candNone, SourceContext{PositionDomain: DomainWork})
		if outNone.Accepted || outNone.Reason != RejectMissingHardConstraint {
			t.Fatalf("expected placeholder constraint 'none' rejected, got accepted=%v reason=%s", outNone.Accepted, outNone.Reason)
		}
	})

	t.Run("deentity_leak_rejected_across_all_structural_slots", func(t *testing.T) {
		leaks := []struct {
			name   string
			mutate func(*Frame)
		}{
			{"project_in_move", func(f *Frame) { f.Move = "keep proj-orion data path in-house" }},
			{"codename_in_tension_a", func(f *Frame) { f.TensionA = "faster Orion rollout via external pipeline" }},
			{"vendor_entity_in_because", func(f *Frame) {
				f.Because = "AcmeVendor custody breaks regulatory audit trail for service-owner and compliance-auditor."
			}},
			{"person_in_actors", func(f *Frame) { f.Actors = []string{"Jordan", "compliance-auditor"} }},
			{"handle_in_actors", func(f *Frame) { f.Actors = []string{"owner@example.com", "compliance-auditor"} }},
			{"project_in_compact_summary", func(f *Frame) { f.CompactSummary = "Keep proj-orion path in-house for audit" }},
			{"codename_in_tension_terms", func(f *Frame) { f.Soft.TensionTerms = []string{"custody", "orion rollout latency"} }},
			{"vendor_in_tension_terms", func(f *Frame) { f.Soft.TensionTerms = []string{"AcmeVendor lock-in"} }},
			{"proj_prefix_in_tension_terms", func(f *Frame) { f.Soft.TensionTerms = []string{"proj-secret-migration"} }},
			{"handle_in_tension_terms", func(f *Frame) { f.Soft.TensionTerms = []string{"ops@example.com"} }},
		}
		for _, tc := range leaks {
			cand := validSyntheticWorkFrame("", "pos2-001", "proj-orion", "2026-12", "chats/srca-dm1")
			tc.mutate(&cand)
			out := GuardFrame(cand, baseSrc)
			if out.Accepted || out.Reason != RejectEntityLeak {
				t.Errorf("%s: accepted=%v reason=%s detail=%s, want RejectEntityLeak", tc.name, out.Accepted, out.Reason, out.Details)
			}
			// Content-free detail check: must not echo raw entity names into audit detail.
			for _, rawTerm := range []string{"proj-orion", "AcmeVendor", "Jordan", "owner@example.com", "ops@example.com"} {
				if strings.Contains(out.Details, rawTerm) {
					t.Errorf("%s: GuardFrame detail leaked raw entity term %q: %q", tc.name, rawTerm, out.Details)
				}
			}
		}
	})

	t.Run("private_keywords_filtered_before_persist", func(t *testing.T) {
		cand := validSyntheticWorkFrame("", "pos2-001", "proj-orion", "2026-12", "chats/srca-dm1")
		cand.WouldFlipIf = "confidential-salary-band approval is granted"
		out := GuardFrame(cand, baseSrc)
		if out.Accepted || out.Reason != RejectPrivacyKeyword {
			t.Fatalf("expected RejectPrivacyKeyword, got accepted=%v reason=%s", out.Accepted, out.Reason)
		}
	})

	t.Run("health_domain_100_percent_rejected", func(t *testing.T) {
		cand := validSyntheticWorkFrame("", "pos2-h1", "proj-h", "2026-12", "chats/srch-1")
		cand.Domain = DomainHealth
		out := GuardFrame(cand, SourceContext{PositionDomain: DomainHealth})
		if out.Accepted || out.Reason != RejectHealthDomain {
			t.Fatalf("health output domain must be rejected: accepted=%v reason=%s", out.Accepted, out.Reason)
		}
		// Even if model tries to relabel a health source position as "life", source domain wall blocks it.
		candRelabeled := validSyntheticWorkFrame("", "pos2-h1", "proj-h", "2026-12", "chats/srch-1")
		candRelabeled.Domain = DomainLife
		out2 := GuardFrame(candRelabeled, SourceContext{PositionDomain: DomainHealth})
		if out2.Accepted || out2.Reason != RejectHealthDomain {
			t.Fatalf("health source position relabeled as life must be rejected: accepted=%v reason=%s", out2.Accepted, out2.Reason)
		}
	})
}

func TestFrameDerivedOnlyFromHeldPositions(t *testing.T) {
	rt := stance.DefaultNoGPTRoute()
	goodReply := `{
		"skip": false,
		"frame": {
			"domain": "work",
			"actors": ["service-owner", "external-vendor", "compliance-auditor"],
			"tension_a": "faster launch via external managed ingestion",
			"tension_b": "retaining direct auditability and rollback control",
			"binding_constraint": "regulatory audit trail requires sovereign custody",
			"move": "keep core ingestion in-house behind canary gates",
			"because": "external-vendor custody breaks the regulatory audit trail required by compliance-auditor and blocks service-owner rollbacks.",
			"would_flip_if": "compliance-auditor approves deterministic sovereign rollback SLA",
			"outcome": "held",
			"soft": {
				"reversibility": "costly",
				"incentive_mismatch": "yes",
				"proxy_metric_risk": "unknown",
				"time_horizon": "long",
				"tension_terms": ["custody", "auditability"]
			},
			"compact_summary": "Keep ingestion in-house when external custody breaks audit trail"
		}
	}`
	fm := &synthAnalogyModel{
		frameReplyFn: func(_ model.Request) (model.Response, error) {
			return model.Response{Text: goodReply, Model: "gemini-2.5-flash", InTokens: 90, OutTokens: 50}, nil
		},
	}

	ineligible := []struct {
		name string
		pos  *stancev2.Position
		want RejectReason
	}{
		{
			name: "exploring_position",
			pos: &stancev2.Position{
				PositionID:    "pos2-exp",
				Domain:        DomainWork,
				Topic:         "cache strategy",
				Proposition:   "Maybe test write-through caching later.",
				EpistemicAuth: stancev2.AuthVerifiedSelf,
				Commitment:    stancev2.CommitExploring,
				Status:        stancev2.PosExploring,
			},
			want: RejectNotHeldPosition,
		},
		{
			name: "contested_position",
			pos: &stancev2.Position{
				PositionID:    "pos2-con",
				Domain:        DomainWork,
				Topic:         "release cadence",
				Proposition:   "Keep weekly freezes.",
				EpistemicAuth: stancev2.AuthVerifiedSelf,
				Commitment:    stancev2.CommitHardDecision,
				Status:        stancev2.PosContested,
			},
			want: RejectNotHeldPosition,
		},
		{
			name: "unverified_recap_position",
			pos: &stancev2.Position{
				PositionID:    "pos2-recap",
				Domain:        DomainWork,
				Topic:         "vendor choice",
				Proposition:   "Use managed billing service.",
				EpistemicAuth: stancev2.AuthUnverifiedRecap,
				Commitment:    stancev2.CommitHardDecision,
				Status:        stancev2.PosHeld,
			},
			want: RejectUnverifiedAuth,
		},
		{
			name: "reported_position",
			pos: &stancev2.Position{
				PositionID:    "pos2-rep",
				Domain:        DomainWork,
				Topic:         "vendor choice",
				Proposition:   "Prefer single-region deployment.",
				EpistemicAuth: stancev2.AuthReported,
				Commitment:    stancev2.CommitHardDecision,
				Status:        stancev2.PosHeld,
			},
			want: RejectUnverifiedAuth,
		},
		{
			name: "health_held_position",
			pos: &stancev2.Position{
				PositionID:    "pos2-health",
				Domain:        DomainHealth,
				Topic:         "sleep routine",
				Proposition:   "Stop caffeine after noon.",
				EpistemicAuth: stancev2.AuthVerifiedSelf,
				Commitment:    stancev2.CommitHardDecision,
				Status:        stancev2.PosHeld,
			},
			want: RejectHealthDomain,
		},
	}

	for _, tc := range ineligible {
		res, err := ExtractFrameFromPosition(context.Background(), fm, rt, tc.pos, FrameExtractOptions{})
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.name, err)
		}
		if res.Frame != nil || !res.Skipped || res.RejectReason != tc.want {
			t.Errorf("%s: got frame=%v skipped=%v reason=%s, want nil/true/%s", tc.name, res.Frame != nil, res.Skipped, res.RejectReason, tc.want)
		}
	}
	if fm.calls.Load() != 0 {
		t.Fatalf("ineligible positions must make ZERO model calls, got %d", fm.calls.Load())
	}

	// Eligible held position succeeds and derives a guarded Frame.
	heldPos := &stancev2.Position{
		PositionID:    "pos2-held-1",
		Domain:        DomainWork,
		Topic:         "ingestion custody",
		Proposition:   "Keep core ingestion in-house due to regulatory audit trail requirements.",
		EpistemicAuth: stancev2.AuthVerifiedSelf,
		Commitment:    stancev2.CommitHardDecision,
		Status:        stancev2.PosHeld,
		Projects:      []string{"proj-alpha"},
		SourceRefs:    []string{"chats/srca-dm1"},
		UpdatedAt:     "2026-12-18T10:00:00Z",
	}

	// Verify GPT-only route is fail-closed with ErrNoAllowedModel.
	gptRoute := &model.Route{Primary: []string{"gpt-5", "o3-mini"}}
	if _, err := ExtractFrameFromPosition(context.Background(), fm, gptRoute, heldPos, FrameExtractOptions{}); !errors.Is(err, stance.ErrNoAllowedModel) {
		t.Fatalf("expected ErrNoAllowedModel for GPT-only route, got %v", err)
	}

	res, err := ExtractFrameFromPosition(context.Background(), fm, rt, heldPos, FrameExtractOptions{})
	if err != nil {
		t.Fatalf("eligible held position err: %v", err)
	}
	if res.Frame == nil || res.Frame.PositionID != heldPos.PositionID || res.Frame.Domain != DomainWork {
		t.Fatalf("expected valid derived Frame for held position, got %+v", res)
	}
	if fm.calls.Load() != 1 {
		t.Fatalf("expected exactly 1 model call for eligible held position, got %d", fm.calls.Load())
	}
}

func TestRulerAdmission_TwoContextsAndPrimedByExcluded(t *testing.T) {
	now := "2026-12-19T10:00:00Z"
	f1 := validSyntheticWorkFrame("frm-001", "pos2-001", "proj-alpha", "2026-10", "chats/srca-1")
	f2SameCtx := validSyntheticWorkFrame("frm-002", "pos2-002", "proj-alpha", "2026-10", "chats/srca-2")
	f3Primed := validSyntheticWorkFrame("frm-003", "pos2-003", "proj-beta", "2026-11", "chats/srcb-1")
	f3Primed.PrimedBy = "frm-001"
	f4CrossProj := validSyntheticWorkFrame("frm-004", "pos2-004", "proj-beta", "2026-11", "chats/srcb-2")

	frameMap := map[string]Frame{
		f1.FrameID:          f1,
		f2SameCtx.FrameID:   f2SameCtx,
		f3Primed.FrameID:    f3Primed,
		f4CrossProj.FrameID: f4CrossProj,
	}

	// 1. Single case even with OwnerVoteCount > 0 NEVER bypasses >=2 contexts gate.
	singleCand := &Ruler{
		Domain:           DomainWork,
		Principle:        "Keep custody of regulated data paths inside owned systems.",
		FailureBoundary:  "Fails when certified sovereign vendor meets audit SLA at lower risk.",
		SupportingFrames: []string{f1.FrameID},
		OwnerVoteCount:   3,
	}
	rulers, eval, _ := AdmitRuler(nil, singleCand, frameMap, now)
	if eval.AdmitActive {
		t.Fatalf("single-context ruler with OwnerVoteCount>0 must NEVER become active")
	}
	if len(rulers) != 1 || rulers[0].Status != RulerStatusCandidate {
		t.Fatalf("expected single-context ruler kept as candidate, got %+v", rulers)
	}

	// 2. Two frames from identical (project, space, month) still count as 1 context -> rejected from active.
	sameCtxCand := &Ruler{
		Domain:           DomainWork,
		Principle:        "Retain direct rollback controls on critical queues.",
		FailureBoundary:  "Fails when workload is stateless and cheap to replay.",
		SupportingFrames: []string{f1.FrameID, f2SameCtx.FrameID},
		OwnerVoteCount:   1,
	}
	_, evalSame, _ := AdmitRuler(nil, sameCtxCand, frameMap, now)
	if evalSame.AdmitActive || evalSame.DistinctContexts != 1 {
		t.Fatalf("same-context pair must have DistinctContexts=1 and not admit active: %+v", evalSame)
	}

	// 3. Primed echo case (primed_by != "") NEVER counts toward quorum.
	primedCand := &Ruler{
		Domain:           DomainWork,
		Principle:        "Avoid delegating regulated ingestion to external vendors.",
		FailureBoundary:  "Fails when external vendor provides verifiable sovereign audit logs.",
		SupportingFrames: []string{f1.FrameID, f3Primed.FrameID},
		OwnerVoteCount:   2,
	}
	_, evalPrimed, _ := AdmitRuler(nil, primedCand, frameMap, now)
	if evalPrimed.AdmitActive || evalPrimed.Reason != RejectPrimedEvidenceOnly || evalPrimed.PrimedFramesDenied != 1 {
		t.Fatalf("primed_by frame must not count toward quorum: %+v", evalPrimed)
	}

	// 4. Missing FailureBoundary is rejected even with 2 cross-context frames.
	noBoundCand := &Ruler{
		Domain:           DomainWork,
		Principle:        "Avoid delegating regulated ingestion to external vendors.",
		FailureBoundary:  "none",
		SupportingFrames: []string{f1.FrameID, f4CrossProj.FrameID},
	}
	_, evalNoBound, _ := AdmitRuler(nil, noBoundCand, frameMap, now)
	if evalNoBound.AdmitActive || evalNoBound.Reason != RejectMissingFailureBound {
		t.Fatalf("missing FailureBoundary must be rejected: %+v", evalNoBound)
	}

	// 5. Two independent cross-context held cases + explicit FailureBoundary -> promoted to active.
	goodCand := &Ruler{
		Domain:           DomainWork,
		Principle:        "Keep regulated core data paths under direct rollback custody.",
		FailureBoundary:  "Fails when external provider guarantees verifiable sovereign audit and instant rollback.",
		SupportingFrames: []string{f1.FrameID, f4CrossProj.FrameID},
	}
	admitted, evalGood, _ := AdmitRuler(nil, goodCand, frameMap, now)
	if !evalGood.AdmitActive || evalGood.DistinctContexts != 2 {
		t.Fatalf("expected valid two-context ruler admitted active, got %+v", evalGood)
	}
	if len(admitted) != 1 || admitted[0].Status != RulerStatusActive {
		t.Fatalf("expected active status, got %+v", admitted)
	}

	// 6. Hard cap <= 12 active slots deterministically evicts weakest slot.
	var many []*Ruler
	for i := 0; i < 14; i++ {
		r := &Ruler{
			RulerID:          fmt.Sprintf("rlr-%02d", i),
			Domain:           DomainWork,
			Principle:        fmt.Sprintf("Principle %02d keep reversible staging controls.", i),
			FailureBoundary:  fmt.Sprintf("Boundary %02d fails for stateless throwaway tools.", i),
			SupportingFrames: []string{f1.FrameID, f4CrossProj.FrameID},
			DistinctContexts: 2,
			Status:           RulerStatusActive,
			NetUtilityScore:  float64(i), // rlr-00 and rlr-01 are weakest
			UpdatedAt:        now,
		}
		many = append(many, r)
	}
	evictedSlot := EnforceActiveRulerBudget(many)
	if len(evictedSlot) != 2 {
		t.Fatalf("expected 2 weakest rulers evicted beyond cap 12, got %v", evictedSlot)
	}
	sumMany := SummarizeRulers(many)
	if sumMany.Active != MaxActiveRulers {
		t.Fatalf("active count = %d, want %d", sumMany.Active, MaxActiveRulers)
	}
	if many[0].Status != RulerStatusCandidate || many[1].Status != RulerStatusCandidate {
		t.Fatalf("weakest rulers rlr-00/rlr-01 must be evicted to candidate, got %s/%s", many[0].Status, many[1].Status)
	}

	// 7. Hard byte cap <= 2048 B deterministically evicts weakest slots even when count <= 12.
	var heavy []*Ruler
	longPrinciple := strings.Repeat("keep direct rollback custody across stateful services ", 4) // ~216 B
	longBoundary := strings.Repeat("fails when stateless replay makes rollback unnecessary ", 3) // ~165 B
	for i := 0; i < 8; i++ {
		heavy = append(heavy, &Ruler{
			RulerID:          fmt.Sprintf("rlr-h%02d", i),
			Domain:           DomainWork,
			Principle:        fmt.Sprintf("P%02d %s", i, longPrinciple),
			FailureBoundary:  fmt.Sprintf("B%02d %s", i, longBoundary),
			SupportingFrames: []string{f1.FrameID, f4CrossProj.FrameID},
			DistinctContexts: 2,
			Status:           RulerStatusActive,
			NetUtilityScore:  float64(i),
			UpdatedAt:        now,
		})
	}
	evictedBytes := EnforceActiveRulerBudget(heavy)
	if len(evictedBytes) == 0 {
		t.Fatalf("expected byte-cap eviction for >2048B active rulers")
	}
	if gotBytes := ActiveRulersBytes(heavy); gotBytes > MaxActiveRulersBytes {
		t.Fatalf("active ruler bytes = %d > cap %d", gotBytes, MaxActiveRulersBytes)
	}
	if heavy[0].Status != RulerStatusCandidate {
		t.Fatalf("weakest heavy ruler rlr-h00 should be evicted first, got %s", heavy[0].Status)
	}
}

func TestRulerCounterexampleNarrowingAndDemotion(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	f1 := validSyntheticWorkFrame("frm-ce1", "pos2-ce1", "proj-alpha", "2026-10", "chats/srcforget-dm1")
	f2 := validSyntheticWorkFrame("frm-ce2", "pos2-ce2", "proj-beta", "2026-11", "chats/srckeep-dm2")
	frameMap := map[string]Frame{f1.FrameID: f1, f2.FrameID: f2}

	rulers, eval, _ := AdmitRuler(nil, &Ruler{
		Domain:           DomainWork,
		Principle:        "Keep regulated ingestion inside owned systems.",
		FailureBoundary:  "Fails when certified sovereign vendor exists.",
		SupportingFrames: []string{f1.FrameID, f2.FrameID},
	}, frameMap, now.Format(time.RFC3339))
	if !eval.AdmitActive || len(rulers) != 1 {
		t.Fatalf("expected active ruler admitted: %+v", eval)
	}
	r := rulers[0]

	// First counterexample narrows FailureBoundary without demoting active yet.
	if !ApplyRulerCounterexample(r, Counterexample{
		ID:                "ce-001",
		BoundaryNarrowing: "Also fails for short-lived sandbox prototypes under 7 days",
		At:                now.Add(time.Hour).Format(time.RFC3339),
	}) {
		t.Fatalf("expected first counterexample applied")
	}
	if r.Status != RulerStatusActive || r.ConsecutiveFails != 1 {
		t.Fatalf("after 1st failure: status=%s fails=%d, want active/1", r.Status, r.ConsecutiveFails)
	}
	if !strings.Contains(r.FailureBoundary, "short-lived sandbox prototypes") {
		t.Fatalf("expected FailureBoundary narrowed, got %q", r.FailureBoundary)
	}

	// Duplicate counterexample ID is idempotent and must not double-count.
	if ApplyRulerCounterexample(r, Counterexample{
		ID:                "ce-001",
		BoundaryNarrowing: "Duplicate clause",
		At:                now.Add(2 * time.Hour).Format(time.RFC3339),
	}) {
		t.Fatalf("duplicate counterexample ID must be ignored")
	}
	if r.ConsecutiveFails != 1 || r.Status != RulerStatusActive {
		t.Fatalf("duplicate counterexample mutated fails/status: %d/%s", r.ConsecutiveFails, r.Status)
	}

	// Second independent counterexample narrows boundary and demotes active -> challenged.
	if !ApplyRulerCounterexample(r, Counterexample{
		ID:                "ce-002",
		BoundaryNarrowing: "Also fails when read-only mirror can be rebuilt in minutes",
		At:                now.Add(3 * time.Hour).Format(time.RFC3339),
	}) {
		t.Fatalf("expected second counterexample applied")
	}
	if r.Status != RulerStatusChallenged || r.ConsecutiveFails != 2 {
		t.Fatalf("after 2nd consecutive failure: status=%s fails=%d, want challenged/2", r.Status, r.ConsecutiveFails)
	}

	// Now test ForgetSources persistence, zero-hit zero-write, automatic retirement when support < 2,
	// and zero-residual directory walk.
	rActive := &Ruler{
		RulerID:          "rlr-forget-check",
		Domain:           DomainWork,
		Principle:        "Prefer direct rollback custody for regulated pipelines.",
		FailureBoundary:  "Fails for stateless disposable pipelines.",
		SupportingFrames: []string{f1.FrameID, f2.FrameID},
		DistinctContexts: 2,
		Status:           RulerStatusActive,
		CreatedAt:        now.Format(time.RFC3339),
		UpdatedAt:        now.Format(time.RFC3339),
	}

	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f1, f1.PositionID, "fp-ce1", now); err != nil {
		rel()
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f2, f2.PositionID, "fp-ce2", now); err != nil {
		rel()
		t.Fatal(err)
	}
	if err := SaveRulersLocked(dir, &RulersSnapshot{
		Version:   StateVersion,
		UpdatedAt: now.Format(time.RFC3339),
		Rulers:    []*Ruler{rActive},
	}); err != nil {
		rel()
		t.Fatal(err)
	}
	rel()

	// Snapshot mtimes before zero-hit ForgetSources.
	beforeMtimes := snapshotDirMtimes(t, StoreDir(dir))
	time.Sleep(15 * time.Millisecond)

	zeroRemoved, err := ForgetSourcePrefixes(dir, []string{"srcnonexistent-"})
	if err != nil {
		t.Fatalf("zero-hit ForgetSourcePrefixes err: %v", err)
	}
	if zeroRemoved != 0 {
		t.Fatalf("zero-hit removed = %d, want 0", zeroRemoved)
	}
	afterZeroMtimes := snapshotDirMtimes(t, StoreDir(dir))
	for name, mt := range beforeMtimes {
		if afterZeroMtimes[name] != mt {
			t.Errorf("zero-hit ForgetSourcePrefixes modified mtime of %s", name)
		}
	}

	// Forget "srcforget-" -> removes f1, drops rActive support from 2 to 1 -> auto-demotes to retired.
	removed, err := ForgetSourcePrefixes(dir, []string{"srcforget-"})
	if err != nil {
		t.Fatalf("ForgetSourcePrefixes(srcforget-) err: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}

	framesAfter, _, err := LoadFramesReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(framesAfter) != 1 || framesAfter[0].FrameID != f2.FrameID {
		t.Fatalf("expected only f2 surviving, got %+v", framesAfter)
	}
	procAfter, err := LoadProcessedPositions(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := procAfter.Positions[f1.PositionID]; exists {
		t.Fatalf("forgotten position %s must be removed from processed-positions.json", f1.PositionID)
	}
	if _, exists := procAfter.Positions[f2.PositionID]; !exists {
		t.Fatalf("surviving position %s should remain in processed-positions.json", f2.PositionID)
	}

	rulAfter, err := LoadRulers(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rulAfter.Rulers) != 1 || rulAfter.Rulers[0].Status != RulerStatusRetired || rulAfter.Rulers[0].RetiredReason != RetiredReasonForget {
		t.Fatalf("expected active ruler auto-demoted to retired/retired_by_forget, got %+v", rulAfter.Rulers)
	}
	if rulAfter.Rulers[0].DistinctContexts != 1 {
		t.Fatalf("expected recomputed DistinctContexts=1, got %d", rulAfter.Rulers[0].DistinctContexts)
	}
	if len(rulAfter.PendingForgets) != 0 {
		t.Fatalf("PendingForgets must be cleared after successful forget: %v", rulAfter.PendingForgets)
	}

	// Full directory walk verifying ZERO residual bytes of forgotten source ref or frame ID.
	assertNoResidualTokenInDir(t, StoreDir(dir), "srcforget-dm1")
	assertNoResidualTokenInDir(t, StoreDir(dir), f1.FrameID)
}

func TestStore_MetadataOnlyQuarantinePendingForgetDrainAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	f1 := validSyntheticWorkFrame("frm-q1", "pos2-q1", "proj-alpha", "2026-10", "chats/srcq-1")
	f2 := validSyntheticWorkFrame("frm-q2", "pos2-q2", "proj-beta", "2026-11", "chats/srcq-2")

	sub := StoreDir(dir)
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	b1, _ := json.Marshal(f1)
	b2, _ := json.Marshal(f2)
	// Write valid line 1, mid-file corrupt line containing sensitive text, valid line 2, and torn tail.
	secretNeedle := "SENSITIVE_CORRUPT_FRAGMENT_DO_NOT_RETAIN"
	raw := string(b1) + "\n{corrupt \"" + secretNeedle + "\"\n" + string(b2) + "\n{\"torn_tail\":true"
	if err := os.WriteFile(FramesPath(dir), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	// Repair under lock and verify quarantine file is strictly metadata-only (zero raw text).
	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	frames, repaired, err := LoadFramesAndRepairLocked(dir)
	rel()
	if err != nil {
		t.Fatalf("LoadFramesAndRepairLocked err: %v", err)
	}
	if !repaired || len(frames) != 2 {
		t.Fatalf("expected repaired=true and 2 valid frames, got repaired=%v len=%d", repaired, len(frames))
	}
	qFiles, err := filepath.Glob(filepath.Join(sub, "frames.corrupt-*.jsonl"))
	if err != nil || len(qFiles) != 1 {
		t.Fatalf("expected 1 quarantine metadata file, got %v (err=%v)", qFiles, err)
	}
	if !IsMetadataOnlyQuarantineFile(qFiles[0]) {
		t.Fatalf("quarantine file %s failed metadata-only check", qFiles[0])
	}
	assertNoResidualTokenInDir(t, sub, secretNeedle)

	// Simulate a legacy raw quarantine file + crash PendingForgets token, then verify drain & scrub.
	legacyQ := filepath.Join(sub, "frames.corrupt-legacy.jsonl")
	if err := os.WriteFile(legacyQ, []byte("{\"raw_text\":\"LEAKED_LEGACY_SECRET\",\"ref\":\"chats/srcq-1\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(sub, FramesIndexFile, BuildFramesIndex(frames, now.Format(time.RFC3339), []string{"prefix:srcq-"})); err != nil {
		t.Fatal(err)
	}
	if _, err := ForgetSourcePrefixes(dir, []string{"srcother-"}); err != nil {
		t.Fatalf("ForgetSourcePrefixes draining pending err: %v", err)
	}
	assertNoResidualTokenInDir(t, sub, "LEAKED_LEGACY_SECRET")
	assertNoResidualTokenInDir(t, sub, "srcq-1")
	if !IsMetadataOnlyQuarantineFile(legacyQ) {
		t.Fatalf("legacy quarantine file must be scrubbed to metadata-only")
	}

	// Concurrent append & read-only load under -race.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		idx := i
		go func() {
			defer wg.Done()
			fr := validSyntheticWorkFrame(
				fmt.Sprintf("frm-conc-%d", idx),
				fmt.Sprintf("pos2-conc-%d", idx),
				fmt.Sprintf("proj-c%d", idx),
				"2026-12",
				fmt.Sprintf("chats/srcc-%d", idx),
			)
			r, lerr := AcquireFileLock(dir)
			if lerr != nil {
				t.Errorf("AcquireFileLock: %v", lerr)
				return
			}
			if aerr := AppendFrameAndSaveLocked(dir, fr, fr.PositionID, fmt.Sprintf("fp-%d", idx), now); aerr != nil {
				t.Errorf("AppendFrameAndSaveLocked: %v", aerr)
			}
			r()
		}()
		go func() {
			defer wg.Done()
			_, _, _ = LoadFramesReadOnly(dir)
			_, _ = LoadFramesIndex(dir)
			_, _ = LoadRulers(dir)
		}()
	}
	wg.Wait()

	finalFrames, corruptAfter, err := LoadFramesReadOnly(dir)
	if err != nil || corruptAfter || len(finalFrames) != 6 {
		t.Fatalf("after concurrent writes: len=%d corrupt=%v err=%v", len(finalFrames), corruptAfter, err)
	}
}

func TestFrameLifecycleReconcile_PositionLeavesHeldRetiresFrameAndRuler(t *testing.T) {
	rt := stance.DefaultNoGPTRoute()
	baseNow := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	seedTwoPositionsAndDerive := func(t *testing.T, dir string) (map[string]*stancev2.Position, string, string) {
		t.Helper()
		posA := &stancev2.Position{
			PositionID:    "pos2-life-a",
			Domain:        DomainWork,
			Topic:         "ingestion custody",
			Proposition:   "Keep core ingestion in-house for regulatory auditability.",
			EpistemicAuth: stancev2.AuthVerifiedSelf,
			Commitment:    stancev2.CommitHardDecision,
			Status:        stancev2.PosHeld,
			Projects:      []string{"proj-alpha"},
			SourceRefs:    []string{"chats/srca-1"},
			CreatedAt:     "2026-10-10T08:00:00Z",
			UpdatedAt:     "2026-10-10T08:00:00Z",
		}
		posB := &stancev2.Position{
			PositionID:    "pos2-life-b",
			Domain:        DomainWork,
			Topic:         "ledger custody",
			Proposition:   "Keep audit ledger inside owned service boundary for compliance.",
			EpistemicAuth: stancev2.AuthVerifiedSelf,
			Commitment:    stancev2.CommitHardDecision,
			Status:        stancev2.PosHeld,
			Projects:      []string{"proj-beta"},
			SourceRefs:    []string{"chats/srcb-1"},
			CreatedAt:     "2026-11-12T08:00:00Z",
			UpdatedAt:     "2026-11-12T08:00:00Z",
		}
		positions := map[string]*stancev2.Position{
			posA.PositionID: posA,
			posB.PositionID: posB,
		}

		var frameSeq atomic.Int32
		fm := &synthAnalogyModel{
			frameReplyFn: func(_ model.Request) (model.Response, error) {
				n := frameSeq.Add(1)
				return model.Response{
					Text: fmt.Sprintf(`{
						"skip": false,
						"frame": {
							"domain": "work",
							"actors": ["service-owner", "external-vendor", "compliance-auditor"],
							"tension_a": "faster launch via external vendor",
							"tension_b": "retaining direct regulatory auditability",
							"binding_constraint": "regulatory audit trail requires sovereign custody",
							"move": "keep regulated core path #%d inside owned rollback boundary",
							"because": "external-vendor custody breaks the regulatory audit trail required by compliance-auditor and leaves service-owner unable to roll back.",
							"would_flip_if": "compliance-auditor certifies deterministic vendor rollback SLA",
							"outcome": "unknown",
							"soft": {
								"reversibility": "costly",
								"incentive_mismatch": "yes",
								"proxy_metric_risk": "unknown",
								"time_horizon": "long",
								"tension_terms": ["custody", "auditability"]
							},
							"compact_summary": "Keep regulated path #%d inside owned rollback boundary"
						}
					}`, n, n),
					Model: "gemini-2.5-flash",
				}, nil
			},
			rulerReplyFn: func(req model.Request) (model.Response, error) {
				var in struct {
					Frames []struct {
						FrameID string `json:"frame_id"`
					} `json:"frames"`
				}
				if err := json.Unmarshal([]byte(req.User), &in); err != nil {
					return model.Response{}, err
				}
				var ids []string
				for _, fr := range in.Frames {
					ids = append(ids, fr.FrameID)
				}
				idsJSON, _ := json.Marshal(ids)
				return model.Response{
					Text: fmt.Sprintf(`{"rulers":[{
						"domain":"work",
						"principle":"Keep regulated core data paths inside owned rollback boundaries.",
						"failure_boundary":"Fails when certified sovereign provider delivers verifiable rollback SLA.",
						"supporting_frames":%s
					}]}`, string(idsJSON)),
					Model: "gemini-2.5-flash",
				}, nil
			},
		}

		rep, err := RunDailyDerivationUnlocked(context.Background(), dir, fm, rt, positions, DerivationOptions{
			Day:  "2026-12-19",
			Mode: "shadow",
			Now:  func() time.Time { return baseNow },
		})
		if err != nil {
			t.Fatalf("seed derivation err: %v", err)
		}
		if rep.FramesAccepted != 2 || rep.RulersActive != 1 {
			t.Fatalf("seed derivation rep = %+v, want FramesAccepted=2 RulersActive=1", rep)
		}

		frames, _, err := LoadFramesReadOnly(dir)
		if err != nil || len(frames) != 2 {
			t.Fatalf("seed frames = %d (err=%v), want 2", len(frames), err)
		}
		var frameAID, frameBID string
		for _, f := range frames {
			if f.Outcome != OutcomeUnknown {
				t.Errorf("expected unknown outcome preserved (not fabricated as held), got %q", f.Outcome)
			}
			if f.PositionID == posA.PositionID {
				frameAID = f.FrameID
			}
			if f.PositionID == posB.PositionID {
				frameBID = f.FrameID
			}
		}
		if frameAID == "" || frameBID == "" {
			t.Fatalf("missing frame IDs: A=%q B=%q", frameAID, frameBID)
		}
		return positions, frameAID, frameBID
	}

	transitions := []struct {
		name   string
		mutate func(positions map[string]*stancev2.Position)
	}{
		{
			name: "position_superseded",
			mutate: func(positions map[string]*stancev2.Position) {
				positions["pos2-life-a"].Status = stancev2.PosSuperseded
				positions["pos2-life-a"].SupersededBy = "pos2-life-new"
			},
		},
		{
			name: "position_contested",
			mutate: func(positions map[string]*stancev2.Position) {
				positions["pos2-life-a"].Status = stancev2.PosContested
			},
		},
		{
			name: "position_pruned_from_snapshot",
			mutate: func(positions map[string]*stancev2.Position) {
				delete(positions, "pos2-life-a")
			},
		},
	}

	for _, tc := range transitions {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			positions, frameAID, frameBID := seedTwoPositionsAndDerive(t, dir)
			tc.mutate(positions)

			// Before reconciliation, read-only audit MUST flag the stale active Frame.
			preFindings, _, _, err := AuditReadOnly(dir, positions)
			if err != nil {
				t.Fatalf("pre-reconcile AuditReadOnly err: %v", err)
			}
			if len(preFindings) == 0 {
				t.Fatalf("expected audit finding before reconciliation for %s", tc.name)
			}

			// Re-run derivation with a model that must NOT be called (no new held positions).
			noCallModel := &synthAnalogyModel{}
			rep2, err := RunDailyDerivationUnlocked(context.Background(), dir, noCallModel, rt, positions, DerivationOptions{
				Day:  "2026-12-20",
				Mode: "shadow",
				Now:  func() time.Time { return baseNow.Add(24 * time.Hour) },
			})
			if err != nil {
				t.Fatalf("reconcile derivation err: %v", err)
			}
			if noCallModel.calls.Load() != 0 {
				t.Fatalf("reconciliation pass must make ZERO model calls, got %d", noCallModel.calls.Load())
			}
			if rep2.FramesRetired != 1 || rep2.RulersRetired != 1 {
				t.Fatalf("expected FramesRetired=1 RulersRetired=1, got %+v", rep2)
			}

			framesAfter, _, err := LoadFramesReadOnly(dir)
			if err != nil {
				t.Fatal(err)
			}
			byID := make(map[string]Frame, len(framesAfter))
			for _, f := range framesAfter {
				byID[f.FrameID] = f
			}
			if byID[frameAID].Status != FrameStatusRetired {
				t.Fatalf("Frame A (%s) status = %q, want retired", frameAID, byID[frameAID].Status)
			}
			if byID[frameBID].Status != FrameStatusActive {
				t.Fatalf("Frame B (%s) status = %q, want active", frameBID, byID[frameBID].Status)
			}

			rulAfter, err := LoadRulers(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(rulAfter.Rulers) != 1 ||
				rulAfter.Rulers[0].Status != RulerStatusRetired ||
				rulAfter.Rulers[0].RetiredReason != RetiredReasonInsufficientContexts {
				t.Fatalf("expected Ruler retired with insufficient_contexts, got %+v", rulAfter.Rulers)
			}

			// After reconciliation, read-only audit MUST report zero findings.
			postFindings, _, _, err := AuditReadOnly(dir, positions)
			if err != nil {
				t.Fatalf("post-reconcile AuditReadOnly err: %v", err)
			}
			if len(postFindings) != 0 {
				t.Fatalf("expected 0 audit findings after reconciliation, got %+v", postFindings)
			}

			// Second no-op reconciliation pass MUST perform ZERO disk writes.
			beforeMtimes := snapshotDirMtimes(t, StoreDir(dir))
			time.Sleep(15 * time.Millisecond)
			rep3, err := RunDailyDerivationUnlocked(context.Background(), dir, noCallModel, rt, positions, DerivationOptions{
				Day:  "2026-12-21",
				Mode: "shadow",
				Now:  func() time.Time { return baseNow.Add(48 * time.Hour) },
			})
			if err != nil {
				t.Fatalf("no-op reconcile err: %v", err)
			}
			if rep3.FramesRetired != 0 || rep3.RulersRetired != 0 {
				t.Fatalf("expected 0 changes on no-op pass, got %+v", rep3)
			}
			afterMtimes := snapshotDirMtimes(t, StoreDir(dir))
			for name, mt := range beforeMtimes {
				if afterMtimes[name] != mt {
					t.Errorf("no-op reconciliation mutated mtime of %s", name)
				}
			}
		})
	}

	t.Run("new_frame_version_for_same_position_retires_previous_active_frame", func(t *testing.T) {
		dir := t.TempDir()
		fOld := validSyntheticWorkFrame("frm-v1", "pos2-ver", "proj-alpha", "2026-10", "chats/srcv-1")
		fNew := validSyntheticWorkFrame("frm-v2", "pos2-ver", "proj-alpha", "2026-12", "chats/srcv-2")
		fNew.Move = "keep core data path in-house with automated canary rollback gates"

		rel, err := AcquireFileLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := AppendFrameAndSaveLocked(dir, fOld, fOld.PositionID, "fp-v1", baseNow); err != nil {
			rel()
			t.Fatal(err)
		}
		if err := AppendFrameAndSaveLocked(dir, fNew, fNew.PositionID, "fp-v2", baseNow.Add(time.Hour)); err != nil {
			rel()
			t.Fatal(err)
		}
		rel()

		frames, _, err := LoadFramesReadOnly(dir)
		if err != nil {
			t.Fatal(err)
		}
		byID := make(map[string]Frame, len(frames))
		for _, f := range frames {
			byID[f.FrameID] = f
		}
		if byID["frm-v1"].Status != FrameStatusRetired || byID["frm-v2"].Status != FrameStatusActive {
			t.Fatalf("expected old frame retired and new frame active, got v1=%s v2=%s", byID["frm-v1"].Status, byID["frm-v2"].Status)
		}
	})
}

func TestRulerStrongerThan_StableTieBreakByCreatedAt(t *testing.T) {
	earlier := &Ruler{
		RulerID:          "rlr-b",
		Domain:           DomainWork,
		Principle:        "Principle B",
		FailureBoundary:  "Boundary B",
		SupportingFrames: []string{"frm-1", "frm-2"},
		DistinctContexts: 2,
		NetUtilityScore:  1.0,
		CreatedAt:        "2026-10-01T00:00:00Z",
		UpdatedAt:        "2026-10-01T00:00:00Z",
	}
	later := &Ruler{
		RulerID:          "rlr-a",
		Domain:           DomainWork,
		Principle:        "Principle A",
		FailureBoundary:  "Boundary A",
		SupportingFrames: []string{"frm-1", "frm-2"},
		DistinctContexts: 2,
		NetUtilityScore:  1.0,
		CreatedAt:        "2026-11-01T00:00:00Z",
		UpdatedAt:        "2026-12-19T00:00:00Z", // newer UpdatedAt must NOT beat earlier CreatedAt
	}
	if !rulerStrongerThan(earlier, later) || rulerStrongerThan(later, earlier) {
		t.Fatalf("expected earlier CreatedAt ruler to stay stronger regardless of UpdatedAt refresh")
	}
}

func snapshotDirMtimes(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	out := make(map[string]int64)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() == LockFile {
			return nil
		}
		fi, serr := d.Info()
		if serr != nil {
			return serr
		}
		rel, _ := filepath.Rel(dir, path)
		out[rel] = fi.ModTime().UnixNano()
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotDirMtimes(%s): %v", dir, err)
	}
	return out
}

func assertNoResidualTokenInDir(t *testing.T, dir, token string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(raw), token) {
			t.Errorf("residual token %q found in %s", token, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}
