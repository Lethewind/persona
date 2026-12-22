package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSessionBackfillCLIDryRunApplyZeroContentAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	secretQuote := "UNIQUE_SYNTHETIC_QUOTE_MUST_NEVER_APPEAR_IN_CLI_OUTPUT"
	secretTitle := "UNIQUE_SYNTHETIC_TITLE_MUST_NEVER_APPEAR_IN_CLI_OUTPUT"

	stStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stStore.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/ses-auto": {
			Title:        secretTitle,
			ByPersona:    true,
			SessionClass: entry.SessionDirectHuman, // legacy mislabel
		},
	}
	stStore.S.Entries = map[string]*entry.Entry{
		"e-1": {
			ID:                 "e-1",
			Facet:              entry.Interaction,
			Grain:              entry.Action,
			Status:             entry.Stable,
			ObservedUserWeeks:  []string{"2026-W49", "2026-W50"},
			ObservedSceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
			Evidence: []entry.Evidence{
				{
					Source:       entry.SrcAgent,
					Ref:          "agents/host-a/ses-auto",
					Day:          "2026-12-02",
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman,
					Quote:        secretQuote,
				},
				{
					Source:       entry.SrcAssistant,
					Ref:          "chats/c1",
					Day:          "2026-12-09",
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman,
					Quote:        "Genuine human preference line",
				},
			},
		},
	}
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-1"] = &ledger.LedgerRule{
		ID:                 "lr-1",
		Kind:               ledger.KindRule,
		Scope:              "global",
		Status:             ledger.StatusActive,
		Text:               "Keep migrations idempotent",
		EvidenceIDs:        []string{"e-1"},
		HydratedWeeks:      []string{"2026-W49", "2026-W50"},
		HydratedSceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
		PromotionBasis: &ledger.PromotionBasis{
			ISOWeeks:   2,
			SceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
			Method:     "2w2s_relaxed",
		},
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	evBefore, err := json.Marshal(stStore.S.Entries["e-1"].Evidence)
	if err != nil {
		t.Fatal(err)
	}
	stateRawBefore, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run: zero disk writes and zero quote/title content in output.
	var dryBuf bytes.Buffer
	dryRep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:            dir,
		DryRun:              true,
		RecomputeProvenance: true,
		JSON:                true,
		Out:                 &dryBuf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dryRep.Backfill.Updated != 1 || dryRep.Backfill.CorrectedFromValid != 1 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	if strings.Contains(dryBuf.String(), secretQuote) || strings.Contains(dryBuf.String(), secretTitle) {
		t.Fatalf("dry-run CLI output leaked quote or title: %s", dryBuf.String())
	}
	stateRawAfterDry, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stateRawBefore, stateRawAfterDry) {
		t.Fatalf("dry-run modified state.json on disk")
	}

	// 2. Apply: updates SeenSessions + provenance caches, never mutates Evidence, zero quote/title output.
	var applyBuf bytes.Buffer
	applyRep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:            dir,
		DryRun:              false,
		RecomputeProvenance: true,
		JSON:                false,
		Out:                 &applyBuf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(applyBuf.String(), secretQuote) || strings.Contains(applyBuf.String(), secretTitle) {
		t.Fatalf("apply CLI output leaked quote or title: %s", applyBuf.String())
	}
	if applyRep.Backfill.Updated != 1 || applyRep.StoreCache == nil || applyRep.Ledger == nil {
		t.Fatalf("unexpected apply report: %+v", applyRep)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.S.SeenSessions["host-a/ses-auto"].SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("reopened SessionClass = %q, want dispatched_task", reopened.S.SeenSessions["host-a/ses-auto"].SessionClass)
	}
	if !slices.Equal(reopened.S.Entries["e-1"].ObservedUserWeeks, []string{"2026-W50"}) {
		t.Fatalf("reopened ObservedUserWeeks = %v, want [2026-W50]", reopened.S.Entries["e-1"].ObservedUserWeeks)
	}
	evAfter, err := json.Marshal(reopened.S.Entries["e-1"].Evidence)
	if err != nil {
		t.Fatal(err)
	}
	if string(evBefore) != string(evAfter) {
		t.Fatalf("CLI backfill mutated Entry.Evidence:\nbefore=%s\nafter=%s", evBefore, evAfter)
	}

	lsAfter, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(lsAfter.Rules["lr-1"].HydratedWeeks, []string{"2026-W50"}) {
		t.Fatalf("reopened ledger HydratedWeeks = %v, want [2026-W50]", lsAfter.Rules["lr-1"].HydratedWeeks)
	}

	// 3. Re-running apply is strictly idempotent (zero updates, caches skipped).
	var rerunBuf bytes.Buffer
	rerunRep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:            dir,
		DryRun:              false,
		RecomputeProvenance: true,
		Out:                 &rerunBuf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rerunRep.Backfill.Updated != 0 || !rerunRep.StoreCache.Skipped || !rerunRep.Ledger.Skipped {
		t.Fatalf("second CLI apply was not idempotent: %+v", rerunRep)
	}
}

func TestSessionBackfillCLIDryRunStrictReadOnlyNoRawDir(t *testing.T) {
	dir := t.TempDir()
	st := &store.State{
		Version: store.Version,
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDirectHuman,
			},
		},
		Entries: map[string]*entry.Entry{},
	}
	rawBytes, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(statePath, rawBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	hashBefore := sha256.Sum256(rawBytes)
	entriesBefore, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesBefore) != 1 || entriesBefore[0].Name() != "state.json" {
		t.Fatalf("unexpected initial directory entries: %v", entriesBefore)
	}

	var out bytes.Buffer
	rep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:            dir,
		DryRun:              true,
		RecomputeProvenance: true,
		JSON:                true,
		Out:                 &out,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if rep.Backfill.Updated != 1 {
		t.Fatalf("dry-run Updated = %d, want 1", rep.Backfill.Updated)
	}

	entriesAfter, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	namesAfter := make([]string, 0, len(entriesAfter))
	for _, de := range entriesAfter {
		namesAfter = append(namesAfter, de.Name())
	}
	if !slices.Equal(namesAfter, []string{"state.json"}) {
		t.Fatalf("dry-run created unexpected files/directories (e.g. raw/): got %v, want [state.json]", namesAfter)
	}
	rawAfter, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(rawAfter) != hashBefore {
		t.Fatalf("dry-run altered state.json content hash")
	}
}
