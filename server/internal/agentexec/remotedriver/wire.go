package remotedriver

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// Flat JSON-RPC payloads for the bridge. Every field is a concrete type; the
// Driver never builds a map[string]any request. The session.* shapes mirror the
// real runtime.sock wire exactly (server/internal/node/runtimes_start.go and
// runtimes_calls.go build the same flat keys; integrations/runtime-sdk-go
// models them), and driver.invoke mirrors the optional driver SPI in
// docs/protocol/protocol.md.

// startWire is the flat session.start request. cwd and prompt are always
// present (the node's map puts them first); every other key is omitted when
// empty, matching the node's conditional insertion.
type startWire struct {
	CWD            string        `json:"cwd"`
	Prompt         string        `json:"prompt"`
	Launcher       string        `json:"launcher,omitempty"`
	Model          string        `json:"model,omitempty"`
	PermissionMode string        `json:"permission_mode,omitempty"`
	Effort         string        `json:"effort,omitempty"`
	WorkspaceID    string        `json:"workspace_id,omitempty"`
	Resume         string        `json:"resume,omitempty"`
	SessionID      string        `json:"session_id,omitempty"`
	AgentType      string        `json:"agent_type,omitempty"`
	ClientMsgID    string        `json:"client_msg_id,omitempty"`
	Images         []proto.Image `json:"images,omitempty"`
}

// sessionStartResultWire is the session.start reply: the started session row
// under "session" plus the optional same-kind substitution note.
type sessionStartResultWire struct {
	Session proto.Session       `json:"session"`
	Instead *proto.StartInstead `json:"instead,omitempty"`
}

// sendWire is the flat session.send request. session_id and text are always
// present; images and the idempotency key are added only when set.
type sendWire struct {
	SessionID   string        `json:"session_id"`
	Text        string        `json:"text"`
	Images      []proto.Image `json:"images,omitempty"`
	ClientMsgID string        `json:"client_msg_id,omitempty"`
}

// sendResultWire is the session.send reply ({ok?, queued, context_reset}).
// OK is a pointer so the bridge can distinguish an explicit false from an
// omitted ok field. The runtime protocol treats a successful object that
// omits ok (for example {queued:true}) as success; only an explicit
// ok:false is a rejection, matching node/runtimes_calls.go's answer-flag
// handling.
type sendResultWire struct {
	OK           *bool `json:"ok,omitempty"`
	Queued       bool  `json:"queued,omitempty"`
	ContextReset bool  `json:"context_reset,omitempty"`
}

// sessionIDWire is the flat {session_id} payload for session.interrupt and
// session.close (and the per-session driver.checkpoint SPI).
type sessionIDWire struct {
	SessionID string `json:"session_id"`
}

// invokeWire is the flat driver.invoke request documented in protocol.md and
// modeled by runtime-sdk-go's DriverInvokeRequest. It carries no plan/params
// nesting and no local-only execution flags.
type invokeWire struct {
	Model     string `json:"model,omitempty"`
	Prompt    string `json:"prompt"`
	System    string `json:"system,omitempty"`
	Effort    string `json:"effort,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
}

// invokeResultWire is the driver.invoke reply ({ok, model?, text?, error?, code?}).
type invokeResultWire struct {
	OK    bool   `json:"ok"`
	Model string `json:"model,omitempty"`
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

type usageWire struct {
	Launcher proto.Launcher `json:"launcher"`
}

type usageResultWire struct {
	Accounts []proto.UsageNodeAccount `json:"accounts"`
}

type checkpointResultWire struct {
	Hosted sessionhost.Hosted `json:"hosted"`
}

type restoreWire struct {
	Hosted sessionhost.Hosted `json:"hosted"`
}
