package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EnvAsyncEventQueue controls the per-machine ordered asynchronous event queue that decouples
// Peer.Serve's read loop from event DB I/O and callbacks (#18578). Enabled by default;
// set to "0", "false", "off", "no", or "sync" to fall back to synchronous read-loop dispatch.
const EnvAsyncEventQueue = "PERSONA_DEVICES_ASYNC_EVENT_QUEUE"

const (
	defaultEventQueueMaxDepth = 4096
	defaultUsageQueueMaxDepth = 4096
	eventQueueDrainWait       = 3 * time.Second
	eventQueueDropLogEvery    = 5 * time.Second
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
}

// machineEventQueue is a single-consumer multi-lane queue owned by one Machine. Peer.Serve enqueues
// incoming node events without touching the database or blocking frameAck / replies, while one worker
// goroutine per Machine serves three lanes fairly:
//   - metrics: latest-wins 1-slot health readings so a busy device never drops or delays current health;
//   - usage: dedicated ordered FIFO lane so usage reports are never evicted by session load;
//   - session/general: bounded FIFO lane with telemetry drop priority and list-gap tracking.
type machineEventQueue struct {
	machineID   string
	handle      func(peer *rpc.Peer, event string, params json.RawMessage)
	handleEpoch func(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage)
	logf        func(string, ...any)
	lifecycle   context.Context

	maxDepth      int
	usageMaxDepth int
	drainWait     time.Duration

	wake chan struct{}
	done chan struct{}

	dropped     atomic.Int64
	lastDropLog atomic.Int64

	mu             sync.Mutex
	hasMetrics     bool
	pendingMetrics queuedMachineEvent
	usageItems     []queuedMachineEvent
	items          []queuedMachineEvent
	nextLane       uint8
	seq            uint64        // sequence number of the most recently enqueued event
	inFlightSeq    uint64        // barrierSeq of the single event currently in flight (0 when idle)
	progress       chan struct{} // closed and replaced after each completed event or exit
	exited         bool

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
		usageMaxDepth: defaultUsageQueueMaxDepth,
		drainWait:     eventQueueDrainWait,
		wake:          make(chan struct{}, 1),
		done:          make(chan struct{}),
		onListGap:     m.listBase.forget,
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

// isDroppableTelemetryEvent marks high-frequency replaceable session telemetry events that may be
// evicted first if a severely stalled consumer fills the bounded session event queue.
func isDroppableTelemetryEvent(event string) bool {
	return event == "sessions.revs" || event == proto.EventLiveRate
}

// isSessionListEvent: the node's session-list events, each read against the one before it (sessions.patch, #18637).
func isSessionListEvent(event string) bool {
	return event == "sessions.changed" || event == nodeproto.EventSessionsPatch
}

func (q *machineEventQueue) sessionLimitLocked() int {
	if q.maxDepth <= 0 {
		return defaultEventQueueMaxDepth
	}
	return q.maxDepth
}

func (q *machineEventQueue) usageLimitLocked() int {
	if q.usageMaxDepth <= 0 {
		return defaultUsageQueueMaxDepth
	}
	return q.usageMaxDepth
}

// enqueue handles one event without waiting for the worker. True includes events discarded
// at capacity or coalesced into the latest health reading. False tells the caller to dispatch
// synchronously after the worker has exited.
func (q *machineEventQueue) enqueue(peer *rpc.Peer, event string, params json.RawMessage) bool {
	return q.enqueueWithEpoch(peer, 0, event, params)
}

func (q *machineEventQueue) enqueueWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) bool {
	cloned := bytes.Clone(params)

	q.mu.Lock()
	if q.exited {
		q.mu.Unlock()
		return false
	}
	switch {
	case isHealthMetricsEvent(event):
		q.seq++
		barrier := q.seq
		if q.hasMetrics {
			barrier = q.pendingMetrics.barrierSeq
		}
		q.pendingMetrics = queuedMachineEvent{
			seq:        q.seq,
			barrierSeq: barrier,
			peer:       peer,
			mgrEpoch:   mgrEpoch,
			event:      event,
			params:     cloned,
		}
		q.hasMetrics = true
	case isUsageReportEvent(event):
		limit := q.usageLimitLocked()
		if len(q.usageItems) >= limit {
			copy(q.usageItems, q.usageItems[1:])
			q.usageItems[len(q.usageItems)-1] = queuedMachineEvent{}
			q.usageItems = q.usageItems[:len(q.usageItems)-1]
			q.recordDropLocked(event, limit)
		}
		q.seq++
		q.usageItems = append(q.usageItems, queuedMachineEvent{
			seq:        q.seq,
			barrierSeq: q.seq,
			peer:       peer,
			mgrEpoch:   mgrEpoch,
			event:      event,
			params:     cloned,
		})
	default:
		limit := q.sessionLimitLocked()
		if len(q.items) >= limit && !q.makeRoomLocked(event, limit) {
			q.mu.Unlock()
			return true
		}
		q.seq++
		ev := queuedMachineEvent{
			seq:        q.seq,
			barrierSeq: q.seq,
			peer:       peer,
			mgrEpoch:   mgrEpoch,
			event:      event,
			params:     cloned,
		}
		if q.listGapPending && isSessionListEvent(event) {
			ev.listGap, q.listGapPending = true, false
		}
		q.items = append(q.items, ev)
	}
	q.mu.Unlock()

	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *machineEventQueue) makeRoomLocked(incoming string, limit int) bool {
	if len(q.items) == 0 {
		return true
	}
	evictIdx := eventQueueOverflowVictim(q.items, incoming)
	if evictIdx == len(q.items) {
		q.recordDropLocked(incoming, limit)
		return false
	}
	evicted := q.items[evictIdx]
	copy(q.items[evictIdx:], q.items[evictIdx+1:])
	q.items[len(q.items)-1] = queuedMachineEvent{}
	q.items = q.items[:len(q.items)-1]
	if isSessionListEvent(evicted.event) {
		q.markListGapLocked(evictIdx)
	}
	q.recordDropLocked(evicted.event, limit)
	return true
}

func (q *machineEventQueue) recordDropLocked(event string, limit int) {
	total := q.dropped.Add(1)
	now := time.Now().UnixNano()
	last := q.lastDropLog.Load()
	if now-last >= eventQueueDropLogEvery.Nanoseconds() && q.lastDropLog.CompareAndSwap(last, now) && q.logf != nil {
		q.logf("[%s] event queue full (%d): dropped %q (total dropped=%d)", q.machineID, limit, event, total)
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

func (q *machineEventQueue) emptyLocked() bool {
	return !q.hasMetrics && len(q.usageItems) == 0 && len(q.items) == 0
}

func (q *machineEventQueue) doneUpToLocked(mark uint64) bool {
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
		if q.progress == nil {
			q.progress = make(chan struct{})
		}
		ch := q.progress
		q.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
		q.mu.Lock()
	}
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
				copy(q.usageItems, q.usageItems[1:])
				q.usageItems[len(q.usageItems)-1] = queuedMachineEvent{}
				q.usageItems = q.usageItems[:len(q.usageItems)-1]
				q.nextLane = eventLaneSession
				q.inFlightSeq = ev.barrierSeq
				return ev, true
			}
		case eventLaneSession:
			if len(q.items) > 0 {
				ev := q.items[0]
				copy(q.items, q.items[1:])
				q.items[len(q.items)-1] = queuedMachineEvent{}
				q.items = q.items[:len(q.items)-1]
				q.nextLane = eventLaneMetrics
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
	if ev.listGap && q.onListGap != nil {
		q.onListGap()
	}
	if q.handleEpoch != nil {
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
	if q.enqueueWithEpoch(peer, mgrEpoch, event, params) {
		return
	}
	// Shutdown window after queue exit: preserve legacy bounded synchronous fallback.
	m.runPeerEventSyncWithEpoch(peer, mgrEpoch, event, params)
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
