package uiplacementsadapt

// Property tests for the server-protected single-step grouped-adoption undo.
//
// The world is the same legal grouped adoption the named write fixture pins: a global header whose recommendation
// offers a newly adoptable entry. Each check varies the unknown members (which the preserving row must carry through
// adoption and restore) and the divergence scenario, then asserts:
//
//   - the adoption commits one marker bound to the exact pre-image bytes and the committed revision;
//   - the projection is gated on revision equality and never leaks the pre-image;
//   - the undo restores the pre-image semantically and byte-preserves unknown members, mints a fresh revision and
//     consumes the marker;
//   - any revision divergence, a missing marker or a replay is fail-closed revision_conflict + reread with no write;
//   - an ordinary edit from an old client that ignores the marker produces the same layout with or without a marker.
//
// No time-based coordination is involved, so the tests need no sleep.

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// puTB is the subset of the testing surface both *testing.T and *rapid.T satisfy.
type puTB interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

const puOwnerJSON = `{"kind":"hub_public","hub_scope":"example-hub","manager_id":"layout-manager"}`

// puRecommendation is the canonical current recommendation used by the wire/write fixtures: the global header offers
// module/voice/open with a tools binding and pinned visibility.
const puRecommendationJSON = `{
  "digest":"current-recommendation",
  "baseline":[{
    "scope":"global","region_id":"core/conversation.header",
    "entries":[
      {"id":"core/conversation.tasks","binding":{"group":"work","hosts":["web","ios"]},"visibility":"more"},
      {"id":"core/conversation.find","binding":{"group":"tools","hosts":["web","ios"]},"visibility":"more"},
      {"id":"module/voice/open","binding":{"group":"tools","hosts":["web","ios"]},"visibility":"pinned"}
    ],
    "limit":3,"variant":"dense"
  }],
  "variant_choices":[{"scope":"global","region_id":"core/conversation.header","variants":["standard","padded"]}]
}`

func puRecommendation(t puTB) assistantwire.UIPlacementRecommendation {
	t.Helper()
	var rec assistantwire.UIPlacementRecommendation
	if err := json.Unmarshal([]byte(puRecommendationJSON), &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func puAdoptionPatch(revision string) assistantwire.UIPlacementPatch {
	return assistantwire.UIPlacementPatch{
		Owner:    arOwnerRef,
		Revision: assistantwire.UIPlacementRevision(revision),
		Operations: []assistantwire.UIPlacementOp{{
			Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
			Revision:             assistantwire.UIPlacementRevision(revision),
			RecommendationDigest: "current-recommendation",
			Confirmed: []assistantwire.UIPlacementConfirmation{{
				Target: assistantwire.UIPlacementTarget{Scope: "global", RegionID: "core/conversation.header", ID: "module/voice/open"},
				Leaf:   assistantwire.UIPlacementLeafBinding,
			}},
		}},
	}
}

func puUndoPatch(revision string) assistantwire.UIPlacementPatch {
	return assistantwire.UIPlacementPatch{
		Owner:      arOwnerRef,
		Revision:   assistantwire.UIPlacementRevision(revision),
		Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: assistantwire.UIPlacementRevision(revision)}},
	}
}

// puSeedMap is the pre-adoption row with declared fields. Unknown members are injected by the caller so the property
// can vary them.
func puSeedMap(t puTB) map[string]any {
	t.Helper()
	raw := `{
      "owner":` + puOwnerJSON + `,
      "revision":"layout-a",
      "baseline":[{
        "scope":"global","region_id":"core/conversation.header",
        "entries":[
          {"id":"core/conversation.tasks","binding":{"group":"work","hosts":["web","ios"]},"visibility":"pinned"},
          {"id":"core/conversation.find","binding":{"group":"tools","hosts":["web","ios"]},"visibility":"more"}
        ],
        "limit":2,"variant":"standard"
      }],
      "overrides":[{"scope":"global","region_id":"core/conversation.header","variant":"padded"}]
    }`
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatal(err)
	}
	return row
}

// puWithUnknown injects randomized undeclared members at every JSON depth the preserving layer must carry.
func puWithUnknown(t *rapid.T, row map[string]any) map[string]any {
	t.Helper()
	row["future_top"] = rapid.StringMatching(`[a-z0-9-]{3,10}`).Draw(t, "futureTop")
	row["future_count"] = rapid.IntRange(1, 999).Draw(t, "futureCount")
	baseline := row["baseline"].([]any)
	bucket := baseline[0].(map[string]any)
	bucket["future_bucket"] = rapid.StringMatching(`[a-z-]{3,10}`).Draw(t, "futureBucket")
	entries := bucket["entries"].([]any)
	tasks := entries[0].(map[string]any)
	tasks["future_entry"] = rapid.StringMatching(`[a-z-]{3,10}`).Draw(t, "futureEntry")
	binding := tasks["binding"].(map[string]any)
	binding["future_binding"] = rapid.Bool().Draw(t, "futureBinding")
	return row
}

func puJSON(t puTB, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func puDecode(t puTB, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatal(err)
	}
	row, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("row is not an object: %T", value)
	}
	return row
}

func puMarker(t puTB, stored []byte) map[string]any {
	t.Helper()
	row := puDecode(t, stored)
	marker, ok := row["protected_undo"].(map[string]any)
	if !ok {
		t.Fatalf("stored row has no protected_undo marker: %s", stored)
	}
	return marker
}

// puAssertUnknownSurvives checks every injected undeclared member still has its value after a transformation.
func puAssertUnknownSurvives(t puTB, row map[string]any, want map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(row["future_top"], want["future_top"]) ||
		!reflect.DeepEqual(row["future_count"], want["future_count"]) {
		t.Fatalf("top-level unknown members lost: got %v/%v want %v/%v",
			row["future_top"], row["future_count"], want["future_top"], want["future_count"])
	}
	bucket := row["baseline"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(bucket["future_bucket"], want["future_bucket"]) {
		t.Fatalf("bucket unknown member lost: got %v want %v", bucket["future_bucket"], want["future_bucket"])
	}
	entries := bucket["entries"].([]any)
	tasks := entries[0].(map[string]any)
	if !reflect.DeepEqual(tasks["future_entry"], want["future_entry"]) {
		t.Fatalf("entry unknown member lost: got %v want %v", tasks["future_entry"], want["future_entry"])
	}
	binding := tasks["binding"].(map[string]any)
	if !reflect.DeepEqual(binding["future_binding"], want["future_binding"]) {
		t.Fatalf("binding unknown member lost: got %v want %v", binding["future_binding"], want["future_binding"])
	}
}

// TestRapidProtectedUndoAdoptionBindsExactPreImage checks the marker binding and projection gate on random unknown rows.
func TestRapidProtectedUndoAdoptionBindsExactPreImage(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rec := puRecommendation(t)
		seedMap := puWithUnknown(t, puSeedMap(t))
		seed := puJSON(t, seedMap)
		seedDecoded := puDecode(t, seed)
		wantUnknown := map[string]any{
			"future_top":     seedDecoded["future_top"],
			"future_count":   seedDecoded["future_count"],
			"future_bucket":  seedDecoded["baseline"].([]any)[0].(map[string]any)["future_bucket"],
			"future_entry":   seedDecoded["baseline"].([]any)[0].(map[string]any)["entries"].([]any)[0].(map[string]any)["future_entry"],
			"future_binding": seedDecoded["baseline"].([]any)[0].(map[string]any)["entries"].([]any)[0].(map[string]any)["binding"].(map[string]any)["future_binding"],
		}

		adopted, err := Patch(Record{Stored: seed}, rec, puAdoptionPatch("layout-a"), "layout-b")
		if err != nil {
			t.Fatal(err)
		}
		if adopted.Rejection != nil {
			t.Fatalf("legal adoption rejected: %+v", adopted.Rejection)
		}
		if adopted.Stored == nil || adopted.Receipt == nil {
			t.Fatal("adoption returned no stored row or receipt")
		}

		// The marker binds the exact prior bytes and the post-commit revision.
		marker := puMarker(t, adopted.Stored)
		if marker["committed_revision"] != "layout-b" {
			t.Fatalf("committed_revision = %v", marker["committed_revision"])
		}
		prev := puDecode(t, puJSON(t, marker["previous"]))
		if !reflect.DeepEqual(prev, seedDecoded) {
			t.Fatal("marker previous image is not the exact pre-adoption row")
		}
		if scopes, _ := marker["scopes"].([]any); len(scopes) != 1 || scopes[0] != "global" {
			t.Fatalf("marker scopes = %v, want [global]", marker["scopes"])
		}

		// The receipt projection is present at the matching revision and carries only summary fields.
		if adopted.Receipt.ProtectedUndo == nil {
			t.Fatal("receipt missing protected_undo while revision matches")
		}
		if adopted.Receipt.ProtectedUndo.Revision != "layout-b" || len(adopted.Receipt.ProtectedUndo.Scopes) != 1 {
			t.Fatalf("bad receipt projection: %+v", adopted.Receipt.ProtectedUndo)
		}
		projected := ProtectedUndoProjection(mustDecodeRow(t, adopted.Stored))
		if projected == nil || projected.Revision != "layout-b" {
			t.Fatalf("storage projection = %+v", projected)
		}

		// Unknown members survive the preserving adoption merge.
		puAssertUnknownSurvives(t, puDecode(t, adopted.Stored), wantUnknown)

		// The projection disappears once the revision moves on, even if a stale marker remains in the row.
		stale := puDecode(t, adopted.Stored)
		stale["revision"] = "layout-c"
		staleRow := mustDecodeRow(t, puJSON(t, stale))
		if ProtectedUndoProjection(staleRow) != nil {
			t.Fatal("projection must hide a marker whose committed revision no longer matches")
		}
	})
}

func mustDecodeRow(t puTB, raw []byte) storedLayout {
	t.Helper()
	row, _, err := decodeRow(Record{Stored: raw})
	if err != nil {
		t.Fatal(err)
	}
	return row.Value()
}

// TestRapidProtectedUndoRoundTripRestoresPreImage runs adopt -> undo over randomized unknown rows and requires an
// exact semantic pre-image restore with a fresh revision and a consumed marker.
func TestRapidProtectedUndoRoundTripRestoresPreImage(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rec := puRecommendation(t)
		seedMap := puWithUnknown(t, puSeedMap(t))
		seed := puJSON(t, seedMap)

		adopted, err := Patch(Record{Stored: seed}, rec, puAdoptionPatch("layout-a"), "layout-b")
		if err != nil || adopted.Rejection != nil {
			t.Fatalf("adoption failed: err=%v rejection=%+v", err, adopted.Rejection)
		}
		undone, err := Patch(adopted, rec, puUndoPatch("layout-b"), "layout-c")
		if err != nil {
			t.Fatal(err)
		}
		if undone.Rejection != nil {
			t.Fatalf("exact-match undo rejected: %+v", undone.Rejection)
		}
		if undone.Stored == nil || undone.Receipt == nil {
			t.Fatal("undo returned no row or receipt")
		}
		if undone.Receipt.ProtectedUndo != nil {
			t.Fatal("undo receipt must not advertise a consumed undo")
		}

		restored := puDecode(t, undone.Stored)
		if _, present := restored["protected_undo"]; present {
			t.Fatal("consumed marker still present after undo")
		}
		if restored["revision"] != "layout-c" {
			t.Fatalf("restored revision = %v, want layout-c", restored["revision"])
		}
		// Every pre-image member except the revision is restored exactly, including unknown members.
		want := puDecode(t, seed)
		want["revision"] = "layout-c"
		if !reflect.DeepEqual(restored, want) {
			t.Fatalf("undo did not restore the exact pre-image\nrestored=%s\nwant=%s", undone.Stored, puJSON(t, want))
		}
		if len(undone.Scopes) != 1 || undone.Scopes[0] != "global" {
			t.Fatalf("undo record scopes = %v, want [global]", undone.Scopes)
		}
	})
}

// TestRapidProtectedUndoConflictRejectsDivergence covers every fail-closed branch with reread.
func TestRapidProtectedUndoConflictRejectsDivergence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rec := puRecommendation(t)
		seed := puJSON(t, puSeedMap(t))
		adopted, err := Patch(Record{Stored: seed}, rec, puAdoptionPatch("layout-a"), "layout-b")
		if err != nil || adopted.Rejection != nil {
			t.Fatalf("adoption failed: %v %+v", err, adopted.Rejection)
		}

		// Scenario 1: a concurrent ordinary edit advanced the revision and cleared the marker.
		edited, err := Patch(adopted, rec, puVisibilityPatch("layout-b", "pinned"), "layout-c")
		if err != nil || edited.Rejection != nil {
			t.Fatalf("ordinary edit failed: %v %+v", err, edited.Rejection)
		}
		conflict, err := Patch(edited, rec, puUndoPatch("layout-b"), "layout-d")
		if err != nil {
			t.Fatal(err)
		}
		puAssertConflict(t, conflict, "stale revision after ordinary edit")
		if conflict.Stored != nil || conflict.Receipt != nil {
			t.Fatal("conflict must return no write candidate")
		}

		// Scenario 2: the op revision matches current but the marker's committed revision drifted (e.g. an audit
		// restore rebound the row without touching the marker). The binding guard must still refuse.
		drifted := puDecode(t, adopted.Stored)
		drifted["revision"] = "layout-c"
		driftedRaw := puJSON(t, drifted)
		conflict2, err := Patch(Record{Stored: driftedRaw}, rec, puUndoPatch("layout-c"), "layout-d")
		if err != nil {
			t.Fatal(err)
		}
		puAssertConflict(t, conflict2, "committed revision drift")

		// Scenario 3: no marker at all (a row from a client that never adopted).
		noMarker := puDecode(t, adopted.Stored)
		delete(noMarker, "protected_undo")
		conflict3, err := Patch(Record{Stored: puJSON(t, noMarker)}, rec, puUndoPatch("layout-b"), "layout-c")
		if err != nil {
			t.Fatal(err)
		}
		puAssertConflict(t, conflict3, "missing marker")

		// Scenario 4: the op revision itself is stale even though the row and marker still match.
		conflict4, err := Patch(adopted, rec, puUndoPatch("layout-a"), "layout-c")
		if err != nil {
			t.Fatal(err)
		}
		puAssertConflict(t, conflict4, "stale op revision")
	})
}

func puAssertConflict(t puTB, result Record, what string) {
	t.Helper()
	if result.Rejection == nil {
		t.Fatalf("%s: expected conflict rejection", what)
	}
	if result.Rejection.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !result.Rejection.Reread {
		t.Fatalf("%s: rejection = %+v, want revision_conflict+reread", what, result.Rejection)
	}
}

// TestRapidProtectedUndoReplayAfterConsumeRejected ensures the single-use record cannot be replayed.
func TestRapidProtectedUndoReplayAfterConsumeRejected(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rec := puRecommendation(t)
		seed := puJSON(t, puSeedMap(t))
		adopted, err := Patch(Record{Stored: seed}, rec, puAdoptionPatch("layout-a"), "layout-b")
		if err != nil || adopted.Rejection != nil {
			t.Fatalf("adoption failed: %v", err)
		}
		undone, err := Patch(adopted, rec, puUndoPatch("layout-b"), "layout-c")
		if err != nil || undone.Rejection != nil {
			t.Fatalf("undo failed: %v %+v", err, undone.Rejection)
		}
		// Replay the exact same op against the consumed row (current revision is now layout-c).
		replay, err := Patch(undone, rec, puUndoPatch("layout-b"), "layout-d")
		if err != nil {
			t.Fatal(err)
		}
		puAssertConflict(t, replay, "replayed undo")
		// A retry carrying the new current revision still fails because the marker is gone.
		retry, err := Patch(undone, rec, puUndoPatch("layout-c"), "layout-d")
		if err != nil {
			t.Fatal(err)
		}
		puAssertConflict(t, retry, "retry after consume")
	})
}

// TestRapidProtectedUndoOldClientEditEquivalence proves an old client's ordinary edit is unaffected by the marker:
// the same edit on a marked row and on the identical row without a marker yields the same layout, and both clear the
// marker. It also checks an old typed reader ignores the unknown projection field.
func TestRapidProtectedUndoOldClientEditEquivalence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rec := puRecommendation(t)
		seed := puJSON(t, puSeedMap(t))
		adopted, err := Patch(Record{Stored: seed}, rec, puAdoptionPatch("layout-a"), "layout-b")
		if err != nil || adopted.Rejection != nil {
			t.Fatalf("adoption failed: %v", err)
		}
		unmarkedMap := puDecode(t, adopted.Stored)
		delete(unmarkedMap, "protected_undo")
		unmarked := Record{Stored: puJSON(t, unmarkedMap)}

		op := puVisibilityPatch("layout-b", rapid.SampledFrom([]assistantwire.UIPlacementVisibility{
			assistantwire.UIPlacementVisibilityPinned, assistantwire.UIPlacementVisibilityMore, assistantwire.UIPlacementVisibilityHidden,
		}).Draw(t, "visibility"))
		fromMarked, err := Patch(adopted, rec, op, "layout-c")
		if err != nil || fromMarked.Rejection != nil {
			t.Fatalf("edit on marked row failed: %v %+v", err, fromMarked.Rejection)
		}
		fromClean, err := Patch(unmarked, rec, op, "layout-c")
		if err != nil || fromClean.Rejection != nil {
			t.Fatalf("edit on clean row failed: %v %+v", err, fromClean.Rejection)
		}
		if !reflect.DeepEqual(fromMarked.Receipt.Layout, fromClean.Receipt.Layout) {
			t.Fatalf("marker changed ordinary-edit layout:\nmarked=%+v\nclean =%+v",
				fromMarked.Receipt.Layout, fromClean.Receipt.Layout)
		}
		if _, ok := puDecode(t, fromMarked.Stored)["protected_undo"]; ok {
			t.Fatal("ordinary edit did not clear the marker")
		}

		// An old reader whose state struct lacks ProtectedUndo decodes the new projection JSON without error.
		state, err := Read(adopted, rec)
		if err != nil {
			t.Fatal(err)
		}
		stateJSON := puJSON(t, state)
		var oldReader struct {
			Layout assistantwire.UIPlacementLayout `json:"layout"`
		}
		if err := json.Unmarshal(stateJSON, &oldReader); err != nil {
			t.Fatalf("old reader could not ignore protected_undo: %v", err)
		}
		if oldReader.Layout.Revision != "layout-b" {
			t.Fatalf("old reader layout revision = %q", oldReader.Layout.Revision)
		}
	})
}

func puVisibilityPatch(revision string, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementPatch {
	return assistantwire.UIPlacementPatch{
		Owner:      arOwnerRef,
		Revision:   assistantwire.UIPlacementRevision(revision),
		Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpSetVisibility, Visibility: visibility, Target: &assistantwire.UIPlacementTarget{Scope: "global", RegionID: "core/conversation.header", ID: "core/conversation.find"}}},
	}
}

// puPresetRecommendation is the canonical recommendation with the compact_focus catalog advertised. The catalog only
// needs the ID for adapter validation; the batch still carries the leaf writes.
func puPresetRecommendation(t puTB) assistantwire.UIPlacementRecommendation {
	t.Helper()
	rec := puRecommendation(t)
	rec.Presets = []assistantwire.UIPlacementPreset{{
		ID: "compact_focus",
		Overrides: []assistantwire.UIPlacementBucket{{
			Scope: "global", RegionID: "core/conversation.header",
			Entries: []assistantwire.UIPlacementEntry{{ID: "core/conversation.find", Visibility: "hidden"}},
		}},
	}}
	return rec
}

// puPresetPatch is a legal preset-tagged batch: one real visibility write plus the preset marker.
func puPresetPatch(revision string, presetID assistantwire.UIPlacementPresetID, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementPatch {
	return assistantwire.UIPlacementPatch{
		Owner:      arOwnerRef,
		Revision:   assistantwire.UIPlacementRevision(revision),
		PresetID:   presetID,
		Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpSetVisibility, Visibility: visibility, Target: &assistantwire.UIPlacementTarget{Scope: "global", RegionID: "core/conversation.header", ID: "core/conversation.find"}}},
	}
}

// TestRapidPresetUndoRoundTripBindsPresetAndExactPreImage applies a preset over randomized unknown rows and asserts the
// single marker carries the preset id, then undo_grouped_adoption restores the exact pre-image including unknown fields.
func TestRapidPresetUndoRoundTripBindsPresetAndExactPreImage(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rec := puPresetRecommendation(t)
		seedMap := puWithUnknown(t, puSeedMap(t))
		seed := puJSON(t, seedMap)

		applied, err := Patch(Record{Stored: seed}, rec, puPresetPatch("layout-a", "compact_focus", "hidden"), "layout-b")
		if err != nil {
			t.Fatal(err)
		}
		if applied.Rejection != nil {
			t.Fatalf("legal preset rejected: %+v", applied.Rejection)
		}
		marker := puMarker(t, applied.Stored)
		if marker["preset_id"] != "compact_focus" {
			t.Fatalf("preset marker preset_id = %v, want compact_focus", marker["preset_id"])
		}
		if marker["committed_revision"] != "layout-b" {
			t.Fatalf("committed_revision = %v, want layout-b", marker["committed_revision"])
		}
		prev := puDecode(t, puJSON(t, marker["previous"]))
		if !reflect.DeepEqual(prev, puDecode(t, seed)) {
			t.Fatal("preset marker previous image is not the exact pre-preset row")
		}
		if applied.Receipt.ProtectedUndo == nil || applied.Receipt.ProtectedUndo.PresetID != "compact_focus" {
			t.Fatalf("receipt projection missing preset id: %+v", applied.Receipt.ProtectedUndo)
		}

		// The singleton undo must not carry preset_id; it restores the pre-preset image and consumes the marker.
		undone, err := Patch(applied, rec, puUndoPatch("layout-b"), "layout-c")
		if err != nil || undone.Rejection != nil {
			t.Fatalf("preset undo failed: err=%v rejection=%+v", err, undone.Rejection)
		}
		if undone.Receipt.ProtectedUndo != nil {
			t.Fatal("undo receipt must not advertise a consumed marker")
		}
		restored := puDecode(t, undone.Stored)
		if _, present := restored["protected_undo"]; present {
			t.Fatal("consumed preset marker still present after undo")
		}
		want := puDecode(t, seed)
		want["revision"] = "layout-c"
		if !reflect.DeepEqual(restored, want) {
			t.Fatalf("preset undo did not restore the exact pre-image\nrestored=%s\nwant=%s", undone.Stored, puJSON(t, want))
		}
		puAssertUnknownSurvives(t, restored, map[string]any{
			"future_top":     want["future_top"],
			"future_count":   want["future_count"],
			"future_bucket":  want["baseline"].([]any)[0].(map[string]any)["future_bucket"],
			"future_entry":   want["baseline"].([]any)[0].(map[string]any)["entries"].([]any)[0].(map[string]any)["future_entry"],
			"future_binding": want["baseline"].([]any)[0].(map[string]any)["entries"].([]any)[0].(map[string]any)["binding"].(map[string]any)["future_binding"],
		})
	})
}

// TestRapidPresetUndoConflictAfterConcurrentEdit verifies a concurrent edit after a preset makes the preset undo a
// fail-closed revision_conflict+reread with no write.
func TestRapidPresetUndoConflictAfterConcurrentEdit(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rec := puPresetRecommendation(t)
		seed := puJSON(t, puSeedMap(t))
		applied, err := Patch(Record{Stored: seed}, rec, puPresetPatch("layout-a", "compact_focus", "hidden"), "layout-b")
		if err != nil || applied.Rejection != nil {
			t.Fatalf("preset apply failed: %v %+v", err, applied.Rejection)
		}
		edited, err := Patch(applied, rec, puVisibilityPatch("layout-b", "pinned"), "layout-c")
		if err != nil || edited.Rejection != nil {
			t.Fatalf("concurrent edit failed: %v %+v", err, edited.Rejection)
		}
		conflict, err := Patch(edited, rec, puUndoPatch("layout-b"), "layout-d")
		if err != nil {
			t.Fatal(err)
		}
		puAssertConflict(t, conflict, "concurrent edit after preset")
		if conflict.Stored != nil || conflict.Receipt != nil {
			t.Fatal("conflict must return no write candidate")
		}
	})
}

// TestPresetWritesNeverNestProtectedUndo checks repeated preset/adoption captures strip the prior marker from the new
// pre-image, so at most one top-level protected_undo exists and no snapshot is nested inside another.
func TestPresetWritesNeverNestProtectedUndo(t *testing.T) {
	rec := puPresetRecommendation(t)
	seed := puJSON(t, puSeedMap(t))

	first, err := Patch(Record{Stored: seed}, rec, puPresetPatch("layout-a", "compact_focus", "hidden"), "layout-b")
	if err != nil || first.Rejection != nil {
		t.Fatalf("first preset failed: %v %+v", err, first.Rejection)
	}
	firstRow := puDecode(t, first.Stored)
	firstMarker := firstRow["protected_undo"].(map[string]any)
	if _, nested := firstMarker["previous"].(map[string]any)["protected_undo"]; nested {
		t.Fatal("first preset pre-image must not contain a marker")
	}

	// A second preset captures the post-first row; its previous image must have the old marker stripped.
	second, err := Patch(first, rec, puPresetPatch("layout-b", "compact_focus", "pinned"), "layout-c")
	if err != nil || second.Rejection != nil {
		t.Fatalf("second preset failed: %v %+v", err, second.Rejection)
	}
	secondRow := puDecode(t, second.Stored)
	if count := puCountTopLevelMarkers(secondRow); count != 1 {
		t.Fatalf("expected exactly one top-level marker, got %d", count)
	}
	secondMarker := secondRow["protected_undo"].(map[string]any)
	prevAfterSecond := secondMarker["previous"].(map[string]any)
	if _, nested := prevAfterSecond["protected_undo"]; nested {
		t.Fatal("second preset nested the previous marker inside its pre-image")
	}
	if prevAfterSecond["revision"] != "layout-b" {
		t.Fatalf("second pre-image revision = %v, want layout-b", prevAfterSecond["revision"])
	}

	// A grouped adoption following the preset must likewise not nest.
	adopted, err := Patch(second, rec, puAdoptionPatch("layout-c"), "layout-d")
	if err != nil || adopted.Rejection != nil {
		t.Fatalf("adoption after preset failed: %v %+v", err, adopted.Rejection)
	}
	adoptedRow := puDecode(t, adopted.Stored)
	if count := puCountTopLevelMarkers(adoptedRow); count != 1 {
		t.Fatalf("expected exactly one marker after adoption, got %d", count)
	}
	adoptionMarker := adoptedRow["protected_undo"].(map[string]any)
	if _, nested := adoptionMarker["previous"].(map[string]any)["protected_undo"]; nested {
		t.Fatal("adoption nested the prior preset marker inside its pre-image")
	}
	if adoptionMarker["preset_id"] != nil {
		// The adoption batch carries no preset tag; its marker must not inherit the preset id.
		t.Fatalf("adoption marker must not carry a preset id, got %v", adoptionMarker["preset_id"])
	}
}

func puCountTopLevelMarkers(row map[string]any) int {
	// The stored row has one protected_undo member; the count guard mainly documents the single-slot invariant.
	if _, ok := row["protected_undo"]; ok {
		return 1
	}
	return 0
}

// TestPresetNoOpWriteProducesNoUndoRecord verifies a preset-tagged batch whose sheets do not change leaves no marker.
// Re-applying the identical preset after it is already materialized is a sheet no-op and must clear the slot rather
// than capture a redundant pre-image.
func TestPresetNoOpWriteProducesNoUndoRecord(t *testing.T) {
	rec := puPresetRecommendation(t)
	seed := puJSON(t, puSeedMap(t))

	first, err := Patch(Record{Stored: seed}, rec, puPresetPatch("layout-a", "compact_focus", "hidden"), "layout-b")
	if err != nil || first.Rejection != nil {
		t.Fatalf("first preset failed: %v %+v", err, first.Rejection)
	}
	if first.Receipt.ProtectedUndo == nil || first.Receipt.ProtectedUndo.PresetID != "compact_focus" {
		t.Fatalf("first preset should capture a preset undo: %+v", first.Receipt.ProtectedUndo)
	}

	// The row now carries find=hidden as an override; writing hidden again changes no sheet.
	again, err := Patch(first, rec, puPresetPatch("layout-b", "compact_focus", "hidden"), "layout-c")
	if err != nil {
		t.Fatal(err)
	}
	if again.Rejection != nil {
		t.Fatalf("identical preset rejected: %+v", again.Rejection)
	}
	if again.Receipt.ProtectedUndo != nil {
		t.Fatalf("no-op preset must not advertise an undo: %+v", again.Receipt.ProtectedUndo)
	}
	if _, ok := puDecode(t, again.Stored)["protected_undo"]; ok {
		t.Fatal("no-op preset stored a protected undo marker")
	}
}

// TestPresetTagFailClosedWithoutWrite covers unknown preset ids, private owners and the mixed undo+preset case.
func TestPresetTagFailClosedWithoutWrite(t *testing.T) {
	rec := puPresetRecommendation(t)
	seed := puJSON(t, puSeedMap(t))

	t.Run("unknown preset id", func(t *testing.T) {
		result, err := Patch(Record{Stored: seed}, rec, puPresetPatch("layout-a", "not-a-preset", "hidden"), "layout-b")
		if err != nil {
			t.Fatal(err)
		}
		if result.Rejection == nil || result.Rejection.Code != assistantwire.UIPlacementRejectCodeInvalidOperation {
			t.Fatalf("unknown preset rejection = %+v, want invalid_operation", result.Rejection)
		}
		if result.Stored != nil || result.Receipt != nil {
			t.Fatal("refused preset returned a write candidate")
		}
	})

	t.Run("mixed singleton undo and preset id", func(t *testing.T) {
		patch := puUndoPatch("layout-a")
		patch.PresetID = "compact_focus"
		result, err := Patch(Record{Stored: seed}, rec, patch, "layout-b")
		if err != nil {
			t.Fatal(err)
		}
		if result.Rejection == nil || result.Rejection.Code != assistantwire.UIPlacementRejectCodeInvalidOperation {
			t.Fatalf("mixed undo+preset rejection = %+v, want invalid_operation", result.Rejection)
		}
		if result.Stored != nil {
			t.Fatal("mixed undo+preset returned a write candidate")
		}
	})

	t.Run("private owner kind rejected", func(t *testing.T) {
		privateMap := puSeedMap(t)
		privateMap["owner"] = map[string]any{
			"kind": "assistant_private", "hub_scope": "example-hub", "manager_id": "layout-manager",
		}
		privateSeed := puJSON(t, privateMap)
		privateOwner := assistantwire.UIPlacementOwnerRef{
			Kind: assistantwire.UIPlacementOwnerKindAssistantPrivate, HubScope: "example-hub", ManagerID: "layout-manager",
		}
		patch := puPresetPatch("layout-a", "compact_focus", "hidden")
		patch.Owner = privateOwner
		result, err := Patch(Record{Stored: privateSeed}, rec, patch, "layout-b")
		if err != nil {
			t.Fatal(err)
		}
		if result.Rejection == nil || result.Rejection.Code != assistantwire.UIPlacementRejectCodeInvalidOperation {
			t.Fatalf("private owner preset rejection = %+v, want invalid_operation", result.Rejection)
		}
		if result.Stored != nil {
			t.Fatal("private owner preset returned a write candidate")
		}
	})

	t.Run("owner mismatch keeps owner_mismatch precedence", func(t *testing.T) {
		other := puPresetPatch("layout-a", "compact_focus", "hidden")
		other.Owner.ManagerID = "some-other-manager"
		result, err := Patch(Record{Stored: seed}, rec, other, "layout-b")
		if err != nil {
			t.Fatal(err)
		}
		if result.Rejection == nil || result.Rejection.Code != assistantwire.UIPlacementRejectCodeOwnerMismatch {
			t.Fatalf("owner mismatch rejection = %+v, want owner_mismatch", result.Rejection)
		}
		if result.Stored != nil {
			t.Fatal("owner mismatch returned a write candidate")
		}
	})
}
