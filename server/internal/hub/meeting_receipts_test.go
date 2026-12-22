package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// reclaimingStore is clientOpsStore that takes back an unknown operation (db.DB.ReclaimClientOp).
type reclaimingStore struct{ *clientOpsStore }

func (s reclaimingStore) ReclaimClientOp(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.ops[id]
	if !ok || op.State != "unknown" {
		return false, nil
	}
	op.State = "pending"
	s.ops[id] = op
	return true, nil
}

// Just me and the follow-up keep a receipt derived from the body's id. The shared client-op check covers replay,
// conflicting bodies, passthrough and reclaim through the real Hub store.
func TestMeetingBodyIDReceipts(t *testing.T) {
	store := reclaimingStore{&clientOpsStore{ops: map[string]db.ClientOp{}}}
	h := &Hub{store: store}
	clientoptest.CheckBodyIDReceipts(t, h.withBodyIDReceipt, meetingJustMeOp, meetingFollowupOp, func() {
		store.mu.Lock()
		defer store.mu.Unlock()
		for id, op := range store.ops {
			if op.Kind == meetingFollowupOp {
				op.State, op.Result = "unknown", nil
				store.ops[id] = op
			}
		}
	})
}

// Extension delegation keeps the receipt on the manager selected by route ownership: a replay cannot fall back to
// the default manager or run the same id on a second manager.
func TestExtensionMeetingReceiptsStayWithSelectedManager(t *testing.T) {
	h, _, mux := newReceiptHub(t)
	h.bus.idents = &memIdents{}
	busMux := http.NewServeMux()
	h.busRoutes(busMux)
	srv := httptest.NewServer(busMux)
	t.Cleanup(srv.Close)
	assistant := connectFakeManager(t, h, srv, assistantwire.AssistantID)
	const otherID = "m-c5bmeeting"
	other := connectFakeManager(t, h, srv, otherID)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	report := &extwire.Report{APIs: []extwire.APIPrefix{{Prefix: "recordings", Routes: []string{"POST /{id}/just-me"}}}}
	h.keepExtReport(assistantwire.AssistantID, report)
	h.keepExtReport(otherID, report)
	path := "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"
	type answer struct{ Who, Code string }
	send := func(manager, body string, viaHeader ...bool) (int, answer) {
		return clientoptest.PostManagerJSON[answer](t, mux, h.cfg.Token, path, body, manager, len(viaHeader) > 0 && viaHeader[0])
	}
	bodyA := `{"id":"a0000000-0000-4000-8000-000000000011","text":"hello"}`
	if code, out := send("", bodyA); code != http.StatusOK || out.Who != assistantwire.AssistantID || assistant.accepts.Load() != 1 {
		t.Fatalf("assistant first: %d %v, calls=%d", code, out, assistant.accepts.Load())
	}
	if code, _ := send("", bodyA); code != http.StatusOK || assistant.accepts.Load() != 1 {
		t.Fatalf("assistant retry: %d, calls=%d", code, assistant.accepts.Load())
	}
	if code, out := send("", `{"id":"a0000000-0000-4000-8000-000000000011","text":"changed"}`); code != http.StatusConflict || out.Code != "op_id_reused" || assistant.accepts.Load() != 1 {
		t.Fatalf("assistant conflicting body: %d %v, calls=%d", code, out, assistant.accepts.Load())
	}
	for _, viaHeader := range []bool{true, false} {
		if code, out := send(otherID, bodyA, viaHeader); code != http.StatusConflict || out.Code != "op_id_reused" {
			t.Fatalf("same body id on another manager (header=%v): %d %v", viaHeader, code, out)
		}
	}
	if other.accepts.Load() != 0 || assistant.accepts.Load() != 1 {
		t.Fatalf("cross-manager replay ran a manager: assistant=%d other=%d", assistant.accepts.Load(), other.accepts.Load())
	}
	bodyB := `{"id":"b0000000-0000-4000-8000-000000000011","text":"hello"}`
	if code, out := send(otherID, bodyB); code != http.StatusOK || out.Who != otherID || other.accepts.Load() != 1 {
		t.Fatalf("other first: %d %v, calls=%d", code, out, other.accepts.Load())
	}
	if code, _ := send(otherID, bodyB); code != http.StatusOK || other.accepts.Load() != 1 || assistant.accepts.Load() != 1 {
		t.Fatalf("other retry crossed managers: assistant=%d other=%d", assistant.accepts.Load(), other.accepts.Load())
	}
}

// A Just me call the manager refused for sure keeps its definite answer for a later retry.
func TestMeetingJustMeReceiptReplaysFailures(t *testing.T) {
	clientoptest.CheckBodyIDFailureReplays(t, meetingJustMeOp, func() clientoptest.BodyIDFailureHarness {
		store := reclaimingStore{&clientOpsStore{ops: map[string]db.ClientOp{}}}
		h := &Hub{store: store}
		return clientoptest.BodyIDFailureHarness{Wrap: h.withBodyIDReceipt, Calls: &atomic.Int32{}}
	})
}

// A Just me turn's card (proto.Interaction.Private) is pushed as a health conversation's is: nothing of what it asks
// on the Lock Screen, and no answer buttons that would show its options.
func TestPrivateCardPush(t *testing.T) {
	ix := proto.Interaction{ID: "ix1", Kind: proto.IxQuestion, Summary: "SECRET question", SessionTitle: "SECRET title", Private: true,
		Questions: []proto.Question{{Question: "SECRET?", Options: []proto.QuestionOption{{Label: "SECRET yes"}}}}}
	out := interactionPayloadIn(i18n.En, ix, "server")
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "SECRET") {
		t.Fatalf("a private card's push says what it asks: %s", raw)
	}
	if _, ok := askQuestion(ix); ok {
		t.Fatal("a private card's push can answer it")
	}
}
