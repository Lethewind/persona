// Package appserver implements the Codex-family app-server JSON-RPC protocol
// over line-delimited stdio (the `codex app-server` / `trae app-server`
// subcommand shape).
//
// It provides strongly typed request/response/notification frames, a
// stdin/stdout transport, a correlated Client for the initialize handshake,
// thread/start, thread/resume, turn/start and turn/interrupt, and a typed
// notification stream (turn/item deltas and completion).
//
// Approval requests (item/commandExecution/requestApproval and the file,
// permissions and user-input variants) are delivered to an ApprovalHandler.
// The client never auto-allows: every decision is made by the caller and an
// explicit result or JSON-RPC error is sent back.
//
// The package depends only on the Go standard library.
package appserver

import (
	"bytes"
	"encoding/json"
	"errors"
)

// JSONRPCVersion is the protocol version every frame carries.
const JSONRPCVersion = "2.0"

// Standard Codex app-server method names.
const (
	MethodInitialize      = "initialize"
	MethodInitialized     = "initialized" // client -> server notification after initialize
	MethodThreadStart     = "thread/start"
	MethodThreadResume    = "thread/resume"
	MethodThreadFork      = "thread/fork"
	MethodThreadArchive   = "thread/archive"
	MethodThreadUnarchive = "thread/unarchive"
	MethodThreadClose     = "thread/close"
	MethodThreadNameSet   = "thread/name/set"
	MethodThreadSettings  = "thread/settings/update"
	MethodTurnStart       = "turn/start"
	MethodTurnInterrupt   = "turn/interrupt"
	MethodThreadQueueAdd  = "thread/queue/add"
)

// Server -> client notification methods.
const (
	NotifyTurnStarted           = "turn/started"
	NotifyTurnCompleted         = "turn/completed"
	NotifyItemStarted           = "item/started"
	NotifyItemCompleted         = "item/completed"
	NotifyAgentMessageDelta     = "item/agentMessage/delta"
	NotifyPlanDelta             = "item/plan/delta"
	NotifyThreadNameUpdated     = "thread/name/updated"
	NotifyThreadSettings        = "thread/settings/updated"
	NotifyThreadStatusChanged   = "thread/status/changed"
	NotifyThreadArchived        = "thread/archived"
	NotifyThreadUnarchived      = "thread/unarchived"
	NotifyThreadClosed          = "thread/closed"
	NotifyThreadReverted        = "thread/reverted"
	NotifyThreadQueueChanged    = "thread/queue/changed"
	NotifyServerRequestResolved = "serverRequest/resolved"
)

// Approval request methods the server sends as JSON-RPC requests.
const (
	RequestCommandApproval = "item/commandExecution/requestApproval"
	RequestFileApproval    = "item/fileChange/requestApproval"
	RequestPermissions     = "item/permissions/requestApproval"
	RequestUserInput       = "item/tool/requestUserInput"
	// Legacy/alternate names seen across CLI versions.
	RequestExecCommandApproval = "execCommandApproval"
	RequestApplyPatchApproval  = "applyPatchApproval"
)

// IsApprovalMethod reports whether method is one of the server approval
// requests the client must answer.
func IsApprovalMethod(method string) bool {
	switch method {
	case RequestCommandApproval, RequestFileApproval, RequestPermissions,
		RequestUserInput, RequestExecCommandApproval, RequestApplyPatchApproval:
		return true
	}
	return false
}

// ID is a JSON-RPC request id: a number, string or null. The app-server uses
// integer ids from the client and raw ids (often strings/objects) for its own
// requests.
type ID struct {
	raw json.RawMessage
}

// NumberID builds a numeric id.
func NumberID(n int64) ID {
	b, _ := json.Marshal(n)
	return ID{raw: b}
}

// StringID builds a string id.
func StringID(s string) ID {
	b, _ := json.Marshal(s)
	return ID{raw: b}
}

// RawID wraps an arbitrary valid JSON id value.
func RawID(raw json.RawMessage) ID { return ID{raw: append([]byte(nil), raw...)} }

// Valid reports whether the id is a usable JSON-RPC id.
func (id ID) Valid() bool { return len(id.raw) > 0 }

// Raw returns the encoded id.
func (id ID) Raw() json.RawMessage { return id.raw }

// String returns a debug/key string: "n:1" for numbers, "s:<val>" for strings,
// and "j:<raw>" otherwise.
func (id ID) String() string {
	raw := bytes.TrimSpace(id.raw)
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return "s:" + s
		}
	} else if raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9') {
		var n json.Number
		if err := json.Unmarshal(raw, &n); err == nil {
			return "n:" + n.String()
		}
	}
	return "j:" + string(raw)
}

// MarshalJSON implements json.Marshaler.
func (id ID) MarshalJSON() ([]byte, error) {
	if len(id.raw) == 0 {
		return []byte("null"), nil
	}
	return id.raw, nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (id *ID) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		id.raw = nil
		return nil
	}
	// JSON-RPC ids must be string or number (never object/array per spec),
	// but the app-server historically sends request ids as raw values we
	// echo verbatim, so accept any JSON value.
	id.raw = append(id.raw[:0], data...)
	return nil
}

// Request is a client -> server JSON-RPC request.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      ID              `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Notification is a JSON-RPC notification (no id, no response expected).
type Notification struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a server -> client response to a Request.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      ID              `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements error.
func (e *RPCError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return "appserver: jsonrpc error " + itoa(e.Code) + ": " + e.Message
}

// Standard JSON-RPC error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// ServerRequest is a request the server sends to the client (an approval or
// user-input prompt).
type ServerRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      ID              `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// Frame is any decoded inbound line: exactly one of Response/Notification/
// ServerRequest is populated.
type Frame struct {
	Response      *Response
	Notification  *Notification
	ServerRequest *ServerRequest
}

// ParseFrame decodes one JSON-RPC line and classifies it. A line that is not a
// JSON object or lacks jsonrpc/method/id appropriately returns an error.
func ParseFrame(line []byte) (*Frame, error) {
	var head struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
		Error   json.RawMessage `json:"error"`
	}
	headErr := json.Unmarshal(line, &head)
	hasID := len(head.ID) > 0 && string(head.ID) != "null"
	// Streaming sends one notification per token, and head already holds every
	// field of a frame with a method.
	if headErr == nil && head.Method != "" {
		if hasID {
			return &Frame{ServerRequest: &ServerRequest{
				JSONRPC: head.JSONRPC, ID: ID{raw: head.ID}, Method: head.Method, Params: head.Params,
			}}, nil
		}
		return &Frame{Notification: &Notification{
			JSONRPC: head.JSONRPC, Method: head.Method, Params: head.Params,
		}}, nil
	}

	// Key presence must be tracked separately from values: an explicit
	// "result": null is a valid JSON-RPC success result and must not be
	// confused with a missing result key (RawMessage holds the bytes "null"
	// either way for a present null).
	var present map[string]json.RawMessage
	if err := json.Unmarshal(line, &present); err != nil {
		// Takes precedence over headErr: for a line that is not an object it
		// names a JSON object type instead of the local head struct.
		return nil, err
	}
	if headErr != nil {
		return nil, headErr
	}
	_, hasResultKey := present["result"]
	_, hasErrorKey := present["error"]
	hasError := hasErrorKey && string(head.Error) != "null"
	if !hasID || !(hasResultKey || hasError) {
		return nil, errors.New("appserver: frame has neither method nor response result/error")
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	return &Frame{Response: &resp}, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
