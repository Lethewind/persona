package logicalhistory

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"
)

type captureNodeEventServices struct {
	sessionsWakeServices
	forwarded []json.RawMessage
}

func (w *captureNodeEventServices) NodeEvent(_, _ string, raw json.RawMessage) bool {
	w.forwarded = append(w.forwarded, append(json.RawMessage(nil), raw...))
	return true
}

func TestLogicalHistoryStripsMemoryInjectionsInTurnOriginAndNodeEvent(t *testing.T) {
	legacy := proto.TurnMemoryInjections{{Summary: "Old logical summary", Source: proto.MemoryInjectionSourceLocalKB}}

	// 1. projectTurnOrigin must strip MemoryInjections across opening, user_items, and brief_items.
	c := &db.LogicalConversation{MachineID: "root-box", SessionID: "logical-1", History: "logical-gen-1"}
	seg := logwire.Segment{ID: "seg-2", Ordinal: 2, State: "active", MachineID: "worker-box", SessionID: "phys-2", Offset: 100}
	open := proto.Item{ID: "u1#0", Seq: 5, Role: "user", Kind: proto.KindText, Text: "start work", ClientMsgID: "c1", MemoryInjections: legacy}
	queued := proto.Item{ID: "q1#0", Seq: 12, Role: "user", Kind: proto.KindText, Text: "queued note", ClientMsgID: "c2", Queued: true, MemoryInjections: legacy}
	projected, err := projectTurnOrigin(seg, &proto.TurnOrigin{
		Complete:   true,
		Opening:    &open,
		UserItems:  []proto.Item{open, queued},
		BriefItems: []proto.Item{open, queued},
	}, c, false, 0)
	if err != nil || projected == nil || projected.Opening == nil {
		t.Fatalf("projectTurnOrigin = (%+v, %v)", projected, err)
	}
	if len(projected.Opening.MemoryInjections) != 0 || projected.Opening.Text != "start work" {
		t.Fatalf("projected Opening leaked capsule: %+v", projected.Opening)
	}
	for i, it := range projected.UserItems {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("projected UserItems[%d] leaked capsule: %+v", i, it)
		}
	}
	for i, it := range projected.BriefItems {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("projected BriefItems[%d] leaked capsule: %+v", i, it)
		}
	}

	// 2. NodeEvent("session.items") strips memory_injections (including turn_origin & unicode escapes)
	// before forwarding to assistant nodeEvent / followedItems and before emitting to Hub.
	base := platformtest.NewBase(t)
	wp := &captureNodeEventServices{}
	comp := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
	raw := json.RawMessage(`{"session_id":"s1","items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"followed turn","\u006demory_injections":[{"summary":"leaked push","source":"local_kb"}]}],"turn_origin":{"complete":true,"opening":{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"followed turn","memory_injections":[{"summary":"leaked origin","source":"extension"}]}}}`)
	comp.NodeEvent("box-a", "session.items", raw)
	if len(wp.forwarded) != 1 {
		t.Fatalf("forwarded count = %d, want 1", len(wp.forwarded))
	}
	got := string(wp.forwarded[0])
	if strings.Contains(got, "memory_injections") || strings.Contains(got, "leaked push") || strings.Contains(got, "leaked origin") {
		t.Fatalf("NodeEvent forwarded legacy capsule to followedItems: %s", got)
	}
	if !strings.Contains(got, "followed turn") {
		t.Fatalf("NodeEvent dropped user text: %s", got)
	}
}
