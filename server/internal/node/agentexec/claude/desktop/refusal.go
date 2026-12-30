package desktop

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

// refusal is a coded error of something not done: no message went anywhere.
func refusal(code, message string) error {
	data, _ := json.Marshal(map[string]string{"delivered": sessionexec.DeliveredNone})
	return &rpc.Error{Code: code, Message: message, Data: data}
}

// OutOfScope refuses a node that has no business with this computer's app.
func OutOfScope(message string) error { return refusal("desktop_scope_unavailable", message) }

// UnknownSession refuses a session the app does not have.
func UnknownSession() error {
	return refusal("desktop_session_unknown", "The requested session is not a known Claude desktop session.")
}

// OpenTimedOut refuses a message or an import the app did not take in time.
func OpenTimedOut() error { return refusal(DesktopOpenFailedCode, DesktopOpenTimeoutMessage) }

// NoCommands refuses a command: the inbox a message goes to runs none.
func NoCommands() error { return refusal(peer.CodeCommand, peer.MsgCommand) }

// NotSent refuses a message to the claude the app started: it is gone, or it
// runs and has no inbox.
func NotSent(running bool) error {
	if running {
		return refusal(peer.CodeUnsupported, peer.MsgNoInbox)
	}
	return refusal(peer.CodeUnreachable, peer.MsgUnreach)
}

// ErrNoSessions refuses a start on a computer whose app keeps no Claude Code
// sessions.
var ErrNoSessions = errors.New("这台电脑上没有 Claude 桌面版的 Code 会话，不能在桌面版里新开会话，这次没有发送。")

// NotSeeded says that the CLI wrote no session, and why.
func NotSeeded(err error) error { return fmt.Errorf("Claude Code 没能写出新会话：%v", err) }

// NoTranscript says that the CLI ended well and left no transcript.
func NoTranscript(id string) error { return fmt.Errorf("Claude Code 没有写出会话 %s", id) }
