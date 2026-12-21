package devices

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	stopLossSyncConcurrency = 8
	stopLossSyncTimeout     = 2 * time.Second
)

var stopLossSyncMethod = buswire.Method[proto.StopLossSyncParams, proto.StopLossSyncResult]{
	Name: nodeproto.MethodStopLossSync,
}

type stopLossSyncTarget struct {
	machine string
	peer    *rpc.Peer
}

func (d *Devices) stopLossSnapshotForMachine(ctx context.Context, machine string) (proto.StopLossSnapshot, error) {
	var snap proto.StopLossSnapshot
	if d != nil && d.opts.StopLossSnapshot != nil {
		var err error
		snap, err = d.opts.StopLossSnapshot(ctx)
		if err != nil {
			return proto.StopLossSnapshot{}, err
		}
	}
	snap.MachineID = wireids.MachineID(machine)
	return snap, nil
}

func (d *Devices) stopLossDecision(ctx context.Context, target stoploss.Target) stoploss.Decision {
	if d == nil || d.opts.StopLossCheck == nil {
		return stoploss.Decision{}
	}
	return d.opts.StopLossCheck(ctx, target)
}

func (d *Devices) heldMessageStopLossTarget(m *Machine, machine, session string) stoploss.Target {
	target := stoploss.NewTarget().WithMachine(machine).WithSession(session)
	if m == nil || session == "" {
		return target
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.sessions {
		if m.sessions[i].SessionID == session {
			target = target.WithLauncher(m.sessions[i].Launcher).WithModel(m.sessions[i].Model)
			break
		}
	}
	return target
}

func heldStartStopLossTarget(machine string, meta devicewire.HeldStartMeta) stoploss.Target {
	target := stoploss.NewTarget().
		WithMachine(machine).
		WithLauncher(meta.Launcher).
		WithModel(meta.Model)
	if meta.TodoID != "" {
		target = target.WithWorkflow("todo:" + meta.TodoID)
	}
	return target
}

func (d *Devices) stopLossSyncTargets() []stopLossSyncTarget {
	if d == nil {
		return nil
	}
	var targets []stopLossSyncTarget
	for _, m := range d.machinesNow() {
		if m.cfg.Kind == kindHub || m.stopped() {
			continue
		}
		m.mu.Lock()
		peer, info, derived := m.peer, m.info, m.derived
		m.mu.Unlock()
		if derived || peer == nil || !nodeHas(info, nodeproto.StopLossSync) {
			continue
		}
		select {
		case <-peer.Done():
			continue
		default:
		}
		targets = append(targets, stopLossSyncTarget{machine: m.cfg.ID, peer: peer})
	}
	return targets
}

func (d *Devices) syncStopLossPeer(ctx context.Context, machine string, peer *rpc.Peer, snap proto.StopLossSnapshot) (proto.StopLossSyncResult, bool) {
	if d == nil || peer == nil {
		return proto.StopLossSyncResult{}, false
	}
	if gate := d.opts.SideEffectGate; gate != nil {
		release, gerr := gate.Acquire(ctx, "devices.call:"+nodeproto.MethodStopLossSync)
		if gerr != nil {
			d.logf("[%s] stop-loss sync fenced by side-effect gate: %v", machine, gerr)
			return proto.StopLossSyncResult{}, false
		}
		defer release()
	}
	nodeSnap := snap
	nodeSnap.MachineID = wireids.MachineID(machine)
	params := proto.StopLossSyncParams{Snapshot: nodeSnap}
	nctx, cancel := context.WithTimeout(ctx, stopLossSyncTimeout)
	res, err := buswire.Call(nctx, peer, stopLossSyncMethod, params)
	cancel()
	if err == nil {
		return res, true
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == nodeproto.CodeStaleManagerEpoch {
		if fn := d.opts.OnStaleManagerEpoch; fn != nil {
			fn()
		}
		return proto.StopLossSyncResult{}, false
	}
	// Fallback to ControlLane one-way event if a node did not bind the RPC method.
	if isNodeUnknownMethod(err) {
		if peer.Notify(nodeproto.EventStopLossSync, params) == nil {
			return proto.StopLossSyncResult{}, true
		}
	}
	return proto.StopLossSyncResult{}, false
}

// BroadcastStopLoss pushes snap over ControlLane to every connected node announcing stoploss_sync_v1.
// N-1 nodes without stoploss_sync_v1 are skipped cleanly while Manager-side guards still enforce stop-loss.
func (d *Devices) BroadcastStopLoss(ctx context.Context, snap proto.StopLossSnapshot) (interrupted, synced int) {
	interrupted, synced, _ = d.BroadcastStopLossDetailed(ctx, snap)
	return interrupted, synced
}

// BroadcastStopLossDetailed pushes snap over ControlLane to connected stoploss_sync_v1 nodes,
// returning total interrupted count, synced node count, and the exact (machine, session) pairs interrupted on nodes.
func (d *Devices) BroadcastStopLossDetailed(ctx context.Context, snap proto.StopLossSnapshot) (interrupted, synced int, interruptedSessions [][2]string) {
	if d == nil {
		return 0, 0, nil
	}
	targets := d.stopLossSyncTargets()
	if len(targets) == 0 {
		return 0, 0, nil
	}
	type syncOutcome struct {
		machine     string
		interrupted int
		ids         []wireids.SessionID
		ok          bool
	}
	results := make([]syncOutcome, len(targets))
	sem := make(chan struct{}, stopLossSyncConcurrency)
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			res, ok := d.syncStopLossPeer(ctx, tgt.machine, tgt.peer, snap)
			if ok {
				results[i] = syncOutcome{
					machine:     tgt.machine,
					interrupted: res.Interrupted,
					ids:         res.InterruptedIDs,
					ok:          true,
				}
			}
		})
	}
	wg.Wait()
	for _, r := range results {
		interrupted += r.interrupted
		if r.ok {
			synced++
		}
		for _, sid := range r.ids {
			interruptedSessions = append(interruptedSessions, [2]string{r.machine, string(sid)})
		}
	}
	return interrupted, synced, interruptedSessions
}

// syncStopLossOnResume asynchronously pushes the authoritative stop-loss snapshot over ControlLane
// after a resumable resident node reconnects via rpc.resume without re-running state.load.
func (m *Machine) syncStopLossOnResume(c *nodeConn) {
	if m == nil || c == nil || c.peer == nil || !m.nodeConnected(c.peer) || !nodeHas(c.info, nodeproto.StopLossSync) {
		return
	}
	if m.d == nil || m.d.opts.StopLossSnapshot == nil {
		return
	}
	baseCtx := c.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	m.d.workers.Add(1)
	go func() {
		defer m.d.workers.Done()
		sctx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
		defer cancel()
		snap, err := m.d.stopLossSnapshotForMachine(sctx, m.cfg.ID)
		if err != nil {
			m.d.logf("[%s] stop-loss resync on resume skipped (snapshot unavailable): %v", m.cfg.ID, err)
			return
		}
		_, _ = m.d.syncStopLossPeer(sctx, m.cfg.ID, c.peer, snap)
	}()
}

// CancelHeldForStopLoss fails any waiting held messages or held starts matching an active cancel directive.
func (d *Devices) CancelHeldForStopLoss(ctx context.Context) int {
	if d == nil || d.opts.StopLossCheck == nil {
		return 0
	}
	return d.cancelHeldMessagesForStopLoss(ctx) + d.cancelHeldStartsForStopLoss(ctx)
}

// WakeHeldForStopLoss wakes waiting held messages and held starts after a drain directive clears or expires.
func (d *Devices) WakeHeldForStopLoss() {
	if d == nil {
		return
	}
	h := &d.held
	h.mu.Lock()
	msgMachines := make([]string, 0, len(h.rows))
	for machine := range h.rows {
		msgMachines = append(msgMachines, machine)
	}
	h.mu.Unlock()
	for _, machine := range msgMachines {
		d.heldWake(machine)
	}
	d.heldStartWakeAll()
}

func (d *Devices) cancelHeldMessagesForStopLoss(ctx context.Context) int {
	if !d.heldLoad(ctx) {
		return 0
	}
	type probe struct {
		seq     int64
		machine string
		session string
	}
	h := &d.held
	// Step 1: snapshot candidate waiting rows under h.mu WITHOUT acquiring fleet.mu or m.mu.
	h.mu.Lock()
	var probes []probe
	for machine, rows := range h.rows {
		for _, r := range rows {
			if r.taken() || r.stale || r.State != db.HeldWaiting {
				continue
			}
			probes = append(probes, probe{seq: r.Seq, machine: machine, session: r.SessionID})
		}
	}
	h.mu.Unlock()
	if len(probes) == 0 {
		return 0
	}
	// Step 2: resolve machine/session metadata and evaluate stop-loss outside h.mu.
	type matched struct {
		probe
		reason string
	}
	var matches []matched
	for _, p := range probes {
		m := d.machineByID(p.machine)
		if dec := d.stopLossDecision(ctx, d.heldMessageStopLossTarget(m, p.machine, p.session)); dec.CancelsActive() {
			matches = append(matches, matched{probe: p, reason: dec.Reason()})
		}
	}
	if len(matches) == 0 {
		return 0
	}
	// Step 3: re-verify row state under h.mu and mark busy before settling in store.
	type candidate struct {
		op     db.HeldOperation
		reason string
	}
	h.mu.Lock()
	var cands []candidate
	for _, mt := range matches {
		if r := h.rowLocked(mt.machine, mt.seq); r != nil && !r.taken() && !r.stale && r.State == db.HeldWaiting {
			r.busy = true
			cands = append(cands, candidate{op: r.HeldOperation, reason: mt.reason})
		}
	}
	h.mu.Unlock()
	if len(cands) == 0 {
		return 0
	}
	st := d.heldStore()
	sctx, cancel := heldStoreCtx(ctx)
	defer cancel()
	cancelled := 0
	touched := map[string]bool{}
	for _, c := range cands {
		ok, err := st.SettleHeldOperation(sctx, c.op.Seq, c.op.State, db.HeldFailed, db.HeldRefused, c.reason)
		if err != nil {
			d.logf("[%s] %s: cancel held message for stop-loss: %v", c.op.MachineID, c.op.SessionID, err)
		} else if !ok {
			d.heldSync(ctx, c.op.MachineID, c.op.Seq)
		}
		h.mu.Lock()
		if r := h.rowLocked(c.op.MachineID, c.op.Seq); r != nil {
			r.busy = false
			if ok {
				r.State, r.Failure, r.Error = db.HeldFailed, db.HeldRefused, c.reason
				cancelled++
				touched[c.op.MachineID] = true
			}
		}
		h.mu.Unlock()
	}
	for machine := range touched {
		d.heldChanged(machine)
	}
	return cancelled
}

func (d *Devices) cancelHeldStartsForStopLoss(ctx context.Context) int {
	if !d.heldStartLoad(ctx) {
		return 0
	}
	type probe struct {
		seq     int64
		machine string
		meta    devicewire.HeldStartMeta
	}
	h := &d.heldStarts
	// Step 1: snapshot candidate waiting starts under h.mu without invoking StopLossCheck under lock.
	h.mu.Lock()
	var probes []probe
	for machine, rows := range h.rows {
		for _, r := range rows {
			if r.taken() || r.stale || r.State != db.HeldWaiting {
				continue
			}
			probes = append(probes, probe{seq: r.Seq, machine: machine, meta: r.meta})
		}
	}
	h.mu.Unlock()
	if len(probes) == 0 {
		return 0
	}
	// Step 2: evaluate stop-loss outside h.mu.
	type matched struct {
		probe
		reason string
	}
	var matches []matched
	for _, p := range probes {
		if dec := d.stopLossDecision(ctx, heldStartStopLossTarget(p.machine, p.meta)); dec.CancelsActive() {
			matches = append(matches, matched{probe: p, reason: dec.Reason()})
		}
	}
	if len(matches) == 0 {
		return 0
	}
	// Step 3: re-verify row state under h.mu and mark busy.
	type candidate struct {
		op     db.HeldOperation
		reason string
	}
	h.mu.Lock()
	var cands []candidate
	for _, mt := range matches {
		if r := h.rowLocked(mt.machine, mt.seq); r != nil && !r.taken() && !r.stale && r.State == db.HeldWaiting {
			r.busy = true
			cands = append(cands, candidate{op: r.HeldOperation, reason: mt.reason})
		}
	}
	h.mu.Unlock()
	if len(cands) == 0 {
		return 0
	}
	st := d.heldStore()
	sctx, cancel := heldStoreCtx(ctx)
	defer cancel()
	cancelled := 0
	for _, c := range cands {
		ok, err := st.SettleHeldOperation(sctx, c.op.Seq, c.op.State, db.HeldFailed, db.HeldRefused, c.reason)
		if err != nil {
			d.logf("[%s] cancel held start for stop-loss: %v", c.op.MachineID, err)
		} else if !ok {
			d.heldStartSync(ctx, c.op.MachineID, c.op.Seq)
		}
		var snap heldStartRow
		changed := false
		h.mu.Lock()
		if r := h.rowLocked(c.op.MachineID, c.op.Seq); r != nil {
			r.busy = false
			if ok {
				r.State, r.Failure, r.Error = db.HeldFailed, db.HeldRefused, c.reason
				snap, changed = *r, true
				cancelled++
			}
		}
		h.mu.Unlock()
		if changed {
			d.pushHeldStartRow(snap)
		}
	}
	return cancelled
}
