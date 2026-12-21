package logicalhistory

import (
	"context"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// LogicalTransportKey marks a call that entered through the logical transport, carrying its NodeCall (or nil for a
// rebind) so root dispatch distinguishes an external transport call from an internal re-dispatch. The root aliases
// its own context key to this type so both packages share one identity.
type LogicalTransportKey struct{}

// LogicalRetireLaneKey marks a logical transport call that arrived on the cancellable devices.retire_call lane.
type LogicalRetireLaneKey struct{}

// WithLogicalTransport attaches the original logical transport envelope and retire-lane marker to ctx.
func WithLogicalTransport(ctx context.Context, wireMethod string, p devicewire.NodeCall) context.Context {
	ctx = context.WithValue(ctx, LogicalTransportKey{}, p)
	if wireMethod == devicewire.MethodRetireCall {
		ctx = context.WithValue(ctx, LogicalRetireLaneKey{}, true)
	}
	return ctx
}

// nodeAnnouncer is the devices' word on what a computer's node announced.
type nodeAnnouncer interface {
	NodeAnnounced(id, capability string) bool
}

// codeSessionNotFound is the error code for a session the machine no longer lists.
const codeSessionNotFound = "not_found"
