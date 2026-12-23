package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
)

type c5c2FakeBackend struct {
	modelReq    meetingbook.AssignedModelRequest
	startReq    meetingbook.StartBoundRequest
	sendReq     meetingbook.SendBoundRequest
	resolveReq  meetingbook.ResolveBoundRequest
	roomTurnReq meetingbook.RoomTurnRequest
	roomTurnRun string
	roomTurnOut meetingbook.RoomTurnResult
	roomTurnErr error
	todoReq     meetingbook.EnsureSourceTodoRequest
	policyReq   meetingbook.DomainRef
	deliverReq  meetingbook.DeliverRequest
	modelResult assistantwire.ModelCompleteResult
}

func (f *c5c2FakeBackend) AssignedModel(_ context.Context, req meetingbook.AssignedModelRequest) (assistantwire.ModelCompleteResult, error) {
	f.modelReq = req
	if f.modelResult.Text == "" {
		f.modelResult = assistantwire.ModelCompleteResult{Text: "ok", Model: "fake", StopReason: "end_turn"}
	}
	return f.modelResult, nil
}

func (f *c5c2FakeBackend) StartBound(_ context.Context, req meetingbook.StartBoundRequest) (meetingbook.SessionRef, error) {
	f.startReq = req
	return meetingbook.SessionRef{MachineID: "machine-1", SessionID: "session-new"}, nil
}

func (f *c5c2FakeBackend) SendBound(_ context.Context, req meetingbook.SendBoundRequest) (meetingbook.BoundSendResult, error) {
	f.sendReq = req
	return meetingbook.BoundSendResult{State: meetingbook.BoundDeliverySent}, nil
}

func (f *c5c2FakeBackend) ResolveBound(_ context.Context, req meetingbook.ResolveBoundRequest) (meetingbook.ResolveBoundResult, error) {
	f.resolveReq = req
	return meetingbook.ResolveBoundResult{State: meetingbook.BoundResolveAbsent}, nil
}

func (f *c5c2FakeBackend) ReadRoomTurn(ctx context.Context, req meetingbook.RoomTurnRequest) (meetingbook.RoomTurnResult, error) {
	f.roomTurnReq = req
	f.roomTurnRun = meetingbook.RoomTurnRunFrom(ctx)
	return f.roomTurnOut, f.roomTurnErr
}

func (f *c5c2FakeBackend) EnsureSourceTodo(_ context.Context, req meetingbook.EnsureSourceTodoRequest) (meetingbook.EnsureSourceTodoResult, error) {
	f.todoReq = req
	return meetingbook.EnsureSourceTodoResult{ID: "todo_mtg_0123456789abcdef", State: meetingbook.SourceTodoCreated}, nil
}

func (f *c5c2FakeBackend) PolicySnapshot(_ context.Context, req meetingbook.DomainRef) (meetingbook.PolicySnapshot, error) {
	f.policyReq = req
	return meetingbook.PolicySnapshot{Glossary: []string{}}, nil
}

func (f *c5c2FakeBackend) Deliver(_ context.Context, req meetingbook.DeliverRequest) (meetingbook.DeliverResult, error) {
	f.deliverReq = req
	return meetingbook.DeliverResult{Accepted: true, Results: []meetingbook.DestinationResult{}}, nil
}

func (b *sessionBridge) c5c2Raw(t *testing.T, token, path, body string) (int, bridgeErrorWire) {
	t.Helper()
	status, _, wire := b.c5c2Call(t, token, path, body)
	return status, wire
}

func (b *sessionBridge) c5c2Call(t *testing.T, token, path, body string) (int, []byte, bridgeErrorWire) {
	t.Helper()
	dial := (&net.Dialer{}).DialContext
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dial(ctx, "unix", b.path)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://persona-session-bridge"+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var wire bridgeErrorWire
	if res.StatusCode != http.StatusOK {
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatalf("status %d non-JSON error %q: %v", res.StatusCode, raw, err)
		}
	}
	return res.StatusCode, raw, wire
}

func newC5c2Harness(t *testing.T, backend any, models bool) (*sessionBridgeHarness, *c5c2FakeBackend) {
	t.Helper()
	h := newSessionBridgeHarness(t)
	fake, _ := backend.(*c5c2FakeBackend)
	h.bridge.setC5c2Backend(backend)
	h.bridge.setC5c2ModelScope(func(extID, scope string) bool {
		return extID == recordingExtensionID && scope == "models" && models
	})
	return h, fake
}

const (
	c5c2ValidModel    = `{"slot":"minutes","input":{"messages":[{"role":"user","content":"summarize"}]}}`
	c5c2ValidStart    = `{"domain_ref":{"recording_id":"rec-1"},"mode":"followup","client_message_id":"followup-1","text":"hello"}`
	c5c2ValidSend     = `{"domain_ref":{"recording_id":"rec-1"},"target":{"machine_id":"m1","session_id":"s1"},"mode":"followup","client_message_id":"followup-1","text":"hello"}`
	c5c2ValidResolve  = `{"domain_ref":{"recording_id":"rec-1"}}`
	c5c2ValidRoomTurn = `{"domain_ref":{"recording_id":"rec-1"},"target":{"machine_id":"m1","session_id":"s1"},"client_message_id":"ask-1"}`
	c5c2ValidTodo     = `{"source_ref":"rec-1","revision":2,"item_key":"a1","title":"Fix it","due_date":"2026-12-23"}`
	c5c2ValidPolicy   = `{"recording_id":"rec-1"}`
	c5c2ValidDeliver  = `{"kind":"minutes","occurrence_key":"rec-1:2","destinations":["phone"],"domain_ref":{"recording_id":"rec-1"},"title":"Ready","body":"Minutes are ready"}`
)

var c5c2Routes = []struct {
	path string
	body string
}{
	{"/session/assigned-model", c5c2ValidModel},
	{"/session/bound/start", c5c2ValidStart},
	{"/session/bound/send", c5c2ValidSend},
	{"/session/bound/resolve", c5c2ValidResolve},
	{"/session/room/turn/result", c5c2ValidRoomTurn},
	{"/session/source-todo/ensure", c5c2ValidTodo},
	{"/session/policy-snapshot", c5c2ValidPolicy},
	{"/session/deliver", c5c2ValidDeliver},
}

func TestSessionC5c2AuthRejectsMissingWrongOtherAndOldGeneration(t *testing.T) {
	h, _ := newC5c2Harness(t, &c5c2FakeBackend{}, true)
	otherPath, otherToken := h.bridge.issue("other")
	_ = otherPath
	oldToken := h.token
	_, currentToken := h.bridge.issue(recordingExtensionID)

	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{"missing", "", http.StatusUnauthorized},
		{"wrong", "not-the-token", http.StatusUnauthorized},
		{"other extension", otherToken, http.StatusForbidden},
		{"old generation", oldToken, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, route := range c5c2Routes {
				status, _ := h.bridge.c5c2Raw(t, tc.token, route.path, route.body)
				if status != tc.want {
					t.Fatalf("%s %s status = %d, want %d", tc.name, route.path, status, tc.want)
				}
			}
		})
	}

	h.bridge.revokeExtension(recordingExtensionID)
	for _, route := range c5c2Routes {
		status, _ := h.bridge.c5c2Raw(t, currentToken, route.path, route.body)
		if status != http.StatusUnauthorized {
			t.Fatalf("revoked %s status = %d, want 401", route.path, status)
		}
	}
}

func TestSessionC5c2ClosedVocabularyAndUnknownFields(t *testing.T) {
	h, _ := newC5c2Harness(t, &c5c2FakeBackend{}, true)
	token := h.token

	bad := []struct {
		name string
		path string
		body string
		code string
	}{
		{"model slot", "/session/assigned-model", `{"slot":"meeting.room","input":{"messages":[{"role":"user","content":"x"}]}}`, "invalid_slot"},
		{"model candidates", "/session/assigned-model", `{"slot":"minutes","input":{"messages":[{"role":"user","content":"x"}],"models":["own-model"]}}`, "model_override_refused"},
		{"model messages", "/session/assigned-model", `{"slot":"minutes","input":{"messages":[]}}`, "invalid_request"},
		{"model unknown field", "/session/assigned-model", `{"slot":"minutes","purpose":"meeting.room","input":{"messages":[]}}`, "invalid_request"},
		{"start mode", "/session/bound/start", `{"domain_ref":{"recording_id":"r"},"mode":"shell","client_message_id":"c","text":"x"}`, "invalid_mode"},
		{"start agent needs ref", "/session/bound/start", `{"domain_ref":{"recording_id":"r"},"mode":"agent","client_message_id":"c","text":"x"}`, "invalid_mode"},
		{"start room rejects ref", "/session/bound/start", `{"domain_ref":{"recording_id":"r"},"mode":"room","owner_action_ref":"opaque","client_message_id":"c","text":"x"}`, "invalid_mode"},
		{"start no client id", "/session/bound/start", `{"domain_ref":{"recording_id":"r"},"mode":"main","text":"x"}`, "invalid_request"},
		{"start no content", "/session/bound/start", `{"domain_ref":{"recording_id":"r"},"mode":"main","client_message_id":"c"}`, "invalid_request"},
		{"start arbitrary cwd", "/session/bound/start", `{"domain_ref":{"recording_id":"r"},"mode":"main","client_message_id":"c","text":"x","cwd":"/tmp"}`, "invalid_request"},
		{"send target", "/session/bound/send", `{"domain_ref":{"recording_id":"r"},"target":{"machine_id":"m"},"mode":"followup","client_message_id":"c","text":"x"}`, "invalid_request"},
		{"send tools", "/session/bound/send", `{"domain_ref":{"recording_id":"r"},"target":{"machine_id":"m","session_id":"s"},"mode":"followup","client_message_id":"c","text":"x","tools":["shell"]}`, "invalid_request"},
		{"resolve expected", "/session/bound/resolve", `{"domain_ref":{"recording_id":"r"},"expected":{"session_id":"s"}}`, "invalid_request"},
		{"room turn message", "/session/room/turn/result", `{"domain_ref":{"recording_id":"r"},"target":{"machine_id":"m","session_id":"s"}}`, "invalid_request"},
		{"room turn unknown field", "/session/room/turn/result", `{"domain_ref":{"recording_id":"r"},"target":{"machine_id":"m","session_id":"s"},"client_message_id":"c","latest":true}`, "invalid_request"},
		{"todo revision", "/session/source-todo/ensure", `{"source_ref":"r","revision":0,"item_key":"a","title":"T"}`, "invalid_request"},
		{"todo due date", "/session/source-todo/ensure", `{"source_ref":"r","revision":1,"item_key":"a","title":"T","due_date":"next week"}`, "invalid_request"},
		{"todo prior id", "/session/source-todo/ensure", `{"source_ref":"r","revision":1,"item_key":"a","title":"T","prior_todo_id":"todo_random"}`, "invalid_prior_todo"},
		{"policy domain", "/session/policy-snapshot", `{"recording_id":123}`, "invalid_request"},
		{"deliver kind", "/session/deliver", `{"kind":"raw","occurrence_key":"k","destinations":["phone"],"domain_ref":{"recording_id":"r"},"title":"t","body":"b"}`, "invalid_kind"},
		{"deliver destination", "/session/deliver", `{"kind":"minutes","occurrence_key":"k","destinations":["https://example.invalid"],"domain_ref":{"recording_id":"r"},"title":"t","body":"b"}`, "invalid_destinations"},
		{"deliver duplicate", "/session/deliver", `{"kind":"minutes","occurrence_key":"k","destinations":["phone","phone"],"domain_ref":{"recording_id":"r"},"title":"t","body":"b"}`, "invalid_destinations"},
		{"deliver recipients", "/session/deliver", `{"kind":"minutes","occurrence_key":"k","destinations":["phone"],"recipients":["device-1"],"domain_ref":{"recording_id":"r"},"title":"t","body":"b"}`, "invalid_request"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			status, wire := h.bridge.c5c2Raw(t, token, tc.path, tc.body)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (%+v)", status, wire)
			}
			if wire.Error != tc.code {
				t.Fatalf("error = %q, want %q", wire.Error, tc.code)
			}
		})
	}
}

func TestSessionC5c2ModelsScopeAndPurposeBinding(t *testing.T) {
	h, _ := newC5c2Harness(t, &c5c2FakeBackend{}, false)
	status, wire := h.bridge.c5c2Raw(t, h.token, "/session/assigned-model", c5c2ValidModel)
	if status != http.StatusForbidden || wire.Error != "scope_required" {
		t.Fatalf("without models scope = %d %+v", status, wire)
	}

	for _, slot := range []string{"minutes", "compress", "title", "answer"} {
		purpose, ok := meetingbook.AssignedModelPurpose(slot)
		if !ok {
			t.Fatalf("slot %q has no purpose", slot)
		}
		want := map[string]string{
			"minutes": "meeting.minutes", "compress": "kb.compress",
			"title": "meeting.title", "answer": "meeting.answer",
		}[slot]
		if purpose != want {
			t.Fatalf("slot %q purpose = %q, want %q", slot, purpose, want)
		}
	}
	if _, ok := meetingbook.AssignedModelPurpose("room"); ok {
		t.Fatal("meeting.room must not be an assigned completion slot")
	}
}

func TestSessionC5c2HappyPathsReachBackend(t *testing.T) {
	h, fake := newC5c2Harness(t, &c5c2FakeBackend{}, true)

	status, _ := h.bridge.c5c2Raw(t, h.token, "/session/assigned-model", c5c2ValidModel)
	if status != http.StatusOK || fake.modelReq.Slot != meetingbook.ModelSlotMinutes {
		t.Fatalf("model status=%d req=%+v", status, fake.modelReq)
	}
	if fake.modelReq.Input.Label != meetingbook.ModelPurposeMinutes {
		t.Fatalf("model label = %q, want host purpose %q", fake.modelReq.Input.Label, meetingbook.ModelPurposeMinutes)
	}
	status, _ = h.bridge.c5c2Raw(t, h.token, "/session/bound/start", c5c2ValidStart)
	if status != http.StatusOK || fake.startReq.Mode != meetingbook.BoundModeFollowup || fake.startReq.DomainRef.RecordingID != "rec-1" {
		t.Fatalf("start status=%d req=%+v", status, fake.startReq)
	}
	status, _ = h.bridge.c5c2Raw(t, h.token, "/session/bound/send", c5c2ValidSend)
	if status != http.StatusOK || fake.sendReq.Target.SessionID != "s1" {
		t.Fatalf("send status=%d req=%+v", status, fake.sendReq)
	}
	status, _ = h.bridge.c5c2Raw(t, h.token, "/session/bound/resolve", c5c2ValidResolve)
	if status != http.StatusOK || fake.resolveReq.DomainRef.RecordingID != "rec-1" {
		t.Fatalf("resolve status=%d req=%+v", status, fake.resolveReq)
	}
	fake.roomTurnOut = meetingbook.RoomTurnResult{Text: "answer", OwnerActionable: true,
		Sources: []meetingbook.RoomTurnSource{{Kind: "recording", ID: "r1"}}}
	status, raw, wire := h.bridge.c5c2Call(t, h.token, "/session/room/turn/result", c5c2ValidRoomTurn)
	if status != http.StatusOK || fake.roomTurnReq.ClientMessageID != "ask-1" ||
		fake.roomTurnRun != h.bridge.generationOf(recordingExtensionID) {
		t.Fatalf("room turn status=%d wire=%+v req=%+v run=%q", status, wire, fake.roomTurnReq, fake.roomTurnRun)
	}
	var roomOut meetingbook.RoomTurnResult
	if err := json.Unmarshal(raw, &roomOut); err != nil || roomOut.Text != "answer" || !roomOut.OwnerActionable {
		t.Fatalf("room turn result = %s, %v", raw, err)
	}
	status, _ = h.bridge.c5c2Raw(t, h.token, "/session/source-todo/ensure", c5c2ValidTodo)
	if status != http.StatusOK || fake.todoReq.DueDate != "2026-12-23" || fake.todoReq.Revision != 2 {
		t.Fatalf("todo status=%d req=%+v", status, fake.todoReq)
	}
	status, _ = h.bridge.c5c2Raw(t, h.token, "/session/policy-snapshot", c5c2ValidPolicy)
	if status != http.StatusOK || fake.policyReq.RecordingID != "rec-1" {
		t.Fatalf("policy status=%d req=%+v", status, fake.policyReq)
	}
	status, _ = h.bridge.c5c2Raw(t, h.token, "/session/deliver", c5c2ValidDeliver)
	if status != http.StatusOK || fake.deliverReq.OccurrenceKey != "rec-1:2" || len(fake.deliverReq.Destinations) != 1 {
		t.Fatalf("deliver status=%d req=%+v", status, fake.deliverReq)
	}
}

func TestSessionC5c2RoomTurnErrorClassifications(t *testing.T) {
	h, fake := newC5c2Harness(t, &c5c2FakeBackend{}, true)
	for _, tc := range []struct {
		err  error
		want int
		code string
	}{
		{meetingbook.ErrRoomTurnPending, http.StatusConflict, "turn_pending"},
		{meetingbook.ErrRoomTurnEvidence, http.StatusConflict, "turn_evidence_invalid"},
		{meetingbook.ErrRoomTurnUnavailable, http.StatusServiceUnavailable, "room_turn_unavailable"},
		{meetingbook.ErrBoundTargetForbidden, http.StatusForbidden, "forbidden"},
	} {
		fake.roomTurnErr = tc.err
		status, wire := h.bridge.c5c2Raw(t, h.token, "/session/room/turn/result", c5c2ValidRoomTurn)
		if status != tc.want || wire.Error != tc.code {
			t.Fatalf("%v = %d %+v, want %d %s", tc.err, status, wire, tc.want, tc.code)
		}
	}
}

func TestSessionC5c2UnsupportedIsStable503(t *testing.T) {
	h, _ := newC5c2Harness(t, nil, true)
	for _, route := range c5c2Routes {
		status, wire := h.bridge.c5c2Raw(t, h.token, route.path, route.body)
		if status != http.StatusServiceUnavailable || wire.Error != "unsupported" {
			t.Fatalf("%s = %d %+v, want 503 unsupported", route.path, status, wire)
		}
	}
}

func TestSessionC5c2WrongMethodAndMalformedJSON(t *testing.T) {
	h, _ := newC5c2Harness(t, &c5c2FakeBackend{}, true)
	dial := (&net.Dialer{}).DialContext
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dial(ctx, "unix", h.path)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	get, err := http.NewRequest(http.MethodGet, "http://persona-session-bridge/session/policy-snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	get.Header.Set("Authorization", "Bearer "+h.token)
	res, err := client.Do(get)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", res.StatusCode)
	}

	status, _ := h.bridge.c5c2Raw(t, h.token, "/session/deliver", `{"kind":`)
	if status != http.StatusBadRequest {
		t.Fatalf("malformed JSON status = %d, want 400", status)
	}
	status, _ = h.bridge.c5c2Raw(t, h.token, "/session/deliver", c5c2ValidDeliver+` {}`)
	if status != http.StatusBadRequest {
		t.Fatalf("second JSON value status = %d, want 400", status)
	}
}

func TestSessionC5c2StartsWithRecordingBridgeWithoutCapture(t *testing.T) {
	adapter := meetingsessionapp.NewPortAdapter(nil, nil)
	provider := &recordingBridgeProviderFake{session: adapter, targetRef: "transcribe.test", targetPin: "install-1"}
	manager := New(Options{
		Dir:             shortTempDir(t),
		RecordingBridge: func() any { return provider },
	})
	manager.startRecordingBridges()
	defer manager.closeAudioBridge()
	defer manager.closeTranscriptionBridge()
	defer manager.closeSessionBridge()
	if manager.sessionBridge == nil {
		t.Fatal("session bridge did not start from RecordingBridge while RecordingCapture was nil")
	}
	if manager.sessionBridge.c5c2Backend() == nil {
		t.Fatal("C5c2 backend was not installed from the independent provider")
	}
}

// TestC5c2PolicySnapshotClientBareDomainRef drives the extension-side
// sessionport client through the real host handler, which decodes the bare
// meetingbook.DomainRef with unknown fields rejected.
func TestC5c2PolicySnapshotClientBareDomainRef(t *testing.T) {
	fake := &c5c2FakeBackend{}
	h, _ := newC5c2Harness(t, fake, false)
	client := h.client(t, h.token)
	snap, err := client.PolicySnapshot(context.Background(), "rec-1")
	if err != nil {
		t.Fatalf("PolicySnapshot through real host handler: %v", err)
	}
	if fake.policyReq.RecordingID != "rec-1" {
		t.Fatalf("host decoded recording_id = %q, want rec-1", fake.policyReq.RecordingID)
	}
	if snap.Glossary == nil {
		t.Fatal("client lost the host's non-nil glossary field")
	}
}
