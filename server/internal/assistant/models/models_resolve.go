package models

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistant/models/pace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Component) ModelBaseline(ctx context.Context, p ModelPurpose) (assistantwire.ModelBinding, string, error) {
	b, from, err := c.modelEvaluator(ctx).baseline(p, []string{p.ID})
	if from == modelDesktopFallback {
		from = Mc(c.RequestCtxLang(ctx), from)
	}
	return b, from, err
}

// PermissionParent is the use whose permission mode p follows when p sets none: its parent, except Lark /agent. Since
// #25834 Lark /agent's provider, model and effort follow the Conversation defaults, while its permission mode still
// follows Agents (agent.new), as before: moving the model did not change what it may do without asking.
func PermissionParent(p ModelPurpose) string {
	if p.ID == PurposeLarkAgent {
		return "agent.new"
	}
	return p.Parent
}

// modelAutoSource is (the catalog name of) what modelBaseline calls the default of an API use that runs on
// fallbackAPIProvider's pick; "Inherited from" names the pick (inheritedLabel).
const modelAutoSource = "source_auto"
const modelDesktopFallback = "source_desktop_fallback"

func backgroundModelChild(id string) bool {
	return id == "inbox.triage" || id == "agent.delegate" || id == PurposeTranslate
}

// inheritedLabel describes the evaluated baseline, including any model derived from a parent's connection.
func inheritedLabel(l i18n.Lang, p ModelPurpose, result modelEvaluation, providers []ModelProvider) string {
	if p.Override.Provider != "" {
		return ""
	}
	base, from := result.base, result.from
	name, model := base.Provider, base.Model
	for _, v := range providers {
		if v.ID == base.Provider {
			name, model = cmp.Or(v.Name, v.ID), cmp.Or(model, v.Model)
			break
		}
	}
	switch {
	case (p.ID == "agent.delegate" || p.ID == PurposeTranslate) && (p.Override.Model != "" || model == ""):
		return Mc(l, "source_delegate_connection", i18n.Args{"provider": name}) // the model is the user's pick, or the connection's own
	case p.ID == "agent.delegate" || p.ID == PurposeTranslate:
		return Mc(l, "source_delegate_default", i18n.Args{"provider": name, "model": model})
	case from == modelDesktopFallback:
		return Mc(l, from)
	case p.modelParent != "" && ModelRecordID(p) == p.ID:
		return PurposeName(l, p.modelParent)
	case from == Mc(l, modelAutoSource):
		return Mc(l, "source_auto_named", i18n.Args{"provider": name})
	}
	return from
}

// ModelNoAPIStatus explains an API use with nothing to call without assuming which launchers are installed.
const ModelNoAPIStatus = "status_no_api"

// modelRunAgentSupported reports whether a launcher running agent can answer API-kind background purposes via
// model.run with strict zero-tool, zero-MCP, zero-hook, and no-session-persistence isolation (#12027).
// An empty agent leaves the source/provenance checks to decide; a known family is admitted only when its
// DriverDescriptor declares the ModelRun behavior.
func modelRunAgentSupported(agent string) bool {
	if agent == "" {
		return true
	}
	d, ok := agentdesc.DescriptorForFamily(agent)
	return ok && d.Behaviors.ModelRun
}

// modelRunSourceSupported reports whether a launcher with the given source, agent, and built-in companion provenance
// can answer API-kind background purposes via model.run. Shell/PATH/built-in/Persona CLIs are permitted for supported
// agents; among runtime-backed launchers, only an Antigravity companion the node verified to run on its own agy is
// permitted: the built-in one, or an external one on the node's own agy sign-in (proto.Launcher.ModelRun, #28936).
func modelRunSourceSupported(source, agent string, builtinCompanion bool) bool {
	if !modelRunAgentSupported(agent) {
		return false
	}
	if RuntimeSource(source) {
		return builtinCompanion && compat.Source(source) == "agy" && agent == "agy"
	}
	return true
}

// dynamicDriverModelRunSupported requires both halves of the driver SPI
// contract. A descriptor missing either block grants nothing.
func dynamicDriverModelRunSupported(d *proto.DriverDescriptorWire) bool {
	return d != nil && d.Uses != nil && d.Uses.ModelInvocation && d.Behaviors != nil && d.Behaviors.ModelRun
}

func dynamicModelRunLauncherSupported(l proto.Launcher) bool {
	return !l.RemoteAgent && l.ModelRun && dynamicDriverModelRunSupported(l.Driver)
}

func modelRunLauncherSupported(l proto.Launcher) bool {
	if l.RemoteAgent {
		return false
	}
	// The node sets ModelRun only after verifying the live driver's descriptor
	// and invoker. Its descriptor supplies the same two capability facts here.
	if dynamicModelRunLauncherSupported(l) {
		return true
	}
	agent := viewAgent(LauncherView{Name: l.Name, Agent: l.Agent})
	return modelRunSourceSupported(l.Source, agent, l.BuiltinCompanion || l.ModelRun)
}

func (v LauncherView) modelRunSupported() bool {
	return modelRunLauncherSupported(proto.Launcher{
		Name: v.Name, Source: v.Source, Agent: v.Agent, BuiltinCompanion: v.builtinCompanion,
		ModelRun: v.modelRun, RemoteAgent: v.remoteAgent, Driver: v.driver,
	})
}

func (p ModelProvider) modelRunSupported() bool {
	return modelRunLauncherSupported(proto.Launcher{
		Source: p.Source, Agent: p.Agent, BuiltinCompanion: p.builtinCompanion,
		ModelRun: p.modelRun, RemoteAgent: p.remoteAgent, Driver: p.driver,
	})
}

// The zero modelRunViewStatus is a refusal.
type modelRunViewStatus struct {
	value string
}

var (
	modelRunViewRefused     = modelRunViewStatus{}
	modelRunViewSupported   = modelRunViewStatus{value: "supported"}
	modelRunViewUnavailable = modelRunViewStatus{value: "unavailable"}
	modelRunViewUnlisted    = modelRunViewStatus{value: "unlisted"}
)

// modelRunView reports whether the target can run the launcher or needs a fresh launcher list.
func (c *Component) modelRunView(ctx context.Context, name, machine string) modelRunViewStatus {
	// Catalog reconciliation resolves model bindings and can reach this check again.
	views := c.LauncherViewsFrom(ctx, c.ZshrcLaunchers(ctx, false), c.StoredLaunchers(ctx))
	saved, ok := c.ManagedNamed(ctx, name)
	elsewhere := ok && !c.RegisteredOn(saved, machine) // the name is machine's own launcher there
	for _, v := range views {
		if v.Name != name || elsewhere && v.Source == "persona" {
			continue
		}
		if v.Source == "persona" {
			if modelRunAgentSupported(viewAgent(v)) {
				return modelRunViewSupported
			}
			return modelRunViewRefused
		}
		if v.ModelRunMachines == nil {
			if v.modelRunSupported() {
				return modelRunViewSupported
			}
			return modelRunViewRefused
		}
		if machine == "" {
			if len(v.ModelRunMachines) > 0 {
				return modelRunViewSupported
			}
			return modelRunViewRefused
		}
		if slices.Contains(v.ModelRunMachines, machine) {
			return modelRunViewSupported
		}
		if slices.Contains(v.Machines, machine) {
			return modelRunViewRefused // the target listed it without model.run support
		}
		break
	}
	// The projected view only includes computers in the hub's current inventory (#31796).
	for _, l := range c.discoveredSeenSnapshot(ctx)[machine] {
		if l.Name != name {
			continue
		}
		if listedRCLauncher(l) && modelRunLauncherSupported(l) && c.IsDiscoveredAllowed(ctx, machine, l) {
			return modelRunViewUnavailable
		}
		return modelRunViewRefused
	}
	return modelRunViewUnlisted
}

// NoAPIStatus is the catalog key for an unconfigured API use, on the settings row and on a done judge's task alike.
func (c *Component) NoAPIStatus(ctx context.Context) string {
	return ModelNoAPIStatus
}

// ModelUnverified is the status of a use nothing is known to be wrong with. Not translated: the apps compare it to
// this text (iOS ModelConfigurationView, Android HttpVoiceExtensions) to leave it out.
const ModelUnverified = "未验证"

// MessagesAPI includes the legacy empty value for the Messages protocol.
func MessagesAPI(api string) bool { return api == "" || api == "messages" }

// fallbackAPIProvider names the managed connection an unconfigured API use runs on: the first direct API provider,
// else the first keyed launcher speaking Messages. Other launcher protocols cannot serve these uses. Hidden ones and
// ones without an address, a default model or a key are skipped. "" when there is none.
func FallbackAPIProviderFrom(stored []StoredLauncher, hidden []string) string {
	usable := func(l StoredLauncher) bool {
		if l.Kind == proto.KindFallback || proto.IsExternalLauncher(l.Name) || slices.Contains(hidden, l.Name) || l.BaseURL == "" || l.Model == "" || l.KeySealed == "" {
			return false
		}
		_, unlisted := UnlistedGatewayModel(l, "")
		return !unlisted
	}
	for _, l := range stored {
		if l.Kind == "api" && usable(l) {
			return l.Name
		}
	}
	for _, l := range stored {
		if l.Kind != "api" && MessagesAPI(l.API) && usable(l) {
			return l.Name
		}
	}
	return ""
}

func (c *Component) FallbackAPIProvider(ctx context.Context) string {
	return FallbackAPIProviderFrom(c.StoredLaunchers(ctx), c.HiddenLaunchers(ctx))
}

// MergeModel puts over's choices on base: another provider starts from nothing (its model, effort and permission mode are its own).
func MergeModel(base, over assistantwire.ModelBinding) assistantwire.ModelBinding {
	if over.Provider != "" && over.Provider != base.Provider {
		base = assistantwire.ModelBinding{Provider: over.Provider, ConfigDir: base.ConfigDir}
	}
	if over.Model != "" {
		base.Model = over.Model
		if !proto.IsOrchestratorModelID(over.Model) {
			base.Orchestrator = proto.OrchestratorConfig{}
		}
	}
	if over.Effort != "" {
		base.Effort = over.Effort
	} else if proto.IsOrchestratorModelID(base.Model) {
		base.Effort = ""
	}
	if !over.Orchestrator.Empty() {
		if over.Orchestrator.Planner != "" {
			base.Orchestrator.Planner = over.Orchestrator.Planner
		}
		if over.Orchestrator.Executor != "" {
			base.Orchestrator.Executor = over.Orchestrator.Executor
		}
	} else if base.Model != "" && !proto.IsOrchestratorModelID(base.Model) {
		base.Orchestrator = proto.OrchestratorConfig{}
	}
	if over.PermissionMode != "" {
		base.PermissionMode = over.PermissionMode
	}
	if over.ConfigDir != "" {
		base.ConfigDir = over.ConfigDir
	}
	base.Orchestrator = base.Orchestrator.Value()
	return base
}

// EffectiveModel merges a sparse binding and fills purpose defaults.
func EffectiveModel(p ModelPurpose, base, over assistantwire.ModelBinding) assistantwire.ModelBinding {
	if p.ID == "inbox.triage" && p.modelParent != "" && over.Provider != "" {
		// An explicit triage connection owns its model and effort, even when KB uses the same connection.
		base = assistantwire.ModelBinding{ConfigDir: base.ConfigDir}
	}
	b := MergeModel(base, over)
	if (p.ID == "inbox.triage" || TriageOperation(p.ID)) && b.Effort == "" {
		// Sorting's operations are its short calls: one set to a connection of its own does not think either.
		b.Effort = "off"
	}
	return b
}

// ResolveModel evaluates a purpose with the live model records and launchers.
func (c *Component) ResolveModel(ctx context.Context, id string) (assistantwire.ModelBinding, error) {
	return c.ResolveModelRecord(ctx, id, nil)
}

// ResolveModelRecord is resolveModel on id's record r when the caller has read it already (nil: it reads it).
func (c *Component) ResolveModelRecord(ctx context.Context, id string, r *ModelRecord) (assistantwire.ModelBinding, error) {
	b, _, err := c.resolveModelRecord(ctx, id, r)
	return b, err
}

// resolveModelRecord also returns the evaluated record, including the owner record of a shared purpose.
func (c *Component) resolveModelRecord(ctx context.Context, id string, r *ModelRecord) (assistantwire.ModelBinding, ModelRecord, error) {
	e := c.modelEvaluator(ctx)
	p, err := e.definition(id)
	if err != nil {
		return assistantwire.ModelBinding{}, ModelRecord{}, err
	}
	result, err := e.evaluate(p, r, nil)
	if err != nil {
		return result.effective, result.record, err
	}
	result.effective, err = c.resolveConfiguredFamilyAlias(ctx, result.effective)
	return result.effective, result.record, err
}

func LauncherProvider(name string) string {
	if name == "" {
		return ""
	}
	return "launcher." + name
}

// ApiConfig is the connection an API binding calls, with its key opened.
func (s *Component) ApiConfig(ctx context.Context, b assistantwire.ModelBinding) (ai.Config, error) {
	_, snapshot := inheritanceSnapshotFrom(ctx)
	return s.apiConfig(ctx, b, !snapshot)
}

// apiConfig also resolves the stored selection without checking node availability or opening credentials.
func (s *Component) apiConfig(ctx context.Context, b assistantwire.ModelBinding, connect bool) (ai.Config, error) {
	var c ai.Config
	if err := checkExternalPurpose(b); err != nil {
		return c, err
	}
	var providerModels []proto.ProviderModel
	if strings.HasPrefix(b.Provider, "legacy.") {
		c = s.legacyModelConfig(ctx, b.Provider)
	} else if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
		found := false
		stored := s.StoredLaunchers(ctx)
		for _, l := range stored {
			if l.Name == name {
				if l.Kind == proto.KindFallback {
					return s.fallbackAPIConfig(ctx, stored, name, b, connect)
				}
				if b.Model == "" {
					if model, unlisted := UnlistedGatewayModel(l, ""); unlisted {
						if connect {
							if refreshed := s.refreshExpiredGatewayCatalog(ctx, l); refreshed.GatewayCatalog != l.GatewayCatalog {
								l = refreshed
								model, unlisted = UnlistedGatewayModel(l, "")
							}
						}
						if unlisted {
							return c, i18n.Err("assistant-model_profiles.err_tier_model_not_listed", i18n.Args{"launcher": l.Name, "model": model})
						}
					}
				}
				if l.Local || l.Kind != "api" && !MessagesAPI(l.API) {
					break // no gateway the manager can call: its CLI answers on a computer (models_run.go)
				}
				if err := checkAPITransport(l.Kind, l.API, l.Proxy, l.NoProxy, l.HeadersSealed != ""); err != nil {
					return c, err
				}
				base, err := s.directBase(ctx, l, l.ViaMachine)
				if err != nil {
					return c, err
				}
				c = ai.Config{API: l.API, BaseURL: base, Model: l.Model, ReasoningEffort: l.Effort, Bearer: l.BearerAuth(),
					ViaMachine: strings.TrimSpace(l.ViaMachine), Proxy: strings.TrimSpace(l.Proxy), NoProxy: strings.TrimSpace(l.NoProxy)}
				providerModels = resolvedProviderModels(l)
				model, err := resolveAPITierAlias(l, cmp.Or(b.Model, l.Model))
				if err != nil {
					return c, err
				}
				c.Model, b.Model = model, ""
				if err := checkViaProxy(c.ViaMachine, c.Proxy, c.NoProxy); err != nil {
					return c, err
				}
				if connect {
					if err := s.openAPIConfig(ctx, l, &c); err != nil {
						return c, err
					}
				}
				found = true
				break
			}
		}
		if !found { // plain claude, a computer's own launcher, a managed one without a Messages gateway
			// Claude Code, Codex, and Antigravity launchers (an empty agent is Claude Code) known to the manager and
			// backed by a CLI or the verified built-in Antigravity companion: a deleted or unsupported launcher/runtime
			// is an error (#12027).
			viaMachine := s.host.Settings(ctx).machineID
			if connect && name != "claude" {
				// A node too old for a local launcher would run its own launcher of the name.
				if err := s.LauncherScopeErr(ctx, viaMachine, name); LocalNodeRefused(err) {
					return c, err
				}
				status := s.modelRunView(ctx, name, viaMachine)
				if status != modelRunViewSupported {
					if viaMachine != "" && (status == modelRunViewUnavailable || status == modelRunViewUnlisted) {
						s.refreshModelRunLauncher(ctx, viaMachine, name, false)
						if status == modelRunViewUnavailable {
							return c, modelRunUnavailable(name)
						}
					}
					return c, i18n.Err("assistant-models.err_not_callable")
				}
			}
			c = ai.Config{RunLauncher: name, ViaMachine: viaMachine}
			if connect && c.ViaMachine == "" {
				return c, i18n.Err("assistant-models.err_run_no_machine")
			}
		}
	} else {
		return c, i18n.Err("assistant-models.err_not_api")
	}
	if proto.IsExternalLauncher(c.RunLauncher) {
		return c, i18n.Err("external-adapter.purpose_unsupported")
	}
	if b.Model != "" {
		c.Model = b.Model
	}
	if b.Effort != "" {
		c.ReasoningEffort = b.Effort
	}
	if c.RunLauncher != "" && !(&b.Orchestrator).Empty() {
		o := b.Orchestrator.Value()
		c.OrchestratorPlanner, c.OrchestratorExecutor = o.Planner, o.Executor
	}
	if c.API != "" && c.API != "messages" && c.API != "responses" && c.API != "chat" {
		return c, i18n.Err("assistant-models.err_api_protocol")
	}
	// Match the concrete leaf after fallback expansion and tier alias resolution.
	if policy := s.host.Hello(ctx).Agents.Triage.Channel429; policy != nil && pace.PolicyEnabled(policy) {
		for _, limit := range policy.ModelLimits {
			if limit.Provider == b.Provider && strings.TrimSpace(limit.Model) != "" &&
				strings.EqualFold(strings.TrimSpace(limit.Model), strings.TrimSpace(c.Model)) {
				c.ModelLimit = limit
				break
			}
		}
	}
	c.ModelEfforts, c.ModelNoEffort = ai.ProviderModelCapabilities(providerModels, c.Model)
	c.ModelMaxOutputTokens = ai.ProviderModelMaxOutputTokens(providerModels, c.Model)
	c.ModelNoImageInput = ai.ProviderModelNoImageInput(providerModels, c.Model)
	c.ReasoningEffort = apiModelEffort(c.API, providerModels, c.Model, c.ReasoningEffort)
	c.ReasoningEffort = ai.ConnectionReasoningEffort(c.BaseURL, c.API, c.Model, c.ReasoningEffort)
	return c, nil
}

func (s *Component) openAPIConfig(ctx context.Context, launcher StoredLauncher, c *ai.Config) error {
	// Routed and manager-owned calls share the selection/opening path (#23745), as do provider probes.
	key, _, via, err := s.openRoutedManagedKey(ctx, launcher, launcher.ViaMachine)
	if err != nil {
		return err
	}
	c.APIKey, c.ViaMachine = key, via
	if launcher.HeadersSealed == "" {
		return nil
	}
	headers, err := s.OpenKey(launcher.HeadersSealed)
	if err != nil {
		return i18n.Err("assistant-models_probe.err_open_headers")
	}
	if err := checkHeaders(headers); err != nil {
		return err
	}
	if launcher.Kind != "api" && !launcher.CustomHeadersSupported() {
		return errRuntimeHeaders
	}
	for _, header := range parseHeaders(headers) {
		name := http.CanonicalHeaderKey(header[0])
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		c.Headers[name] = header[1]
		if strings.EqualFold(header[0], "User-Agent") {
			value := header[1]
			c.UserAgent = &value
		}
	}
	return nil
}

// resolvedProviderModels merges the launcher's synced gateway catalog with saved model metadata so live-discovered
// model capabilities (Efforts, AllEfforts, NoEffort, MaxOutputTokens, ImageInput) reach apiConfig even for models
// that were not manually saved in l.Models.
func resolvedProviderModels(l StoredLauncher) []proto.ProviderModel {
	if l.GatewayCatalog == nil || len(l.GatewayCatalog.Models) == 0 {
		return l.Models
	}
	rows, _ := reconcileGatewayCatalog(l, nil)
	if len(l.Models) == 0 {
		return rows
	}
	seen := make(map[string]bool, len(rows))
	for _, m := range rows {
		seen[m.ID] = true
	}
	for _, m := range l.Models {
		if m.ID != "" && !seen[m.ID] {
			rows = append(rows, m)
			seen[m.ID] = true
		}
	}
	return rows
}

func apiModelEffort(api string, models []proto.ProviderModel, model, effort string) string {
	switch {
	case proto.IsOrchestratorModelID(model):
		return ""
	case api == "chat":
		return ai.ChatEffortForModel(models, model, effort)
	case MessagesAPI(api):
		return ai.MessagesEffortForModel(models, model, effort)
	default:
		return effort
	}
}

// PurposeModel is purpose id's model, resolved at the start of every request.
func (c *Component) PurposeModel(id string) *ai.Client {
	return c.PurposeModelFor(id, "")
}

func (c *Component) PurposeModelFor(id, operation string) *ai.Client {
	return ai.NewResolved(func(ctx context.Context) (*ai.Client, error) {
		client, _, err := c.ResolvePurposeClient(ctx, id, operation)
		return client, err
	})
}

// ModelUsable says whether an API binding can be called: it resolves to an address, a model and a key.
func (s *Component) ModelUsable(ctx context.Context, b assistantwire.ModelBinding) bool {
	c, err := s.ApiConfig(ctx, b)
	return err == nil && c.Configured()
}

func (c *Component) ModelFingerprint(ctx context.Context, id string) (string, error) {
	b, err := c.ResolveModel(ctx, id)
	if err != nil {
		return "", err
	}
	return c.ModelBindingFingerprint(ctx, b), nil
}

// ModelBindingFingerprint changes when what the binding runs on does (the provider's settings, the key sealed anew).
func (c *Component) ModelBindingFingerprint(ctx context.Context, b assistantwire.ModelBinding) string {
	return c.bindingFingerprint(ctx, b, false)
}

// processBindingFingerprint is modelBindingFingerprint for a running process (finishModel): a launcher is hashed by its
// procRev, so a change of its models alone restarts nothing.
func (c *Component) processBindingFingerprint(ctx context.Context, b assistantwire.ModelBinding) string {
	return c.bindingFingerprint(ctx, b, true)
}

func (c *Component) bindingFingerprint(ctx context.Context, b assistantwire.ModelBinding, process bool) string {
	b.ConfigDir = ""      // where new conversations start, not what this binding runs on (#4633)
	b.PermissionMode = "" // applies to new starts/conversations, does not restart running ones
	raw, _ := json.Marshal(b)
	if strings.HasPrefix(b.Provider, "legacy.") {
		v, _ := json.Marshal(c.legacyModelConfig(ctx, b.Provider))
		raw = append(raw, v...)
	}
	if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
		stored := c.StoredLaunchers(ctx)
		for _, l := range stored {
			if l.Name == name {
				l.GatewayCatalog = nil // discovery is catalog data, not a change of execution settings
				v, _ := json.Marshal(l)
				if process {
					v = []byte(l.ProcRevFor(l.KeySealed))
				}
				raw = append(raw, v...)
				if l.Kind == proto.KindFallback {
					for _, t := range fallback.Expand(managedLaunchersOf(stored), name, b.Model, b.Effort) {
						raw = append(raw, []byte(c.bindingFingerprint(ctx, assistantwire.ModelBinding{Provider: t.Provider, Model: t.Model, Effort: t.Effort}, process))...)
					}
				}
				break
			}
		}
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *Component) fallbackAPIConfig(ctx context.Context, stored []StoredLauncher, name string, b assistantwire.ModelBinding, connect bool) (ai.Config, error) {
	var firstCfg ai.Config
	hasFirst := false
	hidden := s.HiddenLaunchers(ctx)
	for _, t := range fallback.Expand(managedLaunchersOf(stored), name, b.Model, b.Effort) {
		if _, unlisted := unlistedFallbackTarget(stored, t, b.Model); unlisted {
			continue
		}
		if ln, ok := strings.CutPrefix(t.Provider, "launcher."); ok && (proto.IsExternalLauncher(ln) || slices.Contains(hidden, ln)) {
			continue
		}
		cfg, err := s.apiConfig(ctx, assistantwire.ModelBinding{Provider: t.Provider, Model: t.Model, Effort: t.Effort}, connect)
		if err != nil || cfg.RunLauncher != "" || !cfg.Configured() {
			continue
		}
		if !hasFirst {
			firstCfg, hasFirst = cfg, true
		}
		if !connect {
			return cfg, nil
		}
		if ai.HeldActive(cfg) == nil && !s.terminalCooldown.CoolingDown(terminalCooldownKey{Provider: t.Provider, Model: cmp.Or(cfg.Model, t.Model)}) && !s.viaMachineUnavailable(ctx, cfg.ViaMachine) {
			return cfg, nil
		}
	}
	if hasFirst {
		return firstCfg, nil
	}
	return ai.Config{}, i18n.Err("assistant-models_launchers.err_fallback_no_target", i18n.Args{"name": name})
}
