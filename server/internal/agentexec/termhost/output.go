package termhost

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

const (
	OutputFrameMax  = 256 << 10
	OutputQueueMax  = 1 << 20
	OutputQueueSize = 64
	OutputViewerMax = 64
	OutputNonceMax  = 16 << 10
)

// OutputWatch is a negotiated streaming watch on the current Manager transport. Only such a watch may carry local
// output. All fields are unexported; cross-package callers use the accessors/Live method.
type OutputWatch struct {
	id        devicewire.TerminalOutputWatchID
	machineID string
	conn      context.Context
	epoch     uint64
	revoked   bool // guarded by OutputHub.mu
}

// NewOutputWatch builds a watch record.
func NewOutputWatch(id devicewire.TerminalOutputWatchID, machineID string, conn context.Context, epoch uint64) *OutputWatch {
	return &OutputWatch{id: id, machineID: machineID, conn: conn, epoch: epoch}
}

// ID is the watch identifier.
func (w *OutputWatch) ID() devicewire.TerminalOutputWatchID { return w.id }

// MachineID is the machine the watch belongs to.
func (w *OutputWatch) MachineID() string { return w.machineID }

// Epoch is the transport epoch the watch was negotiated on.
func (w *OutputWatch) Epoch() uint64 { return w.epoch }

// Conn is the watch's connection context.
func (w *OutputWatch) Conn() context.Context { return w.conn }

// Live reports whether the watch is still current for this machine and transport epoch and its connection is alive.
func (w *OutputWatch) Live(machineID string, epoch uint64) bool {
	return w != nil && !w.revoked && w.machineID == machineID && w.epoch == epoch && w.conn.Err() == nil
}

// OutputViewer is one local socket reservation. Mutable fields are guarded by OutputHub.mu. Proof and watch are set
// once on admission and published to the reader by closing ready.
type OutputViewer struct {
	nonce     string
	machineID string
	epoch     uint64
	ctx       context.Context
	cancel    context.CancelFunc
	ready     chan struct{}
	frames    chan []byte
	watch     *OutputWatch
	proof     string
	deadline  time.Time
	timer     *time.Timer
	queued    int
	size      int
}

// Ready is closed once the grant is attached.
func (v *OutputViewer) Ready() <-chan struct{} { return v.ready }

// Frames is the queued frame channel the socket writer reads.
func (v *OutputViewer) Frames() <-chan []byte { return v.frames }

// Proof is the admitted grant proof.
func (v *OutputViewer) Proof() string { return v.proof }

// MachineID is the reservation's machine.
func (v *OutputViewer) MachineID() string { return v.machineID }

// Epoch is the reservation's transport epoch.
func (v *OutputViewer) Epoch() uint64 { return v.epoch }

// Nonce is the reservation nonce.
func (v *OutputViewer) Nonce() string { return v.nonce }

// OutputHub keeps the local read-only sockets attached to Hub watches.
type OutputHub struct {
	mu      sync.Mutex
	viewers map[string]*OutputViewer
	// Keep reservations for the lifetime of the Node connection. A delayed grant must never attach to a different
	// socket that reused its nonce.
	used map[string]struct{}
}

// NewOutputHub returns an empty hub.
func NewOutputHub() *OutputHub { return &OutputHub{} }

// ReserveLocked creates a viewer for a nonce after the caller validated the watch and transport.
func (o *OutputHub) ReserveLocked(ctx context.Context, nonce, machineID string, epoch uint64) *OutputViewer {
	if _, used := o.used[nonce]; used || len(o.used) >= OutputNonceMax || len(o.viewers) >= OutputViewerMax {
		return nil
	}
	if o.used == nil {
		o.used = make(map[string]struct{})
		o.viewers = make(map[string]*OutputViewer)
	}
	o.used[nonce] = struct{}{}
	ctx, cancel := context.WithCancel(ctx)
	v := &OutputViewer{nonce: nonce, machineID: machineID, epoch: epoch, ctx: ctx, cancel: cancel,
		ready: make(chan struct{}), frames: make(chan []byte, OutputQueueSize)}
	o.viewers[nonce] = v
	v.deadline = time.Now().Add(devicewire.TerminalOutputLease)
	v.timer = time.AfterFunc(devicewire.TerminalOutputLease, func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if !time.Now().Before(v.deadline) {
			o.RemoveLocked(v)
		}
	})
	return v
}

// RemoveLocked drops a viewer and stops its timer and context.
func (o *OutputHub) RemoveLocked(v *OutputViewer) {
	if o.viewers[v.nonce] == v {
		delete(o.viewers, v.nonce)
		v.timer.Stop()
		v.cancel()
	}
}

// Remove drops a viewer.
func (o *OutputHub) Remove(v *OutputViewer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.RemoveLocked(v)
}

// RevokeWatch revokes every viewer attached to a watch.
func (o *OutputHub) RevokeWatch(watch *OutputWatch) {
	if watch == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	watch.revoked = true
	for _, v := range o.viewers {
		if v.watch == watch {
			o.RemoveLocked(v)
		}
	}
}

// RevokeAll drops every viewer.
func (o *OutputHub) RevokeAll() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, v := range o.viewers {
		o.RemoveLocked(v)
	}
}

// RevokeStale drops viewers whose transport epoch no longer matches the live peer.
func (o *OutputHub) RevokeStale(live bool, epoch uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, v := range o.viewers {
		if !live || v.epoch != epoch {
			o.RemoveLocked(v)
		}
	}
}

// ActiveLocked reports whether the viewer is still admitted and within its lease, removing it otherwise.
func (o *OutputHub) ActiveLocked(v *OutputViewer) bool {
	if o.viewers[v.nonce] != v {
		return false
	}
	if v.ctx.Err() != nil || !time.Now().Before(v.deadline) {
		o.RemoveLocked(v)
		return false
	}
	return true
}

// Viewer returns the reservation for a nonce.
func (o *OutputHub) Viewer(nonce string) *OutputViewer {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.viewers[nonce]
}

// AttachGrant binds a grant to a viewer and publishes readiness.
func (o *OutputHub) AttachGrant(v *OutputViewer, watch *OutputWatch, proof string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.viewers[v.nonce] != v || v.watch != nil {
		return false
	}
	v.watch, v.proof = watch, proof
	close(v.ready)
	return true
}

// Renew extends a viewer's lease after a valid grant/revoke update.
func (o *OutputHub) Renew(v *OutputViewer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	v.deadline = time.Now().Add(devicewire.TerminalOutputLease)
	v.timer.Reset(devicewire.TerminalOutputLease)
}

// Offer passes the same serialized frame to every admitted socket on the watch. The queue charges the in-flight
// write too and never waits for a reader; an overflow or stale transport drops the viewer.
func (o *OutputHub) Offer(watch *OutputWatch, frame []byte, live bool, epoch uint64) {
	if watch == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.viewers) == 0 {
		return
	}
	for _, v := range o.viewers {
		if v.watch != watch || !o.ActiveLocked(v) {
			continue
		}
		if !live || epoch != v.epoch || len(frame) > OutputFrameMax ||
			v.queued == OutputQueueSize || v.size+len(frame) > OutputQueueMax {
			o.RemoveLocked(v)
			continue
		}
		select {
		case v.frames <- frame:
			v.queued++ // includes the frame the writer is writing
			v.size += len(frame)
		default:
			o.RemoveLocked(v)
		}
	}
}

// CanWrite reports whether a viewer is still active on the live transport.
func (o *OutputHub) CanWrite(v *OutputViewer, live bool, epoch uint64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return live && epoch == v.epoch && o.ActiveLocked(v)
}

// Wrote accounts for a frame the socket writer finished.
func (o *OutputHub) Wrote(v *OutputViewer, size int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	v.queued--
	v.size -= size
}
