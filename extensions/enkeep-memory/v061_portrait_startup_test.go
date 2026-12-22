package main

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
)

// All fixtures are synthetic, neutral English placeholders.

// The service's start-up path (seed a missing portrait, then the snapshot publish's deterministic light refresh),
// run twice as two hot swaps, keeps an existing model portrait: mode, confirmed claims, guardrails and bio.
func TestV061StartupAndHotSwapKeepModelPortrait(t *testing.T) {
	dir := pr7WriteStateDir(t)
	pt := portrait.New("en")
	pt.Mode = portrait.ModeModel
	pt.GeneratedAt = "2026-11-29T03:30:00Z"
	pt.BasisHash = "model-basis-earlier-version"
	pt.BioOverview = "A synthetic gardener profile polished by a model pass."
	claim := func(dim, id, text string) portrait.PortraitClaim {
		return portrait.PortraitClaim{ID: id, Dimension: dim, Text: text, Status: entry.PortraitStatusConfirmed,
			SourceKind: portrait.SourceSelfStatement, Confidence: portrait.ConfidenceHigh,
			EvidenceIDs: []string{"e-" + id}, UpdatedAt: "2026-11-20T00:00:00Z"}
	}
	for i := range pt.Sections {
		switch pt.Sections[i].Dimension {
		case entry.PortraitDimGuardrails:
			pt.Sections[i].Claims = []portrait.PortraitClaim{
				claim(entry.PortraitDimGuardrails, "pc-g1", "Do not read leaf frost as pest damage"),
				claim(entry.PortraitDimGuardrails, "pc-g2", "Do not read bare branches as dead wood"),
			}
		case entry.PortraitDimValuesBeliefs:
			pt.Sections[i].Summary = "Polished values summary."
			pt.Sections[i].Claims = []portrait.PortraitClaim{claim(entry.PortraitDimValuesBeliefs, "pc-v1", "Prefers mulch before planting")}
		}
	}
	pt.Normalize()
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatal(err)
	}
	before := *pt

	if err := portraitRefreshCmd([]string{"-state", dir, "-lang", "en", "-times", "2", "-promote-mode", "active"}); err != nil {
		t.Fatal(err)
	}
	got, err := portrait.LoadExisting(dir)
	if err != nil || got == nil {
		t.Fatalf("load: %v", err)
	}
	if got.Mode != portrait.ModeModel {
		t.Fatalf("start-up downgraded portrait.json to %q", got.Mode)
	}
	if got.ConfirmedCount < before.ConfirmedCount || got.GuardrailCount < before.GuardrailCount {
		t.Fatalf("confirmed %d -> %d, guardrails %d -> %d", before.ConfirmedCount, got.ConfirmedCount,
			before.GuardrailCount, got.GuardrailCount)
	}
	if got.BioOverview != before.BioOverview {
		t.Fatalf("bio_overview lost: %q", got.BioOverview)
	}
	for _, id := range []string{"pc-g1", "pc-g2", "pc-v1"} {
		if cl, ok := got.FindClaim(id); !ok || cl.Status != entry.PortraitStatusConfirmed {
			t.Fatalf("confirmed claim %s lost on start-up", id)
		}
	}
}
