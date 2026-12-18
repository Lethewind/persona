//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func attentionTestItem(seq int, at time.Time, role, kind, text string) proto.Item {
	return proto.Item{Seq: seq, TS: at, Role: role, Kind: kind, Text: text}
}

func attentionTestTool(seq int, at time.Time, id, name, input string) proto.Item {
	return proto.Item{Seq: seq, TS: at, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name, ToolInput: json.RawMessage(input)}
}

func attentionTestResult(seq int, at time.Time, id, text string, failed bool) proto.Item {
	return proto.Item{Seq: seq, TS: at, Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: text, IsError: failed}
}

func attentionTestItems(visibleAt, silentAt time.Time) []proto.Item {
	return []proto.Item{
		attentionTestItem(1, visibleAt.Add(-time.Minute), "user", proto.KindText, "Show the result"),
		attentionTestItem(2, visibleAt.Add(-time.Second), "assistant", proto.KindText, "The earlier result"),
		attentionTestItem(3, visibleAt, "", "turn_duration", ""),
		{Seq: 4, TS: silentAt.Add(-time.Minute), Role: "user", Kind: proto.KindText,
			Text: prompts.MessageSourceText("Check the task", &proto.MessageSource{Kind: proto.SourceSupervision})},
		attentionTestTool(5, silentAt.Add(-2*time.Second), "finish", "mcp__persona__supervision_finish", `{"visibility":"silent","summary":"Handled"}`),
		attentionTestResult(6, silentAt.Add(-time.Second), "finish", `{"visibility":"silent","summary":"Handled"}`, false),
		attentionTestItem(7, silentAt, "", "turn_duration", ""),
	}
}

func attentionTestRenumber(items []proto.Item) []proto.Item {
	out := append([]proto.Item(nil), items...)
	for i := range out {
		out[i].Seq = i + 1
	}
	return out
}

func TestMainConversationAttentionPrecomputedOnSessionList(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	at := time.Date(2026, 11, 22, 8, 30, 0, 0, time.UTC)
	f.setItems(attentionTestRenumber(attentionTestItems(at, at.Add(time.Minute))[3:])...)
	row := proto.Session{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusDone, State: proto.StateUnread, Rev: 11}
	s.setSessions("server", []proto.Session{row})
	// The scan runs off the node's read loop (#16214): wait for its verdict.
	waitFor(t, "the scan to cache the silent classification", func() bool {
		_, ok := s.conversationAttention().CachedVerdict("server", "conv1", 11)
		return ok
	})
	entry, ok := s.conversationAttention().CachedVerdict("server", "conv1", 11)
	if !ok || !entry.Silent {
		t.Fatalf("setSessions did not precompute the silent classification: %+v, %v", entry, ok)
	}
	s.conversationAttention().Apply(&row, "conv1", "server")
	if row.State != proto.StateIdle {
		t.Fatalf("the cached silent classification was not applied: %s", row.State)
	}
	if reads := itemReads(f); reads != 1 {
		t.Fatalf("setSessions read the transcript %d times, want once", reads)
	}
	s.setSessions("server", []proto.Session{row})
	if reads := itemReads(f); reads != 1 {
		t.Fatalf("the same revision was scanned again: %d reads", reads)
	}
}

func TestMainConversationWaitingCountAndExactItems(t *testing.T) {
	s := newFleetTestNoStore(t).s // Count projection only; do not start the task fixture's session publications.
	s.fleetTakeSnapshot(Snapshot{Profile: &Profile{MachineID: "server", Main: "conv1"}})
	cards := []proto.Interaction{
		{ID: "question", MachineID: "server", SessionID: "conv1", Kind: proto.IxQuestion, ToolName: "ask_user"},
		{ID: "accepted", MachineID: "server", SessionID: "conv1", Kind: proto.IxQuestion, ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"accepted"}`)},
		{ID: "needs-user", MachineID: "server", SessionID: "conv1", Kind: proto.IxQuestion, ToolName: "task_review", ToolInput: json.RawMessage(`{"verdict":"needs_user"}`)},
		{ID: "owner-authorization", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission, OwnerProposal: true},
		{ID: "unstarted", MachineID: "server", SessionID: "conv1", Kind: proto.IxPlan, ToolName: "task_plan"},
		{ID: "failed-start", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission, ToolName: "task_retry"},
		{ID: "agent-permission", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission, ToolName: "Bash"},
		{ID: "terminal", MachineID: "server", SessionID: "conv1", Kind: proto.IxScreen},
		{ID: "superseded", MachineID: "server", SessionID: "conv1", Kind: proto.IxQuestion, ToolName: "ask_user", Delegating: true},
		{ID: "agent-permission-elsewhere", MachineID: "box", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash"},
	}
	s.fleet.mu.Lock()
	s.fleet.interactions = map[string]*pending{}
	for _, ix := range cards {
		s.fleet.interactions[ix.ID] = &pending{ix: ix}
	}
	s.fleet.mu.Unlock()

	main := s.decorateInventory("server", []proto.Session{{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle}}, false)
	if len(main) != 1 || main[0].PendingInteractions != 4 || main[0].State != proto.StateNeedsYou {
		t.Fatalf("main row = %+v, want exactly the four direct user cards", main)
	}
	var exact []string
	for _, ix := range cards {
		if ix.MachineID == "server" && ix.SessionID == "conv1" && cardpolicy.DirectUserInteraction(ix) {
			exact = append(exact, ix.ID)
		}
	}
	want := []string{"question", "accepted", "needs-user", "owner-authorization"}
	if len(exact) != len(want) {
		t.Fatalf("count and list disagree: %v", exact)
	}
	for i := range want {
		if exact[i] != want[i] {
			t.Fatalf("exact items = %v, want %v", exact, want)
		}
	}
	if got := len(s.pendingInteractions()); got != len(cards) {
		t.Fatalf("the full interaction API lost cards: %d, want %d", got, len(cards))
	}
	agent := s.decorateInventory("box", []proto.Session{{SessionID: "s1", Status: proto.StatusBlocked}}, false)
	if len(agent) != 1 || agent[0].PendingInteractions != 1 || agent[0].State != proto.StateNeedsYou {
		t.Fatalf("the Agents-list badge rule changed: %+v", agent)
	}
}
