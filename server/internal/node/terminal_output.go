package node

import (
	"context"
	"encoding/json"
	"net"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// Output-watch registry, grant validation and socket serve loop moved to
// agentexec/termhost (output.go, outputmgr.go). This file keeps the node RPC/socket
// entry points and the wire reply type the local socket test decodes into.

// terminalOutputOpenReply is the socket handshake payload; its JSON shape is owned by termhost.outputOpenReply.
type terminalOutputOpenReply struct {
	Pending   bool   `json:"pending,omitempty"`
	Proof     string `json:"proof,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	LeaseMS   int64  `json:"lease_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (n *Node) terminalOutputWatch(ctx context.Context, watchID devicewire.TerminalOutputWatchID) *localTermWatch {
	return n.termManager().WatchFor(ctx, watchID)
}

func (n *Node) reserveTerminalOutput(ctx context.Context, nonce string) *localTermViewer {
	return n.termManager().ReserveOutput(ctx, nonce)
}

func (n *Node) terminalOutputRPC(ctx context.Context, method string, raw json.RawMessage) (devicewire.TerminalOutputGranted, error) {
	return n.termManager().OutputRPC(ctx, method, raw)
}

func (n *Node) applyTerminalOutput(ctx context.Context, u devicewire.TerminalOutputLeaseUpdate, grant bool) bool {
	return n.termManager().ApplyOutput(ctx, u, grant)
}

func (n *Node) offerTerminalOutput(watch *localTermWatch, frame []byte) {
	epoch, live := n.peer.TransportEpoch()
	n.termOutput.Offer(watch, frame, live, epoch)
}

func (n *Node) canWriteTerminalOutput(v *localTermViewer) bool {
	return n.termManager().CanWriteViewer(v)
}

func (n *Node) revokeLostTerminalOutput() { n.termManager().RevokeLostOutput() }

func refuseTerminalOutput(c net.Conn) { termhost.RefuseOutput(c) }

func (n *Node) serveTerminalOutput(ctx context.Context, c net.Conn, input json.RawMessage) {
	n.termManager().ServeOutput(ctx, c, input)
}

// scrubRPCLine leaves terminal frame lines (already scrubbed) untouched and runs the normal transport scrubber on
// every other outbound RPC or event.
func (n *Node) scrubRPCLine(line []byte) []byte {
	return n.termManager().ScrubRPCLine(line)
}
