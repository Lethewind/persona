package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func snapshotDirHashes(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if info.IsDir() {
			out[rel+"/"] = "dir"
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotDirHashes(%s): %v", dir, err)
	}
	return out
}

func TestHardViolationShadowCLIStrictReadOnlyZeroContentAndCore15SeatDiff(t *testing.T) {
	dir := t.TempDir()
	const asOf = "2026-12-12"
	const secretQuote = "UNIQUE_CLI_SHADOW_QUOTE_NEVER_PRINT_8821"
	const secretTitle = "UNIQUE_CLI_SHADOW_TITLE_NEVER_PRINT_8822"
	const secretRuleText = "UNIQUE_CLI_SHADOW_RULE_TEXT_NEVER_PRINT_8823"

	// Build state.json directly on disk (without store.Open) to verify zero mkdir / zero writes.
	st := &store.State{
		Version:    store.Version,
		ActiveDays: []string{"2026-10-01", "2026-10-05", "2026-10-10", asOf},
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-1": {Title: secretTitle, SessionClass: entry.SessionDirectHuman},
		},
		Entries: map[string]*entry.Entry{
			"e-noncorr-1": {
				ID:       "e-noncorr-1",
				Facet:    entry.Interaction,
				Grain:    entry.Action,
				Type:     "rule",
				Text:     "Check orchard crates before transit",
				Rejected: "Skip crate inspection",
				Status:   entry.Stable,
				Origin:   entry.Behavior,
				Evidence: []entry.Evidence{{
					Source:       entry.SrcAssistant,
					Ref:          "chats/orchard-1",
					Day:          "2026-10-01",
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman,
					Quote:        secretQuote,
				}},
			},
			"e-noncorr-2": {
				ID:       "e-noncorr-2",
				Facet:    entry.Interaction,
				Grain:    entry.Action,
				Type:     "rule",
				Text:     "Check orchard crates before transit",
				Rejected: "Skip crate inspection twice",
				Status:   entry.Stable,
				Origin:   entry.Behavior,
				Evidence: []entry.Evidence{{
					Source:       entry.SrcAssistant,
					Ref:          "chats/orchard-2",
					Day:          "2026-10-05",
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman,
					Quote:        "Second synthetic non-correction quote",
				}},
			},
			"e-noncorr-3": {
				ID:       "e-noncorr-3",
				Facet:    entry.Interaction,
				Grain:    entry.Action,
				Type:     "rule",
				Text:     "Check orchard crates before transit",
				Rejected: "Skip crate inspection thrice",
				Status:   entry.Stable,
				Origin:   entry.Behavior,
				Evidence: []entry.Evidence{{
					Source:       entry.SrcAssistant,
					Ref:          "chats/orchard-3",
					Day:          "2026-10-10",
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman,
					Quote:        "Third synthetic non-correction quote",
				}},
			},
		},
	}

	rawState, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), rawState, 0o600); err != nil {
		t.Fatalf("write state.json: %v", err)
	}

	// Build ledger-state.json with 15 anti-misread guardrails saturating the plain top-15 cascade cut,
	// plus 1 extracted violation-only hard rule whose 3 old violations are all non-corrections
	// (so it swaps into core15 under old counts via the 5-seat hard floor, and drops out under
	// correction-only counts!), plus 1 rule with an unresolvable unknown violation ID.
	ls := ledger.NewState()
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("lg-guard-%02d", i)
		ls.Rules[id] = &ledger.LedgerRule{
			ID:                 id,
			Kind:               ledger.KindGuardrail,
			Scope:              "global",
			Status:             ledger.StatusActive,
			Origin:             ledger.OriginSeedConfirmed,
			ConfirmedBy:        "seed",
			GuardrailExempt:    true,
			Text:               fmt.Sprintf("Keep shelf %02d notes concise", i),
			CompactText:        fmt.Sprintf("Keep shelf %02d notes concise", i),
			PermissionPolarity: ledger.PermissionNeutral,
			FirstSeen:          "2026-10-01",
			LastEvidenceAt:     asOf,
		}
	}

	const inflatedHardID = "lr-inflated-hard-seat"
	ls.Rules[inflatedHardID] = &ledger.LedgerRule{
		ID:                 inflatedHardID,
		Kind:               ledger.KindRule,
		Scope:              "global",
		Status:             ledger.StatusHard,
		Origin:             ledger.OriginExtracted,
		HardReason:         ledger.HardViolationPromoted,
		Text:               "Verify crate latch before loading " + secretRuleText,
		CompactText:        "Verify crate latch before loading",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		EvidenceIDs:        []string{"e-noncorr-1", "e-noncorr-2", "e-noncorr-3"},
		EvidenceCount:      3,
		ViolationIDs:       []string{"e-noncorr-1@2026-10-01", "e-noncorr-2@2026-10-05", "e-noncorr-3@2026-10-10"},
		ViolationCount:     3,
		ViolationDays:      []string{"2026-10-01", "2026-10-05", "2026-10-10"},
		ViolationEvents: []ledger.SightingEvent{
			{ID: "e-noncorr-1@2026-10-01", Day: "2026-10-01", Quote: secretQuote},
			{ID: "e-noncorr-2@2026-10-05", Day: "2026-10-05", Quote: "Second crate latch note"},
			{ID: "e-noncorr-3@2026-10-10", Day: "2026-10-10", Quote: "Third crate latch note"},
		},
		RecentViol14d:   0,
		FirstSeen:       "2026-10-01",
		LastEvidenceAt:  "2026-10-10",
		LastViolationAt: "2026-10-10",
	}

	ls.Rules["lr-unknown-upper"] = &ledger.LedgerRule{
		ID:                 "lr-unknown-upper",
		Kind:               ledger.KindRule,
		Scope:              "global",
		Status:             ledger.StatusActive,
		Origin:             ledger.OriginExtracted,
		Text:               "Always verify greenhouse humidity gauges before watering",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		ViolationIDs:       []string{"e-missing-archive@2026-12-09"},
		ViolationCount:     1,
		ViolationDays:      []string{"2026-12-09"},
		ViolationEvents: []ledger.SightingEvent{
			{ID: "e-missing-archive@2026-12-09", Day: "2026-12-09", Quote: secretQuote},
		},
		RecentViol14d:   1,
		FirstSeen:       "2026-12-01",
		LastEvidenceAt:  "2026-12-09",
		LastViolationAt: "2026-12-09",
	}

	rawLedger, err := json.MarshalIndent(ls, "", "  ")
	if err != nil {
		t.Fatalf("marshal ledger: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ledger.File), rawLedger, 0o600); err != nil {
		t.Fatalf("write ledger-state.json: %v", err)
	}

	// Include a read-only cold-tier directory and manifest to verify store.Load
	// leaves cold-tier files completely untouched on disk.
	coldDir := filepath.Join(dir, store.ColdDirName)
	if err := os.MkdirAll(coldDir, 0o700); err != nil {
		t.Fatalf("mkdir cold dir: %v", err)
	}
	rawMan, err := json.MarshalIndent(store.ColdManifest{
		Version:    store.ColdFormatVersion,
		Generation: 1,
		Policy:     store.ColdPolicyName,
	}, "", "  ")
	if err != nil {
		t.Fatalf("marshal cold manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(coldDir, store.ColdManifestName), rawMan, 0o600); err != nil {
		t.Fatalf("write cold manifest: %v", err)
	}

	beforeHashes := snapshotDirHashes(t, dir)

	var buf1 bytes.Buffer
	rep1, err := RunHardViolationShadowCLI(HardViolationShadowCLIOptions{
		StateDir: dir,
		AsOfDay:  asOf,
		JSON:     true,
		Out:      &buf1,
	})
	if err != nil {
		t.Fatalf("RunHardViolationShadowCLI run 1: %v", err)
	}

	var buf2 bytes.Buffer
	_, err = RunHardViolationShadowCLI(HardViolationShadowCLIOptions{
		StateDir: dir,
		AsOfDay:  asOf,
		JSON:     true,
		Out:      &buf2,
	})
	if err != nil {
		t.Fatalf("RunHardViolationShadowCLI run 2: %v", err)
	}

	var bufText bytes.Buffer
	_, err = RunHardViolationShadowCLI(HardViolationShadowCLIOptions{
		StateDir: dir,
		AsOfDay:  asOf,
		JSON:     false,
		Out:      &bufText,
	})
	if err != nil {
		t.Fatalf("RunHardViolationShadowCLI text summary: %v", err)
	}

	afterHashes := snapshotDirHashes(t, dir)
	if len(beforeHashes) != len(afterHashes) {
		t.Fatalf("CLI created or deleted files in state dir:\nbefore=%v\nafter=%v", beforeHashes, afterHashes)
	}
	for k, v := range beforeHashes {
		if afterHashes[k] != v {
			t.Fatalf("CLI modified %s on disk: before=%s after=%s", k, v, afterHashes[k])
		}
	}

	if buf1.String() != buf2.String() {
		t.Fatalf("repeated CLI runs produced unstable output:\nrun1=%s\nrun2=%s", buf1.String(), buf2.String())
	}

	outStr := buf1.String()
	textStr := bufText.String()
	for _, forbidden := range []string{secretQuote, secretTitle, secretRuleText, "Verify crate latch before loading", "Keep shelf 01 notes concise"} {
		if strings.Contains(outStr, forbidden) {
			t.Fatalf("CLI JSON output leaked forbidden content %q:\n%s", forbidden, outStr)
		}
		if strings.Contains(textStr, forbidden) {
			t.Fatalf("CLI text summary leaked forbidden content %q:\n%s", forbidden, textStr)
		}
	}
	for _, wantTok := range []string{"hard-violation-shadow", "core15_selected_seats", "historical_repeat=N/A", "unknown_events_upper_bound"} {
		if !strings.Contains(textStr, wantTok) {
			t.Fatalf("CLI text summary missing %q:\n%s", wantTok, textStr)
		}
	}

	if rep1.QualifiesByOldCount != 1 || rep1.WouldQualifyAfterCorrectionOnly != 0 {
		t.Fatalf("qualification diff = (%d -> %d), want (1 -> 0)", rep1.QualifiesByOldCount, rep1.WouldQualifyAfterCorrectionOnly)
	}
	if !slices.Contains(rep1.SelectedOld, inflatedHardID) {
		t.Fatalf("expected %s to hold a core15 seat under old violation count; selected_old=%v", inflatedHardID, rep1.SelectedOld)
	}
	if slices.Contains(rep1.SelectedNew, inflatedHardID) {
		t.Fatalf("expected %s to lose its core15 seat after correction-only recompute; selected_new=%v", inflatedHardID, rep1.SelectedNew)
	}
	if !slices.Contains(rep1.SelectedDroppedIDs, inflatedHardID) {
		t.Fatalf("expected %s in selected_dropped_ids, got %v", inflatedHardID, rep1.SelectedDroppedIDs)
	}
	if rep1.SelectedProtectedHardOld != 1 || rep1.SelectedProtectedHardNew != 0 {
		t.Fatalf("selected protected hard count = (%d -> %d), want (1 -> 0)", rep1.SelectedProtectedHardOld, rep1.SelectedProtectedHardNew)
	}
	wantUnknowns := []string{"e-missing-archive@2026-12-09"}
	sort.Strings(wantUnknowns)
	if !slices.Equal(rep1.UnknownEventIDs, wantUnknowns) || rep1.UnknownEventCount != 1 {
		t.Fatalf("unknowns = (%d, %v), want (1, %v)", rep1.UnknownEventCount, rep1.UnknownEventIDs, wantUnknowns)
	}
	if rep1.HistoricalRepeatProposalCount != ledger.HistoricalRepeatProposalNA {
		t.Fatalf("HistoricalRepeatProposalCount = %q, want %q", rep1.HistoricalRepeatProposalCount, ledger.HistoricalRepeatProposalNA)
	}
}
