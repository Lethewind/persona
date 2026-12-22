package portrait

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// An ENKEEP_APPLICABILITY_MERGE=on in the environment builds the portrait as
// shadow: guardrail source spaces are cleared as off clears them, and a save
// appends the shadow snapshot. A build given the on constant keeps on.
func TestApplicabilityMergeEnvOnBuildsAsShadow(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	st := &store.State{Entries: map[string]*entry.Entry{
		"pe-guard-1": {
			ID: "pe-guard-1", Facet: entry.Persona, Grain: entry.Class, Type: "boundary",
			Text:            "Do not bring the compost schedule into seed swap meetings.",
			Status:          entry.Stable,
			Origin:          entry.SelfReport,
			GuardrailExempt: true,
			OriginSpace:     "synth-life",
			Count:           2,
			First:           "2026-11-10",
			Last:            "2026-12-01",
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/pe-1", Day: "2026-12-01",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
				Space: "synth-life",
				Quote: "Keep the compost schedule out of seed swap meetings.",
			}},
		},
	}}
	ledgerItems := []entry.ResidentLedgerItem{{
		ID: "lg-synth-env", Kind: entry.LedgerKindGuardrail, Status: entry.LedgerStatusActive,
		Text: "Keep pruning reminders out of harvest reviews.", GuardrailExempt: true,
		OriginSpace: "synth-life", EvidenceCount: 2, LastEvidenceAt: "2026-12-04",
		CoveredIDs: []string{"pe-guard-1"},
	}}
	build := func(mode string) *Portrait {
		return Build(st, BuildOptions{Now: fixedNow, Lang: "en", DataThrough: "2026-12-06",
			LedgerItems: ledgerItems, ApplicabilityMerge: mode})
	}
	originOf := func(p *Portrait) string {
		sec, ok := p.Section(entry.PortraitDimGuardrails)
		if !ok || len(sec.Claims) != 1 {
			t.Fatalf("expected 1 guardrail claim, got %+v", sec)
		}
		return sec.Claims[0].OriginSpace
	}

	t.Setenv(ApplicabilityMergeEnv, "")
	if got := originOf(build(ApplicabilityMergeOn)); got != "synth-life" {
		t.Fatalf("the on constant must keep the guardrail source space, got %q", got)
	}

	t.Setenv(ApplicabilityMergeEnv, ApplicabilityMergeOn)
	folded := EnvOnFoldedToShadow()
	if got := originOf(build("")); got != "" {
		t.Fatalf("an environment on must build as shadow (source space cleared), got %q", got)
	}
	if EnvOnFoldedToShadow() <= folded {
		t.Fatal("an environment on run as shadow was not counted")
	}
	dir := t.TempDir()
	p, err := Refresh(context.Background(), st, dir, RefreshOptions{Now: func() time.Time { return fixedNow },
		Lang: "en", DataThrough: "2026-12-06", LedgerItems: ledgerItems, SkipModel: true})
	if err != nil {
		t.Fatalf("Refresh under an environment on: %v", err)
	}
	if p.PreserveGuardrailOrigin || originOf(p) != "" {
		t.Fatalf("Refresh under an environment on kept the source space: %+v", p)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ShadowFile))
	if err != nil {
		t.Fatalf("no portrait shadow snapshot under an environment on: %v", err)
	}
	if n := len(strings.Split(strings.TrimSpace(string(raw)), "\n")); n != 1 {
		t.Fatalf("want one shadow snapshot line, got %d", n)
	}
}
