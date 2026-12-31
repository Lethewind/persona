//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"strings"
	"testing"
	"time"
)

func newMemConvSwitchTerminalStore(base *memStore) *memConvSwitchTerminalStore {
	return &memConvSwitchTerminalStore{
		memLogicalStore: &memLogicalStore{Store: base, convs: map[[2]string]*db.LogicalConversation{}},
		switches:        map[string]*db.ConversationSwitch{},
		handoffs:        map[string]json.RawMessage{},
		claimed:         map[string]bool{},
		pendingInput:    map[[2]string]*db.ConversationInput{},
		unresolved:      map[[2]string]*db.ConversationInput{},
		feedByID:        map[string]db.FeedRow{},
		feed:            map[string][]db.FeedRow{},
	}
}

func newConvSwitchTerminalFixture(t *testing.T) (*Service, *fakeHub, *memConvSwitchTerminalStore) {
	t.Helper()
	st := newMemConvSwitchTerminalStore(&memStore{})
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: func(string, ...any) {}}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat" })
	oldModel := "old-model"
	f.mu.Lock()
	for _, id := range []string{"main-chat", "fresh-chat", "busy-chat"} {
		f.known[id] = true
	}
	f.sessions["server"] = []proto.Session{
		{SessionID: "main-chat", MachineID: "server", Assistant: true, Title: "Main", Agent: "claude", Launcher: "sub", Model: oldModel, RequestedModel: &oldModel, Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100},
		{SessionID: "fresh-chat", MachineID: "server", Assistant: true, Title: "Fresh Chat", Agent: "claude", Launcher: "sub", Model: oldModel, RequestedModel: &oldModel, Effort: "high", Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100},
		{SessionID: "busy-chat", MachineID: "server", Assistant: true, Title: "Busy Chat", Agent: "claude", Launcher: "sub", Model: oldModel, RequestedModel: &oldModel, Effort: "medium", Status: proto.StatusWorking, State: proto.StateWorking, Rev: 100},
	}
	f.mu.Unlock()
	putLaunchers(t, s,
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "sub", Agent: "claude", BaseURL: "https://provider.example", Model: "old-model", Models: []proto.ProviderModel{{ID: "old-model"}, {ID: "new-model"}}}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "fallback", Agent: "codex", BaseURL: "https://provider.example", Model: "codex-model", Models: []proto.ProviderModel{{ID: "codex-model"}}}},
	)
	f.answerNode("assistant.segment.check", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		engine := "codex"
		if p["launcher"] == "sub" || p["launcher"] == "claude" {
			engine = "claude"
		}
		return devicewire.SegmentTarget{Registered: true, Engine: engine, SupervisionPolicy: true, Prepare: true}, nil
	})
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		toSeq := 1
		return historyPage{History: "gen-1", ToSeq: &toSeq}, nil
	})
	f.answerNode(DeviceSessionModes, func(string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	f.answerNode(DeviceSessionSwitch, func(string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	f.answerNode("assistant.segment.restore", func(string, json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, nil
	})
	return s, f, st
}

type convSwitchTerminalDecodedItem struct {
	ConversationID string `json:"conversation_id"`
	OperationID    string `json:"operation_id"`
	Outcome        string `json:"outcome"`
	Phase          string `json:"phase"`
	Reason         string `json:"reason"`
	Code           string `json:"code"`
	Level          string `json:"level"`
}

type convSwitchTerminalDecodedReport struct {
	BatchID   string                          `json:"batch_id"`
	Preview   bool                            `json:"preview"`
	RestoreOf string                          `json:"restore_of"`
	Settled   *bool                           `json:"settled"`
	Note      string                          `json:"note"`
	Items     []convSwitchTerminalDecodedItem `json:"items"`
}

func decodeConvSwitchTerminalReport(t *testing.T, raw string) convSwitchTerminalDecodedReport {
	t.Helper()
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		t.Fatalf("expected valid JSON object without non-JSON prefix, got: %q", raw)
	}
	var report convSwitchTerminalDecodedReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatalf("unmarshal report %q: %v", raw, err)
	}
	if report.Settled == nil {
		t.Fatalf("report must include explicit settled field: %s", raw)
	}
	// Verify backward compatibility with existing JSON unmarshal structs lacking phase/settled/note.
	var legacy conversationSwitchTestReport
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		t.Fatalf("legacy unmarshal failed on %q: %v", raw, err)
	}
	return report
}

func TestConversationSwitchReportPhaseSettledAndJSONValidity(t *testing.T) {
	ctx := outboundonce.WithOwnerConfirmed(context.Background())

	t.Run("preview reports settled=false for actionable items and omits phase", func(t *testing.T) {
		s, _, _ := newConvSwitchTerminalFixture(t)
		code, raw := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversation-switches", "",
			`{"conversation_ids":["fresh-chat","busy-chat"],"launcher":"fallback","model":"codex-model","preview":true}`)
		if code != http.StatusOK {
			t.Fatalf("preview HTTP status %d: %s", code, raw)
		}
		report := decodeConvSwitchTerminalReport(t, string(raw))
		if !report.Preview || *report.Settled || report.Note != "" {
			t.Fatalf("unexpected preview envelope: %+v", report)
		}
		for _, item := range report.Items {
			if item.Phase != "" {
				t.Fatalf("preview item must omit phase, got %+v", item)
			}
		}
	})

	t.Run("synchronous in-place switch returns settled=true and phase=accepted", func(t *testing.T) {
		s, _, _ := newConvSwitchTerminalFixture(t)
		text, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"conversation_ids":["fresh-chat"],"launcher":"sub","model":"new-model","effort":"high"}`))
		if err != nil {
			t.Fatalf("in-place conversations_switch: %v", err)
		}
		report := decodeConvSwitchTerminalReport(t, text)
		if !*report.Settled || report.BatchID == "" || report.Note == "" {
			t.Fatalf("in-place report must be settled with note: %+v", report)
		}
		if len(report.Items) != 1 || report.Items[0].Outcome != convswitch.Switched || report.Items[0].Phase != "accepted" || report.Items[0].Level != string(proto.SwitchLive) {
			t.Fatalf("expected an accepted live switch: %+v", report.Items)
		}
	})

	t.Run("async handoff projects phase transitions and settled flag across polls", func(t *testing.T) {
		s, _, st := newConvSwitchTerminalFixture(t)
		text, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"conversation_ids":["fresh-chat","busy-chat"],"launcher":"fallback","model":"codex-model"}`))
		if err != nil {
			t.Fatalf("handoff conversations_switch: %v", err)
		}
		started := decodeConvSwitchTerminalReport(t, text)
		if *started.Settled || started.BatchID == "" || !strings.Contains(started.Note, started.BatchID) {
			t.Fatalf("initial async handoff must be unsettled with batch_id polling note: %+v", started)
		}
		itemByID := func(r convSwitchTerminalDecodedReport, id string) convSwitchTerminalDecodedItem {
			for _, it := range r.Items {
				if it.ConversationID == id {
					return it
				}
			}
			t.Fatalf("missing item %s in %+v", id, r)
			return convSwitchTerminalDecodedItem{}
		}
		fresh := itemByID(started, "fresh-chat")
		busy := itemByID(started, "busy-chat")
		if fresh.Outcome != convswitch.Switching || fresh.Phase != "preparing" || fresh.OperationID == "" {
			t.Fatalf("fresh-chat initial state: %+v", fresh)
		}
		if busy.Outcome != convswitch.Queued || busy.Phase != "" {
			t.Fatalf("busy-chat initial queued state must omit phase: %+v", busy)
		}

		for _, phase := range []string{"prepared", "in_doubt", "active"} {
			st.setSwitchPhase("server", "fresh-chat", fresh.OperationID, phase, "")
			pollText, pollErr := s.runTool(ctx, "server", "main-chat", "conversations_switch",
				json.RawMessage(`{"batch_id":"`+started.BatchID+`"}`))
			if pollErr != nil {
				t.Fatalf("poll phase %s: %v", phase, pollErr)
			}
			polled := decodeConvSwitchTerminalReport(t, pollText)
			if *polled.Settled {
				t.Fatalf("phase %s must keep settled=false: %+v", phase, polled)
			}
			gotFresh := itemByID(polled, "fresh-chat")
			if gotFresh.Outcome != convswitch.Switching || gotFresh.Phase != phase {
				t.Fatalf("expected switching/%s, got %+v", phase, gotFresh)
			}
		}

		// Accepting fresh-chat while busy-chat is still queued keeps report unsettled.
		st.acceptIdle = true
		pollText, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"batch_id":"`+started.BatchID+`"}`))
		if err != nil {
			t.Fatalf("poll accepted: %v", err)
		}
		partial := decodeConvSwitchTerminalReport(t, pollText)
		if *partial.Settled {
			t.Fatalf("batch with queued item must remain settled=false: %+v", partial)
		}
		if gotFresh := itemByID(partial, "fresh-chat"); gotFresh.Outcome != convswitch.Switched || gotFresh.Phase != "accepted" {
			t.Fatalf("fresh-chat after idle accept: %+v", gotFresh)
		}

		// Rejecting busy-chat settles the batch with phase=rejected and reason.
		st.setSwitchPhase("server", "busy-chat", busy.OperationID, "rejected", "preparation refused")
		finalText, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"batch_id":"`+started.BatchID+`"}`))
		if err != nil {
			t.Fatalf("poll final: %v", err)
		}
		final := decodeConvSwitchTerminalReport(t, finalText)
		if !*final.Settled || !strings.Contains(final.Note, "partial") {
			t.Fatalf("settled partial batch: %+v", final)
		}
		gotBusy := itemByID(final, "busy-chat")
		if gotBusy.Outcome != convswitch.Refused || gotBusy.Phase != "rejected" || gotBusy.Reason != "preparation refused" {
			t.Fatalf("busy-chat rejected terminal state: %+v", gotBusy)
		}
	})

	t.Run("all-refused non-preview execution reports settled=true and phase=rejected", func(t *testing.T) {
		s, f, _ := newConvSwitchTerminalFixture(t)
		f.setSessions("server", proto.Session{SessionID: "busy-chat", MachineID: "server", Assistant: true, Status: proto.StatusBlocked})
		text, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"conversation_ids":["busy-chat"],"launcher":"sub","model":"old-model","effort":"medium","fresh_segment":true}`))
		if err != nil {
			t.Fatalf("busy fresh_segment: %v", err)
		}
		report := decodeConvSwitchTerminalReport(t, text)
		if !*report.Settled || report.BatchID != "" || len(report.Items) != 1 {
			t.Fatalf("all-refused report: %+v", report)
		}
		if report.Items[0].Outcome != convswitch.Refused || report.Items[0].Phase != "rejected" || report.Items[0].Code != convswitch.ReasonBlocked {
			t.Fatalf("refused item: %+v", report.Items[0])
		}
	})

	t.Run("legacy persisted batch without phase projects terminal phase on read", func(t *testing.T) {
		s, _, st := newConvSwitchTerminalFixture(t)
		state := map[string]any{"batches": []any{map[string]any{
			"id": "legacy-batch", "created_at": time.Now().UTC(),
			"items": []any{map[string]any{"machine": "server", "conversation_id": "fresh-chat", "outcome": "switched"}},
		}}}
		if err := st.PutSetting(context.Background(), convswitch.SwitchesKey, state); err != nil {
			t.Fatal(err)
		}
		code, raw := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversation-switches/legacy-batch", "", "")
		if code != http.StatusOK {
			t.Fatalf("HTTP status %d: %s", code, raw)
		}
		report := decodeConvSwitchTerminalReport(t, string(raw))
		if !*report.Settled || len(report.Items) != 1 || report.Items[0].Phase != "accepted" {
			t.Fatalf("legacy batch report: %+v", report)
		}
	})
}

func TestLogicalSwitchNonTimeoutRejectedNoticesAreIdempotent(t *testing.T) {
	setupPreparing := func(t *testing.T, opID string, clear bool) (*Service, *fakeHub, *memConvSwitchTerminalStore, *db.LogicalConversation) {
		t.Helper()
		s, f, st := newConvSwitchTerminalFixture(t)
		request := convswitch.LogicalSwitchRequest{
			OperationID:   opID,
			ExpectedEpoch: 1,
			MachineID:     "server",
			Launcher:      "fallback",
			Model:         "codex-model",
		}
		reqPayload, _ := json.Marshal(request)
		if clear {
			reqPayload, _ = json.Marshal(directionClearOperation{Clear: &directionClearIntent{Target: request}})
		}
		op := &db.ConversationSwitch{
			OperationID:   opID,
			ExpectedEpoch: 1,
			SourceSegment: "seg-1",
			Request:       reqPayload,
			Phase:         "preparing",
			CreatedAt:     time.Now().UTC(),
		}
		c := &db.LogicalConversation{
			MachineID: "server",
			SessionID: "fresh-chat",
			Epoch:     1,
			Segments:  []logwire.Segment{reloadSegment("seg-1", 1, "fresh-chat", "claude", "sub", "active")},
			Switch:    op,
		}
		st.convs[[2]string{"server", "fresh-chat"}] = c
		st.switches[opID] = op
		st.handoffs[opID] = json.RawMessage(`{"summary":"existing handoff"}`)
		return s, f, st, c
	}

	t.Run("line 814 supervision policy error posts idempotent rejected notice", func(t *testing.T) {
		s, _, st, c := setupPreparing(t, "op-policy-err", false)
		setSettings(t, s, func(cfg *Settings) { cfg.Leaders = []string{"fresh-chat"} })
		base := st.Store.(*memStore)
		base.FailKey(guestsKey, errors.New("guest registry unavailable"))
		err := s.logicalHistory().AdvanceLogicalSwitch(context.Background(), st, c, nil)
		if err == nil || !strings.Contains(err.Error(), "guest registry unavailable") {
			t.Fatalf("expected supervisionInstructions policy error, got %v", err)
		}
		if op := st.switches["op-policy-err"]; op.Phase != "rejected" || op.Error != "preparation unavailable" {
			t.Fatalf("unexpected switch state: %+v", op)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") || !strings.Contains(notices[0], "preparation unavailable") {
				t.Fatalf("%s expected 1 rejected notice, got %q", conv, notices)
			}
		}
		s.logicalHistory().LogicalSwitchRejectedNotice(context.Background(), c, st.switches["op-policy-err"], "preparation unavailable")
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 1 {
				t.Fatalf("%s duplicate rejected notice written: %q", conv, got)
			}
		}
	})

	t.Run("line 839 prepareSpace error posts idempotent rejected notice", func(t *testing.T) {
		s, f, st, c := setupPreparing(t, "op-space-err", false)
		f.mu.Lock()
		for i := range f.sessions["server"] {
			if f.sessions["server"][i].SessionID == "fresh-chat" {
				f.sessions["server"][i].Space = "unknown-space"
			}
		}
		f.mu.Unlock()
		err := s.logicalHistory().AdvanceLogicalSwitch(context.Background(), st, c, nil)
		if err == nil || !strings.Contains(err.Error(), "has no directory") {
			t.Fatalf("expected prepareSpace error, got %v", err)
		}
		if op := st.switches["op-space-err"]; op.Phase != "rejected" || op.Error != "preparation unavailable" {
			t.Fatalf("unexpected switch state: %+v", op)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") || !strings.Contains(notices[0], "preparation unavailable") {
				t.Fatalf("%s expected 1 rejected notice, got %q", conv, notices)
			}
		}
		// Re-calling logicalSwitchRejectedNotice must stay idempotent via appendFeedOnce.
		s.logicalHistory().LogicalSwitchRejectedNotice(context.Background(), c, st.switches["op-space-err"], "preparation unavailable")
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 1 {
				t.Fatalf("%s duplicate rejected notice written: %q", conv, got)
			}
		}
	})

	t.Run("line 861 deterministic prepare refusal posts idempotent rejected notice", func(t *testing.T) {
		s, f, st, c := setupPreparing(t, "op-prepare-refused", false)
		f.setSessions("server", proto.Session{SessionID: c.SessionID, MachineID: "server", Assistant: true, LogicalPlaceholder: true})
		s.titleSet("server", c.SessionID, "Saved title", "user")
		f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
			return nil, apierr.ErrOffline
		})
		mustDo(t, s.logicalHistory().AdvanceLogicalSwitch(t.Context(), st, c, nil))
		if op := st.switches["op-prepare-refused"]; op.Phase != "rejected" || op.Error != "preparation refused" {
			t.Fatalf("unexpected switch state: %+v", op)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "Saved title") || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") || !strings.Contains(notices[0], "preparation refused") {
				t.Fatalf("%s expected 1 rejected notice, got %q", conv, notices)
			}
		}
		// Idempotency check.
		s.logicalHistory().LogicalSwitchRejectedNotice(context.Background(), c, st.switches["op-prepare-refused"], "preparation refused")
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 1 {
				t.Fatalf("%s duplicate rejected notice: %q", conv, got)
			}
		}
	})

	t.Run("failed ResolveConversationPreparation does not emit spurious notice", func(t *testing.T) {
		s, f, st, c := setupPreparing(t, "op-epoch-lost", false)
		st.resolvePrepErr = db.ErrConversationEpoch
		f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
			return nil, apierr.ErrOffline
		})
		if err := s.logicalHistory().AdvanceLogicalSwitch(context.Background(), st, c, nil); !errors.Is(err, db.ErrConversationEpoch) {
			t.Fatalf("expected ErrConversationEpoch, got %v", err)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 0 {
				t.Fatalf("%s must not emit notice when ResolveConversationPreparation fails: %q", conv, got)
			}
		}
	})

	t.Run("direction clear rejection does not emit launcher-switch notice", func(t *testing.T) {
		s, f, st, c := setupPreparing(t, "op-clear-refused", true)
		clear := logicalhistory.ClearIntent(c.Switch)
		f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
			return nil, apierr.ErrOffline
		})
		if err := s.logicalHistory().AdvanceLogicalSwitch(context.Background(), st, c, clear); err != nil {
			t.Fatalf("direction clear prepare refusal: %v", err)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 0 {
				t.Fatalf("%s direction clear must not emit launcher-switch notice: %q", conv, got)
			}
		}
	})

	t.Run("line 1267 terminal first-turn rejection posts idempotent notice naming source launcher", func(t *testing.T) {
		s, f, st, _ := setupPreparing(t, "op-first-turn-rejected", false)
		reqPayload, _ := json.Marshal(convswitch.LogicalSwitchRequest{
			OperationID:   "op-first-turn-rejected",
			ExpectedEpoch: 1,
			MachineID:     "server",
			Launcher:      "fallback",
			Model:         "codex-model",
		})
		op := &db.ConversationSwitch{
			OperationID:   "op-first-turn-rejected",
			ExpectedEpoch: 1,
			SourceSegment: "seg-1",
			TargetSegment: "seg-2",
			Request:       reqPayload,
			Phase:         "active",
		}
		c := &db.LogicalConversation{
			MachineID: "server",
			SessionID: "fresh-chat",
			Epoch:     2,
			Segments: []logwire.Segment{
				reloadSegment("seg-1", 1, "fresh-chat", "claude", "sub", "retired"),
				reloadSegment("seg-2", 2, "prepared-chat-1", "codex", "fallback", "active"),
			},
			Switch: op,
		}
		st.convs[[2]string{"server", "fresh-chat"}] = c
		st.switches["op-first-turn-rejected"] = op
		st.handoffs["op-first-turn-rejected"] = json.RawMessage(`{"summary":"handoff"}`)
		payload, _ := json.Marshal(logicalInput{
			Method: DeviceSessionSend,
			Params: map[string]any{"session_id": "fresh-chat", "text": "hello", "client_msg_id": "msg-1"},
		})
		st.pendingInput[[2]string{"server", "fresh-chat"}] = &db.ConversationInput{
			ClientMsgID: "msg-1",
			Epoch:       2,
			Payload:     payload,
		}
		f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) {
			return nil, apierr.ErrOffline
		})
		// Pass a snapshot copy, matching what db.DB.LogicalConversation returns.
		snap, err := st.LogicalConversation(context.Background(), "server", "fresh-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.logicalHistory().DrainLogicalInput(context.Background(), st, snap); !errors.Is(err, apierr.ErrOffline) {
			t.Fatalf("expected ErrOffline from first-turn send, got %v", err)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") {
				t.Fatalf("%s expected 1 first-turn rejected notice naming source & target, got %q", conv, notices)
			}
		}
		s.logicalHistory().LogicalSwitchRejectedNotice(context.Background(), c, op, "retry")
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 1 {
				t.Fatalf("%s duplicate notice after retry: %q", conv, got)
			}
		}
	})

	t.Run("reconcileLogicalInput rejected receipt posts idempotent notice", func(t *testing.T) {
		s, f, st, _ := setupPreparing(t, "op-receipt-rejected", false)
		reqPayload, _ := json.Marshal(convswitch.LogicalSwitchRequest{
			OperationID:   "op-receipt-rejected",
			ExpectedEpoch: 1,
			MachineID:     "server",
			Launcher:      "fallback",
			Model:         "codex-model",
		})
		op := &db.ConversationSwitch{
			OperationID:   "op-receipt-rejected",
			ExpectedEpoch: 1,
			SourceSegment: "seg-1",
			TargetSegment: "seg-2",
			Request:       reqPayload,
			Phase:         "active",
		}
		active := reloadSegment("seg-2", 2, "prepared-chat-1", "codex", "fallback", "active")
		c := &db.LogicalConversation{
			MachineID: "server",
			SessionID: "fresh-chat",
			Epoch:     2,
			Segments: []logwire.Segment{
				reloadSegment("seg-1", 1, "fresh-chat", "claude", "sub", "retired"),
				active,
			},
			Switch: op,
		}
		st.convs[[2]string{"server", "fresh-chat"}] = c
		st.switches["op-receipt-rejected"] = op
		f.answerNode("assistant.segment.input", func(string, json.RawMessage) (any, error) {
			return map[string]bool{"rejected": true}, nil
		})
		in := db.ConversationInput{
			ClientMsgID:     "msg-in-doubt",
			Epoch:           2,
			State:           "in_doubt",
			DispatchEpoch:   2,
			DispatchSegment: "seg-2",
			DispatchMachine: "server",
			DispatchSession: "prepared-chat-1",
		}
		snap, err := st.LogicalConversation(context.Background(), "server", "fresh-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.logicalHistory().ReconcileLogicalInput(context.Background(), st, snap, active, in); err != nil {
			t.Fatalf("reconcileLogicalInput: %v", err)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") {
				t.Fatalf("%s expected 1 receipt-rejected notice, got %q", conv, notices)
			}
		}
	})
}
