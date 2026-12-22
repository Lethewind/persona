package ledger

// Pre-change baseline recording test for internal/ledger (recorded on
// unmodified origin/main before any applicability_merge changes). Pins map.md
// prompt bytes and both offline deterministic compaction and model-supplied
// compact updates. Synthetic English fixtures only, zero real model calls.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type ledgerBaselineRuleSnap struct {
	ID          string     `json:"id"`
	Kind        RuleKind   `json:"kind"`
	Scope       string     `json:"scope"`
	Status      RuleStatus `json:"status"`
	Text        string     `json:"text"`
	CompactText string     `json:"compact_text"`
	Exception   string     `json:"exception,omitempty"`
}

type ledgerMergeBaselineSnapshot struct {
	MapPromptSHA256 string                   `json:"map_prompt_sha256"`
	MapPromptBytes  int                      `json:"map_prompt_bytes"`
	OfflineRules    []ledgerBaselineRuleSnap `json:"offline_rules"`
	ModelRules      []ledgerBaselineRuleSnap `json:"model_rules"`
}

func compareBaselineGolden(t *testing.T, tag, relPath string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(relPath)
	if err != nil {
		t.Fatalf("read golden %s: %v", relPath, err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s baseline mismatch (got %d bytes, want %d bytes)", tag, len(got), len(want))
	}
}

func snapBaselineLedgerRules(s *State) []ledgerBaselineRuleSnap {
	ids := make([]string, 0, len(s.Rules))
	for id := range s.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]ledgerBaselineRuleSnap, 0, len(ids))
	for _, id := range ids {
		r := s.Rules[id]
		out = append(out, ledgerBaselineRuleSnap{
			ID: r.ID, Kind: r.Kind, Scope: r.Scope, Status: r.Status,
			Text: r.Text, CompactText: r.CompactText, Exception: r.Exception,
		})
	}
	return out
}

func TestApplicabilityMergeLedgerBaselineGolden(t *testing.T) {
	fixedNow := func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	sum := sha256.Sum256([]byte(mapPrompt))

	snap := ledgerMergeBaselineSnapshot{
		MapPromptSHA256: hex.EncodeToString(sum[:]),
		MapPromptBytes:  len(mapPrompt),
	}

	// 1. Offline deterministic Map (Model == nil) on a long rule with conditions + exception.
	{
		st := &store.State{Entries: map[string]*entry.Entry{
			"e-long-cond": {
				ID:        "e-long-cond",
				Facet:     entry.Interaction,
				Grain:     entry.Class,
				Type:      "rule",
				Text:      "When preparing schema migrations in ProjectAlpha staging, always generate a dry-run diff and attach rollback notes before execution.",
				Exception: "Skip dry-run only for read-only index stats queries.",
				Status:    entry.Stable,
				Origin:    entry.SelfReport,
				Count:     3,
				First:     "2026-11-10",
				Last:      "2026-12-01",
				Updated:   "2026-12-01T00:00:00Z",
				Scopes:    []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence:  []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/l1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback notes before staging schema migrations unless read-only stats."}},
			},
		}}
		s := NewState()
		if _, err := Map(context.Background(), st, s, MapOptions{Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06"}); err != nil {
			t.Fatalf("offline Map: %v", err)
		}
		snap.OfflineRules = snapBaselineLedgerRules(s)
	}

	// 2. Model-assisted Map returning a compact that strips conditions and another exceeding 80 runes.
	{
		st := &store.State{Entries: map[string]*entry.Entry{}}
		s := NewState()
		s.Rules["lr-cond-1"] = &LedgerRule{
			ID:        "lr-cond-1",
			Kind:      KindRule,
			Scope:     "project:ProjectAlpha",
			Status:    StatusActive,
			Text:      "When modifying shared config files in ProjectAlpha, present a rollback plan first.",
			Exception: "Emergency security patches may apply first and report after.",
			Origin:    OriginUserAuthored,
			FirstSeen: "2026-11-10", LastEvidenceAt: "2026-12-01",
		}
		s.Rules["lr-cond-2"] = &LedgerRule{
			ID:        "lr-cond-2",
			Kind:      KindRule,
			Scope:     "global",
			Status:    StatusActive,
			Text:      "In the shared garden when a neighbor asks for seedlings, hand them over at the gate with labels rather than leaving them on the porch.",
			Exception: "Trays heavier than 2 kg may be left on the cart beside the shed.",
			Origin:    OriginUserAuthored,
			FirstSeen: "2026-11-12", LastEvidenceAt: "2026-12-02",
		}
		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
			out := mapOutput{
				Compacts: []mapCompact{
					{RuleID: "lr-cond-1", CompactText: "Present a rollback plan first."},
					{RuleID: "lr-cond-2", CompactText: "In the shared garden, hand seedlings over at the gate with labels (except >2 kg trays left on the cart by the shed)."},
				},
			}
			b, _ := json.Marshal(out)
			return string(b), nil
		}}
		if _, err := Map(context.Background(), st, s, MapOptions{Model: m, Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06", Force: true}); err != nil {
			t.Fatalf("model Map: %v", err)
		}
		snap.ModelRules = snapBaselineLedgerRules(s)
	}

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	compareBaselineGolden(t, "ledger", filepath.Join("testdata", "applicability_merge_ledger_baseline.json"), got)
}
