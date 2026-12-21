package node

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	workflowSubagentModelEnv      = "CLAUDE_CODE_WORKFLOW_SUBAGENT_MODEL"
	claudeInheritedModelRoutesEnv = "PERSONA_CLAUDE_INHERITED_MODEL_ROUTES"
)

var overrideModelEnvVars = append(slices.Clone(tierModelVars), workflowSubagentModelEnv)

var gatewayModelSettingsEnv = append(slices.Clone(tierModelVars),
	"ANTHROPIC_CUSTOM_MODEL_OPTION", "ANTHROPIC_CUSTOM_MODEL_OPTION_NAME", "ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION",
	"CLAUDE_CODE_MODEL_CAPABILITIES")

// legacyDispatchFallback is the non-Claude model older nodes wrote into a dispatch's settings when none was named.
// It is only recognized in such a file as an inherited route, never chosen: a gateway need not serve it.
const legacyDispatchFallback = "deepseek-chat"

var nativeClaudeModel = lazyre.New(`(?i)(?:^|[/:.@_-])claude(?:[-_]|$)`)

// nonClaudeDispatchModel is the first of models a gateway can run as a non-Claude model, else the first model ID
// among them (a Claude ID the gateway may serve), else "": a dispatch never invents a model the gateway lacks.
func nonClaudeDispatchModel(models ...string) string {
	fallback := ""
	for _, model := range models {
		if !proto.ValidModelID(model) || isTierAlias(model) {
			continue
		}
		if !nativeClaudeModel.MatchString(proto.TrimModelWindow(model)) {
			return model
		}
		if fallback == "" {
			fallback = model
		}
	}
	return fallback
}

// claudeAliasRequest is the model a Claude start with per-start alias settings asks for. A native Claude ID that only
// came from a default (not named for this start) is dropped on a gateway that serves other models, so the start runs
// the gateway's non-Claude dispatch model. A gateway whose own default model is a Claude ID serves Claude IDs: the
// start keeps the one it was given, so a preset's model is never replaced with a dispatch model the gateway lacks.
func claudeAliasRequest(execution modelExecution, managed proto.ManagedLauncher, managedHere bool) string {
	requested := proto.TrimModelWindow(execution.Model)
	if !nativeClaudeModel.MatchString(requested) || strings.EqualFold(requested, proto.TrimModelWindow(execution.ExplicitModel)) ||
		managedHere && servesClaudeIDs(managed) {
		return execution.Model
	}
	return ""
}

// servesClaudeIDs reports whether managed launcher l runs Claude model IDs: its own default model is one.
// A tier alias (opus, sonnet…) counts as the model its tier runs, as the launcher resolves it.
func servesClaudeIDs(l proto.ManagedLauncher) bool {
	model := claudeLauncherDefaultModelFor(l.Model, managedEnv(l), l.DisableOneMillionSuffix)
	if isTierAlias(model) {
		model = providerAliasModel(l, model)
	}
	return nativeClaudeModel.MatchString(proto.TrimModelWindow(model))
}

func dispatchClaudeEnv(env map[string]any, aliases proto.ModelAliases, model, launcherDefault string, defaults map[string]string) string {
	get := func(key string) string {
		value, _ := env[key].(string)
		return value
	}
	configured := nonClaudeDispatchModel(get("ANTHROPIC_MODEL"), model, launcherDefault)
	for _, key := range tierModelVars {
		if _, inherits := defaults[key]; defaults != nil && !inherits && key != "ANTHROPIC_MODEL" {
			continue
		}
		if value := nonClaudeDispatchModel(get(key), configured); value != "" {
			env[key] = value
		}
	}
	for key, value := range aliases.Env() {
		env[key] = value
	}
	// Workflow steps that name no model follow CLAUDE_CODE_SUBAGENT_MODEL by themselves; a concrete value here would
	// replace the model an agent() call names (#28427). Set, so a value the environment carries cannot pin them.
	if _, set := env[workflowSubagentModelEnv]; !set {
		env[workflowSubagentModelEnv] = "inherit"
	}
	env["CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK"] = "1"
	return configured
}

func (n *Node) claudeModelAliasSettings(ctx context.Context, launcher, cwd, settings string, aliases proto.ModelAliases, requested string) (string, string, error) {
	if err := aliases.Validate(); err != nil {
		return "", "", err
	}
	if settings == "" {
		if _, managed := n.managedLauncher(launcher); managed {
			return "", "", errors.New("cannot prepare managed Claude dispatch settings")
		}
		settings = n.launcherOwnSettings(ctx, launcher)
	}
	merged := map[string]any{}
	if settings != "" {
		var err error
		merged, err = readLauncherSettings(settings, cwd, n.home)
		if err != nil {
			return "", "", errors.New("cannot read Claude settings for model_aliases")
		}
	}
	env, _ := merged["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	get := func(key string) string { value, _ := env[key].(string); return value }
	model, _ := merged["model"].(string)
	var defaults map[string]string
	var launcherDefault string
	var disableSuffix bool
	var preserveModelClears bool
	if managed, ok := n.managedLauncher(launcher); ok {
		disableSuffix = managed.DisableOneMillionSuffix
		launchEnv := managedEnv(managed)
		defaults = managedClaudeModelDefaults(managed, launchEnv)
		launcherDefault = claudeLauncherDefaultModelFor(managed.Model, launchEnv, disableSuffix)
		preserveModelClears = managedClaudeUsesDefaultGatewayProfile(managed)
	}
	settingsInherited, previous := claudeSettingsRouteHistory(env, model, launcherDefault)
	explicit := aliases.Env()
	inherited := make([]string, 0, len(defaults))
	if defaults != nil || settingsInherited != nil {
		for _, key := range overrideModelEnvVars {
			if _, set := explicit[key]; !set && key != "ANTHROPIC_MODEL" && claudeRouteInherits(key, get(key), defaults, settingsInherited, previous) {
				inherited = append(inherited, key)
			}
		}
	}
	configured := dispatchClaudeEnv(env, aliases, model, launcherDefault, defaults)
	selected := resolveTierFor(planTier(requested), get, disableSuffix)
	if selected == "" || isTierAlias(selected) || strings.EqualFold(proto.TrimModelWindow(selected), "claude") {
		selected = withMarkerFor(requested, configured, disableSuffix)
	}
	if requested != "" && !isDefaultAlias(requested) {
		for key, value := range claudeOverrideEnvFor(selected, get, func(key string) bool {
			if defaults != nil || settingsInherited != nil {
				return slices.Contains(inherited, key)
			}
			_, set := explicit[key]
			return !set && get(key) == configured
		}, disableSuffix) {
			env[key] = value
		}
	}
	if defaults != nil || settingsInherited != nil {
		// Also when no model is requested: an inherited subagent route follows the session's model (claudeOverrideEnv).
		for _, key := range inherited {
			if key == "CLAUDE_CODE_SUBAGENT_MODEL" || key == workflowSubagentModelEnv {
				env[key] = "inherit"
			}
		}
		// Dispatch can replace inherited values with its fallback, and an explicit alias can equal the default.
		slices.Sort(inherited)
		env[claudeInheritedModelRoutesEnv] = strings.Join(inherited, ",")
	}
	if selected != "" {
		env["ANTHROPIC_MODEL"] = selected
		merged["model"] = selected
	} else {
		// Let the launcher use its default. Keep empty overrides that mask a model in the user's settings.
		if !preserveModelClears || env["ANTHROPIC_MODEL"] != "" {
			delete(env, "ANTHROPIC_MODEL")
		}
		if !preserveModelClears || merged["model"] != "" {
			delete(merged, "model")
		}
	}
	merged["env"] = env
	raw, err := json.Marshal(merged)
	if err != nil {
		return "", "", errors.New("cannot encode Claude settings for model_aliases")
	}
	path, err := writeModelSettings(n.dir, "model-aliases", raw)
	return path, selected, err
}

func claudeLauncherDefaultModelFor(model string, env []string, disableSuffix bool) string {
	get := func(key string) string { return envValue(env, key) }
	return resolveTierFor(cmp.Or(model, get("ANTHROPIC_MODEL")), get, disableSuffix)
}

func claudeSettingsRouteHistory(env map[string]any, model, launcherDefault string) (inherited, previous []string) {
	if keys, ok := env[claudeInheritedModelRoutesEnv].(string); ok {
		return strings.Split(keys, ","), nil
	}
	envModel, _ := env["ANTHROPIC_MODEL"].(string)
	// A prior --model can replace both saved main models while inherited routes still use the dispatch fallback.
	return nil, []string{model, envModel, nonClaudeDispatchModel(envModel, model), launcherDefault, nonClaudeDispatchModel(launcherDefault), legacyDispatchFallback}
}

// A current launcher declaration pins its explicit routes. A settings file with provenance can also pin routes
// that otherwise inherit from the launcher. In a legacy file, a route matching the rendered launcher default
// or a previous main model is inferred to inherit, even if the file originally set that same value explicitly.
func claudeRouteInherits(key, value string, defaults map[string]string, inherited, previous []string) bool {
	original, known := defaults[key]
	if defaults != nil && !known {
		return false
	}
	if inherited != nil {
		return slices.Contains(inherited, key)
	}
	value = proto.TrimModelWindow(value)
	if known && value == proto.TrimModelWindow(original) {
		return true
	}
	if value == "" {
		return key == "CLAUDE_CODE_SUBAGENT_MODEL" || key == workflowSubagentModelEnv
	}
	return slices.ContainsFunc(previous, func(model string) bool {
		return value == proto.TrimModelWindow(model)
	})
}

// managedClaudeModelDefaults records which routes actually inherit Model and their rendered default values.
// A present empty map means all routes were configured. An older node omits the field entirely.
func managedClaudeModelDefaults(l proto.ManagedLauncher, env []string) map[string]string {
	explicit := map[string]bool{}
	for _, kv := range launcherEnvVars(l.Env) {
		explicit[kv[0]] = true
	}
	gateway := !anthropicEndpoint(managedBaseURL(l))
	defaults := map[string]string{}
	for _, key := range tierModelVars {
		if key != "ANTHROPIC_MODEL" && !explicit[key] && configuredClaudeRoute(l, key, gateway) == "" {
			defaults[key] = envValue(env, key)
		}
	}
	if subagent, inherits := defaults["CLAUDE_CODE_SUBAGENT_MODEL"]; inherits && !explicit[workflowSubagentModelEnv] {
		defaults[workflowSubagentModelEnv] = subagent
	}
	return defaults
}

// claudeOverrideEnv moves the model and its inherited routes together. For a native tier request, Claude keeps
// its tier definitions. An inherited subagent route is always "inherit" (#28427): Claude Code then runs a subagent or
// workflow step that names no model on the session's current model, which follows /model and which the gateway
// serves, and one that names a model on that model. A concrete CLAUDE_CODE_SUBAGENT_MODEL would hold every such
// step on the start model, and a concrete CLAUDE_CODE_WORKFLOW_SUBAGENT_MODEL replaces even a model agent() names
// (Claude Code 2.1.341). Tier routes keep the start model: an unset tier sends the gateway Claude's own ID.
func claudeOverrideEnv(model string, get func(string) string, inherits func(string) bool) map[string]string {
	return claudeOverrideEnvFor(model, get, inherits, false)
}

func claudeOverrideEnvFor(model string, get func(string) string, inherits func(string) bool, disableSuffix bool) map[string]string {
	nativeTier := isTierAlias(model) && anthropicEndpoint(get("ANTHROPIC_BASE_URL"))
	model = resolveTierFor(model, get, disableSuffix)
	out := map[string]string{"ANTHROPIC_MODEL": model}
	for _, key := range overrideModelEnvVars {
		switch {
		case key == "ANTHROPIC_MODEL" || !inherits(key):
		case key == "CLAUDE_CODE_SUBAGENT_MODEL" || key == workflowSubagentModelEnv:
			out[key] = "inherit"
		case get(key) != "" && !nativeTier && !isTierAlias(model):
			out[key] = model
		}
	}
	return out
}

// managedClaudeLaunchOverride aligns the child's environment and Persona's final settings before exec. Resume
// commands can still refer to a shared settings file written before the model override was applied.
func managedClaudeLaunchOverride(args, env []string, defaultModel string, defaults map[string]string, nodeDir string) ([]string, []string, error) {
	return managedClaudeLaunchOverrideFor(args, env, defaultModel, defaults, false, nodeDir)
}

func managedClaudeLaunchOverrideFor(args, env []string, defaultModel string, defaults map[string]string, disableSuffix bool, nodeDir string) ([]string, []string, error) {
	model := modelArg(args)
	if model == "" || isDefaultAlias(model) {
		return args, env, nil
	}
	path, index := settingsArgIndex(args)
	get := func(key string) string { return envValue(env, key) }
	// Older nodes still send the launcher Model separately from its env. The settings main model may already have
	// been rewritten by a previous start, and the launcher's Env may independently override ANTHROPIC_MODEL.
	launcherDefault := claudeLauncherDefaultModelFor(defaultModel, env, disableSuffix)
	var settingsInherited []string
	legacyModels := []string{launcherDefault}
	inherits := func(key string) bool {
		return claudeRouteInherits(key, get(key), defaults, settingsInherited, legacyModels)
	}
	if filepath.Dir(path) != filepath.Join(nodeDir, "launcher-settings") {
		return args, identity.Environment(env, envList(claudeOverrideEnvFor(model, get, inherits, disableSuffix))...), nil
	}
	settings, err := readLauncherSettings(path, "", "")
	if err != nil {
		return nil, nil, errors.New("cannot read generated Claude settings for model override")
	}
	settingsEnv, _ := settings["env"].(map[string]any)
	if settingsEnv == nil {
		settingsEnv = map[string]any{}
	}
	get = func(key string) string {
		if value, ok := settingsEnv[key].(string); ok {
			return value
		}
		return envValue(env, key)
	}
	settingsModel, _ := settings["model"].(string)
	settingsInherited, legacyModels = claudeSettingsRouteHistory(settingsEnv, settingsModel, launcherDefault)
	nativeTier := isTierAlias(model) && anthropicEndpoint(get("ANTHROPIC_BASE_URL"))
	models := claudeOverrideEnvFor(model, get, inherits, disableSuffix)
	effectiveModel := model
	if !nativeTier && !isTierAlias(models["ANTHROPIC_MODEL"]) {
		effectiveModel = models["ANTHROPIC_MODEL"]
	}
	changed := false
	if current, ok := settings["model"].(string); ok && current != effectiveModel {
		settings["model"] = effectiveModel
		changed = true
	}
	for key, value := range models {
		if settingsEnv[key] != value {
			settingsEnv[key] = value
			changed = true
		}
	}
	for _, key := range overrideModelEnvVars {
		if value, ok := settingsEnv[key].(string); ok {
			models[key] = value
		}
	}
	if changed {
		settings["env"] = settingsEnv
		out, err := json.Marshal(settings)
		if err != nil {
			return nil, nil, errors.New("cannot encode Claude settings for model override")
		}
		path, err = writeModelSettings(nodeDir, "model-override", out)
		if err != nil {
			return nil, nil, err
		}
		args = slices.Clone(args)
		if strings.HasPrefix(args[index], "--settings=") {
			path = "--settings=" + path
		}
		args[index] = path
	}
	return args, identity.Environment(env, envList(models)...), nil
}

var modelSettingsWriteMu sync.Mutex

func writeModelSettings(dir, kind string, out []byte) (string, error) {
	// Content-addressed settings are shared by concurrent starts. Reuse identical files instead of replacing
	// a path another Windows child has open, and serialize creation of the directory's HMAC key in this process.
	modelSettingsWriteMu.Lock()
	defer modelSettingsWriteMu.Unlock()
	key, err := loadModelSettingsKey(dir)
	if err != nil {
		// A process that cannot persist a key can still reuse its own settings paths safely.
		key = processModelSettingsKey()
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(out)
	name := fmt.Sprintf("%s-%x.json", kind, mac.Sum(nil))
	path := filepath.Join(dir, "launcher-settings", name)
	if reused, err := reuseModelSettings(path, out); err != nil {
		return "", err
	} else if reused {
		return path, nil
	}
	written, writeErr := writeSettings(dir, name, out)
	if writeErr != nil {
		// Another process may have committed this exact payload before Rename met its open reader.
		if reused, err := reuseModelSettings(path, out); err != nil {
			return "", err
		} else if reused {
			return path, nil
		}
	}
	return written, writeErr
}

func reuseModelSettings(path string, out []byte) (bool, error) {
	previous, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(previous, out) {
		return false, nil
	}
	if err := os.Chmod(path, 0600); err != nil {
		return false, err
	}
	return true, nil
}

var processModelSettingsKey = sync.OnceValue(newModelSettingsKey)

func newModelSettingsKey() []byte {
	key := make([]byte, sha256.Size)
	rand.Read(key)
	return key
}

func loadModelSettingsKey(dir string) ([]byte, error) {
	path := filepath.Join(dir, "model-settings.key")
	key, err := readModelSettingsKey(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return key, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	key = newModelSettingsKey()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".model-settings.key-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(key)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	// Publish the complete 0600 file without replacing a key created by a concurrent launch.
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return readModelSettingsKey(path)
		}
		return nil, err
	}
	return key, nil
}

func readModelSettingsKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || osproc.PosixFileMode && info.Mode().Perm() != 0o600 {
		return nil, errors.New("model settings key is not a private regular file")
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(key) != sha256.Size {
		return nil, errors.New("invalid model settings key length")
	}
	return key, nil
}

// A launcher alias can bring its own settings (`alias work="claude --settings ~/.claude/settings.work.json …"`, with
// the gateway, its token and the model in that file's env). Every claude start Persona makes adds its own --settings
// after the launcher's words (the hooks that bring questions, permission requests and turn ends to the phone), and
// Claude Code keeps only the last --settings it is given: the launcher's file was dropped, and the claude it started
// answered every prompt with "Not logged in". So the start passes one file that is both: the launcher's settings
// with Persona's hooks added to its own, as the last --settings. That is for a claude that does not load plugins: one
// that does gets the hooks as a plugin (hooksplugin.go), and nothing of the launcher's is replaced, a function's
// --settings too, which no merge can see.

// pluginWorktreeCwd identifies a working directory below the node's disposable plugin root. The scope helpers
// resolve symlinks on both sides so a link out of the root keeps the user's normal startup behavior.
func (n *Node) pluginWorktreeCwd(cwd string) bool {
	return n.pluginWorktreeStartCwd(cwd) != ""
}

func (n *Node) pluginWorktreeStartCwd(cwd string) string {
	if cwd == "" {
		return ""
	}
	cwd = realPath(cwd)
	rel, err := filepath.Rel(realPath(n.pluginWorktreesDir()), cwd)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return ""
	}
	return cwd
}

func (n *Node) pluginWorktreesDir() string {
	root := n.dir
	if root == "" {
		root = identity.DataDir(n.home)
	}
	return filepath.Join(root, nodePluginsDir)
}

func pluginCheckoutRoot(cwd, plugins string) string {
	for dir := cwd; dir != plugins && filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
	}
	return cwd
}

func (n *Node) excludePluginWorktreeInstructions(s map[string]any, cwd, configDir string) {
	plugins := n.pluginWorktreesDir()
	resolvedPlugins := realPath(plugins)
	worktree := pluginCheckoutRoot(cwd, resolvedPlugins)
	worktrees := []string{worktree}
	if rel, err := filepath.Rel(resolvedPlugins, worktree); err == nil && filepath.IsLocal(rel) {
		if spelled := filepath.Join(plugins, rel); spelled != worktree {
			worktrees = append(worktrees, spelled)
		}
	}

	var configs []string
	if n.home != "" {
		configs = append(configs, filepath.Join(n.home, ".claude"))
	}
	if configDir != "" {
		configDir = n.expandClaudeDir(configDir)
		if !filepath.IsAbs(configDir) {
			configDir = cwd + string(filepath.Separator) + configDir
		}
		if claudeDirHasParent(configDir) {
			configDir = realPath(configDir)
		}
		configs = append(configs, configDir)
	}
	var paths []string
	for _, config := range configs {
		resolved := realPath(config)
		if pathWithin(resolved, worktree) {
			continue
		}
		for _, dir := range []string{config, resolved} {
			paths = append(paths, filepath.Join(dir, "CLAUDE.md"), filepath.Join(dir, "AGENTS.md"), filepath.Join(dir, "rules", "**"))
		}
	}
	// A start in a subdirectory still keeps instruction files throughout its checkout.
	for _, dir := range worktrees {
		for parent := filepath.Dir(dir); parent != dir; dir, parent = parent, filepath.Dir(parent) {
			paths = append(paths, filepath.Join(parent, "CLAUDE.md"), filepath.Join(parent, "CLAUDE.local.md"))
		}
	}
	s["claudeMdExcludes"] = runtimeextras.MergeUniqueStrings(claudeMdExcludes(s), paths)
}

func claudeMdExcludes(s map[string]any) []string {
	switch list := s["claudeMdExcludes"].(type) {
	case []string:
		return list
	case []any:
		var paths []string
		for _, v := range list {
			if path, ok := v.(string); ok {
				paths = append(paths, path)
			}
		}
		return paths
	}
	return nil
}

// claudeSettings is the --settings a Claude Code launch passes. cwd is where Claude runs and resolves an alias's
// relative settings path. Settings for a plugin worktree have their own filenames.
func (n *Node) claudeSettings(ctx context.Context, launcher, ours, cwd string, configDir ...string) string {
	return n.mergeClaudeStartSettings(ctx, launcher, ours, cwd, n.pluginWorktreeStartCwd(cwd), configDir...)
}

func (n *Node) mergeClaudeStartSettings(ctx context.Context, launcher, ours, cwd, worktreeCwd string, configDir ...string) string {
	if m, ok := n.managedLauncher(launcher); ok {
		// A managed launcher has no settings file of its own, but its gateway and key must beat the user's global
		// settings env (another gateway): put them in ours.
		if path, err := n.mergeManagedStartSettings(launcher, m, ours, worktreeCwd, configDir...); err != nil {
			n.logf("launcher %s: its gateway not merged with Persona's settings: %v", launcher, err)
			return ours
		} else {
			return path
		}
	}
	own := n.launcherOwnSettings(ctx, launcher)
	if own == "" {
		if worktreeCwd != "" && (launcher == "" || launcher == "claude") {
			if path, err := n.plainPluginWorktreeSettings(ours, worktreeCwd); err == nil {
				return path
			} else {
				n.logf("Claude plugin worktree settings not written: %v", err)
			}
		}
		return ours
	}
	path, err := n.mergeLauncherStartSettings(launcher, own, ours, cwd, worktreeCwd)
	if err != nil {
		// Not the value: an inline --settings '{…}' can hold a token.
		n.logf("launcher %s: its own --settings not merged with Persona's, it will be ignored: %v", launcher, err)
		return ours
	}
	return path
}

func (n *Node) plainPluginWorktreeSettings(ours, cwd string) (string, error) {
	settings := map[string]any{}
	if ours != "" {
		var err error
		if settings, err = readSettingsFile(ours); err != nil {
			return "", err
		}
		if settings == nil { // the file says null
			settings = map[string]any{}
		}
	}
	var configDir string
	if dir := n.claudeStartDir.Load(); dir != nil {
		configDir = *dir
	}
	return n.writeClaudeStartSettings("claude-plugin-worktree-settings.json", settings, cwd, configDir)
}

// launcherOwnSettings is the --settings found in a Claude alias or PATH wrapper, "" when discovery found none.
// The list is read first when it has not been since the node started.
func (n *Node) launcherOwnSettings(ctx context.Context, launcher string) string {
	if nativeHerdrCoreHost(n.startKind(ctx)) {
		return "" // PowerShell profile functions are not POSIX launcher aliases
	}
	if launcher == "" || launcher == "claude" {
		return ""
	}
	if _, ok := n.managedLauncher(launcher); ok {
		return "" // personad launch sets its environment and execs claude: no settings of its own
	}
	launcherCache.Lock()
	loaded := !launcherCache.at.IsZero()
	launcherCache.Unlock()
	if !loaded {
		_, _ = n.launchers(ctx)
	}
	launcherCache.Lock()
	defer launcherCache.Unlock()
	return launcherCache.settings[launcher]
}

// mergeLauncherSettings writes the launcher's settings (own: what its alias passes) merged with ours, and says where.
// Written again on every start: the launcher's file may have changed. 0600: it holds the launcher's token.
func (n *Node) mergeLauncherSettings(launcher, own, ours, cwd string) (string, error) {
	return n.mergeLauncherStartSettings(launcher, own, ours, cwd, "")
}

func (n *Node) mergeLauncherStartSettings(launcher, own, ours, cwd, worktreeCwd string) (string, error) {
	theirs, err := readLauncherSettings(own, cwd, n.home)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(ours)
	if err != nil {
		return "", err
	}
	var mine map[string]any
	if err := json.Unmarshal(b, &mine); err != nil {
		return "", err
	}
	settings := mergeClaudeSettings(theirs, mine)
	if worktreeCwd != "" {
		settings["claudeMdExcludes"] = runtimeextras.MergeUniqueStrings(claudeMdExcludes(theirs), claudeMdExcludes(mine))
	}
	return n.writeClaudeStartSettings(launcher+"-"+filepath.Base(ours), settings, worktreeCwd, "")
}

// mergeManagedSettings writes ours with the managed launcher's env on top and says where (see writeSettings). ours
// "": the env alone, for a start whose hooks go in a plugin (hooksplugin.go).
func (n *Node) mergeManagedSettings(launcher string, l proto.ManagedLauncher, ours string, configDir ...string) (string, error) {
	return n.mergeManagedStartSettings(launcher, l, ours, "", configDir...)
}

// managedClaudeUsesDefaultGatewayProfile identifies custom gateways that leave profile selection to the node or shell.
func managedClaudeUsesDefaultGatewayProfile(l proto.ManagedLauncher) bool {
	if l.AgentType() != "claude" || anthropicEndpoint(managedBaseURL(l)) {
		return false
	}
	return !slices.ContainsFunc(launcherEnvVars(l.Env), func(kv [2]string) bool {
		return kv[0] == "CLAUDE_CONFIG_DIR"
	})
}

func (n *Node) maskUserGatewayModelSettings(mine, env map[string]any, configDir ...string) {
	dir := n.defaultClaudeDir()
	if len(configDir) > 0 {
		legacyDir := filepath.Join(n.home, ".claude")
		selected := n.expandClaudeDir(configDir[0])
		switch {
		case selected == "", selected == "default":
			dir = legacyDir
		case sameScopePath(selected, dir), sameScopePath(selected, legacyDir):
			dir = selected
		default:
			return // a separate session profile provides its own settings
		}
	}
	user, err := readSettingsFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return
	}
	if _, set := mine["modelPicker"]; !set {
		if _, inherited := user["modelPicker"]; inherited {
			mine["modelPicker"] = map[string]any{"options": []any{}}
		}
	}
	if _, set := mine["model"]; !set {
		if _, inherited := user["model"]; inherited {
			// An empty string overrides the selected model and uses the CLI's default.
			mine["model"] = ""
		}
	}
	userEnv, _ := user["env"].(map[string]any)
	for _, key := range gatewayModelSettingsEnv {
		if _, inherited := userEnv[key]; !inherited {
			continue
		}
		if _, set := env[key]; !set {
			env[key] = ""
		}
	}
}

func (n *Node) mergeManagedStartSettings(launcher string, l proto.ManagedLauncher, ours, worktreeCwd string, configDir ...string) (string, error) {
	mine := map[string]any{}
	name := "env-settings.json"
	if ours != "" {
		name = filepath.Base(ours)
		b, err := os.ReadFile(ours)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Not written yet (the node writes it as it starts serving; a test's node never does): the launcher's env
			// alone, rather than no settings with the gateway at all (#1364).
		case err != nil:
			return "", err
		default:
			if err := json.Unmarshal(b, &mine); err != nil {
				return "", err
			}
			if mine == nil { // the file says null
				mine = map[string]any{}
			}
		}
	}
	env := map[string]any{}
	if cur, ok := mine["env"].(map[string]any); ok {
		for k, v := range cur {
			env[k] = v
		}
	}
	launcherEnv := managedSettingsEnv(l)
	for k, v := range launcherEnv {
		env[k] = v
	}
	// A provider that follows the computer's proxy adds its bypass list to each spelling the user's settings env sets
	// (which Claude Code applies over the environment), pinned here. A spelling they leave alone is the launch
	// environment's, which `personad launch` fills from the shell, else the user's other spelling (withInheritedNoProxy),
	// and which a pinned one here would replace (#6238). Any other list is pinned as it is.
	if ours, _ := env["NO_PROXY"].(string); mergesNoProxy(l) && ours != "" {
		user := n.userNoProxy(l, configDir...)
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			if theirs := user[k]; theirs != "" {
				env[k] = mergeNoProxy(ours, theirs)
			} else {
				delete(env, k)
			}
		}
	}
	// A proxy the user's settings give every claude that no longer answers would hold this launcher's requests until
	// they time out; one the launcher does not set itself is taken away (deadproxy.go, #5953).
	profile := launcherEnv["CLAUDE_CONFIG_DIR"]
	if len(configDir) > 0 {
		// Config selection precedes settings load. The caller supplies the real
		// profile; do not turn that selection into a settings.env override.
		profile = configDir[0]
		delete(env, "CLAUDE_CONFIG_DIR")
	}
	for _, k := range n.deadSettingsProxies(env, l.BaseURL, configDir...) {
		env[k] = ""
		n.logf("launcher %s: the proxy in Claude's settings.json (%s) does not answer; it runs without it", launcher, k)
	}
	if managedClaudeUsesDefaultGatewayProfile(l) {
		n.maskUserGatewayModelSettings(mine, env, configDir...)
	}
	if l.AgentType() == "claude" && !l.Withheld {
		env[managedSettingsConfigEnv] = managedClaudeFingerprint(l)
	}
	mine["env"] = env
	mine["enableArtifact"] = false // artifactsOff: a gateway cannot carry them
	// A managed launcher brings its own gateway key, so the computer's user-global apiKeyHelper (~/.claude/settings.json)
	// can only authenticate it against the wrong gateway: Claude Code runs the helper and sends its token in the other
	// auth header, and the launcher's gateway answers 401. An empty string disables the helper for this start.
	mine["apiKeyHelper"] = ""
	return n.writeClaudeStartSettings(launcher+"-"+name, mine, worktreeCwd, profile)
}

func (n *Node) writeClaudeStartSettings(name string, settings map[string]any, worktreeCwd, configDir string) (string, error) {
	if worktreeCwd != "" {
		n.excludePluginWorktreeInstructions(settings, worktreeCwd, configDir)
	}
	out, err := marshalJSON(settings)
	if err != nil {
		return "", err
	}
	if worktreeCwd != "" {
		// Resume commands keep this path. A start with different exclusions must write a separate file.
		return writeModelSettings(n.dir, "plugin-worktree", out)
	}
	return writeSettings(n.dir, name, out)
}

// writeSettings stores a launcher's merged settings under n.dir as name and returns the path. A temporary file of its
// own: two starts of the same launcher at once must not rename each other's away.
func writeSettings(dir, name string, out []byte) (string, error) {
	d := filepath.Join(dir, "launcher-settings")
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(d, name)
	tmp, err := os.CreateTemp(d, "."+name+"-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return path, os.Rename(tmp.Name(), path)
}

// readLauncherSettings reads what a launcher passes as --settings: a file (~ and $HOME are the home, a relative path
// is from cwd) or, as Claude Code also takes it, the JSON itself.
func readLauncherSettings(arg, cwd, home string) (map[string]any, error) {
	s := strings.TrimSpace(arg)
	var b []byte
	if strings.HasPrefix(s, "{") {
		b = []byte(s)
	} else {
		path := shellPath(s, home)
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		var err error
		if b, err = os.ReadFile(path); err != nil {
			return nil, err
		}
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, errors.New("not a JSON object")
	}
	if v == nil {
		v = map[string]any{}
	}
	return v, nil
}

// shellPath is a path from an alias's words (they come unexpanded) as the shell would read ~ and $HOME in it.
func shellPath(p, home string) string {
	for _, h := range []string{"${HOME}", "$HOME"} {
		if p == h || strings.HasPrefix(p, h+"/") {
			p = "~" + p[len(h):]
			break
		}
	}
	return proto.ExpandHome(p, home)
}

// mergeClaudeSettings is the launcher's settings (theirs) with ours on top: for each hook event our hooks after its
// own, so both run; any other key of ours in place of its.
func mergeClaudeSettings(theirs, mine map[string]any) map[string]any {
	out := make(map[string]any, len(theirs)+len(mine))
	for k, v := range theirs {
		out[k] = v
	}
	for k, v := range mine {
		// Windows' session shell policy augments the launcher's environment and permission lists.
		if runtime.GOOS == "windows" && (k == "env" || k == "permissions") {
			if our, ok := v.(map[string]any); ok {
				merged := map[string]any{}
				if their, ok := theirs[k].(map[string]any); ok {
					for name, value := range their {
						merged[name] = value
					}
				}
				for name, value := range our {
					if k == "permissions" && (name == "allow" || name == "ask" || name == "deny") {
						previous, _ := merged[name].([]any)
						additional, valid := value.([]any)
						if valid {
							value = append(append([]any{}, previous...), additional...)
						}
					}
					merged[name] = value
				}
				out[k] = merged
				continue
			}
		}
		ourHooks, ok := v.(map[string]any)
		if k != "hooks" || !ok {
			out[k] = v
			continue
		}
		hooks := map[string]any{}
		if theirHooks, ok := theirs["hooks"].(map[string]any); ok {
			for event, list := range theirHooks {
				hooks[event] = list
			}
		}
		for event, list := range ourHooks {
			prev, _ := hooks[event].([]any)
			add, _ := list.([]any)
			hooks[event] = append(append([]any{}, prev...), add...)
		}
		out["hooks"] = hooks
	}
	return out
}
