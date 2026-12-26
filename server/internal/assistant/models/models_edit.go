package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type ModelPatch struct {
	Revision       *int64          `json:"revision"`
	Provider       json.RawMessage `json:"provider"`
	Model          json.RawMessage `json:"model"`
	Effort         json.RawMessage `json:"effort"`
	PermissionMode json.RawMessage `json:"permission_mode"`
	// Runtime is accepted and ignored, whatever its value: an older app still sends the main chat's "cli" or
	// "agentsdk", and every assistant conversation runs on Claude Code's CLI.
	Runtime json.RawMessage `json:"runtime"`
	// ConfigDir: the main chat's profile for new conversations (#4633), private (stored as none) or legacy.
	ConfigDir json.RawMessage `json:"config_dir"`
	// Orchestrator: Planner & Executor role overrides when Model is an Antigravity Orchestrator model.
	Orchestrator json.RawMessage `json:"orchestrator"`
	// Candidates is {mode, custom} for an API purpose, or null to use only its binding (an extension's own lists).
	Candidates json.RawMessage `json:"candidates"`
	// Fallbacks is a launcher purpose's optional ordered backup model chain; null or [] clears it.
	Fallbacks json.RawMessage `json:"fallbacks"`
	// Pool: optional node execution pool reference for core purposes (purpose_pools.go); null or "" clears it.
	Pool json.RawMessage `json:"pool"`
	// Disabled switches a purpose off (true) or back on (false or null): only one ModelPurpose.CanDisable marks
	// (triage_operations.go).
	Disabled json.RawMessage `json:"disabled"`
}

func PatchModel(b assistantwire.ModelBinding, in ModelPatch) (assistantwire.ModelBinding, error) {
	if in.Provider != nil {
		var provider string
		if string(in.Provider) != "null" {
			if err := json.Unmarshal(in.Provider, &provider); err != nil {
				return b, i18n.Err("assistant-models.err_provider_type")
			}
		}
		if provider != b.Provider {
			b.Model, b.Effort, b.PermissionMode = "", "", ""
			b.Orchestrator = proto.OrchestratorConfig{}
		}
	}
	for _, f := range []struct {
		raw json.RawMessage
		dst *string
	}{{in.Provider, &b.Provider}, {in.Model, &b.Model}, {in.Effort, &b.Effort}, {in.PermissionMode, &b.PermissionMode}, {in.ConfigDir, &b.ConfigDir}} {
		if f.raw == nil {
			continue
		}
		if string(f.raw) == "null" {
			*f.dst = ""
			continue
		}
		var v string
		if err := json.Unmarshal(f.raw, &v); err != nil {
			return b, i18n.Err("assistant-models.err_field_type")
		}
		if v == "" || strings.TrimSpace(v) != v || strings.ContainsAny(v, "\r\n\x00") || len(v) > 512 {
			return b, i18n.Err("assistant-models.err_field_invalid")
		}
		*f.dst = v
	}
	if in.Model != nil {
		if proto.IsOrchestratorModelID(b.Model) && in.Effort == nil {
			b.Effort = ""
		} else if b.Model != "" && !proto.IsOrchestratorModelID(b.Model) && in.Orchestrator == nil {
			b.Orchestrator = proto.OrchestratorConfig{}
		}
	}
	if in.Orchestrator != nil {
		if string(in.Orchestrator) == "null" {
			b.Orchestrator = proto.OrchestratorConfig{}
		} else {
			var o proto.OrchestratorConfig
			if err := json.Unmarshal(in.Orchestrator, &o); err != nil {
				return b, i18n.Err("assistant-models.err_field_type")
			}
			b.Orchestrator = o.Value()
		}
	}
	if err := b.Orchestrator.Validate(); err != nil {
		return b, err
	}
	if !(&b.Orchestrator).Empty() && b.Model != "" && !proto.IsOrchestratorModelID(b.Model) {
		return b, errors.New("orchestrator planner and executor settings require an Orchestrator model")
	}
	if b.Effort != "" && proto.IsOrchestratorModelID(b.Model) {
		return b, i18n.Err("assistant-models.err_effort_unsupported")
	}
	if err := checkExternalPurpose(b); err != nil {
		return b, err
	}
	if b.ConfigDir != "" && !slices.Contains(assistantConfigDirs, b.ConfigDir) {
		return b, i18n.Err("assistant-models.err_config_dir_invalid")
	}
	if b.ConfigDir == assistantConfigDirPrivate {
		b.ConfigDir = "" // the default, stored as none
	}
	return b, nil
}

var (
	errInboxAgentLauncher   = i18n.Err("assistant-models.err_inbox_agent_launcher")
	errLarkAgentLauncher    = i18n.Err("assistant-models.err_lark_agent_launcher")
	errOrchestratorOverride = i18n.Err("rpc-errors.orchestrator_override_unsupported")
)

// headlessPurpose reports whether p launches an assistant-style headless conversation (assistant, assistant.main,
// schedule, task.*, assistant.supervise, meeting.room, inbox.agent, lark.agent).
func headlessPurpose(p ModelPurpose) bool {
	return p.Kind == "launcher" && (p.LaunchForm() == "headless" || p.CategoryID == "assistant")
}

// The agy@ namespace belongs to node-managed accounts. A shell entry or a
// configured wrapper cannot claim one by name, even if it reports a supported agent.
func validProfileOrigin(l proto.Launcher, agent string) bool {
	if l.Source != proto.AgyProfileSource && !strings.HasPrefix(l.Name, "agy@") {
		return true
	}
	return l.IsAgyProfile() && agent == "agy" && !l.RemoteAgent && l.External == nil && l.Path == "" && l.ShellKind == ""
}

// inboxLauncherCompatible reports whether one machine's launcher entry l (running resolved agent) is allowed to
// execute the Inbox AI twin (origin:inbox). Only non-runtime Claude Code, Codex, and TRAE CLI launchers, plus a
// verified built-in Antigravity companion that explicitly advertises InboxPolicy, are permitted.
func inboxLauncherCompatible(l proto.Launcher, agent string) bool {
	src := compat.Source(l.Source)
	if src == proto.SourceClaudeDesktop || src == proto.SourceCodexApp || !validProfileOrigin(l, agent) {
		return false
	}
	if RuntimeSource(l.Source) {
		return dispatchcap.CompanionAgent(agent) && l.BuiltinCompanion && l.Assistant && l.InboxPolicy
	}
	return dispatchcap.NativeInbox(agent)
}

// inboxProviderCompatible reports whether launcher-kind provider v is compatible with inbox.agent (origin:inbox).
func inboxProviderCompatible(p ModelPurpose, v ModelProvider) bool {
	if !strings.HasPrefix(v.ID, "launcher.") {
		return false
	}
	src := compat.Source(v.Source)
	if src == proto.SourceClaudeDesktop || src == proto.SourceCodexApp {
		return false
	}
	if v.inboxMachines != nil {
		if p.MachineID == "" {
			return len(v.inboxMachines) > 0
		}
		return slices.Contains(v.inboxMachines, p.MachineID)
	}
	if RuntimeSource(v.Source) {
		return false
	}
	return dispatchcap.NativeInbox(v.Agent)
}

func traexChatPurpose(id string) bool {
	return dispatchcap.TraexChatPurpose(id)
}

// reviewCodeProviderCompatible reports whether launcher-kind provider v supports enforced read-only code reviews:
// Claude Code, Codex, and companion-backed Antigravity (agy). Desktop apps, no-mode agents (traex, omp),
// work-only agents (pi, cursor), launchers whose permission modes omit plan, and non-companion runtimes are refused.
func reviewCodeProviderCompatible(p ModelPurpose, v ModelProvider) bool {
	if !strings.HasPrefix(v.ID, "launcher.") {
		return false
	}
	src := compat.Source(v.Source)
	if src == proto.SourceClaudeDesktop || src == proto.SourceCodexApp {
		return false
	}
	if v.PermissionModes != 0 && !PermissionModeSupported(v.Agent, v.PermissionModes, proto.ModePlan) {
		return false
	}
	if dispatchcap.NativeReview(v.Agent) {
		return !RuntimeSource(v.Source)
	}
	if !dispatchcap.CompanionAgent(v.Agent) {
		return false
	}
	if v.builtinCompanion || src == proto.HostAgy {
		return true
	}
	if src != "persona" {
		return false
	}
	if p.MachineID != "" {
		return slices.Contains(v.companionMachines, p.MachineID)
	}
	return len(v.companionMachines) > 0
}

// reviewPlanProviderCompatible reports whether provider v can serve review.plan over direct HTTP API:
// either an API-kind provider (excluding unconfigured legacy.* connections lacking credentials) or a
// Persona-managed Messages launcher with both BaseURL and credentials configured. Pure CLI launchers
// and desktop apps are rejected.
func reviewPlanProviderCompatible(v ModelProvider, stored []StoredLauncher) bool {
	if v.Kind == "api" {
		if strings.HasPrefix(v.ID, "legacy.") {
			return v.HasKey
		}
		return true
	}
	if v.Kind == "launcher" {
		for _, l := range stored {
			if v.ID == "launcher."+l.Name {
				return MessagesAPI(l.API) && l.LaunchBaseURL() != "" && (v.HasKey || l.KeySealed != "")
			}
		}
	}
	return false
}

// ModelProviderCompatible is the shared purpose and machine scope used by model settings and launcher pickers.
func (c *Component) ModelProviderCompatible(p ModelPurpose, v ModelProvider, stored []StoredLauncher) bool {
	if ExternalProvider(v.ID) {
		return false // a persisted main-chat pick is not a purpose configuration
	}
	if v.Kind == proto.KindFallback {
		return c.fallbackProviderCompatibleWith(p, v, nil, stored, nil, false)
	}
	if src := compat.Source(v.Source); src == proto.SourceClaudeDesktop || src == proto.SourceCodexApp {
		return p.ID == "agent.new" // desktop apps only open interactive new sessions, never headless or model.run
	}
	if p.ID == PurposeReviewPlan {
		return reviewPlanProviderCompatible(v, stored)
	}
	compatible := v.Kind == p.Kind
	if p.Kind == "launcher" && v.Kind == "api" { // a direct Messages API provider starts Claude on its gateway (#2455)
		compatible = strings.HasPrefix(v.ID, "launcher.") && MessagesAPI(v.API)
	}
	if p.Kind == "api" && v.Kind == "launcher" {
		// Claude Code, Codex, and Antigravity launchers can answer on the main chat's computer via model.run with
		// zero-tool isolation (#5823, #12027); a managed launcher with a Messages gateway is called over HTTP, as
		// before. Among runtime-backed launchers, only the verified built-in Antigravity companion is admitted. With
		// no main chat computer set it stays offered when at least one computer supports model.run, and its status
		// says to choose one.
		managed := false
		for _, l := range stored {
			if v.ID == "launcher."+l.Name && c.RegisteredOn(l, p.MachineID) {
				managed = true
				compatible = !l.Local && MessagesAPI(l.API) || modelRunAgentSupported(l.AgentType()) && (p.MachineID == "" || c.ScopeReason(l, p.MachineID) == "")
				break
			}
		}
		if !managed {
			if v.modelRunMachines != nil {
				if p.MachineID == "" {
					compatible = len(v.modelRunMachines) > 0
				} else {
					compatible = slices.Contains(v.modelRunMachines, p.MachineID)
				}
			} else {
				compatible = v.modelRunSupported() &&
					(p.MachineID == "" || len(v.Machines) == 0 || slices.Contains(v.Machines, p.MachineID))
			}
		}
	}
	if p.Kind == "plugin" {
		compatible = v.ID == p.ID
	}
	if compatible && headlessPurpose(p) && v.Kind == "launcher" {
		switch p.ID {
		case kb.PurposeMeetingRoom:
			// Claude Code only, enforced below by claudeCodeProvider + non-runtime check.
		case PurposeAgent:
			compatible = inboxProviderCompatible(p, v)
		default:
			// assistant, assistant.main, schedule, task.*, assistant.supervise, lark.agent.
			// Older nodes can run TRAE for Inbox only. Require an advertised assistant backend on the target.
			if dispatchcap.UsesChatModes(v.Agent) {
				compatible = !RuntimeSource(v.Source) && traexChatPurpose(p.ID) && (slices.Contains(v.assistantMachines, p.MachineID) || p.MachineID == "" && len(v.assistantMachines) > 0)
				break
			}
			if v.Agent == "cursor" {
				compatible = !RuntimeSource(v.Source) && dispatchcap.CursorAssistantPurpose(p.ID) && (slices.Contains(v.assistantMachines, p.MachineID) || p.MachineID == "" && len(v.assistantMachines) > 0)
				break
			}
			compatible = dispatchcap.HeadlessAgent(v.Agent)
			if compatible && (dispatchcap.NeedsAssistantBackend(v.Agent) || RuntimeSource(v.Source)) {
				if v.assistantCheckedMachines != nil {
					if p.MachineID != "" && slices.Contains(v.assistantCheckedMachines, p.MachineID) {
						compatible = slices.Contains(v.assistantMachines, p.MachineID)
					}
				} else if v.assistantMachines != nil {
					if p.MachineID == "" {
						compatible = len(v.assistantMachines) > 0
					} else {
						compatible = slices.Contains(v.assistantMachines, p.MachineID)
					}
				}
			}
		}
	}
	if compatible && p.ID == kb.PurposeMeetingRoom { // Claude Code or opt-in verified GuestIsolation runtime (models_room.go)
		compatible = claudeCodeProvider(v, stored) || roomGuestProviderCompatible(p, v)
	}
	if compatible && p.ID == PurposeReviewCode && v.Kind == "launcher" {
		compatible = reviewCodeProviderCompatible(p, v)
	}
	if compatible && p.Kind == "launcher" && len(v.Machines) > 0 && p.MachineID != "" {
		compatible = slices.Contains(v.Machines, p.MachineID)
	}
	if compatible && p.Kind == "launcher" && p.MachineID != "" {
		for _, l := range stored {
			if v.ID == "launcher."+l.Name && c.RegisteredOn(l, p.MachineID) {
				compatible = c.ScopeReason(l, p.MachineID) == ""
				break
			}
		}
	}
	return compatible
}

// ModelLauncherCompatible applies the shared provider rule to the current, merged launcher on one machine. Unlike
// the global discovery table, this includes new shell launchers, hub.json wrappers and a runtime's current caps.
func (c *Component) ModelLauncherCompatible(p ModelPurpose, l assistantwire.ConfiguredLauncher, stored []StoredLauncher) bool {
	if !validProfileOrigin(l.Launcher, cmp.Or(l.AgentType, l.Agent)) {
		return false
	}
	if proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource {
		return p.ID == "assistant" && p.MachineID != "" && ExternalLauncherError(l.Launcher) == nil
	}
	// A local launcher registered on another computer says nothing of this computer's launcher of the name.
	stored = slices.DeleteFunc(slices.Clone(stored), func(s StoredLauncher) bool { return !c.RegisteredOn(s, p.MachineID) })
	v := ModelProvider{ID: "launcher." + l.Name, Kind: "launcher", Source: l.Source, Agent: cmp.Or(l.AgentType, l.Agent), Model: l.Model, PermissionModes: l.PermissionModes, builtinCompanion: l.BuiltinCompanion, modelRun: l.ModelRun, remoteAgent: l.RemoteAgent, driver: l.Driver}
	for _, managed := range stored {
		if managed.Name == l.Name {
			v.Kind, v.API = managed.Kind, managed.API
			if v.Kind == "" {
				v.Kind = "launcher"
			}
			break
		}
	}
	if v.Kind == "launcher" {
		v.Agent = viewAgent(LauncherView{Name: l.Name, Agent: v.Agent})
	}
	if dispatchcap.UsesChatModes(v.Agent) && dispatchcap.UsesChatModes(l.Agent) && l.Assistant && !RuntimeSource(l.Source) {
		v.assistantMachines = []string{cmp.Or(p.MachineID, "_")}
	}
	if v.Agent == "cursor" && l.Agent == "cursor" && l.Assistant && !RuntimeSource(l.Source) {
		v.assistantMachines = []string{cmp.Or(p.MachineID, "_")}
	}
	runtime := RuntimeSource(l.Source)
	if p.ID == kb.PurposeMeetingRoom {
		if runtime || dispatchcap.CompanionAgent(v.Agent) {
			if !guestIsolatedLauncher(l.Launcher) {
				return false
			}
			v.guestMachines = []string{cmp.Or(p.MachineID, "_")}
			v.Agent = ""
		}
	}
	if p.ID == PurposeAgent && v.Kind == "launcher" {
		if runtime || dispatchcap.CompanionAgent(v.Agent) {
			if !(dispatchcap.CompanionAgent(v.Agent) && l.BuiltinCompanion && l.Assistant && l.InboxPolicy) {
				return false
			}
			v.inboxMachines = []string{cmp.Or(p.MachineID, "_")}
		} else if !inboxLauncherCompatible(l.Launcher, v.Agent) {
			return false
		}
	} else if headlessPurpose(p) && p.ID != kb.PurposeMeetingRoom && (runtime || v.Kind == "launcher" && dispatchcap.NeedsAssistantBackend(v.Agent)) {
		if !l.Assistant {
			return false
		}
		// A runtime's assistant capability is explicit and does not depend on which agent it embeds.
		v.Agent = ""
	}
	return c.ModelProviderCompatible(p, v, stored)
}

func effortLevelsForKind(kind string) []string {
	return dispatchcap.EffortLevels(kind, "", false, false)
}

func effortLevelsForPurpose(kind string, provider *ModelProvider, agent string) []string {
	if provider == nil {
		return dispatchcap.EffortLevels(kind, agent, kind == "launcher", false)
	}
	return dispatchcap.EffortLevels(kind, cmp.Or(agent, provider.Agent), provider.Kind == "launcher", provider.Source == "persona" && MessagesAPI(provider.API))
}

func permissionModesForAgent(agent string, listed proto.PermissionModeSet) []string {
	return dispatchcap.PermissionModes(agent, listed)
}

func PermissionModeSupported(agent string, listed proto.PermissionModeSet, mode string) bool {
	return dispatchcap.PermissionModeSupported(agent, listed, mode)
}

func PermissionModeSupportedForPurpose(purpose, agent string, listed proto.PermissionModeSet, mode string) bool {
	return dispatchcap.PermissionModeSupportedForPurpose(purpose, agent, listed, mode)
}

func (s *Component) TargetMachineLauncher(ctx context.Context, machine, name string) (assistantwire.ConfiguredLauncher, bool) {
	if name == "" || machine == "" {
		return assistantwire.ConfiguredLauncher{}, false
	}
	ctx = WithUnhidden(ctx, name)
	find := func(merged []assistantwire.ConfiguredLauncher) (assistantwire.ConfiguredLauncher, bool) {
		return s.targetFromLaunchers(ctx, machine, name, merged)
	}
	var seen []proto.Launcher
	foundMachine := false
	launchers, devices := s.zshrcLaunchersRead(ctx, false)
	for _, m := range launchers {
		if m.MachineID == machine {
			seen = m.Launchers
			foundMachine = true
			break
		}
	}
	// In-scope managed API providers (e.g. Messages API backing Claude Code) shadow same-named zshrc launchers in
	// machineLaunchersFrom without being emitted as non-API launchers; resolve a matching one with hub.json
	// overrides before falling back to live discovery.
	managedInScope := false
	if m, ok := s.ManagedNamed(ctx, name); ok && !proto.IsExternalLauncher(m.Name) && s.usableOnAsking(ctx, m, machine, false) {
		managedInScope = true
		if m.Kind == "api" {
			merged := SessionLaunchers([]assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{
				Name: m.Name, BaseURL: m.BaseURL, Model: m.Model, Source: "persona", Agent: m.AgentType(),
			}}}, s.host.Hello(ctx).Models.Launchers[machine])
			if l, ok := find(merged); ok {
				return l, true
			}
		}
	}
	cachedKnown := foundMachine && (name == "claude" || managedInScope || slices.ContainsFunc(seen, func(l proto.Launcher) bool { return l.Name == name }))
	_, snapshot := inheritanceSnapshotFrom(ctx)
	if cachedKnown || snapshot {
		if l, ok := find(s.pickerLaunchersSeen(ctx, machine, seen, false, devices...)); ok || snapshot {
			return l, ok
		}
	}
	// When the cached machine snapshot does not contain name (or machine is absent from the cache), query the live
	// node through pickerLaunchers (bypassing the positive cache and backfilling on success) so newly added launchers
	// on machine are validated against their real capabilities and hub.json overrides rather than falling back to a
	// hub.json-only default or cross-machine provider union.
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if live, err := s.PickerLaunchers(WithLauncherRefresh(cctx), machine); err == nil {
		if l, ok := find(live); ok {
			return l, true
		}
	}
	if !cachedKnown {
		if l, ok := find(s.pickerLaunchersSeen(ctx, machine, seen, false)); ok {
			return l, true
		}
	}
	return assistantwire.ConfiguredLauncher{}, false
}

func (s *Component) targetFromLaunchers(ctx context.Context, machine, name string, merged []assistantwire.ConfiguredLauncher) (assistantwire.ConfiguredLauncher, bool) {
	for _, l := range merged {
		if l.Name != name {
			continue
		}
		if wrapper, ok := s.ConfiguredLauncher(ctx, machine, name); ok {
			if wrapper.PermissionModes != 0 {
				l.PermissionModes = wrapper.PermissionModes
			} else if wrapper.AgentType != "" && l.Agent != "" && wrapper.AgentType != l.Agent {
				l.PermissionModes = 0
			}
		}
		return l, true
	}
	return assistantwire.ConfiguredLauncher{}, false
}

func (c *Component) PermissionModesForLauncher(ctx context.Context, machine, name string, provider *ModelProvider) []string {
	agent, listed := c.launcherPermissionModeDetails(ctx, machine, name, provider)
	return permissionModesForAgent(agent, listed)
}

func (c *Component) launcherPermissionModeDetails(ctx context.Context, machine, name string, provider *ModelProvider) (string, proto.PermissionModeSet) {
	var agent string
	var listed proto.PermissionModeSet
	machineResolved := false
	if l, ok := c.TargetMachineLauncher(ctx, machine, name); ok {
		// When a specific machine is known, use that machine's merged launcher definition (managed-provider
		// precedence + discovered launcher + hub.json overrides) instead of the cross-machine provider union.
		agent = cmp.Or(l.AgentType, l.Agent)
		listed = l.PermissionModes
		machineResolved = true
	}
	if !machineResolved && provider != nil {
		agent = provider.Agent
		listed = provider.PermissionModes
	}
	if name != "" {
		if !machineResolved && agent == "" && listed == 0 {
			for _, l := range c.StoredLaunchers(ctx) {
				if l.Name == name {
					agent = l.AgentType()
					break
				}
			}
		}
		if !machineResolved && agent == "" && listed == 0 {
			for _, v := range c.LauncherViews(ctx) {
				if v.Name == name {
					agent = viewAgent(v)
					listed = v.PermissionModes
					break
				}
			}
		}
		if agent == "" && listed == 0 && dispatchcap.KnownAgent(name) {
			agent = name
		}
	}
	return agent, listed
}

func purposeUnsupportedError(purposeID string) error {
	switch purposeID {
	case PurposeAgent:
		return errInboxAgentLauncher
	case PurposeLarkAgent:
		return errLarkAgentLauncher
	default:
		return i18n.Err("assistant-models.err_provider_unsupported")
	}
}

// purposeProviderTypeCompatible reports whether provider v's type/capabilities can run purpose p ignoring whether v is
// installed on p.MachineID. Used to distinguish genuine incompatibility from a compatible launcher (Claude Code, Codex,
// TRAE CLI, Messages API) that is simply absent on p.MachineID or waiting on an offline machine.
func (c *Component) purposeProviderTypeCompatible(p ModelPurpose, v ModelProvider, stored []StoredLauncher) bool {
	if ExternalProvider(v.ID) {
		return false
	}
	if v.Kind == proto.KindFallback {
		return c.fallbackProviderCompatibleWith(p, v, nil, stored, nil, true)
	}
	if src := compat.Source(v.Source); src == proto.SourceClaudeDesktop || src == proto.SourceCodexApp {
		return p.ID == "agent.new"
	}
	if p.ID == PurposeReviewPlan {
		return reviewPlanProviderCompatible(v, stored)
	}
	if p.Kind == "launcher" && v.Kind == "api" {
		return strings.HasPrefix(v.ID, "launcher.") && MessagesAPI(v.API)
	}
	if v.Kind != p.Kind {
		return false
	}
	if p.Kind != "launcher" || !headlessPurpose(p) {
		noMachine := p
		noMachine.MachineID = ""
		return c.ModelProviderCompatible(noMachine, v, stored)
	}
	switch p.ID {
	case kb.PurposeMeetingRoom:
		return claudeCodeProvider(v, stored) || roomGuestProviderCompatible(p, v)
	case PurposeAgent:
		if dispatchcap.CompanionAgent(v.Agent) || RuntimeSource(v.Source) {
			if len(v.inboxMachines) == 0 {
				return false
			}
			if p.MachineID != "" && (slices.Contains(v.Machines, p.MachineID) || slices.Contains(v.assistantCheckedMachines, p.MachineID)) {
				return slices.Contains(v.inboxMachines, p.MachineID)
			}
			return true
		}
		return dispatchcap.NativeInbox(v.Agent)
	default:
		if dispatchcap.UsesChatModes(v.Agent) {
			return traexChatPurpose(p.ID) && !RuntimeSource(v.Source) && len(v.assistantMachines) > 0 &&
				(p.MachineID == "" || !slices.Contains(v.Machines, p.MachineID) || slices.Contains(v.assistantMachines, p.MachineID))
		}
		if v.Agent == "cursor" {
			return dispatchcap.CursorAssistantPurpose(p.ID) && !RuntimeSource(v.Source) && len(v.assistantMachines) > 0 &&
				(p.MachineID == "" || !slices.Contains(v.Machines, p.MachineID) || slices.Contains(v.assistantMachines, p.MachineID))
		}
		if !dispatchcap.HeadlessAgent(v.Agent) {
			return false
		}
		if dispatchcap.NeedsAssistantBackend(v.Agent) || RuntimeSource(v.Source) {
			if len(v.assistantMachines) == 0 {
				return false
			}
			if p.MachineID != "" && (slices.Contains(v.Machines, p.MachineID) || slices.Contains(v.assistantCheckedMachines, p.MachineID)) {
				return slices.Contains(v.assistantMachines, p.MachineID)
			}
			return true
		}
		return true
	}
}

func (c *Component) InboxModelCheckAgentAllowed(ctx context.Context, machine, name, agent string) bool {
	l, ok := c.TargetMachineLauncher(ctx, machine, name)
	if strings.HasPrefix(name, "agy@") {
		return ok && inboxLauncherCompatible(l.Launcher, agent)
	}
	if ok {
		if src := compat.Source(l.Source); src == proto.SourceClaudeDesktop || src == proto.SourceCodexApp {
			return false
		}
		if RuntimeSource(l.Source) {
			return dispatchcap.CompanionAgent(agent) && l.BuiltinCompanion && l.Assistant && l.InboxPolicy
		}
	}
	if dispatchcap.CompanionAgent(agent) {
		return ok && l.BuiltinCompanion && l.Assistant && l.InboxPolicy
	}
	return agent != "" && dispatchcap.NativeInbox(agent)
}

func (c *Component) LarkAgentModelCheckAgentAllowed(ctx context.Context, machine, name, agent string) bool {
	l, ok := c.TargetMachineLauncher(ctx, machine, name)
	return larkAgentLauncherAllowed(l, ok, agent)
}

func larkAgentLauncherAllowed(l assistantwire.ConfiguredLauncher, ok bool, agent string) bool {
	if ok {
		if src := compat.Source(l.Source); src == proto.SourceClaudeDesktop || src == proto.SourceCodexApp {
			return false
		}
	}
	return dispatchcap.LarkAgentAllowed(agent, ok && RuntimeSource(l.Source), ok && l.Assistant)
}

func (c *Component) machineHasAgyCompanion(ctx context.Context, machine string) bool {
	if c.HasAgyCompanion(ctx, machine) {
		return true
	}
	for _, m := range c.ZshrcLaunchers(ctx, false) {
		if m.MachineID != machine {
			continue
		}
		for _, l := range m.Launchers {
			if l.Agent == "agy" && (l.BuiltinCompanion || compat.Source(l.Source) == proto.HostAgy) {
				return true
			}
		}
	}
	return false
}

func (c *Component) ReviewCodeModelCheckAgentAllowed(ctx context.Context, machine, name, agent string) bool {
	l, ok := c.TargetMachineLauncher(ctx, machine, name)
	if ok {
		if src := compat.Source(l.Source); src == proto.SourceClaudeDesktop || src == proto.SourceCodexApp {
			return false
		}
		if l.PermissionModes != 0 && !PermissionModeSupported(cmp.Or(agent, l.AgentType, l.Agent), l.PermissionModes, proto.ModePlan) {
			return false
		}
	}
	if dispatchcap.NativeReview(agent) {
		return !ok || !RuntimeSource(l.Source)
	}
	if !dispatchcap.CompanionAgent(agent) || !ok {
		return false
	}
	src := compat.Source(l.Source)
	return l.BuiltinCompanion || src == proto.HostAgy || src == "persona" && c.machineHasAgyCompanion(ctx, machine)
}

// A Main chat may still run on the previous default computer, or have a later active
// segment. Only its own session can establish which role settings that chat accepts.
func (s *Component) mainRoleTarget(ctx context.Context, machine, provider string) (string, string) {
	cfg := s.host.Settings(ctx)
	if cfg.main == "" || cfg.mainRouteMachine == "" {
		return machine, ""
	}
	machine, sid := cfg.mainRouteMachine, cfg.main
	conversation, err := s.host.LogicalPickConversation(ctx, machine, sid)
	if err != nil {
		return machine, ""
	}
	if conversation != nil {
		if active, ok := conversation.Active(); ok {
			if active.Launcher != "" && LauncherProvider(active.Launcher) != provider {
				return active.MachineID, ""
			}
			return active.MachineID, active.SessionID
		}
	}
	if row, ok := s.host.Session(ctx, machine, sid); ok && row.Launcher != "" && LauncherProvider(row.Launcher) != provider {
		return machine, ""
	}
	return machine, sid
}

func (s *Component) ValidateModel(ctx context.Context, p ModelPurpose, b assistantwire.ModelBinding, providers []ModelProvider) error {
	if err := checkExternalPurpose(b); err != nil {
		return err
	}
	var roles *proto.OrchestratorConfig
	var sessionID string
	if p.LaunchForm() == "headless" {
		roles = b.Orchestrator.Ptr()
		if roles != nil && p.ID == PurposeMain {
			p.MachineID, sessionID = s.mainRoleTarget(ctx, p.MachineID, b.Provider)
		}
		if p.MachineID == "" {
			roles = nil // an online catalog candidate cannot speak for an unbound purpose
		}
	}
	var provider *ModelProvider
	for i := range providers {
		if providers[i].ID == b.Provider {
			provider = &providers[i]
			break
		}
	}
	if p.ID == kb.PurposeMeetingRoom && !s.roomClaudeCode(ctx, p.MachineID, b.Provider, providers) {
		return errMeetingRoomClaudeOnly // before anything else: Codex, a runtime, a Responses or Chat connection
	}
	if headlessPurpose(p) && p.MachineID != "" {
		// Model settings and the picker share the current machine's merged launchers, not the global discovery cache.
		name, isLauncher := strings.CutPrefix(b.Provider, "launcher.")
		if !isLauncher {
			if provider == nil {
				return i18n.Err("assistant-models.err_provider_missing")
			}
			return purposeUnsupportedError(p.ID)
		}
		if provider == nil {
			// Not in the global discovery table yet: only a configured wrapper or a launcher on the machine's own list.
			_, configured := s.ConfiguredLauncher(ctx, p.MachineID, name)
			if _, known := s.LaunchersHere(ctx, p.MachineID); !configured && !known {
				return i18n.Err("assistant-models.err_provider_missing")
			}
		}
		fitCtx := ctx
		if p.ID == PurposeAgent {
			fitCtx = context.WithValue(ctx, InboxAssistantFitKey{}, true)
		}
		r := s.MainChatFitState(fitCtx, p.MachineID, name, false)
		// An older node treats a roles-only check as --model "". Never send
		// one to a shell wrapper, even if it reports an Antigravity agent.
		if roles != nil && b.Model == "" && !slices.ContainsFunc(r.Launchers, func(l assistantwire.ConfiguredLauncher) bool {
			return l.Name == name && l.Agent == "agy" && (l.BuiltinCompanion || compat.Source(l.Source) == proto.HostAgy)
		}) {
			roles = nil
		}
		switch r.Fit {
		case MainChatGone:
			return i18n.Err("assistant-models.err_provider_missing")
		case MainChatRefused:
			if p.ID == PurposeAgent || p.ID == PurposeLarkAgent {
				return purposeUnsupportedError(p.ID)
			}
			if r.configRefusal != nil {
				return r.configRefusal
			}
			return r.refusal
		}
		// A task can synthesize a placeholder during a discovery outage (#6884).
		// A managed account still needs a matching entry on this computer.
		if !r.Verified && strings.HasPrefix(p.ID, "task.") && strings.HasPrefix(name, "agy@") {
			check := p
			check.Effective = b
			if !s.purposeMachineOffers(ctx, check) {
				return i18n.Err("assistant-models.err_provider_missing")
			}
		}
		// The Inbox AI twin and the Lark agent require the purpose's own list to name the launcher (#19060).
		if !r.Verified && (p.ID == PurposeAgent || p.ID == PurposeLarkAgent) {
			if provider != nil {
				if !slices.Contains(p.ProviderIDs, b.Provider) {
					if len(provider.Machines) > 0 && !slices.Contains(provider.Machines, p.MachineID) && s.purposeProviderTypeCompatible(p, *provider, s.StoredLaunchers(ctx)) {
						return i18n.Err("assistant-models.err_launcher_not_on_machine")
					}
					return purposeUnsupportedError(p.ID)
				}
			} else {
				check := p
				check.Effective = b
				if !s.purposeMachineOffers(ctx, check) {
					return purposeUnsupportedError(p.ID)
				}
			}
		}
	} else {
		if provider == nil {
			return i18n.Err("assistant-models.err_provider_missing")
		}
		if !slices.Contains(p.ProviderIDs, b.Provider) {
			return purposeUnsupportedError(p.ID)
		}
	}
	if b.Effort != "" {
		if proto.IsOrchestratorModelID(b.Model) {
			return i18n.Err("assistant-models.err_effort_unsupported")
		}
		agent := ""
		if p.Kind == "api" && provider != nil && provider.Kind == "launcher" {
			if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
				agent = s.runLauncherAgent(ctx, cmp.Or(p.MachineID, s.host.Settings(ctx).machineID), name)
			}
		}
		if p.Kind == "launcher" && !slices.Contains(proto.EffortLevels, b.Effort) && slices.Contains(proto.CodexEffortLevels, b.Effort) {
			name, ok := strings.CutPrefix(b.Provider, "launcher.")
			if ok {
				agent, _ = s.launcherPermissionModeDetails(ctx, p.MachineID, name, provider)
			}
		}
		if !slices.Contains(effortLevelsForPurpose(p.Kind, provider, agent), b.Effort) {
			return i18n.Err("assistant-models.err_effort_unsupported")
		}
	}
	if err := b.Orchestrator.Validate(); err != nil {
		return err
	}
	if !(&b.Orchestrator).Empty() {
		if provider != nil && provider.Kind != "launcher" {
			return errors.New("orchestrator planner and executor settings require an Antigravity launcher")
		}
		name, ok := strings.CutPrefix(b.Provider, "launcher.")
		if !ok || name == "" {
			return errors.New("orchestrator planner and executor settings require an Antigravity launcher")
		}
		if b.Model != "" && !proto.IsOrchestratorModelID(b.Model) {
			return errors.New("orchestrator planner and executor settings require an Orchestrator model")
		}
		agent := ""
		if provider != nil {
			agent = provider.Agent
		}
		if agent == "" {
			if p.Kind == "api" {
				agent = s.runLauncherAgent(ctx, cmp.Or(p.MachineID, s.host.Settings(ctx).machineID), name)
			} else {
				agent, _ = s.launcherPermissionModeDetails(ctx, p.MachineID, name, provider)
			}
		}
		if agent != "" && agent != "agy" {
			return errors.New("orchestrator planner and executor settings require an Antigravity launcher")
		}
	}
	if b.PermissionMode != "" {
		if p.Kind != "launcher" {
			return i18n.Err("assistant-models.err_permission_mode_launcher_only")
		}
		if p.ID == kb.PurposeMeetingRoom {
			return i18n.Err("assistant-models.err_permission_mode_meeting_room")
		}
		if p.ID == PurposeReviewCode {
			return i18n.Err("assistant-models.err_permission_mode_review_code")
		}
		if !PermissionModeSupported("", 0, b.PermissionMode) {
			return i18n.Err("assistant-models.err_permission_mode_unsupported")
		}
		name := strings.TrimPrefix(b.Provider, "launcher.")
		agent, listed := s.launcherPermissionModeDetails(ctx, p.MachineID, name, provider)
		if !PermissionModeSupportedForPurpose(p.ID, agent, listed, b.PermissionMode) {
			return i18n.Err("assistant-models.err_permission_mode_unsupported")
		}
		if b.PermissionMode == "plan" && s.desktopAppProvider(ctx, b.Provider) {
			return i18n.Err("assistant-models.err_permission_mode_unsupported") // the app runs no read-only plan start
		}
	}
	if p.Kind == "api" {
		c, err := s.ApiConfig(ctx, b)
		if err == nil && c.RunLauncher != "" {
			if p.ID == PurposeReviewPlan {
				return purposeUnsupportedError(p.ID)
			}
			return CheckModelID(b.Model) // passed to the CLI as --model
		}
		return err
	}
	if p.Kind == "plugin" {
		if b.Effort != "" {
			return i18n.Err("assistant-models.err_extension_effort")
		}
		if b.Model != "" {
			if provider.Status != "" {
				return errors.New(provider.Status)
			}
			if !slices.ContainsFunc(provider.Models, func(m proto.ProviderModel) bool { return m.ID == b.Model }) {
				return i18n.Err("assistant-models.err_extension_model")
			}
		}
		return nil
	}
	if p.Kind == "launcher" {
		if provider != nil && len(provider.Machines) > 0 && p.MachineID != "" && !slices.Contains(provider.Machines, p.MachineID) {
			return i18n.Err("assistant-models.err_launcher_not_on_machine")
		}
		// Claude's desktop app has no command to probe: its node checks the model id at the start, and the app takes
		// the model through its session's settings (models_desktop.go).
		if (b.Model != "" || roles != nil) && !s.desktopAppProvider(ctx, b.Provider) && (provider == nil || provider.Kind != proto.KindFallback) {
			machine := ""
			if p.MachineID == "" {
				// Like the model picker, unbound purposes use an online candidate;
				// with none available, saving leaves the model unverified.
				machine, _ = s.pickMachine(ctx, provider.Machines, "")
			} else if _, ok := s.host.Device(ctx, p.MachineID); ok {
				machine = p.MachineID
			} else if roles == nil && provider != nil && len(provider.Machines) > 0 {
				if _, ok := s.host.Device(ctx, provider.Machines[0]); ok {
					machine = provider.Machines[0]
				}
			}
			if machine != "" {
				var result struct {
					Agent string `json:"agent"`
				}
				params := map[string]any{"model": b.Model}
				if headlessPurpose(p) {
					params["purpose"] = "assistant"
				}
				// Older nodes only check --model. A role preflight can veto the
				// edit, never attest that a future session will accept the roles.
				if roles != nil {
					params["orchestrator"] = roles
					if sessionID != "" {
						params["session_id"] = sessionID
					}
				}
				name := strings.TrimPrefix(b.Provider, "launcher.")
				if err := s.host.Call(ctx, machine, assistantwire.DeviceLaunchersModelCheck, s.launcherParams(ctx, machine, name, params), &result); err != nil {
					var refusal *rpc.Error
					if roles != nil && errors.As(err, &refusal) {
						switch refusal.Code {
						case proto.CodeOrchestratorOverrideUnsupported:
							return errOrchestratorOverride
						case "invalid_orchestrator_model":
							return i18n.Err("assistant-models.err_orchestrator_role")
						}
					}
					if b.Model == "" {
						return nil // no base model to verify, and no confirmed role refusal
					}
					return i18n.Err("assistant-models.err_check_model", i18n.Args{"error": i18n.Localize(err, s.RequestCtxLang(ctx))})
				}
				if b.Model == "" {
					return nil // the agent field belongs to the base model probe
				}
				switch p.ID {
				case PurposeAgent:
					if !s.InboxModelCheckAgentAllowed(ctx, machine, name, result.Agent) {
						return errInboxAgentLauncher
					}
				case PurposeLarkAgent:
					if !s.LarkAgentModelCheckAgentAllowed(ctx, machine, name, result.Agent) {
						return errLarkAgentLauncher
					}
				case "agent.new":
					if result.Agent != "claude" && result.Agent != "codex" && result.Agent != "agy" && result.Agent != "omp" && result.Agent != "traex" {
						return i18n.Err("assistant-models.err_agent_launcher")
					}
				case kb.PurposeMeetingRoom:
					if result.Agent != "" && result.Agent != "claude" && !s.roomGuestIsolationAllowed(ctx, machine, name) {
						return errMeetingRoomClaudeOnly // the machine runs another agent under this launcher's name
					}
				case PurposeReviewCode:
					if !s.ReviewCodeModelCheckAgentAllowed(ctx, machine, name, result.Agent) {
						return purposeUnsupportedError(p.ID)
					}
				}
				if result.Agent != "" && !PermissionModeSupportedForPurpose(p.ID, result.Agent, 0, b.PermissionMode) {
					return i18n.Err("assistant-models.err_permission_mode_unsupported")
				}
				if result.Agent != "" && result.Agent != "agy" && !(&b.Orchestrator).Empty() {
					return errors.New("orchestrator planner and executor settings require an Antigravity launcher")
				}
			}
		}
	}
	return nil
}

// ProviderModelUses are the current configurable purposes assigned to provider: a provider in use is not deleted underneath them.
// Automatic selection by the built-in API categories is not an assignment; current extension purposes also protect an inherited provider.
// The background supervisor's use is one of them (modelConfigIDs, #5806): its own provider, or the main chat's while it follows it;
// so are the In-meeting conversation's, the same way, and Meeting minutes' (#7980): its own provider, or Information
// processing's explicit one while it follows it, an automatic selection there being no use as for the category.
// Built-in own-record purposes outside legacy ModelConfigIDs (such as outbound.compose) block deletion only when their
// own saved record explicitly overrides provider, preserving inherited and automatic fallback behavior.
func (c *Component) ProviderModelUses(ctx context.Context, provider string) ([]string, error) {
	uses := []string{}
	ids := slices.Clone(ModelConfigIDs)
	for _, x := range c.ModelExtensions(ctx) {
		ids = append(ids, assistantwire.ExtensionPurposePrefix+x.StorageKey())
	}
	for _, id := range ids {
		p, err := c.ModelPurposeDef(ctx, id)
		if err != nil {
			return nil, err
		}
		b, err := c.ResolveModel(ctx, id)
		if err != nil {
			return nil, err
		}
		if b.Provider != provider {
			continue
		}
		if p.Kind == "api" && (slices.Contains(ModelCategoryIDs, id) || id == kb.PurposeMeetingMinutes) {
			// Automatic selection follows the remaining providers; only an assignment that still names this provider
			// without its automatic fallback blocks deletion (Meeting minutes' own pick, or Information processing's it
			// follows, still names it). Current extension purposes keep their inherited-use guard.
			without := slices.DeleteFunc(slices.Clone(c.StoredLaunchers(ctx)), func(l StoredLauncher) bool {
				return LauncherProvider(l.Name) == provider
			})
			withoutCtx := WithManagedSnapshot(ctx, without)
			fallback, err := c.ResolveModel(withoutCtx, id)
			if err != nil {
				return nil, err
			}
			if fallback.Provider != "" && fallback.Provider != provider {
				if strings.HasPrefix(fallback.Provider, "launcher.") || c.legacyModelConfig(withoutCtx, fallback.Provider).BaseURL != "" {
					continue
				}
			}
		}
		uses = append(uses, p.Name)
	}
	for _, mp := range ModelPurposes {
		if !OwnModelRecord(mp.ID) || slices.Contains(ModelConfigIDs, mp.ID) {
			continue
		}
		rec, err := c.ModelRecord(ctx, mp.ID)
		if err != nil {
			return nil, err
		}
		if rec.Binding.Provider == "" || rec.Binding.Provider != provider {
			continue
		}
		p, err := c.ModelPurposeDef(ctx, mp.ID)
		if err != nil {
			return nil, err
		}
		b, err := c.ResolveModelRecord(ctx, mp.ID, &rec)
		if err != nil {
			return nil, err
		}
		if b.Provider != provider {
			continue
		}
		uses = append(uses, p.Name)
	}
	for _, mp := range ModelPurposes {
		if !launcherFallbackPurpose(mp) {
			continue
		}
		rec, err := c.ModelRecord(ctx, mp.ID)
		if err != nil {
			return nil, err
		}
		for _, fb := range rec.FallbackList() {
			if fb.Provider == provider {
				p, err := c.ModelPurposeDef(ctx, mp.ID)
				if err != nil {
					return nil, err
				}
				if !slices.Contains(uses, p.Name) {
					uses = append(uses, p.Name)
				}
				break
			}
		}
	}
	for _, ref := range fallback.DirectReferences(managedLaunchersOf(c.StoredLaunchers(ctx)), provider) {
		if !slices.Contains(uses, ref) {
			uses = append(uses, ref)
		}
	}
	return uses, nil
}

func (c *Component) fallbackProviderCompatibleWith(p ModelPurpose, v ModelProvider, providers []ModelProvider, stored []StoredLauncher, roomHere []assistantwire.ConfiguredLauncher, typeOnly bool) bool {
	if p.Kind == "plugin" || p.ID == PurposeReviewPlan {
		return false
	}
	name, ok := strings.CutPrefix(v.ID, "launcher.")
	if !ok || name == "" {
		return false
	}
	targets := fallback.Expand(managedLaunchersOf(stored), name, "", "")
	if len(targets) == 0 {
		return false
	}
	for _, t := range targets {
		sub, found := lookupFallbackSubProvider(t.Provider, providers, stored)
		if !found {
			continue
		}
		if p.Kind == "api" && !fallbackDirectAPITarget(sub, stored) {
			continue // direct-API fallback chains never silently degrade into CLI model.run
		}
		if p.ID == kb.PurposeMeetingRoom {
			here, ok, isolatedRuntime := onRoomMachine(sub, stored, roomHere)
			if !ok {
				continue
			}
			if isolatedRuntime {
				here.guestMachines = []string{cmp.Or(p.MachineID, "_")}
				here.Agent = ""
			}
			sub = here
		}
		if typeOnly {
			if c.purposeProviderTypeCompatible(p, sub, stored) {
				return true
			}
		} else if c.ModelProviderCompatible(p, sub, stored) {
			return true
		}
	}
	return false
}

func fallbackDirectAPITarget(sub ModelProvider, stored []StoredLauncher) bool {
	if sub.Kind == "api" {
		if strings.HasPrefix(sub.ID, "legacy.") {
			return fallback.IsKnownLegacyProvider(sub.ID) && sub.HasKey
		}
		return true
	}
	if sub.Kind == "launcher" {
		if name, ok := strings.CutPrefix(sub.ID, "launcher."); ok {
			for _, l := range stored {
				if l.Name == name {
					return MessagesAPI(l.API) && l.LaunchBaseURL() != "" && (sub.HasKey || l.KeySealed != "")
				}
			}
		}
	}
	return false
}

func lookupFallbackSubProvider(id string, providers []ModelProvider, stored []StoredLauncher) (ModelProvider, bool) {
	for _, p := range providers {
		if p.ID == id {
			return p, true
		}
	}
	if strings.HasPrefix(id, "legacy.") {
		if len(providers) > 0 || !fallback.IsKnownLegacyProvider(id) {
			return ModelProvider{}, false
		}
		return ModelProvider{ID: id, Kind: "api", API: "messages", HasKey: true}, true
	}
	name, ok := strings.CutPrefix(id, "launcher.")
	if !ok || name == "" || proto.IsExternalLauncher(name) {
		return ModelProvider{}, false
	}
	for _, l := range stored {
		if l.Name == name {
			if l.Kind == proto.KindFallback {
				return ModelProvider{}, false
			}
			kind := cmp.Or(l.Kind, "launcher")
			apiName := l.API
			if kind == "api" && apiName == "" {
				apiName = "messages"
			}
			return ModelProvider{ID: id, Name: cmp.Or(l.DisplayName, l.Name), Kind: kind, Source: "persona", Agent: l.AgentType(), API: apiName, Model: l.Model, HasKey: l.KeySealed != ""}, true
		}
	}
	if len(providers) == 0 && name == "claude" {
		return ModelProvider{ID: id, Name: name, Kind: "launcher", Source: "builtin", Agent: "claude"}, true
	}
	return ModelProvider{}, false
}
