package assistant

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of logical history (internal/assistant/logicalhistory): a logical conversation's history read across
// its segments, and the branches a conversation's rewinds and edits leave. The adapter answers what the component asks
// of the rest of the assistant in the component's own words, so it names no type of the root's settings, tasks or
// physical calls. Below it are forwarders for the files the move leaves unchanged that still use the old root names.

// logicalHistoryRef is the Service field that holds the component (Service.branches), made on first use.
type logicalHistoryRef = atomic.Pointer[logicalhistory.Component]

// logicalHistory is the Service's logical history component. A Service gets it at its first use, a Service a test
// builds as a literal too, with the empty branch book the Service's own field had before the move.
func (s *Service) logicalHistory() *logicalhistory.Component {
	if c := s.branches.Load(); c != nil {
		return c
	}
	h := logicalHistoryHost{s, s, s}
	s.branches.CompareAndSwap(nil, logicalhistory.New(h, h, logicalhistory.WithPendingInteractions(s.pendingInteractionsForSession), logicalhistory.WithOpenPlanIDs(s.openPlanIDsForSession)))
	return s.branches.Load()
}

// logicalHistoryHost is the logical history component's Host: the Service it forwards to, held in a field so that the
// compiler writes the adapter no wrapper for each of the Service's methods.
type logicalHistoryHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ logicalhistory.Host = logicalHistoryHost{}

func (h logicalHistoryHost) CachedFeed(conversation string, ids []proto.FeedID) []FeedItem {
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[string(id)] = true
	}
	var items []FeedItem
	h.s.tasks.mu.Lock()
	for _, it := range h.s.tasks.feed[conversation] {
		if want[it.ID] {
			items = append(items, it)
		}
	}
	h.s.tasks.mu.Unlock()
	return items
}

func (h logicalHistoryHost) Canonical(machine string) string { return h.s.canonical(machine) }

func (h logicalHistoryHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h logicalHistoryHost) Handoff(summary string, recent []prompts.HandoffTurn, partial bool) (json.RawMessage, error) {
	m := mainHandoff{Summary: summary, Partial: partial}
	for _, t := range recent {
		m.Recent = append(m.Recent, struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}{t.Role, t.Text})
	}
	return json.Marshal(boundLogicalHandoff(m))
}

func (h logicalHistoryHost) HiddenFromExtension(ctx context.Context, id string) bool {
	return h.s.feedHiddenFromExtension(ctx, id)
}

func (h logicalHistoryHost) HistoryAnswer(ctx context.Context, machine string, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	return h.s.historyCall(ctx, machine, method, raw)
}

func (h logicalHistoryHost) HistoryRewound(machine string, sid string) {
	h.s.historyChanged(machine, sid)
	h.s.historyWake()
}

func (h logicalHistoryHost) Hub() Hub { return h.s.hub }

func (h logicalHistoryHost) IsMain(ctx context.Context, machine string, sid string) bool {
	cfg := h.s.settings(ctx)
	return sid == cfg.Main && (machine == "" || machine == cfg.mainRouteMachine())
}

func (h logicalHistoryHost) ListedSession(ctx context.Context, machine string, sid string) (proto.Session, bool) {
	return h.s.historySession(ctx, machine, sid)
}

func (h logicalHistoryHost) LogicalChanged() { h.s.logicalHistory().LogicalChanged() }

func (h logicalHistoryHost) LogicalConversation(ctx context.Context, st logicalhistory.LogicalConversationStore, machine string, session string) (*db.LogicalConversation, error) {
	return h.s.physicalLogicalConversation(ctx, st, machine, session)
}

func (h logicalHistoryHost) LogicalRewind(ctx context.Context, machine string, call devicewire.NodeCall) (json.RawMessage, bool, error) {
	return h.s.logicalCall(context.WithValue(ctx, logicalTransportKey{}, call), machine, call.Method, call.Params)
}

func (h logicalHistoryHost) MissingTranscript(err error) bool {
	return logicalhistory.IsMissingTranscriptErr(err)
}

func (h logicalHistoryHost) PhysicalDevices() Devices { return h.s.logicalHistory().PhysicalDevices() }

func (h logicalHistoryHost) PresentFeed(ctx context.Context, items []FeedItem) {
	for i, item := range items {
		items[i] = h.s.presentFeedItem(ctx, readTaskNotice(item), nil)
	}
	h.s.settleCards(ctx, items)
	h.s.fileCards(ctx, items)
}

func (h logicalHistoryHost) RawFeed(ctx context.Context, conversation string, since time.Time) ([]FeedItem, error) {
	return h.s.rawFeed(ctx, conversation, since)
}

func (h logicalHistoryHost) ReadPhysical(ctx context.Context, machine string, method string, params any) (json.RawMessage, error) {
	return h.s.logicalPhysical(readOnlyPhysical(ctx), machine, method, params)
}

func (h logicalHistoryHost) Refusal(ctx context.Context, code string) error {
	return logicalRefusal(ctx, code)
}

func (h logicalHistoryHost) SupersedeQuotes(ctx context.Context, conversation string, truncatedIDs []string) {
	h.s.supersedeQuotes(ctx, conversation, truncatedIDs)
}

func (h logicalHistoryHost) Supervises(ctx context.Context, id string) bool {
	return h.s.supervises(ctx, id)
}

func (h logicalHistoryHost) UnwrittenSegmentReadable(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	return h.s.logicalHistory().IsUnwrittenSegmentReadable(ctx, c, seg)
}

// Forwarders for the files the move leaves unchanged that still use logical history's old root names; they are the
// move's debt, listed in logicalhistory.map's header. visibleSegments and physicalHistoryCall serve files of the
// to-do, task and supervise lane (#19908: supervise_owner_result.go, todo_context_snapshot.go) until that lane can
// name the component, and visibleSegments also conversations_switch_fresh_segment_test.go, whose import of the
// component would add a root test line. physicalHistoryCall, logicalHistoryPage and logicalFullItem serve the topics
// component's adapter (topics_wire.go), and logicalPageLimit, a one-line copy over histguard's, the root's topics
// test (conversation_topics_test.go), until those files are next edited.
func visibleSegments(c *db.LogicalConversation) []logwire.Segment {
	return logicalhistory.VisibleSegments(c)
}
func (s *Service) physicalHistoryCall(ctx context.Context, machine, method string, p any, out any) error {
	return s.logicalHistory().PhysicalCall(ctx, machine, method, p, out)
}
func (s *Service) logicalHistoryPage(ctx context.Context, st logicalhistory.LogicalConversationStore, c *db.LogicalConversation, p historyParams) (historyPage, error) {
	return s.logicalHistory().Page(ctx, st, c, p)
}
func (s *Service) logicalFullItem(ctx context.Context, c *db.LogicalConversation, method string, p historyParams) (json.RawMessage, error) {
	return s.logicalHistory().FullItem(ctx, c, method, p)
}
func logicalPageLimit(p historyParams) int {
	return histguard.LogicalPageLimit(p.Through != nil, p.After != nil, p.Turns, p.Limit)
}
