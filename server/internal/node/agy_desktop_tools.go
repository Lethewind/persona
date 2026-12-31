package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

var (
	desktopVerifyTimeout  = 3 * time.Second
	desktopResolveTimeout = 4 * time.Second
	desktopOwnWaitTimeout = 500 * time.Millisecond
	desktopPublishTimeout = 2 * time.Second

	isDesktopAllowedTool                 = runtimeextras.IsDesktopAllowedTool
	desktopDisallowedToolMsg             = runtimeextras.DesktopDisallowedToolMsg
	desktopCompanionOfflineMsg           = runtimeextras.DesktopCompanionOfflineMsg
	desktopSessionUnavailableMsg         = runtimeextras.DesktopSessionUnavailableMsg
	webPublishVerifiedSessionRequiredMsg = runtimeextras.WebPublishVerifiedSessionRequiredMsg
	filterDesktopMCPTools                = runtimeextras.FilterDesktopMCPTools
	canonicalJSONSHA256                  = runtimeextras.CanonicalJSONSHA256
)

// detectAgyDesktopLineage reports whether process lineage line descends from an Antigravity Desktop host process.
// When isDesktop is true and conn is nil, a verified live Desktop host PID was found in line but no local
// antigravity-desktop companion is currently connected to vouch for conversations.
func (n *Node) detectAgyDesktopLineage(line []int) (conn *runtimeConn, runtimeIdx int, isDesktop bool) {
	if n == nil || len(line) < 2 {
		return nil, -1, false
	}
	if n.runtimes != nil {
		if h, idx := n.runtimes.localIn(line); h != nil && idx > 0 {
			if h.isAgyDesktopRuntime() {
				return h, idx, true
			}
			return nil, -1, false
		}
	}
	hosts := n.agyDesktopHostPIDs()
	if len(hosts) == 0 {
		return nil, -1, false
	}
	bestIdx := runtimeextras.EarliestLineageIndex(line, hosts)
	if bestIdx < 0 {
		return nil, -1, false
	}
	if n.runtimes != nil {
		if h, idx := n.runtimes.localAgyDesktopIn(line, hosts); h != nil && idx > 0 {
			return h, idx, true
		}
	}
	return nil, bestIdx, true
}

type desktopCallAuth struct {
	isDesktop  bool
	sessionID  string
	tier       string
	reason     string
	refusalMsg string
}

func (n *Node) logDesktopToolDecision(sessionID, tool, transport, tier, outcome string) {
	if n == nil {
		return
	}
	n.logf("agy desktop tool: session=%s tool=%s transport=%s tier=%s outcome=%s",
		short(sessionID), tool, transport, tier, outcome)
}

func (n *Node) canonicalDesktopSessionCandidate(h *runtimeConn, rawOrID string) string {
	var uniqueLive func(string) string
	if n.runtimes != nil {
		uniqueLive = func(suffix string) string { return n.runtimes.uniqueLiveSessionWithSuffix(h, suffix) }
	}
	return runtimeextras.CanonicalDesktopSessionCandidate(rawOrID, sessionassistant.UUIDPattern.MatchString, runtimeSessionID, uniqueLive)
}

// desktopToolConn adapts a root runtimeConn to the agy connection port.
type desktopToolConn struct {
	c *runtimeConn
}

func (a desktopToolConn) Generation() uint64 { return a.c.profileGeneration() }

func (a desktopToolConn) SupportsVerifySession() bool { return a.c.supportsVerifySession() }

func (a desktopToolConn) SupportsResolveCall() bool { return a.c.supportsResolveCall() }

func (a desktopToolConn) HasPeer() bool { return a.c.peer != nil }

func (a desktopToolConn) PeerCall(ctx context.Context, method string, params any, out any) error {
	return a.c.peer.Call(ctx, method, params, out)
}

// desktopToolDeps binds the node registry, environment and message helpers the
// Desktop authorization engine reads.
func (n *Node) desktopToolDeps() agy.DesktopToolDeps {
	return agy.DesktopToolDeps{
		RuntimesAvailable: n.runtimes != nil,
		VerifyTimeout:     func() time.Duration { return desktopVerifyTimeout },
		ResolveTimeout:    func() time.Duration { return desktopResolveTimeout },
		OwnWaitTimeout:    func() time.Duration { return desktopOwnWaitTimeout },
		PublishTimeout:    func() time.Duration { return desktopPublishTimeout },
		Now:               time.Now,

		EnvOfPID:        paneEnvOfPID,
		ConversationEnv: agyConversationEnv,
		EnvSessionID:    runtimeEnvSessionID,
		CanonicalCandidate: func(conn agy.DesktopToolConn, rawOrID string) string {
			return n.canonicalDesktopSessionCandidate(conn.(desktopToolConn).c, rawOrID)
		},

		OwnsLive: func(conn agy.DesktopToolConn, sessionID string) bool {
			if n.runtimes == nil {
				return false
			}
			return n.runtimes.ownsLive(conn.(desktopToolConn).c, sessionID)
		},
		OwnsLiveAtGen: func(conn agy.DesktopToolConn, sessionID string, gen uint64) bool {
			if n.runtimes == nil {
				return false
			}
			return n.runtimes.ownsLiveAtGen(conn.(desktopToolConn).c, sessionID, gen)
		},
		PublishDone: func() <-chan struct{} {
			if n.peer == nil {
				return nil
			}
			return n.publishSessionsSoon()
		},
		IsAssistant:   n.isAssistantSession,
		RuntimeAssist: n.runtimeAssistant,

		ResolveCandidate: runtimeextras.ResolveDesktopCandidate,
		ResolveCallParams: func(kind, toolName string, args json.RawMessage) any {
			return runtimeextras.DesktopResolveCallParams(kind, toolName, args)
		},

		AllowedTool:    isDesktopAllowedTool,
		DisallowedMsg:  desktopDisallowedToolMsg,
		OfflineMsg:     desktopCompanionOfflineMsg,
		UnavailableMsg: desktopSessionUnavailableMsg,
		LogDecision:    n.logDesktopToolDecision,
	}
}

func (n *Node) waitForDesktopLiveOwnership(ctx context.Context, h *runtimeConn, sessionID string) bool {
	if n == nil || n.runtimes == nil || h == nil || sessionID == "" {
		return false
	}
	return agy.DesktopToolWaitOwnership(n.desktopToolDeps(), ctx, desktopToolConn{c: h}, sessionID)
}

func (n *Node) syncDesktopPublishedSessions(ctx context.Context) {
	if n == nil || n.peer == nil {
		return
	}
	agy.DesktopToolSyncPublished(n.desktopToolDeps(), ctx)
}

func (n *Node) confirmDesktopSessionLiveAtGen(ctx context.Context, h *runtimeConn, sid string, gen uint64, wasOwned bool) bool {
	if n == nil || n.runtimes == nil || h == nil {
		return false
	}
	return agy.DesktopToolConfirmLiveAtGen(n.desktopToolDeps(), ctx, desktopToolConn{c: h}, sid, gen, wasOwned)
}

func (n *Node) verifyDesktopSessionLive(ctx context.Context, h *runtimeConn, sessionID string) (string, bool) {
	if n == nil || n.runtimes == nil || h == nil || sessionID == "" {
		return "", false
	}
	return agy.DesktopToolVerifySession(n.desktopToolDeps(), ctx, desktopToolConn{c: h}, sessionID)
}

func (n *Node) resolveDesktopCall(ctx context.Context, h *runtimeConn, kind, toolName string, args json.RawMessage) (string, uint64, bool) {
	if n == nil || n.runtimes == nil || h == nil || h.peer == nil || !h.supportsResolveCall() {
		return "", 0, false
	}
	return agy.DesktopToolResolveCall(n.desktopToolDeps(), ctx, desktopToolConn{c: h}, kind, toolName, args)
}

// authorizeDesktopCaller checks whether process lineage line belongs to an Antigravity Desktop conversation
// and, if so, enforces the Desktop allowlist and resolves a verified live session fail-closed.
func (n *Node) authorizeDesktopCaller(ctx context.Context, line []int, req sockRequest, claimed, transport string) desktopCallAuth {
	h, runtimeIdx, isDesktop := n.detectAgyDesktopLineage(line)
	var conn agy.DesktopToolConn
	if h != nil {
		conn = desktopToolConn{c: h}
	}
	auth := agy.DesktopToolAuthorize(n.desktopToolDeps(), ctx, agy.DesktopToolLineage{
		Line:       line,
		Conn:       conn,
		RuntimeIdx: runtimeIdx,
		IsDesktop:  isDesktop,
	}, agy.DesktopToolRequest{
		Name:              req.Name,
		Args:              req.Args,
		MCPConversationID: req.MCPConversationID,
	}, claimed, transport)
	return desktopCallAuth{
		isDesktop:  auth.IsDesktop,
		sessionID:  auth.SessionID,
		tier:       auth.Tier,
		reason:     auth.Reason,
		refusalMsg: auth.RefusalMsg,
	}
}
