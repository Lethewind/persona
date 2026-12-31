package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"maps"
	"strings"
	"sync"
	"time"
)

// The store's logical conversations; a component names them from internal/assistant/ports.
type (
	LogicalConversationStore = ports.LogicalConversationStore
	LogicalSwitchStore       = ports.LogicalSwitchStore
)

type LogicalModesStore interface {
	SetConversationSegmentModes(context.Context, string, string, int64, string, *string, *string, *string) error
}

type LogicalDeviceState struct {
	index      fleetinventory.Index
	mu         sync.Mutex
	running    map[[2]string]bool
	sweepAfter [2]string
	watches    map[[2]string]json.RawMessage
	// subagentWatches and subagentFollows are bound by public id (logical_subagents.go).
	subagentWatches, subagentFollows map[[2]string]subagentBinding
	// recentStarts keeps newly started assistant conversations visible until the node's full sessions.list catches up.
	recentStarts fleetinventory.RecentStarts
	projCache    projectionCache
}

// SetSessionWatch records (watch) or clears (unwatch) one session.watch payload under the state lock.
func (c *Component) SetSessionWatch(machine, id string, raw json.RawMessage, watch bool) {
	c.logical.mu.Lock()
	defer c.logical.mu.Unlock()
	k := [2]string{machine, id}
	if c.logical.watches == nil {
		c.logical.watches = map[[2]string]json.RawMessage{}
	}
	if watch {
		c.logical.watches[k] = append(json.RawMessage(nil), raw...)
	} else {
		delete(c.logical.watches, k)
	}
}

func (c *Component) SweepResumeKey() [2]string {
	c.logical.mu.Lock()
	defer c.logical.mu.Unlock()
	return c.logical.sweepAfter
}

// BeginSweep admits key: cap=true at the running limit, busy=true when already running, otherwise admitted.
func (c *Component) BeginSweep(key [2]string, limit int) (cap, busy bool) {
	c.logical.mu.Lock()
	defer c.logical.mu.Unlock()
	if len(c.logical.running) >= limit {
		return true, false
	}
	if c.logical.running == nil {
		c.logical.running = map[[2]string]bool{}
	}
	if c.logical.running[key] {
		return false, true
	}
	c.logical.running[key] = true
	c.logical.sweepAfter = key
	return false, false
}

func (c *Component) EndSweep(key [2]string) {
	c.logical.mu.Lock()
	delete(c.logical.running, key)
	c.logical.mu.Unlock()
}
func (c *Component) SweepIdle() bool {
	c.logical.mu.Lock()
	defer c.logical.mu.Unlock()
	return len(c.logical.running) == 0
}
func (c *Component) ApplyIndexRevisions(machine string, revisions map[string]int64) {
	c.logical.index.ApplyRevisions(machine, revisions, nil)
}
func (c *Component) SetIndexReadTimeout(d time.Duration) { c.logical.index.SetReadTimeout(d) }
func (c *Component) ResetDeviceState()                   { c.logical = LogicalDeviceState{} }

// LogicalIndex is for display projections. Callers that act on the index or make a
// fail-closed decision use readLogicalIndex(false). Execution still checks Postgres leases.
func (c *Component) LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return c.ReadLogicalIndex(true)
}

// ReadLogicalIndex reads the index; coalesce lets soft list/revision invalidations use the TTL snapshot, never structural ones.
func (c *Component) ReadLogicalIndex(useLastGood bool, coalesce ...bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	st, ok := c.host.Store().(LogicalConversationStore)
	if !ok {
		return nil, nil, nil
	}
	if len(coalesce) > 0 && coalesce[0] {
		return c.logical.index.ReadCoalesced(useLastGood, st.LogicalConversations, c.host.Logf)
	}
	return c.logical.index.Read(useLastGood, st.LogicalConversations, c.host.Logf)
}

func (c *Component) LogicalChanged() {
	c.logical.index.Invalidate()
	c.logical.projCache.Invalidate()
	if c.historyFeed != nil {
		c.historyFeed.ForgetSearchRefusals()
	}
}

// ForgetRecentStart clears any temporary started-session fallback for sid.
func (c *Component) ForgetRecentStart(machine, sid string) {
	var sameMachine func(string, string) bool
	if c.devices != nil {
		if ld, ok := c.devices.DeviceLayer().(*LogicalDevices); ok {
			if machine != "" {
				machine = ld.Devices.Canonical(machine)
			}
			sameMachine = ld.sameMachine
		}
	}
	c.logical.recentStarts.Forget(machine, sid, sameMachine)
}

// ConversationDeleted clears any retained recent-start entry for sid and
// invalidates the logical conversation index.
func (c *Component) ConversationDeleted(machine, sid string) {
	c.ForgetRecentStart(machine, sid)
	c.LogicalChanged()
}

// LogicalIndexCached returns the in-memory logical conversation projection without touching
// Postgres. Used by transaction-boundary guards (taskCloseWorkSnapshot, ownerResultDelivery)
// that must never re-enter the DB pool (#18578).
func (c *Component) LogicalIndexCached() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) {
	return c.logical.index.Cached()
}

// RefreshLogicalIndex warms the in-memory logical conversation projection before entering a
// DB transaction whose commit-boundary guard reads live device/session state.
func (c *Component) RefreshLogicalIndex() {
	_, _, _ = c.ReadLogicalIndex(false)
}

// DeviceSummaryNoDB reads a machine's live online summary strictly from memory, consulting the
// cached logical index instead of querying Postgres when s.devs is a *logicalDevices wrapper.
func (c *Component) DeviceSummaryNoDB(machine string) (devices.Summary, bool) {
	if c.devices.DeviceLayer() == nil {
		return devices.Summary{}, false
	}
	ld, ok := c.devices.DeviceLayer().(*LogicalDevices)
	if !ok {
		return c.devices.DeviceLayer().Summary(machine)
	}
	if m, found := fleetinventory.ResolvePhysicalSummary(machine, ld.Canonical, ld.Devices.Summary, ld.liveTarget); found {
		return m, true
	}
	rows, _ := c.LogicalIndexCached()
	return fleetinventory.ProjectedSummary(rows, machine, ld.Devices.Summary)
}

// NodeSessionNoDB reads a session's live state strictly from memory, consulting the cached
// logical index instead of querying Postgres when s.devs is a *logicalDevices wrapper.
func (s *Component) NodeSessionNoDB(machine, session string) (proto.Session, bool) {
	if s.devices.DeviceLayer() == nil {
		return proto.Session{}, false
	}
	ld, ok := s.devices.DeviceLayer().(*LogicalDevices)
	if !ok {
		return s.devices.DeviceLayer().Session(machine, session)
	}
	_, index := s.LogicalIndexCached()
	if index != nil {
		if c, err := s.devices.PhysicalLogicalIndex(index, machine, session); err == nil && c != nil {
			if !ld.namesRoot(c, machine, session) {
				return proto.Session{}, false
			}
			return ld.logicalRow(c, false)
		}
	}
	return ld.Devices.Session(machine, session)
}

// logicalDevices is s.devs when the store keeps logical conversations. Embedding the Devices interface promotes only
// its methods, so optional capabilities (nodeAnnouncer, mcpWaitNotifier, machinetools.Redeployer, ReportState) are asked of
// PhysicalDevices(): asked of s.devs they would never be found (#12928). QueryNodeTraces is explicitly forwarded so
// bus.NodeTraceQuerier assertions through BusOptions.Devices keep working (#39717). It is unexported; LogicalDevices is
// its exported alias so the application package declares no exported record with an exported field.
type logicalDevices struct {
	ports.Devices
	s *Component
}

var _ bus.NodeTraceQuerier = (*logicalDevices)(nil)

// LogicalDevices is the exported name for the logical device wrapper the root builds and type-asserts.
type LogicalDevices = logicalDevices

// NewLogicalDevices wraps physical devices with the component's logical projection.
func NewLogicalDevices(devices ports.Devices, c *Component) *LogicalDevices {
	return &logicalDevices{Devices: devices, s: c}
}

// QueryNodeTraces delegates node-level causal trace fan-out to the wrapped physical devices so
// bus.NodeTraceQuerier assertions through logicalDevices preserve node spans and source statuses.
func (d *logicalDevices) QueryNodeTraces(ctx context.Context, q assistantwire.TraceQuery) ([]assistantwire.TraceSpan, []assistantwire.TraceSourceStatus, bool) {
	if d == nil {
		return nil, nil, false
	}
	if tq, ok := d.Devices.(bus.NodeTraceQuerier); ok {
		return tq.QueryNodeTraces(ctx, q)
	}
	return nil, nil, false
}

func (c *Component) PhysicalDevices() ports.Devices {
	if d, ok := c.devices.DeviceLayer().(*LogicalDevices); ok {
		return d.Devices
	}
	return c.devices.DeviceLayer()
}

// ReconnectGrace identifies a retained device snapshot, which can report online
// while a source read would wait for the new connection.
func (c *Component) ReconnectGrace(machine string) bool {
	if d := c.PhysicalDevices(); d != nil {
		shown, ok := d.Shown(machine)
		return ok && time.Now().Before(shown.Until)
	}
	return false
}

// Connected says whether machine's own node is connected to this process now and has listed its sessions on that
// connection: neither a reconnect grace nor another computer a conversation moved to counts.
func (c *Component) Connected(machine string) bool {
	d := c.PhysicalDevices()
	return d != nil && machine != "" && fleetinventory.CurrentConnectionFresh(d, machine)
}

// RootMachine is the id c is registered under when machine names the same computer (conversationhistory.RootMachine).
func (c *Component) RootMachine(root *db.LogicalConversation, machine, session string) string {
	return conversationhistory.RootMachine(c.PhysicalDevices(), root, machine, session)
}

// ReceiptRoute says where a delivery addressed to machine's physical session goes when session.get may hide it while
// its node still lists it (A2A receipts, #29537). A private segment of a live conversation answers under the
// conversation's public root, which session.get lists and logical sends accept. A segment of a deleted conversation,
// or of one with no active segment, is hidden for good. Anything else, an unreadable index included, is the session
// itself and not hidden.
func (c *Component) ReceiptRoute(machine, session string) (rootMachine, rootSession string, hidden bool) {
	_, index, err := c.ReadLogicalIndex(false)
	if err != nil {
		return machine, session, false
	}
	conv, err := c.devices.PhysicalLogicalIndex(index, machine, session)
	if err != nil || conv == nil {
		return machine, session, false
	}
	_, live := conv.Active()
	if live = live && !conv.Deleted; !live || c.RootMachine(conv, machine, session) == conv.MachineID && conv.SessionID == session {
		return machine, session, !live
	}
	return conv.MachineID, conv.SessionID, false
}

// ReadRootMachine returns the registered id if unambiguous, or the requested id otherwise.
// Callers that need to know whether the index was readable also get the read error.
func (s *Component) ReadRootMachine(machine, session string) (string, error) {
	_, index, err := s.ReadLogicalIndex(false)
	if err != nil {
		return machine, err
	}
	return s.indexedRootMachine(index, machine, session), nil
}

func (s *Component) indexedRootMachine(index map[[2]string]*db.LogicalConversation, machine, session string) string {
	c, _ := s.devices.PhysicalLogicalIndex(index, machine, session)
	return s.RootMachine(c, machine, session)
}

// SameConversationMachine says whether a and b name the computer of conversation session: one id, or two ids of the
// computer its one root is on. While the index cannot be read, only one id is the same.
func (s *Component) SameConversationMachine(session, a, b string) bool {
	if a == b || a == "" || b == "" {
		return a == b
	}
	_, index, err := s.ReadLogicalIndex(false)
	return err == nil && s.indexedRootMachine(index, a, session) == s.indexedRootMachine(index, b, session)
}

// SwitchMachine resolves the public root before looking up a durable operation.
// Only a session with no logical record may proceed under its original id for adoption.
func (s *Component) SwitchMachine(ctx context.Context, machine, session string) (string, error) {
	_, index, err := s.ReadLogicalIndex(false)
	if err != nil {
		return "", err
	}
	root, err := s.devices.PhysicalLogicalIndex(index, machine, session)
	if err != nil || root == nil {
		return machine, err
	}
	if root.Deleted || root.SessionID != session || s.RootMachine(root, machine, session) != root.MachineID {
		return "", s.host.Refusal(ctx, "private_segment")
	}
	return root.MachineID, nil
}

// SwitchInputPending checks the same queue as the switch even when a saved
// batch names the computer by a different id.
func (s *Component) SwitchInputPending(ctx context.Context, st LogicalSwitchStore, machine, session string) (bool, error) {
	root, err := s.SwitchMachine(ctx, machine, session)
	if err != nil {
		return false, err
	}
	return st.ConversationInputPending(ctx, root, session)
}

// SwitchSource also checks the durable rows before inspection or replay. Unlike the
// live index, the store includes deleted roots and may already reflect a new segment.
func (s *Component) SwitchSource(ctx context.Context, st LogicalConversationStore, machine, session string) (string, *db.LogicalConversation, error) {
	root, err := s.SwitchMachine(ctx, machine, session)
	if err != nil {
		return "", nil, err
	}
	c, err := s.host.LogicalConversation(ctx, st, root, session)
	if err != nil {
		return "", nil, err
	}
	if c != nil && (c.MachineID != root || c.SessionID != session || c.Deleted) {
		return "", nil, s.host.Refusal(ctx, "private_segment")
	}
	return root, c, nil
}

// SessionRoot maps a physical segment on machines to its public root; ordinary or unreadable ids stay as-is.
func (c *Component) SessionRoot(machines []string, session string) string {
	d := c.PhysicalDevices()
	aliases := func(machine string) []string { return conversationhistory.PhysicalAliases(d, machine) }
	same := func(a, b string) bool { return conversationhistory.SamePhysicalMachine(d, a, b) }
	if _, index, err := c.ReadLogicalIndex(false); err == nil {
		root, err := conversationhistory.ResolveLogicalRoot(conversationhistory.IndexLookup(index, aliases), same, machines, session)
		if err == nil && root != nil {
			return root.SessionID
		}
	}
	return session
}

// LinkMachine is the id a link names machine by: the computer's current one. Opening either id reaches the conversation.
func (c *Component) LinkMachine(machine string) string {
	if d := c.PhysicalDevices(); d != nil {
		return d.Canonical(machine)
	}
	return machine
}

// ConversationLink is manager's link to a conversation, by its computer's current id.
func (c *Component) ConversationLink(session, machine, manager string) string {
	return deeplink.ConversationOf(session, c.LinkMachine(machine), manager)
}

func (d *logicalDevices) Has(machine string) bool {
	if d.Devices.Has(machine) {
		return true
	}
	rows, _, err := d.s.ReadLogicalIndex(false)
	return err == nil && fleetinventory.HasRoot(rows, machine)
}

func (d *logicalDevices) Canonical(machine string) string {
	physical := d.Devices.Canonical(machine)
	if physical == machine {
		return machine // A logical root would have exactly the same id.
	}
	rows, _, err := d.s.ReadLogicalIndex(false)
	if err == nil && fleetinventory.HasRoot(rows, machine) {
		return machine
	}
	return physical
}

func (d *logicalDevices) List() []devices.Summary { return d.ListMachines(false) }

func (d *logicalDevices) ListMachines(useLastGood bool) []devices.Summary {
	out := d.Devices.List()
	rows, _, err := d.s.ReadLogicalIndex(useLastGood)
	if err != nil {
		return out
	}
	return fleetinventory.ProjectMachines(out, rows, d.Devices.Summary)
}

func (d *logicalDevices) Summary(machine string) (devices.Summary, bool) {
	return d.MachineSummary(machine, false)
}

func (d *logicalDevices) MachineSummary(machine string, useLastGood bool) (devices.Summary, bool) {
	if m, ok := fleetinventory.ResolvePhysicalSummary(machine, d.Canonical, d.Devices.Summary, d.liveTarget); ok {
		return m, true
	}
	rows, _, err := d.s.ReadLogicalIndex(useLastGood)
	if err != nil {
		return devices.Summary{}, false
	}
	return fleetinventory.ProjectedSummary(rows, machine, d.Devices.Summary)
}

func (d *logicalDevices) CurrentConnectionListed(machine string) bool {
	target := machine
	if t, ok := d.liveTarget(machine); ok {
		target = t
	} else if !d.Devices.Has(machine) {
		if rows, _, err := d.s.ReadLogicalIndex(false); err == nil {
			if active, ok := fleetinventory.ActiveMachine(rows, machine); ok {
				target = active
			}
		}
	}
	return fleetinventory.CurrentConnectionFresh(d.Devices, target)
}

func CurrentConnectionFresh(devs ports.Devices, machine string) bool {
	if ld, ok := devs.(*LogicalDevices); ok {
		return ld.CurrentConnectionListed(machine)
	}
	return fleetinventory.CurrentConnectionFresh(devs, machine)
}

// PublicationGeneration follows the physical source used by projectSessions.
// Shown on a logical device can instead follow a different online segment
// while the root is away, even though the root connection has not changed.
func PublicationGeneration(devs ports.Devices, machine string) *byte {
	if devs == nil {
		return nil
	}
	if ld, ok := devs.(*LogicalDevices); ok {
		devs = ld.Devices
		machine = devs.Canonical(machine)
	}
	shown, _ := devs.Shown(machine)
	return shown.Generation
}

func (d *logicalDevices) Shown(machine string) (devices.Shown, bool) {
	if target, ok := d.liveTarget(machine); ok {
		return d.Devices.Shown(target)
	}
	if shown, ok := d.Devices.Shown(machine); ok {
		return shown, true
	}
	if rows, _, err := d.s.ReadLogicalIndex(false); err == nil {
		if active, ok := fleetinventory.ActiveMachine(rows, machine); ok {
			return d.Devices.Shown(active)
		}
	}
	return devices.Shown{}, false
}

func (d *logicalDevices) ConnectedAt(machine string) time.Time {
	if target, ok := d.liveTarget(machine); ok {
		return d.Devices.ConnectedAt(target)
	}
	if d.Devices.Has(machine) {
		return d.Devices.ConnectedAt(machine)
	}
	if rows, _, err := d.s.ReadLogicalIndex(false); err == nil {
		if active, ok := fleetinventory.ActiveMachine(rows, machine); ok {
			return d.Devices.ConnectedAt(active)
		}
	}
	return time.Time{}
}

// LogicalConversationSpace recovers the authoritative space of logical conversation c from the
// conversation-space registry across its logical root and segments. Returns known=false when no space
// has been recorded or the store cannot be read so callers fail closed instead of treating an unknown
// space as the default empty space.
func (s *Component) LogicalConversationSpace(ctx context.Context, c *db.LogicalConversation) (string, bool) {
	if c == nil {
		return "", false
	}
	return s.notedSpaceForIDs(ctx, logicalrow.ConversationSpaceIDs(c), "")
}

// LogicalRowSpace recovers the authoritative space of a LogicalPlaceholder row, consulting both the
// logical conversation's segment ids (when present in the logical index) and any explicit non-empty Space
// already carried on the row. Returns known=false when the space cannot be determined or the store fails.
func (s *Component) LogicalRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	_, index, err := s.ReadLogicalIndex(false)
	if err != nil {
		return "", false
	}
	var c *db.LogicalConversation
	if index != nil && row.SessionID != "" {
		c = index[[2]string{row.MachineID, row.SessionID}]
	}
	return s.notedSpaceForIDs(ctx, logicalrow.ConversationSpaceIDs(c, row.SessionID), row.Space)
}

// IsLogicalOfflineRow reports whether row represents an offline logical placeholder with no physical Cwd/Space,
// either in-process (LogicalPlaceholder) or after JSON decoding (where LogicalPlaceholder's json:"-" tag is
// stripped but the row still matches a logical conversation with empty Cwd and Space).
func (c *Component) IsLogicalOfflineRow(row proto.Session) bool {
	if row.LogicalPlaceholder {
		return true
	}
	if !row.Assistant || row.Cwd != "" || row.Space != "" || row.SessionID == "" {
		return false
	}
	_, index, err := c.ReadLogicalIndex(false)
	if err != nil {
		return true
	}
	if index == nil {
		return false
	}
	return index[[2]string{row.MachineID, row.SessionID}] != nil
}

// ConversationRowSpace returns row's authoritative space and whether it is known. Physical rows keep
// spaceOf(row); offline logical placeholders never equate an empty Cwd/Space to the default space unless
// their space is affirmatively known.
func (c *Component) ConversationRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	if !c.IsLogicalOfflineRow(row) {
		if row.Space != "" {
			return row.Space, true
		}
		return identity.SpaceOf(row.Cwd), true
	}
	return c.LogicalRowSpace(ctx, row)
}

func (c *Component) notedSpaceForIDs(ctx context.Context, ids []string, existingSpace string) (string, bool) {
	if len(ids) == 0 && existingSpace == "" {
		return "", false
	}
	lookupCtx := ctx
	var cancel context.CancelFunc
	if lookupCtx == nil {
		lookupCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
	} else if _, hasDeadline := lookupCtx.Deadline(); !hasDeadline {
		lookupCtx, cancel = context.WithTimeout(lookupCtx, 2*time.Second)
		defer cancel()
	}
	var noted map[string]string
	if len(ids) > 0 {
		var err error
		noted, err = c.historyFeed.ReadNotedSpaces(lookupCtx, ids)
		if err != nil {
			return "", false
		}
	}
	return logicalrow.ChooseSpace(ids, existingSpace, noted, c.spaceStrictness(lookupCtx))
}

func (c *Component) spaceStrictness(ctx context.Context) func(string) int {
	return func(space string) int { return c.historyFeed.TrackStrictness(ctx, space) }
}

// A missing segment is not negatively cached. Read all unresolved IDs for a list
// in one snapshot, without sharing a space decision between different roots.
func (c *Component) FillPlaceholderSpaces(machine string, list []proto.Session, index map[[2]string]*db.LogicalConversation) {
	c.ResolvePlaceholderSpaces(context.Background(), machine, list, index, nil)
}

// Inventory only fills missing spaces. The assistant view supplies known to
// recheck even explicit spaces and distinguish a confirmed default from a miss.
func (c *Component) ResolvePlaceholderSpaces(ctx context.Context, machine string, list []proto.Session, index map[[2]string]*db.LogicalConversation, known []bool) {
	var batch logicalrow.SpaceBatch
	for i := range list {
		row := &list[i]
		if !row.LogicalPlaceholder || (known == nil && (!row.Assistant || row.Space != "")) {
			continue
		}
		if batch.Empty() && index == nil {
			var err error
			_, index, err = c.ReadLogicalIndex(false)
			if err != nil {
				return
			}
		}
		batch.Add(i, index[[2]string{machine, row.SessionID}], row.SessionID)
	}
	if batch.Empty() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	noted, err := c.historyFeed.ReadNotedSpaces(ctx, batch.LookupIDs())
	batch.Apply(list, known, noted, err, c.spaceStrictness(ctx))
}

func (d *logicalDevices) logicalRow(c *db.LogicalConversation, resolveSpace bool) (proto.Session, bool) {
	return d.logicalRowFrom(c, resolveSpace, d.Devices.Session)
}

func (d *logicalDevices) logicalRowFrom(c *db.LogicalConversation, resolveSpace bool, lookup func(string, string) (proto.Session, bool)) (proto.Session, bool) {
	a, ok := c.Active()
	if !ok {
		return proto.Session{}, false
	}
	row, found := lookup(a.MachineID, a.SessionID)
	logicalrow.ApplyIdentity(&row, found, c, a.MachineID, d.Devices.Canonical(a.MachineID), d.s.devices.PhysicalSameMachine(a.MachineID, c.MachineID))
	if resolveSpace && row.LogicalPlaceholder {
		if sp, known := d.s.LogicalConversationSpace(context.Background(), c); known && sp != "" {
			row.Space = sp
		}
	}
	row.Subagents = d.projectSubagents(c, row.Subagents)
	return row, true
}

// namesRoot says whether machine, by any id of its computer, and session name root c itself, not one of its private
// segments.
func (d *logicalDevices) namesRoot(c *db.LogicalConversation, machine, session string) bool {
	return conversationhistory.RootMachine(d.Devices, c, machine, session) == c.MachineID && c.SessionID == session
}

func (d *logicalDevices) Session(machine, session string) (proto.Session, bool) {
	row, found, err := d.ReadSession(machine, session, false)
	return row, found && err == nil
}

// ReadSession distinguishes a logical index read failure from an absent session.
func (d *logicalDevices) ReadSession(machine, session string, useLastGood bool) (proto.Session, bool, error) {
	_, index, err := d.s.ReadLogicalIndex(useLastGood, useLastGood)
	if err != nil {
		return proto.Session{}, false, err
	}
	c, err := d.s.devices.PhysicalLogicalIndex(index, machine, session)
	if err != nil {
		return proto.Session{}, false, err
	}
	if c != nil {
		if !d.namesRoot(c, machine, session) {
			return proto.Session{}, false, nil
		}
		row, ok := d.logicalRow(c, true)
		return row, ok, nil
	}
	row, ok := d.Devices.Session(machine, session)
	if ok {
		d.s.logical.recentStarts.Forget("", session)
		return row, true, nil
	}
	if started, found := d.s.logical.recentStarts.Lookup(machine, session, time.Now(), d.sameMachine); found {
		return started, true, nil
	}
	return proto.Session{}, false, nil
}

func (d *logicalDevices) sameMachine(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return a == b || d.Devices.Canonical(a) == d.Devices.Canonical(b)
}

func (d *logicalDevices) Sessions(machine string) ([]proto.Session, bool) {
	list, found, err := d.readSessions(nil, machine, false)
	return list, found && err == nil
}

type sessionDeltaSource interface {
	SessionDeltaSince(id string, sinceRev uint64) (devices.SessionDelta, bool)
}

type sessionDeltaUntilSource interface {
	SessionDeltaUntil(id string, sinceRev, untilRev uint64) (devices.SessionDelta, bool)
}

// SessionDeltaSince forwards the underlying device delta and maps any changed or removed physical segment IDs
// to their logical conversation IDs using the exact PhysicalAliases lookup used by projectSessions.
// Cross-machine logical roots or non-canonical machine aliases conservatively fall back to a full delta.
func (d *logicalDevices) SessionDeltaSince(machine string, sinceRev uint64) (devices.SessionDelta, bool) {
	return d.sessionDelta(machine, sinceRev, 0)
}

// SessionDeltaUntil forwards the delta bounded by the revision captured with a sessions.changed event.
func (d *logicalDevices) SessionDeltaUntil(machine string, sinceRev, untilRev uint64) (devices.SessionDelta, bool) {
	return d.sessionDelta(machine, sinceRev, untilRev)
}

func (d *logicalDevices) sessionDelta(machine string, sinceRev, untilRev uint64) (devices.SessionDelta, bool) {
	var (
		delta devices.SessionDelta
		found bool
	)
	if untilRev != 0 {
		if src, ok := d.Devices.(sessionDeltaUntilSource); ok {
			delta, found = src.SessionDeltaUntil(machine, sinceRev, untilRev)
		}
		if !found {
			return devices.NewFullSessionDelta(untilRev), true
		}
	}
	if !found {
		src, ok := d.Devices.(sessionDeltaSource)
		if !ok {
			return devices.NewFullSessionDelta(0), false
		}
		delta, found = src.SessionDeltaSince(machine, sinceRev)
	}
	if !found || delta.IsFull() {
		return delta, found
	}
	if d.Devices.Canonical(machine) != machine {
		return delta.AsFull(), true
	}
	rows, index, err := d.s.ReadLogicalIndex(true, true)
	if err != nil {
		return delta.AsFull(), true
	}
	// If this machine hosts any logical conversation with segments on another machine, fall back to full so
	// cross-machine segment transitions are never missed. Always mark same-machine switched logical roots
	// (Epoch > 1) dirty because their projected Revision can advance independently of physical rows.
	for _, c := range rows {
		if !d.sameMachine(c.MachineID, machine) {
			continue
		}
		for _, seg := range c.Segments {
			if !d.sameMachine(seg.MachineID, machine) {
				return delta.AsFull(), true
			}
		}
		if c.Epoch > 1 && c.SessionID != "" {
			delta = delta.WithChanged(c.SessionID)
		}
	}
	if len(delta.Changed()) == 0 && len(delta.Removed()) == 0 {
		return delta, true
	}
	aliases := d.s.devices.PhysicalAliases(machine)
	lookup := conversationhistory.IndexLookup(index, func(string) []string { return aliases })
	addLogical := func(physID string) bool {
		c, lookupErr := lookup(machine, physID)
		if lookupErr != nil {
			return false
		}
		if c != nil && c.SessionID != "" {
			delta = delta.WithChanged(c.SessionID)
		}
		return true
	}
	for id := range delta.Changed() {
		if !addLogical(id) {
			return delta.AsFull(), true
		}
	}
	for id := range delta.Removed() {
		if !addLogical(id) {
			return delta.AsFull(), true
		}
	}
	return delta, true
}

func (d *logicalDevices) readSessions(dst []proto.Session, machine string, useLastGood bool) ([]proto.Session, bool, error) {
	list, found, _, _, err := d.ReadSessionsSnapshot(dst, machine, useLastGood, nil)
	return list, found, err
}

// ReadSessionsSnapshot returns both projection and source completeness from
// one read. An unavailable segment on another machine must prevent pruning,
// but must not suppress a complete report from this machine after reconnect.
func (d *logicalDevices) ReadSessionsSnapshot(dst []proto.Session, machine string, useLastGood bool, segments SegmentGenerations) (list []proto.Session, found, complete, sourceComplete bool, err error) {
	list, found, complete, _, sourceComplete, err = d.ReadSessionsSnapshotState(dst, machine, useLastGood, segments)
	return list, found, complete, sourceComplete, err
}

// ReadSessionsSnapshotState extends ReadSessionsSnapshot with sourceListed,
// reporting whether machine's own current live connection supplied the snapshot.
func (d *logicalDevices) ReadSessionsSnapshotState(dst []proto.Session, machine string, useLastGood bool, segments SegmentGenerations) (list []proto.Session, found, complete, sourceListed, sourceComplete bool, err error) {
	rows, index, err := d.s.ReadLogicalIndex(useLastGood, useLastGood)
	if err != nil {
		return nil, false, false, false, false, err
	}
	list, found, complete, sourceListed, sourceComplete = d.projectSessionsState(dst, machine, rows, index, segments)
	return list, found, complete, sourceListed, sourceComplete, nil
}

func (d *logicalDevices) projectSessions(dst []proto.Session, machine string, rows []db.LogicalConversation, index map[[2]string]*db.LogicalConversation, segments SegmentGenerations) ([]proto.Session, bool, bool, bool) {
	out, known, complete, _, sourceComplete := d.projectSessionsState(dst, machine, rows, index, segments)
	return out, known, complete, sourceComplete
}

func (d *logicalDevices) projectSessionsState(dst []proto.Session, machine string, rows []db.LogicalConversation, index map[[2]string]*db.LogicalConversation, segments SegmentGenerations) ([]proto.Session, bool, bool, bool, bool) {
	return d.projectSessionsStateFromPhysical(dst, machine, nil, rows, index, segments)
}

func (d *logicalDevices) projectSessionsStateFromPhysical(dst []proto.Session, machine string, event *sessionListEvent, rows []db.LogicalConversation, index map[[2]string]*db.LogicalConversation, segments SegmentGenerations) ([]proto.Session, bool, bool, bool, bool) {
	now := time.Now()
	fleetVer := fleetinventory.FleetSessionsVersion(d.Devices)
	var cacheKey projectionCacheKey
	if event == nil && fleetVer != 0 {
		if indexVer := d.s.logical.index.CurrentVersion(rows); indexVer != 0 {
			cacheKey = projectionCacheKey{
				machine:   machine,
				fleetVer:  fleetVer,
				indexVer:  indexVer,
				recentVer: d.s.logical.recentStarts.Version(),
			}
			if cached, ok := d.s.logical.projCache.get(cacheKey, segments != nil, now); ok {
				out := append(dst, cached.list...)
				if segments != nil && len(cached.segments) > 0 {
					maps.Copy(segments, cached.segments)
				}
				return out, cached.known, cached.complete, cached.sourceListed, cached.sourceComplete
			}
		}
	}
	out, known, listed, complete := dst, false, true, true
	// The canonical machine already lists the ordinary physical sessions of its aliases.
	fromEvent := event != nil && d.sameMachine(machine, event.machine)
	if fromEvent || d.Devices.Canonical(machine) == machine {
		var physical []proto.Session
		if fromEvent {
			physical = append(dst, event.list...)
			known, listed, complete = event.known, event.listed, event.complete
		} else {
			physical, known, listed, complete = fleetinventory.SnapshotDeviceSessionsState(d.Devices, dst, machine)
		}
		// Keep the caller's prefix, and compact only the owned copy of this machine's rows.
		out = physical[:len(dst)]
		aliases := d.s.devices.PhysicalAliases(machine)
		lookup := conversationhistory.IndexLookup(index, func(string) []string { return aliases })
		for i := len(dst); i < len(physical); i++ {
			if c, err := lookup(machine, physical[i].SessionID); err != nil {
				complete = false
			} else if c == nil {
				out = append(out, physical[i])
			}
		}
		clear(physical[len(out):])
	} else if d.Devices.Has(machine) {
		known = true
		_, okListed, okComplete := fleetinventory.DeviceSessionsState(d.Devices, d.Devices.Canonical(machine))
		if !okListed {
			listed = false
		}
		if !okComplete {
			complete = false
		}
	}
	sourceListed, sourceComplete := listed, complete
	start := len(out)
	lookup := d.Devices.Session
	if event != nil {
		lookup = func(m, id string) (proto.Session, bool) {
			if d.sameMachine(m, event.machine) {
				i, found := event.byID[id]
				if !found {
					return proto.Session{}, false
				}
				return event.list[i], true
			}
			return d.Devices.Session(m, id)
		}
	}
	checkedMachines := map[string]bool{machine: true}
	var segMap map[string]*byte
	needSegs := segments != nil || fleetVer != 0
	for i := range rows {
		c := &rows[i]
		if c.MachineID == machine {
			if a, ok := c.Active(); ok && (complete || needSegs) {
				am := d.Devices.Canonical(a.MachineID)
				if am != "" && !checkedMachines[am] {
					checkedMachines[am] = true
					// Even when this root cannot prune, a newly complete active
					// segment can restore the Hub's unknown rows. Keep only
					// evidence read on the connection that produced the rows.
					var generation *byte
					if needSegs {
						generation = PublicationGeneration(d.Devices, am)
					}
					if found, ready := fleetinventory.DeviceSessionsComplete(d.Devices, am); !ready {
						complete = false
					} else if found && needSegs {
						if segments != nil {
							segments[am] = generation
						}
						if fleetVer != 0 {
							if segMap == nil {
								segMap = map[string]*byte{}
							}
							segMap[am] = generation
						}
					}
				}
			}
			if row, ok := d.logicalRowFrom(c, false, lookup); ok {
				out = append(out, row)
				known = true
			}
		}
	}
	hasPlaceholderSpace := false
	for i := start; i < len(out); i++ {
		if out[i].LogicalPlaceholder && out[i].Assistant && out[i].Space == "" {
			hasPlaceholderSpace = true
			break
		}
	}
	d.s.FillPlaceholderSpaces(machine, out[start:], index)
	beforeRecent := len(out)
	out = d.s.logical.recentStarts.Merge(machine, out, now, d.sameMachine)
	if len(out) > beforeRecent {
		known = true
	}
	if cacheKey.indexVer != 0 && !hasPlaceholderSpace &&
		fleetinventory.FleetSessionsVersion(d.Devices) == cacheKey.fleetVer &&
		d.s.logical.index.CurrentVersion(rows) == cacheKey.indexVer &&
		d.s.logical.recentStarts.Version() == cacheKey.recentVer {
		ttl := projectionCacheCompleteTTL
		if !complete || !sourceListed || !sourceComplete {
			ttl = projectionCacheIncompleteTTL
		}
		expiresAt := now.Add(ttl)
		if nextExp := d.s.logical.recentStarts.NextExpiry(); !nextExp.IsZero() && nextExp.Before(expiresAt) {
			expiresAt = nextExp
		}
		d.s.logical.projCache.put(cacheKey, projectionCacheEntry{
			list:           out[len(dst):],
			known:          known,
			complete:       complete,
			sourceListed:   sourceListed,
			sourceComplete: sourceComplete,
			segments:       segMap,
			hasSegments:    true,
			expiresAt:      expiresAt,
		})
	}
	return out, known, complete, sourceListed, sourceComplete
}

func (d *logicalDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	list, ok, err := d.readSessions(dst, machine, false)
	if err != nil {
		return dst, false
	}
	return list, ok
}

func (d *logicalDevices) SessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(machine)
	out := list[:0]
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, ok
}

func (d *logicalDevices) Watched(machine, session string) bool {
	d.s.logical.mu.Lock()
	key := [2]string{machine, session}
	_, ok := d.s.logical.watches[key]
	_, sub := d.s.logical.subagentWatches[key]
	_, followed := d.s.logical.subagentFollows[key]
	d.s.logical.mu.Unlock()
	return ok || sub || followed || d.Devices.Watched(machine, session)
}

func (d *logicalDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if ctx.Value(histguard.LogicalSourceKey{}) == nil {
		if out, handled, err := d.s.logicalCall(ctx, machine, method, raw); handled {
			if err == nil {
				d.observeAssistantStart(machine, method, raw, out)
			}
			return out, err
		}
	}
	out, err := d.Devices.CallNode(ctx, machine, method, raw)
	if err == nil {
		d.observeAssistantStart(machine, method, raw, out)
	}
	return out, err
}

// observeAssistantStart retains newly started assistant conversations (assistant.send)
// and coding Agents (session.start / session.start.work) until the node's sessions.list
// reports them, and clears entries when stop/close/retire RPCs succeed.
// recentStartEndedMethods are node methods whose completion invalidates a cached recent-start entry (observed, never
// called by logicalDevices).
var recentStartEndedMethods = map[string]bool{
	nodeproto.SessionClose:             true,
	"session.stop":                     true,
	"session.retire":                   true,
	devicewire.MethodCloseTaskTerminal: true,
}

var recentStartGuardedMethods = map[string]bool{
	nodeproto.StopIfIdle:    true,
	nodeproto.RetireGuarded: true,
}

func (d *logicalDevices) observeAssistantStart(machine, method string, reqRaw, resRaw json.RawMessage) {
	if recentStartEndedMethods[method] {
		var req struct {
			SessionID string `json:"session_id"`
		}
		if len(reqRaw) > 0 && json.Unmarshal(reqRaw, &req) == nil && req.SessionID != "" {
			d.s.logical.recentStarts.Forget(d.Devices.Canonical(machine), req.SessionID, d.sameMachine)
		}
		return
	}
	if recentStartGuardedMethods[method] {
		var req struct {
			SessionID string `json:"session_id"`
		}
		if len(reqRaw) == 0 || json.Unmarshal(reqRaw, &req) != nil || req.SessionID == "" {
			return
		}
		if !guardedStopConfirmed(resRaw) {
			return
		}
		d.s.logical.recentStarts.Forget(d.Devices.Canonical(machine), req.SessionID, d.sameMachine)
		return
	}
	switch method {
	case "session.start", devicewire.MethodStartWorkSession:
		if len(resRaw) == 0 {
			return
		}
		var res struct {
			Session proto.Session `json:"session"`
		}
		if json.Unmarshal(resRaw, &res) != nil || res.Session.SessionID == "" || res.Session.IsDeleted() {
			return
		}
		now := time.Now().UTC()
		row := res.Session
		row.MachineID = d.Devices.Canonical(machine)
		if row.UpdatedAt.IsZero() {
			row.UpdatedAt = now
		}
		d.s.logical.recentStarts.RecordSession(row.MachineID, row, now)
		return
	case "assistant.send":
		if len(reqRaw) == 0 || len(resRaw) == 0 {
			return
		}
	default:
		return
	}
	var req struct {
		SessionID      string `json:"session_id"`
		Cwd            string `json:"cwd"`
		Launcher       string `json:"launcher"`
		Model          string `json:"model"`
		PermissionMode string `json:"permission_mode"`
		Effort         string `json:"effort"`
		Text           string `json:"text"`
		Images         []any  `json:"images"`
		Space          string `json:"space"`
		Origin         string `json:"origin"`
		OriginRef      string `json:"origin_ref"`
	}
	if json.Unmarshal(reqRaw, &req) != nil || req.SessionID != "" {
		return
	}
	var res struct {
		SessionID      string `json:"session_id"`
		PermissionMode string `json:"permission_mode"`
		CodexTitle     bool   `json:"codex_title"`
	}
	if json.Unmarshal(resRaw, &res) != nil || res.SessionID == "" {
		return
	}
	mode := res.PermissionMode
	if mode == "" {
		mode = req.PermissionMode
	}
	status, state := proto.StatusWorking, proto.StateWorking
	if req.Text == "" && len(req.Images) == 0 {
		status, state = proto.StatusIdle, proto.StateIdle
	}
	space := req.Space
	if space == "" {
		space = identity.SpaceOf(req.Cwd)
	}
	now := time.Now().UTC()
	row := proto.Session{
		MachineID:        d.Devices.Canonical(machine),
		SessionID:        res.SessionID,
		Assistant:        true,
		Cwd:              req.Cwd,
		Status:           status,
		State:            state,
		Launcher:         req.Launcher,
		Model:            req.Model,
		PermissionMode:   mode,
		Effort:           req.Effort,
		Space:            space,
		Origin:           req.Origin,
		OriginRef:        req.OriginRef,
		StartedByPersona: true,
		UpdatedAt:        now,
	}
	if res.CodexTitle {
		row.Agent = "codex"
	}
	d.s.logical.recentStarts.Record(row.MachineID, row, now)
}

func guardedStopConfirmed(resRaw json.RawMessage) bool {
	if len(resRaw) == 0 {
		return true
	}
	var res struct {
		Stopped *bool `json:"stopped"`
		Closed  *bool `json:"closed"`
		Retired *bool `json:"retired"`
		Busy    bool  `json:"busy"`
	}
	if json.Unmarshal(resRaw, &res) != nil {
		return true
	}
	if res.Busy {
		return false
	}
	if res.Stopped != nil || res.Closed != nil || res.Retired != nil {
		return (res.Stopped != nil && *res.Stopped) || (res.Closed != nil && *res.Closed) || (res.Retired != nil && *res.Retired)
	}
	return true
}

func rawReplyJSON(out any) json.RawMessage {
	switch v := out.(type) {
	case nil:
		return nil
	case json.RawMessage:
		return v
	case []byte:
		return json.RawMessage(v)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		return raw
	}
}

func (d *logicalDevices) Request(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
	isNodeCall := method == devicewire.MethodCall || method == devicewire.MethodRetireCall
	var p devicewire.NodeCall
	hasCall := false
	if isNodeCall {
		if err := json.Unmarshal(raw, &p); err != nil {
			if ctx.Value(histguard.LogicalSourceKey{}) == nil {
				return nil, true, err
			}
		} else {
			hasCall = true
		}
	}
	if isNodeCall && ctx.Value(histguard.LogicalSourceKey{}) == nil {
		if method == devicewire.MethodRetireCall && !nodeproto.SupportsRetireCancel(p.Method) {
			return nil, true, &rpc.Error{Code: bus.CodeInvalidParams, Message: "devices.retire_call requires a cancellable retirement method"}
		}
		if out, handled, err := d.s.logicalCall(WithLogicalTransport(ctx, method, p), p.MachineID, p.Method, p.Params); handled {
			if err == nil {
				d.observeAssistantStart(p.MachineID, p.Method, p.Params, rawReplyJSON(out))
			}
			return out, true, err
		}
	}
	out, ok, err := d.Devices.Request(ctx, method, raw)
	if ok && err == nil && hasCall {
		d.observeAssistantStart(p.MachineID, p.Method, p.Params, rawReplyJSON(out))
	}
	return out, ok, err
}

func (d *logicalDevices) Follow(ctx context.Context, machine, session string, on bool) error {
	st, ok := d.s.host.Store().(LogicalConversationStore)
	if !ok {
		return d.Devices.Follow(ctx, machine, session, on)
	}
	if parent, agent, ok := splitSubagent(session); ok {
		return d.followSubagent(ctx, st, machine, session, parent, agent, on)
	}
	c, err := d.s.host.LogicalConversation(ctx, st, machine, session)
	if err != nil {
		return err
	}
	if c == nil {
		return d.Devices.Follow(ctx, machine, session, on)
	}
	if c.Deleted {
		return db.ErrConversationDeleted
	}
	if !d.namesRoot(c, machine, session) {
		return d.s.host.Refusal(ctx, "private_segment")
	}
	a, ok := c.Active()
	if !ok {
		return errors.New("conversation has no active segment")
	}
	return d.Devices.Follow(ctx, a.MachineID, a.SessionID, on)
}

// The manager retains the root bus destination even if its original computer
// disappeared. It advertises no physical session mapping to the transport hub.
func (s *Component) LogicalProjectStates(st devicewire.States) devicewire.States {
	rows, _, err := s.ReadLogicalIndex(false)
	if err != nil {
		return st
	}
	index := map[string]int{}
	physicalStates := map[string]devicewire.State{}
	for i, state := range st.Machines {
		index[state.Machine.ID] = i
		physicalStates[state.Machine.ID] = state
	}
	// Work on copies: the devices' snapshots may be concurrently read elsewhere.
	st.Machines = append([]devicewire.State(nil), st.Machines...)
	for _, c := range rows {
		a, ok := c.Active()
		if !ok {
			continue
		}
		target, known := physicalStates[a.MachineID]
		if !known {
			if physical := s.PhysicalDevices(); physical != nil {
				target, known = physicalStates[physical.Canonical(a.MachineID)]
			}
		}
		if !known {
			continue
		}
		if source, exists := index[c.MachineID]; exists {
			if !st.Machines[source].Connected && target.Connected {
				st.Machines[source].Connected = true
				st.Machines[source].ConnectedAt = target.ConnectedAt
				st.Machines[source].Machine.Online = true
			}
			continue
		}
		state := target
		state.Machine.ID = c.MachineID
		state.TransportFor = target.Machine.ID
		state.Config = nil
		state.Derived = true
		st.Machines = append(st.Machines, state)
		index[c.MachineID] = len(st.Machines) - 1
	}
	return st
}

// A retained but disconnected source must not make the public conversation look
// unreachable while its active segment has a live transport on another machine.
// Physical resource/accounting fields remain the source machine's own fields.
func (d *logicalDevices) liveTarget(machine string) (string, bool) {
	if source, ok := d.Devices.Summary(machine); ok && source.Online {
		return "", false
	}
	rows, _, err := d.s.ReadLogicalIndex(false)
	if err != nil {
		return "", false
	}
	return fleetinventory.OnlineTarget(rows, machine, d.Devices.Summary)
}

type LogicalSegmentInputStore interface {
	ConversationSegmentDispatched(context.Context, string, string, string) (bool, error)
	MarkConversationSegmentDispatched(context.Context, string, string, string) error
}

type CurrentConnectionListState interface {
	CurrentConnectionListed(string) bool
}

func IsMissingTranscriptErr(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == codeSessionNotFound {
		return true
	}
	code, coded := supervisequeue.ErrorCode(err)
	return coded && code == codeSessionNotFound
}

// IdleSwitchTarget reports whether the target can be configured before its first input. The switch stays
// open for first-turn rollback unless the owner explicitly chooses another target.
func (s *Component) IdleSwitchTarget(ctx context.Context, c *db.LogicalConversation, book *convswitch.Component) bool {
	active, ok := c.Active()
	op := c.Switch
	if !ok || op == nil || op.Phase != "active" || op.ExpectedEpoch+1 != c.Epoch || op.TargetSegment != active.ID ||
		ClearIntent(op) != nil || !s.IsZeroTurnPreparedSegment(ctx, c, active) {
		return false
	}
	// A batch owns its own settlement. In particular a usage-limit fallback
	// must wait for the first real input, even on a pristine target.
	owned, err := book.BatchOwnsOperation(ctx, c.MachineID, c.SessionID, op.OperationID)
	return err == nil && !owned
}

// CheckSwitchControl runs on the conversation read under the execution lease.
// An idle mode change keeps the first-turn receipt and rollback path intact.
// overQueue: RewindOverQueue.
func (s *Component) CheckSwitchControl(ctx context.Context, c *db.LogicalConversation, method string, overQueue bool, book *convswitch.Component, busy func(string, string, proto.Session) bool) error {
	switch method {
	case "session.switch", "session.resume", assistantwire.DeviceAssistantWarm:
		if c.Switch != nil {
			return s.host.Refusal(ctx, "busy")
		}
	case "session.modes":
		if c.Switch == nil {
			return nil
		}
		row, known := s.host.Session(ctx, c.MachineID, c.SessionID)
		queue, ok := s.host.Store().(LogicalSwitchStore)
		if !ok || !known || busy(c.MachineID, c.SessionID, row) || !s.IdleSwitchTarget(ctx, c, book) {
			return s.host.Refusal(ctx, "busy")
		}
		if pending, err := queue.ConversationInputPending(ctx, c.MachineID, c.SessionID); err != nil {
			return err
		} else if pending {
			return s.host.Refusal(ctx, "busy")
		}
	case assistantwire.DeviceSessionRewind:
		if c.Switch != nil && c.Switch.Phase != "active" {
			return &rpc.Error{Code: "rewind_busy", Message: "Wait for the conversation switch to finish before rewinding."}
		}
		return s.rewindInputGate(ctx, c.MachineID, c.SessionID, overQueue)
	}
	return nil
}

// WaitingInputStore tells the messages that only wait for a conversation from one on its way to it, or that may have arrived.
type WaitingInputStore interface {
	ConversationInputUnsettled(ctx context.Context, machine, session string) (bool, error)
	ConversationInputsWaiting(ctx context.Context, machine, session string) (int, error)
}

// RewindOverQueue says a rewind's parameters are those of a client that shows the messages that wait (a preview's boundary) or
// stops the turn first.
func RewindOverQueue(p map[string]any) bool {
	boundary, _ := p["expected_boundary"].(string)
	return boundary != "" || p["stop"] == true
}

// rewindInputGate refuses a rewind over a conversation's own input. With overQueue messages that only wait are no reason: they
// stay queued behind the rewind, which holds the conversation's lease, and go in after it. One that may have arrived still is:
// whether it did is read off the transcript, which the rewind would cut.
func (s *Component) rewindInputGate(ctx context.Context, machine, session string, overQueue bool) error {
	queue, ok := s.host.Store().(LogicalSwitchStore)
	if !ok {
		return nil
	}
	ask := queue.ConversationInputPending
	if u, ok := s.host.Store().(WaitingInputStore); ok && overQueue {
		ask = u.ConversationInputUnsettled
	}
	if waits, err := ask(ctx, machine, session); err != nil {
		return err
	} else if waits {
		return &rpc.Error{Code: "rewind_busy", Message: "Wait for queued messages before rewinding."}
	}
	return nil
}

// Empty runtime generations are not model turns. Recovery needs explicit
// first-message/preparation evidence, zero durable coverage and no dispatch.
func (s *Component) IsZeroTurnPreparedSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	if c == nil || seg.Ordinal <= 1 || seg.State != "active" || seg.FrozenEnd != nil {
		return false
	}
	hs, ok := s.host.Store().(durablehistory.PageStore)
	if !ok {
		return false
	}
	h, err := hs.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
	if err != nil {
		return false
	}
	var state struct {
		Awaiting *bool    `json:"awaiting_first_message"`
		Inputs   []string `json:"segment_inputs"`
	}
	_, err = s.host.Store().Setting(ctx, "node_model."+seg.MachineID+"."+seg.SessionID, &state)
	if err != nil || len(state.Inputs) != 0 || state.Awaiting != nil && !*state.Awaiting {
		return false
	}
	if h != nil {
		// A read of agy items creates revision 1/history even before a turn.
		// Revision alone is never sufficient evidence for rebuilding a segment.
		if state.Awaiting == nil || !*state.Awaiting || h.TailSeq == nil || *h.TailSeq != 0 || h.Summary != "" || seg.SourceRevision > h.Revision || seg.SourceHistory != "" && seg.SourceHistory != h.History {
			return false
		}
		for _, r := range h.Coverage {
			if r.From != 0 || r.Through != 0 {
				return false
			}
		}
	} else if seg.SourceHistory != "" || seg.SourceRevision != 0 {
		return false
	}
	// A pristine segment with no observed generation is also proven prepared
	// by its durable activation switch (the DB predicate fails closed otherwise).
	inputs, ok := s.host.Store().(LogicalSegmentInputStore)
	if !ok {
		return false
	}
	dispatched, err := inputs.ConversationSegmentDispatched(ctx, c.MachineID, c.SessionID, seg.ID)
	return err == nil && !dispatched
}

// IsFirstTranscriptPendingSegment: the active segment of a switched conversation whose runtime has not written a
// transcript yet. Its first message may already be dispatched (so it is no longer the zero-turn placeholder of
// isZeroTurnPreparedSegment), but no generation of its source was ever observed: the runtime is still starting that
// first turn (Claude Code writes its transcript a few seconds after the input arrives). Until then the segment holds
// nothing readable, and the earlier segments are intact. Only while its physical session is listed live: a dispatched
// segment whose session is gone (or not known to be there) lost real history and stays refused.
func (s *Component) IsFirstTranscriptPendingSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	if c == nil || seg.Ordinal <= 1 || seg.State != "active" || seg.FrozenEnd != nil || seg.SourceHistory != "" || seg.SourceRevision != 0 {
		return false
	}
	if a, ok := c.Active(); !ok || a.ID != seg.ID {
		return false
	}
	physical := s.PhysicalDevices()
	if physical == nil {
		return false
	}
	if _, live := physical.Session(seg.MachineID, seg.SessionID); !live {
		return false
	}
	hs, ok := s.host.Store().(durablehistory.PageStore)
	if !ok {
		return false
	}
	h, err := hs.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
	if err != nil {
		return false
	}
	if h == nil {
		return true
	}
	if h.Summary != "" || h.TailSeq != nil && *h.TailSeq != 0 {
		return false
	}
	for _, r := range h.Coverage {
		if r.From != 0 || r.Through != 0 {
			return false
		}
	}
	return true
}

// IsUnwrittenSegmentReadable is what a history read (pages, windows, the input index) asks of a segment whose source
// answered with no transcript or no generation: true reads it as an empty span instead of refusing the whole
// conversation with missing_generation / not_found, which clients show as a failed sync while its first message is
// being delivered. Switch and recovery decisions keep isZeroTurnPreparedSegment's stricter proof.
func (s *Component) IsUnwrittenSegmentReadable(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	return s.IsZeroTurnPreparedSegment(ctx, c, seg) || s.IsFirstTranscriptPendingSegment(ctx, c, seg)
}

// PhysicalSessionUnlisted reports that a live machine's current-connection
// inventory is known, complete, and contains neither session nor one of its aliases.
// Any match, including ambiguous alias forks, or any incomplete snapshot makes the
// worker live and fail-closed. It performs no I/O, so a transaction guard can use it
// to reject a session that has reappeared or a machine whose replacement connection
// has not supplied a complete list yet.
func PhysicalSessionUnlisted(physical ports.Devices, machine, session string) bool {
	if physical == nil || strings.TrimSpace(session) == "" {
		return false
	}
	if _, isReal := physical.(*devices.Devices); isReal {
		list, known, listed, complete := fleetinventory.SnapshotDeviceSessionsState(physical, nil, machine)
		if !known || !listed || !complete {
			return false
		}
		for _, row := range list {
			if proto.SessionNamesID(row, session) {
				return false
			}
		}
		return true
	}
	if _, ok := physical.(fleetinventory.AtomicSessionStateSnapshotter); ok {
		list, known, listed, complete := fleetinventory.SnapshotDeviceSessionsState(physical, nil, machine)
		if !known || !listed || !complete {
			return false
		}
		for _, row := range list {
			if proto.SessionNamesID(row, session) {
				return false
			}
		}
		return true
	}
	if _, ok := physical.(fleetinventory.AtomicSessionSnapshotter); ok {
		list, known, complete := fleetinventory.SnapshotDeviceSessions(physical, nil, machine)
		if !known || !complete {
			return false
		}
		for _, row := range list {
			if proto.SessionNamesID(row, session) {
				return false
			}
		}
		return true
	}
	list, known := physical.Sessions(machine)
	if !known {
		return false
	}
	for _, row := range list {
		if proto.SessionNamesID(row, session) {
			return false
		}
	}
	if live, ok := physical.(CurrentConnectionListState); ok {
		return live.CurrentConnectionListed(machine)
	}
	sum, known := physical.Summary(machine)
	if !known || !sum.Online {
		return false
	}
	shown, ok := physical.Shown(machine)
	return ok && shown.Listed && shown.Until.IsZero()
}

const PhysicalSessionProbeBudget = 8 * time.Second

func (c *Component) PhysicalSessionMissing(ctx context.Context, machine, session string) bool {
	return c.supervision.UnlistedSessionMissing(ctx, machine, session, false)
}

func (c *Component) PhysicalSegmentMissing(ctx context.Context, seg logwire.Segment) bool {
	return c.PhysicalSessionMissing(ctx, seg.MachineID, seg.SessionID)
}

func (s *Component) IsVanishedZeroTurnSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	return s.IsZeroTurnPreparedSegment(ctx, c, seg) && s.PhysicalSegmentMissing(ctx, seg)
}

func (s *Component) IsZeroTurnPlaceholderConversation(ctx context.Context, machine, session string) bool {
	st, ok := s.host.Store().(LogicalConversationStore)
	if !ok {
		return false
	}
	c, err := s.host.LogicalConversation(ctx, st, machine, session)
	if err != nil || c == nil || c.Deleted || c.MachineID != machine || c.SessionID != session {
		return false
	}
	a, ok := c.Active()
	return ok && s.IsZeroTurnPreparedSegment(ctx, c, a)
}

// LogicalLiveTarget is the machine a logical machine id's live segment runs on now (liveTarget), with its canonical id;
// false when the assistant's devices are not the logical layer or machine is not redirected.
func (c *Component) LogicalLiveTarget(machine string) (target, canonical string, ok bool) {
	ld, logical := c.devices.DeviceLayer().(*LogicalDevices)
	if !logical {
		return "", "", false
	}
	target, redirected := ld.liveTarget(machine)
	if !redirected {
		return "", "", false
	}
	return target, ld.Devices.Canonical(target), true
}
