// Package rpc implements bidirectional JSON-lines RPC and negotiated, resumable priority lanes.
package rpc

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type Handler func(ctx context.Context, method string, params json.RawMessage) (any, error)

type EventHandler func(event string, params json.RawMessage)

// MessageID correlates an RPC request with its reply or resume exchange. Its wire form remains a JSON string.
type MessageID string

// LineageID correlates causally related work across hops and long-running workflows (bounded ASCII).
type LineageID string

type message wireMessage[Marshaled]

type wireMessage[P any] struct {
	ID      MessageID `json:"id,omitempty"`
	Method  string    `json:"method,omitempty"`
	Event   string    `json:"event,omitempty"`
	Trace   string    `json:"trace,omitempty"`      // a request's traceparent, before params (trace.go)
	Lineage LineageID `json:"lineage_id,omitempty"` // causal workflow lineage, before params (trace.go)
	Epoch   int64     `json:"epoch,omitempty"`      // caller's monotonic manager writer epoch, before params (epoch.go)
	Params  P         `json:"params,omitempty"`
	Result  P         `json:"result,omitempty"`
	Error   *Error    `json:"error,omitempty"`
}

type Error struct {
	Message string `json:"message"`
	// Code and Data carry structured handler errors; Message alone remains valid on older peers.
	Code string          `json:"code,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// WireError is its code and data, for the extension SDK (sdk/go/ext) to send as they are.
func (e *Error) WireError() (string, json.RawMessage) { return e.Code, e.Data }

var ErrClosed = errors.New("rpc: connection closed")

var errFrameBudget = errors.New("rpc: runtime frame budget exceeded")

// ErrMessageTooLarge is returned when an outgoing RPC line exceeds Peer.WriteLimit.
var ErrMessageTooLarge = errors.New("rpc: message exceeds write limit")

type writeLimitError struct {
	kind        FrameKind
	op          string
	size, limit int
}

func (e writeLimitError) Error() string {
	if e.op != "" {
		return fmt.Sprintf("rpc: outgoing %s %s is %d bytes (limit %d)", e.kind, e.op, e.size, e.limit)
	}
	return fmt.Sprintf("rpc: outgoing %s is %d bytes (limit %d)", e.kind, e.size, e.limit)
}

func (writeLimitError) Unwrap() error { return ErrMessageTooLarge }

// ErrDropped matches ErrClosed after a request may have reached the peer.
var ErrDropped = errors.Join(ErrClosed)

func droppedWith(err error) error {
	if err == nil {
		return nil
	}
	if err == ErrClosed {
		return ErrDropped
	}
	return markError(startedWriteCause(err), ErrDropped)
}

type markedError struct{ cause, mark error }

func (e markedError) Error() string   { return e.cause.Error() }
func (e markedError) Unwrap() []error { return []error{e.cause, e.mark} }

// ErrNotSent marks work refused before its first write.
var ErrNotSent = errors.New("rpc: request not sent")

// NotSent marks err (non-nil) as returned before the request went out (ErrNotSent).
func NotSent(err error) error { return markError(err, ErrNotSent) }

func markError(err, mark error) error {
	if err == nil || errors.Is(err, mark) {
		return err
	}
	return markedError{err, mark}
}

// ErrNotWritten marks calls whose context expired before writing.
var ErrNotWritten = errors.New("rpc: request not written")

// Keep the single-cause unwrap chain for callers inspecting a write timeout.
// ErrWriteDelayed marks timeouts after local writer contention or observed draining ahead of a ping.
var ErrWriteDelayed = errors.New("rpc: request written after waiting for the writer")

type taggedCause struct{ cause, tag error }

func (e taggedCause) Error() string        { return e.cause.Error() }
func (e taggedCause) Unwrap() error        { return e.cause }
func (e taggedCause) Is(target error) bool { return target == e.tag }

type writeDelayedError struct {
	taggedCause
	remaining time.Duration
}

// WriteDelayRemaining reports the deadline budget left after an observed write delay.
func WriteDelayRemaining(err error) (time.Duration, bool) {
	var e writeDelayedError
	if errors.As(err, &e) {
		return e.remaining, true
	}
	return 0, false
}

type Peer struct {
	outgoing     [laneCount + 1]writeGroup
	Limits       Limits
	limitState   limitTracker
	ReadLimit    int  // optional inbound message budget, in bytes; Limits.FrameBytes takes precedence
	WriteLimit   int  // optional outbound message budget, in bytes; Limits.FrameBytes takes precedence
	TrackReplies bool // enable AfterReply hooks for a resident's drain boundary
	prefix       string
	w            io.Writer
	// A waiter must be able to leave even when the active transport write never returns.
	wsem         chan struct{}
	nextID       atomic.Int64
	pingActivity atomic.Int64 // unix nanoseconds; the latest input that can explain a late pong (PingActivity)
	lastWrite    atomic.Int64 // unix nanoseconds; the latest write that went through (LastWrite)
	writeWaiters atomic.Int64
	mu           sync.Mutex
	pending      map[string]pendingCall
	canceling    map[string]context.CancelFunc // queued control writes withdrawn by an authoritative reply
	drained      chan struct{}                 // closed after publishing the last pending reply
	suspended    bool
	closed       chan struct{}
	err          error

	OnRequest      Handler
	OnEvent        EventHandler
	OnEventContext func(ctx context.Context, event string, params json.RawMessage)

	// AcceptTrace hands the trace a request carries to its handler (CallerTrace, trace.go). Set it before Serve, and
	// only on the connection to the program whose trace this one continues; any other peer's trace is ignored.
	AcceptTrace bool

	// CallEpoch returns the monotonic manager writer epoch (>0) attached to outbound requests and events (epoch.go).
	CallEpoch func() int64
	// AcceptEpoch hands an incoming frame's epoch to its handler via CallerEpoch (epoch.go).
	AcceptEpoch bool

	// ObserveFrame receives metadata for decoded input and successfully written output.
	// Set it before use. It can run concurrently and must return promptly.
	ObserveFrame func(FrameObservation)

	// Cancels names methods for which a caller's cancellation is sent to the remote handler.
	Cancels map[string]bool

	// OnClose receives the cause and sorted, possibly repeated, pending methods once, outside the lock.
	OnClose func(err error, inflight []string)

	// OnWriteRejected receives the kind, operation and encoded size including LF for rejected writes.
	OnWriteRejected func(kind, op string, size, limit int)

	// LineFilter rewrites at dispatch. LineWritten receives the original line after the whole write succeeds.
	LineFilter  func([]byte) []byte
	LineWritten func([]byte)
	// BufferNotify optionally intercepts outbound notifications before writing to the transport
	// (e.g. during a planned manager handover hold). It calls encode only when buffering is active.
	BufferNotify func(event string, encode func() ([]byte, error)) bool
	// OnLanes runs when output switches, including after a late negotiation reply.
	OnLanes func()
	// AcceptLanes optionally gates incoming upgrade offers. A nil gate accepts offers when lanes are enabled.
	AcceptLanes func() bool

	lanes laneTable
	// creditReplies: methods whose answers this side writes with credit (CreditReplies).
	creditReplies map[string]bool
	lw            *laneWriter
	out           atomic.Pointer[laneWriter]
	lanesCall     string
	lanesAsked    bool
	lanesUp       chan struct{}

	// OnLost runs asynchronously while a resumable peer waits for its replacement transport.
	resume *resumeState
	OnLost func(err error)

	running                                                  map[string]*incomingRequest // the most recently admitted request for each wire ID
	runningData, runningControl, pendingData, pendingControl int
	rejectQueue                                              []rejectReply
	rejectWake                                               chan struct{}
	rejectRunning                                            bool
	// Only bounded peers couple accepted work to closure; legacy peers retain their cancellation semantics.
	runtimeCancel context.CancelFunc
}

const cancelEvent = "rpc.cancel"

type cancellation struct {
	ID MessageID `json:"id"`
}

type connKey struct{}

// ConnContext returns the connection lifetime a handler can use for work that outlives its request.
func ConnContext(ctx context.Context) context.Context {
	if c, ok := ctx.Value(connKey{}).(context.Context); ok {
		return c
	}
	return ctx
}

// New creates a peer. prefix distinguishes request ids by side ("h" for hub, "n" for node).
func New(prefix string, w io.Writer) *Peer {
	return &Peer{prefix: prefix, w: w, pending: map[string]pendingCall{}, closed: make(chan struct{}), wsem: make(chan struct{}, 1)}
}

// PingActivity reports the last qualifying reply, buffered reply, or continuation of a long line.
func (p *Peer) PingActivity() time.Time { return timestamp(&p.pingActivity) }

// LastWrite reports the latest successful physical write on either transport.
func (p *Peer) LastWrite() time.Time { return timestamp(&p.lastWrite) }

func timestamp(stamp *atomic.Int64) time.Time {
	if ns := stamp.Load(); ns != 0 {
		return time.Unix(0, ns)
	}
	return time.Time{}
}

// WriteWaiters is how many messages are queued for the writer, not counting the write that currently owns it.
func (p *Peer) WriteWaiters() int64 { return p.writeWaiters.Load() }

// Serve reads messages until r fails; it returns the read error.
func (p *Peer) Serve(ctx context.Context, r io.Reader) error {
	if p.isClosed() {
		return cmp.Or(p.Err(), ErrClosed)
	}
	if p.Limits.Mode == LimitsClose && p.Limits.ConcurrentRequests > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		p.mu.Lock()
		p.runtimeCancel = cancel
		if p.isClosed() {
			cancel()
		}
		p.mu.Unlock()
	}
	maximum := cmp.Or(p.effectiveFrameLimit(p.ReadLimit), 64<<20)
	act := &readActivity{r: r}
	lr := newLineReader(act, maximum)
	var lastReply, middleAt int64
	lr.middle = func() { middleAt = act.at; p.pingActivity.Store(act.at) }
	var sc lineSource = lr
	var connection context.Context
	var decoder envelopeDecoder
	for sc.Scan() {
		if p.isClosed() {
			return cmp.Or(p.Err(), ErrClosed)
		}
		readAt := act.at
		var m message
		if err := decoder.decodeEnvelope(sc.Bytes(), sc.Owned(), sc.verified(), &m); err != nil {
			lastReply = readAt
			p.pingActivity.Store(lastReply)
			continue
		}
		p.observeFrameIn(m, len(sc.Bytes()))
		if observe := p.ObserveFrame; observe != nil {
			p.observeInput(observe, m, len(sc.Bytes()))
		}
		// Publish activity before any synchronous event callback can hold the reader.
		if p.lanes != nil && m.Event == lanesMethod {
			// The other side's last line: frames follow, and what was read behind it is not lines.
			if sc == lr && p.answeredLanes() {
				sc = p.framedInput(lr, act)
			}
			continue
		}
		if replyActivity(m) || sc.aheadActivity() {
			lastReply = readAt
		}
		activity := lastReply
		if middleAt > activity && sc.holding() {
			// A framed line can finish while a different long line is still arriving.
			activity = middleAt
		}
		p.pingActivity.Store(activity)
		switch {
		case m.Method != "":
			if p.lanes != nil && m.Method == lanesMethod && m.ID != "" {
				go p.answerLanes(m)
				continue
			}
			if connection == nil {
				connection = context.WithValue(ctx, connKey{}, ctx)
			}
			if err := p.startRequest(connection, m); err != nil {
				p.Close(err)
				return err
			}
		case m.Event == cancelEvent:
			var c cancellation
			_ = json.Unmarshal(m.Params, &c)
			p.mu.Lock()
			if req := p.running[string(c.ID)]; req != nil {
				req.cancel()
			}
			p.mu.Unlock()
		case m.Event != "":
			if p.OnEventContext != nil {
				if connection == nil {
					connection = context.WithValue(ctx, connKey{}, ctx)
				}
				p.OnEventContext(p.withCallerEpoch(p.withCallerTrace(connection, m), m), m.Event, json.RawMessage(m.Params))
			} else if p.OnEvent != nil {
				p.OnEvent(m.Event, json.RawMessage(m.Params))
			}
		case m.ID != "":
			p.mu.Lock()
			ch := p.pending[string(m.ID)].reply
			if ch != nil {
				ch <- m // publish the reply before WaitPending can observe its completion
			}
			p.retireLocked(string(m.ID))
			lanesAnswer := string(m.ID) == p.lanesCall
			if lanesAnswer {
				p.lanesCall = ""
			}
			p.mu.Unlock()
			// A late grant still switches the transport after the original caller leaves.
			if lanesAnswer && sc == lr {
				grant, ok := lanesGrant(m)
				if !ok {
					continue
				}
				if grant.Resume != nil {
					p.resumeGranted(grant.Resume.Token)
				}
				sc = p.framedInput(lr, act)
				go p.switchOutput("", false)
			}
		}
	}
	err := sc.Err()
	p.observeReadError(err, maximum)
	if err == nil {
		err = io.EOF
	}
	p.Close(err)
	return err
}

type incomingRequest struct {
	context.Context
	cancel           context.CancelFunc
	control, counted bool
}

// The reader registers an accepted ID before a following cancel can reach it.
func (p *Peer) startRequest(connection context.Context, m message) error {
	control := p.isControlMethod(m.Method)
	p.mu.Lock()
	if p.isClosed() {
		err := cmp.Or(p.Err(), ErrClosed)
		p.mu.Unlock()
		return err
	}
	rejected, err, ev := p.checkInboundLocked(m, control)
	if err != nil || rejected {
		p.mu.Unlock()
		if ev != nil {
			p.emitLimit(*ev)
		}
		return err
	}
	if p.running == nil {
		p.running = make(map[string]*incomingRequest)
	}
	ctx, cancel := context.WithCancel(connection)
	req := &incomingRequest{Context: ctx, cancel: cancel, control: control, counted: true}
	if control {
		p.runningControl++
	} else {
		p.runningData++
	}
	observeMax(&p.limitState.maxConcurrent, int64(p.runningData+p.runningControl))
	p.running[string(m.ID)] = req
	go p.handle(req, m)
	p.mu.Unlock()
	if ev != nil {
		p.emitLimit(*ev)
	}
	return nil
}

func (p *Peer) finishRequest(id string, req *incomingRequest) {
	p.mu.Lock()
	if p.running[id] == req {
		delete(p.running, id)
	}
	if req.counted {
		req.counted = false
		if req.control {
			p.runningControl--
		} else {
			p.runningData--
		}
	}
	p.mu.Unlock()
}

func (p *Peer) handle(ctx context.Context, m message) {
	req, _ := ctx.(*incomingRequest)
	var writeErr error
	if p.TrackReplies {
		hooks := &replyHooks{}
		ctx = context.WithValue(ctx, replyKey{}, hooks)
		defer func() { hooks.finish(writeErr) }()
	}
	if req != nil {
		defer req.cancel() // after the reply write: context.AfterFunc users read the end as "answered"
		defer p.finishRequest(string(m.ID), req)
	}
	ctx = p.withCallerEpoch(p.withCallerTrace(ctx, m), m)
	var res any
	var err error
	if p.OnRequest == nil {
		err = fmt.Errorf("no handler for %s", m.Method)
	} else {
		res, err = p.callRequest(ctx, m.Method, json.RawMessage(m.Params))
	}
	// The handler has finished: release its concurrency slot before the reply becomes observable.
	if req != nil {
		p.finishRequest(string(m.ID), req)
	}
	send := func(makeLine func() ([]byte, error)) error {
		_, writeErr := p.sendPrepared(context.Background(), p.replyRoute(m.Method), frameLabel{kind: FrameReply, name: m.Method}, false, makeLine)
		return writeErr
	}
	writeErr = send(func() ([]byte, error) {
		reply := message{ID: m.ID}
		if err == nil {
			raw, marshalErr := Marshal(res)
			if marshalErr != nil {
				return encodeLine(message{ID: m.ID, Error: &Error{Message: marshalErr.Error()}})
			}
			reply.Result = raw
			if plain(string(m.ID)) {
				layout := rawEnvelope{head: callHead, id: string(m.ID), field: replyResult}
				size := layout.size(len(reply.Result))
				if limit := p.writeLimit(); limit > 0 && size > limit {
					return nil, p.writeTooLarge(FrameReply, m.Method, size, limit)
				}
				return layout.withPayload(reply.Result, size), nil
			}
		}
		if err != nil && !errors.As(err, &reply.Error) {
			reply.Error = &Error{Message: err.Error()}
		}
		return encodeLine(reply)
	})
	if errors.Is(writeErr, errFrameBudget) || errors.Is(writeErr, ErrMessageTooLarge) {
		errReply := &Error{Message: writeErr.Error()}
		var wle writeLimitError
		if p.Limits.Mode == LimitsEnforce && p.Limits.FrameBytes > 0 && errors.As(writeErr, &wle) && wle.size > p.Limits.FrameBytes {
			errReply.Code = CodeLimitExceeded
		}
		if err := send(func() ([]byte, error) { return encodeLine(message{ID: m.ID, Error: errReply}) }); err != nil {
			p.Close(err)
		}
	}
}

func (p *Peer) writeLimit() int { return p.effectiveFrameLimit(p.WriteLimit) }

func (p *Peer) writeTooLarge(kind FrameKind, op string, size, limit int) error {
	observeMax(&p.limitState.maxFrameOut, int64(size))
	if p.Limits.FrameBytes > 0 && size > p.Limits.FrameBytes {
		p.limitState.frameOutExceeded.Add(1)
		p.emitLimit(LimitEvent{Metric: LimitFrameOut, Mode: p.Limits.Mode, Method: op, Observed: size, Limit: p.Limits.FrameBytes, Control: p.isControlMethod(op), Enforced: true})
	}
	if p.OnWriteRejected != nil {
		p.OnWriteRejected(string(kind), op, size, limit)
	}
	if p.Limits.FrameBytes > 0 && p.Limits.Mode == LimitsClose {
		return errFrameBudget
	}
	return writeLimitError{kind: kind, op: op, size: size, limit: limit}
}

type writeObservation struct {
	completion   <-chan error // actual result of a started write its caller left
	delayed      bool
	remaining    time.Duration
	writer       *laneWriter // a control frame queued behind previously written, unacknowledged events or answers
	acked, ahead uint64      // acknowledged at enqueue, and the last uncredited frame before this control frame
}

// Only ACK progress through traffic already ahead of this ping explains its delay.
func (o *writeObservation) observePingDrain(deadline time.Time) {
	if o.writer == nil {
		return
	}
	o.writer.mu.Lock()
	through, at := o.writer.ackedThrough, o.writer.ackAdvanced
	o.writer.mu.Unlock()
	if through > o.acked && through <= o.ahead && !at.After(deadline) {
		o.delayed = true
		o.remaining = min(o.remaining, max(deadline.Sub(at), 0))
	}
}

func (p *Peer) writeMessage(ctx context.Context, m message, r route) (writeObservation, error) {
	label := m.writeLabel("")
	return p.sendPrepared(ctx, r, label, label.kind == FrameRequest, func() ([]byte, error) { return encodeLine(m) })
}

func (p *Peer) sendPrepared(ctx context.Context, r route, label frameLabel, detach bool, prepare func() ([]byte, error)) (writeObservation, error) {
	group := &p.outgoing[r.lane]
	if r.lane == LaneInteractive && !r.credit {
		group = &p.outgoing[laneCount]
	}
	var admission writeObservation
	if err := group.reserve(ctx, p, &admission); err != nil {
		return admission, NotSent(err)
	}
	encoding := true
	defer func() {
		if encoding {
			group.abort()
		}
	}()
	b, err := prepare()
	if limit := p.writeLimit(); err == nil && limit > 0 && len(b) > limit {
		err = p.writeTooLarge(label.kind, label.rejectedOp(), len(b), limit)
	}
	if err != nil {
		return admission, err
	}
	p.observeFrameOut(label.rejectedOp(), len(b))
	if err := group.charge(ctx, p, &admission, len(b)); err != nil {
		return admission, NotSent(err)
	}
	encoding = false // the physical writer now owns the reservation
	obs, err := p.writeWire(ctx, b, r, label, detach, group)
	obs.delayed = obs.delayed || admission.delayed
	if e, ok := err.(writePanic); ok {
		panic(e.value)
	}
	if e, ok := err.(writeLimitError); ok {
		err = p.writeTooLarge(label.kind, label.rejectedOp(), e.size, e.limit)
	}
	return obs, err
}

func (p *Peer) writeWire(ctx context.Context, b []byte, r route, label frameLabel, detach bool, group *writeGroup) (writeObservation, error) {
	if lw := p.out.Load(); lw != nil {
		return p.writeFramed(ctx, lw, b, r, label, detach, group)
	}
	var observation writeObservation
	select {
	case p.wsem <- struct{}{}:
	default:
		observation.delayed = true
		p.writeWaiters.Add(1)
		var err error
		select {
		case p.wsem <- struct{}{}:
		case <-ctx.Done():
			err = ctx.Err()
		case <-p.closed:
			err = ErrClosed
		}
		p.writeWaiters.Add(-1)
		if err != nil {
			group.release(int64(len(b)))
			return observation, NotSent(err)
		}
	}
	if lw := p.out.Load(); lw != nil { // framed while this line waited: it goes as frames
		<-p.wsem
		framedObservation, err := p.writeFramed(ctx, lw, b, r, label, detach, group)
		framedObservation.delayed = framedObservation.delayed || observation.delayed
		return framedObservation, err
	}
	if err := p.beforeWrite(ctx); err != nil {
		p.releasePlain(group, len(b))
		return observation, NotSent(err)
	}
	var err error
	if detach {
		observation.completion, err = p.writeCallLine(ctx, b, label, group)
	} else {
		defer p.releasePlain(group, len(b))
		_, err = p.writeLine(ctx, b, label, true)
	}
	if deadline, ok := ctx.Deadline(); ok {
		observation.remaining = time.Until(deadline)
	}
	return observation, err
}

func (p *Peer) releasePlain(group *writeGroup, n int) {
	<-p.wsem
	group.release(int64(n))
}

// A full line followed by an error can still receive a reply on an aligned stream.
type completeWriteError struct{ error }

func (e completeWriteError) Unwrap() error { return e.error }

func lineDelivered(err error) bool {
	var complete completeWriteError
	return err == nil || errors.As(err, &complete)
}

type writePanic struct{ value any }

func (e writePanic) Error() string { return fmt.Sprintf("rpc: write callback panicked (%T)", e.value) }

// callRequest invokes OnRequest with a panic boundary: the handler runs on its own goroutine, so a panic must
// answer that frame as an error and leave the peer (and its process) alive instead of killing it, the way
// net/http recovers its own handler goroutines (#28744).
func (p *Peer) callRequest(ctx context.Context, method string, params json.RawMessage) (res any, err error) {
	defer CatchHandlerPanic(method, &err)
	return p.OnRequest(ctx, method, params)
}

// CatchHandlerPanic is deferred by a request handler or by its detached owner.
func CatchHandlerPanic(method string, err *error) {
	if v := recover(); v != nil {
		*err = fmt.Errorf("rpc: handler %s panicked: %v", method, v)
	}
}

// A callback in a detached worker can only propagate a panic to a caller still waiting for it.
func catchWritePanic(err *error) {
	if v := recover(); v != nil {
		*err = writePanic{v}
	}
}

// Only a transport that opts into interruption and supports scoped deadlines
// can bound a cancel on the wire without closing an otherwise healthy stream.
type ownedDeadlineWriter interface {
	InterruptWrite()
	SetWriteDeadline(time.Time) error
}

// Leave the writer occupied until the physical operation and its hooks return.
func (p *Peer) writeCallLine(ctx context.Context, b []byte, label frameLabel, group *writeGroup) (<-chan error, error) {
	done := make(chan error, 1)
	var mu sync.Mutex
	var started bool
	var interrupted ownedDeadlineWriter
	go func() {
		var err error
		defer func() {
			mu.Lock()
			if interrupted != nil {
				_ = interrupted.SetWriteDeadline(time.Time{})
			}
			p.releasePlain(group, len(b))
			done <- err
			mu.Unlock()
		}()
		defer catchWritePanic(&err)
		mu.Lock()
		err = NotSent(p.beforeWrite(ctx))
		started = err == nil
		mu.Unlock()
		if err != nil {
			return
		}
		var complete bool
		complete, err = p.writeLine(ctx, b, label, false)
		if complete && err != nil {
			err = completeWriteError{err}
		}
		if err != nil && !errors.Is(err, ErrNotSent) && !errors.Is(err, ErrMessageTooLarge) {
			err = droppedWith(err)
		}
	}()
	result, cause := await(ctx, p.closed, done)
	if cause == nil {
		return nil, result
	}
	mu.Lock()
	defer mu.Unlock()
	if result, ok := tryReceive(done); ok {
		return nil, result
	}
	if !started {
		return nil, NotSent(cause)
	}
	if !p.isClosed() {
		// Only the transport owner knows whether interrupting one write preserves the connection.
		if owned, ok := p.w.(interface{ InterruptWrite() }); ok {
			interrupted, _ = owned.(ownedDeadlineWriter)
			owned.InterruptWrite()
			// A partial write may close the peer before the interrupt returns.
			// The caller still needs the cancellation that caused it.
			if p.isClosed() {
				return done, droppedWith(cause)
			}
			return done, cause
		}
	}
	return done, p.incompleteWrite(cause)
}

// Teardown owns the transport and can expire its deadline.
func interruptWrite(w io.Writer) {
	if owned, ok := w.(interface{ InterruptWrite() }); ok {
		owned.InterruptWrite()
	} else if d, ok := w.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = d.SetWriteDeadline(time.Now())
	}
}

// A writer reporting positive progress cannot also claim definite non-delivery.
type startedWriteError struct{ error }

func (e startedWriteError) Is(target error) bool {
	return target != ErrNotSent && target != ErrNotWritten && errors.Is(e.error, target)
}
func (e startedWriteError) As(target any) bool { return errors.As(e.error, target) }

func startedWriteCause(err error) error {
	if errors.Is(err, ErrNotSent) || errors.Is(err, ErrNotWritten) {
		return startedWriteError{err}
	}
	return err
}

func (p *Peer) writeLine(ctx context.Context, b []byte, label frameLabel, markZero bool) (bool, error) {
	line := p.filteredLine(b)
	if limit := p.writeLimit(); limit > 0 && len(line) > limit {
		return false, writeLimitError{size: len(line), limit: limit}
	}
	return p.writePlain(ctx, b, line, label, markZero)
}

func (p *Peer) filteredLine(b []byte) []byte {
	if p.LineFilter != nil {
		return p.LineFilter(b)
	}
	return b
}

func (p *Peer) writePlain(ctx context.Context, b, line []byte, label frameLabel, markZero bool) (bool, error) {
	if delivery, ok := ctx.(cancelGraceContext); ok {
		if deadline, bounded := delivery.Deadline(); bounded {
			if w, ok := p.w.(ownedDeadlineWriter); ok {
				if err := w.SetWriteDeadline(deadline); err != nil {
					return false, NotSent(err)
				}
				defer w.SetWriteDeadline(time.Time{})
			}
		}
	}
	n, err := p.w.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err != nil {
		if n == 0 && markZero && !errors.Is(err, ErrDropped) {
			return false, NotSent(err)
		}
		if n > 0 {
			err = startedWriteCause(err)
			if n != len(line) {
				p.Close(err)
				return false, droppedWith(err)
			}
		}
		return n > 0 && n == len(line), err
	}
	p.lastWrite.Store(time.Now().UnixNano())
	if observe := p.ObserveFrame; observe != nil {
		observe(label.output(len(trimLineBreak(line))))
	}
	if p.LineWritten != nil {
		runLineWritten(ctx, p.LineWritten, b)
	}
	return true, nil
}

func writeWhole(w io.Writer, b []byte) error {
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func (p *Peer) incompleteWrite(cause error) error {
	if p.isClosed() {
		return droppedWith(cmp.Or(p.Err(), ErrClosed))
	}
	return cause
}

// Call sends one request and decodes its reply into out when supplied.
func (p *Peer) Call(ctx context.Context, method string, params any, out any) error {
	return p.CallWithCancelGrace(ctx, method, params, out, 0)
}

// CallWithCancelGrace can accept a late reply after sending an ordered cancellation.
func (p *Peer) CallWithCancelGrace(ctx context.Context, method string, params any, out any, grace time.Duration) error {
	return p.call(ctx, method, params, out, grace, "")
}

// CallWithFrameDetail associates a trusted, local diagnostic label with a call and its reply.
// The detail is never serialized. Use Call when there is no detail.
func (p *Peer) CallWithFrameDetail(ctx context.Context, method string, params, out any, detail string) error {
	return p.call(ctx, method, params, out, 0, detail)
}

func (p *Peer) call(ctx context.Context, method string, params, out any, grace time.Duration, detail string) error {
	if err := ctx.Err(); err != nil {
		return NotSent(err)
	}
	id, ch, err := p.register(method, detail, false)
	if err != nil {
		return NotSent(err)
	}
	var writing <-chan error
	afterDispatched := afterDispatchedOf(ctx)
	dispatched := false
	fireDispatched := func() {
		if afterDispatched != nil && !dispatched {
			dispatched = true
			afterDispatched()
		}
	}
	defer func() {
		fireDispatched()
		p.retireAfter(id, writing, nil)
	}()
	label := (message{ID: MessageID(id), Method: method}).writeLabel(detail)
	obs, writeErr := p.sendPrepared(ctx, p.lanes.request(method), label, true, func() ([]byte, error) {
		body, err := p.prepareCallWithHeader(id, method, traceOf(ctx), lineageOf(ctx), p.outboundEpoch(ctx), params)
		return body, NotSent(err)
	})
	fireDispatched()
	writing = obs.completion
	if writeErr != nil {
		if _, sizeRefused := writeErr.(writeLimitError); sizeRefused || writeErr == errFrameBudget {
			return NotSent(writeErr) // a local request size refusal, before the transport write
		}
		cause := ctx.Err()
		if cause != nil && errors.Is(writeErr, ErrNotSent) && errors.Is(writeErr, cause) {
			return taggedCause{writeErr, ErrNotWritten}
		}
		if m, ok := tryReceive(ch); ok {
			return decodeReply(m, out)
		}
		// An active writer can return the caller's own deadline before the detach wins.
		if p.isClosed() || writing == nil && (cause == nil || !errors.Is(writeErr, cause) || !errors.Is(writeErr, ErrDropped)) {
			return writeErr
		}
	} else {
		m, cause := await(ctx, p.closed, ch)
		if cause == nil {
			return decodeReply(m, out)
		}
		if m, ok := tryReceive(ch); ok {
			return decodeReply(m, out)
		}
		if cause == ErrClosed {
			return ErrDropped
		}
	}
	if p.Cancels[method] && (writing != nil || lineDelivered(writeErr)) {
		var sent chan time.Time
		if grace > 0 && p.LineWritten != nil {
			sent = make(chan time.Time, 1)
		}
		writing = p.sendCancel(id, writing, sent)
		// Bound only this caller's wait. Control delivery stays ordered even after it leaves.
		m, err := p.waitCancel(writing, sent, ch, grace)
		if err != nil {
			return err
		}
		if m.ID != "" {
			return decodeReply(m, out)
		}
	}
	cause := ctx.Err()
	if deadline, ok := ctx.Deadline(); ok && method == "ping" && errors.Is(cause, context.DeadlineExceeded) {
		obs.observePingDrain(deadline)
	}
	if obs.delayed {
		return writeDelayedError{taggedCause{cause, ErrWriteDelayed}, obs.remaining}
	}
	return cause
}

// The pending ID owns the control write until it reaches the wire, a reply arrives, or the peer closes.
func (p *Peer) sendCancel(id string, writing <-chan error, sent chan<- time.Time) <-chan error {
	done := make(chan error, 1)
	p.mu.Lock()
	if _, ok := p.pending[id]; !ok {
		p.mu.Unlock()
		p.retireAfter(id, writing, nil) // a published reply can precede the original hook's result
		close(done)
		return done
	}
	var ctx context.Context
	var stop context.CancelFunc
	if _, ok := p.w.(ownedDeadlineWriter); ok && !p.Framed() {
		ctx, stop = context.WithTimeout(context.Background(), time.Second)
	} else {
		ctx, stop = context.WithCancel(context.Background())
	}
	if p.canceling == nil {
		p.canceling = make(map[string]context.CancelFunc)
	}
	p.canceling[id] = stop
	p.mu.Unlock()
	go func() {
		var err error
		defer func() { done <- err; close(done) }()
		defer stop()
		defer catchWritePanic(&err)
		if writing != nil {
			if result := <-writing; !lineDelivered(result) {
				err = result
				return
			}
		}
		ctx = cancelGraceContext{ctx, sent}
		params, _ := Marshal(cancellation{MessageID(id)})
		cancel := message{Event: cancelEvent, Params: params}
		for delay := 10 * time.Millisecond; p.beforeWrite(ctx) == nil; delay = min(2*delay, 250*time.Millisecond) {
			_, sendErr := p.writeMessage(ctx, cancel, controlRoute)
			if !retryableRefusal(sendErr) {
				return // a control write error never classifies the original request as unsent
			}
			if _, stopped := await(ctx, p.closed, time.After(delay)); stopped != nil {
				return
			}
		}
	}()
	return done
}

type cancelGraceContext struct {
	context.Context
	sent chan<- time.Time
}

func runLineWritten(ctx context.Context, hook func([]byte), b []byte) {
	if c, ok := ctx.(cancelGraceContext); ok && c.sent != nil {
		c.sent <- time.Now() // start grace at the wire boundary, before calling user code
	}
	hook(b)
}

func retryableRefusal(err error) bool {
	return errors.Is(err, ErrNotSent) && !errors.Is(err, ErrClosed) && !errors.Is(err, net.ErrClosed) &&
		!errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.EOF) && !errors.Is(err, ErrMessageTooLarge) &&
		!errors.Is(err, errFrameBudget) && !errors.Is(err, ErrLimitExceeded)
}

func (p *Peer) waitCancel(done <-chan error, sent <-chan time.Time, replies <-chan message, grace time.Duration) (message, error) {
	if grace <= 0 {
		replies = nil // the caller opted out of accepting a post-cancel reply
	}
	var at time.Time
	var result error
	select {
	case m := <-replies:
		return m, nil
	case <-p.closed:
	case <-time.After(max(250*time.Millisecond, grace)):
	case at = <-sent:
	case result = <-done:
		at = time.Now() // without a hook the worker completes at the write
		done = nil
	}
	if at.IsZero() {
		if completed, ok := tryReceive(done); ok {
			result, at = completed, time.Now()
			done = nil
		}
	}
	if wrote, ok := tryReceive(sent); ok {
		at = wrote // the hook and the initial wait may have finished together
	}
	if grace > 0 && !at.IsZero() && result == nil {
		deadline := time.After(time.Until(at.Add(grace)))
		for {
			select {
			case m := <-replies:
				return m, nil
			case <-p.closed:
			case <-deadline:
			case result = <-done:
				done = nil
				if result == nil {
					continue
				}
			}
			break
		}
	}
	if e, ok := result.(writePanic); ok {
		panic(e.value)
	}
	if errors.Is(result, ErrNotSent) {
		return message{}, result
	}
	m, _ := tryReceive(replies)
	return m, nil
}

func decodeReply(m message, out any) error {
	if m.Error != nil {
		if isInboundLimitNotDispatched(m.Error) {
			return NotSent(m.Error)
		}
		return m.Error
	}
	if out != nil && len(m.Result) > 0 {
		return json.Unmarshal(m.Result, out)
	}
	return nil
}

// Notify sends a one-way event.
func (p *Peer) Notify(event string, params any) error {
	return p.NotifyContext(context.Background(), event, params)
}

// NotifyContext bounds queue admission; a started notification waits for the physical write.
func (p *Peer) NotifyContext(ctx context.Context, event string, params any) error {
	return p.notifyRoute(ctx, event, params, p.lanes.eventRoute(event))
}

func (p *Peer) Close(err error) {
	p.closeIf(err, nil)
}

func (p *Peer) closeIf(err error, cond func() bool) bool {
	var inflight []string
	p.mu.Lock() // taken before the waiters wake: they drop their entries as they return
	if p.isClosed() || cond != nil && !cond() {
		p.mu.Unlock()
		return false
	}
	if rs := p.resume; rs != nil {
		if rs.on && rs.fr != nil {
			rs.finalPoint = resumeRequest{Token: rs.token, Read: rs.fr.lastRead.Load()}
		}
		rs.fr, rs.sr = nil, nil
		rs.token, rs.prev = "", ""
		rs.on, rs.lost = false, false
		rs.stopTimer()
	}
	onClose := p.OnClose
	if onClose != nil {
		for _, call := range p.pending {
			inflight = append(inflight, call.method)
		}
	}
	p.err = err
	close(p.closed)
	if p.runtimeCancel != nil {
		p.runtimeCancel()
	}
	lw := p.lw
	p.mu.Unlock()
	if lw != nil {
		lw.closeTransport()
	}
	if !p.Framed() && len(p.wsem) > 0 {
		interruptWrite(p.w)
	}
	if onClose != nil {
		sort.Strings(inflight)
		onClose(err, inflight)
	}
	return true
}

func (p *Peer) Done() <-chan struct{} { return p.closed }

func (p *Peer) isClosed() bool { _, closed := tryReceive(p.closed); return closed }

// Err is why the peer was closed (what Close was given); nil while it is open.
func (p *Peer) Err() error {
	if p.isClosed() {
		return p.err
	}
	return nil
}

func (p *Peer) beforeWrite(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.isClosed() {
		return ErrClosed
	}
	return nil
}

func tryReceive[T any](c <-chan T) (T, bool) {
	select {
	case v := <-c:
		return v, true
	default:
		var zero T
		return zero, false
	}
}

// await waits for completion, caller cancellation, or terminal peer closure.
func await[T any](ctx context.Context, closed <-chan struct{}, ready <-chan T) (T, error) {
	var zero T
	select {
	case value := <-ready:
		return value, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-closed:
		return zero, ErrClosed
	}
}

type replyKey struct{}
type afterDispatchedKey struct{}

// WithAfterDispatched attaches a callback invoked once immediately after an outbound Call writes its
// request frame to the peer (or before Call returns on earlier failure), without waiting for the reply.
// Stacking multiple calls chains them so outer callers' callbacks are never overwritten.
func WithAfterDispatched(ctx context.Context, fn func()) context.Context {
	if fn == nil {
		return ctx
	}
	if prev := afterDispatchedOf(ctx); prev != nil {
		return context.WithValue(ctx, afterDispatchedKey{}, func() { fn(); prev() })
	}
	return context.WithValue(ctx, afterDispatchedKey{}, fn)
}

func afterDispatchedOf(ctx context.Context) func() {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(afterDispatchedKey{}).(func())
	return fn
}

type replyHooks struct {
	mu        sync.Mutex
	callbacks []func(error)
	finished  bool
}

// AfterReply registers work after the reply write. It returns false for an untracked or completed reply.
func AfterReply(ctx context.Context, done func()) bool {
	return AfterReplyErr(ctx, func(error) { done() })
}

// AfterReplyErr registers work after the reply write, receiving any write error.
// It returns false for an untracked or completed reply.
func AfterReplyErr(ctx context.Context, done func(error)) bool {
	hooks, ok := ctx.Value(replyKey{}).(*replyHooks)
	if !ok {
		return false
	}
	hooks.mu.Lock()
	defer hooks.mu.Unlock()
	if hooks.finished {
		return false
	}
	hooks.callbacks = append(hooks.callbacks, done)
	return true
}

func (h *replyHooks) run() { h.finish(nil) }

func (h *replyHooks) finish(err error) {
	h.mu.Lock()
	callbacks := h.callbacks
	h.callbacks = nil
	h.finished = true
	h.mu.Unlock()
	for _, done := range callbacks {
		done(err)
	}
}

// ErrSuspended is a call refused before registration or writing, while a transport handover drains the old peer.
var ErrSuspended = errors.New("rpc: calls suspended")

func (p *Peer) SuspendCalls() { p.setSuspended(true) }

func (p *Peer) ResumeCalls() { p.setSuspended(false) }

func (p *Peer) setSuspended(suspended bool) {
	p.mu.Lock()
	p.suspended = suspended
	p.mu.Unlock()
}

// Quiescent checks for an open peer with no calls in either direction. A runtime serving
// a package request has no session list, but is still using the connection.
func (p *Peer) Quiescent() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.isClosed() && !p.suspended && p.runningData == 0 && p.runningControl == 0 && len(p.pending) == 0
}

// Pending is how many of this peer's own calls still wait for their reply.
func (p *Peer) Pending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.pending)
}

// PendingMethods returns the sorted methods of this peer's calls still waiting for their reply.
// It is a diagnostic snapshot: a drain barrier that cannot finish can name what is holding it.
func (p *Peer) PendingMethods() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	methods := make([]string, 0, len(p.pending))
	for _, call := range p.pending {
		methods = append(methods, call.method)
	}
	sort.Strings(methods)
	return methods
}

// WaitPending drains registered calls, including physical writes their callers left. The read loop must continue.
func (p *Peer) WaitPending(ctx context.Context) error {
	for {
		p.mu.Lock()
		if len(p.pending) == 0 {
			p.mu.Unlock()
			return nil
		}
		if p.drained == nil {
			p.drained = make(chan struct{})
		}
		drained := p.drained
		p.mu.Unlock()
		if _, err := await(ctx, p.closed, drained); err != nil {
			return err
		}
	}
}

type pendingCall struct {
	reply   chan message
	method  string
	detail  string
	control bool
}

func (p *Peer) nextCallID() string { return p.prefix + strconv.FormatInt(p.nextID.Add(1), 10) }

func (p *Peer) register(method, detail string, upgrade bool) (string, chan message, error) {
	control := upgrade || p.isControlMethod(method)
	p.mu.Lock()
	switch {
	case p.suspended:
		p.mu.Unlock()
		return "", nil, ErrSuspended
	case p.isClosed():
		p.mu.Unlock()
		return "", nil, NotSent(ErrClosed)
	case upgrade && !p.unnegotiatedLocked():
		p.mu.Unlock()
		return "", nil, errors.New("rpc: lanes already negotiated")
	}
	err, ev := p.checkOutboundLocked(method, control)
	if err != nil {
		p.mu.Unlock()
		if ev != nil {
			p.emitLimit(*ev)
		}
		return "", nil, err
	}
	id, ch := p.nextCallID(), make(chan message, 1)
	p.pending[id] = pendingCall{reply: ch, method: method, detail: detail, control: control}
	if control {
		p.pendingControl++
	} else {
		p.pendingData++
	}
	observeMax(&p.limitState.maxPending, int64(len(p.pending)))
	if upgrade {
		p.lanesCall = id
	}
	p.mu.Unlock()
	if ev != nil {
		p.emitLimit(*ev)
	}
	return id, ch, nil
}

// A detached dispatch remains in the suspension barrier until I/O finishes or Serve publishes its reply.
func (p *Peer) retireAfter(id string, writing <-chan error, err error) {
	if writing != nil {
		select {
		case err = <-writing:
		default:
			go func() { p.retire(id, <-writing) }()
			return
		}
	}
	p.retire(id, err)
}

func (p *Peer) retire(id string, err error) {
	if failure, ok := err.(writePanic); ok {
		p.Close(failure) // the caller has left; surface the failed dispatch to the transport owner
	}
	p.mu.Lock()
	if p.lanesCall == id && !lineDelivered(err) {
		p.lanesCall = "" // a matching grant is still possible after a complete offer
	}
	p.retireLocked(id)
	p.mu.Unlock()
}

func (p *Peer) retireLocked(id string) {
	if call, ok := p.pending[id]; ok {
		delete(p.pending, id)
		if call.control {
			if p.pendingControl > 0 {
				p.pendingControl--
			}
		} else if p.pendingData > 0 {
			p.pendingData--
		}
	}
	if stop := p.canceling[id]; stop != nil {
		stop()
		delete(p.canceling, id)
	}
	if len(p.pending) == 0 && p.drained != nil {
		close(p.drained)
		p.drained = nil
	}
}
