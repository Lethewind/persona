package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/opsterms"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// clearAuditOpsEnv leaves no ops terms in the environment for the test.
func clearAuditOpsEnv(t *testing.T) {
	t.Helper()
	t.Setenv(opsterms.EnvTerms, "")
	t.Setenv(opsterms.EnvTermsFile, "")
}

func TestAuditOpsResidentDefaultMatchesNothing(t *testing.T) {
	clearAuditOpsEnv(t)
	re, err := activeAuditOpsResidentRe(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if re != nil {
		t.Fatalf("no configured terms must give a nil matcher, got %v", re)
	}
	for _, text := range []string{"deploy to host-a", "check service-alpha queue", "sync node-b cache", "prod-server"} {
		if isResidentOpsEntry(re, text) {
			t.Errorf("unconfigured audit must not flag %q", text)
		}
	}
}

func TestAuditOpsResidentConfiguredTerms(t *testing.T) {
	t.Run("env_and_flag", func(t *testing.T) {
		clearAuditOpsEnv(t)
		t.Setenv(opsterms.EnvTerms, "host-a, service-alpha")
		re, err := activeAuditOpsResidentRe("", "box+1[0]")
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"deploy to host-a", "check SERVICE-ALPHA queue", "restart box+1[0] first"} {
			if !isResidentOpsEntry(re, text) {
				t.Errorf("configured audit should flag %q", text)
			}
		}
		for _, text := range []string{"deploy to host-ab", "sync node-b cache", "restart boxx1[0] first", "summarize before details"} {
			if isResidentOpsEntry(re, text) {
				t.Errorf("configured audit must not flag %q", text)
			}
		}
	})

	t.Run("term_files", func(t *testing.T) {
		clearAuditOpsEnv(t)
		dataDir := t.TempDir()
		listPath := filepath.Join(t.TempDir(), "terms.txt")
		if err := os.WriteFile(listPath, []byte("# ops terms\nnode-b  # build node\n\ncache.v2, \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dataDir, opsterms.LocalFileName), []byte("service-alpha\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(opsterms.EnvTermsFile, listPath)
		re, err := activeAuditOpsResidentRe(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"sync node-b cache", "bump cache.v2", "check service-alpha queue"} {
			if !isResidentOpsEntry(re, text) {
				t.Errorf("file-configured audit should flag %q", text)
			}
		}
		for _, text := range []string{"sync node-b2 cache", "bump cacheXv2", "ops terms", "build node"} {
			if isResidentOpsEntry(re, text) {
				t.Errorf("file-configured audit must not flag %q", text)
			}
		}
	})

	t.Run("missing_file_is_skipped", func(t *testing.T) {
		clearAuditOpsEnv(t)
		t.Setenv(opsterms.EnvTermsFile, filepath.Join(t.TempDir(), "absent.txt"))
		re, err := activeAuditOpsResidentRe(t.TempDir())
		if err != nil || re != nil {
			t.Fatalf("missing files must be skipped silently, got re=%v err=%v", re, err)
		}
	})
}

func TestGenerateReviewBundleAuditOpsTerms(t *testing.T) {
	clearAuditOpsEnv(t)
	dir := t.TempDir()
	today := "2026-11-30"
	st := &store.State{
		ActiveDays: []string{today},
		Entries: map[string]*entry.Entry{
			"i-base": {
				ID: "i-base", Facet: entry.Interaction, Grain: entry.Action,
				Text: "Check the source record before stating a fact", Origin: entry.SelfReport,
				Status: entry.Stable, Last: today, Count: 4,
			},
		},
	}
	rawState, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		// A profile core line is never diverted as a runbook, so a configured term in it reaches the audit.
		s.Patterns["ov:pc-a"] = &overview.Pattern{
			ID: "ov:pc-a", Facet: string(entry.Persona), Kind: overview.KindProfileCore,
			Lifecycle: overview.Core, Rooted: true,
			Text:        "Usually deploys to host-a after review",
			EvidenceIDs: []string{"i-base"}, ScenesCount: 3, SourcesCount: 4, UniqueQuotes: 4,
			ActiveWeeks: []string{"2026-W46", "2026-W47"},
		}
		s.Patterns["ov:c-b"] = &overview.Pattern{
			ID: "ov:c-b", Facet: string(entry.Interaction), Kind: overview.KindContract,
			Lifecycle: overview.Core, Hard: true, Polarity: overview.PolarityCheck,
			Text:        "Check service-alpha queue before a release",
			EvidenceIDs: []string{"i-base"}, ScenesCount: 3, SourcesCount: 5, UniqueQuotes: 4,
			ActiveWeeks: []string{"2026-W46", "2026-W47"},
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	opsHits := func(t *testing.T, args ...string) int {
		t.Helper()
		out := filepath.Join(t.TempDir(), "out")
		if err := reviewBundleCmd(append([]string{"-state", dir, "-out", out, "-today", today}, args...)); err != nil {
			t.Fatalf("review-bundle: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(out, "summary-v04.json"))
		if err != nil {
			t.Fatal(err)
		}
		var sum ReviewBundleSummary
		if err := json.Unmarshal(raw, &sum); err != nil {
			t.Fatal(err)
		}
		return sum.ResidentOpsHits
	}

	if n := opsHits(t); n != 0 {
		t.Fatalf("unconfigured ResidentOpsHits = %d, want 0", n)
	}
	t.Setenv(opsterms.EnvTerms, "host-a")
	if n := opsHits(t); n != 1 {
		t.Fatalf("env-configured ResidentOpsHits = %d, want 1", n)
	}
	if n := opsHits(t, "-audit-ops-terms", "service-alpha"); n != 2 {
		t.Fatalf("env+flag ResidentOpsHits = %d, want 2", n)
	}
	t.Setenv(opsterms.EnvTerms, "")
	if err := os.WriteFile(filepath.Join(dir, opsterms.LocalFileName), []byte("service-alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := opsHits(t); n != 1 {
		t.Fatalf("local-file ResidentOpsHits = %d, want 1", n)
	}
}

func captureStdoutForCLITest(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	raw, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatalf("read stdout pipe: %v", readErr)
	}
	return string(raw), runErr
}

func TestExitGatePromoteModeFlagAndValidation(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	t.Setenv(curate.ClaimsReadEnv, "")

	dir := t.TempDir()
	st, ls := pr7Fixture()
	const today = "2026-10-28"
	st.ActiveDays = append(st.ActiveDays, today)
	st.Entries["e-base-confirmed"] = &entry.Entry{
		ID: "e-base-confirmed", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Text: "Always confirm greenhouse shade cloth tension before storms.", Status: entry.Stable,
		Pinned: true, Origin: entry.SelfReport, Last: today,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/gh-1", Day: today, N: 1,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Confirm shade cloth tension.",
		}},
	}
	rawState, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	lh, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := lh.Update(func(s *ledger.State) (bool, error) {
		for k, v := range ls.Rules {
			s.Rules[k] = v
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	baselinePath := filepath.Join(t.TempDir(), "baseline.json")
	baselineBytes, _ := json.Marshal(map[string]any{
		"standing_ids": []string{"e-base-confirmed"},
	})
	if err := os.WriteFile(baselinePath, baselineBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Invalid -promote-mode must fail cleanly (both with and without -verify-noloss-from).
	if err := exitGateCmd([]string{"-state", dir, "-today", today, "-claims-read", "off", "-verify-noloss-from", baselinePath, "-promote-mode", "bogus"}); err == nil || !strings.Contains(err.Error(), "-promote-mode") {
		t.Fatalf("invalid -promote-mode with -verify-noloss-from = %v, want -promote-mode error", err)
	}
	if err := exitGateCmd([]string{"-state", dir, "-today", today, "-claims-read", "off", "-promote-mode", "invalid"}); err == nil || !strings.Contains(err.Error(), "-promote-mode") {
		t.Fatalf("invalid -promote-mode = %v, want -promote-mode error", err)
	}

	// 2. Default (no flag, no env) matches shadow; -promote-mode active admits
	//    active-only Band 0 hot-slot rule (lr-hot) into nucleus4k standing.
	runNoLoss := func(extraArgs ...string) memsrc.NoLossReport {
		t.Helper()
		args := append([]string{"-state", dir, "-today", today, "-claims-read", "off", "-verify-noloss-from", baselinePath}, extraArgs...)
		out, err := captureStdoutForCLITest(t, func() error { return exitGateCmd(args) })
		if err != nil {
			t.Fatalf("exitGateCmd(%v): %v\nstdout=%s", args, err, out)
		}
		var rep memsrc.NoLossReport
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatalf("unmarshal NoLossReport: %v\nstdout=%s", err, out)
		}
		return rep
	}

	repDefault := runNoLoss()
	repShadow := runNoLoss("-promote-mode", "shadow")
	repActive := runNoLoss("-promote-mode", "active")
	if !repDefault.Pass || !repShadow.Pass || !repActive.Pass {
		t.Fatalf("expected zero-loss pass across modes: default=%+v shadow=%+v active=%+v", repDefault, repShadow, repActive)
	}
	if repDefault.Nucleus4KStandingCount != repShadow.Nucleus4KStandingCount || repDefault.Nucleus4KStandingBytes != repShadow.Nucleus4KStandingBytes {
		t.Fatalf("default mode must stay byte-identical to shadow: default=%+v shadow=%+v", repDefault, repShadow)
	}
	if repActive.Nucleus4KStandingCount <= repShadow.Nucleus4KStandingCount {
		t.Fatalf("expected -promote-mode active to admit active hot-slot rule beyond shadow: active=%d shadow=%d",
			repActive.Nucleus4KStandingCount, repShadow.Nucleus4KStandingCount)
	}

	// 3. Empty flag respects ENKEEP_STANDING_AUTO_PROMOTE env override.
	t.Setenv(curate.StandingAutoPromoteEnv, "active")
	repEnvActive := runNoLoss()
	if repEnvActive.Nucleus4KStandingCount != repActive.Nucleus4KStandingCount || repEnvActive.Nucleus4KStandingBytes != repActive.Nucleus4KStandingBytes {
		t.Fatalf("empty -promote-mode must inherit ENKEEP_STANDING_AUTO_PROMOTE=active: env=%+v flag=%+v", repEnvActive, repActive)
	}
}

func TestReviewBundleNucleus4KDoesNotFallbackToLegacy(t *testing.T) {
	clearAuditOpsEnv(t)
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	t.Setenv(curate.ClaimsReadEnv, "")

	dir := t.TempDir()
	const today = "2026-12-10"
	st := &store.State{
		ActiveDays: []string{today},
		Entries: map[string]*entry.Entry{
			"e-gen-hard": {
				ID: "e-gen-hard", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Confirm greenhouse thermometer reading before sealing vents.", Status: entry.Stable,
				Pinned: true, Origin: entry.SelfReport, Last: today, Count: 3,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/gh-main", Day: today, N: 1,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Confirm thermometer reading.",
				}},
			},
			"e-work-only": {
				ID: "e-work-only", Facet: entry.Workflow, Grain: entry.Action, Type: "rule",
				Text: "Label warehouse shipping pallets before loading.", Status: entry.Stable,
				Origin: entry.SelfReport, Domain: entry.Work, Last: today, Count: 3,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/warehouse", Day: today, N: 1,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Label pallets before loading.",
				}},
			},
		},
	}
	rawState, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "bundle-n4k")
	if err := reviewBundleCmd([]string{
		"-state", dir, "-out", out, "-today", today, "-list", memsrc.StandingProfileNucleus4K, "-resident-bytes", "30720",
	}); err != nil {
		t.Fatalf("reviewBundleCmd(-list nucleus4k): %v", err)
	}

	rawSum, err := os.ReadFile(filepath.Join(out, "summary-v04.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sum ReviewBundleSummary
	if err := json.Unmarshal(rawSum, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.ResidentBytesLimit != memsrc.Nucleus4KContentBudgetBytes {
		t.Fatalf("nucleus4k ResidentBytesLimit = %d, want clamped %d", sum.ResidentBytesLimit, memsrc.Nucleus4KContentBudgetBytes)
	}

	f, err := os.Open(filepath.Join(out, exitTraceIDsFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	byID := map[string]ExitTraceIDLine{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec ExitTraceIDLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal trace line %q: %v", line, err)
		}
		byID[rec.ID] = rec
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}

	genTrace, ok := byID["e-gen-hard"]
	if !ok || genTrace.Disposition != entry.ExitDispStanding || genTrace.Slot != memsrc.Nucleus4KSlot {
		t.Fatalf("review-bundle -list nucleus4k fell back away from nucleus4k slot: e-gen-hard trace = %+v (ok=%v)", genTrace, ok)
	}
	workTrace, ok := byID["e-work-only"]
	if !ok || workTrace.Disposition != entry.ExitDispRecallOnly || workTrace.ExcludeReason != "nucleus4k_domain_recall_only" {
		t.Fatalf("review-bundle -list nucleus4k must filter domain=work via nucleus4k Phase 0: e-work-only trace = %+v (ok=%v)", workTrace, ok)
	}
}

func TestExitsListNucleus4KUsesUnifiedMode(t *testing.T) {
	clearAuditOpsEnv(t)
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	t.Setenv(curate.ClaimsReadEnv, "")

	dir := t.TempDir()
	const today = "2026-12-10"
	st := &store.State{
		ActiveDays: []string{today},
		Entries: map[string]*entry.Entry{
			"e-gen-hard": {
				ID: "e-gen-hard", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Confirm greenhouse thermometer reading before sealing vents.", Status: entry.Stable,
				Pinned: true, Origin: entry.SelfReport, Last: today, Count: 3,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/gh-main", Day: today, N: 1,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Confirm thermometer reading.",
				}},
			},
			"e-gen-prin": {
				ID: "e-gen-prin", Facet: entry.Judgement, Grain: entry.Class, Type: "principle",
				Text: "Prefer direct field measurements over estimates during reviews.", Status: entry.Stable,
				Origin: entry.Behavior, Last: today, Count: 3,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/gh-review", Day: today, N: 1,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Use direct readings.",
				}},
			},
			"e-work-only": {
				ID: "e-work-only", Facet: entry.Workflow, Grain: entry.Action, Type: "rule",
				Text: "Label warehouse shipping pallets before loading.", Status: entry.Stable,
				Origin: entry.SelfReport, Domain: entry.Work, Last: today, Count: 3,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/warehouse", Day: today, N: 1,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Label pallets before loading.",
				}},
			},
		},
	}
	rawState, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(dir, "state.json")
	if err := os.WriteFile(stateFile, rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:p-meta"] = &overview.Pattern{
			ID:           "ov:p-meta",
			Facet:        string(entry.Judgement),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Favor direct greenhouse readings over rough estimates during audits.",
			EvidenceIDs:  []string{"e-gen-prin"},
			ScenesCount:  3,
			SourcesCount: 4,
			UniqueQuotes: 4,
			ActiveWeeks:  []string{"2026-W46", "2026-W47"},
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "exits-n4k")
	stdout, err := captureStdoutForCLITest(t, func() error {
		return exitsCmd([]string{"-state", stateFile, "-out", out, "-today", today, "-list", memsrc.StandingProfileNucleus4K})
	})
	if err != nil {
		t.Fatalf("exitsCmd(-list nucleus4k): %v\nstdout=%s", err, stdout)
	}
	if !strings.Contains(stdout, "standing (nucleus4k):") || !strings.Contains(stdout, "(yielded:") {
		t.Fatalf("exits -list nucleus4k must use unified applicability/nucleus4k mode with yield summary; stdout=%s", stdout)
	}
	standBytes, err := os.ReadFile(filepath.Join(out, "standing-per-turn.md"))
	if err != nil {
		t.Fatalf("read standing-per-turn.md: %v", err)
	}
	standText := string(standBytes)
	if !strings.Contains(standText, "Confirm greenhouse thermometer reading before sealing vents.") {
		t.Fatalf("standing-per-turn.md missing general hard rule; got:\n%s", standText)
	}
	if !strings.Contains(standText, "Favor direct greenhouse readings over rough estimates during audits.") {
		t.Fatalf("standing-per-turn.md missing unified overview principle; got:\n%s", standText)
	}
	if strings.Contains(standText, "Label warehouse shipping pallets before loading.") {
		t.Fatalf("standing-per-turn.md must exclude domain=work rule under nucleus4k; got:\n%s", standText)
	}
}

func TestNucleus4KExitTracesMatchesServeStandingIDs(t *testing.T) {
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)
	t.Setenv(memsrc.StandingProfileEnv, "")
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	t.Setenv(curate.StandingAutoPromoteEnv, "")

	const today = "2026-12-10"
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = stH.Close() })

	stH.Lock()
	stH.S.ActiveDays = []string{today}
	stH.S.Entries["e-gen-hard"] = &entry.Entry{
		ID: "e-gen-hard", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Text: "Always verify greenhouse latch pins before sunset.", Status: entry.Stable,
		Pinned: true, Origin: entry.SelfReport, Last: today, Count: 4,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/gh-main", Day: today, N: 1,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Verify latch pins before sunset.",
		}},
	}
	stH.S.Entries["e-prin-backing"] = &entry.Entry{
		ID: "e-prin-backing", Facet: entry.Judgement, Grain: entry.Class, Type: "principle",
		Text: "Prefer direct field measurements over rough estimates.", Status: entry.Stable,
		Origin: entry.Behavior, Last: today, Count: 3,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/gh-review", Day: today, N: 1,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Prefer direct measurements.",
		}},
	}
	stH.S.Entries["e-work-rule"] = &entry.Entry{
		ID: "e-work-rule", Facet: entry.Workflow, Grain: entry.Action, Type: "rule",
		Text: "Tag warehouse freight crates before pickup.", Status: entry.Stable,
		Origin: entry.SelfReport, Domain: entry.Work, Last: today, Count: 3,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/warehouse", Day: today, N: 1,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Tag freight crates.",
		}},
	}
	if err := stH.Save(); err != nil {
		stH.Unlock()
		t.Fatalf("stH.Save: %v", err)
	}
	stH.Unlock()

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:p-meta"] = &overview.Pattern{
			ID:           "ov:p-meta",
			Facet:        string(entry.Judgement),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Favor direct physical measurements over secondhand estimates during audits.",
			EvidenceIDs:  []string{"e-prin-backing"},
			ScenesCount:  3,
			SourcesCount: 4,
			UniqueQuotes: 4,
			ActiveWeeks:  []string{"2026-W46", "2026-W47"},
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ovH.Update: %v", err)
	}

	lh, err := ledger.Open(dir)
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	if err := lh.Update(func(s *ledger.State) (bool, error) {
		s.Rules["lr-gen-hard"] = &ledger.LedgerRule{
			ID:             "lr-gen-hard",
			Kind:           ledger.KindRule,
			Scope:          "global",
			Polarity:       ledger.PolarityCheck,
			Text:           "Always log orchard irrigation valve checks before closing.",
			Status:         ledger.StatusHard,
			Origin:         ledger.OriginUserAuthored,
			ConfirmedBy:    "user",
			HardReason:     ledger.HardUserConfirmed,
			EvidenceCount:  3,
			DistinctDays:   []string{today},
			FirstSeen:      today,
			LastEvidenceAt: today,
		}
		return true, nil
	}); err != nil {
		t.Fatalf("lh.Update: %v", err)
	}

	cfg := curate.Defaults()
	cfg.ClaimsRead = curate.ClaimsReadOff
	cfg.StandingProfile = memsrc.StandingProfileNucleus4K

	a := newApp()
	a.dataDir = dir
	a.asOfDay = today
	a.ov = ovH
	a.led = lh
	a.c = &curate.Curator{St: stH, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "en"}
	t.Cleanup(a.Close)

	stH.Lock()
	a.c.Publish()
	stH.Unlock()

	res, _, err := a.memoryPage(memsrc.Params{
		Contribution: memorySourceID,
		Limit:        200,
	})
	if err != nil {
		t.Fatalf("memoryPage nucleus4k: %v", err)
	}
	var pageIDs []string
	for _, e := range res.Entries {
		if e.Standing {
			pageIDs = append(pageIDs, e.ID)
		}
	}
	sort.Strings(pageIDs)

	cands, _ := a.exitTraces(a.c.Live.Snapshot().State)
	traceIDs := make([]string, 0, len(cands))
	for _, c := range cands {
		traceIDs = append(traceIDs, c.ID)
	}
	sort.Strings(traceIDs)

	if len(pageIDs) < 2 {
		t.Fatalf("expected non-empty nucleus4k serve standing set, got %v", pageIDs)
	}
	if slices.Contains(pageIDs, "e-work-rule") {
		t.Fatalf("domain=work entry must not be in nucleus4k standing: %v", pageIDs)
	}
	if !slices.Equal(traceIDs, pageIDs) {
		t.Fatalf("nucleus4k exitTraces standing IDs %v != serve memoryPage standing IDs %v", traceIDs, pageIDs)
	}
}
