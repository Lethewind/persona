package node

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude's initialize catalog marks its account recommendation as "default",
// even when the launcher's own --settings selects another model. Keep that
// native alias and its resolution, but identify the model a launch with no
// override uses. An uncertain match leaves the catalog alone and supplies no profile metadata.
func (n *Node) launcherSettingsModelDefault(ctx context.Context, launcher, cwd string, models []proto.AgentModel) ([]proto.AgentModel, *proto.LocalCLIDefault) {
	own := n.launcherOwnSettings(ctx, launcher)
	if own == "" {
		return models, nil
	}
	settings, err := readLauncherSettings(own, cwd, n.home)
	if err != nil || claudeSettingsModel(settings) == "" {
		return models, nil
	}
	// A wrapper we cannot inspect may add a model/effort flag or inherit a different environment. Its native
	// catalog stays authoritative; a settings file alone cannot establish what a new conversation will run.
	p, err := n.launcherProbe(ctx, launcher)
	if err != nil || p.Agent != "claude" || p.envUnknown {
		return models, nil
	}
	if p.File != "" && p.Shell == nil {
		// The static wrapper probe sees its flags and exports. Read the inherited shell separately.
		shell, err := shellEnvProbe(ctx)
		if err != nil {
			return models, nil
		}
		p.Shell = shell.Shell
	}
	env, known := n.launcherModelEnvironment(p, cwd)
	if !known {
		return models, nil
	}
	models, selected := configuredClaudeModelDefault(settings, env, p.Args, models)
	if selected < 0 {
		return models, nil
	}
	model := models[selected]
	local := &proto.LocalCLIDefault{Model: model.Resolved, Effort: model.DefaultEffort}
	if model.ID != "default" {
		local.Model = cmp.Or(local.Model, model.ID)
		if model.Name != local.Model {
			local.ModelName = model.Name
		}
	}
	if path := scriptShown(shellPath(strings.TrimSpace(own), n.home), n.home); strings.HasPrefix(path, "~/") {
		local.OriginFile = path
	}
	return models, local
}

// launcherModelEnvironment includes the shell's inherited variables, the launcher's changes and its profile's
// settings env. The explicit --settings env is applied last by configuredClaudeModelDefault.
func (n *Node) launcherModelEnvironment(p Probe, cwd string) (map[string]string, bool) {
	if p.Shell == nil {
		return nil, false
	}
	env := maps.Clone(p.Shell)
	for _, key := range p.Unset {
		delete(env, key)
	}
	maps.Copy(env, p.Env)
	dir := filepath.Join(n.home, ".claude")
	if value := env["CLAUDE_CONFIG_DIR"]; value != "" {
		var known bool
		dir, known = absConfigDir(value, n.home)
		if !known {
			return nil, false
		}
	}
	user, err := readLauncherSettings(filepath.Join(dir, "settings.json"), cwd, n.home)
	if err != nil && !os.IsNotExist(err) {
		return nil, false
	}
	maps.Copy(env, settingsEnv(user))
	return env, true
}

// configuredClaudeModelDefault is the root map-shaped adapter for the strongly
// typed modelswitch rule: production callers still pass the parsed
// settings.json map, and the white-box tests keep their original fixture.
func configuredClaudeModelDefault(settings map[string]any, inherited map[string]string, args []string, models []proto.AgentModel) ([]proto.AgentModel, int) {
	return modelswitch.ConfiguredClaudeModelDefault(claudeDefaultSettingsFromMap(settings), inherited, args, models)
}

// claudeDefaultSettingsFromMap projects a parsed settings.json document into
// the typed port. Non-string env values are ignored exactly as SettingsEnv
// does; a present non-object modelSettings is flagged malformed.
func claudeDefaultSettingsFromMap(raw map[string]any) modelswitch.ClaudeDefaultSettings {
	var s modelswitch.ClaudeDefaultSettings
	s.Model, _ = raw["model"].(string)
	if env, ok := raw["env"].(map[string]any); ok {
		s.Env = map[string]string{}
		for k, v := range env {
			if sv, ok := v.(string); ok {
				s.Env[k] = sv
			}
		}
	}
	s.EffortLevel, _ = raw["effortLevel"].(string)
	if value, present := raw["modelSettings"]; present {
		if perModel, ok := value.(map[string]any); ok {
			s.ModelSettings = make(map[string]struct{}, len(perModel))
			for k := range perModel {
				s.ModelSettings[k] = struct{}{}
			}
		} else {
			s.ModelSettingsMalformed = true
		}
	}
	return s
}

// claudeSettingsModel finds a default declared by an explicit settings file, including env-only profiles.
func claudeSettingsModel(settings map[string]any) string {
	model, _ := settings["model"].(string)
	envModel, _ := settingValue(settings, "env.ANTHROPIC_MODEL").(string)
	return modelswitch.ClaudeSettingsModel(model, envModel)
}

func (n *Node) launcherCodexModelConfig(ctx context.Context, launcher string) (home, model, effort, stamp string) {
	if managed, ok := n.managedLauncher(launcher); ok && managed.AgentType() == "codex" {
		env := managedEnv(managed)
		argv := launchArgv("codex", nil, managed.Args, "", managed.Model, env, "")
		return codexCatalogConfig(argv, append(withoutEnv(os.Environ(), envClearFor(managed)), env...), n.home)
	}
	p, err := n.keptProbe(ctx, launcher)
	if err != nil || p.Agent != "codex" || p.Shell == nil {
		return "", "", "", ""
	}
	env := maps.Clone(p.Shell)
	for _, key := range p.Unset {
		delete(env, key)
	}
	maps.Copy(env, p.Env)
	return codexCatalogConfig(append([]string{"codex"}, p.Args...), envList(env), n.home)
}

// codexCatalogConfig is the root wrapper for the modelswitch rule; the argv/env
// resolution and config fingerprint now live in the execution domain.
func codexCatalogConfig(argv, env []string, home string) (codexHome, model, effort, stamp string) {
	return modelswitch.CodexCatalogConfig(argv, env, home)
}

// configuredCodexModelDefault projects a Codex config selection onto the
// catalog via the modelswitch rule.
func configuredCodexModelDefault(model, effort string, models []proto.AgentModel) []proto.AgentModel {
	return modelswitch.ConfiguredCodexModelDefault(model, effort, models)
}

// localCLIDefault returns read-only local CLI config metadata (and any warning) for unmanaged launchers.
func (n *Node) localCLIDefault(agent, name string, models []proto.AgentModel) *proto.LocalCLIDefault {
	if n.home == "" {
		return nil
	}
	if _, managed := n.managedLauncher(name); managed {
		return nil
	}
	defaultModelRow := func(targetID string) *proto.AgentModel {
		if targetID != "" {
			for i := range models {
				if models[i].ID == targetID {
					return &models[i]
				}
			}
			for i := range models {
				if models[i].Resolved == targetID {
					return &models[i]
				}
			}
		}
		for i := range models {
			if models[i].Default {
				return &models[i]
			}
		}
		return nil
	}
	switch agent {
	case "codex":
		return codexLocalDefault(n.codexHome(), models)
	case "claude":
		raw, err := n.readClaudeSettings()
		if err != nil {
			raw = map[string]any{}
		}
		cfgModel, _ := settingValue(raw, "model").(string)
		cfgModel = strings.TrimSpace(cfgModel)
		defRow := defaultModelRow(cfgModel)
		modelID := cfgModel
		modelName := ""
		if defRow != nil {
			if modelID == "" {
				if defRow.ID == "default" && defRow.Resolved != "" {
					modelID = defRow.Resolved
				} else if defRow.ID != "default" {
					modelID = cmp.Or(defRow.Resolved, defRow.ID)
				}
			}
			if defRow.ID != "default" && defRow.Name != "" && defRow.Name != modelID {
				modelName = defRow.Name
			}
		}
		out := &proto.LocalCLIDefault{
			Model:          modelID,
			ModelName:      modelName,
			OriginFile:     "~/.claude/settings.json",
			SettingsTarget: "claude",
		}
		rawEffort, _ := settingValue(raw, "effortLevel").(string)
		rawEffort = strings.TrimSpace(rawEffort)
		switch {
		case rawEffort == "max":
			out.Warning = i18n.T(i18n.Lang("en"), "claude-settings.effort_max_ignored")
			if defRow != nil {
				out.Effort = defRow.DefaultEffort
			}
		case rawEffort != "" && rawEffort != effortAuto:
			out.Effort = rawEffort
		case defRow != nil:
			out.Effort = defRow.DefaultEffort
		}
		return out
	case agyAgent:
		raw, err := readSettingsFile(n.agyConfigPath())
		if err != nil {
			raw = map[string]any{}
		}
		cfgModel, _ := settingValue(raw, "model").(string)
		cfgModel = strings.TrimSpace(cfgModel)
		var defRow *proto.AgentModel
		if cfgModel != "" {
			for i := range models {
				if models[i].ID == cfgModel || models[i].Name == cfgModel {
					defRow = &models[i]
					break
				}
			}
		}
		if defRow == nil {
			defRow = defaultModelRow("")
		}
		modelID := cfgModel
		modelName := ""
		effort := ""
		if defRow != nil {
			modelID = cmp.Or(defRow.ID, cfgModel)
			if defRow.Name != "" && defRow.Name != modelID {
				modelName = defRow.Name
			}
			effort = defRow.DefaultEffort
		}
		var orch *proto.OrchestratorConfig
		if proto.IsOrchestratorModelID(modelID) {
			effort = ""
			orch = parseAgyOrchestratorSettings(raw, models)
		}
		return &proto.LocalCLIDefault{
			Model:          modelID,
			ModelName:      modelName,
			Effort:         effort,
			Orchestrator:   orch,
			OriginFile:     "~/.gemini/antigravity-cli/settings.json",
			SettingsTarget: agyAgent,
		}
	case ompAgent:
		b, err := os.ReadFile(n.ompConfigPath())
		var vals map[string]any
		if err == nil {
			vals = yamlSimpleParse(string(b))
		}
		modelID, _ := vals["modelRoles.default"].(string)
		modelID = strings.TrimSpace(modelID)
		effort, _ := vals["defaultThinkingLevel"].(string)
		effort = strings.TrimSpace(effort)
		defRow := defaultModelRow(modelID)
		if modelID == "" && defRow != nil {
			modelID = defRow.ID
		}
		modelName := ""
		if defRow != nil && defRow.Name != "" && defRow.Name != modelID {
			modelName = defRow.Name
		}
		if (effort == "" || effort == effortAuto) && defRow != nil {
			effort = defRow.DefaultEffort
		}
		return &proto.LocalCLIDefault{
			Model:          modelID,
			ModelName:      modelName,
			Effort:         effort,
			OriginFile:     "~/.omp/agent/config.yml",
			SettingsTarget: ompAgent,
		}
	default:
		return nil
	}
}

func parseAgyOrchestratorSettings(raw map[string]any, models []proto.AgentModel) *proto.OrchestratorConfig {
	m, ok := raw["orchestrator"].(map[string]any)
	if !ok {
		return nil
	}
	resolve := func(rawVal any) string {
		s, _ := rawVal.(string)
		s = strings.TrimSpace(s)
		if s == "" || agyCatalogIsOrchestrator(s, models) {
			return ""
		}
		id := agyResolveRoleID(s, models)
		if agyCatalogIsOrchestrator(id, models) {
			return ""
		}
		return id
	}
	return (&proto.OrchestratorConfig{
		Planner:  resolve(m["planner"]),
		Executor: resolve(m["executor"]),
	}).Normalized()
}
