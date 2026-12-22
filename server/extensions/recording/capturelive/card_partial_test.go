package capturelive

import (
	"net/http"
	"testing"
)

func TestCardPartialUpdatePreservesOmittedCoordinates(t *testing.T) {
	s, _, docs := newTestService(t)
	h := s.Handler()
	const id = "rec-card-partial"
	putRecording(t, h, id, putRequest{Title: "meeting"})

	updateCard := func(req cardRequest) {
		t.Helper()
		rec := doJSON(t, h, http.MethodPut, "/capture/recordings/"+id+"/card", testToken, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("card update status = %d body=%s", rec.Code, rec.Body.String())
		}
	}
	assertCard := func(wantMessage, wantChat string) {
		t.Helper()

		rec := doJSON(t, h, http.MethodGet, "/capture/recordings/"+id+"/snapshot", testToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("snapshot status = %d body=%s", rec.Code, rec.Body.String())
		}
		var snap snapshotWire
		decodeBody(t, rec, &snap)
		if snap.CardMessageID != wantMessage || snap.CardChatID != wantChat {
			t.Fatalf("snapshot card = %q/%q, want %q/%q",
				snap.CardMessageID, snap.CardChatID, wantMessage, wantChat)
		}

		rec = doJSON(t, h, http.MethodGet, "/capture/active?kind=lark", testToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("active status = %d body=%s", rec.Code, rec.Body.String())
		}
		var active activeResponse
		decodeBody(t, rec, &active)
		found := false
		for _, item := range active.Active {
			if item.ID != id {
				continue
			}
			found = true
			if item.Capture.CardMessageID != wantMessage || item.Capture.CardChatID != wantChat {
				t.Fatalf("active card = %q/%q, want %q/%q",
					item.Capture.CardMessageID, item.Capture.CardChatID, wantMessage, wantChat)
			}
		}
		if !found {
			t.Fatalf("recording %s missing from /active", id)
		}

		docs.mu.Lock()
		persisted := docs.cards[id]
		docs.mu.Unlock()
		if persisted != [2]string{wantMessage, wantChat} {
			t.Fatalf("persisted card = %q/%q, want %q/%q",
				persisted[0], persisted[1], wantMessage, wantChat)
		}
	}

	updateCard(cardRequest{MessageID: "msg1", ChatID: "chat1"})
	assertCard("msg1", "chat1")

	updateCard(cardRequest{MessageID: "msg2"})
	assertCard("msg2", "chat1")

	updateCard(cardRequest{ChatID: "chat2"})
	assertCard("msg2", "chat2")
}
