package termhost

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref/scrub"
)

// endEvent tells the hub that a stream ended on this side.
const endEvent = "terminal.end"

// Site is what only the computer around the terminals can say while one streams.
type Site interface {
	// Pane is the pane a terminal call is about: a "pane:" address, a session's pane, or the shell its agent left.
	Pane(ctx context.Context, id string) (string, error)
	// OrcaFitter gives back a fit an earlier run left on Orca when Orca is not an engine of this node now.
	OrcaFitter() host.Fitter
	// OutputPaused reports that a reload froze admission: no new local reader gets in.
	OutputPaused() bool
	Logf(format string, args ...any)
}

// Link is the node connection terminals stream over: its peer (nil without a hub), the engines it drives, what hides
// secrets in frames, the node directory and how long a control is held without a word from the hub.
type Link struct {
	peer  *rpc.Peer
	hosts *host.Registry
	scrub *scrub.SecretScrubber
	dir   string
	lease time.Duration
}

// NewLink builds the connection's values.
func NewLink(peer *rpc.Peer, hosts *host.Registry, hide *scrub.SecretScrubber, dir string, lease time.Duration) Link {
	return Link{peer: peer, hosts: hosts, scrub: hide, dir: dir, lease: lease}
}

// epoch is the transport's current epoch, and whether it is live.
func (l Link) epoch() (uint64, bool) {
	if l.peer == nil {
		return 0, false
	}
	return l.peer.TransportEpoch()
}

// ended tells the hub a control or fit ended here, and how.
func (l Link) ended(id, why string, taken, takenBack bool) {
	if l.peer == nil {
		return
	}
	_ = l.peer.Notify(endEvent, endedStream{SessionID: id, Error: why, Control: new(true), Taken: new(taken), TakenBack: takenBack})
}

// endedStream is endEvent's payload. Control and Taken are left out where the stream's end says nothing of them.
type endedStream struct {
	Control   *bool  `json:"control,omitempty"`
	Error     string `json:"error"`
	SessionID string `json:"session_id"`
	Taken     *bool  `json:"taken,omitempty"`
	TakenBack bool   `json:"taken_back,omitempty"`
}

// capability is the pane's host as C, with the pane's ref.
func capability[C any](l Link, pane string) (C, host.PaneRef, error) {
	var none C
	h, ref := l.hosts.Pane(pane)
	if h == nil {
		return none, ref, fmt.Errorf("no %s host on this machine", ref.Kind)
	}
	c, ok := h.(C)
	if !ok {
		return none, ref, fmt.Errorf("%w: %s cannot do this", host.ErrUnsupported, h.Kind())
	}
	return c, ref, nil
}
