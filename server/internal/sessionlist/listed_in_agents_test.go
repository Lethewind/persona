package sessionlist

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentsOnlyIncludesListedInAgentsAssistantRow(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	plainAssistant := proto.Session{
		MachineID: "box", SessionID: "conv-plain", Assistant: true, Origin: "user",
		Title: "Ordinary chat", State: proto.StateIdle, UpdatedAt: now,
	}
	movedLark := proto.Session{
		MachineID: "box", SessionID: "conv-lark", Assistant: true, Origin: "lark_agent",
		Title: "Lark thread", State: proto.StateWorking, UpdatedAt: now.Add(time.Minute),
	}
	movedLark.SetListedInAgents(true)
	codingAgent := proto.Session{
		MachineID: "box", SessionID: "agent-1", Assistant: false,
		Title: "Fix build", State: proto.StateIdle, UpdatedAt: now.Add(2 * time.Minute),
	}

	build := func(s proto.Session) Item {
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return IndexedRow(s.MachineID, ListID(s.MachineID, s.SessionID), &s, false, "assistant", "", "", proto.SessionChildren{}, raw, Item{})
	}

	var idx Index
	idx.Replace("box", []Item{build(plainAssistant), build(movedLark), build(codingAgent)})

	opts := Options{AgentsOnly: true, Roots: true}
	page, err := idx.Query(opts)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := idx.Counts(opts)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("AgentsOnly Total = %d, want 2", page.Total)
	}
	if counts.ActiveAgentsByMachine["box"] != 2 {
		t.Fatalf("ActiveAgentsByMachine = %+v, want box=2", counts.ActiveAgentsByMachine)
	}
	gotIDs := make(map[string]bool, len(page.Sessions))
	for _, row := range page.Sessions {
		raw, ok := row.(json.RawMessage)
		if !ok {
			t.Fatalf("row type = %T, want json.RawMessage", row)
		}
		var s proto.Session
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		gotIDs[s.SessionID] = true
		if s.SessionID == "conv-lark" && !s.IsListedInAgents() {
			t.Fatalf("conv-lark summary/full row dropped listed_in_agents")
		}
	}
	if !gotIDs["conv-lark"] || !gotIDs["agent-1"] || gotIDs["conv-plain"] {
		t.Fatalf("AgentsOnly rows = %+v, want conv-lark and agent-1 only", gotIDs)
	}

	// Moving conv-lark back to Persona chats removes it from AgentsOnly.
	movedLark.SetListedInAgents(false)
	idx.Replace("box", []Item{build(plainAssistant), build(movedLark), build(codingAgent)})
	page, err = idx.Query(opts)
	if err != nil {
		t.Fatal(err)
	}
	counts, err = idx.Counts(opts)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || counts.ActiveAgentsByMachine["box"] != 1 {
		t.Fatalf("after moving back: Total=%d counts=%+v, want 1", page.Total, counts.ActiveAgentsByMachine)
	}
}
