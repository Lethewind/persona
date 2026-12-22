package portrait

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func reworkClaimsIn(p *Portrait, dim string) []PortraitClaim {
	for _, sec := range p.Sections {
		if sec.Dimension == dim {
			return sec.Claims
		}
	}
	return nil
}

// With the switch off, a cognitive-pattern ledger item that carries a source
// space does not hand that space to its portrait claim (the pre-change build
// never copied a ledger item's space).
func TestApplicabilityMergeOffLedgerCognitionCarriesNoOrigin(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	st := &store.State{Entries: map[string]*entry.Entry{}}
	p := Build(st, BuildOptions{
		Now:  time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		Lang: "en",
		LedgerItems: []entry.ResidentLedgerItem{{
			ID: "lg-cog-1", Kind: entry.LedgerKindCognitivePattern, Status: entry.LedgerStatusActive,
			Text:        "Counts the seed packets twice before agreeing to a planting date.",
			OriginSpace: "synth-work", EvidenceCount: 2, LastEvidenceAt: "2026-12-04",
		}},
	})
	claims := reworkClaimsIn(p, entry.PortraitDimCommunicationCognition)
	if len(claims) != 1 {
		t.Fatalf("cognition claims = %+v, want one", claims)
	}
	if claims[0].OriginSpace != "" {
		t.Fatalf("off: ledger cognition claim OriginSpace = %q, want empty", claims[0].OriginSpace)
	}
}

// With the switch off, folding a duplicate claim does not copy the folded
// claim's source space onto the kept claim.
func TestApplicabilityMergeOffDuplicateFoldKeepsOrigin(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	mk := func(id, space, day string, count int) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Persona, Grain: entry.Class, Type: "thinking",
			Text:   "Checks the frost forecast before covering the seedlings.",
			Status: entry.Stable, Origin: entry.SelfReport, OriginSpace: space,
			Count: count, First: day, Last: day,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: day,
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Space: space,
				Quote: "I check the frost forecast before I cover the seedlings.",
			}},
		}
	}
	a := mk("pt-dup-a", "", "2026-12-02", 5)
	b := mk("pt-dup-b", "synth-work", "2026-12-01", 1)
	st := &store.State{Entries: map[string]*entry.Entry{a.ID: a, b.ID: b}}
	p := Build(st, BuildOptions{Now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), Lang: "en"})
	var found *PortraitClaim
	for _, sec := range p.Sections {
		for i := range sec.Claims {
			for _, id := range sec.Claims[i].EvidenceIDs {
				if id == a.ID {
					found = &sec.Claims[i]
				}
			}
		}
	}
	if found == nil {
		t.Fatal("no claim built from the duplicate pair")
	}
	if found.OriginSpace != "" {
		t.Fatalf("off: folded duplicate claim OriginSpace = %q, want empty", found.OriginSpace)
	}
}
