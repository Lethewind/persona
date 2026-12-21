// Launcher default-model selection rules: which catalog row a launcher starts
// on when its own settings, inherited environment or command-line arguments
// name a model/effort. These rules used to live in the node root package; the
// node keeps the filesystem/Node-coupled resolution and projects its parsed
// settings map into the strongly typed ClaudeDefaultSettings port here.

package modelswitch

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// ClaudeDefaultSettings is the strongly typed subset of a Claude Code
// settings.json document that drives launcher default/effort precedence.
//
// The unexported struct plus the ClaudeDefaultSettings alias keeps the
// package's exported-record count at zero while field access and composite
// literals keep working for callers.
type claudeDefaultSettings struct {
	// Model is settings.model after trimming.
	Model string
	// Env is the string-valued settings.env block.
	Env map[string]string
	// EffortLevel is settings.effortLevel.
	EffortLevel string
	// ModelSettings is the parsed settings.modelSettings object. A nil map
	// means the key is absent or null; an empty map is an explicit empty object.
	ModelSettings map[string]struct{}
	// ModelSettingsMalformed marks a present modelSettings value that is not a
	// JSON object; the rule then keeps the native catalog default.
	ModelSettingsMalformed bool
}

// ClaudeDefaultSettings is the exported alias for the typed settings port.
type ClaudeDefaultSettings = claudeDefaultSettings

// claudeEffortOptions is the verbatim effortLevel enum from the shared Claude
// settings catalog ("auto" plus low/medium/high/xhigh; "max" is deliberately
// not accepted from settings.json).
var claudeEffortOptions = func() []string {
	for _, spec := range claude.SettingsCatalog() {
		if spec.Key() == "effortLevel" {
			return spec.Options()
		}
	}
	return []string{EffortAuto, "low", "medium", "high", "xhigh"}
}()

// ClaudeSettingsModel finds a default declared by an explicit settings file,
// including env-only profiles.
func ClaudeSettingsModel(model, envModel string) string {
	model = cmp.Or(strings.TrimSpace(model), strings.TrimSpace(envModel))
	if !proto.ValidModelID(model) {
		return ""
	}
	return model
}

// ConfiguredClaudeModelDefault applies a launcher's configured model and
// effort precedence to its native catalog. It returns the catalog (possibly
// with the selected row's Default/DefaultEffort projected) and the selected
// index, or -1 when the configuration cannot establish a unique default. The
// input catalog is never mutated.
func ConfiguredClaudeModelDefault(settings ClaudeDefaultSettings, inherited map[string]string, args []string, models []proto.AgentModel) ([]proto.AgentModel, int) {
	model := ClaudeSettingsModel(settings.Model, settings.Env["ANTHROPIC_MODEL"])
	if model == "" {
		return models, -1
	}
	env := make(map[string]string, len(inherited)+len(settings.Env))
	maps.Copy(env, inherited)
	maps.Copy(env, settings.Env)
	override := ModelArg(args)
	if override == "" {
		override = env["ANTHROPIC_MODEL"]
	}
	if override != "" && override != model {
		return models, -1 // the effective command or environment declares another default
	}
	out, selected := ConfiguredModelDefault(model, models)
	if selected < 0 {
		return models, selected
	}
	// Environment beats --effort, which beats the persisted default. An unknown or unsupported override is not
	// permission to display the lower-priority setting; keep the native catalog's effort in that case.
	effort := env["CLAUDE_CODE_EFFORT_LEVEL"]
	if effort == "" {
		effort = ClaudeCatalogEffortArg(args)
	}
	if effort == "" {
		// A saved per-model level beats effortLevel in the same file. Native matching also covers aliases, dated
		// snapshots and provider-specific IDs; keep its answer whenever that matching may apply.
		if settings.ModelSettings != nil || settings.ModelSettingsMalformed {
			if settings.ModelSettingsMalformed || len(settings.ModelSettings) > 0 {
				return out, selected
			}
		}
		if configured := settings.EffortLevel; configured != EffortAuto {
			if slices.Contains(claudeEffortOptions, configured) {
				effort = configured
			}
		}
	}
	if slices.Contains(out[selected].Efforts, effort) {
		out[selected].DefaultEffort = effort
	}
	return out, selected
}

// ClaudeCatalogEffortArg reads --effort flags from argv up to the prompt
// separator. Only flags before the separator affect the invocation.
func ClaudeCatalogEffortArg(args []string) string {
	var effort string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return effort
		case a == "--effort" && i+1 < len(args):
			i++
			effort = args[i]
		case strings.HasPrefix(a, "--effort="):
			effort = strings.TrimPrefix(a, "--effort=")
		}
	}
	return effort
}

// ConfiguredCodexModelDefault projects a Codex config file's model/effort onto
// its native catalog when the model id is valid and uniquely resolvable. The
// input catalog is never mutated.
func ConfiguredCodexModelDefault(model, effort string, models []proto.AgentModel) []proto.AgentModel {
	if !proto.ValidModelID(model) {
		return models
	}
	out, selected := ConfiguredModelDefault(model, models)
	if selected >= 0 && effort != "" && slices.Contains(out[selected].Efforts, effort) {
		out[selected].DefaultEffort = effort
	}
	return out
}

// ConfiguredModelDefault marks the unique selected catalog row. An exact ID is
// the explicit selection; only without one may a uniquely resolved alias
// stand for it. Several aliases for one model are ambiguous (selected -2).
// The input slice is cloned before any projection.
func ConfiguredModelDefault(model string, models []proto.AgentModel) ([]proto.AgentModel, int) {
	match := func(exact bool) int {
		found := -1
		for i, m := range models {
			if exact && m.ID == model || !exact && m.Resolved == model {
				if found >= 0 {
					return -2
				}
				found = i
			}
		}
		return found
	}
	selected := match(true)
	if selected == -1 {
		selected = match(false)
	}
	if selected < 0 {
		return models, selected
	}
	out := slices.Clone(models)
	for i := range out {
		out[i].Default = i == selected
	}
	return out, selected
}

// CodexCatalogConfig resolves the Codex config home, model and effort for an
// argv/env pair and fingerprints the resolved config tree with a short stamp.
// A remote --remote launcher and an unreadable config yield the zero result.
func CodexCatalogConfig(argv, env []string, home string) (codexHome, model, effort, stamp string) {
	if codexstart.OnRemote(argv) {
		return "", "", "", ""
	}
	config, err := modelhttp.CodexConfig(argv, env, os.TempDir(), home)
	if err != nil {
		return "", "", "", ""
	}
	home = cmp.Or(EnvValue(env, "HOME"), EnvValue(env, "USERPROFILE"), home)
	codexHome = cmp.Or(EnvValue(env, "CODEX_HOME"), filepath.Join(home, ".codex"))
	model, _ = config["model"].(string)
	effort, _ = config["model_reasoning_effort"].(string)
	if override := ModelArg(argv); override != "" {
		model = override
	}
	raw, _ := json.Marshal(config)
	return codexHome, model, effort, fmt.Sprintf("%x", sha256.Sum256(raw))
}

// EnvValue is k's value in an KEY=VALUE environment list, first entry wins.
func EnvValue(env []string, k string) string { return modelhttp.CodexEnvValue(env, k) }
