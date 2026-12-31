package logicalhistory

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"time"
)

// Physical notifications remain synchronization hints. Only an authoritative pull
// may change a source generation; a delayed notification cannot roll it back.
func (s *Component) NodeEvent(machine, event string, raw json.RawMessage) bool {
	if event == "session.items" {
		if stripped, changed := proto.StripSessionItemsPayloadMemoryInjectionsJSON(raw); changed {
			raw = stripped
		}
	}
	if event == "session.echo" {
		var receipt struct {
			ClientMsgID string `json:"client_msg_id"`
		}
		if json.Unmarshal(raw, &receipt) == nil && strings.HasPrefix(receipt.ClientMsgID, proto.A2ADeliveryPrefix) {
			return true // The Hub hands this receipt back to the physical node.
		}
	}
	s.historyFeed.HistorySignal(machine, event, raw)
	st, ok := s.host.Store().(LogicalConversationStore)
	if !ok {
		return s.devices.NodeEvent(machine, event, raw)
	}
	if event == "interaction.cancel" || event == "interaction.dismiss" {
		var p struct {
			ID        string `json:"id"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return false
		}
		if routes, ok := s.host.Store().(LogicalInteractionStore); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			route, err := routes.ConversationInteraction(ctx, p.ID)
			if err != nil {
				return false
			}
			if route != nil {
				if !s.devices.PhysicalSameMachine(machine, route.PhysicalMachine) || p.SessionID != "" && p.SessionID != route.PhysicalSession {
					return false
				}
				// One short read checks the card's route is still the active segment's; the event is applied with
				// no transaction open (#18578). A switch cannot pass a pending card, and deletion wins anyway.
				if c, err := CheckLogicalEpoch(ctx, st, route.MachineID, route.SessionID, route.Epoch); err == nil {
					if a, ok := c.Active(); ok && s.devices.PhysicalSameMachine(a.MachineID, route.PhysicalMachine) && a.SessionID == route.PhysicalSession {
						s.devices.NodeEvent(route.MachineID, event, raw)
					}
				}
				return false
			}
		}
	}
	if event == "sessions.changed" {
		if s.devices.DeviceLayer() == nil {
			return s.devices.NodeEvent(machine, event, raw)
		}
		// Capture the list on the device worker, but leave all database reads
		// and projections to the same FIFO as revisions and channel progress.
		s.logical.index.InvalidateCoalesced()
		s.logical.projCache.Invalidate()
		e := s.captureSessionListEvent(machine, time.Now())
		s.events.put(orderedTask{list: &e, run: func() { s.projectSessionLists(e) }})
		return false
	}
	if event == "sessions.revs" {
		// Do not block a node's reader on a write lock held by an in-flight RPC.
		s.historyFeed.InOrder(func() {
			ctx, cancel := context.WithTimeout(fleetinventory.BackgroundContext(context.Background()), 10*time.Second)
			defer cancel()
			byMachine, ok := histguard.ProjectRevs(raw, func(sid string, rev int64) (string, string, int64, bool) {
				c, err := s.host.LogicalConversation(ctx, st, machine, sid)
				if err != nil {
					return "", "", 0, false
				}
				if c == nil {
					return machine, sid, rev, true
				}
				a, found := c.Active()
				if !found || !s.devices.PhysicalSameMachine(a.MachineID, machine) || a.SessionID != sid || st.ObserveConversationRevision(ctx, a.MachineID, a.SessionID, rev) != nil {
					return "", "", 0, false
				}
				if c, err = s.host.LogicalConversation(ctx, st, machine, sid); err != nil || c == nil {
					return "", "", 0, false
				}
				return c.MachineID, c.SessionID, c.Revision, true
			})
			if !ok {
				return
			}
			s.logical.index.ApplyRevisions(machine, histguard.PhysicalRevisions(raw), byMachine)
			for root, revs := range byMachine {
				s.LogicalEmit(root, event, map[string]any{"revs": revs})
			}
		})
		return false
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(raw, &p) != nil {
		return s.devices.NodeEvent(machine, event, raw)
	}
	var sid string
	_ = json.Unmarshal(p["session_id"], &sid)
	if sid == "" {
		return s.devices.NodeEvent(machine, event, raw)
	}
	if parent, agent, ok := splitSubagent(sid); ok {
		return s.subagentEvent(st, machine, event, raw, parent, agent, p)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := s.host.LogicalConversation(ctx, st, machine, sid)
	if err != nil {
		return false
	}
	if c == nil {
		return s.devices.NodeEvent(machine, event, raw)
	}
	a, found := c.Active()
	if c.Deleted || !found || !s.devices.PhysicalSameMachine(a.MachineID, machine) || a.SessionID != sid {
		return false
	}
	var live []proto.Item
	if event == "session.items" {
		var page durablehistory.Page
		if json.Unmarshal(raw, &page) != nil {
			return false
		}
		if page.History != "" && a.SourceHistory != "" && page.History != a.SourceHistory {
			s.historyFeed.HistoryWake()
			s.refreshLogicalSourceHistory(st, machine, sid, page.History)
			return false
		}
		if !histguard.ProjectItemsPayload(p, page.Items, page.FromSeq, page.ToSeq, page.CommittedToSeq, a.Offset, c.History, c.ClearFloorSeq,
			func(it proto.Item) (proto.Item, bool, error) {
				projected, visible, err := logread.Project(a, it, c.MachineID, c.SessionID, c.History)
				if err == nil && visible {
					live = append(live, projected)
				}
				return projected, visible, err
			}, func(from, to int) (int, int, error) { return logread.Span(a, from, to) }) {
			return false
		}
	}
	projected, err := histguard.RewriteSessionIdentity(p, c.MachineID, c.SessionID)
	if err != nil {
		return false
	}
	if s.devices.NodeEvent(c.MachineID, event, projected) {
		projected = s.markLiveReplies(c.MachineID, c.SessionID, c.History, p, live, projected)
		s.host.Hub().Tell(devicewire.EventNode, devicewire.NodeEvent{MachineID: c.MachineID, Event: event, Params: projected})
	}
	return false
}

// captureSessionListEvent copies the device list and connection generation at event arrival. The projection must not
// read the newest list later: a reconnect or a newer whole list could otherwise be attributed to this event.
func (s *Component) captureSessionListEvent(machine string, at time.Time) sessionListEvent {
	physical := s.host.PhysicalDevices()
	if physical == nil {
		physical = s.devices.DeviceLayer()
	}
	event := sessionListEvent{machine: machine, at: at, listed: true}
	if snapshot, ok := physical.(interface {
		SessionListSnapshotState(string) ([]proto.Session, bool, bool, bool, time.Time, *byte, uint64)
	}); ok {
		list, known, listed, complete, conn, generation, revision := snapshot.SessionListSnapshotState(machine)
		if known {
			event.list, event.known = list, true
		}
		event.conn, event.generation = conn, generation
		event.listed, event.complete, event.revision = listed, complete, revision
		return event
	}

	conn, generation, listed, _ := currentConnection(physical, machine)
	event.conn, event.generation, event.listed = conn, generation, listed
	if list, known := physical.Sessions(machine); known {
		event.known = true
		event.list = append([]proto.Session(nil), list...)
	}
	return event
}

// projectSessionLists projects one event-bound list (and every logical root sharing a segment on it) after
// sessions.changed. It runs on the ordered InOrder queue, off the device event worker.
func (s *Component) projectSessionLists(event sessionListEvent) {
	machine := event.machine
	// The projection runs later on the ordered queue; the device layer may be gone by then.
	if s.devices.DeviceLayer() == nil {
		return
	}
	// A queued event from an older connection must not update the new connection's previous-row book. The new
	// connection's own first list remains the authority for reconnect stop verification.
	current := func() bool {
		physical := s.host.PhysicalDevices()
		return physical == nil || sameConnection(event, physical, machine)
	}
	if !current() {
		return
	}
	rows, index, err := s.ReadLogicalIndex(false, true)
	if err != nil {
		return
	}
	hasPendingLogical := false
	roots := map[string]bool{machine: true}
	for _, c := range rows {
		for _, seg := range c.Segments {
			if s.devices.PhysicalSameMachine(seg.MachineID, machine) {
				roots[c.MachineID] = true
				if c.Switch != nil || seg.ClosePending {
					hasPendingLogical = true
				}
			}
		}
	}
	// Project all affected roots from the fixed event snapshot and the alias lookup.
	sessions := s.eventSessions(event, rows, index)
	delivered := false
	var callbacks []func()
	p := Projection{
		at: event.at, revision: event.revision, full: len(roots) != 1,
		current: current, after: func(fn func()) { callbacks = append(callbacks, fn) },
	}
	for root := range roots {
		if list, known := sessions(root); known {
			if !current() {
				break
			}
			delivered = true
			s.settleReplyMarks(root, list)
			s.historyFeed.SetSessionsFromNode(root, list, p)
		}
	}
	for _, fn := range callbacks {
		fn()
	}
	if hasPendingLogical || !delivered {
		s.historyFeed.HistoryWake()
	}
}

func (s *Component) eventSessions(event sessionListEvent, rows []db.LogicalConversation, index map[[2]string]*db.LogicalConversation) func(string) ([]proto.Session, bool) {
	if d, ok := s.devices.DeviceLayer().(*LogicalDevices); ok {
		event.byID = make(map[string]int, len(event.list))
		for i := range event.list {
			event.byID[event.list[i].SessionID] = i
		}
		return func(root string) ([]proto.Session, bool) {
			list, known, _, _, _ := d.projectSessionsStateFromPhysical(nil, root, &event, rows, index, nil)
			return list, known
		}
	}
	// The event list belongs to event.machine. Other machines in a cross-machine logical root keep the parent's
	// device-layer read; only the event's own list is bound to this arrival.
	return func(root string) ([]proto.Session, bool) {
		if root == event.machine || s.devices.PhysicalSameMachine(root, event.machine) {
			return append([]proto.Session(nil), event.list...), event.known
		}
		return s.devices.DeviceLayer().Sessions(root)
	}
}

func (c *Component) LogicalEmit(machine, event string, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	if c.devices.NodeEvent(machine, event, raw) {
		c.host.Hub().Tell(devicewire.EventNode, devicewire.NodeEvent{MachineID: machine, Event: event, Params: raw})
	}
}

// Rebind subscriptions after the committed epoch, including channels' follows.
// A zero-width bridge preserves the shared integer boundary for an idle target.
func (s *Component) LogicalRebind(ctx context.Context, c *db.LogicalConversation) {
	if c == nil {
		return
	}
	ctx = context.WithValue(ctx, LogicalTransportKey{}, nil)
	s.LogicalChanged()
	if publisher, ok := s.PhysicalDevices().(interface{ ReportState() }); ok {
		publisher.ReportState()
	}
	a, ok := c.Active()
	if !ok {
		return
	}
	for _, retired := range c.Segments {
		if retired.State == "retired" || retired.State == "abandoned" {
			_, _ = s.devices.PhysicalCall(ctx, PhysicalSwitch, 0, nil, retired.MachineID, "session.unwatch", map[string]any{"session_id": retired.SessionID})
			if physical := s.PhysicalDevices(); physical != nil {
				_ = physical.Follow(ctx, retired.MachineID, retired.SessionID, false)
			}
		}
	}
	if c.Epoch > 1 || len(c.Segments) > 1 {
		_, _ = s.devices.PhysicalCall(ctx, PhysicalSwitch, c.Epoch, nil, a.MachineID, "assistant.segment.restore", map[string]any{"session_id": a.SessionID})
	}
	s.logical.mu.Lock()
	watch := append(json.RawMessage(nil), s.logical.watches[[2]string{c.MachineID, c.SessionID}]...)
	s.logical.mu.Unlock()
	if len(watch) > 0 {
		_, _ = s.devices.PhysicalCall(ctx, PhysicalSwitch, c.Epoch, nil, a.MachineID, "session.watch", histguard.RewriteWatchParams(watch, a.SessionID, a.SourceHistory))
	}
	if s.devices.Followed(c.MachineID, c.SessionID) {
		_ = s.PhysicalDevices().Follow(ctx, a.MachineID, a.SessionID, true)
	}
	s.rebindSubagents(ctx, c, a)
	s.LogicalEmit(c.MachineID, "session.items", histguard.BridgeEvent(c.SessionID, c.History, a.Offset, c.ClearFloorSeq))
	if s.devices.DeviceLayer() != nil {
		if list, known := s.devices.DeviceLayer().Sessions(c.MachineID); known {
			s.historyFeed.SetSessionsFromNode(c.MachineID, list, FullProjection())
		}
	}
	s.historyFeed.PublishSoon()
}

func (s *Component) ActiveLogicalState(ctx context.Context, st LogicalConversationStore, machine, sid string) (histguard.ActiveLogicalState, bool) {
	c, err := s.host.LogicalConversation(ctx, st, machine, sid)
	if err != nil || c == nil || c.Deleted {
		return histguard.ActiveLogicalState{}, false
	}
	a, ok := c.Active()
	if !ok || !s.devices.PhysicalSameMachine(a.MachineID, machine) || a.SessionID != sid {
		return histguard.ActiveLogicalState{}, false
	}
	return histguard.NewActiveLogicalState(
		c.MachineID, c.SessionID, c.History, c.ClearFloorSeq,
		a.MachineID, a.SessionID, a.SourceHistory, a.Offset,
	), true
}

func (s *Component) refreshLogicalSourceHistory(st LogicalConversationStore, machine, sid, hint string) {
	s.historyFeed.InOrder(func() {
		ctx, cancel := context.WithTimeout(s.host.RunCtx(), 3*time.Second)
		defer cancel()
		histguard.RefreshSourceHistory(ctx, hint,
			func(c context.Context) (histguard.ActiveLogicalState, bool) {
				return s.ActiveLogicalState(c, st, machine, sid)
			},
			func(c context.Context, m, sID string) (json.RawMessage, error) {
				return s.devices.PhysicalCall(c, PhysicalReadOnly, 0, nil, m, assistantwire.DeviceSessionItems, map[string]any{"session_id": sID, "limit": 1, "lazy_images": true})
			},
			st.ObserveConversationSource, s.LogicalChanged,
			func(m string, payload map[string]any) { s.LogicalEmit(m, "session.items", payload) },
		)
	})
}
