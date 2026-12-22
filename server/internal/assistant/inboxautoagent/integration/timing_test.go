package integration_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type timingFleet struct{ *autoAgentFleetDevices }

func (*timingFleet) NodeAnnounced(id, capability string) bool {
	return id == "server" && capability == nodeproto.AssistantCapabilitySetup
}

func TestServiceInboxTiming(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reuse_%t", reuse), func(t *testing.T) {
			st := newAutoAgentMemStore()
			now := time.Now().UTC()
			const id = "private-item"
			const thread = "private-chat"
			seedGenericDMItem(t, st, id, thread, "private incoming message", now, func(row map[string]any) {
				row["arrived_at"] = now
				row["arrived_of"] = "m1"
				row["response_tier"] = string(assistantwire.ResponseTierDirectReply)
			})
			hub := newAutoAgentHub(assistantwire.InboxConfig{Agent: assistantwire.InboxAgentConfig{
				Enabled: true, ActiveChatCooldownSeconds: intPtr(0), SessionReuseWindowMinutes: intPtr(20),
			}})
			sid, route := "twin-1", "start"
			if !reuse {
				hub.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.DMDebounceSeconds = 1 })
			}
			if reuse {
				sid, route = "private-session", "reuse"
				prev := now.Add(-time.Minute)
				seedGenericDMItem(t, st, "private-old", thread, "private old message", prev, func(row map[string]any) {
					row["done_at"], row["done_by"] = prev, "replied"
					row["agent"] = map[string]any{"state": assistant.AgentRunning, "machine_id": "server", "session_id": sid, "of": "m1", "processing_turn": "private-old-turn"}
				})
				hub.setSession("server", proto.Session{SessionID: sid, MachineID: "server", Assistant: true, Origin: "inbox", Status: proto.StatusIdle, UpdatedAt: prev})
			}
			logs := make(chan string, 8)
			s := assistant.New(assistant.Options{Hub: hub, Devices: &timingFleet{&autoAgentFleetDevices{hub: hub}}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{},
				Logf: func(f string, args ...any) {
					if strings.HasPrefix(f, "inbox_timing ") {
						logs <- fmt.Sprintf(f, args...)
					}
				},
			})
			if code, _ := getInboxHTTP(t, s, "/api/v1/inbox"); code != 200 {
				t.Fatal(code)
			}
			if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
				t.Fatal(err)
			}
			send := waitForChan(t, hub.sendDone, "timed dispatch")
			turn := waitForPendingDrained(t, st, id)
			prompt, _ := send["text"].(string)
			if !strings.Contains(prompt, turn) {
				t.Fatal("turn absent from outbound prompt")
			}
			if !callInboxSuggestAs(t, s, sid, map[string]any{"kind": "reply", "text": "private stale", "processing_turn": "private-old-turn"}).IsError {
				t.Fatal("accepted stale suggestion")
			}
			if len(logs) != 0 {
				t.Fatal("stale write timed")
			}
			input, _ := json.Marshal(map[string]string{"processing_turn": turn, "text": "private draft"})
			items := []proto.Item{
				{Seq: 10, TS: now, Role: "user", Kind: proto.KindText, Text: prompt},
				{Seq: 11, TS: now.Add(9 * time.Millisecond), Role: "assistant", Kind: proto.KindText, TTFTMS: proto.Int64(4), Text: "private output"},
				{Seq: 12, TS: now.Add(11 * time.Millisecond), Role: "assistant", Kind: proto.KindToolUse, ToolName: "private-tool", ToolUseID: "private-id"},
				{Seq: 13, TS: now.Add(30 * time.Millisecond), Role: "user", Kind: proto.KindToolResult, ToolUseID: "private-id", Text: "private tool result"},
				{Seq: 14, TS: now.Add(50 * time.Millisecond), Role: "assistant", Kind: proto.KindToolUse, ToolName: "inbox_suggest", ToolUseID: "private-submit", ToolInput: input},
			}
			page, err := json.Marshal(assistantwire.SessionItems{SessionID: sid, Items: items})
			if err != nil {
				t.Fatal(err)
			}
			if !reuse {
				s.NodeEvent("server", "session.items", page)
			}
			if res := callInboxSuggestAs(t, s, sid, map[string]any{"kind": "reply", "text": "private draft", "processing_turn": turn}); res.IsError {
				t.Fatal("valid suggestion rejected")
			}
			line := waitForChan(t, logs, "saved timing")
			check := func(line string) {
				t.Helper()
				for _, bad := range []string{"private", turn, sid, "server", thread, "m1", "inbox_suggest", "Bob"} {
					if strings.Contains(line, bad) {
						t.Fatal("timing leaked content or identity")
					}
				}
				for _, key := range []string{"queue", "debounce", "context", "start_or_reuse", "dispatch_to_suggest", "write", "arrival_to_saved"} {
					if !regexp.MustCompile(" " + key + "_ms=[0-9]+( |$)").MatchString(line) {
						t.Errorf("missing %s in %s", key, line)
					}
				}
				if !reuse && (!regexp.MustCompile(" mcp_mounts_ms=[0-9]+ ").MatchString(line) || strings.Contains(line, " debounce_ms=0 ")) {
					t.Error(line)
				}
				if !strings.Contains(line, "route="+route+" ") || !strings.Contains(line, "triage_ms=unknown ") {
					t.Error(line)
				}
			}
			check(line)
			if reuse {
				if !strings.Contains(line, "ttft_ms=unknown ") {
					t.Error(line)
				}
				s.NodeEvent("server", "session.items", page)
				line = waitForChan(t, logs, "late runtime timing")
				if strings.Contains(line, "write_ms=") || strings.Contains(line, "private") || !strings.Contains(line, "event=runtime ") {
					t.Error(line)
				}
			}
			for _, want := range []string{"ttft_ms=4 ", "generation_wall_ms=50 ", "text_to_suggest_ms=41 ", "tool_union_ms=19 ", "wall_outside_tools_ms=31"} {
				if !strings.Contains(line, want) {
					t.Error(line)
				}
			}
			s.NodeEvent("server", "session.items", page)
			if len(logs) != 0 {
				t.Fatal("replay double counted")
			}
			raw, _, _ := st.InboxItem(t.Context(), id)
			if strings.Contains(string(raw), "inbox_timing") || strings.Contains(string(raw), "ttft_ms") {
				t.Fatal("diagnostics persisted")
			}
			t.Log(line)
		})
	}
}
