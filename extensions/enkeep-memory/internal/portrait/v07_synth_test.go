package portrait

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// A claim the overview handed over (v0.7, SourceOverviewSynth) survives a rebuild that does not derive it.
// Synthetic, neutral English fixture with zero personal data.
func TestBuild_CarriesOverviewSynthClaims(t *testing.T) {
	existing := New("en")
	existing.DataThrough = "2026-12-01"
	sec, _ := existing.Section(entry.PortraitDimIdentityStage)
	cl := PortraitClaim{ID: ClaimID(entry.PortraitDimIdentityStage, "Keeps the south greenhouse seed catalog"),
		Dimension: entry.PortraitDimIdentityStage, Text: "Keeps the south greenhouse seed catalog", Status: entry.PortraitStatusConfirmed,
		SourceKind: SourceOverviewSynth, Confidence: ConfidenceHigh, EvidenceIDs: []string{"i-pf"}, UpdatedAt: "2026-11-23"}
	sec.Claims = append(sec.Claims, cl)
	// The claim's backing entry has a direct user line, so the mandatory quote gate keeps it confirmed.
	st := &store.State{Entries: map[string]*entry.Entry{"i-pf": {ID: "i-pf", Facet: entry.Persona, Grain: entry.Class,
		Text: "Keeps the south greenhouse seed catalog", Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-1", Day: "2026-11-20", Role: "user",
			Quote: "I mostly keep the south greenhouse seed catalog"}}}}}
	rebuilt := Build(st, BuildOptions{
		Now: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), Lang: "en", DataThrough: "2026-12-01", Existing: existing})
	got, _ := rebuilt.Section(entry.PortraitDimIdentityStage)
	for _, c := range got.Claims {
		if c.ID == cl.ID && c.SourceKind == SourceOverviewSynth && c.Status == entry.PortraitStatusConfirmed {
			return
		}
	}
	t.Fatalf("overview_synth claim lost on rebuild: %+v", got.Claims)
}
