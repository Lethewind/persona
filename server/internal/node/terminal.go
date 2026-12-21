package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Terminal watch/control/frame-gate/fit/output orchestration moved to
// internal/agentexec/termhost (W9-C1). Node keeps the connection-scoped stream
// registry (n.terms), the output hub field and wire DTO/RPC shims; the Manager
// runs the state machines behind termhost.Deps. These aliases keep names/tests.

const (
	termReplayLimit = termhost.ReplayLimit
	maxPacingGap    = termhost.MaxPacingGap
	gateBudget      = termhost.GateBudget
	termSizeEvery   = termhost.SizeEvery
	termGiveUp      = termhost.GiveUp

	terminalFrameEvent = termhost.FrameEvent
	terminalOutputOpen = termhost.OutputOpenKind
)

// termLease is mutable so tests can shorten the hold. The Manager reads it through Deps at stream construction.
var termLease = termhost.Lease

// errNoTermStream is the node-facing unsupported error; the Manager returns termhost.ErrNoStream.
var errNoTermStream = termhost.ErrNoStream

type (
	termStream      = termhost.Stream
	termSize        = termhost.Size
	frameGate       = termhost.FrameGate
	localTermOutput = termhost.OutputHub
	localTermWatch  = termhost.OutputWatch
	localTermViewer = termhost.OutputViewer
	fitBook         = termhost.FitBook
)

// termControl is the hub wire payload for terminal.watch control. It stays a node DTO.
type termControl struct {
	Cols     int  `json:"cols"`
	Rows     int  `json:"rows"`
	Takeover bool `json:"takeover"`
	Fit      bool `json:"fit"`
}

// terminalWatch starts streaming a session's terminal, or starts it over when it already streams.
func (n *Node) terminalWatch(ctx context.Context, id string, ctl *termControl, hint ...devicewire.TerminalPace) (map[string]any, error) {
	var pace devicewire.TerminalPace
	if len(hint) != 0 {
		pace = hint[0]
	}
	return n.terminalWatchWithOutput(ctx, id, ctl, pace, nil)
}

// terminalWatchWithOutput is the RPC boundary: map the wire DTO to the domain request and the typed outcome back to
// the hub's JSON reply.
func (n *Node) terminalWatchWithOutput(ctx context.Context, id string, ctl *termControl, pace devicewire.TerminalPace, output *localTermWatch) (map[string]any, error) {
	var req *termhost.ControlRequest
	if ctl != nil {
		r := termhost.NewControlRequest(ctl.Cols, ctl.Rows, ctl.Takeover, ctl.Fit)
		req = &r
	}
	out, err := n.termManager().WatchWithOutput(ctx, id, req, pace, output)
	if err != nil {
		return nil, mapTerminalError(err)
	}
	reply := map[string]any{
		"cols":    out.Cols(),
		"rows":    out.Rows(),
		"control": out.Control(),
		"pacing":  true,
	}
	if out.Fitted() {
		reply["fitted"] = true
	}
	if out.LocalOutput() {
		reply["local_output"] = true
	}
	return reply, nil
}

// setTermStream makes s the session's stream, stopping the one before it.
func (n *Node) setTermStream(id string, s *termStream) {
	n.mu.Lock()
	if n.terms == nil {
		n.terms = map[string]*termStream{}
	}
	old := n.terms[id]
	if s == nil {
		delete(n.terms, id)
	} else {
		n.terms[id] = s
	}
	n.mu.Unlock()
	if old != nil && old != s {
		n.stopTermStream(old)
	}
}

func (n *Node) stopTermStream(s *termStream) {
	if s == nil {
		return
	}
	n.termOutput.RevokeWatch(s.Output())
	s.CancelFunc()()
}

func (n *Node) terminalUnwatch(id string) { n.setTermStream(id, nil) }

// endFit lets go of a session driven by a fit.
func (n *Node) endFit(id string) {
	s := n.termStreamOf(id)
	if s != nil && s.IsFit() {
		n.setTermStream(id, nil)
	}
}

func (n *Node) termStreamOf(id string) *termStream {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.terms[id]
}

// canObserve reports whether any host can stream a terminal.
func (n *Node) canObserve() bool { return n.termManager().CanObserve() }

// canFit reports whether some host could fit a terminal it cannot stream.
func (n *Node) canFit() bool { return n.termManager().CanFit() }

// onTerminalEvent forwards a phone-driven terminal event to the Manager.
func (n *Node) onTerminalEvent(event string, params json.RawMessage) {
	n.termManager().OnEvent(event, params)
}

// terminalLoop is the observe-epoch retry loop, kept as a node shim for white-box lifecycle tests.
func (n *Node) terminalLoop(ctx context.Context, id string, s *termStream) {
	n.termManager().Loop(ctx, id, s)
}

// controlLoop is the held-control lease loop, kept as a node shim for race/lifecycle tests.
func (n *Node) controlLoop(ctx context.Context, id string, s *termStream, gate *frameGate) {
	n.termManager().ControlLoop(ctx, id, s, gate)
}

// terminalControl starts one phone-driven control at the given size. It returns the raw host error so callers and
// tests see the same cause; the RPC watch boundary maps attach_busy/unsupported via mapTerminalError.
func (n *Node) terminalControl(ctx context.Context, id string, ctlr host.Controller, pane host.PaneRef, p termControl, gap time.Duration, local ...*localTermWatch) (map[string]any, error) {
	var output *localTermWatch
	if len(local) != 0 {
		output = local[0]
	}
	req := termhost.NewControlRequest(p.Cols, p.Rows, p.Takeover, p.Fit)
	out, err := n.termManager().Control(ctx, id, ctlr, pane, req, gap, output)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"cols":    out.Cols(),
		"rows":    out.Rows(),
		"control": true,
		"pacing":  true,
	}, nil
}

// mapTerminalError translates domain/host errors into the hub's RPC error vocabulary.
func mapTerminalError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, host.ErrAttachBusy) {
		return &rpc.Error{Code: "attach_busy", Message: err.Error()}
	}
	if errors.Is(err, host.ErrUnsupported) || errors.Is(err, termhost.ErrNoStream) {
		return errNoTermStream
	}
	return err
}

// termDeps adapts the Node kernel to termhost.Deps. The terminal Manager is stateless beyond its Deps and the hub
// pointer, so one is built per call; the connection-scoped maps and locks stay on Node.
type termDeps struct{ n *Node }

// termManager returns the terminal orchestration Manager bound to this Node.
func (n *Node) termManager() *termhost.Manager { return termhost.NewManager(termDeps{n: n}) }

func (d termDeps) MachineID() string            { return d.n.machineID }
func (d termDeps) Dir() string                  { return d.n.dir }
func (d termDeps) LeaseDuration() time.Duration { return termLease }
func (d termDeps) Logf(format string, args ...any) {
	d.n.logf(format, args...)
}

func (d termDeps) ConnContext(ctx context.Context) context.Context { return rpc.ConnContext(ctx) }

func (d termDeps) TransportEpoch() (uint64, bool) {
	if d.n.peer == nil {
		return 0, false
	}
	return d.n.peer.TransportEpoch()
}

func (d termDeps) HasPeer() bool { return d.n.peer != nil }

func (d termDeps) NotifyTerminalFrame(raw []byte) {
	if d.n.peer != nil {
		_ = d.n.peer.Notify(terminalFrameEvent, rpc.Marshaled(raw))
	}
}

func (d termDeps) NotifyTerminalEnd(id, why string, control, taken, takenBack bool) {
	if d.n.peer == nil {
		return
	}
	payload := map[string]any{"session_id": id, "error": why}
	if control {
		payload["control"] = true
		payload["taken"] = taken
		if takenBack {
			payload["taken_back"] = true
		}
	}
	_ = d.n.peer.Notify("terminal.end", payload)
}

func (d termDeps) HostsAll() []host.Host { return d.n.hosts.All() }

func (d termDeps) FitterForKind(kind string) host.Fitter {
	if h := d.n.hosts.Get(kind); h != nil {
		if f, ok := h.(host.Fitter); ok {
			return f
		}
	}
	switch kind {
	case host.Orca:
		return newOrcaHost(orcahost.NewRuntime())
	}
	return nil
}

func (d termDeps) TerminalPane(ctx context.Context, id string) (string, error) {
	return d.n.terminalPane(ctx, id)
}

func (d termDeps) StreamerAt(pane string) (host.Streamer, host.PaneRef, error) {
	return paneCap[host.Streamer](d.n, pane)
}

func (d termDeps) ControllerAt(pane string) (host.Controller, host.PaneRef, error) {
	return paneCap[host.Controller](d.n, pane)
}

func (d termDeps) FitterAt(pane string) (host.Fitter, host.PaneRef, error) {
	return paneCap[host.Fitter](d.n, pane)
}

func (d termDeps) IsAssistantSession(id string) bool { return d.n.isAssistantSession(id) }

func (d termDeps) TermStreamOf(id string) *termhost.Stream { return d.n.termStreamOf(id) }

func (d termDeps) SetTermStream(id string, s *termhost.Stream) { d.n.setTermStream(id, s) }

func (d termDeps) RemoveTermStreamIfCurrent(id string, s *termhost.Stream) bool {
	n := d.n
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.terms[id] == s {
		delete(n.terms, id)
		return true
	}
	return false
}

func (d termDeps) StopTermStream(s *termhost.Stream) { d.n.stopTermStream(s) }

func (d termDeps) OutputHub() *termhost.OutputHub { return &d.n.termOutput }

func (d termDeps) AnyLiveOutput(machineID string, epoch uint64) bool {
	n := d.n
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, s := range n.terms {
		if s != nil && s.Output().Live(machineID, epoch) {
			return true
		}
	}
	return false
}

func (d termDeps) OutputPaused() bool { return d.n.reload.terminalOutputPaused() }
func (d termDeps) AwaitStateLoaded(ctx context.Context) error {
	return d.n.awaitStateLoaded(ctx)
}
func (d termDeps) GuestCaller(c net.Conn) bool { return d.n.guestCaller(c) }
func (d termDeps) ClosedRuntimeWorkerCaller(c net.Conn) bool {
	return d.n.closedRuntimeWorkerCaller(c)
}

func (d termDeps) ScrubB64(data string) string   { return d.n.scrubB64(data) }
func (d termDeps) ScrubFilter(raw []byte) []byte { return d.n.handoffs().scrub.Filter(raw) }
func (d termDeps) Marshal(v any) ([]byte, error) { return rpc.Marshal(v) }
