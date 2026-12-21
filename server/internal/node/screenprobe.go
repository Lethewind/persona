package node

// screenprobe.go holds the node root's local macOS Screen Sharing probe. The pure RFB greeting probe moved to
// agentexec/termhost (screenprobe.go); the node keeps the localhost:5900 binding and the desktop, port relay and
// browser surfaces that read the fact through it. The computer-use module reads the same fact through the injected
// CuaHostBridge.ScreenSharing port rather than importing the root.

import (
	"context"
	"net"
	"strconv"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
)

// screenPort is where macOS's Screen Sharing (VNC) listens; the live screen reaches it through the hub's port relay.
const screenPort = 5900

// screenSharing reports whether macOS's Screen Sharing answers on 127.0.0.1:screenPort.
func screenSharing(ctx context.Context) bool {
	return termhost.AnswersRFB(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(screenPort)))
}
