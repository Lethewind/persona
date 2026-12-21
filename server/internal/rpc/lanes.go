package rpc

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

// Lane is one of the classes a framed connection sends in strict priority.
type Lane uint8

const (
	LaneControl     Lane = iota // ping and its pong, rpc.cancel, flow control
	LaneInteractive             // requests and their answers that are not bulk
	LaneEvents                  // events that are not bulk
	LaneBulk                    // file chunks, uploads, node update packages, port bytes
	laneCount
)

func creditLane(l Lane) bool { return l == LaneInteractive || l == LaneBulk }

// Only selected interactive replies need credit; a read loop must be able to answer while credit waits.
type route struct {
	lane   Lane
	credit bool
}

var controlRoute = route{lane: LaneControl}

var laneNames = [laneCount]string{"control", "interactive", "events", "bulk"}

func (l Lane) String() string {
	if l < laneCount {
		return laneNames[l]
	}
	return fmt.Sprintf("lane%d", l)
}

// lanesMethod is the request that asks for frames and the event that marks the asking side's switch.
const (
	lanesMethod      = "rpc.lanes"
	lanesVersion     = 1
	CodeLanesRefused = "lanes_refused"
)

type lanesRequest struct {
	Versions []int `json:"versions"`
	// Old peers ignore the optional resume request.
	Resume int `json:"resume,omitempty"`
}

type lanesAnswer struct {
	Version int `json:"version"`
	// Resume: the answering side grants resuming, with the token to present (resume.go).
	Resume *resumeGrant `json:"resume,omitempty"`
}

func lanesGrant(m message) (lanesAnswer, bool) {
	var a lanesAnswer
	ok := m.Error == nil && len(m.Result) > 0 && json.Unmarshal(m.Result, &a) == nil && a.Version == lanesVersion
	return a, ok
}

type laneTable map[string]Lane

func newLaneTable(control, bulk []string) laneTable {
	t := laneTable{}
	for _, n := range bulk {
		t[n] = LaneBulk
	}
	for _, n := range control { // a name on both lists is control: it cannot wait for credit
		t[n] = LaneControl
	}
	return t
}

func (t laneTable) method(method string) Lane {
	if l, ok := t[method]; ok {
		return l
	}
	return LaneInteractive
}

func (t laneTable) isControl(method string) bool { return t != nil && t.method(method) == LaneControl }

func (t laneTable) request(method string) route {
	l := t.method(method)
	return route{lane: l, credit: creditLane(l)}
}

func (t laneTable) event(event string) Lane {
	if l, ok := t[event]; ok {
		return l
	}
	if event == cancelEvent {
		return LaneControl
	}
	return LaneEvents
}

func (t laneTable) eventRoute(event string) route {
	l := t.event(event)
	return route{lane: l, credit: l == LaneBulk}
}

// Frame sizes: a whole frame, header included, is at most frameMax.
const (
	frameHeader     = 16
	frameMax        = 32 << 10
	framePayloadMax = frameMax - frameHeader
)

const (
	frameData  byte = 'D'
	frameAck   byte = 'A'
	flagFin    byte = 1
	ackPayload      = 4
)

// ACK timestamps are wrapping milliseconds on the receiver's clock.
var clockStart = time.Now()

func clockMS(t time.Time) uint32 { return uint32(t.Sub(clockStart) / time.Millisecond) }

type frameHead struct {
	kind byte
	lane Lane
	fin  bool
	slot uint16
	size int    // payload bytes
	seq  uint64 // D: this frame's number; A: the last one read
}

func putHead(b []byte, h frameHead) {
	_ = b[frameHeader-1]
	b[0], b[1], b[2], b[3] = h.kind, byte(h.lane), 0, 0
	if h.fin {
		b[2] = flagFin
	}
	binary.BigEndian.PutUint16(b[4:6], h.slot)
	binary.BigEndian.PutUint16(b[6:8], uint16(h.size))
	binary.BigEndian.PutUint64(b[8:16], h.seq)
}

// ErrFrame marks bytes outside the negotiated frame grammar.
var ErrFrame = errors.New("rpc: malformed frame")

func parseHead(b []byte) (frameHead, error) {
	_ = b[frameHeader-1]
	h := frameHead{kind: b[0], lane: Lane(b[1]), fin: b[2] == flagFin, slot: binary.BigEndian.Uint16(b[4:6]),
		size: int(binary.BigEndian.Uint16(b[6:8])), seq: binary.BigEndian.Uint64(b[8:16])}
	switch h.kind {
	case frameData:
		if h.lane >= laneCount || b[2]&^flagFin != 0 || b[3] != 0 || h.size > framePayloadMax {
			return h, fmt.Errorf("%w: data header % x", ErrFrame, b[:8])
		}
	case frameAck:
		if b[1]|b[2]|b[3]|b[4]|b[5] != 0 || h.size != ackPayload {
			return h, fmt.Errorf("%w: ack header % x", ErrFrame, b[:8])
		}
	default:
		return h, fmt.Errorf("%w: kind 0x%02x", ErrFrame, h.kind)
	}
	return h, nil
}

// lanesMarker is the final plain-text event from the requesting peer.
var lanesMarker = json.RawMessage(fmt.Sprintf(`{"version":%d}`, lanesVersion))

// EnableLanes enables optional framing with the given control and bulk method names, before Serve.
func (p *Peer) EnableLanes(control, bulk []string) {
	p.lanes = newLaneTable(control, bulk)
	p.lanesUp = make(chan struct{})
}

// CreditReplies subjects these methods' non-control replies to flow control. Configure before Serve.
func (p *Peer) CreditReplies(methods ...string) {
	if p.lanes == nil {
		return
	}
	if p.creditReplies == nil {
		p.creditReplies = map[string]bool{}
	}
	for _, m := range methods {
		p.creditReplies[m] = true
	}
}

func (p *Peer) replyRoute(method string) route {
	lane := p.lanes.method(method)
	return route{lane: lane, credit: lane == LaneBulk || lane == LaneInteractive && p.creditReplies[method]}
}

func (p *Peer) rejectRoute(method string) route {
	if p.isControlMethod(method) {
		return controlRoute
	}
	lane := p.lanes.method(method)
	if lane == LaneBulk {
		lane = LaneInteractive
	}
	return route{lane: lane, credit: false}
}

// NotifyBulk puts a push on the credited bulk lane when lanes are enabled.
func (p *Peer) NotifyBulk(ctx context.Context, event string, params any) error {
	if p.lanes == nil {
		return p.NotifyContext(ctx, event, params)
	}
	return p.notifyRoute(ctx, event, params, route{lane: LaneBulk, credit: true})
}

// UpgradeLanes waits for both directions to switch. A late acceptance still takes effect.
func (p *Peer) UpgradeLanes(ctx context.Context) error {
	if p.lanes == nil {
		return errors.New("rpc: lanes not enabled")
	}
	id, ch, err := p.register(lanesMethod, "", true)
	if err != nil {
		return err
	}
	req := lanesRequest{Versions: []int{lanesVersion}}
	p.mu.Lock()
	if p.resume != nil {
		req.Resume = 1 // resume.go: the other side grants it with its answer, or ignores it
	}
	p.mu.Unlock()
	var obs writeObservation
	writeErr := ErrNotSent // a preparation panic also releases the offer
	defer func() { p.retireAfter(id, obs.completion, writeErr) }()
	params, _ := Marshal(req)
	obs, writeErr = p.writeMessage(ctx, message{ID: MessageID(id), Method: lanesMethod, Params: params}, controlRoute)
	if writeErr != nil {
		return writeErr
	}
	m, err := await(ctx, p.closed, ch)
	if err != nil {
		return err
	}
	if m.Error != nil {
		return m.Error
	}
	if _, ok := lanesGrant(m); !ok {
		return fmt.Errorf("rpc: unexpected answer to %s: %s", lanesMethod, m.Result)
	}
	_, err = await(ctx, p.closed, p.lanesUp)
	return err
}

// Framed: this side's output is framed (lanes.go).
func (p *Peer) Framed() bool { return p.out.Load() != nil }

// LaneStats is the frame writer's counters; zero (Framed false) while the output is lines.
func (p *Peer) LaneStats() LaneStats {
	if lw := p.out.Load(); lw != nil {
		return lw.stats()
	}
	return LaneStats{}
}

func (p *Peer) answerLanes(m message) {
	var req lanesRequest
	if (p.AcceptLanes == nil || p.AcceptLanes()) && json.Unmarshal(m.Params, &req) == nil &&
		slices.Contains(req.Versions, lanesVersion) && p.switchOutput(m.ID, req.Resume == 1) {
		return
	}
	refusal := message{ID: m.ID, Error: &Error{Message: "rpc: lanes refused", Code: CodeLanesRefused}}
	if _, err := p.sendPrepared(context.Background(), controlRoute, frameLabel{kind: FrameReply, name: lanesMethod}, false, func() ([]byte, error) {
		return encodeLine(refusal)
	}); err != nil && !retryableRefusal(err) {
		p.Close(err)
	}
}

// unnegotiatedLocked: neither side asked for lanes yet, nor did either direction switch (p.mu held).
func (p *Peer) unnegotiatedLocked() bool { return p.lanesCall == "" && !p.lanesAsked && p.lw == nil }

func (p *Peer) answeredLanes() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lanesAsked
}

// The two directions can switch independently and share a single writer.
func (p *Peer) frameWriter() *laneWriter {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lw == nil {
		w := p.w
		if transport, ok := w.(interface{ RPCFrameWriter() io.Writer }); ok {
			w = transport.RPCFrameWriter()
		}
		p.lw = newLaneWriter(w, p.closed, p.Close, p.LineFilter)
		p.lw.writeLimit = p.writeLimit
		p.lw.wrote = &p.lastWrite
		p.lw.keep = p.resume != nil && p.resume.on // resume.go: agreed before either side's first frame
		p.lw.lose = p.lose
	}
	return p.lw
}

// Hold the plain writer across the last JSON line and publication of the framed writer.
// An empty ID writes the requester's marker. A conflicting or oversized grant gets a refusal.
func (p *Peer) switchOutput(id MessageID, wantResume bool) bool {
	select {
	case p.wsem <- struct{}{}:
	case <-p.closed:
		return true
	}
	defer func() { <-p.wsem }()
	if p.Framed() || p.isClosed() {
		return id == "" || p.isClosed()
	}
	last := message{Event: lanesMethod, Params: Marshaled(lanesMarker)}
	var token string
	if id != "" {
		last = message{ID: id, Result: Marshaled(lanesMarker)}
		p.mu.Lock()
		eligible := p.unnegotiatedLocked()
		resumable := p.resume != nil && wantResume
		p.mu.Unlock()
		if !eligible {
			return false
		}
		if resumable {
			token = newResumeToken()
			last.Result, _ = Marshal(lanesAnswer{Version: lanesVersion, Resume: &resumeGrant{Token: token}})
		}
	}
	var b, line []byte
	for {
		b, _ = encodeLine(last)
		line = p.filteredLine(b)
		if limit := p.writeLimit(); limit > 0 && max(len(b), len(line)) > limit {
			if token != "" {
				token, last.Result = "", Marshaled(lanesMarker)
				continue
			}
			if id != "" {
				return false
			}
			p.Close(p.writeTooLarge(FrameEvent, lanesMethod, max(len(b), len(line)), limit))
			return true
		}
		break
	}
	if id != "" {
		p.mu.Lock()
		if !p.unnegotiatedLocked() || p.isClosed() {
			p.mu.Unlock()
			return false
		}
		p.lanesAsked = true
		if token != "" {
			p.resume.on, p.resume.token = true, token
		}
		p.mu.Unlock()
	}
	kind := FrameEvent
	if id != "" {
		kind = FrameReply
	}
	if _, err := p.writePlain(context.Background(), b, line, frameLabel{kind: kind, name: lanesMethod}, false); err != nil {
		p.Close(err)
		return true
	}
	lw := p.frameWriter()
	p.mu.Lock()
	if p.isClosed() {
		p.mu.Unlock()
		return true
	}
	p.out.Store(lw)
	close(p.lanesUp)
	go lw.run()
	p.mu.Unlock()
	if p.OnLanes != nil {
		p.OnLanes()
	}
	return true
}

// framedInput is the reader for what follows the other side's last line: the bytes lr read past it, then the rest.
func (p *Peer) framedInput(lr *lineReader, act *readActivity) *frameReader {
	if transport, ok := act.r.(interface{ RPCFrameReader(int) io.Reader }); ok {
		act.r = transport.RPCFrameReader(frameMax)
	}
	var rest io.Reader = act
	if lr.err != nil { // lr read to the end already: what is left is what it buffered, then its error
		rest = errReader{lr.err}
	}
	lw := p.frameWriter()
	fr := newFrameReader(io.MultiReader(bytes.NewReader(lr.buffered()), rest), lr.max)
	fr.ack, fr.acked, fr.middle = lw.ack, lw.acked, lr.middle
	p.mu.Lock()
	if rs := p.resume; rs != nil && rs.on && lr.err == nil {
		rs.sr, rs.fr = newSwapReader(p, act.r), fr
		act.r = rs.sr
		fr.ackAll = lw.ackAll
		go p.watchStale(resumeStale, resumeCheck)
	}
	p.mu.Unlock()
	return fr
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// Queued lines can be withdrawn until their first frame starts.
func (p *Peer) writeFramed(ctx context.Context, lw *laneWriter, b []byte, r route, label frameLabel, detach bool, group *writeGroup) (writeObservation, error) {
	l := &outLine{b: b, group: group, charge: int64(len(b)), lane: r.lane, credit: r.credit, queued: time.Now(), done: make(chan error, 1)}
	hook := p.LineWritten
	observe := p.ObserveFrame
	l.keepOriginal = hook != nil
	if hook == nil {
		b = nil // the scheduler can release the original once it commits a replacement
	}
	if err := ctx.Err(); err != nil {
		l.release()
		return writeObservation{}, NotSent(err)
	}
	obs, err := lw.enqueue(l)
	if err != nil {
		l.release()
		return obs, NotSent(err)
	}
	err, abandoned := await(ctx, p.closed, l.done)
	if abandoned != nil {
		err = abandoned
		if lw.withdraw(l) {
			return obs, NotSent(err)
		}
		// An abandoned call still owns its admission charge and reports its actual completion to ordered cancellation.
		if completed, ok := tryReceive(l.done); ok {
			err = completed
		} else if !detach {
			err = <-l.done
		} else {
			obs.completion = l.done
			if hook != nil || observe != nil {
				done := make(chan error, 1)
				obs.completion = done
				go func() {
					var physical error
					defer func() { done <- physical }()
					defer catchWritePanic(&physical)
					physical = <-l.done
					if physical == nil {
						if observe != nil {
							observe(label.output(len(l.b)))
						}
						if hook != nil {
							hook(b)
						}
					}
				}()
			}
			return obs, p.incompleteWrite(err)
		}
	}
	if err == nil {
		if observe != nil {
			observe(label.output(len(l.b)))
		}
		if hook != nil {
			runLineWritten(ctx, hook, b)
		}
	}
	if deadline, ok := ctx.Deadline(); ok {
		obs.remaining = time.Until(deadline)
	}
	return obs, err
}
