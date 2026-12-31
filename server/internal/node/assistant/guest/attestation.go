package guest

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Starts owns the pending claims for a runtime connection.
type Starts[H comparable] interface {
	AbortGuestStartIfUnattested(*runtimereg.PendingToken[H]) (string, bool)
	AttestedGuestSessionOf(*runtimereg.PendingToken[H]) (string, bool)
}

func (d Sessions) knownOwner(sid string, knownBefore func(string) bool) bool {
	if sid == "" {
		return false
	}
	if st, ok := d.rows.Get(sid); ok {
		return !st.Visitor() && st.Guest() == nil && strings.TrimSpace(st.GuestKind()) == "" && !d.paths.RoomFor(st.GuestKind(), st.Cwd())
	}
	return knownBefore(sid)
}

// Abort closes only the new session created by an unattested start.
func Abort[H comparable](d Sessions, starts Starts[H], ctx context.Context, h H, pending *runtimereg.PendingToken[H], revokeKind string, closeSession func(context.Context, H, string) error) {
	if pending == nil {
		return
	}
	if sid, ok := starts.AbortGuestStartIfUnattested(pending); ok && sid != "" && !d.knownOwner(sid, pending.KnownBefore) {
		if revokeKind != "" {
			d.rows.RevokeGuest(sid, revokeKind, "")
		}
		_ = closeSession(ctx, h, sid)
	}
}

// Verify checks the session ID and permission mode against the attested start.
func Verify[H comparable](d Sessions, starts Starts[H], ctx context.Context, h H, pending *runtimereg.PendingToken[H], s proto.Session, revokeKind string, closeSession func(context.Context, H, string) error) error {
	attestedID, attested := starts.AttestedGuestSessionOf(pending)
	return nodekit.CheckAttestedGuestStart(attestedID, attested, s.SessionID, s.PermissionMode,
		func() (string, bool) { return starts.AbortGuestStartIfUnattested(pending) },
		func(sid string) bool { return d.knownOwner(sid, pending.KnownBefore) },
		func(sid string) {
			if revokeKind != "" {
				d.rows.RevokeGuest(sid, revokeKind, "")
			}
		},
		func(sid string) { _ = closeSession(ctx, h, sid) })
}

// Policy keeps the owner's setup and built-in tools out of starts and mode changes.
func Policy(kind string, tools []string, cwd string) agentexec.GuestPolicy {
	return agentexec.GuestPolicy{Kind: kind, Tools: tools, Cwd: cwd, StripBuiltinTools: true, IsolateOwnerSetup: true}
}

// Isolation binds a pending start to the complete, independent policy sent on
// the wire. Only a newly assigned id needs a snapshot of pre-existing owners.
func Isolation[H comparable](pending *runtimereg.PendingToken[H], token, kind string, tools []string, cwd, expectedID string, known func(bool) map[string]bool) *agentexec.GuestIsolation {
	if expectedID == "" {
		pending.SetKnownBefore(known(true))
	}
	return &agentexec.GuestIsolation{Token: token, Policy: Policy(kind, slices.Clone(tools), cwd)}
}

// VisitorRuntimeTools lists the runtime tool names a visitor session may
// use, filtered to Persona guest tool identifiers.
func VisitorRuntimeTools(discover func(context.Context, assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error), ctx context.Context, id string, asAssistant bool) []string {
	var names []string
	if res, err := discover(ctx, assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(id), Assistant: asAssistant, WithVisibility: true}); err == nil && res.Error == "" {
		for _, tool := range res.Tools {
			names = append(names, tool.Name)
		}
	}
	return nodekit.FilterVisitorRuntimeTools(names, execassistant.GuestToolNamePattern.MatchString)
}
