package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The built-in feature modules (docs/architecture/core-and-modules.md): the assistant reaches them only through its
// kernel (internal/assistant/kernel), which loads those compiled in (internal/modules/all) and switched on.

const modulesKey = db.ModulesSettingKey

// ModuleSwitch is the value of the modules settings row.
type ModuleSwitch = settings.ModuleSwitch

// ReadModuleSwitch reads the modules settings row: the ids of the modules switched off, built-in ones, client-only
// ones (modapi.ClientModules) and those installed extensions may supply (modapi.ExtensionModules). The manager reads it
// when it starts (main.go) and hands it to New, which reads
// no database. The running manager can also apply hot choices when the row changes.
func ReadModuleSwitch(ctx context.Context, st Store, logf func(format string, args ...any)) []string {
	return readModuleSwitchFor(ctx, st, kernel.Builtin(), logf)
}

// readModuleSwitchFor is ReadModuleSwitch evaluated against an explicit module list (including any module whose
// manifest declares "default": "off").
func readModuleSwitchFor(ctx context.Context, st Store, mods []modapi.Module, logf func(format string, args ...any)) []string {
	return settings.StartupSwitch(ctx, st, func(ctx context.Context) (bool, error) {
		var profile Settings
		_, err := st.Setting(ctx, settingsKey, &profile)
		return profile.hasTaskWorkspaceSettings(), err
	}, logf).Off(mods)
}

func (host settingsHost) ModuleSnapshot(ctx context.Context) settings.ModuleSnapshot {
	return host.s.moduleRuntime.For(ctx)
}

func (host settingsHost) CurrentModuleSnapshot() settings.ModuleSnapshot {
	return host.s.moduleRuntime.Current()
}

// loadModules seals the Core route bindings and supplies the ports once per Manager.
func (s *Service) loadModules(mods []modapi.Module, off []string) {
	s.backgroundComponents.briefing = s.newBriefing(briefingadapt.Installed(func() any { return s.ext }))
	s.origins.publishing = webpublishadapt.Bind(webPublishHost{viewsHost{s, s, s, s}}, func() any { return s.ext }, s.appCall)
	s.moduleChanges = settings.NewModuleChanges(func(ctx context.Context, sw ModuleSwitch) error {
		before := s.moduleRuntime.Current()
		return s.moduleRuntime.Publish(sw, func(toolsChanged bool) {
			if ext, ok := s.ext.(interface{ SyncModules(moduleswitch.Set) }); ok {
				ext.SyncModules(s.moduleRuntime.Current().Switch())
			}
			if toolsChanged {
				s.mcpChanges.Notify()
			}
			if !slices.Equal(before.Kernel().Modules(), s.moduleRuntime.Current().Kernel().Modules()) {
				broadcastSettingsChanged(ctx, s)
			}
			if hub, ok := s.currentHub().(interface{ PublishManagerStatus() }); ok {
				hub.PublishManagerStatus()
			}
		})
	})
	s.moduleChanges.Routes(s.handle, s.managerIdentity, settingsHost{s, s})
	s.moduleRuntime.Load(mods, off, s.modulePorts(), reservedCoreToolNames(), s.moduleRoute, s.logf)
}

func (s *Service) moduleRoute(pattern string, handler http.HandlerFunc) http.HandlerFunc {
	return s.scopeRoute(pattern, func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(larkhost.WithLayer(r.Context(), s.larkModule)))
	})
}

func (s *Service) moduleKernel(ctx context.Context) *kernel.Kernel {
	return s.moduleRuntime.For(ctx).Kernel()
}

// reservedCoreToolNames are names a module may not take, whether a conditional core tool is enabled now or later.
func reservedCoreToolNames() map[string]bool {
	out := map[string]bool{}
	for _, name := range slices.Concat(agentKnowledgeToolNames, toolfold.TaskKernelToolNames) {
		out[name] = true
	}
	for _, name := range append(slices.Clone(toolNames), ownerActionPrepareTool, "todo_split", "todo_merge", "todo_external_run", "todo_evidence_add", "health_intake", "health_strength", "urgent_call", knowledge.FolderSearchTool, knowledge.FolderReadTool, spaceStateTool, externalSourcesReadTool, externalSourcesWriteTool, "kb_graph", "kb_relations", "direction_get",
		"resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", assistantwire.ResourceLaneTool, assistantwire.ResourceLaneControlTool, expandEventTool, channelroute.ReplyTool) {
		out[name] = true
	}
	// Reserve the original history tools before installation discovery.
	for _, name := range knowledgeuihost.Tools(moduleswitch.Set{}) {
		out[name] = true
	}
	return out
}

func (s *Service) weeklyReviews() reviews.WeeklyCompat {
	host, _ := s.ext.(reviews.InstallationHost)
	return reviews.NewWeeklyCompat(host)
}

type weeklySettings struct{ reviews.WeeklyCompat }

func (weekly weeklySettings) PrepareChange(ctx context.Context, raw json.RawMessage) (*settings.ModuleValueChange, string, error) {
	proposal, err := weekly.PrepareSetting(ctx, raw)
	if err != nil {
		return nil, "", err
	}
	return settings.WeeklyChange(proposal.Before, proposal.After, proposal.CardText, proposal.Apply)
}

func (s *Service) moduleFeatures() []string {
	features := s.moduleRuntime.Current().Features()
	if s.ext == nil && knowledgeuihost.InBuild(s.moduleSwitch) {
		return append(features, "module."+knowledgeuihost.ModuleID)
	}
	return s.moduleChanges.Features(s.runCtx(), features)
}

// moduleTools are the loaded modules' MCP definitions. Off modules and unavailable tools contribute none.
func (s *Service) moduleTools(ctx context.Context) []proto.Tool {
	var out []proto.Tool
	for _, tool := range s.moduleKernel(ctx).MCPTools() {
		if tool.Available != nil && !tool.Available(ctx) {
			continue
		}
		out = append(out, proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: json.RawMessage(tool.InputSchema)})
	}
	return append(out, s.origins.publishing.Tools(ctx)...)
}

// runModuleTool dispatches a loaded module's tool; ok is false for an off, unavailable, or unknown tool. The caller's bare machine
// and session strings become the contract's ID types here, once, and the module's result becomes the text every
// tool returns.
func (s *Service) runModuleTool(ctx context.Context, machine, self, name string, args json.RawMessage) (out string, err error, ok bool) {
	if webpublishadapt.IsTool(name) {
		if _, ok := s.origins.publishing.Tool(ctx, name); !ok {
			return "", nil, false
		}
		tooltelemetry.RecognizeTool(ctx, name)
		out, err := s.origins.publishing.Call(ctx, machine, self, name, args)
		return out, err, true
	}
	tool, ok := s.moduleKernel(ctx).MCPTool(name)
	if !ok || (tool.Available != nil && !tool.Available(ctx)) {
		return "", nil, false
	}
	tooltelemetry.RecognizeTool(ctx, name)
	res, err := tool.Run(ctx, modapi.ToolCall{Machine: wireids.MachineID(machine), Session: wireids.SessionID(self), Args: modapi.ToolArgs(args)})
	return res.Text, err, true
}

type moduleValue = settings.ModuleValue

func (host settingsHost) BriefingSetting(ctx context.Context) (modapi.Setting, bool) {
	return briefingadapt.Setting(briefPromptPort{}), host.s.backgroundComponents.briefing.Enabled(ctx)
}

// moduleField locates the stored value shared by reads and writes, including while its module is off.
func moduleField(v *Settings, key string) *moduleValue {
	switch key {
	case settings.BriefingWaitsKey:
		return &v.BriefingWaits
	case modapi.OwnerWordsProgressAwayKey:
		return &v.ProgressAway
	case modapi.OwnerWordsTriageEnabledKey:
		return &v.OwnerWordsTriageEnabled
	case modapi.OwnerWordsTriageEveryKey:
		return &v.OwnerWordsTriageEvery
	}
	return nil
}

func moduleStored(v Settings, key string) json.RawMessage {
	if field := moduleField(&v, key); field != nil {
		return json.RawMessage(*field)
	}
	return nil
}

func (host settingsHost) ReversibleSettingsEnabled(ctx context.Context) bool {
	return host.s.reversibleSettingsEnabled(ctx)
}

func (host settingsHost) ReadModuleValue(ctx context.Context, key string) json.RawMessage {
	return moduleStored(host.s.settings(ctx), key)
}

func (host settingsHost) UpdateModuleValue(ctx context.Context, key string, assign func(*moduleValue) error) error {
	_, err := host.s.updateSettings(ctx, func(profile *Settings) error {
		return assign(moduleField(profile, key))
	})
	if err == nil {
		host.s.settingsChanged(ctx)
	}
	return err
}

func unavailableModuleSetting(key string) error { return settings.UnavailableModuleSetting(key) }

// briefingWaits are the wait rules of the routine facts' module for the settings v; false when no module gives the
// routine facts (no verified provider is enabled).
func (s *Service) briefingWaits(ctx context.Context, v Settings) (briefingadapt.WaitRules, bool) {
	if !s.backgroundComponents.briefing.Enabled(ctx) {
		return nil, false
	}
	return briefingadapt.WaitsOf(moduleStored(v, briefingadapt.SettingKey)), true
}

// briefingOn says whether the program supplies routine facts: without one a routine with facts on opens with none, and
// a daily report with the north star's lines alone.
func (s *Service) briefingOn() bool {
	return s.backgroundComponents.briefing.Enabled(s.runCtx())
}

// briefingRunner admits new work only while the installed program is enabled.
func (s *Service) briefingRunner(ctx context.Context) (*briefingadapt.Runner, bool) {
	if !s.backgroundComponents.briefing.Enabled(ctx) {
		return nil, false
	}
	return s.backgroundComponents.briefing, true
}
