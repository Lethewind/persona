package inboxreconcile_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestValidateAgentSuggestion(t *testing.T) {
	t.Run("rejects routing fields on non-agent kinds", func(t *testing.T) {
		for _, kind := range []string{"", "reply", "handoff", "conclusion", "todo"} {
			if _, _, err := inboxreconcile.ValidateAgentSuggestion(kind, "", "bulk", "", false); err == nil {
				t.Errorf("kind=%q tier=bulk: expected error", kind)
			}
			if _, _, err := inboxreconcile.ValidateAgentSuggestion(kind, "", "", "claude-haiku-4-5", false); err == nil {
				t.Errorf("kind=%q model: expected error", kind)
			}
			if _, _, err := inboxreconcile.ValidateAgentSuggestion(kind, "", "", "", true); err == nil {
				t.Errorf("kind=%q readonly: expected error", kind)
			}
		}
	})

	t.Run("rejects launch routing fields when continuing an existing session", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			tier     string
			model    string
			readonly bool
		}{
			{"tier", "bulk", "", false},
			{"model", "", "claude-haiku-4-5", false},
			{"readonly", "", "", true},
		} {
			if _, _, err := inboxreconcile.ValidateAgentSuggestion("agent", "ag-1", tc.tier, tc.model, tc.readonly); err == nil {
				t.Errorf("%s with session: expected error", tc.name)
			}
		}
	})

	t.Run("validates tier and model syntax on new agent", func(t *testing.T) {
		if _, _, err := inboxreconcile.ValidateAgentSuggestion("agent", "", "bad tier", "", false); err == nil {
			t.Fatal("expected error for whitespace in tier")
		}
		if _, _, err := inboxreconcile.ValidateAgentSuggestion("agent", "", strings.Repeat("a", 65), "", false); err == nil {
			t.Fatal("expected error for overlong tier")
		}
		if _, _, err := inboxreconcile.ValidateAgentSuggestion("agent", "", "", "bad model id!", false); err == nil {
			t.Fatal("expected error for invalid model id")
		}
		tier, model, err := inboxreconcile.ValidateAgentSuggestion("agent", "", " bulk ", " claude-haiku-4-5 ", true)
		if err != nil || tier != "bulk" || model != "claude-haiku-4-5" {
			t.Fatalf("got (%q, %q, %v), want (bulk, claude-haiku-4-5, nil)", tier, model, err)
		}
	})
}

func TestMatchChainAgent(t *testing.T) {
	cands := []inboxreconcile.ChainAgentTarget{
		inboxreconcile.NewChainAgentTarget("box", "ag-1", "Check metrics"),
		inboxreconcile.NewChainAgentTarget("server", "ag-2", "Fix bug"),
	}
	same := func(a, b string) bool { return a == b }

	got, err := inboxreconcile.MatchChainAgent(cands, "box", "box", "ag-1", same)
	if err != nil || got.MachineID() != "box" || got.SessionID() != "ag-1" {
		t.Fatalf("exact match failed: %+v %v", got, err)
	}
	got, err = inboxreconcile.MatchChainAgent(cands, "", "", "ag-1", same)
	if err != nil || got.MachineID() != "box" {
		t.Fatalf("unambiguous session match failed: %+v %v", got, err)
	}
	if _, err := inboxreconcile.MatchChainAgent(cands, "box", "box", "ag-foreign", same); err == nil {
		t.Fatal("expected error for foreign session not on this item's chain")
	}
	if _, err := inboxreconcile.MatchChainAgent(cands, "missing-box", "", "ag-1", same); err == nil {
		t.Fatal("expected error for unknown machine")
	}
	dup := append(cands, inboxreconcile.NewChainAgentTarget("other", "ag-1", "Dup"))
	if _, err := inboxreconcile.MatchChainAgent(dup, "", "", "ag-1", same); err == nil {
		t.Fatal("expected error for ambiguous session across machines without rawMachine")
	}
}

func TestCheckReusableAgentSession(t *testing.T) {
	live := proto.Session{
		MachineID:    "box",
		SessionID:    "ag-1",
		Status:       proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
	}
	if err := inboxreconcile.CheckReusableAgentSession("box", "ag-1", false, true, true, live, "self-1", false); err != nil {
		t.Fatalf("live agent should pass: %v", err)
	}
	resumableStopped := proto.Session{
		MachineID:      "box",
		SessionID:      "ag-1",
		Status:         proto.StatusOffline,
		ReadOnlyReason: "stopped",
		Capabilities:   &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle},
	}
	if err := inboxreconcile.CheckReusableAgentSession("box", "ag-1", false, true, true, resumableStopped, "self-1", true); err != nil {
		t.Fatalf("resumable stopped agent should pass: %v", err)
	}
	userStopped := proto.Session{
		MachineID:    "box",
		SessionID:    "ag-1",
		Status:       proto.StatusOffline,
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser},
	}
	if err := inboxreconcile.CheckReusableAgentSession("box", "ag-1", false, true, true, userStopped, "self-1", true); err == nil {
		t.Fatal("user-stopped agent should be rejected")
	}
	for _, tc := range []struct {
		name      string
		deleted   bool
		found     bool
		reachable bool
		sess      proto.Session
		selfSid   string
	}{
		{"self session", false, true, true, live, "ag-1"},
		{"deleted ledger", true, false, true, proto.Session{}, "self-1"},
		{"missing on reachable node", false, false, true, proto.Session{}, "self-1"},
		{"unreachable machine", false, false, false, proto.Session{}, "self-1"},
		{"assistant conversation", false, true, true, proto.Session{SessionID: "ag-1", Assistant: true}, "self-1"},
		{"external readonly", false, true, true, proto.Session{SessionID: "ag-1", SourceKind: "claude_desktop", Capabilities: &proto.SessionCapabilities{Read: true, Send: false}}, "self-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := inboxreconcile.CheckReusableAgentSession("box", "ag-1", tc.deleted, tc.found, tc.reachable, tc.sess, tc.selfSid, false); err == nil {
				t.Fatalf("%s: expected error", tc.name)
			}
		})
	}
}

func TestBuildAgentStartAndSendArgs(t *testing.T) {
	rawStart := inboxreconcile.BuildAgentStartArgs("box", "/work", "Inspect logs", "bulk", "claude-haiku-4-5", true)
	var startMap map[string]any
	if err := json.Unmarshal(rawStart, &startMap); err != nil {
		t.Fatal(err)
	}
	if startMap["machine"] != "box" || startMap["cwd"] != "/work" || startMap["prompt"] != "Inspect logs" ||
		startMap["tier"] != "bulk" || startMap["model"] != "claude-haiku-4-5" || startMap["capability"] != "readonly" {
		t.Fatalf("unexpected start args: %v", startMap)
	}
	if _, leaked := startMap["permission_mode"]; leaked {
		t.Fatalf("permission_mode must never be emitted: %v", startMap)
	}

	rawWritable := inboxreconcile.BuildAgentStartArgs("box", "~", "Fix tests", "", "", false)
	var writableMap map[string]any
	_ = json.Unmarshal(rawWritable, &writableMap)
	if _, hasCap := writableMap["capability"]; hasCap {
		t.Fatalf("writable start should not emit capability: %v", writableMap)
	}
	if _, hasTier := writableMap["tier"]; hasTier {
		t.Fatalf("empty tier should be omitted: %v", writableMap)
	}

	rawSend := inboxreconcile.BuildAgentSendArgs("box", "ag-1", "Revise column headers", "")
	var sendMap map[string]any
	if err := json.Unmarshal(rawSend, &sendMap); err != nil {
		t.Fatal(err)
	}
	if sendMap["machine"] != "box" || sendMap["session_id"] != "ag-1" || sendMap["text"] != "Revise column headers" ||
		sendMap["resume"] != true || sendMap["resume_why"] == "" {
		t.Fatalf("unexpected send args: %v", sendMap)
	}
}

func TestAgentStopDuplicateWithContinuedFloor(t *testing.T) {
	t1 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(30 * time.Second)
	type entry struct {
		kind   string
		turnAt *time.Time
	}
	chain := []entry{
		{kind: "agent"},
		{kind: "agent_stopped", turnAt: &t1},
		{kind: "agent", turnAt: inboxreconcile.MaxTurnFloor(t1, &t1)},
	}
	match := func(entry) bool { return true }
	agentTurn := func(e entry) (*time.Time, bool) { return e.turnAt, e.kind == "agent" }
	stopTurn := func(e entry) (*time.Time, bool) { return e.turnAt, e.kind == "agent_stopped" }

	// Stale pre-send snapshot at T1 must NOT misfire Round 1's output as Round 2's stop.
	if linked, dup := inboxreconcile.AgentStopDuplicate(chain, match, agentTurn, stopTurn, t1); !linked || !dup {
		t.Fatalf("stale snapshot at T1: got linked=%v dup=%v, want true/true", linked, dup)
	}
	// Round 2 completing at T2 > T1 triggers a fresh stop.
	if linked, dup := inboxreconcile.AgentStopDuplicate(chain, match, agentTurn, stopTurn, t2); !linked || dup {
		t.Fatalf("new stop at T2: got linked=%v dup=%v, want true/false", linked, dup)
	}
	// Once Round 2's stop at T2 is recorded, repeating T2 is deduplicated.
	chain = append(chain, entry{kind: "agent_stopped", turnAt: &t2})
	if linked, dup := inboxreconcile.AgentStopDuplicate(chain, match, agentTurn, stopTurn, t2); !linked || !dup {
		t.Fatalf("duplicate stop at T2: got linked=%v dup=%v, want true/true", linked, dup)
	}
}

type capturedRPC struct {
	device string
	method string
	params map[string]any
}

type routingTestHub struct {
	*deliveryTestHub
	rpcMu     sync.Mutex
	launchers []proto.Launcher
	rpcCalls  []capturedRPC
}

func newRoutingTestHub(sessions ...proto.Session) *routingTestHub {
	base := newDeliveryTestHub(sessions...)
	return &routingTestHub{
		deliveryTestHub: base,
		launchers: []proto.Launcher{
			{Name: "claude", Agent: "claude"},
		},
	}
}

func (h *routingTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	var parsed map[string]any
	_ = json.Unmarshal(call.Params, &parsed)
	h.rpcMu.Lock()
	h.rpcCalls = append(h.rpcCalls, capturedRPC{device: call.Device, method: call.Method, params: parsed})
	h.rpcMu.Unlock()

	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices":  []assistant.Device{{ID: "server", Name: "Server", Online: true, Reachable: true}},
			"complete": true,
		})
	case assistant.DeviceLaunchersList:
		h.rpcMu.Lock()
		list := append([]proto.Launcher(nil), h.launchers...)
		h.rpcMu.Unlock()
		return json.Marshal(map[string]any{"launchers": list})
	case assistant.DeviceSessionStart:
		h.mu.Lock()
		defer h.mu.Unlock()
		sid, _ := parsed["resume_session_id"].(string)
		if sid == "" {
			h.nextID++
			sid = "ag-new-" + time.Now().Format("150405") + "-" + string(rune('a'+h.nextID%26))
		}
		cwd, _ := parsed["cwd"].(string)
		sess := proto.Session{
			MachineID:        call.Device,
			SessionID:        sid,
			Cwd:              cwd,
			Agent:            "claude",
			Status:           proto.StatusWorking,
			StartedByPersona: true,
			Capabilities:     &proto.SessionCapabilities{Read: true, Send: true},
		}
		h.sessions[call.Device] = append(h.sessions[call.Device], sess)
		return json.Marshal(map[string]any{"session": sess})
	}
	return h.deliveryTestHub.DeviceCall(ctx, call)
}

func (h *routingTestHub) callsOf(method string) []capturedRPC {
	h.rpcMu.Lock()
	defer h.rpcMu.Unlock()
	var out []capturedRPC
	for _, c := range h.rpcCalls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func postInboxSuggestionHTTP(t *testing.T, svc *assistant.Service, itemID string, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func seedActiveModelProfile(t *testing.T, ctx context.Context, st *failingReconcileStore) {
	t.Helper()
	if err := st.PutSetting(ctx, models.ModelProfilesKey, map[string]any{
		"profiles": []models.ModelProfile{{
			ID:   "default",
			Name: "Default",
			Tiers: map[string]models.ModelTier{
				"bulk": {
					Launcher:    "claude",
					Model:       "claude-haiku-4-5",
					Description: "Fast read-only lookups",
				},
				"dev": {
					Launcher:    "claude",
					Model:       "claude-sonnet-4-6",
					Description: "General coding work",
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, map[string]any{"active": "default"}); err != nil {
		t.Fatal(err)
	}
}

func TestServiceInboxContinueExistingAgentAndRoundTwoStop(t *testing.T) {
	ctx := t.Context()
	t1 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Minute)
	st := &failingReconcileStore{}
	hub := newRoutingTestHub(
		proto.Session{
			MachineID:    "server",
			SessionID:    "s-proc",
			Assistant:    true,
			Status:       proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		},
		proto.Session{
			MachineID:        "server",
			SessionID:        "ag-linked-1",
			Title:            "Release metrics check",
			Cwd:              "/work/app",
			Agent:            "claude",
			Status:           proto.StatusIdle,
			LastText:         "Round 1 output",
			UpdatedAt:        t1,
			StartedByPersona: true,
			Capabilities:     &proto.SessionCapabilities{Read: true, Send: true},
		},
		proto.Session{
			MachineID:        "server",
			SessionID:        "ag-other-item",
			Title:            "Other item agent",
			Cwd:              "/work/other",
			Agent:            "claude",
			Status:           proto.StatusIdle,
			StartedByPersona: true,
			Capabilities:     &proto.SessionCapabilities{Read: true, Send: true},
		},
		proto.Session{
			MachineID:        "server",
			SessionID:        "ag-stopped-resumable",
			Title:            "Stopped resumable agent",
			Cwd:              "/work/app",
			Agent:            "claude",
			Status:           proto.StatusOffline,
			ReadOnlyReason:   "stopped",
			UpdatedAt:        t1,
			StartedByPersona: true,
			Capabilities:     &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle},
		},
		proto.Session{
			MachineID:        "server",
			SessionID:        "ag-deleted-1",
			Title:            "Deleted agent",
			Cwd:              "/work/app",
			Agent:            "claude",
			Status:           proto.StatusIdle,
			StartedByPersona: true,
			Capabilities:     &proto.SessionCapabilities{Read: true, Send: true},
		},
	)
	delKey, _ := json.Marshal([2]string{"server", "ag-deleted-1"})
	if err := st.PutSetting(ctx, db.ConversationDeletionsKey, map[string]any{
		string(delKey): map[string]any{"machine_id": "server", "session_id": "ag-deleted-1", "at": t1},
	}); err != nil {
		t.Fatal(err)
	}

	const itemID = "lark:f9:continue-agent"
	seedInboxItemJSON(t, st, map[string]any{
		"id":         itemID,
		"source":     "lark",
		"kind":       assistant.KindDM,
		"title":      "Release report",
		"last":       "900",
		"triaged_at": "900",
		"tier":       assistant.TierAction,
		"summary":    "Update the release report",
		"context":    "Owner colleague: can you add the latency column?",
		"started_at": t1,
		"updated_at": t1,
		"handling": map[string]any{
			"owner":      assistant.HandlingOwner,
			"state":      assistant.HandlingLooking,
			"machine_id": "server",
			"session_id": "s-proc",
			"since":      t1,
		},
		"agent": map[string]any{
			"state":           assistant.AgentRunning,
			"machine_id":      "server",
			"session_id":      "s-proc",
			"of":              "900",
			"processing_turn": "turn-1",
		},
		"chain": []map[string]any{
			{
				"id":   "c1",
				"at":   t1.Add(-5 * time.Minute),
				"kind": assistant.ChainAgent,
				"text": "Started a sub-session: Release metrics check",
				"link": map[string]any{"type": assistant.LinkSession, "machine_id": "server", "session_id": "ag-linked-1"},
			},
			{
				"id":      "c2",
				"at":      t1,
				"turn_at": t1,
				"kind":    assistant.ChainAgentStopped,
				"text":    "Agent stopped",
				"detail":  "Round 1 output",
				"link":    map[string]any{"type": assistant.LinkSession, "machine_id": "server", "session_id": "ag-linked-1"},
			},
			{
				"id":   "c3",
				"at":   t1.Add(-4 * time.Minute),
				"kind": assistant.ChainAgent,
				"text": "Started a sub-session: Stopped resumable agent",
				"link": map[string]any{"type": assistant.LinkSession, "machine_id": "server", "session_id": "ag-stopped-resumable"},
			},
			{
				"id":   "c4",
				"at":   t1.Add(-3 * time.Minute),
				"kind": assistant.ChainAgent,
				"text": "Started a sub-session: Deleted agent",
				"link": map[string]any{"type": assistant.LinkSession, "machine_id": "server", "session_id": "ag-deleted-1"},
			},
		},
	})

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	// 1. Cross-item foreign Agent MUST be rejected.
	if res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest",
		Arguments: json.RawMessage(`{"kind":"agent","machine":"server","session":"ag-other-item","text":"Hijack","processing_turn":"turn-1"}`),
	}); !res.IsError || !strings.Contains(res.Content[0].Text, "not an Agent linked to this inbox item") {
		t.Fatalf("foreign agent was not rejected: %+v", res)
	}

	// 2. Deleted Agent MUST be rejected with guidance to omit session.
	if res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest",
		Arguments: json.RawMessage(`{"kind":"agent","machine":"server","session":"ag-deleted-1","text":"Continue deleted","processing_turn":"turn-1"}`),
	}); !res.IsError || !strings.Contains(res.Content[0].Text, "deleted") {
		t.Fatalf("deleted agent was not rejected: %+v", res)
	}

	// 3. Passing readonly/tier alongside session MUST be rejected.
	if res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest",
		Arguments: json.RawMessage(`{"kind":"agent","machine":"server","session":"ag-linked-1","readonly":true,"text":"Continue","processing_turn":"turn-1"}`),
	}); !res.IsError || !strings.Contains(res.Content[0].Text, "starting a new Agent") {
		t.Fatalf("readonly with session was not rejected: %+v", res)
	}

	// 4. Valid continue suggestion for live ag-linked-1 succeeds and exposes metadata.
	if res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest",
		Arguments: json.RawMessage(`{"kind":"agent","machine":"server","session":"ag-linked-1","text":"Add p99 latency column","recap":"Continuing report agent","processing_turn":"turn-1"}`),
	}); res.IsError {
		t.Fatalf("valid continue suggestion failed: %+v", res)
	}
	stored := readStoredInboxItem(t, st, itemID)
	if stored.Suggestion == nil || stored.Suggestion.Kind != assistant.SuggestAgent ||
		stored.Suggestion.MachineID != "server" || stored.Suggestion.SessionID != "ag-linked-1" ||
		stored.Suggestion.TargetTitle != "Release metrics check" {
		t.Fatalf("unexpected stored suggestion: %+v", stored.Suggestion)
	}

	// 5. Confirm calls agent_send (DeviceSessionSend) without starting a new session, adds ChainAgent + HandlingAgent.
	code, out := postInboxSuggestionHTTP(t, svc, itemID, map[string]any{"version": 1, "action": "confirm"})
	if code != http.StatusOK {
		t.Fatalf("confirm continue agent failed: %d %v", code, out)
	}
	if starts := hub.callsOf(assistant.DeviceSessionStart); len(starts) != 0 {
		t.Fatalf("continue should not call DeviceSessionStart for running agent, got %d", len(starts))
	}
	var sentToAgent bool
	for _, c := range hub.callsOf(assistant.DeviceSessionSend) {
		if c.params["session_id"] == "ag-linked-1" && strings.Contains(c.params["text"].(string), "Add p99 latency column") {
			sentToAgent = true
		}
	}
	if !sentToAgent {
		t.Fatalf("expected DeviceSessionSend to ag-linked-1, got %+v", hub.callsOf(assistant.DeviceSessionSend))
	}
	stored = readStoredInboxItem(t, st, itemID)
	if stored.Handling == nil || stored.Handling.State != assistant.HandlingAgent {
		t.Fatalf("expected HandlingAgent after confirm, got %+v", stored.Handling)
	}
	lastEntry := stored.Chain[len(stored.Chain)-1]
	if lastEntry.Kind != assistant.ChainAgent || lastEntry.Link == nil || lastEntry.Link.SessionID != "ag-linked-1" || lastEntry.TurnAt == nil || !lastEntry.TurnAt.Equal(t1) {
		t.Fatalf("unexpected continued chain entry: %+v", lastEntry)
	}

	// 6. Premature sweep seeing stale T1 snapshot MUST NOT record a bogus Round 2 stop.
	triggerInboxPass(t, ctx, svc, 1)
	waitUntil(t, 5*time.Second, "stale sweep pass completed", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.configCalls >= 2
	})
	stored = readStoredInboxItem(t, st, itemID)
	if stored.Handling == nil || stored.Handling.State != assistant.HandlingAgent {
		t.Fatalf("stale T1 sweep falsely ended HandlingAgent: %+v", stored.Handling)
	}

	// 7. Round 2 settles at T2 > T1: sweep records ChainAgentStopped and wakes processing conversation!
	hub.mu.Lock()
	for i := range hub.sessions["server"] {
		if hub.sessions["server"][i].SessionID == "ag-linked-1" {
			hub.sessions["server"][i].UpdatedAt = t2
			hub.sessions["server"][i].LastText = "Round 2 output with p99 latency"
		}
	}
	hub.mu.Unlock()
	triggerInboxPass(t, ctx, svc, 2)
	waitUntil(t, 5*time.Second, "round 2 agent stop wakes AI twin", func() bool {
		it := readStoredInboxItem(t, st, itemID)
		for i := len(it.Chain) - 1; i >= 0; i-- {
			if it.Chain[i].Kind == assistant.ChainAgentStopped && it.Chain[i].Detail == "Round 2 output with p99 latency" {
				return true
			}
		}
		return false
	})

	// 8. Continuing a STOPPED resumable Agent invokes agent_send(resume=true) -> DeviceSessionStart with resume_session_id!
	resumeTurn := readStoredInboxItem(t, st, itemID).Agent.ProcessingTurn
	resumeArgs, _ := json.Marshal(map[string]any{
		"kind": "agent", "machine": "server", "session": "ag-stopped-resumable",
		"text": "Resume and polish", "processing_turn": resumeTurn,
	})
	if res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest",
		Arguments: resumeArgs,
	}); res.IsError {
		t.Fatalf("stopped resumable agent suggestion failed: %+v", res)
	}
	code, out = postInboxSuggestionHTTP(t, svc, itemID, map[string]any{"version": 2, "action": "confirm"})
	if code != http.StatusOK {
		t.Fatalf("confirm stopped resumable agent failed: %d %v", code, out)
	}
	var resumed bool
	for _, c := range hub.callsOf(assistant.DeviceSessionStart) {
		if c.params["resume_session_id"] == "ag-stopped-resumable" {
			resumed = true
		}
	}
	if !resumed {
		t.Fatalf("expected DeviceSessionStart with resume_session_id=ag-stopped-resumable, got %+v", hub.callsOf(assistant.DeviceSessionStart))
	}
}

func TestServiceInboxAgentTierModelReadonlyAndOverrides(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	st := &failingReconcileStore{}
	seedActiveModelProfile(t, ctx, st)
	hub := newRoutingTestHub(
		proto.Session{
			MachineID:    "server",
			SessionID:    "s-proc",
			Assistant:    true,
			Status:       proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		},
		proto.Session{
			MachineID:        "server",
			SessionID:        "ag-existing",
			Title:            "Prior run",
			Cwd:              "/work",
			Agent:            "claude",
			Status:           proto.StatusIdle,
			StartedByPersona: true,
			Capabilities:     &proto.SessionCapabilities{Read: true, Send: true},
		},
	)

	const itemID = "lark:f9:routing-agent"
	seedInboxItemJSON(t, st, map[string]any{
		"id":         itemID,
		"source":     "lark",
		"kind":       assistant.KindDM,
		"title":      "Check Q4 numbers",
		"last":       "901",
		"triaged_at": "901",
		"tier":       assistant.TierAction,
		"summary":    "Look up Q4 metrics",
		"context":    "Colleague: what was Q4 error rate?",
		"started_at": now,
		"updated_at": now,
		"handling": map[string]any{
			"owner":      assistant.HandlingOwner,
			"state":      assistant.HandlingLooking,
			"machine_id": "server",
			"session_id": "s-proc",
			"since":      now,
		},
		"agent": map[string]any{
			"state":           assistant.AgentRunning,
			"machine_id":      "server",
			"session_id":      "s-proc",
			"of":              "901",
			"processing_turn": "turn-1",
		},
		"chain": []map[string]any{
			{
				"id":   "c1",
				"at":   now.Add(-time.Minute),
				"kind": assistant.ChainAgent,
				"text": "Started a sub-session: Prior run",
				"link": map[string]any{"type": assistant.LinkSession, "machine_id": "server", "session_id": "ag-existing"},
			},
		},
	})

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	// Unknown tier rejected at inbox_suggest time.
	if res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest",
		Arguments: json.RawMessage(`{"kind":"agent","text":"Check metrics","tier":"does-not-exist","processing_turn":"turn-1"}`),
	}); !res.IsError {
		t.Fatalf("unknown tier should be rejected: %+v", res)
	}

	// Valid tier + model + readonly stored and listed, then confirmed into readonly agent_start (permission_mode=plan, never bypassPermissions).
	if res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest",
		Arguments: json.RawMessage(`{"kind":"agent","machine":"server","text":"Query Q4 error rate","tier":"bulk","model":"claude-haiku-4-5","readonly":true,"processing_turn":"turn-1"}`),
	}); res.IsError {
		t.Fatalf("valid readonly tiered suggestion failed: %+v", res)
	}
	stored := readStoredInboxItem(t, st, itemID)
	if stored.Suggestion == nil || stored.Suggestion.Tier != "bulk" || stored.Suggestion.Model != "claude-haiku-4-5" || !stored.Suggestion.Readonly {
		t.Fatalf("routing metadata lost on suggestion: %+v", stored.Suggestion)
	}
	code, out := postInboxSuggestionHTTP(t, svc, itemID, map[string]any{"version": 1, "action": "confirm"})
	if code != http.StatusOK {
		t.Fatalf("confirm readonly agent failed: %d %v", code, out)
	}
	starts := hub.callsOf(assistant.DeviceSessionStart)
	if len(starts) != 1 {
		t.Fatalf("expected 1 DeviceSessionStart, got %d", len(starts))
	}
	if starts[0].params["permission_mode"] != "plan" {
		t.Fatalf("readonly agent did not enforce plan permission_mode (never escalate): %+v", starts[0].params)
	}
	if starts[0].params["model"] != "claude-haiku-4-5" {
		t.Fatalf("expected model=claude-haiku-4-5, got %+v", starts[0].params)
	}

	// Wait for confirmAgent's async tellSoon to deliver NoteAgentStarted and rotate ProcessingTurn.
	var overrideTurn string
	waitUntil(t, 5*time.Second, "NoteAgentStarted rotates processing_turn", func() bool {
		it := readStoredInboxItem(t, st, itemID)
		if it.Agent != nil && it.Agent.ProcessingTurn != "" && it.Agent.ProcessingTurn != "turn-1" {
			overrideTurn = it.Agent.ProcessingTurn
			return true
		}
		return false
	})
	// Continue suggestion overridden by owner with start_new=true and readonly=true starts a brand-new readonly Agent instead of sending to ag-existing.
	overrideArgs, _ := json.Marshal(map[string]any{
		"kind": "agent", "machine": "server", "session": "ag-existing",
		"text": "Fresh readonly check", "processing_turn": overrideTurn,
	})
	if res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest",
		Arguments: overrideArgs,
	}); res.IsError {
		t.Fatalf("continue suggestion failed: %+v", res)
	}
	code, out = postInboxSuggestionHTTP(t, svc, itemID, map[string]any{
		"version": 2, "action": "confirm", "start_new": true, "readonly": true,
	})
	if code != http.StatusOK {
		t.Fatalf("confirm with start_new+readonly override failed: %d %v", code, out)
	}
	starts = hub.callsOf(assistant.DeviceSessionStart)
	if len(starts) != 2 {
		t.Fatalf("expected 2nd fresh DeviceSessionStart on start_new override, got %d", len(starts))
	}
	if _, resumed := starts[1].params["resume_session_id"]; resumed {
		t.Fatalf("start_new override must not resume existing session: %+v", starts[1].params)
	}
	if starts[1].params["permission_mode"] != "plan" {
		t.Fatalf("start_new + readonly override did not enforce readonly plan mode: %+v", starts[1].params)
	}
}

func TestCheckSuggestCoreValidationAndHelpers(t *testing.T) {
	// Reported text exceeding 120 runes is clipped with a trailing ellipsis.
	longText := strings.Repeat("a", 140)
	_, _, _, _, _, _, _, _, rText, rBy, err := inboxreconcile.CheckSuggestCore(
		"", "", "", "", "", "", "", "", "", "",
		false, false, false, false, false, false,
		true, longText, "", nil, nil,
	)
	if err != nil {
		t.Fatalf("expected valid reported-only payload, got %v", err)
	}
	if rBy != "assistant" || rText != strings.Repeat("a", 120)+"…" {
		t.Fatalf("reported clipping mismatch: rBy=%q runes=%d text=%q", rBy, len([]rune(rText)), rText)
	}

	// TaskLink validation callback errors propagate.
	wantTaskErr := errors.New("invalid task_link")
	if _, _, _, _, _, _, _, _, _, _, err := inboxreconcile.CheckSuggestCore(
		"", "", "", "", "", "", "", "", "", "",
		false, false, false, true, false, false,
		false, "", "", func() error { return wantTaskErr }, nil,
	); !errors.Is(err, wantTaskErr) {
		t.Fatalf("expected validateTaskLink error %v, got %v", wantTaskErr, err)
	}

	// ReusePendingTarget prefers current suggestion, then latest matching pending handoff.
	conv := &assistantwire.SessionRef{MachineID: "m1", SessionID: "s-conv"}
	if got, ok := inboxreconcile.ReusePendingTarget(true, "src-1", "src-1", conv, false, "", "", nil); !ok || got != *conv {
		t.Fatalf("expected suggestion conv %+v, got %+v ok=%v", *conv, got, ok)
	}
	hs := []assistantwire.InboxHandoff{
		{MachineID: "m1", SessionID: "s-old", PendingSuggestion: true, SourceOf: "src-2"},
		{MachineID: "m2", SessionID: "s-new", PendingSuggestion: true, SourceOf: "src-2"},
	}
	if got, ok := inboxreconcile.ReusePendingTarget(false, "", "src-2", nil, false, "", "", hs); !ok || got.SessionID != "s-new" {
		t.Fatalf("expected latest pending handoff s-new, got %+v ok=%v", got, ok)
	}

	// AppendHandoff bounds slice length.
	bounded := inboxreconcile.AppendHandoff(hs, assistantwire.InboxHandoff{SessionID: "s-3"}, 2)
	if len(bounded) != 2 || bounded[0].SessionID != "s-new" || bounded[1].SessionID != "s-3" {
		t.Fatalf("unexpected bounded handoffs: %+v", bounded)
	}

	// ResolveHandedItem guards missing, own-agent, unhanded, filed, and active handoff cases.
	if ref, msg := inboxreconcile.ResolveHandedItem("i1", false, false, false, nil); ref != nil || !strings.Contains(msg, "no inbox item") {
		t.Fatalf("missing item: ref=%+v msg=%q", ref, msg)
	}
	if ref, msg := inboxreconcile.ResolveHandedItem("i1", true, true, true, nil); ref != nil || msg != "" {
		t.Fatalf("own agent: ref=%+v msg=%q", ref, msg)
	}
	if ref, msg := inboxreconcile.ResolveHandedItem("i1", true, true, false, &hs[1]); ref == nil || ref.SessionID != "s-new" || msg != "" {
		t.Fatalf("active handoff: ref=%+v msg=%q", ref, msg)
	}

	// ValidateSuggestionAction & NormalizeSuggestionSendErr & MergeSortedFailed.
	empty := "  "
	if key := inboxreconcile.ValidateSuggestionAction("instruct", &empty); key != "inbox-errors.text_required" {
		t.Fatalf("expected text_required, got %q", key)
	}
	if key := inboxreconcile.ValidateSuggestionAction("unknown", nil); key != "inbox-errors.suggestion_action" {
		t.Fatalf("expected suggestion_action, got %q", key)
	}
	var rpcErr *rpc.Error
	if norm := inboxreconcile.NormalizeSuggestionSendErr(db.ErrConversationDeleted, db.ErrConversationDeleted, errors.New("no device")); !errors.As(norm, &rpcErr) || rpcErr.Code != "conversation_deleted" {
		t.Fatalf("expected conversation_deleted rpc error, got %v", norm)
	}
	merged := inboxreconcile.MergeSortedFailed([]string{"b", "a"}, map[string]bool{"c": true, "a": true})
	if !slices.Equal(merged, []string{"a", "b", "c"}) {
		t.Fatalf("unexpected merged failed: %v", merged)
	}
}
