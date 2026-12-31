package termhost

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// sizeEvery is how often the pane's size is checked while streaming.
const sizeEvery = 2 * time.Second

// giveUp is failed starts in a row before the stream ends (the app falls back to reading the screen).
const giveUp = 4

// ErrNoStream is returned when no host can stream the terminal and no fit is possible. The node maps it to its
// unsupported error / RPC refusal.
var ErrNoStream = errors.New("unsupported: this herdr cannot stream a terminal (needs herdr terminal session observe)")

// Manager runs the watch, control, fit and output loops of a node connection's Streams.
type Manager struct {
	streams *Streams
	link    Link
	site    Site
}

// NewManager binds the connection's streams to its link and the computer around it.
func NewManager(streams *Streams, link Link, site Site) *Manager {
	return &Manager{streams: streams, link: link, site: site}
}

// CanObserve reports whether any host can stream a terminal (herdr: one with `terminal session observe`).
func (m *Manager) CanObserve() bool {
	for _, h := range m.link.hosts.All() {
		if st, ok := h.(host.Streamer); ok && st.CanObserve() {
			return true
		}
	}
	return false
}

// CanFit reports whether some host could fit a terminal it cannot stream.
func (m *Manager) CanFit() bool {
	for _, h := range m.link.hosts.All() {
		if f, ok := h.(host.Fitter); ok && f.CanFit() {
			return true
		}
	}
	return false
}

// WatchWithOutput starts streaming a session's terminal, or starts it over when it already streams. With ctl the phone
// takes the terminal at its size instead of watching the pane's; an attach slot held by another client is attach_busy
// unless ctl.Takeover. A terminal no host can stream is fitted when the app can drive it so; otherwise it stays
// unsupported. output, when negotiated, lets local sockets read along.
func (m *Manager) WatchWithOutput(ctx context.Context, id string, ctl *ControlRequest, pace devicewire.TerminalPace, output *OutputWatch) (WatchOutcome, error) {
	fit := ctl != nil && ctl.Fit() && ctl.Cols() > 0 && ctl.Rows() > 0
	if !m.CanObserve() && !(fit && m.CanFit()) {
		m.endFit(id)
		return WatchOutcome{}, ErrNoStream
	}
	pane, err := m.site.Pane(ctx, id)
	if err != nil {
		m.endFit(id)
		return WatchOutcome{}, err
	}
	st, ref, err := capability[host.Streamer](m.link, pane)
	if err != nil || !st.CanObserve() {
		if fit {
			if f, fref, ferr := capability[host.Fitter](m.link, pane); ferr == nil && f.CanFit() {
				return m.Fit(ctx, id, f, fref, *ctl)
			}
		}
		m.endFit(id)
		return WatchOutcome{}, ErrNoStream
	}
	if ctl != nil && ctl.Cols() > 0 && ctl.Rows() > 0 {
		if c, cref, cerr := capability[host.Controller](m.link, pane); cerr == nil && c.CanControl() {
			return m.control(ctx, id, c, cref, *ctl, pace.Gap(), output)
		}
	}
	cols, rows, err := st.PaneSize(ctx, ref)
	if err != nil {
		return WatchOutcome{}, err
	}
	// The stream outlives this request but not the connection: a resident node makes a new Node per hub
	// connection, and one left running on the old one would observe (or hold the attach slot) for good (#5331).
	sctx, cancel := context.WithCancel(rpc.ConnContext(ctx))
	s := NewStream(cancel, output)
	s.SetPace(pace.Gap())
	m.streams.Set(id, s)
	go m.loop(sctx, id, s)
	return WatchOutcome{cols: cols, rows: rows, control: false, localOutput: output != nil}, nil
}

// endFit lets go of the session's terminal when it is driven by a fit (the hub asks to watch it without driving it,
// which only reads its screen): its size goes back (fitmgr.go).
func (m *Manager) endFit(id string) {
	s := m.streams.Of(id)
	if s != nil && s.IsFit() {
		m.streams.Unwatch(id)
	}
}

// control takes the session's terminal at the phone's size. The stream before it (an observe) stops first, so its
// frames are not mixed into the new epoch; when the slot is busy the hub starts an observe again.
func (m *Manager) control(ctx context.Context, id string, ctlr host.Controller, pane host.PaneRef, p ControlRequest, gap time.Duration, output *OutputWatch) (WatchOutcome, error) {
	var home Size
	handedOver := false
	if old := m.streams.Of(id); old != nil {
		prev, h, yes := old.takeHandover()
		if yes { // the pane is at the last phone's size: keep the size from before, give nothing back in between
			home, handedOver = h, true
		}
		m.streams.Unwatch(id)
		if prev != nil { // ours holds the slot until it is gone: taking it again too soon finds it busy
			select {
			case <-prev.Done():
			case <-time.After(3 * time.Second):
			}
		}
	}
	if home.Cols() <= 0 {
		home = paneHome(ctx, ctlr, pane)
	}
	sctx, cancel := context.WithCancel(rpc.ConnContext(ctx)) // ends with the connection, as Watch's (#5331)
	s := newLeasedStream(cancel, output, home, gap, m.link.lease)
	emitter := newEmitter(m, id, s)
	var gate *FrameGate
	gate = newFrameGate(sctx.Done(), func(f host.Frame) {
		if s.IsLeaving() {
			return
		}
		emitter.emit(f)
		if emitter.replay > replayLimit {
			// A resize to the same size: herdr sends a whole frame, the programs see no change (no SIGWINCH).
			if c := s.Driver(); c != nil {
				refresh := func() { _ = c.Resize(f.Width, f.Height) }
				if r, ok := c.(host.Redrawer); ok { // at the size it has: f can be from before a resize
					refresh = func() { _ = r.Redraw() }
				}
				if gate.requestRefresh(refresh) {
					emitter.replay = 0
				}
			}
		}
	})
	s.setGate(gate)
	// Not sctx: a control ends with its context, which would beat controlLoop's letGo to it and leave the pane at the
	// phone's size. controlLoop ends it whenever sctx ends (the connection included, #5331); starting is bounded by
	// the host (herdr: controlWait).
	c, err := ctlr.Control(context.WithoutCancel(sctx), pane, p.Cols(), p.Rows(), p.Takeover(), gate.Put)
	if err != nil {
		gate.Discard()
		cancel()
		if handedOver { // the control before let go at the phone's size for this one, which did not come
			go giveBack(ctlr, pane, home)
		}
		return WatchOutcome{}, err
	}
	s.setControl(c)
	if r, ok := c.(host.Redrawer); ok {
		gate.setRefresh(func() { _ = r.Redraw() })
	}
	m.streams.Set(id, s)
	go m.controlLoop(sctx, id, s, gate)
	return WatchOutcome{cols: p.Cols(), rows: p.Rows(), control: true, localOutput: output != nil}, nil
}

// emitter numbers frames for a single epoch. The gate serializes calls to emit, so both recipients see identical
// sequence numbers, dimensions and data.
type emitter struct {
	link      Link
	out       *OutputHub
	watch     *OutputWatch
	sessionID string
	epoch     string
	seq       int
	replay    int
}

func newEmitter(m *Manager, id string, s *Stream) *emitter {
	return &emitter{link: m.link, out: &m.streams.out, watch: s.Output(), sessionID: id, epoch: strconv.FormatInt(time.Now().UnixNano(), 36)}
}

func (e *emitter) emit(f host.Frame) {
	e.seq++
	if f.Full {
		e.replay = 0
	} else {
		e.replay += len(f.Data)
	}
	if e.link.peer == nil {
		return
	}
	frame := devicewire.TerminalFrame{SessionID: wireids.SessionID(e.sessionID), Epoch: e.epoch, Seq: e.seq, Full: f.Full,
		Cols: f.Width, Rows: f.Height, Data: e.link.scrub.Base64(f.Data)}
	raw, err := rpc.Marshal(frame)
	if err != nil {
		return
	}
	// Complete JSON scrubbing here, before sharing the immutable frame.
	raw = e.link.scrub.Filter(raw)
	if e.watch != nil {
		epoch, live := e.link.epoch()
		e.out.Offer(e.watch, append(raw, '\n'), live, epoch)
	}
	_ = e.link.peer.Notify(FrameEvent, rpc.Marshaled(raw))
}

// controlLoop holds the terminal until the hub lets it go (unwatch, or a watch that replaces it), the lease runs out
// or herdr ends it (someone took the slot over, the pane went away): then terminal.end tells the hub, which goes
// back to watching.
func (m *Manager) controlLoop(ctx context.Context, id string, s *Stream, gate *FrameGate) {
	c := s.control()
	t := time.NewTicker(s.leaseDuration() / 5)
	defer t.Stop()
	var why error
	for why == nil {
		select {
		case <-ctx.Done():
			m.streams.out.RevokeWatch(s.Output())
			gate.Close()
			s.letGo(c)
			return
		case <-c.Done():
			why = c.Err()
		case <-t.C:
			if s.leaseOver() {
				why = errors.New("the hub stopped renewing the terminal control")
			}
		}
	}
	m.streams.out.RevokeWatch(s.Output())
	gate.Close()
	s.letGo(c)
	mine := m.streams.removeIfCurrent(id, s)
	s.CancelFunc()()
	if mine {
		m.link.ended(id, why.Error(), errors.Is(why, host.ErrTakenOver), false)
	}
}

// OnEvent handles what the hub forwards from the phone driving a terminal; events come in order, so keys do.
func (m *Manager) OnEvent(event string, params json.RawMessage) {
	var p struct {
		SessionID  string   `json:"session_id"`
		SessionIDs []string `json:"session_ids"`
		Text       string   `json:"text"`
		Cols       int      `json:"cols"`
		Rows       int      `json:"rows"`
		Lines      int      `json:"lines"`
		Up         bool     `json:"up"`
		Column     *int     `json:"column"`
		Row        *int     `json:"row"`
		Action     string   `json:"action"`
		Button     string   `json:"button"`
		Modifiers  int      `json:"modifiers"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	switch event {
	case "terminal.input":
		if s := m.streams.Of(p.SessionID); s != nil {
			if c := s.control(); c != nil && p.Text != "" {
				_ = c.Input(p.Text)
			}
		}
	case "terminal.resize":
		if s := m.streams.Of(p.SessionID); s != nil {
			if c := s.control(); c != nil && p.Cols > 0 && p.Rows > 0 {
				_ = c.Resize(p.Cols, p.Rows)
			}
		}
	case "terminal.scroll":
		if s := m.streams.Of(p.SessionID); s != nil {
			if c := s.control(); c != nil && p.Lines > 0 {
				column, row := -1, -1 // an older hub: the middle of the screen
				if p.Column != nil && p.Row != nil {
					column, row = *p.Column, *p.Row
				}
				_ = c.Scroll(p.Lines, p.Up, column, row)
			}
		}
	case "terminal.click":
		if s := m.streams.Of(p.SessionID); s != nil {
			if c := s.control(); c != nil && p.Column != nil && p.Row != nil && *p.Column >= 0 && *p.Row >= 0 {
				_ = c.Click(*p.Column, *p.Row)
			}
		}
	case "terminal.mouse":
		if s := m.streams.Of(p.SessionID); s != nil && p.Column != nil && p.Row != nil {
			if mm, ok := s.control().(host.Mouser); ok { // control() is nil with no terminal driven: the assertion fails
				_ = mm.Mouse(host.MouseEvent{Action: p.Action, Button: p.Button, Column: *p.Column, Row: *p.Row, Modifiers: p.Modifiers})
			}
		}
	case "terminal.keepalive":
		for _, id := range p.SessionIDs {
			if s := m.streams.Of(id); s != nil {
				s.control()
			}
		}
	}
}

// loop runs observes one after another until the hub unwatches, or the session's terminal cannot be streamed any
// more (it stopped running): then a terminal.end tells the hub why.
func (m *Manager) loop(ctx context.Context, id string, s *Stream) {
	defer m.streams.stop(s)
	fails := 0
	var why error
	for ctx.Err() == nil {
		frames, err := m.observeOnce(ctx, id, s)
		if ctx.Err() != nil {
			return
		}
		if frames > 0 {
			fails = 0
		} else {
			fails++
			why = err
		}
		if fails >= giveUp {
			break
		}
		select { // not a hot loop when herdr refuses at once
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(fails*fails)*250*time.Millisecond + 100*time.Millisecond):
		}
	}
	mine := m.streams.removeIfCurrent(id, s)
	m.streams.out.RevokeWatch(s.Output())
	if mine && m.link.peer != nil {
		msg := "terminal stream ended"
		if why != nil {
			msg = why.Error()
		}
		_ = m.link.peer.Notify(endEvent, endedStream{SessionID: id, Error: msg})
	}
}

// observeOnce streams one epoch: from a whole frame until the pane changes size, herdr ends it or the replay is full.
// Returns how many frames went out.
func (m *Manager) observeOnce(ctx context.Context, id string, s *Stream) (int, error) {
	pane, err := m.site.Pane(ctx, id)
	if err != nil {
		return 0, err
	}
	st, ref, err := capability[host.Streamer](m.link, pane)
	if err != nil {
		return 0, err
	}
	cols, rows, err := st.PaneSize(ctx, ref)
	if err != nil {
		return 0, err
	}
	octx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		t := time.NewTicker(sizeEvery)
		defer t.Stop()
		for {
			select {
			case <-octx.Done():
				return
			case <-t.C:
				if c, r, err := st.PaneSize(octx, ref); err == nil && (c != cols || r != rows) {
					cancel()
					return
				}
			}
		}
	}()
	emitter := newEmitter(m, id, s)
	gate := newFrameGate(octx.Done(), func(f host.Frame) {
		emitter.emit(f)
		if emitter.replay > replayLimit {
			cancel()
		}
	})
	s.setGate(gate)
	defer s.setGate(nil)
	err = st.Observe(octx, ref, cols, rows, gate.Put)
	gate.Close() // stops future puts and timers, waits for any send under way, and drains what is held
	gate.mu.Lock()
	sent := emitter.seq
	gate.mu.Unlock()
	return sent, err
}
