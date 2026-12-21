package uiplacementsadapt

// Regression tests for recursive protected-undo pre-image nesting.
//
// Capturing the whole current row as the new marker's `previous` image means the second grouped adoption stores the
// first marker (and its own pre-image) inside the new one; every later adoption layers another full snapshot. The
// record then grows quadratically and eventually exceeds the 256 KiB JSON record cap. The fix strips the top-level
// `protected_undo` member from the captured image, so the marker is always a single flat pre-image and never nests.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// puNestEntries builds a recommendation whose global header offers `rounds` distinct adoptable entries, so each
// consecutive adoption changes the layout and rebinds the marker.
func puNestRecommendation(t puTB, rounds int) assistantwire.UIPlacementRecommendation {
	t.Helper()
	entries := []assistantwire.UIPlacementEntry{
		{ID: "core/conversation.tasks", Binding: &assistantwire.UIPlacementBinding{Group: "work", Hosts: []string{"web", "ios"}}, Visibility: assistantwire.UIPlacementVisibilityMore},
		{ID: "core/conversation.find", Binding: &assistantwire.UIPlacementBinding{Group: "tools", Hosts: []string{"web", "ios"}}, Visibility: assistantwire.UIPlacementVisibilityMore},
	}
	for i := 0; i < rounds; i++ {
		entries = append(entries, assistantwire.UIPlacementEntry{
			ID:         assistantwire.UIPlacementID(fmt.Sprintf("module/nest/open-%02d", i)),
			Binding:    &assistantwire.UIPlacementBinding{Group: "tools", Hosts: []string{"web", "ios"}},
			Visibility: assistantwire.UIPlacementVisibilityPinned,
		})
	}
	limit := rounds + 2
	return assistantwire.UIPlacementRecommendation{
		Digest: "nesting-recommendation",
		Baseline: []assistantwire.UIPlacementBucket{{
			Scope: "global", RegionID: "core/conversation.header",
			Entries: entries, Limit: &limit, Variant: "dense",
		}},
	}
}

func puNestAdoptionPatch(revision, entryID string) assistantwire.UIPlacementPatch {
	return assistantwire.UIPlacementPatch{
		Owner:    arOwnerRef,
		Revision: assistantwire.UIPlacementRevision(revision),
		Operations: []assistantwire.UIPlacementOp{{
			Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
			Revision:             assistantwire.UIPlacementRevision(revision),
			RecommendationDigest: "nesting-recommendation",
			Confirmed: []assistantwire.UIPlacementConfirmation{{
				Target: assistantwire.UIPlacementTarget{Scope: "global", RegionID: "core/conversation.header", ID: assistantwire.UIPlacementID(entryID)},
				Leaf:   assistantwire.UIPlacementLeafBinding,
			}},
		}},
	}
}

// puProtectedUndoCount counts every occurrence of the protected-undo key in the serialized row. A flat record has
// exactly one; a recursively nested record has one per adoption layer.
func puProtectedUndoCount(stored []byte) int {
	return bytes.Count(stored, []byte(`"`+protectedUndoKey+`"`))
}

// puAssertFlatMarker verifies the record carries exactly one top-level marker whose pre-image contains no marker of
// its own.
func puAssertFlatMarker(t puTB, stored []byte) {
	t.Helper()
	if got := puProtectedUndoCount(stored); got != 1 {
		t.Fatalf("protected_undo key count = %d, want exactly 1 (no nested snapshots)", got)
	}
	row := puDecode(t, stored)
	marker, ok := row[protectedUndoKey].(map[string]any)
	if !ok {
		t.Fatalf("missing top-level protected_undo marker: %s", stored)
	}
	previous, ok := marker["previous"].(map[string]any)
	if !ok {
		t.Fatalf("marker previous is not an object: %T", marker["previous"])
	}
	if _, nested := previous[protectedUndoKey]; nested {
		t.Fatalf("marker previous still nests a protected_undo snapshot: %s", stored)
	}
}

// TestProtectedUndoRepeatedAdoptionsStayFlat is the deterministic regression: twelve consecutive grouped adoptions
// must leave a single flat marker, a bounded record, and a restorable pre-image.
func TestProtectedUndoRepeatedAdoptionsStayFlat(t *testing.T) {
	const rounds = 12
	rec := puNestRecommendation(t, rounds)
	seed := puJSON(t, puSeedMap(t))
	current := Record{Stored: seed}
	currentRev := "layout-a"

	var last Record
	for i := 0; i < rounds; i++ {
		nextRev := fmt.Sprintf("layout-%02d", i+1)
		patch := puNestAdoptionPatch(currentRev, fmt.Sprintf("module/nest/open-%02d", i))
		result, err := Patch(current, rec, patch, assistantwire.UIPlacementRevision(nextRev))
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if result.Rejection != nil {
			t.Fatalf("round %d rejected: %+v", i, result.Rejection)
		}
		puAssertFlatMarker(t, result.Stored)
		current = result
		currentRev = nextRev
		last = result
	}

	// The record must stay far below the 256 KiB JSON record cap from docs/protocol/protocol.md.
	const recordCap = 256 * 1024
	if len(last.Stored) >= recordCap {
		t.Fatalf("record size %d breached the %d byte cap after %d rounds", len(last.Stored), recordCap, rounds)
	}
	// The undo image is one extra copy of the current layout, not a chain: total stays within a small multiple of the
	// marker-stripped layout size plus wrapper slack.
	layoutOnly, err := stripProtectedUndo(last.Stored)
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Stored) > 3*len(layoutOnly)+4096 {
		t.Fatalf("record %d bytes is more than 3x layout %d + slack; nesting likely returned",
			len(last.Stored), len(layoutOnly))
	}

	// The final undo still restores the row immediately before the last adoption and consumes the marker.
	undo := puUndoPatch(currentRev)
	undone, err := Patch(last, rec, undo, "layout-final")
	if err != nil {
		t.Fatal(err)
	}
	if undone.Rejection != nil {
		t.Fatalf("final undo rejected: %+v", undone.Rejection)
	}
	if puProtectedUndoCount(undone.Stored) != 0 {
		t.Fatal("undo did not consume the marker")
	}
}

// TestRapidProtectedUndoRepeatedAdoptionsBounded varies the number of consecutive adoptions and an unknown top-level
// member. The marker must stay flat (never nested) and the record must remain a constant-factor copy of the layout,
// i.e. its protected-undo overhead does not accumulate with the round count.
func TestRapidProtectedUndoRepeatedAdoptionsBounded(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rounds := rapid.IntRange(2, 14).Draw(t, "rounds")
		rec := puNestRecommendation(t, rounds)
		seedMap := puSeedMap(t)
		seedMap["future_nest"] = rapid.StringMatching(`[a-z0-9-]{4,12}`).Draw(t, "futureNest")
		seed := puJSON(t, seedMap)

		current := Record{Stored: seed}
		currentRev := "layout-a"
		for i := 0; i < rounds; i++ {
			nextRev := fmt.Sprintf("layout-%02d", i+1)
			patch := puNestAdoptionPatch(currentRev, fmt.Sprintf("module/nest/open-%02d", i))
			result, err := Patch(current, rec, patch, assistantwire.UIPlacementRevision(nextRev))
			if err != nil {
				t.Fatalf("round %d: %v", i, err)
			}
			if result.Rejection != nil {
				t.Fatalf("round %d rejected: %+v", i, result.Rejection)
			}
			puAssertFlatMarker(t, result.Stored)

			// Every round's record is at most a small constant multiple of its own marker-free layout. A nested chain
			// makes this ratio grow with the round count.
			layoutOnly, err := stripProtectedUndo(result.Stored)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Stored) > 3*len(layoutOnly)+4096 {
				t.Fatalf("round %d: record %d > 3x layout %d + slack (rounds=%d)",
					i, len(result.Stored), len(layoutOnly), rounds)
			}

			// Unknown top-level members survive the strip/capture path.
			var row map[string]json.RawMessage
			if err := json.Unmarshal(result.Stored, &row); err != nil {
				t.Fatal(err)
			}
			if _, ok := row["future_nest"]; !ok {
				t.Fatal("unknown top-level member lost after repeated adoptions")
			}

			current = result
			currentRev = nextRev
		}
	})
}
