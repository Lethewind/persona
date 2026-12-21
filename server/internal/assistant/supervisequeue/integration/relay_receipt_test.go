package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRelayTerminalInputRetiresOldHead(t *testing.T) {
	for name, err := range map[string]error{
		"old digest": logicalhistory.InputReceiptError("", db.ErrMessageIdentityReused),
		"dismissed":  logicalhistory.InputReceiptError(db.ConversationInputDismissed, nil),
		"legacy":     errors.New("message identity reused for different input"),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := newSetupTestHub(newFakeClock(time.Now()))
				hub.sessions = []proto.Session{
					{SessionID: "sender", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
					{SessionID: "target", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				}
				hub.setFail("target", err)
				first := time.Now().UTC().Add(-time.Hour)
				head := map[string]any{
					"from": "sender", "tool": "conversation_send", "text": "status check", "at": first,
					"once_id": "old", "tried_at": first, "doubted_at": first, "looks": 2,
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"target": {head}}})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				if len(savedQueueHeads(st, "target")) != 0 || hub.attemptCount("target") != 1 {
					t.Fatal("terminal receipt did not retire the head on its first retry")
				}
				checks := hub.itemCheckCount("target")
				<-time.After(time.Minute)
				refresh()
				if got := hub.deliveredTo("sender"); len(got) != 1 || !strings.Contains(got[0].Text, "status check") {
					t.Fatalf("sender notifications = %v", got)
				}
				if checks == 0 || hub.itemCheckCount("target") != checks || hub.attemptCount("target") != 1 {
					t.Fatal("expected a single reconciliation cycle and no further scans or sends")
				}
			})
		})
	}
}

func TestRelayLocalFailureBackoffAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newSetupTestStore()
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.sessions = []proto.Session{{SessionID: "chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
		fail := errors.New("temporary local failure")
		hub.setFail("chat", fail)
		first := time.Now().UTC().Add(-time.Minute)
		head := map[string]any{"from": "sender", "tool": "conversation_send", "text": "hello", "at": first, "once_id": "one"}
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"chat": {head}}})
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		for i, gap := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute} {
			<-time.After(gap - time.Second)
			svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
			synctest.Wait()
			if hub.attemptCount("chat") != i+1 {
				t.Fatalf("unexpected attempt count before retry %d", i+1)
			}
			if i == 3 {
				hub.setFail("chat", nil)
			}
			<-time.After(time.Second)
			synctest.Wait()
			if hub.attemptCount("chat") != i+2 {
				t.Fatalf("missing retry after %v", gap)
			}
		}
		if len(hub.deliveredTo("chat")) != 1 || len(savedQueueHeads(st, "chat")) != 0 {
			t.Fatal("recovery did not deliver and retire the message")
		}
	})
}

func TestMainCardAnswerTerminalReceipt(t *testing.T) {
	for name, err := range map[string]error{
		"conflict":  logicalhistory.InputReceiptError("", db.ErrMessageIdentityReused),
		"dismissed": logicalhistory.InputReceiptError(db.ConversationInputDismissed, nil),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := newSetupTestHub(newFakeClock(time.Now()))
				hub.sessions = []proto.Session{{SessionID: "chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
				hub.setFail("chat", err)
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "chat"})
				head := map[string]any{"from": "todo_1", "tool": "ask_answer", "owner": true, "text": "answer", "at": time.Now().UTC()}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"chat": {head}}})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
				synctest.Wait()
				if hub.attemptCount("chat") != 1 || len(savedQueueHeads(st, "chat")) != 0 || len(hub.pushSnapshot()) != 1 {
					t.Fatalf("attempts=%d queued=%d notices=%d", hub.attemptCount("chat"), len(savedQueueHeads(st, "chat")), len(hub.pushSnapshot()))
				}
			})
		})
	}
}

// The node accepts only a fresh manager decision. The first refusal can race a
// saved Inbox start that was missing when the manager loaded its origin book.
type originRelayHub struct {
	*setupTestHub
	store   *setupTestStore
	saved   map[string]string
	refusal error
}

func (h *originRelayHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceAssistantSend {
		var in struct {
			Origin string `json:"origin"`
			Known  bool   `json:"origin_known"`
		}
		if err := json.Unmarshal(call.Params, &in); err != nil {
			return nil, err
		}
		if h.attemptCount("chat") == 0 && h.saved != nil {
			h.store.seedSetting("assistant.origins", map[string]any{"chat": h.saved})
		}
		h.setFail("chat", h.refusal)
		if in.Known && (in.Origin == assistant.OriginInbox || h.sessions[0].Assistant && in.Origin == "") {
			h.setFail("chat", nil)
		}
	}
	return h.setupTestHub.DeviceCall(ctx, call)
}

func TestRelayAnswerOriginBackoffAndRecovery(t *testing.T) {
	const answer = "Synthetic private answer"
	for _, tc := range []struct {
		name         string
		saved        map[string]string
		legacy, late bool
	}{
		{"saved Inbox start", map[string]string{"machine_id": "server", "origin": "inbox", "by": "start"}, false, false},
		{"missing record", nil, false, false},
		{"legacy and wrong machine", map[string]string{"machine_id": "other", "origin": "inbox", "by": "start"}, true, false},
		{"late receipt and guessed origin", map[string]string{"machine_id": "server", "origin": "inbox", "by": "backfill"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := &originRelayHub{setupTestHub: newSetupTestHub(newFakeClock(time.Now())), store: st, saved: tc.saved,
					refusal: &rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Message: "Synthetic node detail",
						Data: json.RawMessage(`{"reason":"origin_attestation_unavailable","delivered":"none"}`)}}
				if tc.legacy {
					hub.refusal = &rpc.Error{Message: "manager origin attestation unavailable; resume refused"}
				}
				// An undecorated row cannot trigger the ordinary session-list backfill.
				hub.sessions = []proto.Session{{SessionID: "chat", MachineID: "server", Status: proto.StatusIdle}}
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "chat"})
				first := time.Now().UTC().Add(-time.Minute)
				head := map[string]any{"from": "todo_1", "tool": "ask_answer", "owner": true, "text": answer, "at": first, "once_id": "answer-once"}
				if tc.late {
					head["tried_at"], head["doubted_at"], head["looks"] = first, first, 2
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"chat": {head}}})
				var logs strings.Builder
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: log.New(&logs, "", 0).Printf})
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				gaps := []time.Duration{30, 60, 120, 240, 480, 960, 1800, 1800}
				if tc.saved["machine_id"] == "server" && tc.saved["by"] == "start" {
					gaps = gaps[:1]
				}
				for i, seconds := range gaps {
					checks := hub.itemCheckCount("chat")
					<-time.After(seconds*time.Second - time.Second)
					if i == len(gaps)-1 && len(gaps) > 1 && !tc.late {
						// The configured main conversation now appears in the normal origin backfill.
						hub.sessions[0].Assistant = true
					}
					refresh()
					heads := savedQueueHeads(st, "chat")
					if hub.attemptCount("chat") != i+1 || len(heads) != 1 || heads[0]["once_id"] != "answer-once" || heads[0]["text"] != answer || (heads[0]["doubted_at"] != nil) != tc.late {
						t.Fatalf("before retry %d: attempts=%d heads=%v logs=%s", i+1, hub.attemptCount("chat"), heads, logs.String())
					}
					if hub.itemCheckCount("chat") != checks || !tc.late && checks != 0 {
						t.Fatalf("unexpected transcript check during hold %d", i+1)
					}
					if i == len(gaps)-1 && tc.late {
						hub.mu.Lock()
						hub.transcript["chat"] = []proto.Item{{Kind: proto.KindText, Role: "user", TS: first, ClientMsgID: proto.SegmentOnceIDPrefix + "answer-once"}}
						hub.mu.Unlock()
					}
					<-time.After(time.Second)
					synctest.Wait()
				}
				out := logs.String()
				const reason = "reason=origin_attestation_unavailable retry_in="
				wantCapped := 0
				if len(gaps) > 1 {
					wantCapped = 2
				}
				if strings.Count(out, reason+"30s") != 1 || strings.Count(out, reason+"30m0s") != wantCapped ||
					strings.Count(out, reason) != 1+wantCapped || strings.Contains(out, "no match after") ||
					strings.Contains(out, answer) || strings.Contains(out, "Synthetic node detail") || strings.Contains(out, "resume refused") {
					t.Fatalf("unexpected diagnostics: %s", out)
				}
				want := 1
				if tc.late {
					want = 0
				}
				if hub.attemptCount("chat") != len(gaps)+want || len(hub.deliveredTo("chat")) != want ||
					len(savedQueueHeads(st, "chat")) != 0 || len(hub.pushSnapshot()) != 0 {
					t.Fatalf("delivery or retirement failed: attempts=%d logs=%s", hub.attemptCount("chat"), logs.String())
				}
			})
		})
	}
}
