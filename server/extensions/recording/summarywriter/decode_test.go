package summarywriter

import (
	"testing"

	"github.com/nwverse/persona/server/extensions/recording/minutesalgo"
)

func TestDecodeMinutesAnswerPreservesConclusionPhotoAndArtifactCitations(t *testing.T) {
	raw := []byte(`{
		"title": "Design Review",
		"headline": "Architecture finalized",
		"conclusions": [
			{"text": "Whiteboard layout approved", "photo": "P2", "artifact": "M1"},
			{"text": "RFC metrics adopted", "artifact": 1}
		],
		"topics": [
			{
				"title": "Architecture",
				"points": [{"text": "Reviewed diagram", "photo": "P2"}]
			}
		]
	}`)

	ans, err := decodeMinutesAnswer(raw)
	if err != nil {
		t.Fatalf("decodeMinutesAnswer: %v", err)
	}
	if len(ans.Conclusions) != 2 {
		t.Fatalf("conclusions len = %d, want 2", len(ans.Conclusions))
	}
	if ans.Conclusions[0].Citation.Photo != 2 || ans.Conclusions[0].Citation.Artifact != 1 {
		t.Fatalf("conclusion[0] citation = %+v, want Photo=2 Artifact=1", ans.Conclusions[0].Citation)
	}
	if ans.Conclusions[1].Citation.Artifact != 1 {
		t.Fatalf("conclusion[1] citation = %+v, want Artifact=1", ans.Conclusions[1].Citation)
	}

	ov, reason := minutesalgo.BuildOverview(
		ans,
		[]minutesalgo.PlacedPoint{{Text: "Reviewed diagram", At: 20, Photo: 2, Topic: 0}},
		nil,
		map[int]float64{1: 10},
		map[int]float64{2: 20},
		map[int]float64{1: 30},
		"Design Review",
	)
	if ov == nil {
		t.Fatalf("BuildOverview returned nil: %s", reason)
	}
	if len(ov.Conclusions) != 2 {
		t.Fatalf("overview conclusions = %+v, want 2", ov.Conclusions)
	}
	if ov.Conclusions[0].Photo != 2 || ov.Conclusions[0].Artifact != 1 {
		t.Fatalf("overview conclusion[0] = %+v, want Photo=2 Artifact=1", ov.Conclusions[0])
	}
	if ov.Conclusions[1].Artifact != 1 {
		t.Fatalf("overview conclusion[1] = %+v, want Artifact=1", ov.Conclusions[1])
	}
}

func TestDecodeMinutesAnswerLenientOptionalFields(t *testing.T) {
	t.Run("non-array conclusions and debates do not fail answer", func(t *testing.T) {
		raw := []byte(`{
			"title": "Sync",
			"conclusions": {},
			"debates": "none",
			"topics": [{"title": "Status", "points": [{"text": "On track", "line": 1}]}]
		}`)
		ans, err := decodeMinutesAnswer(raw)
		if err != nil {
			t.Fatalf("decodeMinutesAnswer failed on non-array optional fields: %v", err)
		}
		if len(ans.Conclusions) != 0 || len(ans.Debates) != 0 || len(ans.Topics) != 1 {
			t.Fatalf("unexpected decoded answer: %+v", ans)
		}
	})

	t.Run("malformed entries in conclusions debates and topic metadata are tolerated", func(t *testing.T) {
		raw := []byte(`{
			"title": "Launch Prep",
			"conclusions": [
				"not-an-object",
				{"text": 42, "line": 1},
				{"text": "Ship Friday", "line": "L1"}
			],
			"topics": [
				{
					"title": "Launch",
					"group": 5,
					"icon": true,
					"points": [{"text": "Checklist complete", "line": 1}],
					"decisions": [{"text": "Freeze Tuesday", "line": 2}]
				}
			],
			"debates": [
				"not-an-object",
				{
					"question": "Cache TTL?",
					"topic": 123,
					"status": "settled",
					"positions": [
						"skip",
						{
							"stance": "Short TTL",
							"line": 1,
							"who": 99,
							"holder": "S1",
							"also": ["skip", {"line": "L2", "holder": "S2"}]
						}
					],
					"outcome": "not-an-object"
				}
			]
		}`)
		ans, err := decodeMinutesAnswer(raw)
		if err != nil {
			t.Fatalf("decodeMinutesAnswer: %v", err)
		}
		if len(ans.Conclusions) != 2 || ans.Conclusions[1].Text != "Ship Friday" || ans.Conclusions[1].Citation.Line != 1 {
			t.Fatalf("conclusions = %+v", ans.Conclusions)
		}
		if len(ans.Topics) != 1 || ans.Topics[0].Title != "Launch" || ans.Topics[0].Group != "" || ans.Topics[0].Icon != "" {
			t.Fatalf("topics = %+v", ans.Topics)
		}
		if len(ans.Topics[0].Points) != 1 || len(ans.Topics[0].Decisions) != 1 {
			t.Fatalf("topic points/decisions dropped: %+v", ans.Topics[0])
		}
		if len(ans.Debates) != 1 {
			t.Fatalf("debates = %+v, want 1", ans.Debates)
		}
		d := ans.Debates[0]
		if d.Question != "Cache TTL?" || d.Topic != "" || d.Outcome != nil {
			t.Fatalf("debate = %+v", d)
		}
		if len(d.Positions) != 1 || d.Positions[0].Stance != "Short TTL" || d.Positions[0].Who != "" {
			t.Fatalf("debate positions = %+v", d.Positions)
		}
		if len(d.Positions[0].Also) != 1 || d.Positions[0].Also[0].Line != 2 || d.Positions[0].Also[0].Holder != "S2" {
			t.Fatalf("debate also = %+v", d.Positions[0].Also)
		}
	})
}
