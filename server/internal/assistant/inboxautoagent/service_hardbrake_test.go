package inboxautoagent_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type autoAgentFleetDevices struct {
	assistant.Devices
	hub *autoAgentHub
}

func (d *autoAgentFleetDevices) Has(id string) bool         { return id == "server" }
func (d *autoAgentFleetDevices) Canonical(id string) string { return id }
func (d *autoAgentFleetDevices) ConnectedAt(string) time.Time {
	return time.Now().UTC().Add(-time.Minute)
}
func (d *autoAgentFleetDevices) Watched(string, string) bool { return false }
func (d *autoAgentFleetDevices) Shown(string) (devices.Shown, bool) {
	return devices.Shown{}, false
}
func (d *autoAgentFleetDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *autoAgentFleetDevices) LinkRang(context.Context, string, time.Duration) bool { return false }
func (d *autoAgentFleetDevices) List() []devices.Summary {
	return []devices.Summary{{ID: "server", Name: "server", Online: true, Reachable: true}}
}
func (d *autoAgentFleetDevices) Summary(id string) (devices.Summary, bool) {
	if id != "server" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: "server", Name: "server", Online: true, Reachable: true}, true
}
func (d *autoAgentFleetDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	list, ok := d.hub.sessions[id]
	return slices.Clone(list), ok
}
func (d *autoAgentFleetDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	return append(dst, list...), ok
}
func (d *autoAgentFleetDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}
func (d *autoAgentFleetDevices) Session(id, sid string) (proto.Session, bool) {
	list, _ := d.Sessions(id)
	for _, s := range list {
		if s.SessionID == sid {
			return s, true
		}
	}
	return proto.Session{}, false
}
func (d *autoAgentFleetDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}

func newTestServiceWithFleet(t *testing.T, st *autoAgentMemStore, hub *autoAgentHub) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: &autoAgentFleetDevices{hub: hub},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox = %d: %s", rec.Code, rec.Body)
	}
	return s
}

func seedGenericDMItem(t *testing.T, st *autoAgentMemStore, id, thread, contextText string, updatedAt time.Time, extra func(map[string]any)) {
	t.Helper()
	row := map[string]any{
		"id":         id,
		"source":     "example",
		"kind":       assistant.KindDM,
		"title":      "DM " + id,
		"sender":     "Bob",
		"tier":       assistant.TierAction,
		"summary":    "Summary " + id,
		"last":       "m1",
		"triaged_at": "m1",
		"context":    contextText,
		"updated_at": updatedAt.UTC(),
		"started_at": updatedAt.UTC(),
		"connector": map[string]any{
			"thread":    thread,
			"can_reply": true,
		},
	}
	if extra != nil {
		extra(row)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutInboxItem(context.Background(), id, raw, updatedAt.UTC(), nil); err != nil {
		t.Fatal(err)
	}
}

func waitForInterrupt(t *testing.T, ch <-chan string, wantSession string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-ch:
			if got == wantSession {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for session.interrupt on %q", wantSession)
		}
	}
}

func TestServiceDMDebounceCoalesceAndZeroStartCancel(t *testing.T) {
	t.Run("DM debounce coalesces rapid burst into one twin start after timer", func(t *testing.T) {
		st := newAutoAgentMemStore()
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:                   true,
				Concurrency:               2,
				DMDebounceSeconds:         1,
				ActiveChatCooldownSeconds: intPtr(0),
			},
		})
		s := newTestService(t, st, hub)

		// Round 1: first DM arrives -> enters DM debounce instead of starting immediately.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "chat",
				Name: "Direct Chat",
				Things: []connector.InboxThing{{
					Thread:  "dm-burst",
					Kind:    assistant.KindDM,
					Title:   "Bob",
					Sender:  "Bob",
					Last:    "m1",
					Context: "Bob: DM msg 1",
					At:      time.Now().UTC(),
					Tier:    connector.TierAction,
				}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		var dmID string
		waitUntil(t, "DM item debounced with debounce_until", func() bool {
			st.imu.Lock()
			ids := make([]string, 0, len(st.rows))
			for id := range st.rows {
				ids = append(ids, id)
			}
			st.imu.Unlock()
			for _, id := range ids {
				it := getItemState(t, s, id)
				ag, _ := it["agent"].(map[string]any)
				if ag != nil && ag["of"] == "m1" && ag["debounce_until"] != nil {
					dmID = id
					return true
				}
			}
			return false
		})
		if hub.sendCount() != 0 {
			t.Fatalf("DM started immediately during debounce: %d", hub.sendCount())
		}

		// Round 2: rapid follow-up in same DM coalesces into one turn.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "chat",
				Name: "Direct Chat",
				Things: []connector.InboxThing{{
					Thread:  "dm-burst",
					Kind:    assistant.KindDM,
					Title:   "Bob",
					Sender:  "Bob",
					Last:    "m2",
					Context: "Bob: DM msg 1\nBob: DM msg 2",
					At:      time.Now().UTC(),
					Tier:    connector.TierAction,
				}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "DM burst coalesced to m2", func() bool {
			ag, _ := getItemState(t, s, dmID)["agent"].(map[string]any)
			return ag != nil && ag["of"] == "m2"
		})
		if hub.sendCount() != 0 {
			t.Fatalf("DM follow-up should still be debouncing, sendCount=%d", hub.sendCount())
		}

		// WakeAlarm fires after 1s and launches exactly ONE twin turn with both messages merged.
		first := waitForChan(t, hub.sendDone, "debounced DM twin start")
		prompt, _ := first["text"].(string)
		if !strings.Contains(prompt, "DM msg 1") || !strings.Contains(prompt, "DM msg 2") {
			t.Fatalf("debounced DM start missing merged context: %q", prompt)
		}
		if hub.sendCount() != 1 {
			t.Fatalf("sendCount = %d, want 1", hub.sendCount())
		}
	})

	t.Run("owner reply during DM debounce cancels with zero twin starts (settleThing and deferOwnerReply)", func(t *testing.T) {
		for _, withEvidence := range []bool{false, true} {
			name := "settleThing"
			if withEvidence {
				name = "deferOwnerReply"
			}
			t.Run(name, func(t *testing.T) {
				st := newAutoAgentMemStore()
				now := time.Now().UTC()
				seedGenericDMItem(t, st, "example:chat:dm-cancel:1", "chat:dm-cancel", "Quick question", now, nil)
				hub := newAutoAgentHub(assistantwire.InboxConfig{
					Agent: assistantwire.InboxAgentConfig{
						Enabled:                   true,
						DMDebounceSeconds:         60,
						ActiveChatCooldownSeconds: intPtr(180),
					},
				})
				s := newTestService(t, st, hub)

				if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, "DM item holding 60s debounce_until", func() bool {
					ag, _ := getItemState(t, s, "example:chat:dm-cancel:1")["agent"].(map[string]any)
					return ag != nil && ag["debounce_until"] != nil
				})
				if hub.sendCount() != 0 {
					t.Fatalf("twin started before debounce elapsed: %d", hub.sendCount())
				}

				// Owner replies directly in source channel during debounce.
				thing := connector.InboxThing{
					Thread: "chat:dm-cancel",
					Kind:   assistant.KindDM,
					Done:   connector.DoneReplied,
					At:     time.Now().UTC(),
				}
				if withEvidence {
					thing.OwnerResponse = &connectorwire.OwnerResponse{
						Kind:     connectorwire.OwnerResponseReply,
						Position: "m2",
						Text:     "Got it, on it now",
						At:       time.Now().UTC(),
					}
				}
				if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
					Sources: []assistantwire.InboxSource{{
						ID:     "example",
						Name:   "Example",
						Things: []connector.InboxThing{thing},
					}},
				}); err != nil {
					t.Fatal(err)
				}

				// DebounceUntil must be cleared and zero twin sessions started even if debounce is later set to 0.
				ag, _ := getItemState(t, s, "example:chat:dm-cancel:1")["agent"].(map[string]any)
				if ag != nil && ag["debounce_until"] != nil {
					t.Fatalf("debounce_until was not cleared on owner reply: %+v", ag)
				}
				hub.setConfig(func(c *assistantwire.InboxConfig) {
					c.Agent.DMDebounceSeconds = 0
					c.Agent.ActiveChatCooldownSeconds = intPtr(0)
				})
				if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
					t.Fatal(err)
				}
				<-time.After(80 * time.Millisecond)
				if hub.sendCount() != 0 {
					t.Fatalf("cancelled debounced item still started a twin: %d", hub.sendCount())
				}
			})
		}
	})

	t.Run("marking done during DM debounce cancels with zero twin starts", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		seedQueuedItem(t, st, "lark:dm:done-cancel", assistant.KindDM, "feed-dm-done", "Need anything?", now, false)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:           true,
				DMDebounceSeconds: 60,
			},
		})
		s := newTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "DM item debounced before manual done", func() bool {
			ag, _ := getItemState(t, s, "lark:dm:done-cancel")["agent"].(map[string]any)
			return ag != nil && ag["debounce_until"] != nil
		})

		code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/lark:dm:done-cancel/done", map[string]any{"done": true})
		if code != http.StatusOK {
			t.Fatalf("POST done: %d %v", code, out)
		}
		ag, _ := getItemState(t, s, "lark:dm:done-cancel")["agent"].(map[string]any)
		if ag != nil && ag["debounce_until"] != nil {
			t.Fatalf("debounce_until survived manual done: %+v", ag)
		}
		if hub.sendCount() != 0 {
			t.Fatalf("sendCount = %d, want 0", hub.sendCount())
		}
	})
}

func TestServiceActiveChatCooldownAndManualBypass(t *testing.T) {
	t.Run("owner direct reply activates cooldown buffer for subsequent item in same chat, while ownSend does not", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		// Seed an open DM item and an item whose newest message was Persona's own send.
		seedGenericDMItem(t, st, "example:chat:active:1", "chat:active", "Hey, are you free?", now, nil)
		seedGenericDMItem(t, st, "example:chat:ownsend:1", "chat:ownsend", "Question from colleague", now, func(row map[string]any) {
			row["handling"] = map[string]any{"owner": "assistant", "state": assistant.HandlingWaiting, "machine_id": "server", "session_id": "s-own"}
			row["agent"] = map[string]any{"state": assistant.AgentSkipped, "machine_id": "server", "session_id": "s-own", "of": "m1", "sent_of": "m1"}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:                   true,
				Concurrency:               3,
				DMDebounceSeconds:         0, // Base DM debounce is 0: ONLY cooldown can hold back the next item!
				ActiveChatCooldownSeconds: intPtr(1),
			},
		})
		s := newTestService(t, st, hub)

		// 1. Report DoneReplied on both chats: chat:active is owner's own reply; chat:ownsend is Persona's own send.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "example",
				Name: "Example",
				Things: []connector.InboxThing{
					{Thread: "chat:active", Kind: assistant.KindDM, Done: connector.DoneReplied, At: time.Now().UTC()},
					{Thread: "chat:ownsend", Kind: assistant.KindDM, Done: connector.DoneReplied, Last: "m1", At: time.Now().UTC()},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}

		// 2. Follow-ups arrive in both chats right away:
		//    - chat:ownsend must launch IMMEDIATELY (ownSend must NOT have armed cooldown!)
		//    - chat:active must enter cooldown debounce first, then launch via WakeAlarm ~1s later!
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "example",
				Name: "Example",
				Things: []connector.InboxThing{
					{
						Thread:  "chat:ownsend",
						Kind:    assistant.KindDM,
						Title:   "OwnSend DM",
						Sender:  "Carol",
						Preview: "Follow-up after Persona send",
						Context: "Follow-up after Persona send",
						Last:    "m3",
						Tier:    connector.TierAction,
						At:      time.Now().UTC(),
					},
					{
						Thread:  "chat:active",
						Kind:    assistant.KindDM,
						Title:   "Active DM",
						Sender:  "Bob",
						Preview: "Follow-up right after owner reply",
						Context: "Follow-up right after owner reply",
						Last:    "m3",
						Tier:    connector.TierAction,
						At:      time.Now().UTC(),
					},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}

		// First send MUST be chat:ownsend (immediate, no cooldown), while chat:active holds debounce_until.
		first := waitForChan(t, hub.sendDone, "immediate ownSend follow-up start")
		if prompt, _ := first["text"].(string); !strings.Contains(prompt, "Follow-up after Persona send") {
			t.Fatalf("first start should be ownSend chat (no cooldown), got: %q", prompt)
		}
		var followActiveID string
		waitUntil(t, "active chat follow-up buffered by cooldown", func() bool {
			st.imu.Lock()
			ids := make([]string, 0, len(st.rows))
			for id := range st.rows {
				ids = append(ids, id)
			}
			st.imu.Unlock()
			for _, id := range ids {
				if id == "example:chat:active:1" {
					continue
				}
				it := getItemState(t, s, id)
				conn, _ := it["connector"].(map[string]any)
				if conn == nil || conn["thread"] != "chat:active" {
					continue
				}
				ag, _ := it["agent"].(map[string]any)
				if ag != nil && ag["debounce_until"] != nil {
					followActiveID = id
					return true
				}
			}
			return false
		})
		if followActiveID == "" {
			t.Fatal("follow-up item in active chat did not enter cooldown debounce")
		}
		if hub.sendCount() != 1 {
			t.Fatalf("active chat started prematurely before cooldown elapsed: sendCount=%d", hub.sendCount())
		}

		// After the 1s cooldown buffer elapses, the wake alarm launches chat:active automatically.
		second := waitForChan(t, hub.sendDone, "post-cooldown twin start")
		if prompt, _ := second["text"].(string); !strings.Contains(prompt, "Follow-up right after owner reply") {
			t.Fatalf("unexpected post-cooldown prompt: %q", prompt)
		}
	})

	t.Run("manual draft and retry bypass active chat cooldown immediately", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		seedGenericDMItem(t, st, "example:chat:cool-draft:1", "chat:cool-draft", "Initial draft DM", now, nil)
		// Seed newer open item :1 (settled by DoneReplied to arm 180s cooldown) and older failed item :2 on chat:cool-retry.
		seedGenericDMItem(t, st, "example:chat:cool-retry:1", "chat:cool-retry", "Initial retry DM", now, nil)
		seedGenericDMItem(t, st, "example:chat:cool-retry:2", "chat:cool-retry", "Retry me now", now.Add(-time.Minute), func(row map[string]any) {
			row["handling"] = map[string]any{"owner": "manager", "state": assistant.HandlingFailed, "error": "previous error"}
			row["agent"] = map[string]any{"state": assistant.AgentFailed, "of": "m1", "debounce_until": now.Add(2 * time.Minute)}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:                   true,
				DMDebounceSeconds:         60,
				ActiveChatCooldownSeconds: intPtr(180),
			},
		})
		s := newTestService(t, st, hub)

		// Arm 180s active-chat cooldown on both chats by settling their newest open items.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "example",
				Name: "Example",
				Things: []connector.InboxThing{
					{Thread: "chat:cool-draft", Kind: assistant.KindDM, Done: connector.DoneReplied, At: now},
					{Thread: "chat:cool-retry", Kind: assistant.KindDM, Done: connector.DoneReplied, At: now},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}

		// 1. Collect a new follow-up in chat:cool-draft -> buffered by cooldown; manual POST /draft must NOT wait.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "example",
				Name: "Example",
				Things: []connector.InboxThing{{
					Thread:  "chat:cool-draft",
					Kind:    assistant.KindDM,
					Title:   "Cool Draft DM",
					Sender:  "Bob",
					Preview: "Manual draft target",
					Context: "Manual draft target",
					Last:    "m9",
					Tier:    connector.TierAction,
					At:      now.Add(time.Second),
				}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		var debouncedID string
		waitUntil(t, "new item buffered by cooldown", func() bool {
			st.imu.Lock()
			ids := make([]string, 0, len(st.rows))
			for id := range st.rows {
				ids = append(ids, id)
			}
			st.imu.Unlock()
			for _, id := range ids {
				if id == "example:chat:cool-draft:1" || id == "example:chat:cool-retry:1" || id == "example:chat:cool-retry:2" {
					continue
				}
				ag, _ := getItemState(t, s, id)["agent"].(map[string]any)
				if ag != nil && ag["debounce_until"] != nil {
					debouncedID = id
					return true
				}
			}
			return false
		})
		draftCode, draftOut := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/"+debouncedID+"/draft", map[string]any{"instruction": "reply briefly"})
		// Reaches draft model execution immediately without being blocked by debounce/cooldown (503 model_unavailable on test stub).
		if draftCode == http.StatusConflict || draftCode == http.StatusTooManyRequests {
			t.Fatalf("POST /draft was unexpectedly blocked during cooldown: %d %v", draftCode, draftOut)
		}

		// 2. Manual POST /retry on failed item :2 bypasses the 180s cooldown and launches the twin immediately.
		code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/example:chat:cool-retry:2/retry", map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("POST retry = %d %v", code, out)
		}
		started := waitForChan(t, hub.sendDone, "manual retry bypassing active chat cooldown")
		if prompt, _ := started["text"].(string); !strings.Contains(prompt, "Retry me now") {
			t.Fatalf("unexpected retry prompt: %q", prompt)
		}
	})
}

func TestServiceSubMinuteAutoStartDelayAndWakeAlarm(t *testing.T) {
	st := newAutoAgentMemStore()
	seedHandledItem(t, st, "lark:f1:sec30", nil)
	hub := newAutoAgentHub(assistantwire.InboxConfig{
		Agent: assistantwire.InboxAgentConfig{
			Enabled:               true,
			AutoStartAgent:        true,
			AutoStartDelayMinutes: intPtr(5), // legacy field says 5m
			AutoStartDelaySeconds: intPtr(1), // second-level setting says 1s -> must win!
		},
	})
	s := newTestService(t, st, hub)

	before := time.Now().UTC()
	res := callInboxSuggest(t, s, st, "lark:f1:sec30", map[string]any{"kind": "agent", "text": "Run 1-second sub-minute task"})
	if res.IsError {
		t.Fatalf("inbox_suggest error: %+v", res)
	}
	// Verify auto_start_at is scheduled ~1s ahead (not immediate, not 5 minutes!).
	got := getItemState(t, s, "lark:f1:sec30")
	sug := got["suggestion"].(map[string]any)
	atStr, _ := sug["auto_start_at"].(string)
	at, err := time.Parse(time.RFC3339Nano, atStr)
	if err != nil {
		t.Fatalf("invalid auto_start_at %q: %v", atStr, err)
	}
	if delta := at.Sub(before); delta < 500*time.Millisecond || delta > 5*time.Second {
		t.Fatalf("auto_start_at delta = %v, want ~1s (not immediate and not 5m)", delta)
	}
	if hub.startCount() != 0 {
		t.Fatalf("started before 1s delay elapsed: %d", hub.startCount())
	}

	// Precision autoStartWake alarm must fire on its own ~1s later without waiting for a 60s sweep!
	start := waitForChan(t, hub.startDone, "precision sub-minute auto-start")
	if prompt, _ := start["prompt"].(string); !strings.Contains(prompt, "Run 1-second sub-minute task") {
		t.Fatalf("unexpected auto-start prompt: %q", prompt)
	}
}

func TestServiceHardBrakeOnRepliedAndMarkedDone(t *testing.T) {
	t.Run("replied hard-brakes running twin, suppresses late permission card, and stops auto-started Agent with chain audit", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		seedGenericDMItem(t, st, "example:chat:brake:1", "chat:brake", "Please check the logs", now, func(row map[string]any) {
			row["handling"] = map[string]any{"owner": "assistant", "state": assistant.HandlingAgent, "machine_id": "server", "session_id": "twin-brake"}
			row["agent"] = map[string]any{
				"state":           assistant.AgentRunning,
				"machine_id":      "server",
				"session_id":      "twin-brake",
				"of":              "m1",
				"processing_turn": "turn-1",
				"auto_agent_notify": map[string]any{
					"trigger_version": 1,
					"machine_id":      "server",
					"session_id":      "auto-sub-1",
					"agent_stopped":   false,
				},
			}
			row["chain"] = []map[string]any{{
				"id":   "c1",
				"kind": assistant.ChainAgent,
				"at":   now,
				"text": "Started sub-session",
				"link": map[string]any{"type": assistant.LinkSession, "machine_id": "server", "session_id": "auto-sub-1"},
			}}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true},
		})
		hub.setSession("server", proto.Session{SessionID: "twin-brake", MachineID: "server", Status: proto.StatusWorking, UpdatedAt: now})
		hub.setSession("server", proto.Session{SessionID: "auto-sub-1", MachineID: "server", Status: proto.StatusWorking, UpdatedAt: now})
		s := newTestServiceWithFleet(t, st, hub)

		// User replies directly in source channel -> settleThing -> closeHandling -> hard brake!
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{
				ID:   "example",
				Name: "Example",
				Things: []connector.InboxThing{{
					Thread: "chat:brake",
					Kind:   assistant.KindDM,
					Done:   connector.DoneReplied,
					At:     time.Now().UTC(),
				}},
			}},
		}); err != nil {
			t.Fatal(err)
		}

		// Both the running twin AND the auto-started downstream Agent must receive session.interrupt.
		gotInterrupts := map[string]bool{}
		deadline := time.After(5 * time.Second)
		for len(gotInterrupts) < 2 {
			select {
			case sid := <-hub.interruptDone:
				gotInterrupts[sid] = true
			case <-deadline:
				t.Fatalf("timed out waiting for twin + auto-agent interrupts; got %v", gotInterrupts)
			}
		}
		if !gotInterrupts["twin-brake"] || !gotInterrupts["auto-sub-1"] {
			t.Fatalf("interrupts = %v, want twin-brake and auto-sub-1", gotInterrupts)
		}

		// Chain must record a clear localized ChainAgentStopped audit entry linking auto-sub-1.
		waitUntil(t, "ChainAgentStopped audit entry persisted", func() bool {
			row := getItemState(t, s, "example:chat:brake:1")
			chain, _ := row["chain"].([]any)
			for _, rawEntry := range chain {
				e, _ := rawEntry.(map[string]any)
				if e["kind"] == assistant.ChainAgentStopped {
					if link, _ := e["link"].(map[string]any); link != nil && link["session_id"] == "auto-sub-1" {
						return true
					}
				}
			}
			return false
		})

		// Late tool permission cards for either the closed twin OR the stopped auto-started Agent must be denied immediately!
		for _, sid := range []string{"twin-brake", "auto-sub-1"} {
			params, err := json.Marshal(map[string]any{
				"interaction": proto.Interaction{
					ID:        "ix-late-" + sid,
					Kind:      proto.IxPermission,
					MachineID: "server",
					SessionID: sid,
					ToolName:  "Bash",
					Summary:   "Late command after close",
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			reply, handled, err := s.NodeRequest(t.Context(), "server", "interaction.create", params)
			if err != nil || !handled {
				t.Fatalf("late interaction.create for %s returned handled=%v err=%v", sid, handled, err)
			}
			res, ok := reply.(proto.Resolution)
			if !ok {
				t.Fatalf("late interaction.create reply type = %T (%+v), want proto.Resolution", reply, reply)
			}
			if res.Allow == nil || *res.Allow {
				t.Fatalf("late interaction for closed %s was not denied: %+v", sid, res)
			}
		}
	})

	t.Run("manual mark done interrupts running twin but NEVER kills a manually confirmed downstream Agent", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		// Notice: auto_agent_notify is absent because this Agent was manually started by the owner!
		seedGenericDMItem(t, st, "example:chat:manual-heavy:1", "chat:manual-heavy", "Deploy refactor", now, func(row map[string]any) {
			row["handling"] = map[string]any{"owner": "assistant", "state": assistant.HandlingAgent, "machine_id": "server", "session_id": "twin-manual"}
			row["agent"] = map[string]any{
				"state":           assistant.AgentRunning,
				"machine_id":      "server",
				"session_id":      "twin-manual",
				"of":              "m1",
				"processing_turn": "turn-1",
			}
			row["chain"] = []map[string]any{{
				"id":   "c-heavy",
				"kind": assistant.ChainAgent,
				"at":   now,
				"text": "User confirmed heavy Agent",
				"link": map[string]any{"type": assistant.LinkSession, "machine_id": "server", "session_id": "manual-heavy-agent"},
			}}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true},
		})
		hub.setSession("server", proto.Session{SessionID: "twin-manual", MachineID: "server", Status: proto.StatusWorking, UpdatedAt: now})
		hub.setSession("server", proto.Session{SessionID: "manual-heavy-agent", MachineID: "server", Status: proto.StatusWorking, UpdatedAt: now})
		s := newTestServiceWithFleet(t, st, hub)

		code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/example:chat:manual-heavy:1/done", map[string]any{"done": true})
		if code != http.StatusOK {
			t.Fatalf("POST done: %d %v", code, out)
		}

		// Running twin gets interrupted...
		waitForInterrupt(t, hub.interruptDone, "twin-manual")
		// Give async hard-brake loop a moment to finish all work (check no extra interrupt arrives).
		select {
		case extra := <-hub.interruptDone:
			t.Fatalf("unexpected interrupt on manually started Agent: %q", extra)
		case <-time.After(150 * time.Millisecond):
		}
		for _, sid := range hub.interruptList() {
			if sid == "manual-heavy-agent" {
				t.Fatalf("manually confirmed heavy Agent was killed: %v", hub.interruptList())
			}
		}
	})
}
