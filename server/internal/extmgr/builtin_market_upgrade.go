package extmgr

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/mailwire"
)

// builtinMarketUpgrade checks the catalog offer and the final plan against the
// full installation, including contributions the owner has switched off.
func (h *Manager) builtinMarketUpgrade(rec extension.MarketRecord, entry *extension.MarketEntry) bool {
	return h.builtinMarketUpgradePolicy(rec, entry, false)
}

// builtinAutoMarketUpgrade is the unattended first-handoff compatibility check:
// the explicit auto-handoff policy and persisted eligibility replace the
// manual AllowBuiltinHandoff gate.
func (h *Manager) builtinAutoMarketUpgrade(rec extension.MarketRecord, entry *extension.MarketEntry) bool {
	return h.builtinMarketUpgradePolicy(rec, entry, true)
}

func (h *Manager) builtinMarketUpgradePolicy(rec extension.MarketRecord, entry *extension.MarketEntry, auto bool) bool {
	if rec.ID == "" || !extension.IsOfficialMarket(rec.Spec) || !marketVerified(rec) || entry == nil || entry.Parsed == nil || entry.Replaces != "" {
		return false
	}
	m := entry.Parsed
	old := h.extensions.reg.SnapshotExact(m.ID)
	if old == nil || old.Full == nil || old.Full.ID != m.ID || old.Record.ID != m.ID || old.ReadOnly() {
		return false
	}
	// Built-ins may carry the host's version. Only after the first handoff do
	// both sides have a market data provider and comparable package versions.
	if old.Record.Source == extension.SourceBuiltin {
		if auto {
			if !h.autoHandoffEligible(old) {
				return false
			}
		} else if !h.extensions.reg.CanHandoffBuiltin(m.ID) {
			return false
		}
	} else {
		next := extension.Record{Origin: extension.MarketOrigin(rec.ID, m.ID), MarketKey: extension.Official.SigningKey, Version: m.Version}
		if !old.Record.VerifiedBuiltinPredecessor() || old.Record.Remote != nil || old.Full.Version != old.Record.Version ||
			!extension.NewerVersion(m.Version, old.Record.Version) || !next.AcceptsData(old.Record.DataProvider(), old.Record.Version) {
			return false
		}
	}
	if m.ID == githubwire.ID || m.ID == mailID {
		if m.ID == mailID && !mailHandoff(m) || m.ID == githubwire.ID && !githubHandoff(m) {
			return false
		}
		if !reflect.DeepEqual(old.Full.Connectors(), m.Connectors()) || !old.Record.Granted.Covers(m.Permissions) {
			return false
		}
	}
	if m.ID == imessagewire.ID && !archivedReaderHandoff(m, old.Record.Config) {
		return false
	}
	if old.Full.Runtime != nil && old.Full.Runtime.HTTP && (m.Runtime == nil || !m.Runtime.HTTP) {
		return false
	}
	if old.Full.Runtime.SpeaksRPC() && !m.Runtime.SpeaksRPC() {
		return false
	}
	if !coversNodeProgram(old.Full, m) {
		return false
	}
	needed := old.Full.Contributions()
	if len(needed) == 0 && old.Full.Runtime == nil && old.Full.NodeProgram() == nil {
		return false
	}
	for point, required := range needed {
		offered := m.Items(point)
		for _, id := range required {
			if !slices.Contains(offered, id) {
				return false
			}
		}
	}
	return !h.extensions.voiceStaysBuiltin(context.Background(), old) && !h.imessageStaysBuiltin(old)
}

func coversNodeProgram(old, next *extension.Manifest) bool {
	required := old.NodeProgram()
	if required == nil {
		return true
	}
	offered := next.NodeProgram()
	if offered == nil || required.Machines != offered.Machines || !slices.Equal(required.Systems(), offered.Systems()) ||
		required.HTTP && !offered.HTTP || required.SpeaksRPC() && !offered.SpeaksRPC() {
		return false
	}
	for platform := range required.Command.ByPlatform {
		if offered.Command.ByPlatform[platform] == "" {
			return false
		}
	}
	before, after := old.NodeMachines(), next.NodeMachines()
	return before != nil && after != nil && before.Items != nil && after.Items != nil &&
		reflect.DeepEqual(before.MinItems, after.MinItems) && reflect.DeepEqual(before.MaxItems, after.MaxItems) &&
		slices.Equal(slices.Sorted(slices.Values(before.Items.OS)), slices.Sorted(slices.Values(after.Items.OS)))
}

// builtinHandoffShape checks the host-owned shape without an installed manifest.
// Messages also uses it for inbox admission, independently of the upgrade path.
func builtinHandoffShape(id string, m *extension.Manifest) bool {
	if id != imessagewire.ID {
		return m.Runtime != nil && m.Runtime.HTTP
	}
	return m.ID == id && archivedReaderHandoff(m, nil)
}

func archivedReaderHandoff(manifest *extension.Manifest, saved json.RawMessage) bool {
	if !manifest.Runtime.SpeaksRPC() || manifest.Runtime.IsDeno() || manifest.Runtime.HTTP {
		return false
	}
	node := manifest.NodeProgram()
	if !node.SpeaksRPC() || node.HTTP || node.KeepRunning != "" && node.KeepRunning != extension.KeepLease || node.Machines != "machines" || !singleMachinePicker(manifest, "darwin", saved) {
		return false
	}
	if !localReaderPermissions(manifest) {
		return false
	}
	items := manifest.Connectors()
	if len(manifest.Contributes) != 1 || len(items) != 1 || items[0].ID != manifest.ID || items[0].SendsAsUser || len(items[0].ArchiveSources) != 0 {
		return false
	}
	return slices.Equal(slices.Sorted(slices.Values(items[0].Capabilities)), []string{"archive", "catalog", "events", "inbox", "machines", "status", "tools"}) &&
		slices.Equal(slices.Sorted(slices.Values(items[0].Kinds)), []string{"dm", "group"})
}

func localReaderPermissions(manifest *extension.Manifest) bool {
	allowed := extension.Permissions{Hub: []string{extension.ScopeMachinesRead}}
	node := manifest.Node
	return allowed.Covers(manifest.Permissions) && !manifest.Permissions.HubAPI && slices.Equal(manifest.Permissions.Hub, allowed.Hub) &&
		node.Permissions.Files && node.Permissions.MacOSPrivacy && len(node.Permissions.Network) == 0 && len(node.Secrets) == 0 &&
		len(manifest.Secrets) == 0 && len(manifest.Tools) == 0 && len(manifest.HostIntegrations) == 0 && manifest.Auth == nil
}

func singleMachinePicker(manifest *extension.Manifest, system string, saved json.RawMessage) bool {
	if !slices.Equal(manifest.Node.Systems(), []string{system}) {
		return false
	}
	schema, err := extension.ParseSchema(manifest.Configuration)
	if err != nil || schema == nil || len(schema.Fields) != 1 || schema.CheckSaved(saved) != nil {
		return false
	}
	field := schema.Fields[0]
	var defaults []string
	if len(field.Default) != 0 && (json.Unmarshal(field.Default, &defaults) != nil || len(defaults) != 0) {
		return false
	}
	return field.Name == manifest.Node.Machines && field.Type == "array" && field.Items != nil && field.Items.Format == "machine" &&
		slices.Equal(field.Items.OS, []string{system}) && field.MaxItems != nil && *field.MaxItems == 1 &&
		(field.MinItems == nil || *field.MinItems == 0) && !field.Required
}

// imessageTriageRulesExempt is the Registry.TriageRulesExempt policy for the Messages hand-off (#16271): only the
// imessage-shaped package that arrived from the market verified against the pinned official signing key may skip
// the generic triage_rules gate, because its inbox is admitted through the compiled-in Messages connector's own
// path. The manifest id and hand-off shape identify the slot but never prove the source: a dev directory, a browser
// upload, a remote plugin or a private-market package carrying the same id and shape is an ordinary inbox extension
// and must declare triage_rules like every other. Occupied/dormant slot identity is enforced separately by the
// hand-off and dormant-adoption checks (ErrIdentity), which this gate does not bypass.
func imessageTriageRulesExempt(m *extension.Manifest, source extension.Source, verifiedOfficial bool) bool {
	if m == nil || m.ID != imessagewire.ID || !builtinHandoffShape(imessagewire.ID, m) {
		return false
	}
	return source.Kind == "market" && verifiedOfficial
}

func (h *Manager) imessageStaysBuiltin(old *extension.Extension) bool {
	if old == nil || old.Record.ID != imessagewire.ID || old.Record.Source != extension.SourceBuiltin {
		return false
	}
	_, legacy := h.imessageSelection(old)
	return legacy
}

// voiceStaysBuiltin says whether the built-in voice extension has something its official package cannot take over,
// so no upgrade is offered and the hub keeps the built-in (#16264): a quota gateway's or Volcengine Speech's upstream
// (#1229), which only the built-in is given (voiceSpec), or a computer to archive calls on, which the package's first
// version does not write. A
// verified successor is past that choice: upgrading it again is the package's own update.
func (ps *extensions) voiceStaysBuiltin(ctx context.Context, old *extension.Extension) bool {
	if !ps.isVoice(old) {
		return false
	}
	return ps.voiceGatewayState(ctx) != nil || ps.voiceVolcSpec(ctx, false) != nil || ps.voiceDeepSeekSpec(ctx, false) != nil ||
		voiceArchiveSet(ps.reg.SavedConfig(old))
}

// The connector id owns the historical sealed login, even on a build
// without the module. Another extension cannot claim it by contribution.
func claimsGitHub(m *extension.Manifest) bool {
	return m.ID == githubwire.ID || slices.Contains(m.Items("connectors"), githubwire.ID)
}

func githubHandoff(m *extension.Manifest) bool {
	if m == nil || m.ID != githubwire.ID || !m.Runtime.SpeaksRPC() || m.Runtime.HTTP || m.Runtime.IsDeno() || m.Node != nil || len(m.Contributes) != 1 {
		return false
	}
	items := m.Connectors()
	if len(items) != 1 || items[0].ID != m.ID || items[0].SendsAsUser || len(items[0].WritePolicies) != 0 || len(items[0].ArchiveSources) != 0 {
		return false
	}
	allowed := extension.Permissions{GhLogin: true, Network: []string{"github.com", "api.github.com", "avatars.githubusercontent.com", "*.actions.githubusercontent.com"}}
	return allowed.Covers(m.Permissions) && m.Permissions.GhLogin && len(m.Secrets) == 0 && len(m.HostIntegrations) == 0 && len(m.Tools) == 0 && m.Auth == nil &&
		slices.Equal(slices.Sorted(slices.Values(items[0].Capabilities)), []string{"actions", "archive", "catalog", "events", "inbox", "login", "machines", "options", "recall", "settle", "status", "threads", "tools"})
}

func (h *Manager) trustedGitHub(rec extension.Record, m *extension.Manifest) bool {
	if rec.ID != githubwire.ID || rec.Remote != nil || !githubHandoff(m) || !rec.Granted.Covers(m.Permissions) {
		return false
	}
	if rec.Source == extension.SourceBuiltin {
		return rec.UsesPublicRuntime()
	}
	return h.signedOfficialPackage(rec)
}

func (h *Manager) signedOfficialPackage(rec extension.Record) bool {
	ctx, cancel := context.WithTimeout(context.Background(), moduleMarketWait)
	defer cancel()
	return officialPackage(rec, h.signedMarketSpec(ctx))
}

// Reserve both the installation and connector names, including in a build
// without the embedded program. Neither name grants access to a mailbox.
func claimsMail(m *extension.Manifest) bool {
	return m.ID == mailID || slices.Contains(m.Items("connectors"), mailID)
}

// The verified package must keep the exact read, write and archive capabilities.
func mailManifest() connector.Manifest {
	return connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapActions, connector.CapArchive, connector.CapStatus, connector.CapTools},
		AgentTools:    []string{"mail_*"},
		ConfirmAlways: []string{mailwire.ToolMove},
		VisibleWrites: []connector.VisibleWritePolicy{
			{
				Action:            mailwire.ToolSend,
				Audience:          connector.VisibleWriteAudienceHumanExternal,
				Format:            connector.VisibleWriteFormatPlain,
				VisibleTextFields: []string{"subject", "text", "html"},
			},
			{
				Action:   mailwire.ToolMove,
				Audience: connector.VisibleWriteAudienceOwnerInternal,
			},
		},
		Poll:  kbMailPoll,
		Proxy: true,
	}
}

func mailHandoff(m *extension.Manifest) bool {
	if m == nil || m.ID != mailID || !m.Runtime.SpeaksRPC() || m.Runtime.HTTP || m.Runtime.IsDeno() || m.Node != nil || len(m.Contributes) != 1 {
		return false
	}
	items := m.Connectors()
	if len(items) != 1 || items[0].ID != mailID || items[0].SendsAsUser {
		return false
	}
	allowed := extension.Permissions{Network: []string{"oauth2.googleapis.com", "gmail.googleapis.com", "login.microsoftonline.com", "imap.gmail.com", "smtp.gmail.com", "outlook.office365.com", "smtp.office365.com"}}
	return reflect.DeepEqual(connectorManifest(items[0]), mailManifest()) && allowed.Covers(m.Permissions) && len(m.Secrets) == 0 && len(m.HostIntegrations) == 0 && len(m.Tools) == 0 && m.Auth == nil
}

// A fresh installation may supply public contributions but may not inherit
// historical account secrets. Require the registry's verified predecessor.
func (h *Manager) trustedMail(ctx context.Context, p *extension.Extension) bool {
	if p == nil || !p.Record.Enabled || p.Record.Remote != nil || !p.Record.TrustedBuiltin() || !h.extensions.reg.ContributionProvider(ctx, p) || !mailHandoff(p.Manifest) || !p.Record.Granted.Covers(p.Full.Permissions) {
		return false
	}
	if p.Record.Source == extension.SourceBuiltin {
		return p.Record.UsesPublicRuntime()
	}
	return officialPackage(p.Record, h.signedMarketSpec(ctx))
}
