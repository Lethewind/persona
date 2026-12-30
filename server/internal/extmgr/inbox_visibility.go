package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// inboxVisibilityForConnectors gives a plugin only the boundary for a connector it contributes. Chat ids stay in
// manager.json and the initialize call; they are not copied into the extension registry's persisted settings.
func inboxVisibilityForConnectors(cfg *assistantwire.InboxVisibilityConfig, connectors []extension.ConnectorItem) json.RawMessage {
	for _, c := range connectors {
		if cfg.AppliesTo(c.ID) {
			raw, _ := json.Marshal(cfg)
			return raw
		}
	}
	return nil
}

// InboxVisibilityProvider reports positive provider-side enforcement: the legacy Lark gateway has its own preflight
// wrapper, and every other connector declares CapInboxVisibility.
func (h *Manager) InboxVisibilityProvider(source string) bool {
	if source == "lark" {
		return true
	}
	if h == nil || h.connectors == nil {
		return false
	}
	c := h.connectors.Get(source)
	return c != nil && c.Manifest().Has(connector.CapInboxVisibility)
}

// InboxSourceRules returns the Inbox rules the connector registered as source supplies, if it supplies any.
func (h *Manager) InboxSourceRules(source string) (connectorwire.InboxSourceRules, bool) {
	return h.connectors.InboxSourceRules(source)
}

// ExtensionDisplayName returns the localized display name of extension id, or "" when unknown.
func (h *Manager) ExtensionDisplayName(id string, l i18n.Lang) string {
	if h == nil || id == "" || h.extensions == nil || h.extensions.reg == nil {
		return ""
	}
	p := h.extensions.reg.GetExact(id)
	if p == nil || p.Full == nil {
		return ""
	}
	return strings.TrimSpace(p.L10n.Name(l, p.Full.Name))
}

// inboxVisibilityConfigApplies reports whether the Inbox visibility control actively blocks source: a non-empty
// control (direct chats or an explicit chat list) that applies to the source. It reads only the config value and is
// safe to call from lock-free readers.
func inboxVisibilityConfigApplies(cfg *assistantwire.InboxVisibilityConfig, source string) bool {
	return cfg != nil && (cfg.DirectChats || len(cfg.Chats) > 0) && cfg.AppliesTo(source)
}

// inboxVisibilityBlocksSource pauses a selected source with no provider-side preflight. Result filtering cannot undo a
// body read or a KB copy, so this decision is made before collection, archive enumeration and history calls.
func (h *Manager) inboxVisibilityBlocksSource(source string) bool {
	if h == nil || h.cfg == nil {
		return false
	}
	return inboxVisibilityConfigApplies(h.cfg.Inbox.Visibility, source) && !h.InboxVisibilityProvider(source)
}

// imessageVisibilityBlockedLockFree is the V term for the lock-free Messages readers (imessageHeld and the
// nodes.call content gate). It reads the visibility config directly (config is an allowed lock-free input) and
// combines it with the provider-capability bit published in Manager.imessageSwitchRecord by the single derivation
// under connectorChange(imessage).mu. It never calls connector.Registry.Get/All/Enabled and takes no Registry lock:
// the capability is a property of the registered connector's manifest and changes only at registration/replacement,
// each of which re-derives the record. Before the first record exists the capability defaults to false (no positive
// provider preflight), the fail-closed direction for a blocking config.
func (h *Manager) imessageVisibilityBlockedLockFree() bool {
	if h == nil || h.cfg == nil {
		return false
	}
	if !inboxVisibilityConfigApplies(h.cfg.Inbox.Visibility, imessagewire.ID) {
		return false
	}
	rec := h.imessageSwitch.Load()
	return rec == nil || !rec.visibilityCapable
}

func (h *Manager) inboxVisibilitySubscriptionAllowed(id, backing string) bool {
	if h == nil || h.cfg == nil {
		return true
	}
	cfg := h.cfg.Inbox.Visibility
	if cfg == nil || !cfg.DirectChats && len(cfg.Chats) == 0 || !cfg.AppliesTo(id) && !cfg.AppliesTo(backing) {
		return true
	}
	return h.InboxVisibilityProvider(backing)
}

// enforceIMessageVisibility also stops its background Watch loop, which otherwise constructs unread DM context before
// Collect is called. The user's stored Hand-to-Persona choice is not rewritten; the runtime source simply stays off.
func (h *Manager) enforceIMessageVisibility() {
	if h == nil || h.connectors == nil || !h.inboxVisibilityBlocksSource(imessagewire.ID) {
		return
	}
	ctx := context.Background()
	if err := h.imessageSettingsMu.lock(ctx); err != nil {
		return
	}
	defer h.imessageSettingsMu.unlock()
	if s := h.imessageSurfaceLocked(); s != nil {
		h.setIMessageAI(ctx, s, false)
	}
}

// validateInboxVisibilityCapabilities closes the rolling-upgrade gap before an older provider can start its source
// loops. JSON unknown-field tolerance would otherwise ignore the new boundary and collect bodies before the manager's
// tool fallback or stored-item quarantine could run. Empty controls preserve legacy provider initialization.
func validateInboxVisibilityCapabilities(cfg *assistantwire.InboxVisibilityConfig, connectors []extension.ConnectorItem) error {
	if cfg == nil || !cfg.DirectChats && len(cfg.Chats) == 0 {
		return nil
	}
	for _, c := range connectors {
		if !cfg.AppliesTo(c.ID) {
			continue
		}
		capable := false
		for _, capability := range c.Capabilities {
			capable = capable || capability == string(connector.CapInboxVisibility)
		}
		if !capable {
			return fmt.Errorf("connector %s does not declare %s; refusing source startup with private-chat visibility", c.ID, connector.CapInboxVisibility)
		}
	}
	return nil
}

// inboxVisibilityInitializeConfig also carries the boundary inside the extension's existing config object. The
// An extension's plugin kit can read it there without changing shared SDK build inputs; the top-level protocol field remains
// available to generated-SDK extensions. Neither representation is persisted in the extension registry.
func inboxVisibilityInitializeConfig(config, visibility json.RawMessage) (json.RawMessage, error) {
	if len(visibility) == 0 {
		return config, nil
	}
	values := map[string]json.RawMessage{}
	if len(config) != 0 {
		if err := json.Unmarshal(config, &values); err != nil {
			return nil, fmt.Errorf("extension config for inbox visibility: %w", err)
		}
		if values == nil {
			values = map[string]json.RawMessage{}
		}
	}
	values["inbox_visibility"] = visibility
	return json.Marshal(values)
}
