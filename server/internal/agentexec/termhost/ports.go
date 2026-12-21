package termhost

import (
	"context"
	"net"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// Deps is the narrow control-inversion port the terminal Manager needs from the node kernel. The node implements it
// with an unexported adapter; this package never imports internal/node. Every method is a capability the moved
// orchestration needs; the node owns the big Node lock, the transport peer, the host registry and the transcript /
// screen collaborators, and exposes only these typed operations.
type Deps interface {
	// Identity and logging.
	MachineID() string
	Dir() string
	Logf(format string, args ...any)
	// LeaseDuration is the controlled-stream hold time; the node keeps it as a mutable package var so tests shorten it.
	LeaseDuration() time.Duration

	// Transport. ConnContext binds a derived context to the RPC connection lifetime; TransportEpoch reports the
	// resumable peer's current epoch; HasPeer reports a live hub peer.
	ConnContext(ctx context.Context) context.Context
	TransportEpoch() (epoch uint64, live bool)
	HasPeer() bool
	NotifyTerminalFrame(raw []byte)
	NotifyTerminalEnd(id, why string, control, taken, takenBack bool)

	// Host discovery and capability resolution.
	HostsAll() []host.Host
	FitterForKind(kind string) host.Fitter
	TerminalPane(ctx context.Context, id string) (string, error)
	StreamerAt(pane string) (host.Streamer, host.PaneRef, error)
	ControllerAt(pane string) (host.Controller, host.PaneRef, error)
	FitterAt(pane string) (host.Fitter, host.PaneRef, error)

	// Session facts.
	IsAssistantSession(id string) bool

	// Connection-scoped stream registry (the node owns the map and its big lock).
	TermStreamOf(id string) *Stream
	SetTermStream(id string, s *Stream)
	RemoveTermStreamIfCurrent(id string, s *Stream) bool
	StopTermStream(s *Stream)

	// Local output sockets.
	OutputHub() *OutputHub
	AnyLiveOutput(machineID string, epoch uint64) bool
	OutputPaused() bool
	AwaitStateLoaded(ctx context.Context) error
	GuestCaller(c net.Conn) bool
	ClosedRuntimeWorkerCaller(c net.Conn) bool

	// Secret scrubbing before a frame is shared.
	ScrubB64(data string) string
	ScrubFilter(raw []byte) []byte
	Marshal(v any) ([]byte, error)
}

// ControlRequest is the phone's desired terminal grid and takeover/fit flags. It carries no exported fields so the
// package adds no exported-record shape; the node maps its wire DTO into it.
type ControlRequest struct {
	cols     int
	rows     int
	takeover bool
	fit      bool
}

// NewControlRequest builds a control request.
func NewControlRequest(cols, rows int, takeover, fit bool) ControlRequest {
	return ControlRequest{cols: cols, rows: rows, takeover: takeover, fit: fit}
}

// Cols is the requested columns.
func (c ControlRequest) Cols() int { return c.cols }

// Rows is the requested rows.
func (c ControlRequest) Rows() int { return c.rows }

// Takeover reports whether an attached slot may be taken.
func (c ControlRequest) Takeover() bool { return c.takeover }

// Fit reports whether the terminal may be driven by fitting its screen.
func (c ControlRequest) Fit() bool { return c.fit }

// WatchOutcome is the result of starting a watch/control/fit. Its fields are unexported.
type WatchOutcome struct {
	cols        int
	rows        int
	control     bool
	fitted      bool
	localOutput bool
}

// Cols is the streamed grid width.
func (o WatchOutcome) Cols() int { return o.cols }

// Rows is the streamed grid height.
func (o WatchOutcome) Rows() int { return o.rows }

// Control reports whether the phone drives the terminal.
func (o WatchOutcome) Control() bool { return o.control }

// Fitted reports whether the drive is a screen-fit rather than a frame stream.
func (o WatchOutcome) Fitted() bool { return o.fitted }

// LocalOutput reports whether a local output watch is attached.
func (o WatchOutcome) LocalOutput() bool { return o.localOutput }
