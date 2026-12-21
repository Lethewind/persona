package integration_test

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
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
