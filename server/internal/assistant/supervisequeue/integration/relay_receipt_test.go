package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync/atomic"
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
	t       *testing.T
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
		if in.Known && !h.sessions[0].Assistant && in.Origin != assistant.OriginInbox {
			h.t.Errorf("unexpected attestation before backfill: %q", in.Origin)
		}
		if in.Known && (in.Origin == assistant.OriginInbox || h.sessions[0].Assistant && in.Origin == "") {
			h.setFail("chat", nil)
		}
	}
	return h.setupTestHub.DeviceCall(ctx, call)
}

type originRelayDevices struct{ autoReviewDevices }

func (originRelayDevices) Canonical(id string) string {
	if id == "old-server" {
		return "server"
	}
	return id
}

func TestRelayAnswerOriginBackoffAndRecovery(t *testing.T) {
	const answer = "Synthetic private answer"
	for _, tc := range []struct {
		name                       string
		saved                      map[string]string
		recoverStart, legacy, late bool
	}{
		{name: "saved Inbox start", saved: map[string]string{"machine_id": "server", "origin": "inbox", "by": "start"}, recoverStart: true},
		{name: "unrestricted Inbox start", saved: map[string]string{"machine_id": "", "origin": "inbox", "by": "start"}, recoverStart: true},
		{name: "aliased Inbox start", saved: map[string]string{"machine_id": "old-server", "origin": "inbox", "by": "start"}, recoverStart: true},
		{name: "missing record"},
		{name: "malformed start", saved: map[string]string{"origin": "inbox", "by": "start", "at": "invalid"}},
		{name: "ordinary start", saved: map[string]string{"origin": "user", "by": "start"}},
		{name: "legacy and wrong machine", saved: map[string]string{"machine_id": "other", "origin": "inbox", "by": "start"}, legacy: true},
		{name: "late receipt and guessed origin", saved: map[string]string{"machine_id": "server", "origin": "inbox", "by": "backfill"}, late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := &originRelayHub{t: t, setupTestHub: newSetupTestHub(newFakeClock(time.Now())), store: st, saved: tc.saved,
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
				opts := assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: log.New(&logs, "", 0).Printf}
				if tc.saved["machine_id"] == "old-server" {
					devices := &autoReviewHub{sessions: map[string][]proto.Session{"server": hub.sessions}}
					opts.Devices = originRelayDevices{autoReviewDevices{hub: devices}}
				}
				svc := assistant.New(opts)
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				gaps := []time.Duration{30, 60, 120, 240, 480, 960, 1800, 1800}
				if tc.recoverStart {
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

type originReadStore struct {
	*setupTestStore
	reads atomic.Int32
}

func (s *originReadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == "assistant.origins" {
		s.reads.Add(1)
	}
	return s.setupTestStore.Setting(ctx, key, out)
}

func TestRelayOriginRefusalAfterLocalFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		saved map[string]string
	}{
		{"saved start", map[string]string{"machine_id": "server", "origin": "inbox", "by": "start"}},
		{"missing start", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := &originReadStore{setupTestStore: newSetupTestStore()}
				hub := &originRelayHub{t: t, setupTestHub: newSetupTestHub(newFakeClock(time.Now())), store: st.setupTestStore,
					saved: tc.saved, refusal: errors.New("temporary local failure")}
				hub.sessions = []proto.Session{{SessionID: "chat", MachineID: "server", Status: proto.StatusIdle}}
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "chat"})
				queue := []map[string]any{{"from": "sender", "tool": "ask_answer", "owner": true, "text": "first", "at": time.Now(), "once_id": "first"}}
				if tc.saved == nil {
					queue = append(queue, map[string]any{"from": "sender", "tool": "ask_answer", "owner": true, "text": "second",
						"at": time.Now(), "once_id": "second", "due": time.Now().Add(4 * time.Minute)})
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"chat": queue}})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				initial := st.reads.Load()
				hub.refusal = &rpc.Error{Message: assistantwire.OriginUnavailableMessage}
				for i, gap := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute} {
					<-time.After(gap - time.Second)
					refresh()
					if hub.attemptCount("chat") != i+1 || len(hub.deliveredTo("chat")) != 0 {
						t.Fatalf("early retry or delivery before gap %v", gap)
					}
					<-time.After(time.Second)
					synctest.Wait()
					if hub.attemptCount("chat") != i+2 || st.reads.Load() != initial+1 {
						t.Fatalf("after gap %v: attempts=%d origin rechecks=%d", gap, hub.attemptCount("chat"), st.reads.Load()-initial)
					}
					if tc.saved != nil && i == 1 {
						if len(hub.deliveredTo("chat")) != 1 || len(savedQueueHeads(st.setupTestStore, "chat")) != 0 {
							t.Fatal("recovered message was not delivered and retired")
						}
						return
					}
				}
				if len(hub.deliveredTo("chat")) != 0 || len(savedQueueHeads(st.setupTestStore, "chat")) != 2 {
					t.Fatal("missing origin must keep both messages queued")
				}
				// A different head gets its own check during the first message's four-minute hold.
				<-time.After(30 * time.Second)
				refresh()
				attempts := hub.attemptsFor("chat")
				if len(attempts) != 5 || attempts[4].OnceID != "second" || st.reads.Load() != initial+2 {
					t.Fatalf("new head: attempts=%v origin rechecks=%d", attempts, st.reads.Load()-initial)
				}
			})
		})
	}
}
