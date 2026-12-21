package modelpool

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ColdIsolatedRun is the per-attempt execution callback for one isolated agy
// folder. iso is the node-owned isolation descriptor (the agygeminidir
// Isolation value), kept opaque to this package through the type parameter.
type ColdIsolatedRun[I any] func(iso I, includeEffort bool) (proto.ModelRunAnswer, bool, error)

// RunAgyColdIsolated drives the cold agy retry state machine: prepare an
// isolation folder, run once with the optional effort, repeat without effort
// when agy refused that tier, and once more under a replaced HOME when agy
// refused the folder flag. The node owns folder preparation, the target probe
// and the concrete isolation type; this core owns only the loop and its
// ordering.
func RunAgyColdIsolated[I any](
	ctx context.Context,
	p proto.ModelRunParams,
	byFlag bool,
	refusedErr error,
	prepare func(byFlag bool) (I, error),
	forget func(),
	run ColdIsolatedRun[I],
) (proto.ModelRunAnswer, error) {
	for {
		iso, err := prepare(byFlag)
		if err != nil {
			return proto.ModelRunAnswer{}, err
		}
		ans, effortUnsupported, err := run(iso, true)
		if err != nil && effortUnsupported && p.EffortOptional && p.Effort != "" && !proto.IsOrchestratorModelID(p.Model) && ctx.Err() == nil {
			ans, _, err = run(iso, false)
		}
		if byFlag && errors.Is(err, refusedErr) && ctx.Err() == nil {
			forget()
			byFlag = false
			continue
		}
		return ans, err
	}
}

// WriteAgyModelRunFiles writes the workspace-scoped zero-tool custom agent
// definition (agent.md) and the strict isolated settings.json into dir,
// returning the settings file path.
func WriteAgyModelRunFiles(dir, dataRoot, system, provider string, orch *proto.OrchestratorConfig, catalog []proto.AgentModel, settingsPorts AgySettingsPorts) (string, error) {
	agentDir := filepath.Join(dir, ".agents", "agents", AgyModelRunAgentName)
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return "", err
	}
	if _, err := writeTempFile(agentDir, "agent.md", AgyModelRunAgentMarkdown(system)); err != nil {
		return "", err
	}
	settingsJSON, err := AgyModelRunSettingsFrom(dataRoot, provider, orch, catalog, settingsPorts)
	if err != nil {
		return "", err
	}
	return writeTempFile(dir, "settings.json", string(settingsJSON))
}

// AgyModelRunAgentName is the workspace-scoped custom agent written inside the
// temporary directory for each agy model.run invocation. Its frontmatter clears
// all tools, MCP servers, skills, plugins and shell execution.
const AgyModelRunAgentName = "persona-model-run"

// AgyModelRunAgentMarkdown builds the zero-tool custom agent definition for
// `agy --agent persona-model-run`.
func AgyModelRunAgentMarkdown(system string) string {
	body := strings.TrimSpace(system)
	if body == "" {
		body = "Respond directly to the user's request."
	}
	// Frontmatter security boundaries:
	// - tools: []: clears the custom agent's tool allowlist. The CLI can still declare its own task management helper.
	// - mainAgent: true, subagent: false: allows selection via --agent while disallowing subagent invocation.
	// - commandExecutionPolicy: off: disables terminal command execution at the agent policy layer.
	// - mcpServers: [], skills: [], plugins: []: prevents loading any MCP tools, skills, or plugins for this agent.
	return "---\n" +
		"name: " + AgyModelRunAgentName + "\n" +
		"description: Zero-tool single-turn text completion agent for Persona model.run\n" +
		"tools: []\n" +
		"mainAgent: true\n" +
		"subagent: false\n" +
		"commandExecutionPolicy: off\n" +
		"mcpServers: []\n" +
		"inheritMcp: false\n" +
		"inheritCustomizations: false\n" +
		"skills: []\n" +
		"plugins: []\n" +
		"---\n" +
		body + "\n"
}

// AgyWarmAgentMarkdown builds the empty-body zero-tool custom agent definition
// written into a warm worker's workspace agent.md. Unlike the cold-run builder it
// carries no per-request system body and uses the stable warm-agent frontmatter.
func AgyWarmAgentMarkdown() string {
	return "---\n" +
		"name: " + AgyModelRunAgentName + "\n" +
		"description: Zero-tool single-turn text completion agent for Persona model.run\n" +
		"tools: []\n" +
		"mainAgent: true\n" +
		"subagent: false\n" +
		"commandExecutionPolicy: off\n" +
		"mcpServers: []\n" +
		"skills: []\n" +
		"plugins: []\n" +
		"---\n"
}

// lookupEnvOverride returns the last matching KEY=value entry (case-insensitive
// on Windows), matching the node's precedence.
func lookupEnvOverride(env []string, key string) (val string, ok bool) {
	for _, kv := range env {
		k, v, hasEq := strings.Cut(kv, "=")
		if !hasEq {
			continue
		}
		if k == key || (runtime.GOOS == "windows" && strings.EqualFold(k, key)) {
			val, ok = v, true
		}
	}
	return val, ok
}

// WarmProcessEnv builds a warm AGY worker's base environment: it drops
// ANTIGRAVITY_CLI_CONFIG_DIR and the auto-update override, drops HOME (and
// USERPROFILE on Windows) when the launcher does not take the folder flag, and
// forces AGY_CLI_DISABLE_AUTO_UPDATE=true. When replaceHome is set it appends the
// isolated HOME (and USERPROFILE on Windows). The caller appends the file sign-in
// assignment.
func WarmProcessEnv(base []string, replaceHome bool, home string) []string {
	out := make([]string, 0, len(base)+4)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(k, "ANTIGRAVITY_CLI_CONFIG_DIR") ||
			strings.EqualFold(k, "AGY_CLI_DISABLE_AUTO_UPDATE") ||
			replaceHome && (k == "HOME" || (runtime.GOOS == "windows" && (strings.EqualFold(k, "HOME") || strings.EqualFold(k, "USERPROFILE")))) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	if replaceHome {
		out = append(out, "HOME="+home)
		if runtime.GOOS == "windows" {
			out = append(out, "USERPROFILE="+home)
		}
	}
	return out
}

// AgyDataRootForEnv resolves the effective Antigravity data directory and home
// directory for a managed launcher's environment overrides, matching
// `personad launch` and agy's own precedence: ANTIGRAVITY_CLI_CONFIG_DIR (from
// env, or from the process environment unless env explicitly clears it), then
// HOME (or USERPROFILE on Windows), falling back to the node home and the
// node's own data root.
func AgyDataRootForEnv(env []string, home, fallbackDataRoot string) (dataRoot, sourceHome string) {
	sourceHome = home
	if v, ok := lookupEnvOverride(env, "HOME"); ok && strings.TrimSpace(v) != "" {
		sourceHome = filepath.Clean(strings.TrimSpace(v))
	} else if runtime.GOOS == "windows" {
		if v, ok := lookupEnvOverride(env, "USERPROFILE"); ok && strings.TrimSpace(v) != "" {
			sourceHome = filepath.Clean(strings.TrimSpace(v))
		}
	}
	if sourceHome != "" && !filepath.IsAbs(sourceHome) {
		if abs, err := filepath.Abs(sourceHome); err == nil {
			sourceHome = abs
		}
	}

	if v, ok := lookupEnvOverride(env, "ANTIGRAVITY_CLI_CONFIG_DIR"); ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			dataRoot = filepath.Clean(trimmed)
		} else if sourceHome != "" {
			dataRoot = filepath.Join(sourceHome, ".gemini", "antigravity-cli")
		}
	} else if dir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CLI_CONFIG_DIR")); dir != "" {
		dataRoot = filepath.Clean(dir)
	} else if sourceHome != "" {
		dataRoot = filepath.Join(sourceHome, ".gemini", "antigravity-cli")
	} else {
		dataRoot = fallbackDataRoot
	}

	if dataRoot != "" && !filepath.IsAbs(dataRoot) {
		if abs, err := filepath.Abs(dataRoot); err == nil {
			dataRoot = abs
		}
	}
	return dataRoot, sourceHome
}

// AgyIsolatedHomeNotFoundError formats the failure when agy cannot find its
// executable under the replaced isolated HOME. detail is the node-sanitized
// and clipped diagnostic.
func AgyIsolatedHomeNotFoundError(launcher, detail string) error {
	hint := fmt.Sprintf(
		"model.run: %s executable not found under isolated HOME (model.run overrides HOME to a temporary directory; if %s is a shell wrapper, use an absolute path or a path relative to $0 instead of $HOME)",
		launcher, launcher,
	)
	if detail != "" {
		return fmt.Errorf("%s: %s", hint, detail)
	}
	return errors.New(hint)
}

// IsAgyColdEffortUnsupported reports whether agy CLI rejected --effort for the
// active model (e.g. non-thinking model or model without that effort tier),
// while explicitly excluding model/effort conflicts and unknown-flag errors.
func IsAgyColdEffortUnsupported(text string) bool {
	low := strings.ToLower(text)
	if !strings.Contains(low, "effort") {
		return false
	}
	if strings.Contains(low, "conflicts with") || IsIsolationFlagError(low) {
		return false
	}
	return strings.Contains(low, "not supported") ||
		strings.Contains(low, "unsupported") ||
		strings.Contains(low, "does not support") ||
		strings.Contains(low, "invalid effort")
}

// ErrAgyInteractiveAuth is the cause RunWithEarlyAuthDetect cancels with when
// it sees an interactive login prompt. The node aliases its own sentinel to
// this value so cancellation-cause identity is preserved across the boundary.
var ErrAgyInteractiveAuth = errors.New("agy requested interactive authentication")

// RunWithEarlyAuthDetect captures combined stdout+stderr and cancels the process
// immediately if matchLine detects an interactive login prompt (e.g. agy
// waiting 60 seconds for an OAuth browser callback when signed out).
func RunWithEarlyAuthDetect(ctx context.Context, cancel context.CancelCauseFunc, cmd *exec.Cmd, matchLine func(string) bool) ([]byte, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// A descendant can retain the write end after the launcher dies. WaitDelay cannot interrupt Scan before Wait.
	stopReading := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stopReading()
	var buf bytes.Buffer
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		buf.WriteString(line)
		buf.WriteByte('\n')
		if ctx.Err() == nil && matchLine(line) {
			cancel(ErrAgyInteractiveAuth)
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		// A child forking during the first group signal can survive it on macOS (#5942).
		osproc.SweepGroup(cmd.Process.Pid, time.Second)
	}
	return buf.Bytes(), waitErr
}

// AgyRunDeps are the node-owned text sanitization and agy-directory refusal
// operations the detailed agy runner needs.
type AgyRunDeps struct {
	summarize     func(string) string
	redactClip400 func(string) string
	refused       func(texts ...string) bool
	refusedErr    error
	homeNotFound  func(launcher string, runErr error, output string) error
}

// NewAgyRunDeps builds the detailed-runner port set.
func NewAgyRunDeps(
	summarize func(string) string,
	redactClip400 func(string) string,
	refused func(texts ...string) bool,
	refusedErr error,
	homeNotFound func(launcher string, runErr error, output string) error,
) AgyRunDeps {
	return AgyRunDeps{
		summarize:     summarize,
		redactClip400: redactClip400,
		refused:       refused,
		refusedErr:    refusedErr,
		homeNotFound:  homeNotFound,
	}
}

// RunAgyModelCommandInDetailed runs one agy command and classifies its output
// into a model.run answer, returning effortUnsupported when the caller may
// retry without the optional effort flag.
func RunAgyModelCommandInDetailed(ctx context.Context, cancel context.CancelCauseFunc, cmd *exec.Cmd, p proto.ModelRunParams, isoHome string, timedOut error, deps AgyRunDeps) (proto.ModelRunAnswer, bool, error) {
	raw, runErr := RunWithEarlyAuthDetect(ctx, cancel, cmd, IsAgyInteractiveAuthPrompt)
	// Preserve the first cancellation cause even if the parent deadline expires during process cleanup.
	cause := context.Cause(ctx)
	if cause != nil && cause != ErrAgyInteractiveAuth {
		return proto.ModelRunAnswer{}, false, timedOut
	}
	text := strings.TrimSpace(string(raw))
	res := ParseAgyStreamOutput(text)
	if res.HasResult() && res.Status() == "SUCCESS" {
		ans := proto.ModelRunAnswer{
			Text:      strings.TrimSuffix(res.Response(), "\n"),
			Model:     cmp.Or(res.Model(), p.Model),
			Usage:     res.Usage(),
			Truncated: res.StopReason() == "max_tokens",
			Refused:   res.StopReason() == "refusal",
		}
		if !ans.Refused && strings.TrimSpace(ans.Text) == "" {
			if !ans.Truncated || ans.Usage == (aiwire.Usage{}) {
				return proto.ModelRunAnswer{}, false, errors.New("model.run: agy returned empty response")
			}
		}
		return ans, false, nil
	}
	if cause == ErrAgyInteractiveAuth {
		return proto.ModelRunAnswer{}, false, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + p.Launcher + " is not logged in here"}
	}
	errText := cmp.Or(res.ErrMsg(), text)
	if IsAgyLoggedOut(errText) || IsAgyLoggedOut(text) {
		return proto.ModelRunAnswer{}, false, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + p.Launcher + " is not logged in here"}
	}
	// An agy older than the cached probe answer: the caller repeats the run under a replaced HOME.
	if deps.refused(errText, text) {
		return proto.ModelRunAnswer{}, false, fmt.Errorf("model.run: %w: %s", deps.refusedErr, deps.summarize(errText))
	}
	// Fail closed if the installed agy CLI rejects any required isolation flag or the zero-tool custom agent.
	if IsIsolationFlagError(errText) || IsIsolationFlagError(text) || IsAgyMissingAgentError(errText) {
		return proto.ModelRunAnswer{}, false, fmt.Errorf("model.run: %s CLI does not support required isolation flags; update agy: %s", p.Launcher, deps.summarize(errText))
	}
	if isoHome != "" && !res.HasResult() && runErr != nil && IsAgyBinaryNotFound(runErr, text, isoHome) {
		return proto.ModelRunAnswer{}, false, deps.homeNotFound(p.Launcher, runErr, text)
	}
	effortUnsupported := IsAgyColdEffortUnsupported(errText) || IsAgyColdEffortUnsupported(text)
	msg := deps.summarize(errText)
	if msg == "" && runErr != nil {
		msg = deps.redactClip400(runErr.Error())
	}
	return proto.ModelRunAnswer{}, effortUnsupported, errors.New("model.run: " + msg)
}

// AgySettingsPorts are the node-owned inputs to the strict agy settings
// document: the orchestrator projection and the on-disk settings reader used
// to carry over only customModelsConfig. The reader returns the raw settings
// JSON; this package projects the one allowed key itself.
type AgySettingsPorts struct {
	orchestratorSettings func(orch *proto.OrchestratorConfig, catalog []proto.AgentModel) map[string]string
	readSettingsFile     func(path string) (json.RawMessage, error)
}

// NewAgySettingsPorts builds the settings port set.
func NewAgySettingsPorts(
	orchestratorSettings func(orch *proto.OrchestratorConfig, catalog []proto.AgentModel) map[string]string,
	readSettingsFile func(path string) (json.RawMessage, error),
) AgySettingsPorts {
	return AgySettingsPorts{
		orchestratorSettings: orchestratorSettings,
		readSettingsFile:     readSettingsFile,
	}
}

// agyPermissions is the strict zero-permission allow/ask/deny document.
type agyPermissions struct {
	Allow []string `json:"allow"`
	Ask   []string `json:"ask"`
	Deny  []string `json:"deny"`
}

// AgyModelRunSettingsFrom builds the strict, zero-permission settings payload
// passed via `agy --settings` (cold) or written as the warm worker's isolated
// settings.json. The provider is the launcher-implied one ("gemini" sets
// modelProvider, "" keeps agy's Google sign-in) and is never read from the
// user's settings.json, so one launcher cannot leak into another's run; only
// customModelsConfig is inherited. Permissions, hooks, statusLine, title and
// trustedWorkspaces are never inherited.
func AgyModelRunSettingsFrom(dataRoot, provider string, orch *proto.OrchestratorConfig, catalog []proto.AgentModel, ports AgySettingsPorts) ([]byte, error) {
	// RawMessage map (not map[string]any): typed execution payload, sorted JSON keys like the former map.
	cfg := map[string]json.RawMessage{
		"agentMode":               rawJSON(""),       // default non-auto: auto/accept-edits cannot auto-approve
		"toolPermission":          rawJSON("strict"), // explicit approval for every tool action
		"allowNonWorkspaceAccess": rawJSON(false),    // no reads/writes outside the empty temp dir
		"disableSlashCommands":    rawJSON(true),     // prompts starting with `/` are sent verbatim
		"notifications":           rawJSON(false),    // no terminal bells
		"showTips":                rawJSON(false),
		"showFeedbackSurvey":      rawJSON(false),
		"statusLine":              rawJSON(map[string]bool{"enabled": false}), // no shell-executed statusLine
		"title":                   rawJSON(map[string]bool{"enabled": false}),
		// Deny > Ask > Allow in Antigravity: hard-block every permissioned namespace.
		"permissions": rawJSON(agyPermissions{
			Allow: []string{},
			Ask:   []string{},
			Deny: []string{
				"command(*)", "read_file(*)", "write_file(*)", "read_url(*)",
				"execute_url(*)", "mcp(*)", "unsandboxed(*)",
			},
		}),
	}
	if provider != "" {
		cfg["modelProvider"] = rawJSON(provider)
	}
	if om := ports.orchestratorSettings(orch, catalog); len(om) > 0 {
		cfg["orchestrator"] = rawJSON(om)
	}
	if dataRoot != "" {
		cfgPath := filepath.Join(dataRoot, "settings.json")
		if real, err := filepath.EvalSymlinks(cfgPath); err == nil {
			cfgPath = real
		}
		if raw, err := ports.readSettingsFile(cfgPath); err == nil {
			var existing struct {
				CustomModelsConfig json.RawMessage `json:"customModelsConfig"`
			}
			if json.Unmarshal(raw, &existing) == nil && len(existing.CustomModelsConfig) > 0 && string(existing.CustomModelsConfig) != "null" {
				cfg["customModelsConfig"] = existing.CustomModelsConfig
			}
		}
	}
	return json.Marshal(cfg)
}
