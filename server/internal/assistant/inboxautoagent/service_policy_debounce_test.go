package inboxautoagent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func callPolicyHTTP(t *testing.T, s *assistant.Service, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func seedGroupItemForPolicy(t *testing.T, st *autoAgentMemStore, id, feed, senderID string, fn func(map[string]any)) {
	t.Helper()
	seedHandledItem(t, st, id, func(row map[string]any) {
		row["kind"] = assistant.KindGroup
		row["lark"] = map[string]any{
			"feed_id":   feed,
			"is_group":  true,
			"sender_id": senderID,
		}
		if fn != nil {
			fn(row)
		}
	})
}

func seedQueuedItem(t *testing.T, st *autoAgentMemStore, id, kind, feed, contextText string, updatedAt time.Time, hasGroup bool) {
	t.Helper()
	row := map[string]any{
		"id":         id,
		"source":     "lark",
		"kind":       kind,
		"title":      "Chat " + id,
		"sender":     "Bob",
		"tier":       assistant.TierAction,
		"summary":    "Summary " + id,
		"last":       "m1",
		"triaged_at": "m1",
		"context":    contextText,
		"updated_at": updatedAt.UTC(),
		"started_at": updatedAt.UTC(),
		"lark": map[string]any{
			"feed_id":  feed,
			"is_group": kind == assistant.KindGroup || kind == assistant.KindMention,
		},
	}
	if hasGroup {
		row["group"] = map[string]any{"connector": "lark", "thread": feed}
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutInboxItem(context.Background(), id, raw, updatedAt.UTC(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestServicePerChatAndPerSenderAutoAgentPolicies(t *testing.T) {
	t.Run("policy HTTP CRUD validates auto_agent and only deletes when all three fields are empty", func(t *testing.T) {
		st := newAutoAgentMemStore()
		seedGroupItemForPolicy(t, st, "lark:f1:500", "feed-p1", "sender-a", nil)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: false},
		})
		s := newTestService(t, st, hub)

		// Invalid auto_agent rejected.
		if code, _ := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/policies", map[string]any{
			"item_id": "lark:f1:500", "tag": "chat", "auto_agent": "always",
		}); code != http.StatusBadRequest {
			t.Fatalf("invalid auto_agent status = %d, want 400", code)
		}

		// Create auto_agent-only rule (tier="" and twin="").
		code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/policies", map[string]any{
			"item_id": "lark:f1:500", "tag": "chat", "auto_agent": "auto",
		})
		if code != http.StatusOK {
			t.Fatalf("POST auto_agent policy: %d %v", code, out)
		}
		pol := out["policy"].(map[string]any)
		polID := pol["id"].(string)
		if pol["auto_agent"] != "auto" {
			t.Fatalf("created policy = %v", pol)
		}

		// PATCH changing to manual keeps the rule even with empty tier and twin.
		code, out = callPolicyHTTP(t, s, http.MethodPatch, "/api/v1/inbox/policies/"+polID, map[string]any{
			"tier": "", "twin": "", "auto_agent": "manual",
		})
		if code != http.StatusOK || out["policy"].(map[string]any)["auto_agent"] != "manual" {
			t.Fatalf("PATCH to manual: %d %v", code, out)
		}
		_, listOut := callPolicyHTTP(t, s, http.MethodGet, "/api/v1/inbox/policies", nil)
		if len(listOut["policies"].([]any)) != 1 {
			t.Fatalf("expected 1 kept policy, got %v", listOut)
		}

		// PATCH with all three empty removes the policy.
		code, _ = callPolicyHTTP(t, s, http.MethodPatch, "/api/v1/inbox/policies/"+polID, map[string]any{
			"tier": "", "twin": "", "auto_agent": "",
		})
		if code != http.StatusOK {
			t.Fatalf("PATCH clear: %d", code)
		}
		_, listOut = callPolicyHTTP(t, s, http.MethodGet, "/api/v1/inbox/policies", nil)
		if len(listOut["policies"].([]any)) != 0 {
			t.Fatalf("expected deleted policy, got %v", listOut)
		}
	})

	t.Run("chat auto_agent=auto launches even when global auto_start_agent=false, while sender=manual overrides chat", func(t *testing.T) {
		st := newAutoAgentMemStore()
		seedGroupItemForPolicy(t, st, "lark:f1:501", "feed-auto", "sender-normal", nil)
		seedGroupItemForPolicy(t, st, "lark:f1:502", "feed-auto", "sender-manual", func(row map[string]any) {
			row["agent"] = map[string]any{"state": assistant.AgentRunning, "machine_id": "server", "session_id": "s2", "processing_turn": "turn-1"}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        false,
				AutoStartDelayMinutes: intPtr(0),
			},
		})
		hub.setSession("server", proto.Session{SessionID: "s2", MachineID: "server", Status: proto.StatusWorking, UpdatedAt: time.Now().UTC()})
		s := newTestService(t, st, hub)

		// Chat rule: auto_agent="auto".
		if code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/policies", map[string]any{
			"item_id": "lark:f1:501", "tag": "chat", "auto_agent": "auto",
		}); code != http.StatusOK {
			t.Fatalf("set chat policy: %d %v", code, out)
		}
		// More specific sender rule: auto_agent="manual" overrides chat="auto".
		if code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/policies", map[string]any{
			"item_id": "lark:f1:502", "tag": "sender", "auto_agent": "manual",
		}); code != http.StatusOK {
			t.Fatalf("set sender policy: %d %v", code, out)
		}

		// Item 501 (matches chat=auto) auto-starts immediately even though global auto_start_agent is false!
		res := callInboxSuggest(t, s, st, "lark:f1:501", map[string]any{"kind": "agent", "text": "Run per-chat auto task"})
		if res.IsError {
			t.Fatalf("suggest 501: %+v", res)
		}
		startCall := waitForChan(t, hub.startDone, "per-chat auto-start")
		if prompt, _ := startCall["prompt"].(string); !strings.Contains(prompt, "Run per-chat auto task") {
			t.Fatalf("unexpected start prompt: %q", prompt)
		}

		// Item 502 (matches sender=manual > chat=auto) must NOT auto-start.
		raw502, _ := json.Marshal(map[string]any{"kind": "agent", "text": "Sender manual must wait", "processing_turn": "turn-1"})
		res2 := s.Tool(t.Context(), assistant.ToolCall{
			Name:      "inbox_suggest",
			Arguments: raw502,
			MachineID: "server",
			SessionID: "s2",
		})
		if res2.IsError {
			t.Fatalf("suggest 502: %+v", res2)
		}
		got502 := getItemState(t, s, "lark:f1:502")
		sug502 := got502["suggestion"].(map[string]any)
		if sug502["auto_start_at"] != nil {
			t.Fatalf("sender=manual item scheduled auto_start_at: %v", sug502)
		}
		if hub.startCount() != 1 {
			t.Fatalf("startCount = %d, want 1", hub.startCount())
		}
	})

	t.Run("TwinNever, visibility exclusion, and reply_policy cannot be bypassed by auto_agent=auto", func(t *testing.T) {
		st := newAutoAgentMemStore()
		seedGroupItemForPolicy(t, st, "lark:f1:503", "feed-never", "sender-n", nil)
		seedGroupItemForPolicy(t, st, "lark:f1:504", "feed-vis", "sender-v", func(row map[string]any) {
			row["suggest_seq"] = 1
			row["suggestion"] = map[string]any{
				"version":       1,
				"kind":          assistant.SuggestAgent,
				"text":          "Must be blocked by visibility",
				"at":            time.Now().UTC().Add(-2 * time.Minute),
				"auto_start_at": time.Now().UTC().Add(-time.Minute),
			}
		})
		seedGroupItemForPolicy(t, st, "lark:f1:505", "feed-rp", "sender-r", func(row map[string]any) {
			row["suggest_seq"] = 1
			row["reply_category"] = "approval"
			row["reply_mode"] = "owner_only"
			row["reply_classified_of"] = "m1"
			row["suggestion"] = map[string]any{
				"version":       1,
				"kind":          assistant.SuggestAgent,
				"text":          "Must be blocked by reply policy",
				"at":            time.Now().UTC().Add(-2 * time.Minute),
				"auto_start_at": time.Now().UTC().Add(-time.Minute),
			}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(0),
				Concurrency:           3,
			},
			Visibility: &assistantwire.InboxVisibilityConfig{
				Chats: []string{"feed-vis"},
			},
			ReplyPolicy: &assistantwire.InboxReplyPolicyConfig{
				Enabled:     true,
				UnknownMode: assistantwire.ReplyRouteOwnerOnly,
				Routes:      map[string]string{"approval": assistantwire.ReplyRouteOwnerOnly},
			},
		})
		s := newTestService(t, st, hub)

		// TwinNever + auto_agent=auto on feed-never.
		if code, _ := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/policies", map[string]any{
			"item_id": "lark:f1:503", "tag": "chat", "twin": "never", "auto_agent": "auto",
		}); code != http.StatusOK {
			t.Fatalf("set TwinNever policy failed: %d", code)
		}
		// auto_agent=auto on feed-vis and feed-rp.
		for _, id := range []string{"lark:f1:504", "lark:f1:505"} {
			if code, _ := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/policies", map[string]any{
				"item_id": id, "tag": "chat", "auto_agent": "auto",
			}); code != http.StatusOK {
				t.Fatalf("set auto policy on %s failed: %d", id, code)
			}
		}

		// Suggest on TwinNever item is refused outright (twin was released by policy).
		res := callInboxSuggest(t, s, st, "lark:f1:503", map[string]any{"kind": "agent", "text": "Blocked by TwinNever"})
		if !res.IsError {
			t.Fatalf("expected TwinNever suggest to be rejected, got: %+v", res)
		}
		if sug, _ := getItemState(t, s, "lark:f1:503")["suggestion"].(map[string]any); sug != nil && sug["auto_start_at"] != nil {
			t.Fatalf("TwinNever item scheduled auto_start_at: %v", sug)
		}

		// Also verify a persisted overdue auto_start_at on a TwinNever + auto_agent=auto item never launches.
		seedGroupItemForPolicy(t, st, "lark:f1:503b", "feed-never-overdue", "sender-n2", func(row map[string]any) {
			row["suggest_seq"] = 1
			row["suggestion"] = map[string]any{
				"version":       1,
				"kind":          assistant.SuggestAgent,
				"text":          "Must be cleared by TwinNever",
				"at":            time.Now().UTC().Add(-2 * time.Minute),
				"auto_start_at": time.Now().UTC().Add(-time.Minute),
			}
		})
		s2 := newTestService(t, st, hub)
		if code, _ := callPolicyHTTP(t, s2, http.MethodPost, "/api/v1/inbox/policies", map[string]any{
			"item_id": "lark:f1:503b", "tag": "chat", "twin": "never", "auto_agent": "auto",
		}); code != http.StatusOK {
			t.Fatalf("set TwinNever policy on 503b failed: %d", code)
		}

		// Trigger sweep: feed-never-overdue, feed-vis and feed-rp must clear auto_start_at and launch 0 Agents.
		if err := s2.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitForAutoStartCleared(t, s2, st, "lark:f1:503b")
		waitForAutoStartCleared(t, s2, st, "lark:f1:504")
		waitForAutoStartCleared(t, s2, st, "lark:f1:505")
		if hub.startCount() != 0 {
			t.Fatalf("blocked items launched %d agents, want 0", hub.startCount())
		}
	})

	t.Run("switching a policy to manual clears pending auto_start_at and sets auto_start_paused=manual", func(t *testing.T) {
		st := newAutoAgentMemStore()
		seedGroupItemForPolicy(t, st, "lark:f1:506", "feed-pause", "sender-p", nil)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(15),
			},
		})
		s := newTestService(t, st, hub)
		if res := callInboxSuggest(t, s, st, "lark:f1:506", map[string]any{"kind": "agent", "text": "Delayed work"}); res.IsError {
			t.Fatalf("suggest 506: %+v", res)
		}
		before := getItemState(t, s, "lark:f1:506")["suggestion"].(map[string]any)
		if before["auto_start_at"] == nil {
			t.Fatalf("expected initial auto_start_at, got %v", before)
		}
		if code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/policies", map[string]any{
			"item_id": "lark:f1:506", "tag": "chat", "auto_agent": "manual",
		}); code != http.StatusOK {
			t.Fatalf("set manual policy: %d %v", code, out)
		}
		after := getItemState(t, s, "lark:f1:506")["suggestion"].(map[string]any)
		if after["auto_start_at"] != nil || after["auto_start_paused"] != inboxautoagent.PauseManualPolicy {
			t.Fatalf("after manual policy = %v, want auto_start_at=nil and auto_start_paused=manual", after)
		}
	})
}

func TestServiceOffHoursStrategyWithUserTimezone(t *testing.T) {
	now := time.Now().UTC()
	zones := []string{"Pacific/Honolulu", "America/Los_Angeles", "America/New_York", "UTC", "Europe/Berlin", "Asia/Shanghai", "Pacific/Auckland"}
	var workZone, offZone string
	for _, z := range zones {
		loc, err := time.LoadLocation(z)
		if err != nil {
			continue
		}
		if inboxautoagent.IsWorkHours(now, loc) && workZone == "" {
			workZone = z
		} else if inboxautoagent.IsOffHours(now, loc) && offZone == "" {
			offZone = z
		}
	}

	if workZone != "" {
		t.Run("work hours pauses off_hours_only suggestion with work_hours hint", func(t *testing.T) {
			st := newAutoAgentMemStore()
			_ = st.PutSetting(t.Context(), "assistant", map[string]any{"timezone": workZone})
			seedGroupItemForPolicy(t, st, "lark:f1:601", "feed-work", "sender-w", nil)
			hub := newAutoAgentHub(assistantwire.InboxConfig{
				Agent: assistantwire.InboxAgentConfig{
					Enabled:                       true,
					AutoStartAgent:                true,
					AutoStartDelayMinutes:         intPtr(0),
					AutoStartOffHoursOnly:         true,
					AutoStartOffHoursDelayMinutes: intPtr(0),
				},
			})
			s := newTestService(t, st, hub)
			if res := callInboxSuggest(t, s, st, "lark:f1:601", map[string]any{"kind": "agent", "text": "Work-hour request"}); res.IsError {
				t.Fatalf("suggest: %+v", res)
			}
			sug := getItemState(t, s, "lark:f1:601")["suggestion"].(map[string]any)
			if sug["auto_start_at"] != nil || sug["auto_start_paused"] != inboxautoagent.PauseWorkHours {
				t.Fatalf("work-hour suggestion = %v, want paused=work_hours and no auto_start_at", sug)
			}
			if hub.startCount() != 0 {
				t.Fatalf("work-hour suggestion launched unexpectedly")
			}
		})
	}

	if offZone != "" {
		t.Run("off-hours applies off_hours_delay_minutes and launches immediately when 0", func(t *testing.T) {
			st := newAutoAgentMemStore()
			_ = st.PutSetting(t.Context(), "assistant", map[string]any{"timezone": offZone})
			seedGroupItemForPolicy(t, st, "lark:f1:602", "feed-off", "sender-o", nil)
			hub := newAutoAgentHub(assistantwire.InboxConfig{
				Agent: assistantwire.InboxAgentConfig{
					Enabled:                       true,
					AutoStartAgent:                true,
					AutoStartDelayMinutes:         intPtr(30),
					AutoStartOffHoursOnly:         true,
					AutoStartOffHoursDelayMinutes: intPtr(0),
				},
			})
			s := newTestService(t, st, hub)
			if res := callInboxSuggest(t, s, st, "lark:f1:602", map[string]any{"kind": "agent", "text": "Off-hour request"}); res.IsError {
				t.Fatalf("suggest: %+v", res)
			}
			startCall := waitForChan(t, hub.startDone, "off-hours immediate launch")
			if prompt, _ := startCall["prompt"].(string); !strings.Contains(prompt, "Off-hour request") {
				t.Fatalf("unexpected off-hours prompt: %q", prompt)
			}
		})
	}
}

func waitUntil(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		<-ticker.C
	}
}

func TestServiceGroupDebounceAndConcurrency(t *testing.T) {
	t.Run("group chat debounces rapid burst, merges messages into one turn, and wakes on timer while DM starts immediately", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		seedQueuedItem(t, st, "lark:dm:702", assistant.KindDM, "feed-dm", "Bob: direct question", now, true)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:              true,
				Concurrency:          3,
				GroupDebounceSeconds: 1,
			},
		})
		s := newTestService(t, st, hub)

		// Round 1: DM (already seeded) + first group burst message arrive together.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "chat",
				Name: "Team Chat",
				Things: []connector.InboxThing{{
					Thread:  "grp-burst",
					Kind:    assistant.KindGroup,
					Title:   "Engineering Group",
					Sender:  "Alice",
					Last:    "m1",
					Context: "Alice: msg 1",
					At:      time.Now().UTC(),
					Tier:    connector.TierAction,
				}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		// DM must start immediately without waiting for group debounce.
		first := waitForChan(t, hub.sendDone, "DM immediate start")
		if prompt, _ := first["text"].(string); !strings.Contains(prompt, "Bob: direct question") {
			t.Fatalf("first start should be DM, got: %q", prompt)
		}
		// Wait until the group item is escalated and holding its debounce deadline.
		var groupItemID string
		waitUntil(t, "group item escalated with debounce_until", func() bool {
			st.imu.Lock()
			ids := make([]string, 0, len(st.rows))
			for id := range st.rows {
				ids = append(ids, id)
			}
			st.imu.Unlock()
			for _, id := range ids {
				if id == "lark:dm:702" {
					continue
				}
				it := getItemState(t, s, id)
				ag, _ := it["agent"].(map[string]any)
				if ag != nil && ag["of"] == "m1" && ag["debounce_until"] != nil {
					groupItemID = id
					return true
				}
			}
			return false
		})
		if hub.sendCount() != 1 {
			t.Fatalf("group chat should still be debouncing, sendCount=%d", hub.sendCount())
		}

		// Round 2: Rapid follow-up messages arrive before debounce expires -> coalesced into one turn.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "chat",
				Name: "Team Chat",
				Things: []connector.InboxThing{{
					Thread:  "grp-burst",
					Kind:    assistant.KindGroup,
					Title:   "Engineering Group",
					Sender:  "Carol",
					Last:    "m3",
					Context: "Alice: msg 1\nBob: msg 2\nCarol: msg 3",
					At:      time.Now().UTC(),
					Tier:    connector.TierAction,
				}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "group item coalesced to m3", func() bool {
			ag, _ := getItemState(t, s, groupItemID)["agent"].(map[string]any)
			return ag != nil && ag["of"] == "m3"
		})
		if hub.sendCount() != 1 {
			t.Fatalf("burst follow-up should still be debouncing, sendCount=%d", hub.sendCount())
		}

		// With NO further external triggers, WakeAlarm automatically wakes handInbox once debounce expires.
		second := waitForChan(t, hub.sendDone, "group auto-wakeup after debounce")
		prompt, _ := second["text"].(string)
		if !strings.Contains(prompt, "Alice: msg 1") || !strings.Contains(prompt, "Carol: msg 3") {
			t.Fatalf("debounced group start should contain merged burst context, got: %q", prompt)
		}
		if hub.sendCount() != 2 {
			t.Fatalf("sendCount = %d, want 2 (1 DM + 1 merged group start)", hub.sendCount())
		}
	})

	t.Run("disabling group_debounce_seconds clears pending debounce and starts immediately", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		seedQueuedItem(t, st, "lark:grp:703", assistant.KindGroup, "feed-grp-2", "Alice: wait 60s", now, true)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:              true,
				Concurrency:          2,
				GroupDebounceSeconds: 60,
			},
		})
		s := newTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "60s debounced item queued", func() bool {
			ag, _ := getItemState(t, s, "lark:grp:703")["agent"].(map[string]any)
			return ag != nil && ag["debounce_until"] != nil
		})
		if hub.sendCount() != 0 {
			t.Fatalf("60s debounced group started immediately")
		}

		// Setting group_debounce_seconds to 0 unblocks the held item on the next pass without waiting 60s.
		hub.setConfig(func(cfg *assistantwire.InboxConfig) { cfg.Agent.GroupDebounceSeconds = 0 })
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		started := waitForChan(t, hub.sendDone, "group start after clearing debounce")
		if prompt, _ := started["text"].(string); !strings.Contains(prompt, "Alice: wait 60s") {
			t.Fatalf("unexpected prompt: %q", prompt)
		}
	})

	t.Run("user retry bypasses active group debounce immediately", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		seedQueuedItem(t, st, "lark:grp:704", assistant.KindGroup, "feed-grp-3", "Alice: failed group", now, true)
		raw, _, _ := st.InboxItem(t.Context(), "lark:grp:704")
		var row map[string]any
		_ = json.Unmarshal(raw, &row)
		row["handling"] = map[string]any{"owner": "manager", "state": assistant.HandlingFailed, "error": "timed out"}
		row["agent"] = map[string]any{"state": assistant.AgentFailed, "debounce_until": now.Add(2 * time.Minute)}
		updated, _ := json.Marshal(row)
		_ = st.PutInboxItem(t.Context(), "lark:grp:704", updated, now, nil)

		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:              true,
				Concurrency:          2,
				GroupDebounceSeconds: 120,
			},
		})
		s := newTestService(t, st, hub)
		code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/lark:grp:704/retry", map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("retry failed: %d %v", code, out)
		}
		started := waitForChan(t, hub.sendDone, "retry immediate start")
		if prompt, _ := started["text"].(string); !strings.Contains(prompt, "Alice: failed group") {
			t.Fatalf("unexpected retry prompt: %q", prompt)
		}
	})

	t.Run("configurable concurrency up to 5 allows parallel AI twin starts", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		for _, id := range []string{"lark:dm:801", "lark:dm:802", "lark:dm:803"} {
			seedQueuedItem(t, st, id, assistant.KindDM, "feed-"+id, "Msg "+id, now, false)
		}
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:     true,
				Concurrency: 1,
			},
		})
		s := newTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitForChan(t, hub.sendDone, "first start under concurrency=1")
		// Wait until all 3 items are escalated before asserting only 1 launched.
		waitUntil(t, "all 3 DMs escalated", func() bool {
			for _, id := range []string{"lark:dm:801", "lark:dm:802", "lark:dm:803"} {
				if getItemState(t, s, id)["agent"] == nil {
					return false
				}
			}
			return true
		})
		if hub.sendCount() != 1 {
			t.Fatalf("sendCount under concurrency=1 = %d, want 1", hub.sendCount())
		}

		// Increase concurrency to 3 -> remaining 2 start in parallel.
		hub.setConfig(func(cfg *assistantwire.InboxConfig) { cfg.Agent.Concurrency = 3 })
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitForChan(t, hub.sendDone, "second start under concurrency=3")
		waitForChan(t, hub.sendDone, "third start under concurrency=3")
		if hub.sendCount() != 3 {
			t.Fatalf("sendCount under concurrency=3 = %d, want 3", hub.sendCount())
		}
	})

	t.Run("expired group debounce under full concurrency does not spin and launches once a slot frees", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		// Busy DM occupies the single concurrency slot (working == concurrency == 1).
		seedHandledItem(t, st, "lark:dm:busy", func(row map[string]any) {
			row["kind"] = assistant.KindDM
			row["updated_at"] = now
			row["handling"] = map[string]any{"owner": "manager", "state": assistant.HandlingLooking, "since": now}
			row["agent"] = map[string]any{
				"state":           assistant.AgentRunning,
				"of":              "msg-100",
				"machine_id":      "server",
				"session_id":      "s1",
				"processing_turn": "turn-busy",
				"started_at":      now,
			}
		})
		// Queued group chat whose debounce deadline is already in the past (<= now).
		seedQueuedItem(t, st, "lark:grp:due-full", assistant.KindGroup, "feed-due-full", "Alice: ready after debounce", now.Add(-10*time.Second), true)
		raw, _, _ := st.InboxItem(t.Context(), "lark:grp:due-full")
		var row map[string]any
		_ = json.Unmarshal(raw, &row)
		row["handling"] = map[string]any{"owner": "manager", "state": assistant.HandlingLooking, "since": now.Add(-10 * time.Second)}
		row["agent"] = map[string]any{
			"state":          assistant.AgentQueued,
			"of":             "m1",
			"wake":           true,
			"debounce_until": now.Add(-5 * time.Second),
			"pending":        []map[string]any{{"name": prompts.NoteNewMessages, "context": "Alice: ready after debounce"}},
		}
		updated, _ := json.Marshal(row)
		_ = st.PutInboxItem(t.Context(), "lark:grp:due-full", updated, now, nil)

		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:              true,
				Concurrency:          1,
				GroupDebounceSeconds: 30,
			},
		})
		s := newTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		// Expired debounce_until must be cleared in storage even though concurrency prevents starting.
		waitUntil(t, "expired debounce_until cleared under full concurrency", func() bool {
			rawRow, ok, _ := st.InboxItem(t.Context(), "lark:grp:due-full")
			if !ok {
				return false
			}
			var stored map[string]any
			_ = json.Unmarshal(rawRow, &stored)
			ag, _ := stored["agent"].(map[string]any)
			return ag != nil && ag["debounce_until"] == nil
		})
		// Settle check: wait briefly to ensure handPass does NOT spin in a 0ms loop.
		<-time.After(60 * time.Millisecond)
		settledCalls := hub.configCallCount()
		if settledCalls > 20 {
			t.Fatalf("configCallCount = %d after single pass (possible spin loop)", settledCalls)
		}
		<-time.After(150 * time.Millisecond)
		if after := hub.configCallCount(); after != settledCalls {
			t.Fatalf("handPass spun while concurrency full: configCalls rose from %d to %d", settledCalls, after)
		}
		if hub.sendCount() != 0 {
			t.Fatalf("group item launched while concurrency was full: sendCount=%d", hub.sendCount())
		}

		// Free the single slot by filing the busy DM, then trigger a pass -> group item starts normally.
		if code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/lark:dm:busy/done", map[string]any{"done": true}); code != http.StatusOK {
			t.Fatalf("file busy DM: %d %v", code, out)
		}
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		deadline := time.After(3 * time.Second)
		for {
			select {
			case sent := <-hub.sendDone:
				if prompt, _ := sent["text"].(string); strings.Contains(prompt, "Alice: ready after debounce") {
					goto groupStarted
				}
			case <-deadline:
				t.Fatal("timed out waiting for group item to start after slot freed")
			}
		}
	groupStarted:
	})

	t.Run("expired group debounce blocked by delivery backoff does not spin", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		seedHandledItem(t, st, "lark:grp:due-backoff", func(row map[string]any) {
			row["kind"] = assistant.KindGroup
			row["updated_at"] = now.Add(-10 * time.Second)
			row["handling"] = map[string]any{"owner": "manager", "state": assistant.HandlingLooking, "since": now.Add(-10 * time.Second)}
			row["agent"] = map[string]any{
				"state":           assistant.AgentRunning,
				"of":              "msg-100",
				"machine_id":      "server",
				"session_id":      "s1",
				"processing_turn": "turn-backoff",
				"wake":            true,
				"started_at":      now,
				"debounce_until":  now.Add(-5 * time.Second),
				"pending":         []map[string]any{{"name": prompts.NoteNewMessages, "context": "Alice: transient fail note"}},
			}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:              true,
				Concurrency:          2,
				GroupDebounceSeconds: 30,
			},
		})
		hub.setSendErr(errors.New("temporary transport timeout"))
		s := newTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitForChan(t, hub.sendDone, "first transient failed delivery attempt")
		waitUntil(t, "expired debounce_until cleared after transient delivery backoff", func() bool {
			rawRow, ok, _ := st.InboxItem(t.Context(), "lark:grp:due-backoff")
			if !ok {
				return false
			}
			var stored map[string]any
			_ = json.Unmarshal(rawRow, &stored)
			ag, _ := stored["agent"].(map[string]any)
			return ag != nil && ag["debounce_until"] == nil
		})
		<-time.After(60 * time.Millisecond)
		settledCalls := hub.configCallCount()
		settledSends := hub.sendCount()
		if settledCalls > 20 || settledSends != 1 {
			t.Fatalf("unexpected activity during delivery backoff: configCalls=%d sends=%d", settledCalls, settledSends)
		}
		<-time.After(150 * time.Millisecond)
		if after := hub.configCallCount(); after != settledCalls {
			t.Fatalf("handPass spun during deliveryAfter backoff: configCalls rose from %d to %d", settledCalls, after)
		}
		if afterSends := hub.sendCount(); afterSends != settledSends {
			t.Fatalf("unexpected retry during deliveryAfter backoff: sends rose from %d to %d", settledSends, afterSends)
		}
	})

	t.Run("expired group debounce blocked by reply_policy does not spin", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		seedHandledItem(t, st, "lark:grp:due-policy", func(row map[string]any) {
			row["kind"] = assistant.KindGroup
			row["updated_at"] = now.Add(-10 * time.Second)
			row["reply_category"] = "approval"
			row["reply_mode"] = "owner_only"
			row["reply_classified_of"] = "msg-100"
			row["handling"] = map[string]any{"owner": "manager", "state": assistant.HandlingLooking, "since": now.Add(-10 * time.Second)}
			row["agent"] = map[string]any{
				"state":           assistant.AgentRunning,
				"of":              "msg-100",
				"machine_id":      "server",
				"session_id":      "s1",
				"processing_turn": "turn-policy",
				"wake":            true,
				"started_at":      now,
				"debounce_until":  now.Add(-5 * time.Second),
				"pending":         []map[string]any{{"name": prompts.NoteNewMessages, "context": "Alice: blocked by reply policy"}},
			}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:              true,
				Concurrency:          2,
				GroupDebounceSeconds: 30,
			},
			ReplyPolicy: &assistantwire.InboxReplyPolicyConfig{
				Enabled:     true,
				UnknownMode: assistantwire.ReplyRouteOwnerOnly,
				Routes:      map[string]string{"approval": assistantwire.ReplyRouteOwnerOnly},
			},
		})
		s := newTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "expired debounce_until cleared when reply_policy blocks delivery", func() bool {
			rawRow, ok, _ := st.InboxItem(t.Context(), "lark:grp:due-policy")
			if !ok {
				return false
			}
			var stored map[string]any
			_ = json.Unmarshal(rawRow, &stored)
			ag, _ := stored["agent"].(map[string]any)
			return ag != nil && ag["debounce_until"] == nil
		})
		<-time.After(60 * time.Millisecond)
		settledCalls := hub.configCallCount()
		if settledCalls > 20 {
			t.Fatalf("configCallCount = %d under reply_policy block (possible spin loop)", settledCalls)
		}
		<-time.After(150 * time.Millisecond)
		if after := hub.configCallCount(); after != settledCalls {
			t.Fatalf("handPass spun under reply_policy block: configCalls rose from %d to %d", settledCalls, after)
		}
		if hub.sendCount() != 0 {
			t.Fatalf("reply_policy-blocked note was unexpectedly delivered: sendCount=%d", hub.sendCount())
		}
	})
}
