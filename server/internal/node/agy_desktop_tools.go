package node

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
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
	return runtimeextras.CanonicalDesktopSessionCandidate(rawOrID, uuidRe.MatchString, runtimeSessionID, uniqueLive)
}

func (n *Node) waitForDesktopLiveOwnership(ctx context.Context, h *runtimeConn, sessionID string) bool {
	if n == nil || n.runtimes == nil || h == nil || sessionID == "" {
		return false
	}
	if n.runtimes.ownsLive(h, sessionID) {
		return true
	}
	deadline := time.Now().Add(desktopOwnWaitTimeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return n.runtimes.ownsLive(h, sessionID)
		case <-time.After(5 * time.Millisecond):
		}
		if n.runtimes.ownsLive(h, sessionID) {
			return true
		}
	}
	return n.runtimes.ownsLive(h, sessionID)
}

func (n *Node) syncDesktopPublishedSessions(ctx context.Context) {
	if n == nil || n.peer == nil {
		return
	}
	done := n.publishSessionsSoon()
	timer := time.NewTimer(desktopPublishTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (n *Node) confirmDesktopSessionLiveAtGen(ctx context.Context, h *runtimeConn, sid string, gen uint64, wasOwned bool) bool {
	if !n.waitForDesktopLiveOwnership(ctx, h, sid) || !n.runtimes.ownsLiveAtGen(h, sid, gen) {
		return false
	}
	if !wasOwned {
		n.syncDesktopPublishedSessions(ctx)
	}
	return n.runtimes.ownsLiveAtGen(h, sid, gen)
}

func (n *Node) verifyDesktopSessionLive(ctx context.Context, h *runtimeConn, sessionID string) (string, bool) {
	if n == nil || n.runtimes == nil || h == nil || sessionID == "" {
		return "", false
	}
	gen := h.profileGeneration()
	wasOwned := n.runtimes.ownsLiveAtGen(h, sessionID, gen)
	if !h.supportsVerifySession() || h.peer == nil {
		return sessionID, wasOwned
	}
	callCtx, cancel := context.WithTimeout(ctx, desktopVerifyTimeout)
	defer cancel()
	var reply struct {
		Active    bool   `json:"active"`
		SessionID string `json:"session_id"`
	}
	if err := h.peer.Call(callCtx, "session.verify", map[string]any{"session_id": sessionID}, &reply); err != nil || !reply.Active || h.profileGeneration() != gen {
		return "", false
	}
	resolved := strings.TrimSpace(reply.SessionID)
	if resolved == "" {
		resolved = sessionID
	}
	if !n.confirmDesktopSessionLiveAtGen(ctx, h, resolved, gen, wasOwned) {
		return "", false
	}
	return resolved, true
}

func (n *Node) resolveDesktopCall(ctx context.Context, h *runtimeConn, kind, toolName string, args json.RawMessage) (string, uint64, bool) {
	if n == nil || n.runtimes == nil || h == nil || h.peer == nil || !h.supportsResolveCall() {
		return "", 0, false
	}
	params := runtimeextras.DesktopResolveCallParams(kind, toolName, args)
	gen := h.profileGeneration()
	callCtx, cancel := context.WithTimeout(ctx, desktopResolveTimeout)
	defer cancel()
	var reply struct {
		SessionID string `json:"session_id"`
		Matches   int    `json:"matches"`
	}
	if err := h.peer.Call(callCtx, "session.resolve_call", params, &reply); err != nil {
		return "", 0, false
	}
	sid := strings.TrimSpace(reply.SessionID)
	if reply.Matches != 1 || sid == "" || h.profileGeneration() != gen {
		return "", 0, false
	}
	if !n.confirmDesktopSessionLiveAtGen(ctx, h, sid, gen, n.runtimes.ownsLiveAtGen(h, sid, gen)) {
		return "", 0, false
	}
	return sid, gen, true
}

// authorizeDesktopCaller checks whether process lineage line belongs to an Antigravity Desktop conversation
// and, if so, enforces the Desktop allowlist and resolves a verified live session fail-closed.
func (n *Node) authorizeDesktopCaller(ctx context.Context, line []int, req sockRequest, claimed, transport string) desktopCallAuth {
	h, runtimeIdx, isDesktop := n.detectAgyDesktopLineage(line)
	if !isDesktop {
		return desktopCallAuth{}
	}
	tool := compat.MCPToolIdentity(req.Name)
	if tool != "" && !isDesktopAllowedTool(tool) {
		n.logDesktopToolDecision("", tool, transport, "", "tool_not_allowed")
		return desktopCallAuth{isDesktop: true, reason: "tool_not_allowed", refusalMsg: desktopDisallowedToolMsg(tool)}
	}
	if h == nil {
		n.logDesktopToolDecision("", tool, transport, "", "companion_offline")
		return desktopCallAuth{isDesktop: true, reason: "companion_offline", refusalMsg: desktopCompanionOfflineMsg(tool)}
	}

	sawAnyEnv := false
	envRaw := ""
	envSID := ""
	for i := runtimeIdx - 1; i >= 0; i-- {
		env := paneEnvOfPID(line[i])
		if len(env) == 0 {
			continue
		}
		sawAnyEnv = true
		if raw := strings.TrimSpace(env[agyConversationEnv]); raw != "" {
			envRaw = raw
			break
		}
		if sid := runtimeEnvSessionID(env); sid != "" {
			envSID = sid
			break
		}
	}

	candidate, tier, failReason, resolvedGen, resolvedViaCall := runtimeextras.ResolveDesktopCandidate(
		runtimeIdx, transport, envRaw, envSID, req.MCPConversationID, sawAnyEnv, h.supportsResolveCall(),
		func(raw string) string { return n.canonicalDesktopSessionCandidate(h, raw) },
		func(kind string) (string, uint64, bool) {
			var args json.RawMessage
			if kind == "mcp" {
				args = req.Args
			}
			return n.resolveDesktopCall(ctx, h, kind, tool, args)
		},
	)
	fail := func(reason string) desktopCallAuth {
		n.logDesktopToolDecision(candidate, tool, transport, tier, reason)
		return desktopCallAuth{isDesktop: true, tier: tier, reason: reason, refusalMsg: desktopSessionUnavailableMsg(tool)}
	}
	if failReason != "" {
		return fail(failReason)
	}

	if candidate == "" {
		return fail("session_inactive_or_ambiguous")
	}
	if claimed != "" && claimed != candidate {
		return fail("cross_session_spoof")
	}
	if n.isAssistantSession(candidate) || n.runtimeAssistant(candidate) {
		return fail("session_inactive_or_ambiguous")
	}

	if !resolvedViaCall {
		verified, ok := n.verifyDesktopSessionLive(ctx, h, candidate)
		if !ok {
			return fail("session_inactive_or_ambiguous")
		}
		candidate = verified
		if claimed != "" && claimed != candidate {
			return fail("cross_session_spoof")
		}
	} else if !n.runtimes.ownsLiveAtGen(h, candidate, resolvedGen) {
		return fail("session_inactive_or_ambiguous")
	}

	n.logDesktopToolDecision(candidate, tool, transport, tier, "allowed")
	return desktopCallAuth{
		isDesktop: true,
		sessionID: candidate,
		tier:      tier,
		reason:    "allowed",
	}
}
