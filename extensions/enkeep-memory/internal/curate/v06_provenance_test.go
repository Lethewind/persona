package curate

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Synthetic neutral English fixtures only.

// ObservedSceneTypes and ObservedUserWeeks persist monotonically on Entry across >60 sightings
// (bypassing maxEvidence=60 FIFO trimming) and survive v2 EventPatch replay losslessly.
func TestObservedProvenanceSurvivesMaxEvidenceTrimAndReplay(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.St.Lock()

	text := "Verify primary logs before summarizing task results"
	// Early sighting 1 (week W41, decision_card) will be evicted from the 60-line Evidence slice.
	id := c.Observe(&entry.Entry{
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   text,
		Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAsk,
			Ref:    "asks/early-card-1",
			Day:    "2026-10-05", // 2026-W41
			N:      1,
			Role:   "user",
			Quote:  "Always check primary logs first",
		}},
	}, "run-0")

	// Sighting 2 (week W42, human_session) will also be evicted after 65 later sightings.
	c.Observe(&entry.Entry{
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   text,
		Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAgent,
			Ref:          "agents/early-human-2",
			Day:          "2026-10-14", // 2026-W42
			N:            1,
			SessionClass: entry.SessionDirectHuman,
			Role:         "user",
			Quote:        "Inspect source logs before concluding",
		}},
	}, "run-1")

	// Add 65 later sightings all in assistant_chat / week W46 so Evidence is trimmed to 60 lines.
	for i := 0; i < 65; i++ {
		c.Observe(&entry.Entry{
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Type:   "correction",
			Text:   text,
			Origin: entry.Behavior,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant,
				Ref:    fmt.Sprintf("chats/persona-%03d", i),
				Day:    "2026-11-10", // 2026-W46
				N:      i + 1,
				Role:   "user",
				Quote:  "Verify logs first",
			}},
		}, fmt.Sprintf("run-%d", i+2))
	}

	e := c.St.S.Entries[id]
	if e == nil {
		t.Fatal("missing observed entry")
	}
	if len(e.Evidence) != maxEvidence {
		t.Fatalf("len(Evidence) = %d, want maxEvidence=%d", len(e.Evidence), maxEvidence)
	}
	for _, wantScene := range []string{entry.SceneAssistantChat, entry.SceneDecisionCard, entry.SceneHumanSession} {
		if !slices.Contains(e.ObservedSceneTypes, wantScene) {
			t.Fatalf("ObservedSceneTypes lost %q after 60-line trim: %v", wantScene, e.ObservedSceneTypes)
		}
	}
	for _, wantWeek := range []string{"2026-W41", "2026-W42", "2026-W46"} {
		if !slices.Contains(e.ObservedUserWeeks, wantWeek) {
			t.Fatalf("ObservedUserWeeks lost %q after 60-line trim: %v", wantWeek, e.ObservedUserWeeks)
		}
	}

	if err := c.St.FlushEvents(); err != nil {
		c.St.Unlock()
		t.Fatalf("FlushEvents failed: %v", err)
	}
	evs, err := c.St.Events()
	c.St.Unlock()
	if err != nil {
		t.Fatalf("Events failed: %v", err)
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatalf("ReplayEntries failed: %v", err)
	}
	re := replayed[id]
	if re == nil {
		t.Fatal("replayed entry missing")
	}
	if !slices.Equal(re.ObservedSceneTypes, e.ObservedSceneTypes) || !slices.Equal(re.ObservedUserWeeks, e.ObservedUserWeeks) {
		t.Fatalf("ReplayEntries provenance mismatch: got scenes=%v weeks=%v, want scenes=%v weeks=%v",
			re.ObservedSceneTypes, re.ObservedUserWeeks, e.ObservedSceneTypes, e.ObservedUserWeeks)
	}
}
