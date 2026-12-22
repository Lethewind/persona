package portrait

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are synthetic, neutral English placeholders.

func v061State() *store.State {
	return &store.State{Entries: map[string]*entry.Entry{
		"g-1": {
			ID: "g-1", Facet: entry.Persona, Grain: entry.Class, Type: "guardrail",
			Text: "Do not read curled leaves as thirst", Status: entry.Stable, Count: 3, Last: "2026-11-28",
			Origin: entry.SelfReport, GuardrailExempt: true,
		},
		"val-1": {
			ID: "val-1", Facet: entry.Persona, Grain: entry.Class, Type: "values",
			Text: "Values sturdy raised beds over quick harvests", Status: entry.Stable, Count: 3,
			Kinds: []string{"S1", "S8"}, Last: "2026-11-27", Origin: entry.Behavior,
		},
	}}
}

func v061Claim(dim, id, text string) PortraitClaim {
	return PortraitClaim{ID: id, Dimension: dim, Text: text, Status: entry.PortraitStatusConfirmed,
		SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh, EvidenceIDs: []string{"e-" + id},
		UpdatedAt: "2026-11-20T00:00:00Z"}
}

// v061ModelPortrait writes a model-polished portrait.json whose confirmed claims and guardrails were produced by an
// earlier pass and are not all re-derivable from today's state, as after a version upgrade.
func v061ModelPortrait(t *testing.T, dir string) *Portrait {
	t.Helper()
	p := New("en")
	p.Mode = ModeModel
	p.GeneratedAt = "2026-11-29T03:30:00Z"
	p.BasisHash = "model-basis-w48"
	p.BioOverview = "A synth role holder who tends sturdy raised beds and handwritten seed labels."
	for i := range p.Sections {
		sec := &p.Sections[i]
		switch sec.Dimension {
		case entry.PortraitDimGuardrails:
			sec.Claims = []PortraitClaim{
				v061Claim(sec.Dimension, "pc-g1", "Do not read pale seedlings as blight"),
				v061Claim(sec.Dimension, "pc-g2", "Do not read bare branches as a dead tree"),
				v061Claim(sec.Dimension, "pc-g3", "Do not read late-spring frost as ruin"),
			}
		case entry.PortraitDimValuesBeliefs:
			sec.Summary = "Polished: favours sturdy raised beds and open seed swaps."
			sec.Claims = []PortraitClaim{
				v061Claim(sec.Dimension, "pc-v1", "Prefers open seed swaps with neighbors"),
				v061Claim(sec.Dimension, "pc-v2", "Prefers soil tests before planting"),
			}
		case entry.PortraitDimIdentityStage:
			sec.Summary = "Polished: keeps the orchard rota."
			sec.Claims = []PortraitClaim{v061Claim(sec.Dimension, "pc-i1", "Holds a synth role")}
		}
	}
	p.Normalize()
	if err := Save(dir, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func v061AssertNoDowngrade(t *testing.T, step string, before, got *Portrait) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: nil portrait", step)
	}
	if got.Mode != ModeModel {
		t.Fatalf("%s: mode downgraded to %q", step, got.Mode)
	}
	if got.ConfirmedCount < before.ConfirmedCount || got.GuardrailCount < before.GuardrailCount {
		t.Fatalf("%s: confirmed %d -> %d, guardrails %d -> %d", step, before.ConfirmedCount, got.ConfirmedCount,
			before.GuardrailCount, got.GuardrailCount)
	}
	if got.BioOverview != before.BioOverview {
		t.Fatalf("%s: bio_overview lost: %q", step, got.BioOverview)
	}
	for _, id := range []string{"pc-g1", "pc-g2", "pc-g3", "pc-v1", "pc-v2", "pc-i1"} {
		cl, ok := got.FindClaim(id)
		if !ok || cl.Status != entry.PortraitStatusConfirmed {
			t.Fatalf("%s: model-era confirmed claim %s dropped (found=%v status=%q)", step, id, ok, cl.Status)
		}
	}
	sec, _ := got.Section(entry.PortraitDimValuesBeliefs)
	if sec.Summary != "Polished: favours sturdy raised beds and open seed swaps." {
		t.Fatalf("%s: polished summary lost: %q", step, sec.Summary)
	}
}

func TestV061RefreshNeverDowngradesModelPortrait(t *testing.T) {
	dir := t.TempDir()
	before := v061ModelPortrait(t, dir)
	st := v061State()
	now := func() time.Time { return time.Date(2026, 12, 2, 13, 51, 31, 0, time.UTC) }
	light := RefreshOptions{Lang: "en", Now: now, SkipModel: true}

	// Start-up / hot swap: the deterministic basis differs from the model's basis hash.
	p1, err := Refresh(context.Background(), st, dir, light)
	if err != nil {
		t.Fatal(err)
	}
	v061AssertNoDowngrade(t, "start-up light refresh", before, p1)
	if p1.BasisHash != before.BasisHash || p1.DeterministicBasisHash == "" {
		t.Fatalf("model basis hash must stay for the next model refresh: basis=%q det=%q", p1.BasisHash, p1.DeterministicBasisHash)
	}
	onDisk, err := LoadExisting(dir)
	if err != nil || onDisk == nil || onDisk.Mode != ModeModel || onDisk.ConfirmedCount < before.ConfirmedCount {
		t.Fatalf("portrait.json on disk was downgraded: %+v err=%v", onDisk, err)
	}

	// Second hot swap on the same basis: the file is left as it is.
	stat1, _ := os.Stat(filepath.Join(dir, FileName))
	p2, err := Refresh(context.Background(), st, dir, RefreshOptions{Lang: "en", Now: func() time.Time { return now().Add(time.Hour) }, SkipModel: true})
	if err != nil {
		t.Fatal(err)
	}
	v061AssertNoDowngrade(t, "second hot swap", before, p2)
	if p2.GeneratedAt != p1.GeneratedAt {
		t.Fatalf("second light refresh on an unchanged basis rewrote the portrait: %s -> %s", p1.GeneratedAt, p2.GeneratedAt)
	}
	stat2, _ := os.Stat(filepath.Join(dir, FileName))
	if !stat1.ModTime().Equal(stat2.ModTime()) {
		t.Fatal("second light refresh rewrote portrait.json")
	}

	// A ledger / state change moves the basis hash again: still no downgrade, new claims merge in.
	st.Entries["val-2"] = &entry.Entry{
		ID: "val-2", Facet: entry.Persona, Grain: entry.Class, Type: "values",
		Text: "Prefers small staggered sowings", Status: entry.Stable, Count: 3,
		Kinds: []string{"S1", "S8"}, Last: "2026-11-30", Origin: entry.Behavior,
	}
	p3, err := Refresh(context.Background(), st, dir, light)
	if err != nil {
		t.Fatal(err)
	}
	v061AssertNoDowngrade(t, "basis change", before, p3)
	if p3.ConfirmedCount < p1.ConfirmedCount {
		t.Fatalf("basis change lost confirmed claims: %d -> %d", p1.ConfirmedCount, p3.ConfirmedCount)
	}

	// An owner's forced deterministic refresh and a failed model pass do not downgrade either.
	p4, err := Refresh(context.Background(), st, dir, RefreshOptions{Lang: "en", Now: now, SkipModel: true, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	v061AssertNoDowngrade(t, "forced light refresh", before, p4)
	fm := &seqModel{errs: []error{errors.New("model offline"), errors.New("model offline")}}
	p5, err := Refresh(context.Background(), st, dir, RefreshOptions{Lang: "en", Now: now, Model: fm, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	v061AssertNoDowngrade(t, "failed model pass", before, p5)
}

// The owner's rejection still wins: a model-era claim rejected since is not carried back.
func TestV061PreserveModelHonoursRejection(t *testing.T) {
	dir := t.TempDir()
	v061ModelPortrait(t, dir)
	p, err := LoadExisting(dir)
	if err != nil || p == nil {
		t.Fatal(err)
	}
	if !p.RejectClaim("pc-v2", "2026-12-01T00:00:00Z") {
		t.Fatal("RejectClaim failed")
	}
	if err := Save(dir, p); err != nil {
		t.Fatal(err)
	}
	got, err := Refresh(context.Background(), v061State(), dir, RefreshOptions{Lang: "en", SkipModel: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != ModeModel {
		t.Fatalf("mode = %q", got.Mode)
	}
	if cl, ok := got.FindClaim("pc-v2"); ok && cl.Status != entry.PortraitStatusRejected {
		t.Fatalf("rejected model-era claim came back as %q", cl.Status)
	}
	for _, cl := range got.ExportView().Claims {
		if cl.ID == "pc-v2" {
			t.Fatal("rejected claim leaked into the export view")
		}
	}
}

// An unreadable portrait.json is never replaced by a deterministic build.
func TestV061RefreshKeepsUnreadablePortrait(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Refresh(context.Background(), v061State(), dir, RefreshOptions{Lang: "en", SkipModel: true}); err == nil {
		t.Fatal("expected an error for an unreadable portrait.json")
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "{not json" {
		t.Fatal("unreadable portrait.json was overwritten")
	}
	if !Exists(dir) {
		t.Fatal("Exists must report the unreadable file")
	}
}
