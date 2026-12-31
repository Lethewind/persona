//go:build !assistant_shard || assistant_fleet

package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestFullItemRetiredSegmentNotFound(t *testing.T) {
	conv := &db.LogicalConversation{Segments: []logwire.Segment{
		{ID: "two", Ordinal: 2, State: "retired", SessionID: "old", SourceHistory: "h2", FrozenEnd: new(5)},
		{ID: "three", Ordinal: 3, State: "active", SessionID: "current"},
	}}
	base := platformtest.NewBase(t)
	base.SetStore(&struct {
		*platformtest.MemStore
		inputStore
	}{base.MemStore(), inputStore{conv: conv}})
	f := newFakeHub()
	c := New(pageHost{fakeHost{base}, f})
	f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		return durablehistory.Page{History: "h2"}, nil
	})
	f.answerNode("session.item", func(_ string, raw json.RawMessage) (any, error) {
		var p durablehistory.Params
		if json.Unmarshal(raw, &p) != nil || p.SessionID != "old" || p.ItemID != "5#media0" {
			t.Fatalf("unexpected item lookup: %s", raw)
		}
		return nil, &rpc.Error{Code: proto.CodeNotFound, Message: "item not found"}
	})
	for _, method := range []string{"session.item", "session.image"} {
		raw, err := c.FullItem(t.Context(), conv, method, durablehistory.Params{ItemID: "segment:two:5#media0"})
		if raw != nil || rpcCode(err) != proto.CodeNotFound {
			t.Fatalf("%s returned %s, %v", method, raw, err)
		}
	}
}

func TestLogicalHistoryPageForwardCatchUpAndFromSeqContract(t *testing.T) {
	f := newFakeHub().withMachine()
	frozenEnd := 6
	seg1 := reloadSegment("seg-1", 1, "main-chat", "claude", "claude", "retired")
	seg1.SourceHistory = "h1"
	seg1.Offset = 0
	seg1.FrozenEnd = &frozenEnd
	seg2 := reloadSegment("seg-2", 2, "target-chat", "codex", "codex", "active")
	seg2.SourceHistory = "h2"
	seg2.Offset = 6
	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "main-chat",
		History:   "logical-h1",
		Segments:  []logwire.Segment{seg1, seg2},
	}
	singleSeg := reloadSegment("seg-1", 1, "single-chat", "claude", "claude", "active")
	singleSeg.SourceHistory = "h1"
	singleConv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "single-chat",
		History:   "logical-single",
		Segments:  []logwire.Segment{singleSeg},
	}
	st := &memLogicalStore{
		convs: map[[2]string]*db.LogicalConversation{
			{"server", "main-chat"}:   conv,
			{"server", "single-chat"}: singleConv,
		},
	}
	s := withSettings(t, f, newPageService(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))

	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p durablehistory.Params
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.SessionID == "main-chat" {
			// Line 2 is a non-item line after from_seq=1; lines 3..6 contain 2 prompts.
			from := max(0, intValue(p.From)-1)
			to := 6
			return map[string]any{
				"history":  "h1",
				"from_seq": from,
				"to_seq":   to,
				"items": []proto.Item{
					{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "q2"},
					{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "a2"},
					{ID: "u3", Seq: 5, Role: "user", Kind: proto.KindText, Text: "q3"},
					{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "a3"},
				},
			}, nil
		}
		// Active segment after Offset=6 carries a 3rd prompt after the catch-up cursor.
		if p.SessionID == "target-chat" {
			if p.Turns != 0 {
				t.Fatalf("forward read sent turns=%d to active segment", p.Turns)
			}
			return map[string]any{
				"history":  "h2",
				"from_seq": 0,
				"to_seq":   3,
				"items": []proto.Item{
					{ID: "u4", Seq: 2, Role: "user", Kind: proto.KindText, Text: "q4"},
					{ID: "a4", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "a4"},
				},
			}, nil
		}
		return nil, errors.New("unexpected session read")
	})

	t.Run("forward catch-up ignores Turns and keeps from_seq across non-item gap", func(t *testing.T) {
		after := 1
		page, err := s.logicalHistory().Page(t.Context(), st, conv, durablehistory.Params{
			SessionID: "main-chat",
			After:     &after,
			Turns:     2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 6 {
			t.Fatalf("expected all 6 items across segments, got %d (%+v)", len(page.Items), page.Items)
		}
		if page.FromSeq == nil || *page.FromSeq != 1 {
			t.Fatalf("expected from_seq=1, got %v", page.FromSeq)
		}
		if page.ToSeq == nil || *page.ToSeq != 9 {
			t.Fatalf("expected to_seq=9, got %v", page.ToSeq)
		}
		if page.MoreAfter || page.Partial || page.HasMore != nil {
			t.Fatalf("unexpected flags on complete catch-up: %+v", page)
		}
	})

	t.Run("newest turns page omits from_seq and avoids false has_more on leading non-item lines", func(t *testing.T) {
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h1",
				"to_seq":   3,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 2, Role: "user", Kind: proto.KindText, Text: "q1"},
					{ID: "a1", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "a1"},
				},
			}, nil
		})
		page, err := s.logicalHistory().Page(t.Context(), st, singleConv, durablehistory.Params{
			SessionID: "single-chat",
			Turns:     2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if page.FromSeq != nil {
			t.Fatalf("newest page must omit from_seq, got %d", *page.FromSeq)
		}
		if page.HasMore == nil || *page.HasMore || page.Partial {
			t.Fatalf("unexpected flags for complete newest page: %+v", page)
		}
	})

	t.Run("newest turns page derives truncated span from items when source omits from_seq and has_more is true", func(t *testing.T) {
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h1",
				"to_seq":   8,
				"has_more": true,
				"items": []proto.Item{
					{ID: "u2", Seq: 5, Role: "user", Kind: proto.KindText, Text: "q2"},
					{ID: "a2", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "a2"},
					{ID: "u3", Seq: 7, Role: "user", Kind: proto.KindText, Text: "q3"},
					{ID: "a3", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "a3"},
				},
			}, nil
		})
		page, err := s.logicalHistory().Page(t.Context(), st, singleConv, durablehistory.Params{
			SessionID: "single-chat",
			Turns:     2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if page.FromSeq != nil {
			t.Fatalf("newest page must omit from_seq, got %d", *page.FromSeq)
		}
		if page.HasMore == nil || !*page.HasMore {
			t.Fatalf("expected has_more=true, got %+v", page)
		}
		if page.Partial {
			t.Fatalf("expected partial=false for truncated node page without from_seq, got %+v", page)
		}
	})

	t.Run("strict newest page keeps from_seq", func(t *testing.T) {
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h1",
				"from_seq": 0,
				"to_seq":   3,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 2, Role: "user", Kind: proto.KindText, Text: "q1"},
					{ID: "a1", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "a1"},
				},
			}, nil
		})
		page, err := s.logicalHistory().Page(t.Context(), st, singleConv, durablehistory.Params{
			SessionID: "single-chat",
			Turns:     2,
			Strict:    true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if page.FromSeq == nil || *page.FromSeq != 0 {
			t.Fatalf("strict newest page must include from_seq=0, got %v", page.FromSeq)
		}
	})

	t.Run("newest turns page stops at truncated active segment instead of skipping its unread prefix", func(t *testing.T) {
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			var p durablehistory.Params
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if p.SessionID == "main-chat" {
				t.Fatalf("must not skip truncated active segment prefix into retired segment: %s", raw)
			}
			if p.SessionID == "target-chat" {
				return map[string]any{
					"history":  "h2",
					"to_seq":   11,
					"has_more": true,
					"items": []proto.Item{
						{ID: "u5", Seq: 10, Role: "user", Kind: proto.KindText, Text: "q5"},
						{ID: "a5", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "a5"},
					},
				}, nil
			}
			return nil, errors.New("unexpected session read")
		})
		page, err := s.logicalHistory().Page(t.Context(), st, conv, durablehistory.Params{
			SessionID: "main-chat",
			Turns:     2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 2 || page.Items[0].Seq != 16 || page.Items[1].Seq != 17 {
			t.Fatalf("expected truncated active segment items at seq 16..17, got %+v", page.Items)
		}
		if page.FromSeq != nil {
			t.Fatalf("newest page must omit from_seq, got %d", *page.FromSeq)
		}
		if page.ToSeq == nil || *page.ToSeq != 17 {
			t.Fatalf("expected to_seq=17, got %v", page.ToSeq)
		}
		if page.HasMore == nil || !*page.HasMore {
			t.Fatalf("expected has_more=true, got %+v", page)
		}
		if page.Partial {
			t.Fatalf("expected partial=false when stopping cleanly at truncated segment, got %+v", page)
		}
	})
}

func TestLogicalHistoryPagePartialFallbackGuardsSourceGeneration(t *testing.T) {
	f := newFakeHub().withMachine()
	seg := reloadSegment("seg-1", 1, "single-chat", "claude", "claude", "active")
	seg.SourceHistory = "h2"
	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "single-chat",
		History:   "logical-h2",
		Segments:  []logwire.Segment{seg},
	}

	newStore := func() *trackingLogicalStore {
		return &trackingLogicalStore{
			memLogicalStore: &memLogicalStore{
				convs: map[[2]string]*db.LogicalConversation{
					{"server", "single-chat"}: conv,
				},
			},
		}
	}

	t.Run("refuses mismatched-generation partial fallback without mutating observed source history", func(t *testing.T) {
		st := newStore()
		s := withSettings(t, f, newPageService(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h1",
				"partial":  true,
				"to_seq":   2,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "stale prompt"},
					{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "stale reply"},
				},
			}, nil
		})

		_, err := s.logicalHistory().Page(t.Context(), st, conv, durablehistory.Params{SessionID: "single-chat", Turns: 2})
		if err == nil {
			t.Fatal("expected mismatched-generation partial fallback to be refused")
		}
		st.mu.Lock()
		observed := append([]string(nil), st.observed...)
		st.mu.Unlock()
		if len(observed) != 0 {
			t.Fatalf("partial fallback must not call ObserveConversationSource, got %v", observed)
		}
	})

	t.Run("serves matching-generation partial fallback without calling ObserveConversationSource", func(t *testing.T) {
		st := newStore()
		s := withSettings(t, f, newPageService(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h2",
				"partial":  true,
				"fallback": true,
				"to_seq":   2,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "current prompt"},
					{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "current reply"},
				},
			}, nil
		})

		page, err := s.logicalHistory().Page(t.Context(), st, conv, durablehistory.Params{SessionID: "single-chat", Turns: 2})
		if err != nil {
			t.Fatalf("matching-generation partial fallback failed: %v", err)
		}
		if !page.Partial || !page.Fallback || len(page.Items) != 2 {
			t.Fatalf("expected partial fallback page with 2 items, got %+v", page)
		}
		st.mu.Lock()
		observed := append([]string(nil), st.observed...)
		st.mu.Unlock()
		if len(observed) != 0 {
			t.Fatalf("partial fallback must not call ObserveConversationSource, got %v", observed)
		}
	})
}

func TestLogicalHistoryProjectsCommittedToSeqAcrossGraduationAndRewind(t *testing.T) {
	f := newFakeHub().withMachine()
	frozenEnd := 6
	seg1 := reloadSegment("seg-1", 1, "main-chat", "claude", "claude", "retired")
	seg1.SourceHistory = "h1"
	seg1.Offset = 0
	seg1.FrozenEnd = &frozenEnd

	seg2 := reloadSegment("seg-2", 2, "target-chat", "agy", "agy", "active")
	seg2.SourceHistory = "agy:h1"
	seg2.Offset = 6

	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "main-chat",
		History:   "logical-h1",
		Segments:  []logwire.Segment{seg1, seg2},
	}
	st := &memLogicalStore{
		convs: map[[2]string]*db.LogicalConversation{
			{"server", "main-chat"}: conv,
		},
	}
	s := withSettings(t, f, newPageService(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))

	var sourcePage map[string]any
	f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		return sourcePage, nil
	})

	sourcePage = map[string]any{
		"history":          "agy:h1",
		"to_seq":           10,
		"committed_to_seq": 5,
		"has_more":         true,
		"items": []proto.Item{
			{ID: "u4", Seq: 4, Role: "user", Kind: proto.KindText, Text: "committed q"},
			{ID: "a4", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "committed a"},
			{ID: "u5", Seq: 6, Role: "user", Kind: proto.KindText, Text: "live q"},
			{ID: "syn", Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "live reply"},
		},
	}
	livePage, err := s.logicalHistory().Page(t.Context(), st, conv, durablehistory.Params{SessionID: "main-chat", Turns: 2})
	if err != nil {
		t.Fatal(err)
	}
	if livePage.CommittedToSeq == nil || *livePage.CommittedToSeq != 11 || livePage.ToSeq == nil || *livePage.ToSeq != 16 {
		t.Fatalf("expected projected committed_to_seq=11 below to_seq=16, got committed=%v to=%v", livePage.CommittedToSeq, livePage.ToSeq)
	}
	prevCommitted := *livePage.CommittedToSeq
	// A forward catch-up that reaches the active tail carries the same watermark (the frozen segment before it is skipped).
	after := 10
	forwardPage, err := s.logicalHistory().Page(t.Context(), st, conv, durablehistory.Params{SessionID: "main-chat", After: &after})
	if err != nil || forwardPage.CommittedToSeq == nil || *forwardPage.CommittedToSeq != 11 || len(forwardPage.Items) != 3 {
		t.Fatalf("expected forward committed_to_seq=11 with 3 items after seq 10, got %+v (%v)", forwardPage, err)
	}

	sourcePage = map[string]any{
		"history":  "agy:h2",
		"to_seq":   8,
		"has_more": true,
		"items": []proto.Item{
			{ID: "u4", Seq: 4, Role: "user", Kind: proto.KindText, Text: "committed q"},
			{ID: "a4", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "committed a"},
			{ID: "u5", Seq: 7, Role: "user", Kind: proto.KindText, Text: "live q"},
			{ID: "a5", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "exported reply"},
		},
	}
	graduatedPage, err := s.logicalHistory().Page(t.Context(), st, conv, durablehistory.Params{SessionID: "main-chat", Turns: 2})
	if err != nil {
		t.Fatal(err)
	}
	if graduatedPage.CommittedToSeq != nil || graduatedPage.ToSeq == nil || *graduatedPage.ToSeq != 14 || *graduatedPage.ToSeq < prevCommitted {
		t.Fatalf("expected no committed_to_seq and to_seq=14 >= %d after graduation, got %v, %v", prevCommitted, graduatedPage.CommittedToSeq, graduatedPage.ToSeq)
	}

	sourcePage = map[string]any{
		"history":  "agy:h3",
		"to_seq":   3,
		"has_more": true,
		"items": []proto.Item{
			{ID: "u3", Seq: 2, Role: "user", Kind: proto.KindText, Text: "earlier q"},
			{ID: "a3", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "earlier a"},
		},
	}
	rewoundPage, err := s.logicalHistory().Page(t.Context(), st, conv, durablehistory.Params{SessionID: "main-chat", Turns: 2})
	if err != nil {
		t.Fatal(err)
	}
	if rewoundPage.CommittedToSeq != nil || rewoundPage.ToSeq == nil || *rewoundPage.ToSeq != 9 || *rewoundPage.ToSeq >= prevCommitted {
		t.Fatalf("expected no committed_to_seq and to_seq=9 < %d on rewind, got %v, %v", prevCommitted, rewoundPage.CommittedToSeq, rewoundPage.ToSeq)
	}
}

// The root suite's narrow harness: a node-read function, the logical-conversation rows the page store needs, and the
// real history Component. It deliberately contains no assistant Service or fleet state machine.

const DeviceSessionItems = assistantwire.DeviceSessionItems

type pageAnswer func(context.Context, json.RawMessage) (any, error)

type pageHub struct {
	mu      sync.Mutex
	answers map[string]pageAnswer
}

func newFakeHub() *pageHub { return &pageHub{answers: map[string]pageAnswer{}} }

func (h *pageHub) withMachine() *pageHub { return h }

func (h *pageHub) setSessions(string, ...proto.Session) {}

func (h *pageHub) answerNode(method string, fn func(_ string, raw json.RawMessage) (any, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answers[method] = func(_ context.Context, raw json.RawMessage) (any, error) { return fn(method, raw) }
}

type pageHost struct {
	fakeHost
	hub *pageHub
}

func (h pageHost) ReadPhysical(ctx context.Context, _ string, method string, params any) (json.RawMessage, error) {
	h.hub.mu.Lock()
	answer := h.hub.answers[method]
	h.hub.mu.Unlock()
	if answer == nil {
		return nil, errors.New("unexpected physical read: " + method)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	out, err := answer(ctx, raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

type Store = ports.LogicalConversationStore

type Options struct {
	Hub   *pageHub
	Store func() Store
	Logf  func(format string, args ...any)
}

type Service struct {
	history *Component
	store   Store
}

func newPageService(o Options) *Service {
	base := &platformtest.FakeBase{}
	var st Store
	if o.Store != nil {
		st = o.Store()
		if ps, ok := st.(platform.Store); ok {
			base.SetStore(ps)
		}
	}
	h := pageHost{fakeHost: fakeHost{FakeBase: base}, hub: o.Hub}
	return &Service{history: New(h), store: st}
}

func withSettings(_ *testing.T, _ *pageHub, s *Service) *Service { return s }

func testLogf(t *testing.T) func(string, ...any) { return t.Logf }

func (s *Service) logicalHistory() *Component { return s.history }

type memLogicalStore struct {
	ports.LogicalConversationStore
	mu    sync.Mutex
	convs map[[2]string]*db.LogicalConversation
}

func (m *memLogicalStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.convs[[2]string{machine, session}]
	if c == nil {
		return nil, nil
	}
	cp := *c
	cp.Segments = append([]logwire.Segment(nil), c.Segments...)
	return &cp, nil
}

func (m *memLogicalStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.LogicalConversation, 0, len(m.convs))
	for _, c := range m.convs {
		cp := *c
		cp.Segments = append([]logwire.Segment(nil), c.Segments...)
		out = append(out, cp)
	}
	return out, nil
}

func (m *memLogicalStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}

type trackingLogicalStore struct {
	*memLogicalStore
	mu       sync.Mutex
	observed []string
}

func (m *trackingLogicalStore) ObserveConversationSource(_ context.Context, _, _, history string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observed = append(m.observed, history)
	return nil
}

func reloadSegment(id string, ordinal int, session, engine, launcher, state string) logwire.Segment {
	return logwire.Segment{ID: id, Ordinal: ordinal, MachineID: "server", SessionID: session, Engine: engine, Launcher: launcher, State: state}
}
