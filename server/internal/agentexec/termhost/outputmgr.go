package termhost

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"net"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// FrameEvent is the outbound terminal frame event name.
const FrameEvent = "terminal.frame"

// OutputOpenKind is the local socket route kind for the read-only output stream.
const OutputOpenKind = "terminal.output.open"

// WatchFor negotiates a streaming watch on the current transport. Only such a watch may carry local output.
func (m *Manager) WatchFor(ctx context.Context, watchID devicewire.TerminalOutputWatchID) *OutputWatch {
	if !devicewire.ValidTerminalOutputSecret(string(watchID)) || !m.d.HasPeer() {
		return nil
	}
	epoch, live := m.d.TransportEpoch()
	conn := m.d.ConnContext(ctx)
	if !live || m.d.MachineID() == "" || conn.Err() != nil {
		return nil
	}
	return NewOutputWatch(watchID, m.d.MachineID(), conn, epoch)
}

// ReserveOutput reserves a local socket nonce after validating the transport and a live watch.
func (m *Manager) ReserveOutput(ctx context.Context, nonce string) *OutputViewer {
	if !devicewire.ValidTerminalOutputSecret(nonce) || !m.d.HasPeer() {
		return nil
	}
	epoch, live := m.d.TransportEpoch()
	machineID := m.d.MachineID()
	if !live || ctx.Err() != nil || m.d.OutputPaused() {
		return nil
	}
	if !m.d.AnyLiveOutput(machineID, epoch) {
		return nil
	}
	m.out.mu.Lock()
	defer m.out.mu.Unlock()
	return m.out.ReserveLocked(ctx, nonce, machineID, epoch)
}

// RevokeLostOutput drops viewers whose transport epoch no longer matches the live peer.
func (m *Manager) RevokeLostOutput() {
	epoch, live := m.d.TransportEpoch()
	m.out.RevokeStale(live, epoch)
}

// OutputRPC handles the grant/update RPC and reports whether the lease is admitted.
func (m *Manager) OutputRPC(ctx context.Context, method string, raw json.RawMessage) (devicewire.TerminalOutputGranted, error) {
	var update devicewire.TerminalOutputLeaseUpdate
	var grant bool
	if method == devicewire.MethodTerminalOutputGrant {
		var p devicewire.TerminalOutputGrant
		if err := json.Unmarshal(raw, &p); err != nil {
			return devicewire.TerminalOutputGranted{}, err
		}
		update = devicewire.TerminalOutputLeaseUpdate{MachineID: p.MachineID, SessionID: p.SessionID, WatchID: p.WatchID,
			Nonce: p.Nonce, Proof: p.Proof}
		grant = true
	} else if err := json.Unmarshal(raw, &update); err != nil {
		return devicewire.TerminalOutputGranted{}, err
	}
	return devicewire.TerminalOutputGranted{Admitted: m.ApplyOutput(ctx, update, grant)}, nil
}

// ApplyOutput validates a grant/revoke update against the watch, transport and reservation, then admits or renews it.
func (m *Manager) ApplyOutput(ctx context.Context, u devicewire.TerminalOutputLeaseUpdate, grant bool) bool {
	if !devicewire.ValidTerminalOutputSecret(u.Nonce) || !devicewire.ValidTerminalOutputSecret(u.Proof) || !m.d.HasPeer() {
		return false
	}
	machineID := u.MachineID.String()
	s := m.d.TermStreamOf(u.SessionID.String())
	if s == nil || s.Output() == nil || s.Output().Conn() != m.d.ConnContext(ctx) ||
		s.Output().ID() != u.WatchID || s.Output().MachineID() != machineID || m.d.MachineID() != machineID {
		return false
	}
	o := m.out
	o.mu.Lock()
	defer o.mu.Unlock()
	epoch, live := m.d.TransportEpoch()
	if !live || !s.Output().Live(m.d.MachineID(), epoch) || m.d.OutputPaused() || ctx.Err() != nil {
		return false
	}
	v := o.viewers[u.Nonce]
	if v == nil || v.epoch != epoch || v.machineID != machineID || !o.ActiveLocked(v) {
		return false
	}
	switch {
	case grant:
		if v.watch != nil {
			return false
		}
		v.watch, v.proof = s.Output(), u.Proof
		close(v.ready)
	case v.watch != nil:
		if v.watch != s.Output() || subtle.ConstantTimeCompare([]byte(v.proof), []byte(u.Proof)) != 1 {
			return false
		}
	case !u.Revoke:
		return false
	}
	if u.Revoke {
		o.RemoveLocked(v)
		return true
	}
	v.deadline = time.Now().Add(devicewire.TerminalOutputLease)
	v.timer.Reset(devicewire.TerminalOutputLease)
	return true
}

func (m *Manager) canWrite(v *OutputViewer) bool {
	epoch, live := m.d.TransportEpoch()
	return m.out.CanWrite(v, live, epoch)
}

// CanWriteViewer reports whether a viewer is still active on the live transport (node test/entry wrapper).
func (m *Manager) CanWriteViewer(v *OutputViewer) bool { return m.canWrite(v) }

// outputOpenReply is the socket handshake payload. It is unexported (only JSON) so it adds no exported record.
type outputOpenReply struct {
	Pending   bool   `json:"pending,omitempty"`
	Proof     string `json:"proof,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	LeaseMS   int64  `json:"lease_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

// RefuseOutput writes the unavailable handshake and closes the socket.
func RefuseOutput(c net.Conn) {
	_ = c.SetWriteDeadline(time.Now().Add(time.Second))
	_ = json.NewEncoder(c).Encode(outputOpenReply{Error: "terminal_output_unavailable"})
}

// ServeOutput runs one local read-only output socket: reserve a nonce, wait for the grant, then stream frames.
func (m *Manager) ServeOutput(ctx context.Context, c net.Conn, input json.RawMessage) {
	var req struct {
		Nonce string `json:"nonce"`
	}
	check, cancelCheck := context.WithTimeout(ctx, devicewire.TerminalOutputLease)
	defer cancelCheck()
	out := json.NewEncoder(c)
	var v *OutputViewer
	if len(input) <= 256 && json.Unmarshal(input, &req) == nil && devicewire.ValidTerminalOutputSecret(req.Nonce) &&
		m.d.AwaitStateLoaded(check) == nil && !m.d.GuestCaller(c) && !m.d.ClosedRuntimeWorkerCaller(c) {
		v = m.ReserveOutput(ctx, req.Nonce)
	}
	if v == nil {
		RefuseOutput(c)
		return
	}
	defer m.out.Remove(v)
	// Interrupt a blocked write as soon as a lease stops or the caller sends an extra byte, including while the
	// initial response is being written.
	stopClose := context.AfterFunc(v.ctx, func() { _ = c.Close() })
	defer stopClose()
	if out.Encode(outputOpenReply{Pending: true}) != nil {
		return
	}
	select {
	case <-v.ready:
	case <-v.ctx.Done():
		return
	}
	if !m.canWrite(v) || out.Encode(outputOpenReply{
		Proof: v.proof, MachineID: v.machineID, LeaseMS: devicewire.TerminalOutputLease.Milliseconds(),
	}) != nil {
		return
	}
	for {
		select {
		case <-v.ctx.Done():
			return
		case frame := <-v.frames:
			if !m.canWrite(v) {
				return
			}
			written, err := c.Write(frame)
			if err != nil || written != len(frame) {
				return
			}
			m.out.Wrote(v, written)
		}
	}
}

// ScrubRPCLine leaves terminal frame lines (already scrubbed) untouched and runs the normal transport scrubber on
// every other outbound RPC or event.
func (m *Manager) ScrubRPCLine(line []byte) []byte {
	framePrefix := `{"event":"` + FrameEvent + `","params":`
	if bytes.HasPrefix(line, []byte(framePrefix)) {
		return line
	}
	return m.d.ScrubFilter(line)
}
