package devicewire

import (
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Engine selection and terminal cleanup RPCs sent to a node.
const (
	MethodEngineUse       = "engine.use"
	MethodTerminalUnwatch = "terminal.unwatch"
	MethodPing            = "ping"
	MethodSessionsList    = "sessions.list"
	MethodSessionsExists  = "sessions.exists"
	MethodSessionWatch    = "session.watch"
)

var (
	EngineUseMethod       = buswire.Method[EngineUseParams, buswire.None]{Name: MethodEngineUse}
	TerminalUnwatchMethod = buswire.Method[TerminalUnwatchParams, buswire.None]{Name: MethodTerminalUnwatch}
	// PingMethod checks that the node answers; an old node without it answers with an unknown-method error.
	PingMethod = buswire.Method[buswire.None, buswire.None]{Name: MethodPing}
	// SessionsListMethod asks the node for all its sessions with an empty request.
	SessionsListMethod = buswire.Method[buswire.None, SessionsListReply]{Name: MethodSessionsList}
	// SessionsExistsMethod asks whether one session id or alias is in the node's fresh visible inventory.
	SessionsExistsMethod = buswire.Method[SessionsExistsParams, SessionsExistsReply]{Name: MethodSessionsExists}
	// SessionWatchMethod asks the node to stream a session's items after a sequence number.
	SessionWatchMethod = buswire.Method[SessionWatchParams, buswire.None]{Name: MethodSessionWatch}
	// MachineCapabilityManifestMethod asks a node for its read-only declarative capability manifest.
	MachineCapabilityManifestMethod = buswire.Method[proto.MachineCapabilityManifestParams, proto.MachineCapabilityManifest]{Name: proto.MethodMachineCapabilityManifest}
)

// SessionsListReply is a node's answer to sessions.list. Fields a newer node adds are ignored.
type SessionsListReply struct {
	Sessions []proto.Session `json:"sessions"`
	// Incomplete is true when the node built this list while a source (such as a Codex home scan or a ready
	// runtime that has not yet pushed its initial list) was unavailable. Older nodes omit it.
	Incomplete bool `json:"incomplete,omitempty"`
	// PersonaFilter is the Persona-only filter's accounting for this inventory (newer nodes); nil on older nodes or
	// when the node did not attach it.
	PersonaFilter *PersonaFilterCounts `json:"persona_filter,omitempty"`
}

// SessionsExistsParams names the session id or alias to find in the node's current visible inventory.
type SessionsExistsParams struct {
	SessionID wireids.SessionID `json:"session_id"`
}

// SessionsExistsReply reports an authoritative match from a fresh node-built inventory.
// The RPC returns an error instead of Exists=false when that inventory is unavailable or stale.
type SessionsExistsReply struct {
	Exists bool `json:"exists"`
}

// SessionStopCheck is the opt-in session.info response for check_stopped.
// Only an affirmative reply for the requested ID proves execution has stopped.
// History is an optional read address for verification of the last turn.
// Neither field authorizes replacing the session or detaching its links.
type SessionStopCheck struct {
	SessionID        wireids.SessionID `json:"session_id"`
	ConfirmedStopped bool              `json:"confirmed_stopped,omitempty"`
	History          *proto.Session    `json:"stopped_history,omitempty"`
}

// SessionWatchParams names the session to watch and the highest item sequence already seen (0 for all).
type SessionWatchParams struct {
	SessionID wireids.SessionID `json:"session_id"`
	SinceSeq  int               `json:"since_seq"`
}

// SessionClearParams identifies the terminal Agent and carries the user's custom title when known.
type SessionClearParams struct {
	SessionID wireids.SessionID `json:"session_id"`
	Title     string            `json:"title,omitempty"`
}

// SessionClearResult identifies the fresh conversation and the row it replaced.
type SessionClearResult struct {
	OK                bool              `json:"ok"`
	SessionID         wireids.SessionID `json:"session_id"`
	PreviousSessionID wireids.SessionID `json:"previous_session_id"`
}

// EngineUseParams carries the single engine for older nodes and the host set with its default.
// Send an empty set with a non-nil Hosts slice so it encodes as [].
type EngineUseParams struct {
	Engine  string   `json:"engine"`
	Hosts   []string `json:"hosts"`
	Default string   `json:"default"`
}

// TerminalUnwatchParams identifies the terminal stream to stop.
type TerminalUnwatchParams struct {
	SessionID wireids.SessionID `json:"session_id"`
}
