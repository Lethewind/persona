package devices

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Reads of a computer that is being updated (#35788). While the manager sends a machine a new node build (deploy.go,
// deploy_rpc.go), a read the apps make of it waited out its whole deadline (the hub's 30 s) behind the transfer or the
// restart and then failed as a timeout. Through devices.call and devices.read_call (the hub's way in, so the apps'),
// such a read is now refused with proto.CodeNodeUpdating instead: at once while the program restarts or the connection
// is down for the update, after updatingReadBudget while the new program is sent, installed, switched over to or
// confirmed. While an update waits for the computer to be idle (waiting_idle, up to hours) the computer works as usual
// and so do its reads; once the update has ended, succeeded or failed, an offline computer answers offline again. The
// manager's own reads (CallNode) and every write and send go as before: a send keeps its delivery rules (held.go, the
// switching queue in deploy_rpc.go).

// updatingReadMethods are the reads a conversation's page makes of its computer: its history (session.items, the
// window around a message, the previews of what was asked), one item whole, its image and visualization, the swarm
// board, and the details of the paths it mentions (fs.stat). All are side-effect free: refusing one changes nothing
// there, and the app reads it again when the update ends.
var updatingReadMethods = map[string]bool{
	"session.items":                  true,
	"session.item":                   true,
	"session.image":                  true,
	"session.visualization":          true,
	proto.MethodSessionItemsWindow:   true,
	proto.MethodSessionInputPreviews: true,
	proto.MethodSessionSwarm:         true,
	"fs.stat":                        true,
}

// updatingReadBudget is how long a read of a computer that is being updated but still reachable (transferring,
// draining, switching, confirming) is tried before it says the computer is updating. A read that answers sooner is
// returned as it is. Two and a half times callSlow (calllog.go), the point from which a working call already counts as
// slow, and a sixth of the hub's 30 s read deadline: a healthy read still gets through on a slow link, and the user
// learns within seconds what keeps the rest. It only ever shortens the caller's deadline, never lengthens it. A var
// so tests shorten it.
var updatingReadBudget = 5 * time.Second

// updatingReadGate is how a read goes on a machine: refuse, it fails at once with CodeNodeUpdating; a budget, it is
// tried for at most that long first (updatingReadOutcome); neither, it goes as it always has. updating is whether a
// deployment is running there (Machine.deploying, or its switching handover), phase its stage (deployPhase), and
// connected whether the node's connection is up now.
func updatingReadGate(updating bool, phase string, connected bool) (refuse bool, budget time.Duration) {
	if !updating {
		return false, 0
	}
	switch phase {
	case "restarting":
		return true, 0 // the program is being replaced: nothing answers the read
	case "transferring", "draining", "switching", "confirming":
		if !connected {
			return true, 0 // the connection is down for the update
		}
		return false, updatingReadBudget // the node (or, switching over, its new program) still answers
	}
	// waiting_idle (the computer works as usual until it is idle, which can take hours), between stages, and a stage a
	// later build adds: as before.
	return false, 0
}

// updatingReadOutcome is what a read updatingReadGate gave a budget returns: its answer, or the node's own refusal of
// it; but CodeNodeUpdating when the budget ran out first (budgetHit: the budget's deadline, not the caller's), or when
// the update cut the node's connection or restarted the node under it.
func updatingReadOutcome(err error, budgetHit bool) error {
	var coded *rpc.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &coded) && coded.Code != "" && coded.Code != nodeproto.CodeRestarting:
		return err // the node (or the manager for it) answered this read
	case budgetHit, updateCutConnection(err):
		return errNodeUpdating()
	}
	return err
}

// updateCutConnection: err says the read found no connection to the node, or lost it, or a node about to restart.
func updateCutConnection(err error) bool {
	if errors.Is(err, errOffline) || errors.Is(err, apierr.ErrReconnecting) || errors.Is(err, rpc.ErrSuspended) ||
		errors.Is(err, rpc.ErrClosed) || restartingError(err) {
		return true
	}
	// context.DeadlineExceeded is a net.Error too: the caller's own deadline or leaving is not the update's doing.
	return !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) && isTransportError(err)
}

// errNodeUpdating is the refusal of a read while the computer is being updated: the hub words it in the request's
// language (apierr, rpc-errors.updating) and answers 503.
func errNodeUpdating() error {
	return &rpc.Error{
		Code:    proto.CodeNodeUpdating,
		Message: "the computer is being updated",
		Data:    json.RawMessage(`{"delivered":"none","retryable":true}`),
	}
}

// updatingReadFacts are what updatingReadGate decides on for m now.
func (m *Machine) updatingReadFacts() (updating bool, phase string, connected bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	updating, phase = m.deploying || m.switching.active, m.deployPhase
	if m.isSwitchingLocked() {
		phase = "switching"
	}
	if connected = m.peer != nil; connected {
		select {
		case <-m.peer.Done():
			connected = false
		default:
		}
	}
	return updating, phase, connected
}

// updatingRead gates p on its machine's update when it is one of updatingReadMethods: refused is the error to answer
// at once; otherwise the call goes with ctx (the budget's, when it has one), and settle turns what it returned into
// what Call answers and lets the budget go. Any other call goes as it came.
func (d *Devices) updatingRead(ctx context.Context, p devicewire.NodeCall) (_ context.Context, settle func(error) error, refused error) {
	keep := func(err error) error { return err }
	if !updatingReadMethods[p.Method] {
		return ctx, keep, nil
	}
	m := d.machineByID(p.MachineID)
	if m == nil {
		return ctx, keep, nil // callNode says there is no such machine
	}
	refuse, budget := updatingReadGate(m.updatingReadFacts())
	if refuse {
		return ctx, keep, errNodeUpdating()
	}
	if budget <= 0 {
		return ctx, keep, nil
	}
	read, cancel := context.WithTimeout(ctx, budget)
	return read, func(err error) error {
		budgetHit := errors.Is(read.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancel()
		return updatingReadOutcome(err, budgetHit)
	}, nil
}
