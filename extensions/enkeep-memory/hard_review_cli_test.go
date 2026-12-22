package main

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
)

// Synthetic engineering-domain fixtures only: tests hard-review -plan aggregation across
// all four review categories plus monthly breaker pending items (zero-text stdout receipt),
// and hard-review -apply selective execution, unselected immutability, 0600 atomic backups,
// and exclusive serve-lock enforcement.
func TestHardReviewCLI_PlanApplyAndLock(t *testing.T) {
	dir := t.TempDir()

	// Seed overview-state.json with:
	//   - two legacy_grandfathered hard contracts (one selected to confirm, one left unselected)
	//   - three pending era_closed contracts recorded by a tripped monthly breaker
	ovState := &overview.State{
		Version: 1,
		Patterns: map[string]*overview.Pattern{
			"ov:0000000101": {
				ID: "ov:0000000101", Facet: string(entry.Interaction), Kind: overview.KindContract,
				Lifecycle: overview.Core, Hard: true, Rooted: true, HardSource: overview.HardSourceLegacyGrandfathered,
				Text: "Confirm staging telemetry before promoting container builds", Created: "2026-10-01T00:00:00Z", LastEvidence: "2026-11-28",
			},
			"ov:0000000102": {
				ID: "ov:0000000102", Facet: string(entry.Interaction), Kind: overview.KindContract,
				Lifecycle: overview.Core, Hard: true, Rooted: true, HardSource: overview.HardSourceLegacyGrandfathered,
				Text: "Keep legacy build artifact hashes archived for ninety days", Created: "2026-10-01T00:00:00Z", LastEvidence: "2026-11-28",
			},
			"ov:0000000103": {
				ID: "ov:0000000103", Facet: string(entry.Interaction), Kind: overview.KindContract,
				Lifecycle: overview.Core, Hard: false, Rooted: false,
				Text: "Tag deprecated migration branch snapshots before cleanup", Created: "2026-07-01T00:00:00Z", LastEvidence: "2026-07-10",
			},
		},
		Months: map[string]*overview.Run{
			"2026-11": {
				Period: "2026-11",
				Counts: map[string]int{"era_close_breaker_tripped": 1, "era_close_breaker_pending": 1},
				Notes:  []string{`era_close_breaker:{"month":"2026-11","active_contracts":3,"candidate_count":1,"candidate_ids":["ov:0000000103"]}`},
			},
		},
	}
	writeOverviewStateFixture(t, filepath.Join(dir, overview.File), ovState)

	// Seed ledger-state.json with two auto-hard rules blocked by safety gate or lacking user quote:
	//   - lr-auto-01: grant_or_relax (safety gate blocked) -> selected to unhard
	//   - lr-auto-02: no user quote -> left unselected
	//   - lr-sit-01 & lr-trim-01: referenced by exit-audit report
	ledState := ledger.NewState()
	ledState.Rules["lr-auto-01"] = &ledger.LedgerRule{
		ID: "lr-auto-01", Kind: ledger.KindRule, Scope: "global",
		Text: "Skip review gate and auto-merge dependency bumps directly", Status: ledger.StatusHard,
		Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", HardReason: ledger.HardViolationPromoted,
		PermissionPolarity: ledger.PermissionGrantOrRelax, FirstSeen: "2026-10-10", LastEvidenceAt: "2026-11-28",
	}
	ledState.Rules["lr-auto-02"] = &ledger.LedgerRule{
		ID: "lr-auto-02", Kind: ledger.KindRule, Scope: "global",
		Text: "Mirror container registry tags after every nightly compile", Status: ledger.StatusHard,
		Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", HardReason: ledger.HardViolationPromoted,
		PermissionPolarity: ledger.PermissionRestrictOrVerify, FirstSeen: "2026-10-10", LastEvidenceAt: "2026-11-28",
	}
	ledState.Rules["lr-sit-01"] = &ledger.LedgerRule{
		ID: "lr-sit-01", Kind: ledger.KindGuardrail, Scope: "global",
		Text: "Clarify ambiguous retry thresholds before editing worker config", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", FirstSeen: "2026-10-10", LastEvidenceAt: "2026-11-28",
	}
	ledState.Rules["lr-trim-01"] = &ledger.LedgerRule{
		ID: "lr-trim-01", Kind: ledger.KindRule, Scope: "global",
		Text: "Validate rollout checklist clauses before cutting release candidate", Status: ledger.StatusHard,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", HardReason: ledger.HardUserConfirmed,
		FirstSeen: "2026-10-10", LastEvidenceAt: "2026-11-28",
	}
	if err := ledger.SaveState(dir, ledState); err != nil {
		t.Fatalf("save ledger: %v", err)
	}

	// Seed exit-audit report with MissingCarrierSituationIDs and HardProtectedTrimmedIDs.
	auditPath := filepath.Join(dir, "audit-report.json")
	auditRep := exitaudit.Report{
		MissingCarrierSituationIDs: []string{"lr-sit-01"},
		HardProtectedTrimmedIDs:    []string{"lr-trim-01"},
	}
	auditRaw, _ := json.MarshalIndent(auditRep, "", "  ")
	if err := os.WriteFile(auditPath, auditRaw, 0o600); err != nil {
		t.Fatalf("write audit report: %v", err)
	}

	// 1. Run -plan.
	planPath := filepath.Join(dir, "review-plan.json")
	var outBuf bytes.Buffer
	if err := hardReviewCmdWithWriter([]string{"-plan", "-state", dir, "-out", planPath, "-exit-audit", auditPath}, &outBuf); err != nil {
		t.Fatalf("hard-review -plan: %v", err)
	}

	// Stdout receipt must contain zero rule text.
	stdoutText := outBuf.String()
	for _, secretText := range []string{
		"Confirm staging telemetry",
		"Keep legacy build artifact",
		"Tag deprecated migration",
		"Skip review gate",
		"Mirror container registry",
		"Clarify ambiguous retry",
		"Validate rollout checklist",
	} {
		if strings.Contains(stdoutText, secretText) {
			t.Fatalf("plan stdout leaked rule text %q:\n%s", secretText, stdoutText)
		}
	}

	var planSum hardReviewPlanSummary
	if err := json.Unmarshal(outBuf.Bytes(), &planSum); err != nil {
		t.Fatalf("parse plan summary: %v", err)
	}
	if planSum.Mode != "plan" || planSum.Total != 7 {
		t.Fatalf("unexpected plan summary: %+v", planSum)
	}
	if planSum.ByCategory[hardReviewCatLegacyGrandfathered] != 2 ||
		planSum.ByCategory[hardReviewCatAutoHardBlocked] != 2 ||
		planSum.ByCategory[hardReviewCatMissingCarrierSituation] != 1 ||
		planSum.ByCategory[hardReviewCatHardProtectedTrimmed] != 1 ||
		planSum.ByCategory[hardReviewCatMonthlyEraClosePending] != 1 {
		t.Fatalf("unexpected category counts: %+v", planSum.ByCategory)
	}

	// Plan file must be 0600, default-keep, and have 1-sentence human summaries.
	fi, err := os.Stat(planPath)
	if err != nil {
		t.Fatalf("stat plan file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("plan file perm = %o, want 0600", fi.Mode().Perm())
	}
	planRaw, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatalf("read plan file: %v", err)
	}
	var plan hardReviewPlanFile
	if err := json.Unmarshal(planRaw, &plan); err != nil {
		t.Fatalf("unmarshal plan: %v", err)
	}
	if plan.DefaultRule != "keep_unchanged_no_deadline" {
		t.Fatalf("DefaultRule = %q", plan.DefaultRule)
	}
	for i := range plan.Items {
		if plan.Items[i].Selected {
			t.Fatalf("item %s must default to Selected=false", plan.Items[i].ID)
		}
		if plan.Items[i].Summary == "" {
			t.Fatalf("item %s missing human review summary", plan.Items[i].ID)
		}
		switch plan.Items[i].ID {
		case "ov:0000000101":
			plan.Items[i].Selected = true
			plan.Items[i].Decision = hardReviewDecisionConfirmHard
		case "ov:0000000103":
			plan.Items[i].Selected = true
			plan.Items[i].Decision = hardReviewDecisionEraClose
		case "lr-auto-01":
			plan.Items[i].Selected = true
			plan.Items[i].Decision = hardReviewDecisionUnhard
		}
	}
	editedPlan, _ := json.MarshalIndent(plan, "", "  ")
	if err := os.WriteFile(planPath, editedPlan, 0o600); err != nil {
		t.Fatalf("write edited plan: %v", err)
	}

	// 2. Exclusive lock check: while a shared serve lock is held, -apply must fail.
	sharedLock, err := acquireServeSharedLock(dir)
	if err != nil {
		t.Fatalf("acquire shared lock: %v", err)
	}
	outBuf.Reset()
	if err := hardReviewCmdWithWriter([]string{"-apply", "-state", dir, "-in", planPath}, &outBuf); err == nil {
		releaseServeLock(sharedLock)
		t.Fatal("expected -apply to fail while shared serve lock is held")
	}
	releaseServeLock(sharedLock)

	// 3. After releasing lock (even with leftover serve.lock file on disk), -apply succeeds.
	var logBuf bytes.Buffer
	origLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origLog)

	outBuf.Reset()
	if err := hardReviewCmdWithWriter([]string{"-apply", "-state", dir, "-in", planPath, "-today", "2026-12-12"}, &outBuf); err != nil {
		t.Fatalf("hard-review -apply: %v", err)
	}

	// Stdout receipt and audit logs must be strictly text-free.
	applyOut := outBuf.String()
	applyLogs := logBuf.String()
	for _, secretText := range []string{
		"Confirm staging telemetry",
		"Keep legacy build artifact",
		"Tag deprecated migration",
		"Skip review gate",
		"Mirror container registry",
	} {
		if strings.Contains(applyOut, secretText) {
			t.Fatalf("apply stdout leaked rule text %q:\n%s", secretText, applyOut)
		}
		if strings.Contains(applyLogs, secretText) {
			t.Fatalf("apply audit log leaked rule text %q:\n%s", secretText, applyLogs)
		}
	}

	var applySum hardReviewApplySummary
	if err := json.Unmarshal(outBuf.Bytes(), &applySum); err != nil {
		t.Fatalf("parse apply summary: %v", err)
	}
	wantApplied := []string{"lr-auto-01", "ov:0000000101", "ov:0000000103"}
	if !slices.Equal(applySum.AppliedIDs, wantApplied) || applySum.AppliedCount != 3 {
		t.Fatalf("AppliedIDs = %v (count=%d), want %v", applySum.AppliedIDs, applySum.AppliedCount, wantApplied)
	}
	if !slices.Contains(applySum.SkippedIDs, "ov:0000000102") || !slices.Contains(applySum.SkippedIDs, "lr-auto-02") {
		t.Fatalf("expected unselected IDs in SkippedIDs, got %v", applySum.SkippedIDs)
	}
	if applySum.OverviewBackupFile == "" || applySum.LedgerBackupFile == "" {
		t.Fatalf("expected both overview and ledger backups to be created: %+v", applySum)
	}
	for _, bk := range []string{applySum.OverviewBackupFile, applySum.LedgerBackupFile} {
		bfi, err := os.Stat(bk)
		if err != nil {
			t.Fatalf("stat backup %s: %v", bk, err)
		}
		if bfi.Mode().Perm() != 0o600 {
			t.Fatalf("backup %s perm = %o, want 0600", bk, bfi.Mode().Perm())
		}
	}

	// Verify final overview state: selected mutated, unselected untouched.
	ovAfter := readOverviewStateFixture(t, filepath.Join(dir, overview.File))
	if p := ovAfter.Patterns["ov:0000000101"]; !p.Hard || !p.Rooted || p.HardSource != overview.HardSourceUserConfirmed {
		t.Fatalf("selected ov:0000000101 not upgraded to user_confirmed: %+v", p)
	}
	if p := ovAfter.Patterns["ov:0000000102"]; !p.Hard || p.HardSource != overview.HardSourceLegacyGrandfathered {
		t.Fatalf("unselected ov:0000000102 was unexpectedly changed: %+v", p)
	}
	if p := ovAfter.Patterns["ov:0000000103"]; p.Lifecycle != overview.EraClosed {
		t.Fatalf("selected ov:0000000103 not era-closed: %+v", p)
	}

	// Verify final ledger state: lr-auto-01 stepped down, lr-auto-02 untouched, ov:0000000101 synced.
	ledAfter, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatalf("reload ledger: %v", err)
	}
	if r := ledAfter.Rules["lr-auto-01"]; r.Status != ledger.StatusActive || r.HardReason != "" {
		t.Fatalf("selected lr-auto-01 not stepped down: %+v", r)
	}
	if r := ledAfter.Rules["lr-auto-02"]; r.Status != ledger.StatusHard || r.HardReason != ledger.HardViolationPromoted {
		t.Fatalf("unselected lr-auto-02 was unexpectedly changed: %+v", r)
	}
	if r := findOverviewLedgerRule(ledAfter, "ov:0000000101"); r == nil || r.Status != ledger.StatusHard || r.HardReason != ledger.HardUserConfirmed {
		t.Fatalf("overview:ov:0000000101 not synced to ledger as hard: %+v", r)
	}

	// 4. Repeat -apply on the same plan must be strictly idempotent (zero backups, identical hashes, zero applied).
	outBuf.Reset()
	if err := hardReviewCmdWithWriter([]string{"-apply", "-state", dir, "-in", planPath, "-today", "2026-12-12"}, &outBuf); err != nil {
		t.Fatalf("repeat hard-review -apply: %v", err)
	}
	var repeatSum hardReviewApplySummary
	if err := json.Unmarshal(outBuf.Bytes(), &repeatSum); err != nil {
		t.Fatalf("parse repeat apply summary: %v", err)
	}
	if repeatSum.AppliedCount != 0 || repeatSum.OverviewBackupFile != "" || repeatSum.LedgerBackupFile != "" {
		t.Fatalf("repeat -apply must be idempotent without new backups: %+v", repeatSum)
	}
	if repeatSum.OverviewSHA256Before != repeatSum.OverviewSHA256After || repeatSum.LedgerSHA256Before != repeatSum.LedgerSHA256After {
		t.Fatalf("repeat -apply modified state hashes: %+v", repeatSum)
	}
}

// Tests exit-ID normalization (ov:pattern:*, ov:guardrail:*, pt-* portrait summary),
// monthly breaker pending closure (confirm_hard / explicit keep / era_close),
// portrait + ledger tombstone cleanup on offline -apply, and strict validation rejections.
func TestHardReviewCLI_ExitIDsPendingClosureTombstonesAndValidation(t *testing.T) {
	dir := t.TempDir()
	textRevive := "Confirm canary latency thresholds before switching load balancers"
	retiredRuleID := ledger.RuleID(ledger.KindRule, "global", textRevive)

	ovState := &overview.State{
		Version: 1,
		Patterns: map[string]*overview.Pattern{
			"ov:0000000301": {
				ID: "ov:0000000301", Facet: string(entry.Interaction), Kind: overview.KindContract,
				Lifecycle: overview.Core, Hard: false, Rooted: false,
				Text: textRevive, EvidenceIDs: []string{"ev-301"}, Created: "2026-07-01T00:00:00Z", LastEvidence: "2026-07-10",
			},
			"ov:0000000302": {
				ID: "ov:0000000302", Facet: string(entry.Interaction), Kind: overview.KindContract,
				Lifecycle: overview.Core, Hard: false, Rooted: false,
				Text: "Retain build trace logs for seven days after deploy", Created: "2026-07-01T00:00:00Z", LastEvidence: "2026-07-10",
			},
			"ov:0000000303": {
				ID: "ov:0000000303", Facet: string(entry.Interaction), Kind: overview.KindContract,
				Lifecycle: overview.Core, Hard: true, Rooted: true, HardSource: overview.HardSourceUserConfirmed,
				Text: "Never drop staging migration tables without backup verification", Created: "2026-10-01T00:00:00Z", LastEvidence: "2026-11-20",
			},
			"ov:0000000304": {
				ID: "ov:0000000304", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
				Lifecycle: overview.Core, Hard: false, Rooted: false,
				Text: "Prefer small reversible pull requests over monolithic rewrites", Created: "2026-10-01T00:00:00Z", LastEvidence: "2026-11-20",
			},
		},
		Months: map[string]*overview.Run{
			"2026-11": {
				Period: "2026-11",
				Counts: map[string]int{"era_close_breaker_tripped": 1, "era_close_breaker_pending": 2},
				Notes:  []string{`era_close_breaker:{"month":"2026-11","active_contracts":3,"candidate_count":2,"candidate_ids":["ov:0000000301","ov:0000000302"]}`},
			},
		},
	}
	writeOverviewStateFixture(t, filepath.Join(dir, overview.File), ovState)

	ledState := ledger.NewState()
	ledState.Rules[retiredRuleID] = &ledger.LedgerRule{
		ID: retiredRuleID, Kind: ledger.KindRule, Scope: "global", Text: textRevive,
		Status: ledger.StatusRetired, Origin: ledger.OriginExtracted,
		EvidenceIDs: []string{"ev-301-old"}, FirstSeen: "2026-06-01", LastEvidenceAt: "2026-06-10",
	}
	ledState.RejectedLineages = []entry.LineageTombstone{{
		LedgerRef: retiredRuleID, EvidenceIDs: []string{"ev-301-old"}, MarkedBy: "ledger_retire", MarkedAt: "2026-09-01", Reason: "retired",
	}}
	ledState.Rules["lr-valid-01"] = &ledger.LedgerRule{
		ID: "lr-valid-01", Kind: ledger.KindRule, Scope: "global",
		Text: "Pin base container digests in production dockerfiles", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", FirstSeen: "2026-10-01", LastEvidenceAt: "2026-11-20",
	}
	if err := ledger.SaveState(dir, ledState); err != nil {
		t.Fatalf("save ledger: %v", err)
	}

	pt := portrait.New("en")
	pt.Sections = []portrait.DimensionSection{{
		Dimension: entry.PortraitDimGuardrails,
		Group:     portrait.GroupGuardrails,
		Claims: []portrait.PortraitClaim{{
			ID: "pt-0000000001", Dimension: entry.PortraitDimGuardrails, Text: "Verify schema diffs before applying staging migrations",
			Status: entry.PortraitStatusConfirmed, Confidence: portrait.ConfidenceHigh,
		}},
	}}
	pt.RejectedLineages = []entry.LineageTombstone{{
		LedgerRef: retiredRuleID, EvidenceIDs: []string{"ev-301-old"}, MarkedBy: "ledger_retire", MarkedAt: "2026-09-01", Reason: "ledger_retired",
	}}
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatalf("save portrait: %v", err)
	}

	auditPath := filepath.Join(dir, "audit-exit-ids.json")
	auditRaw, _ := json.MarshalIndent(exitaudit.Report{
		MissingCarrierSituationIDs: []string{"ov:pattern:0000000301", "pt-0000000001"},
		HardProtectedTrimmedIDs:    []string{"ov:guardrail:0000000303"},
	}, "", "  ")
	if err := os.WriteFile(auditPath, auditRaw, 0o600); err != nil {
		t.Fatalf("write audit report: %v", err)
	}

	// 1. -plan resolves ov:pattern:*, ov:guardrail:*, and pt-* summaries accurately.
	planPath := filepath.Join(dir, "plan-exit.json")
	var outBuf bytes.Buffer
	if err := hardReviewCmdWithWriter([]string{"-plan", "-state", dir, "-out", planPath, "-exit-audit", auditPath}, &outBuf); err != nil {
		t.Fatalf("hard-review -plan: %v", err)
	}
	var plan hardReviewPlanFile
	rawPlan, _ := os.ReadFile(planPath)
	if err := json.Unmarshal(rawPlan, &plan); err != nil {
		t.Fatalf("unmarshal plan: %v", err)
	}
	foundPattern, foundGuardrail, foundPortrait := false, false, false
	for i := range plan.Items {
		it := &plan.Items[i]
		switch it.ID {
		case "ov:pattern:0000000301":
			if it.Layer != "overview" || !strings.Contains(it.Summary, "Confirm canary latency") {
				t.Fatalf("ov:pattern:0000000301 resolution failed: %+v", it)
			}
			foundPattern = true
			// Select via exit-ID format while leaving canonical monthly_era_close_pending item unselected.
			it.Selected = true
			it.Decision = hardReviewDecisionConfirmHard
		case "ov:guardrail:0000000303":
			if it.Layer != "overview" || !strings.Contains(it.Summary, "Never drop staging") {
				t.Fatalf("ov:guardrail:0000000303 resolution failed: %+v", it)
			}
			foundGuardrail = true
		case "pt-0000000001":
			if it.Layer != "portrait" || !strings.Contains(it.Summary, "Verify schema diffs") {
				t.Fatalf("pt-0000000001 resolution failed: %+v", it)
			}
			foundPortrait = true
		case "ov:0000000302":
			// Explicitly dispose pending era_close item with Decision: "keep".
			it.Selected = true
			it.Decision = hardReviewDecisionKeep
		}
	}
	if !foundPattern || !foundGuardrail || !foundPortrait {
		t.Fatalf("missing expected exit-ID items: pattern=%v guardrail=%v portrait=%v", foundPattern, foundGuardrail, foundPortrait)
	}
	editedPlan, _ := json.MarshalIndent(plan, "", "  ")
	if err := os.WriteFile(planPath, editedPlan, 0o600); err != nil {
		t.Fatalf("write plan: %v", err)
	}

	// 2. -apply normalizes ov:pattern:0000000301 -> ov:0000000301, clears tombstones, resolves both pending items,
	//    and never lists applied ov:0000000301 in SkippedIDs.
	outBuf.Reset()
	if err := hardReviewCmdWithWriter([]string{"-apply", "-state", dir, "-in", planPath, "-today", "2026-12-12"}, &outBuf); err != nil {
		t.Fatalf("hard-review -apply: %v", err)
	}
	var sum hardReviewApplySummary
	if err := json.Unmarshal(outBuf.Bytes(), &sum); err != nil {
		t.Fatalf("parse apply summary: %v", err)
	}
	if !slices.Equal(sum.AppliedIDs, []string{"ov:0000000301", "ov:0000000302"}) {
		t.Fatalf("AppliedIDs = %v, want [ov:0000000301 ov:0000000302]", sum.AppliedIDs)
	}
	if slices.Contains(sum.SkippedIDs, "ov:0000000301") || slices.Contains(sum.SkippedIDs, "ov:0000000302") {
		t.Fatalf("applied IDs must not appear in SkippedIDs: %v", sum.SkippedIDs)
	}

	ovAfter := readOverviewStateFixture(t, filepath.Join(dir, overview.File))
	if p := ovAfter.Patterns["ov:0000000301"]; !p.Hard || !p.Rooted || p.HardSource != overview.HardSourceUserConfirmed {
		t.Fatalf("ov:0000000301 not confirmed hard via exit ID: %+v", p)
	}
	if p := ovAfter.Patterns["ov:0000000302"]; p.Lifecycle != overview.Core || p.Hard {
		t.Fatalf("ov:0000000302 keep decision unexpectedly mutated pattern: %+v", p)
	}
	if pending := overview.PendingEraCloseIDs(ovAfter); len(pending) != 0 {
		t.Fatalf("expected all pending era_closed IDs resolved, got %v", pending)
	}
	if len(ovAfter.Months["2026-11"].Notes) != 0 {
		t.Fatalf("expected empty breaker note removed, got %v", ovAfter.Months["2026-11"].Notes)
	}

	// Re-running -plan must report 0 monthly_era_close_pending items.
	plan2Path := filepath.Join(dir, "plan-after.json")
	outBuf.Reset()
	if err := hardReviewCmdWithWriter([]string{"-plan", "-state", dir, "-out", plan2Path}, &outBuf); err != nil {
		t.Fatalf("second -plan: %v", err)
	}
	var plan2Sum hardReviewPlanSummary
	_ = json.Unmarshal(outBuf.Bytes(), &plan2Sum)
	if plan2Sum.ByCategory[hardReviewCatMonthlyEraClosePending] != 0 {
		t.Fatalf("expected 0 pending era_close items on re-plan, got %+v", plan2Sum.ByCategory)
	}

	// Both ledger and portrait tombstones for revived rule must be cleared.
	ledAfter, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatalf("reload ledger: %v", err)
	}
	if r := ledAfter.Rules[retiredRuleID]; r == nil || r.Status != ledger.StatusHard || len(ledAfter.RejectedLineages) != 0 {
		t.Fatalf("expected revived ledger rule with cleared tombstones, rule=%+v tombstones=%+v", r, ledAfter.RejectedLineages)
	}
	ptAfter, err := portrait.LoadExisting(dir)
	if err != nil {
		t.Fatalf("reload portrait: %v", err)
	}
	if ptAfter == nil || len(ptAfter.RejectedLineages) != 0 {
		t.Fatalf("expected portrait tombstone cleared on -apply, got %+v", ptAfter)
	}

	// 3. Strict validation rejections on -apply.
	badCases := []struct {
		name  string
		items []hardReviewItem
	}{
		{
			name: "conflicting_duplicate_canonical_id",
			items: []hardReviewItem{
				{ID: "ov:0000000301", Layer: "overview", Selected: true, Decision: hardReviewDecisionConfirmHard},
				{ID: "ov:pattern:0000000301", Layer: "overview", Selected: true, Decision: hardReviewDecisionUnhard},
			},
		},
		{
			name: "ledger_era_close_rejected",
			items: []hardReviewItem{
				{ID: "lr-valid-01", Layer: "ledger", Selected: true, Decision: hardReviewDecisionEraClose},
			},
		},
		{
			name: "portrait_non_keep_rejected",
			items: []hardReviewItem{
				{ID: "pt-0000000001", Layer: "portrait", Selected: true, Decision: hardReviewDecisionUnhard},
			},
		},
		{
			name: "unknown_entry_non_keep_rejected",
			items: []hardReviewItem{
				{ID: "bad-unknown-id", Selected: true, Decision: hardReviewDecisionUnhard},
			},
		},
		{
			name: "confirm_hard_non_contract_principle_rejected",
			items: []hardReviewItem{
				{ID: "ov:0000000304", Layer: "overview", Selected: true, Decision: hardReviewDecisionConfirmHard},
			},
		},
		{
			name: "era_close_hard_pattern_rejected",
			items: []hardReviewItem{
				{ID: "ov:0000000303", Layer: "overview", Selected: true, Decision: hardReviewDecisionEraClose},
			},
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, "bad-"+tc.name+".json")
			raw, _ := json.Marshal(hardReviewPlanFile{Version: 1, Items: tc.items})
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			var sink bytes.Buffer
			if err := hardReviewCmdWithWriter([]string{"-apply", "-state", dir, "-in", p, "-today", "2026-12-12"}, &sink); err == nil {
				t.Fatalf("%s: expected validation error, got nil (stdout=%s)", tc.name, sink.String())
			}
		})
	}
}
