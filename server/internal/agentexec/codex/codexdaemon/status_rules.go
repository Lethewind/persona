package codexdaemon

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// WriterConflict reports whether a JSON-RPC error with code -32600 and an
// "already has an active writer" message is the app-server active-writer
// refusal. An active-writer answer means this app-server did not accept the
// thread: nothing was delivered, and trying another server would only contend
// for the same writer lock; continue through the original owner or wait for it
// to disconnect. The node extracts code/message from its own error type.
func WriterConflict(code int, message string) bool {
	return code == -32600 && strings.Contains(strings.ToLower(message), "already has an active writer")
}

// WriterBusyMessage is the fixed user-facing refusal for an active-writer
// conflict.
const WriterBusyMessage = "这个 Codex 会话正由电脑上的另一个进程写入，这次没有发送：请在原 Codex 窗口或终端里继续；如果那边已退出，等它断开后刷新再试。"

// NoActiveTurn reports whether a JSON-RPC error is an explicit "no active
// turn" rejection, the only server rejection that permits turn/start after a
// steer attempt. A lost steer response could follow a successful delivery.
func NoActiveTurn(code int, message string) bool {
	return strings.Contains(strings.ToLower(message), "no active turn")
}

// SessionStatus classifies the app-server thread status into the product
// session status from its type and activeFlags.
func SessionStatus(statusType string, activeFlags []string) string {
	for _, f := range activeFlags {
		if f == "waitingOnApproval" || f == "waitingOnUserInput" {
			return proto.StatusBlocked
		}
	}
	if statusType == "active" {
		return proto.StatusWorking
	}
	return proto.StatusDone
}
