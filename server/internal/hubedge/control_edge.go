//go:build unix

package hubedge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/acceptloop"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proxyproto"
)

var slotNameRe = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func validSlotName(name string) error {
	if !slotNameRe.MatchString(name) {
		return errors.New("slot name must match [a-z0-9][a-z0-9_-]{0,31}")
	}
	return nil
}

// listenControl binds the owner-only control socket after checking for a live edge.
func (e *edge) listenControl() (net.Listener, error) {
	if c, err := net.DialTimeout("unix", e.o.Control, time.Second); err == nil {
		_ = c.Close()
		return nil, errors.New("another edge answers on " + e.o.Control)
	}
	ln, err := listenPrivate(e.o.Control)
	if err != nil {
		return nil, err
	}
	e.serve(ln, e.serveControl)
	return ln, nil
}

func (e *edge) serveControl(c net.Conn) {
	registered := false
	defer func() {
		if !registered {
			_ = c.Close()
		}
	}()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	stop := context.AfterFunc(e.ctx, func() { _ = c.SetReadDeadline(time.Now()) })
	m, br, err := readFirstControl(c)
	if !stop() {
		return
	}
	w := &lineWriter{w: c}
	send := func(m Msg) error {
		_ = c.SetWriteDeadline(time.Now().Add(edgeWriteTimeout))
		return w.send(m)
	}
	if err != nil {
		if errors.Is(err, errControlSize) {
			_ = send(Msg{T: MsgDone, Reason: err.Error()})
		}
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	switch m.T {
	case MsgStatus:
		_ = send(e.status())
	case MsgRegister:
		if !e.o.ExternalSlots {
			err = errors.New("edge is not running in external-slots mode")
		} else if err = validSlotName(m.Slot); err == nil {
			req := regReq{m: m, conn: c, reader: io.MultiReader(br, c), done: make(chan error, 1)}
			select {
			case e.regs <- req:
				err = <-req.done
			case <-e.ctx.Done():
				err = errors.New("the edge is stopping")
			}
		}
		if err != nil {
			_ = send(Msg{T: MsgRegistered, Reason: err.Error()})
			return
		}
		registered = true // the external slot now owns the socket
	case MsgHold, MsgUnhold:
		req := holdReq{hold: m.T == MsgHold, kind: m.Kind, done: make(chan error, 1)}
		select {
		case e.holds <- req:
			err = <-req.done
		case <-e.ctx.Done():
			err = errors.New("the edge is stopping")
		}
		_ = send(e.controlResult(err))
	case MsgSwitch:
		if m.Kind == "" {
			m.Kind = KindDeploy
		}
		if err = e.validControlSwitch(m); err == nil {
			// Progress writes stay off the supervisor goroutine.
			r := switchReq{m: m, done: make(chan error, 1), phases: make(chan string, 4)}
			select {
			case e.reqs <- r:
				for phase := range r.phases {
					if err := send(Msg{T: MsgProgress, Phase: phase}); err != nil {
						return
					}
				}
				err = <-r.done
			case <-e.ctx.Done():
				err = errors.New("the edge is stopping")
			}
		}
		_ = send(e.controlResult(err))
	}
}

func (e *edge) controlResult(err error) Msg {
	done := Msg{T: MsgDone, OK: err == nil}
	if err != nil {
		done.Reason = err.Error()
	}
	if p := e.current(); p != nil {
		h := p.helloMsg()
		done.Slot, done.Version, done.Build = p.name, h.Version, h.Build
	}
	return done
}

func (e *edge) status() Msg {
	var replaced bool
	if e.startFile != nil {
		current, err := os.Stat(e.o.Binary)
		replaced = err == nil && !os.SameFile(e.startFile, current)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	gate := e.o.AdmitStart != nil && e.o.AdmitSwitch != nil
	st := Msg{T: MsgStatus, Proto: Proto, Edge: e.o.Version, EdgeReplaced: replaced, RecoveryGate: gate,
		ClientCompatOverride: gate, Controlled: gate,
		EdgeRefresh: e.canRefresh(), ExternalSlots: e.o.ExternalSlots, Held: e.held}
	if gate && e.o.ClaimActivationRollback != nil && e.o.RestoreUpdate != nil {
		st.CutoverProto = CutoverProto
	}
	if p := e.active; p != nil {
		h := p.helloMsg()
		st.NativeIdle = h.NativeIdle
		st.Version, st.Build, st.PID, st.Slot, st.Binary = h.Version, h.Build, h.PID, p.name, p.binary
		if p.cmd != nil && p.cmd.Process != nil {
			st.PID = p.cmd.Process.Pid
		}
	}
	for name, p := range e.standbys {
		if !p.alive() {
			continue
		}
		if st.StandbySlots == nil {
			st.StandbySlots = make(map[string]string, len(e.standbys))
		}
		switch {
		case p.standbyReady.Load():
			st.StandbySlots[name] = "standby"
		case p.failReason != "":
			st.StandbySlots[name] = "failed: " + p.failReason
		default:
			st.StandbySlots[name] = "starting"
		}
	}
	return st
}

func (e *edge) serve(ln net.Listener, handle func(net.Conn)) {
	e.workers.Go(func() {
		logf := func(format string, args ...any) { e.o.Logf("hub edge: "+format, args...) }
		acceptloop.Run(e.ctx, ln, logf, func(c net.Conn) {
			e.workers.Go(func() { handle(c) })
		})
	})
}

// relay forwards both directions after the active slot accepts its PROXY header.
func (e *edge) relay(drain context.Context, c net.Conn, port string) {
	if e.waiting.Add(1) > maxWaiting {
		e.waiting.Add(-1)
		_ = c.Close()
		return
	}
	var scratch [52]byte
	header := proxyproto.AppendV2(scratch[:0], addrPort(c.RemoteAddr()), addrPort(c.LocalAddr()))
	p, upstream := e.dialActive(port, header)
	e.waiting.Add(-1)
	if upstream == nil {
		_ = c.Close()
		return
	}
	r := &relay{client: c, up: upstream}
	r.run(drain, func() net.Conn {
		// Only a planned release permits replay on another slot.
		if !p.released.Load() {
			return nil
		}
		np, nc := e.dialActive(port, header)
		p = np
		return nc
	})
}

func (r *relay) run(ctx context.Context, next func() net.Conn) {
	stop := context.AfterFunc(ctx, r.closeAll)
	defer stop()
	var pump sync.WaitGroup
	pump.Go(r.fromClient)
	r.toClient(next)
	pump.Wait()
}

// replayLimit bounds the request prefix saved until the first response.
const replayLimit = 64 << 10

// halfCloseLinger lets an early HTTP response drain before closing an unfinished upload.
const halfCloseLinger = 5 * time.Second

// edgeWriteTimeout bounds writing the internal PROXY header or replay prefix to a local slot socket.
const edgeWriteTimeout = 2 * time.Second

// relay retains a bounded client prefix until a slot responds or replay becomes impossible.
type relay struct {
	client       net.Conn
	linger       time.Duration // after the slot's half-close (zero: halfCloseLinger)
	writeTimeout time.Duration // replay prefix write deadline (zero: edgeWriteTimeout)

	mu        sync.Mutex
	up        net.Conn
	pendingUp net.Conn // replacement upstream being primed during slot switch; closed by closeAll
	kept      []byte
	steady    atomic.Bool // up is final once a response or prefix overflow ends replay
	overflow  bool        // more than replayLimit was sent before it: no replay
	closed    bool        // true once closeAll has closed client and up
	clientEOF bool
	once      sync.Once
	ended     atomic.Int32 // directions done: the second one closes both
}

var copyBuffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}

func (r *relay) forward(p []byte) (net.Conn, bool) {
	if r.steady.Load() {
		return r.up, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.steady.Load() {
		if len(r.kept)+len(p) <= replayLimit {
			r.kept = append(r.kept, p...)
			return r.up, true
		}
		r.overflow, r.kept = true, nil
		r.steady.Store(true)
	}
	return r.up, false
}

func (r *relay) fromClient() {
	buf := copyBuffers.Get().(*[32 << 10]byte)
	defer copyBuffers.Put(buf)
	for {
		n, err := r.client.Read(buf[:])
		if n > 0 {
			up, keeping := r.forward(buf[:n])
			if written, werr := up.Write(buf[:n]); (written != n || werr != nil) && !keeping {
				r.closeAll()
				return
			}
		}
		if err != nil {
			r.mu.Lock()
			r.clientEOF = true
			up := r.up
			r.mu.Unlock()
			halfClose(up)
			r.end()
			return
		}
	}
}

// toClient replays eligible prefixes on handover and propagates a responding slot’s FIN.
func (r *relay) toClient(next func() net.Conn) {
	buf := copyBuffers.Get().(*[32 << 10]byte)
	defer copyBuffers.Put(buf)
	first := true
	up := r.up // only this pump installs a replacement
	for {
		n, err := up.Read(buf[:])
		if n > 0 {
			if first {
				first = false
				r.mu.Lock()
				r.kept = nil
				r.steady.Store(true)
				r.mu.Unlock()
			}
			if written, werr := r.client.Write(buf[:n]); written != n || werr != nil {
				r.closeAll()
				return
			}
		}
		if err == nil {
			continue
		}
		if !first && errors.Is(err, io.EOF) {
			until := time.Now().Add(budget(r.linger, halfCloseLinger))
			halfClose(r.client)
			_ = r.client.SetReadDeadline(until) // fromClient ends then
			_ = up.SetWriteDeadline(until)      // also when the slot stopped reading
			r.end()
			return
		}
		if first {
			r.mu.Lock()
			replay := !r.closed && !r.overflow && replayable(r.kept)
			r.mu.Unlock()
			if replay {
				if nc := next(); nc != nil && r.prime(nc) {
					up = nc
					continue
				}
			}
		}
		r.closeAll()
		return
	}
}

// prime writes the append-only prefix outside the lock before publishing the replacement.
func (r *relay) prime(nc net.Conn) bool {
	limit := budget(r.writeTimeout, edgeWriteTimeout)
	r.mu.Lock()
	r.pendingUp = nc
	for written := 0; !r.closed && !r.overflow && replayable(r.kept); {
		chunk := r.kept[written:]
		if len(chunk) == 0 {
			_ = nc.SetWriteDeadline(time.Time{})
			old, eof := r.up, r.clientEOF
			r.up, r.pendingUp = nc, nil
			r.mu.Unlock()
			_ = old.Close()
			if eof {
				halfClose(nc)
			}
			return true
		}
		r.mu.Unlock()
		var n int
		err := nc.SetWriteDeadline(time.Now().Add(limit))
		if err == nil {
			n, err = nc.Write(chunk)
		}
		r.mu.Lock()
		if err != nil || n <= 0 || n > len(chunk) {
			break
		}
		written += n
	}
	r.pendingUp = nil
	r.mu.Unlock()
	_ = nc.Close()
	return false
}

// Only an unanswered TLS handshake or a safe HTTP method may be replayed after release.
func replayable(sent []byte) bool {
	payload, ok := proxyproto.StripLeading(sent)
	if !ok {
		return false
	}
	if len(payload) == 0 || payload[0] == 0x16 { // a TLS handshake record
		return true
	}
	for _, m := range []string{"GET ", "HEAD ", "OPTIONS "} {
		if bytes.HasPrefix(payload, []byte(m)) {
			return true
		}
	}
	return false
}

// end is one direction done: once both are, the connection closes both ways.
func (r *relay) end() {
	if r.ended.Add(1) == 2 {
		r.closeAll()
	}
}

func (r *relay) closeAll() {
	r.once.Do(func() {
		_ = r.client.Close()
		r.mu.Lock()
		r.closed = true
		_ = r.up.Close()
		if r.pendingUp != nil {
			_ = r.pendingUp.Close()
			r.pendingUp = nil
		}
		r.mu.Unlock()
	})
}

func halfClose(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		_ = c.Close()
	}
}

// dialActive shares one hold deadline across gate waits, socket retries and the PROXY write.
func (e *edge) dialActive(port string, header []byte) (*proc, net.Conn) {
	until := time.Now().Add(e.o.HoldMax)
	dialer := net.Dialer{Timeout: 5 * time.Second, Deadline: until}
	for e.ctx.Err() == nil && time.Now().Before(until) {
		e.mu.Lock()
		held, gate, p := e.held, e.gate, e.active
		e.mu.Unlock()
		if held || p == nil {
			if e.onGateWait != nil {
				e.onGateWait()
			}
			select {
			case <-gate:
				continue
			case <-time.After(time.Until(until)):
				return nil, nil
			case <-e.ctx.Done():
				return nil, nil
			}
		}
		path, ok := p.sockets[port]
		if !ok {
			return nil, nil
		}
		uc, err := dialer.DialContext(e.ctx, "unix", path)
		if err == nil {
			_ = uc.SetWriteDeadline(time.Now().Add(min(edgeWriteTimeout, time.Until(until))))
			stop := context.AfterFunc(e.ctx, func() { _ = uc.Close() })
			n, err := uc.Write(header)
			stopped := stop()
			e.mu.Lock()
			current := !e.held && e.active == p
			e.mu.Unlock()
			if err == nil && n == len(header) && stopped && current && e.ctx.Err() == nil && time.Now().Before(until) {
				_ = uc.SetWriteDeadline(time.Time{})
				return p, uc
			}
			_ = uc.Close()
			if !current {
				continue
			}
		}
		select {
		case <-time.After(min(50*time.Millisecond, time.Until(until))):
		case <-e.ctx.Done():
			return nil, nil
		}
	}
	return nil, nil
}

func addrPort(a net.Addr) netip.AddrPort {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.AddrPort()
	}
	return netip.AddrPort{}
}

func (e *edge) holdLocked() {
	if !e.held {
		e.gate, e.held = make(chan struct{}), true
	}
}

// hold makes new connections wait (a switch, a slot that died).
func (e *edge) hold() {
	e.mu.Lock()
	e.holdLocked()
	e.mu.Unlock()
}

func (e *edge) setActive(p *proc) {
	e.mu.Lock()
	e.active = p
	if p == nil {
		e.holdLocked()
	} else {
		e.served = p.name
		e.unholdLocked()
	}
	e.mu.Unlock()
}

func (e *edge) unholdLocked() {
	if e.held && e.active != nil {
		close(e.gate)
		e.held = false
	}
}

func (e *edge) current() *proc {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.active
}
