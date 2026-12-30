package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EnvAsyncEventQueue controls the per-machine ordered asynchronous event queue that decouples
// Peer.Serve's read loop from event DB I/O and callbacks (#18578). Enabled by default;
// set to "0", "false", "off", "no", or "sync" to fall back to synchronous read-loop dispatch.
const EnvAsyncEventQueue = "PERSONA_DEVICES_ASYNC_EVENT_QUEUE"

const (
	defaultEventQueueMaxDepth = 4096
	defaultUsageQueueMaxDepth = 4096
	// Pending payloads per machine are held to 16 MiB. Each lane has its own share, so neither can starve the other.
	// Beyond the shares a machine holds one health reading and at most one payload per lane larger than the lane's
	// whole share (laneLoad).
	defaultEventQueueMaxBytes = 12 << 20
	defaultUsageQueueMaxBytes = 4 << 20
	eventQueueDrainWait       = 3 * time.Second
	eventQueueDropLogEvery    = 5 * time.Second
	// eventQueueStallWait bounds how long one event may hold a connection's read loop. It stays below the ping
	// timeouts (link.PingTimeout, pingWait), so a stall the worker recovers from never fails a ping.
	eventQueueStallWait = 3 * time.Second
)

var (
	errEventQueueExited    = errors.New("event queue exited")
	errEventQueueAbandoned = errors.New("event queue abandoned its backlog")
	errEventQueueStalled   = errors.New("the manager could not take the node's events in time")
)

const (
	eventLaneMetrics uint8 = iota
	eventLaneUsage
	eventLaneSession
	eventLaneCount
)

func asyncEventQueueEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvAsyncEventQueue))) {
	case "0", "false", "off", "no", "sync":
		return false
	default:
		return true
	}
}

type queuedMachineEvent struct {
	seq uint64
	// barrierSeq is the earliest enqueue sequence represented by this entry so flush waits until
	// every event at or before its mark has completed, even across lanes or coalesced metrics.
	barrierSeq uint64
	peer       *rpc.Peer
	mgrEpoch   uint64
	event      string
	params     json.RawMessage
	// listGap: a session-list event queued before this one was evicted, so the manager forgets its copy of the node's
	// list before this one (a sessions.patch applies only to the list just before it, #18637).
	listGap bool
	// whole: params is a complete session list, scanned once before the queue is locked.
	whole bool
	// replaces is the seq of the lane's last event when this one supersedes it (0: it supersedes none).
	replaces uint64
	resync   bool // ordered recovery in place of an evicted whole list from peer
	covered  bool // a resync whose connection has a later whole list queued
	// oversized: params is larger than its lane's whole share (laneLoad).
	oversized bool
}

// laneLoad is what a lane's pending payloads take of its share. A payload larger than the whole share could never fit,
// so one at a time is kept beside it: its bytes are already in memory, and holding them in the read loop instead would
// hold up every ping and reply behind them.
type laneLoad struct {
	bytes     int
	oversized bool
}

func (l laneLoad) fits(size, limit int) bool {
	if size > limit {
		return !l.oversized
	}
	return l.bytes+size <= limit
}

func (l *laneLoad) add(ev *queuedMachineEvent, limit int) {
	if ev.oversized = len(ev.params) > limit; ev.oversized {
		l.oversized = true
		return
	}
	l.bytes += len(ev.params)
}

func (l *laneLoad) remove(ev queuedMachineEvent) {
	if ev.oversized {
		l.oversized = false
		return
	}
	l.bytes -= len(ev.params)
}

// machineEventQueue is a single-consumer multi-lane queue owned by one Machine. Peer.Serve enqueues incoming node
// events without database I/O. A full lane first gives up what is safe to lose (admitSessionLocked). Only when nothing
// is does the reader wait, and never past stallWait or its own connection (push). One worker goroutine per Machine
// serves three lanes fairly:
//   - metrics: latest-wins 1-slot health readings so a busy device never drops or delays current health;
//   - usage: dedicated ordered FIFO lane with its own share, so session load never evicts or delays usage reports;
//   - session/general: bounded FIFO lane with snapshot coalescing and list-gap tracking.
type machineEventQueue struct {
	machineID   string
	handle      func(peer *rpc.Peer, event string, params json.RawMessage)
	handleEpoch func(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage)
	logf        func(string, ...any)
	lifecycle   context.Context

	maxBytes      int
	usageMaxBytes int
	maxDepth      int
	usageMaxDepth int
	drainWait     time.Duration
	stallWait     time.Duration

	wake chan struct{}
	done chan struct{}

	dropped     atomic.Int64
	lastDropLog atomic.Int64

	mu                   sync.Mutex
	load, usageLoad      laneLoad
	itemsPeak, usagePeak int
	coalesced, pressure  uint64
	abandonedSeq         uint64 // first event left unfinished when the drain deadline expired
	hasMetrics           bool
	pendingMetrics       queuedMachineEvent
	usageItems           []queuedMachineEvent
	items                []queuedMachineEvent
	nextLane             uint8
	seq                  uint64        // sequence number of the most recently enqueued event
	inFlightSeq          uint64        // barrierSeq of the single event currently in flight (0 when idle)
	progress             chan struct{} // closed and replaced after each completed event or exit
	exited               bool

	canResync      func(*rpc.Peer) bool
	onResync       func(peer *rpc.Peer, covered bool)
	onListGap      func() // forgets the manager's copy of the node's list (Machine.listBase)
	listGapPending bool   // a list event was evicted with none queued after it: the next one to arrive carries listGap
}

func newMachineEventQueue(m *Machine, handle func(peer *rpc.Peer, event string, params json.RawMessage)) *machineEventQueue {
	lifecycle := m.ctx
	if lifecycle == nil {
		lifecycle = context.Background()
	}
	return &machineEventQueue{
		machineID:     m.cfg.ID,
		handle:        handle,
		logf:          m.d.logf,
		lifecycle:     lifecycle,
		maxDepth:      defaultEventQueueMaxDepth,
		maxBytes:      defaultEventQueueMaxBytes,
		usageMaxDepth: defaultUsageQueueMaxDepth,
		usageMaxBytes: defaultUsageQueueMaxBytes,
		drainWait:     eventQueueDrainWait,
		stallWait:     eventQueueStallWait,
		wake:          make(chan struct{}, 1),
		done:          make(chan struct{}),
		onListGap:     m.listBase.lost,
		onResync:      m.resyncSessionList,
		canResync:     m.canResyncSessionList,
	}
}

// isHealthMetricsEvent marks device health readings, kept in a dedicated latest-wins slot (#32292).
func isHealthMetricsEvent(event string) bool {
	return event == "metrics"
}

// isUsageReportEvent marks ordered device usage reports, kept in a dedicated FIFO lane (#32292).
func isUsageReportEvent(event string) bool {
	return event == "usage"
}

// isSessionListEvent: the node's session-list events, each read against the one before it (sessions.patch, #18637).
func isSessionListEvent(event string) bool {
	return event == "sessions.changed" || event == nodeproto.EventSessionsPatch
}

// limits is how many events and bytes the event's lane may hold. They are fixed before the first event.
func (q *machineEventQueue) limits(event string) (depth, size int) {
	depth, size = q.maxDepth, q.maxBytes
	if isUsageReportEvent(event) {
		if depth, size = q.usageMaxDepth, q.usageMaxBytes; depth <= 0 {
			depth = defaultUsageQueueMaxDepth
		}
		if size <= 0 {
			size = defaultUsageQueueMaxBytes
		}
		return depth, size
	}
	if depth <= 0 {
		depth = defaultEventQueueMaxDepth
	}
	if size <= 0 {
		size = defaultEventQueueMaxBytes
	}
	return depth, size
}

// enqueue never waits for the worker. False means the event has no room yet or the worker has exited.
func (q *machineEventQueue) enqueue(peer *rpc.Peer, event string, params json.RawMessage) bool {
	return q.enqueueWithEpoch(peer, 0, event, params)
}

func (q *machineEventQueue) enqueueWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) bool {
	ev := q.prepare(peer, mgrEpoch, event, params)
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.exited && q.admitLocked(ev)
}

// push admits the event, waiting while its lane has no room. The wait holds the connection's read loop, so it ends
// with the connection, with the worker, or after stallWait. The queue's lock is free throughout.
func (q *machineEventQueue) push(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) error {
	ev := q.prepare(peer, mgrEpoch, event, params)
	var closed <-chan struct{}
	if peer != nil {
		closed = peer.Done()
	}
	var stalled <-chan time.Time
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		if q.exited {
			// Running this event now would skip the earlier ones the drain gave up on. Only a state write stands alone.
			if q.abandonedSeq != 0 && event != "state.put" {
				q.recordDropLocked(event)
				return errEventQueueAbandoned
			}
			return errEventQueueExited
		}
		if q.admitLocked(ev) {
			return nil
		}
		if stalled == nil {
			q.notePressureLocked(event)
			wait := q.stallWait
			if wait <= 0 {
				wait = eventQueueStallWait
			}
			t := time.NewTimer(wait)
			defer t.Stop()
			stalled = t.C
		}
		progress := q.progressLocked()
		q.mu.Unlock()
		var err error
		select {
		case <-progress:
		case <-closed:
			err = rpc.ErrClosed
		case <-stalled:
			err = errEventQueueStalled
		}
		q.mu.Lock()
		if err != nil {
			if err == errEventQueueStalled {
				q.recordDropLocked(event)
			}
			return err
		}
	}
}

// prepare does everything that reads whole payloads before the queue is locked, so the worker and other connections
// never wait for a scan.
func (q *machineEventQueue) prepare(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) queuedMachineEvent {
	// The RPC decoder already gives an independently retainable payload; the largest are kept as they came.
	if _, limit := q.limits(event); len(params) <= limit {
		params = bytes.Clone(params)
	}
	ev := queuedMachineEvent{peer: peer, mgrEpoch: mgrEpoch, event: event, params: params}
	if !isSnapshotEvent(event) {
		return ev
	}
	rows, whole := scanWholeList(event, params)
	ev.whole = whole
	q.mu.Lock()
	var last queuedMachineEvent
	if n := len(q.items); n > 0 {
		last = q.items[n-1]
	}
	q.mu.Unlock()
	if last.replaceableBy(ev, rows) {
		ev.replaces = last.seq
	}
	return ev
}

func (q *machineEventQueue) admitLocked(ev queuedMachineEvent) bool {
	ev.seq, ev.barrierSeq = q.seq+1, q.seq+1
	switch {
	case isHealthMetricsEvent(ev.event):
		// One slot bounds readings by itself, so no lane's backlog can refuse the current one.
		if q.hasMetrics {
			ev.barrierSeq = q.pendingMetrics.barrierSeq
			q.coalesced++
		}
		q.pendingMetrics, q.hasMetrics = ev, true
	case isUsageReportEvent(ev.event):
		depth, limit := q.limits(ev.event)
		if len(q.usageItems) >= depth || !q.usageLoad.fits(len(ev.params), limit) {
			q.usageItems = q.discardLocked(q.usageItems, &q.usageLoad, &q.usagePeak, ev, queuedMachineEvent.fromClosedPeer)
			if len(q.usageItems) >= depth || !q.usageLoad.fits(len(ev.params), limit) {
				return false
			}
		}
		q.usageLoad.add(&ev, limit)
		q.usageItems = append(q.usageItems, ev)
	default:
		kept, ok := q.admitSessionLocked(ev)
		if !ok {
			return false
		}
		if !kept {
			return true
		}
	}
	q.seq = ev.seq
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

// admitSessionLocked makes room for ev in the session lane, giving up in this order: events of closed connections
// (the worker skips those anyway), display telemetry, and whole lists the node can send again. ok is false when only
// events nothing can replay are left; kept is false when ev is telemetry that found no room.
func (q *machineEventQueue) admitSessionLocked(ev queuedMachineEvent) (kept, ok bool) {
	depth, limit := q.limits(ev.event)
	var superseded queuedMachineEvent
	n := len(q.items)
	replace := ev.replaces != 0 && n > 0 && q.items[n-1].seq == ev.replaces
	if replace {
		superseded = q.items[n-1]
		q.load.remove(superseded)
		q.items[n-1] = queuedMachineEvent{}
		q.items = q.items[:n-1]
		ev.barrierSeq, ev.listGap = superseded.barrierSeq, superseded.listGap
	}
	room := func() bool { return len(q.items) < depth && q.load.fits(len(ev.params), limit) }
	if !room() {
		q.items = q.discardLocked(q.items, &q.load, &q.itemsPeak, ev, queuedMachineEvent.fromClosedPeer)
	}
	if !room() {
		q.items = q.discardLocked(q.items, &q.load, &q.itemsPeak, ev, queuedMachineEvent.telemetry)
	}
	if !room() && ev.telemetry() {
		q.recordDropLocked(ev.event)
		return false, true
	}
	if len(q.items) >= depth {
		if i := eventQueueOverflowVictim(q.items, ev.event); i >= 0 {
			victim := q.items[i]
			q.items = removeQueuedEvent(q.items, i, &q.itemsPeak)
			q.load.remove(victim)
			q.markListGapLocked(i)
			q.recordDropLocked(victim.event)
		}
	}
	if len(q.items) < depth && !room() {
		q.releaseSnapshotsLocked(len(ev.params), limit)
		if !room() && q.canRecoverLocked(ev) {
			ev.becomeResync()
			q.recordDropLocked(ev.event)
		}
	}
	if !room() {
		if replace {
			q.load.add(&superseded, limit)
			q.items = append(q.items, superseded)
		}
		return false, false
	}
	if replace {
		q.coalesced++
	}
	if q.listGapPending && isSessionListEvent(ev.event) {
		ev.listGap, q.listGapPending = true, false
	}
	q.load.add(&ev, limit)
	q.items = append(q.items, ev)
	return true, true
}

// discardLocked removes the lane's oldest matching events until ev has room, in one pass.
func (q *machineEventQueue) discardLocked(items []queuedMachineEvent, load *laneLoad, peak *int, ev queuedMachineEvent, match func(queuedMachineEvent) bool) []queuedMachineEvent {
	depth, limit := q.limits(ev.event)
	held, kept := len(items), 0
	for _, old := range items {
		if (held >= depth || !load.fits(len(ev.params), limit)) && match(old) {
			held--
			load.remove(old)
			if old.telemetry() {
				q.recordDropLocked(old.event)
			}
			continue
		}
		items[kept] = old
		kept++
	}
	if kept == len(items) {
		return items
	}
	*peak = max(*peak, cap(items))
	clear(items[kept:])
	return shrinkQueue(items[:kept], peak)
}

func (q *machineEventQueue) canRecoverLocked(ev queuedMachineEvent) bool {
	return ev.whole && q.onResync != nil && q.canResync != nil && q.canResync(ev.peer)
}

// Keep the sequence and flush barrier in place. The worker invalidates the
// patch base at exactly this point and asks for a whole list even if no more
// events arrive. A queued patch can never apply to the preceding stale list.
func (q *machineEventQueue) releaseSnapshotsLocked(size, limit int) {
	for i := range q.items {
		if q.load.fits(size, limit) {
			return
		}
		ev := &q.items[i]
		if ev.oversized != (size > limit) || !q.canRecoverLocked(*ev) {
			continue // releasing it would make no room for this size, or lose a list for good
		}
		q.load.remove(*ev)
		ev.becomeResync()
		q.recordDropLocked(ev.event)
	}
}

func (q *machineEventQueue) notePressureLocked(event string) {
	q.pressure++
	if q.logf != nil && (q.pressure == 1 || q.pressure%256 == 0) {
		q.logf("[%s] event queue saturated (%d session bytes, %d usage bytes): %q waits for room (total=%d, coalesced=%d)", q.machineID, q.load.bytes, q.usageLoad.bytes, event, q.pressure, q.coalesced)
	}
}

func (q *machineEventQueue) recordDropLocked(event string) {
	total := q.dropped.Add(1)
	now := time.Now().UnixNano()
	last := q.lastDropLog.Load()
	if now-last >= eventQueueDropLogEvery.Nanoseconds() && q.lastDropLog.CompareAndSwap(last, now) && q.logf != nil {
		q.logf("[%s] event queue dropped %q (total dropped=%d, coalesced=%d, session bytes=%d, usage bytes=%d)", q.machineID, event, total, q.coalesced, q.load.bytes, q.usageLoad.bytes)
	}
}

// markListGapLocked marks the first session-list event from index i on, the one that came after an evicted list, or
// the next one to arrive when none is queued. A patch read against the list before the evicted one would build a list
// the node never had; forgetting it instead makes the patch ask for the whole list (sessions.resync).
func (q *machineEventQueue) markListGapLocked(i int) {
	for ; i < len(q.items); i++ {
		if isSessionListEvent(q.items[i].event) {
			q.items[i].listGap = true
			return
		}
	}
	q.listGapPending = true
}

func (q *machineEventQueue) notifyProgressLocked() {
	if q.progress != nil {
		close(q.progress)
		q.progress = nil
	}
}

// progressLocked is closed when the worker next completes an event or exits.
func (q *machineEventQueue) progressLocked() <-chan struct{} {
	if q.progress == nil {
		q.progress = make(chan struct{})
	}
	return q.progress
}

func (q *machineEventQueue) emptyLocked() bool {
	return !q.hasMetrics && len(q.usageItems) == 0 && len(q.items) == 0
}

func (q *machineEventQueue) doneUpToLocked(mark uint64) bool {
	if q.abandonedSeq != 0 && q.abandonedSeq <= mark {
		return false
	}
	if q.inFlightSeq != 0 && q.inFlightSeq <= mark {
		return false
	}
	if q.hasMetrics && q.pendingMetrics.barrierSeq <= mark {
		return false
	}
	if len(q.usageItems) > 0 && q.usageItems[0].barrierSeq <= mark {
		return false
	}
	if len(q.items) > 0 && q.items[0].barrierSeq <= mark {
		return false
	}
	return true
}

// flush waits for the single worker to complete every surviving event enqueued at or before entry,
// for the queue to exit, or for ctx to end. Runs off the read loop (e.g., inside state.load).
func (q *machineEventQueue) flush(ctx context.Context) bool {
	q.mu.Lock()
	mark := q.seq
	for {
		if q.doneUpToLocked(mark) {
			q.mu.Unlock()
			return true
		}
		if q.exited {
			done := q.doneUpToLocked(mark)
			q.mu.Unlock()
			return done
		}
		ch := q.progressLocked()
		q.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
		q.mu.Lock()
	}
}

// A head pop clears one slot without moving the backlog. Track capacity
// before reslicing because the consumed prefix still pins the whole array.
func removeQueuedEvent(items []queuedMachineEvent, i int, peak *int) []queuedMachineEvent {
	*peak = max(*peak, cap(items))
	if i == 0 {
		items[0] = queuedMachineEvent{}
		items = items[1:]
	} else {
		items = slices.Delete(items, i, i+1)
	}
	return shrinkQueue(items, peak)
}

// shrinkQueue releases an array whose burst has passed.
func shrinkQueue(items []queuedMachineEvent, peak *int) []queuedMachineEvent {
	if len(items) == 0 {
		*peak = 0
		return nil
	}
	if *peak >= 64 && len(items) <= *peak/4 {
		smaller := make([]queuedMachineEvent, len(items), len(items)*2)
		copy(smaller, items)
		clear(items)
		*peak = cap(smaller)
		return smaller
	}
	return items
}

func (q *machineEventQueue) popLocked() (queuedMachineEvent, bool) {
	for i := uint8(0); i < eventLaneCount; i++ {
		lane := (q.nextLane + i) % eventLaneCount
		switch lane {
		case eventLaneMetrics:
			if q.hasMetrics {
				ev := q.pendingMetrics
				q.pendingMetrics = queuedMachineEvent{}
				q.hasMetrics = false
				q.nextLane = eventLaneUsage
				q.inFlightSeq = ev.barrierSeq
				return ev, true
			}
		case eventLaneUsage:
			if len(q.usageItems) > 0 {
				ev := q.usageItems[0]
				q.usageItems = removeQueuedEvent(q.usageItems, 0, &q.usagePeak)
				q.nextLane = eventLaneSession
				q.usageLoad.remove(ev)
				q.inFlightSeq = ev.barrierSeq
				return ev, true
			}
		case eventLaneSession:
			if len(q.items) > 0 {
				ev := q.items[0]
				q.items = removeQueuedEvent(q.items, 0, &q.itemsPeak)
				q.nextLane = eventLaneMetrics
				q.load.remove(ev)
				ev.covered = ev.resync && slices.ContainsFunc(q.items, func(later queuedMachineEvent) bool {
					return later.whole && later.peer == ev.peer
				})
				q.inFlightSeq = ev.barrierSeq
				return ev, true
			}
		}
	}
	return queuedMachineEvent{}, false
}

func (q *machineEventQueue) run() {
	defer func() {
		q.mu.Lock()
		q.exited = true
		q.notifyProgressLocked()
		q.mu.Unlock()
		close(q.done)
	}()

	for {
		q.mu.Lock()
		ev, ok := q.popLocked()
		if !ok {
			if q.lifecycle.Err() != nil {
				q.exited = true
				q.notifyProgressLocked()
				q.mu.Unlock()
				return
			}
			q.mu.Unlock()
			select {
			case <-q.wake:
				continue
			case <-q.lifecycle.Done():
				q.drain()
				return
			}
		}
		q.mu.Unlock()

		q.dispatch(ev)
		if q.lifecycle.Err() != nil {
			q.drain()
			return
		}
	}
}

func (q *machineEventQueue) dispatch(ev queuedMachineEvent) {
	if ev.listGap && q.onListGap != nil && !ev.fromClosedPeer() {
		q.onListGap()
	}
	if ev.resync {
		q.onResync(ev.peer, ev.covered)
	} else if q.handleEpoch != nil {
		q.handleEpoch(ev.peer, ev.mgrEpoch, ev.event, ev.params)
	} else {
		q.handle(ev.peer, ev.event, ev.params)
	}
	q.mu.Lock()
	if q.inFlightSeq == ev.barrierSeq {
		q.inFlightSeq = 0
	}
	q.notifyProgressLocked()
	q.mu.Unlock()
}

func (q *machineEventQueue) drain() {
	wait := q.drainWait
	if wait <= 0 {
		wait = eventQueueDrainWait
	}
	deadline := time.Now().Add(wait)
	for {
		q.mu.Lock()
		if q.emptyLocked() || !time.Now().Before(deadline) {
			remaining := len(q.items) + len(q.usageItems)
			if q.hasMetrics {
				remaining++
			}
			if remaining > 0 {
				q.dropped.Add(int64(remaining))
				if q.logf != nil {
					q.logf("[%s] event queue drain expired with %d events (%d bytes) unfinished", q.machineID, remaining, q.load.bytes+q.usageLoad.bytes)
				}
			}
			listLost := false
			for !q.emptyLocked() {
				ev, _ := q.popLocked()
				listLost = listLost || isSessionListEvent(ev.event)
				if q.abandonedSeq == 0 || ev.barrierSeq < q.abandonedSeq {
					q.abandonedSeq = ev.barrierSeq
				}
			}
			if listLost && q.onListGap != nil {
				q.onListGap() // no later patch may apply to the list before the abandoned ones
			}
			q.inFlightSeq = 0
			q.exited = true
			q.notifyProgressLocked()
			q.mu.Unlock()
			return
		}
		ev, _ := q.popLocked()
		q.mu.Unlock()
		q.dispatch(ev)
	}
}

func (q *machineEventQueue) waitDone(limit time.Duration) bool {
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-q.done:
		return true
	case <-t.C:
		return false
	}
}

// dispatchPeerEvent handles a non-restarting event arriving on peer's read loop.
// Tunnel stream events stay on the O(1) in-memory fast path; all other events go through the
// per-machine ordered asynchronous event queue when enabled and m.ctx is active.
func (m *Machine) dispatchPeerEvent(peer *rpc.Peer, event string, params json.RawMessage) {
	m.dispatchPeerEventWithEpoch(peer, 0, event, params)
}

func (m *Machine) dispatchPeerEventWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) {
	if m.onNetStreamEvent(event, params) {
		return // tunnel stream events stay on the O(1) in-memory bridge path
	}
	if peer != nil {
		select {
		case <-peer.Done():
			return
		default:
		}
		if mgrEpoch == 0 {
			m.mu.Lock()
			if m.peer == peer {
				mgrEpoch = m.connEpoch.Load()
			}
			m.mu.Unlock()
		}
	}
	if !asyncEventQueueEnabled() || m.ctx == nil {
		m.runPeerEventSyncWithEpoch(peer, mgrEpoch, event, params)
		return
	}
	q := m.ensureEventQueue()
	switch err := q.push(peer, mgrEpoch, event, params); {
	case errors.Is(err, errEventQueueExited):
		// Shutdown window after the worker finished its backlog: preserve legacy bounded synchronous fallback.
		m.runPeerEventSyncWithEpoch(peer, mgrEpoch, event, params)
	case errors.Is(err, errEventQueueStalled) && peer != nil:
		// The event cannot be dropped in silence and the reader cannot wait longer. A new connection starts from
		// the node's whole state, as after any cut.
		m.d.logf("[%s] event queue took nothing for %q in time: connecting again", m.cfg.ID, event)
		peer.Close(err)
	}
}

func (m *Machine) runPeerEventSync(peer *rpc.Peer, event string, params json.RawMessage) {
	m.runPeerEventSyncWithEpoch(peer, 0, event, params)
}

func (m *Machine) runPeerEventSyncWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) {
	m.eventRetire.Lock()
	defer m.eventRetire.Unlock()
	if peer != nil {
		select {
		case <-peer.Done():
			return
		default:
		}
	}
	m.dispatchCheckedEventWithEpoch(peer, mgrEpoch, event, params)
}

func (m *Machine) handleQueuedPeerEvent(peer *rpc.Peer, event string, params json.RawMessage) {
	m.handleQueuedPeerEventWithEpoch(peer, 0, event, params)
}

func (m *Machine) handleQueuedPeerEventWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) {
	m.eventRetire.Lock()
	defer m.eventRetire.Unlock()
	if peer != nil && event != "state.put" {
		select {
		case <-peer.Done():
			return
		default:
		}
	}
	m.dispatchCheckedEventWithEpoch(peer, mgrEpoch, event, params)
}

func (m *Machine) dispatchCheckedEventWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) {
	switch event {
	case "metrics":
		if m.stopped() {
			return
		}
		epoch := mgrEpoch
		if peer != nil {
			m.mu.Lock()
			curPeer, curEpoch := m.peer, m.connEpoch.Load()
			m.mu.Unlock()
			if curPeer != peer {
				return
			}
			if epoch == 0 {
				epoch = curEpoch
			}
		}
		m.d.onMetricsForEpoch(m.cfg.ID, epoch, params)
		m.forgetIfStopped()
		return
	case "state.put":
		epoch := mgrEpoch
		if epoch == 0 && peer != nil {
			m.mu.Lock()
			if m.peer == peer {
				epoch = m.connEpoch.Load()
			}
			m.mu.Unlock()
		}
		m.onStatePutForEpoch(epoch, params)
		return
	}
	m.onEvent(event, params)
}

func (m *Machine) ensureEventQueue() *machineEventQueue {
	m.eventQueueOnce.Do(func() {
		q := newMachineEventQueue(m, m.handleQueuedPeerEvent)
		q.handleEpoch = m.handleQueuedPeerEventWithEpoch
		m.eventQueueMu.Lock()
		m.eventQueue = q
		m.eventQueueMu.Unlock()
		m.d.workers.Add(1)
		go func() {
			defer m.d.workers.Done()
			q.run()
		}()
	})
	m.eventQueueMu.Lock()
	q := m.eventQueue
	m.eventQueueMu.Unlock()
	return q
}

// awaitQueuedEvents is the state.load flush barrier: it waits until all events enqueued on this
// Machine before state.load began (including any state.put behind a slower event) have been
// processed by the event queue worker, bounded by one Store wait budget.
func (m *Machine) awaitQueuedEvents(ctx context.Context) {
	m.eventQueueMu.Lock()
	q := m.eventQueue
	m.eventQueueMu.Unlock()
	if q == nil {
		return
	}
	wait := m.storeWait
	if wait <= 0 {
		wait = nodeStoreWait
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	q.flush(wctx)
}
