package uiplacementshttp

import (
	"bytes"
	"net/http"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// presetCatalogOps translates every compact_focus catalog leaf into the ordinary write operations a client would
// send when applying the preset. The server validates only the preset id; these ops still run through Decide.
func presetCatalogOps(t *testing.T) []assistantwire.UIPlacementOp {
	t.Helper()
	rec := publicRecommendation()
	var preset *assistantwire.UIPlacementPreset
	for i := range rec.Presets {
		if rec.Presets[i].ID == CompactFocusPresetID {
			preset = &rec.Presets[i]
		}
	}
	if preset == nil {
		t.Fatal("compact_focus preset missing from public recommendation")
	}
	var ops []assistantwire.UIPlacementOp
	for _, bucket := range preset.Overrides {
		if bucket.Limit != nil {
			limit := *bucket.Limit
			ops = append(ops, assistantwire.UIPlacementOp{
				Op:    assistantwire.UIPlacementOpSetLimit,
				Limit: &limit,
				Target: &assistantwire.UIPlacementTarget{
					Scope: bucket.Scope, RegionID: bucket.RegionID,
				},
			})
		}
		for _, entry := range bucket.Entries {
			visibility := entry.Visibility
			ops = append(ops, assistantwire.UIPlacementOp{
				Op:         assistantwire.UIPlacementOpSetVisibility,
				Visibility: visibility,
				Target: &assistantwire.UIPlacementTarget{
					Scope: bucket.Scope, RegionID: bucket.RegionID, ID: entry.ID,
				},
			})
		}
	}
	if len(ops) == 0 {
		t.Fatal("preset produced no operations")
	}
	return ops
}

func presetPatchBody(t *testing.T, owner assistantwire.UIPlacementOwnerRef, revision assistantwire.UIPlacementRevision, presetID assistantwire.UIPlacementPresetID, ops []assistantwire.UIPlacementOp) []byte {
	t.Helper()
	return encode(t, assistantwire.UIPlacementPatch{
		Owner: owner, Revision: revision, PresetID: presetID, Operations: ops,
	})
}

// TestPresetHTTPApplyTagsUndoAndRestoresFold runs the full preset lifecycle over HTTP with the canonical fold bridge:
// expand the background switch first, apply compact_focus (which folds it), assert the projected preset undo marker and
// the canonical main_background_folded result, then undo_grouped_adoption restores both the pre-preset sheets and the
// expanded fold value.
func TestPresetHTTPApplyTagsUndoAndRestoresFold(t *testing.T) {
	f := newBackgroundRouteFixture(t)

	initial := f.get(t, assistantwire.UIPlacementsPath)
	if initial.ProtectedUndo != nil {
		t.Fatal("fresh row must not advertise a protected undo")
	}

	// Establish a non-default expanded state (pinned) with a real stored override and a canonical fold write.
	expanded := f.patchReceipt(t, assistantwire.UIPlacementsPath, initial.Layout.Revision, backgroundOp(assistantwire.UIPlacementVisibilityPinned))
	if f.folded {
		t.Fatal("explicit pinned toggle must set main_background_folded=false")
	}
	if expanded.ProtectedUndo != nil {
		t.Fatal("an ordinary leaf edit must not leave a protected undo")
	}

	// Apply the whole compact_focus catalog tagged with its id.
	ops := presetCatalogOps(t)
	body := presetPatchBody(t, f.owner, expanded.Layout.Revision, CompactFocusPresetID, ops)
	applied := response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(f.mux, http.MethodPatch, assistantwire.UIPlacementsPath, f.owner.HubScope, "full", body), http.StatusOK)
	if applied.ProtectedUndo == nil {
		t.Fatal("preset application must project a protected undo")
	}
	if applied.ProtectedUndo.PresetID != CompactFocusPresetID {
		t.Fatalf("preset undo preset_id = %q, want %q", applied.ProtectedUndo.PresetID, CompactFocusPresetID)
	}
	if applied.ProtectedUndo.Revision != applied.Layout.Revision {
		t.Fatalf("preset undo revision %s != layout revision %s", applied.ProtectedUndo.Revision, applied.Layout.Revision)
	}
	if !f.folded {
		t.Fatal("preset background-activity hidden leaf must sync main_background_folded=true")
	}
	// The stored marker carries the preset id server-side as well.
	key := settingKey(f.owner)
	raw, ok := f.store.Raw(key)
	if !ok {
		t.Fatal("placement row missing from store")
	}
	if !bytes.Contains(raw, []byte(`"preset_id":"compact_focus"`)) {
		t.Fatalf("stored marker must carry preset_id compact_focus: %s", raw)
	}

	// Undo through the same singleton operation the grouped-adoption flow uses; it must restore the pre-preset image.
	undoBody := puUndoBody(t, f.owner, applied.Layout.Revision)
	undone := response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(f.mux, http.MethodPatch, assistantwire.UIPlacementsPath, f.owner.HubScope, "full", undoBody), http.StatusOK)
	if undone.ProtectedUndo != nil {
		t.Fatal("undo receipt must not carry a consumed protected undo")
	}
	if !reflect.DeepEqual(undone.Layout.Baseline, expanded.Layout.Baseline) ||
		!reflect.DeepEqual(undone.Layout.Overrides, expanded.Layout.Overrides) {
		t.Fatalf("undo did not restore the pre-preset sheets\nwant baseline=%#v overrides=%#v\ngot  baseline=%#v overrides=%#v",
			expanded.Layout.Baseline, expanded.Layout.Overrides, undone.Layout.Baseline, undone.Layout.Overrides)
	}
	// The restored pre-image has the pinned background leaf, so the move-diff syncs the canonical fold back to expanded.
	if f.folded {
		t.Fatal("undo must restore main_background_folded=false (expanded)")
	}

	after := f.get(t, assistantwire.UIPlacementsPath)
	if after.ProtectedUndo != nil {
		t.Fatal("GET after preset undo must not advertise a protected undo")
	}
	if got := committedBackgroundVisibilityForTest(t, after); got != assistantwire.UIPlacementVisibilityPinned {
		t.Fatalf("restored background visibility = %q, want pinned", got)
	}
}

// TestPresetHTTPLegacyNarrowOverrideUndoRestoresFold runs the full compact_focus catalog on a legacy row that also
// carries a narrower ios:compact background override. The client applies the preset's global fold and additionally
// clears the legacy narrow leaf; undo must restore the narrow pre-image and converge the canonical fold back to
// expanded, after which every GET still reads pinned on both sheets.
func TestPresetHTTPLegacyNarrowOverrideUndoRestoresFold(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	f.seedLegacyBackgroundRow(t, narrowBackgroundBucket("ios:compact", pinned))
	f.folded = false

	initial := f.get(t, assistantwire.UIPlacementsPath)
	if got := effectiveBackgroundVisibility(initial, "ios:compact"); got != pinned {
		t.Fatalf("seed ios:compact = %q, want pinned", got)
	}

	// The curated catalog folds the global switch; real clients also clear the legacy narrower override.
	ops := append(presetCatalogOps(t), clearNarrowBackgroundOp("ios:compact"))
	body := presetPatchBody(t, f.owner, initial.Layout.Revision, CompactFocusPresetID, ops)
	applied := response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(f.mux, http.MethodPatch, assistantwire.UIPlacementsPath, f.owner.HubScope, "full", body), http.StatusOK)
	if applied.ProtectedUndo == nil || applied.ProtectedUndo.PresetID != CompactFocusPresetID {
		t.Fatalf("compact_focus must project preset undo: %+v", applied.ProtectedUndo)
	}
	if f.folded != true {
		t.Fatalf("preset apply must fold canonical, folded=%v", f.folded)
	}

	undoBody := puUndoBody(t, f.owner, applied.Layout.Revision)
	response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(f.mux, http.MethodPatch, assistantwire.UIPlacementsPath, f.owner.HubScope, "full", undoBody), http.StatusOK)
	if f.folded != false {
		t.Fatalf("preset undo must restore canonical expanded, folded=%v", f.folded)
	}

	after := f.get(t, assistantwire.UIPlacementsPath)
	if got := effectiveBackgroundVisibility(after, "global"); got != pinned {
		t.Fatalf("post-undo global = %q, want pinned", got)
	}
	if got := effectiveBackgroundVisibility(after, "ios:compact"); got != pinned {
		t.Fatalf("post-undo ios:compact = %q, want pinned", got)
	}
}

func committedBackgroundVisibilityForTest(t *testing.T, state assistantwire.UIPlacementState) assistantwire.UIPlacementVisibility {
	t.Helper()
	for _, bucket := range state.Layout.Overrides {
		if bucket.RegionID != messageProcessBlocks {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ID == messageBackgroundActivity {
				return entry.Visibility
			}
		}
	}
	// Fall back to the effective projection.
	for _, bucket := range state.Effective {
		if bucket.RegionID != messageProcessBlocks {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ID == messageBackgroundActivity {
				return entry.Visibility
			}
		}
	}
	t.Fatal("background-activity leaf missing after undo")
	return ""
}

// TestPresetHTTPConflictAfterConcurrentEdit proves a concurrent ordinary edit between the preset and its undo makes
// the undo a 409 revision_conflict+reread with no row mutation.
func TestPresetHTTPConflictAfterConcurrentEdit(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	initial := f.get(t, assistantwire.UIPlacementsPath)

	applyBody := presetPatchBody(t, f.owner, initial.Layout.Revision, CompactFocusPresetID, presetCatalogOps(t))
	applied := response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(f.mux, http.MethodPatch, assistantwire.UIPlacementsPath, f.owner.HubScope, "full", applyBody), http.StatusOK)

	// A concurrent edit advances the revision and clears the single slot.
	edit := f.patchReceipt(t, assistantwire.UIPlacementsPath, applied.Layout.Revision, setLimit(ConversationHeader, 7))
	key := settingKey(f.owner)
	before, _ := f.store.Raw(key)

	undoBody := puUndoBody(t, f.owner, applied.Layout.Revision)
	rejection := response[assistantwire.UIPlacementRejection](t,
		uiPlacementRequest(f.mux, http.MethodPatch, assistantwire.UIPlacementsPath, f.owner.HubScope, "full", undoBody), http.StatusConflict)
	if rejection.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !rejection.Reread {
		t.Fatalf("preset undo after concurrent edit = %+v, want revision_conflict+reread", rejection)
	}
	after, _ := f.store.Raw(key)
	if !bytes.Equal(after, before) {
		t.Fatal("conflicting preset undo mutated the stored row")
	}
	if edit.Layout.Revision == applied.Layout.Revision {
		t.Fatal("concurrent edit must advance the revision")
	}
}

// TestPresetHTTPRejectsUnknownAndPrivate covers the fail-closed boundary over HTTP: an unknown preset id and a preset
// tag on the assistant-private owner are both 400 invalid_operation with no write.
func TestPresetHTTPRejectsUnknownAndPrivate(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	initial := f.get(t, assistantwire.UIPlacementsPath)
	key := settingKey(f.owner)
	before, _ := f.store.Raw(key)

	unknownBody := presetPatchBody(t, f.owner, initial.Layout.Revision, "does_not_exist", presetCatalogOps(t))
	unknown := response[assistantwire.UIPlacementRejection](t,
		uiPlacementRequest(f.mux, http.MethodPatch, assistantwire.UIPlacementsPath, f.owner.HubScope, "full", unknownBody), http.StatusBadRequest)
	if unknown.Code != assistantwire.UIPlacementRejectCodeInvalidOperation || unknown.Reread {
		t.Fatalf("unknown preset rejection = %+v, want invalid_operation", unknown)
	}
	afterUnknown, _ := f.store.Raw(key)
	if !bytes.Equal(afterUnknown, before) {
		t.Fatal("unknown preset mutated the stored row")
	}

	// The private manager route uses the owner-scoped recommendation, which advertises no presets.
	privatePath := "/api/v1/managers/carrier/navigation/placements"
	privateOwner := assistantwire.UIPlacementOwnerRef{
		Kind: assistantwire.UIPlacementOwnerKindAssistantPrivate, HubScope: f.owner.HubScope, ManagerID: f.owner.ManagerID,
	}
	privateInitial := response[assistantwire.UIPlacementState](t,
		uiPlacementRequest(f.mux, http.MethodGet, privatePath, f.owner.HubScope, "full", nil), http.StatusOK)
	privateBody := presetPatchBody(t, privateOwner, privateInitial.Layout.Revision, CompactFocusPresetID,
		[]assistantwire.UIPlacementOp{backgroundOp(assistantwire.UIPlacementVisibilityHidden)})
	private := response[assistantwire.UIPlacementRejection](t,
		uiPlacementRequest(f.mux, http.MethodPatch, privatePath, f.owner.HubScope, "full", privateBody), http.StatusBadRequest)
	if private.Code != assistantwire.UIPlacementRejectCodeInvalidOperation {
		t.Fatalf("private preset rejection = %+v, want invalid_operation", private)
	}
}
