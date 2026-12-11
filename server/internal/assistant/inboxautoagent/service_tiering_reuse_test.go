package inboxautoagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func getInboxHTTP(t *testing.T, s *assistant.Service, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func toolResultText(res proto.ToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func callInboxSuggestAs(t *testing.T, s *assistant.Service, sessionID string, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.Tool(t.Context(), assistant.ToolCall{
		Name:      "inbox_suggest",
		Arguments: raw,
		MachineID: "server",
		SessionID: sessionID,
	})
}

func TestServiceL0NotifyOnlySkipsAutoTwinAndHonorsTwinFirstPolicy(t *testing.T) {
	st := newAutoAgentMemStore()
	now := time.Now().UTC()
	seedGenericDMItem(t, st, "l0-personal", "dm-personal", "Alice: Are you on 20x or 5x?", now, func(row map[string]any) {
		row["response_tier"] = string(assistantwire.ResponseTierNotifyOnly)
		conn := row["connector"].(map[string]any)
		conn["tags"] = []map[string]any{{"key": "chat", "value": "dm-personal", "name": "Personal DM"}}
	})
	seedGenericDMItem(t, st, "l1-work", "dm-work", "Bob: Can you share the release checklist link?", now, func(row map[string]any) {
		row["response_tier"] = string(assistantwire.ResponseTierDirectReply)
	})

	hub := newAutoAgentHub(assistantwire.InboxConfig{
		Agent: assistantwire.InboxAgentConfig{
			Enabled:                   true,
			Concurrency:               2,
			DMDebounceSeconds:         0,
			ActiveChatCooldownSeconds: intPtr(0),
			SessionReuseWindowMinutes: intPtr(0),
		},
	})
	s := newTestServiceWithFleet(t, st, hub)

	if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}

	// Only l1-work should start an AI twin session; l0-personal must remain untouched in Needs you.
	sent := waitForChan(t, hub.sendDone, "l1-work twin start")
	if text, _ := sent["text"].(string); !strings.Contains(text, "release checklist link") {
		t.Fatalf("expected l1-work to start, got prompt: %q", text)
	}
	if sid, _ := sent["session_id"].(string); sid != "" {
		t.Fatalf("expected fresh twin start (empty session_id), got %q", sid)
	}

	waitUntil(t, "l1-work recorded twin session", func() bool {
		ag, _ := getItemState(t, s, "l1-work")["agent"].(map[string]any)
		return ag != nil && ag["session_id"] != nil && ag["session_id"] != ""
	})

	code, l0Item := getInboxHTTP(t, s, "/api/v1/inbox/l0-personal")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox/l0-personal = %d", code)
	}
	if l0Item["status"] != assistant.StatusAction || l0Item["response_tier"] != string(assistantwire.ResponseTierNotifyOnly) {
		t.Fatalf("l0 item = status:%v response_tier:%v, want action/notify_only", l0Item["status"], l0Item["response_tier"])
	}
	if l0Item["agent"] != nil {
		t.Fatalf("L0 item unexpectedly started AI twin: %+v", l0Item["agent"])
	}
	if canDraft, _ := l0Item["can_draft"].(bool); !canDraft {
		t.Fatalf("L0 item must retain manual can_draft=true, got %+v", l0Item["can_draft"])
	}
	if hub.sendCount() != 1 {
		t.Fatalf("sendCount = %d, want 1 (only l1-work)", hub.sendCount())
	}

	// Adding an explicit TwinFirst policy on dm-personal overrides L0 and escalates it cleanly.
	pCode, pOut := postInbox(t, s, "/api/v1/inbox/policies", `{"item_id":"l0-personal","tag":"chat","twin":"first"}`)
	if pCode != http.StatusOK && pCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/inbox/policies = %d %v", pCode, pOut)
	}
	if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
		t.Fatalf("InboxCollected after TwinFirst: %v", err)
	}
	sent2 := waitForChan(t, hub.sendDone, "TwinFirst override twin start")
	if text, _ := sent2["text"].(string); !strings.Contains(text, "20x or 5x") {
		t.Fatalf("expected TwinFirst override to start l0-personal, got: %q", text)
	}
}

func TestServiceL1ForbidsAgentAndL2AdmissionBoundaries(t *testing.T) {
	st := newAutoAgentMemStore()
	now := time.Now().UTC()
	seedGenericDMItem(t, st, "item-l1", "dm-l1", "Alice: What is the reimbursement policy?", now, func(row map[string]any) {
		row["response_tier"] = string(assistantwire.ResponseTierDirectReply)
		row["agent"] = map[string]any{
			"state":           assistant.AgentRunning,
			"machine_id":      "server",
			"session_id":      "twin-l1",
			"of":              "m1",
			"processing_turn": "turn-l1",
		}
		row["handling"] = map[string]any{
			"state":      assistant.HandlingLooking,
			"machine_id": "server",
			"session_id": "twin-l1",
		}
	})
	seedGenericDMItem(t, st, "item-l2", "dm-l2", "Bob: Please dig into the prod logs and code regression.", now, func(row map[string]any) {
		row["response_tier"] = string(assistantwire.ResponseTierAgentEligible)
		row["agent"] = map[string]any{
			"state":           assistant.AgentRunning,
			"machine_id":      "server",
			"session_id":      "twin-l2",
			"of":              "m1",
			"processing_turn": "turn-l2",
		}
		row["handling"] = map[string]any{
			"state":      assistant.HandlingLooking,
			"machine_id": "server",
			"session_id": "twin-l2",
		}
	})

	hub := newAutoAgentHub(assistantwire.InboxConfig{
		Agent: assistantwire.InboxAgentConfig{
			Enabled:               true,
			AutoStartAgent:        true,
			AutoStartDelaySeconds: intPtr(60),
			Concurrency:           2,
		},
	})
	s := newTestServiceWithFleet(t, st, hub)

	// 1. L1 rejects kind="agent" by default.
	res := callInboxSuggestAs(t, s, "twin-l1", map[string]any{
		"kind":            "agent",
		"text":            "Investigate reimbursement code and generate report",
		"processing_turn": "turn-l1",
	})
	if !res.IsError || !strings.Contains(toolResultText(res), "direct-reply") {
		t.Fatalf("expected L1 kind=agent rejection, got isError=%v text=%q", res.IsError, toolResultText(res))
	}

	// 2. L1 accepts kind="reply".
	res = callInboxSuggestAs(t, s, "twin-l1", map[string]any{
		"kind":            "reply",
		"text":            "Gemini plans are still covered under the current policy.",
		"processing_turn": "turn-l1",
	})
	if res.IsError {
		t.Fatalf("expected L1 kind=reply to succeed, got error: %q", toolResultText(res))
	}

	// 3. Explicit owner instruction unlocks kind="agent" on L1, but L1 NEVER schedules auto_start_at.
	code, out := postInbox(t, s, "/api/v1/inbox/item-l1/suggestion", `{"version":1,"action":"instruct","text":"Please run a dedicated Agent to double-check all policy docs"}`)
	if code != http.StatusOK {
		t.Fatalf("instruct L1 item = %d %v", code, out)
	}
	freshL1Turn := waitForPendingDrained(t, st, "item-l1")
	res = callInboxSuggestAs(t, s, "twin-l1", map[string]any{
		"kind":            "agent",
		"text":            "Audit all reimbursement policy documents and produce a markdown summary",
		"processing_turn": freshL1Turn,
	})
	if res.IsError {
		t.Fatalf("owner-instructed L1 kind=agent should succeed, got: %q", toolResultText(res))
	}
	l1After := getItemState(t, s, "item-l1")
	sugL1, _ := l1After["suggestion"].(map[string]any)
	if sugL1 == nil || sugL1["kind"] != "agent" {
		t.Fatalf("expected agent suggestion on L1 after owner instruct, got %+v", sugL1)
	}
	if sugL1["auto_start_at"] != nil {
		t.Fatalf("L1 item must NEVER schedule auto_start_at, got %v", sugL1["auto_start_at"])
	}

	// 4. L2 rejects unmistakably shallow lookup-only agent instructions.
	res = callInboxSuggestAs(t, s, "twin-l2", map[string]any{
		"kind":            "agent",
		"text":            "Search the knowledge base and draft a reply to Bob",
		"processing_turn": "turn-l2",
	})
	if !res.IsError || !strings.Contains(toolResultText(res), "simple knowledge-base") {
		t.Fatalf("expected shallow lookup rejection on L2, got isError=%v text=%q", res.IsError, toolResultText(res))
	}

	// 5. L2 accepts genuine multi-step investigation and schedules auto_start_at.
	res = callInboxSuggestAs(t, s, "twin-l2", map[string]any{
		"kind":            "agent",
		"text":            "Inspect production logs and the repository diff to find the regression root cause and produce a summary report",
		"processing_turn": "turn-l2",
	})
	if res.IsError {
		t.Fatalf("expected deep L2 kind=agent to succeed, got: %q", toolResultText(res))
	}
	l2After := getItemState(t, s, "item-l2")
	sugL2, _ := l2After["suggestion"].(map[string]any)
	if sugL2 == nil || sugL2["kind"] != "agent" || sugL2["auto_start_at"] == nil {
		t.Fatalf("expected L2 agent suggestion with scheduled auto_start_at, got %+v", sugL2)
	}
}

func TestServiceSameChatShortWindowSessionReuseAndSecurityBoundaries(t *testing.T) {
	t.Run("reuses healthy idle twin session within window with exclusive ownership transfer", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		doneAt := now.Add(-5 * time.Minute)
		seedGenericDMItem(t, st, "item-a", "dm-chat-1", "Bob: Did the quota policy change?", doneAt, func(row map[string]any) {
			row["title"] = "Quota policy question"
			row["summary"] = "Asked about quota policy"
			row["recap"] = "Confirmed quota policy still covers team usage"
			row["done_at"] = doneAt
			row["done_by"] = "replied"
			row["agent"] = map[string]any{
				"state":           assistant.AgentRunning,
				"machine_id":      "server",
				"session_id":      "twin-a",
				"of":              "m1",
				"processing_turn": "old-turn-a",
			}
			row["handling"] = map[string]any{
				"state":      assistant.HandlingDone,
				"machine_id": "server",
				"session_id": "twin-a",
			}
		})
		seedGenericDMItem(t, st, "item-b", "dm-chat-1", "Bob: Follow-up: what about next quarter?", now, func(row map[string]any) {
			row["title"] = "Next quarter quota follow-up"
			row["response_tier"] = string(assistantwire.ResponseTierDirectReply)
		})

		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:                   true,
				Concurrency:               2,
				DMDebounceSeconds:         0,
				ActiveChatCooldownSeconds: intPtr(0),
				SessionReuseWindowMinutes: intPtr(20),
			},
		})
		hub.setSession("server", proto.Session{
			SessionID: "twin-a",
			MachineID: "server",
			Assistant: true,
			Origin:    "inbox",
			Status:    proto.StatusIdle,
			UpdatedAt: doneAt,
		})
		s := newTestServiceWithFleet(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatalf("InboxCollected: %v", err)
		}

		// Must reuse twin-a via session.send instead of starting a fresh session.
		sent := waitForChan(t, hub.sendDone, "reused twin-a send")
		if sent["session_id"] != "twin-a" {
			t.Fatalf("expected reuse send on twin-a, got %+v", sent)
		}
		if hub.sendCount() != 1 {
			t.Fatalf("expected exactly 1 send (reuse, no cold start), got %d", hub.sendCount())
		}
		promptText, _ := sent["text"].(string)
		if !strings.Contains(promptText, "Quota policy question") || !strings.Contains(promptText, "Confirmed quota policy") {
			t.Fatalf("reused prompt missing event-switch title or recent chat matter context:\n%s", promptText)
		}

		// Verify exclusive ownership transfer: B owns twin-a, A's Agent.SessionID is detached, A.Handling preserved!
		waitUntil(t, "item-b saved with adopted twin-a", func() bool {
			ag, _ := getItemState(t, s, "item-b")["agent"].(map[string]any)
			return ag != nil && ag["session_id"] == "twin-a"
		})
		itemA := getItemState(t, s, "item-a")
		if handlingA, _ := itemA["handling"].(map[string]any); handlingA == nil || handlingA["session_id"] != "twin-a" {
			t.Fatalf("item-a handling link must stay intact for done-item history: %+v", handlingA)
		}
		rawA, ok, _ := st.InboxItem(context.Background(), "item-a")
		if !ok {
			t.Fatal("missing stored item-a")
		}
		var storedA map[string]any
		_ = json.Unmarshal(rawA, &storedA)
		if agA, _ := storedA["agent"].(map[string]any); agA != nil && agA["session_id"] != nil && agA["session_id"] != "" {
			t.Fatalf("item-a agent.session_id must be detached after ownership transfer, got %+v", agA)
		}

		// Stale processing_turn from item-a MUST be rejected, while item-b's fresh turn succeeds!
		staleRes := callInboxSuggestAs(t, s, "twin-a", map[string]any{
			"kind":            "reply",
			"text":            "Stale answer from old event A",
			"processing_turn": "old-turn-a",
		})
		if !staleRes.IsError {
			t.Fatalf("expected stale processing_turn from predecessor A to be rejected, got: %q", toolResultText(staleRes))
		}

		const marker = `processing_turn: "`
		idx := strings.Index(promptText, marker)
		if idx < 0 {
			t.Fatalf("missing processing_turn marker in reused prompt:\n%s", promptText)
		}
		rest := promptText[idx+len(marker):]
		end := strings.IndexByte(rest, '"')
		freshTurn := rest[:end]
		okRes := callInboxSuggestAs(t, s, "twin-a", map[string]any{
			"kind":            "reply",
			"text":            "Next quarter quota stays unchanged.",
			"processing_turn": freshTurn,
		})
		if okRes.IsError {
			t.Fatalf("expected fresh turn reply on item-b to succeed, got: %q", toolResultText(okRes))
		}
		itemBAfter := getItemState(t, s, "item-b")
		if sug, _ := itemBAfter["suggestion"].(map[string]any); sug == nil || sug["text"] != "Next quarter quota stays unchanged." {
			t.Fatalf("item-b suggestion not recorded: %+v", sug)
		}
	})

	t.Run("outside reuse window starts fresh session without leaking old context", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		doneAt := now.Add(-35 * time.Minute)
		seedGenericDMItem(t, st, "old-a", "dm-chat-2", "Bob: Old topic", doneAt, func(row map[string]any) {
			row["title"] = "Old secret topic"
			row["recap"] = "Old recap outside window"
			row["done_at"] = doneAt
			row["done_by"] = "replied"
			row["agent"] = map[string]any{"state": assistant.AgentRunning, "machine_id": "server", "session_id": "twin-old", "of": "m1"}
			row["handling"] = map[string]any{"state": assistant.HandlingDone, "machine_id": "server", "session_id": "twin-old"}
		})
		seedGenericDMItem(t, st, "new-b", "dm-chat-2", "Bob: New topic now", now, nil)

		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:                   true,
				Concurrency:               2,
				DMDebounceSeconds:         0,
				ActiveChatCooldownSeconds: intPtr(0),
				SessionReuseWindowMinutes: intPtr(20),
			},
		})
		hub.setSession("server", proto.Session{
			SessionID: "twin-old", MachineID: "server", Assistant: true, Origin: "inbox", Status: proto.StatusIdle, UpdatedAt: doneAt,
		})
		s := newTestServiceWithFleet(t, st, hub)
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		sent := waitForChan(t, hub.sendDone, "fresh start outside reuse window")
		if sid, _ := sent["session_id"].(string); sid != "" {
			t.Fatalf("expired window must start fresh session (empty session_id), got %q", sid)
		}
		if text, _ := sent["text"].(string); strings.Contains(text, "Old recap outside window") {
			t.Fatalf("expired matter leaked into prompt: %q", text)
		}
	})

	t.Run("source_only read profile fails closed on both reuse and recent chat matters", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		doneAt := now.Add(-3 * time.Minute)
		seedGenericDMItem(t, st, "so-a", "dm-so", "Bob: Prior item", doneAt, func(row map[string]any) {
			row["title"] = "Prior confidential matter"
			row["recap"] = "Confidential recap from prior item"
			row["done_at"] = doneAt
			row["done_by"] = "replied"
			row["agent"] = map[string]any{"state": assistant.AgentRunning, "machine_id": "server", "session_id": "twin-so", "of": "m1"}
			row["handling"] = map[string]any{"state": assistant.HandlingDone, "machine_id": "server", "session_id": "twin-so"}
		})
		seedGenericDMItem(t, st, "so-b", "dm-so", "Bob: Current source-only item", now, nil)

		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:                   true,
				Concurrency:               2,
				ReadProfile:               "source_only",
				DMDebounceSeconds:         0,
				ActiveChatCooldownSeconds: intPtr(0),
				SessionReuseWindowMinutes: intPtr(20),
			},
		})
		hub.setSession("server", proto.Session{
			SessionID: "twin-so", MachineID: "server", Assistant: true, Origin: "inbox", Status: proto.StatusIdle, UpdatedAt: doneAt,
		})
		s := newTestServiceWithFleet(t, st, hub)
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		sent := waitForChan(t, hub.sendDone, "fresh source_only start")
		if sid, _ := sent["session_id"].(string); sid != "" {
			t.Fatalf("source_only must not reuse live session, got session_id=%q", sid)
		}
		if text, _ := sent["text"].(string); strings.Contains(text, "Confidential recap from prior item") {
			t.Fatalf("source_only leaked RecentChatMatters into prompt: %q", text)
		}
	})

	t.Run("visibility-excluded predecessor never reuses or leaks context", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		doneAt := now.Add(-3 * time.Minute)
		seedGenericDMItem(t, st, "vis-a", "dm-vis", "Bob: Prior hidden item", doneAt, func(row map[string]any) {
			row["title"] = "Hidden matter"
			row["recap"] = "Private hidden recap"
			row["visibility_excluded"] = true
			row["done_at"] = doneAt
			row["done_by"] = "replied"
			row["agent"] = map[string]any{"state": assistant.AgentRunning, "machine_id": "server", "session_id": "twin-vis", "of": "m1"}
			row["handling"] = map[string]any{"state": assistant.HandlingDone, "machine_id": "server", "session_id": "twin-vis"}
		})
		seedGenericDMItem(t, st, "vis-b", "dm-vis", "Bob: New visible item", now, nil)

		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:                   true,
				Concurrency:               2,
				DMDebounceSeconds:         0,
				ActiveChatCooldownSeconds: intPtr(0),
				SessionReuseWindowMinutes: intPtr(20),
			},
		})
		hub.setSession("server", proto.Session{
			SessionID: "twin-vis", MachineID: "server", Assistant: true, Origin: "inbox", Status: proto.StatusIdle, UpdatedAt: doneAt,
		})
		s := newTestServiceWithFleet(t, st, hub)
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		sent := waitForChan(t, hub.sendDone, "fresh start skipping visibility-excluded predecessor")
		if sid, _ := sent["session_id"].(string); sid != "" {
			t.Fatalf("visibility-excluded predecessor must not be reused, got session_id=%q", sid)
		}
		if text, _ := sent["text"].(string); strings.Contains(text, "Private hidden recap") {
			t.Fatalf("visibility-excluded predecessor leaked into prompt: %q", text)
		}
	})

	t.Run("failed reuse send falls back seamlessly to fresh session carrying Layer 1 recent matters", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		doneAt := now.Add(-4 * time.Minute)
		seedGenericDMItem(t, st, "fb-a", "dm-fb", "Bob: First question", doneAt, func(row map[string]any) {
			row["title"] = "First question"
			row["recap"] = "Answered with deployment checklist"
			row["done_at"] = doneAt
			row["done_by"] = "replied"
			row["agent"] = map[string]any{"state": assistant.AgentRunning, "machine_id": "server", "session_id": "twin-fb", "of": "m1"}
			row["handling"] = map[string]any{"state": assistant.HandlingDone, "machine_id": "server", "session_id": "twin-fb"}
		})
		seedGenericDMItem(t, st, "fb-b", "dm-fb", "Bob: Second follow-up question", now, nil)

		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:                   true,
				Concurrency:               2,
				DMDebounceSeconds:         0,
				ActiveChatCooldownSeconds: intPtr(0),
				SessionReuseWindowMinutes: intPtr(20),
			},
		})
		hub.setSession("server", proto.Session{
			SessionID: "twin-fb", MachineID: "server", Assistant: true, Origin: "inbox", Status: proto.StatusIdle, UpdatedAt: doneAt,
		})
		hub.setSendErr(errors.New("session gone"))
		s := newTestServiceWithFleet(t, st, hub)
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}

		// First attempt tries reusing twin-fb (fails with sendErr); second attempt falls back to fresh DeviceAssistantSend!
		attempt1 := waitForChan(t, hub.sendDone, "failed reuse attempt on twin-fb")
		if attempt1["session_id"] != "twin-fb" {
			t.Fatalf("expected first attempt on twin-fb, got %+v", attempt1)
		}
		attempt2 := waitForChan(t, hub.sendDone, "fallback fresh start")
		if sid, _ := attempt2["session_id"].(string); sid != "" {
			t.Fatalf("expected fallback fresh start with empty session_id, got %q", sid)
		}
		text, _ := attempt2["text"].(string)
		if !strings.Contains(text, "Answered with deployment checklist") {
			t.Fatalf("fallback fresh session lost Layer 1 RecentChatMatters:\n%s", text)
		}
		if strings.Contains(text, "switching to a NEW independent Inbox matter") {
			t.Fatalf("fallback fresh session should not carry ReusedFromChat banner:\n%s", text)
		}
	})
}
