package uiplacementshttp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type timelineBridgeCounter struct {
	reads  atomic.Int64
	writes atomic.Int64
	folded atomic.Bool
}

func (c *timelineBridgeCounter) bridge() *BackgroundActivityBridge {
	return NewBackgroundActivityBridge(
		func(context.Context) (bool, error) {
			c.reads.Add(1)
			return c.folded.Load(), nil
		},
		func(_ context.Context, folded bool) error {
			c.writes.Add(1)
			c.folded.Store(folded)
			return nil
		},
	)
}

type timelineFixture struct {
	mux       *http.ServeMux
	store     *platformtest.MemStore
	updateErr error
	bridge    *timelineBridgeCounter
	events    atomic.Int64
	owner     assistantwire.UIPlacementOwnerRef
	hub       string
	manager   string
}

func newTimelineFixture(t *testing.T) *timelineFixture {
	t.Helper()
	store := &platformtest.MemStore{}
	bridge := &timelineBridgeCounter{}
	bridge.folded.Store(true)
	f := &timelineFixture{store: store, bridge: bridge, hub: "timeline-hub", manager: "assistant"}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), f.manager, func() Store {
		if f.updateErr != nil {
			return failingTimelineStore{MemStore: store, err: f.updateErr}
		}
		return store
	},
		func(context.Context, assistantwire.UIPlacementInvalidation) { f.events.Add(1) }, nil,
		WithBackgroundActivityBridge(bridge.bridge()))
	f.mux = mux
	return f
}

func (f *timelineFixture) request(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		raw = encode(t, body)
	}
	return uiPlacementRequest(f.mux, method, path, f.hub, "full", raw)
}

func (f *timelineFixture) get(t *testing.T, query string) assistantwire.UIPlacementState {
	t.Helper()
	w := f.request(t, http.MethodGet, assistantwire.UIPlacementsPath+query, nil)
	state := response[assistantwire.UIPlacementState](t, w, http.StatusOK)
	f.owner = state.Layout.Owner
	return state
}

func timelinePatch(state assistantwire.UIPlacementState, ops ...assistantwire.UIPlacementOp) assistantwire.UIPlacementPatch {
	return assistantwire.UIPlacementPatch{Owner: state.Layout.Owner, Revision: state.Layout.Revision, Operations: ops}
}

func timelineAdoptionOp(state assistantwire.UIPlacementState) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpAdoptTimelineBaseline, Revision: state.Layout.Revision,
		RecommendationDigest: state.Recommendation.Digest,
	}
}

func timelinePositionOp(scope assistantwire.UIPlacementScope, class assistantwire.UIPlacementTimelineClassID, position assistantwire.UIPlacementTimelinePosition) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpSetTimelinePosition, Scope: scope, ClassID: class, Position: position}
}

func timelineSceneOp(scope assistantwire.UIPlacementScope, disclosure assistantwire.UIPlacementTimelineDisclosure, grouping assistantwire.UIPlacementTimelineGrouping, style assistantwire.UIPlacementTimelineStyle) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpSetTimelineScene, Scope: scope,
		InitialDisclosure: disclosure, Grouping: grouping, Style: style,
	}
}

func (f *timelineFixture) raw(t *testing.T) json.RawMessage {
	t.Helper()
	var raw json.RawMessage
	if ok, err := f.store.Setting(t.Context(), settingKey(f.owner), &raw); err != nil || !ok {
		t.Fatalf("read stored row: found=%v err=%v", ok, err)
	}
	return raw
}

func TestTimelineNegotiationOmitsLegacyBodiesAndRejectsPrivateQuery(t *testing.T) {
	f := newTimelineFixture(t)
	legacy := f.get(t, "")
	raw := f.request(t, http.MethodGet, assistantwire.UIPlacementsPath, nil).Body.String()
	if json.Valid([]byte(raw)) && containsJSONMember(raw, "timeline") {
		t.Fatalf("legacy GET exposed timeline: %s", raw)
	}
	presentation := f.get(t, "?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1)
	if presentation.Layout.Timeline != nil || presentation.Recommendation.Timeline != nil {
		t.Fatal("presentation-only GET exposed timeline")
	}
	combined := f.get(t, "?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1+"&timeline=1")
	if combined.Layout.Timeline == nil || combined.Recommendation.Timeline == nil || combined.Recommendation.EntryChoices == nil {
		t.Fatal("combined presentation and timeline GET did not include both sections")
	}
	for _, query := range []string{"?timeline=invalid", "?timeline=0", "?timeline=1&timeline=1"} {
		w := f.request(t, http.MethodGet, assistantwire.UIPlacementsPath+query, nil)
		response[assistantwire.UIPlacementRejection](t, w, http.StatusBadRequest)
	}
	privatePath := "/api/v1/managers/" + f.manager + "/navigation/placements?timeline=1"
	if w := f.request(t, http.MethodGet, privatePath, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("private timeline GET status=%d body=%s", w.Code, w.Body)
	}
	unavailable := http.NewServeMux()
	Routes(muxBinder(unavailable), f.manager, func() Store { return nil }, nil, nil)
	for _, query := range []string{"?timeline=1", "?timeline=0"} {
		w := uiPlacementRequest(unavailable, http.MethodGet, "/api/v1/managers/"+f.manager+"/navigation/placements"+query, f.hub, "full", nil)
		response[assistantwire.UIPlacementRejection](t, w, http.StatusBadRequest)
	}

	negotiated := f.get(t, "?timeline=1")
	if negotiated.Layout.Timeline == nil || negotiated.Layout.Timeline.Baseline == nil || negotiated.Layout.Timeline.Adopted {
		t.Fatalf("first negotiated layout timeline=%+v", negotiated.Layout.Timeline)
	}
	if negotiated.Recommendation.Timeline == nil || len(negotiated.Recommendation.Timeline.Catalog) != 18 {
		t.Fatalf("timeline recommendation=%+v", negotiated.Recommendation.Timeline)
	}
	if negotiated.Recommendation.Digest == legacy.Recommendation.Digest || negotiated.Recommendation.Digest == presentation.Recommendation.Digest {
		t.Fatal("timeline recommendation did not participate in digest")
	}
	digest := negotiated.Recommendation.Digest
	negotiated.Recommendation.Digest = ""
	if want := fmt.Sprintf("%x", sha256.Sum256(encode(t, negotiated.Recommendation))); digest != want {
		t.Fatalf("timeline digest %s does not match its recommendation %s", digest, want)
	}
}

func containsJSONMember(raw, member string) bool {
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return false
	}
	return jsonHasMember(value, member)
}

func jsonHasMember(value any, member string) bool {
	switch typed := value.(type) {
	case map[string]any:
		if _, ok := typed[member]; ok {
			return true
		}
		for _, child := range typed {
			if jsonHasMember(child, member) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if jsonHasMember(child, member) {
				return true
			}
		}
	}
	return false
}

func TestTimelineAdoptionSeedsFoldOnceAndWritesNoProfile(t *testing.T) {
	f := newTimelineFixture(t)
	state := f.get(t, "?timeline=1")
	f.bridge.reads.Store(0)
	patch := timelinePatch(state, timelineAdoptionOp(state))
	receipt := response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath+"?timeline=1", patch), http.StatusOK)
	if !receipt.Layout.Timeline.Adopted || len(receipt.Layout.Timeline.Baseline) != 1 {
		t.Fatalf("adopted timeline=%+v", receipt.Layout.Timeline)
	}
	entries := map[assistantwire.UIPlacementTimelineClassID]assistantwire.UIPlacementTimelinePosition{}
	for _, entry := range receipt.Layout.Timeline.Baseline[0].Entries {
		entries[entry.ClassID] = entry.Position
	}
	if entries[assistantwire.UIPlacementTimelineClassIDSupervision] != "inside" ||
		entries[assistantwire.UIPlacementTimelineClassIDSettledDispatch] != "outside" {
		t.Fatalf("fold seed positions=%+v", entries)
	}
	if f.bridge.reads.Load() != 1 || f.bridge.writes.Load() != 0 {
		t.Fatalf("first adoption bridge reads=%d writes=%d", f.bridge.reads.Load(), f.bridge.writes.Load())
	}

	// A later adoption and out-of-band fold change must not read or write the legacy value.
	f.bridge.folded.Store(false)
	secondState := f.get(t, "?timeline=1")
	readsBeforeSecondAdoption := f.bridge.reads.Load()
	second := timelinePatch(secondState, timelineAdoptionOp(secondState))
	response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, second), http.StatusOK)
	if f.bridge.reads.Load() != readsBeforeSecondAdoption || f.bridge.writes.Load() != 0 {
		t.Fatalf("later adoption bridge reads=%d (before %d) writes=%d", f.bridge.reads.Load(), readsBeforeSecondAdoption, f.bridge.writes.Load())
	}

	current := f.get(t, "?timeline=1")
	readsBeforeEdit := f.bridge.reads.Load()
	edit := timelinePatch(current,
		timelinePositionOp("web:regular", assistantwire.UIPlacementTimelineClassIDModeChange, "inside"),
		timelineSceneOp("web:regular", "expanded", "same_class", "card"))
	edited := response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, edit), http.StatusOK)
	if edited.Layout.Revision == current.Layout.Revision || f.bridge.writes.Load() != 0 {
		t.Fatalf("timeline edit revision=%s writes=%d", edited.Layout.Revision, f.bridge.writes.Load())
	}
	if f.bridge.reads.Load() != readsBeforeEdit {
		t.Fatalf("timeline edit unexpectedly read profile: %d (before %d)", f.bridge.reads.Load(), readsBeforeEdit)
	}
}

func TestTimelineProtectedUndoRestoresRowWithoutProfileWrite(t *testing.T) {
	f := newTimelineFixture(t)
	before := f.get(t, "?timeline=1")
	f.bridge.reads.Store(0)
	beforeRaw := f.raw(t)
	receipt := response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, timelinePatch(before, timelineAdoptionOp(before))), http.StatusOK)
	if receipt.ProtectedUndo == nil {
		t.Fatal("adoption did not expose protected undo")
	}
	undo := assistantwire.UIPlacementPatch{Owner: before.Layout.Owner, Revision: receipt.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: receipt.Layout.Revision,
		}}}
	undone := response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath+"?timeline=1", undo), http.StatusOK)
	if undone.Layout.Timeline == nil || undone.Layout.Timeline.Adopted {
		t.Fatalf("undo timeline=%+v", undone.Layout.Timeline)
	}
	var gotRow, wantRow map[string]json.RawMessage
	if err := json.Unmarshal(f.raw(t), &gotRow); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(beforeRaw, &wantRow); err != nil {
		t.Fatal(err)
	}
	delete(gotRow, "revision")
	delete(wantRow, "revision")
	delete(gotRow, "protected_undo")
	delete(wantRow, "protected_undo")
	gotJSON, _ := json.Marshal(gotRow)
	wantJSON, _ := json.Marshal(wantRow)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("undo did not restore the pre-image:\ngot  %s\nwant %s", gotJSON, wantJSON)
	}
	if f.bridge.writes.Load() != 0 || f.bridge.reads.Load() != 1 {
		t.Fatalf("undo bridge reads=%d writes=%d", f.bridge.reads.Load(), f.bridge.writes.Load())
	}
}

func TestTimelineRejectsHardLockedAndInvalidBatchesAtomically(t *testing.T) {
	f := newTimelineFixture(t)
	state := f.get(t, "?timeline=1")
	baseRaw := f.raw(t)
	baseRevision := state.Layout.Revision
	tests := [][]assistantwire.UIPlacementOp{
		{timelinePositionOp("global", "protected", "inside")},
		{timelinePositionOp("global", "unknown", "outside")},
		{timelinePositionOp("global", "not_registered", "inside")},
		{timelinePositionOp("not-a-scope", "mode_change", "inside")},
		{timelinePositionOp("global", "mode_change", "bad-position")},
		{{Op: assistantwire.UIPlacementOpClearTimelineOverride, Scope: "global", TimelineLeaf: timelineLeafPtr("position")}},
		{{Op: assistantwire.UIPlacementOpClearTimelineOverride, Scope: "global", TimelineLeaf: timelineLeafPtr("style"), ClassID: "mode_change"}},
		{{Op: assistantwire.UIPlacementOpSetTimelineScene, Scope: "global"}},
	}
	for _, ops := range tests {
		// Include a valid edit first: a later invalid command must not partially commit the batch.
		batch := append([]assistantwire.UIPlacementOp{
			timelinePositionOp("global", "mode_change", "inside"),
		}, ops...)
		w := f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, timelinePatch(state, batch...))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid timeline batch status=%d body=%s", w.Code, w.Body)
		}
	}
	if got := string(f.raw(t)); got != string(baseRaw) {
		t.Fatalf("invalid batches changed row:\ngot  %s\nwant %s", got, baseRaw)
	}
	current := f.get(t, "")
	if current.Layout.Revision != baseRevision || f.events.Load() != 0 || f.bridge.writes.Load() != 0 {
		t.Fatalf("revision=%s events=%d writes=%d", current.Layout.Revision, f.events.Load(), f.bridge.writes.Load())
	}
}

func timelineLeafPtr(value assistantwire.UIPlacementTimelineLeaf) *assistantwire.UIPlacementTimelineLeaf {
	return &value
}

type failingTimelineStore struct {
	*platformtest.MemStore
	err error
}

func (s failingTimelineStore) UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	return nil, s.err
}

func TestTimelineUpdateFailureDoesNotPublishOrWriteProfile(t *testing.T) {
	f := newTimelineFixture(t)
	state := f.get(t, "?timeline=1")
	before := f.raw(t)
	f.updateErr = errors.New("injected update failure")
	patch := timelinePatch(state, timelinePositionOp("global", "mode_change", "inside"))
	w := f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, patch)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
	if got := f.raw(t); string(got) != string(before) {
		t.Fatalf("failed update changed row:\ngot  %s\nwant %s", got, before)
	}
	if f.events.Load() != 0 || f.bridge.writes.Load() != 0 {
		t.Fatalf("events=%d profile writes=%d", f.events.Load(), f.bridge.writes.Load())
	}
}

func TestTimelineFirstAdoptionWithFoldOffSeedsOutside(t *testing.T) {
	f := newTimelineFixture(t)
	f.bridge.folded.Store(false)
	state := f.get(t, "?timeline=1")
	f.bridge.reads.Store(0)
	receipt := response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, timelinePatch(state, timelineAdoptionOp(state))), http.StatusOK)
	for _, entry := range receipt.Layout.Timeline.Baseline[0].Entries {
		switch entry.ClassID {
		case assistantwire.UIPlacementTimelineClassIDSupervision,
			assistantwire.UIPlacementTimelineClassIDConversationRelay,
			assistantwire.UIPlacementTimelineClassIDPatrolFollowup,
			assistantwire.UIPlacementTimelineClassIDScheduledTask,
			assistantwire.UIPlacementTimelineClassIDSettledApproval,
			assistantwire.UIPlacementTimelineClassIDExtensionInfo,
			assistantwire.UIPlacementTimelineClassIDTaskDoneNotice:
			if entry.Position != "outside" {
				t.Fatalf("class %s position=%s, want outside", entry.ClassID, entry.Position)
			}
		}
	}
	if f.bridge.reads.Load() != 1 || f.bridge.writes.Load() != 0 {
		t.Fatalf("reads=%d writes=%d", f.bridge.reads.Load(), f.bridge.writes.Load())
	}

	// Changing the old fold value and reading the row back must not move an adopted class.
	f.bridge.folded.Store(true)
	readBack := f.get(t, "?timeline=1")
	for _, bucket := range readBack.Layout.Timeline.Baseline {
		for _, entry := range bucket.Entries {
			if entry.ClassID == assistantwire.UIPlacementTimelineClassIDSupervision && entry.Position != "outside" {
				t.Fatalf("old fold change overwrote adopted position: %+v", entry)
			}
		}
	}
}

func TestLegacyPatchPreservesTimelineAndNestedUnknownMembers(t *testing.T) {
	f := newTimelineFixture(t)
	state := f.get(t, "?timeline=1")
	adopted := response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, timelinePatch(state,
			timelineAdoptionOp(state),
			timelinePositionOp("web:regular", "mode_change", "inside"))), http.StatusOK)
	_ = adopted
	injectTimelineUnknownMembers(t, f)

	legacyState := f.get(t, "")
	oldPatch := timelinePatch(legacyState, setLimit(ConversationHeader, 3))
	oldReceipt := response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, oldPatch), http.StatusOK)
	if containsJSONMember(encodeString(t, oldReceipt), "timeline") {
		t.Fatalf("legacy PATCH receipt exposed timeline: %+v", oldReceipt.Layout.Timeline)
	}
	row := decodeJSONMap(t, f.raw(t))
	for _, path := range [][]string{
		{"future_top"},
		{"timeline", "future_section"},
		{"timeline", "baseline", "0", "future_bucket"},
		{"timeline", "baseline", "0", "entries", "0", "future_entry"},
	} {
		if !jsonPathExists(row, path) {
			t.Fatalf("legacy write lost unknown member at %v in %s", path, f.raw(t))
		}
	}
	negotiated := f.get(t, "?timeline=1")
	if !negotiated.Layout.Timeline.Adopted || len(negotiated.Layout.Timeline.Overrides) != 1 {
		t.Fatalf("timeline was not preserved by legacy write: %+v", negotiated.Layout.Timeline)
	}
}

func encodeString(t *testing.T, value any) string {
	t.Helper()
	return string(encode(t, value))
}

func decodeJSONMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func jsonPathExists(value any, path []string) bool {
	current := value
	for _, part := range path {
		switch typed := current.(type) {
		case map[string]any:
			next, ok := typed[part]
			if !ok {
				return false
			}
			current = next
		case []any:
			var index int
			if _, err := fmt.Sscanf(part, "%d", &index); err != nil || index < 0 || index >= len(typed) {
				return false
			}
			current = typed[index]
		default:
			return false
		}
	}
	return true
}

func injectTimelineUnknownMembers(t *testing.T, f *timelineFixture) {
	t.Helper()
	key := settingKey(f.owner)
	_, err := f.store.UpdateSetting(t.Context(), key, func(raw json.RawMessage) (json.RawMessage, error) {
		row := decodeJSONMap(t, raw)
		row["future_top"] = map[string]any{"kept": true}
		section := row["timeline"].(map[string]any)
		section["future_section"] = "keep"
		baseline := section["baseline"].([]any)
		bucket := baseline[0].(map[string]any)
		bucket["future_bucket"] = "keep"
		entries := bucket["entries"].([]any)
		entry := entries[0].(map[string]any)
		entry["future_entry"] = "keep"
		section["baseline"] = baseline
		row["timeline"] = section
		return json.Marshal(row)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTimelineLostAcknowledgementRereadAndStaleRevisionConflict(t *testing.T) {
	f := newTimelineFixture(t)
	state := f.get(t, "?timeline=1")
	patch := timelinePatch(state, timelinePositionOp("global", "device_handoff", "inside"))
	response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, patch), http.StatusOK)

	reread := f.get(t, "?timeline=1")
	if reread.Layout.Revision == state.Layout.Revision {
		t.Fatal("reread did not observe committed revision")
	}
	found := false
	for _, bucket := range reread.Layout.Timeline.Overrides {
		for _, entry := range bucket.Entries {
			if entry.ClassID == "device_handoff" && entry.Position == "inside" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("committed timeline edit missing after reread: %+v", reread.Layout.Timeline)
	}
	conflict := response[assistantwire.UIPlacementRejection](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath, patch), http.StatusConflict)
	if conflict.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !conflict.Reread {
		t.Fatalf("stale retry=%+v", conflict)
	}
}

func TestPrivateOwnerRejectsTimelineWrites(t *testing.T) {
	f := newTimelineFixture(t)
	path := "/api/v1/managers/" + f.manager + "/navigation/placements"
	state := response[assistantwire.UIPlacementState](t,
		f.request(t, http.MethodGet, path, nil), http.StatusOK)
	beforeKey := settingKey(state.Layout.Owner)
	var before json.RawMessage
	if ok, err := f.store.Setting(t.Context(), beforeKey, &before); err != nil || !ok {
		t.Fatalf("private row: %v %v", ok, err)
	}
	patch := timelinePatch(state, timelinePositionOp("global", "mode_change", "inside"))
	w := f.request(t, http.MethodPatch, path, patch)
	response[assistantwire.UIPlacementRejection](t, w, http.StatusBadRequest)
	var after json.RawMessage
	if _, _ = f.store.Setting(t.Context(), beforeKey, &after); string(after) != string(before) {
		t.Fatal("private timeline write changed row")
	}
}

func TestTimelineCheckedProfileTransactionNeverWritesProfile(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newMemAtomicFixture(t, st)
	seedProfile(t, st, `{"main_background_folded":true,"future_profile_member":{"keep":true}}`)
	path := assistantwire.UIPlacementsPath + "?timeline=1"
	get := func() assistantwire.UIPlacementState {
		return response[assistantwire.UIPlacementState](t,
			uiPlacementRequest(f.mux, http.MethodGet, path, f.owner.HubScope, "full", nil), http.StatusOK)
	}
	patch := func(body assistantwire.UIPlacementPatch) *httptest.ResponseRecorder {
		return uiPlacementRequest(f.mux, http.MethodPatch, path, f.owner.HubScope, "full", encode(t, body))
	}
	state := get()
	beforeProfile := f.raw(t, backgroundActivityProfileKey)
	beforeProfileRevision := f.revisions(t)[backgroundActivityProfileKey]

	adopted := response[assistantwire.UIPlacementReceipt](t, patch(timelinePatch(state, timelineAdoptionOp(state))), http.StatusOK)
	edit := timelinePatch(state,
		timelinePositionOp("global", "mode_change", "inside"),
		timelineSceneOp("global", "expanded", "same_class", "card"))
	edit.Revision = adopted.Layout.Revision
	edited := response[assistantwire.UIPlacementReceipt](t, patch(edit), http.StatusOK)
	clearPosition := assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpClearTimelineOverride, Scope: "global",
		TimelineLeaf: timelineLeafPtr("position"), ClassID: "mode_change",
	}
	clearScene := assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpClearTimelineOverride, Scope: "global", TimelineLeaf: timelineLeafPtr("style"),
	}
	cleared := response[assistantwire.UIPlacementReceipt](t, patch(assistantwire.UIPlacementPatch{
		Owner: f.owner, Revision: edited.Layout.Revision, Operations: []assistantwire.UIPlacementOp{clearPosition, clearScene},
	}), http.StatusOK)
	if cleared.Layout.Timeline == nil {
		t.Fatal("timeline missing from negotiated receipt")
	}
	if f.profileChanges != 0 {
		t.Fatalf("profile change notifications=%d", f.profileChanges)
	}
	afterProfile := f.raw(t, backgroundActivityProfileKey)
	if string(afterProfile) != string(beforeProfile) {
		t.Fatalf("timeline writes changed profile: before=%s after=%s", beforeProfile, afterProfile)
	}
	if got := f.revisions(t)[backgroundActivityProfileKey]; got != beforeProfileRevision {
		t.Fatalf("profile revision advanced from %d to %d", beforeProfileRevision, got)
	}

	// A fresh adoption exposes its protected undo; restoring it must likewise skip the profile transaction.
	readoptedState := get()
	readopted := response[assistantwire.UIPlacementReceipt](t,
		patch(timelinePatch(readoptedState, timelineAdoptionOp(readoptedState))), http.StatusOK)
	undo := assistantwire.UIPlacementPatch{Owner: f.owner, Revision: readopted.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: readopted.Layout.Revision}}}
	response[assistantwire.UIPlacementReceipt](t, patch(undo), http.StatusOK)
	if f.profileChanges != 0 || string(f.raw(t, backgroundActivityProfileKey)) != string(beforeProfile) {
		t.Fatalf("undo touched profile: changes=%d raw=%s", f.profileChanges, f.raw(t, backgroundActivityProfileKey))
	}
}
