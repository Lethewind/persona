package botguard

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"pgregory.net/rapid"
	"testing"
)

func TestRapidHandbackNeverRevivesAnOldCard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		held := capabilitywire.FirstTenure()
		var cards []*botcard.CardAction
		for i := 0; i < 12; i++ {
			if rapid.Bool().Draw(rt, "handover and return") {
				held.Generation += 2
			}
			raw := rapid.SampledFrom([]string{`{"action":{"value":{"a":"ok"}}}`, `{"action":{"value":{"_menu":"1"},"option":"a=ok"}}`}).Draw(rt, "kind")
			a := new(botcard.CardAction)
			if err := json.Unmarshal([]byte(MarkCard(raw, held)), a); err != nil {
				rt.Fatal(err)
			}
			if !CurrentCard(a, held) {
				rt.Fatalf("fresh card rejected at %v", held)
			}
			for _, old := range cards {
				if CurrentCard(old, held) {
					rt.Fatal("old card revived")
				}
			}
			held.Owner = capabilitywire.OwnerExtension
			if CurrentCard(a, held) {
				rt.Fatal("inactive owner accepted")
			}
			held.Owner = capabilitywire.OwnerBuiltin
			held.Generation += 2
			cards = append(cards, a)
		}
	})
}
