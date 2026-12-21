package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/mcpdiscovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// mcpToolsHeartbeat is a discovery heartbeat, not a legacy startup wait. Revision-aware calls never use leaderListWait.
var mcpToolsHeartbeat = 30 * time.Second

// mcpToolsWatchEvent is a test-only observation hook. Production leaves it nil.
var mcpToolsWatchEvent func(string)

func noteMCPWatchEvent(event string) {
	if mcpToolsWatchEvent != nil {
		mcpToolsWatchEvent(event)
	}
}

// revisionDiscoveryKey marks a discovery that carries a revision (task_leader.go reads it).
type revisionDiscoveryKey = mcpdiscovery.RevisionKey

// sessionMCPToolsSince answers a node's mcp.tools discovery (fleet_events.go). The discovery
// (internal/assistant/mcpdiscovery, #7891) holds no state, so each use makes one on the Service; what decides the list,
// and the change cursor that wakes a watch, stay here, behind its Host.
func (s *Service) sessionMCPToolsSince(ctx context.Context, machine, session string, assistant, guest bool, since string) map[string]any {
	return mcpdiscovery.New(&mcpDiscoveryHost{s}).Discover(ctx, machine, session, assistant, guest, since)
}

// mcpVisibilityDiscoveryFailure answers a leader-only discovery whose visibility fails closed (fleet_events.go).
func (s *Service) mcpVisibilityDiscoveryFailure(ctx context.Context, decision assistantwire.ToolVisibilityDecision) map[string]any {
	return mcpdiscovery.New(&mcpDiscoveryHost{s}).VisibilityFailure(ctx, decision)
}

// extensionToolsChanged is the extmgr Manager's Options.MCPToolsChanged callback (wired in main.go beside
// TracksChanged): an extension install, upgrade, switch or market change altered the offered mcp_tools set, so
// running personad mcp discovery watches must rotate their cursor and relist.
func (s *Service) extensionToolsChanged() { s.mcpChanges.Notify() }

func (s *Service) mcpDiscoveryContext(ctx context.Context, machine, session string, assistant bool) context.Context {
	if assistant && machine != "" && session != "" {
		row, known := s.session(ctx, machine, session)
		ctx = context.WithValue(ctx, callerSpaceSnapshotKey{}, callerSpaceSnapshot{machine, session, row, known})
	}
	return context.WithValue(ctx, guardDecisionKey{}, &guardDecisionCapture{})
}

// mcpDiscoveryHost is the discovery's Host: the Service it forwards to, held in a field so that the compiler writes
// the adapter no wrapper for each of the Service's methods.
type mcpDiscoveryHost struct{ s *Service }

func (h *mcpDiscoveryHost) DiscoveryContext(ctx context.Context, machine, session string, assistant bool) context.Context {
	return h.s.mcpDiscoveryContext(ctx, machine, session, assistant)
}
func (h *mcpDiscoveryHost) ToolVisibilityDecision(ctx context.Context, machine, session string, discovery bool) assistantwire.ToolVisibilityDecision {
	return h.s.toolVisibilityDecision(ctx, machine, session, discovery)
}
func (h *mcpDiscoveryHost) GuardDeniedForDiscovery(ctx context.Context, machine, session string) map[string]bool {
	return h.s.guardDeniedForDiscovery(ctx, machine, session)
}

// verifiedTrack only handles an authenticated, user-started assistant on its own
// registered track. Earlier clients and switched segments keep their existing
// discovery heartbeat. CallerCwd, a slug in the request and a session prefix
// are never evidence of membership.
func (h *mcpDiscoveryHost) verifiedTrack(ctx context.Context, machine, session string) string {
	s := h.s
	caller, ok := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated)
	if !ok || !caller.Current() || machine == "" || session == "" ||
		caller.Machine != machine || caller.Session != session ||
		caller.PhysicalMachine != machine || caller.PhysicalSession != session {
		return ""
	}
	p, _ := ctx.Value(callerSpaceSnapshotKey{}).(callerSpaceSnapshot)
	st, _ := s.store().(spaceCatalogStore)
	if st == nil || !p.known || p.machine != machine || p.session != session ||
		!identity.ValidTrackSlug(identity.SpaceOf(p.row.Cwd)) ||
		!s.sameMachine(machine, s.settings(ctx).MachineID) || !s.assistantDiscovery(ctx, machine, session) ||
		!s.startedAssistantOn(ctx, machine, session) || !s.userOpened(ctx, session) {
		return ""
	}
	if _, aside, err := s.asideAuthority(ctx, machine, session, ""); err != nil || aside {
		return ""
	}
	if _, guest, err := s.guestOf(ctx, machine, session); err != nil || guest {
		return ""
	}
	return mcpdiscovery.RegisteredTrack(ctx, st, s.id, machine, session, p.row, s.agentCallerSpace(ctx, machine, session))
}

func (h *mcpDiscoveryHost) watchTrack(ctx context.Context, machine, session string) mcpdiscovery.TrackWatch {
	s := h.s
	slug := h.verifiedTrack(ctx, machine, session)
	e, ok := s.spaceTrack(ctx, slug)
	if !ok || e.DirName != s.defaultTrackDir(slug) {
		return mcpdiscovery.TrackWatch{}
	}
	return mcpdiscovery.WatchTrack(s.trackReg.watchCommit(e), func() bool {
		// A commit can race a change of user, guest status or active segment.
		caller := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated)
		st, ok := s.store().(logicalhistory.LogicalConversationStore)
		if !ok || !caller.Current() {
			return false
		}
		c, err := logicalhistory.CheckLogicalEpoch(ctx, st, machine, session, caller.Epoch)
		if err != nil || c == nil || c.Deleted || s.logicalHistory().LogicalSegmentCurrent(ctx, c, machine, session, true) != nil {
			return false
		}
		view := s.mcpDiscoveryContext(ctx, machine, session, true)
		// An archive is itself a reason to retract the old tools.
		now, ok := s.trackEntryOf(view, slug)
		return ok && now.DirName == e.DirName && !now.policy().HideFromExtensions && h.verifiedTrack(view, machine, session) == slug
	})
}

func (h *mcpDiscoveryHost) ToolsSnapshot() (string, <-chan struct{}) {
	return h.s.mcpChanges.Snapshot()
}
func (h *mcpDiscoveryHost) CaptureModules(ctx context.Context) context.Context {
	return h.s.moduleRuntime.Capture(ctx)
}
func (h *mcpDiscoveryHost) ToolLanguage(ctx context.Context) string { return h.s.toolLanguage(ctx) }
func (h *mcpDiscoveryHost) VisibleTools(ctx context.Context, machine, session string, assistant, guest bool, visibility assistantwire.ToolVisibilityDecision, language string, watch bool) ([]proto.Tool, mcpdiscovery.TrackWatch, error) {
	var changed mcpdiscovery.TrackWatch
	if watch {
		changed = h.watchTrack(ctx, machine, session)
	}
	tools, err := h.s.sessionMCPToolsVisible(ctx, machine, session, assistant, guest, visibility, language)
	return tools, changed, err
}
func (h *mcpDiscoveryHost) GuardDiscoveryCursor(ctx context.Context, machine, session string, assistant bool, base string) (string, error) {
	// Open adds no visibility suffix here: discovery appends its catalog digest before the actual decision's suffix.
	return h.s.guardDiscoveryCursorChecked(ctx, machine, session, assistant, base, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen})
}
func (h *mcpDiscoveryHost) Heartbeat() time.Duration           { return mcpToolsHeartbeat }
func (h *mcpDiscoveryHost) WatchEvent(event string)            { noteMCPWatchEvent(event) }
func (h *mcpDiscoveryHost) Lang(ctx context.Context) i18n.Lang { return h.s.lang(ctx) }
