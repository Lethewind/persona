package termhost

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"net"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// FrameEvent is the outbound terminal frame event name.
const FrameEvent = "terminal.frame"

// OutputOpenKind is the local socket route kind for the read-only output stream.
const OutputOpenKind = "terminal.output.open"

// WatchFor negotiates a streaming watch on the current transport. Only such a watch may carry local output.
func (m *Manager) WatchFor(ctx context.Context, machineID string, watchID devicewire.TerminalOutputWatchID) *OutputWatch {
	if !devicewire.ValidTerminalOutputSecret(string(watchID)) || m.link.peer == nil {
		return nil
	}
	epoch, live := m.link.epoch()
	conn := rpc.ConnContext(ctx)
	if !live || machineID == "" || conn.Err() != nil {
		return nil
	}
	return newOutputWatch(watchID, machineID, conn, epoch)
}

// ReserveOutput reserves a local socket nonce after validating the transport and a live watch.
func (m *Manager) ReserveOutput(ctx context.Context, machineID, nonce string) *OutputViewer {
	if !devicewire.ValidTerminalOutputSecret(nonce) || m.link.peer == nil {
		return nil
	}
	epoch, live := m.link.epoch()
	if !live || ctx.Err() != nil || m.site.OutputPaused() {
		return nil
	}
	if !m.streams.anyLiveOutput(machineID, epoch) {
		return nil
	}
	m.streams.out.mu.Lock()
	defer m.streams.out.mu.Unlock()
	return m.streams.out.ReserveLocked(ctx, nonce, machineID, epoch)
}

// RevokeLostOutput drops viewers whose transport epoch no longer matches the live peer.
func (m *Manager) RevokeLostOutput() {
	epoch, live := m.link.epoch()
	m.streams.out.RevokeStale(live, epoch)
}

// OutputRPC handles the grant/update RPC and reports whether the lease is admitted.
func (m *Manager) OutputRPC(ctx context.Context, machineID, method string, raw json.RawMessage) (devicewire.TerminalOutputGranted, error) {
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
	return devicewire.TerminalOutputGranted{Admitted: m.applyOutput(ctx, machineID, update, grant)}, nil
}

// applyOutput validates a grant/revoke update against the watch, transport and reservation, then admits or renews it.
func (m *Manager) applyOutput(ctx context.Context, machineID string, u devicewire.TerminalOutputLeaseUpdate, grant bool) bool {
	if !devicewire.ValidTerminalOutputSecret(u.Nonce) || !devicewire.ValidTerminalOutputSecret(u.Proof) || m.link.peer == nil {
		return false
	}
	s := m.streams.Of(u.SessionID.String())
	if s == nil || s.Output() == nil || s.Output().Conn() != rpc.ConnContext(ctx) ||
		s.Output().ID() != u.WatchID || s.Output().MachineID() != machineID || u.MachineID.String() != machineID {
		return false
	}
	o := &m.streams.out
	o.mu.Lock()
	defer o.mu.Unlock()
	epoch, live := m.link.epoch()
	if !live || !s.Output().Live(machineID, epoch) || m.site.OutputPaused() || ctx.Err() != nil {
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
	epoch, live := m.link.epoch()
	return m.streams.out.CanWrite(v, live, epoch)
}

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

// OutputNonce is the nonce a local socket asked with; ok is false for anything that is not one.
func OutputNonce(input json.RawMessage) (nonce string, ok bool) {
	var req struct {
		Nonce string `json:"nonce"`
	}
	if len(input) > 256 || json.Unmarshal(input, &req) != nil {
		return "", false
	}
	return req.Nonce, devicewire.ValidTerminalOutputSecret(req.Nonce)
}

// ServeOutput runs one local read-only output socket on its reservation: wait for the grant, then stream frames. A
// socket that got no reservation is refused.
func (m *Manager) ServeOutput(c net.Conn, v *OutputViewer) {
	if v == nil {
		RefuseOutput(c)
		return
	}
	out := json.NewEncoder(c)
	defer m.streams.out.Remove(v)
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
			m.streams.out.Wrote(v, written)
		}
	}
}

// IsFrameLine reports whether an outbound line is a terminal frame, whose secrets are already hidden.
func IsFrameLine(line []byte) bool {
	return bytes.HasPrefix(line, []byte(`{"event":"`+FrameEvent+`","params":`))
}
