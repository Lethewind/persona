package node

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

var codexCapReadOnly = codex.CapabilityReadOnly

// Terminal launchers share the same native policy table as app-server turns.
type codexCapabilitySpec codex.PolicySpec

func codexCapabilitySpecFor(level codex.Capability) codexCapabilitySpec {
	return codexCapabilitySpec(codex.SpecFor(level))
}

func (s codexCapabilitySpec) cliReadOnlyArgs() []string {
	return codex.PolicySpec(s).CLIReadOnlyArgs()
}

// codexModeIsReadOnly reports whether mode maps to the Codex readonly capability.
func codexModeIsReadOnly(mode string) bool {
	return codex.ModeIsReadOnly(mode)
}

func (c *codexRemote) checkPermissionSupport(ctx context.Context, t remoteThread) {
	if t.parent != "" || !t.permissions.Probe(ctx, c.wire.Call, t.id) {
		return
	}
	c.mu.Lock()
	if cur, ok := c.threads[t.id]; ok && c.ready && cur.joined && !c.settingsUnsupported && cur.permissions.Revision() == t.permissions.Revision() {
		cur.permissions.Enable()
		c.threads[t.id] = cur
		c.unmanaged = true
	}
	c.mu.Unlock()
}

func (c *codexRemote) refreshPermissionSupport(ctx context.Context) bool {
	ok := codex.UnmanagedPermissions(ctx, c.wire.Call)
	c.mu.Lock()
	ok = ok && !c.settingsUnsupported
	changed := c.unmanaged != ok
	c.unmanaged = ok
	c.mu.Unlock()
	if changed {
		c.n.notifyCodex()
	}
	return ok
}

func (n *Node) codexPermissionEligible(id string, t remoteThread) bool {
	if !t.permissions.Supported() || !t.joined || t.provisional || t.parent != "" || t.archived || t.plan != nil || strings.Contains(id, subagentSep) || t.permissions.Mode() == "" {
		return false
	}
	if n.state != nil {
		st, _ := n.state.Get(id)
		if st.DispatchReadonly() || st.Guest() != nil || st.IsSubagent() || st.IsMain() || st.Origin() == originInbox || codexModeIsReadOnly(st.AppMode()) {
			return false
		}
	}
	return true
}

func (n *Node) codexPermissionRow(s *proto.Session, t remoteThread, unmanaged bool) {
	if s.Capabilities == nil || !s.Capabilities.Send || s.IsSubagent || !n.codexPermissionEligible(s.SessionID, t) {
		return
	}
	t.permissions.Project(s, unmanaged)
}

// thread/settings/update is for subsequent turns, never turn/settings/update
// or an answer to a pending request. Its empty result precedes application;
// only a fresh matching thread/settings/updated confirms the policy.
func (n *Node) changeCodexPermission(ctx context.Context, id string, c *codexRemote, t remoteThread, mode string, settings codex.ModelChange) error {
	if !t.permissions.CanChange(mode) || !n.codexPermissionEligible(id, t) || n.isAssistantSession(id) {
		return nodeassistant.CodexPermissionUnavailable(ctx)
	}
	if guest, _, _, _, _ := n.guests(nil).Resolve(id, ""); guest || !c.refreshPermissionSupport(ctx) {
		return nodeassistant.CodexPermissionUnavailable(ctx)
	}
	owner, live, ok := n.codexEffortThreadCtx(ctx, id)
	if !ok || owner != c || live.id != t.id || !n.codexPermissionEligible(id, live) || live.permissions.Revision() != t.permissions.Revision() {
		return nodeassistant.CodexPermissionUnavailable(ctx)
	}
	c.mu.Lock()
	cur, exists := c.threads[t.id]
	if !exists || !c.ready || !cur.joined || cur.plan != nil {
		c.mu.Unlock()
		return nodeassistant.CodexPermissionUnavailable(ctx)
	}
	change, ok := cur.permissions.Begin(t.permissions, mode, settings, cur.model, cur.effort, false)
	if !ok || !change.Needed() {
		c.mu.Unlock()
		if !ok {
			return nodeassistant.CodexPermissionUnavailable(ctx)
		}
		return nil
	}
	cur.revision++
	c.threads[t.id] = cur
	c.mu.Unlock()
	err := change.Update(ctx, c.wire.Call, t.id, c.done)
	c.mu.Lock()
	cur, exists = c.threads[t.id]
	var rejected *nodekit.CodexError
	refused := errors.As(err, &rejected)
	if refused && rejected.Code == -32601 {
		c.settingsUnsupported = true
		c.unmanaged = false
	}
	confirmed := cur.permissions.Finish(change, exists && c.ready && cur.joined, err, refused, cur.model, cur.effort)
	if exists {
		cur.revision++
		c.threads[t.id] = cur
	}
	c.mu.Unlock()
	defer n.notifyCodex()
	if refused && !cur.permissions.Uncertain() {
		return refusal("codex_refused", rejected.Error(), nil)
	}
	if !confirmed {
		return nodeassistant.CodexSettingsUnknown(ctx)
	}
	if mode == proto.ModeDefault && n.state != nil {
		n.state.ConfirmCodexDefault(id)
	}
	if !settings.Matches(cur.model, cur.effort) {
		return nodeassistant.CodexSettingsUnknown(ctx)
	}
	return nil
}
