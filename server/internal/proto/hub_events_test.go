package proto

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Each typed event must marshal to exactly the bytes of the map[string]any the hub sent before P7 (#15397): the
// apps, the event log and the hub's own tests read these messages.
func TestHubEventsMatchTheirMapBytes(t *testing.T) {
	at := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	ix := Interaction{ID: "ix-1", Kind: IxElicitation, CreatedAt: at}
	cases := []struct {
		name  string
		typed HubEvent
		old   map[string]any
	}{
		{"machines", NewMachinesEvent([]Machine{{ID: "m1"}}), map[string]any{"type": "machines", "machines": []Machine{{ID: "m1"}}}},
		{"machines empty", NewMachinesEvent(nil), map[string]any{"type": "machines", "machines": []Machine(nil)}},
		{"sessions", NewSessionsEvent(wireids.MachineID("m1"), []Session{{SessionID: "s1", MachineID: "m1"}}),
			map[string]any{"type": "sessions", "machine_id": "m1", "sessions": []Session{{SessionID: "s1", MachineID: "m1"}}}},
		{"sessions_list", NewSessionsListEvent("r7"), map[string]any{"type": "sessions_list", "revision": "r7"}},
		{"interaction", NewInteractionEvent(ix), map[string]any{"type": "interaction", "interaction": ix}},
		{"interaction_resolved", NewInteractionResolvedEvent(ix),
			map[string]any{"type": "interaction_resolved", "id": "ix-1", "created_at": at}},
		{"interaction_resolved legacy", NewInteractionResolvedEvent(Interaction{ID: "ix-2"}),
			map[string]any{"type": "interaction_resolved", "id": "ix-2"}},
		{"interaction_resolved answered", func() HubEvent {
			e := NewInteractionResolvedEvent(ix)
			e.AnswerDelivery, e.AnsweredBy, e.Reason, e.Answers = "queued", "assistant", "because", map[string]string{"q": "a"}
			return e
		}(), map[string]any{"type": "interaction_resolved", "id": "ix-1", "created_at": at, "answer_delivery": "queued",
			"answered_by": "assistant", "reason": "because", "answers": map[string]string{"q": "a"}}},
		{"revs", NewRevsEvent("m1", map[string]int64{"s1": 3}),
			map[string]any{"type": "revs", "machine_id": "m1", "revs": map[string]int64{"s1": 3}}},
		{"conversation_deleted", NewConversationDeletedEvent("m1", "s1"),
			map[string]any{"type": "conversation_deleted", "machine_id": "m1", "session_id": "s1"}},
		{"hub_restarting", NewHubRestartingEvent(3 * time.Second),
			map[string]any{"type": "hub_restarting", "back_in_ms": int64(3000)}},
		{"broadcast_resync", NewBroadcastResyncEvent("m-1", 12, "bus_broadcast_overflow"),
			map[string]any{"type": "broadcast_resync", "dropped": int64(12), "manager": "m-1", "reason": "bus_broadcast_overflow"}},
	}
	for _, tc := range cases {
		got, err := json.Marshal(tc.typed)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		want, err := json.Marshal(tc.old)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if string(got) != string(want) {
			t.Errorf("%s:\n typed %s\n map   %s", tc.name, got, want)
		}
		var head struct {
			Type HubEventType `json:"type"`
		}
		if json.Unmarshal(got, &head) != nil || head.Type != tc.typed.HubEventType() || !head.Type.Valid() {
			t.Errorf("%s: type %q, want %q", tc.name, head.Type, tc.typed.HubEventType())
		}
	}
	if HubEventType("delta").Valid() {
		t.Error("an untyped message type reads as valid")
	}
}
