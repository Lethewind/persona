package uiplacementshttp

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// puTestMux wires a MemStore with a legacy baseline that predates the Android Find binding, so the grouped adoption
// has a real layout delta. It returns the mux, store and an event sink.
func puTestMux(t *testing.T, events chan<- assistantwire.UIPlacementInvalidation) (*http.ServeMux, *platformtest.MemStore) {
	t.Helper()
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store },
		func(ctx context.Context, event assistantwire.UIPlacementInvalidation) {
			if events != nil {
				events <- event
			}
		},
		func() []assistantwire.UIPlacementBucket {
			return []assistantwire.UIPlacementBucket{{
				Scope: "global", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{{
					ID: ConversationTasks, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
					Visibility: assistantwire.UIPlacementVisibilityPinned,
				}},
			}}
		})
	return mux, store
}

func puCall(mux http.Handler, method string, body []byte) *httptest.ResponseRecorder {
	return uiPlacementRequest(mux, method, assistantwire.UIPlacementsPath, "example-hub", "full", body)
}

func puAdoptAndroidFind(t *testing.T, state assistantwire.UIPlacementState) []byte {
	t.Helper()
	target := assistantwire.UIPlacementTarget{Scope: "android:compact", RegionID: ConversationHeader, ID: conversationFind}
	op := assistantwire.UIPlacementOp{
		Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
		Revision:             state.Layout.Revision,
		RecommendationDigest: state.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{{
			Target: target, Leaf: assistantwire.UIPlacementLeafBinding,
		}},
	}
	return encode(t, assistantwire.UIPlacementPatch{
		Owner: state.Layout.Owner, Revision: state.Layout.Revision, Operations: []assistantwire.UIPlacementOp{op},
	})
}

func puUndoBody(t *testing.T, owner assistantwire.UIPlacementOwnerRef, revision assistantwire.UIPlacementRevision) []byte {
	t.Helper()
	return encode(t, assistantwire.UIPlacementPatch{
		Owner: owner, Revision: revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: revision,
		}},
	})
}

func TestProtectedUndoHTTPAdoptProjectsUndoAndRestores(t *testing.T) {
	events := make(chan assistantwire.UIPlacementInvalidation, 8)
	mux, _ := puTestMux(t, events)

	initial := response[assistantwire.UIPlacementState](t, puCall(mux, http.MethodGet, nil), http.StatusOK)
	if initial.ProtectedUndo != nil {
		t.Fatal("fresh row must not advertise a protected undo")
	}

	adopted := response[assistantwire.UIPlacementReceipt](t,
		puCall(mux, http.MethodPatch, puAdoptAndroidFind(t, initial)), http.StatusOK)
	if adopted.ProtectedUndo == nil || adopted.ProtectedUndo.Revision != adopted.Layout.Revision {
		t.Fatalf("adoption receipt missing matching protected undo: %+v", adopted.ProtectedUndo)
	}
	if len(adopted.ProtectedUndo.Scopes) != 1 || adopted.ProtectedUndo.Scopes[0] != "android:compact" {
		t.Fatalf("adoption undo scopes = %v, want [android:compact]", adopted.ProtectedUndo.Scopes)
	}

	projected := response[assistantwire.UIPlacementState](t, puCall(mux, http.MethodGet, nil), http.StatusOK)
	if projected.ProtectedUndo == nil || projected.ProtectedUndo.Revision != adopted.Layout.Revision {
		t.Fatalf("GET must project the available protected undo: %+v", projected.ProtectedUndo)
	}

	// The adoption already published one invalidation; consume it so the next event is the undo broadcast.
	adoptEvent := <-events
	if adoptEvent.Revision != adopted.Layout.Revision {
		t.Fatalf("adoption event revision = %s, want %s", adoptEvent.Revision, adopted.Layout.Revision)
	}

	undone := response[assistantwire.UIPlacementReceipt](t,
		puCall(mux, http.MethodPatch, puUndoBody(t, initial.Layout.Owner, adopted.Layout.Revision)), http.StatusOK)
	if undone.ProtectedUndo != nil {
		t.Fatal("undo receipt must not carry a consumed protected undo")
	}
	if undone.Layout.Revision == adopted.Layout.Revision {
		t.Fatal("undo must mint a fresh revision")
	}
	if !reflect.DeepEqual(undone.Layout.Baseline, initial.Layout.Baseline) ||
		!reflect.DeepEqual(undone.Layout.Overrides, initial.Layout.Overrides) {
		t.Fatalf("undo did not restore the pre-adoption sheets\nwant baseline=%#v overrides=%#v\ngot  baseline=%#v overrides=%#v",
			initial.Layout.Baseline, initial.Layout.Overrides, undone.Layout.Baseline, undone.Layout.Overrides)
	}

	event := <-events
	if event.Revision != undone.Layout.Revision || len(event.Scopes) != 1 || event.Scopes[0] != "android:compact" {
		t.Fatalf("undo invalidation = %+v, want revision %s scopes [android:compact]", event, undone.Layout.Revision)
	}

	after := response[assistantwire.UIPlacementState](t, puCall(mux, http.MethodGet, nil), http.StatusOK)
	if after.ProtectedUndo != nil {
		t.Fatal("GET after undo still advertises a protected undo")
	}
	replay := response[assistantwire.UIPlacementRejection](t,
		puCall(mux, http.MethodPatch, puUndoBody(t, initial.Layout.Owner, adopted.Layout.Revision)), http.StatusConflict)
	if replay.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !replay.Reread {
		t.Fatalf("replay rejection = %+v", replay)
	}
}

func TestProtectedUndoHTTPConflictAfterConcurrentEdit(t *testing.T) {
	mux, store := puTestMux(t, nil)

	initial := response[assistantwire.UIPlacementState](t, puCall(mux, http.MethodGet, nil), http.StatusOK)
	adopted := response[assistantwire.UIPlacementReceipt](t,
		puCall(mux, http.MethodPatch, puAdoptAndroidFind(t, initial)), http.StatusOK)
	key := settingKey(initial.Layout.Owner)

	editBody := encode(t, assistantwire.UIPlacementPatch{
		Owner: initial.Layout.Owner, Revision: adopted.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{setLimit(ConversationHeader, 7)},
	})
	edited := response[assistantwire.UIPlacementReceipt](t, puCall(mux, http.MethodPatch, editBody), http.StatusOK)
	beforeConflict, _ := store.Raw(key)

	// The undo op still carries the adoption revision while the row has moved: fail closed with reread and no write.
	undoBody := puUndoBody(t, initial.Layout.Owner, adopted.Layout.Revision)
	rejection := response[assistantwire.UIPlacementRejection](t, puCall(mux, http.MethodPatch, undoBody), http.StatusConflict)
	if rejection.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !rejection.Reread {
		t.Fatalf("concurrent-edit undo rejection = %+v", rejection)
	}
	afterConflict, _ := store.Raw(key)
	if !bytes.Equal(afterConflict, beforeConflict) {
		t.Fatal("conflicting undo mutated the stored row")
	}

	// An undo whose op revision matches the current row but whose marker was cleared by the ordinary edit also 409s.
	staleOp := puUndoBody(t, initial.Layout.Owner, edited.Layout.Revision)
	stale := response[assistantwire.UIPlacementRejection](t, puCall(mux, http.MethodPatch, staleOp), http.StatusConflict)
	if stale.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !stale.Reread {
		t.Fatalf("marker-cleared undo = %+v", stale)
	}
}

// TestProtectedUndoHTTPRequiresPatchBaseRevision verifies the patch top-level revision contract end to end: an
// omitted or stale base revision (even with a correct per-operation revision) is a fail-closed 409 reread that neither
// writes the row nor consumes the marker.
func TestProtectedUndoHTTPRequiresPatchBaseRevision(t *testing.T) {
	mux, store := puTestMux(t, nil)

	initial := response[assistantwire.UIPlacementState](t, puCall(mux, http.MethodGet, nil), http.StatusOK)
	adopted := response[assistantwire.UIPlacementReceipt](t,
		puCall(mux, http.MethodPatch, puAdoptAndroidFind(t, initial)), http.StatusOK)
	key := settingKey(initial.Layout.Owner)
	before, _ := store.Raw(key)

	// The op revision is correct, but the patch omits the top-level base revision.
	missingBase := encode(t, map[string]any{
		"owner": initial.Layout.Owner,
		"operations": []any{map[string]any{
			"op":       "undo_grouped_adoption",
			"revision": adopted.Layout.Revision,
		}},
	})
	missing := response[assistantwire.UIPlacementRejection](t, puCall(mux, http.MethodPatch, missingBase), http.StatusConflict)
	if missing.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !missing.Reread {
		t.Fatalf("missing base revision undo = %+v", missing)
	}
	afterMissing, _ := store.Raw(key)
	if !bytes.Equal(afterMissing, before) {
		t.Fatal("undo with missing base revision mutated the stored row")
	}

	// The patch carries a stale top-level revision while the op revision matches the current row.
	staleBase := encode(t, assistantwire.UIPlacementPatch{
		Owner:    initial.Layout.Owner,
		Revision: initial.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: adopted.Layout.Revision,
		}},
	})
	stale := response[assistantwire.UIPlacementRejection](t, puCall(mux, http.MethodPatch, staleBase), http.StatusConflict)
	if stale.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !stale.Reread {
		t.Fatalf("stale base revision undo = %+v", stale)
	}
	afterStale, _ := store.Raw(key)
	if !bytes.Equal(afterStale, before) {
		t.Fatal("undo with stale base revision mutated the stored row")
	}

	// The marker is still available: the exact matching undo succeeds after both rejected attempts.
	ok := response[assistantwire.UIPlacementReceipt](t,
		puCall(mux, http.MethodPatch, puUndoBody(t, initial.Layout.Owner, adopted.Layout.Revision)), http.StatusOK)
	if ok.ProtectedUndo != nil {
		t.Fatal("marker should still be consumable after rejected base-revision attempts")
	}
}
