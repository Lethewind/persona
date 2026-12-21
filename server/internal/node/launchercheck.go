package node

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// launcherCheckDir starts the name of the temp directory a check runs in; Claude Code names the projects directory it
// keeps for it after it, which is how the session list tells a check's leftovers from the user's sessions.
const launcherCheckDir = "persona-check-"

// launcherCheckTimeout bounds Settings › Models' "Test": no answer by then is a failure (a variable for the tests).
// A request through a shared gateway queues behind the account's other traffic; 150 seconds outlasts the queue of a
// health round burst (2026-11-13: 90 seconds did not).
var launcherCheckTimeout = 150 * time.Second

// launcherCheck answers Settings › Models' "Test": runs the launcher once, headless, with a one-word prompt in an empty
// directory, and says whether an answer came back, how long it took and which model answered. It is a real request
// (a few tokens).
func (n *Node) launcherCheck(ctx context.Context, name string, models ...string) proto.LauncherCheck {
	model := ""
	if len(models) > 0 {
		model = models[0]
	}
	return n.launcherCheckWith(ctx, name, launcherCheckOpts{model: model})
}

// launcherCheckWith is launcherCheck with what launchers.check asked for: with assistantTurn, a claude launcher's
// check runs as the assistant runs a turn of conversation (launchercheck_assistant.go). A check that ended normally
// with the CLI's error line as its answer (agy with its quota used up, from the shell or from its runtime) fails with
// that line (#18444): "an answer came back" is not "the launcher works".
func (n *Node) launcherCheckWith(ctx context.Context, name string, o launcherCheckOpts) proto.LauncherCheck {
	res := n.launcherCheckRun(ctx, name, o)
	res.FailOnCLIError()
	return res
}

// launcherCheckRun runs the check and reads what the CLI or its runtime said.
func (n *Node) launcherCheckRun(ctx context.Context, name string, o launcherCheckOpts) proto.LauncherCheck {
	if proto.IsExternalLauncher(name) {
		return proto.LauncherCheck{Agent: "claude", Error: externalRefusal(ctx, "adapter_probe_unsupported").Error()}
	}
	model := o.model
	if model != "" && !proto.ValidModelID(model) {
		return proto.LauncherCheck{Error: "invalid model"}
	}
	if name != "claude" && !validNodeLauncherName(name) {
		return proto.LauncherCheck{Error: fmt.Sprintf("invalid launcher %q", name)}
	}
	if isDesktopLauncher(name) { // nothing of its own to run: the app's session runs on the app's settings
		return proto.LauncherCheck{Agent: "claude", Error: desktopCheckMsg}
	}
	if isCodexAppLauncher(name) {
		return proto.LauncherCheck{Agent: "codex", Error: codexAppCheckMsg}
	}
	agent := n.launcherAgent(ctx, name)
	id, profile := strings.CutPrefix(name, agyProfilePrefix)
	if profile {
		if _, err := n.agyChannelFor(ctx, name); err != nil {
			return proto.LauncherCheck{Agent: agyAgent, Error: err.Error()}
		}
		if _, signedIn, err := readAgyProfileSignIn(n.home, id); err != nil || !signedIn {
			return proto.LauncherCheck{Agent: agyAgent, NotLoggedIn: true, Error: "not logged in"}
		}
	}
	if modelRunLauncherPurpose(ctx) && agent == agyAgent {
		return n.agyModelRunCheck(ctx, name, model, prompts.RenderLauncherCheck())
	}
	if argv, ok := n.codexArgv(name); ok && n.codexOnSharedDaemon(argv) {
		// codex exec runs in its own process and passes while a start, which joins the shared daemon, cannot.
		if err := codexDaemonSocketGone(n.codexHome()); err != nil {
			return proto.LauncherCheck{Agent: "codex", Error: err.Error()}
		}
	}
	// Zero-model-request login pre-check for native sign-in channels (claude, codex, agy): when local credentials are
	// absent, return NotLoggedIn immediately without spawning a CLI model request or runtime probe.
	if pre, done := n.nativeLoginPrecheck(ctx, name, o); done {
		return pre
	}
	if agent == agyAgent && n.launcherRemoteAgent(name) && !n.isAgyRemoteCLI(name, false) {
		return n.agyRemoteWrapperCheck(ctx, name)
	}
	dir, err := os.MkdirTemp("", launcherCheckDir)
	if err != nil {
		return proto.LauncherCheck{Error: err.Error()}
	}
	defer os.RemoveAll(dir)
	prompt := prompts.RenderLauncherCheck()
	if agent == "claude" {
		// What Claude Code keeps of the run, the shell's or a runtime's (Paseo's probe agent runs it in dir too).
		defer n.removeCheckProject(dir)
	}
	if agent == cursorAgent {
		// Fallback -p --trust runs write to ~/.cursor/chats/<md5(cwd)> and ~/.cursor/projects/<slug>.
		defer n.removeCursorCheckArtifacts(dir)
	}
	// A runtime's launcher, as a start in ctx's host runs it: where that host's engine runs only its own launchers, its
	// provider of the name, whatever launcher of the shell's or of Persona's has it too (#8140).
	h := n.runtimeOfIn(ctx, name)
	if h == nil && !profile && !n.usesAgyPane(ctx, name, "") {
		if m, ok := n.managedLauncher(name); ok && m.AgentType() == agyAgent {
			h = n.runtimes.launcherRuntime(agyAgent)
		}
	}
	if h != nil {
		if result, handled := n.runtimeLauncherCheck(ctx, h, name, dir, prompt, model, o.refreshQuota); handled {
			if profile {
				result.QuotaScope = agyProfileScope(id)
				return result
			}
			h.mu.Lock()
			runtime := h.hello.Runtime
			h.mu.Unlock()
			result.QuotaScope = n.runtimeQuotaScope(runtime, name)
			return result
		}
	}
	if profile {
		return n.agyModelRunCheck(ctx, name, model, prompt)
	}
	if agent == cursorAgent && n.cursorACPEnabled() {
		// Default Cursor health check: run `cursor-agent acp` initialize handshake and close immediately,
		// avoiding session creation and ~/.cursor/chats residue. Falls back to `-p --trust` + cleanup when
		// the installed cursor-agent lacks the `acp` subcommand.
		if result, handled := n.cursorACPHealthCheck(ctx, dir, model); handled {
			return result
		}
	}
	if agent == "claude" {
		// The runtime may own authentication independently. This onboarding guard applies to the shell probe only.
		if ready, known := n.claudeOnboardingReady(ctx); known && !ready {
			return proto.LauncherCheck{Agent: agent, Error: claudeOnboardingNotReadyMsg}
		}
	}
	// The flag that keeps the run off the disk goes between before and after: a transcript per check, a hundred a day on
	// each computer, filled the newest offline sessions the list keeps and pushed the user's own Agents out (#2959).
	argv := agentexec.CheckArgs(agentexec.Family(agent), prompt, localShellQuote)
	before, noSave, after := argv.Before, argv.NoSave, argv.After
	if agent == "claude" {
		model = n.claudeModelArg(name, model) // what a start of it passes (#10365)
	}
	if model != "" {
		after += " --model " + localShellQuote(model)
	}
	// A shell alias can override --model. Only the model reported by the CLI can settle its quota.
	if agent == agyAgent && model != "" {
		after += " --output-format stream-json"
	}
	turn := assistantCheck{}
	if o.assistantTurn && agent == "claude" {
		if turn, err = n.assistantCheckFor(ctx, name, o, dir); err != nil {
			return proto.LauncherCheck{Agent: agent, Error: err.Error()}
		}
		defer turn.cleanup()
		after += turn.args
	}
	if agent == "claude" {
		// No hooks: the check is no session of the user's, and Persona's own hooks can hold it past the timeout (#3412;
		// the model list does the same, launcher_models.go). claudeSettings merges this with what the launcher needs from
		// --settings: a managed launcher's env (else the user's global settings env, another gateway, would win), an
		// alias's own --settings (Claude Code reads only the last one). verbose:false keeps the output one result object
		// whatever the user's verbose setting is: with it on, claude prints an array of every event (#24079).
		ours := filepath.Join(dir, "check-settings.json")
		if err := os.WriteFile(ours, []byte(`{"disableAllHooks":true,"verbose":false}`), 0o600); err != nil {
			return proto.LauncherCheck{Error: err.Error()}
		}
		settings, err := turn.withSettings(n.claudeSettings(ctx, name, ours, dir, turn.profile()...), dir, n.home)
		if err != nil {
			return proto.LauncherCheck{Agent: agent, Error: err.Error()}
		}
		settings, err = n.sourceClaudeSettings(ctx, name, dir, settings, "", modelhttp.Source{Role: "background"})
		if err != nil {
			return proto.LauncherCheck{Agent: agent, Error: err.Error()}
		}
		after += scriptSettingsFlag(settings)
	}
	ctx, cancel := context.WithTimeout(ctx, launcherCheckTimeout)
	defer cancel()
	script := n.launcherInDirScript
	if turn.on {
		script = turn.inDirScript(n)
	}
	run := func(flag string) (string, error) {
		line := script(name, dir, before+flag+after)
		if agent == "codex" && os.Getenv(modelhttp.SourceHostsEnv) != "" {
			line = codexstart.CodexShell(line, "")
		}
		cmd := loginShell(ctx, line)
		cmd.Env = turn.env
		if agent == "codex" {
			cmd.Env = append(cmd.Environ(), modelSourceEnvironment(modelhttp.Source{Role: "background"}, n.bin)...)
		} // nil (the node's own) but for an assistant turn
		killGroupOnCancel(cmd)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	start := time.Now()
	flag := ""
	if noSave != "" {
		flag = " " + noSave
	}
	text, err := run(flag)
	if err != nil && ctx.Err() == nil && flag != "" && strings.Contains(text, noSave) {
		// A CLI too old for the flag, or a compatible one without it, refuses it before doing anything: run without.
		start = time.Now()
		text, err = run("")
	}
	res := proto.LauncherCheck{Agent: agent, Millis: int(time.Since(start).Milliseconds()), AssistantTurn: turn.on}
	if _, managed := n.managedLauncher(name); !managed && !turn.on {
		for _, l := range launcherQuotaScopes(n.cachedLaunchers()) {
			if l.Name == name {
				res.QuotaScope = l.QuotaScope
				break
			}
		}
	}
	if ctx.Err() != nil {
		// What it printed before the time ran out usually names the cause (an upstream 401 or 402, a proxy that
		// refuses, a host that does not resolve); with nothing printed, how the command ended (#5951).
		res.Error = fmt.Sprintf("%d 秒内没有回答", int(launcherCheckTimeout.Seconds()))
		if tail := checkOutput(text); tail != "" {
			res.Error += "；最后的输出：" + tail
		} else if err != nil {
			res.Error += "；" + clipText(redactCheck(err.Error()), 200)
		}
		return res
	}
	if agent == "claude" {
		if r, ok := modelpool.ParseClaudeResult(text); ok {
			isError := r.IsError()
			res.Model, res.Answer = r.Model(), clipText(textfmt.StripTerminalEscapes(r.Result()), 200)
			if turn.on && r.Subtype() == "error_max_turns" {
				// The model answered with a tool call, which the one turn allowed did not run: the request went through.
				isError, res.Answer = false, ""
			}
			if isError {
				res.Error = clipText(redactCheck(textfmt.LauncherErrorSummary(r.Result(), 400)), 400)
				// A result that is only its kind (error_during_execution…) says nothing of why; what claude printed
				// besides its result line often does.
				if r.Bare() {
					if tail := checkOutput(withoutResultLines(text)); tail != "" {
						res.Error += "；" + tail
					}
				}
			} else {
				res.OK = true
			}
			if r.Millis() > 0 {
				res.Millis = r.Millis()
			}
			return res
		}
	} else if agent == agyAgent && model != "" {
		out := modelpool.ParseAgyStreamOutput(text)
		res.Model = out.Model()
		if err == nil && out.HasResult() && out.Status() == "SUCCESS" && strings.TrimSpace(out.Response()) != "" {
			res.OK, res.Answer = true, clipText(textfmt.StripTerminalEscapes(out.Response()), 200)
			return res
		}
		if out.ErrMsg() != "" {
			text = out.ErrMsg()
		}
	} else if err == nil && text != "" {
		lines := strings.Split(textfmt.StripTerminalEscapes(text), "\n")
		res.OK, res.Answer = true, clipText(lines[len(lines)-1], 200)
		return res
	}
	res.Error = checkOutput(text)
	if res.Error == "" && err != nil {
		res.Error = clipText(redactCheck(err.Error()), 400)
	}
	return res
}

// agyRuntimeGOOS is overridden in tests to exercise macOS Keychain behavior on Linux.
var agyRuntimeGOOS = runtime.GOOS

// agyEffectiveSignInStamp resolves the AGY sign-in stamp with the node package's
// overridable GOOS seam and the leaf keychain seam. The account/parsing logic
// lives in agentexec/agy; this is the node-only composition that injects the
// GOOS the native-login precheck probes.
func agyEffectiveSignInStamp(tokenPath string, env []string) string {
	return agy.EffectiveSignInStampWith(tokenPath, env, agyRuntimeGOOS, agy.KeychainStampFn)
}

// nativeLoginPrecheck checks local sign-in state for native channels (claude, codex, agy) without sending any model
// request. It only short-circuits when local credentials are definitely absent; unknown/ambiguous states fail open to
// the normal check.
func (n *Node) nativeLoginPrecheck(ctx context.Context, name string, o launcherCheckOpts) (proto.LauncherCheck, bool) {
	if _, managed := n.managedLauncher(name); o.assistantTurn || managed {
		return proto.LauncherCheck{}, false
	}
	switch name {
	case "claude":
		st, err := n.claudeAuthStatus(ctx, "claude")
		if err == nil && st.State == proto.ClaudeNotLoggedIn {
			return proto.LauncherCheck{OK: false, Agent: "claude", NotLoggedIn: true, Error: "not logged in"}, true
		}
	case "codex":
		// `codex login status` knows only OpenAI sign-ins (auth.json, the keyring): on a model provider of the config's
		// own that asks for none (no requires_openai_auth), whose key env_key or an auth command gives per request, it
		// says "Not logged in" all the same (Codex 0.177, #32720). A config this cannot read fails open too.
		config, err := codexSourceConfig([]string{"codex"}, []string{"HOME=" + n.home, "CODEX_HOME=" + n.codexHome()}, n.home, n.home)
		provider, _ := config["model_provider"].(string)
		providers, _ := config["model_providers"].(map[string]any)
		if selected, _ := providers[provider].(map[string]any); err != nil || provider != "" && provider != "openai" && selected["requires_openai_auth"] != true {
			break
		}
		st, missing := codexLoginStatusDetail(ctx, proto.OwnServiceState{Agent: "codex"})
		if st.Known && !st.Own && !missing {
			return proto.LauncherCheck{OK: false, Agent: "codex", NotLoggedIn: true, Error: "not logged in"}, true
		}
	case agyAgent:
		if n.agyNativeNotLoggedIn() {
			return proto.LauncherCheck{OK: false, Agent: agyAgent, NotLoggedIn: true, Error: "not logged in"}, true
		}
	case cursorAgent:
		if n.cursorNativeNotLoggedIn(ctx) {
			return proto.LauncherCheck{OK: false, Agent: cursorAgent, NotLoggedIn: true, Error: "not logged in"}, true
		}
	}
	return proto.LauncherCheck{}, false
}

// cursorStatusTimeout bounds the zero-token `cursor-agent status` login pre-check.
var cursorStatusTimeout = 5 * time.Second

// cursorNativeNotLoggedIn runs `cursor-agent status` to check local sign-in state without spending tokens.
// Only explicit signed-out output returns true; missing binary, timeout, or ambiguous output fail open (false).
func (n *Node) cursorNativeNotLoggedIn(ctx context.Context) bool {
	if strings.TrimSpace(os.Getenv("CURSOR_API_KEY")) != "" {
		return false
	}
	bin, err := exec.LookPath(cursorProgram)
	if err != nil {
		return false
	}
	statusCtx, cancel := context.WithTimeout(ctx, cursorStatusTimeout)
	defer cancel()
	cmd := exec.CommandContext(statusCtx, bin, "status")
	if n.home != "" {
		cmd.Env = append(os.Environ(), "HOME="+n.home)
	}
	killGroupOnCancel(cmd)
	out, err := cmd.CombinedOutput()
	if statusCtx.Err() != nil {
		return false
	}
	text := strings.ToLower(textfmt.StripTerminalEscapes(string(out)))
	// Explicit signed-in signals take precedence.
	if strings.Contains(text, "logged in as") ||
		strings.Contains(text, "signed in as") ||
		strings.Contains(text, "authenticated as") {
		return false
	}
	// Only short-circuit when output clearly indicates signed-out state.
	if strings.Contains(text, "not logged in") ||
		strings.Contains(text, "not signed in") ||
		strings.Contains(text, "not authenticated") ||
		strings.Contains(text, "authentication required") ||
		strings.Contains(text, "cursor-agent login") ||
		strings.Contains(text, "agent login") ||
		strings.Contains(text, "please log in") {
		return true
	}
	_ = err
	return false
}

// cursorACPHealthCheck performs a zero-session `cursor-agent acp` initialize handshake and closes immediately.
// Returns handled=false when ACP is unavailable (e.g. older cursor-agent without `acp` subcommand) so the caller
// can fall back to `-p --trust` with artifact cleanup.
func (n *Node) cursorACPHealthCheck(ctx context.Context, dir, model string) (proto.LauncherCheck, bool) {
	checkCtx, cancel := context.WithTimeout(ctx, launcherCheckTimeout)
	defer cancel()
	start := time.Now()
	extraEnv := map[string]string{}
	if n.home != "" {
		extraEnv["HOME"] = n.home
	}
	proc, initRes, err := cursor.EStartCursorACPProc(checkCtx, dir, model, n.Version, extraEnv, nil, nil, nil)
	millis := int(time.Since(start).Milliseconds())
	if err != nil {
		if errors.Is(err, cursor.EErrCursorACPAuthRequired) {
			return proto.LauncherCheck{
				OK:          false,
				Agent:       cursorAgent,
				NotLoggedIn: true,
				Millis:      millis,
				Error:       "not logged in",
			}, true
		}
		if errors.Is(err, cursor.EErrCursorACPUnavailable) {
			return proto.LauncherCheck{}, false
		}
		return proto.LauncherCheck{
			OK:     false,
			Agent:  cursorAgent,
			Millis: millis,
			Error:  checkOutput(err.Error()),
		}, true
	}
	proc.Close()
	answer := strings.TrimSpace(strings.TrimSpace(initRes.AgentInfo.Name) + " " + strings.TrimSpace(initRes.AgentInfo.Version))
	if answer == "" {
		answer = "acp"
	}
	return proto.LauncherCheck{
		OK:     true,
		Agent:  cursorAgent,
		Millis: millis,
		Answer: clipText(answer, 200),
	}, true
}

// removeCursorCheckArtifacts removes ~/.cursor/chats/<md5(cwd)> and ~/.cursor/projects/<slug> leftovers
// produced by a fallback `cursor-agent -p --trust` health check in temp directory dir.
func (n *Node) removeCursorCheckArtifacts(dir string) {
	if dir == "" {
		return
	}
	cursorDir := strings.TrimSpace(os.Getenv("CURSOR_CONFIG_DIR"))
	if cursorDir == "" {
		if n.home == "" {
			return
		}
		cursorDir = filepath.Join(n.home, ".cursor")
	}
	dirs := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != "" && real != dir {
		dirs = append(dirs, real)
	}
	for _, d := range dirs {
		sum := md5.Sum([]byte(d))
		_ = os.RemoveAll(filepath.Join(cursorDir, "chats", hex.EncodeToString(sum[:])))
		slug := nonAlnum.ReplaceAllString(d, "-")
		_ = os.RemoveAll(filepath.Join(cursorDir, "projects", slug))
		if trimmed := strings.TrimLeft(slug, "-"); trimmed != "" && trimmed != slug {
			_ = os.RemoveAll(filepath.Join(cursorDir, "projects", trimmed))
		}
	}
}

// agyNativeNotLoggedIn reports whether Antigravity's native local credentials (antigravity-oauth-token file and, on
// macOS, login-keychain item, matching integrations/antigravity/lib/sign-in.js) are confirmed absent. On Linux and
// Windows agy usually keeps its sign-in in the system keyring with no file, and this check does not read that
// keyring, so a missing file there is unknown and the real probe decides (#19638).
func (n *Node) agyNativeNotLoggedIn() bool {
	if os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("GOOGLE_API_KEY") != "" {
		return false
	}
	agyDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CLI_CONFIG_DIR"))
	if agyDir == "" {
		if n.home == "" {
			return false
		}
		agyDir = filepath.Join(n.home, ".gemini", "antigravity-cli")
	}
	info, err := os.Stat(agy.ActiveTokenPath(agyDir))
	if err == nil && info.Size() > 0 {
		return false
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if agyRuntimeGOOS == "darwin" {
		return agy.KeychainStampFn() == "keychain:none"
	}
	return false
}

// agyModelRunCheck probes an Antigravity launcher through the isolated model.run path (HOME=isoHome, strict zero-tool
// settings) so background model_config.* tests expose wrapper or isolation failures instead of returning a false
// positive from an unisolated interactive probe.
func (n *Node) agyModelRunCheck(ctx context.Context, name, model, prompt string) proto.LauncherCheck {
	_, managed := n.managedLauncher(name)
	rt := n.runtimeOf(name)
	builtinAgyBacked := false
	quotaScope := ""
	if id, profile := strings.CutPrefix(name, agyProfilePrefix); profile {
		quotaScope = agyProfileScope(id)
	} else if rt != nil && !managed {
		if !n.isBuiltinAgyRuntime(rt) {
			return proto.LauncherCheck{
				Agent: agyAgent,
				Error: fmt.Sprintf("%s runs on runtime %s, which can't answer model.run requests", name, rt.label()),
			}
		}
		builtinAgyBacked = true
		rt.mu.Lock()
		runtimeName := rt.hello.Runtime
		rt.mu.Unlock()
		quotaScope = n.runtimeQuotaScope(runtimeName, name)
	} else if !managed {
		for _, l := range launcherQuotaScopes(n.cachedLaunchers()) {
			if l.Name == name {
				quotaScope = l.QuotaScope
				break
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, launcherCheckTimeout)
	defer cancel()
	timedOut := &rpc.Error{
		Code:    proto.CodeModelRunTimeout,
		Message: fmt.Sprintf("no answer in %s", launcherCheckTimeout.Round(time.Second)),
	}
	start := time.Now()
	ans, err := n.RunAgyModel(ctx, proto.ModelRunParams{
		Launcher: name,
		Model:    model,
		Prompt:   prompt,
	}, builtinAgyBacked, timedOut)
	res := proto.LauncherCheck{
		Agent:      agyAgent,
		QuotaScope: quotaScope,
		Millis:     int(time.Since(start).Milliseconds()),
	}
	if err != nil {
		if errors.Is(err, timedOut) || ctx.Err() != nil {
			res.Error = timedOut.Message
			return res
		}
		msg := strings.TrimPrefix(err.Error(), "model.run: ")
		res.Error = checkOutput(msg)
		if res.Error == "" {
			res.Error = clipText(redactCheck(msg), 400)
		}
		return res
	}
	answer := clipText(textfmt.StripTerminalEscapes(ans.Text), 200)
	if answer == "" {
		res.Error = "empty answer"
		return res
	}
	res.OK = true
	res.Model = ans.Model
	res.Answer = answer
	return res
}

// agyRemoteWrapperCheck checks a wrapper or alias that runs agy on remote agents by asking it for its models: agy
// 1.5.22 refuses `--remote-agent` with -p ("does not support --print yet"), and its model list needs the same
// sign-in. The built-in agy-remote-cli row is checked as plain agy (launcherCommandQ), like its model list.
func (n *Node) agyRemoteWrapperCheck(ctx context.Context, name string) proto.LauncherCheck {
	start := time.Now()
	res, err := n.launcherModels(ctx, name, agyAgent, true)
	check := proto.LauncherCheck{Agent: agyAgent, Millis: int(time.Since(start).Milliseconds())}
	switch {
	case err != nil:
		check.Error = checkOutput(err.Error())
	case len(res.Models) == 0:
		check.Error = "no models listed"
	default:
		check.OK = true
	}
	return check
}

// launcherAgent is the CLI launcher name runs: a managed one's type, a runtime's word for it, what a probe saw, else
// claude. The read-only precedence runs through agentexec.Rules (deterministic Lookup, cached-probe Probe); only the
// family is consumed in W5-6a, the transport is W5-6b. A resolution miss keeps the historical name fallback.
func (n *Node) launcherAgent(ctx context.Context, name string) string {
	plan, err := n.resolveLauncherPlan(ctx, name, launcherPurpose(ctx))
	if err != nil {
		return string(agentexec.FamilyForName(name))
	}
	return string(plan.Adapter.Family)
}

// resolveLauncherPlan supplies the node's discovery evidence (managed rows,
// runtime advertisements, the cached probe) and resolves one launcher to its
// read-only adapter plan; agentexec owns purpose selection and the typed miss.
func (n *Node) resolveLauncherPlan(ctx context.Context, name string, purpose agentexec.LaunchPurpose) (agentexec.LaunchPlan, error) {
	if purpose == 0 {
		purpose = agentexec.HealthProbe
	}
	rules := agentexec.Rules{
		Lookup: func(_ agentexec.LaunchPurpose, l proto.Launcher) (agentexec.AdapterKey, bool) {
			return n.launcherFamilyLookup(l.Name)
		},
		Probe: func(ctx context.Context, _ agentexec.LaunchPurpose, l proto.Launcher) (agentexec.AdapterKey, error) {
			return n.launcherFamilyProbe(ctx, l.Name)
		},
	}
	return rules.Resolve(ctx, agentexec.LaunchRequest{Purpose: purpose, Launcher: proto.Launcher{Name: name}})
}

// launcherFamilyLookup is the deterministic precedence: an agy profile, a
// managed row's type, the built-in remote-agent row, the plain claude name,
// then a runtime advertisement. A miss sends the name to the cached probe.
func (n *Node) launcherFamilyLookup(name string) (agentexec.AdapterKey, bool) {
	var family string
	switch {
	case strings.HasPrefix(name, agyProfilePrefix):
		family = agyAgent
	default:
		switch m, ok := n.managedLauncher(name); {
		case ok:
			family = m.AgentType()
		case n.launcherRemoteAgent(name):
			// The built-in agy-remote-cli is no command a probe could find; it must reach
			// RunAgyModel's pane-only refusal rather than be run as Claude.
			family = agyAgent
		case name == "claude":
			family = "claude"
		default:
			if res, ok := n.runtimeLauncherModels(name); ok && res.Agent != "" {
				family = res.Agent
			}
		}
	}
	if family == "" {
		return agentexec.AdapterKey{}, false
	}
	return agentexec.AsAdapterKey(agentexec.Family(family)), true
}

// launcherFamilyProbe is the discovery half: the cached probe's agent, then the
// name rule's cursor special case and the Claude-compatible default.
func (n *Node) launcherFamilyProbe(ctx context.Context, name string) (agentexec.AdapterKey, error) {
	d, _ := n.launcherProbeCached(ctx, name) // discovery: an unanswered probe is no agent, as before
	family := d.Agent
	if family == "" && launcherAgentType(name) == cursorAgent {
		family = cursorAgent
	}
	if family == "" {
		family = "claude"
	}
	return agentexec.AsAdapterKey(agentexec.Family(family)), nil
}

// checkOutput is what a check printed, as its error says it: terminal escapes and the shell's startup noise gone, keys,
// URLs and IPs redacted (the escapes around an address are stripped first, so one a prompt wrapped still matches), and
// the result summarized to its error line.
func checkOutput(text string) string {
	return textfmt.LauncherErrorSummary(redactCheck(textfmt.StripTerminalEscapes(text)), 400)
}

var (
	checkURL = lazyre.New(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
	checkIP  = lazyre.New(`\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b`)
)

// redactCheck keeps keys, gateway URLs and addresses out of a check's error (it is shown and may be logged).
func redactCheck(s string) string {
	return checkIP.ReplaceAllString(checkURL.ReplaceAllString(redactSecrets(s), "<url>"), "<ip>")
}

// withoutResultLines is what claude printed besides its JSON result.
func withoutResultLines(text string) string {
	var keep []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.Contains(l, `"is_error"`) {
			keep = append(keep, l)
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// clipText truncates a note to n runes. The shared implementation is in nodekit so the computer-use browser fill
// refusals format text identically.
func clipText(s string, n int) string { return nodekit.ClipText(s, n) }

// removeCheckProject removes the projects directory Claude Code keeps for the check's temp directory dir: it makes one
// (holding an empty memory directory) even under --no-session-persistence, and a claude without the flag writes the
// transcript there. The name is the encoded path of dir (as assistantProject encodes), so only that one goes; on macOS
// Claude Code encodes the resolved path while MkdirTemp returns the symlinked one (/var → /private/var), so both names go.
func (n *Node) removeCheckProject(dir string) {
	names := []string{nonAlnum.ReplaceAllString(dir, "-")}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		names = append(names, nonAlnum.ReplaceAllString(real, "-"))
	}
	for _, p := range n.projectDirs() {
		for _, name := range names {
			_ = os.RemoveAll(filepath.Join(p, name))
		}
	}
}

// isLauncherCheckProject: base is the name of the projects directory Claude Code keeps for a launcher check's temp
// directory ("<temp parent>/persona-check-<digits>", or an older node's prefix; the temp parent differs by machine).
// A fast first cut on the name only: the user may have a directory of their own with a similar name, so the caller
// checks where the run started before dropping the transcript (isLauncherCheckRun).
func isLauncherCheckProject(base string) bool {
	for _, prefix := range []string{launcherCheckDir, compat.LauncherCheckDir} {
		i := strings.LastIndex(base, "-"+prefix)
		if i < 0 {
			continue
		}
		digits := base[i+1+len(prefix):]
		if digits != "" && strings.Trim(digits, "0123456789") == "" {
			return true
		}
	}
	return false
}

// isLauncherCheckDir: dir is the temp directory a launcher check runs in ("<temp parent>/persona-check-<digits>", or
// an older node's prefix), or "" (unknown).
func isLauncherCheckDir(dir string) bool {
	for _, prefix := range []string{launcherCheckDir, compat.LauncherCheckDir} {
		i := strings.LastIndex(dir, "/"+prefix)
		if i < 0 {
			continue
		}
		digits := dir[i+1+len(prefix):]
		if digits != "" && strings.Trim(digits, "0123456789") == "" {
			return true
		}
	}
	return false
}
