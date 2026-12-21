//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type historicalReceiptStore struct {
	DB               *db.DB
	historical       string
	current          bool
	currentOperation string
	blocked          string
}

func (st *historicalReceiptStore) ResolveHistoricalConversationDelivery(_ context.Context, _, _ string, epoch int64, input db.ConversationInput, outcome string) error {
	if epoch != 4 || input.DispatchEpoch != 3 || input.DispatchSession != "original-session" {
		panic("historical dispatch identity changed")
	}
	st.historical = outcome
	return nil
}

func (st *historicalReceiptStore) ResolveClaimedConversationDelivery(_ context.Context, _, _ string, _ int64, _ db.ConversationInput, operation, _ string) error {
	st.current = true
	st.currentOperation = operation
	return nil
}

func (st *historicalReceiptStore) NoteConversationInputBlocked(_ context.Context, _, _ string, _ int64, _ db.ConversationInput, reason string) error {
	st.blocked = reason
	return nil
}

func TestCrossEpochReconcilerQueriesOriginalDispatchAndDoesNotAcceptNewSwitch(t *testing.T) {
	for _, receipt := range []string{`{"accepted":true}`, `{"accepted":false}`, `{"rejected":true}`, `{"accepted":true,"rejected":true}`} {
		t.Run(receipt, func(t *testing.T) {
			s, f, d, _ := logicalPair(t, "agy")
			ctx := t.Context()
			activatePair(t, d)
			st := &historicalReceiptStore{DB: d}
			calls := 0
			f.answerNode("assistant.segment.input", func(machine string, raw json.RawMessage) (any, error) {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				if machine != "server" || p["session_id"] != "original-session" || p["client_msg_id"] != "lost-reply" {
					t.Fatalf("receipt sent to new active instead of original target: %s %s", machine, raw)
				}
				calls++
				return json.RawMessage(receipt), nil
			})
			active := logicalFixtureTarget("agy")
			active.ID, active.SessionID, active.State = "new-segment", "new-session", "active"
			c := &db.LogicalConversation{MachineID: "server", SessionID: "side-chat", Epoch: 4, Segments: []logwire.Segment{active}, Switch: &db.ConversationSwitch{OperationID: "new-switch", Phase: "active"}}
			input := db.ConversationInput{ClientMsgID: "lost-reply", Epoch: 3, State: "in_doubt", DispatchEpoch: 3, DispatchSegment: "old-segment", DispatchMachine: "server", DispatchSession: "original-session"}
			s.userSpoke(c.SessionID, input.ClientMsgID)
			if err := s.logicalHistory().ReconcileLogicalInput(ctx, overrideDB(st.DB, st), c, active, input); err != nil {
				t.Fatal(err)
			}
			want := ""
			if receipt == `{"accepted":true}` {
				want = "accepted"
			}
			if receipt == `{"rejected":true}` {
				want = "rejected"
			}
			if s.a2aOwnerTurnActive(c.SessionID, time.Now()) != (want != "rejected") {
				t.Fatalf("unexpected owner turn after receipt %s", receipt)
			}
			if calls != 1 || st.current || st.historical != want || (want == "" && st.blocked == "") {
				t.Fatalf("wrong coordination boundary: %+v calls=%d", st, calls)
			}
			if c.Switch.Phase != "active" {
				t.Fatal("historical receipt accepted new switch")
			}
		})
	}
}

func TestManualInputResolutionRouteRequiresRoleAndCAS(t *testing.T) {
	s, _, d, _ := logicalPair(t, "agy")
	c := activatePair(t, d)
	ctx := t.Context()
	if err := d.EnqueueConversationInput(ctx, "server", "side-chat", "ambiguous", 2, json.RawMessage(`{"method":"assistant.send","params":{"text":"keep original"}}`)); err != nil {
		t.Fatal(err)
	}
	input, err := d.ClaimConversationInput(ctx, "server", "side-chat", 2)
	if err != nil || input == nil {
		t.Fatalf("claim: %+v %v", input, err)
	}
	request := db.ConversationInputResolution{RequestID: "human-resolution", ExpectedEpoch: c.Epoch, Input: *input, Action: "replay", Reason: "explicit operator replay of uncertain delivery"}
	raw, _ := json.Marshal(request)
	url := "/api/v1/assistant/conversations/side-chat/inputs/resolve?machine_id=server"
	code, _ := conversationSwitchTestCall(t, s, "POST", url, "reader", string(raw))
	if code != 403 {
		t.Fatalf("reader manually resolved input: %d", code)
	}
	stale := request
	stale.Input.Version++
	bad, _ := json.Marshal(stale)
	code, _ = conversationSwitchTestCall(t, s, "POST", url, "", string(bad))
	if code != 409 {
		t.Fatalf("stale CAS status=%d", code)
	}
	for range 2 {
		code, body := conversationSwitchTestCall(t, s, "POST", url, "", string(raw))
		if code != 200 {
			t.Fatalf("explicit replay: %d %s", code, body)
		}
	}
}

func TestSourceReceiptDoesNotAcceptAnAlreadyPreparingUpgradeSwitch(t *testing.T) {
	s, f, d, _ := logicalPair(t, "agy")
	st := &historicalReceiptStore{DB: d}
	f.answerNode("assistant.segment.input", func(_ string, _ json.RawMessage) (any, error) {
		return map[string]bool{"accepted": true}, nil
	})
	active := logicalFixtureTarget("agy")
	active.ID, active.SessionID, active.State = "source", "original-session", "active"
	c := &db.LogicalConversation{MachineID: "server", SessionID: "side-chat", Epoch: 3, Segments: []logwire.Segment{active}, Switch: &db.ConversationSwitch{OperationID: "pre-upgrade-prepared", ExpectedEpoch: 3, TargetSegment: "prepared-target", Phase: "prepared"}}
	input := db.ConversationInput{ClientMsgID: "source-reply-lost", Epoch: 3, State: "in_doubt", DispatchEpoch: 3, DispatchSegment: "source", DispatchMachine: "server", DispatchSession: "original-session"}
	if err := s.logicalHistory().ReconcileLogicalInput(t.Context(), overrideDB(st.DB, st), c, active, input); err != nil {
		t.Fatal(err)
	}
	if !st.current || st.currentOperation != "" || st.historical != "" || c.Switch.Phase != "prepared" {
		t.Fatalf("source receipt consumed pending activation: %+v", st)
	}
}

func TestLogicalNotesCarryDirectLoopbackQueueAndDrain(t *testing.T) {
	setupLead := func(t *testing.T, s *Service, f *fakeHub, sessions ...proto.Session) {
		t.Helper()
		setSettings(t, s, func(v *Settings) { v.Leaders = []string{"side-chat"} })
		s.directions.mu.Lock()
		s.directions.loaded = true
		s.directions.m = map[string]*direction{"side-chat": {MachineID: "server", Name: "Ops", By: directionByUser}}
		s.directions.mu.Unlock()
		f.setSessions("server", sessions...)
	}
	notesEffect := func(s *Service) string {
		s.directions.mu.Lock()
		defer s.directions.mu.Unlock()
		if d := s.directions.m["side-chat"]; d != nil && d.NotesInEffect != nil {
			return *d.NotesInEffect
		}
		return ""
	}
	inflightCalls := func(s *Service) int {
		s.directions.mu.Lock()
		defer s.directions.mu.Unlock()
		if f := s.directions.inflight["side-chat"]; f != nil {
			return len(f.calls)
		}
		return 0
	}
	saveNotes := func(t *testing.T, s *Service, notes string) {
		t.Helper()
		if _, _, err := s.setDirectionNotes(t.Context(), "side-chat", notes, nil); err != nil {
			t.Fatal(err)
		}
	}
	busyErr := &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy", Data: json.RawMessage(`{"delivered":"none"}`)}

	t.Run("1A direct send and 1B hub loopback preserve notesCarry", func(t *testing.T) {
		s, f, d, _ := historyFixture(t, func(string, ...any) {})
		ctx := t.Context()
		if err := d.AdoptConversation(ctx, "server", "side-chat", "one", "claude", "h1"); err != nil {
			t.Fatal(err)
		}
		setupLead(t, s, f, proto.Session{SessionID: "side-chat", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		var gotPolicy string
		var nodeErr error
		capture := func(_ string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			gotPolicy, _ = p["supervision_instructions"].(string)
			return map[string]any{"ok": true, "queued": true}, nodeErr
		}
		f.answerNode(DeviceSessionSend, capture)
		// The owner's send names its launcher; the adopted segment has none, so the node is asked what it runs.
		f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
			return segmentTarget{Registered: true, Engine: "claude", Prepare: true, SupervisionPolicy: true}, nil
		})
		// The two loopbacks call the Service again, so they run without the fake's lock (answerNodeLoopback, #24233).
		f.answerNodeLoopback(assistantwire.DeviceAssistantAnswerAgain, func(_ string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			if id, _ := p["client_msg_id"].(string); id != "" {
				p["once_id"] = id
				delete(p, "client_msg_id")
				raw2, _ := json.Marshal(p)
				_, _, err := s.logicalCall(context.Background(), "server", assistantwire.DeviceAssistantAnswerAgain, raw2)
				return map[string]any{}, err
			}
			return capture("server", raw)
		})
		f.answerNodeLoopback(DeviceSessionSendOnce, func(_ string, raw json.RawMessage) (any, error) {
			_, _, err := s.logicalCall(context.Background(), "server", DeviceSessionSend, raw)
			return map[string]any{}, err
		})
		// 1A: direct send preserves carry and physical queued:true counts as taken.
		saveNotes(t, s, "Notes v1")
		if err := s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "side-chat", "text": "t1"}, nil); err != nil {
			t.Fatal(err)
		}
		saveNotes(t, s, "Notes v2")
		if err := s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "side-chat", "text": "t2"}, nil); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(gotPolicy, "Notes v2") || !strings.Contains(notesEffect(s), "Notes v2") {
			t.Fatalf("1A direct: got=%q effect=%q", gotPolicy, notesEffect(s))
		}
		// 1B: send_once loopback rolls back on busy and cleans f.calls; retry commits v3.
		saveNotes(t, s, "Notes v3")
		nodeErr = busyErr
		s.userSpoke("side-chat", "once-1")
		if err := s.call(ctx, "server", DeviceSessionSendOnce, map[string]any{"session_id": "side-chat", "text": "h1", "client_msg_id": "once-1"}, nil); err == nil {
			t.Fatal("expected busy error")
		}
		if s.a2aOwnerTurnActive("side-chat", time.Now()) {
			t.Fatal("direct refusal left the owner turn armed")
		}
		if !strings.Contains(gotPolicy, "Notes v3") || !strings.Contains(notesEffect(s), "Notes v2") || inflightCalls(s) != 0 {
			t.Fatalf("1B send_once rollback: got=%q effect=%q calls=%d", gotPolicy, notesEffect(s), inflightCalls(s))
		}
		nodeErr = nil
		if err := s.call(ctx, "server", DeviceSessionSendOnce, map[string]any{"session_id": "side-chat", "text": "h1", "client_msg_id": "once-1"}, nil); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(gotPolicy, "Notes v3") || !strings.Contains(notesEffect(s), "Notes v3") || inflightCalls(s) != 0 {
			t.Fatalf("1B send_once commit: got=%q effect=%q calls=%d", gotPolicy, notesEffect(s), inflightCalls(s))
		}
		// 1B: answer_again loopback via once_id.
		saveNotes(t, s, "Notes v4")
		if err := s.call(ctx, "server", assistantwire.DeviceAssistantAnswerAgain, map[string]any{"session_id": "side-chat", "client_msg_id": "aa-1"}, nil); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(gotPolicy, "Notes v4") || !strings.Contains(notesEffect(s), "Notes v4") || inflightCalls(s) != 0 {
			t.Fatalf("1B answer_again: got=%q effect=%q calls=%d", gotPolicy, notesEffect(s), inflightCalls(s))
		}
		// 1B: owner SendParams loopback via f.owner.
		saveNotes(t, s, "Notes v5")
		octx, ocarry := s.notesOwnerCarry(ctx, "side-chat", "app-1")
		params, err := s.SendParams(octx, SendParams{MachineID: "server", SessionID: "side-chat", Params: map[string]any{"session_id": "side-chat", "text": "app", "client_msg_id": "app-1"}})
		if err != nil {
			t.Fatal(err)
		}
		s.notesOwnerSent(ctx, ocarry, "app-1")
		raw, _ := json.Marshal(params)
		if _, handled, err := s.logicalCall(context.Background(), "server", DeviceSessionSend, raw); !handled || err != nil {
			t.Fatalf("1B owner loopback: handled=%v err=%v", handled, err)
		}
		s.notesOwnerOutcome(ctx, "side-chat", "app-1", true)
		if !strings.Contains(gotPolicy, "Notes v5") || !strings.Contains(notesEffect(s), "Notes v5") {
			t.Fatalf("1B owner: got=%q effect=%q", gotPolicy, notesEffect(s))
		}
	})

	t.Run("1C queue/prepared rollback and 1D drainLogicalInput", func(t *testing.T) {
		s, f, d, _ := logicalPair(t, "pi")
		ctx := t.Context()
		c := activatePair(t, d)
		setupLead(t, s, f, proto.Session{SessionID: "side-chat", Assistant: true, Agent: "claude", Status: proto.StatusIdle}, proto.Session{SessionID: "target-chat", Assistant: true, Agent: "pi", Status: proto.StatusIdle})
		v1 := "v1-baseline"
		s.directions.mu.Lock()
		s.directions.m["side-chat"].NotesInEffect = &v1
		s.directions.mu.Unlock()
		saveNotes(t, s, "Notes v2")
		// 1C: enqueuing during active switch rolls back both manager call and owner carry.
		if err := s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "side-chat", "client_msg_id": "q-1", "text": "first"}, nil); err != nil {
			t.Fatal(err)
		}
		if notesEffect(s) != v1 {
			t.Fatalf("1C manager enqueue did not roll back: %q", notesEffect(s))
		}
		octx, ocarry := s.notesOwnerCarry(ctx, "side-chat", "q-2")
		params, err := s.SendParams(octx, SendParams{MachineID: "server", SessionID: "side-chat", Params: map[string]any{"session_id": "side-chat", "text": "second", "client_msg_id": "q-2"}})
		if err != nil {
			t.Fatal(err)
		}
		s.notesOwnerSent(ctx, ocarry, "q-2")
		raw, _ := json.Marshal(params)
		if _, handled, err := s.logicalCall(context.Background(), "server", DeviceSessionSend, raw); !handled || err != nil {
			t.Fatalf("1C owner enqueue: handled=%v err=%v", handled, err)
		}
		// P1-1: f.owner must be cleared immediately on 1C rollback so retries / expired timers / late events never ghost-commit.
		s.directions.mu.Lock()
		inflightAfter := s.directions.inflight["side-chat"]
		s.directions.mu.Unlock()
		if inflightAfter != nil {
			t.Fatalf("1C owner rollback left inflight entry: %+v", inflightAfter)
		}
		if _, retryCarry := s.notesOwnerCarry(ctx, "side-chat", "q-2"); retryCarry != nil {
			t.Fatalf("1C owner retry unexpectedly got live carry: %+v", retryCarry)
		}
		now := time.Now().Add(notesOwnerWait + time.Minute)
		s.directions.mu.Lock()
		s.directions.now = func() time.Time { return now }
		s.notesOwnerExpireLocked(ctx, "side-chat")
		s.directions.mu.Unlock()
		s.notesOwnerOutcome(ctx, "side-chat", "q-2", true)
		if notesEffect(s) != v1 {
			t.Fatalf("1C owner enqueue confirmed rolled-back move: %q", notesEffect(s))
		}
		// 1D: drainLogicalInput rolls back on busy refusal and confirms on acceptance.
		var gotPolicy string
		var nodeErr error = busyErr
		f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			gotPolicy, _ = p["supervision_instructions"].(string)
			return map[string]any{"ok": true}, nodeErr
		})
		if err := s.drainLogicalInput(ctx, d, c); err == nil {
			t.Fatal("expected busy drain refusal")
		}
		if !strings.Contains(gotPolicy, "Notes v2") || notesEffect(s) != v1 {
			t.Fatalf("1D busy rollback: got=%q effect=%q", gotPolicy, notesEffect(s))
		}
		nodeErr = nil
		c, _ = d.LogicalConversation(ctx, "server", "side-chat")
		if err := s.drainLogicalInput(ctx, d, c); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(gotPolicy, "Notes v2") || !strings.Contains(notesEffect(s), "Notes v2") {
			t.Fatalf("1D drain commit: got=%q effect=%q", gotPolicy, notesEffect(s))
		}
		// 1D drain + 1C direct prepared supervision override both leave NotesInEffect untouched.
		newPrepared := func(policy string, acceptIdle bool) (*Service, *db.DB, *db.LogicalConversation, *string) {
			s2, f2, d2, _ := historyFixture(t, func(string, ...any) {})
			for _, m := range []string{"assistant.segment.restore", "assistant.segment.retire"} {
				f2.answerNode(m, func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
			}
			setupLead(t, s2, f2, proto.Session{SessionID: "side-chat", Assistant: true, Agent: "claude", Status: proto.StatusIdle}, proto.Session{SessionID: "target-chat", Assistant: true, Agent: "pi", Status: proto.StatusIdle})
			if err := d2.AdoptConversation(ctx, "server", "side-chat", "one", "claude", "h1"); err != nil {
				t.Fatal(err)
			}
			req, _ := json.Marshal(logicalSwitchRequest{OperationID: "op-prep", ExpectedEpoch: 1, MachineID: "server", Launcher: "pi", Model: "target-model", Effort: "medium"})
			if err := d2.BeginConversationSwitch(ctx, "server", "side-chat", db.ConversationSwitch{OperationID: "op-prep", ExpectedEpoch: 1, SourceSegment: "one", Request: req}); err != nil {
				t.Fatal(err)
			}
			if err := d2.PutConversationHandoff(ctx, "server", "side-chat", "op-prep", json.RawMessage(`{"summary":"s","prepared_supervision":"`+policy+`"}`)); err != nil {
				t.Fatal(err)
			}
			if err := d2.PrepareConversationSegment(ctx, "server", "side-chat", "op-prep", logicalFixtureTarget("pi"), db.SegmentRoute{}, 6); err != nil {
				t.Fatal(err)
			}
			if err := d2.ActivateConversationSegment(ctx, "server", "side-chat", "op-prep", 1); err != nil {
				t.Fatal(err)
			}
			if acceptIdle {
				if accepted, err := d2.AcceptIdleConversationSwitch(ctx, "server", "side-chat", "op-prep", 1); err != nil || !accepted {
					t.Fatalf("idle acceptance: %v %v", accepted, err)
				}
			}
			base := "base-v1"
			s2.directions.mu.Lock()
			s2.directions.m["side-chat"].NotesInEffect = &base
			s2.directions.mu.Unlock()
			saveNotes(t, s2, "Notes v3")
			var seen string
			f2.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				seen, _ = p["supervision_instructions"].(string)
				return map[string]any{"ok": true}, nil
			})
			conv, _ := d2.LogicalConversation(ctx, "server", "side-chat")
			return s2, d2, conv, &seen
		}
		s2, d2, c2, seenDrain := newPrepared("PREPARED-LEAD-POLICY", false)
		if err := d2.EnqueueConversationInput(ctx, "server", "side-chat", "prep-1", c2.Epoch, json.RawMessage(`{"method":"session.send","params":{"session_id":"side-chat","text":"go"}}`)); err != nil {
			t.Fatal(err)
		}
		if err := s2.drainLogicalInput(ctx, d2, c2); err != nil {
			t.Fatal(err)
		}
		if *seenDrain != "PREPARED-LEAD-POLICY" || notesEffect(s2) != "base-v1" {
			t.Fatalf("1D prepared override: got=%q effect=%q", *seenDrain, notesEffect(s2))
		}
		s3, _, _, seenDirect := newPrepared("PREPARED-DIRECT", true)
		extCtx := context.WithValue(ctx, logicalTransportKey{}, devicewire.NodeCall{})
		if err := s3.call(extCtx, "server", DeviceSessionSend, map[string]any{"session_id": "side-chat", "text": "direct"}, nil); err != nil {
			t.Fatal(err)
		}
		if *seenDirect != "PREPARED-DIRECT" || notesEffect(s3) != "base-v1" {
			t.Fatalf("1C direct prepared override: got=%q effect=%q", *seenDirect, notesEffect(s3))
		}
	})

	t.Run("1B/1C owner role rollback and concurrent notesSendOutcome vs recordSupervisionRole race", func(t *testing.T) {
		s, f, _, _ := logicalPair(t, "pi")
		ctx := t.Context()
		setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-chat" })
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		// Non-direction owner carry: rollback removes f.owner, rolls back supRoles, and leaves zero ghost commits on retry/expiry.
		octx, ocarry := s.notesOwnerCarry(ctx, "main-chat", "m-1")
		if _, err := s.SendParams(octx, SendParams{MachineID: "server", SessionID: "main-chat", Params: map[string]any{"session_id": "main-chat", "text": "hi", "client_msg_id": "m-1"}}); err != nil {
			t.Fatal(err)
		}
		s.notesOwnerSent(ctx, ocarry, "m-1")
		s.notesSendOutcome(ctx, ocarry, false)
		s.directions.mu.Lock()
		dirFlight := s.directions.inflight["main-chat"]
		s.directions.mu.Unlock()
		s.supRoles.mu.Lock()
		roleVal, roleFlight := s.supRoles.m[supervisionRoleKey("server", "main-chat")], len(s.supRoles.inflight)
		s.supRoles.mu.Unlock()
		if dirFlight != nil || roleVal != "" || roleFlight != 0 {
			t.Fatalf("non-dir rollback leak: dir=%+v role=%q flight=%d", dirFlight, roleVal, roleFlight)
		}
		if _, retryCarry := s.notesOwnerCarry(ctx, "main-chat", "m-1"); retryCarry != nil {
			t.Fatalf("retry after rollback got live carry: %+v", retryCarry)
		}
		s.notesOwnerOutcome(ctx, "main-chat", "m-1", true)
		// Concurrent race stress: notesSendOutcome vs recordSupervisionRole + notesInEffect sharing one carry.
		for i := range 50 {
			pctx, carry := withNotesCarry(ctx)
			carry.msg = "race-msg"
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				s.notesSendOutcome(ctx, carry, false)
			}()
			go func() {
				defer wg.Done()
				_ = s.recordSupervisionRole(pctx, "server", "main-chat", supervisionrole.RoleMain())
				s.notesInEffect(pctx, "main-chat", "", true, "main")
			}()
			wg.Wait()
			s.supRoles.mu.Lock()
			rv, rf := s.supRoles.m[supervisionRoleKey("server", "main-chat")], len(s.supRoles.inflight)
			s.supRoles.mu.Unlock()
			s.directions.mu.Lock()
			df := len(s.directions.inflight)
			s.directions.mu.Unlock()
			if rv != "" || rf != 0 || df != 0 {
				t.Fatalf("iter %d leaked state: role=%q supFlight=%d dirFlight=%d", i, rv, rf, df)
			}
		}
	})
}
