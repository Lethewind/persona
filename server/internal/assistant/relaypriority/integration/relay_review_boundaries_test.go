package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestRelayDigestBudgetMatchesReceiverExpandAccess(t *testing.T) {
	for _, denied := range []bool{false, true} {
		name := "allowed"
		if denied {
			name = "denied"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newPriorityRelayStore()
				const mainID = "main-conv"
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": mainID})
				if denied {
					st.seedSetting("assistant.tool_visibility", assistantwire.ToolVisibilityPolicies{
						Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
							assistantwire.ToolRoleMain: {Denylist: []string{assistantwire.ExpandEventTool}},
						},
					})
				}
				const tail = "Last implementation detail"
				body := strings.Repeat("Technical details across the review.\n", 400) + tail
				text := prompts.RenderSupervise(prompts.Supervise{Fresh: true, Entries: []prompts.SuperviseEntry{
					{Title: "Review", Kind: "report", Report: "done", Said: body},
				}})
				st.seedSetting(relayPrioritySettingKey, map[string]any{"queue": map[string]any{mainID: []any{map[string]any{
					"once_id": "notice-id", "tool": "task_notice", "text": text, "state": "done",
					"from": "lead-conv", "at": time.Now().UTC(), "report_kind": "done",
				}}}})
				svc, hub := newPriorityRelayService(st, proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle})
				drainOneTurn(svc, hub)
				sends := hub.snapshotSends()
				if len(sends) != 1 {
					t.Fatalf("delivery count = %d, want 1", len(sends))
				}
				got := sends[0].Text
				if denied {
					if len(got) > 8<<10+512 || !utf8.ValidString(got) || strings.Contains(got, tail) || strings.Contains(got, `"event_id"`) || !strings.Contains(got, "…") {
						t.Fatalf("unbounded or invalid denied digest: %d bytes", len(got))
					}
				} else if strings.Contains(got, tail) || !strings.Contains(got, `"event_id"`) {
					t.Fatalf("allowed digest lost its retained summary: %d bytes", len(got))
				}
			})
		})
	}
}

func TestActionableDigestStaysCompleteWithoutExpandAccess(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reportKind string
		signals    string
		noStore    bool
	}{
		{name: "question denied expand access", reportKind: "question"},
		{name: "actionable signal without event store", signals: `[{"Kind":"needs_you"}]`, noStore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newPriorityRelayStore()
				const mainID = "main-conv"
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": mainID})
				if !tc.noStore {
					st.seedSetting("assistant.tool_visibility", assistantwire.ToolVisibilityPolicies{
						Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
							assistantwire.ToolRoleMain: {Denylist: []string{assistantwire.ExpandEventTool}},
						},
					})
				}
				text := prompts.RenderSupervise(prompts.Supervise{Fresh: true, Entries: []prompts.SuperviseEntry{{
					Title: "Approval", Kind: "needs_you", Ask: strings.Repeat("Review approval details.\n", 400) + "Final question",
					Decision: &prompts.SuperviseDecision{Options: []prompts.SuperviseOption{{Label: "Approve with rollback"}, {Label: "Reject deployment"}}},
				}}})
				st.seedSetting(relayPrioritySettingKey, map[string]any{"queue": map[string]any{mainID: []any{map[string]any{
					"once_id": "actionable-notice", "tool": "task_notice", "text": text, "state": "needs",
					"from": "lead-conv", "at": time.Now().UTC(), "report_kind": tc.reportKind, "signals": tc.signals,
				}}}})
				var store assistant.Store = st
				if tc.noStore {
					store = noEventRelayStore{st}
				}
				svc, hub := newPriorityRelayService(store, proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle})
				drainOneTurn(svc, hub)
				sends := hub.snapshotSends()
				if len(sends) != 1 {
					t.Fatalf("delivered %d actionable digests, want 1", len(sends))
				}
				got := sends[0].Text
				if !strings.Contains(got, text) || !strings.Contains(got, "Final question") || !strings.Contains(got, "Approve with rollback") || !strings.Contains(got, "Reject deployment") || strings.Contains(got, `"event_id"`) {
					t.Fatalf("actionable digest was clipped or replaced: %d bytes", len(got))
				}
			})
		})
	}
}

func TestRelayVisibilityRecheckedAtEachHop(t *testing.T) {
	st := newPriorityRelayStore()
	ids := []string{"main-conv", "lead-conv", "worker-conv", "final-conv"}
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": ids[0], "leaders": []string{ids[1]}})
	st.seedSetting("assistant.tool_visibility", map[string]any{"sessions": []map[string]any{
		{"machine": "server", "session": ids[2], "denylist": []string{assistantwire.ExpandEventTool}},
	}})
	rows := make([]proto.Session, len(ids))
	for i, id := range ids {
		rows[i] = proto.Session{SessionID: id, MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	}
	svc, hub := newPriorityRelayService(st, rows...)
	body := strings.Repeat("Long detail \"with escaping\" and UTF-8: "+string(rune(0xe9))+".\n", 1800) + "Last detail"
	for i := 0; i < len(ids)-1; i++ {
		if res := callConversationSend(t, svc, ids[i], map[string]any{"id": ids[i+1], "text": body}); res.IsError {
			t.Fatalf("hop %d failed: %+v", i+1, res)
		}
	}
	sends := hub.snapshotSends()
	if len(sends) != 3 {
		t.Fatalf("sent %d relays, want 3", len(sends))
	}
	for i, sent := range sends {
		if sent.SessionID != ids[i+1] {
			t.Fatalf("hop %d reached %q instead of %q", i+1, sent.SessionID, ids[i+1])
		}
		if i == 1 {
			if len(sent.Text) > 5<<10 || !utf8.ValidString(sent.Text) || strings.Contains(sent.Text, body) || strings.Contains(sent.Text, `"event_id"`) || !strings.Contains(sent.Text, "…") {
				t.Fatalf("restricted hop received an unbounded or invalid fallback: %d bytes", len(sent.Text))
			}
		} else if strings.Contains(sent.Text, body) || !strings.Contains(sent.Text, `"event_id"`) {
			t.Fatalf("hop %d lost its retained summary: %d bytes", i+1, len(sent.Text))
		}
	}
}

type noEventRelayStore struct{ assistant.Store }

type launchEventRelayStore struct{ *priorityRelayStore }

func (s launchEventRelayStore) ReserveSystemEventLaunch(context.Context, string, string, []byte) error {
	return nil
}

func (s launchEventRelayStore) BindSystemEventLaunch(context.Context, string, string, string) error {
	return nil
}

func TestLongRelayWithNoPayloadStoreGoesBoundedInline(t *testing.T) {
	st := newPriorityRelayStore()
	const mainID, leadID = "main-conv", "lead-conv"
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": mainID, "leaders": []string{leadID}})
	svc, hub := newPriorityRelayService(noEventRelayStore{st},
		proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	body := strings.Repeat("Review details.\n", 2048) + "Last detail"
	if res := callConversationSend(t, svc, leadID, map[string]any{"id": mainID, "text": body}); res.IsError {
		t.Fatalf("conversation_send could not deliver an inline relay: %+v", res)
	}
	if sends := hub.snapshotSends(); len(sends) != 1 || len(sends[0].Text) > 5<<10 || !utf8.ValidString(sends[0].Text) || strings.Contains(sends[0].Text, body) || !strings.Contains(sends[0].Text, "…") {
		t.Fatalf("wanted one bounded inline relay, got %+v", sends)
	}
}

func TestNewConversationReceivesOpeningWhenExpansionNotAvailable(t *testing.T) {
	st := newPriorityRelayStore()
	const mainID = "main-conv"
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": mainID})
	svc, hub := newPriorityRelayService(st, proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	body := strings.Repeat("Opening requirements.\n", 500) + "Last requirement"
	raw, _ := json.Marshal(map[string]any{"text": body})
	res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: mainID, Name: "conversation_new", Arguments: raw})
	if res.IsError {
		t.Fatalf("conversation_new failed: %+v", res)
	}
	if sends := hub.snapshotSends(); len(sends) != 1 || len(sends[0].Text) > 4<<10+1024 || !utf8.ValidString(sends[0].Text) || strings.Contains(sends[0].Text, body) || !strings.Contains(sends[0].Text, "…") {
		t.Fatalf("wanted one bounded opening, got %+v", sends)
	}
}

func TestNewConversationVisibilityUsesConservativeBoundedFallback(t *testing.T) {
	for _, tc := range []struct {
		name        string
		policy      *assistantwire.ToolVisibilityPolicies
		wantSummary bool
	}{
		{name: "ordinary launch retains summary", policy: &assistantwire.ToolVisibilityPolicies{}, wantSummary: true},
		{name: "non-ordinary role uses bounded inline", policy: &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
			assistantwire.ToolRoleLeader: {},
		}}},
		{name: "session rule uses bounded inline", policy: &assistantwire.ToolVisibilityPolicies{
			Sessions: []assistantwire.SessionToolVisibility{{
				AgentRef:           wireids.AgentRef{Machine: "server", Session: "restricted-conv"},
				ToolVisibilityRule: assistantwire.ToolVisibilityRule{Denylist: []string{assistantwire.ExpandEventTool}},
			}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newPriorityRelayStore()
			const mainID = "main-conv"
			st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": mainID})
			st.seedSetting("assistant.tool_visibility", tc.policy)
			svc, hub := newPriorityRelayService(launchEventRelayStore{st}, proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			body := strings.Repeat("Opening requirements.\n", 500) + "Last requirement"
			raw, _ := json.Marshal(map[string]any{"text": body})
			res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: mainID, Name: "conversation_new", Arguments: raw})
			if res.IsError {
				t.Fatalf("conversation_new failed: %+v", res)
			}
			sends := hub.snapshotSends()
			if len(sends) != 1 {
				t.Fatalf("delivered %d openings, want 1", len(sends))
			}
			got := sends[0].Text
			if tc.wantSummary {
				if strings.Contains(got, body) || !strings.Contains(got, `"event_id"`) {
					t.Fatalf("ordinary launch lost its retained summary: %d bytes", len(got))
				}
				return
			}
			if len(got) > 4<<10+1024 || !utf8.ValidString(got) || strings.Contains(got, body) || strings.Contains(got, `"event_id"`) || !strings.Contains(got, "…") {
				t.Fatalf("restricted launch received an unbounded or invalid opening: %d bytes", len(got))
			}
		})
	}
}

type failKeptRelayStore struct{ *priorityRelayStore }

func (s failKeptRelayStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	raw, _ := json.Marshal(v)
	if key == relayPrioritySettingKey && strings.Contains(string(raw), `"later":{`) {
		return 0, false, errors.New("kept relay write failed")
	}
	return s.priorityRelayStore.CompareSettingRevision(ctx, key, rev, v)
}

func TestMainBackgroundHoldWriteFailureDoesNotWakeMain(t *testing.T) {
	st := newPriorityRelayStore()
	const mainID, leadID = "main-conv", "lead-conv"
	st.seedSetting("assistant", map[string]any{
		"machine_id": "server", "main": mainID, "leaders": []string{leadID}, "main_background_holds_turn": true,
	})
	svc, hub := newPriorityRelayService(failKeptRelayStore{st},
		proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	res := callConversationSend(t, svc, leadID, map[string]any{"id": mainID, "text": "Routine update"})
	if sends := hub.snapshotSends(); len(sends) != 0 {
		t.Fatalf("failed hold opened %d background turns", len(sends))
	}
	if !res.IsError {
		t.Fatal("a failed hold must not acknowledge an unsaved message")
	}
}

type priorityFleetDevices struct {
	*a2aSpyDevices
	relay *priorityRelayHub
}

func (d *priorityFleetDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.relay.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: params})
}

func TestPriorityRelayStaysQueuedAcrossReceiverToolCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newPriorityRelayStore()
		const mainID, leadID = "main-conv", "lead-conv"
		st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": mainID, "leaders": []string{leadID}, "urgent_relay": true})
		main := proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		lead := proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusWorking}
		hub := &priorityRelayHub{sessions: []proto.Session{main, lead}}
		deviceHub := &a2aSpyHub{devices: []assistant.Device{{ID: "server", Online: true, Reachable: true}}, sessions: map[string][]proto.Session{"server": {main, lead}}}
		svc := assistant.New(assistant.Options{Hub: hub, Devices: &priorityFleetDevices{&a2aSpyDevices{hub: deviceHub}, hub},
			Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
		const marker = "Priority relay waiting for a turn boundary"
		st.seedSetting(relayPrioritySettingKey, map[string]any{"queue": map[string]any{leadID: []any{map[string]any{
			"once_id": "urgent-relay", "tool": "conversation_send", "from": mainID, "from_title": "Main",
			"text": marker, "priority": "urgent", "at": time.Now().UTC(),
		}}}})
		raw, _ := json.Marshal(map[string]any{"name": "conversations_list", "session_id": leadID, "assistant": true, "args": json.RawMessage(`{}`)})
		reply, handled, err := svc.NodeRequest(t.Context(), "server", "mcp.call", raw)
		res, ok := reply.(proto.ToolResult)
		if err != nil || !handled || !ok || res.IsError {
			t.Fatalf("receiver tool call failed: %+v, %v", reply, err)
		}
		for _, item := range res.Content {
			if strings.Contains(item.Text, marker) {
				t.Fatal("urgent relay was delivered inside a running turn")
			}
		}
		lead.Status = proto.StatusIdle
		deviceHub.mu.Lock()
		deviceHub.sessions["server"] = []proto.Session{main, lead}
		deviceHub.mu.Unlock()
		hub.setSessions(main, lead)
		drainOneTurn(svc, hub)
		if sends := hub.snapshotSends(); len(sends) != 1 || !strings.Contains(sends[0].Text, marker) {
			t.Fatal("urgent relay was not delivered once at the turn boundary")
		}
	})
}
