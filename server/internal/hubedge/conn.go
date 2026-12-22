package hubedge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proxyproto"
)

// Slot environment inherited from the edge and cleared before launching children.
const (
	EnvSlot    = "PERSONA_HUB_SLOT"         // the slot's name: a or b
	EnvRole    = "PERSONA_HUB_SLOT_ROLE"    // standby (wait for activate) or active (serve at once)
	EnvSockets = "PERSONA_HUB_SLOT_SOCKETS" // port=path;port=path: where to listen for each of the edge's ports
)

// The slot's ends of the two pipes: fd 3 reads what the edge says, fd 4 writes to it.
const (
	slotReadFD  = 3
	slotWriteFD = 4
)

// RespawnCode requests an immediate restart on the same path after restoring an update.
const RespawnCode = 75

// ErrReleased: the edge told the slot to stop (or went away) before it was activated.
var ErrReleased = errors.New("hubedge: released")

// ErrNoSocket means the edge holds no listener for the requested port.
var ErrNoSocket = errors.New("hubedge: the edge has no socket for this port")

// Slot serves on the sockets assigned by its edge, over inherited pipes or a registered control connection.
type Slot struct {
	Name    string
	Standby bool              // started as a standby: StandbyReady before serving
	sockets map[string]string // port -> socket path

	out      *lineWriter
	closeFn  func() error // external control connection
	activate chan struct{}
	released chan struct{}

	serving      atomic.Bool
	actOnce      sync.Once
	relOnce      sync.Once
	idleMu       sync.Mutex
	idleFn       func() error
	releaseCheck func() error
	switchMu     sync.Mutex
	pending      *switchReceipt // owned until its reply, even if its caller leaves
	drain        drain          // the HTTP servers a release closes first (handover.go)
	arrival      arrival        // the built-in manager's first bus connection (handover.go)
}

// FromEnv is the slot this process is, or nil when the edge did not start it.
func FromEnv() (*Slot, error) {
	name := os.Getenv(EnvSlot)
	if name == "" {
		return nil, nil
	}
	s := &Slot{Name: name, Standby: os.Getenv(EnvRole) == "standby",
		sockets: map[string]string{}, activate: make(chan struct{}), released: make(chan struct{})}
	for kv := range strings.SplitSeq(os.Getenv(EnvSockets), ";") {
		if port, path, ok := strings.Cut(kv, "="); ok && port != "" && path != "" {
			s.sockets[port] = path
		}
	}
	for _, k := range []string{EnvSlot, EnvRole, EnvSockets} {
		_ = os.Unsetenv(k)
	}
	in, out, err := slotPipes()
	if err != nil {
		return nil, err
	}
	s.connect(in, out)
	return s, nil
}

// Register connects an external slot to the edge and adopts its assigned role and sockets.
func Register(ctx context.Context, control, name string, standby bool, version string, build int64) (*Slot, error) {
	if name == "" {
		return nil, errors.New("hubedge: slot name is required")
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	var c net.Conn
	for {
		var err error
		c, err = dialer.DialContext(ctx, "unix", control)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("hubedge: register slot %s on %s: %w", name, control, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	request := Msg{T: MsgRegister, Proto: Proto, Slot: name, Standby: standby, Version: version, Build: build, PID: os.Getpid()}
	if err := (&lineWriter{w: c}).send(request); err != nil {
		stop()
		_ = c.Close()
		return nil, fmt.Errorf("hubedge: send register: %w", err)
	}
	reply, br, err := readFirstControl(c)
	switch {
	case !stop():
		err = ctx.Err()
	case err != nil:
		err = fmt.Errorf("hubedge: read registered reply: %w", err)
	case reply.T != MsgRegistered:
		err = errors.New("hubedge: unexpected register response from edge")
	case !reply.OK:
		err = fmt.Errorf("hubedge: register slot %s refused: %s", name, reply.Reason)
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	_ = c.SetDeadline(time.Time{})
	s := &Slot{Name: reply.Slot, Standby: reply.Standby, sockets: reply.Sockets,
		closeFn: c.Close, activate: make(chan struct{}), released: make(chan struct{})}
	s.connect(io.NopCloser(io.MultiReader(br, c)), c)
	return s, nil
}

// Close ends an externally registered slot's control connection.
func (s *Slot) Close() error {
	if s == nil || s.closeFn == nil {
		return nil
	}
	return s.closeFn()
}

func (s *Slot) connect(in io.ReadCloser, out io.WriteCloser) {
	s.out = &lineWriter{w: out}
	go func() {
		defer in.Close()
		defer out.Close()
		defer s.release()
		scanMsgs(in, s.receive)
	}()
}

func (s *Slot) receive(m Msg) {
	switch m.T {
	case MsgActivate:
		s.actOnce.Do(func() { close(s.activate) })
	case MsgAskIdle:
		go func() {
			reply := Msg{T: MsgIdle, Seq: m.Seq, NativeIdle: true, OK: true}
			if err := s.idleForRelease(); err != nil {
				reply.OK, reply.Reason = false, err.Error()
			}
			s.send(reply)
		}()
	case MsgRelease, MsgSwitchFailed:
		s.switchMu.Lock()
		if m.T == MsgRelease {
			s.release()
		}
		if r := s.pending; r != nil {
			if m.T == MsgSwitchFailed {
				if m.Busy {
					r.err = ErrBusy
					if m.Reason != "" && m.Reason != ErrBusy.Error() {
						r.err = &busyReceipt{message: m.Reason}
					}
				} else {
					r.err = errors.New(m.Reason)
				}
			}
			close(r.done)
			s.pending = nil
		}
		s.switchMu.Unlock()
	}
}

// SetIdle registers the predicate the edge asks right before releasing this slot for an idle-checked switch.
func (s *Slot) SetIdle(fn func() error) {
	s.idleMu.Lock()
	s.idleFn = fn
	s.idleMu.Unlock()
}

// SetReleaseCheck adds a final check to the Edge's request only. A speculative
// RefreshEdge poll must not reserve idle nodes or stop accepting new turns.
func (s *Slot) SetReleaseCheck(fn func() error) {
	s.idleMu.Lock()
	s.releaseCheck = fn
	s.idleMu.Unlock()
}

func (s *Slot) idleForRelease() error {
	if err := s.idleReason(); err != nil {
		return err
	}
	s.idleMu.Lock()
	final := s.releaseCheck
	s.idleMu.Unlock()
	if final == nil {
		return errors.New("release check unavailable")
	}
	return final()
}

type busyReceipt struct{ message string }

func (r *busyReceipt) Error() string { return r.message }
func (r *busyReceipt) Unwrap() error { return ErrBusy }

func (s *Slot) idleReason() error {
	s.idleMu.Lock()
	fn := s.idleFn
	s.idleMu.Unlock()
	if fn == nil {
		return errors.New("session idle check unavailable")
	}
	return fn()
}

func (s *Slot) release() { s.relOnce.Do(func() { close(s.released) }) }

// Released is closed once the edge says stop, or goes away.
func (s *Slot) Released() <-chan struct{} { return s.released }

func (s *Slot) send(m Msg) {
	if err := s.out.send(m); err != nil {
		s.release()
	}
}

// Hello says who this slot is; first thing, before anything can fail.
func (s *Slot) Hello(version string, build int64) {
	s.send(Msg{T: MsgHello, Proto: Proto, NativeIdle: true, Version: version, Build: build, PID: os.Getpid(), Slot: s.Name})
}

// Ready says the slot listens on its sockets: the route may move to it.
func (s *Slot) Ready() {
	s.serving.Store(true)
	s.send(Msg{T: MsgReady})
}

// Serving: Ready was said (the slot may hand over to a new binary; before that it can only exit).
func (s *Slot) Serving() bool { return s.serving.Load() }

// Failed says the slot cannot start, why; it exits right after.
func (s *Slot) Failed(reason string) { s.send(Msg{T: MsgFailed, Reason: reason}) }

// Confirmed says the update this slot is the result of is confirmed: the edge's own check of it ends.
func (s *Slot) Confirmed() { s.send(Msg{T: MsgConfirmed}) }

// RefreshStatus retries only the read on the control socket. Once a refresh is
// sent, only the Edge can say whether the program is safe to try again.
func RefreshStatus(ctx context.Context, control string) (Msg, error) {
	return readRefreshStatus(ctx, control, Status)
}

func readRefreshStatus(ctx context.Context, control string, read func(string) (Msg, error)) (Msg, error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return Msg{}, err
		}
		status, err := read(control)
		if err == nil || attempt == 2 {
			return status, err
		}
		select {
		case <-ctx.Done():
			return Msg{}, ctx.Err()
		case <-time.After(time.Duration(1<<attempt) * 100 * time.Millisecond):
		}
	}
}

// RefreshEdge checks readiness before sending the request. Older Edges spend
// their one attempt for this image even when their own preflight rejects it.
func (s *Slot) RefreshEdge(ctx context.Context, control string, ready func(context.Context) bool) error {
	status, err := RefreshStatus(ctx, control)
	if err != nil {
		return err
	}
	if status.T != MsgStatus || status.Proto != Proto || status.Slot != s.Name || !status.EdgeRefresh || !status.EdgeReplaced || status.ExternalSlots || status.Held || status.PID != os.Getpid() {
		return nil
	}
	if err := s.idleReason(); err != nil {
		return fmt.Errorf("%w: %s", ErrBusy, err)
	}
	if ready == nil || !ready(ctx) {
		return ErrBusy
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.switchRequest(ctx, Msg{T: MsgRefreshEdge})
}

// StandbyReady says a standby slot checked itself, then waits for activate. ErrReleased: told to stop instead.
func (s *Slot) StandbyReady(ctx context.Context) error {
	s.send(Msg{T: MsgStandby})
	select {
	case <-s.activate:
		return nil
	case <-s.released:
		return ErrReleased
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Switch waits for release or the failure receipt for its own request.
func (s *Slot) Switch(ctx context.Context, binary, prev, kind string, expect int64) error {
	return s.switchRequest(ctx, Msg{T: MsgSwitch, Binary: binary, Prev: prev, Kind: kind, Expect: expect})
}

// SwitchIfIdle is Switch with an edge-side idle recheck right before releasing this slot.
// It returns ErrBusy when the slot reports busy after the standby finishes preflight.
func (s *Slot) SwitchIfIdle(ctx context.Context, binary, prev, kind string, expect int64) error {
	return s.switchRequest(ctx, Msg{T: MsgSwitch, Binary: binary, Prev: prev, Kind: kind, Expect: expect, Idle: true})
}

// SwitchControlled holds the Edge's route through the candidate's stopped backup and migration.
func (s *Slot) SwitchControlled(ctx context.Context, binary string, expect int64, idle bool) error {
	return s.switchRequest(ctx, Msg{T: MsgSwitch, Binary: binary, Kind: KindUpdate, Expect: expect, Controlled: true, Idle: idle})
}

// SwitchWithHandover requests a slot switch carrying an optional child-mode hot-handover generation.
func (s *Slot) SwitchWithHandover(ctx context.Context, binary, prev, kind string, expect, handoverGen int64, idle bool) error {
	return s.switchRequest(ctx, Msg{
		T:           MsgSwitch,
		Binary:      binary,
		Prev:        prev,
		Kind:        kind,
		Expect:      expect,
		Idle:        idle,
		HandoverGen: handoverGen,
	})
}

// SwitchRollbackHandover requests an early KindRollback slot switch carrying <gen>:takeback for child-mode handover.
func (s *Slot) SwitchRollbackHandover(ctx context.Context, binary, prev string, expect, handoverGen int64) error {
	return s.switchRequest(ctx, Msg{
		T:                MsgSwitch,
		Binary:           binary,
		Prev:             prev,
		Kind:             KindRollback,
		Expect:           expect,
		HandoverGen:      handoverGen,
		HandoverTakeBack: handoverGen > 0,
	})
}

type switchReceipt struct {
	done chan struct{}
	err  error // published before done closes
}

func (s *Slot) switchRequest(ctx context.Context, m Msg) error {
	for {
		select {
		case <-s.released:
			return ErrReleased
		default:
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		s.switchMu.Lock()
		r := s.pending
		var own *switchReceipt
		if r == nil {
			r = &switchReceipt{done: make(chan struct{})}
			s.pending, own = r, r
		}
		s.switchMu.Unlock()
		if own != nil {
			if err := s.sendSwitch(m); err != nil {
				s.release()
				return fmt.Errorf("hubedge: send switch: %w", err)
			}
		}
		select {
		case <-r.done:
			if own != nil {
				return r.err
			}
		case <-s.released:
			return s.releaseResult(own)
		case <-ctx.Done():
			// A release cancels the slot's context. Prefer its explicit receipt.
			select {
			case <-s.released:
				return s.releaseResult(own)
			default:
				return ctx.Err()
			}
		}
	}
}

func (s *Slot) sendSwitch(m Msg) error {
	s.out.mu.Lock()
	defer s.out.mu.Unlock()
	select {
	case <-s.released:
		return ErrReleased
	default:
		return s.out.writeLocked(m)
	}
}

func (s *Slot) releaseResult(r *switchReceipt) error {
	if r == nil {
		return ErrReleased
	}
	s.switchMu.Lock() // finish dispatching the release before checking its owner's receipt
	defer s.switchMu.Unlock()
	select {
	case <-r.done:
		return r.err // the reply for this request, including a rejection before a later release
	default:
		return errors.New("hubedge: edge connection closed before release")
	}
}

// Listen is the slot's listener for the edge's port at addr (host:port as in hub.json).
func (s *Slot) Listen(addr string) (net.Listener, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("listen %q: %w", addr, err)
	}
	path, ok := s.sockets[port]
	if !ok {
		return nil, fmt.Errorf("listen %q: %w (port %s; restart the hub service after changing its addresses)", addr, ErrNoSocket, port)
	}
	tcp, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		return nil, err
	}
	return ListenSlot(path, tcp)
}

// SlotListener exposes the public TCP addresses from the private socket’s mandatory PROXY header.
type SlotListener struct {
	ln   net.Listener
	addr net.Addr
}

// ListenSlot listens on path (a stale socket file is removed first) for the edge's port addr.
func ListenSlot(path string, addr net.Addr) (*SlotListener, error) {
	ln, err := listenPrivate(path)
	if err != nil {
		return nil, err
	}
	return &SlotListener{ln: ln, addr: addr}, nil
}

// All edge sockets are owner-only and live in the private run directory.
func listenPrivate(path string) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := osproc.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

func (l *SlotListener) Accept() (net.Conn, error) {
	c, err := l.ln.Accept()
	if err != nil {
		return nil, err
	}
	return proxyproto.WrapConn(c, 0), nil
}

func (l *SlotListener) Close() error { return l.ln.Close() }

func (l *SlotListener) Addr() net.Addr { return l.addr }
