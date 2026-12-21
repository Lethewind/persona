package assistant

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of durable conversation history (internal/assistant/durablehistory; docs/assistant/assistant.md
// "Durable assistant history"): what the component reads of the fleet, the settings and the logical conversations,
// and what stays here for the rest of the package: the names it reads durable history by, the read marks, the page
// meta that files of the to-do, task and supervise lane read, and the loop that also runs the logical,
// conversation-switch and machine-fallback sweeps.

// durableHistoryRef is the Service field that holds the component (Service.history), made on first use.
type durableHistoryRef = atomic.Pointer[durablehistory.Component]

// durableHistory is the Service's durable history component. A Service gets it at its first use, a Service a test
// builds as a literal too, with the empty book the Service's own field had before the move.
func (s *Service) durableHistory() *durablehistory.Component {
	if c := s.history.Load(); c != nil {
		return c
	}
	s.history.CompareAndSwap(nil, durablehistory.New(durableHistoryHost{s, s, s}, durablehistory.WithPendingInteractions(s.pendingInteractionsForSession), durablehistory.WithOpenPlanIDs(s.openPlanIDsForSession)))
	return s.history.Load()
}

// The names the rest of the package reads durable history by, each forwarding to the component so that its callers
// compile unchanged. They are the move's debt, listed in durablehistory.map's header: each goes once its callers name
// the component themselves (durablehistory.X, s.durableHistory().X).

// Read by files of the to-do, task and supervise lane (#19908), which the move leaves as they are; these go when that
// lane can name the component. The three types: supervise_owner_result.go, supervise_owner_compact.go,
// organization_snapshot_sources.go, todo_context_snapshot.go and their tests; the four methods:
// supervise_owner_result.go.
type (
	conversationHistoryStore = durablehistory.PageStore
	historyPage              = durablehistory.Page
	historyParams            = durablehistory.Params
)

func (s *Service) historyDB(ctx context.Context) conversationHistoryStore {
	return s.durableHistory().DB(ctx)
}
func (s *Service) historyDirty(k searchKey) bool {
	return s.durableHistory().Dirty(k.machine, k.session)
}
func (s *Service) historyDurableRead(ctx context.Context) (context.Context, context.CancelFunc) {
	return s.durableHistory().DurableRead(ctx)
}
func (s *Service) historyMachineOffline(ctx context.Context, machine string) bool {
	return s.durableHistory().MachineOffline(ctx, machine)
}

// Read only by files outside #19908's lane: kept so that the move changes none of them (historyWake alone has a dozen)
// and the root's tests keep their lines; a caller names the component when it is next edited.
const (
	conversationHistoryKey = durablehistory.SettingKey
	historyProbeInterval   = durablehistory.ProbeInterval
)

var (
	errHistoryGenerationUnavailable = durablehistory.ErrGenerationUnavailable
	isConversationDeletedErr        = durablehistory.IsConversationDeleted
)

func (s *Service) historyCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	if !searchindex.IsBackgroundCall(ctx) {
		done := s.searchIndex().ForegroundRead()
		defer done()
	}
	return s.durableHistory().Answer(ctx, machine, method, raw)
}
func (s *Service) historyKnown(ctx context.Context, machine, sid string) bool {
	return s.durableHistory().Known(ctx, machine, sid)
}
func (s *Service) historySharedRead(ctx context.Context, machine string, params map[string]any) (historyPage, error) {
	return s.durableHistory().SharedRead(ctx, machine, params)
}
func (s *Service) historySignal(machine, event string, raw json.RawMessage) {
	s.durableHistory().Signal(machine, event, raw)
}
func (s *Service) historySource(ctx context.Context, machine, method string, params, out any) error {
	return s.durableHistory().Source(ctx, machine, method, params, out)
}
func (s *Service) historySweep(ctx context.Context, st conversationHistoryStore) {
	s.durableHistory().Sweep(ctx, st)
}
func (s *Service) historySync(ctx context.Context, st conversationHistoryStore, machine string, c proto.Session) error {
	if err := s.durableHistory().Sync(ctx, st, machine, c); err != nil {
		return err
	}
	s.adoptSyncedSpaceConversation(ctx, st, machine, c)
	return nil
}
func (s *Service) historyWake()                       { s.durableHistory().Wake() }
func (s *Service) historyChanged(machine, sid string) { s.durableHistory().MarkChanged(machine, sid) }

// The read marks durable history shares with the logical layer (histguard): a synchronization read of the source, a
// call routed to one physical source of a logical conversation, a sweep that keeps only logical conversations' sources.
type historySourceKey = histguard.SourceKey
type logicalSourceKey = histguard.LogicalSourceKey
type logicalHistoryOnlyKey = histguard.LogicalHistoryOnlyKey

// withLiveHistoryRead and withFrozenSegmentRead delegate to histguard so internal/assistant stays thin.
func withLiveHistoryRead(ctx context.Context) context.Context { return histguard.WithLiveRead(ctx) }
func withFrozenSegmentRead(ctx context.Context, history string, end int) context.Context {
	return histguard.WithFrozenSegment(ctx, history, end)
}

// historyPageMeta separates coverage/staleness partiality from per-item payload
// truncation on internal durable history reads without changing the wire semantics
// of historyPage.Partial.
type historyPageMeta struct {
	observed          bool
	coveragePartial   bool
	payloadIncomplete bool
}

func withHistoryPageMeta(ctx context.Context, meta *historyPageMeta) context.Context {
	return histguard.WithPageMeta(ctx, func(coveragePartial, payloadIncomplete bool) {
		if meta != nil {
			meta.observed, meta.coveragePartial, meta.payloadIncomplete = true, coveragePartial, payloadIncomplete
		}
	})
}
func (s *Service) historySession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if s.devs != nil {
		if c, ok := s.logicalHistory().PhysicalDevices().Session(machine, sid); ok {
			if m, exists := s.fleetMachine(machine); exists {
				c.Assistant = m.isAssistant(c)
			}
			return c, true
		}
		// Never fall back to logicalDevices.Session on physical segment reads:
		// the logical row carries the active tail segment's revision, not the retired root's.
		if _, wrapped := s.devs.(*logicalhistory.LogicalDevices); wrapped && ctx.Value(logicalSourceKey{}) != nil {
			return proto.Session{}, false
		}
	}
	return s.session(ctx, machine, sid)
}

// historyEligible never enrolls a coding Agent merely because its launcher runs assistants, listed or quiet (#28304).
func (s *Service) historyEligible(ctx context.Context, machine, sid string) bool {
	if sid == "" || s.conversationAvailable(ctx, machine, sid) != nil {
		return false
	}
	cfg := s.settings(ctx)
	if s.isShadowedAssistant(cfg, machine, sid) {
		return false
	}
	if c, ok := s.historySession(ctx, machine, sid); ok {
		return c.Assistant && c.PaneID == ""
	}
	if c, ok := s.durableHistory().Quiet(machine, sid); ok { // its machine lists it no more: judged as a listed one
		m, known := s.fleetMachine(machine)
		return c.PaneID == "" && (known && m.isAssistant(c) || !known && c.Assistant)
	}
	return sid == cfg.Main && machine == cfg.mainRouteMachine()
}
func intValue(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// historyLoop does bounded revision-driven pulls, without a session subscription
// or a connected UI. It also catches up after manager/node reconnects and rollback.
func (s *Service) historyLoop(ctx context.Context) {
	if _, ok := s.store().(conversationHistoryStore); !ok {
		return
	}
	s.historyWake()
	wake := s.durableHistory().Wakes()
	for {
		s.logicalSweep(ctx)
		s.convswitch().Wake()
		s.machineFallbackSweep(ctx, time.Now())
		if st := s.historyDB(ctx); st != nil {
			s.historySweep(ctx, st)
		} else if st, ok := s.store().(conversationHistoryStore); ok {
			rows, _, err := s.logicalHistory().ReadLogicalIndex(false)
			if err == nil && len(rows) > 0 {
				syncCtx := context.WithValue(context.WithValue(ctx, logicalSourceKey{}, true), logicalHistoryOnlyKey{}, true)
				s.historySweep(syncCtx, st)
			}
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
		// Multiple revisions in one burst share a pull, and source reads stay bounded.
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// durableHistoryHost is the durable history component's Host: the Service it forwards to, held in a field
// (platform_host.go says why).
type durableHistoryHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ durablehistory.Host = durableHistoryHost{}

func (h durableHistoryHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}
func (h durableHistoryHost) Eligible(ctx context.Context, machine, sid string) bool {
	return h.s.historyEligible(ctx, machine, sid)
}
func (h durableHistoryHost) ListedSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.s.historySession(ctx, machine, sid)
}

// AfterHistorySync is the production Sweep/Sync retry for a Space conversation whose first durable page did not exist
// when it was registered. The optional durablehistory hook calls it after a successful page write.
func (h durableHistoryHost) AfterHistorySync(ctx context.Context, st durablehistory.PageStore, machine string, c proto.Session) {
	h.s.adoptSyncedSpaceConversation(ctx, st, machine, c)
}
func (h durableHistoryHost) PhysicalAliases(machine string) []string {
	return h.s.physicalAliases(machine)
}
func (h durableHistoryHost) SameMachine(a, b string) bool { return h.s.physicalSameMachine(a, b) }

// ListedSessions are machine's sessions as the history sweep reads them: the physical list, each marked an
// assistant's by its machine; false when the machine lists none.
func (h durableHistoryHost) ListedSessions(ctx context.Context, machine string) ([]proto.Session, bool) {
	s := h.s
	if physical := s.logicalHistory().PhysicalDevices(); physical != nil {
		list, known := physical.Sessions(machine)
		if !known {
			return nil, false
		}
		if m, ok := s.fleetMachine(machine); ok {
			for i := range list {
				list[i].Assistant = m.isAssistant(list[i])
			}
		}
		return list, true
	}
	list, err := s.sessions(ctx, machine)
	return list, err == nil
}

// Shadows says, with the settings as they are now, whether an assistant conversation is shadowed by another, so the
// history sweep leaves it alone.
func (h durableHistoryHost) Shadows(ctx context.Context) func(machine, sid string) bool {
	cfg := h.s.settings(ctx)
	return func(machine, sid string) bool { return h.s.isShadowedAssistant(cfg, machine, sid) }
}

// LogicalConversation is the logical conversation machine's physical session sid belongs to; nil without one or
// without a store that keeps them.
func (h durableHistoryHost) LogicalConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	if logical, ok := h.s.store().(logicalhistory.LogicalConversationStore); ok {
		return h.s.physicalLogicalConversation(ctx, logical, machine, sid)
	}
	return nil, nil
}

// ObserveLogical tells the logical conversation machine's session sid belongs to that durable history stored its
// history up to end at revision (previous: the generation stored before); nothing without a store that keeps logical
// conversations.
func (h durableHistoryHost) ObserveLogical(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error {
	s := h.s
	logical, ok := s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return nil
	}
	if err := histguard.ObserveLogicalSource(ctx, previous, history, end,
		func(cctx context.Context) (histguard.ActiveLogicalState, bool) {
			return s.logicalHistory().ActiveLogicalState(cctx, logical, machine, sid)
		},
		func(cctx context.Context) error {
			return logical.ObserveConversationSource(cctx, machine, sid, history)
		},
		s.logicalHistory().LogicalChanged, func(m string, payload map[string]any) { s.logicalHistory().LogicalEmit(m, "session.items", payload) }); err != nil {
		return err
	}
	if err := logical.ObserveConversationRevision(ctx, machine, sid, revision); err != nil {
		return err
	}
	// A revision-only sweep keeps the source revision immediately visible; the TTL refreshes the root revision and activity.
	s.logicalHistory().ApplyIndexRevisions(machine, map[string]int64{sid: revision})
	return nil
}
