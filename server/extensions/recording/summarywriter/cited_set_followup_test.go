package summarywriter

import (
	"testing"

	minutesalgo "github.com/nwverse/persona/server/extensions/recording/minutesalgo"
)

func TestCitedSetIncludesOpenAndOverviewArtifacts(t *testing.T) {
	m := &minutesalgo.Minutes{
		Open: []minutesalgo.BuiltItem{{Artifact: 1}},
		Overview: &minutesalgo.Overview{
			Conclusions: []minutesalgo.CardConclusion{{Artifact: 2}},
			Groups: []minutesalgo.CardGroup{{
				Topics: []minutesalgo.CardTopic{{
					Bullets: []minutesalgo.CardBullet{{Artifact: 3}},
				}},
			}},
		},
	}
	sources := []minutesalgo.ReferenceSource{{N: 1}, {N: 2}, {N: 3}, {N: 4}}
	refs := minutesalgo.BuildReferences(sources, citedSet(m))
	for _, ref := range refs {
		want := ref.N != 4
		if ref.Cited != want {
			t.Errorf("reference %d cited = %v, want %v", ref.N, ref.Cited, want)
		}
	}
}
