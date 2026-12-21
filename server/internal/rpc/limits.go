package rpc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// EnvLimitsMode selects the default peer limits mode for wired transports; only "enforce" rejects.
	EnvLimitsMode = "PERSONA_RPC_LIMITS_MODE"
	// CodeLimitExceeded is the *rpc.Error code returned when LimitsEnforce rejects a request or reply.
	CodeLimitExceeded = "rpc_limit_exceeded"
	maxRejectQueueCap = 4096
	maxRejectMethod   = 128
)

// ErrLimitExceeded marks outbound calls refused locally by LimitsEnforce without blocking or closing the peer.
var ErrLimitExceeded = errors.New("rpc: limit exceeded")

// LimitsMode controls how a Peer handles configured Limits (zero value LimitsClose preserves legacy callers).
type LimitsMode uint8

const (
	LimitsClose   LimitsMode = iota // legacy: close peer on inbound/frame violation
	LimitsObserve                   // observe-only: track stats + rate-limited OnLimit, never reject or clamp
	LimitsEnforce                   // reject-with-error without blocking or closing the peer
)

var (
	limitsModeNames  = [...]string{"close", "observe", "enforce"}
	limitMetricNames = [...]string{"frame_in", "frame_out", "concurrent_requests", "pending_calls"}
	limitLogInterval = 10 * time.Second
	limitClock       = time.Now
)

func (m LimitsMode) String() string {
	if int(m) < len(limitsModeNames) {
		return limitsModeNames[m]
	}
	return "close"
}

// ParseLimitsMode returns LimitsEnforce only for "enforce"; everything else defaults to LimitsObserve.
func ParseLimitsMode(raw string) LimitsMode {
	if strings.EqualFold(strings.TrimSpace(raw), "enforce") {
		return LimitsEnforce
	}
	return LimitsObserve
}

// LimitsModeFromEnv returns the mode selected by PERSONA_RPC_LIMITS_MODE (defaults to LimitsObserve).
func LimitsModeFromEnv() LimitsMode { return ParseLimitsMode(os.Getenv(EnvLimitsMode)) }

// LimitMetric identifies which transport budget triggered a LimitEvent.
type LimitMetric uint8

const (
	LimitFrameIn LimitMetric = iota
	LimitFrameOut
	LimitConcurrentRequests
	LimitPendingCalls
	limitMetricCount
)

func (m LimitMetric) String() string {
	if int(m) < len(limitMetricNames) {
		return limitMetricNames[m]
	}
	return "unknown"
}

// LimitEvent describes one observed or enforced limit excursion without payload bytes.
type LimitEvent struct {
	Metric            LimitMetric
	Mode              LimitsMode
	Method            string
	Observed, Limit   int
	Control, Enforced bool
	Suppressed        int64
}

// LimitStats is a lock-free snapshot of a Peer's limit watermarks and excursion counters.
type LimitStats struct {
	MaxFrameInBytes, FrameInExceeded                  int64
	MaxFrameOutBytes, FrameOutExceeded                int64
	MaxConcurrent, ConcurrentExceeded                 int64
	MaxPending, PendingExceeded                       int64
	ControlConcurrentExceeded, ControlPendingExceeded int64
	RejectsDropped                                    int64
}

// Limits sets optional transport budgets before Serve. Zero preserves legacy behavior.
type Limits struct {
	FrameBytes, ConcurrentRequests, PendingCalls, ControlReserve int
	Mode                                                         LimitsMode
	ControlMethods                                               []string
	OnLimit                                                      func(LimitEvent)
}

// IsZero reports whether no limit fields or callbacks are configured.
func (l Limits) IsZero() bool {
	return l.FrameBytes == 0 && l.ConcurrentRequests == 0 && l.PendingCalls == 0 &&
		l.ControlReserve == 0 && l.Mode == LimitsClose && len(l.ControlMethods) == 0 && l.OnLimit == nil
}

func (l Limits) controlReserve(limit int) int {
	if l.Mode == LimitsClose {
		return 0
	}
	if l.ControlReserve > 0 {
		return l.ControlReserve
	}
	return max(16, limit/8)
}

func (l Limits) rejectQueueMax() int {
	return min(max(512, 4*l.ConcurrentRequests), maxRejectQueueCap)
}

func clipLimitMethod(method string) string {
	if len(method) > maxRejectMethod {
		return method[:maxRejectMethod]
	}
	return method
}

// LogLimit returns a diagnostic callback for Limits.OnLimit that never logs payloads.
func LogLimit(scope string, logf func(string, ...any)) func(LimitEvent) {
	if logf == nil {
		return nil
	}
	return func(ev LimitEvent) {
		action, class := "observed", "data"
		if ev.Enforced {
			action = "rejected"
		}
		if ev.Control {
			class = "control"
		}
		suffix := ""
		if ev.Suppressed > 0 {
			suffix = fmt.Sprintf(" suppressed=%d", ev.Suppressed)
		}
		logf("rpc: [%s] limit %s %s (%s method=%s observed=%d limit=%d mode=%s%s)",
			scope, action, ev.Metric, class, ev.Method, ev.Observed, ev.Limit, ev.Mode, suffix)
	}
}

type rejectReply struct {
	id          MessageID
	method, msg string
}

type limitTracker struct {
	maxFrameIn, frameInExceeded, maxFrameOut, frameOutExceeded atomic.Int64
	maxConcurrent, concurrentExceeded, maxPending              atomic.Int64
	pendingExceeded, controlConcExceeded, controlPendExceeded  atomic.Int64
	rejectsDropped                                             atomic.Int64
	logMu                                                      sync.Mutex
	lastLog                                                    [limitMetricCount]time.Time
	suppressed                                                 [limitMetricCount]int64
}

func observeMax(a *atomic.Int64, v int64) {
	for {
		if cur := a.Load(); v <= cur || a.CompareAndSwap(cur, v) {
			return
		}
	}
}

// LimitStats returns the peer's lock-free limit counters and high-water marks.
func (p *Peer) LimitStats() LimitStats {
	t := &p.limitState
	return LimitStats{
		t.maxFrameIn.Load(), t.frameInExceeded.Load(), t.maxFrameOut.Load(), t.frameOutExceeded.Load(),
		t.maxConcurrent.Load(), t.concurrentExceeded.Load(), t.maxPending.Load(), t.pendingExceeded.Load(),
		t.controlConcExceeded.Load(), t.controlPendExceeded.Load(), t.rejectsDropped.Load(),
	}
}

func (p *Peer) isControlMethod(method string) bool {
	return method != "" && (method == lanesMethod || p.lanes.isControl(method) || slices.Contains(p.Limits.ControlMethods, method))
}

func (p *Peer) effectiveFrameLimit(legacy int) int {
	switch p.Limits.Mode {
	case LimitsObserve:
		return legacy
	case LimitsEnforce:
		if p.Limits.FrameBytes > 0 && (legacy <= 0 || p.Limits.FrameBytes < legacy) {
			return p.Limits.FrameBytes
		}
		return legacy
	default:
		if p.Limits.FrameBytes > 0 {
			return p.Limits.FrameBytes
		}
		return legacy
	}
}

func (p *Peer) emitLimit(ev LimitEvent) {
	cb := p.Limits.OnLimit
	if cb == nil || ev.Metric >= limitMetricCount {
		return
	}
	now := limitClock()
	p.limitState.logMu.Lock()
	if last := p.limitState.lastLog[ev.Metric]; !last.IsZero() && now.Sub(last) < limitLogInterval {
		p.limitState.suppressed[ev.Metric]++
		p.limitState.logMu.Unlock()
		return
	}
	ev.Suppressed, p.limitState.suppressed[ev.Metric], p.limitState.lastLog[ev.Metric] = p.limitState.suppressed[ev.Metric], 0, now
	p.limitState.logMu.Unlock()
	cb(ev)
}

func (p *Peer) observeFrameIn(m message, size int) {
	observeMax(&p.limitState.maxFrameIn, int64(size))
	limit := p.Limits.FrameBytes
	if limit <= 0 || p.Limits.Mode != LimitsObserve || size <= limit {
		return
	}
	p.limitState.frameInExceeded.Add(1)
	op := m.Method
	if op == "" {
		op = m.Event
	}
	if op == "" && m.ID != "" {
		p.mu.Lock()
		op = p.pending[string(m.ID)].method
		p.mu.Unlock()
	}
	p.emitLimit(LimitEvent{Metric: LimitFrameIn, Mode: LimitsObserve, Method: op, Observed: size, Limit: limit, Control: p.isControlMethod(op)})
}

func (p *Peer) observeFrameOut(op string, size int) {
	observeMax(&p.limitState.maxFrameOut, int64(size))
	if limit := p.Limits.FrameBytes; limit > 0 && p.Limits.Mode == LimitsObserve && size > limit {
		p.limitState.frameOutExceeded.Add(1)
		p.emitLimit(LimitEvent{Metric: LimitFrameOut, Mode: LimitsObserve, Method: op, Observed: size, Limit: limit, Control: p.isControlMethod(op)})
	}
}

func (p *Peer) observeReadError(err error, maximum int) {
	if errors.Is(err, bufio.ErrTooLong) && p.Limits.FrameBytes > 0 && maximum >= p.Limits.FrameBytes {
		observeMax(&p.limitState.maxFrameIn, int64(maximum+1))
		p.limitState.frameInExceeded.Add(1)
		p.emitLimit(LimitEvent{Metric: LimitFrameIn, Mode: p.Limits.Mode, Observed: maximum + 1, Limit: p.Limits.FrameBytes, Enforced: true})
	}
}

// checkCountLocked checks inbound/outbound concurrency budgets under p.mu for non-LimitsClose modes.
func (p *Peer) checkCountLocked(metric LimitMetric, method string, control bool, dataCur, ctrlCur, limit int, excA, ctrlExcA *atomic.Int64) (bool, *LimitEvent) {
	cur, capLimit := dataCur, limit
	if control {
		cur, capLimit = ctrlCur, p.Limits.controlReserve(limit)
	}
	if cur < capLimit {
		return false, nil
	}
	excA.Add(1)
	if control {
		ctrlExcA.Add(1)
	}
	enforced := p.Limits.Mode == LimitsEnforce
	return enforced, &LimitEvent{Metric: metric, Mode: p.Limits.Mode, Method: clipLimitMethod(method), Observed: cur + 1, Limit: capLimit, Control: control, Enforced: enforced}
}

func (p *Peer) checkInboundLocked(m message, control bool) (bool, error, *LimitEvent) {
	limit := p.Limits.ConcurrentRequests
	if limit <= 0 {
		return false, nil, nil
	}
	if p.Limits.Mode == LimitsClose {
		if id := string(m.ID); id == "" || len(p.running) >= limit || p.running[id] != nil {
			p.limitState.concurrentExceeded.Add(1)
			return false, errors.New("rpc: runtime request budget exceeded"), nil
		}
		return false, nil, nil
	}
	enforced, ev := p.checkCountLocked(LimitConcurrentRequests, m.Method, control, p.runningData, p.runningControl, limit, &p.limitState.concurrentExceeded, &p.limitState.controlConcExceeded)
	if enforced {
		if err := p.enqueueRejectLocked(m.ID, m.Method, ev.Observed, ev.Limit); err != nil {
			return false, err, ev
		}
	}
	return enforced, nil, ev
}

func (p *Peer) checkOutboundLocked(method string, control bool) (error, *LimitEvent) {
	limit := p.Limits.PendingCalls
	if limit <= 0 {
		return nil, nil
	}
	if p.Limits.Mode == LimitsClose {
		if len(p.pending) >= limit {
			p.limitState.pendingExceeded.Add(1)
			return errors.New("rpc: runtime pending-call budget exceeded"), nil
		}
		return nil, nil
	}
	enforced, ev := p.checkCountLocked(LimitPendingCalls, method, control, p.pendingData, p.pendingControl, limit, &p.limitState.pendingExceeded, &p.limitState.controlPendExceeded)
	if enforced {
		return NotSent(fmt.Errorf("%w: pending calls for %s (%d >= %d)", ErrLimitExceeded, clipLimitMethod(method), ev.Observed-1, ev.Limit)), ev
	}
	return nil, ev
}

func (p *Peer) enqueueRejectLocked(id MessageID, method string, observed, limit int) error {
	if id == "" {
		return nil
	}
	if maxQ := p.Limits.rejectQueueMax(); len(p.rejectQueue) >= maxQ {
		p.limitState.rejectsDropped.Add(1)
		return fmt.Errorf("%w: reject queue overflow (%d pending)", ErrLimitExceeded, len(p.rejectQueue))
	}
	m := clipLimitMethod(method)
	p.rejectQueue = append(p.rejectQueue, rejectReply{id, m, fmt.Sprintf("rpc: concurrent request limit exceeded for %s (%d > %d)", m, observed, limit)})
	if !p.rejectRunning {
		p.rejectRunning = true
		p.rejectWake = make(chan struct{}, 1)
		go p.rejectLoop()
	}
	select {
	case p.rejectWake <- struct{}{}:
	default:
	}
	return nil
}

func (p *Peer) rejectLoop() {
	for {
		p.mu.Lock()
		if p.isClosed() {
			p.rejectQueue = nil
			p.mu.Unlock()
			return
		}
		if len(p.rejectQueue) == 0 {
			wake := p.rejectWake
			p.mu.Unlock()
			select {
			case <-p.closed:
				return
			case <-wake:
				continue
			}
		}
		r := p.rejectQueue[0]
		p.rejectQueue[0] = rejectReply{}
		p.rejectQueue = p.rejectQueue[1:]
		if len(p.rejectQueue) == 0 {
			p.rejectQueue = nil
		}
		p.mu.Unlock()
		_, err := p.sendPrepared(context.Background(), p.rejectRoute(r.method), frameLabel{kind: FrameReply, name: r.method}, false, func() ([]byte, error) {
			return encodeLine(message{ID: r.id, Error: &Error{Code: CodeLimitExceeded, Message: r.msg}})
		})
		if err != nil && !p.isClosed() && (errors.Is(err, ErrMessageTooLarge) || errors.Is(err, errFrameBudget)) {
			if _, ferr := p.sendPrepared(context.Background(), p.rejectRoute(r.method), frameLabel{kind: FrameReply, name: r.method}, false, func() ([]byte, error) {
				return encodeLine(message{ID: r.id, Error: &Error{Code: CodeLimitExceeded, Message: "rpc: limit exceeded"}})
			}); ferr != nil {
				p.Close(ferr)
				return
			}
		}
	}
}
