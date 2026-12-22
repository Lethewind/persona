//go:build !windows

package node

import (
	"context"
	"net"

	"github.com/nwverse/persona/server/internal/proto"
)

func refreshReadonlySocket(context.Context, *Node, *socketOwner, string) {}
func (n *Node) restrictReadonlySocket(context.Context, net.Conn) bool    { return false }
func readonlySocketRestricted(net.Conn) (bool, error)                    { return false, nil }
func (n *Node) submitPlatformWorkerReport(context.Context, net.Conn, sockRequest) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
