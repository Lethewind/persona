//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type durableLogicalMemStore struct {
	*memLogicalStore
	*memHistoryStore
}

func (m *durableLogicalMemStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	return m.memHistoryStore.Setting(ctx, key, dst)
}
func (m *durableLogicalMemStore) PutSetting(ctx context.Context, key string, v any) error {
	return m.memHistoryStore.PutSetting(ctx, key, v)
}

type errObserveLogicalStore struct {
	*trackingLogicalStore
	observeErr error
}

func (m *errObserveLogicalStore) ObserveConversationSource(ctx context.Context, machine, session, history string) error {
	_ = m.trackingLogicalStore.ObserveConversationSource(ctx, machine, session, history)
	return m.observeErr
}

func TestObserveReadSourceSkipsUnchangedAndToleratesSwitchBusy(t *testing.T) {
	f := newFakeHub().withMachine()
	seg := reloadSegment("seg-1", 1, "single-chat", "claude", "claude", "active")
	seg.SourceHistory = "h1"
	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "single-chat",
		History:   "logical-h1",
		Segments:  []logwire.Segment{seg},
	}

	makeStore := func(observeErr error) *errObserveLogicalStore {
		return &errObserveLogicalStore{
			trackingLogicalStore: &trackingLogicalStore{
				memLogicalStore: &memLogicalStore{
					Store: newMemHistoryStore(),
					convs: map[[2]string]*db.LogicalConversation{
						{"server", "single-chat"}: conv,
					},
				},
			},
			observeErr: observeErr,
		}
	}

	t.Run("skips ObserveConversationSource when source history is unchanged", func(t *testing.T) {
		st := makeStore(db.ErrConversationSwitchBusy)
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h1",
				"to_seq":   2,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"},
					{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "hello"},
				},
			}, nil
		})
		page, err := s.logicalHistory().Page(t.Context(), st, conv, historyParams{SessionID: "single-chat", Turns: 2})
		if err != nil {
			t.Fatalf("logicalHistoryPage failed: %v", err)
		}
		if len(page.Items) != 2 {
			t.Fatalf("got %d items, want 2", len(page.Items))
		}
		st.mu.Lock()
		called := len(st.observed)
		st.mu.Unlock()
		if called != 0 {
			t.Fatalf("expected 0 ObserveConversationSource calls for unchanged history, got %d", called)
		}
	})

	t.Run("treats ErrConversationSwitchBusy during read observation as non-fatal", func(t *testing.T) {
		st := makeStore(db.ErrConversationSwitchBusy)
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h2",
				"to_seq":   2,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"},
					{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "hello"},
				},
			}, nil
		})
		page, err := s.logicalHistory().Page(t.Context(), st, conv, historyParams{SessionID: "single-chat", Turns: 2})
		if err != nil {
			t.Fatalf("logicalHistoryPage should ignore ErrConversationSwitchBusy on read observation, got: %v", err)
		}
		if len(page.Items) != 2 {
			t.Fatalf("got %d items, want 2", len(page.Items))
		}
		st.mu.Lock()
		observed := append([]string(nil), st.observed...)
		st.mu.Unlock()
		if len(observed) != 1 || observed[0] != "h2" {
			t.Fatalf("expected one observation attempt for h2, got %v", observed)
		}
	})

	t.Run("propagates non-busy observation errors", func(t *testing.T) {
		boom := errors.New("db down")
		st := makeStore(boom)
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h2",
				"to_seq":   2,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"},
				},
			}, nil
		})
		_, err := s.logicalHistory().Page(t.Context(), st, conv, historyParams{SessionID: "single-chat", Turns: 2})
		if !errors.Is(err, boom) {
			t.Fatalf("expected db error %v, got %v", boom, err)
		}
	})
}

func TestRetiredFrozenSegmentServesDurableHistoryWithoutLiveRead(t *testing.T) {
	f := newFakeHub().withMachine()
	frozenEnd := 2
	seg1 := reloadSegment("seg-1", 1, "retired-chat", "claude", "claude", "retired")
	seg1.SourceHistory = "h1"
	seg1.Offset = 0
	seg1.FrozenEnd = &frozenEnd

	seg2 := reloadSegment("seg-2", 2, "active-chat", "codex", "codex", "active")
	seg2.SourceHistory = "h2"
	seg2.Offset = 2

	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "retired-chat",
		History:   "logical-h1",
		Segments:  []logwire.Segment{seg1, seg2},
	}

	histStore := newMemHistoryStore()
	if err := histStore.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID:  "server",
		SessionID:  "retired-chat",
		History:    "h1",
		Revision:   10, // older than node session Rev=99 (trailing post-freeze write)
		FromSeq:    0,
		ThroughSeq: 2,
		Tail:       true,
		Items: []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "frozen question"},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "frozen answer"},
		},
	}); err != nil {
		t.Fatalf("PutConversationPage: %v", err)
	}

	st := &durableLogicalMemStore{
		memLogicalStore: &memLogicalStore{
			Store: histStore,
			convs: map[[2]string]*db.LogicalConversation{
				{"server", "retired-chat"}: conv,
			},
		},
		memHistoryStore: histStore,
	}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	// Simulate post-freeze trailing bytes moving the physical session Rev ahead of Postgres.
	f.setSessions("server",
		proto.Session{SessionID: "retired-chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 99},
		proto.Session{SessionID: "active-chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 5},
	)
	s.historyChanged("server", "retired-chat") // also mark dirty

	var retiredNodeCalls atomic.Int32
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p historyParams
		_ = json.Unmarshal(raw, &p)
		if p.SessionID == "retired-chat" {
			retiredNodeCalls.Add(1)
			return nil, errors.New("should not read retired frozen segment from live node")
		}
		return map[string]any{
			"history":  "h2",
			"to_seq":   1,
			"has_more": false,
			"items": []proto.Item{
				{ID: "u2", Seq: 1, Role: "user", Kind: proto.KindText, Text: "active follow-up"},
			},
		}, nil
	})

	before := 3 // page strictly into the retired frozen segment
	page, err := s.logicalHistory().Page(t.Context(), st, conv, historyParams{SessionID: "retired-chat", Before: &before, Limit: 20})
	if err != nil {
		t.Fatalf("logicalHistoryPage failed: %v", err)
	}
	if retiredNodeCalls.Load() != 0 {
		t.Fatalf("expected 0 live node reads for retired frozen segment, got %d", retiredNodeCalls.Load())
	}
	if page.Partial {
		t.Fatalf("expected non-partial page from fully covered retired frozen segment, got %+v", page)
	}
	if len(page.Items) != 2 || page.Items[0].Text != "frozen question" || page.Items[1].Text != "frozen answer" {
		t.Fatalf("unexpected items from retired frozen segment: %+v", page.Items)
	}
}

func TestBeginLogicalSwitchRefusesUnhealthyTargetLauncher(t *testing.T) {
	f := newFakeHub().withMachine()
	seg := placeholderSegment("seg-1", 1, "server", "switch-chat", "codex", "active")
	seg.Launcher, seg.SourceHistory = "fake-source", "h-switch-1"
	st := &switchGateMemStore{
		Store: newMemHistoryStore(),
		conv: &db.LogicalConversation{
			MachineID: "server", SessionID: "switch-chat", Epoch: 1, History: "logical-switch", Revision: 1,
			Segments: []logwire.Segment{seg},
		},
	}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	f.mu.Lock()
	f.known["switch-chat"] = true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "switch-chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 1})
	f.answerNode("assistant.segment.check", func(_ string, _ json.RawMessage) (any, error) {
		return devicewire.SegmentTarget{Registered: true, Engine: "codex", SupervisionPolicy: true, Prepare: true}, nil
	})

	now := time.Now().UTC()
	s.models().HealthState().Mu.Lock()
	s.models().HealthState().Loaded = true
	s.models().HealthState().Recs = map[string]*models.LauncherHealth{
		models.HealthKey("server", "broken-codex"): {
			Machine:   "server",
			Launcher:  "broken-codex",
			Agent:     "codex",
			State:     models.HealthFailing,
			Error:     "upstream 503 service unavailable",
			CheckedAt: now,
			Fails:     2,
		},
		models.HealthKey("server", "healthy-claude"): {
			Machine:   "server",
			Launcher:  "healthy-claude",
			Agent:     "claude",
			State:     models.HealthOK,
			CheckedAt: now,
		},
	}
	s.models().HealthState().Mu.Unlock()

	_, err := s.logicalHistory().Begin(t.Context(), "server", "switch-chat", convswitch.LogicalSwitchRequest{
		MachineID:     "server",
		Launcher:      "broken-codex",
		OperationID:   "op-unhealthy-1",
		ExpectedEpoch: 1,
	})
	if err == nil {
		t.Fatal("expected beginLogicalSwitch to refuse failing target launcher")
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("expected *rpc.Error, got %T: %v", err, err)
	}
	if re.Code != CodeBadRequest || !strings.Contains(string(re.Data), "launcher_unhealthy") {
		t.Fatalf("unexpected rpc error code/data: code=%q data=%s msg=%q", re.Code, re.Data, re.Message)
	}
	if !strings.Contains(re.Message, "broken-codex") || !strings.Contains(re.Message, "healthy-claude") {
		t.Fatalf("expected error message to name failing launcher and healthy alternative, got %q", re.Message)
	}
}

// A permanent RPC failure backs off exponentially and is retired at relayPermanentMaxRetries instead of being retried
// every relayRetryGap forever; the main conversation then hears of it. Both cases: an archived Codex thread (its
// sender is told) and a node's code-less `invalid session id "<id>"` (#33164; the card answer moves there). Which
// errors are permanent is supervisequeue's TestPermanentRPCError.
func TestRelayPermanentRPCErrorBackoffAndCap(t *testing.T) {
	gap, capRetries := relayRetryGap, relayPermanentMaxRetries
	relayRetryGap, relayPermanentMaxRetries = time.Hour, 3 // no hold timer fires: each try below is one explicit drain
	t.Cleanup(func() { relayRetryGap, relayPermanentMaxRetries = gap, capRetries })
	at := time.Now().UTC()
	for _, tc := range []struct {
		name, to string
		refusal  error
		msg      relayMsg
	}{
		{"archived thread", "target1", errors.New("codex: session 11111111-2222-3333-4444-555555555555 is archived. Run `codex unarchive 11111111-2222-3333-4444-555555555555` to unarchive it first. (-32600)"),
			relayMsg{From: "conv1", FromTitle: "Main", Tool: "conversation_send", Text: "hello archived", At: at}},
		{"code-less invalid session id", "agy-1a2b3c4d", &rpc.Error{Message: `invalid session id "agy-1a2b3c4d"`},
			relayMsg{From: "todo_1", FromTitle: "Todo", Tool: askAnswerTool, Text: "the owner chose A", At: at, Owner: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			f.mu.Lock()
			f.known[tc.to] = true
			f.mu.Unlock()
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			target := proto.Session{SessionID: tc.to, MachineID: "server", Assistant: true, Title: "Research", Status: proto.StatusIdle}
			f.setSessions("server", main, target)
			t.Cleanup(func() { s.stopping.Store(true); stopRelayTimer(s, tc.to); stopRelayTimer(s, main.SessionID) })
			tries := relayTries(f, tc.to)
			refuseSendsTo(f, tc.to, tc.refusal)
			s.queueRelay(tc.to, tc.msg)
			msgID := relayMsgID(tc.to, tc.msg)
			// drain drains the target with its last failure age ago (0: as it is) and checks tries, queue and backoff.
			drain := func(age time.Duration, wantTries, wantQueued int, wantBackoff time.Duration) {
				t.Helper()
				s.relays.mu.Lock()
				if past := time.Now().Add(-age); age > 0 {
					s.relays.tries.Missed(tc.to, msgID, past)
				}
				s.relays.mu.Unlock()
				drainSettled(t, s, target)
				s.relays.mu.Lock()
				backoff := relayFacts(s).MsgBack[tc.to][msgID]
				s.relays.mu.Unlock()
				if n, q := len(triesOf(f, tries)), s.queuedFor(tc.to); n != wantTries || q != wantQueued || q > 0 && backoff != wantBackoff {
					t.Fatalf("drain %s after the last failure: %d tries, %d queued, backoff %s; want %d, %d, %s", age, n, q, backoff, wantTries, wantQueued, wantBackoff)
				}
			}
			drain(0, 1, 1, time.Hour)
			drain(0, 1, 1, time.Hour) // held by the 1x backoff
			drain(61*time.Minute, 2, 1, 2*time.Hour)
			drain(90*time.Minute, 2, 1, 2*time.Hour) // past the plain gap, inside the doubled backoff
			drain(121*time.Minute, 3, 0, 0)          // the cap: retired
			waitFor(t, "the main conversation to hear of it", func() bool { return f.sentTo(main.SessionID) == 1 })
			if got := f.sentTexts(main.SessionID)[0]; !strings.Contains(got, tc.msg.Text) {
				t.Fatalf("the main conversation got %q, want it to carry %q", got, tc.msg.Text)
			}
			drain(10*time.Hour, 3, 0, 0) // no try after the cap
		})
	}
}
