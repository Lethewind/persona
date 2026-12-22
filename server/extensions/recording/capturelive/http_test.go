package capturelive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testToken = "test-token-123"

func doJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
		t.Fatalf("decode %q: %v (body=%s)", rec.Body.String(), err, rec.Body.String())
	}
}

func TestAuthFailClosed(t *testing.T) {
	s, _, _ := newTestService(t)
	h := s.Handler()

	for _, tc := range []struct {
		name   string
		header string
	}{
		{"missing", ""},
		{"wrong", "Bearer wrong"},
		{"scheme only", "Basic x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/capture/active", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			var body errorBody
			decodeBody(t, rec, &body)
			if body.Error != codeUnauthorized {
				t.Fatalf("code = %q, want unauthorized", body.Error)
			}
		})
	}
}

func TestAllEndpointsMethodAndWire(t *testing.T) {
	s, _, docs := newTestService(t)
	h := s.Handler()
	ctx := context.Background()
	_ = ctx

	// PUT recording.
	putBody := map[string]any{
		"revision": 1, "started_at": "2026-12-21T12:00:00Z", "title": "Meeting",
		"kind": "meeting", "device": "lark", "duration": 12.5,
		"capture": map[string]any{"kind": "lark", "meeting_id": "m-1", "owner": "owner-1"},
		"room":    map[string]any{"attendance": "participant"},
		"next":    3, "transcription": "hub",
		"segments": []map[string]any{{"start": 0, "end": 1, "text": "hi"}},
	}
	rec := doJSON(t, h, http.MethodPut, "/capture/recordings/rec-1", testToken, putBody)
	if rec.Code != 200 {
		t.Fatalf("PUT status %d body=%s", rec.Code, rec.Body.String())
	}
	var putResp putResponse
	decodeBody(t, rec, &putResp)
	if putResp.Status != "stored" || putResp.Name != "Meeting" || putResp.Next != 3 {
		t.Fatalf("put response = %+v", putResp)
	}
	if len(docs.puts) != 1 || docs.puts[0].Upload.Title != "Meeting" {
		t.Fatalf("doc writer did not receive put: %+v", docs.puts)
	}

	// Active list with kind filter.
	rec = doJSON(t, h, http.MethodGet, "/capture/active?kind=lark", testToken, nil)
	if rec.Code != 200 {
		t.Fatalf("active status %d", rec.Code)
	}
	var active activeResponse
	decodeBody(t, rec, &active)
	if len(active.Active) != 1 || active.Active[0].ID != "rec-1" || active.Active[0].Capture.MeetingID != "m-1" {
		t.Fatalf("active = %+v", active)
	}
	rec = doJSON(t, h, http.MethodGet, "/capture/active?kind=other", testToken, nil)
	decodeBody(t, rec, &active)
	if len(active.Active) != 0 {
		t.Fatalf("kind filter leaked: %+v", active.Active)
	}

	// Attendance / page-token / card.
	for path, body := range map[string]any{
		"/capture/recordings/rec-1/attendance": map[string]any{"attendance": "listener"},
		"/capture/recordings/rec-1/page-token": map[string]any{"page_token": "tok-2"},
		"/capture/recordings/rec-1/card":       map[string]any{"message_id": "msg-1", "chat_id": "chat-1"},
	} {
		method := http.MethodPut
		if rec := doJSON(t, h, method, path, testToken, body); rec.Code != 200 {
			t.Fatalf("%s status %d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	// Live append.
	rec = doJSON(t, h, http.MethodPost, "/capture/recordings/rec-1/live", testToken,
		map[string]any{"from": 1, "segments": []map[string]any{{"start": 1, "end": 2, "text": "hello"}}})
	if rec.Code != 200 {
		t.Fatalf("live status %d", rec.Code)
	}
	var liveResp appendLiveResponse
	decodeBody(t, rec, &liveResp)
	if liveResp.Next != 2 {
		t.Fatalf("live next = %d", liveResp.Next)
	}

	// Snapshot.
	rec = doJSON(t, h, http.MethodGet, "/capture/recordings/rec-1/snapshot", testToken, nil)
	if rec.Code != 200 {
		t.Fatalf("snapshot status %d body=%s", rec.Code, rec.Body.String())
	}
	var snap snapshotWire
	decodeBody(t, rec, &snap)
	if snap.Title != "Meeting" || snap.LiveLinesCount != 2 || snap.Owner != "owner-1" ||
		snap.CardMessageID != "msg-1" {
		t.Fatalf("snapshot = %+v", snap)
	}

	// Artifacts PUT + GET.
	art := map[string]any{
		"id": "art-1", "kind": "doc", "source": "magic_share", "title": "Shared",
		"url": "https://example.test/doc", "image_data": []byte{1, 2, 3},
	}
	rec = doJSON(t, h, http.MethodPut, "/capture/recordings/rec-1/artifacts", testToken, art)
	if rec.Code != 200 {
		t.Fatalf("artifact put status %d body=%s", rec.Code, rec.Body.String())
	}
	var artResp artifactUpsertResponse
	decodeBody(t, rec, &artResp)
	if artResp.Artifact.Title != "Shared" || !artResp.Material || !artResp.Artifact.HasImage {
		t.Fatalf("artifact resp = %+v", artResp)
	}
	rec = doJSON(t, h, http.MethodGet, "/capture/recordings/rec-1/artifacts", testToken, nil)
	if rec.Code != 200 {
		t.Fatalf("artifact get status %d", rec.Code)
	}
	var arts artifactsResponse
	decodeBody(t, rec, &arts)
	if len(arts.Artifacts) != 1 || arts.Artifacts[0].ID != "art-1" {
		t.Fatalf("artifacts = %+v", arts)
	}

	// Optional capabilities absent by default -> 501.
	rec = doJSON(t, h, http.MethodPost, "/capture/recordings/rec-1/ask-from-captions", testToken,
		map[string]any{"ask_id": "a1", "at": 2.5})
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("ask without handler status = %d", rec.Code)
	}
	var eb errorBody
	decodeBody(t, rec, &eb)
	if eb.Error != codeCapabilityDisabled {
		t.Fatalf("ask code = %q", eb.Error)
	}
	rec = doJSON(t, h, http.MethodPost, "/capture/recordings/rec-1/owner-asked", testToken,
		map[string]any{"at": "2026-12-21T12:00:00Z"})
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("owner-asked without handler status = %d", rec.Code)
	}

	// Stop.
	rec = doJSON(t, h, http.MethodPost, "/capture/recordings/rec-1/stop", testToken, nil)
	if rec.Code != 200 {
		t.Fatalf("stop status %d body=%s", rec.Code, rec.Body.String())
	}
	var stop stopResponse
	decodeBody(t, rec, &stop)
	if stop.State != "ended" {
		t.Fatalf("stop state = %q", stop.State)
	}
}

// putRecording sends one authenticated whole-state PUT for id.
func putRecording(t *testing.T, h http.Handler, id string, req putRequest) {
	t.Helper()
	if req.Capture == nil {
		req.Capture = &captureWire{Kind: KindLark}
	}
	rec := doJSON(t, h, http.MethodPut, "/capture/recordings/"+id, testToken, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT %s status %d body=%s", id, rec.Code, rec.Body.String())
	}
}

// activeListed checks both active projections for id.
func activeListed(t *testing.T, s *Service, h http.Handler, id string) (inSnapshot, inHTTP bool) {
	t.Helper()
	for _, got := range s.SnapshotActive(KindLark) {
		if got == id {
			inSnapshot = true
			break
		}
	}
	rec := doJSON(t, h, http.MethodGet, "/capture/active?kind=lark", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("active status %d body=%s", rec.Code, rec.Body.String())
	}
	var active activeResponse
	decodeBody(t, rec, &active)
	for _, got := range active.Active {
		if got.ID == id {
			inHTTP = true
			break
		}
	}
	return inSnapshot, inHTTP
}

func TestActiveSkipsTerminalRecordings(t *testing.T) {
	s, _, _ := newTestService(t)
	h := s.Handler()

	putRecording(t, h, "rec-live", putRequest{Title: "live"})
	putRecording(t, h, "rec-stopped", putRequest{Title: "stopped"})
	rec := doJSON(t, h, http.MethodPost, "/capture/recordings/rec-stopped/stop", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stop status %d body=%s", rec.Code, rec.Body.String())
	}
	putRecording(t, h, "rec-complete", putRequest{Complete: true})
	endedAt := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	putRecording(t, h, "rec-ended", putRequest{EndedAt: &endedAt})

	// handleStop also sets complete and endedAt, so pin the stopped-only
	// clause independently to keep each terminal condition covered.
	s.recMu.Lock()
	st := s.getLocked("rec-stopped-only", true, time.Now().UTC())
	st.capture.Kind = KindLark
	st.stopped = true
	s.recMu.Unlock()

	ids := []string{"rec-live", "rec-stopped", "rec-stopped-only", "rec-complete", "rec-ended"}
	for _, id := range ids {
		release, err := s.admit(KindLark, id)
		if err != nil {
			t.Fatalf("admit %s: %v", id, err)
		}
		t.Cleanup(release)
	}
	if got := s.SnapshotActive(KindLark); len(got) != 1 || got[0] != "rec-live" {
		t.Fatalf("SnapshotActive = %v, want [rec-live]", got)
	}

	rec = doJSON(t, h, http.MethodGet, "/capture/active?kind=lark", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("active status %d body=%s", rec.Code, rec.Body.String())
	}
	var active activeResponse
	decodeBody(t, rec, &active)
	if len(active.Active) != 1 || active.Active[0].ID != "rec-live" {
		t.Fatalf("active = %+v, want only rec-live", active.Active)
	}

	rec = doJSON(t, h, http.MethodGet, "/capture/active?kind=other", testToken, nil)
	decodeBody(t, rec, &active)
	if len(active.Active) != 0 {
		t.Fatalf("kind filter leaked terminal records: %+v", active.Active)
	}
}

func TestPutWholeStateReopensEndedRecordingUnlessStopped(t *testing.T) {
	t.Run("ended recording reopens", func(t *testing.T) {
		s, _, _ := newTestService(t)
		h := s.Handler()
		const id = "rec-reopen"
		release, err := s.admit(KindLark, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)

		endedAt := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		putRecording(t, h, id, putRequest{Complete: true, EndedAt: &endedAt})
		if inSnapshot, inHTTP := activeListed(t, s, h, id); inSnapshot || inHTTP {
			t.Fatalf("ended recording listed before reopen: snapshot=%v http=%v", inSnapshot, inHTTP)
		}

		// A later whole-state retry from the re-invited session has no end and
		// is not complete, so it must clear the previous terminal timestamp.
		putRecording(t, h, id, putRequest{Complete: false})
		s.recMu.RLock()
		st := s.recs[id]
		endedCleared := st.endedAt.IsZero()
		complete := st.complete
		s.recMu.RUnlock()
		if !endedCleared || complete {
			t.Fatalf("reopen state: endedAt zero=%v complete=%v, want true/false", endedCleared, complete)
		}
		if inSnapshot, inHTTP := activeListed(t, s, h, id); !inSnapshot || !inHTTP {
			t.Fatalf("reopened recording missing: snapshot=%v http=%v", inSnapshot, inHTTP)
		}
	})

	t.Run("stopped recording stays terminal", func(t *testing.T) {
		s, _, docs := newTestService(t)
		h := s.Handler()
		const id = "rec-stopped-late-put"
		release, err := s.admit(KindLark, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)

		putRecording(t, h, id, putRequest{})
		rec := doJSON(t, h, http.MethodPost, "/capture/recordings/"+id+"/stop", testToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("stop status %d body=%s", rec.Code, rec.Body.String())
		}
		s.recMu.RLock()
		wantEnded := s.recs[id].endedAt
		s.recMu.RUnlock()

		// Late recorder traffic cannot undo the hub stop or clear its end.
		putRecording(t, h, id, putRequest{Complete: false})
		s.recMu.RLock()
		st := s.recs[id]
		stopped, complete := st.stopped, st.complete
		endedPreserved := st.endedAt.Equal(wantEnded)
		s.recMu.RUnlock()
		if !stopped || !complete || !endedPreserved {
			t.Fatalf("stopped state after late PUT: stopped=%v complete=%v endedAt preserved=%v",
				stopped, complete, endedPreserved)
		}
		if inSnapshot, inHTTP := activeListed(t, s, h, id); inSnapshot || inHTTP {
			t.Fatalf("stopped recording relisted after late PUT: snapshot=%v http=%v", inSnapshot, inHTTP)
		}
		if len(docs.puts) == 0 {
			t.Fatal("missing persisted PUT")
		}
		persisted := docs.puts[len(docs.puts)-1]
		if !persisted.Complete {
			t.Fatal("late PUT persisted complete=false for a stopped recording")
		}
		if wantEnded.IsZero() {
			if !persisted.EndedAt.IsZero() {
				t.Fatalf("persisted endedAt=%v, want zero", persisted.EndedAt)
			}
		} else if !persisted.EndedAt.Equal(wantEnded) {
			t.Fatalf("persisted endedAt=%v, want %v", persisted.EndedAt, wantEnded)
		}
	})
}

func TestStopMissingReturnsNotFound(t *testing.T) {
	s, _, _ := newTestService(t)
	rec := doJSON(t, s.Handler(), http.MethodPost, "/capture/recordings/missing/stop", testToken, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	var eb errorBody
	decodeBody(t, rec, &eb)
	if eb.Error != codeNotFound {
		t.Fatalf("code = %q", eb.Error)
	}
}

func TestOptionalHandlers(t *testing.T) {
	askCalled := 0
	ownerCalled := 0
	s, _, _ := newTestService(t,
		WithCaptionAskHandler(func(_ context.Context, id, askID string, at float64) (json.RawMessage, error) {
			askCalled++
			return json.Marshal(liveAskWire{ID: askID, State: "answered", Answer: "yes", QuestionSource: "captions"})
		}),
		WithOwnerAskedHandler(func(_ context.Context, id string, at time.Time) error {
			ownerCalled++
			return nil
		}),
	)
	_ = ownerCalled
	rec := doJSON(t, s.Handler(), http.MethodPost, "/capture/recordings/r1/ask-from-captions", testToken,
		map[string]any{"ask_id": "ask-9", "at": 4.25})
	if rec.Code != 200 {
		t.Fatalf("ask status %d body=%s", rec.Code, rec.Body.String())
	}
	var ask liveAskWire
	decodeBody(t, rec, &ask)
	if ask.ID != "ask-9" || ask.Answer != "yes" || ask.State != "answered" {
		t.Fatalf("ask = %+v", ask)
	}
	if askCalled != 1 {
		t.Fatalf("ask handler calls = %d", askCalled)
	}
}

func TestInvalidIDAndUnknownAction(t *testing.T) {
	// The id guard is unit-tested directly: the Core client rejects traversal
	// ids before sending and PathEscape encodes any remainder, so the mux never
	// receives a raw ".." segment in production.
	for _, id := range []string{"", ".", "..", "a/b", `a\b`, "a\x00b"} {
		if validID(id) {
			t.Fatalf("validID(%q) = true", id)
		}
	}
	if !validID("rec-1") {
		t.Fatal("validID(rec-1) = false")
	}
	s, _, _ := newTestService(t)
	h := s.Handler()
	for _, path := range []string{
		"/capture/recordings/a/b/c",
		"/capture/recordings/rec-1/nope",
	} {
		rec := doJSON(t, h, http.MethodPost, path, testToken, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", path, rec.Code)
		}
	}
}

func TestRequestBodyTooLarge(t *testing.T) {
	s, _, _ := newTestService(t, WithMaxRequestBytes(16))
	// A small valid body exceeds 16 bytes.
	rec := doJSON(t, s.Handler(), http.MethodPut, "/capture/recordings/r1", testToken,
		map[string]any{"title": "a reasonably long title"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversize status = %d", rec.Code)
	}
}

func TestErrorMappingFromPorts(t *testing.T) {
	s, audio, _ := newTestService(t)
	audio.appendErr = newWireError(http.StatusConflict, codeFinal, "final")
	// Put does not touch audio; exercise via feed instead in ws test. Here
	// verify classifier maps sentinel.
	if got := classify(errors.New("x")); got.Code() != codeUnavailable {
		t.Fatalf("classify = %v", got)
	}
	_ = s
}

func TestQuiesceRejectsWrites(t *testing.T) {
	s, _, _ := newTestService(t)
	s.BeginQuiesce()
	rec := doJSON(t, s.Handler(), http.MethodPut, "/capture/recordings/r1", testToken,
		map[string]any{"title": "x"})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("put while quiescing status = %d", rec.Code)
	}
	var eb errorBody
	decodeBody(t, rec, &eb)
	if eb.Error != codeQuiescing {
		t.Fatalf("code = %q", eb.Error)
	}
	// Active reads still work.
	rec = doJSON(t, s.Handler(), http.MethodGet, "/capture/active", testToken, nil)
	if rec.Code != 200 {
		t.Fatalf("active during quiesce = %d", rec.Code)
	}
}

func TestNoMapAnyProductionCode(t *testing.T) {
	// Guard against accidental map[string]any reintroduction in prod files.
	// The test file itself may use map[string]any for fixtures.
	entries, err := findProdGoFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range entries {
		raw, err := readFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "map[string]any") {
			t.Fatalf("%s contains map[string]any", path)
		}
	}
}
