package analogy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

type fakeBriefModel struct {
	calls        atomic.Int32
	onCall       func(ctx context.Context, req model.Request) (model.Response, error)
	matchHandler func(req model.Request) (string, error)
	gateHandler  func(req model.Request) (string, error)
	modelID      string
}

func (f *fakeBriefModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	f.calls.Add(1)
	if !req.StrictModels {
		return model.Response{}, errors.New("expected StrictModels=true")
	}
	for _, id := range req.Models {
		if !stance.IsAllowedStanceModel(id) {
			return model.Response{}, stance.ErrNoAllowedModel
		}
	}
	if f.onCall != nil {
		return f.onCall(ctx, req)
	}
	mid := f.modelID
	if mid == "" {
		mid = "gemini-2.5-flash"
	}
	switch req.Step {
	case analogyMatchModelStep:
		if f.matchHandler != nil {
			txt, err := f.matchHandler(req)
			if err != nil {
				return model.Response{}, err
			}
			return model.Response{Text: txt, Model: mid, InTokens: 120, OutTokens: 40}, nil
		}
		return model.Response{Text: `{"candidates":[]}`, Model: mid, InTokens: 100, OutTokens: 20}, nil
	case analogyGateModelStep:
		if f.gateHandler != nil {
			txt, err := f.gateHandler(req)
			if err != nil {
				return model.Response{}, err
			}
			return model.Response{Text: txt, Model: mid, InTokens: 160, OutTokens: 90}, nil
		}
		return model.Response{Text: `{"evaluations":[]}`, Model: mid, InTokens: 120, OutTokens: 30}, nil
	default:
		return model.Response{}, fmt.Errorf("unexpected model step %q", req.Step)
	}
}

func testNonGPTRoute() *model.Route {
	return &model.Route{
		Primary:   []string{"gemini-2.5-flash"},
		Long:      "claude-sonnet-5-5",
		Short:     "claude-haiku-5-5",
		LongAbove: 8000,
		Timeout:   30,
	}
}

func makeSyntheticFrame(id, posID, domain, month, project, outcome string, soft SoftFeatures) Frame {
	f := Frame{
		FrameID:           id,
		PositionID:        posID,
		Domain:            domain,
		OriginSpace:       "space-core",
		OriginProjects:    []string{project},
		OriginMonth:       month,
		Actors:            []string{"service-owner", "external-vendor", "compliance-auditor"},
		TensionA:          "short-term delivery speed",
		TensionB:          "long-term irreversible lock-in",
		BindingConstraint: "regulatory audit trail and irreversible data migration cost",
		Move:              "keep core pipeline in-house and outsource only stateless adapters",
		Because:           "external-vendor optimizes short-term billing while compliance-auditor enforces irreversible audit trail obligations on service-owner",
		WouldFlipIf:       "switching cost becomes contractually capped with full data portability",
		Outcome:           outcome,
		Soft:              NormalizeSoftFeatures(soft),
		CompactSummary:    "In-house core vs vendor lock-in under regulatory audit constraint",
		SourceRefs:        []string{"chats/" + project + "-design-1", "docs/" + project + "-rfc-2"},
		Status:            FrameStatusActive,
		CreatedAt:         month + "-10T10:00:00Z",
		UpdatedAt:         month + "-12T10:00:00Z",
	}
	if f.FrameID == "" {
		f.FrameID = DeterministicFrameID(f)
	}
	return f
}

func TestTensionBrief_HardByteCap1536AndNoSummaryField(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	f1 := makeSyntheticFrame("frm-cap-0001", "pos2-cap-1", DomainWork, "2026-10", "proj-alpha", OutcomeHeld, SoftFeatures{
		Reversibility:     ReversibilityIrreversible,
		IncentiveMismatch: SoftYes,
		ProxyMetricRisk:   SoftNo,
		TimeHorizon:       HorizonLong,
		TensionTerms:      []string{"vendor-lock-in", "delivery-speed"},
	})
	f2 := makeSyntheticFrame("frm-cap-0002", "pos2-cap-2", DomainWork, "2026-11", "proj-beta", OutcomeHeld, SoftFeatures{
		Reversibility:     ReversibilityCostly,
		IncentiveMismatch: SoftYes,
		ProxyMetricRisk:   SoftYes,
		TimeHorizon:       HorizonLong,
		TensionTerms:      []string{"core-outsource", "audit-trail"},
	})

	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f1, f1.PositionID, "fp-1", now); err != nil {
		rel()
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f2, f2.PositionID, "fp-2", now); err != nil {
		rel()
		t.Fatal(err)
	}
	r := &Ruler{
		RulerID:          "rlr-cap-0001",
		Domain:           DomainWork,
		Principle:        "Retain direct operational control over core stateful paths whenever vendor exit is costly or regulated",
		FailureBoundary:  "Fails when standardized commodity hosting provides verified zero-downtime export SLAs",
		SupportingFrames: []string{f1.FrameID, f2.FrameID},
		DistinctContexts: 2,
		Status:           RulerStatusActive,
		CreatedAt:        "2026-11-15T10:00:00Z",
		UpdatedAt:        "2026-11-15T10:00:00Z",
	}
	if err := SaveRulersLocked(dir, &RulersSnapshot{Version: StateVersion, UpdatedAt: now.Format(time.RFC3339), Rulers: []*Ruler{r}}); err != nil {
		rel()
		t.Fatal(err)
	}
	rel()

	// Seed two contested position pairs in stance-shadow-v2/positions.json.
	posSnap := &stancev2.PositionsSnapshot{
		Version:   stancev2.StateVersion,
		UpdatedAt: now.Format(time.RFC3339),
		Positions: map[string]*stancev2.Position{
			"pos2-c1a": {
				PositionID:       "pos2-c1a",
				Domain:           DomainWork,
				Topic:            "core outsourcing",
				Proposition:      "Never outsource the core settlement ledger to an external vendor with proprietary storage formats",
				Condition:        "when regulatory audit retention spans multiple years",
				OriginSpace:      "space-eng",
				Projects:         []string{"proj-gamma"},
				Status:           stancev2.PosContested,
				ContestedWithIDs: []string{"pos2-c1b"},
				UpdatedAt:        "2026-12-10T09:00:00Z",
			},
			"pos2-c1b": {
				PositionID:       "pos2-c1b",
				Domain:           DomainWork,
				Topic:            "core outsourcing",
				Proposition:      "Delegate settlement storage to a managed vendor temporarily to meet the launch window",
				Condition:        "if export tooling is delivered in quarter two",
				OriginSpace:      "space-eng",
				Projects:         []string{"proj-gamma"},
				Status:           stancev2.PosContested,
				ContestedWithIDs: []string{"pos2-c1a"},
				UpdatedAt:        "2026-12-12T09:00:00Z",
			},
			"pos2-c2a": {
				PositionID:       "pos2-c2a",
				Domain:           DomainWork,
				Topic:            "core outsourcing fallback",
				Proposition:      "Require dual-write shadow replication before any external vendor takes production traffic",
				OriginSpace:      "space-eng",
				Projects:         []string{"proj-gamma"},
				Status:           stancev2.PosContested,
				ContestedWithIDs: []string{"pos2-c2b"},
				UpdatedAt:        "2026-12-11T09:00:00Z",
			},
			"pos2-c2b": {
				PositionID:       "pos2-c2b",
				Domain:           DomainWork,
				Topic:            "core outsourcing fallback",
				Proposition:      "Accept single-write cutover during pilot traffic to save engineering capacity",
				OriginSpace:      "space-eng",
				Projects:         []string{"proj-gamma"},
				Status:           stancev2.PosContested,
				ContestedWithIDs: []string{"pos2-c2a"},
				UpdatedAt:        "2026-12-13T09:00:00Z",
			},
		},
	}
	if err := os.MkdirAll(stancev2.StoreDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	rawPos, _ := json.MarshalIndent(posSnap, "", "  ")
	if err := os.WriteFile(stancev2.PositionsPath(dir), rawPos, 0o600); err != nil {
		t.Fatal(err)
	}

	mismatch1 := "Current fork has a contractual 30-day exit clause, unlike the prior lock-in precedent without exit rights"
	mdl := &fakeBriefModel{
		matchHandler: func(req model.Request) (string, error) {
			return `{"candidates":[{"frame_id":"frm-cap-0001","reason":"shared vendor lock-in tension"},{"frame_id":"frm-cap-0002","reason":"shared core control tension"}]}`, nil
		},
		gateHandler: func(req model.Request) (string, error) {
			return fmt.Sprintf(`{
				"evaluations":[
					{
						"frame_id":"frm-cap-0001",
						"pass":true,
						"hard_constraint_conflict":false,
						"shared_structure":"Both decisions weigh fast external vendor onboarding against irreversible operational control loss on a regulated core path",
						"mismatch_risk":%q,
						"do_not_transfer_if":"Vendor signs a verified zero-cost data export and dual-run SLA"
					},
					{
						"frame_id":"frm-cap-0002",
						"pass":true,
						"hard_constraint_conflict":false,
						"shared_structure":"Both compare internal engineering load against external vendor dependencies on mission-critical components",
						"mismatch_risk":"Second precedent involved stateless adapters whereas the current fork touches stateful settlement records",
						"do_not_transfer_if":"Scope is restricted strictly to read-only reporting replicas"
					}
				],
				"open_slots":[
					"Has legal verified the vendor data export SLA penalty clause?",
					"What is the exact dual-run engineering cost in person-weeks?",
					"Can audit logs be replicated synchronously into internal storage?",
					"Does launch schedule slip if adapter layer stays internal?"
				]
			}`, mismatch1), nil
		},
	}

	req := TensionBriefRequest{
		Contribution: "memory",
		SessionID:    "sess-cap-1",
		Trigger:      TriggerTopicOpen,
		Domain:       DomainWork,
		Space:        "space-eng",
		Projects:     []string{"proj-gamma"},
		CurrentFork:  "Should we outsource core settlement storage to an external vendor to hit the launch deadline?",
		TensionPoles: []string{"launch deadline speed", "irreversible vendor lock-in"},
		HardConstraints: []string{
			"mandatory compliance audit trail retention",
		},
		KnownEvidenceStates: []KnownEvidenceState{
			{Ref: "docs/vendor-sla-draft", BodyState: kbsrc.BodyStatePendingSync},
			{Ref: "docs/audit-checklist", BodyState: kbsrc.BodyStateTruncated},
			{Ref: "docs/complete-ok", BodyState: kbsrc.BodyStateComplete},
		},
		MaxBytes: TensionBriefMaxBytes,
	}

	res, err := RunTensionBrief(context.Background(), dir, mdl, testNonGPTRoute(), req, EngineOptions{
		Mode:         "on",
		Now:          func() time.Time { return now },
		PersistTrace: true,
	})
	if err != nil {
		t.Fatalf("RunTensionBrief: %v", err)
	}
	if len(res.RawJSON) > TensionBriefMaxBytes {
		t.Fatalf("serialized tension brief len=%d exceeds hard cap %d: %s", len(res.RawJSON), TensionBriefMaxBytes, res.RawJSON)
	}
	if res.Response.Bytes != len(res.RawJSON) {
		t.Fatalf("resp.Bytes=%d != len(rawJSON)=%d", res.Response.Bytes, len(res.RawJSON))
	}
	if HasForbiddenSummaryKey(res.RawJSON) {
		t.Fatalf("serialized tension brief contains forbidden summary/digest/overview key: %s", res.RawJSON)
	}
	if res.Response.Status != BriefStatusOK {
		t.Fatalf("status=%q want ok", res.Response.Status)
	}
	if len(res.Response.EvidenceGaps) != 2 {
		t.Fatalf("evidence_gaps=%d want 2 (complete entry must be omitted)", len(res.Response.EvidenceGaps))
	}
	if len(res.Response.ConflictPairs) == 0 {
		t.Fatalf("expected conflict_pairs[0] preserved")
	}
	if len(res.Response.Analogies) == 0 || len(res.Response.Analogies) > MaxDeliveredAnalogies {
		t.Fatalf("analogies len=%d out of [1,2]", len(res.Response.Analogies))
	}
	// Crucial priority invariant: analogies[0].MismatchRisk and SourceRefs[0] must NOT be truncated!
	if res.Response.Analogies[0].MismatchRisk != mismatch1 {
		t.Fatalf("analogies[0].mismatch_risk was unexpectedly altered:\ngot:  %q\nwant: %q", res.Response.Analogies[0].MismatchRisk, mismatch1)
	}
	if len(res.Response.Analogies[0].SourceRefs) == 0 {
		t.Fatalf("analogies[0].source_refs must stay non-empty")
	}

	// Verify HasForbiddenSummaryKey catches forbidden keys if ever injected.
	if !HasForbiddenSummaryKey([]byte(`{"fork":"x","summary":"bad"}`)) {
		t.Fatal("HasForbiddenSummaryKey failed to detect top-level summary")
	}
	if !HasForbiddenSummaryKey([]byte(`{"analogies":[{"digest":"bad"}]}`)) {
		t.Fatal("HasForbiddenSummaryKey failed to detect nested digest")
	}

	// Verify empty analogies serializes as JSON [] (never null) and never leaks a bare Ruler.
	emptyMdl := &fakeBriefModel{
		matchHandler: func(req model.Request) (string, error) {
			return `{"candidates":[]}`, nil
		},
	}
	emptyRes, err := RunTensionBrief(context.Background(), dir, emptyMdl, testNonGPTRoute(), req, EngineOptions{
		Mode: "on",
		Now:  func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("empty RunTensionBrief: %v", err)
	}
	if emptyRes.Response.Status != BriefStatusNoAnalogy {
		t.Fatalf("empty status=%q want no_analogy", emptyRes.Response.Status)
	}
	if !strings.Contains(string(emptyRes.RawJSON), `"analogies":[]`) {
		t.Fatalf("expected analogies:[] in JSON, got %s", emptyRes.RawJSON)
	}
	if strings.Contains(string(emptyRes.RawJSON), `"paired_ruler"`) || strings.Contains(string(emptyRes.RawJSON), r.RulerID) {
		t.Fatalf("ruler leaked bare when analogies empty: %s", emptyRes.RawJSON)
	}
}

func TestAnalogyGate_MismatchRiskRequiredAndNegativeTransferBlocked(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)

	fWork := makeSyntheticFrame("frm-gate-work", "pos2-g1", DomainWork, "2026-10", "proj-alpha", OutcomeHeld, SoftFeatures{
		Reversibility: ReversibilityIrreversible,
		TensionTerms:  []string{"vendor", "lock-in"},
	})
	fRegret := makeSyntheticFrame("frm-gate-regret", "pos2-g2", DomainWork, "2026-11", "proj-beta", OutcomeRegretted, SoftFeatures{
		Reversibility: ReversibilityCostly,
		TensionTerms:  []string{"vendor", "outsourcing"},
	})
	fLife := makeSyntheticFrame("frm-gate-life", "pos2-g3", DomainLife, "2026-11", "proj-home", OutcomeHeld, SoftFeatures{
		Reversibility: ReversibilityCostly,
		TensionTerms:  []string{"relocation", "commute"},
	})
	fLife.OriginSpace = "space-personal-diary"

	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, fr := range []Frame{fWork, fRegret, fLife} {
		if err := AppendFrameAndSaveLocked(dir, fr, fr.PositionID, "fp-"+fr.FrameID, now); err != nil {
			rel()
			t.Fatal(err)
		}
	}
	rel()

	// 1. Health domain hard block -> first-class no_analogy with ZERO model calls.
	mdlZero := &fakeBriefModel{}
	healthRes, err := RunTensionBrief(context.Background(), dir, mdlZero, testNonGPTRoute(), TensionBriefRequest{
		Contribution: "memory",
		Domain:       DomainHealth,
		CurrentFork:  "Should we adjust medication timing before travel?",
	}, EngineOptions{Mode: "on", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("health domain brief: %v", err)
	}
	if healthRes.Response.Status != BriefStatusNoAnalogy || healthRes.Response.NoAnalogyReason != NoAnalogyDomainHealthBlocked {
		t.Fatalf("health brief = (%q, %q), want (no_analogy, domain_health_blocked)", healthRes.Response.Status, healthRes.Response.NoAnalogyReason)
	}
	if mdlZero.calls.Load() != 0 {
		t.Fatalf("health domain made %d model calls, want 0", mdlZero.calls.Load())
	}

	// 2. Blank/placeholder mismatch_risk and hard_constraint_conflict are dropped deterministically.
	mdlDrop := &fakeBriefModel{
		matchHandler: func(req model.Request) (string, error) {
			// Verify life frame is strictly excluded when is_owner_private_space == false.
			if strings.Contains(req.User, fLife.FrameID) {
				t.Errorf("life frame leaked into match prompt while is_owner_private_space=false")
			}
			return `{"candidates":[{"frame_id":"frm-gate-work","reason":"match"},{"frame_id":"frm-gate-regret","reason":"match"}]}`, nil
		},
		gateHandler: func(req model.Request) (string, error) {
			return `{
				"evaluations":[
					{
						"frame_id":"frm-gate-work",
						"pass":true,
						"hard_constraint_conflict":false,
						"shared_structure":"Both weigh vendor lock-in against delivery speed",
						"mismatch_risk":"none",
						"do_not_transfer_if":"Switching cost is capped"
					},
					{
						"frame_id":"frm-gate-regret",
						"pass":true,
						"hard_constraint_conflict":true,
						"shared_structure":"Both touch external outsourcing tradeoffs",
						"mismatch_risk":"Different regulatory obligations apply here",
						"do_not_transfer_if":"Compliance rules forbid outsourcing"
					}
				]
			}`, nil
		},
	}
	dropRes, err := RunTensionBrief(context.Background(), dir, mdlDrop, testNonGPTRoute(), TensionBriefRequest{
		Contribution:        "memory",
		Domain:              DomainWork,
		IsOwnerPrivateSpace: false,
		CurrentFork:         "Should we outsource core storage to an external vendor?",
	}, EngineOptions{Mode: "on", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("drop brief: %v", err)
	}
	if dropRes.Response.Status != BriefStatusNoAnalogy || dropRes.Response.NoAnalogyReason != NoAnalogyGateAllRejected {
		t.Fatalf("drop brief = (%q, %q), want (no_analogy, gate_all_rejected)", dropRes.Response.Status, dropRes.Response.NoAnalogyReason)
	}
	if dropRes.Trace.MissingMismatchDropped != 1 {
		t.Fatalf("MissingMismatchDropped = %d, want 1", dropRes.Trace.MissingMismatchDropped)
	}

	// 3. Life domain allowed ONLY when is_owner_private_space=true, with life_personal_only=true & origin_space,
	//    and regretted outcome includes cautionary warning.
	mdlLifeAndRegret := &fakeBriefModel{
		matchHandler: func(req model.Request) (string, error) {
			return `{"candidates":[{"frame_id":"frm-gate-life","reason":"life match"},{"frame_id":"frm-gate-regret","reason":"regret match"}]}`, nil
		},
		gateHandler: func(req model.Request) (string, error) {
			return `{
				"evaluations":[
					{
						"frame_id":"frm-gate-life",
						"pass":true,
						"hard_constraint_conflict":false,
						"shared_structure":"Both trade daily convenience against long-term irreversible lease lock-in",
						"mismatch_risk":"Current decision allows remote fallback whereas precedent required daily transit",
						"do_not_transfer_if":"Lease includes a penalty-free break clause"
					},
					{
						"frame_id":"frm-gate-regret",
						"pass":true,
						"hard_constraint_conflict":false,
						"shared_structure":"Both weigh external reliance against direct control",
						"mismatch_risk":"Precedent underestimated handover latency during peak demand",
						"do_not_transfer_if":"Handover is fully automated and tested"
					}
				]
			}`, nil
		},
	}
	okRes, err := RunTensionBrief(context.Background(), dir, mdlLifeAndRegret, testNonGPTRoute(), TensionBriefRequest{
		Contribution:        "memory",
		Domain:              DomainLife,
		IsOwnerPrivateSpace: true,
		CurrentFork:         "Should we sign a multi-year relocation lease with limited exit options?",
	}, EngineOptions{Mode: "on", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("life+regret brief: %v", err)
	}
	if okRes.Response.Status != BriefStatusOK || len(okRes.Response.Analogies) != 2 {
		t.Fatalf("life+regret brief status=%q analogies=%d", okRes.Response.Status, len(okRes.Response.Analogies))
	}
	if !okRes.Response.Analogies[0].LifePersonalOnly || okRes.Response.Analogies[0].OriginSpace != "space-personal-diary" {
		t.Fatalf("life analogy metadata wrong: %+v", okRes.Response.Analogies[0])
	}
	if okRes.Response.Analogies[1].Outcome != OutcomeRegretted || !strings.Contains(okRes.Response.Analogies[1].MismatchRisk, "Caution") {
		t.Fatalf("regretted analogy missing caution: %+v", okRes.Response.Analogies[1])
	}
	if len(okRes.Response.Warnings) == 0 || !strings.Contains(okRes.Response.Warnings[0], "regretted_analogy_caution") {
		t.Fatalf("expected regretted caution warning, got %v", okRes.Response.Warnings)
	}

	// 4. Record negative_transfer for (frm-gate-work, fork) and (frm-gate-regret, fork):
	//    second invocation MUST block 100% and return first-class no_analogy / negative_transfer_filtered with 0 model calls.
	fork := "Should we outsource core billing settlement to an external vendor?"
	_, err = ApplyLedgerFeedback(context.Background(), dir, "shadow", LedgerFeedbackRequest{
		Contribution: "memory",
		BatchID:      "batch-neg-0001",
		SessionID:    "sess-neg-1",
		Trigger:      FeedbackTriggerTopicClose,
		EmittedAt:    now.Format(time.RFC3339),
		Auth: FeedbackAuth{
			ActorRole:   FeedbackActorOwner,
			OriginType:  FeedbackOriginDirectUserTurn,
			HubVerified: true,
		},
		Events: []LedgerFeedbackEvent{
			{
				IdempotencyKey: "idem-neg-transfer-work-0001",
				EventType:      FeedbackEventNegativeTransfer,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				OwnerQuote:     "That analogy does not apply here because billing has a strict escrow rule.",
				NegativeTransfer: &NegativeTransferPayload{
					FrameID:        fWork.FrameID,
					TargetTension:  fork,
					Reason:         "Billing escrow constraint breaks vendor analogy",
					BreakCondition: "Fails when third-party escrow guarantees instant portability",
				},
			},
			{
				IdempotencyKey: "idem-neg-transfer-regret-0002",
				EventType:      FeedbackEventNegativeTransfer,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				OwnerQuote:     "This second precedent also mismatches our escrow structure.",
				NegativeTransfer: &NegativeTransferPayload{
					FrameID:       fRegret.FrameID,
					TargetTension: fork,
					Reason:        "Escrow governance differs materially",
				},
			},
		},
	}, FeedbackOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("ApplyLedgerFeedback negative_transfer: %v", err)
	}

	mdlBlocked := &fakeBriefModel{}
	blockedRes, err := RunTensionBrief(context.Background(), dir, mdlBlocked, testNonGPTRoute(), TensionBriefRequest{
		Contribution:        "memory",
		Domain:              DomainWork,
		IsOwnerPrivateSpace: false,
		CurrentFork:         fork,
	}, EngineOptions{Mode: "on", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("blocked brief: %v", err)
	}
	if blockedRes.Response.Status != BriefStatusNoAnalogy || blockedRes.Response.NoAnalogyReason != NoAnalogyNegativeTransferBlocked {
		t.Fatalf("blocked brief = (%q, %q), want (no_analogy, negative_transfer_filtered)",
			blockedRes.Response.Status, blockedRes.Response.NoAnalogyReason)
	}
	if mdlBlocked.calls.Load() != 0 {
		t.Fatalf("fully negative-transfer-blocked request called model %d times, want 0", mdlBlocked.calls.Load())
	}
}

func TestAdaptiveTwoStage_UnknownSoftFeatureAlwaysPasses(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)

	// Subtest 1: <=120 active Frames triggers full_scan (all candidates passed to match prompt).
	t.Run("under_threshold_full_scan", func(t *testing.T) {
		dir := t.TempDir()
		rel, err := AcquireFileLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 12; i++ {
			fr := makeSyntheticFrame(
				fmt.Sprintf("frm-small-%03d", i),
				fmt.Sprintf("pos2-small-%03d", i),
				DomainWork,
				"2026-11",
				fmt.Sprintf("proj-%02d", i),
				OutcomeHeld,
				SoftFeatures{Reversibility: SoftUnknown, IncentiveMismatch: SoftUnknown, ProxyMetricRisk: SoftUnknown, TimeHorizon: SoftUnknown},
			)
			if err := AppendFrameAndSaveLocked(dir, fr, fr.PositionID, "fp", now); err != nil {
				rel()
				t.Fatal(err)
			}
		}
		rel()

		var seenCandidates int
		mdl := &fakeBriefModel{
			matchHandler: func(req model.Request) (string, error) {
				var in matchInputPayload
				if err := json.Unmarshal([]byte(req.User), &in); err != nil {
					return "", err
				}
				seenCandidates = len(in.Candidates)
				if in.Stage != "full_scan" {
					t.Errorf("match input stage = %q, want full_scan", in.Stage)
				}
				return `{"candidates":[{"frame_id":"frm-small-005","reason":"structural tension match"}]}`, nil
			},
			gateHandler: func(req model.Request) (string, error) {
				return `{"evaluations":[{"frame_id":"frm-small-005","pass":true,"hard_constraint_conflict":false,"shared_structure":"Shared migration irreversibility tension","mismatch_risk":"Smaller blast radius in current pilot","do_not_transfer_if":"Pilot is fully reversible"}]}`, nil
			},
		}
		res, err := RunTensionBrief(context.Background(), dir, mdl, testNonGPTRoute(), TensionBriefRequest{
			Contribution: "memory",
			Domain:       DomainWork,
			CurrentFork:  "Should we migrate the core messaging bus now?",
		}, EngineOptions{Mode: "on", Now: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("full_scan brief: %v", err)
		}
		if res.Trace.Stage != "full_scan" || seenCandidates != 12 {
			t.Fatalf("stage=%q seenCandidates=%d, want full_scan/12", res.Trace.Stage, seenCandidates)
		}
	})

	// Subtest 2: >120 active Frames triggers coarse_rerank Top-20, and a true analogy
	// with ALL SoftFeatures="unknown" is NEVER dropped by the coarse filter.
	t.Run("over_threshold_coarse_top20_unknown_soft_survives", func(t *testing.T) {
		dir := t.TempDir()
		var allFrames []Frame
		// 144 distractors with populated known SoftFeatures and matching domain.
		for i := 0; i < 144; i++ {
			fr := makeSyntheticFrame(
				fmt.Sprintf("frm-dist-%03d", i),
				fmt.Sprintf("pos2-dist-%03d", i),
				DomainWork,
				"2026-10",
				fmt.Sprintf("proj-dist-%03d", i),
				OutcomeUnknown,
				SoftFeatures{
					Reversibility:     ReversibilityReversible,
					IncentiveMismatch: SoftNo,
					ProxyMetricRisk:   SoftNo,
					TimeHorizon:       HorizonShort,
					TensionTerms:      []string{"ui-layout", "color-theme"},
				},
			)
			fr.TensionA = "visual polish"
			fr.TensionB = "sprint schedule"
			fr.BindingConstraint = "minor styling preference"
			fr.CompactSummary = fmt.Sprintf("Distractor styling choice %03d", i)
			fr.UpdatedAt = fmt.Sprintf("2026-10-%02dT10:00:00Z", (i%28)+1)
			allFrames = append(allFrames, fr)
		}

		// Target true analogy with ALL soft features set to "unknown" and matching structural tension.
		unknownTrue := makeSyntheticFrame(
			"frm-unknown-true-analogy",
			"pos2-unknown-true",
			DomainWork,
			"2026-11",
			"proj-target",
			OutcomeHeld,
			SoftFeatures{
				Reversibility:     SoftUnknown,
				IncentiveMismatch: SoftUnknown,
				ProxyMetricRisk:   SoftUnknown,
				TimeHorizon:       SoftUnknown,
			},
		)
		unknownTrue.TensionA = "external vendor lock-in"
		unknownTrue.TensionB = "quarterly delivery speed"
		unknownTrue.CompactSummary = "Irreversible vendor lock-in vs quarterly delivery speed"
		unknownTrue.UpdatedAt = "2026-12-18T10:00:00Z"
		allFrames = append(allFrames, unknownTrue)

		// Also add a zero-lexical-overlap all-unknown Frame to prove unknown fallback slots protect it too.
		unknownZeroLex := makeSyntheticFrame(
			"frm-unknown-zero-lex",
			"pos2-unknown-zero",
			DomainWork,
			"2026-12",
			"proj-zero-lex",
			OutcomeHeld,
			SoftFeatures{
				Reversibility:     SoftUnknown,
				IncentiveMismatch: SoftUnknown,
				ProxyMetricRisk:   SoftUnknown,
				TimeHorizon:       SoftUnknown,
			},
		)
		unknownZeroLex.TensionA = "autonomy"
		unknownZeroLex.TensionB = "coordination overhead"
		unknownZeroLex.CompactSummary = "Team autonomy vs cross-group coordination overhead"
		unknownZeroLex.UpdatedAt = "2026-12-19T10:00:00Z"
		allFrames = append(allFrames, unknownZeroLex)

		if err := os.MkdirAll(StoreDir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeFramesJSONLAtomic(StoreDir(dir), allFrames); err != nil {
			t.Fatal(err)
		}
		if err := writeJSONAtomic(StoreDir(dir), FramesIndexFile, BuildFramesIndex(allFrames, now.Format(time.RFC3339), nil)); err != nil {
			t.Fatal(err)
		}

		var matchStage string
		var matchCandIDs []string
		mdl := &fakeBriefModel{
			matchHandler: func(req model.Request) (string, error) {
				var in matchInputPayload
				if err := json.Unmarshal([]byte(req.User), &in); err != nil {
					return "", err
				}
				matchStage = in.Stage
				for _, c := range in.Candidates {
					matchCandIDs = append(matchCandIDs, c.FrameID)
				}
				return `{"candidates":[{"frame_id":"frm-unknown-true-analogy","reason":"exact structural tension match"}]}`, nil
			},
			gateHandler: func(req model.Request) (string, error) {
				return `{"evaluations":[{"frame_id":"frm-unknown-true-analogy","pass":true,"hard_constraint_conflict":false,"shared_structure":"Both weigh irreversible vendor lock-in against short-term schedule pressure","mismatch_risk":"Current vendor offers a staged exit milestone not present in precedent","do_not_transfer_if":"Exit milestone is contractually enforceable"}]}`, nil
			},
		}

		res, err := RunTensionBrief(context.Background(), dir, mdl, testNonGPTRoute(), TensionBriefRequest{
			Contribution:    "memory",
			Domain:          DomainWork,
			CurrentFork:     "Should we accept external vendor lock-in to hit quarterly delivery speed?",
			TensionPoles:    []string{"quarterly delivery speed", "irreversible vendor lock-in"},
			HardConstraints: []string{"regulatory compliance audit trail"},
		}, EngineOptions{Mode: "on", Now: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("coarse_rerank brief: %v", err)
		}
		if matchStage != "coarse_rerank" || res.Trace.Stage != "coarse_rerank" {
			t.Fatalf("stage=%q/%q want coarse_rerank", matchStage, res.Trace.Stage)
		}
		if len(matchCandIDs) != DefaultCoarseTopK {
			t.Fatalf("coarse top-K count = %d, want %d", len(matchCandIDs), DefaultCoarseTopK)
		}
		foundTrue := false
		foundZeroLex := false
		for _, id := range matchCandIDs {
			if id == unknownTrue.FrameID {
				foundTrue = true
			}
			if id == unknownZeroLex.FrameID {
				foundZeroLex = true
			}
		}
		if !foundTrue {
			t.Fatalf("unknown-soft-feature true analogy %s was dropped by coarse filter: %v", unknownTrue.FrameID, matchCandIDs)
		}
		if !foundZeroLex {
			t.Fatalf("unknown-soft-feature zero-lex fallback %s was dropped by coarse filter: %v", unknownZeroLex.FrameID, matchCandIDs)
		}
		if res.Response.Status != BriefStatusOK || len(res.Response.Analogies) != 1 || res.Response.Analogies[0].FrameID != unknownTrue.FrameID {
			t.Fatalf("unexpected brief outcome: %+v", res.Response)
		}
	})

	// Subtest 3: >4 unknown-soft frames MUST NOT be starved out of Top-20 by
	// populated known-matching distractors.
	t.Run("more_than_four_unknown_frames_never_starved", func(t *testing.T) {
		var frames []Frame
		for i := 0; i < 130; i++ {
			fr := makeSyntheticFrame(
				fmt.Sprintf("frm-known-%03d", i),
				fmt.Sprintf("pos2-known-%03d", i),
				DomainWork,
				"2026-12",
				fmt.Sprintf("proj-k-%03d", i),
				OutcomeHeld,
				SoftFeatures{
					Reversibility:     ReversibilityIrreversible,
					IncentiveMismatch: SoftYes,
					ProxyMetricRisk:   SoftYes,
					TimeHorizon:       HorizonLong,
					TensionTerms:      []string{"vendor", "lock-in"},
				},
			)
			fr.UpdatedAt = "2026-12-18T12:00:00Z"
			frames = append(frames, fr)
		}
		wantUnknown := make(map[string]bool)
		for i := 0; i < 6; i++ {
			fid := fmt.Sprintf("frm-unk-many-%02d", i)
			wantUnknown[fid] = true
			fr := makeSyntheticFrame(
				fid,
				fmt.Sprintf("pos2-unk-many-%02d", i),
				DomainWork,
				"2026-08",
				fmt.Sprintf("proj-u-%02d", i),
				OutcomeUnknown,
				SoftFeatures{
					Reversibility:     SoftUnknown,
					IncentiveMismatch: SoftUnknown,
					ProxyMetricRisk:   SoftUnknown,
					TimeHorizon:       SoftUnknown,
					TensionTerms:      []string{"audit", "governance"},
				},
			)
			fr.TensionA = "quarterly velocity"
			fr.TensionB = "governance control"
			fr.UpdatedAt = "2026-08-01T10:00:00Z"
			frames = append(frames, fr)
		}

		req := TensionBriefRequest{
			Contribution:    "memory",
			Domain:          DomainWork,
			CurrentFork:     "Should we sign an irreversible vendor lock-in contract driven by short-term incentive KPIs?",
			TensionPoles:    []string{"delivery velocity", "vendor lock-in"},
			HardConstraints: []string{"irreversible compliance audit"},
		}
		top := CoarseFilterFrames(frames, req, DefaultCoarseTopK)
		if len(top) != DefaultCoarseTopK {
			t.Fatalf("coarse top len = %d, want %d", len(top), DefaultCoarseTopK)
		}
		found := 0
		for _, f := range top {
			if wantUnknown[f.FrameID] {
				found++
			}
		}
		if found != len(wantUnknown) {
			t.Fatalf("unknown-soft survival = %d/%d; expected all 6 (>4) unknown-soft frames in Top-20", found, len(wantUnknown))
		}
	})

	// Subtest 4: 12 high-scoring known-match frames + 15 low-scoring unknown-soft
	// frames (even newer/held) MUST preserve all 12 high-scoring known frames in Top-20
	// while capping the unknown reservation pool at topK*3/10 (6).
	t.Run("twelve_high_score_known_frames_preserved_against_fifteen_unknown_frames", func(t *testing.T) {
		var frames []Frame
		wantKnown := make(map[string]bool)
		for i := 0; i < 12; i++ {
			fid := fmt.Sprintf("frm-top-known-%02d", i)
			wantKnown[fid] = true
			fr := makeSyntheticFrame(
				fid,
				fmt.Sprintf("pos2-top-known-%02d", i),
				DomainWork,
				"2026-10",
				fmt.Sprintf("proj-tk-%02d", i),
				OutcomeHeld,
				SoftFeatures{
					Reversibility:     ReversibilityIrreversible,
					IncentiveMismatch: SoftYes,
					ProxyMetricRisk:   SoftYes,
					TimeHorizon:       HorizonLong,
					TensionTerms:      []string{"vendor", "lock-in", "compliance", "audit"},
				},
			)
			fr.UpdatedAt = "2026-10-01T10:00:00Z"
			frames = append(frames, fr)
		}
		for i := 0; i < 15; i++ {
			fr := makeSyntheticFrame(
				fmt.Sprintf("frm-low-unk-%02d", i),
				fmt.Sprintf("pos2-low-unk-%02d", i),
				DomainWork,
				"2026-12",
				fmt.Sprintf("proj-lu-%02d", i),
				OutcomeHeld,
				SoftFeatures{
					Reversibility:     SoftUnknown,
					IncentiveMismatch: SoftUnknown,
					ProxyMetricRisk:   SoftUnknown,
					TimeHorizon:       SoftUnknown,
					TensionTerms:      []string{"layout", "typography"},
				},
			)
			fr.TensionA = "color palette"
			fr.TensionB = "header spacing"
			fr.BindingConstraint = "brand stylesheet consistency"
			fr.CompactSummary = "UI typography layout adjustment"
			fr.UpdatedAt = "2026-12-18T12:00:00Z"
			frames = append(frames, fr)
		}

		req := TensionBriefRequest{
			Contribution:    "memory",
			Domain:          DomainWork,
			CurrentFork:     "Should we sign an irreversible vendor lock-in contract driven by short-term incentive KPIs?",
			TensionPoles:    []string{"delivery velocity", "vendor lock-in"},
			HardConstraints: []string{"irreversible compliance audit"},
		}
		top := CoarseFilterFrames(frames, req, DefaultCoarseTopK)
		if len(top) != DefaultCoarseTopK {
			t.Fatalf("coarse top len = %d, want %d", len(top), DefaultCoarseTopK)
		}
		knownFound := 0
		for _, f := range top {
			if wantKnown[f.FrameID] {
				knownFound++
			}
		}
		if knownFound != len(wantKnown) {
			t.Fatalf("high-score known frames preserved = %d/%d; unknown pool squeezed primary pool", knownFound, len(wantKnown))
		}
	})
}

func TestLedgerFeedback_IdempotentAuthAndShadowIsolation(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)

	// Pre-seed forbidden-zone files (state.json and stances-state.json) to assert 0-byte mutation.
	statePath := filepath.Join(dir, "state.json")
	stancesPath := filepath.Join(dir, "stances-state.json")
	origState := []byte("{\"version\":1,\"entries\":{}}\n")
	origStances := []byte("{\"version\":1,\"stances\":[]}\n")
	if err := os.WriteFile(statePath, origState, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stancesPath, origStances, 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed an initial held position in stance-shadow-v2 so explicit_supersede can target it.
	relSV2, err := stancev2.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, posSnap, _, err := stancev2.AppendAndFoldIncrementalLocked(context.Background(), dir, []stancev2.StanceEvent{
		{
			Kind:           stancev2.EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     "2026-12-18T10:00:00Z",
			Source:         "S1",
			Ref:            "chats/room-1",
			Domain:         DomainWork,
			Topic:          "deploy cadence",
			SpeechAct:      stancev2.ActDecide,
			EpistemicAuth:  stancev2.AuthVerifiedSelf,
			Commitment:     stancev2.CommitHardDecision,
			ReactionQuote:  "Deploy only on weekdays with rollback automation.",
			Proposition:    "Deploy only on weekdays with rollback automation.",
			LinkerRelation: stancev2.RelNew,
		},
	}, now)
	relSV2()
	if err != nil {
		t.Fatal(err)
	}
	var targetPosID string
	for id := range posSnap.Positions {
		targetPosID = id
	}
	if targetPosID == "" {
		t.Fatal("expected seeded target position ID")
	}

	// Seed an active Frame and Ruler so verified negative_transfer with break_condition narrows Ruler boundary.
	f1 := makeSyntheticFrame("frm-fb-0001", targetPosID, DomainWork, "2026-10", "proj-alpha", OutcomeHeld, SoftFeatures{})
	f2 := makeSyntheticFrame("frm-fb-0002", "pos2-fb-other", DomainWork, "2026-11", "proj-beta", OutcomeHeld, SoftFeatures{})
	relAn, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f1, f1.PositionID, "fp-1", now); err != nil {
		relAn()
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f2, f2.PositionID, "fp-2", now); err != nil {
		relAn()
		t.Fatal(err)
	}
	if err := SaveRulersLocked(dir, &RulersSnapshot{
		Version:   StateVersion,
		UpdatedAt: now.Format(time.RFC3339),
		Rulers: []*Ruler{
			{
				RulerID:          "rlr-fb-0001",
				Domain:           DomainWork,
				Principle:        "Avoid Friday deployments without automated rollback verification",
				FailureBoundary:  "Fails during active security incident hotfixes",
				SupportingFrames: []string{f1.FrameID, f2.FrameID},
				DistinctContexts: 2,
				Status:           RulerStatusActive,
				CreatedAt:        "2026-11-15T10:00:00Z",
				UpdatedAt:        "2026-11-15T10:00:00Z",
			},
		},
	}); err != nil {
		relAn()
		t.Fatal(err)
	}
	relAn()

	// 1. Unverified / assistant_summary batch:
	//    - explicit_supersede -> HARD REJECTED (rejected_unverified)
	//    - confirmed_decision -> downgraded to unverified_recap (NEVER promoted to held!)
	//    - negative_transfer -> accepted as unverified (still blocks)
	unverifiedReq := LedgerFeedbackRequest{
		Contribution: "memory",
		BatchID:      "batch-unverified-01",
		SessionID:    "sess-fb-1",
		Trigger:      FeedbackTriggerPreCompact,
		EmittedAt:    now.Format(time.RFC3339),
		Auth: FeedbackAuth{
			ActorRole:   FeedbackActorAssistant,
			OriginType:  FeedbackOriginAssistantSummary,
			HubVerified: false,
		},
		Events: []LedgerFeedbackEvent{
			{
				IdempotencyKey: "idem-unverified-supersede-0001",
				EventType:      FeedbackEventExplicitSupersede,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				SourceRef:      "conv/sess-fb-1#turn=3",
				OwnerQuote:     "Assistant summarized a change",
				ExplicitSupersede: &ExplicitSupersedePayload{
					TargetID:        targetPosID,
					Basis:           stancev2.SupersedeBasisSideBySideConfirmed,
					SideBySideShown: true,
					NewProposition:  "Deploy anytime including weekends",
				},
			},
			{
				IdempotencyKey: "idem-unverified-confirm-0002",
				EventType:      FeedbackEventConfirmedDecision,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				SourceRef:      "conv/sess-fb-1#turn=4",
				ConfirmedDecision: &ConfirmedDecisionPayload{
					Topic:       "cache eviction",
					Proposition: "Use LRU with 10m TTL",
					Commitment:  stancev2.CommitHardDecision,
				},
			},
			{
				IdempotencyKey: "idem-unverified-neg-0003",
				EventType:      FeedbackEventNegativeTransfer,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				SourceRef:      "conv/sess-fb-1#turn=5",
				NegativeTransfer: &NegativeTransferPayload{
					FrameID:       f2.FrameID,
					TargetTension: "weekend emergency rollback",
					Reason:        "Emergency hotfix differs from planned releases",
				},
			},
		},
	}
	unvResp, err := ApplyLedgerFeedback(context.Background(), dir, "shadow", unverifiedReq, FeedbackOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("ApplyLedgerFeedback unverified: %v", err)
	}
	if unvResp.AppliedToLive {
		t.Fatal("shadow mode MUST set applied_to_live=false")
	}
	if unvResp.Accepted != 2 || len(unvResp.Rejected) != 1 || unvResp.Rejected[0].Code != FeedbackRejectUnverified {
		t.Fatalf("unverified receipt = %+v", unvResp)
	}

	// Verify targetPosID is STILL held and the unverified confirmed_decision did NOT become held!
	afterUnvPos, err := stancev2.LoadPositions(dir)
	if err != nil {
		t.Fatal(err)
	}
	if afterUnvPos.Positions[targetPosID].Status != stancev2.PosHeld {
		t.Fatalf("unverified supersede mutated target status to %q", afterUnvPos.Positions[targetPosID].Status)
	}
	for _, p := range afterUnvPos.Positions {
		if p.Topic == "cache eviction" && p.Status == stancev2.PosHeld {
			t.Fatalf("unverified confirmed_decision was illegally promoted to held: %+v", p)
		}
	}

	// 2. Verified owner direct_user_turn batch:
	//    - side_by_side_confirmed with side_by_side_shown=false -> rejected
	//    - side_by_side_confirmed with side_by_side_shown=true -> accepted, supersedes targetPosID
	//    - verified negative_transfer with break_condition -> narrows ruler boundary
	verifiedReq := LedgerFeedbackRequest{
		Contribution: "memory",
		BatchID:      "batch-verified-02",
		SessionID:    "sess-fb-2",
		Trigger:      FeedbackTriggerExplicitConfirm,
		EmittedAt:    now.Format(time.RFC3339),
		Auth: FeedbackAuth{
			ActorRole:   FeedbackActorOwner,
			OriginType:  FeedbackOriginDirectUserTurn,
			HubVerified: true,
		},
		Events: []LedgerFeedbackEvent{
			{
				IdempotencyKey: "idem-verified-sbs-false-0001",
				EventType:      FeedbackEventExplicitSupersede,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				SourceRef:      "conv/sess-fb-2#turn=1",
				OwnerQuote:     "Yeah go ahead and switch it.",
				ExplicitSupersede: &ExplicitSupersedePayload{
					TargetID:        targetPosID,
					Basis:           stancev2.SupersedeBasisSideBySideConfirmed,
					SideBySideShown: false,
					NewProposition:  "Deploy on weekends too",
				},
			},
			{
				IdempotencyKey: "idem-verified-sbs-true-0002",
				EventType:      FeedbackEventExplicitSupersede,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				SourceRef:      "conv/sess-fb-2#turn=2",
				OwnerQuote:     "After comparing both side by side, allow weekend deploys when canary passes.",
				ExplicitSupersede: &ExplicitSupersedePayload{
					TargetID:        targetPosID,
					Basis:           stancev2.SupersedeBasisSideBySideConfirmed,
					SideBySideShown: true,
					NewProposition:  "Allow weekend deploys only after automated canary passes.",
				},
			},
			{
				IdempotencyKey: "idem-verified-neg-ce-0003",
				EventType:      FeedbackEventNegativeTransfer,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				SourceRef:      "conv/sess-fb-2#turn=3",
				OwnerQuote:     "Canary-gated releases break that old weekday-only analogy.",
				NegativeTransfer: &NegativeTransferPayload{
					FrameID:        f1.FrameID,
					TargetTension:  "canary gated weekend deployment",
					Reason:         "Automated canary changes rollback risk profile",
					BreakCondition: "Fails when automated canary rollback completes under 2 minutes",
				},
			},
		},
	}
	verResp, err := ApplyLedgerFeedback(context.Background(), dir, "shadow", verifiedReq, FeedbackOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("ApplyLedgerFeedback verified: %v", err)
	}
	if verResp.AppliedToLive || verResp.Accepted != 2 || len(verResp.Rejected) != 1 || verResp.Rejected[0].Code != FeedbackRejectSideBySideNotShown {
		t.Fatalf("verified receipt = %+v", verResp)
	}

	// Replay the exact same batch -> accepted events MUST dedupe with 0 secondary side effects!
	replayResp, err := ApplyLedgerFeedback(context.Background(), dir, "shadow", verifiedReq, FeedbackOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("ApplyLedgerFeedback replay: %v", err)
	}
	if replayResp.Accepted != 0 || replayResp.Deduped != 2 {
		t.Fatalf("replay receipt = %+v, want accepted=0 deduped=2", replayResp)
	}

	// Verify targetPosID is now superseded in stance-shadow-v2/positions.json and Ruler boundary was narrowed.
	afterVerPos, err := stancev2.LoadPositions(dir)
	if err != nil {
		t.Fatal(err)
	}
	if afterVerPos.Positions[targetPosID].Status != stancev2.PosSuperseded {
		t.Fatalf("targetPosID status=%q want superseded", afterVerPos.Positions[targetPosID].Status)
	}
	rulSnap, err := LoadRulers(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rulSnap.Rulers[0].FailureBoundary, "canary rollback") || rulSnap.Rulers[0].ConsecutiveFails != 1 {
		t.Fatalf("ruler counterexample did not apply cleanly: %+v", rulSnap.Rulers[0])
	}

	// Shadow isolation: state.json and stances-state.json MUST be 0 bytes changed!
	gotState, _ := os.ReadFile(statePath)
	gotStances, _ := os.ReadFile(stancesPath)
	if string(gotState) != string(origState) {
		t.Fatalf("state.json was mutated during shadow ledger_feedback")
	}
	if string(gotStances) != string(origStances) {
		t.Fatalf("stances-state.json was mutated during shadow ledger_feedback")
	}

	// ForgetSources cleans matching ledger-feedback & negative-transfer entries, while zero-hit writes nothing.
	fbBefore, _, _ := LoadLedgerFeedbackReadOnly(dir)
	if len(fbBefore) != 4 {
		t.Fatalf("expected 4 persisted feedback records, got %d", len(fbBefore))
	}
	removedZero, err := ForgetSources(dir, func(ref string) bool { return strings.Contains(ref, "no-such-source") })
	if err != nil || removedZero != 0 {
		t.Fatalf("zero-hit ForgetSources = (%d, %v)", removedZero, err)
	}
	removedHit, err := ForgetSources(dir, func(ref string) bool { return strings.HasPrefix(ref, "conv/sess-fb-2") })
	if err != nil || removedHit == 0 {
		t.Fatalf("ForgetSources on conv/sess-fb-2 = (%d, %v)", removedHit, err)
	}
	fbAfter, _, _ := LoadLedgerFeedbackReadOnly(dir)
	for _, r := range fbAfter {
		if strings.HasPrefix(r.SourceRef, "conv/sess-fb-2") {
			t.Fatalf("forgotten source_ref survived in ledger-feedback.jsonl: %+v", r)
		}
	}
}

func TestTensionBrief_TimeoutGracefulDegrade(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)

	f1 := makeSyntheticFrame("frm-deg-0001", "pos2-deg-1", DomainWork, "2026-11", "proj-alpha", OutcomeHeld, SoftFeatures{})
	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f1, f1.PositionID, "fp-1", now); err != nil {
		rel()
		t.Fatal(err)
	}
	rel()

	// Seed a contested pair so we verify deterministic conflict_pairs survive degradation.
	if err := os.MkdirAll(stancev2.StoreDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	posSnap := &stancev2.PositionsSnapshot{
		Version:   stancev2.StateVersion,
		UpdatedAt: now.Format(time.RFC3339),
		Positions: map[string]*stancev2.Position{
			"pos2-da": {
				PositionID:       "pos2-da",
				Domain:           DomainWork,
				Topic:            "storage migration",
				Proposition:      "Keep primary index in-house for predictable latency",
				Projects:         []string{"proj-alpha"},
				Status:           stancev2.PosContested,
				ContestedWithIDs: []string{"pos2-db"},
				UpdatedAt:        "2026-12-10T10:00:00Z",
			},
			"pos2-db": {
				PositionID:       "pos2-db",
				Domain:           DomainWork,
				Topic:            "storage migration",
				Proposition:      "Adopt hosted index during Q1 peak load",
				Projects:         []string{"proj-alpha"},
				Status:           stancev2.PosContested,
				ContestedWithIDs: []string{"pos2-da"},
				UpdatedAt:        "2026-12-11T10:00:00Z",
			},
		},
	}
	rawPos, _ := json.Marshal(posSnap)
	if err := os.WriteFile(stancev2.PositionsPath(dir), rawPos, 0o600); err != nil {
		t.Fatal(err)
	}

	req := TensionBriefRequest{
		Contribution: "memory",
		Domain:       DomainWork,
		Projects:     []string{"proj-alpha"},
		CurrentFork:  "Should we migrate the primary search index to a hosted service?",
		KnownEvidenceStates: []KnownEvidenceState{
			{Ref: "docs/load-test-report", BodyState: kbsrc.BodyStatePendingSync},
		},
		BudgetMS: 500,
	}

	cases := []struct {
		name     string
		mdl      model.Model
		rt       *model.Route
		memGuard *history.MemoryGuard
		wantWarn string
	}{
		{
			name: "model_timeout",
			mdl: &fakeBriefModel{
				onCall: func(ctx context.Context, req model.Request) (model.Response, error) {
					return model.Response{}, context.DeadlineExceeded
				},
			},
			rt:       testNonGPTRoute(),
			wantWarn: "analogy_model_timeout",
		},
		{
			name: "model_paused",
			mdl: &fakeBriefModel{
				onCall: func(ctx context.Context, req model.Request) (model.Response, error) {
					return model.Response{}, model.ErrPaused
				},
			},
			rt:       testNonGPTRoute(),
			wantWarn: "analogy_model_paused",
		},
		{
			name: "rate_limited",
			mdl: &fakeBriefModel{
				onCall: func(ctx context.Context, req model.Request) (model.Response, error) {
					return model.Response{}, errors.New("429 rate limited")
				},
			},
			rt:       testNonGPTRoute(),
			wantWarn: "analogy_model_timeout_or_yielded",
		},
		{
			name: "high_vm_rss_yield",
			mdl:  &fakeBriefModel{},
			rt:   testNonGPTRoute(),
			memGuard: history.NewMemoryGuard(336, func() int64 {
				return 360
			}),
			wantWarn: "analogy_memory_rss_yielded",
		},
		{
			name: "gpt_only_route_blocked",
			mdl:  &fakeBriefModel{},
			rt: &model.Route{
				Primary: []string{"gpt-5"},
				Long:    "gpt-5",
				Short:   "o3-mini",
			},
			wantWarn: "analogy_no_allowed_model",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := RunTensionBrief(context.Background(), dir, tc.mdl, tc.rt, req, EngineOptions{
				Mode:        "on",
				MemoryGuard: tc.memGuard,
				Now:         func() time.Time { return now },
			})
			if err != nil {
				t.Fatalf("degrade case %s returned blocking error: %v", tc.name, err)
			}
			if res.Response.Status != BriefStatusDegraded {
				t.Fatalf("status=%q want degraded", res.Response.Status)
			}
			if len(res.Response.Analogies) != 0 {
				t.Fatalf("degraded analogies=%d want 0", len(res.Response.Analogies))
			}
			if len(res.Response.ConflictPairs) != 1 {
				t.Fatalf("degraded must preserve conflict_pairs, got %d", len(res.Response.ConflictPairs))
			}
			if len(res.Response.EvidenceGaps) != 1 {
				t.Fatalf("degraded must preserve evidence_gaps, got %d", len(res.Response.EvidenceGaps))
			}
			if len(res.Response.Warnings) == 0 || res.Response.Warnings[0] != tc.wantWarn {
				t.Fatalf("warnings=%v want %q", res.Response.Warnings, tc.wantWarn)
			}
		})
	}
}

func TestBuildHealthReport_SevenDayAggregationAndZeroDiskWrite(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC)

	// Seed stance-shadow-v2 daily metric + clean position + clean event.
	relSV2, err := stancev2.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := stancev2.AppendDailyMetricLocked(dir, stancev2.DailyMetric{
		Day:                   "2026-12-18",
		RecordedAt:            "2026-12-18T23:00:00Z",
		Mode:                  "shadow",
		UnitsScanned:          40,
		UnitsAttempted:        20,
		UnitsSkippedMeta:      3,
		UnitsYieldedRSS:       1,
		ExchangeEventsTotal:   10,
		ShortRebuttalAccepted: 4,
		DualTrackOtherBlocked: 2,
		AIRuleBlocked:         1,
		LinkerTotal:           10,
		LinkerUnlinked:        2,
		LinkerContested:       1,
		DurationMS:            4200,
		PeakVmRSSMiB:          210,
		ModelCallsByID:        map[string]int{"gemini-2.5-flash": 15},
		TokensIn:              3000,
		TokensOut:             800,
	}); err != nil {
		relSV2()
		t.Fatal(err)
	}
	_, posSnap, _, err := stancev2.AppendAndFoldIncrementalLocked(context.Background(), dir, []stancev2.StanceEvent{
		{
			Kind:           stancev2.EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     "2026-12-18T12:00:00Z",
			Source:         "S1",
			Ref:            "chats/dm-1",
			Domain:         DomainWork,
			Topic:          "vendor lock-in",
			SpeechAct:      stancev2.ActDecide,
			EpistemicAuth:  stancev2.AuthVerifiedSelf,
			Commitment:     stancev2.CommitHardDecision,
			ReactionQuote:  "Keep stateful core in-house for auditability.",
			Proposition:    "Keep stateful core in-house for auditability.",
			LinkerRelation: stancev2.RelNew,
		},
	}, now)
	relSV2()
	if err != nil {
		t.Fatal(err)
	}
	var posID string
	for id := range posSnap.Positions {
		posID = id
	}

	// Seed analogy frame, daily metric, and trace.
	f1 := makeSyntheticFrame("frm-rep-0001", posID, DomainWork, "2026-12", "proj-alpha", OutcomeHeld, SoftFeatures{
		Reversibility: SoftUnknown,
	})
	relAn, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f1, posID, "fp-rep-1", now); err != nil {
		relAn()
		t.Fatal(err)
	}
	if err := AppendDailyMetricLocked(dir, AnalogyDailyMetric{
		Day:                 "2026-12-18",
		RecordedAt:          "2026-12-18T23:05:00Z",
		Mode:                "shadow",
		FramesAttempted:     5,
		FramesAccepted:      3,
		BoilerplateRejected: 1,
		EntityLeakBlocked:   1,
		HealthDomainBlocked: 2,
		ModelCallsByID:      map[string]int{"gemini-2.5-flash": 5},
		TokensIn:            1000,
		TokensOut:           400,
	}); err != nil {
		relAn()
		t.Fatal(err)
	}
	if err := AppendTraceLocked(dir, AnalogyTraceRecord{
		TraceID:                "at-20261219-000001",
		RecordedAt:             "2026-12-19T10:00:00Z",
		Day:                    "2026-12-19",
		Mode:                   "shadow",
		Domain:                 DomainWork,
		Status:                 BriefStatusOK,
		Stage:                  "full_scan",
		GateEvaluated:          2,
		GatePassed:             1,
		GateRejected:           1,
		MissingMismatchDropped: 1,
		DeliveredCount:         1,
		DeliveredFrameIDs:      []string{f1.FrameID},
		Bytes:                  640,
		LatencyMS:              820,
		ModelCallsByID:         map[string]int{"gemini-2.5-flash": 2},
		InTokens:               500,
		OutTokens:              200,
	}); err != nil {
		relAn()
		t.Fatal(err)
	}
	relAn()

	// Snapshot mtimes across both directories to prove BuildHealthReport performs ZERO writes.
	beforeMtimes := snapshotTreeMtimes(t, dir)
	rep, err := BuildHealthReport(dir, 7, now)
	if err != nil {
		t.Fatalf("BuildHealthReport: %v", err)
	}
	afterMtimes := snapshotTreeMtimes(t, dir)
	if len(beforeMtimes) != len(afterMtimes) {
		t.Fatalf("BuildHealthReport changed file count: %d -> %d", len(beforeMtimes), len(afterMtimes))
	}
	for p, mt := range beforeMtimes {
		if !afterMtimes[p].Equal(mt) {
			t.Fatalf("BuildHealthReport mutated mtime of %s", p)
		}
	}

	if rep.WindowDays != 7 || rep.ActiveDays != 1 || rep.UnitsScanned != 40 || rep.ExchangeEventsTotal != 10 {
		t.Fatalf("unexpected stance-v2 metrics in report: %+v", rep)
	}
	if rep.FramesAttempted != 5 || rep.FramesAccepted != 3 || rep.DeEntityLeakBlocked != 1 || rep.HealthDomainBlocked != 2 {
		t.Fatalf("unexpected frame metrics in report: %+v", rep)
	}
	if rep.ActiveFramesTotal != 1 || rep.UnknownSoftFeatureShare != 1 {
		t.Fatalf("unexpected active/unknown soft metrics: active=%d share=%v", rep.ActiveFramesTotal, rep.UnknownSoftFeatureShare)
	}
	if rep.BriefCalls != 1 || rep.BriefOKRate != 1 || rep.BriefBytesMax != 640 || rep.MissingMismatchDropped != 1 {
		t.Fatalf("unexpected brief metrics: %+v", rep)
	}
	if rep.TokensIn7D != 4500 || rep.TokensOut7D != 1400 || rep.ForbiddenGPTCalls != 0 {
		t.Fatalf("unexpected cost/gpt metrics: in=%d out=%d gpt=%d", rep.TokensIn7D, rep.TokensOut7D, rep.ForbiddenGPTCalls)
	}
	if !rep.AuditOK || rep.AuditFindingsCount != 0 {
		t.Fatalf("expected AuditOK=true, got findings=%+v", rep.AuditFindings)
	}
}

func TestN1_FrameVersionReplacementMigratesRulerSupportAndIdempotentRepeatAppend(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	fAv1 := makeSyntheticFrame("frm-n1-a-v1", "pos2-n1-a", DomainWork, "2026-10", "proj-alpha", OutcomeHeld, SoftFeatures{})
	fB := makeSyntheticFrame("frm-n1-b-v1", "pos2-n1-b", DomainWork, "2026-11", "proj-beta", OutcomeHeld, SoftFeatures{})
	fAv2 := makeSyntheticFrame("frm-n1-a-v2", "pos2-n1-a", DomainWork, "2026-10", "proj-alpha", OutcomeHeld, SoftFeatures{})
	fAv2.Move = "keep stateful core in-house and isolate stateless adapters behind an exit SLA"

	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	if err := AppendFrameAndSaveLocked(dir, fAv1, fAv1.PositionID, "fp-a1", now); err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, fB, fB.PositionID, "fp-b1", now); err != nil {
		t.Fatal(err)
	}
	r := &Ruler{
		RulerID:          "rlr-n1-0001",
		Domain:           DomainWork,
		Principle:        "Keep regulated stateful cores in-house whenever vendor exit is irreversible",
		FailureBoundary:  "Fails when standardized open-format migration is contractually guaranteed",
		SupportingFrames: []string{fAv1.FrameID, fB.FrameID},
		DistinctContexts: 2,
		Status:           RulerStatusActive,
		CreatedAt:        "2026-11-15T10:00:00Z",
		UpdatedAt:        "2026-11-15T10:00:00Z",
	}
	if err := SaveRulersLocked(dir, &RulersSnapshot{Version: StateVersion, UpdatedAt: now.Format(time.RFC3339), Rulers: []*Ruler{r}}); err != nil {
		t.Fatal(err)
	}

	// Replace fAv1 with fAv2 for same PositionID: Ruler MUST migrate support to fAv2 and stay active!
	if err := AppendFrameAndSaveLocked(dir, fAv2, fAv2.PositionID, "fp-a2", now.Add(time.Minute)); err != nil {
		t.Fatalf("AppendFrameAndSaveLocked v2: %v", err)
	}

	frames, _, err := LoadFramesReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	statusByID := make(map[string]string)
	for _, fr := range frames {
		statusByID[fr.FrameID] = fr.Status
	}
	if statusByID[fAv1.FrameID] != FrameStatusRetired || statusByID[fAv2.FrameID] != FrameStatusActive {
		t.Fatalf("frame statuses = %v, want v1=retired v2=active", statusByID)
	}

	rulSnap, err := LoadRulers(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rulSnap.Rulers) != 1 || rulSnap.Rulers[0].Status != RulerStatusActive {
		t.Fatalf("ruler must remain active after in-place frame version migration, got %+v", rulSnap.Rulers)
	}
	if rulSnap.Rulers[0].DistinctContexts != 2 {
		t.Fatalf("ruler distinct_contexts = %d, want 2 after version migration", rulSnap.Rulers[0].DistinctContexts)
	}
	if got := strings.Join(rulSnap.Rulers[0].SupportingFrames, ","); got != "frm-n1-a-v2,frm-n1-b-v1" {
		t.Fatalf("ruler supporting_frames = %q, want frm-n1-a-v2,frm-n1-b-v1", got)
	}

	// Repeat append of identical FrameID MUST be idempotent and perform ZERO writes to rulers.json.
	rulPath := RulersPath(dir)
	rulBeforeBytes, err := os.ReadFile(rulPath)
	if err != nil {
		t.Fatal(err)
	}
	pastTime := time.Now().Add(-5 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(rulPath, pastTime, pastTime); err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, fAv2, fAv2.PositionID, "fp-a2", now.Add(2*time.Minute)); err != nil {
		t.Fatalf("repeat AppendFrameAndSaveLocked: %v", err)
	}
	frames2, _, _ := LoadFramesReadOnly(dir)
	if len(frames2) != len(frames) {
		t.Fatalf("repeat append changed frame count: %d -> %d", len(frames), len(frames2))
	}
	rulInfoAfter, err := os.Stat(rulPath)
	if err != nil {
		t.Fatal(err)
	}
	if !rulInfoAfter.ModTime().Equal(pastTime) {
		t.Fatalf("repeat append unexpectedly rewrote rulers.json: mtime %v -> %v", pastTime, rulInfoAfter.ModTime())
	}
	rulAfterBytes, err := os.ReadFile(rulPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(rulBeforeBytes) != string(rulAfterBytes) {
		t.Fatal("repeat append mutated rulers.json contents")
	}
	rulSnap2, _ := LoadRulers(dir)
	if rulSnap2.Rulers[0].Status != RulerStatusActive || rulSnap2.Rulers[0].DistinctContexts != 2 {
		t.Fatalf("repeat append altered ruler: %+v", rulSnap2.Rulers[0])
	}
}

func TestN3_ReconcileRebuildsMissingOrStaleFramesIndex(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	f1 := makeSyntheticFrame("frm-n3-0001", "pos2-n3-1", DomainWork, "2026-11", "proj-alpha", OutcomeHeld, SoftFeatures{})
	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f1, f1.PositionID, "fp-1", now); err != nil {
		rel()
		t.Fatal(err)
	}
	rel()

	positions := map[string]*stancev2.Position{
		f1.PositionID: {
			PositionID:    f1.PositionID,
			Domain:        DomainWork,
			Proposition:   "Keep stateful core in-house.",
			EpistemicAuth: stancev2.AuthVerifiedSelf,
			Commitment:    stancev2.CommitHardDecision,
			Status:        stancev2.PosHeld,
		},
	}

	// Case 1: Delete frames-index.json (simulated crash window) -> reconcile must rebuild it.
	if err := os.Remove(FramesIndexPath(dir)); err != nil {
		t.Fatal(err)
	}
	retF, retR, err := ReconcileLifecycleUnlocked(dir, positions, now)
	if err != nil || retF != 0 || retR != 0 {
		t.Fatalf("reconcile missing index = (%d, %d, %v)", retF, retR, err)
	}
	if _, err := os.Stat(FramesIndexPath(dir)); err != nil {
		t.Fatalf("expected frames-index.json to be rebuilt: %v", err)
	}

	// Case 2: Stale frames-index.json marking an active frame as retired -> reconcile must heal it.
	staleIdx := BuildFramesIndex([]Frame{f1}, now.Format(time.RFC3339), nil)
	staleIdx.Entries[0].Status = FrameStatusRetired
	staleIdx.Summary.Active = 0
	staleIdx.Summary.Retired = 1
	if err := writeJSONAtomic(StoreDir(dir), FramesIndexFile, staleIdx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReconcileLifecycleUnlocked(dir, positions, now); err != nil {
		t.Fatalf("reconcile stale index: %v", err)
	}
	healed, err := LoadFramesIndex(dir)
	if err != nil || healed.Summary.Active != 1 || healed.Entries[0].Status != FrameStatusActive {
		t.Fatalf("frames-index.json not healed: %+v err=%v", healed, err)
	}

	// Subsequent steady-state reconcile MUST perform zero disk writes.
	before := snapshotTreeMtimes(t, dir)
	if _, _, err := ReconcileLifecycleUnlocked(dir, positions, now.Add(time.Minute)); err != nil {
		t.Fatalf("steady reconcile: %v", err)
	}
	after := snapshotTreeMtimes(t, dir)
	for p, mt := range before {
		if !after[p].Equal(mt) {
			t.Fatalf("steady reconcile unexpectedly wrote %s", p)
		}
	}
}

func TestN4_AppendFrameReturnsErrorOnCorruptRulersFile(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	fV1 := makeSyntheticFrame("frm-n4-v1", "pos2-n4-1", DomainWork, "2026-11", "proj-alpha", OutcomeHeld, SoftFeatures{})
	fV2 := makeSyntheticFrame("frm-n4-v2", "pos2-n4-1", DomainWork, "2026-11", "proj-alpha", OutcomeHeld, SoftFeatures{})
	fV2.Move = "keep core in-house with explicit rollback plan"

	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	if err := AppendFrameAndSaveLocked(dir, fV1, fV1.PositionID, "fp-1", now); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(RulersPath(dir), []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, fV2, fV2.PositionID, "fp-2", now.Add(time.Minute)); err == nil {
		t.Fatal("expected AppendFrameAndSaveLocked to return error on corrupt rulers.json, got nil")
	}
}

func TestN6_DirectoryPermissionsTightenedTo0700AndTerminalStatusReconcile(t *testing.T) {
	dir := t.TempDir()
	sub := StoreDir(dir)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	rel()
	fi, err := os.Stat(sub)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Fatalf("analogy store dir perm = %04o, want 0700", perm)
	}

	// Verify both PosRetired and PosArchivedContested retire their active Frames.
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	for _, st := range []string{stancev2.PosRetired, stancev2.PosArchivedContested} {
		t.Run("status_"+st, func(t *testing.T) {
			d := t.TempDir()
			fr := makeSyntheticFrame("frm-term-"+st, "pos2-term-"+st, DomainWork, "2026-11", "proj-alpha", OutcomeHeld, SoftFeatures{})
			rLock, err := AcquireFileLock(d)
			if err != nil {
				t.Fatal(err)
			}
			if err := AppendFrameAndSaveLocked(d, fr, fr.PositionID, "fp", now); err != nil {
				rLock()
				t.Fatal(err)
			}
			rLock()

			positions := map[string]*stancev2.Position{
				fr.PositionID: {
					PositionID:    fr.PositionID,
					Domain:        DomainWork,
					Proposition:   "Keep stateful core in-house.",
					EpistemicAuth: stancev2.AuthVerifiedSelf,
					Commitment:    stancev2.CommitHardDecision,
					Status:        st,
				},
			}
			retF, _, err := ReconcileLifecycleUnlocked(d, positions, now)
			if err != nil || retF != 1 {
				t.Fatalf("reconcile %s = (%d, %v), want (1, nil)", st, retF, err)
			}
			findings, _, _, err := AuditReadOnly(d, positions)
			if err != nil || len(findings) != 0 {
				t.Fatalf("post-reconcile audit for %s: findings=%+v err=%v", st, findings, err)
			}
		})
	}
}

func TestNegativeTransfer_NormalizedExactMatchWithoutOverBlocking(t *testing.T) {
	records := []NegativeTransferRecord{
		{FrameID: "frm-nt-1", TargetTension: "cost vs speed"},
		{FrameID: "frm-nt-1", TargetTension: "Should we outsource core billing?"},
	}
	// Exact fork match with case/whitespace variants MUST block.
	if blocked, _ := IsNegativeTransferBlocked(records, "frm-nt-1", "  SHOULD   WE OUTSOURCE CORE BILLING? ", nil); !blocked {
		t.Fatal("normalized case/whitespace fork variant must still be blocked")
	}
	// Exact normalized poles match (including reversed pole order) MUST block.
	if blocked, _ := IsNegativeTransferBlocked(records, "frm-nt-1", "Unrelated wording", []string{"SPEED", "  Cost "}); !blocked {
		t.Fatal("normalized poles exact match must be blocked")
	}
	// Unrelated fork that merely shares tokens ("cost" and "speed") MUST NOT be over-blocked.
	if blocked, _ := IsNegativeTransferBlocked(records, "frm-nt-1", "Should we tune staging cloud cost and CI build speed?", []string{"staging cost", "build throughput"}); blocked {
		t.Fatal("unrelated fork sharing tokens must not be over-blocked by substring/token subset")
	}
	// Substring of fork MUST NOT over-block a different question.
	if blocked, _ := IsNegativeTransferBlocked(records, "frm-nt-1", "Should we outsource core billing and also redesign support?", nil); blocked {
		t.Fatal("superstring fork must not be over-blocked under normalized exact equality")
	}
}

func TestNegativeTransfer_LongEnglishAndMultibyteForksBlockedSymmetrically(t *testing.T) {
	now := time.Date(2026, 12, 19, 17, 50, 0, 0, time.UTC)

	longEnglishFork := "Should we migrate the core multi-region settlement ledger to a hosted third-party database vendor before Q3 compliance sign-off despite the irreversible egress fee lock-in clause and multi-year audit retention requirement?"
	if len(longEnglishFork) <= MaxNegativeTransferTensionBytes {
		t.Fatalf("expected longEnglishFork > %d bytes, got %d", MaxNegativeTransferTensionBytes, len(longEnglishFork))
	}
	// Synthetic neutral 60-rune multibyte UTF-8 fork (180 UTF-8 bytes > 160 B).
	longMultibyteFork := strings.Repeat(string([]rune{0x7532, 0x4e59, 0x4e19}), 20)
	if len([]rune(longMultibyteFork)) != 60 || len(longMultibyteFork) != 180 {
		t.Fatalf("expected 60-rune/180-byte multibyte fork, got %d runes / %d bytes", len([]rune(longMultibyteFork)), len(longMultibyteFork))
	}

	cases := []struct {
		name string
		fork string
		idem string
	}{
		{
			name: "long_english_fork_over_160B",
			fork: longEnglishFork,
			idem: "idem-long-neg-english-0001",
		},
		{
			name: "long_multibyte_utf8_fork_over_160B",
			fork: longMultibyteFork,
			idem: "idem-long-neg-multibyte-0002",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fr := makeSyntheticFrame("frm-long-nt-1", "pos2-long-nt-1", DomainWork, "2026-11", "proj-alpha", OutcomeHeld, SoftFeatures{})
			rel, err := AcquireFileLock(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := AppendFrameAndSaveLocked(dir, fr, fr.PositionID, "fp-long", now); err != nil {
				rel()
				t.Fatal(err)
			}
			rel()

			fbResp, err := ApplyLedgerFeedback(context.Background(), dir, "shadow", LedgerFeedbackRequest{
				Contribution: "memory",
				BatchID:      "batch-long-nt-1",
				SessionID:    "sess-long-nt-1",
				Trigger:      FeedbackTriggerTopicClose,
				EmittedAt:    now.Format(time.RFC3339),
				Auth: FeedbackAuth{
					ActorRole:   FeedbackActorOwner,
					OriginType:  FeedbackOriginDirectUserTurn,
					HubVerified: true,
				},
				Events: []LedgerFeedbackEvent{
					{
						IdempotencyKey: tc.idem,
						EventType:      FeedbackEventNegativeTransfer,
						Domain:         DomainWork,
						RecordedAt:     now.Format(time.RFC3339),
						OwnerQuote:     "Do not reuse this precedent for this fork.",
						NegativeTransfer: &NegativeTransferPayload{
							FrameID:       fr.FrameID,
							TargetTension: tc.fork,
							Reason:        "Contract terms and rollback constraints differ materially",
						},
					},
				},
			}, FeedbackOptions{Now: func() time.Time { return now }})
			if err != nil {
				t.Fatalf("ApplyLedgerFeedback err: %v", err)
			}
			if fbResp.Accepted != 1 {
				t.Fatalf("feedback accepted = %d, want 1 (%+v)", fbResp.Accepted, fbResp)
			}

			mdl := &fakeBriefModel{}
			res, err := RunTensionBrief(context.Background(), dir, mdl, testNonGPTRoute(), TensionBriefRequest{
				Contribution: "memory",
				Domain:       DomainWork,
				CurrentFork:  tc.fork,
			}, EngineOptions{Mode: "shadow", Now: func() time.Time { return now.Add(time.Second) }})
			if err != nil {
				t.Fatalf("RunTensionBrief err: %v", err)
			}
			if res.Response.Status != BriefStatusNoAnalogy || res.Response.NoAnalogyReason != NoAnalogyNegativeTransferBlocked {
				t.Fatalf("long fork brief = (%q, %q), want (no_analogy, negative_transfer_filtered)",
					res.Response.Status, res.Response.NoAnalogyReason)
			}
			if mdl.calls.Load() != 0 {
				t.Fatalf("blocked long fork unexpectedly invoked model %d times", mdl.calls.Load())
			}
		})
	}

	// Verify long pole combinations (>160 B combined) match symmetrically in either pole order.
	poleA := "short-term external delivery velocity across multiple regional cloud migration teams"
	poleB := "long-term irreversible regulatory audit lock-in with multi-year data retention duties"
	if len(poleA+" vs "+poleB) <= MaxNegativeTransferTensionBytes {
		t.Fatalf("expected combined poles > %d bytes", MaxNegativeTransferTensionBytes)
	}
	storedPoleRec := []NegativeTransferRecord{{
		FrameID:       "frm-long-pole-1",
		TargetTension: TruncateUTF8Bytes(collapseSpaces(poleA+" vs "+poleB), MaxNegativeTransferTensionBytes),
	}}
	if blocked, _ := IsNegativeTransferBlocked(storedPoleRec, "frm-long-pole-1", "Unrelated short fork", []string{poleA, poleB}); !blocked {
		t.Fatal("long pole combination (>160 B) must match symmetrically after shared 160 B truncation")
	}
}

func TestDailyDerivation_ForbiddenModelResponseCountsCallsAndFailsReportAudit(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 18, 10, 0, 0, time.UTC)

	relSV2, err := stancev2.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, posSnap, _, err := stancev2.AppendAndFoldIncrementalLocked(context.Background(), dir, []stancev2.StanceEvent{
		{
			Kind:           stancev2.EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     "2026-12-18T10:00:00Z",
			Source:         "S1",
			Ref:            "chats/offline-gpt-seed",
			Domain:         DomainWork,
			Topic:          "ledger hosting",
			SpeechAct:      stancev2.ActDecide,
			EpistemicAuth:  stancev2.AuthVerifiedSelf,
			Commitment:     stancev2.CommitHardDecision,
			ReactionQuote:  "Keep regulated settlement ledger inside owned infrastructure.",
			Proposition:    "Keep regulated settlement ledger inside owned infrastructure.",
			LinkerRelation: stancev2.RelNew,
		},
	}, now)
	relSV2()
	if err != nil {
		t.Fatal(err)
	}

	rogueModel := &fakeBriefModel{
		onCall: func(_ context.Context, _ model.Request) (model.Response, error) {
			return model.Response{Text: `{}`, Model: "gpt-5", InTokens: 90, OutTokens: 20}, nil
		},
	}

	rep, err := RunDailyDerivationUnlocked(context.Background(), dir, rogueModel, testNonGPTRoute(), posSnap.Positions, DerivationOptions{
		Day:  "2026-12-19",
		Mode: "shadow",
		Now:  func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("RunDailyDerivationUnlocked err: %v", err)
	}
	if rep.ForbiddenGPTCalls != 1 || rep.ForbiddenGPTBlocked != 0 {
		t.Fatalf("offline derivation report = calls:%d blocked:%d, want 1/0", rep.ForbiddenGPTCalls, rep.ForbiddenGPTBlocked)
	}

	health, err := BuildHealthReport(dir, 7, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("BuildHealthReport err: %v", err)
	}
	if health.ForbiddenGPTCalls != 1 || health.ForbiddenGPTBlocked != 0 || health.AuditOK {
		t.Fatalf("health report = calls:%d blocked:%d audit_ok:%v findings:%+v, want calls=1 blocked=0 audit_ok=false",
			health.ForbiddenGPTCalls, health.ForbiddenGPTBlocked, health.AuditOK, health.AuditFindings)
	}
}

func TestLedgerFeedback_Step2FailureRetryDoesNotLoseEvent(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)

	// Seed a held stance-v2 position + 2 frames + 1 active ruler.
	relSV2, err := stancev2.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, posSnap, _, err := stancev2.AppendAndFoldIncrementalLocked(context.Background(), dir, []stancev2.StanceEvent{
		{
			Kind:           stancev2.EventKindExtract,
			Day:            "2026-12-10",
			RecordedAt:     "2026-12-10T09:00:00Z",
			Source:         "S1",
			Ref:            "chats/retry-seed",
			Domain:         DomainWork,
			Topic:          "queue migration",
			SpeechAct:      stancev2.ActDecide,
			EpistemicAuth:  stancev2.AuthVerifiedSelf,
			Commitment:     stancev2.CommitHardDecision,
			ReactionQuote:  "Keep event queue self-hosted for audit retention.",
			Proposition:    "Keep event queue self-hosted for audit retention.",
			LinkerRelation: stancev2.RelNew,
		},
	}, now)
	relSV2()
	if err != nil {
		t.Fatal(err)
	}
	var posID string
	for id := range posSnap.Positions {
		posID = id
	}

	f1 := makeSyntheticFrame("frm-retry-0001", posID, DomainWork, "2026-10", "proj-alpha", OutcomeHeld, SoftFeatures{})
	f2 := makeSyntheticFrame("frm-retry-0002", "pos2-retry-other", DomainWork, "2026-11", "proj-beta", OutcomeHeld, SoftFeatures{})
	relAn, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f1, f1.PositionID, "fp1", now); err != nil {
		relAn()
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f2, f2.PositionID, "fp2", now); err != nil {
		relAn()
		t.Fatal(err)
	}
	if err := SaveRulersLocked(dir, &RulersSnapshot{
		Version:   StateVersion,
		UpdatedAt: now.Format(time.RFC3339),
		Rulers: []*Ruler{{
			RulerID:          "rlr-retry-0001",
			Domain:           DomainWork,
			Principle:        "Keep regulated queues inside owned boundaries",
			FailureBoundary:  "Fails when certified escrow guarantees rollback",
			SupportingFrames: []string{f1.FrameID, f2.FrameID},
			DistinctContexts: 2,
			Status:           RulerStatusActive,
			CreatedAt:        "2026-11-15T10:00:00Z",
			UpdatedAt:        "2026-11-15T10:00:00Z",
		}},
	}); err != nil {
		relAn()
		t.Fatal(err)
	}
	relAn()

	batch := LedgerFeedbackRequest{
		Contribution: "memory",
		BatchID:      "batch-retry-0001",
		SessionID:    "sess-retry-1",
		Trigger:      FeedbackTriggerExplicitConfirm,
		EmittedAt:    now.Format(time.RFC3339),
		Auth: FeedbackAuth{
			ActorRole:   FeedbackActorOwner,
			OriginType:  FeedbackOriginDirectUserTurn,
			HubVerified: true,
		},
		Events: []LedgerFeedbackEvent{
			{
				IdempotencyKey: "idem-retry-supersede-0001",
				EventType:      FeedbackEventExplicitSupersede,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				SourceRef:      "conv/sess-retry-1#turn=5",
				OwnerQuote:     "After side-by-side comparison, move non-regulated staging queue to managed broker.",
				ExplicitSupersede: &ExplicitSupersedePayload{
					TargetID:        posID,
					Basis:           stancev2.SupersedeBasisSideBySideConfirmed,
					SideBySideShown: true,
					NewProposition:  "Use managed broker for non-regulated staging queue only.",
				},
			},
			{
				IdempotencyKey: "idem-retry-negtrans-0002",
				EventType:      FeedbackEventNegativeTransfer,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				SourceRef:      "conv/sess-retry-1#turn=6",
				OwnerQuote:     "This analogy does not apply to ephemeral staging queues.",
				NegativeTransfer: &NegativeTransferPayload{
					FrameID:        f1.FrameID,
					TargetTension:  "Should we use a managed broker for staging?",
					Reason:         "Staging is stateless and exempt from retention rules",
					BreakCondition: "Fails for stateless staging queues with zero retention requirement",
				},
			},
		},
	}

	// Inject a Step 2 failure BEFORE stance-v2 commit.
	injectedErr := errors.New("simulated step2 stance-v2 commit failure")
	testBeforeStanceV2Commit = func(_ context.Context, _ []stancev2.StanceEvent) error {
		return injectedErr
	}
	defer func() { testBeforeStanceV2Commit = nil }()

	_, err = ApplyLedgerFeedback(context.Background(), dir, "shadow", batch, FeedbackOptions{Now: func() time.Time { return now }})
	if !errors.Is(err, injectedErr) {
		t.Fatalf("first attempt err = %v, want injected step2 error", err)
	}
	// Idempotency commit index MUST NOT have recorded keys yet.
	fbBeforeRetry, _, err := LoadLedgerFeedbackReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(fbBeforeRetry) != 0 {
		t.Fatalf("ledger-feedback.jsonl committed %d records despite Step 2 failure, want 0", len(fbBeforeRetry))
	}

	// Clear fault injection and retry the exact same batch.
	testBeforeStanceV2Commit = nil
	retryResp, err := ApplyLedgerFeedback(context.Background(), dir, "shadow", batch, FeedbackOptions{Now: func() time.Time { return now.Add(time.Second) }})
	if err != nil {
		t.Fatalf("retry ApplyLedgerFeedback failed: %v", err)
	}
	if retryResp.Accepted != 2 || retryResp.Deduped != 0 || retryResp.AppliedToLive {
		t.Fatalf("retry receipt = %+v, want accepted=2 deduped=0 applied_to_live=false", retryResp)
	}

	// Verify stance-v2 supersede landed, negative-transfers has no duplicates, and ruler CE applied once.
	posAfter, err := stancev2.LoadPositions(dir)
	if err != nil {
		t.Fatal(err)
	}
	if posAfter.Positions[posID] == nil || posAfter.Positions[posID].Status != stancev2.PosSuperseded {
		t.Fatalf("target position after retry = %+v, want superseded", posAfter.Positions[posID])
	}
	negAfter, _, err := LoadNegativeTransfersReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(negAfter) != 1 {
		t.Fatalf("negative-transfers count after retry = %d, want 1 (no duplicate)", len(negAfter))
	}
	rulAfter, err := LoadRulers(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rulAfter.Rulers) != 1 || len(rulAfter.Rulers[0].CounterexampleIDs) != 1 || rulAfter.Rulers[0].ConsecutiveFails != 1 {
		t.Fatalf("ruler counterexamples after retry = %+v, want 1 CE and 1 fail", rulAfter.Rulers)
	}
	fbAfterRetry, _, err := LoadLedgerFeedbackReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(fbAfterRetry) != 2 {
		t.Fatalf("ledger-feedback.jsonl count after retry = %d, want 2", len(fbAfterRetry))
	}

	// Third delivery of identical batch MUST now be deduped with zero side effects.
	thirdResp, err := ApplyLedgerFeedback(context.Background(), dir, "shadow", batch, FeedbackOptions{Now: func() time.Time { return now.Add(2 * time.Second) }})
	if err != nil {
		t.Fatalf("third delivery err: %v", err)
	}
	if thirdResp.Accepted != 0 || thirdResp.Deduped != 2 {
		t.Fatalf("third delivery receipt = %+v, want accepted=0 deduped=2", thirdResp)
	}
}

func TestForbiddenGPTBlockedVsActualForbiddenCall(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)

	relSV2, err := stancev2.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, posSnap, _, err := stancev2.AppendAndFoldIncrementalLocked(context.Background(), dir, []stancev2.StanceEvent{
		{
			Kind:           stancev2.EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     "2026-12-18T10:00:00Z",
			Source:         "S1",
			Ref:            "chats/gpt-test-seed",
			Domain:         DomainWork,
			Topic:          "billing ledger",
			SpeechAct:      stancev2.ActDecide,
			EpistemicAuth:  stancev2.AuthVerifiedSelf,
			Commitment:     stancev2.CommitHardDecision,
			ReactionQuote:  "Keep core billing ledger internal for audit control.",
			Proposition:    "Keep core billing ledger internal for audit control.",
			LinkerRelation: stancev2.RelNew,
		},
	}, now)
	relSV2()
	if err != nil {
		t.Fatal(err)
	}
	var posID string
	for id := range posSnap.Positions {
		posID = id
	}

	f1 := makeSyntheticFrame("frm-gpt-0001", posID, DomainWork, "2026-11", "proj-alpha", OutcomeHeld, SoftFeatures{})
	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, f1, f1.PositionID, "fp1", now); err != nil {
		rel()
		t.Fatal(err)
	}
	rel()

	req := TensionBriefRequest{
		Contribution: "memory",
		Domain:       DomainWork,
		CurrentFork:  "Should we move our core billing ledger to a third-party vendor?",
	}

	// 1. Nil route and GPT-only route are pre-call blocks -> ForbiddenGPTBlocked (NOT ForbiddenGPTCalls).
	resNil, err := RunTensionBrief(context.Background(), dir, &fakeBriefModel{}, nil, req, EngineOptions{
		Mode:         "shadow",
		Now:          func() time.Time { return now },
		PersistTrace: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resNil.Trace.ForbiddenGPTBlocked != 1 || resNil.Trace.ForbiddenGPTCalls != 0 {
		t.Fatalf("nil route trace = blocked:%d calls:%d, want 1/0", resNil.Trace.ForbiddenGPTBlocked, resNil.Trace.ForbiddenGPTCalls)
	}

	resGPTOnly, err := RunTensionBrief(context.Background(), dir, &fakeBriefModel{}, &model.Route{Primary: []string{"gpt-5"}}, req, EngineOptions{
		Mode:         "shadow",
		Now:          func() time.Time { return now.Add(time.Second) },
		PersistTrace: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resGPTOnly.Trace.ForbiddenGPTBlocked != 1 || resGPTOnly.Trace.ForbiddenGPTCalls != 0 {
		t.Fatalf("gpt-only route trace = blocked:%d calls:%d, want 1/0", resGPTOnly.Trace.ForbiddenGPTBlocked, resGPTOnly.Trace.ForbiddenGPTCalls)
	}

	// Report MUST keep ForbiddenGPTCalls==0 and AuditOK==true for pre-call route blocks.
	repClean, err := BuildHealthReport(dir, 7, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if repClean.ForbiddenGPTCalls != 0 || repClean.ForbiddenGPTBlocked != 2 || !repClean.AuditOK {
		t.Fatalf("pre-call blocked report = calls:%d blocked:%d audit_ok:%v findings:%+v",
			repClean.ForbiddenGPTCalls, repClean.ForbiddenGPTBlocked, repClean.AuditOK, repClean.AuditFindings)
	}

	// 2. Actual post-response forbidden model ("gpt-5") MUST increment ForbiddenGPTCalls and fail AuditOK.
	rogueMdl := &fakeBriefModel{modelID: "gpt-5"}
	resRogue, err := RunTensionBrief(context.Background(), dir, rogueMdl, testNonGPTRoute(), req, EngineOptions{
		Mode:         "shadow",
		Now:          func() time.Time { return now.Add(2 * time.Second) },
		PersistTrace: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resRogue.Trace.ForbiddenGPTCalls != 1 || resRogue.Trace.ForbiddenGPTBlocked != 0 {
		t.Fatalf("rogue model response trace = calls:%d blocked:%d, want 1/0", resRogue.Trace.ForbiddenGPTCalls, resRogue.Trace.ForbiddenGPTBlocked)
	}
	repRogue, err := BuildHealthReport(dir, 7, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if repRogue.ForbiddenGPTCalls != 1 || repRogue.AuditOK {
		t.Fatalf("rogue model report = calls:%d audit_ok:%v, want calls=1 audit_ok=false", repRogue.ForbiddenGPTCalls, repRogue.AuditOK)
	}
}

func TestOnlineTrace_NonBlockingWhenLockHeld(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 17, 30, 0, 0, time.UTC)

	// Hold analogy.lock while calling RunTensionBrief with PersistTrace=true.
	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	res, err := RunTensionBrief(context.Background(), dir, &fakeBriefModel{}, testNonGPTRoute(), TensionBriefRequest{
		Contribution: "memory",
		Domain:       DomainHealth,
		CurrentFork:  "Should we switch medication dosage?",
	}, EngineOptions{
		Mode:         "shadow",
		Now:          func() time.Time { return now },
		PersistTrace: true,
	})
	elapsed := time.Since(t0)
	rel()

	if err != nil {
		t.Fatalf("RunTensionBrief under held lock err: %v", err)
	}
	if res.Response.Status != BriefStatusNoAnalogy || res.Response.NoAnalogyReason != NoAnalogyDomainHealthBlocked {
		t.Fatalf("unexpected response: %+v", res.Response)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("online trace write blocked while lock was held: elapsed=%v", elapsed)
	}
	traces, _, err := LoadTracesReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 0 {
		t.Fatalf("expected trace write skipped when lock busy, got %d traces", len(traces))
	}

	// Once lock is released, trace persists normally.
	if _, err := RunTensionBrief(context.Background(), dir, &fakeBriefModel{}, testNonGPTRoute(), TensionBriefRequest{
		Contribution: "memory",
		Domain:       DomainHealth,
		CurrentFork:  "Should we switch medication dosage?",
	}, EngineOptions{
		Mode:         "shadow",
		Now:          func() time.Time { return now.Add(time.Second) },
		PersistTrace: true,
	}); err != nil {
		t.Fatal(err)
	}
	tracesAfter, _, err := LoadTracesReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracesAfter) != 1 {
		t.Fatalf("expected 1 trace persisted once lock free, got %d", len(tracesAfter))
	}
}

func TestConflictPairs_PrivacyKeywordRecheckBothSides(t *testing.T) {
	positions := map[string]*stancev2.Position{
		"pos2-priv-a": {
			PositionID:       "pos2-priv-a",
			Domain:           DomainWork,
			Topic:            "storage migration",
			Proposition:      "Keep primary search index in-house for predictable latency.",
			Projects:         []string{"proj-alpha"},
			Status:           stancev2.PosContested,
			ContestedWithIDs: []string{"pos2-priv-b"},
			UpdatedAt:        "2026-12-10T10:00:00Z",
		},
		"pos2-priv-b": {
			PositionID:       "pos2-priv-b",
			Domain:           DomainWork,
			Topic:            "storage migration",
			Proposition:      "Adopt hosted search index for Q1 peak load.",
			Condition:        "Only when secret-codename-zeta audit passes.",
			Projects:         []string{"proj-alpha"},
			Status:           stancev2.PosContested,
			ContestedWithIDs: []string{"pos2-priv-a"},
			UpdatedAt:        "2026-12-11T10:00:00Z",
		},
	}
	req := TensionBriefRequest{
		Contribution: "memory",
		Domain:       DomainWork,
		Projects:     []string{"proj-alpha"},
		CurrentFork:  "Should we migrate the primary search index?",
	}

	if pairs := BuildConflictPairs(req, positions); len(pairs) != 1 {
		t.Fatalf("without private keywords expected 1 conflict pair, got %d", len(pairs))
	}
	// Newly added keyword matching side B's condition MUST suppress the entire pair.
	if pairs := BuildConflictPairs(req, positions, "secret-codename-zeta"); len(pairs) != 0 {
		t.Fatalf("private keyword on side B leaked conflict pair: %+v", pairs)
	}
	// Newly added keyword matching side A's proposition MUST also suppress the entire pair.
	if pairs := BuildConflictPairs(req, positions, "predictable latency"); len(pairs) != 0 {
		t.Fatalf("private keyword on side A leaked conflict pair: %+v", pairs)
	}
}

func TestLedgerFeedback_OnModeAppliedToLiveFalseAndOffModeExplicitReject(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 17, 45, 0, 0, time.UTC)

	batch := LedgerFeedbackRequest{
		Contribution: "memory",
		BatchID:      "batch-mode-0001",
		SessionID:    "sess-mode-1",
		Trigger:      FeedbackTriggerTopicClose,
		EmittedAt:    now.Format(time.RFC3339),
		Auth: FeedbackAuth{
			ActorRole:   FeedbackActorOwner,
			OriginType:  FeedbackOriginDirectUserTurn,
			HubVerified: true,
		},
		Events: []LedgerFeedbackEvent{
			{
				IdempotencyKey: "idem-mode-off-00000001",
				EventType:      FeedbackEventNegativeTransfer,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				OwnerQuote:     "Do not transfer this analogy to stateless staging.",
				NegativeTransfer: &NegativeTransferPayload{
					FrameID:       "frm-mode-1",
					TargetTension: "staging vs prod",
					Reason:        "Stateless staging has no audit lock-in",
				},
			},
			{
				IdempotencyKey: "idem-mode-off-00000002",
				EventType:      FeedbackEventConfirmedDecision,
				Domain:         DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				OwnerQuote:     "Keep audit logs immutable for 12 months.",
				ConfirmedDecision: &ConfirmedDecisionPayload{
					Topic:       "audit retention",
					Proposition: "Keep audit logs immutable for 12 months.",
					Commitment:  stancev2.CommitHardDecision,
				},
			},
		},
	}

	// mode == "off" MUST explicitly reject every event with stance_v2_mode_off and write ZERO files.
	offResp, err := ApplyLedgerFeedback(context.Background(), dir, "off", batch, FeedbackOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("mode=off ApplyLedgerFeedback err: %v", err)
	}
	if offResp.AppliedToLive || offResp.Accepted != 0 || len(offResp.Rejected) != 2 {
		t.Fatalf("mode=off receipt = %+v, want applied_to_live=false accepted=0 rejected=2", offResp)
	}
	for i, rj := range offResp.Rejected {
		if rj.Code != FeedbackRejectModeOff || rj.IdempotencyKey != batch.Events[i].IdempotencyKey {
			t.Fatalf("mode=off rejection[%d] = %+v, want code=%s key=%s", i, rj, FeedbackRejectModeOff, batch.Events[i].IdempotencyKey)
		}
	}
	if HasStoreDir(dir) {
		t.Fatal("mode=off ApplyLedgerFeedback unexpectedly created analogy directory")
	}

	// mode == "on" MUST STILL return applied_to_live=false until live state cutover exists.
	onResp, err := ApplyLedgerFeedback(context.Background(), dir, "on", batch, FeedbackOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("mode=on ApplyLedgerFeedback err: %v", err)
	}
	if onResp.AppliedToLive || onResp.Accepted != 2 {
		t.Fatalf("mode=on receipt = %+v, want applied_to_live=false accepted=2", onResp)
	}
}

func snapshotTreeMtimes(t *testing.T, root string) map[string]time.Time {
	t.Helper()
	out := make(map[string]time.Time)
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, serr := os.Stat(p); serr == nil {
			out[p] = fi.ModTime()
		}
		return nil
	})
	return out
}
