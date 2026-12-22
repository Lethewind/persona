package uiplacementshttp

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestTimelineConcurrentCommitsOneRevision runs the same optimistic transaction against two real DB connections.
// Different classes make lost updates observable: exactly one edit may commit and the loser must reread.
func TestTimelineConcurrentCommitsOneRevision(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	open := func() *db.DB {
		database, err := db.Open(t.Context(), dsn, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(database.Close)
		return database
	}
	firstStore, secondStore := open(), open()
	newMux := func(store Store) *http.ServeMux {
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store },
			func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil)
		return mux
	}
	firstMux, secondMux := newMux(firstStore), newMux(secondStore)
	read := func(mux http.Handler) assistantwire.UIPlacementState {
		w := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath+"?timeline=1", "timeline-db-hub", "full", nil)
		return response[assistantwire.UIPlacementState](t, w, http.StatusOK)
	}
	initial := read(firstMux)
	bodies := [][]byte{
		encode(t, timelinePatch(initial, timelinePositionOp("global", "mode_change", "inside"))),
		encode(t, timelinePatch(initial, timelinePositionOp("global", "device_handoff", "outside"))),
	}
	start := make(chan struct{})
	results := make(chan *httptestResponse, 2)
	for i, mux := range []*http.ServeMux{firstMux, secondMux} {
		go func() {
			<-start
			recorder := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+"?timeline=1",
				"timeline-db-hub", "full", bodies[i])
			results <- &httptestResponse{code: recorder.Code, body: recorder.Body.Bytes()}
		}()
	}
	close(start)
	var statuses []int
	for range 2 {
		result := <-results
		statuses = append(statuses, result.code)
	}
	if !((statuses[0] == http.StatusOK && statuses[1] == http.StatusConflict) ||
		(statuses[1] == http.StatusOK && statuses[0] == http.StatusConflict)) {
		t.Fatalf("concurrent statuses=%v, want one 200 and one 409", statuses)
	}
	committed := read(firstMux)
	if committed.Layout.Revision == initial.Layout.Revision {
		t.Fatal("committed revision did not advance")
	}
	var foundMode, foundHandoff bool
	for _, bucket := range committed.Layout.Timeline.Overrides {
		for _, entry := range bucket.Entries {
			foundMode = foundMode || entry.ClassID == "mode_change" && entry.Position == "inside"
			foundHandoff = foundHandoff || entry.ClassID == "device_handoff" && entry.Position == "outside"
		}
	}
	if foundMode == foundHandoff {
		t.Fatalf("expected exactly one winner, mode=%v handoff=%v: %+v", foundMode, foundHandoff, committed.Layout.Timeline)
	}
}

// httptestResponse keeps the goroutine result independent of the recorder after the handler returns.
type httptestResponse struct {
	code int
	body []byte
}
