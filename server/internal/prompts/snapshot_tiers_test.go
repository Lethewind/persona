package prompts

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestModelProfileSnapshotIncludesConcreteModelAndFallbacks(t *testing.T) {
	prof := &assistantwire.ModelProfile{
		ID:   "balanced",
		Name: "Balanced",
		Tiers: map[string]assistantwire.ModelTier{
			"dev": {
				Launcher: "fast",
				Runtime:  "claude",
				Model:    "claude-sonnet-4-6",
				Effort:   "high",
				Candidates: []assistantwire.TierCandidate{
					{Launcher: "fast", Runtime: "claude", Model: "claude-sonnet-4-6", Effort: "high"},
					{Launcher: "backup", Runtime: "codex", Model: "gpt-5.4", Effort: "medium"},
				},
				Description: "Everyday engineering work",
			},
			"quick": {
				Launcher:    "claude",
				Runtime:     "claude",
				Model:       "claude-haiku-4-5",
				Description: "Quick lookups",
			},
		},
	}

	sp := ModelProfileSnapshot(prof, "balanced", nil)
	if sp == nil || len(sp.Tiers) != 2 {
		t.Fatalf("unexpected SnapshotProfile: %+v", sp)
	}

	// With a lookup tool available, the compact snapshot still surfaces concrete model names, efforts, and fallbacks
	// without including long descriptions.
	sp.Lookup = "model_profiles_list"
	withLookup := RenderSnapshot(Snapshot{
		Now:          time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		Zone:         "UTC",
		ModelProfile: sp,
	})
	for _, want := range []string{
		"dev (claude · claude-sonnet-4-6 · high / codex · gpt-5.4 · medium)",
		"quick (claude · claude-haiku-4-5)",
		"model_profiles_list",
	} {
		if !strings.Contains(withLookup, want) {
			t.Errorf("lookup snapshot missing %q:\n%s", want, withLookup)
		}
	}
	for _, unwanted := range []string{"Everyday engineering work", "Quick lookups"} {
		if strings.Contains(withLookup, unwanted) {
			t.Errorf("lookup snapshot should omit verbose description %q:\n%s", unwanted, withLookup)
		}
	}

	// Without a lookup tool, the detailed snapshot shows concrete model names and fallback models instead of only a count.
	sp.Lookup = ""
	withoutLookup := RenderSnapshot(Snapshot{
		Now:          time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		Zone:         "UTC",
		ModelProfile: sp,
	})
	for _, want := range []string{
		"dev = claude · claude-sonnet-4-6 · high，备选 codex · gpt-5.4 · medium（Everyday engineering work）",
		"quick = claude · claude-haiku-4-5（Quick lookups）",
	} {
		if !strings.Contains(withoutLookup, want) {
			t.Errorf("detailed snapshot missing %q:\n%s", want, withoutLookup)
		}
	}
}

func TestSetRoleCatalogIncludesFallbackModels(t *testing.T) {
	prof := assistantwire.ModelProfile{
		ID:   "roles",
		Name: "Roles",
		Tiers: map[string]assistantwire.ModelTier{
			assistantwire.SuperviseRole: {DisplayName: "System check", Launcher: "claude"},
			"dev": {
				Launcher: "fast",
				Model:    "claude-opus-4-6",
				Effort:   "high",
				Candidates: []assistantwire.TierCandidate{
					{Launcher: "fast", Model: "claude-opus-4-6", Effort: "high"},
					{Launcher: "backup", Runtime: "codex", Model: "gpt-5.4", Effort: "medium"},
					{Launcher: "codex", Runtime: "codex"},
				},
				Description: "Implementation",
			},
			"review": {
				Launcher:    "codex",
				Description: "Independent review",
			},
			"codeinsight": {
				Launcher:    "claude",
				Readonly:    true,
				Description: "Read-only investigation",
			},
			"custom_check": {
				Launcher:     "codex",
				PipelineKind: assistantwire.RolePipelineStageKindVerify,
				Description:  "Explicit verify role",
			},
		},
	}
	snap := Snapshot{
		Now:      time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		Zone:     "UTC",
		Language: "English",
	}
	snap.SetRoleCatalog(prof, "dev")
	rendered := RenderSnapshot(snap)
	if strings.Contains(rendered, "@supervise") {
		t.Fatalf("system role should not be offered for dispatch: %s", rendered)
	}
	for _, want := range []string{
		"@dev (default) · implement · fast · claude-opus-4-6",
		"fallback: backup · codex · gpt-5.4 · medium / codex",
		"@review · review · codex — Independent review",
		"@codeinsight · investigate · claude · read-only — Read-only investigation",
		"@custom_check · verify · codex — Explicit verify role",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("role snapshot missing %q:\n%s", want, rendered)
		}
	}
}
