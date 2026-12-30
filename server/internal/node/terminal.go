package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Terminal streams, their frames, fits and local output sockets are termhost's: Node.terms holds them with their own
// lock, and a termhost.Manager runs them over this connection. This file is the RPC and socket entry.

// termLease is mutable so tests can shorten the hold; a stream keeps the one it was started with.
var termLease = termhost.Lease

type termStream = termhost.Stream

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
func (n *Node) terminalWatchWithOutput(ctx context.Context, id string, ctl *termControl, pace devicewire.TerminalPace, output *termhost.OutputWatch) (map[string]any, error) {
	if n.isAssistantSession(id) {
		return nil, fmt.Errorf("session %s has no terminal", id)
	}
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

// onTerminalEvent forwards a phone-driven terminal event to the Manager.
func (n *Node) onTerminalEvent(event string, params json.RawMessage) {
	n.termManager().OnEvent(event, params)
}

// mapTerminalError translates domain/host errors into the hub's RPC error vocabulary.
func mapTerminalError(err error) error {
	if errors.Is(err, host.ErrAttachBusy) {
		return &rpc.Error{Code: "attach_busy", Message: err.Error()}
	}
	if errors.Is(err, host.ErrUnsupported) {
		return termhost.ErrNoStream
	}
	return err
}

// termManager runs this connection's terminals.
func (n *Node) termManager() *termhost.Manager {
	return termhost.NewManager(&n.terms, termhost.NewLink(n.peer, n.hosts, n.handoffs().scrub, n.dir, termLease), streamSite{n})
}

// streamSite is what the terminals ask this computer while they stream (termhost.Site).
type streamSite struct{ n *Node }

func (s streamSite) Pane(ctx context.Context, id string) (string, error) {
	return s.n.terminalPane(ctx, id)
}
func (streamSite) OrcaFitter() host.Fitter           { return newOrcaHost(orcahost.NewRuntime()) }
func (s streamSite) OutputPaused() bool              { return s.n.reload.terminalOutputPaused() }
func (s streamSite) Logf(format string, args ...any) { s.n.logf(format, args...) }

// terminalOutputWatch negotiates local output for a watch on this connection; nil without it.
func (n *Node) terminalOutputWatch(ctx context.Context, watchID devicewire.TerminalOutputWatchID) *termhost.OutputWatch {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.termManager().WatchFor(ctx, n.machineID, watchID)
}

// terminalOutputRPC admits, renews or revokes a local reader. n.mu keeps the machine id as it is until the answer:
// a new one revokes every reader under the same lock (node.configure).
func (n *Node) terminalOutputRPC(ctx context.Context, method string, raw json.RawMessage) (devicewire.TerminalOutputGranted, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.termManager().OutputRPC(ctx, n.machineID, method, raw)
}

// serveTerminalOutput runs one local read-only output socket. A guest's process or a closed worker's gets none.
func (n *Node) serveTerminalOutput(ctx context.Context, c net.Conn, input json.RawMessage) {
	check, cancel := context.WithTimeout(ctx, devicewire.TerminalOutputLease)
	defer cancel()
	nonce, ok := termhost.OutputNonce(input)
	if !ok || n.awaitStateLoaded(check) != nil || n.guestCaller(c) || n.closedRuntimeWorkerCaller(c) {
		termhost.RefuseOutput(c)
		return
	}
	n.mu.Lock()
	viewer := n.termManager().ReserveOutput(ctx, n.machineID, nonce)
	n.mu.Unlock()
	n.termManager().ServeOutput(c, viewer)
}

// scrubRPCLine runs the transport scrubber on every outbound RPC or event but a terminal frame, which is scrubbed.
func (n *Node) scrubRPCLine(line []byte) []byte {
	if termhost.IsFrameLine(line) {
		return line
	}
	return n.handoffs().scrub.Filter(line)
}
