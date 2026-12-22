package larkgate

import "context"

// RelayPeer is the node's relay/RPC peer used to read a card's source message
// through a gated relay. The node supplies its peer; the engine never imports node.
type RelayPeer interface {
	Call(ctx context.Context, method string, in, out any) error
}
