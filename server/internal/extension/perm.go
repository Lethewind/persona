package extension

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Permissions are what a plugin asks for (docs/plans/plan-extensions.md "Key decisions"). The vocabulary is closed: a manifest naming
// a permission this hub does not know does not install, so nobody is shown one the hub cannot explain.
type Permissions struct {
	// Browser are the exact HTTPS origins browser.run may open in an extension's task space. Declared with
	// {"browser":{"sites":[...]}}; a browser.run grant without it keeps the old all-site behavior for one
	// compatibility release and is shown with a warning.
	Browser *BrowserPermission `json:"browser,omitempty"`
	// Network are the hosts it reaches ("api.example.com", "*.example.com"). Shown and recorded; the hub does not
	// enforce them yet.
	Network []string `json:"network,omitempty"`
	// HubAPI: it gets the hub's address and full token (PERSONA_HUB_URL, PERSONA_HUB_TOKEN). The old way: a manifest
	// naming Hub scopes gets a token of those only, whatever HubAPI says.
	HubAPI bool `json:"hub_api,omitempty"`
	// Hub are the parts of the hub's API it calls (HubScopes): it gets a token that opens those routes and no other.
	Hub []string `json:"hub,omitempty"`
	// LauncherKeys: it reads launchers' quota with their keys — never seeing them: the hub (or the machine with the
	// launcher) sends its requests, to the launcher's own gateway only (docs/extensions/extensions.md "Quota").
	LauncherKeys bool `json:"launcher_keys,omitempty"`
	// GhLogin: it asks the hub for the GitHub token of a computer's gh login (the one the user picks for the GitHub
	// connector), held in its memory only (docs/extensions/extensions.md "Permissions"). For the GitHub connector moved out of the hub.
	GhLogin bool `json:"gh_login,omitempty"`
	// UsageGateways: it reads the account list of the account-pool gateways among the hub's usage sources
	// (usage.gateway_accounts: accounts, their status and quota windows, from the hub's last read), never a key
	// (docs/extensions/extensions.md "Quota", docs/server/usage-windows.md "The gateway's account list").
	UsageGateways bool `json:"usage_gateways,omitempty"`
	// AgentRuntimes: its program is an agent runtime that connects to this machine's node (docs/integrations/runtimes.md); in a
	// sandbox it gets a socket in its run directory that leads to the node's runtime.sock and nowhere else (#5413).
	AgentRuntimes bool `json:"agent_runtimes,omitempty"`
	// ErrorReports: it is given the error and crash reports of the hub and the user's devices, scrubbed first
	// (contributes.error_reports, docs/extensions/extensions.md "Error reports").
	ErrorReports bool `json:"error_reports,omitempty"`
	// RoutineFacts allows a host routine to request briefing material for its date and language.
	RoutineFacts bool `json:"routine_facts,omitempty"`
	// MeetingAudio allows the manager to stream decoded meeting audio from this extension into the meeting recording
	// capture port and supply per-meeting endpoints when requested (contributes.meeting_audio).
	MeetingAudio bool `json:"meeting_audio,omitempty"`
	// AuthRelay: it is handed the authorization links the user's Agents stop at, the ones its contributes.auth_relay
	// names, to complete them with the account it is signed in with (docs/operations/auth-relay.md).
	AuthRelay bool `json:"auth_relay,omitempty"`
	// Storage is installation-scoped logical data, separate from credentials.
	Storage *StoragePermission `json:"storage,omitempty"`
	Secrets *SecretsPermission `json:"secrets,omitempty"`
}

var hostPattern = browsersite.HostPattern

func (p Permissions) validate() error {
	var errs []error
	if p.Browser != nil {
		if err := validateBrowser(p.Browser, p.Hub); err != nil {
			errs = append(errs, err)
		}
	}
	for _, h := range p.Network {
		if _, ok := ParseConfigNetwork(h); ok {
			continue // a settings field, held to the schema by the manifest (checkConfigured)
		}
		if !hostPattern.MatchString(h) || len(h) > 253 {
			errs = append(errs, fmt.Errorf("permissions.network: %q is not a host name (lowercase, no scheme, port or path; *. allowed first)", h))
		}
	}
	for _, s := range p.Hub {
		if _, ok := ScopeTitle(s); !ok {
			errs = append(errs, fmt.Errorf("permissions.hub: %q is not a scope of the hub's API (%s, %s<extension id>, %s<channel>)", s,
				strings.Join(HubScopes, ", "), ScopeCallPrefix, ScopeDeviceRelayPrefix))
		}
	}
	if err := p.Storage.validate(); err != nil {
		errs = append(errs, err)
	}
	if err := p.Secrets.validate(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// normalized is p with the browser origins, hosts and scopes sorted and once each.
func (p Permissions) normalized() Permissions {
	out := p
	if p.Browser != nil {
		out.Browser = normalizedBrowser(p.Browser)
	}
	out.Network = slices.Compact(slices.Sorted(slices.Values(p.Network)))
	out.Hub = slices.Compact(slices.Sorted(slices.Values(p.Hub)))
	out.Storage = p.Storage.normalized()
	if p.Secrets != nil {
		out.Secrets = &SecretsPermission{Keys: slices.Sorted(slices.Values(p.Secrets.Keys))}
	}
	return out
}

// FullHub says whether it gets the hub's full token: hub_api, the old way, without scopes.
func (p Permissions) FullHub() bool { return p.HubAPI && len(p.Hub) == 0 }

// HasAnyScope says whether p grants one of anyOf (true for none): by name, or through the legacy full-hub grant for a
// scope in every scope (InEveryScope). What an event of EventScopes needs.
func (p Permissions) HasAnyScope(anyOf []string) bool {
	if len(anyOf) == 0 {
		return true
	}
	return slices.ContainsFunc(anyOf, func(s string) bool {
		return p.FullHub() && InEveryScope(s) || slices.Contains(p.Hub, s)
	})
}

// Covers says whether p grants everything q asks (an upgrade asking for no more needs no new consent). The full token
// covers only inherited scope consent; named-only scopes and remote personal ledger reads need a grant naming them.
// Scopes never cover the full token.
func (p Permissions) Covers(q Permissions) bool {
	if q.FullHub() && !p.FullHub() || q.LauncherKeys && !p.LauncherKeys || q.GhLogin && !p.GhLogin ||
		q.UsageGateways && !p.UsageGateways || q.AgentRuntimes && !p.AgentRuntimes || q.ErrorReports && !p.ErrorReports ||
		q.RoutineFacts && !p.RoutineFacts ||
		q.MeetingAudio && !p.MeetingAudio ||
		q.AuthRelay && !p.AuthRelay || !p.Storage.covers(q.Storage) || len(q.Secrets.addedSince(p.Secrets)) != 0 || !p.browserCovers(q) {
		return false
	}
	for _, s := range q.Hub {
		if !p.coversScopeConsent(s) {
			return false
		}
	}
	for _, h := range q.Network {
		if !slices.Contains(p.Network, h) {
			return false
		}
	}
	return true
}

// A legacy full-hub reader retains its existing co-location path, but upgrading
// to a manifest that names assistant.entries.read must ask before enabling remote personal reads.
// agents.read covers agents.attention: the two events it opens are agents.read's too (#19435), so narrowing to it asks
// nothing new.
func (p Permissions) coversScopeConsent(scope string) bool {
	return slices.Contains(p.Hub, scope) || scope != ScopeAssistantEntriesRead && p.FullHub() && InEveryScope(scope) ||
		scope == ScopeAgentsAttention && slices.Contains(p.Hub, ScopeAgentsRead)
}

// nodeConsent is what the user agrees to of a program on computers: the systems it runs on, what it asks for there,
// and which secrets go to the computers.
type nodeConsent struct {
	Systems     []string        `json:"systems"`
	Permissions NodePermissions `json:"permissions"`
	Secrets     []string        `json:"secrets,omitempty"`
}

// secretNames are the secrets its computers get (none without a program).
func (r *NodeRuntime) secretNames() []string {
	if r == nil {
		return nil
	}
	return r.Secrets
}

func (r *NodeRuntime) consent() *nodeConsent {
	if r == nil {
		return nil
	}
	c := &nodeConsent{Systems: r.Systems(), Permissions: r.Permissions, Secrets: slices.Clone(r.Secrets)}
	c.Permissions.Network = slices.Compact(slices.Sorted(slices.Values(r.Permissions.Network)))
	slices.Sort(c.Secrets)
	return c
}

// Digest is what the user agrees to when installing: the permissions and whether it runs code, as a sha256 of their
// canonical JSON. Install and upgrade carry the digest of the preview the user saw, so what installs is what they saw.
// A plugin without a node program digests as it did before there were any (what installed plugins were granted holds),
// and so does one whose connectors do not send as the user.
func Digest(m *Manifest) string {
	return digestWithWebBundles(m, webBundleCapabilities(m))
}

func digestWithWebBundles(m *Manifest, pages []webBundleCapability) string {
	b, _ := json.Marshal(struct {
		RunsCode        bool         `json:"runs_code"`
		Permissions     Permissions  `json:"permissions"`
		Events          []string     `json:"events,omitempty"`
		Surfaces        []string     `json:"surfaces,omitempty"`
		Node            *nodeConsent `json:"node,omitempty"`
		Tools           []string     `json:"tools,omitempty"`
		SendsAsUser     []string     `json:"sends_as_user,omitempty"`
		OutboundSenders []string     `json:"outbound_senders,omitempty"`
		// SecretSchemes: supplying secret values is agreed to like a permission (empty for any other extension, so
		// their digests are what they were).
		SecretSchemes []string `json:"secret_schemes,omitempty"`
		// RepositoryHosts: being asked about the repositories and links on these hosts is agreed to like a permission
		// (empty for any other extension, so their digests are what they were).
		RepositoryHosts []string `json:"repository_hosts,omitempty"`
		// WebShells: rendering a custom Web/Desktop UI on the Hub origin is agreed to like a permission
		// (empty for any other extension, so their digests are what they were).
		WebShells []string `json:"web_shells,omitempty"`
		// AgentSkills: skills the Agents on every computer get too (skills[].agents, #16265) are agreed to like a
		// permission (empty for any other extension, so their digests are what they were).
		AgentSkills []string `json:"agent_skills,omitempty"`
		// MCPTools: each assistant tool's name, access (read/write) and whether coding Agents get it
		// (contributes.mcp_tools, #13401) are agreed to like a permission (empty for an extension without tools, so
		// every other digest is what it was).
		MCPTools []string `json:"mcp_tools,omitempty"`
		// Schedules: the ids of the declared scheduled jobs (contributes.schedules, #13402) are agreed to like a
		// permission (nil when there are none, so every other digest stays byte-identical).
		Schedules  []string              `json:"schedules,omitempty"`
		WebBundles []webBundleCapability `json:"web_bundles,omitempty"`
		// Uploads: the files each page takes from the user (contributes.ui[].upload, #29546) are agreed to like a
		// permission (nil when no page takes any, so every other digest stays byte-identical).
		Uploads []string `json:"uploads,omitempty"`
		// ConversationPanels: the side panels told which conversation is shown (contributes.ui[].conversation) are
		// agreed to like a permission (nil when there are none, so every other digest stays byte-identical).
		ConversationPanels []string `json:"conversation_panels,omitempty"`
		// LarkTokenKinds: supplying the access tokens of the user's Feishu / Lark apps (contributes.lark_token_providers)
		// is agreed to like a permission (nil for any other extension, so every other digest stays byte-identical).
		LarkTokenKinds []string `json:"lark_token_kinds,omitempty"`
		// DeploymentVerifierScopes: verifying deployments for these (environment, host/repository) pairs is agreed to
		// like a permission (nil for any other extension, so every other digest stays byte-identical).
		DeploymentVerifierScopes []string `json:"deployment_verifier_scopes,omitempty"`
		// QuickActions: the exact id, input bounds, audience, sources and occurrence requirement of every restricted
		// shortcut (nil for extensions without one, so every other digest stays byte-identical). The old shortcuts
		// surface alone never grants these.
		QuickActions []quickActionConsent `json:"quick_actions,omitempty"`
	}{m.Runtime != nil, m.Permissions.normalized(), m.Topics(), m.Surfaces(), m.NodeProgram().consent(), m.ToolsConsent(), sendsAsUserIDs(m), outboundSenderIDs(m),
		sortedSchemes(m), sortedRepositoryHosts(m), sortedWebShellIDs(m), agentSkillIDs(m), mcpToolConsent(m), scheduleIDs(m), pages, uploadConsent(m), conversationPanels(m),
		m.LarkTokenKinds(), m.DeploymentVerifierScopes(), quickActionConsents(m)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func AutoUpgradeNeedsConsent(current *Extension, next *Manifest) bool {
	if MorePermissions(current, next) {
		return true
	}
	granted := current.Record.GrantedDigest
	if granted == "" {
		granted = Digest(current.Full)
	}
	prior := webBundleCapabilities(current.Full)
	if digestWithWebBundles(next, prior) == granted {
		return false
	}
	return len(prior) == 0 || digestWithWebBundles(next, nil) != granted
}

// sortedSchemes are the schemes m's secret_providers claim, sorted: what the digest holds of them.
func sortedSchemes(m *Manifest) []string {
	out := slices.Clone(m.Schemes())
	slices.Sort(out)
	return slices.Compact(out)
}

// newSecretSchemes returns the secret_providers schemes m claims that old did not.
func newSecretSchemes(old, m *Manifest) []string {
	var had, out []string
	if old != nil {
		had = old.Schemes()
	}
	for _, s := range m.Schemes() {
		if !slices.Contains(had, s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// sortedRepositoryHosts are the hosts m's repository_providers claim, sorted: what the digest holds of them.
func sortedRepositoryHosts(m *Manifest) []string {
	out := slices.Clone(m.RepositoryHosts())
	slices.Sort(out)
	return slices.Compact(out)
}

// sortedWebShellIDs are the consent identities ("id:dir") of m's web_shells contributions, sorted: what the digest holds of them.
func sortedWebShellIDs(m *Manifest) []string {
	var out []string
	for _, ws := range m.WebShells() {
		key := string(ws.ID) + ":" + ws.Dir
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// agentSkillIDs are the ids of m's skills the Agents on every computer get too (Manifest.AgentSkills), sorted: what the
// digest holds of them.
func agentSkillIDs(m *Manifest) []string {
	var out []string
	for _, s := range m.AgentSkills() {
		out = append(out, s.ID)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// newAgentSkills are m's skills for the Agents on every computer that old did not give them (old nil: all of them): a
// skill that only the assistant had, or a new one.
func newAgentSkills(old, m *Manifest) []SkillItem {
	var had []string
	if old != nil {
		had = agentSkillIDs(old)
	}
	var out []SkillItem
	for _, s := range m.AgentSkills() {
		if !slices.Contains(had, s.ID) {
			out = append(out, s)
		}
	}
	return out
}

// agentSkillsLine is the line for skills the Agents on every computer get, each by its title (its id without one).
func agentSkillsLine(l i18n.Lang, title string, list []SkillItem) PermissionLine {
	names := make([]string, 0, len(list))
	for _, s := range list {
		name := s.Title
		if name == "" {
			name = s.ID
		}
		names = append(names, name)
	}
	return PermissionLine{Key: "skills_agents", Title: title,
		Detail: permissionText(l, "skills_agents_detail", i18n.Args{"names": strings.Join(names, permissionText(l, "list_separator"))})}
}

// newWebShells are m's web_shells whose consent identity ("id:dir") old did not declare (old nil: all of them).
func newWebShells(old, m *Manifest) []WebShellItem {
	var had []string
	if old != nil {
		had = sortedWebShellIDs(old)
	}
	var out []WebShellItem
	for _, ws := range m.WebShells() {
		if !slices.Contains(had, string(ws.ID)+":"+ws.Dir) {
			out = append(out, ws)
		}
	}
	return out
}

func webShellsLine(l i18n.Lang, title string, list []WebShellItem) PermissionLine {
	names := make([]string, 0, len(list))
	for _, ws := range list {
		names = append(names, ws.Name)
	}
	return PermissionLine{Key: "web_shells", Title: title,
		Detail: permissionText(l, "web_shells_detail", i18n.Args{"names": strings.Join(names, permissionText(l, "list_separator"))})}
}

func webBundlesLine(lang i18n.Lang, title string, pages []webBundleCapability) PermissionLine {
	var details []string
	for _, page := range pages {
		tier := "web_bundle_static"
		if page.Tier == wire.WebBundleTierPrivileged {
			tier = "web_bundle_privileged"
		}
		detail := permissionText(lang, tier, i18n.Args{"page": page.Page})
		var operations []string
		for _, action := range page.AllowedActions {
			policy := page.ActionMetadata[action]
			key := "web_bundle_action"
			switch {
			case policy.Verify == wire.WebBundleVerificationBiometric:
				key = "web_bundle_biometric"
			case policy.Verify == wire.WebBundleVerificationBiometricOrConfirm:
				key = "web_bundle_biometric_or_confirm"
			case policy.Destructive:
				key = "web_bundle_destructive"
			case policy.Confirm:
				key = "web_bundle_confirm"
			}
			if policy.Destructive && policy.Verify != "" {
				action = permissionText(lang, "web_bundle_destructive", i18n.Args{"action": action})
			}
			operations = append(operations, permissionText(lang, key, i18n.Args{"action": action}))
		}
		for _, query := range page.AllowedQueries {
			operations = append(operations, permissionText(lang, "web_bundle_query", i18n.Args{"query": query}))
		}
		if len(operations) > 0 {
			detail += permissionText(lang, "label_separator") + strings.Join(operations, permissionText(lang, "list_separator"))
		}
		details = append(details, detail)
	}
	return PermissionLine{Key: "web_bundles", Title: permissionText(lang, title), Detail: strings.Join(details, permissionText(lang, "sentence_separator"))}
}

// newLarkTokenKinds are the clouds m's lark_token_providers supply tokens for that old's did not (old nil: all of
// them).
func newLarkTokenKinds(old, m *Manifest) []string {
	var had []string
	if old != nil {
		had = old.LarkTokenKinds()
	}
	var out []string
	for _, k := range m.LarkTokenKinds() {
		if !slices.Contains(had, k) {
			out = append(out, k)
		}
	}
	return out
}

// newRepositoryHosts are the hosts m's repository_providers claim that old's did not (old nil: all of them).
func newRepositoryHosts(old, m *Manifest) []string {
	var had, out []string
	if old != nil {
		had = old.RepositoryHosts()
	}
	for _, h := range m.RepositoryHosts() {
		if !slices.Contains(had, h) && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// newDeploymentVerifierScopes are the deployment verifier scope keys m claims that old did not (old nil: all of them).
func newDeploymentVerifierScopes(old, m *Manifest) []string {
	var had, out []string
	if old != nil {
		had = old.DeploymentVerifierScopes()
	}
	for _, s := range m.DeploymentVerifierScopes() {
		if !slices.Contains(had, s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// sendsAsUserIDs are the ids of m's connectors that send as the user, sorted: what the digest holds of them.
func sendsAsUserIDs(m *Manifest) []string {
	var out []string
	for _, c := range m.SendsAsUser() {
		if !slices.Contains(out, c.ID) {
			out = append(out, c.ID)
		}
	}
	slices.Sort(out)
	return out
}

// newSendsAsUser are m's connectors that send as the user and that old did not declare so: a connector that sends in
// the user's name on its own, outside the write gate, is something to agree to again.
func newSendsAsUser(old, m *Manifest) []ConnectorItem {
	was := sendsAsUserIDs(old)
	var out []ConnectorItem
	for _, c := range m.SendsAsUser() {
		if !slices.Contains(was, c.ID) {
			out = append(out, c)
		}
	}
	return out
}

// sendsAsUserLine is the line for connectors that send as the user.
func sendsAsUserLine(l i18n.Lang, title string, list []ConnectorItem) PermissionLine {
	var names []string
	for _, c := range list {
		names = append(names, c.Name)
	}
	return PermissionLine{Key: "sends_as_user", Title: title,
		Detail: permissionText(l, "sends_as_user_detail", i18n.Args{"names": strings.Join(names, permissionText(l, "list_separator"))})}
}

// outboundSenderIDs are the ids of m's connectors declaring outbound_send, sorted: what the digest holds of them.
func outboundSenderIDs(m *Manifest) []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, c := range m.OutboundSenders() {
		if !slices.Contains(out, c.ID) {
			out = append(out, c.ID)
		}
	}
	slices.Sort(out)
	return out
}

// newOutboundSenders are m's connectors declaring outbound_send that old did not declare so.
func newOutboundSenders(old, m *Manifest) []ConnectorItem {
	was := outboundSenderIDs(old)
	var out []ConnectorItem
	for _, c := range m.OutboundSenders() {
		if !slices.Contains(was, c.ID) {
			out = append(out, c)
		}
	}
	return out
}

// outboundSendersLine is the line for connectors participating in outbound sender selection.
func outboundSendersLine(l i18n.Lang, title string, list []ConnectorItem) PermissionLine {
	var names []string
	for _, c := range list {
		names = append(names, c.Name)
	}
	return PermissionLine{Key: "outbound_send", Title: title,
		Detail: permissionText(l, "outbound_send_detail", i18n.Args{"names": strings.Join(names, permissionText(l, "list_separator"))})}
}

// toolsLine is the tools as the install screen shows them.
func toolsLine(l i18n.Lang, tools []ToolSpec, title string) PermissionLine {
	var what []string
	for i := range tools {
		what = append(what, tools[i].DescribeIn(l))
	}
	return PermissionLine{Key: "tools", Title: title,
		Detail: permissionText(l, "tools_detail", i18n.Args{"tools": strings.Join(what, permissionText(l, "list_separator"))})}
}

// NewTools are m's tools old did not install the same way (a new name, or from somewhere else).
func NewTools(old, m *Manifest) []ToolSpec {
	was := old.ToolsConsent()
	var out []ToolSpec
	for i := range m.Tools {
		if !slices.Contains(was, m.Tools[i].consent()) {
			out = append(out, m.Tools[i])
		}
	}
	return out
}

// PermissionLine is one line of what a plugin may do, as the install screen shows it.
type PermissionLine struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
}

// permissionText and permissionLine generate only hub-owned presentation text.
func permissionText(l i18n.Lang, key string, args ...i18n.Args) string {
	return i18n.T(l, "extension-permissions."+key, args...)
}

func permissionLine(l i18n.Lang, key string) PermissionLine {
	return PermissionLine{Key: key, Title: permissionText(l, key+"_title"), Detail: permissionText(l, key+"_detail")}
}

// secretProviderLine is the line for an extension that supplies the values of references of these schemes
// (secret_providers): it learns which of its references Persona uses, and for what.
func secretProviderLine(l i18n.Lang, title string, schemes []string) PermissionLine {
	shown := make([]string, len(schemes))
	for i, s := range schemes {
		shown[i] = s + "://"
	}
	return PermissionLine{Key: "secret_provider", Title: permissionText(l, title),
		Detail: permissionText(l, "secret_provider_detail", i18n.Args{"schemes": strings.Join(shown, permissionText(l, "list_separator"))})}
}

// larkTokenProviderLine is the line for an extension that supplies the access tokens of the user's apps on these
// clouds (lark_token_providers): Persona gives it the authorization codes and refresh tokens of the accounts the user
// connects, so it can act as those apps and accounts.
func larkTokenProviderLine(l i18n.Lang, title string, kinds []string) PermissionLine {
	shown := make([]string, len(kinds))
	for i, k := range kinds {
		shown[i] = permissionText(l, "lark_token_kind_"+k)
	}
	return PermissionLine{Key: "lark_token_provider", Title: permissionText(l, title),
		Detail: permissionText(l, "lark_token_provider_detail", i18n.Args{"kinds": strings.Join(shown, permissionText(l, "list_separator"))})}
}

// repositoryProviderLine is the line for an extension that is a code-hosting source on these hosts
// (repository_providers): Persona asks it about the addresses, repositories and links there, so it learns which ones
// the user adds.
func repositoryProviderLine(l i18n.Lang, title string, hosts []string) PermissionLine {
	return PermissionLine{Key: "repository_provider", Title: permissionText(l, title),
		Detail: permissionText(l, "repository_provider_detail", i18n.Args{"hosts": strings.Join(hosts, permissionText(l, "list_separator"))})}
}

// deploymentVerifierLine is the line for an extension that verifies deployments for these (environment, target)
// scopes: Persona sends repository, commit and optional PR URL to it for read-only deployment checks.
func deploymentVerifierLine(l i18n.Lang, title string, scopes []string) PermissionLine {
	shown := make([]string, len(scopes))
	for i, s := range scopes {
		shown[i] = formatDeploymentScope(s)
	}
	return PermissionLine{Key: "deployment_verifier", Title: permissionText(l, title),
		Detail: permissionText(l, "deployment_verifier_detail", i18n.Args{"scopes": strings.Join(shown, permissionText(l, "list_separator"))})}
}

// browserSitesLine is the disclosure beside browser.run: the exact origins an extension declared, or the warning
// for a legacy grant that has no declaration yet.
func browserSitesLine(l i18n.Lang, p Permissions) (PermissionLine, bool) {
	if !slices.Contains(p.normalized().Hub, ScopeBrowserRun) {
		return PermissionLine{}, false
	}
	browser := p.normalized().Browser
	if browser == nil {
		return permissionLine(l, "browser_sites_legacy"), true
	}
	return PermissionLine{Key: "browser_sites", Title: permissionText(l, "browser_sites_title"),
		Detail: permissionText(l, "browser_sites_detail", i18n.Args{"sites": strings.Join(browser.Sites, permissionText(l, "list_separator"))})}, true
}

// browserSitesAddedLine is what an upgrade adds or widens about browser.run's sites.
func browserSitesAddedLine(l i18n.Lang, old, current Permissions) (PermissionLine, bool) {
	old, current = old.normalized(), current.normalized()
	if !slices.Contains(current.Hub, ScopeBrowserRun) {
		return PermissionLine{}, false
	}
	if current.Browser == nil {
		if slices.Contains(old.Hub, ScopeBrowserRun) && old.Browser == nil {
			return PermissionLine{}, false
		}
		return permissionLine(l, "browser_sites_legacy"), true
	}
	if old.Browser == nil {
		if slices.Contains(old.Hub, ScopeBrowserRun) {
			return PermissionLine{}, false // a legacy all-site grant narrowed to named sites
		}
		return browserSitesLine(l, current)
	}
	var added []string
	for _, site := range current.Browser.Sites {
		if !slices.Contains(old.Browser.Sites, site) {
			added = append(added, site)
		}
	}
	if len(added) == 0 {
		return PermissionLine{}, false
	}
	return PermissionLine{Key: "browser_sites", Title: permissionText(l, "browser_sites_more_title"),
		Detail: permissionText(l, "browser_sites_detail", i18n.Args{"sites": strings.Join(added, permissionText(l, "list_separator"))})}, true
}

// nodeRunsCode is the line for a program that runs on the computers the user picks.
func nodeRunsCode(l i18n.Lang, r *NodeRuntime) PermissionLine {
	var on []string
	for _, sys := range r.Systems() {
		on = append(on, permissionText(l, "system_"+sys))
	}
	return PermissionLine{Key: "node_runs_code", Title: permissionText(l, "node_runs_code_title"),
		Detail: permissionText(l, "node_run_detail", i18n.Args{"systems": strings.Join(on, permissionText(l, "list_separator"))})}
}

// nodeLines are the lines of what r asks for on the computers, of all it asks (old nil) or what it asks more than old.
func nodeLines(l i18n.Lang, r, old *NodeRuntime) []PermissionLine {
	var out []PermissionLine
	if old == nil {
		out = append(out, nodeRunsCode(l, r))
	} else if slices.ContainsFunc(r.Systems(), func(sys string) bool { return !slices.Contains(old.Systems(), sys) }) {
		line := nodeRunsCode(l, r)
		line.Title = permissionText(l, "node_more_title")
		out = append(out, line)
	}
	var hosts []string
	for _, h := range r.consent().Permissions.Network {
		if old == nil || !slices.Contains(old.Permissions.Network, h) {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) > 0 {
		out = append(out, PermissionLine{Key: "node_network", Title: permissionText(l, "node_network_title"), Detail: strings.Join(hosts, permissionText(l, "list_separator"))})
	}
	if r.Permissions.Files && (old == nil || !old.Permissions.Files) {
		out = append(out, permissionLine(l, "node_files"))
	}
	if r.Permissions.MacOSPrivacy && (old == nil || !old.Permissions.MacOSPrivacy) {
		out = append(out, permissionLine(l, "node_macos_privacy"))
	}
	return out
}

// nodeSecrets are the titles of the secrets m sends to the computers that old (nil: none) did not.
func nodeSecrets(m, old *Manifest) []string {
	var out []string
	for _, name := range m.NodeProgram().secretNames() {
		if old.NodeProgram() != nil && slices.Contains(old.Node.Secrets, name) {
			continue
		}
		for _, s := range m.Secrets {
			if s.Name == name {
				out = append(out, s.Title)
			}
		}
	}
	return out
}

// ImpliedEventsLine is the line for the events an extension installed before they needed a scope keeps hearing through
// the extension manager's one-time implied grant (#19435): shown with its permissions so the owner can revoke it.
func ImpliedEventsLine(l i18n.Lang, topics []string) PermissionLine {
	var what []string
	for _, t := range topics {
		what = append(what, permissionText(l, "event_"+strings.ReplaceAll(t, ".", "_")))
	}
	return PermissionLine{Key: "implied_events", Title: permissionText(l, "implied_events_title"),
		Detail: permissionText(l, "implied_events_detail", i18n.Args{"events": strings.Join(what, permissionText(l, "sentence_separator"))})}
}

// NodeAdds says whether m's program on computers asks for more than old's: a first one, more systems, hosts,
// permissions or secrets sent to the computers.
func NodeAdds(old, m *Manifest) bool {
	return m.NodeProgram() != nil && (len(nodeLines(i18n.Default, m.Node, old.NodeProgram())) > 0 || len(nodeSecrets(m, old)) > 0)
}

// Explain is every line the user is shown before installing m.
func Explain(m *Manifest) []PermissionLine { return ExplainIn(i18n.Default, m) }

// ExplainIn generates permission disclosures without changing manifest or consent data.
func ExplainIn(l i18n.Lang, m *Manifest) []PermissionLine { return ExplainWith(l, m, nil) }

// ExplainWith is ExplainIn naming the address an installed extension's settings hold now (config, nil when not
// installed yet) for each "config:" entry of permissions.network.
func ExplainWith(l i18n.Lang, m *Manifest, config json.RawMessage) []PermissionLine {
	return explainWith(l, m, config, nil)
}

// ExplainWithTranslations is ExplainWith with the package's l10n translations applied to extension-authored
// contribution titles (the schedules job titles). The translations only localize the presentation lines; the
// manifest and the consent digest are not changed.
func ExplainWithTranslations(l i18n.Lang, m *Manifest, config json.RawMessage, ts Translations) []PermissionLine {
	return explainWith(l, m, config, ts)
}

func explainWith(l i18n.Lang, m *Manifest, config json.RawMessage, ts Translations) []PermissionLine {
	out := []PermissionLine{} // never null on the wire: nothing to agree to is an empty list
	if m.Runtime != nil {
		out = append(out, permissionLine(l, "runs_code"))
	}
	if hosts := m.Permissions.hostNames(); len(hosts) > 0 {
		out = append(out, PermissionLine{Key: "network", Title: permissionText(l, "network_title"),
			Detail: permissionText(l, "network_detail", i18n.Args{"hosts": strings.Join(hosts, permissionText(l, "list_separator"))})})
	}
	out = append(out, configuredLines(l, m, m.Permissions.ConfiguredNetworks(), config)...)
	if m.Permissions.FullHub() {
		out = append(out, permissionLine(l, "hub_api"))
	} else if hub := m.Permissions.normalized().Hub; len(hub) > 0 {
		out = append(out, hubLine(l, permissionText(l, "hub_title"), hub))
	}
	if line, ok := browserSitesLine(l, m.Permissions); ok {
		out = append(out, line)
	}
	if m.Permissions.LauncherKeys {
		out = append(out, permissionLine(l, "launcher_keys"))
	}
	if m.Permissions.GhLogin {
		out = append(out, permissionLine(l, "gh_login"))
	}
	if m.Permissions.UsageGateways {
		out = append(out, permissionLine(l, "usage_gateways"))
	}
	if m.Permissions.AgentRuntimes {
		out = append(out, permissionLine(l, "agent_runtimes"))
	}
	if m.Permissions.RoutineFacts {
		out = append(out, permissionLine(l, "routine_facts"))
	}
	if m.Permissions.MeetingAudio {
		out = append(out, permissionLine(l, "meeting_audio"))
	}
	if m.Permissions.ErrorReports {
		out = append(out, permissionLine(l, "error_reports"))
	}
	if grant := m.Permissions.Storage; grant != nil {
		out = append(out, storageLine(l, grant))
	}
	if grant := m.Permissions.Secrets; grant != nil {
		out = append(out, managedSecretsLine(l, grant.Keys))
	}
	if m.Permissions.AuthRelay {
		out = append(out, permissionLine(l, "auth_relay"))
	}
	if schemes := m.Schemes(); len(schemes) > 0 {
		out = append(out, secretProviderLine(l, "secret_provider_title", schemes))
	}
	if kinds := m.LarkTokenKinds(); len(kinds) > 0 {
		out = append(out, larkTokenProviderLine(l, "lark_token_provider_title", kinds))
	}
	if hosts := newRepositoryHosts(nil, m); len(hosts) > 0 {
		out = append(out, repositoryProviderLine(l, "repository_provider_title", repositoryHostTexts(l, m, hosts, config)))
	}
	if scopes := newDeploymentVerifierScopes(nil, m); len(scopes) > 0 {
		out = append(out, deploymentVerifierLine(l, "deployment_verifier_title", scopes))
	}
	if to := m.ContributesTo(); len(to) > 0 {
		out = append(out, PermissionLine{Key: "contributes_to", Title: permissionText(l, "contributes_title"),
			Detail: permissionText(l, "contributes_detail", i18n.Args{"names": strings.Join(to, permissionText(l, "list_separator"))})})
	}
	if chans := m.Channels(); len(chans) > 0 {
		var names []string
		for _, c := range chans {
			names = append(names, c.Name)
		}
		out = append(out, PermissionLine{Key: "channel", Title: permissionText(l, "channel_title"),
			Detail: permissionText(l, "channel_detail", i18n.Args{"names": strings.Join(names, permissionText(l, "list_separator"))})})
	}
	if sends := m.SendsAsUser(); len(sends) > 0 {
		out = append(out, sendsAsUserLine(l, permissionText(l, "sends_as_user_title"), sends))
	}
	if outbounds := m.OutboundSenders(); len(outbounds) > 0 {
		out = append(out, outboundSendersLine(l, permissionText(l, "outbound_send_title"), outbounds))
	}
	// What it can take back is shown, not agreed to: only here, never in the digest, in AddedIn or in MorePermissions, as a
	// recall happens only once the user asked for it on their own device.
	if recalls := m.Recalls(); len(recalls) > 0 {
		var names []string
		for _, c := range recalls {
			names = append(names, c.Name)
		}
		out = append(out, PermissionLine{Key: "recalls_sent", Title: permissionText(l, "recalls_sent_title"),
			Detail: permissionText(l, "recalls_sent_detail", i18n.Args{"names": strings.Join(names, permissionText(l, "list_separator"))})})
	}
	// What its program writes for the assistant to read is shown, like recalls not agreed to: package instructions and
	// skills are not either, and the user sees and switches each contribution in the extension's details.
	if m.HasDataContent() {
		out = append(out, permissionLine(l, "assistant_data"))
	}
	// Giving the hub its memory to filter by scene is shown, like recalls not agreed to: it hands the program nothing,
	// and what it already wrote for the assistant stops going in around the filter (memory_sources.go).
	if len(m.MemorySources()) > 0 {
		out = append(out, permissionLine(l, "memory_source"))
	}
	// Offering to move a computer's files elsewhere is shown, like recalls not agreed to here: nothing is handed to it
	// until the user picks items on a computer's disk map and confirms that offload (disk_offload.go).
	if len(m.DiskOffloads()) > 0 {
		out = append(out, permissionLine(l, "disk_offload"))
	}
	// Speaking for a cloud vendor is shown, like recalls not agreed to here: it lists the servers of the accounts the
	// user set it up with, and Persona asks it to change one only after the user confirmed that action
	// (cloud_hosts.go, docs/design/machine-cloud-ops.md).
	if len(m.CloudHosts()) > 0 {
		out = append(out, permissionLine(l, "cloud_hosts"))
	}
	if topics := m.Topics(); len(topics) > 0 {
		var what []string
		for _, t := range topics {
			what = append(what, permissionText(l, "event_"+strings.ReplaceAll(t, ".", "_")))
		}
		out = append(out, PermissionLine{Key: "events", Title: permissionText(l, "events_title"), Detail: strings.Join(what, permissionText(l, "sentence_separator"))})
	}
	if surfaces := m.Surfaces(); len(surfaces) > 0 {
		title := permissionText(l, "surfaces_title")
		if slices.Contains(surfaces, "capsule_card") {
			title = permissionText(l, "surfaces_external_title")
		}
		out = append(out, PermissionLine{Key: "ui_surfaces", Title: title, Detail: surfacesDetail(l, m, surfaces)})
	}
	if names := quickActionNames(m, nil); len(names) > 0 {
		out = append(out, PermissionLine{Key: "quick_actions", Title: permissionText(l, "quick_actions_title"),
			Detail: permissionText(l, "shortcuts_title") + strings.Join(names, permissionText(l, "list_separator"))})
	}
	if pages := webBundleCapabilities(m); len(pages) > 0 {
		out = append(out, webBundlesLine(l, "web_bundles_title", pages))
	}
	if shells := m.WebShells(); len(shells) > 0 {
		out = append(out, webShellsLine(l, permissionText(l, "web_shells_title"), shells))
	}
	if len(conversationPanels(m)) > 0 {
		out = append(out, conversationLine(l))
	}
	if ups := uploadItems(m, nil); len(ups) > 0 {
		out = append(out, uploadsLine(l, permissionText(l, "uploads_title"), ups))
	}
	if skills := m.AgentSkills(); len(skills) > 0 {
		out = append(out, agentSkillsLine(l, permissionText(l, "skills_agents_title"), skills))
	}
	var agentMCPTools []MCPToolItem
	for _, t := range m.MCPTools() {
		if mcpToolReachesAgents(t) {
			agentMCPTools = append(agentMCPTools, t)
		}
	}
	out = append(out, mcpToolLines(l, m.MCPTools(), agentMCPTools, false)...)
	if sections := m.PromptSections(); len(sections) > 0 {
		out = append(out, PermissionLine{Key: "prompt_sections",
			Title:  permissionText(l, "prompt_sections_title"),
			Detail: permissionText(l, "prompt_sections_detail")})
	}
	if jobs := m.Schedules(); len(jobs) > 0 {
		out = append(out, schedulesLine(l, ts, permissionText(l, "schedules_title"), jobs))
	}
	// Notification categories are shown but not agreed to: a category only labels alerts the notify scope (or the
	// hub_api full token) already allows, so they are deliberately not in the Digest struct, AddedWith or
	// MorePermissions — adding a category never asks the owner again. Each category still has its own contribution
	// switch, which later becomes the owner's mute for that kind of alert (#13402).
	if cats := m.NotificationCategories(); len(cats) > 0 {
		out = append(out, notificationCategoriesLine(l, ts, permissionText(l, "notification_categories_title"), cats))
	}
	if len(m.Secrets) > 0 {
		names := make([]string, 0, len(m.Secrets))
		for _, s := range m.Secrets {
			names = append(names, s.Title)
		}
		out = append(out, PermissionLine{Key: "secrets", Title: permissionText(l, "secrets_title"), Detail: strings.Join(names, permissionText(l, "list_separator"))})
	}
	out = append(out, entrySecretLines(l, m, nil, false)...)
	if len(m.Tools) > 0 {
		out = append(out, toolsLine(l, m.Tools, permissionText(l, "tools_title")))
	}
	if m.NodeProgram() != nil {
		out = append(out, nodeLines(l, m.Node, nil)...)
		if names := nodeSecrets(m, nil); len(names) > 0 {
			out = append(out, PermissionLine{Key: "node_secrets", Title: permissionText(l, "node_secrets_title"), Detail: strings.Join(names, permissionText(l, "list_separator"))})
		}
	}
	return out
}

// Added is what upgrading from old to m adds to what the plugin may do, in Explain's words: running a program when old
// ran none, the hosts and secrets old did not have, the hub's token or launchers' keys when old did not get them, the
// channels and the extensions it contributes to that old did not have, the connectors that send as the user
// that old did not, and the assistant tools that are new, turn a read into a write or are opened to coding Agents.
// Removing a tool, turning a write into a read or clearing the Agents flag asks nothing. Nil when nothing is added.
func Added(old, m *Manifest) []PermissionLine { return AddedIn(i18n.Default, old, m) }

// AddedIn generates only the permissions added by an upgrade, in the requested language.
func AddedIn(l i18n.Lang, old, m *Manifest) []PermissionLine { return AddedWith(l, old, m, nil) }

// AddedWith is AddedIn naming, for each "config:" entry it adds, the address the installed extension's saved settings
// hold (config, nil when there are none), as ExplainWith does.
func AddedWith(l i18n.Lang, old, m *Manifest, config json.RawMessage) []PermissionLine {
	return addedWith(l, old, m, config, nil)
}

// AddedWithTranslations is AddedWith with the new package's l10n translations applied to the added jobs' titles.
// It only localizes the presentation lines; the manifests and the consent digest are not changed.
func AddedWithTranslations(l i18n.Lang, old, m *Manifest, config json.RawMessage, ts Translations) []PermissionLine {
	return addedWith(l, old, m, config, ts)
}

func addedWith(l i18n.Lang, old, m *Manifest, config json.RawMessage, ts Translations) []PermissionLine {
	var out []PermissionLine
	if m.Runtime != nil && old.Runtime == nil {
		out = append(out, permissionLine(l, "runs_code"))
	}
	if more := NewTools(old, m); len(more) > 0 {
		out = append(out, toolsLine(l, more, permissionText(l, "tools_more_title")))
	}
	var hosts []string
	var configured []ConfiguredNetwork
	for _, h := range m.Permissions.normalized().Network {
		if slices.Contains(old.Permissions.Network, h) {
			continue
		}
		if c, ok := ParseConfigNetwork(h); ok {
			configured = append(configured, c) // agreed to again like any host (the consent digest has it as written)
		} else {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) > 0 {
		out = append(out, PermissionLine{Key: "network", Title: permissionText(l, "network_more_title"), Detail: strings.Join(hosts, permissionText(l, "list_separator"))})
	}
	out = append(out, configuredLines(l, m, configured, config)...)
	if m.Permissions.FullHub() && !old.Permissions.FullHub() {
		out = append(out, permissionLine(l, "hub_api"))
	} else if !m.Permissions.FullHub() {
		var more []string
		for _, s := range m.Permissions.normalized().Hub {
			if !old.Permissions.coversScopeConsent(s) {
				more = append(more, s)
			}
		}
		if len(more) > 0 {
			out = append(out, hubLine(l, permissionText(l, "hub_more_title"), more))
		}
	}
	if line, ok := browserSitesAddedLine(l, old.Permissions, m.Permissions); ok {
		out = append(out, line)
	}
	if m.Permissions.LauncherKeys && !old.Permissions.LauncherKeys {
		out = append(out, permissionLine(l, "launcher_keys"))
	}
	if m.Permissions.GhLogin && !old.Permissions.GhLogin {
		out = append(out, permissionLine(l, "gh_login"))
	}
	if m.Permissions.UsageGateways && !old.Permissions.UsageGateways {
		out = append(out, permissionLine(l, "usage_gateways"))
	}
	if m.Permissions.AgentRuntimes && !old.Permissions.AgentRuntimes {
		out = append(out, permissionLine(l, "agent_runtimes"))
	}
	if m.Permissions.RoutineFacts && !old.Permissions.RoutineFacts {
		out = append(out, permissionLine(l, "routine_facts"))
	}
	if m.Permissions.MeetingAudio && !old.Permissions.MeetingAudio {
		out = append(out, permissionLine(l, "meeting_audio"))
	}
	if m.Permissions.ErrorReports && !old.Permissions.ErrorReports {
		out = append(out, permissionLine(l, "error_reports"))
	}
	if !old.Permissions.Storage.covers(m.Permissions.Storage) {
		out = append(out, storageLine(l, m.Permissions.Storage))
	}
	if added := m.Permissions.Secrets.addedSince(old.Permissions.Secrets); len(added) != 0 {
		out = append(out, managedSecretsLine(l, added))
	}
	if m.Permissions.AuthRelay && !old.Permissions.AuthRelay {
		out = append(out, permissionLine(l, "auth_relay"))
	}
	if schemes := newSecretSchemes(old, m); len(schemes) > 0 {
		out = append(out, secretProviderLine(l, "secret_provider_more_title", schemes))
	}
	if kinds := newLarkTokenKinds(old, m); len(kinds) > 0 {
		out = append(out, larkTokenProviderLine(l, "lark_token_provider_more_title", kinds))
	}
	if hosts := newRepositoryHosts(old, m); len(hosts) > 0 {
		out = append(out, repositoryProviderLine(l, "repository_provider_more_title", repositoryHostTexts(l, m, hosts, config)))
	}
	if scopes := newDeploymentVerifierScopes(old, m); len(scopes) > 0 {
		out = append(out, deploymentVerifierLine(l, "deployment_verifier_more_title", scopes))
	}
	var to []string
	for _, owner := range m.ContributesTo() {
		if !slices.Contains(old.ContributesTo(), owner) {
			to = append(to, owner)
		}
	}
	if len(to) > 0 {
		out = append(out, PermissionLine{Key: "contributes_to", Title: permissionText(l, "contributes_more_title"),
			Detail: permissionText(l, "contributes_detail", i18n.Args{"names": strings.Join(to, permissionText(l, "list_separator"))})})
	}
	if chans := newChannels(old, m); len(chans) > 0 {
		var names []string
		for _, c := range chans {
			names = append(names, c.Name)
		}
		out = append(out, PermissionLine{Key: "channel", Title: permissionText(l, "channel_more_title"),
			Detail: permissionText(l, "channel_detail", i18n.Args{"names": strings.Join(names, permissionText(l, "list_separator"))})})
	}
	if sends := newSendsAsUser(old, m); len(sends) > 0 {
		out = append(out, sendsAsUserLine(l, permissionText(l, "sends_as_user_more_title"), sends))
	}
	if outbounds := newOutboundSenders(old, m); len(outbounds) > 0 {
		out = append(out, outboundSendersLine(l, permissionText(l, "outbound_send_more_title"), outbounds))
	}
	var topics []string
	for _, t := range m.Topics() {
		if !slices.Contains(old.Topics(), t) {
			topics = append(topics, permissionText(l, "event_"+strings.ReplaceAll(t, ".", "_")))
		}
	}
	if len(topics) > 0 {
		out = append(out, PermissionLine{Key: "events", Title: permissionText(l, "events_more_title"), Detail: strings.Join(topics, permissionText(l, "sentence_separator"))})
	}
	var surfaces []string
	for _, sl := range m.Surfaces() {
		if !slices.Contains(old.Surfaces(), sl) {
			surfaces = append(surfaces, sl)
		}
	}
	if len(surfaces) > 0 {
		out = append(out, PermissionLine{Key: "ui_surfaces", Title: permissionText(l, "surfaces_more_title"), Detail: surfacesDetail(l, m, surfaces)})
	}
	if names := quickActionNames(m, old); len(names) > 0 {
		out = append(out, PermissionLine{Key: "quick_actions", Title: permissionText(l, "quick_actions_more_title"),
			Detail: permissionText(l, "shortcuts_title") + strings.Join(names, permissionText(l, "list_separator"))})
	}
	if pages := expandedWebBundles(old, m); len(pages) > 0 {
		out = append(out, webBundlesLine(l, "web_bundles_more_title", pages))
	}
	if shells := newWebShells(old, m); len(shells) > 0 {
		out = append(out, webShellsLine(l, permissionText(l, "web_shells_more_title"), shells))
	}
	if len(conversationPanels(m)) > 0 && len(conversationPanels(old)) == 0 {
		out = append(out, conversationLine(l))
	}
	if ups := uploadItems(m, old); len(ups) > 0 {
		out = append(out, uploadsLine(l, permissionText(l, "uploads_more_title"), ups))
	}
	if skills := newAgentSkills(old, m); len(skills) > 0 {
		out = append(out, agentSkillsLine(l, permissionText(l, "skills_agents_more_title"), skills))
	}
	out = append(out, mcpToolLines(l, newMCPTools(old, m), newAgentMCPTools(old, m), true)...)
	if jobs := newSchedules(old, m); len(jobs) > 0 {
		out = append(out, schedulesLine(l, ts, permissionText(l, "schedules_more_title"), jobs))
	}
	var names []string
	for _, s := range newSecrets(old, m) {
		if slices.ContainsFunc(m.Secrets, func(fixed SecretSpec) bool { return fixed.Name == s.Name }) {
			names = append(names, s.Title)
		}
	}
	if len(names) > 0 {
		out = append(out, PermissionLine{Key: "secrets", Title: permissionText(l, "secrets_more_title"), Detail: strings.Join(names, permissionText(l, "list_separator"))})
	}
	out = append(out, entrySecretLines(l, m, old, true)...)
	if m.NodeProgram() != nil {
		out = append(out, nodeLines(l, m.Node, old.NodeProgram())...)
		if names := nodeSecrets(m, old); len(names) > 0 {
			out = append(out, PermissionLine{Key: "node_secrets", Title: permissionText(l, "node_secrets_more_title"), Detail: strings.Join(names, permissionText(l, "list_separator"))})
		}
	}
	return out
}

// newSecrets are m's fixed or entry-list secret declarations whose scope old did not declare. A fixed secret and a
// same-named entry-list secret are different scopes: the latter covers every current and future entry.
func newSecrets(old, m *Manifest) []SecretSpec {
	var oldFixed []SecretSpec
	if old != nil {
		oldFixed = old.Secrets
	}
	var out []SecretSpec
	for _, s := range m.Secrets {
		if !slices.ContainsFunc(oldFixed, func(o SecretSpec) bool { return o.Name == s.Name }) {
			out = append(out, s)
		}
	}
	schema, _ := ParseSchema(m.Configuration)
	for _, f := range schema.EntryListFields() {
		if !hasEntrySecretDeclaration(old, f.Secret.Name) {
			out = append(out, *f.Secret)
		}
	}
	return out
}

func hasEntrySecretDeclaration(m *Manifest, name string) bool {
	if m == nil {
		return false
	}
	schema, _ := ParseSchema(m.Configuration)
	return slices.ContainsFunc(schema.EntryListFields(), func(f Field) bool { return f.Secret.Name == name })
}

// entrySecretLines explains that one write-only, sealed secret belongs to every current and future entry. The key
// stays "secrets" so existing clients' generic permission renderer can show it.
func entrySecretLines(l i18n.Lang, m, old *Manifest, addedOnly bool) []PermissionLine {
	schema, _ := ParseSchema(m.Configuration)
	var out []PermissionLine
	for _, f := range schema.EntryListFields() {
		if addedOnly && hasEntrySecretDeclaration(old, f.Secret.Name) {
			continue
		}
		title := permissionText(l, "entry_secrets_title")
		if addedOnly {
			title = permissionText(l, "entry_secrets_more_title")
		}
		out = append(out, PermissionLine{Key: "secrets", Title: title, Detail: permissionText(l, "entry_secrets_detail",
			i18n.Args{"secret": f.Secret.Title, "list": f.Title})})
	}
	return out
}

// newChannels are m's channel contributions whose ids old does not contribute. A channel's messages reach the
// assistant as the owner's own (and can answer the owner's Agent asks), so a new one needs the user's consent.
func newChannels(old, m *Manifest) []channel.Item {
	var out []channel.Item
	for _, c := range m.Channels() {
		if !slices.ContainsFunc(old.Channels(), func(o channel.Item) bool { return o.ID == c.ID }) {
			out = append(out, c)
		}
	}
	return out
}

// quickActionNames lists the titles of new or changed quick actions (old=nil lists every one). A changed input,
// audience, source or occurrence constraint counts as new consent even when the action id and title stay the same.
func quickActionNames(m *Manifest, old *Manifest) []string {
	before := map[string]string{}
	if old != nil {
		for _, s := range old.Shortcuts() {
			if s.Quick != nil {
				before[s.ID] = QuickActionFingerprint(s)
			}
		}
	}
	var names []string
	for _, s := range m.Shortcuts() {
		if s.Quick == nil {
			continue
		}
		if old != nil && before[s.ID] == QuickActionFingerprint(s) {
			continue
		}
		names = append(names, s.Title)
	}
	return names
}

// surfacesDetail describes consented UI placements while preserving extension-authored titles.
func surfacesDetail(l i18n.Lang, m *Manifest, surfaces []string) string {
	var parts []string
	for _, name := range surfaces {
		if name == SurfaceShortcuts {
			var titles []string
			for _, s := range m.Shortcuts() {
				titles = append(titles, s.Title)
			}
			parts = append(parts, permissionText(l, "shortcuts_title")+strings.Join(titles, permissionText(l, "list_separator")))
			continue
		}
		sl, _ := Slot(name)
		var titles []string
		for _, u := range m.UIs() {
			if u.Placement == name {
				titles = append(titles, u.Title)
			}
		}
		parts = append(parts, permissionText(l, "slot_"+sl.Name)+permissionText(l, "label_separator")+strings.Join(titles, permissionText(l, "list_separator")))
	}
	return strings.Join(parts, permissionText(l, "sentence_separator"))
}

// configuredLines say what each "config:" entry lets the extension reach: the address the user writes in its
// settings, the one there now when config has it, and that http is allowed when the manifest says so.
func configuredLines(l i18n.Lang, m *Manifest, cs []ConfiguredNetwork, config json.RawMessage) []PermissionLine {
	var out []PermissionLine
	sc, _ := ParseSchema(m.Configuration)
	for _, c := range cs {
		field := c.Field
		listTitle := c.List
		if sc != nil {
			for _, f := range sc.Fields {
				if c.List == "" && f.Name == c.Field && f.Title != "" {
					field = f.Title
				}
				if c.List != "" && f.Name == c.List && f.EntryList() {
					if f.Title != "" {
						listTitle = f.Title
					}
					for _, sub := range f.Items.Fields {
						if sub.Name == c.Field && sub.Title != "" {
							field = sub.Title
						}
					}
				}
			}
		}
		var hosts []string
		for _, t := range configuredTargets(c, config) {
			host := net.JoinHostPort(t.Host, t.Port)
			if !slices.Contains(hosts, host) {
				hosts = append(hosts, host)
			}
		}
		now := permissionText(l, "network_config_unset")
		if len(hosts) > 0 {
			now = strings.Join(hosts, permissionText(l, "list_separator"))
		}
		key := "network_config_detail"
		if c.HTTP {
			key = "network_config_detail_http"
		}
		args := i18n.Args{"field": field, "host": now}
		if c.List != "" {
			key = "network_config_entries_detail"
			if c.HTTP {
				key = "network_config_entries_detail_http"
			}
			args["list"] = listTitle
		}
		out = append(out, PermissionLine{Key: "network_config", Title: permissionText(l, "network_config_title"),
			Detail: permissionText(l, key, args)})
	}
	return out
}

// conversationPanels are the ids of m's side panels that are told which conversation is shown (UIItem.Conversation),
// sorted.
func conversationPanels(m *Manifest) []string {
	var out []string
	for _, u := range m.UIs() {
		if u.Conversation {
			out = append(out, u.ID)
		}
	}
	slices.Sort(out)
	return out
}

func conversationLine(l i18n.Lang) PermissionLine {
	return PermissionLine{Key: "conversation_panel", Title: permissionText(l, "conversation_panel_title"), Detail: permissionText(l, "conversation_panel_detail")}
}

// uploadConsent is what the digest holds of the files m's pages take: each page's id, extensions, size limit and file
// count, sorted (nil when none takes any).
func uploadConsent(m *Manifest) []string {
	var out []string
	for _, u := range uploadItems(m, nil) {
		out = append(out, fmt.Sprintf("%s:%s:%d:%d", u.ID, strings.Join(u.Upload.Accept, ","), u.Upload.MaxBytes, UploadFiles(u.Upload)))
	}
	slices.Sort(out)
	return out
}

// uploadItems are m's ui contributions that take files, leaving out those old already took as they are now (nil: all).
func uploadItems(m *Manifest, old *Manifest) []UIItem {
	var out []UIItem
	for _, u := range m.UIs() {
		if u.Upload == nil {
			continue
		}
		if old != nil && slices.ContainsFunc(old.UIs(), func(o UIItem) bool {
			return o.ID == u.ID && o.Upload != nil && uploadCovers(o.Upload, u.Upload)
		}) {
			continue
		}
		out = append(out, u)
	}
	return out
}

// uploadCovers says whether agreeing to was takes in now: the same or more extensions, no smaller limits.
func uploadCovers(was, now *UIUpload) bool {
	for _, a := range now.Accept {
		if !slices.Contains(was.Accept, a) {
			return false
		}
	}
	return now.MaxBytes <= was.MaxBytes && UploadFiles(now) <= UploadFiles(was)
}

// uploadsLine says which files each page takes: its title, the extensions and the size limit.
func uploadsLine(l i18n.Lang, title string, items []UIItem) PermissionLine {
	var parts []string
	for _, u := range items {
		parts = append(parts, permissionText(l, "uploads_item", i18n.Args{"page": u.Title,
			"types": strings.Join(u.Upload.Accept, permissionText(l, "list_separator")), "size": uploadSize(u.Upload.MaxBytes)}))
	}
	return PermissionLine{Key: "uploads", Title: title, Detail: strings.Join(parts, permissionText(l, "sentence_separator"))}
}

// uploadSize is a size limit in the largest whole unit (200 MB, 1 GB, 512 KB, 12 bytes as "12 B").
func uploadSize(n int) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GB", n>>30)
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", (n+(1<<20)-1)>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", (n+(1<<10)-1)>>10)
	}
	return fmt.Sprintf("%d B", n)
}
