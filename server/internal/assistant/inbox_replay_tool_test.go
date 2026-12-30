//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestInboxReplayToolForwardsBoundedReplay(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	h.in.mu.Lock()
	h.in.asked = nil
	h.in.mu.Unlock()
	args := `{"chat_id":"oc_example_chat","start":"2026-11-13T10:00:00Z","end":"2026-11-13T10:30:00Z","message_ids":["om_first","om_second"]}`
	if _, err := h.Service.toolInboxReplay(ctx, json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	h.in.mu.Lock()
	asked := append([]AppCall(nil), h.in.asked...)
	h.in.mu.Unlock()
	var calls []AppCall
	for _, call := range asked {
		if call.AppID == assistantwire.AppInbox && call.Method == assistantwire.InboxCollect {
			calls = append(calls, call)
		}
	}
	if len(calls) != 1 {
		t.Fatalf("InboxCollect calls = %d, want 1; all calls: %+v", len(calls), asked)
	}
	var req assistantwire.InboxCollectRequest
	if err := json.Unmarshal(calls[0].Params, &req); err != nil {
		t.Fatal(err)
	}
	if req.Round != "" || req.LarkReplay == nil || req.LarkReplay.ChatID != "oc_example_chat" ||
		req.LarkReplay.Start != "2026-11-13T10:00:00Z" || req.LarkReplay.End != "2026-11-13T10:30:00Z" ||
		strings.Join(req.LarkReplay.MessageIDs, ",") != "om_first,om_second" {
		t.Fatalf("InboxCollect replay request = %+v", req)
	}
}

func TestInboxReplayToolReadOnlyMakesNoAppCalls(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["root"] = &record.InboxItem{ID: "root", Source: "larkcli", Last: "om_target", Context: "root om_real",
		SourceTrusted: boolPtr(true), UpdatedAt: time.Now(), Connector: &InboxConnector{Thread: "larkcli:chat:oc_example_chat"}}
	h.Service.inbox.Release()
	h.in.mu.Lock()
	h.in.asked = nil
	h.in.mu.Unlock()
	args := `{"chat_id":"oc_example_chat","start":"2026-11-13T10:00:00Z","end":"2026-11-13T10:30:00Z","message_ids":["om_target"],"read_only":true}`
	raw, err := h.Service.toolInboxReplay(ctx, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, `{"items":[{"id":"root"`) || !strings.Contains(raw, "root om_real") {
		t.Fatalf("receipt = %s", raw)
	}
	h.in.mu.Lock()
	defer h.in.mu.Unlock()
	if len(h.in.asked) != 0 {
		t.Fatalf("read_only made app calls: %+v", h.in.asked)
	}
}

func TestInboxReplayToolBlocksOutwardReaders(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	h.in.mu.Lock()
	h.in.asked = nil
	h.in.mu.Unlock()
	args := json.RawMessage(`{"chat_id":"oc_example_chat","start":"2026-11-13T10:00:00Z","end":"2026-11-13T10:30:00Z","message_ids":["om_target"]}`)
	if _, err := h.Service.toolInboxReplay(withOutwardReader(ctx), args); err == nil {
		t.Fatal("outward reader replay was allowed")
	}
	h.in.mu.Lock()
	defer h.in.mu.Unlock()
	for _, call := range h.in.asked {
		if call.Method == assistantwire.InboxCollect {
			t.Fatalf("outward denial called InboxCollect: %+v", call)
		}
	}
}

func TestInboxReplayToolValidatesBoundsAndIDs(t *testing.T) {
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{
		`{"chat_id":"xoc_example_chat","start":"2026-11-13T10:00:00Z","end":"2026-11-13T10:30:00Z","message_ids":["om_target"]}`,
		`{"chat_id":"oc_example_chat","start":"2026-11-13T10:00:00Z","end":"2026-11-13T10:30:00Z","message_ids":["om_target"],"unexpected":true}`,
	} {
		if _, err := h.Service.toolInboxReplay(context.Background(), json.RawMessage(args)); err == nil {
			t.Errorf("accepted invalid args: %s", args)
		}
	}
}
