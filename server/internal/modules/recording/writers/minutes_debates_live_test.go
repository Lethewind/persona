package writers

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/modules/recording/writers/writerstest"
)

// TestMinutesDebatesScenariosAreWellFormed runs without a model: verifies every scenario has unique names,
// the split scenario actually splits into 2 parts with side A in part 1 and side B in part 2,
// and each scenario's checker accepts a valid fake answer and rejects a wrong fake answer.
func TestMinutesDebatesScenariosAreWellFormed(t *testing.T) {
	wantNames := []string{"clear", "settled", "restated", "ordinary", "split"}
	if len(writerstest.DebateScenarios) != len(wantNames) {
		t.Fatalf("got %d scenarios, want %d", len(writerstest.DebateScenarios), len(wantNames))
	}
	byName := map[string]writerstest.DebateScenario{}
	for i, sc := range writerstest.DebateScenarios {
		if sc.Name != wantNames[i] {
			t.Errorf("scenario %d = %q, want %q", i, sc.Name, wantNames[i])
		}
		if len(sc.Lines) < 5 || sc.Check == nil {
			t.Errorf("scenario %s incomplete", sc.Name)
		}
		byName[sc.Name] = sc
	}

	// Verify split actually produces 2 chunks with line 2 (At 10) in chunk 0 and line 9 (At 80) in chunk 1.
	sp := byName["split"]
	var ml []minutesLine
	for i, text := range sp.Lines {
		ml = append(ml, minutesLine{N: i + 1, At: float64(i * 10), Text: text})
	}
	chunks, partial := chunkLines(ml, sp.PartRunes, sp.PartRunes, minutesMaxChunks)
	if partial || len(chunks) != 2 {
		t.Fatalf("split chunks = %d (partial=%v), want 2", len(chunks), partial)
	}
	inChunk := func(c []minutesLine, n int) bool {
		return slices.ContainsFunc(c, func(l minutesLine) bool { return l.N == n })
	}
	if !inChunk(chunks[0], 2) || inChunk(chunks[0], 9) || inChunk(chunks[1], 2) || !inChunk(chunks[1], 9) {
		t.Fatalf("split lines not separated across parts: chunk0=%v chunk1=%v", chunks[0], chunks[1])
	}

	// Verify each checker passes on a valid Minutes and fails on a broken Minutes.
	idx0 := 0
	for _, tc := range []struct {
		name       string
		good, bad  *Minutes
		goodMerges int
		badMerges  int
	}{
		{
			name: "clear",
			good: &Minutes{Debates: []MinutesDebate{{
				Question: "Digest default?", Status: DebateOpen, At: 40,
				Positions: []MinutesDebatePosition{{Stance: "On", At: 40, Who: "Ada"}, {Stance: "Off", At: 50, Who: "Bo"}},
			}}},
			bad: &Minutes{Debates: []MinutesDebate{{
				Question: "Digest default?", Status: DebateSettled, At: 40,
				Positions: []MinutesDebatePosition{{Stance: "On", At: 40}, {Stance: "Off", At: 50}},
				Outcome:   &MinutesDebateOutcome{Text: "On", At: 60},
			}}},
		},
		{
			name: "settled",
			good: &Minutes{
				Decisions: []MinutesPoint{{Text: "Per item", At: 60}},
				Debates: []MinutesDebate{{
					Question: "Export cap?", Status: DebateSettled, At: 20,
					Positions: []MinutesDebatePosition{{Stance: "Per item", At: 20}, {Stance: "Per recording", At: 30}},
					Outcome:   &MinutesDebateOutcome{Text: "Per item", At: 60, Decision: &idx0},
				}},
			},
			bad: &Minutes{
				Decisions: []MinutesPoint{{Text: "Per item", At: 60}},
				Debates: []MinutesDebate{{
					Question: "Export cap?", Status: DebateSettled, At: 20,
					Positions: []MinutesDebatePosition{{Stance: "Per item", At: 20}, {Stance: "Per recording", At: 30}},
					Outcome:   &MinutesDebateOutcome{Text: "Per item", At: 60}, // unlinked
				}},
			},
		},
		{
			name: "restated",
			good: &Minutes{Debates: []MinutesDebate{{
				Question: "Log retention?", Status: DebateOpen, At: 30,
				Positions: []MinutesDebatePosition{{Stance: "7 days", At: 30}, {Stance: "30 days", At: 40}},
			}}},
			bad: &Minutes{Debates: []MinutesDebate{{
				Question: "Log retention?", Status: DebateOpen, At: 40,
				Positions: []MinutesDebatePosition{{Stance: "7 days", At: 50}, {Stance: "30 days", At: 40}}, // cited restatement line 50
			}}},
		},
		{
			name: "ordinary",
			good: &Minutes{},
			bad: &Minutes{Debates: []MinutesDebate{{
				Question: "Fake debate", Status: DebateOpen, At: 10,
				Positions: []MinutesDebatePosition{{Stance: "A", At: 10}, {Stance: "B", At: 20}},
			}}},
		},
		{
			name:       "split",
			goodMerges: 1,
			good: &Minutes{Debates: []MinutesDebate{{
				Question: "Backup format?", Status: DebateOpen, At: 10,
				Positions: []MinutesDebatePosition{{Stance: "Zip", At: 10}, {Stance: "Folders", At: 80}},
			}}},
			badMerges: 1,
			bad: &Minutes{Debates: []MinutesDebate{{
				Question: "Backup format?", Status: DebateOpen, At: 80,
				Positions: []MinutesDebatePosition{{Stance: "Zip", At: 80}, {Stance: "Folders", At: 90}},
			}}},
		},
	} {
		sc := byName[tc.name]
		if miss := sc.Check(tc.good, tc.goodMerges); miss != "" {
			t.Errorf("%s: valid answer rejected: %s", tc.name, miss)
		}
		if miss := sc.Check(tc.bad, tc.badMerges); miss == "" {
			t.Errorf("%s: invalid answer accepted", tc.name)
		}
	}
}
