package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// resolvedBinding describes what a purpose, profile category, or tier actually resolves to after walking
// explicit overrides -> parent category -> provider -> local CLI config file -> CLI/catalog native default.
// All fields are additive so older clients ignore them cleanly.
type resolvedBinding struct {
	Provider       string                    `json:"provider,omitempty"`
	ProviderName   string                    `json:"provider_name,omitempty"`
	Model          string                    `json:"model,omitempty"`
	ModelName      string                    `json:"model_name,omitempty"`
	Effort         string                    `json:"effort,omitempty"`
	OriginKind     string                    `json:"origin_kind,omitempty"` // "explicit" | "purpose" | "provider" | "local_cli" | "native_default" | "hub_config"
	OriginLabel    string                    `json:"origin_label,omitempty"`
	OriginFile     string                    `json:"origin_file,omitempty"`
	JumpTarget     string                    `json:"jump_target,omitempty"` // "purpose:<id>" | "agent:<codex|claude|agy|omp>" | "providers"
	Warning        string                    `json:"warning,omitempty"`
	WarningTarget  string                    `json:"warning_target,omitempty"` // "agent:<codex|claude|agy|omp>"
	IgnoredModel   string                    `json:"ignored_model,omitempty"`
	SuggestedModel string                    `json:"suggested_model,omitempty"`
	ModelEfforts   []string                  `json:"model_efforts,omitempty"`
	Orchestrator   *proto.OrchestratorConfig `json:"orchestrator,omitempty"`
	// Candidates carries the concrete resolved binding for each candidate of a tier, in order.
	Candidates []resolvedTierCandidate `json:"candidates,omitempty"`
}

// resolvedTierCandidate is one concrete resolved entry in a tier's candidate chain.
type resolvedTierCandidate struct {
	Launcher     string `json:"launcher"`
	Provider     string `json:"provider,omitempty"`
	ProviderName string `json:"provider_name,omitempty"`
	Model        string `json:"model,omitempty"`
	ModelName    string `json:"model_name,omitempty"`
	Effort       string `json:"effort,omitempty"`
	Speed        string `json:"speed,omitempty"`
	OriginKind   string `json:"origin_kind,omitempty"`
}

// resolvedPermission describes what permission mode a launcher-backed purpose actually resolves to and why,
// making Global default fallback, parent inheritance breaks, and Safety boundaries visible in Settings › Safety & approvals.
type resolvedPermission struct {
	Mode                   string `json:"mode,omitempty"`
	SourceKind             string `json:"source_kind"` // "explicit" | "parent" | "safety_boundary" | "global_default" | "implicit_fallback" | "launcher_default"
	SourceLabel            string `json:"source_label"`
	SourcePurposeID        string `json:"source_purpose_id,omitempty"`
	ParentBroken           bool   `json:"parent_broken,omitempty"`
	BrokenParentID         string `json:"broken_parent_id,omitempty"`
	BrokenParentName       string `json:"broken_parent_name,omitempty"`
	ImplicitBypass         bool   `json:"implicit_bypass,omitempty"`
	FallbackMode           string `json:"fallback_mode,omitempty"`
	FallbackSourceKind     string `json:"fallback_source_kind,omitempty"`
	FallbackSourceLabel    string `json:"fallback_source_label,omitempty"`
	FallbackImplicitBypass bool   `json:"fallback_implicit_bypass,omitempty"`
}

const (
	localDefaultTTL          = 30 * time.Second
	localDefaultProbeTimeout = 1500 * time.Millisecond
)

type localDefaultMemoKey struct{}

type localDefaultMemo struct {
	mu   sync.Mutex
	vals map[string]*proto.LocalCLIDefault
}

// withLocalDefaultProbe enables short, per-request deduped local CLI config probing on read-only model-config GET routes.
func withLocalDefaultProbe(ctx context.Context) context.Context {
	if _, ok := ctx.Value(localDefaultMemoKey{}).(*localDefaultMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, localDefaultMemoKey{}, &localDefaultMemo{vals: map[string]*proto.LocalCLIDefault{}})
}

func cloneLocalDefault(d *proto.LocalCLIDefault) *proto.LocalCLIDefault {
	if d == nil {
		return nil
	}
	copied := *d
	if d.Orchestrator != nil {
		orch := *d.Orchestrator
		copied.Orchestrator = &orch
	}
	return &copied
}

func (s *Component) cacheLauncherLocalDefault(ctx context.Context, machine, launcher, agent string, d *proto.LocalCLIDefault) {
	if machine == "" || d == nil {
		return
	}
	now := time.Now()
	c := &s.models
	c.CacheMu.Lock()
	defer c.CacheMu.Unlock()
	if c.LocalDefaults == nil {
		c.LocalDefaults, c.LocalDefaultsAt = map[string]*proto.LocalCLIDefault{}, map[string]time.Time{}
	}
	if len(c.LocalDefaults) > 128 {
		c.LocalDefaults, c.LocalDefaultsAt = map[string]*proto.LocalCLIDefault{}, map[string]time.Time{}
	}
	if launcher != "" {
		k := machine + "\x00" + launcher
		c.LocalDefaults[k], c.LocalDefaultsAt[k] = cloneLocalDefault(d), now
	}
	if agent != "" {
		k := machine + "\x00agent:" + agent
		c.LocalDefaults[k], c.LocalDefaultsAt[k] = cloneLocalDefault(d), now
	}
}

func (s *Component) cachedLocalDefault(machine, launcher, agent string) (*proto.LocalCLIDefault, bool) {
	if machine == "" {
		return nil, false
	}
	c := &s.models
	c.CacheMu.Lock()
	defer c.CacheMu.Unlock()
	if c.LocalDefaults == nil || c.LocalDefaultsAt == nil {
		return nil, false
	}
	var keys []string
	if launcher != "" {
		keys = append(keys, machine+"\x00"+launcher)
	}
	if agent != "" {
		keys = append(keys, machine+"\x00agent:"+agent)
	}
	for _, k := range keys {
		if at, ok := c.LocalDefaultsAt[k]; ok && time.Since(at) < localDefaultTTL {
			return cloneLocalDefault(c.LocalDefaults[k]), true
		}
	}
	return nil, false
}

// InferAgentFromLauncherName canonicalizes a launcher name to its agent family
// using the built-in DriverDescriptor table (canonical names and aliases).
// "omp" is an external launcher without a built-in descriptor and stays exact;
// unknown names infer no agent.
func InferAgentFromLauncherName(name string) string {
	if d, ok := agentdesc.DescriptorForFamily(name); ok {
		return string(d.Identity.Family)
	}
	if name == "omp" {
		return "omp"
	}
	return ""
}

// AgentDisplayName returns the branded display name for a known agent family
// from its DriverDescriptor, falling back to the raw name for external agents.
func AgentDisplayName(agent string) string {
	if d, ok := agentdesc.DescriptorForFamily(agent); ok {
		return d.Presentation.DisplayName
	}
	return agent
}

func hyphenateModelKey(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), "-")
}

func suggestSlugFromOptions(raw string, options []string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(options) == 0 {
		return ""
	}
	for _, opt := range options {
		if strings.EqualFold(trimmed, opt) {
			return opt
		}
	}
	key := hyphenateModelKey(trimmed)
	if key == "" {
		return ""
	}
	for _, opt := range options {
		if strings.EqualFold(key, opt) || hyphenateModelKey(opt) == key {
			return opt
		}
	}
	return ""
}

func (c *Component) launcherLocalDefault(ctx context.Context, machine, launcherName, agent string, stored []StoredLauncher) *proto.LocalCLIDefault {
	if launcherName == "" || launcherName == ClaudeDesktopLauncher || launcherName == "codex-app" {
		return nil
	}
	for _, l := range stored {
		if l.Name == launcherName {
			return nil // Persona-managed launchers have their own config, not ~/.codex/config.toml or ~/.claude/settings.json
		}
	}
	agent = cmp.Or(agent, InferAgentFromLauncherName(launcherName))
	if agent == "" {
		return nil
	}
	if hit, ok := c.cachedLocalDefault(machine, launcherName, agent); ok {
		return hit
	}
	if _, snapshot := inheritanceSnapshotFrom(ctx); snapshot {
		return nil
	}
	memo, probeEnabled := ctx.Value(localDefaultMemoKey{}).(*localDefaultMemo)
	if !probeEnabled || machine == "" {
		return nil
	}
	memoKey := machine + "\x00" + agent
	memo.mu.Lock()
	if cached, hit := memo.vals[memoKey]; hit {
		memo.mu.Unlock()
		return cloneLocalDefault(cached)
	}
	memo.mu.Unlock()

	if d, ok := c.host.Device(ctx, machine); !ok || !d.Online {
		memo.mu.Lock()
		memo.vals[memoKey] = nil
		memo.mu.Unlock()
		return nil
	}
	probed := c.probeLocalCLISettings(ctx, machine, agent, launcherName)
	memo.mu.Lock()
	memo.vals[memoKey] = cloneLocalDefault(probed)
	memo.mu.Unlock()
	if probed != nil {
		c.cacheLauncherLocalDefault(ctx, machine, launcherName, agent, probed)
	}
	return probed
}

func (c *Component) probeLocalCLISettings(ctx context.Context, machine, agent, launcherName string) *proto.LocalCLIDefault {
	var method, originFile, target, modelKey, effortKey string
	var params any = map[string]any{}
	switch agent {
	case "codex":
		method, originFile, target = "codex.settings", "~/.codex/config.toml", "codex"
		modelKey, effortKey = "model", "model_reasoning_effort"
	case "claude":
		method, originFile, target = assistantwire.DeviceClaudeSettings, "~/.claude/settings.json", "claude"
		modelKey, effortKey = "model", "effortLevel"
		params = map[string]any{"locale": string(c.RequestCtxLang(ctx))}
	case "agy":
		method, originFile, target = "agy.settings", "~/.gemini/antigravity-cli/settings.json", "agy"
		modelKey, effortKey = "model", ""
	case "omp":
		method, originFile, target = "omp.settings", "~/.omp/agent/config.yml", "omp"
		modelKey, effortKey = "modelRoles.default", "defaultThinkingLevel"
	default:
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, localDefaultProbeTimeout)
	defer cancel()
	var res struct {
		Settings []struct {
			Key          string   `json:"key"`
			Value        any      `json:"value"`
			Default      any      `json:"default"`
			Options      []string `json:"options"`
			Detail       string   `json:"detail"`
			IgnoredValue string   `json:"ignored_value"`
		} `json:"settings"`
	}
	if err := c.host.Call(pctx, machine, method, params, &res); err != nil {
		return nil
	}
	out := &proto.LocalCLIDefault{
		OriginFile:     originFile,
		SettingsTarget: target,
	}
	var effortDefault, orchPlanner, orchExecutor string
	for _, item := range res.Settings {
		switch item.Key {
		case modelKey:
			if v, ok := item.Value.(string); ok {
				out.Model = strings.TrimSpace(v)
			}
			if item.IgnoredValue != "" {
				out.IgnoredModel = item.IgnoredValue
				out.Warning = item.Detail
				out.SuggestedModel = suggestSlugFromOptions(item.IgnoredValue, item.Options)
			}
		case effortKey:
			if v, ok := item.Value.(string); ok {
				v = strings.TrimSpace(v)
				if v != "" && v != "auto" {
					out.Effort = v
				}
			}
			if d, ok := item.Default.(string); ok {
				d = strings.TrimSpace(d)
				if d != "" && d != "auto" {
					effortDefault = d
				}
			}
			if item.IgnoredValue != "" && out.Warning == "" {
				out.Warning = item.Detail
			}
		case "orchestrator.planner":
			if v, ok := item.Value.(string); ok {
				orchPlanner = strings.TrimSpace(v)
			}
		case "orchestrator.executor":
			if v, ok := item.Value.(string); ok {
				orchExecutor = strings.TrimSpace(v)
			}
		}
	}
	if rows := c.cachedLauncherModelRows(ctx, machine, cmp.Or(launcherName, agent)); len(rows) > 0 {
		resolveAgyRow := func(raw string, allowOrch bool) string {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				return ""
			}
			for i := range rows {
				if rows[i].ID == raw && (allowOrch || rows[i].Orchestrator == nil) {
					return rows[i].ID
				}
			}
			for i := range rows {
				if strings.EqualFold(rows[i].Name, raw) && (allowOrch || rows[i].Orchestrator == nil) {
					return rows[i].ID
				}
			}
			return raw
		}
		if agent == "agy" && out.Model != "" {
			out.Model = resolveAgyRow(out.Model, true)
		}
		var row *proto.AgentModel
		if out.Model != "" {
			for i := range rows {
				if rows[i].ID == out.Model {
					row = &rows[i]
					break
				}
			}
		}
		if row == nil {
			for i := range rows {
				if rows[i].Default {
					row = &rows[i]
					break
				}
			}
		}
		if row != nil {
			if out.Model == "" {
				if row.ID == "default" && row.Resolved != "" {
					out.Model = row.Resolved
				} else if row.ID != "default" {
					out.Model = cmp.Or(row.Resolved, row.ID)
				}
			}
			if row.ID != "default" && row.Name != "" && row.Name != out.Model {
				out.ModelName = row.Name
			}
			if out.Effort == "" {
				out.Effort = row.DefaultEffort
			} else if len(row.Efforts) > 0 && !slices.Contains(row.Efforts, out.Effort) {
				out.Effort = cmp.Or(row.DefaultEffort, effortDefault)
			}
		}
		if agent == "agy" {
			orchPlanner = resolveAgyRow(orchPlanner, false)
			orchExecutor = resolveAgyRow(orchExecutor, false)
		}
	}
	if agent == "agy" {
		orch := proto.OrchestratorConfig{}
		if proto.ValidModelID(orchPlanner) && !proto.IsOrchestratorModelID(orchPlanner) {
			orch.Planner = orchPlanner
		}
		if proto.ValidModelID(orchExecutor) && !proto.IsOrchestratorModelID(orchExecutor) {
			orch.Executor = orchExecutor
		}
		out.Orchestrator = orch.Normalized()
		if proto.IsOrchestratorModelID(out.Model) {
			out.Effort = ""
		}
	}
	if out.Effort == "" && !(agent == "agy" && proto.IsOrchestratorModelID(out.Model)) {
		out.Effort = effortDefault
	}
	return out
}

func (c *Component) pickOnlineMachineForProvider(ctx context.Context, eff *ModelProvider, fallbackMachine string) string {
	if fallbackMachine != "" {
		return fallbackMachine
	}
	devices := c.host.DeviceList(ctx)
	var online []string
	for _, d := range devices {
		if d.Online {
			online = append(online, d.ID)
		}
	}
	if len(online) == 0 {
		return ""
	}
	preferred := c.host.Settings(ctx).machineID
	if eff != nil && len(eff.Machines) > 0 {
		if preferred != "" && slices.Contains(eff.Machines, preferred) && slices.Contains(online, preferred) {
			return preferred
		}
		for _, m := range eff.Machines {
			if slices.Contains(online, m) {
				return m
			}
		}
		return ""
	}
	if preferred != "" && slices.Contains(online, preferred) {
		return preferred
	}
	return online[0]
}

func (c *Component) resolveBindingFacts(
	ctx context.Context,
	l i18n.Lang,
	id, name, kind, parent, machineID string,
	override, effective assistantwire.ModelBinding,
	inheritedFrom string,
	supportsEffort bool,
	providers []ModelProvider,
	stored []StoredLauncher,
) *resolvedBinding {
	if effective.Provider == "" && effective.Model == "" && override == (assistantwire.ModelBinding{}) {
		return nil
	}
	var effProvider *ModelProvider
	for i := range providers {
		if providers[i].ID == effective.Provider {
			effProvider = &providers[i]
			break
		}
	}
	providerName := effective.Provider
	if effProvider != nil {
		providerName = cmp.Or(effProvider.Name, effProvider.ID)
	}
	var launcherName, agent string
	var isManaged bool
	if cut, ok := strings.CutPrefix(effective.Provider, "launcher."); ok {
		launcherName = cut
		for _, st := range stored {
			if st.Name == launcherName {
				isManaged = true
				agent = st.AgentType()
				break
			}
		}
		if effProvider != nil {
			if effProvider.Source == "persona" {
				isManaged = true
			}
			agent = cmp.Or(effProvider.Agent, agent)
		}
		agent = cmp.Or(agent, InferAgentFromLauncherName(launcherName))
	}
	isLegacy := strings.HasPrefix(effective.Provider, "legacy.")
	machine := c.pickOnlineMachineForProvider(ctx, effProvider, machineID)
	var rows []proto.AgentModel
	if launcherName != "" && machine != "" {
		rows = c.cachedLauncherModelRows(ctx, machine, launcherName)
	}
	var local *proto.LocalCLIDefault
	if launcherName != "" && !isManaged && !isLegacy && kind != "plugin" {
		local = c.launcherLocalDefault(ctx, machine, launcherName, agent, stored)
	}

	model := effective.Model
	fromProvider := false
	if model == "" && effProvider != nil && effProvider.Model != "" {
		model = effProvider.Model
		fromProvider = true
	}
	if model == "" && local != nil && local.Model != "" {
		model = local.Model
	}
	if model == "" && len(rows) > 0 {
		for _, row := range rows {
			if row.Default {
				if row.ID == "default" {
					model = row.Resolved
				} else {
					model = cmp.Or(row.Resolved, row.ID)
				}
				break
			}
		}
	}

	lookupID := model
	if effProvider != nil && len(effProvider.ModelAliases) > 0 && lookupID != "" {
		if resolved, ok := effProvider.ModelAliases[lookupID]; ok && resolved != "" {
			lookupID = resolved
		}
	}

	var matched *proto.AgentModel
	var modelName string
	var modelEfforts []string
	var rowDefaultEffort string
	var noEffort bool
	if lookupID != "" && len(rows) > 0 {
		for i := range rows {
			if rows[i].ID == lookupID {
				matched = &rows[i]
				break
			}
		}
		if matched == nil {
			for i := range rows {
				if rows[i].Resolved == lookupID {
					matched = &rows[i]
					break
				}
			}
		}
		if matched != nil {
			if matched.ID != "default" && matched.Name != "" && matched.Name != model {
				modelName = matched.Name
			}
			if len(matched.Efforts) > 0 {
				modelEfforts = slices.Clone(matched.Efforts)
			}
			rowDefaultEffort = matched.DefaultEffort
		}
	}
	if lookupID != "" && effProvider != nil {
		for _, pm := range effProvider.Models {
			if pm.ID != lookupID {
				continue
			}
			if modelName == "" && pm.Name != "" && pm.Name != model {
				modelName = pm.Name
			}
			if pm.NoEffort {
				noEffort = true
				modelEfforts = nil
			} else if len(modelEfforts) == 0 {
				if len(pm.AllEfforts) > 0 {
					modelEfforts = slices.Clone(pm.AllEfforts)
				} else if len(pm.Efforts) > 0 {
					modelEfforts = slices.Clone(pm.Efforts)
				}
			}
			if rowDefaultEffort == "" && !noEffort {
				rowDefaultEffort = pm.DefaultEffort
			}
			break
		}
	}
	var catalogDefaultEffort string
	if lookupID != "" && !noEffort {
		if cat, ok := CatalogModel(lookupID); ok {
			if modelName == "" && cat.InheritedFrom == "" && cat.Name != "" && cat.Name != model {
				modelName = cat.Name
			}
			if len(modelEfforts) == 0 && len(cat.Efforts) > 0 {
				modelEfforts = slices.Clone(cat.Efforts)
			}
			catalogDefaultEffort = cat.DefaultEffort
		}
	}
	if modelName == "" && local != nil && local.Model == model && local.ModelName != "" && local.ModelName != model {
		modelName = local.ModelName
	}

	effort := effective.Effort
	if noEffort || (kind == "api" && !supportsEffort) {
		effort = ""
	} else if effort == "" {
		switch {
		case effProvider != nil && effortAllowedForModel(effProvider.Effort, modelEfforts):
			effort = effProvider.Effort
		case localEffortAppliesToModel(agent, model, local, modelEfforts):
			effort = local.Effort
		case rowDefaultEffort != "":
			effort = rowDefaultEffort
		case catalogDefaultEffort != "":
			effort = catalogDefaultEffort
		case agent == "agy":
			effort = agyModelEffortSuffix(model)
		}
	}
	if modelEfforts == nil && effProvider != nil && effProvider.Kind == "launcher" && agent == "codex" && model == "" {
		modelEfforts = slices.Clone(proto.CodexEffortLevels)
	}

	var orchestrator *proto.OrchestratorConfig
	if proto.IsOrchestratorModelID(model) {
		effort = ""
		modelEfforts = nil
		o := effective.Orchestrator.Value()
		if !isManaged && local != nil && local.Orchestrator != nil {
			if o.Planner == "" {
				o.Planner = local.Orchestrator.Planner
			}
			if o.Executor == "" {
				o.Executor = local.Orchestrator.Executor
			}
		}
		if matched != nil && matched.Orchestrator != nil {
			if o.Planner == "" {
				o.Planner = matched.Orchestrator.DefaultPlanner
			}
			if o.Executor == "" {
				o.Executor = matched.Orchestrator.DefaultExecutor
			}
		}
		orchestrator = o.Normalized()
	}

	out := &resolvedBinding{
		Provider:     effective.Provider,
		ProviderName: providerName,
		Model:        model,
		ModelName:    modelName,
		Effort:       effort,
		ModelEfforts: modelEfforts,
		Orchestrator: orchestrator,
	}

	switch {
	case override.Model != "":
		out.OriginKind = "explicit"
		out.OriginLabel = Mc(l, "origin_explicit", i18n.Args{"purpose": cmp.Or(name, id)})
		if backgroundModelChild(id) && inheritedFrom != "" {
			out.JumpTarget = "purpose:" + parent
		}
	case inheritedFrom != "" && override.Provider == "":
		out.OriginKind = "purpose"
		out.OriginLabel = inheritedFrom
		if parent != "" {
			out.JumpTarget = "purpose:" + parent
		}
	case local != nil && !fromProvider:
		out.OriginKind = "local_cli"
		out.OriginFile = local.OriginFile
		out.OriginLabel = Mc(l, "origin_local_cli", i18n.Args{"agent": AgentDisplayName(agent), "file": local.OriginFile})
		if local.SettingsTarget != "" {
			out.JumpTarget = "agent:" + local.SettingsTarget
		}
	case isManaged || (effProvider != nil && effProvider.Source == "persona"):
		out.OriginKind = "provider"
		out.OriginLabel = Mc(l, "origin_provider", i18n.Args{"provider": providerName})
		out.JumpTarget = "providers"
	case isLegacy:
		out.OriginKind = "hub_config"
		out.OriginLabel = Mc(l, "source_hub_config")
	default:
		out.OriginKind = "native_default"
		out.OriginLabel = nativeDefaultOrigin(l, effective.Provider, providerName)
	}

	if fromProvider {
		for _, st := range stored {
			if st.Name != launcherName {
				continue
			}
			if unlistedModel, unlisted := UnlistedGatewayModel(st, model); unlisted {
				out.Warning = i18n.T(l, "assistant-model_profiles.err_tier_model_not_listed", i18n.Args{
					"launcher": i18n.Verbatim(providerName), "model": i18n.Verbatim(unlistedModel),
				})
			}
			break
		}
	}

	if local != nil && local.Warning != "" {
		needsModel := override.Model == "" && local.IgnoredModel != ""
		needsEffort := override.Effort == "" && local.IgnoredModel == ""
		if needsModel || needsEffort {
			if local.SettingsTarget == "codex" && local.IgnoredModel != "" {
				if local.SuggestedModel != "" {
					out.Warning = Mc(l, "codex_invalid_model_warning_suggest", i18n.Args{"model": local.IgnoredModel, "suggestion": local.SuggestedModel})
				} else {
					out.Warning = Mc(l, "codex_invalid_model_warning", i18n.Args{"model": local.IgnoredModel})
				}
			} else {
				out.Warning = local.Warning
			}
			out.OriginFile = cmp.Or(out.OriginFile, local.OriginFile)
			out.IgnoredModel = local.IgnoredModel
			out.SuggestedModel = local.SuggestedModel
			if local.SettingsTarget != "" {
				out.WarningTarget = "agent:" + local.SettingsTarget
				if out.JumpTarget == "" {
					out.JumpTarget = out.WarningTarget
				}
			}
		}
	}
	return out
}

// nativeDefaultOrigin names a launcher's own default as the origin of a binding. The plain claude launcher is already
// named for its default ("Claude Code default"), so it stands as its own origin instead of reading "… default default".
func nativeDefaultOrigin(l i18n.Lang, provider, providerName string) string {
	if provider == "launcher.claude" && providerName == Mc(l, "provider_claude_default") {
		return providerName
	}
	return Mc(l, "origin_native_default", i18n.Args{"provider": providerName})
}

func (c *Component) resolvePurposeBinding(ctx context.Context, l i18n.Lang, p ModelPurpose, providers []ModelProvider, stored []StoredLauncher) *resolvedBinding {
	return c.resolveBindingFacts(
		ctx, l,
		p.ID, p.Name, p.Kind, p.modelParent, p.MachineID,
		p.Override, p.Effective, p.InheritedFrom,
		slices.Contains(p.Fields, "effort"), providers, stored,
	)
}

func (s *Component) resolvePurposePermission(ctx context.Context, l i18n.Lang, p ModelPurpose, base assistantwire.ModelBinding, providers []ModelProvider, stored []StoredLauncher) *resolvedPermission {
	if p.Kind != "launcher" || p.ID == kb.PurposeMeetingRoom || p.ID == PurposeReviewCode || !slices.Contains(p.Fields, "permission_mode") {
		return nil
	}
	name, isLauncher := strings.CutPrefix(p.Effective.Provider, "launcher.")
	var agent string
	var listed proto.PermissionModeSet
	if isLauncher && name != "" {
		for i := range providers {
			if providers[i].ID == p.Effective.Provider {
				agent = providers[i].Agent
				listed = providers[i].PermissionModes
				break
			}
		}
		for _, st := range stored {
			if st.Name == name {
				agent = cmp.Or(agent, st.AgentType())
				break
			}
		}
		if p.MachineID != "" {
			for _, c := range s.host.Hello(ctx).Models.Launchers[p.MachineID] {
				if c.Name == name {
					if c.AgentType != "" {
						agent = c.AgentType
					}
					if c.PermissionModes != 0 {
						listed = c.PermissionModes
					}
					break
				}
			}
		}
		if agent == "" {
			agent = InferAgentFromLauncherName(name)
		}
		if agent == "" && (name == "traex" || name == "pi" || name == "cursor") {
			agent = name
		}
	}
	purposeDisplay := cmp.Or(p.Name, PurposeName(l, p.ID), p.ID)
	parent := PermissionParent(p)
	parentBroken := p.ID != PurposeAgent && parent != "" && base.PermissionMode != "" && p.Override.Provider != "" && p.Override.Provider != base.Provider
	var brokenParentID, brokenParentName string
	if parentBroken {
		brokenParentID = parent
		brokenParentName = cmp.Or(PurposeName(l, parent), parent)
	}
	resolveUnpinned := func() resolvedPermission {
		if p.ID == PurposeAgent {
			return resolvedPermission{
				Mode:        proto.ModeDefault,
				SourceKind:  "safety_boundary",
				SourceLabel: Mc(l, "perm_source_safety_boundary"),
			}
		}
		// Human New Agent starts (agents_start.go) do not read Settings.DefaultPermissionMode; when agent.new has no
		// explicit mode override, the chosen launcher/CLI default governs.
		if p.ID == "agent.new" {
			return resolvedPermission{
				SourceKind:  "launcher_default",
				SourceLabel: Mc(l, "perm_source_launcher_default"),
			}
		}
		if parent != "" && base.PermissionMode != "" && (p.Override.Provider == "" || p.Override.Provider == base.Provider) {
			if PermissionModeSupportedForPurpose(p.ID, agent, listed, base.PermissionMode) {
				parentName := cmp.Or(PurposeName(l, parent), parent)
				return resolvedPermission{
					Mode:            base.PermissionMode,
					SourceKind:      "parent",
					SourceLabel:     Mc(l, "perm_source_parent", i18n.Args{"parent": parentName}),
					SourcePurposeID: parent,
				}
			}
		}
		if len(permissionModesForAgent(agent, listed)) == 0 {
			return resolvedPermission{
				SourceKind:       "launcher_default",
				SourceLabel:      Mc(l, "perm_source_launcher_default"),
				ParentBroken:     parentBroken,
				BrokenParentID:   brokenParentID,
				BrokenParentName: brokenParentName,
			}
		}
		if globalMode := s.host.Settings(ctx).defaultPermissionMode; globalMode != "" {
			if PermissionModeSupportedForPurpose(p.ID, agent, listed, globalMode) {
				return resolvedPermission{
					Mode:             globalMode,
					SourceKind:       "global_default",
					SourceLabel:      Mc(l, "perm_source_global_default"),
					ParentBroken:     parentBroken,
					BrokenParentID:   brokenParentID,
					BrokenParentName: brokenParentName,
				}
			}
			return resolvedPermission{
				SourceKind:       "launcher_default",
				SourceLabel:      Mc(l, "perm_source_launcher_default"),
				ParentBroken:     parentBroken,
				BrokenParentID:   brokenParentID,
				BrokenParentName: brokenParentName,
			}
		}
		if PermissionModeSupportedForPurpose(p.ID, agent, listed, proto.ModeBypass) {
			return resolvedPermission{
				Mode:             proto.ModeBypass,
				SourceKind:       "implicit_fallback",
				SourceLabel:      Mc(l, "perm_source_implicit_bypass"),
				ParentBroken:     parentBroken,
				BrokenParentID:   brokenParentID,
				BrokenParentName: brokenParentName,
				ImplicitBypass:   true,
			}
		}
		return resolvedPermission{
			SourceKind:       "launcher_default",
			SourceLabel:      Mc(l, "perm_source_launcher_default"),
			ParentBroken:     parentBroken,
			BrokenParentID:   brokenParentID,
			BrokenParentName: brokenParentName,
		}
	}

	unpinned := resolveUnpinned()
	if p.Override.PermissionMode != "" {
		if p.ID == PurposeAgent {
			if PermissionModeSupportedForPurpose(PurposeAgent, agent, listed, p.Override.PermissionMode) {
				return &resolvedPermission{
					Mode:                   p.Override.PermissionMode,
					SourceKind:             "explicit",
					SourceLabel:            Mc(l, "perm_source_explicit", i18n.Args{"purpose": purposeDisplay}),
					FallbackMode:           unpinned.Mode,
					FallbackSourceKind:     unpinned.SourceKind,
					FallbackSourceLabel:    unpinned.SourceLabel,
					FallbackImplicitBypass: unpinned.ImplicitBypass,
				}
			}
			return &unpinned
		}
		if !PermissionModeSupportedForPurpose(p.ID, agent, listed, p.Override.PermissionMode) {
			return &resolvedPermission{
				SourceKind:             "launcher_default",
				SourceLabel:            Mc(l, "perm_source_launcher_default"),
				ParentBroken:           parentBroken,
				BrokenParentID:         brokenParentID,
				BrokenParentName:       brokenParentName,
				FallbackMode:           unpinned.Mode,
				FallbackSourceKind:     unpinned.SourceKind,
				FallbackSourceLabel:    unpinned.SourceLabel,
				FallbackImplicitBypass: unpinned.ImplicitBypass,
			}
		}
		return &resolvedPermission{
			Mode:                   p.Override.PermissionMode,
			SourceKind:             "explicit",
			SourceLabel:            Mc(l, "perm_source_explicit", i18n.Args{"purpose": purposeDisplay}),
			ParentBroken:           parentBroken,
			BrokenParentID:         brokenParentID,
			BrokenParentName:       brokenParentName,
			FallbackMode:           unpinned.Mode,
			FallbackSourceKind:     unpinned.SourceKind,
			FallbackSourceLabel:    unpinned.SourceLabel,
			FallbackImplicitBypass: unpinned.ImplicitBypass,
		}
	}
	return &unpinned
}

func (e modelEvaluator) resolveProfilePurposeBinding(l i18n.Lang, id string, providers []ModelProvider, stored []StoredLauncher) *resolvedBinding {
	p, err := e.definition(id)
	if err != nil {
		return nil
	}
	result, err := e.evaluate(p, nil, nil)
	if err != nil {
		return nil
	}
	p.Override, p.Effective = result.record.Binding, result.effective
	p.InheritedFrom = inheritedLabel(l, p, result, providers)
	supportsEffort := p.Kind == "launcher"
	if p.Kind == "api" {
		p.MachineID = e.c.host.Settings(e.ctx).machineID
		for _, v := range providers {
			if v.ID == p.Effective.Provider && providerOffersAPIEffort(v) {
				supportsEffort = true
				break
			}
		}
	}
	return e.c.resolveBindingFacts(
		e.ctx, l,
		p.ID, p.Name, p.Kind, p.modelParent, p.MachineID,
		p.Override, p.Effective, p.InheritedFrom,
		supportsEffort, providers, stored,
	)
}

func (c *Component) resolveProfileTierBinding(
	ctx context.Context,
	l i18n.Lang,
	name string,
	tier ModelTier,
	providers []ModelProvider,
	stored []StoredLauncher,
) resolvedBinding {
	list := tier.List()
	if len(list) == 0 {
		return resolvedBinding{}
	}
	resolveOne := func(cand TierCandidate) resolvedBinding {
		binding := assistantwire.ModelBinding{
			Provider:     LauncherProvider(cand.Launcher),
			Model:        cand.Model,
			Effort:       cand.Effort,
			Orchestrator: cand.Orchestrator,
		}
		res := c.resolveBindingFacts(
			ctx, l,
			"", name, "launcher", "", "",
			binding, binding, "",
			true, providers, stored,
		)
		if res == nil {
			return resolvedBinding{}
		}
		return *res
	}
	out := resolveOne(list[0])
	cands := make([]resolvedTierCandidate, 0, len(list))
	for i, cand := range list {
		rb := out
		if i > 0 {
			rb = resolveOne(cand)
		}
		cands = append(cands, resolvedTierCandidate{
			Launcher:     cand.Launcher,
			Provider:     rb.Provider,
			ProviderName: rb.ProviderName,
			Model:        rb.Model,
			ModelName:    rb.ModelName,
			Effort:       rb.Effort,
			Speed:        cand.Speed,
			OriginKind:   rb.OriginKind,
		})
	}
	out.Candidates = cands
	return out
}

// ActiveModelProfileResolved returns the active model profile cloned with each tier candidate's
// concrete resolved model and effort filled from managed launcher config and cached defaults
// (never probing nodes). Stored profile bindings are never mutated.
func (c *Component) ActiveModelProfileResolved(ctx context.Context) (*ModelProfile, string, error) {
	c.models.Mu.Lock()
	p, active, err := c.ActiveModelProfile(ctx)
	var cloned *ModelProfile
	if p != nil {
		cp := CloneModelProfile(*p)
		cloned = &cp
	}
	c.models.Mu.Unlock()
	if err != nil || cloned == nil {
		return cloned, active, err
	}
	stored := c.StoredLaunchers(ctx)
	decl := c.ExecDecl(ctx)
	for name, tier := range cloned.Tiers {
		cloned.Tiers[name] = c.resolveTierCandidatesDisplay(ctx, "", tier, stored, decl)
	}
	return cloned, active, nil
}

func (c *Component) resolveTierCandidatesDisplay(ctx context.Context, machine string, tier ModelTier, stored []StoredLauncher, decl ExecDecl) ModelTier {
	list := tier.List()
	if len(list) == 0 {
		return tier
	}
	resolveCand := func(cand TierCandidate) TierCandidate {
		if alias, ok := decl.Alias(cand.Launcher); ok {
			cand.Runtime = cmp.Or(cand.Runtime, alias.Spec.Runtime)
		}
		rawModel := cand.Model
		model, effort := c.ResolveConcreteModelAndEffortOn(ctx, machine, bindingForTierCandidate(cand), true, stored)
		cand.Model = cmp.Or(model, rawModel)
		cand.Effort = decl.tierDisplayEffort(machine, cand, cand.Model, effort)
		return cand
	}
	if len(tier.Candidates) > 1 {
		cands := slices.Clone(tier.Candidates)
		for i := range cands {
			cands[i] = resolveCand(cands[i])
		}
		tier.Candidates = cands
		tier.SetFirst(cands[0])
		return tier
	}
	tier.SetFirst(resolveCand(tier.First()))
	return tier
}

// tierModelEfforts uses the model's declaration when present. An unknown catalog cannot rule out a portable profile.
func (d ExecDecl) tierModelEfforts(machine string, cand TierCandidate, model string) (levels []string, defaultEffort string) {
	alias, _ := d.Alias(cand.Launcher)
	channel := d.channelOn(cmp.Or(cand.Channel, alias.Spec.Channel), machine)
	runtime := cmp.Or(cand.Runtime, alias.Spec.Runtime)
	if rc, ok := d.Runtimes[runtime]; ok && rc.EffortVia == proto.EffortNone {
		return []string{"none"}, "none"
	}
	row, _, ok := FindModel(channel, cmp.Or(model, alias.Spec.Model))
	if !ok {
		return nil, ""
	}
	if row.EffortWire != nil && row.EffortWire.Via == proto.EffortNone {
		return []string{"none"}, "none"
	}
	levels = row.Efforts
	if len(levels) == 0 {
		levels = d.catalogEfforts(runtime, row.Canonical)
	}
	return levels, row.DefaultEffort
}

func (d ExecDecl) tierDisplayEffort(machine string, cand TierCandidate, model, effort string) string {
	levels, fallback := d.tierModelEfforts(machine, cand, model)
	if len(levels) == 0 || slices.Contains(levels, effort) {
		return effort
	}
	if slices.Contains(levels, fallback) {
		return fallback
	}
	return ""
}

func formatResolvedCandidateSummary(cand TierCandidate, model, effort string) string {
	parts := make([]string, 0, 4)
	if cand.Launcher != "" {
		parts = append(parts, cand.Launcher)
	}
	if m := cmp.Or(model, cand.Model); m != "" {
		parts = append(parts, m)
	}
	if e := cmp.Or(effort, cand.Effort); e != "" {
		parts = append(parts, e)
	}
	if proto.FasterSpeed(cand.Speed) {
		parts = append(parts, cand.Speed)
	}
	return strings.Join(parts, " · ")
}

func (c *Component) ResolveConcreteModelAndEffort(ctx context.Context, effective assistantwire.ModelBinding, supportsEffort bool, stored []StoredLauncher) (model, effort string) {
	return c.ResolveConcreteModelAndEffortOn(ctx, "", effective, supportsEffort, stored)
}

func (c *Component) ResolveConcreteModelAndEffortOn(ctx context.Context, machine string, effective assistantwire.ModelBinding, supportsEffort bool, stored []StoredLauncher) (model, effort string) {
	model, effort = effective.Model, effective.Effort
	if model != "" && !proto.ValidModelID(model) {
		model = ""
	}
	name, ok := strings.CutPrefix(effective.Provider, "launcher.")
	if !ok {
		return model, effort
	}
	var isManaged bool
	var agent, providerModel, providerEffort string
	for _, st := range stored {
		if st.Name == name {
			isManaged = true
			agent = st.AgentType()
			providerModel = st.Model
			providerEffort = st.Effort
			break
		}
	}
	if model == "" && providerModel != "" && proto.ValidModelID(providerModel) {
		model = providerModel
	}
	if !isManaged {
		agent = cmp.Or(agent, InferAgentFromLauncherName(name))
	}
	if machine == "" {
		machine = c.host.Settings(ctx).machineID
	}
	if machine == "" {
		for _, d := range c.host.DeviceList(ctx) {
			if d.Online {
				machine = d.ID
				break
			}
		}
	}
	var local *proto.LocalCLIDefault
	if !isManaged && machine != "" && agent != "" {
		local, _ = c.cachedLocalDefault(machine, name, agent)
	}
	if model == "" && local != nil && proto.ValidModelID(local.Model) {
		model = local.Model
	}
	var rows []proto.AgentModel
	if machine != "" {
		rows = c.cachedLauncherModelRows(ctx, machine, name)
	}
	if model == "" && len(rows) > 0 {
		for _, row := range rows {
			if row.Default {
				cand := cmp.Or(row.Resolved, row.ID)
				if row.ID == "default" {
					cand = row.Resolved
				}
				if cand != "" && proto.ValidModelID(cand) {
					model = cand
				}
				break
			}
		}
	}
	if supportsEffort && effort == "" && !proto.IsOrchestratorModelID(model) {
		var rowEfforts []string
		var rowDefaultEffort string
		if model != "" && len(rows) > 0 {
			for _, row := range rows {
				if row.ID == model || row.Resolved == model {
					rowEfforts = row.Efforts
					rowDefaultEffort = row.DefaultEffort
					break
				}
			}
		}
		switch {
		case effortAllowedForModel(providerEffort, rowEfforts):
			effort = providerEffort
		case localEffortAppliesToModel(agent, model, local, rowEfforts):
			effort = local.Effort
		case rowDefaultEffort != "":
			effort = rowDefaultEffort
		case agent == "agy":
			effort = agyModelEffortSuffix(model)
		}
	}
	return model, effort
}

func effortAllowedForModel(effort string, allowed []string) bool {
	return effort != "" && (len(allowed) == 0 || slices.Contains(allowed, effort))
}

func localEffortAppliesToModel(agent, model string, local *proto.LocalCLIDefault, allowed []string) bool {
	if local == nil || local.Effort == "" {
		return false
	}
	// Antigravity (agy) has no independent effort setting in settings.json; local.Effort
	// comes purely from local.Model's variant suffix. When a binding resolves to another
	// model, inheriting local.Model's effort misreports the selected model's real level.
	if agent == "agy" && model != "" && local.Model != model {
		return false
	}
	return effortAllowedForModel(local.Effort, allowed)
}

// DefaultCodingAgentSummary describes the configured Coding (agent.new) default for the snapshot line using stored
// bindings and managed metadata only (never RPCs), so main chat and orchestrators honor it instead of guessing.
func (c *Component) DefaultCodingAgentSummary(ctx context.Context) string {
	b, err := c.ResolveModel(ctx, "agent.new")
	if err != nil || b.Provider == "" {
		return ""
	}
	name, ok := strings.CutPrefix(b.Provider, "launcher.")
	if !ok || name == "" {
		return ""
	}
	label := name
	if managed, ok := c.ManagedNamed(ctx, name); ok {
		display := cmp.Or(managed.DisplayName, name)
		if agent := AgentDisplayName(managed.AgentType()); agent != "" && !strings.EqualFold(display, agent) {
			label = display + " (" + agent + ")"
		} else {
			label = display
		}
	} else if agent := AgentDisplayName(InferAgentFromLauncherName(name)); agent != "" {
		if strings.EqualFold(name, agent) {
			label = agent
		} else {
			label = agent + " (" + name + ")"
		}
	}
	parts := []string{label}
	if b.Model != "" {
		parts = append(parts, b.Model)
	}
	if b.Effort != "" && !proto.IsOrchestratorModelID(b.Model) {
		parts = append(parts, b.Effort)
	}
	return strings.Join(parts, " · ")
}
