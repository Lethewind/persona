package ledger

// Extended pre-change baseline recording test for internal/ledger (recorded on
// unmodified origin/main). Pins non-empty offline deterministic compaction
// (both clipped full-text and compactPolesText), the actual System prompt sent
// to the model in default mode, and model-assisted merges + compacts. Synthetic
// English fixtures only, zero real model calls.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type ledgerExtraBaselineSnapshot struct {
	SentSystemPromptSHA256 string                   `json:"sent_system_prompt_sha256"`
	SentSystemPromptBytes  int                      `json:"sent_system_prompt_bytes"`
	OfflineRules           []ledgerBaselineRuleSnap `json:"offline_rules"`
	ModelMergeRules        []ledgerBaselineRuleSnap `json:"model_merge_rules"`
}

func compareExtraLedgerGolden(t *testing.T, tag, relPath string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(relPath)
	if err != nil {
		t.Fatalf("read golden %s: %v", relPath, err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s baseline mismatch (got %d bytes, want %d bytes)", tag, len(got), len(want))
	}
}

func TestApplicabilityMergeLedgerExtraBaselineGolden(t *testing.T) {
	fixedNow := func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	var snap ledgerExtraBaselineSnapshot

	// 1. Non-empty offline deterministic compaction (Model == nil) over active rules lacking CompactText.
	{
		s := NewState()
		s.Rules["lr-off-long"] = &LedgerRule{
			ID:             "lr-off-long",
			Kind:           KindRule,
			Scope:          "project:ProjectAlpha",
			Status:         StatusActive,
			Text:           "When preparing schema migrations in ProjectAlpha staging, always generate a dry-run diff and attach rollback notes before execution.",
			Exception:      "Skip dry-run only for read-only index stats queries.",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-10",
			LastEvidenceAt: "2026-12-01",
		}
		s.Rules["lr-off-poles"] = &LedgerRule{
			ID:        "lr-off-poles",
			Kind:      KindRule,
			Scope:     "global",
			Status:    StatusActive,
			Text:      "Execute routine checks automatically, but ask before publishing release tags.",
			Exception: "Emergency security fixes may apply immediately and report afterward.",
			Poles: []Pole{
				{When: "routine checks", Choice: "execute directly"},
				{When: "release tags", Choice: "ask first"},
			},
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-12",
			LastEvidenceAt: "2026-12-02",
		}
		if _, err := Map(context.Background(), &store.State{}, s, MapOptions{
			Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06",
		}); err != nil {
			t.Fatalf("offline Map: %v", err)
		}
		snap.OfflineRules = snapBaselineLedgerRules(s)
		if len(snap.OfflineRules) != 2 || snap.OfflineRules[0].CompactText == "" || snap.OfflineRules[1].CompactText == "" {
			t.Fatalf("expected 2 non-empty offline compacted rules, got %+v", snap.OfflineRules)
		}
	}

	// 2. Capture actual System prompt sent to model in default mode + model semantic merge & compact.
	{
		s := NewState()
		s.Rules["lr-m1"] = &LedgerRule{
			ID:             "lr-m1",
			Kind:           KindRule,
			Scope:          "project:ProjectAlpha",
			Status:         StatusActive,
			Text:           "When modifying shared config files in ProjectAlpha, present a rollback plan first.",
			Exception:      "Emergency security patches may apply first and report after.",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-10",
			LastEvidenceAt: "2026-12-01",
		}
		s.Rules["lr-m2"] = &LedgerRule{
			ID:             "lr-m2",
			Kind:           KindRule,
			Scope:          "project:ProjectBeta",
			Status:         StatusActive,
			Text:           "Before editing staging settings in ProjectBeta, present rollback instructions.",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-12",
			LastEvidenceAt: "2026-12-02",
		}
		var sentSystem string
		m := &rawMapModel{fn: func(_ context.Context, _ int, r model.Request, _ mapInput) (string, error) {
			sentSystem = r.System
			out := mapOutput{
				Merges: []mapMerge{{
					KeepID:      "lr-m1",
					DropIDs:     []string{"lr-m2"},
					Text:        "Present a rollback plan before modifying config files.",
					CompactText: "Present rollback plan before config edits.",
					Reason:      "synthetic baseline merge",
				}},
			}
			b, _ := json.Marshal(out)
			return string(b), nil
		}}
		if _, err := Map(context.Background(), &store.State{}, s, MapOptions{
			Model: m, Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06", Force: true,
		}); err != nil {
			t.Fatalf("model Map: %v", err)
		}
		if sentSystem == "" {
			t.Fatal("model stub was not called; expected captured System prompt")
		}
		sum := sha256.Sum256([]byte(sentSystem))
		snap.SentSystemPromptSHA256 = hex.EncodeToString(sum[:])
		snap.SentSystemPromptBytes = len(sentSystem)
		snap.ModelMergeRules = snapBaselineLedgerRules(s)
	}

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	compareExtraLedgerGolden(t, "LEDGER_EXTRA", filepath.Join("testdata", "applicability_merge_ledger_extra_baseline.json"), got)
}
