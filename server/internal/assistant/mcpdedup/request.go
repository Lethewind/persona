package mcpdedup

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Request is the decoded payload of one node "mcp.call" RPC. All fields are unexported to stay compliant with the
// library layer's no-exported-record ratchet.
type Request struct {
	name                      string
	args                      json.RawMessage
	sessionID                 string
	callerCwd                 string
	origin                    string
	assistant                 bool
	guest                     bool
	waitUpdates               bool
	callID                    json.RawMessage
	opID                      string
	via                       assistantwire.MCPCallVia
	sourcePermission          proto.SourcePermission
	visibilitySessionID       wireids.SessionID
	visibilityUnattributed    bool
	verifiedEventCaller       bool
	verifiedLaneCaller        bool
	verifiedSecretStoreCaller bool
	clientSchemaHash          string
	clientSchemaSOTA          bool
	clientSchemaCompact       bool
	compactScheduleOnce       bool
	// external is what Do learned of the result it handed back for this call (ExternalData); copies share it.
	external *atomic.Bool
}

// DecodeRequest decodes the JSON params of a node "mcp.call" RPC.
func DecodeRequest(params json.RawMessage) (Request, error) {
	var wire struct {
		Name                      string                   `json:"name"`
		Args                      json.RawMessage          `json:"args"`
		SessionID                 string                   `json:"session_id"`
		CallerCwd                 string                   `json:"caller_cwd"`
		Origin                    string                   `json:"origin"`
		Assistant                 bool                     `json:"assistant"`
		Guest                     bool                     `json:"guest"`
		WaitUpdates               bool                     `json:"wait_updates"`
		CallID                    json.RawMessage          `json:"call_id"`
		OpID                      string                   `json:"op_id"`
		Via                       assistantwire.MCPCallVia `json:"via,omitempty"`
		SourcePermission          proto.SourcePermission   `json:"source_permission"`
		VisibilitySessionID       wireids.SessionID        `json:"visibility_session_id"`
		VisibilityUnattributed    bool                     `json:"visibility_unattributed"`
		VerifiedEventCaller       bool                     `json:"verified_event_caller"`
		VerifiedLaneCaller        bool                     `json:"verified_lane_caller"`
		VerifiedSecretStoreCaller bool                     `json:"verified_secret_store_caller"`
		ClientSchemaHash          string                   `json:"client_schema_hash"`
		ClientSchemaSOTA          bool                     `json:"client_schema_sota"`
		ClientSchemaCompact       bool                     `json:"client_schema_compact"`
		CompactScheduleOnce       bool                     `json:"compact_schedule_once"`
	}
	if err := json.Unmarshal(params, &wire); err != nil {
		return Request{}, err
	}
	return Request{
		name:                      wire.Name,
		args:                      wire.Args,
		sessionID:                 wire.SessionID,
		callerCwd:                 wire.CallerCwd,
		origin:                    wire.Origin,
		assistant:                 wire.Assistant,
		guest:                     wire.Guest,
		waitUpdates:               wire.WaitUpdates,
		callID:                    wire.CallID,
		opID:                      wire.OpID,
		via:                       wire.Via,
		sourcePermission:          wire.SourcePermission,
		visibilitySessionID:       wire.VisibilitySessionID,
		visibilityUnattributed:    wire.VisibilityUnattributed,
		verifiedEventCaller:       wire.VerifiedEventCaller,
		verifiedLaneCaller:        wire.VerifiedLaneCaller,
		verifiedSecretStoreCaller: wire.VerifiedSecretStoreCaller,
		clientSchemaHash:          wire.ClientSchemaHash,
		clientSchemaSOTA:          wire.ClientSchemaSOTA,
		clientSchemaCompact:       wire.ClientSchemaCompact,
		compactScheduleOnce:       wire.CompactScheduleOnce,
		external:                  new(atomic.Bool),
	}, nil
}

// NewRequest constructs a minimal Request for tests and programmatic callers.
func NewRequest(sessionID, opID, name string, args json.RawMessage) Request {
	return Request{
		name:      name,
		args:      args,
		sessionID: sessionID,
		opID:      opID,
		external:  new(atomic.Bool),
	}
}

func (r Request) Name() string                             { return r.name }
func (r Request) Args() json.RawMessage                    { return r.args }
func (r Request) SessionID() string                        { return r.sessionID }
func (r Request) CallerCwd() string                        { return r.callerCwd }
func (r Request) Origin() string                           { return r.origin }
func (r Request) Assistant() bool                          { return r.assistant }
func (r Request) Guest() bool                              { return r.guest }
func (r Request) WaitUpdates() bool                        { return r.waitUpdates }
func (r Request) OpID() string                             { return r.opID }
func (r Request) Via() assistantwire.MCPCallVia            { return r.via }
func (r Request) SourcePermission() proto.SourcePermission { return r.sourcePermission }
func (r Request) VisibilitySessionID() wireids.SessionID   { return r.visibilitySessionID }
func (r Request) VisibilityUnattributed() bool             { return r.visibilityUnattributed }
func (r Request) VerifiedEventCaller() bool                { return r.verifiedEventCaller }
func (r Request) CompactScheduleOnce() bool                { return r.compactScheduleOnce }

// VerifiedLaneCaller binds the node attestation to one role before a receipt
// can be read. The manager supplies the current main-conversation decision.
func (r Request) VerifiedLaneCaller(main bool) bool {
	if !r.verifiedLaneCaller || r.visibilityUnattributed || r.sessionID == "" || r.guest {
		return false
	}
	switch r.name {
	case assistantwire.ResourceLaneTool:
		return !main && !r.assistant
	case assistantwire.ResourceLaneControlTool:
		return main && r.assistant
	}
	return false
}

// VerifiedSecretStoreCaller is the node's attestation that it bound this
// non-assistant secret_store call's peer process to session. Guests and
// unattributed visibility calls never carry it.
func (r Request) VerifiedSecretStoreCaller() bool {
	return r.verifiedSecretStoreCaller && r.name == "secret_store" && r.sessionID != "" &&
		!r.assistant && !r.guest && !r.visibilityUnattributed
}

// ExternalData reports, once Do has returned for this call, whether the result it handed back, run now or replayed
// from the call's receipt, is third-party content that taints the turn it reaches (an external_data tool's: its run
// noted it, ExternalData), whatever that tool is by the replay (switched off, uninstalled, restarting).
func (r Request) ExternalData() bool { return r.external != nil && r.external.Load() }

// CallIDString returns the decoded string call_id, or "" if absent or non-string.
func (r Request) CallIDString() string {
	var id string
	_ = json.Unmarshal(r.callID, &id)
	return id
}

// WithName returns a copy of r with its canonicalized tool name updated.
func (r Request) WithName(name string) Request {
	r.name = name
	return r
}

// WithAssistant returns a copy of r with the assistant flag set.
func (r Request) WithAssistant(assistant bool) Request {
	r.assistant = assistant
	return r
}

// WithTransport returns a copy of r with transient transport metadata (excluded from Digest) updated.
func (r Request) WithTransport(callID json.RawMessage, waitUpdates bool) Request {
	r.callID = callID
	r.waitUpdates = waitUpdates
	return r
}

// WithSchema uses the same session projection as discovery. Surface selection
// and compact search summaries are independent transformations.
func (r Request) WithSchema(ctx context.Context, machine string, scene toolfold.Scene,
	catalog func(context.Context, string, string, bool, bool) ([]proto.Tool, error),
	language func(context.Context) string, logf func(string, ...any)) context.Context {
	if r.VerifiedSecretStoreCaller() {
		ctx = assistantwire.WithVerifiedSecretStoreCaller(ctx, r.sessionID)
	}
	return toolschema.WithClient(ctx, r.name, r.clientSchemaHash, r.clientSchemaCompact, func() ([]proto.Tool, error) {
		tools, err := catalog(ctx, machine, r.sessionID, r.assistant, r.guest)
		if err == nil && r.clientSchemaSOTA && r.assistant && !r.guest {
			tools = foldadapt.Surface(scene, tools, language(ctx))
		}
		return tools, err
	}, logf)
}
