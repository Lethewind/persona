//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// switchRace is how a logical store's epoch lock loses to a switch: races times, the switch activates (the epoch
// moves on) between a send's read and its lock; busy, the switch holds the lock for every send.
type switchRace struct {
	races int
	busy  bool
	locks int
}

func switchRaceFixture(t *testing.T, op *db.ConversationSwitch) (*Service, *fakeHub, *switchRace) {
	t.Helper()
	seg := placeholderSegment("seg-1", 1, "server", "switch-chat", "codex", "active")
	seg.Launcher, seg.SourceHistory = "fake-source", "h-switch-1"
	st := newLogicalHistoryMemStore(db.LogicalConversation{
		MachineID: "server", SessionID: "switch-chat", Epoch: 1, History: "logical-switch", Revision: 1,
		Segments: []logwire.Segment{seg}, Switch: op,
	})
	race := &switchRace{}
	st.epochRace = func() error {
		st.lmu.Lock()
		defer st.lmu.Unlock()
		race.locks++
		if race.busy {
			return db.ErrConversationSwitchBusy
		}
		if race.races > 0 {
			race.races--
			st.logical[0].Epoch++
			return db.ErrConversationEpoch
		}
		return nil
	}
	s, f := newQuietServiceOn(t, st)
	f.mu.Lock()
	f.known["switch-chat"] = true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "switch-chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 1})
	f.answerNode("assistant.segment.restore", func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	return s, f, race
}

func switchRaceSend(t *testing.T, s *Service) (json.RawMessage, error) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"session_id": "switch-chat", "text": "fake owner message", "client_msg_id": "fake-client-1"})
	out, handled, err := s.logicalCall(context.Background(), "server", DeviceAssistantSend, raw)
	if !handled {
		t.Fatal("the logical conversation did not take the send")
	}
	return out, err
}

// A switch that activates between a send's read and its lock does not refuse the owner's message (the 409 a switch
// used to cause): it goes once more at the conversation's new epoch.
func TestLogicalSendRetriesOnceWhenASwitchActivatesUnderIt(t *testing.T) {
	s, f, st := switchRaceFixture(t, nil)
	st.races = 1
	if _, err := switchRaceSend(t, s); err != nil {
		t.Fatalf("a send that met an activation was refused: %v", err)
	}
	if st.locks != 2 {
		t.Fatalf("locks = %d, want the first and one retry", st.locks)
	}
	sent := false
	f.mu.Lock()
	calls := append([]DeviceCall(nil), f.calls...)
	f.mu.Unlock()
	for _, call := range calls {
		sent = sent || call.Method == DeviceAssistantSend && strings.Contains(string(call.Params), "fake owner message")
	}
	if !sent {
		t.Fatal("the retried send never reached the conversation")
	}
	// It retries once only: an epoch that keeps moving is refused, as before.
	st.races = 2
	if _, err := switchRaceSend(t, s); err == nil {
		t.Fatal("a send whose epoch kept moving went through")
	}
}

// A send refused because the conversation's switch held it is a busy refusal (409, kept by the hub), says that the
// conversation is switching, carries a reason and is retryable: never a bare refusal the sender cannot read.
func TestLogicalSendRefusedDuringASwitchSaysSo(t *testing.T) {
	s, _, st := switchRaceFixture(t, &db.ConversationSwitch{OperationID: "fake-op", ExpectedEpoch: 1, Phase: "preparing"})
	st.busy = true
	_, err := switchRaceSend(t, s)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeConversationBusy {
		t.Fatalf("refusal = %v, want code busy", err)
	}
	var data map[string]any
	if json.Unmarshal(re.Data, &data) != nil || data["delivered"] != "none" || data["reason"] != logicalSwitchingReason || data["retryable"] != true {
		t.Fatalf("refusal data = %s", re.Data)
	}
	if re.Message != i18n.T(i18n.From(context.Background()), "assistant-conversation_segments.switching") || re.Message == "assistant-conversation_segments.switching" {
		t.Fatalf("refusal message = %q", re.Message)
	}
	w := httptest.NewRecorder()
	apierr.Call(w, err)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}
	var body map[string]any
	if json.Unmarshal(w.Body.Bytes(), &body) != nil || body["code"] != "busy" || body["reason"] != logicalSwitchingReason || body["retryable"] != true || body["delivered"] != "none" || body["error"] == "" {
		t.Fatalf("409 body = %s", w.Body.Bytes())
	}

	// The hub keeps such a refused owner message; its bubble says the conversation is switching.
	kept, err := s.keptMessages().KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "switch-chat", Code: assistantwire.CodeConversationBusy, Human: true,
		Params: map[string]any{"client_msg_id": "fake-client-1", "text": "fake owner message"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := i18n.T(s.appLang(context.Background(), ""), "assistant-undelivered.switch_pending"); kept.Error != want {
		t.Fatalf("kept message says %q, want %q", kept.Error, want)
	}

	// Without a switch, the same lock failure stays the ordinary busy refusal.
	s2, _, st2 := switchRaceFixture(t, nil)
	st2.busy = true
	_, err = switchRaceSend(t, s2)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeConversationBusy || strings.Contains(string(re.Data), logicalSwitchingReason) {
		t.Fatalf("plain busy refusal = %v %s", err, re.Data)
	}
}

// The deterministic clock and fixed switch start shared by the progress-contract tests: the switch began one minute
// before the refusal, so its five-minute preparation deadline is four minutes away.
var (
	switchRefusalCreatedAt = time.Date(2026, 12, 2, 6, 31, 0, 0, time.UTC)
	switchRefusalNow       = switchRefusalCreatedAt.Add(time.Minute)
)

func pinSwitchRefusalClock(t *testing.T) {
	t.Helper()
	pinSwitchRefusalClockAt(t, switchRefusalNow)
}

func pinSwitchRefusalClockAt(t *testing.T, now time.Time) {
	t.Helper()
	old := logicalSwitchRefusalNow
	logicalSwitchRefusalNow = func() time.Time { return now }
	t.Cleanup(func() { logicalSwitchRefusalNow = old })
}

func assertSwitchingRefusalShape(t *testing.T, err error) *rpc.Error {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeConversationBusy {
		t.Fatalf("refusal = %v, want code busy", err)
	}
	if want := i18n.T(i18n.From(context.Background()), "assistant-conversation_segments.switching"); re.Message != want || re.Message == "assistant-conversation_segments.switching" {
		t.Fatalf("refusal message = %q, want %q", re.Message, want)
	}
	return re
}

// 7. logicalSwitchUnderWay keeps its original truth table after delegating to logicalSwitchInFlight: the three
// pre-activation phases are under way, an active switch and no switch are not, and neither is a deleted row.
func TestLogicalSwitchUnderWayUnchanged(t *testing.T) {
	machine, session := "server", "switch-chat"
	rows := []db.LogicalConversation{
		{MachineID: machine, SessionID: session, Epoch: 1, Switch: &db.ConversationSwitch{OperationID: "op-preparing", Phase: "preparing"}},
		{MachineID: machine, SessionID: session, Epoch: 1, Switch: &db.ConversationSwitch{OperationID: "op-prepared", Phase: "prepared"}},
		{MachineID: machine, SessionID: session, Epoch: 1, Switch: &db.ConversationSwitch{OperationID: "op-doubt", Phase: "in_doubt"}},
		{MachineID: machine, SessionID: session, Epoch: 1, Switch: &db.ConversationSwitch{OperationID: "op-active", Phase: "active"}},
		{MachineID: machine, SessionID: session, Epoch: 1},
		{MachineID: machine, SessionID: session, Epoch: 1, Deleted: true, Switch: &db.ConversationSwitch{OperationID: "op-deleted", Phase: "preparing"}},
	}
	st := newLogicalHistoryMemStore(rows...)
	s, _ := newQuietServiceOn(t, st)
	want := []bool{true, true, true, false, false, false}
	for i, row := range rows {
		got := s.logicalSwitchUnderWay(context.Background(), machine, session)
		if got != want[i] {
			t.Fatalf("logicalSwitchUnderWay for phase %q deleted=%v = %v, want %v", phaseOf(row.Switch), row.Deleted, got, want[i])
		}
		inFlight := s.logicalSwitchInFlight(context.Background(), machine, session)
		if (inFlight != nil) != want[i] {
			t.Fatalf("logicalSwitchInFlight for phase %q deleted=%v present=%v, want %v", phaseOf(row.Switch), row.Deleted, inFlight != nil, want[i])
		}
		// Each iteration looks up the same key; drop the front row so the next state is the one found.
		st.lmu.Lock()
		st.logical = st.logical[1:]
		st.lmu.Unlock()
	}
	if s.logicalSwitchUnderWay(context.Background(), "server", "missing-chat") {
		t.Fatal("a missing conversation is not a switch under way")
	}
}

func phaseOf(sw *db.ConversationSwitch) string {
	if sw == nil {
		return ""
	}
	return sw.Phase
}

// A direction-clear interrupt is refused from the lease-refreshed conversation, not from an earlier read or an
// anonymous minimum body. Its nested target gets the same four-field projection as an ordinary switch request.
func TestLogicalSwitchSessionInterruptRefusalCarriesDirectionClearProgress(t *testing.T) {
	pinSwitchRefusalClock(t)
	request, err := json.Marshal(directionClearOperation{Clear: &directionClearIntent{Target: convswitch.LogicalSwitchRequest{
		Launcher: "codex", Model: "model-x", Runtime: "runtime-x", Channel: "channel-x",
		MachineID: "private-machine", ConfigDir: "private-config", PermissionMode: "private-mode",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	s, f, _ := switchRaceFixture(t, &db.ConversationSwitch{
		OperationID: "clear-op", ExpectedEpoch: 1, Phase: "preparing", CreatedAt: switchRefusalCreatedAt,
		Request: request, Error: "private-error",
	})
	out, handled, err := s.logicalCall(context.Background(), "server", "session.interrupt", json.RawMessage(`{"session_id":"switch-chat"}`))
	if !handled {
		t.Fatal("the logical conversation did not take the interrupt")
	}
	if out != nil {
		t.Fatalf("interrupt output = %s, want none", out)
	}
	re := assertSwitchingRefusalShape(t, err)
	var data map[string]any
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data["operation_id"] != "clear-op" || data["phase"] != "preparing" ||
		data["expires_at"] != "2026-12-02T06:36:00Z" || data["retry_after_ms"] != float64(240000) {
		t.Fatalf("direction-clear refusal data = %s", re.Data)
	}
	target, ok := data["target"].(map[string]any)
	if !ok || len(target) != 4 || target["launcher"] != "codex" || target["model"] != "model-x" ||
		target["runtime"] != "runtime-x" || target["channel"] != "channel-x" {
		t.Fatalf("direction-clear target = %#v", data["target"])
	}
	if strings.Contains(string(re.Data), "private-") {
		t.Fatalf("private switch state leaked: %s", re.Data)
	}
	w := httptest.NewRecorder()
	apierr.Call(w, err)
	if w.Code != http.StatusConflict {
		t.Fatalf("interrupt status = %d, want 409", w.Code)
	}
	f.mu.Lock()
	calls := append([]DeviceCall(nil), f.calls...)
	f.mu.Unlock()
	for _, call := range calls {
		if call.Method == "session.interrupt" {
			t.Fatal("the refused interrupt reached the physical node")
		}
	}
}
