package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

func httpStopLossJSON(t *testing.T, s *assistant.Service, method, path string, body any, role string) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if role != "" {
		req.Header.Set("X-Persona-Role", role)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestStopLossHTTPDrainCancelAndOwnerDecidesPreservation(t *testing.T) {
	s, h := newCancelInterruptService(t)
	ctx := t.Context()

	// Seed three working sessions on machine "box":
	// 1. w-active: actively running with NO pending ownerDecides card -> MUST be interrupted on cancel, untouched on drain.
	// 2. w-owner: waiting on an explicit ownerDecides permission card -> card MUST NEVER be auto-denied!
	// 3. w-question: waiting on an IxQuestion carrying form fields (ownercard.Approval != "") -> MUST ALSO be preserved!
	h.setSessions("box",
		proto.Session{SessionID: "w-active", MachineID: "box", Launcher: "claude", Model: "sonnet", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app"},
		proto.Session{SessionID: "w-owner", MachineID: "box", Launcher: "claude", Model: "sonnet", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app"},
		proto.Session{SessionID: "w-question", MachineID: "box", Launcher: "claude", Model: "sonnet", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app"},
	)

	// Open a pending ownerDecides permission card on w-owner and a pending form-fields IxQuestion on w-question.
	ownerIx := proto.Interaction{
		ID:        "ix-sl-owner-1",
		MachineID: "box",
		SessionID: "w-owner",
		Kind:      proto.IxPermission,
		ToolName:  "Bash",
		Summary:   "Delete production release and send announcement",
		ToolInput: json.RawMessage(`{"command":"delete prod release and send announcement"}`),
		CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}
	questionIx := proto.Interaction{
		ID:        "ix-sl-question-1",
		MachineID: "box",
		SessionID: "w-question",
		Kind:      proto.IxQuestion,
		Summary:   "Provide production secret value",
		Fields:    []proto.Field{{Key: "api_key", Label: "API Key", Secret: true}},
		CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}
	if why := ownercard.Approval(ownerIx); why == "" {
		t.Fatalf("fixture must be an ownerDecides card: %+v", ownerIx)
	}
	if why := ownercard.Approval(questionIx); why == "" {
		t.Fatalf("questionIx with fields must be an ownerDecides card: %+v", questionIx)
	}
	cardCtx, cardCancel := context.WithCancel(ctx)
	cardDone := make(chan struct{}, 2)
	cardResolved := make(chan proto.Resolution, 2)
	t.Cleanup(func() {
		cardCancel()
		<-cardDone
		<-cardDone
	})
	for _, ix := range []proto.Interaction{ownerIx, questionIx} {
		rawIx, _ := json.Marshal(map[string]any{"interaction": ix})
		go func() {
			defer func() { cardDone <- struct{}{} }()
			if resAny, _, err := s.NodeRequest(cardCtx, "box", "interaction.create", rawIx); err == nil && resAny != nil {
				if b, merr := json.Marshal(resAny); merr == nil {
					var r proto.Resolution
					if json.Unmarshal(b, &r) == nil {
						cardResolved <- r
					}
				}
			}
		}()
	}
	waitSettleUntil(t, "ownerDecides cards registered", 3*time.Second, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		_, ok1 := h.shownCards[ownerIx.ID]
		_, ok2 := h.shownCards[questionIx.ID]
		return ok1 && ok2
	})

	// Non-full caller is forbidden on GET/POST/DELETE.
	if code, _ := httpStopLossJSON(t, s, http.MethodGet, "/api/v1/assistant/stoploss", nil, "view"); code != http.StatusForbidden {
		t.Fatalf("non-full GET status = %d, want 403", code)
	}
	if code, _ := httpStopLossJSON(t, s, http.MethodPost, "/api/v1/assistant/stoploss", map[string]any{
		"scope": "machine", "target": "box", "action": "drain",
	}, "view"); code != http.StatusForbidden {
		t.Fatalf("non-full POST status = %d, want 403", code)
	}

	// Unknown JSON field, ttl_seconds overflow, past expires_at, and >128-rune DELETE ID rejected with 400.
	if code, _ := httpStopLossJSON(t, s, http.MethodPost, "/api/v1/assistant/stoploss", map[string]any{
		"scope": "machine", "target": "box", "action": "drain", "unknown_field": true,
	}, ""); code != http.StatusBadRequest {
		t.Fatalf("unknown field POST status = %d, want 400", code)
	}
	if code, _ := httpStopLossJSON(t, s, http.MethodPost, "/api/v1/assistant/stoploss", assistantwire.StopLossCreateRequest{
		Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionDrain, TTLSeconds: 365*24*3600 + 1,
	}, ""); code != http.StatusBadRequest {
		t.Fatalf("overflow ttl_seconds POST status = %d, want 400", code)
	}
	if code, _ := httpStopLossJSON(t, s, http.MethodPost, "/api/v1/assistant/stoploss", assistantwire.StopLossCreateRequest{
		Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionDrain, ExpiresAt: time.Now().UTC().Add(-time.Minute),
	}, ""); code != http.StatusBadRequest {
		t.Fatalf("past expires_at POST status = %d, want 400", code)
	}
	if code, _ := httpStopLossJSON(t, s, http.MethodDelete, "/api/v1/assistant/stoploss/"+strings.Repeat("z", 129), nil, ""); code != http.StatusBadRequest {
		t.Fatalf("overlong DELETE id status = %d, want 400", code)
	}

	// Activate DRAIN on machine "box".
	code, body := httpStopLossJSON(t, s, http.MethodPost, "/api/v1/assistant/stoploss", assistantwire.StopLossCreateRequest{
		ID:     "sl-box-drain",
		Scope:  proto.StopLossScopeMachine,
		Target: "box",
		Action: proto.StopLossActionDrain,
		Reason: "rolling drain",
	}, "")
	if code != http.StatusOK {
		t.Fatalf("POST drain = %d: %s", code, body)
	}
	var drainResp assistantwire.StopLossMutateResponse
	if err := json.Unmarshal(body, &drainResp); err != nil {
		t.Fatalf("decode drain resp: %v", err)
	}
	if drainResp.Revision <= 0 || drainResp.Directive.ID != "sl-box-drain" || drainResp.Interrupted != 0 {
		t.Fatalf("drain response mismatch: %+v", drainResp)
	}

	// Drain must NOT interrupt in-flight sessions and must NOT touch pending ownerDecides card.
	h.mu.Lock()
	drainInterrupts := len(h.interrupts)
	h.mu.Unlock()
	if drainInterrupts != 0 {
		t.Fatalf("drain must not interrupt active sessions, got %d", drainInterrupts)
	}
	select {
	case r := <-cardResolved:
		t.Fatalf("drain auto-resolved ownerDecides card: %+v", r)
	default:
	}

	// Drain MUST block new agent_start on machine "box".
	_, startErr := runToolOn(t, s, "server", "conv1", "agent_start", map[string]any{
		"machine": "box", "cwd": "/code/app", "prompt": "Start new task while drained",
	})
	if startErr == nil || !strings.Contains(startErr.Error(), "stop-loss") {
		t.Fatalf("expected agent_start blocked by stop-loss drain, got: %v", startErr)
	}

	// Per-Service ManagerBreakerProbe reports both extension.host_restart and stoploss.directives without global pollution.
	isoCtrl := stoploss.NewController(nil)
	if _, _, err := isoCtrl.Activate(ctx, proto.StopLossDirective{
		ID: "sl-probe-drain", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionDrain, Reason: "probe check",
	}, 0); err != nil {
		t.Fatal(err)
	}
	probe := dbpools.ManagerBreakerProbe(ctx, nil, nil, nil, isoCtrl.BreakerSnapshots)
	foundDrainBreaker, foundExtBreaker := false, false
	for _, b := range probe(time.Now().UTC()) {
		if b.Name() == stoploss.BreakerName && b.State().String() == "paused" {
			foundDrainBreaker = true
		}
		if b.Name() == "extension.host_restart" {
			foundExtBreaker = true
		}
	}
	if !foundDrainBreaker || !foundExtBreaker {
		t.Fatalf("ManagerBreakerProbe missing expected families: stoploss=%v ext=%v", foundDrainBreaker, foundExtBreaker)
	}

	// GET lists the active directive with matching revision.
	code, body = httpStopLossJSON(t, s, http.MethodGet, "/api/v1/assistant/stoploss", nil, "")
	if code != http.StatusOK {
		t.Fatalf("GET stoploss = %d: %s", code, body)
	}
	var listResp assistantwire.StopLossListResponse
	if err := json.Unmarshal(body, &listResp); err != nil {
		t.Fatalf("decode list resp: %v", err)
	}
	if listResp.Revision != drainResp.Revision || len(listResp.Items) != 1 || listResp.Items[0].ID != "sl-box-drain" {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// Escalate to CANCEL on machine "box":
	// - interrupts w-active via session.interrupt
	// - NEVER auto-denies or interrupts w-owner holding pending ownerDecides card!
	code, body = httpStopLossJSON(t, s, http.MethodPost, "/api/v1/assistant/stoploss", assistantwire.StopLossCreateRequest{
		ID:     "sl-box-cancel",
		Scope:  proto.StopLossScopeMachine,
		Target: "box",
		Action: proto.StopLossActionCancel,
		Reason: "emergency halt",
	}, "")
	if code != http.StatusOK {
		t.Fatalf("POST cancel = %d: %s", code, body)
	}
	var cancelResp assistantwire.StopLossMutateResponse
	if err := json.Unmarshal(body, &cancelResp); err != nil {
		t.Fatalf("decode cancel resp: %v", err)
	}
	if cancelResp.Revision <= drainResp.Revision || cancelResp.Interrupted != 1 {
		t.Fatalf("cancel response mismatch (want rev>%d interrupted=1): %+v", drainResp.Revision, cancelResp)
	}
	h.mu.Lock()
	gotInterrupts := append([]string(nil), h.interrupts...)
	h.mu.Unlock()
	if len(gotInterrupts) != 1 || gotInterrupts[0] != "box/w-active" {
		t.Fatalf("interrupts = %v, want [box/w-active] (w-owner must stay untouched)", gotInterrupts)
	}
	select {
	case r := <-cardResolved:
		t.Fatalf("cancel MUST NEVER auto-deny pending ownerDecides card: %+v", r)
	default:
	}

	// DELETE clears directive with strictly advancing revision; missing ID returns 404.
	if code, _ := httpStopLossJSON(t, s, http.MethodDelete, "/api/v1/assistant/stoploss/does-not-exist", nil, ""); code != http.StatusNotFound {
		t.Fatalf("DELETE unknown id = %d, want 404", code)
	}
	code, body = httpStopLossJSON(t, s, http.MethodDelete, "/api/v1/assistant/stoploss/sl-box-cancel", nil, "")
	if code != http.StatusOK {
		t.Fatalf("DELETE cancel = %d: %s", code, body)
	}
	var delCancelResp assistantwire.StopLossMutateResponse
	if err := json.Unmarshal(body, &delCancelResp); err != nil {
		t.Fatal(err)
	}
	if delCancelResp.Revision <= cancelResp.Revision || delCancelResp.Directive.State != proto.StopLossStateCleared {
		t.Fatalf("DELETE must monotonically advance revision: %+v", delCancelResp)
	}
	code, _ = httpStopLossJSON(t, s, http.MethodDelete, "/api/v1/assistant/stoploss/sl-box-drain", nil, "")
	if code != http.StatusOK {
		t.Fatalf("DELETE drain = %d, want 200", code)
	}
	// Clear isolated controller -> breaker returns to closed.
	if _, _, _, err := isoCtrl.Clear(ctx, "sl-probe-drain", "owner"); err != nil {
		t.Fatal(err)
	}
	foundClosed := false
	for _, b := range probe(time.Now().UTC()) {
		if b.Name() == stoploss.BreakerName && b.State().String() == "closed" {
			foundClosed = true
		}
	}
	if !foundClosed {
		t.Fatal("expected stoploss.directives breaker to return to closed after all directives cleared")
	}
}

type fakeExpiryDevs struct {
	broadcasts int
	wakes      int
}

func (f *fakeExpiryDevs) BroadcastStopLoss(_ context.Context, _ proto.StopLossSnapshot) (int, int) {
	f.broadcasts++
	return 0, 1
}

func (f *fakeExpiryDevs) WakeHeldForStopLoss() { f.wakes++ }

func TestStopLossPartOfInheritanceAndExpirySweepWake(t *testing.T) {
	// 1. Child todo inherits root workflow stop-loss via PartOf chain.
	s, _ := newCancelInterruptService(t)
	ctx := t.Context()
	rootID, err := runToolOn(t, s, "server", "conv1", "todo_create", map[string]any{"title": "Root workflow"})
	if err != nil {
		t.Fatalf("todo_create root: %v", err)
	}
	var rootObj struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(rootID), &rootObj)
	if rootObj.ID != "" {
		childRaw, err := runToolOn(t, s, "server", "conv1", "todo_create", map[string]any{"title": "Child task", "part_of": rootObj.ID})
		if err != nil {
			t.Fatalf("todo_create child: %v", err)
		}
		var childObj struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(childRaw), &childObj)
		if childObj.ID != "" {
			if code, body := httpStopLossJSON(t, s, http.MethodPost, "/api/v1/assistant/stoploss", assistantwire.StopLossCreateRequest{
				ID: "sl-root-wf", Scope: proto.StopLossScopeWorkflow, Target: "todo:" + rootObj.ID, Action: proto.StopLossActionDrain, Reason: "root workflow drained",
			}, ""); code != http.StatusOK {
				t.Fatalf("POST root workflow drain = %d: %s", code, body)
			}
			_, startErr := runToolOn(t, s, "server", "conv1", "agent_start", map[string]any{
				"machine": "box", "cwd": "/code/app", "prompt": "child work", "todo_id": childObj.ID,
			})
			if startErr == nil || !strings.Contains(startErr.Error(), "stop-loss") {
				t.Fatalf("child todo under drained root workflow must be blocked, got: %v", startErr)
			}
		}
	}

	// 2. SweepExpiredStopLoss expires TTL directives, broadcasts snapshot, and wakes held work.
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctrl := stoploss.NewController(nil, stoploss.WithClock(func() time.Time { return now }))
	if _, _, err := ctrl.Activate(ctx, proto.StopLossDirective{
		ID: "sl-sweep-1", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionDrain,
	}, time.Minute); err != nil {
		t.Fatal(err)
	}
	devs := &fakeExpiryDevs{}
	if n := taskapp.SweepExpiredStopLoss(ctx, ctrl, devs, nil); n != 0 || devs.broadcasts != 0 || devs.wakes != 0 {
		t.Fatalf("before expiry sweep should be no-op: n=%d devs=%+v", n, devs)
	}
	now = now.Add(2 * time.Minute)
	if n := taskapp.SweepExpiredStopLoss(ctx, ctrl, devs, nil); n != 1 || devs.broadcasts != 1 || devs.wakes != 1 {
		t.Fatalf("after expiry sweep should broadcast and wake held work: n=%d devs=%+v", n, devs)
	}
}
