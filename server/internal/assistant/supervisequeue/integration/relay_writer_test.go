package integration_test

import (
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRelayCodexWriterBackoff(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  *rpc.Error
		late bool
	}{
		{"released writer", &rpc.Error{Code: assistantwire.CodeCodexWriterBusy, Message: "writer busy", Data: json.RawMessage(`{"delivered":"none"}`)}, false},
		{"late receipt", &rpc.Error{Code: assistantwire.CodeCodexWriterBusy, Message: "writer busy", Data: json.RawMessage(`{"delivered":"none"}`)}, true},
		{"legacy refusal after uncertain send", &rpc.Error{Code: "internal", Message: "codex: thread example already has an active writer (-32600)"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const conv, once = "chat", "queued-message"
				st := newSetupTestStore()
				hub := newSetupTestHub(newFakeClock(time.Now()))
				hub.sessions = []proto.Session{{SessionID: conv, MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
				hub.setFail(conv, tc.err)
				first := time.Now().UTC().Add(-time.Minute)
				head := map[string]any{"from": "sender", "tool": "conversation_send", "text": "Status?", "at": first, "once_id": once}
				if tc.late {
					head["tried_at"], head["doubted_at"], head["looks"] = first, first, 2
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{conv: {head}}})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				for i, gap := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute} {
					<-time.After(gap - time.Second)
					refresh()
					if got := hub.attemptCount(conv); got != i+1 {
						t.Fatalf("before retry %d (%v gap): got %d attempts, want %d", i+1, gap, got, i+1)
					}
					heads := savedQueueHeads(st, conv)
					if len(heads) != 1 || heads[0]["once_id"] != once || (heads[0]["doubted_at"] != nil) != tc.late {
						t.Fatalf("after %d attempts, writer refusal changed delivery identity or prior doubt: %v", i+1, heads)
					}
					<-time.After(time.Second)
					synctest.Wait()
					if got := hub.attemptCount(conv); got != i+2 {
						t.Fatalf("retry timer after %v: got %d attempts, want %d", gap, got, i+2)
					}
				}
				if len(hub.pushSnapshot()) != 0 || len(hub.deliveredTo(conv)) != 0 {
					t.Fatal("writer conflict triggered a setup notice or a delivery")
				}
				hub.setFail(conv, nil)
				want := 1
				if tc.late {
					// A later refusal cannot disprove delivery of the earlier attempt.
					hub.mu.Lock()
					hub.transcript[conv] = []proto.Item{{Kind: proto.KindText, Role: "user", TS: first, ClientMsgID: proto.SegmentOnceIDPrefix + once}}
					hub.mu.Unlock()
					want = 0
				}
				<-time.After(5 * time.Minute)
				synctest.Wait()
				if got := len(hub.deliveredTo(conv)); got != want || len(savedQueueHeads(st, conv)) != 0 {
					t.Fatalf("after recovery: delivered %d, want %d and an empty queue", got, want)
				}
				for _, attempt := range hub.attemptsFor(conv) {
					if attempt.OnceID != once {
						t.Fatalf("delivery identity changed to %q", attempt.OnceID)
					}
				}
			})
		})
	}
}

func TestRelayCodexWriterBackoffIsPerConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newSetupTestStore()
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.sessions = []proto.Session{
			{SessionID: "sender", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
			{SessionID: "busy", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			{SessionID: "free", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		}
		hub.setFail("busy", &rpc.Error{Code: assistantwire.CodeCodexWriterBusy, Message: "writer busy", Data: json.RawMessage(`{"delivered":"none"}`)})
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		send := func(args string) {
			t.Helper()
			res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "sender", Name: "conversation_send", Arguments: json.RawMessage(args)})
			if res.IsError {
				t.Fatal(toolResultText(res))
			}
			synctest.Wait()
		}
		send(`{"id":"busy","text":"First"}`)
		send(`{"id":"busy","text":"Second"}`)
		send(`{"id":"free","text":"Independent"}`)
		if attempts, queued, delivered := hub.attemptCount("busy"), len(savedQueueHeads(st, "busy")), len(hub.deliveredTo("free")); attempts != 1 || queued != 2 || delivered != 1 {
			t.Fatalf("busy attempts=%d queued=%d, free deliveries=%d, want 1, 2, 1", attempts, queued, delivered)
		}
		// The direct refusal already counts. Only one queued attempt is due in the first minute.
		<-time.After(time.Minute)
		synctest.Wait()
		if got := hub.attemptCount("busy"); got != 2 {
			t.Fatalf("attempts in the first minute = %d, want 2 including the direct send", got)
		}
	})
}
