package portrait

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestLedgerSyncPreservesCompactTextSentenceClipsAndExportsLedgerRef(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	lr := entry.ResidentLedgerItem{
		ID:              "lg-bakery-canon-01",
		Kind:            entry.LedgerKindGuardrail,
		Scope:           "global",
		Text:            "Never confuse experimental weekend sourdough notes with standing bakery oven schedules",
		CompactText:     "Weekend sourdough notes are not bakery schedules",
		Status:          entry.LedgerStatusActive,
		Origin:          "extracted",
		GuardrailExempt: true,
		CoveredIDs:      []string{"i-bakery-ev-01"},
		Subjects:        []string{"bakery", "sourdough"},
		LastEvidenceAt:  "2026-12-15",
	}

	cl, _, _, ok := claimFromLedgerItemWithOrigin(st, lr, "en", false)
	if !ok {
		t.Fatal("claimFromLedgerItemWithOrigin returned ok=false")
	}
	if cl.Text != lr.CompactText {
		t.Fatalf("synced claim text = %q, want stable compact text %q", cl.Text, lr.CompactText)
	}
	if cl.LedgerRef != lr.ID {
		t.Fatalf("synced claim LedgerRef = %q, want %q", cl.LedgerRef, lr.ID)
	}

	// Long cognitive pattern without CompactText clips on a sentence boundary instead of mid-sentence.
	longRule := entry.ResidentLedgerItem{
		ID:             "lg-bakery-cog-long-01",
		Kind:           entry.LedgerKindCognitivePattern,
		Scope:          "global",
		Text:           "Always verify ambient kitchen humidity before mixing rye starter batches. Record flour hydration percentages on every proofing card for seasonal comparison. Never skip overnight cold fermentation when testing heirloom wheat varieties from the northern mill.",
		Status:         entry.LedgerStatusActive,
		Origin:         "extracted",
		CoveredIDs:     []string{"i-bakery-cog-01"},
		LastEvidenceAt: "2026-12-15",
	}
	longCl, _, _, ok := claimFromLedgerItemWithOrigin(st, longRule, "en", false)
	if !ok {
		t.Fatal("claimFromLedgerItemWithOrigin(long) returned ok=false")
	}
	if utf8.RuneCountInString(longCl.Text) > 180 || !strings.HasSuffix(longCl.Text, ".") {
		t.Fatalf("long synced claim should clip cleanly on sentence boundary: %q (runes=%d)", longCl.Text, utf8.RuneCountInString(longCl.Text))
	}

	pt := &Portrait{
		Version:     CurrentVersion,
		GeneratedAt: "2026-12-15T00:00:00Z",
		DataThrough: "2026-12-15",
		Sections: []DimensionSection{{
			Dimension: entry.PortraitDimGuardrails,
			Group:     GroupGuardrails,
			Claims:    []PortraitClaim{cl},
		}},
	}
	view := pt.ExportView()
	if len(view.Claims) != 1 {
		t.Fatalf("ExportView claims len = %d, want 1", len(view.Claims))
	}
	if view.Claims[0].Text != lr.CompactText {
		t.Fatalf("ExportView claim text = %q, want %q", view.Claims[0].Text, lr.CompactText)
	}
	if view.Claims[0].LedgerRef != lr.ID {
		t.Fatalf("ExportView claim LedgerRef = %q, want %q", view.Claims[0].LedgerRef, lr.ID)
	}
}
