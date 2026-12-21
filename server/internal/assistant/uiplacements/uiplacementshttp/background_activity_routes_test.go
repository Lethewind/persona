package uiplacementshttp

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// backgroundRouteFixture wires the real Routes handler to a canonical fold bool through the bridge, mirroring the
// Service composition root without a database or full Assistant.
type backgroundRouteFixture struct {
	mux    *http.ServeMux
	store  *platformtest.MemStore
	owner  assistantwire.UIPlacementOwnerRef
	folded bool
	writes int
	bridge *BackgroundActivityBridge
}

func newBackgroundRouteFixture(t *testing.T) *backgroundRouteFixture {
	t.Helper()
	f := &backgroundRouteFixture{
		mux:    http.NewServeMux(),
		store:  &platformtest.MemStore{},
		folded: true,
		owner:  assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier"},
	}
	f.bridge = NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return f.folded, nil },
		func(_ context.Context, folded bool) error { f.writes++; f.folded = folded; return nil },
	)
	Routes(muxBinder(f.mux), "carrier", func() Store { return f.store },
		func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil,
		WithBackgroundActivityBridge(f.bridge))
	return f
}

func (f *backgroundRouteFixture) get(t *testing.T, path string) assistantwire.UIPlacementState {
	t.Helper()
	return response[assistantwire.UIPlacementState](t, uiPlacementRequest(f.mux, http.MethodGet, path, f.owner.HubScope, "full", nil), http.StatusOK)
}

func (f *backgroundRouteFixture) patch(t *testing.T, path string, revision assistantwire.UIPlacementRevision, status int, ops ...assistantwire.UIPlacementOp) {
	t.Helper()
	body := encode(t, assistantwire.UIPlacementPatch{Owner: f.owner, Revision: revision, Operations: ops})
	w := uiPlacementRequest(f.mux, http.MethodPatch, path, f.owner.HubScope, "full", body)
	if status != http.StatusOK {
		response[assistantwire.UIPlacementRejection](t, w, status)
		return
	}
	response[assistantwire.UIPlacementReceipt](t, w, status)
}

// patchReceipt performs a successful PATCH and returns the receipt so grouped-adoption/undo flows can chain revisions.
func (f *backgroundRouteFixture) patchReceipt(t *testing.T, path string, revision assistantwire.UIPlacementRevision, ops ...assistantwire.UIPlacementOp) assistantwire.UIPlacementReceipt {
	t.Helper()
	body := encode(t, assistantwire.UIPlacementPatch{Owner: f.owner, Revision: revision, Operations: ops})
	w := uiPlacementRequest(f.mux, http.MethodPatch, path, f.owner.HubScope, "full", body)
	return response[assistantwire.UIPlacementReceipt](t, w, http.StatusOK)
}

func backgroundTarget() *assistantwire.UIPlacementTarget {
	return &assistantwire.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity}
}

func backgroundOp(vis assistantwire.UIPlacementVisibility) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op:         assistantwire.UIPlacementOpSetVisibility,
		Target:     backgroundTarget(),
		Visibility: vis,
	}
}

func backgroundClearOp() assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op:     assistantwire.UIPlacementOpClearOverride,
		Target: backgroundTarget(),
		Leaf:   assistantwire.UIPlacementLeafVisibility,
	}
}

func backgroundAdoptOp(state assistantwire.UIPlacementState) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
		Revision:             state.Layout.Revision,
		RecommendationDigest: state.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{{
			Target: *backgroundTarget(), Leaf: assistantwire.UIPlacementLeafVisibility,
		}},
	}
}

// backgroundPinnedThenExpanded drives the canonical bool to expanded through a direct leaf write and returns the fresh
// read state carrying the current revision.
func (f *backgroundRouteFixture) backgroundExpanded(t *testing.T) assistantwire.UIPlacementState {
	t.Helper()
	state := f.get(t, legacyPath)
	f.patch(t, legacyPath, state.Layout.Revision, http.StatusOK, backgroundOp(pinned))
	if f.folded != false {
		t.Fatalf("setup pinned did not expand canonical: folded=%v", f.folded)
	}
	return f.get(t, legacyPath)
}

func TestBackgroundActivityBridgeRoutesConverge(t *testing.T) {
	f := newBackgroundRouteFixture(t)

	// First GET initializes the row; canonical default folded=true projects hidden and adds no synthetic override.
	state := f.get(t, legacyPath)
	if got := composerEntry(composerBucket(state.Effective, "global", messageProcessBlocks), messageBackgroundActivity).Visibility; got != hidden {
		t.Fatalf("default effective visibility = %q, want hidden", got)
	}
	for _, bucket := range state.Layout.Overrides {
		if bucket.RegionID == messageProcessBlocks {
			t.Fatalf("default folded read must not add overrides: %+v", bucket)
		}
	}

	// Settings side flips the canonical bool to expanded; the next placement read converges to pinned.
	f.folded = false
	state = f.get(t, legacyPath)
	if got := composerEntry(composerBucket(state.Effective, "global", messageProcessBlocks), messageBackgroundActivity).Visibility; got != pinned {
		t.Fatalf("expanded effective visibility = %q, want pinned", got)
	}
	var foundGlobal bool
	for _, bucket := range state.Layout.Overrides {
		if bucket.Scope == "global" && bucket.RegionID == messageProcessBlocks &&
			composerEntry(bucket, messageBackgroundActivity).Visibility == pinned {
			foundGlobal = true
		}
	}
	if !foundGlobal {
		t.Fatalf("expanded read must synthesize a global pinned override: %+v", state.Layout.Overrides)
	}

	// Workbench PATCH hidden writes the canonical bool back to folded=true.
	f.patch(t, legacyPath, state.Layout.Revision, http.StatusOK, backgroundOp(hidden))
	if f.writes != 1 || f.folded != true {
		t.Fatalf("bridge writes=%d folded=%v, want 1/true", f.writes, f.folded)
	}
	state = f.get(t, legacyPath)
	if got := composerEntry(composerBucket(state.Effective, "global", messageProcessBlocks), messageBackgroundActivity).Visibility; got != hidden {
		t.Fatalf("after hidden patch effective = %q, want hidden", got)
	}

	// PATCH pinned through the negotiated presentation view also converges and is accepted by the closed choice set.
	f.patch(t, presentationPath, state.Layout.Revision, http.StatusOK, backgroundOp(pinned))
	if f.folded != false {
		t.Fatalf("presentation pinned did not write canonical false: %v", f.folded)
	}

	// The three-state "more" is rejected on both views.
	f.patch(t, legacyPath, state.Layout.Revision, http.StatusBadRequest, backgroundOp(more))
	f.patch(t, presentationPath, state.Layout.Revision, http.StatusBadRequest, backgroundOp(more))
	if f.folded != false {
		t.Fatalf("rejected more must not mutate canonical bool: %v", f.folded)
	}

	// An unrelated op still flows without touching the bridge.
}

// A canonical profile write failure after the placement row commits must surface as 503 so the workbench can retry;
// it must not report success for a toggle that did not reach the canonical fold setting.
func TestBackgroundActivityRouteWriteFailureReturnsUnavailable(t *testing.T) {
	mux := http.NewServeMux()
	store := &platformtest.MemStore{}
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier"}
	bridge := NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return true, nil },
		func(context.Context, bool) error { return errors.New("settings revision conflict") },
	)
	Routes(muxBinder(mux), "carrier", func() Store { return store },
		func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil,
		WithBackgroundActivityBridge(bridge))

	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, legacyPath, owner.HubScope, "full", nil), http.StatusOK)
	body := encode(t, assistantwire.UIPlacementPatch{Owner: owner, Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{backgroundOp(pinned)}})
	w := uiPlacementRequest(mux, http.MethodPatch, legacyPath, owner.HubScope, "full", body)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("bridge write failure status = %d, want 503: %s", w.Code, w.Body.String())
	}
}

// clear_override must converge the canonical fold bool from the committed result, not only direct set_visibility.
func TestBackgroundActivityClearOverrideSyncsCanonical(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	state := f.backgroundExpanded(t)
	writes := f.writes

	f.patch(t, legacyPath, state.Layout.Revision, http.StatusOK, backgroundClearOp())
	if f.writes != writes+1 || f.folded != true {
		t.Fatalf("clear sync writes=%d (base %d) folded=%v, want +1/true", f.writes, writes, f.folded)
	}
	// The next read must stay folded rather than being overwritten by the stale canonical value.
	after := f.get(t, legacyPath)
	if got := composerEntry(composerBucket(after.Effective, "global", messageProcessBlocks), messageBackgroundActivity).Visibility; got != hidden {
		t.Fatalf("post-clear effective = %q, want hidden", got)
	}
}

// adopt_recommendation must sync the canonical bool to the adopted committed visibility.
func TestBackgroundActivityAdoptRecommendationSyncsCanonical(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	state := f.backgroundExpanded(t)
	writes := f.writes

	f.patch(t, legacyPath, state.Layout.Revision, http.StatusOK, backgroundAdoptOp(state))
	if f.writes != writes+1 || f.folded != true {
		t.Fatalf("adopt sync writes=%d (base %d) folded=%v, want +1/true", f.writes, writes, f.folded)
	}
	after := f.get(t, legacyPath)
	if got := composerEntry(composerBucket(after.Effective, "global", messageProcessBlocks), messageBackgroundActivity).Visibility; got != hidden {
		t.Fatalf("post-adopt effective = %q, want hidden", got)
	}
}

// undo_grouped_adoption restores the pre-adoption (expanded) row and must sync canonical back to expanded.
func TestBackgroundActivityUndoGroupedAdoptionSyncsCanonical(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	state := f.backgroundExpanded(t)

	adopted := f.patchReceipt(t, legacyPath, state.Layout.Revision, backgroundAdoptOp(state))
	if f.folded != true {
		t.Fatalf("adopt should fold to hidden: folded=%v", f.folded)
	}
	if adopted.ProtectedUndo == nil || adopted.ProtectedUndo.Revision != adopted.Layout.Revision {
		t.Fatalf("adoption receipt must carry a protected undo: %+v", adopted.ProtectedUndo)
	}

	writes := f.writes
	undo := assistantwire.UIPlacementOp{
		Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
		Revision: adopted.Layout.Revision,
	}
	f.patch(t, legacyPath, adopted.Layout.Revision, http.StatusOK, undo)
	if f.writes != writes+1 || f.folded != false {
		t.Fatalf("undo sync writes=%d (base %d) folded=%v, want +1/false", f.writes, writes, f.folded)
	}
	after := f.get(t, legacyPath)
	if got := composerEntry(composerBucket(after.Effective, "global", messageProcessBlocks), messageBackgroundActivity).Visibility; got != pinned {
		t.Fatalf("post-undo effective = %q, want pinned", got)
	}
}

// A reorder (move_before) that merely targets the background leaf must not sync the canonical fold bool. When the
// canonical value was changed out of band after the stored visibility override went stale, a predicate that matched
// any op carrying the leaf target would write the stale stored visibility back and clobber the out-of-band choice.
func TestBackgroundActivityReorderDoesNotClobberOutOfBandCanonical(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	state := f.backgroundExpanded(t) // stored leaf + canonical both pinned/expanded (folded=false)

	// Another surface folds canonical to hidden without updating the stored pinned override.
	f.folded = true
	writes := f.writes

	reorder := assistantwire.UIPlacementOp{
		Op:       assistantwire.UIPlacementOpMoveBefore,
		Target:   backgroundTarget(),
		BeforeID: "core/message.thinking-block",
	}
	f.patch(t, legacyPath, state.Layout.Revision, http.StatusOK, reorder)

	if f.writes != writes {
		t.Fatalf("reorder triggered %d bridge writes, want 0", f.writes-writes)
	}
	if f.folded != true {
		t.Fatalf("reorder clobbered out-of-band canonical fold to %v, want true", f.folded)
	}
}

// The intent predicate must distinguish explicit visibility choices from merely targeting the managed leaf.
func TestBackgroundActivityVisibilityTouchedClassification(t *testing.T) {
	bg := backgroundTarget()
	other := &assistantwire.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: "core/message.thinking-block"}
	cases := []struct {
		name string
		op   assistantwire.UIPlacementOp
		want bool
	}{
		{"set visibility on leaf", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpSetVisibility, Target: bg, Visibility: hidden}, true},
		{"set visibility on other leaf", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpSetVisibility, Target: other, Visibility: hidden}, false},
		{"clear visibility leaf", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpClearOverride, Target: bg, Leaf: assistantwire.UIPlacementLeafVisibility}, true},
		{"clear whole override", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpClearOverride, Target: bg}, true},
		{"clear order leaf", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpClearOverride, Target: bg, Leaf: assistantwire.UIPlacementLeafOrder}, false},
		{"clear slot leaf", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpClearOverride, Target: bg, Leaf: assistantwire.UIPlacementLeafSlot}, false},
		{"move before leaf", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpMoveBefore, Target: bg, BeforeID: "core/message.thinking-block"}, false},
		{"adopt visibility confirmation", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpAdoptRecommendation, Confirmed: []assistantwire.UIPlacementConfirmation{{Target: *bg, Leaf: assistantwire.UIPlacementLeafVisibility}}}, true},
		{"adopt order confirmation", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpAdoptRecommendation, Confirmed: []assistantwire.UIPlacementConfirmation{{Target: *bg, Leaf: assistantwire.UIPlacementLeafOrder}}}, false},
		{"adopt other target visibility", assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpAdoptRecommendation, Confirmed: []assistantwire.UIPlacementConfirmation{{Target: *other, Leaf: assistantwire.UIPlacementLeafVisibility}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := backgroundActivityVisibilityTouched([]assistantwire.UIPlacementOp{tc.op}); got != tc.want {
				t.Fatalf("backgroundActivityVisibilityTouched = %v, want %v", got, tc.want)
			}
		})
	}
}

// An unrelated layout edit must not write the canonical fold bool, even when canonical was changed out of band and
// the stored placement leaf still shows the default.
func TestBackgroundActivityUnrelatedOpDoesNotSyncCanonical(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	state := f.get(t, legacyPath)
	// Another surface expanded the canonical bool without a stored leaf override.
	f.folded = false
	writes := f.writes

	thinking := assistantwire.UIPlacementOp{
		Op:         assistantwire.UIPlacementOpSetVisibility,
		Target:     &assistantwire.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: "core/message.thinking-block"},
		Visibility: hidden,
	}
	f.patch(t, legacyPath, state.Layout.Revision, http.StatusOK, thinking)
	if f.writes != writes {
		t.Fatalf("unrelated op triggered %d bridge writes, want 0", f.writes-writes)
	}
	if f.folded != false {
		t.Fatalf("unrelated op clobbered canonical fold to %v, want false", f.folded)
	}
}

// seedLegacyBackgroundRow writes a historical placement row carrying the supplied process-blocks buckets, replacing
// the freshly initialized row's overrides. It mirrors rows older clients produced (narrower-scope leaves with no
// matching global leaf).
func (f *backgroundRouteFixture) seedLegacyBackgroundRow(t *testing.T, overrides ...assistantwire.UIPlacementBucket) assistantwire.UIPlacementRevision {
	t.Helper()
	state := f.get(t, legacyPath)
	layout := state.Layout
	layout.Overrides = overrides
	f.store.SetRaw(settingKey(f.owner), encode(t, layout))
	return layout.Revision
}

func narrowBackgroundBucket(scope assistantwire.UIPlacementScope, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementBucket {
	return assistantwire.UIPlacementBucket{
		Scope: scope, RegionID: messageProcessBlocks,
		Entries: []assistantwire.UIPlacementEntry{{ID: messageBackgroundActivity, Visibility: visibility}},
	}
}

func effectiveBackgroundVisibility(state assistantwire.UIPlacementState, scope assistantwire.UIPlacementScope) assistantwire.UIPlacementVisibility {
	return composerEntry(composerBucket(state.Effective, scope, messageProcessBlocks), messageBackgroundActivity).Visibility
}

func overrideBackgroundVisibility(state assistantwire.UIPlacementState, scope assistantwire.UIPlacementScope) assistantwire.UIPlacementVisibility {
	for _, bucket := range state.Layout.Overrides {
		if bucket.Scope == scope && bucket.RegionID == messageProcessBlocks {
			return composerEntry(bucket, messageBackgroundActivity).Visibility
		}
	}
	return ""
}

func clearNarrowBackgroundOp(scope assistantwire.UIPlacementScope) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op:     assistantwire.UIPlacementOpClearOverride,
		Target: &assistantwire.UIPlacementTarget{Scope: scope, RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
		Leaf:   assistantwire.UIPlacementLeafVisibility,
	}
}

// TestBackgroundActivityLegacyNarrowOverridePresetUndoRestoresCanonical is the blueprint's end-to-end regression: a
// legacy row with the fold leaf only at ios:compact=pinned while canonical is expanded must read pinned on both the
// global and narrow sheets, compact_focus must fold canonical to hidden and bind a preset undo, and undo must restore
// the narrow pre-image AND sync canonical back to expanded so a later GET stays pinned.
func TestBackgroundActivityLegacyNarrowOverridePresetUndoRestoresCanonical(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overrides []assistantwire.UIPlacementBucket
	}{
		{name: "narrow only global at baseline", overrides: []assistantwire.UIPlacementBucket{
			narrowBackgroundBucket("ios:compact", pinned),
		}},
		{name: "explicit global hidden plus narrow pinned", overrides: []assistantwire.UIPlacementBucket{
			narrowBackgroundBucket("global", hidden),
			narrowBackgroundBucket("ios:compact", pinned),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBackgroundRouteFixture(t)
			f.seedLegacyBackgroundRow(t, tc.overrides...)
			f.folded = false // canonical main_background_folded=false (expanded)

			before := f.get(t, legacyPath)
			if got := effectiveBackgroundVisibility(before, "global"); got != pinned {
				t.Fatalf("GET global effective = %q, want pinned", got)
			}
			if got := effectiveBackgroundVisibility(before, "ios:compact"); got != pinned {
				t.Fatalf("GET ios:compact effective = %q, want pinned", got)
			}
			if got := overrideBackgroundVisibility(before, "global"); got != pinned {
				t.Fatalf("GET global override = %q, want synthesized/rewritten pinned", got)
			}
			if got := overrideBackgroundVisibility(before, "ios:compact"); got != pinned {
				t.Fatalf("GET ios:compact override = %q, want pinned", got)
			}

			// compact_focus: fold the global switch and clear the legacy narrow override, tagged with the preset id.
			applyOps := []assistantwire.UIPlacementOp{backgroundOp(hidden), clearNarrowBackgroundOp("ios:compact")}
			body := presetPatchBody(t, f.owner, before.Layout.Revision, CompactFocusPresetID, applyOps)
			applied := response[assistantwire.UIPlacementReceipt](t,
				uiPlacementRequest(f.mux, http.MethodPatch, legacyPath, f.owner.HubScope, "full", body), http.StatusOK)
			if applied.ProtectedUndo == nil || applied.ProtectedUndo.PresetID != CompactFocusPresetID {
				t.Fatalf("compact_focus must bind a protected preset undo: %+v", applied.ProtectedUndo)
			}
			if f.folded != true {
				t.Fatalf("compact_focus must fold canonical to true, folded=%v", f.folded)
			}

			// Undo restores the pre-image and must sync canonical back to expanded.
			undoBody := puUndoBody(t, f.owner, applied.Layout.Revision)
			response[assistantwire.UIPlacementReceipt](t,
				uiPlacementRequest(f.mux, http.MethodPatch, legacyPath, f.owner.HubScope, "full", undoBody), http.StatusOK)
			if f.folded != false {
				t.Fatalf("undo must restore canonical folded=false, got folded=%v", f.folded)
			}

			after := f.get(t, legacyPath)
			if got := effectiveBackgroundVisibility(after, "global"); got != pinned {
				t.Fatalf("post-undo GET global = %q, want pinned", got)
			}
			if got := effectiveBackgroundVisibility(after, "ios:compact"); got != pinned {
				t.Fatalf("post-undo GET ios:compact = %q, want pinned", got)
			}
			if got := overrideBackgroundVisibility(after, "global"); got != pinned {
				t.Fatalf("post-undo global override = %q, want pinned", got)
			}
			if got := overrideBackgroundVisibility(after, "ios:compact"); got != pinned {
				t.Fatalf("post-undo ios:compact override = %q, want pinned", got)
			}
		})
	}
}

// A narrow-only clear (the sole narrow override removed) followed by the protected undo must restore the canonical
// expanded value even though the narrow sheet is the only scope that moved.
func TestBackgroundActivityNarrowOnlyClearThenUndoRestoresCanonical(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	f.seedLegacyBackgroundRow(t, narrowBackgroundBucket("ios:compact", pinned))
	f.folded = false

	state := f.get(t, legacyPath)
	clearBody := presetPatchBody(t, f.owner, state.Layout.Revision, CompactFocusPresetID,
		[]assistantwire.UIPlacementOp{clearNarrowBackgroundOp("ios:compact")})
	applied := response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(f.mux, http.MethodPatch, legacyPath, f.owner.HubScope, "full", clearBody), http.StatusOK)
	if applied.ProtectedUndo == nil {
		t.Fatalf("tagged narrow clear must capture a protected undo: %+v", applied.ProtectedUndo)
	}
	if f.folded != true {
		t.Fatalf("narrow clear must sync canonical to folded=true, got %v", f.folded)
	}

	undoBody := puUndoBody(t, f.owner, applied.Layout.Revision)
	response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(f.mux, http.MethodPatch, legacyPath, f.owner.HubScope, "full", undoBody), http.StatusOK)
	if f.folded != false {
		t.Fatalf("undo after narrow clear must restore folded=false, got %v", f.folded)
	}
	after := f.get(t, legacyPath)
	if got := effectiveBackgroundVisibility(after, "ios:compact"); got != pinned {
		t.Fatalf("post-undo ios:compact = %q, want pinned", got)
	}
}

// An unrelated move edit on a row that carries an untouched narrow override must not sync the canonical fold value
// changed out of band.
func TestBackgroundActivityNarrowOverrideReorderDoesNotClobberOutOfBand(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	f.seedLegacyBackgroundRow(t,
		narrowBackgroundBucket("global", pinned),
		narrowBackgroundBucket("ios:compact", pinned),
	)
	f.folded = false
	state := f.get(t, legacyPath)

	// Another surface folds canonical to hidden while every stored leaf stays pinned.
	f.folded = true
	writes := f.writes
	reorder := assistantwire.UIPlacementOp{
		Op:       assistantwire.UIPlacementOpMoveBefore,
		Target:   backgroundTarget(),
		BeforeID: "core/message.thinking-block",
	}
	f.patch(t, legacyPath, state.Layout.Revision, http.StatusOK, reorder)
	if f.writes != writes {
		t.Fatalf("reorder triggered %d bridge writes, want 0", f.writes-writes)
	}
	if f.folded != true {
		t.Fatalf("reorder clobbered out-of-band canonical to %v, want true", f.folded)
	}
}

// An older client toggling the leaf in a legacy narrow scope (harmony:compact=pinned) while global is hidden must
// sync the canonical fold bool to expanded, not the stale global hidden value.
func TestBackgroundActivityLegacyNarrowSetVisibilitySyncsCanonical(t *testing.T) {
	f := newBackgroundRouteFixture(t)
	state := f.get(t, legacyPath) // canonical folded=true, global baseline hidden
	writes := f.writes

	target := &assistantwire.UIPlacementTarget{Scope: "harmony:compact", RegionID: messageProcessBlocks, ID: messageBackgroundActivity}
	narrowSet := assistantwire.UIPlacementOp{
		Op:         assistantwire.UIPlacementOpSetVisibility,
		Target:     target,
		Visibility: pinned,
	}
	f.patch(t, legacyPath, state.Layout.Revision, http.StatusOK, narrowSet)
	if f.writes != writes+1 {
		t.Fatalf("narrow set triggered %d writes, want %d", f.writes-writes, 1)
	}
	if f.folded != false {
		t.Fatalf("legacy narrow set must sync canonical to expanded (folded=false), got folded=%v", f.folded)
	}
}

// The pure decision must resolve a scope that is absent from one projection through its ancestor chain, and must
// fall back to afterGlobal when moved narrow scopes disagree.
func TestBackgroundSyncDecisionScopeFallbacks(t *testing.T) {
	t.Run("absent restored narrow scope resolves via form factor then global", func(t *testing.T) {
		before := map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{
			"global": hidden, "compact": hidden,
		}
		after := map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{
			"global": hidden, "compact": hidden, "ios:compact": pinned,
		}
		target := backgroundSyncDecision(before, true, after, true, nil)
		if target != pinned {
			t.Fatalf("decision = %q, want pinned from restored ios:compact", target)
		}
	})

	t.Run("absent cleared narrow scope resolves via ancestor hidden", func(t *testing.T) {
		before := map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{
			"global": hidden, "compact": hidden, "ios:compact": pinned,
		}
		after := map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{
			"global": hidden, "compact": hidden,
		}
		target := backgroundSyncDecision(before, true, after, true, nil)
		if target != hidden {
			t.Fatalf("decision = %q, want hidden inherited after clearing ios:compact", target)
		}
	})

	t.Run("disagreeing moved narrow scopes fall back to after global", func(t *testing.T) {
		before := map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{
			"global": hidden, "ios:compact": pinned, "android:compact": pinned,
		}
		after := map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{
			"global": hidden, "ios:compact": hidden, "android:compact": pinned,
		}
		target := backgroundSyncDecision(before, true, after, true, nil)
		if target != hidden {
			t.Fatalf("disagreeing narrow moves decision = %q, want afterGlobal hidden", target)
		}
	})

	t.Run("unrelated no-move untouched batch does not sync", func(t *testing.T) {
		before := map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{"global": pinned, "ios:compact": pinned}
		after := map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{"global": pinned, "ios:compact": pinned}
		if target := backgroundSyncDecision(before, true, after, true, nil); target != "" {
			t.Fatalf("no-move target = %q, want empty (no sync)", target)
		}
	})
}
