//go:build linux || darwin

package node

import (
	"net"

	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
)

// ccPluginPeerPID is the process at the other end of a node socket connection.
// The platform syscall implementation lives in agentexec/claude/peer.
func ccPluginPeerPID(c net.Conn) (int, error) { return peer.SocketPeerPID(c) }

// hookParentPID is the parent-process resolver used by the hook caller
// verification and the Windows read-only-tool lineage walk.
func hookParentPID() func(int) (int, error) { return parentPID }
