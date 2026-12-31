package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hold the answer at the node, after ToAnswer claimed it but before WentIn records delivery.
type answeringHub struct {
	*quietTestHub
	started, resume chan struct{}
}

func (h *answeringHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceAssistantSend {
		select {
		case <-h.started:
			return h.quietTestHub.DeviceCall(ctx, call)
		default:
			close(h.started)
		}
		select {
		case <-h.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.quietTestHub.DeviceCall(ctx, call)
}

func TestHandoverQuietFYIDuringAnswer(t *testing.T) {
	st := newInstrumentedLaterStore()
	h := relayfold.Handover{ID: "request", From: "main", To: "lead", State: relayfold.HandoverDelivered, At: time.Now().UTC()}
	if err := st.PutSetting(t.Context(), relayfold.HandoversKey, map[string]relayfold.Handover{h.ID: h}); err != nil {
		t.Fatal(err)
	}
	hub := &answeringHub{
		quietTestHub: &quietTestHub{sessions: []proto.Session{deadlineIdleSession("main"), deadlineIdleSession("lead")}},
		started:      make(chan struct{}), resume: make(chan struct{}),
	}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	answer := make(chan proto.ToolResult, 1)
	go func() {
		answer <- svc.Tool(t.Context(), assistant.ToolCall{
			MachineID: "server", SessionID: "lead", Name: "conversation_send",
			Arguments: json.RawMessage(`{"id":"main","text":"the answer"}`),
		})
	}()
	select {
	case <-hub.started:
	case res := <-answer:
		t.Fatalf("answer did not reach node: %+v", res)
	case <-time.After(5 * time.Second):
		t.Fatal("answer did not reach node in time")
	}
	fyi := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "lead", Name: "conversation_send",
		Arguments: json.RawMessage(`{"id":"main","text":"FYI","wake":false}`),
	})
	close(hub.resume)
	if res := <-answer; res.IsError || fyi.IsError || len(st.itemsForConv("main")) != 1 || hubSendCount(hub.quietTestHub, "main") != 1 {
		t.Fatalf("expected one answer and one quiet FYI: %+v, %+v", res, fyi)
	}
}
