package modelpool

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/pelletier/go-toml/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// ToolFreeCatalog rewrites a Codex bundled model catalog so its models keep
// their metadata, pricing, context windows and reasoning defaults but cannot
// register shell/tool execution: the shell is disabled, tool mode is direct,
// multi-agent and experimental tools are removed, and search/context extras
// are off. It returns nil when the payload is not a usable catalog.
func ToolFreeCatalog(raw []byte) []byte {
	// Pass through metadata from this binary so its own model catalog
	// schema, pricing, context windows and reasoning defaults stay intact.
	var catalog struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if json.Unmarshal(raw, &catalog) != nil || len(catalog.Models) == 0 {
		return nil
	}
	for _, model := range catalog.Models {
		if len(model["slug"]) == 0 {
			return nil
		}
		model["shell_type"] = json.RawMessage(`"disabled"`)
		model["tool_mode"] = json.RawMessage(`"direct"`)
		model["multi_agent_version"] = json.RawMessage(`"disabled"`)
		model["apply_patch_tool_type"] = json.RawMessage(`null`)
		model["experimental_supported_tools"] = json.RawMessage(`[]`)
		model["supports_search_tool"] = json.RawMessage(`false`)
		model["supports_experimental_context"] = json.RawMessage(`false`)
	}
	data, _ := json.Marshal(catalog)
	return data
}

// CodexExecDeps are the node-owned process and discovery operations the codex
// isolated-execution cores need. Every field is a narrow function so the core
// stays free of internal/node imports and of platform-specific launcher
// resolution.
type CodexExecDeps struct {
	startProgram     func(path string, message bool, env []string) (string, []string, error)
	executableOnDisk func(bin string) string
	killGroup        func(cmd *exec.Cmd)
}

// NewCodexExecDeps builds the process/discovery port set.
func NewCodexExecDeps(
	startProgram func(path string, message bool, env []string) (string, []string, error),
	executableOnDisk func(bin string) string,
	killGroup func(cmd *exec.Cmd),
) CodexExecDeps {
	return CodexExecDeps{
		startProgram:     startProgram,
		executableOnDisk: executableOnDisk,
		killGroup:        killGroup,
	}
}

// WriteCodexRunCatalog reads the installed CLI's bundled model catalog without
// credentials or a provider request, strips its tool declarations, and writes
// the sanitized catalog into the isolated home.
func WriteCodexRunCatalog(ctx context.Context, run *exec.Cmd, home string, deps CodexExecDeps) (string, error) {
	// Codex's bundled model metadata can register tools independently of
	// feature flags, including apply_patch and the clock. Read the installed
	// CLI's bundled catalog without credentials or a provider request. Keep its
	// model IDs, defaults and limits while removing those tool declarations.
	bin, env := run.Path, catalogEnv()
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(bin), "pwsh.exe") {
		var err error
		bin, env, err = deps.startProgram(deps.executableOnDisk("codex"), true, env)
		if err != nil {
			return "", err
		}
	}
	cmd := exec.CommandContext(ctx, bin, "debug", "models", "--bundled")
	cmd.Dir = home
	cmd.Env = append(env, "HOME="+home, "USERPROFILE="+home, "CODEX_HOME="+home,
		"PATH="+envValue(run.Env, "PATH"))
	catalog := &cappedBuffer{max: 4 << 20}
	cmd.Stdout = catalog
	deps.killGroup(cmd)
	if err := cmd.Run(); err != nil || catalog.dropped > 0 {
		return "", errors.New("codex: cannot read bundled model catalog")
	}
	data := ToolFreeCatalog(catalog.buf)
	if len(data) == 0 {
		return "", errors.New("codex: invalid bundled model catalog")
	}
	return writeTempFile(home, "models.json", string(data))
}

// CodexResolvePorts are the node-owned environment, launcher-start and
// source-attribution operations ResolveCodexCommand needs.
type CodexResolvePorts struct {
	sourceEnv        func() []string
	startProgram     func(path string, message bool, env []string) (string, []string, error)
	guardSymlinks    func(ctx context.Context, argv, env []string, cwd, home string) error
	applyModelSource func(argv, env []string, cwd, home string) ([]string, []string)
}

// NewCodexResolvePorts builds the command-resolution port set.
func NewCodexResolvePorts(
	sourceEnv func() []string,
	startProgram func(path string, message bool, env []string) (string, []string, error),
	guardSymlinks func(ctx context.Context, argv, env []string, cwd, home string) error,
	applyModelSource func(argv, env []string, cwd, home string) ([]string, []string),
) CodexResolvePorts {
	return CodexResolvePorts{
		sourceEnv:        sourceEnv,
		startProgram:     startProgram,
		guardSymlinks:    guardSymlinks,
		applyModelSource: applyModelSource,
	}
}

// envNames returns the variable names of KEY=value entries.
func envNames(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		out = append(out, k)
	}
	return out
}

// ResolveCodexCommand turns a resolved Codex binary and argv into the final
// *exec.Cmd with the node's background source attribution, the Windows batch
// shim rewrite, writable-symlink guard and model-source argv/env injection.
func ResolveCodexCommand(ctx context.Context, bin string, argv, env []string, dir string, input *os.File, home string, ports CodexResolvePorts) (*exec.Cmd, error) {
	if !filepath.IsAbs(bin) {
		return nil, errors.New("model.run: Codex executable not found")
	}
	source := ports.sourceEnv()
	env = append(withoutEnv(env, envNames(source)), source...)
	var err error
	bin, env, err = ports.startProgram(bin, true, env)
	if err != nil {
		return nil, err
	}
	if err := ports.guardSymlinks(ctx, argv, env, dir, home); err != nil {
		return nil, err
	}
	argv, env = ports.applyModelSource(argv, env, dir, home)
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Dir, cmd.Stdin, cmd.Env = dir, input, env
	return cmd, nil
}

// codexValueFlags are Codex's options that take the next argument as their
// value, so that value is no option itself. This mirrors the node's flag table
// for the provider-selection decision; the node keeps its own table for its
// other launcher scans.
var codexValueFlags = map[string]bool{"-m": true, "--model": true, "-c": true, "--config": true, "-p": true, "--profile": true,
	"-s": true, "--sandbox": true, "-a": true, "--ask-for-approval": true, "-C": true, "--cd": true, "-i": true, "--image": true,
	"--enable": true, "--disable": true, "--add-dir": true, "--local-provider": true, "--output-schema": true, "--color": true,
	"-o": true, "--output-last-message": true}

// ChoosesProvider reports whether Codex's options in args pick a model provider
// or profile themselves (-c model_provider=…, in any spelling, -p / --profile,
// --oss). Options end at "--": what follows is the prompt, whatever it says.
func ChoosesProvider(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return false
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		flag, val, attached := a, "", false
		if strings.HasPrefix(a, "--") {
			flag, val, attached = strings.Cut(a, "=")
		} else if len(a) > 2 { // -cKEY=V, -pNAME: a short option with its value attached
			flag, val, attached = a[:2], strings.TrimPrefix(a[2:], "="), true
		}
		if !attached && codexValueFlags[flag] && i+1 < len(args) {
			i++
			val = args[i]
		}
		key, _, _ := strings.Cut(val, "=")
		trimmedKey := strings.TrimSpace(key)
		switch {
		case flag == "--oss", flag == "-p", flag == "--profile":
			return true
		case (flag == "-c" || flag == "--config") && (trimmedKey == "model_provider" || trimmedKey == "profile"):
			return true
		}
	}
	return false
}

// CodexRunProvider reads the launcher's provider configuration and rewrites
// run.Args so -c/--config overrides and -p/--profile selections are merged into
// the isolated config instead of being passed to the CLI. It returns the safe
// allowlisted config fragment to merge into the isolated config.toml. The open
// TOML tree uses modelhttp's named dynamic type so the execution domain stays
// free of untyped map payloads.
func CodexRunProvider(runArgs []string, runEnv []string, profile string) ([]string, modelhttp.CodexConfigTree, error) {
	settings := modelhttp.CodexConfigTree{}
	if envValue(runEnv, "CODEX_HOME") != "" || ChoosesProvider(runArgs) {
		raw, err := os.ReadFile(filepath.Join(profile, "config.toml"))
		if !os.IsNotExist(err) && (err != nil || toml.Unmarshal(raw, &settings) != nil) {
			return nil, nil, errors.New("codex: cannot read launcher provider configuration")
		}
	}
	config := modelhttp.CodexConfigTree{}
	if len(runArgs) == 0 {
		return nil, config, nil
	}
	var (
		overrides   []string
		profileFlag string
		hasProfile  bool
	)
	args := slices.Clone(runArgs[:1])
	for rest := runArgs[1:]; len(rest) > 0; {
		arg := rest[0]
		rest = rest[1:]
		if arg == "--" {
			args = append(args, arg)
			args = append(args, rest...)
			break
		}
		switch {
		case arg == "-c" || arg == "--config":
			if len(rest) == 0 {
				return nil, nil, errors.New("codex: missing launcher configuration value")
			}
			overrides = append(overrides, rest[0])
			rest = rest[1:]
		case strings.HasPrefix(arg, "--config="):
			overrides = append(overrides, strings.TrimPrefix(arg, "--config="))
		case strings.HasPrefix(arg, "-c"):
			overrides = append(overrides, strings.TrimPrefix(arg[2:], "="))
		case arg == "-p" || arg == "--profile":
			if len(rest) == 0 {
				return nil, nil, errors.New("codex: missing launcher profile value")
			}
			profileFlag, hasProfile = rest[0], true
			rest = rest[1:]
		case strings.HasPrefix(arg, "--profile="):
			profileFlag, hasProfile = strings.TrimPrefix(arg, "--profile="), true
		case strings.HasPrefix(arg, "-p"):
			profileFlag, hasProfile = strings.TrimPrefix(arg[2:], "="), true
		case arg == "--ignore-user-config":
			continue
		case codexValueFlags[arg]:
			args = append(args, arg)
			if len(rest) > 0 {
				args = append(args, rest[0])
				rest = rest[1:]
			}
		default:
			args = append(args, arg)
		}
	}
	var includeModel, includeEffort bool
	for _, override := range overrides {
		if err := modelhttp.SetDottedOverride(settings, override); err != nil {
			return nil, nil, err
		}
		key, _, _ := strings.Cut(override, "=")
		switch strings.TrimSpace(key) {
		case "model", `"model"`, `'model'`:
			includeModel = true
		case "model_reasoning_effort", `"model_reasoning_effort"`, `'model_reasoning_effort'`:
			includeEffort = true
		}
	}
	selectedProfile, _ := settings["profile"].(string)
	if hasProfile {
		if profileFlag == "" {
			return nil, nil, errors.New("codex: missing launcher profile value")
		}
		selectedProfile = profileFlag
	}
	if selectedProfile != "" {
		layer := settings.Tree("profiles").Tree(selectedProfile)
		if layer == nil {
			return nil, nil, errors.New("codex: unknown launcher configuration profile")
		}
		if _, ok := layer["model"]; ok {
			includeModel = true
		}
		if _, ok := layer["model_reasoning_effort"]; ok {
			includeEffort = true
		}
		modelhttp.MergeCodexConfig(settings, layer)
		for _, override := range overrides {
			if err := modelhttp.SetDottedOverride(settings, override); err != nil {
				return nil, nil, err
			}
		}
	}
	if includeModel {
		if v, ok := settings["model"]; ok {
			config["model"] = v
		}
	}
	if includeEffort {
		if v, ok := settings["model_reasoning_effort"]; ok {
			config["model_reasoning_effort"] = v
		}
	}
	if id, _ := settings["model_provider"].(string); id != "" {
		config["model_provider"] = id
		providers := settings.Tree("model_providers")
		if provider := providers.Tree(id); provider != nil {
			delete(provider, "model_catalog_url")
			config["model_providers"] = modelhttp.CodexConfigTree{id: provider}
		}
	}
	return args, config, nil
}

// envValue is k's value in env as the process sees it: the first KEY=value
// entry wins, matching the node's envValue rule.
func envValue(env []string, k string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			return kv[len(k)+1:]
		}
	}
	return ""
}

// withoutEnv is environ (KEY=value entries) without the variables named clear.
// A trailing "*" clears every variable with the matching prefix. It clones the
// input so callers can keep their own slice.
func withoutEnv(environ, clear []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		for _, c := range clear {
			if p, ok := strings.CutSuffix(c, "*"); ok && strings.HasPrefix(key, p) || key == c {
				return true
			}
		}
		return false
	})
}

func catalogEnv() []string {
	return filterCatalogEnv(os.Environ())
}

// filterCatalogEnv keeps only the proxy, certificate, temporary-directory and
// locale variables the bundled Codex catalog read may need. Every other entry
// is dropped so the catalog probe cannot inherit credentials or provider
// settings.
func filterCatalogEnv(env []string) []string {
	return slices.DeleteFunc(env, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy", "NODE_EXTRA_CA_CERTS",
			"SSL_CERT_FILE", "SSL_CERT_DIR", "SYSTEMROOT", "SystemRoot", "TMP", "TEMP", "TMPDIR", "LANG":
			return false
		default:
			return true
		}
	})
}

// cappedBuffer keeps the first max bytes written to it and counts the rest
// without holding them.
type cappedBuffer struct {
	buf     []byte
	max     int
	dropped int64
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), b.max-len(b.buf))
	b.buf = append(b.buf, p[:keep]...)
	b.dropped += int64(len(p) - keep)
	return len(p), nil
}

// writeTempFile writes text to dir/name with the node's 0600 mode and returns
// its path.
func writeTempFile(dir, name, text string) (string, error) {
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, []byte(text), 0o600)
}

// CodexCheckPrefix is the temp-directory prefix shared with the node's
// launcher check directories; discovery drops these ephemeral homes.
const CodexCheckPrefix = "persona-check-"

// CodexRunHome creates the isolated Codex home. When the node data directory is
// usable it is the preferred root (so the home lives on the same machine-local
// volume as the node state); otherwise the caller's temp dir is used.
func CodexRunHome(nodeDir, dir string) (string, error) {
	if nodeDir != "" {
		if home, err := os.MkdirTemp(nodeDir, CodexCheckPrefix); err == nil {
			return home, nil
		}
	}
	return os.MkdirTemp(dir, CodexCheckPrefix)
}

// CodexRunLogin locates the launcher's Codex profile and copies its login into
// the isolated home. A missing auth.json is not an error: when an explicit
// OPENAI_API_KEY is present and no other auth source is configured, it is
// exported as CODEX_API_KEY for the run.
func CodexRunLogin(run *exec.Cmd, home string) (string, error) {
	profile := envValue(run.Env, "CODEX_HOME")
	if profile == "" {
		userHome := envValue(run.Env, "HOME")
		if runtime.GOOS == "windows" {
			userHome = cmp.Or(envValue(run.Env, "USERPROFILE"), userHome)
		}
		profile = filepath.Join(userHome, ".codex")
	}
	if !filepath.IsAbs(profile) {
		profile = filepath.Join(run.Dir, profile)
	}
	auth, err := os.ReadFile(filepath.Join(profile, "auth.json"))
	if os.IsNotExist(err) {
		if key := envValue(run.Env, "OPENAI_API_KEY"); key != "" && envValue(run.Env, "CODEX_API_KEY") == "" && envValue(run.Env, "OPENAI_BASE_URL") == "" {
			run.Env = append(withoutEnv(run.Env, []string{"CODEX_API_KEY"}), "CODEX_API_KEY="+key)
		}
		return profile, nil
	}
	if err != nil || os.WriteFile(filepath.Join(home, "auth.json"), auth, 0o600) != nil {
		return "", errors.New("codex: cannot copy login into isolated home")
	}
	return profile, nil
}

// NativeCodexSpec is the native (non-shell) Codex invocation the node should
// resolve: the discovered program, the full argv (launcher words plus the
// model.run arguments) and the environment including any leading VAR=value
// assignments the alias declared.
type NativeCodexSpec struct {
	path string
	argv []string
	env  []string
}

// Path is the resolved executable path.
func (s NativeCodexSpec) Path() string { return s.path }

// Argv is the full argv including argv[0].
func (s NativeCodexSpec) Argv() []string { return s.argv }

// Env is the environment the command runs with.
func (s NativeCodexSpec) Env() []string { return s.env }

// BuildNativeCodexSpec builds the native command spec for a parsed Codex
// launcher's words. It returns handled=false when the launcher must keep its
// shell environment (a POSIX wrapper, an unknown name or an extensionless
// wrapper), and handled=true with an error for a launcher that is unambiguously
// Codex but unusable. onDisk resolves a bare `codex` from the node's usual
// install locations when PATH lookup fails.
//
// This is the cross-platform spec logic extracted from the node's Windows-only
// native route; the node keeps the OS gate that decides when to call it.
func BuildNativeCodexSpec(words, args, env []string, onDisk func(string) string) (NativeCodexSpec, bool, error) {
	for len(words) > 0 && shellcmd.AssignRe.MatchString(words[0]) {
		name, _, _ := strings.Cut(words[0], "=")
		env = append(withoutEnv(env, []string{name}), words[0])
		words = words[1:]
	}
	if len(words) == 0 {
		return NativeCodexSpec{}, true, fmt.Errorf("model.run: Codex launcher has no executable")
	}
	if filepath.IsAbs(words[0]) && filepath.Ext(words[0]) == "" {
		return NativeCodexSpec{}, false, nil // a discovered POSIX wrapper, not a native Windows executable
	}
	// Do not reinterpret a custom wrapper (for example ssh or a shell function) as the local Codex executable.
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(words[0])), ".exe")
	if name != "codex" && name != "codex.cmd" {
		return NativeCodexSpec{}, false, nil
	}
	path, err := exec.LookPath(words[0])
	if err != nil && name == "codex" && filepath.Dir(words[0]) == "." {
		path = onDisk("codex")
	}
	if path == "" {
		return NativeCodexSpec{}, true, fmt.Errorf("model.run: Codex executable not found; add its bin directory to the node PATH")
	}
	// An extensionless wrapper found by discovery still needs its shell. Native .exe and npm's supported .cmd shim
	// are never retried through a shell after failure: an auth, isolation or provider error must remain a failure.
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".exe" && ext != ".com" && ext != ".cmd" && ext != ".bat" {
		return NativeCodexSpec{}, false, nil
	}
	return NativeCodexSpec{path: path, argv: append(words, args...), env: env}, true, nil
}

// PrepareCodexExec builds the isolated Codex configuration for one model.run:
// a tool-free bundled catalog, the copied login, the merged provider settings,
// strict zero-tool defaults and the caller's system prompt. It rewrites
// run.Args (dropping the consumed -c overrides) and run.Env (pinning CODEX_HOME)
// and writes <home>/config.toml with 0600.
func PrepareCodexExec(ctx context.Context, run *exec.Cmd, home string, p proto.ModelRunParams, deps CodexExecDeps) error {
	catalogPath, err := WriteCodexRunCatalog(ctx, run, home, deps)
	if err != nil {
		return err
	}
	profile, err := CodexRunLogin(run, home)
	if err != nil {
		return err
	}
	args, config, err := CodexRunProvider(run.Args, run.Env, profile)
	if err != nil {
		return err
	}
	run.Args = args
	config["approval_policy"] = "never"
	config["mcp_servers"] = modelhttp.CodexConfigTree{}
	config["web_search"] = "disabled"
	config["agents"] = map[string]int{"max_depth": 0}
	config["model_catalog_json"] = catalogPath
	config["tools"] = modelhttp.CodexConfigTree{
		"experimental_request_user_input": map[string]bool{"enabled": false},
		"update_plan":                     map[string]bool{"enabled": false},
	}
	if p.Effort != "" && p.Effort != EffortAuto {
		config["model_reasoning_effort"] = p.Effort
	}
	if p.System != "" {
		path, err := writeTempFile(run.Dir, "system.md", p.System)
		if err != nil {
			return err
		}
		config["model_instructions_file"] = path
	}
	raw, err := toml.Marshal(config)
	if err != nil {
		return errors.New("codex: cannot encode isolated configuration")
	}
	run.Env = append(withoutEnv(run.Env, []string{"CODEX_HOME"}), "CODEX_HOME="+home)
	return os.WriteFile(filepath.Join(home, "config.toml"), raw, 0o600)
}

// CodexRunDeps are the node-owned operations the single Codex model.run needs:
// the node data root for the isolated home, the process/discovery ports used
// to prepare it, the launcher command builder (managed/native/shell), and the
// output sanitization used in diagnostics.
type CodexRunDeps struct {
	nodeDir       string
	exec          CodexExecDeps
	buildCommand  func(ctx context.Context, launcher string, args []string, dir string, input *os.File) (*exec.Cmd, error)
	summarize     func(string) string
	redactClip400 func(string) string
}

// NewCodexRunDeps builds the Codex run port set.
func NewCodexRunDeps(
	nodeDir string,
	exec CodexExecDeps,
	buildCommand func(ctx context.Context, launcher string, args []string, dir string, input *os.File) (*exec.Cmd, error),
	summarize func(string) string,
	redactClip400 func(string) string,
) CodexRunDeps {
	return CodexRunDeps{
		nodeDir:       nodeDir,
		exec:          exec,
		buildCommand:  buildCommand,
		summarize:     summarize,
		redactClip400: redactClip400,
	}
}

// RunCodexModel executes a single isolated turn via `codex exec`. It owns the
// isolated home, prompt file, preparation, execution and the closed-set output
// classification; the node supplies command construction and redaction.
func RunCodexModel(ctx context.Context, p proto.ModelRunParams, dir string, timedOut error, deps CodexRunDeps) (proto.ModelRunAnswer, error) {
	home, err := CodexRunHome(deps.nodeDir, dir)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer os.RemoveAll(home)
	in, err := writeTempFile(dir, "prompt.md", p.Prompt)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	input, err := os.Open(in)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer input.Close()
	cmd, err := deps.buildCommand(ctx, p.Launcher, agentexec.CodexModelRunArgs(p), dir, input)
	if err == nil {
		err = PrepareCodexExec(ctx, cmd, home, p, deps.exec)
	}
	if ctx.Err() != nil {
		return proto.ModelRunAnswer{}, timedOut
	}
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	deps.exec.killGroup(cmd)
	raw, runErr := cmd.Output()
	if ctx.Err() != nil {
		return proto.ModelRunAnswer{}, timedOut
	}
	res := ParseCodexExecOutput(string(raw))
	if res.Completed() && !res.Failed() && runErr == nil {
		return proto.ModelRunAnswer{Text: res.Text(), Model: p.Model, Usage: res.Usage()}, nil
	}
	// Stdout carries model content as well as events. Only stderr can supply a plain-text diagnostic.
	errText := res.ErrMsg()
	if errText == "" && res.ErrCode() == "" {
		errText = CodexStderrText(stderr.String())
	}
	if IsCodexLoggedOut(errText) {
		return proto.ModelRunAnswer{}, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + p.Launcher + " is not logged in here"}
	}
	// Fail closed if the installed codex CLI rejects any required isolation flag or feature toggle.
	if IsIsolationFlagError(errText) {
		return proto.ModelRunAnswer{}, fmt.Errorf("model.run: %s CLI does not support required isolation flags; update codex: %s", p.Launcher, deps.summarize(errText))
	}
	msg := deps.summarize(errText)
	code := CodexLimitCode(res.ErrCode(), cmp.Or(res.ErrMsg(), msg))
	if msg == "" && runErr != nil {
		msg = deps.redactClip400(runErr.Error())
	}
	if msg == "" {
		msg = "incomplete codex output"
	}
	if code != "" {
		return proto.ModelRunAnswer{}, &rpc.Error{Code: code, Message: "model.run: " + msg}
	}
	return proto.ModelRunAnswer{}, errors.New("model.run: " + msg)
}
