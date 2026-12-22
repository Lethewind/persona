package portrait

// Pre-change baseline recording test for internal/portrait (recorded on
// unmodified origin/main before any applicability_merge changes). Pins Build,
// Normalize, and ExportView behavior including guardrail OriginSpace handling.
// Synthetic English fixtures only, zero real model calls.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type portraitMergeBaselineSnapshot struct {
	Sections   []DimensionSection       `json:"sections"`
	ExportView entry.PortraitExportView `json:"export_view"`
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

func TestApplicabilityMergePortraitBaselineGolden(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"pt-guard-1": {
				ID: "pt-guard-1", Facet: entry.Persona, Grain: entry.Class, Type: "boundary",
				Text:            "Do not bring the compost schedule into seed swap meetings.",
				Status:          entry.Stable,
				Origin:          entry.SelfReport,
				GuardrailExempt: true,
				OriginSpace:     "synth-life",
				Count:           2,
				First:           "2026-11-10",
				Last:            "2026-12-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/pt-1", Day: "2026-12-01",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
					Space: "synth-life",
					Quote: "Keep the compost schedule out of seed swap meetings.",
				}},
			},
			"pt-gen-1": {
				ID: "pt-gen-1", Facet: entry.Persona, Grain: entry.Class, Type: "thinking",
				Text:   "Weighs the evidence of a test row before planting the whole bed.",
				Status: entry.Stable, Origin: entry.SelfReport,
				Count: 2, First: "2026-11-12", Last: "2026-12-02",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/pt-2", Day: "2026-12-02",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
					Quote: "Always verify the test row before planting the whole bed.",
				}},
			},
			"pt-sens-1": {
				ID: "pt-sens-1", Facet: entry.Persona, Grain: entry.Class, Type: "health",
				Text:        "Maintains a consistent evening sleep schedule.",
				Status:      entry.Stable,
				Origin:      entry.Behavior,
				OriginSpace: "synth-health",
				Categories:  []entry.Category{{Name: entry.CatHealth, By: entry.ByUser}},
				Count:       2,
				First:       "2026-11-15",
				Last:        "2026-12-03",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/pt-3", Day: "2026-12-03",
					Who: entry.WhoSelf, Role: "user", Space: "synth-health",
					Quote: "I keep a fixed evening sleep schedule.",
				}},
			},
		},
	}

	ledgerItems := []entry.ResidentLedgerItem{{
		ID: "lg-synth-1", Kind: entry.LedgerKindGuardrail, Status: entry.LedgerStatusActive,
		Text: "Keep pruning reminders out of harvest reviews.", GuardrailExempt: true,
		OriginSpace: "synth-life", EvidenceCount: 2, LastEvidenceAt: "2026-12-04",
		CoveredIDs: []string{"pt-guard-1"},
	}}

	p := Build(st, BuildOptions{
		Now:         fixedNow,
		Lang:        "en",
		DataThrough: "2026-12-06",
		LedgerItems: ledgerItems,
	})
	p.Normalize()

	snap := portraitMergeBaselineSnapshot{
		Sections:   p.Sections,
		ExportView: p.ExportView(),
	}

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	compareBaselineGolden(t, "portrait", filepath.Join("testdata", "applicability_merge_portrait_baseline.json"), got)
}
