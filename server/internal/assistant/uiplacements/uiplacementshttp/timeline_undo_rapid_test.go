package uiplacementshttp

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// TestTimelineRapidProtectedUndoRestoresExactPriorRow performs a random timeline edit, captures the row, adopts the
// recommendation and immediately undoes it. Every top-level member and raw nested value except the revision must be
// restored, and the timeline-only marker must not touch the legacy profile bridge.
func TestTimelineRapidProtectedUndoRestoresExactPriorRow(t *testing.T) {
	classes := assistantwire.UIPlacementTimelineClassIDs
	scopes := []assistantwire.UIPlacementScope{"global", "compact", "web:regular"}
	positions := []assistantwire.UIPlacementTimelinePosition{"inside", "outside"}
	rapid.Check(t, func(rt *rapid.T) {
		f := newTimelineFixture(t)
		state := f.get(t, "?timeline=1")
		class := rapid.SampledFrom(classes).Draw(rt, "class")
		scope := rapid.SampledFrom(scopes).Draw(rt, "scope")
		position := rapid.SampledFrom(positions).Draw(rt, "position")
		edit := timelinePatch(state, timelinePositionOp(scope, class, position))
		edited := response[assistantwire.UIPlacementReceipt](t,
			f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, edit), http.StatusOK)

		// An unknown top-level member rides along in the exact pre-image and must survive too.
		key := settingKey(f.owner)
		_, err := f.store.UpdateSetting(t.Context(), key, func(raw json.RawMessage) (json.RawMessage, error) {
			var row map[string]json.RawMessage
			if err := json.Unmarshal(raw, &row); err != nil {
				return nil, err
			}
			unknown, err := json.Marshal(map[string]string{"keep": rapid.String().Draw(rt, "unknown")})
			if err != nil {
				return nil, err
			}
			row["rapid_unknown"] = unknown
			return json.Marshal(row)
		})
		if err != nil {
			rt.Fatalf("inject unknown member: %v", err)
		}
		before := f.raw(t)
		adoptState := f.get(t, "?timeline=1")
		adoptState.Layout.Revision = edited.Layout.Revision
		adopted := response[assistantwire.UIPlacementReceipt](t,
			f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, timelinePatch(adoptState, timelineAdoptionOp(adoptState))), http.StatusOK)
		if adopted.ProtectedUndo == nil {
			rt.Fatalf("missing protected undo")
		}
		undo := assistantwire.UIPlacementPatch{Owner: f.owner, Revision: adopted.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: adopted.Layout.Revision}}}
		response[assistantwire.UIPlacementReceipt](t,
			f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, undo), http.StatusOK)

		var gotRow, wantRow map[string]json.RawMessage
		if err := json.Unmarshal(f.raw(t), &gotRow); err != nil {
			rt.Fatalf("decode got row: %v", err)
		}
		if err := json.Unmarshal(before, &wantRow); err != nil {
			rt.Fatalf("decode want row: %v", err)
		}
		delete(gotRow, "revision")
		delete(wantRow, "revision")
		delete(gotRow, "protected_undo")
		delete(wantRow, "protected_undo")
		if !reflect.DeepEqual(gotRow, wantRow) {
			rt.Fatalf("undo did not restore exact prior row:\ngot  %s\nwant %s", f.raw(t), before)
		}
		if f.bridge.writes.Load() != 0 {
			rt.Fatalf("undo wrote profile %d times", f.bridge.writes.Load())
		}
	})
}
