package resident

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// DefaultNodeHandoverHoldBudget is the maximum TTL for buffered outbound node events and hold waits.
	DefaultNodeHandoverHoldBudget = 15 * time.Second
	// MaxNodeHandoverHoldBudget clamps any caller-requested hold_ms to 15s.
	MaxNodeHandoverHoldBudget = 15 * time.Second
	// MaxNodeBufferedEvents caps queued outbound node events per manager scope during a handover hold.
	MaxNodeBufferedEvents = 256
	// MaxNodeBufferedBytes caps total buffered outbound event payload bytes per manager scope.
	MaxNodeBufferedBytes = 4 << 20
)

// ErrNodeHandoverHoldTimeout reports that a node hold wait exceeded the 15s handover budget.
var ErrNodeHandoverHoldTimeout = errors.New("resident: manager handover hold timed out")

// BufferedNodeEvent is one outbound node event queued while the owning manager is in a handover hold.
type BufferedNodeEvent struct {
	event   string
	payload []byte
	at      time.Time
}

func (e BufferedNodeEvent) Event() string   { return e.event }
func (e BufferedNodeEvent) Payload() []byte { return bytes.Clone(e.payload) }
func (e BufferedNodeEvent) At() time.Time   { return e.at }

// NodeHandoverStats summarizes a scope's handover hold state and buffering counters.
type NodeHandoverStats struct {
	holding           bool
	plannedDisconnect bool
	epoch             int64
	highEpoch         int64
	buffered          int
	bufferedBytes     int
	droppedTotal      int64
	flushedTotal      int64
	staleRejected     int64
	timeoutTotal      int64
}

func (s NodeHandoverStats) Holding() bool           { return s.holding }
func (s NodeHandoverStats) PlannedDisconnect() bool { return s.plannedDisconnect }
func (s NodeHandoverStats) Epoch() int64            { return s.epoch }
func (s NodeHandoverStats) HighEpoch() int64        { return s.highEpoch }
func (s NodeHandoverStats) Buffered() int           { return s.buffered }
func (s NodeHandoverStats) BufferedBytes() int      { return s.bufferedBytes }
func (s NodeHandoverStats) DroppedTotal() int64     { return s.droppedTotal }
func (s NodeHandoverStats) FlushedTotal() int64     { return s.flushedTotal }
func (s NodeHandoverStats) StaleRejected() int64    { return s.staleRejected }
func (s NodeHandoverStats) TimeoutTotal() int64     { return s.timeoutTotal }

type flushBatch struct {
	peer  *rpc.Peer
	items []BufferedNodeEvent
}

type scopeHandover struct {
	holding           bool
	plannedDisconnect bool
	generation        uint64
	epoch             int64
	expectedNext      int64
	highEpoch         int64
	deadline          time.Time
	timer             *time.Timer
	doneCh            chan struct{}
	events            []BufferedNodeEvent
	bufferedBytes     int
	flushQueue        []flushBatch
	flushing          bool
	droppedTotal      int64
	flushedTotal      int64
	staleRejected     int64
	timeoutTotal      int64
}

// HandoverHold manages per-scope manager.handover epoch fencing, planned-disconnect marking,
// bounded outbound node event buffering (15s TTL), and mcp.call hold waiting on a Resident node.
type HandoverHold struct {
	mu            sync.Mutex
	closed        bool
	scopes        map[string]*scopeHandover
	defaultBudget time.Duration
	maxEvents     int
	maxBytes      int
	nowFn         func() time.Time
	forceEnabled  bool // tests may override PERSONA_MANAGER_HOT_HANDOVER per instance
	flushWg       sync.WaitGroup
}

// NewHandoverHold creates a ready-to-use Resident HandoverHold.
func NewHandoverHold() *HandoverHold {
	return &HandoverHold{
		scopes:        make(map[string]*scopeHandover),
		defaultBudget: DefaultNodeHandoverHoldBudget,
		maxEvents:     MaxNodeBufferedEvents,
		maxBytes:      MaxNodeBufferedBytes,
	}
}

// SetLimits configures custom hold TTL and buffer ceilings (primarily for tests).
func (h *HandoverHold) SetLimits(defaultBudget time.Duration, maxEvents, maxBytes int) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.defaultBudget = defaultBudget
	h.maxEvents = maxEvents
	h.maxBytes = maxBytes
	h.mu.Unlock()
}

// SetForceEnabled forces hot handover handling on/off on this instance regardless of env (tests).
func (h *HandoverHold) SetForceEnabled(on bool) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.forceEnabled = on
	h.mu.Unlock()
}

func (h *HandoverHold) enabledLocked() bool {
	return h.forceEnabled || assistantwire.HotHandoverEnabled()
}

func (h *HandoverHold) nowLocked() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func (h *HandoverHold) clampBudgetLocked(d time.Duration) time.Duration {
	def := h.defaultBudget
	if def <= 0 {
		def = DefaultNodeHandoverHoldBudget
	}
	if d <= 0 {
		d = def
	}
	if d > MaxNodeHandoverHoldBudget {
		d = MaxNodeHandoverHoldBudget
	}
	return d
}

func (h *HandoverHold) maxEventsLocked() int {
	if h.maxEvents > 0 {
		return h.maxEvents
	}
	return MaxNodeBufferedEvents
}

func (h *HandoverHold) maxBytesLocked() int {
	if h.maxBytes > 0 {
		return h.maxBytes
	}
	return MaxNodeBufferedBytes
}

func (h *HandoverHold) scopeLocked(scope string) *scopeHandover {
	norm := normalizeManagerScope(scope)
	if h.scopes == nil {
		h.scopes = make(map[string]*scopeHandover)
	}
	s := h.scopes[norm]
	if s == nil {
		s = &scopeHandover{}
		h.scopes[norm] = s
	}
	return s
}

func (s *scopeHandover) wakeLocked() {
	if s.doneCh != nil {
		close(s.doneCh)
		s.doneCh = nil
	}
}

// Handle processes an epoch-fenced manager.handover message (RPC or Event) for conn's manager scope.
//
// Security/Fence invariant (W4-2a Hook #8): manager.handover is NEVER read-only and ALWAYS rejects
// stale epochs (< highest observed epoch in epochFence or local highEpoch) fail-closed regardless
// of PERSONA_NODE_MANAGER_EPOCH_MODE.
//
// Returns the acknowledgement reply plus any buffered outbound events ready to flush after Confirm/Abort.
func (h *HandoverHold) Handle(
	ctx context.Context,
	epochFence *ManagerEpochFence,
	conn *ConnEpoch,
	msg assistantwire.ManagerHandover,
) (assistantwire.ManagerHandoverReply, []BufferedNodeEvent, error) {
	if h == nil {
		return assistantwire.ManagerHandoverReply{OK: false}, nil, nil
	}
	if !msg.Phase.Valid() {
		return assistantwire.ManagerHandoverReply{}, nil, &rpc.Error{
			Code:    "invalid_params",
			Message: fmt.Sprintf("invalid manager.handover phase %q", msg.Phase.String()),
		}
	}
	scope, connEpoch := conn.get()
	callerEpoch := rpc.CallerEpoch(ctx)
	effective := callerEpoch
	if effective <= 0 {
		effective = connEpoch
	}
	if effective <= 0 {
		effective = msg.Epoch
	}

	var fenceHigh int64
	if epochFence != nil {
		fenceHigh = epochFence.Highest(scope)
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return assistantwire.ManagerHandoverReply{OK: false}, nil, nil
	}
	st := h.scopeLocked(scope)
	high := max(fenceHigh, st.highEpoch)
	if (effective <= 0 && msg.Epoch <= 0) || (effective > 0 && effective < high) || (msg.Epoch > 0 && msg.Epoch < high) || (msg.Epoch > 0 && effective > 0 && msg.Epoch < effective) {
		st.staleRejected++
		h.mu.Unlock()
		rejectedEpoch := msg.Epoch
		if rejectedEpoch <= 0 || (effective > 0 && effective < rejectedEpoch) {
			rejectedEpoch = effective
		}
		return assistantwire.ManagerHandoverReply{}, nil, &rpc.Error{
			Code:    nodeproto.CodeStaleManagerEpoch,
			Message: fmt.Sprintf("stale manager epoch %d < %d for scope %s on %s", rejectedEpoch, high, scope, assistantwire.MethodManagerHandover),
		}
	}
	observed := max(effective, msg.Epoch)
	if observed > st.highEpoch {
		st.highEpoch = observed
	}
	enabled := h.enabledLocked()
	if !enabled {
		h.mu.Unlock()
		if epochFence != nil && observed > 0 {
			epochFence.Observe(scope, observed)
		}
		return assistantwire.ManagerHandoverReply{OK: false, Epoch: observed}, nil, nil
	}

	var flush []BufferedNodeEvent
	var reply assistantwire.ManagerHandoverReply
	switch {
	case msg.Phase.IsBegin():
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		dur := h.clampBudgetLocked(time.Duration(msg.HoldMS) * time.Millisecond)
		st.generation++
		gen := st.generation
		st.holding = true
		st.plannedDisconnect = true
		st.epoch = observed
		st.expectedNext = msg.ExpectedNextEpoch
		st.deadline = h.nowLocked().Add(dur)
		if st.doneCh == nil {
			st.doneCh = make(chan struct{})
		}
		normScope := normalizeManagerScope(scope)
		st.timer = time.AfterFunc(dur, func() { h.expire(normScope, gen) })
		reply = assistantwire.ManagerHandoverReply{OK: true, Held: true, Epoch: observed}
	case msg.Phase.IsConfirmed(), msg.Phase.IsAborted():
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		st.holding = false
		st.plannedDisconnect = false
		st.epoch = observed
		st.expectedNext = 0
		st.deadline = time.Time{}
		flush = st.events
		st.events = nil
		st.bufferedBytes = 0
		st.flushedTotal += int64(len(flush))
		st.wakeLocked()
		reply = assistantwire.ManagerHandoverReply{OK: true, Held: false, Epoch: observed}
	}
	h.mu.Unlock()
	if epochFence != nil && observed > 0 {
		epochFence.Observe(scope, observed)
	}
	return reply, flush, nil
}

// HandleRaw decodes params JSON as assistantwire.ManagerHandover and delegates to Handle.
func (h *HandoverHold) HandleRaw(
	ctx context.Context,
	epochFence *ManagerEpochFence,
	conn *ConnEpoch,
	params json.RawMessage,
) (assistantwire.ManagerHandoverReply, []BufferedNodeEvent, error) {
	var msg assistantwire.ManagerHandover
	if err := json.Unmarshal(params, &msg); err != nil {
		return assistantwire.ManagerHandoverReply{}, nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	return h.Handle(ctx, epochFence, conn, msg)
}

func (h *HandoverHold) expire(scope string, gen uint64) {
	h.mu.Lock()
	st := h.scopes[scope]
	if st == nil || !st.holding || st.generation != gen {
		h.mu.Unlock()
		return
	}
	st.holding = false
	st.plannedDisconnect = false
	st.timer = nil
	st.deadline = time.Time{}
	st.droppedTotal += int64(len(st.events))
	st.events = nil
	st.bufferedBytes = 0
	st.timeoutTotal++
	st.wakeLocked()
	h.mu.Unlock()
}

// BufferEvent buffers an outbound node event while scope is in an active handover hold.
// Returns true if buffered (caller should NOT send on the frozen/old socket now), or false if no hold is active.
func (h *HandoverHold) BufferEvent(scope, event string, payload []byte) bool {
	if h == nil || event == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || !h.enabledLocked() {
		return false
	}
	st := h.scopes[normalizeManagerScope(scope)]
	if st == nil || !st.holding {
		return false
	}
	maxEv := h.maxEventsLocked()
	maxB := h.maxBytesLocked()
	if len(payload) > maxB {
		st.droppedTotal++
		return true
	}
	for len(st.events) >= maxEv || (st.bufferedBytes+len(payload) > maxB && len(st.events) > 0) {
		st.bufferedBytes -= len(st.events[0].payload)
		st.events = st.events[1:]
		st.droppedTotal++
	}
	cp := bytes.Clone(payload)
	st.events = append(st.events, BufferedNodeEvent{event: event, payload: cp, at: h.nowLocked()})
	st.bufferedBytes += len(cp)
	return true
}

// FlushEvents drains and replays all currently buffered events for scope via send in FIFO order.
func (h *HandoverHold) FlushEvents(scope string, send func(event string, payload []byte) error) int {
	if h == nil || send == nil {
		return 0
	}
	h.mu.Lock()
	st := h.scopes[normalizeManagerScope(scope)]
	if st == nil || len(st.events) == 0 {
		h.mu.Unlock()
		return 0
	}
	items := st.events
	st.events = nil
	st.bufferedBytes = 0
	st.flushedTotal += int64(len(items))
	h.mu.Unlock()
	return ReplayBufferedEvents(items, send)
}

// ReplayBufferedEvents invokes send for each buffered event in strict FIFO order and returns sent count.
func ReplayBufferedEvents(items []BufferedNodeEvent, send func(event string, payload []byte) error) int {
	if send == nil || len(items) == 0 {
		return 0
	}
	sent := 0
	for _, ev := range items {
		if err := send(ev.event, ev.payload); err == nil {
			sent++
		}
	}
	return sent
}

// WaitHold blocks while scope has an active handover hold (bounded by the 15s hold timer or ctx).
func (h *HandoverHold) WaitHold(ctx context.Context, scope string) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if h.closed || !h.enabledLocked() {
		h.mu.Unlock()
		return nil
	}
	st := h.scopes[normalizeManagerScope(scope)]
	if st == nil || !st.holding {
		h.mu.Unlock()
		return nil
	}
	ch := st.doneCh
	if ch == nil {
		ch = make(chan struct{})
		st.doneCh = ch
	}
	h.mu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// IsHolding reports whether scope currently has an active handover hold.
func (h *HandoverHold) IsHolding(scope string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.scopes[normalizeManagerScope(scope)]
	return !h.closed && st != nil && st.holding
}

// IsPlannedDisconnect reports whether a disconnect for scope is part of an announced manager handover.
func (h *HandoverHold) IsPlannedDisconnect(scope string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.scopes[normalizeManagerScope(scope)]
	return !h.closed && st != nil && st.plannedDisconnect
}

// Stats returns a point-in-time snapshot of handover hold metrics for scope.
func (h *HandoverHold) Stats(scope string) NodeHandoverStats {
	if h == nil {
		return NodeHandoverStats{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.scopes[normalizeManagerScope(scope)]
	if st == nil {
		return NodeHandoverStats{}
	}
	return NodeHandoverStats{
		holding:           st.holding,
		plannedDisconnect: st.plannedDisconnect,
		epoch:             st.epoch,
		highEpoch:         st.highEpoch,
		buffered:          len(st.events),
		bufferedBytes:     st.bufferedBytes,
		droppedTotal:      st.droppedTotal,
		flushedTotal:      st.flushedTotal,
		staleRejected:     st.staleRejected,
		timeoutTotal:      st.timeoutTotal,
	}
}

// Close stops all active hold timers and releases any waiting callers with zero leaks.
func (h *HandoverHold) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.closed = true
	for _, st := range h.scopes {
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		st.holding = false
		st.plannedDisconnect = false
		st.events = nil
		st.bufferedBytes = 0
		st.flushQueue = nil
		st.wakeLocked()
	}
	h.mu.Unlock()
}

// WaitFlush blocks until all queued asynchronous event flushes complete (for deterministic tests).
func (h *HandoverHold) WaitFlush() {
	if h != nil {
		h.flushWg.Wait()
	}
}

// BufferNotifyFunc returns an rpc.Peer.BufferNotify hook bound to conn's manager scope.
// When no hold is active (or hot handover is disabled), encode is not invoked.
func (h *HandoverHold) BufferNotifyFunc(conn *ConnEpoch) func(event string, encode func() ([]byte, error)) bool {
	if h == nil {
		return nil
	}
	return func(event string, encode func() ([]byte, error)) bool {
		if event == "" || event == assistantwire.EventManagerHandover {
			return false
		}
		scope, _ := conn.get()
		if !h.IsHolding(scope) {
			return false
		}
		payload, err := encode()
		if err != nil {
			return false
		}
		return h.BufferEvent(scope, event, payload)
	}
}

// WaitConn waits out any active handover hold for conn's manager scope.
func (h *HandoverHold) WaitConn(ctx context.Context, conn *ConnEpoch) error {
	if h == nil {
		return nil
	}
	scope, _ := conn.get()
	return h.WaitHold(ctx, scope)
}

// CallAfterConnHold waits out any active handover hold for conn before invoking call.
func (h *HandoverHold) CallAfterConnHold(ctx context.Context, conn *ConnEpoch, call func() error) error {
	if err := h.WaitConn(ctx, conn); err != nil {
		return err
	}
	return call()
}

// IsConnPlannedDisconnect reports whether conn's manager scope is in an announced handover disconnect.
func (h *HandoverHold) IsConnPlannedDisconnect(conn *ConnEpoch) bool {
	if h == nil {
		return false
	}
	scope, _ := conn.get()
	return h.IsPlannedDisconnect(scope)
}

func flushBufferedToPeer(peer *rpc.Peer, items []BufferedNodeEvent) {
	if peer == nil || len(items) == 0 {
		return
	}
	ReplayBufferedEvents(items, func(ev string, payload []byte) error {
		return peer.Notify(ev, json.RawMessage(payload))
	})
}

// enqueueFlush schedules FIFO replay of items onto peer off the rpc.Peer read loop,
// preserving strict per-scope event ordering without risking full-pipe deadlocks.
func (h *HandoverHold) enqueueFlush(scope string, peer *rpc.Peer, items []BufferedNodeEvent) {
	if h == nil || peer == nil || len(items) == 0 {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	st := h.scopeLocked(scope)
	st.flushQueue = append(st.flushQueue, flushBatch{peer: peer, items: items})
	if !st.flushing {
		st.flushing = true
		h.flushWg.Add(1)
		go h.drainFlushQueue(st)
	}
	h.mu.Unlock()
}

func (h *HandoverHold) drainFlushQueue(st *scopeHandover) {
	defer h.flushWg.Done()
	for {
		h.mu.Lock()
		if h.closed || len(st.flushQueue) == 0 {
			st.flushQueue = nil
			st.flushing = false
			h.mu.Unlock()
			return
		}
		batch := st.flushQueue[0]
		copy(st.flushQueue, st.flushQueue[1:])
		st.flushQueue[len(st.flushQueue)-1] = flushBatch{}
		st.flushQueue = st.flushQueue[:len(st.flushQueue)-1]
		h.mu.Unlock()
		flushBufferedToPeer(batch.peer, batch.items)
	}
}

// HandleEvent processes an incoming manager.handover event and asynchronously flushes buffered events
// in strict FIFO order on confirm/abort without blocking the rpc.Peer read loop.
// Returns true if event was assistantwire.EventManagerHandover (including fail-closed stale rejections).
func (h *HandoverHold) HandleEvent(
	ctx context.Context,
	epochFence *ManagerEpochFence,
	conn *ConnEpoch,
	peer *rpc.Peer,
	event string,
	params json.RawMessage,
) bool {
	if event != assistantwire.EventManagerHandover {
		return false
	}
	_, flush, err := h.HandleRaw(ctx, epochFence, conn, params)
	if err == nil && len(flush) > 0 {
		scope, _ := conn.get()
		h.enqueueFlush(scope, peer, flush)
	}
	return true
}

// HandleMethod handles an incoming manager.handover RPC and schedules async FIFO flush of buffered events after the reply.
func (h *HandoverHold) HandleMethod(
	ctx context.Context,
	epochFence *ManagerEpochFence,
	conn *ConnEpoch,
	peer *rpc.Peer,
	params json.RawMessage,
) (assistantwire.ManagerHandoverReply, error) {
	reply, flush, err := h.HandleRaw(ctx, epochFence, conn, params)
	if err != nil {
		return assistantwire.ManagerHandoverReply{}, err
	}
	if len(flush) > 0 {
		scope, _ := conn.get()
		schedule := func() { h.enqueueFlush(scope, peer, flush) }
		if !rpc.AfterReply(ctx, schedule) {
			schedule()
		}
	}
	return reply, nil
}

// ObserveHandshake ends an active handover hold and schedules async FIFO event flush after the node.info
// reply when a non-probation reconnected manager presents an epoch at or above expectedNext (or > held epoch).
// Stage-A probation handshakes (probation == true) MUST NOT release the hold or flush buffered events.
func (h *HandoverHold) ObserveHandshake(ctx context.Context, conn *ConnEpoch, peer *rpc.Peer, handshakeEpoch, callerEpoch int64, probation bool) {
	if h == nil || probation {
		return
	}
	observed := max(handshakeEpoch, callerEpoch)
	if observed <= 0 {
		return
	}
	scope, _ := conn.get()
	h.mu.Lock()
	if h.closed || !h.enabledLocked() {
		h.mu.Unlock()
		return
	}
	st := h.scopes[normalizeManagerScope(scope)]
	if st == nil || !st.holding {
		if st != nil && observed > st.highEpoch {
			st.highEpoch = observed
		}
		h.mu.Unlock()
		return
	}
	ready := (st.expectedNext > 0 && observed >= st.expectedNext) || (st.expectedNext == 0 && observed > st.epoch)
	if !ready {
		h.mu.Unlock()
		return
	}
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	if observed > st.highEpoch {
		st.highEpoch = observed
	}
	st.holding = false
	st.plannedDisconnect = false
	st.epoch = observed
	st.expectedNext = 0
	st.deadline = time.Time{}
	flush := st.events
	st.events = nil
	st.bufferedBytes = 0
	st.flushedTotal += int64(len(flush))
	st.wakeLocked()
	h.mu.Unlock()
	if len(flush) > 0 {
		schedule := func() { h.enqueueFlush(scope, peer, flush) }
		if !rpc.AfterReply(ctx, schedule) {
			schedule()
		}
	}
}
