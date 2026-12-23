package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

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
	// handoffs holds back, for a while, a handoff for the defaults that failed (follow_handoff.go).
	handoffs convswitch.FollowHandoffs
}

// FollowHandoffs is the shared follow-handoff book the root follow path passes to the switch planner.
func (c *Component) FollowHandoffs() *convswitch.FollowHandoffs { return &c.logical.handoffs }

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
	c.w.ForgetSearchRefusals()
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
	if c.w.DeviceLayer() == nil {
		return devices.Summary{}, false
	}
	ld, ok := c.w.DeviceLayer().(*LogicalDevices)
	if !ok {
		return c.w.DeviceLayer().Summary(machine)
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
	if s.w.DeviceLayer() == nil {
		return proto.Session{}, false
	}
	ld, ok := s.w.DeviceLayer().(*LogicalDevices)
	if !ok {
		return s.w.DeviceLayer().Session(machine, session)
	}
	_, index := s.LogicalIndexCached()
	if index != nil {
		if c, err := s.w.PhysicalLogicalIndex(index, machine, session); err == nil && c != nil {
			if machine != c.MachineID || session != c.SessionID {
				return proto.Session{}, false
			}
			return ld.logicalRow(c, false)
		}
	}
	return ld.Devices.Session(machine, session)
}

// logicalDevices is s.devs when the store keeps logical conversations. Embedding the Devices interface promotes only
// its methods, so an optional capability (nodeAnnouncer, mcpWaitNotifier, machineRedeployer, ReportState) is asked of
// physicalDevices(): asked of s.devs it would never be found (#12928). It is unexported; LogicalDevices is its
// exported alias so the application package declares no exported record with an exported field.
type logicalDevices struct {
	ports.Devices
	s *Component
}

// LogicalDevices is the exported name for the logical device wrapper the root builds and type-asserts.
type LogicalDevices = logicalDevices

// NewLogicalDevices wraps physical devices with the component's logical projection.
func NewLogicalDevices(devices ports.Devices, c *Component) *LogicalDevices {
	return &logicalDevices{Devices: devices, s: c}
}

func (c *Component) PhysicalDevices() ports.Devices {
	if d, ok := c.w.DeviceLayer().(*LogicalDevices); ok {
		return d.Devices
	}
	return c.w.DeviceLayer()
}

// RootMachine is the id c is registered under when machine names the same computer (conversationhistory.RootMachine).
func (c *Component) RootMachine(root *db.LogicalConversation, machine, session string) string {
	return conversationhistory.RootMachine(c.PhysicalDevices(), root, machine, session)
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
		noted, err = c.w.ReadNotedSpaces(lookupCtx, ids)
		if err != nil {
			return "", false
		}
	}
	return logicalrow.ChooseSpace(ids, existingSpace, noted, c.spaceStrictness(lookupCtx))
}

func (c *Component) spaceStrictness(ctx context.Context) func(string) int {
	return func(space string) int { return c.w.TrackStrictness(ctx, space) }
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
	noted, err := c.w.ReadNotedSpaces(ctx, batch.LookupIDs())
	batch.Apply(list, known, noted, err, c.spaceStrictness(ctx))
}

func (d *logicalDevices) logicalRow(c *db.LogicalConversation, resolveSpace bool) (proto.Session, bool) {
	a, ok := c.Active()
	if !ok {
		return proto.Session{}, false
	}
	row, found := d.Devices.Session(a.MachineID, a.SessionID)
	logicalrow.ApplyIdentity(&row, found, c, a.MachineID, d.Devices.Canonical(a.MachineID), d.s.w.PhysicalSameMachine(a.MachineID, c.MachineID))
	if resolveSpace && row.LogicalPlaceholder {
		if sp, known := d.s.LogicalConversationSpace(context.Background(), c); known && sp != "" {
			row.Space = sp
		}
	}
	return row, true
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
	c, err := d.s.w.PhysicalLogicalIndex(index, machine, session)
	if err != nil {
		return proto.Session{}, false, err
	}
	if c != nil {
		if machine != c.MachineID || session != c.SessionID {
			return proto.Session{}, false, nil
		}
		row, ok := d.logicalRow(c, true)
		return row, ok, nil
	}
	row, ok := d.Devices.Session(machine, session)
	return row, ok, nil
}

func (d *logicalDevices) Sessions(machine string) ([]proto.Session, bool) {
	list, found, err := d.readSessions(nil, machine, false)
	return list, found && err == nil
}

func (d *logicalDevices) readSessions(dst []proto.Session, machine string, useLastGood bool) ([]proto.Session, bool, error) {
	list, found, _, _, err := d.ReadSessionsSnapshot(dst, machine, useLastGood, nil)
	return list, found, err
}

// ReadSessionsSnapshot returns both projection and source completeness from
// one read. An unavailable segment on another machine must prevent pruning,
// but must not suppress a complete report from this machine after reconnect.
func (d *logicalDevices) ReadSessionsSnapshot(dst []proto.Session, machine string, useLastGood bool, segments SegmentGenerations) (list []proto.Session, found, complete, sourceComplete bool, err error) {
	rows, index, err := d.s.ReadLogicalIndex(useLastGood, useLastGood)
	if err != nil {
		return nil, false, false, false, err
	}
	list, found, complete, sourceComplete = d.projectSessions(dst, machine, rows, index, segments)
	return list, found, complete, sourceComplete, nil
}

func (d *logicalDevices) projectSessions(dst []proto.Session, machine string, rows []db.LogicalConversation, index map[[2]string]*db.LogicalConversation, segments SegmentGenerations) ([]proto.Session, bool, bool, bool) {
	out, known, complete := dst, false, true
	// The canonical machine already lists the ordinary physical sessions of its aliases.
	if d.Devices.Canonical(machine) == machine {
		var physical []proto.Session
		physical, known, complete = fleetinventory.SnapshotDeviceSessions(d.Devices, dst, machine)
		// Keep the caller's prefix, and compact only the owned copy of this machine's rows.
		out = physical[:len(dst)]
		aliases := d.s.w.PhysicalAliases(machine)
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
		if _, _, ok := fleetinventory.SnapshotDeviceSessions(d.Devices, nil, d.Devices.Canonical(machine)); !ok {
			complete = false
		}
	}
	sourceComplete := complete
	start := len(out)
	checkedMachines := map[string]bool{machine: true}
	for i := range rows {
		c := &rows[i]
		if c.MachineID == machine {
			if a, ok := c.Active(); ok && (complete || segments != nil) {
				am := d.Devices.Canonical(a.MachineID)
				if am != "" && !checkedMachines[am] {
					checkedMachines[am] = true
					// Even when this root cannot prune, a newly complete active
					// segment can restore the Hub's unknown rows. Keep only
					// evidence read on the connection that produced the rows.
					var generation *byte
					if segments != nil {
						generation = PublicationGeneration(d.Devices, am)
					}
					if _, found, ready := fleetinventory.SnapshotDeviceSessions(d.Devices, nil, am); !ready {
						complete = false
					} else if segments != nil && found {
						segments[am] = generation
					}
				}
			}
			if row, ok := d.logicalRow(c, false); ok {
				out = append(out, row)
				known = true
			}
		}
	}
	d.s.FillPlaceholderSpaces(machine, out[start:], index)
	return out, known, complete, sourceComplete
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
	_, ok := d.s.logical.watches[[2]string{machine, session}]
	d.s.logical.mu.Unlock()
	return ok || d.Devices.Watched(machine, session)
}

func (d *logicalDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if ctx.Value(histguard.LogicalSourceKey{}) == nil {
		if out, handled, err := d.s.w.LogicalCall(ctx, machine, method, raw); handled {
			return out, err
		}
	}
	return d.Devices.CallNode(ctx, machine, method, raw)
}

func (d *logicalDevices) Request(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
	if (method == devicewire.MethodCall || method == devicewire.MethodRetireCall) && ctx.Value(histguard.LogicalSourceKey{}) == nil {
		var p devicewire.NodeCall
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, true, err
		}
		if method == devicewire.MethodRetireCall && !nodeproto.SupportsRetireCancel(p.Method) {
			return nil, true, &rpc.Error{Code: bus.CodeInvalidParams, Message: "devices.retire_call requires a cancellable retirement method"}
		}
		if out, handled, err := d.s.w.LogicalCall(WithLogicalTransport(ctx, method, p), p.MachineID, p.Method, p.Params); handled {
			return out, true, err
		}
	}
	return d.Devices.Request(ctx, method, raw)
}

func (d *logicalDevices) Follow(ctx context.Context, machine, session string, on bool) error {
	st, ok := d.s.host.Store().(LogicalConversationStore)
	if !ok {
		return d.Devices.Follow(ctx, machine, session, on)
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
	if conversationhistory.RootMachine(d.Devices, c, machine, session) != c.MachineID || c.SessionID != session {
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
	state, _, err := book.Load(ctx)
	if err != nil {
		return false
	}
	for _, batch := range state.Batches {
		for _, item := range batch.Items {
			if item.Machine == c.MachineID && item.ConversationID == c.SessionID && item.OperationID == op.OperationID {
				return false
			}
		}
	}
	return true
}

// CheckSwitchControl runs on the conversation read under the execution lease.
// An idle mode change keeps the first-turn receipt and rollback path intact.
func (s *Component) CheckSwitchControl(ctx context.Context, c *db.LogicalConversation, method string, book *convswitch.Component, busy func(string, string, proto.Session) bool) error {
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
		if queue, ok := s.host.Store().(LogicalSwitchStore); ok {
			if pending, err := queue.ConversationInputPending(ctx, c.MachineID, c.SessionID); err != nil {
				return err
			} else if pending {
				return &rpc.Error{Code: "rewind_busy", Message: "Wait for queued messages before rewinding."}
			}
		}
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
// inventory is known and contains neither session nor one of its aliases. Any
// match, including ambiguous alias forks, makes the worker live and fail-closed.
// It performs no I/O, so a transaction guard can use it to reject a session that
// has reappeared or a machine whose replacement connection has not supplied a list yet.
func PhysicalSessionUnlisted(physical ports.Devices, machine, session string) bool {
	if physical == nil {
		return false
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
	return c.w.UnlistedSessionMissing(ctx, machine, session, false)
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
	ld, logical := c.w.DeviceLayer().(*LogicalDevices)
	if !logical {
		return "", "", false
	}
	target, redirected := ld.liveTarget(machine)
	if !redirected {
		return "", "", false
	}
	return target, ld.Devices.Canonical(target), true
}
