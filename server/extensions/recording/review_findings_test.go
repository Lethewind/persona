package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/meetingroom"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
)

type reviewSessionServer struct {
	mu                      sync.Mutex
	reply                   string
	turnRunning             []bool
	sendMsgIDs              []string
	startRequest            string
	sendRequest             string
	deliverKinds            []string
	deliverCount            int
	modelInputUser          string
	roomTurnSupported       bool
	roomTurnText            string
	roomTurnError           string
	roomTurnOwnerActionable bool
	roomTurnPending         int
	roomTurnCalls           int
}

func startReviewSessionServer(t *testing.T) (*sessionport.Client, *reviewSessionServer) {
	t.Helper()
	impl := &reviewSessionServer{reply: `{"question":"","answer":"Answered from material.","sources":[]}`}
	path := filepath.Join(t.TempDir(), "r.sock")
	mux := http.NewServeMux()
	mux.HandleFunc("/session/assigned-model", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Slot  string `json:"slot"`
			Input struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			} `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		impl.mu.Lock()
		if len(req.Input.Messages) > 0 {
			impl.modelInputUser = req.Input.Messages[0].Content
		}
		reply := impl.reply
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"text": reply, "model": "m", "stop_reason": "end_turn"})
	})
	mux.HandleFunc("/session/bound/send", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(map[string]string{})
		_ = raw
		var body struct {
			ClientMessageID string `json:"client_message_id"`
			Text            string `json:"text"`
			Mode            string `json:"mode"`
		}
		rawBody, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(rawBody, &body)
		impl.mu.Lock()
		impl.sendMsgIDs = append(impl.sendMsgIDs, body.ClientMessageID)
		impl.sendRequest = string(rawBody)
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"state": "sent"})
	})
	mux.HandleFunc("/session/bound/start", func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		impl.mu.Lock()
		impl.startRequest = string(rawBody)
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"machine_id": "m1", "session_id": "s-new"})
	})
	mux.HandleFunc("/session/turn/running", func(w http.ResponseWriter, r *http.Request) {
		impl.mu.Lock()
		running := false
		if len(impl.turnRunning) > 0 {
			running = impl.turnRunning[0]
			impl.turnRunning = impl.turnRunning[1:]
		}
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]bool{"running": running})
	})
	mux.HandleFunc("/session/room/turn/result", func(w http.ResponseWriter, r *http.Request) {
		impl.mu.Lock()
		supported := impl.roomTurnSupported
		text, turnErr := impl.roomTurnText, impl.roomTurnError
		ownerActionable := impl.roomTurnOwnerActionable
		pending := impl.roomTurnPending
		if pending > 0 {
			impl.roomTurnPending--
		}
		impl.roomTurnCalls++
		impl.mu.Unlock()
		if !supported {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_found","message":"room turn result port is not available"}`))
			return
		}
		if pending > 0 {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"turn_pending","message":"the exact room turn has not settled"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text": text, "turn_error": turnErr, "owner_actionable": ownerActionable,
			"sources": []map[string]string{{"kind": "recordings", "id": "earlier-1", "name": "Earlier", "when": "Yesterday"}},
		})
	})
	mux.HandleFunc("/session/deliver", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Kind string `json:"kind"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		impl.mu.Lock()
		impl.deliverKinds = append(impl.deliverKinds, req.Kind)
		impl.deliverCount++
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"accepted": true, "results": []map[string]string{{"destination": "phone", "state": "sent"}},
		})
	})
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := sessionport.NewClient(path, "tok", sessionport.WithCallTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, impl
}

func reviewRoomState(transcription *docwriter.TranscriptionInfo, hub bool, room *docwriter.RoomInfo) *fakeStateDocs {
	return &fakeStateDocs{
		meta: &docwriter.Meta{
			ID: docwriter.RecordID(httpContractID), Name: "Weekly", Title: "Weekly", Kind: "meeting",
			StartedAt: time.Now().Add(-time.Hour), EndedAt: time.Now().Add(-50 * time.Minute),
			Complete: true, Updated: time.Now().Add(-time.Hour), Chars: 10,
		},
		attendanceRole: "participant", room: room, transcription: transcription, hub: hub,
	}
}

func TestRoomAskFailsClosedWithoutResultPortAndUsesResultWhenPresent(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	room := &docwriter.RoomInfo{State: "ready", MachineID: "m1", SessionID: "s-room"}
	docs := reviewRoomState(&docwriter.TranscriptionInfo{Mode: "hub", State: "live"}, true, room)
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC, ownerName: "Alex",
		askHold: 30 * time.Millisecond, askTimeout: 2 * time.Second,
		askLiveWait: 50 * time.Millisecond, askLivePoll: 5 * time.Millisecond,
	}
	srv.mu.Lock()
	srv.turnRunning = []bool{true, false}
	srv.mu.Unlock()
	askID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	rec := postAsk(t, app, `{"id":"`+askID+`","question":"What did we decide?","at":5}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	var got *docwriter.LiveAsk
	for time.Now().Before(deadline) {
		live, err := docs.ReadLiveDoc(ctx, httpContractID)
		if err == nil {
			got = findLiveAsk(live.Asks, askID)
			if got != nil && got.State != "pending" {
				break
			}
		}
		<-time.After(5 * time.Millisecond)
	}
	if got == nil || got.State != "failed" || got.Error != meetingroom.AskErrorNoAnswer {
		t.Fatalf("room ask without result port = %+v, want failed no_answer", got)
	}
	if got.Answer != "" {
		t.Fatalf("fabricated room answer = %q, want empty", got.Answer)
	}
	srv.mu.Lock()
	userCalls := srv.modelInputUser
	msgIDs := append([]string(nil), srv.sendMsgIDs...)
	srv.mu.Unlock()
	if userCalls != "" {
		t.Fatalf("room ask fell back to material model: %q", userCalls)
	}
	if len(msgIDs) != 1 || msgIDs[0] != "ask-"+askID+"-1" {
		t.Fatalf("send msg ids = %v", msgIDs)
	}

	// Retry under the same id uses the next attempt number and reads the real result.
	now := time.Now().UTC().Truncate(time.Second)
	docs.mu.Lock()
	for i := range docs.live.Asks {
		if docs.live.Asks[i].ID == askID {
			docs.live.Asks[i].State = "failed"
			docs.live.Asks[i].Error = meetingroom.AskErrorNoAnswer
			docs.live.Asks[i].Attempts = []docwriter.AskAttempt{{K: 1, MsgID: "ask-" + askID + "-1", SentAt: now}}
			docs.live.Asks[i].AskedAt = now.Add(-time.Minute)
		}
	}
	docs.mu.Unlock()
	srv.mu.Lock()
	srv.turnRunning = []bool{true, false}
	srv.roomTurnSupported = true
	srv.roomTurnText = "## Answer\n**We kept** the cap [link](https://example.invalid)."
	srv.mu.Unlock()
	rec = postAsk(t, app, `{"id":"`+askID+`","question":"What did we decide?","at":5}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		live, _ := docs.ReadLiveDoc(ctx, httpContractID)
		if got = findLiveAsk(live.Asks, askID); got != nil && got.State == "answered" {
			break
		}
		<-time.After(5 * time.Millisecond)
	}
	if got == nil || got.State != "answered" || !strings.Contains(got.Answer, "We kept the cap") || strings.Contains(got.Answer, "#") {
		t.Fatalf("room ask with result port = %+v", got)
	}
	if got.Via != "room" || len(got.Sources) != 1 || got.Sources[0].ID != "earlier-1" {
		t.Fatalf("room answer via/sources = %q/%+v", got.Via, got.Sources)
	}
	srv.mu.Lock()
	msgIDs = append([]string(nil), srv.sendMsgIDs...)
	srv.mu.Unlock()
	if len(msgIDs) != 2 || msgIDs[1] != "ask-"+askID+"-2" {
		t.Fatalf("retry msg ids = %v, want second attempt ask-%s-2", msgIDs, askID)
	}

	// A turn_error is a model_error, and an empty reply is no_answer.
	other := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	srv.mu.Lock()
	srv.turnRunning = []bool{true, false}
	srv.roomTurnError = "upstream failed"
	srv.mu.Unlock()
	rec = postAsk(t, app, `{"id":"`+other+`","question":"Again?","at":5}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("turn error status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		live, _ := docs.ReadLiveDoc(ctx, httpContractID)
		if got = findLiveAsk(live.Asks, other); got != nil && got.State != "pending" {
			break
		}
		<-time.After(5 * time.Millisecond)
	}
	if got == nil || got.State != "failed" || got.Error != meetingroom.AskErrorModelError {
		t.Fatalf("turn error ask = %+v, want failed model_error", got)
	}
	srv.mu.Lock()
	srv.turnRunning = []bool{true, false}
	srv.roomTurnError = ""
	srv.roomTurnText = ""
	srv.mu.Unlock()
	emptyID := "ffffffff-ffff-4fff-8fff-ffffffffffff"
	rec = postAsk(t, app, `{"id":"`+emptyID+`","question":"Empty?","at":5}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("empty status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		live, _ := docs.ReadLiveDoc(ctx, httpContractID)
		if got = findLiveAsk(live.Asks, emptyID); got != nil && got.State != "pending" {
			break
		}
		<-time.After(5 * time.Millisecond)
	}
	if got == nil || got.State != "failed" || got.Error != meetingroom.AskErrorNoAnswer {
		t.Fatalf("empty turn ask = %+v, want failed no_answer", got)
	}
}

type markRoomStartCall struct {
	id, machine, session string
	retryAt              time.Time
}

type markRoomStartDocs struct {
	*fakeStateDocs
	markMu    sync.Mutex
	markCalls []markRoomStartCall
}

func (d *markRoomStartDocs) MarkRoomStartFailed(_ context.Context, id, machine, session string, retryAt time.Time) (bool, error) {
	d.markMu.Lock()
	d.markCalls = append(d.markCalls, markRoomStartCall{id: id, machine: machine, session: session, retryAt: retryAt})
	d.markMu.Unlock()
	return true, nil
}

func TestRoomTurnPendingAndOwnerActionableFailure(t *testing.T) {
	client, srv := startReviewSessionServer(t)
	docs := &markRoomStartDocs{fakeStateDocs: &fakeStateDocs{}}
	app := &runtimeApp{docs: docs, sessions: client, askLivePoll: 2 * time.Millisecond}
	api := &recordingAPI{app: app}
	state := &docwriter.RecordingState{Room: &docwriter.RoomInfo{State: "ready", MachineID: "m1", SessionID: "s-room"}}
	ask := docwriter.LiveAsk{ID: "ask-1", State: "pending", Via: "room"}
	srv.mu.Lock()
	srv.roomTurnSupported = true
	srv.roomTurnText = "settled answer"
	srv.roomTurnPending = 2
	srv.mu.Unlock()

	answered := api.waitRoomTurn(context.Background(), httpContractID, ask, state, "msg-1")
	if answered.State != "answered" || answered.Answer != "settled answer" {
		t.Fatalf("pending then answer = %+v", answered)
	}
	srv.mu.Lock()
	calls := srv.roomTurnCalls
	srv.mu.Unlock()
	if calls < 3 {
		t.Fatalf("room turn calls = %d, want pending retries followed by success", calls)
	}

	srv.mu.Lock()
	srv.roomTurnError = "sign in required"
	srv.roomTurnOwnerActionable = true
	srv.mu.Unlock()
	failed := api.finishRoomAsk(context.Background(), httpContractID, ask, state, "msg-1")
	if failed.State != "failed" || failed.Error != meetingroom.AskErrorModelError {
		t.Fatalf("owner-actionable result = %+v", failed)
	}
	docs.markMu.Lock()
	marks := append([]markRoomStartCall(nil), docs.markCalls...)
	docs.markMu.Unlock()
	if len(marks) != 1 || marks[0].id != httpContractID || marks[0].machine != "m1" ||
		marks[0].session != "s-room" || marks[0].retryAt.IsZero() {
		t.Fatalf("MarkRoomStartFailed calls = %+v", marks)
	}

	srv.mu.Lock()
	srv.roomTurnOwnerActionable = false
	srv.roomTurnError = "temporary upstream failure"
	srv.mu.Unlock()
	failed = api.finishRoomAsk(context.Background(), httpContractID, ask, state, "msg-1")
	if failed.State != "failed" {
		t.Fatalf("transient result = %+v", failed)
	}
	docs.markMu.Lock()
	defer docs.markMu.Unlock()
	if len(docs.markCalls) != 1 {
		t.Fatalf("transient error marked room unavailable: %+v", docs.markCalls)
	}
}

func TestSettleStaleAsksDoesNotOverwriteConcurrentAnswer(t *testing.T) {
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	answeredAt := old.Add(time.Minute)
	docs := &fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: old},
		attendanceRole: "participant",
		live: docwriter.Live{Asks: []docwriter.LiveAsk{
			{ID: "ask-1", State: "answered", Answer: "Fresh answer", AskedAt: old, AnsweredAt: &answeredAt},
			{ID: "ask-2", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}},
		}},
	}
	api := &recordingAPI{app: &runtimeApp{docs: docs, zone: time.UTC}}
	snapshot := docwriter.Live{Asks: []docwriter.LiveAsk{
		{ID: "ask-1", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}},
		{ID: "ask-2", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}},
	}}
	api.settleStaleAsks(ctx, httpContractID, &snapshot)
	docs.mu.Lock()
	defer docs.mu.Unlock()
	if docs.live.Asks[0].State != "answered" || docs.live.Asks[0].Answer != "Fresh answer" {
		t.Fatalf("concurrent answer overwritten: %+v", docs.live.Asks[0])
	}
	if docs.live.Asks[1].State != "failed" || docs.live.Asks[1].Error != "interrupted" {
		t.Fatalf("stale ask not settled: %+v", docs.live.Asks[1])
	}
}

func TestAskMaterialIncludesPhotos(t *testing.T) {
	client, srv := startReviewSessionServer(t)
	docs := reviewRoomState(nil, false, nil)
	docs.attendanceRole = "participant"
	docs.meta.EndedAt = time.Time{}
	docs.meta.Complete = false
	docs.photos = []materialalgo.Photo{{N: 1, At: 3, Caption: "whiteboard caption", Text: "OCR words", Note: "room note"}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC, ownerName: "Alex",
		askHold: 500 * time.Millisecond, askTimeout: 2 * time.Second,
		askLiveWait: 50 * time.Millisecond, askLivePoll: 5 * time.Millisecond,
	}
	askID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	rec := postAsk(t, app, `{"id":"`+askID+`","question":"What is on the board?","at":4}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.mu.Lock()
	user := srv.modelInputUser
	srv.mu.Unlock()
	for _, want := range []string{"whiteboard caption", "OCR words", "room note", "photo 1"} {
		if !strings.Contains(user, want) {
			t.Fatalf("answer prompt missing %q:\n%s", want, user)
		}
	}
}

func TestFollowupAndHandoffIncludeHubTranscriptAndPhotos(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	meta := &docwriter.Meta{
		ID: docwriter.RecordID(httpContractID), Name: "Hub only", Title: "Hub only", Kind: "meeting",
		StartedAt: time.Now().Add(-2 * time.Hour), EndedAt: time.Now().Add(-time.Hour),
		Complete: true, Updated: time.Now().Add(-2 * time.Hour), Chars: 0,
	}
	docs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: meta, attendanceRole: "participant",
		recordSegs: []docwriter.Segment{{Start: 1, End: 2, Text: "hub-only sentence", Source: "hub"}},
		photos:     []materialalgo.Photo{{N: 2, At: 5, Caption: "photo cap", Text: "photo ocr", Note: "photo note"}},
	}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC,
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{Main: &sessionport.PolicySessionRef{MachineID: "m1", SessionID: "main"}}, nil
		},
	}
	app.rooms = meetingroom.New(
		meetingroom.WithSessions(client),
		meetingroom.WithDocs(docs),
		meetingroom.WithAgents(&sessionAgentPort{app: app}),
		meetingroom.WithSettings(&sessionSettings{app: app}),
		meetingroom.WithFollowupFinder(&sessionFollowupFinder{app: app}),
	)
	handler := newRecordingAPI(app)
	post := func(path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+path, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	rec := post("/followup", `{"id":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","text":"Follow up"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("followup status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.mu.Lock()
	startReq := srv.startRequest
	srv.mu.Unlock()
	for _, want := range []string{"hub-only sentence", "photo cap", "photo ocr", "photo note"} {
		if !strings.Contains(startReq, want) && !strings.Contains(unescapeJSON(startReq), want) {
			t.Fatalf("followup seed missing %q:\n%s", want, startReq)
		}
	}
	// A hub-only recording with no minutes still has handoff material.
	rec = post("/handoff", `{"machine_id":"m1","session_id":"s-agent","text":"Take this","transcript":true}`,
		map[string]string{"X-Persona-Recording-Owner-Action": "opaque-ref"})
	if rec.Code != http.StatusOK {
		t.Fatalf("handoff status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Handoff handoffRecordWire `json:"handoff"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Handoff.State != "sent" || !out.Handoff.Transcript {
		t.Fatalf("handoff = %+v", out.Handoff)
	}
	srv.mu.Lock()
	sendReq := srv.sendRequest
	srv.mu.Unlock()
	if !strings.Contains(unescapeJSON(sendReq), "hub-only sentence") {
		t.Fatalf("handoff missing hub transcript:\n%s", sendReq)
	}
	_ = ctx
}

func unescapeJSON(s string) string {
	var out string
	if err := json.Unmarshal([]byte(`"`+strings.ReplaceAll(s, `"`, `\"`)+`"`), &out); err == nil {
		return out
	}
	return s
}

// fakeListingStore exposes only List for maintenance guard scans.
type fakeListingStore struct {
	kbport.Store
	ids     []kbdoc.DomainID
	listErr error
}

func (s fakeListingStore) List(context.Context, kbdoc.ListQuery) (kbdoc.ListPage, error) {
	if s.listErr != nil {
		return kbdoc.ListPage{}, s.listErr
	}
	items := make([]kbdoc.Snapshot, 0, len(s.ids))
	for _, id := range s.ids {
		items = append(items, kbdoc.Snapshot{DomainID: id})
	}
	return kbdoc.ListPage{Items: items}, nil
}

func TestGuardLoopChecksActiveMeetingAndKeepSuppresses(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	docs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: &docwriter.Meta{
			ID: docwriter.RecordID(httpContractID), Name: "Guard", Kind: "meeting",
			StartedAt: time.Now().Add(-time.Hour), Updated: time.Now().Add(-time.Hour), Device: "phone",
		},
		attendanceRole: "participant", hub: true,
		transcription: &docwriter.TranscriptionInfo{Mode: "hub", State: "live"},
	}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC, guardKeep: time.Hour, guardAutoEnd: 10 * time.Minute,
		store: fakeListingStore{ids: []kbdoc.DomainID{kbdoc.DomainID(httpContractID)}},
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{Guard: sessionport.PolicyGuardSnapshot{QuietSeconds: 60, LimitSeconds: 7200}}, nil
		},
	}
	app.rooms = meetingroom.New(meetingroom.WithDocs(docs))
	app.maintenance = newMaintenanceLoop(app, nil)
	// First scan delivers a quiet reminder (started an hour ago with no speech).
	app.maintenance.run(ctx)
	srv.mu.Lock()
	first := len(srv.deliverKinds)
	firstKind := ""
	if first > 0 {
		firstKind = srv.deliverKinds[0]
	}
	srv.mu.Unlock()
	if first != 1 || firstKind != "guard" {
		t.Fatalf("guard delivers = %v, want one guard reminder", srv.deliverKinds)
	}
	// Keep Recording silences quiet for the keep window; a second scan adds none.
	if !app.rooms.KeepGuard(httpContractID, meetingroom.ReminderQuiet, time.Now(), time.Hour, 0) {
		t.Fatal("keep returned false")
	}
	app.maintenance.run(ctx)
	srv.mu.Lock()
	after := len(srv.deliverKinds)
	srv.mu.Unlock()
	if after != first {
		t.Fatalf("reminders after keep = %d, want %d", after, first)
	}
}

func TestGuardLoopAutoEndsUnansweredQuietReminder(t *testing.T) {
	ctx := context.Background()
	client, _ := startReviewSessionServer(t)
	docs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: &docwriter.Meta{
			ID: docwriter.RecordID(httpContractID), Name: "Guard", Kind: "meeting",
			StartedAt: time.Now().Add(-time.Hour), Updated: time.Now().Add(-time.Hour), Device: "phone",
		},
		attendanceRole: "participant", hub: true,
		transcription: &docwriter.TranscriptionInfo{Mode: "hub", State: "live"},
	}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC, guardKeep: time.Hour, guardAutoEnd: 5 * time.Millisecond,
		store: fakeListingStore{ids: []kbdoc.DomainID{kbdoc.DomainID(httpContractID)}},
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{Guard: sessionport.PolicyGuardSnapshot{QuietSeconds: 60, LimitSeconds: 7200, AutoEnd: true}}, nil
		},
	}
	app.rooms = meetingroom.New(meetingroom.WithDocs(docs))
	app.maintenance = newMaintenanceLoop(app, nil)
	app.maintenance.run(ctx)
	<-time.After(10 * time.Millisecond)
	app.maintenance.run(ctx)
	docs.fuMu.Lock()
	stops := docs.stopCalls
	docs.fuMu.Unlock()
	if stops != 1 {
		t.Fatalf("auto-end Stop calls = %d, want 1", stops)
	}
}

func TestFinalTriesIncrementEveryAttempt(t *testing.T) {
	ctx := context.Background()
	docs := &fakeStateDocs{
		meta:          &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting"},
		transcription: &docwriter.TranscriptionInfo{Mode: "hub", State: "live"},
	}
	app := &runtimeApp{docs: docs, zone: time.UTC}
	final := newFinalCoordinator(app, nil)
	final.beginFinalTry(ctx, httpContractID)
	final.beginFinalTry(ctx, httpContractID)
	docs.mu.Lock()
	defer docs.mu.Unlock()
	if docs.transcription.FinalTries != 2 || docs.transcription.State != "finishing" {
		t.Fatalf("transcription after two tries = %+v", docs.transcription)
	}
}

func TestPhotoForwardRetriesOnTransientFailureAndRoomReady(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	room := &docwriter.RoomInfo{State: "starting", MachineID: "m1", SessionID: "s-room"}
	docs := reviewRoomState(nil, false, room)
	docs.photoQueued = []materialalgo.Photo{{N: 1, ID: "pid-1", At: 3, Caption: "cap", Text: "ocr"}}
	app := &runtimeApp{docs: docs, sessions: client, zone: time.UTC}
	// Not ready: kept pending, nothing sent.
	if app.forwardRoomPhotos(ctx, httpContractID) {
		t.Fatal("forward reported done before room was ready")
	}
	app.queuePhotoForward(httpContractID)
	docs.mu.Lock()
	docs.room.State = "ready"
	docs.room.MachineID, docs.room.SessionID = "m1", "s-room"
	docs.photoSendErr = true
	docs.mu.Unlock()
	// First retry hits a transient PhotoSending failure, keeping the photo queued.
	app.retryPendingPhotos(ctx)
	docs.mu.Lock()
	stillQueued := len(docs.photoQueued)
	docs.mu.Unlock()
	if stillQueued != 1 {
		t.Fatalf("queued photos after transient failure = %d, want 1", stillQueued)
	}
	// Next retry succeeds and clears the queue.
	app.retryPendingPhotos(ctx)
	docs.mu.Lock()
	remaining := len(docs.photoQueued)
	docs.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("remaining queued photos = %d, want 0", remaining)
	}
	srv.mu.Lock()
	sent := len(srv.sendMsgIDs)
	msgID := ""
	if sent > 0 {
		msgID = srv.sendMsgIDs[0]
	}
	srv.mu.Unlock()
	if sent != 1 || msgID != "photo-pid-1" {
		t.Fatalf("photo sends = %v", srv.sendMsgIDs)
	}
}

func TestAnsweredAskAndStopGraceAreTrackedByDrain(t *testing.T) {
	client, srv := startAnswerSessionServer(t)
	gateCh := make(chan struct{})
	srv.mu.Lock()
	srv.gate = gateCh
	srv.mu.Unlock()
	docs := &fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
		attendanceRole: "participant",
	}
	app := newAskTestApp(docs, client)
	app.capture = nil
	askID := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	rec := postAsk(t, app, `{"id":"`+askID+`","question":"Still there?","at":3}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	gateway := newRecordingGateway()
	gateway.app.Store(app)
	if result, err := gateway.drainRPC(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 20}); err == nil || result.Drained {
		t.Fatalf("drain while answer pending = %+v err=%v, want timeout", result, err)
	}
	close(gateCh)
	result, err := gateway.drainRPC(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 2000})
	if err != nil || !result.Drained {
		t.Fatalf("drain after answer = %+v err=%v, want drained", result, err)
	}
	_, _ = gateway.drainRPC(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})

	// Stop grace runs under the same admission gate until its timer fires.
	stopDocs := &followupFakeDocs{fakeStateDocs: fakeStateDocs{
		meta: &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now()},
	}}
	stopApp := &runtimeApp{docs: stopDocs, sessions: client, zone: time.UTC, stopGrace: 30 * time.Millisecond}
	stopApp.rooms = meetingroom.New(meetingroom.WithDocs(stopDocs))
	stopAPI := &recordingAPI{app: stopApp}
	stopAPI.scheduleStopGrace(httpContractID)
	if q, active := stopApp.gate.status(); q || active != 1 {
		t.Fatalf("stop grace gate = %v/%d, want false/1", q, active)
	}
	stopApp.gate.beginQuiesce()
	if _, active := stopApp.gate.status(); active != 1 {
		t.Fatalf("stop grace active = %d, want 1", active)
	}
	<-time.After(50 * time.Millisecond)
	if err := stopApp.gate.drain(context.Background()); err != nil {
		t.Fatalf("stop grace drain: %v", err)
	}
	if _, active := stopApp.gate.status(); active != 0 {
		t.Fatalf("stop grace active after timer = %d, want 0", active)
	}
}

func TestPhotoRetryKeepsPendingOnTransientReadAndTerminalRoomsStop(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	room := &docwriter.RoomInfo{State: "ready", MachineID: "m1", SessionID: "s-room"}
	docs := reviewRoomState(nil, false, room)
	docs.photoQueued = []materialalgo.Photo{{N: 1, ID: "pid-1", At: 3, Caption: "cap", Text: "ocr"}}
	app := &runtimeApp{docs: docs, sessions: client, zone: time.UTC}
	app.queuePhotoForward(httpContractID)
	// A transient KB read failure must keep the pending marker for retry.
	docs.mu.Lock()
	docs.stateErr = errors.New("kb temporarily unavailable")
	docs.mu.Unlock()
	app.retryPendingPhotos(ctx)
	if got := len(app.pendingPhotoIDs()); got != 1 {
		t.Fatalf("pending after transient read error = %d, want 1", got)
	}
	srv.mu.Lock()
	if len(srv.sendMsgIDs) != 0 {
		t.Fatalf("sent during transient failure: %v", srv.sendMsgIDs)
	}
	srv.mu.Unlock()
	docs.mu.Lock()
	docs.stateErr = nil
	docs.mu.Unlock()
	app.retryPendingPhotos(ctx)
	if got := len(app.pendingPhotoIDs()); got != 0 {
		t.Fatalf("pending after recovery = %d, want 0", got)
	}

	// An ended room drops the pending marker and is never retried again.
	endedDocs := reviewRoomState(nil, false, &docwriter.RoomInfo{State: "ended", MachineID: "m1", SessionID: "s-room"})
	endedDocs.photoQueued = []materialalgo.Photo{{N: 2, ID: "pid-2", At: 4, Caption: "cap", Text: "ocr"}}
	endedApp := &runtimeApp{docs: endedDocs, sessions: client, zone: time.UTC}
	endedApp.queuePhotoForward(httpContractID)
	endedApp.retryPendingPhotos(ctx)
	if got := len(endedApp.pendingPhotoIDs()); got != 0 {
		t.Fatalf("pending for terminal room = %d, want 0", got)
	}
	srv.mu.Lock()
	sent := len(srv.sendMsgIDs)
	srv.mu.Unlock()
	endedApp.retryPendingPhotos(ctx)
	srv.mu.Lock()
	after := len(srv.sendMsgIDs)
	srv.mu.Unlock()
	if after != sent {
		t.Fatalf("terminal room retried sends: %d -> %d", sent, after)
	}
	// Terminal rooms are also filtered from the startup rescan.
	rescanApp := &runtimeApp{docs: endedDocs, sessions: client, zone: time.UTC,
		store: fakeListingStore{ids: []kbdoc.DomainID{kbdoc.DomainID(httpContractID)}}}
	rescanApp.markPhotoRescan()
	rescanApp.retryPendingPhotos(ctx)
	if got := len(rescanApp.pendingPhotoIDs()); got != 0 {
		t.Fatalf("startup rescan queued terminal room = %d", got)
	}
}

func TestPhotoRescanFlagSurvivesListFailure(t *testing.T) {
	ctx := context.Background()
	client, srv := startReviewSessionServer(t)
	room := &docwriter.RoomInfo{State: "ready", MachineID: "m1", SessionID: "s-room"}
	docs := reviewRoomState(nil, false, room)
	docs.photoQueued = []materialalgo.Photo{{N: 1, ID: "pid-1", At: 3, Caption: "cap", Text: "ocr"}}
	app := &runtimeApp{
		docs: docs, sessions: client, zone: time.UTC,
		store: fakeListingStore{ids: []kbdoc.DomainID{kbdoc.DomainID(httpContractID)}, listErr: errors.New("list unavailable")},
	}
	app.markPhotoRescan()
	app.retryPendingPhotos(ctx)
	app.photoMu.Lock()
	still := app.photoRescan
	app.photoMu.Unlock()
	if !still {
		t.Fatal("rescan flag cleared after failed list")
	}
	app.store = fakeListingStore{ids: []kbdoc.DomainID{kbdoc.DomainID(httpContractID)}}
	app.retryPendingPhotos(ctx)
	app.photoMu.Lock()
	cleared := !app.photoRescan
	app.photoMu.Unlock()
	if !cleared {
		t.Fatal("rescan flag not cleared after successful list")
	}
	srv.mu.Lock()
	sent := len(srv.sendMsgIDs)
	srv.mu.Unlock()
	if sent != 1 {
		t.Fatalf("startup rescan sends = %d, want 1", sent)
	}
}

func TestSettleStaleAsksRefreshesSnapshotOnConcurrentLiveStale(t *testing.T) {
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	docs := &fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: old},
		attendanceRole: "participant",
		live: docwriter.Live{Asks: []docwriter.LiveAsk{
			{ID: "ask-1", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}},
		}},
	}
	api := &recordingAPI{app: &runtimeApp{docs: docs, zone: time.UTC}}
	first := docwriter.Live{Asks: []docwriter.LiveAsk{{ID: "ask-1", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}}}}
	second := docwriter.Live{Asks: []docwriter.LiveAsk{{ID: "ask-1", State: "pending", AskedAt: old, Sources: []docwriter.AskSource{}}}}
	api.settleStaleAsks(ctx, httpContractID, &first)
	// The second caller raced and its UpdateAsk loses the CAS (ErrLiveStale),
	// but its snapshot must be refreshed to the now-failed ask.
	api.settleStaleAsks(ctx, httpContractID, &second)
	if second.Asks[0].State != "failed" || second.Asks[0].Error != "interrupted" {
		t.Fatalf("loser snapshot = %+v, want refreshed failed ask", second.Asks[0])
	}
}

func TestAdmissionCheckAndCountAreAtomicUnderQuiesce(t *testing.T) {
	gate := &admissionGate{}
	entered := make(chan struct{})
	release := make(chan struct{})
	admitDone := make(chan func(), 1)
	go func() {
		rel, err := gate.admitWithCheckpoint(func() {
			close(entered)
			<-release
		})
		if err == nil {
			admitDone <- rel
		} else {
			admitDone <- nil
		}
	}()
	<-entered
	quiesceDone := make(chan struct{})
	go func() {
		gate.beginQuiesce()
		close(quiesceDone)
	}()
	select {
	case <-quiesceDone:
		t.Fatal("beginQuiesce acquired the gate while an admission was mid-check")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	rel := <-admitDone
	if rel == nil {
		t.Fatal("admit failed while not quiesced")
	}
	<-quiesceDone
	if q, active := gate.status(); !q || active != 1 {
		t.Fatalf("gate after concurrent quiesce = %v/%d, want true/1", q, active)
	}
	// Drain must not report safe cutover while the admitted unit is held.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := gate.drain(ctx); err == nil {
		t.Fatal("drain reported safe cutover with an active admission")
	}
	rel()
	if q, active := gate.status(); !q || active != 0 {
		t.Fatalf("gate after release = %v/%d, want true/0", q, active)
	}
}

func TestAskContinuationAdmittedBeforeRequestReturns(t *testing.T) {
	client, srv := startAnswerSessionServer(t)
	gateCh := make(chan struct{})
	srv.mu.Lock()
	srv.gate = gateCh
	srv.mu.Unlock()
	docs := &fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
		attendanceRole: "participant",
	}
	app := newAskTestApp(docs, client)
	app.askHold = time.Nanosecond
	askID := "abababab-abab-4bab-8bab-abababababab"
	rec := postAsk(t, app, `{"id":"`+askID+`","question":"Still there?","at":3}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	// The request admission has released; the answer continuation must
	// already be counted so drain cannot observe active == 0.
	if _, active := app.gate.status(); active < 1 {
		t.Fatalf("active after HTTP hold returned = %d, want >=1", active)
	}
	close(gateCh)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, active := app.gate.status(); active == 0 {
			return
		}
		<-time.After(5 * time.Millisecond)
	}
	t.Fatal("answer continuation never released its admission")
}
