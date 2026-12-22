package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/analogy"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

func seedCleanStanceV2AndAnalogyFixture(t *testing.T, dir string) {
	t.Helper()
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)

	// Seed 2 clean verified_self held positions in stance-shadow-v2/.
	ev1 := stancev2.StanceEvent{
		EventID:       "ev2-clean000001",
		Seq:           1,
		Kind:          stancev2.EventKindExtract,
		Day:           "2026-10-12",
		RecordedAt:    "2026-10-12T09:00:00Z",
		Source:        "S2",
		Ref:           "chats/srca-dm1",
		Domain:        stancev2.DomainWork,
		Topic:         "ingestion custody",
		Projects:      []string{"proj-alpha"},
		SpeechAct:     stancev2.ActVeto,
		EpistemicAuth: stancev2.AuthVerifiedSelf,
		Commitment:    stancev2.CommitHardDecision,
		Stimulus:      &stancev2.StimulusContext{SpeakerRole: stancev2.StimulusRoleOther, Quote: "Shall we outsource ingestion?"},
		ReactionQuote: "No, keep core ingestion in-house for regulatory auditability.",
		Proposition:   "Keep core ingestion in-house for regulatory auditability.",
	}
	ev2 := stancev2.StanceEvent{
		EventID:       "ev2-clean000002",
		Seq:           2,
		Kind:          stancev2.EventKindExtract,
		Day:           "2026-11-18",
		RecordedAt:    "2026-11-18T09:00:00Z",
		Source:        "S2",
		Ref:           "chats/srcb-dm1",
		Domain:        stancev2.DomainWork,
		Topic:         "ledger custody",
		Projects:      []string{"proj-beta"},
		SpeechAct:     stancev2.ActDecide,
		EpistemicAuth: stancev2.AuthVerifiedSelf,
		Commitment:    stancev2.CommitHardDecision,
		ReactionQuote: "Keep audit ledger custody inside owned services.",
		Proposition:   "Keep audit ledger custody inside owned services.",
	}

	relSV2, err := stancev2.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stancev2.StoreDir(dir), 0o700); err != nil {
		relSV2()
		t.Fatal(err)
	}
	b1, _ := json.Marshal(ev1)
	b2, _ := json.Marshal(ev2)
	if err := os.WriteFile(stancev2.EventsPath(dir), append(append(b1, '\n'), append(b2, '\n')...), 0o600); err != nil {
		relSV2()
		t.Fatal(err)
	}
	posSnap, _, err := stancev2.FoldAndSavePositionsLocked(dir, now)
	if err != nil {
		relSV2()
		t.Fatal(err)
	}
	if err := stancev2.AppendDailyMetricLocked(dir, stancev2.DailyMetric{
		Day:                 "2026-12-18",
		RecordedAt:          now.Format(time.RFC3339),
		Mode:                curate.StanceV2Shadow,
		UnitsScanned:        2,
		UnitsAttempted:      2,
		ExchangeEventsTotal: 2,
		ModelCallsByID:      map[string]int{"gemini-2.5-flash": 2},
	}); err != nil {
		relSV2()
		t.Fatal(err)
	}
	relSV2()

	// Collect the two held position IDs.
	var posIDs []string
	for id, p := range posSnap.Positions {
		if p != nil && p.Status == stancev2.PosHeld {
			posIDs = append(posIDs, id)
		}
	}
	if len(posIDs) != 2 {
		t.Fatalf("expected 2 held positions in clean fixture, got %d", len(posIDs))
	}

	// Seed 2 clean cross-context Frames and 1 active Ruler in analogy/.
	f1 := analogy.Frame{
		FrameID:           "frm-clean000001",
		PositionID:        posIDs[0],
		Domain:            analogy.DomainWork,
		OriginSpace:       "ops",
		OriginProjects:    []string{"proj-alpha"},
		OriginMonth:       "2026-10",
		Actors:            []string{"service-owner", "external-vendor", "compliance-auditor"},
		TensionA:          "faster delivery via managed vendor",
		TensionB:          "retaining direct regulatory auditability",
		BindingConstraint: "regulatory audit trail cannot be delegated to an external vendor",
		Move:              "keep core data path in-house behind rollback gates",
		Because:           "external-vendor custody breaks the regulatory audit trail required by compliance-auditor and blocks service-owner rollbacks.",
		WouldFlipIf:       "compliance-auditor certifies sovereign vendor telemetry with deterministic rollback SLA",
		Outcome:           analogy.OutcomeHeld,
		Soft: analogy.SoftFeatures{
			Reversibility:     analogy.ReversibilityCostly,
			IncentiveMismatch: analogy.SoftYes,
			ProxyMetricRisk:   analogy.SoftUnknown,
			TimeHorizon:       analogy.HorizonLong,
		},
		CompactSummary: "Keep core data path in-house when external custody breaks auditability",
		SourceRefs:     []string{"chats/srca-dm1"},
		Status:         analogy.FrameStatusActive,
		CreatedAt:      "2026-10-12T10:00:00Z",
		UpdatedAt:      "2026-10-12T10:00:00Z",
	}
	f2 := analogy.Frame{
		FrameID:           "frm-clean000002",
		PositionID:        posIDs[1],
		Domain:            analogy.DomainWork,
		OriginSpace:       "ops",
		OriginProjects:    []string{"proj-beta"},
		OriginMonth:       "2026-11",
		Actors:            []string{"service-owner", "external-vendor", "compliance-auditor"},
		TensionA:          "outsourcing audit ledger maintenance",
		TensionB:          "preserving sovereign rollback authority",
		BindingConstraint: "regulatory audit trail requires sovereign custody",
		Move:              "keep audit ledger inside owned service boundary",
		Because:           "compliance-auditor requires verifiable custody that external-vendor breaks while leaving service-owner accountable.",
		WouldFlipIf:       "compliance-auditor certifies deterministic vendor rollback SLA",
		Outcome:           analogy.OutcomeHeld,
		Soft: analogy.SoftFeatures{
			Reversibility:     analogy.ReversibilityIrreversible,
			IncentiveMismatch: analogy.SoftYes,
			ProxyMetricRisk:   analogy.SoftNo,
			TimeHorizon:       analogy.HorizonLong,
		},
		CompactSummary: "Retain owned audit ledger boundary under regulatory custody rules",
		SourceRefs:     []string{"chats/srcb-dm1"},
		Status:         analogy.FrameStatusActive,
		CreatedAt:      "2026-11-18T10:00:00Z",
		UpdatedAt:      "2026-11-18T10:00:00Z",
	}

	relAn, err := analogy.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := analogy.AppendFrameAndSaveLocked(dir, f1, f1.PositionID, analogy.PositionFingerprint(posSnap.Positions[posIDs[0]]), now); err != nil {
		relAn()
		t.Fatal(err)
	}
	if err := analogy.AppendFrameAndSaveLocked(dir, f2, f2.PositionID, analogy.PositionFingerprint(posSnap.Positions[posIDs[1]]), now); err != nil {
		relAn()
		t.Fatal(err)
	}
	r1 := &analogy.Ruler{
		RulerID:          "rlr-clean000001",
		Domain:           analogy.DomainWork,
		Principle:        "Keep regulated data custody inside owned rollback boundaries.",
		FailureBoundary:  "Fails when certified sovereign provider delivers verifiable rollback SLA.",
		SupportingFrames: []string{f1.FrameID, f2.FrameID},
		DistinctContexts: 2,
		Status:           analogy.RulerStatusActive,
		CreatedAt:        now.Format(time.RFC3339),
		UpdatedAt:        now.Format(time.RFC3339),
	}
	if err := analogy.SaveRulersLocked(dir, &analogy.RulersSnapshot{
		Version:   analogy.StateVersion,
		UpdatedAt: now.Format(time.RFC3339),
		Rulers:    []*analogy.Ruler{r1},
	}); err != nil {
		relAn()
		t.Fatal(err)
	}
	relAn()
}

type stanceV2FileSnap struct {
	size  int64
	mtime int64
}

func snapshotStanceV2Tree(t *testing.T, root string) map[string]stanceV2FileSnap {
	t.Helper()
	out := make(map[string]stanceV2FileSnap)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		fi, serr := d.Info()
		if serr != nil {
			return serr
		}
		rel, _ := filepath.Rel(root, path)
		out[rel] = stanceV2FileSnap{size: fi.Size(), mtime: fi.ModTime().UnixNano()}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotStanceV2Tree(%s): %v", root, err)
	}
	return out
}

func TestStanceV2AuditCLI_StrictMode(t *testing.T) {
	t.Setenv(curate.StanceV2Env, "")
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")

	t.Run("empty_dir_is_clean_and_zero_disk_writes", func(t *testing.T) {
		dir := t.TempDir()
		var statusBuf, auditBuf bytes.Buffer
		if err := runStanceV2StatusCommand([]string{"--data-dir", dir, "--json"}, &statusBuf); err != nil {
			t.Fatalf("stancev2-status on empty dir failed: %v", err)
		}
		if err := runStanceV2AuditCommand([]string{"--data-dir", dir, "-strict=true", "--json"}, &auditBuf); err != nil {
			t.Fatalf("stancev2-audit on empty dir failed: %v", err)
		}
		var rep StanceV2AuditReport
		if err := json.Unmarshal(auditBuf.Bytes(), &rep); err != nil {
			t.Fatalf("decode audit JSON: %v", err)
		}
		if !rep.OK || len(rep.Findings) != 0 {
			t.Fatalf("expected clean empty audit, got %+v", rep)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("read-only CLI must perform ZERO disk writes on empty dir, found %v", entries)
		}
	})

	t.Run("clean_data_returns_ok_true_and_zero_disk_writes", func(t *testing.T) {
		dir := t.TempDir()
		seedCleanStanceV2AndAnalogyFixture(t, dir)

		before := snapshotStanceV2Tree(t, dir)
		time.Sleep(15 * time.Millisecond)

		var statusBuf bytes.Buffer
		if err := runStanceV2StatusCommand([]string{"--data-dir", dir, "--json=true"}, &statusBuf); err != nil {
			t.Fatalf("stancev2-status failed: %v", err)
		}
		var stRep StanceV2StatusReport
		if err := json.Unmarshal(statusBuf.Bytes(), &stRep); err != nil {
			t.Fatalf("decode status JSON: %v", err)
		}
		if stRep.StanceV2Mode != curate.StanceV2Shadow {
			t.Errorf("stance_v2_mode = %q, want shadow", stRep.StanceV2Mode)
		}
		if stRep.StanceV2.EventsTotal != 2 || stRep.StanceV2.Positions.Held != 2 {
			t.Errorf("unexpected stance_v2 status: %+v", stRep.StanceV2)
		}
		if stRep.Analogy.Frames.Active != 2 || stRep.Analogy.Rulers.Active != 1 {
			t.Errorf("unexpected analogy status: %+v", stRep.Analogy)
		}
		if len(stRep.RecentDailyMetrics) != 1 {
			t.Errorf("expected 1 daily metric, got %d", len(stRep.RecentDailyMetrics))
		}

		// Plain-text mode also works read-only.
		var textBuf bytes.Buffer
		if err := runStanceV2StatusCommand([]string{"--data-dir", dir, "--json=false"}, &textBuf); err != nil {
			t.Fatalf("stancev2-status text mode failed: %v", err)
		}
		if !strings.Contains(textBuf.String(), "rulers=1") {
			t.Errorf("unexpected text status output: %q", textBuf.String())
		}

		var auditBuf bytes.Buffer
		if err := runStanceV2AuditCommand([]string{"--data-dir", dir, "-strict=true", "--json"}, &auditBuf); err != nil {
			t.Fatalf("stancev2-audit -strict=true failed on clean data: %v\noutput=%s", err, auditBuf.String())
		}
		var audRep StanceV2AuditReport
		if err := json.Unmarshal(auditBuf.Bytes(), &audRep); err != nil {
			t.Fatalf("decode audit JSON: %v", err)
		}
		if !audRep.OK || len(audRep.Findings) != 0 {
			t.Fatalf("expected ok=true with 0 findings on clean data, got %+v", audRep)
		}
		if audRep.Checked.EventsChecked != 2 || audRep.Checked.PositionsChecked != 2 || audRep.Checked.FramesChecked != 2 || audRep.Checked.RulersChecked != 1 {
			t.Fatalf("unexpected checked counts: %+v", audRep.Checked)
		}

		after := snapshotStanceV2Tree(t, dir)
		if len(before) != len(after) {
			t.Fatalf("read-only CLI created or removed files: before=%d after=%d", len(before), len(after))
		}
		for rel, snap := range before {
			if after[rel] != snap {
				t.Errorf("read-only CLI mutated file %s: before=%+v after=%+v", rel, snap, after[rel])
			}
		}
	})

	t.Run("strict_mode_detects_all_redline_violations", func(t *testing.T) {
		dir := t.TempDir()
		seedCleanStanceV2AndAnalogyFixture(t, dir)

		// 1) Inject stance-shadow-v2 violations:
		//    - verified_self event with empty reaction_quote (other_speaker_attributed)
		//    - silent superseded position (no explicit supersede event)
		//    - exploring commitment promoted to held
		//    - forbidden GPT model call in metrics-daily.jsonl
		badEv := stancev2.StanceEvent{
			EventID:       "ev2-bad-owner",
			Seq:           99,
			Kind:          stancev2.EventKindExtract,
			Day:           "2026-12-19",
			RecordedAt:    "2026-12-19T09:00:00Z",
			Source:        "S2",
			Ref:           "chats/srcbad-1",
			Domain:        stancev2.DomainWork,
			SpeechAct:     stancev2.ActAssert,
			EpistemicAuth: stancev2.AuthVerifiedSelf,
			Commitment:    stancev2.CommitHardDecision,
			ReactionQuote: "", // violation: empty reaction_quote
			Proposition:   "Bad attribution.",
		}
		badEvBytes, _ := json.Marshal(badEv)
		fEv, err := os.OpenFile(stancev2.EventsPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fEv.Write(append(badEvBytes, '\n'))
		_ = fEv.Close()

		posSnap, err := stancev2.LoadPositions(dir)
		if err != nil {
			t.Fatal(err)
		}
		posSnap.Positions["pos2-silent-sup"] = &stancev2.Position{
			PositionID:    "pos2-silent-sup",
			Domain:        stancev2.DomainWork,
			Topic:         "deploy",
			Proposition:   "Old policy",
			EpistemicAuth: stancev2.AuthVerifiedSelf,
			Commitment:    stancev2.CommitHardDecision,
			Status:        stancev2.PosSuperseded,
			SupersededBy:  "pos2-unknown",
		}
		posSnap.Positions["pos2-exp-held"] = &stancev2.Position{
			PositionID:    "pos2-exp-held",
			Domain:        stancev2.DomainWork,
			Topic:         "cache",
			Proposition:   "Maybe try cache",
			EpistemicAuth: stancev2.AuthVerifiedSelf,
			Commitment:    stancev2.CommitExploring,
			Status:        stancev2.PosHeld,
		}
		posRaw, _ := json.MarshalIndent(posSnap, "", "  ")
		if err := os.WriteFile(stancev2.PositionsPath(dir), posRaw, 0o600); err != nil {
			t.Fatal(err)
		}

		badMetric, _ := json.Marshal(stancev2.DailyMetric{
			Day:            "2026-12-19",
			RecordedAt:     "2026-12-19T10:00:00Z",
			Mode:           curate.StanceV2Shadow,
			ModelCallsByID: map[string]int{"gpt-5": 1},
		})
		fMet, err := os.OpenFile(stancev2.MetricsDailyPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fMet.Write(append(badMetric, '\n'))
		_ = fMet.Close()

		// 2) Inject analogy violations:
		//    - health domain frame
		//    - boilerplate frame + entity-leaking frame (verifying content-free detail)
		//    - active frame pointing to a superseded position (non_held_frame_source)
		//    - active frame pointing to a missing/pruned position (dangling_frame_source)
		//    - active ruler missing failure boundary and with insufficient contexts
		badHealthFrame := analogy.Frame{
			FrameID:           "frm-bad-health",
			PositionID:        "pos2-exp-held",
			Domain:            analogy.DomainHealth,
			OriginMonth:       "2026-12",
			Actors:            []string{"patient"},
			TensionA:          "rest",
			TensionB:          "activity",
			BindingConstraint: "sleep recovery",
			Move:              "sleep earlier",
			Because:           "patient needs sleep recovery",
			WouldFlipIf:       "schedule shifts",
			CompactSummary:    "health leak",
			Status:            analogy.FrameStatusActive,
		}
		badBoilerFrame := analogy.Frame{
			FrameID:           "frm-bad-boiler",
			PositionID:        "pos2-silent-sup",
			Domain:            analogy.DomainWork,
			OriginProjects:    []string{"proj-zeta"},
			OriginMonth:       "2026-12",
			Actors:            []string{"service-owner", "external-vendor", "compliance-auditor"},
			TensionA:          "speed",
			TensionB:          "safety",
			BindingConstraint: "regulatory audit trail requires sovereign custody",
			Move:              "ship proj-zeta fast",
			Because:           "external-vendor custody breaks the regulatory audit trail required by compliance-auditor and blocks service-owner rollbacks.",
			WouldFlipIf:       "compliance-auditor approves deterministic rollback SLA",
			CompactSummary:    "ship fast under audit",
			Status:            analogy.FrameStatusActive,
		}
		badDanglingFrame := analogy.Frame{
			FrameID:           "frm-bad-dangling",
			PositionID:        "pos2-pruned-missing",
			Domain:            analogy.DomainWork,
			OriginMonth:       "2026-12",
			Actors:            []string{"service-owner", "external-vendor", "compliance-auditor"},
			TensionA:          "faster rollout via external vendor",
			TensionB:          "retaining direct regulatory auditability",
			BindingConstraint: "regulatory audit trail requires sovereign custody",
			Move:              "keep core path in-house",
			Because:           "external-vendor custody breaks the regulatory audit trail required by compliance-auditor and blocks service-owner rollbacks.",
			WouldFlipIf:       "compliance-auditor certifies sovereign rollback SLA",
			CompactSummary:    "keep core path in-house",
			Status:            analogy.FrameStatusActive,
		}
		fFr, err := os.OpenFile(analogy.FramesPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		bh, _ := json.Marshal(badHealthFrame)
		bb, _ := json.Marshal(badBoilerFrame)
		bd, _ := json.Marshal(badDanglingFrame)
		_, _ = fFr.Write(append(bh, '\n'))
		_, _ = fFr.Write(append(bb, '\n'))
		_, _ = fFr.Write(append(bd, '\n'))
		_ = fFr.Close()

		rulSnap, err := analogy.LoadRulers(dir)
		if err != nil {
			t.Fatal(err)
		}
		rulSnap.Rulers = append(rulSnap.Rulers, &analogy.Ruler{
			RulerID:          "rlr-bad-active",
			Domain:           analogy.DomainWork,
			Principle:        "Always keep one single case ruler active.",
			FailureBoundary:  "none",
			SupportingFrames: []string{"frm-clean000001"},
			DistinctContexts: 1,
			Status:           analogy.RulerStatusActive,
			ConsecutiveFails: 2,
		})
		rulRaw, _ := json.MarshalIndent(rulSnap, "", "  ")
		if err := os.WriteFile(analogy.RulersPath(dir), rulRaw, 0o600); err != nil {
			t.Fatal(err)
		}

		var strictBuf bytes.Buffer
		strictErr := runStanceV2AuditCommand([]string{"--data-dir", dir, "-strict=true", "--json"}, &strictBuf)
		if strictErr == nil {
			t.Fatalf("expected non-zero error from stancev2-audit -strict=true on violated data")
		}
		if strings.Contains(strictBuf.String(), "proj-zeta") {
			t.Fatalf("content-free audit output must not echo leaked entity token proj-zeta: %s", strictBuf.String())
		}
		var rep StanceV2AuditReport
		if err := json.Unmarshal(strictBuf.Bytes(), &rep); err != nil {
			t.Fatalf("decode violated audit JSON: %v", err)
		}
		if rep.OK {
			t.Fatalf("expected ok=false on violated data")
		}

		codes := make(map[string]bool)
		for _, f := range rep.Findings {
			codes[f.Code] = true
		}
		wantCodes := []string{
			"other_speaker_attributed",
			"silent_supersede",
			"exploring_promoted_to_held",
			"forbidden_gpt_model_used",
			"health_domain_violation",
			"frame_guard_violation",
			"non_held_frame_source",
			"dangling_frame_source",
			"ruler_missing_failure_boundary",
			"ruler_insufficient_contexts",
			"ruler_unhandled_consecutive_fails",
		}
		for _, want := range wantCodes {
			if !codes[want] {
				t.Errorf("missing expected audit finding code %q; got codes=%v findings=%+v", want, codes, rep.Findings)
			}
		}

		// Non-strict mode reports ok=false without returning an error.
		var nonStrictBuf bytes.Buffer
		if err := runStanceV2AuditCommand([]string{"--data-dir", dir, "-strict=false", "--json"}, &nonStrictBuf); err != nil {
			t.Fatalf("expected nil error with -strict=false, got %v", err)
		}
		var repNS StanceV2AuditReport
		if err := json.Unmarshal(nonStrictBuf.Bytes(), &repNS); err != nil {
			t.Fatal(err)
		}
		if repNS.OK || len(repNS.Findings) == 0 {
			t.Fatalf("expected ok=false with findings in non-strict mode, got %+v", repNS)
		}
	})

	t.Run("reconcile_after_position_superseded_restores_strict_audit_ok", func(t *testing.T) {
		dir := t.TempDir()
		seedCleanStanceV2AndAnalogyFixture(t, dir)

		// Transition one held position to superseded via a valid explicit supersede event.
		posSnap, err := stancev2.LoadPositions(dir)
		if err != nil {
			t.Fatal(err)
		}
		var targetPos *stancev2.Position
		for _, p := range posSnap.Positions {
			if p != nil && p.Status == stancev2.PosHeld {
				targetPos = p
				break
			}
		}
		if targetPos == nil {
			t.Fatal("missing held position")
		}
		supEv := stancev2.StanceEvent{
			EventID:          "ev2-explicit-sup-1",
			Seq:              3,
			Kind:             stancev2.EventKindSupersedeConfirmed,
			Day:              "2026-12-20",
			RecordedAt:       "2026-12-20T08:00:00Z",
			Source:           "live_ledger",
			Ref:              "conv/live-1",
			Domain:           stancev2.DomainWork,
			Topic:            targetPos.Topic,
			SpeechAct:        stancev2.ActRetract,
			EpistemicAuth:    stancev2.AuthVerifiedSelf,
			Commitment:       stancev2.CommitHardDecision,
			ReactionQuote:    "I am retracting my earlier position on this custody boundary.",
			Proposition:      "Retract earlier custody boundary.",
			ExplicitTargetID: targetPos.PositionID,
			LinkedPositionID: targetPos.PositionID,
			SupersedeBasis:   stancev2.SupersedeBasisLedgerTargetID,
			LinkerRelation:   stancev2.RelExplicitSupersede,
		}
		supBytes, _ := json.Marshal(supEv)
		fEv, err := os.OpenFile(stancev2.EventsPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fEv.Write(append(supBytes, '\n'))
		_ = fEv.Close()

		targetPos.Status = stancev2.PosSuperseded
		targetPos.SupersededBy = "pos2-replacement"
		posRaw, _ := json.MarshalIndent(posSnap, "", "  ")
		if err := os.WriteFile(stancev2.PositionsPath(dir), posRaw, 0o600); err != nil {
			t.Fatal(err)
		}

		// Before reconciliation, strict audit MUST detect non_held_frame_source.
		var preBuf bytes.Buffer
		if err := runStanceV2AuditCommand([]string{"--data-dir", dir, "-strict=true", "--json"}, &preBuf); err == nil {
			t.Fatalf("expected strict audit error before reconciliation, got nil: %s", preBuf.String())
		}
		var preRep StanceV2AuditReport
		if err := json.Unmarshal(preBuf.Bytes(), &preRep); err != nil {
			t.Fatal(err)
		}
		foundNonHeld := false
		for _, f := range preRep.Findings {
			if f.Code == "non_held_frame_source" {
				foundNonHeld = true
			}
		}
		if !foundNonHeld {
			t.Fatalf("expected non_held_frame_source finding before reconciliation, got %+v", preRep.Findings)
		}

		// Run analogy reconciliation pass (zero model calls expected).
		mdl := &synthStanceCLIModel{}
		rep, err := analogy.RunDailyDerivationUnlocked(
			context.Background(),
			dir,
			mdl,
			stance.DefaultNoGPTRoute(),
			posSnap.Positions,
			analogy.DerivationOptions{
				Day:  "2026-12-20",
				Mode: curate.StanceV2Shadow,
				Now:  func() time.Time { return time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC) },
			},
		)
		if err != nil {
			t.Fatalf("RunDailyDerivationUnlocked reconcile err: %v", err)
		}
		if mdl.calls != 0 || rep.FramesRetired != 1 || rep.RulersRetired != 1 {
			t.Fatalf("unexpected reconcile result: calls=%d rep=%+v", mdl.calls, rep)
		}

		// After reconciliation, strict audit MUST pass cleanly with 0 findings.
		var postBuf bytes.Buffer
		if err := runStanceV2AuditCommand([]string{"--data-dir", dir, "-strict=true", "--json"}, &postBuf); err != nil {
			t.Fatalf("expected clean strict audit after reconciliation, got err=%v output=%s", err, postBuf.String())
		}
		var postRep StanceV2AuditReport
		if err := json.Unmarshal(postBuf.Bytes(), &postRep); err != nil {
			t.Fatal(err)
		}
		if !postRep.OK || len(postRep.Findings) != 0 {
			t.Fatalf("expected ok=true and 0 findings after reconciliation, got %+v", postRep)
		}
	})
}
