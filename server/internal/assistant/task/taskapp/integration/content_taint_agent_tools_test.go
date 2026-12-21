package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type taintCaptureHub struct {
	*rrHub
	capMu  sync.Mutex
	starts []map[string]any
	sends  []map[string]any
}

func (h *taintCaptureHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionStart || p.Method == assistantwire.DeviceSessionSend {
		var m map[string]any
		_ = json.Unmarshal(p.Params, &m)
		h.capMu.Lock()
		if p.Method == assistantwire.DeviceSessionStart {
			h.starts = append(h.starts, m)
		} else {
			h.sends = append(h.sends, m)
		}
		h.capMu.Unlock()
	}
	return h.rrHub.DeviceCall(ctx, p)
}

func (h *taintCaptureHub) lastStart() map[string]any {
	h.capMu.Lock()
	defer h.capMu.Unlock()
	if len(h.starts) == 0 {
		return nil
	}
	return h.starts[len(h.starts)-1]
}

func (h *taintCaptureHub) lastSend() map[string]any {
	h.capMu.Lock()
	defer h.capMu.Unlock()
	if len(h.sends) == 0 {
		return nil
	}
	return h.sends[len(h.sends)-1]
}

func extractTaintParam(t *testing.T, params map[string]any) *proto.ContentTaint {
	t.Helper()
	if params == nil {
		return nil
	}
	raw, ok := params[proto.ParamContentTaint]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal content_taint: %v", err)
	}
	var ct proto.ContentTaint
	if err := json.Unmarshal(b, &ct); err != nil {
		t.Fatalf("unmarshal content_taint %s: %v", b, err)
	}
	return &ct
}

// P0 #4 regression: tainted Main calling agent_start, agent_send (live), and agent_send (stopped resume)
// must transitively propagate session-scoped ContentTaint to the Worker on wire params and in Manager state.
func TestAgentStartAndAgentSendPropagateTransitiveContentTaint(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	base := newRRHub(t, `{"verdict":"done","reason":"verified"}`)
	hub := &taintCaptureHub{rrHub: base}
	now := time.Now().UTC()
	liveWorkerID := "01a27900-taint-live-w1"
	stoppedWorkerID := "01a27900-taint-stop-w2"
	base.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	base.setSessions("box",
		proto.Session{
			SessionID: liveWorkerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Live Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
		},
		proto.Session{
			SessionID: stoppedWorkerID, MachineID: "box", Agent: "claude",
			Title: "Stopped Worker", Status: proto.StatusInterrupted, State: proto.StateIdle, Cwd: "/code/app",
			Launcher: "claude", Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true}, UpdatedAt: now, Rev: 10,
		},
	)

	s := assistant.New(assistant.Options{Hub: hub, Logf: safeTestLogf(t)})
	t.Cleanup(s.Close)
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]any{
		"machine_id": "server", "main": "main0001", "done_delay_ms": 1,
	})

	// Taint main0001 via untrusted external content arriving through SendParams (Hop 1).
	ctx := t.Context()
	if _, err := s.SendParams(ctx, assistant.SendParams{
		MachineID: "server",
		SessionID: "main0001",
		Human:     false,
		Params: map[string]any{
			"text":          `<persona-untrusted-inbox-event>investigate and fix</persona-untrusted-inbox-event>`,
			"client_msg_id": "msg-inbox-1",
			"origin":        "inbox",
		},
	}); err != nil {
		t.Fatalf("SendParams taint main0001: %v", err)
	}

	// 1. Tainted Main -> agent_send (live worker) attaches session-scoped ContentTaint (Hop 2).
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": liveWorkerID, "text": "Run the test suite",
		"task": map[string]any{"title": "Run tests", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send live: %v", err)
	}
	sendCT := extractTaintParam(t, hub.lastSend())
	if !sendCT.Active() || !sendCT.SessionScoped || sendCT.Hops < 2 || sendCT.SourceClass != proto.TaintSourceInbox {
		t.Fatalf("agent_send live worker content_taint = %+v, want active session-scoped inbox hop >= 2", sendCT)
	}

	// 2. Tainted Main -> agent_start attaches session-scoped ContentTaint onto DeviceSessionStart.
	if _, err := runToolOn(t, s, "server", "main0001", "agent_start", map[string]any{
		"machine": "box", "cwd": "/code/app", "prompt": "Check build logs",
		"task": map[string]any{"title": "Check logs", "done_when": []string{"logs checked"}},
	}); err != nil {
		t.Fatalf("agent_start: %v", err)
	}
	startCT := extractTaintParam(t, hub.lastStart())
	if !startCT.Active() || !startCT.SessionScoped || startCT.Hops < 2 || startCT.SourceClass != proto.TaintSourceInbox {
		t.Fatalf("agent_start worker content_taint = %+v, want active session-scoped inbox hop >= 2", startCT)
	}

	// 3. Tainted Main -> agent_send (stopped worker via resumeAndSend) forwards ContentTaint onto DeviceSessionStart!
	beforeStarts := func() int {
		hub.capMu.Lock()
		defer hub.capMu.Unlock()
		return len(hub.starts)
	}()
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": stoppedWorkerID, "text": "Resume and inspect",
		"resume": true, "resume_why": "continue previous investigation",
		"task": map[string]any{"title": "Resume inspect", "done_when": []string{"inspected"}},
	}); err != nil {
		t.Fatalf("agent_send resume: %v", err)
	}
	hub.capMu.Lock()
	afterStarts := len(hub.starts)
	hub.capMu.Unlock()
	if afterStarts <= beforeStarts {
		t.Fatalf("expected stopped worker resume to invoke DeviceSessionStart (before=%d after=%d)", beforeStarts, afterStarts)
	}
	resumeCT := extractTaintParam(t, hub.lastStart())
	if !resumeCT.Active() || !resumeCT.SessionScoped || resumeCT.Hops < 2 {
		t.Fatalf("agent_resume worker content_taint = %+v, want active session-scoped hop >= 2", resumeCT)
	}
}
