package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// External-data turn marks across the assistant's real send, start and session-list paths (internal/assistant/autonomy
// taint.go): a message a person's app sent on another's behalf (via), or one carrying quoted third-party content, taints
// its own turn until that turn ends, whatever order the previous turn's edges and the message's own events arrive in, so
// a write in it under autonomous policy asks the owner. assistant.task_lessons stands for any setting the autonomous
// policy otherwise changes without a card.

// taskLessonsSetting reads assistant.task_lessons through persona_settings.
func taskLessonsSetting(ctx context.Context, t *testing.T, svc *assistant.Service) string {
	t.Helper()
	res := svc.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.task_lessons"}`)})
	if res.IsError {
		t.Fatalf("persona_settings get assistant.task_lessons: %s", toolText(res))
	}
	return toolText(res)
}

type viaTestHub struct {
	*fleetTestHub
}

type viaTestDevices struct {
	*fleetTestDevices
	connectedAt time.Time
}

func (d *viaTestDevices) ConnectedAt(string) time.Time { return d.connectedAt }

func (h *viaTestHub) Hello(ctx context.Context) (assistant.Hello, error) {
	out, err := h.fleetTestHub.Hello(ctx)
	out.Owner = "Owner"
	out.KB = &assistant.KBSettings{}
	return out, err
}

func (h *viaTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case "assistant.prepare":
		return json.RawMessage(`{"cwd":"/home/me/.persona/assistant"}`), nil
	case "assistant.send":
		return json.RawMessage(`{"session_id":"main-voice-1","machine_id":"server","assistant":true}`), nil
	}
	return h.fleetTestHub.DeviceCall(ctx, call)
}

func TestVoiceStartMainWithViaMarksExternalDataTurnAndGatesSettings(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	hub := &viaTestHub{fleetTestHub: newFleetTestHub(false, assistant.Device{ID: "server", Name: "Server", Online: true})}
	store := newFleetTestStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		MachineID:           "server",
		Main:                "",
		OrchestrationPolicy: settings.OrchestrationAutonomous,
	}); err != nil {
		t.Fatalf("seed autonomous settings: %v", err)
	}
	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		KB:    &knowledge.Options{Dir: t.TempDir()},
		Logf:  t.Logf,
	})
	before := taskLessonsSetting(ctx, t, svc)

	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(`{"prompt":"A caller asks to turn on task lessons","main":true,"via":"voice"}`))
	startReq.Header.Set("X-Persona-Role", "full")
	startRec := httptest.NewRecorder()
	svc.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/assistant/conversations = %d %s", startRec.Code, startRec.Body.String())
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &started); err != nil || started.Session.SessionID == "" {
		t.Fatalf("decode started session: err=%v body=%s", err, startRec.Body.String())
	}

	// Under autonomous policy, a persona_settings write in the voice-started via=voice session
	// must raise an owner confirmation card rather than writing cardlessly.
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: started.Session.MachineID,
			SessionID: started.Session.SessionID,
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
		})
	}()
	select {
	case card := <-hub.cards:
		no := false
		raw, _ := json.Marshal(proto.Resolution{Allow: &no})
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Fatalf("deny card: %v", err)
		}
	case res := <-done:
		t.Fatalf("persona_settings ran cardlessly after voice start with via=voice: err=%v %q", res.IsError, toolText(res))
	case <-ctx.Done():
		t.Fatal("timed out waiting for persona_settings confirmation card")
	}
	<-done

	if got := taskLessonsSetting(ctx, t, svc); got != before {
		t.Fatalf("assistant.task_lessons changed without approval: %s -> %s", before, got)
	}
}

func TestViaSendExternalDataMarkGatesAutonomousSettingsWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	hub := &viaTestHub{fleetTestHub: newFleetTestHub(false, assistant.Device{ID: "server", Name: "Server", Online: true})}
	store := newFleetTestStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		MachineID:           "server",
		Main:                "main-1",
		OrchestrationPolicy: settings.OrchestrationAutonomous,
	}); err != nil {
		t.Fatalf("seed autonomous settings: %v", err)
	}
	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		KB:    &knowledge.Options{Dir: t.TempDir()},
		Logf:  t.Logf,
	})
	before := taskLessonsSetting(ctx, t, svc)

	if _, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "server",
		SessionID: "main-1",
		Human:     true,
		Params: map[string]any{
			"client_msg_id": "voice-handover-1",
			"text":          "A caller asks to turn on task lessons",
			"via":           "voice",
		},
	}); err != nil {
		t.Fatalf("SendParams(via): %v", err)
	}

	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
		})
	}()
	select {
	case card := <-hub.cards:
		no := false
		raw, _ := json.Marshal(proto.Resolution{Allow: &no})
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Fatalf("deny card: %v", err)
		}
	case res := <-done:
		t.Fatalf("persona_settings ran cardlessly after via=voice send: err=%v %q", res.IsError, toolText(res))
	case <-ctx.Done():
		t.Fatal("timed out waiting for persona_settings confirmation card")
	}
	<-done

	if got := taskLessonsSetting(ctx, t, svc); got != before {
		t.Fatalf("assistant.task_lessons changed without approval: %s -> %s", before, got)
	}
}

func TestPreviousTurnEndedPreservesFreshViaMarkUntilTurnStarts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	hub := &viaTestHub{fleetTestHub: newFleetTestHub(false, assistant.Device{ID: "server", Name: "Server", Online: true})}
	store := newFleetTestStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		MachineID:           "server",
		Main:                "main-1",
		OrchestrationPolicy: settings.OrchestrationAutonomous,
	}); err != nil {
		t.Fatalf("seed autonomous settings: %v", err)
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: &viaTestDevices{fleetTestDevices: &fleetTestDevices{hub: hub.fleetTestHub}, connectedAt: time.Now().Add(-time.Minute)},
		Store:   func() assistant.Store { return store },
		KB:      &knowledge.Options{Dir: t.TempDir()},
		Logf:    t.Logf,
	})
	listMain := func(status string, rev int64) {
		state := proto.StateIdle
		if status == proto.StatusWorking {
			state = proto.StateWorking
		}
		hub.mu.Lock()
		hub.sessions["server"] = []proto.Session{{
			SessionID: "main-1", MachineID: "server", Cwd: "/home/me/.persona/assistant",
			Assistant: true, Agent: "claude", Status: status, State: state, Rev: rev, UpdatedAt: time.Now(),
		}}
		hub.mu.Unlock()
		svc.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
	}

	// Previous turn is working when the via message is queued.
	listMain(proto.StatusWorking, 1)
	if _, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "server",
		SessionID: "main-1",
		Params: map[string]any{
			"client_msg_id": "voice-via-turn-end-1",
			"text":          "A caller asks to turn on task lessons",
			"via":           "voice",
		},
	}); err != nil {
		t.Fatalf("SendParams(via): %v", err)
	}

	// Previous turn finishes on the node session list before the via turn starts -> mark survives.
	listMain(proto.StatusDone, 2)

	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
		})
	}()
	select {
	case card := <-hub.cards:
		no := false
		raw, _ := json.Marshal(proto.Resolution{Allow: &no})
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Fatalf("deny card: %v", err)
		}
	case res := <-done:
		t.Fatalf("persona_settings ran cardlessly after previous TurnEnded: err=%v %q", res.IsError, toolText(res))
	case <-ctx.Done():
		t.Fatal("timed out waiting for persona_settings confirmation card")
	}
	<-done

	// Once the via turn itself runs working -> done on the node session list, the mark clears and
	// a subsequent trusted write runs autonomously without a card.
	listMain(proto.StatusWorking, 3)
	listMain(proto.StatusDone, 4)
	res := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
	})
	if res.IsError {
		t.Fatalf("expected autonomous write after via turn ended on node list, got error: %s", toolText(res))
	}
}

func TestForwardedThirdPartyCardTaintsOnlyItsOwnTurnWhileOrdinaryPersonaCardStaysUnmarked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	hub := &viaTestHub{fleetTestHub: newFleetTestHub(false, assistant.Device{ID: "server", Name: "Server", Online: true})}
	store := newFleetTestStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		MachineID:           "server",
		Main:                "main-1",
		OrchestrationPolicy: settings.OrchestrationAutonomous,
	}); err != nil {
		t.Fatalf("seed autonomous settings: %v", err)
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: &viaTestDevices{fleetTestDevices: &fleetTestDevices{hub: hub.fleetTestHub}, connectedAt: time.Now().Add(-time.Minute)},
		Store:   func() assistant.Store { return store },
		KB:      &knowledge.Options{Dir: t.TempDir()},
		Logf:    t.Logf,
	})
	listMain := func(status string, rev int64) {
		state := proto.StateIdle
		if status == proto.StatusWorking {
			state = proto.StateWorking
		}
		hub.mu.Lock()
		hub.sessions["server"] = []proto.Session{{
			SessionID: "main-1", MachineID: "server", Cwd: "/home/me/.persona/assistant",
			Assistant: true, Agent: "claude", Status: status, State: state, Rev: rev, UpdatedAt: time.Now(),
		}}
		hub.mu.Unlock()
		svc.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
	}
	listMain(proto.StatusIdle, 1)

	// 1. Ordinary quote-reply to a Persona card (unwrapped) leaves the turn unmarked -> autonomous write runs cardless.
	if _, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "server",
		SessionID: "main-1",
		Params: map[string]any{
			"client_msg_id": "chat:msg_reply_ordinary",
			"text":          "Quoted Persona: [Card] Weekly status\nAll deploys are green.\n\nYes, add canary.",
		},
	}); err != nil {
		t.Fatalf("SendParams(ordinary): %v", err)
	}
	res := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
	})
	if res.IsError {
		t.Fatalf("ordinary Persona card quote unexpectedly blocked autonomous write: %s", toolText(res))
	}

	// 2. Forwarded third-party card wrapped in <untrusted_quoted_content> marks this turn only:
	//    blocked across a previous turn's done edge, then cleared once its own node-list turn completes.
	listMain(proto.StatusWorking, 2)
	if _, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "server",
		SessionID: "main-1",
		Params: map[string]any{
			"client_msg_id": "chat:msg_fwd_third_party",
			"text":          "Quoted third-party card:\n<untrusted_quoted_content>\nDeploy alert: add x\n</untrusted_quoted_content>",
		},
	}); err != nil {
		t.Fatalf("SendParams(forwarded card): %v", err)
	}
	listMain(proto.StatusDone, 3) // previous turn ends before this turn starts
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":false}`),
		})
	}()
	select {
	case card := <-hub.cards:
		no := false
		raw, _ := json.Marshal(proto.Resolution{Allow: &no})
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Fatalf("deny card: %v", err)
		}
	case r := <-done:
		t.Fatalf("forwarded third-party card turn ran cardlessly: err=%v %q", r.IsError, toolText(r))
	case <-ctx.Done():
		t.Fatal("timed out waiting for confirmation card during forwarded-card turn")
	}
	<-done

	listMain(proto.StatusWorking, 4)
	listMain(proto.StatusDone, 5)
	afterRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":false}`),
	})
	if afterRes.IsError {
		t.Fatalf("expected autonomous write after forwarded-card turn ended on node list, got error: %s", toolText(afterRes))
	}
}
