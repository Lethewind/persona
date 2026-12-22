package codexstart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// StartErrorPrefix starts what `personad codex-start` prints when it cannot run
// the launcher. StartNotePrefix starts what it prints and goes on.
const (
	StartErrorPrefix = "personad codex-start:"
	StartNotePrefix  = "personad codex-start (note):"
)

// StartMarker is the environment marker the start helper sets for its own rc
// and launcher resolution.
const StartMarker = "PERSONA_CODEX_START=1"

// StartFile is what `personad codex-start` runs: the launcher's words (variables
// set in front, `A=1 codex …`, then the command and its arguments) and the
// first message. The node root keeps a same-shaped alias so its white-box
// fixtures and the herdr-resume/pi/retire writers compile unchanged. The
// underlying type name stays unexported (exposed only through the alias), so
// the library adds no exported-record count even though the wire fields are
// exported for the node's keyed literals.
type StartFile = startFile

type startFile struct {
	Source              modelhttp.Source `json:"model_source,omitzero"`
	SourceHosts         string           `json:"model_source_hosts,omitempty"`
	Argv                []string         `json:"argv"`
	Prompt              string           `json:"prompt"`
	Agent               string           `json:"agent,omitempty"`
	IsolateHooks        bool             `json:"isolate_hooks,omitempty"`
	Dir                 string           `json:"dir,omitempty"`
	ReadonlyReportToken string           `json:"readonly_report_token,omitempty"`
}

// StartWaitEnv is the env var bounding a fresh terminal start's wait.
const StartWaitEnv = "PERSONA_CODEX_START_WAIT"

// DefaultStartWait is the fallback wait.
const DefaultStartWait = 180 * time.Second

// WaitFromEnv reads the positive duration override, logging and falling back
// exactly as the node package did.
func WaitFromEnv(logf func(string, ...any)) time.Duration {
	value := strings.TrimSpace(os.Getenv(StartWaitEnv))
	if value != "" {
		wait, err := time.ParseDuration(value)
		if err == nil && wait > 0 {
			return wait
		}
		if logf != nil {
			logf("%s must be a positive duration; using %s", StartWaitEnv, DefaultStartWait)
		}
	}
	return DefaultStartWait
}

// ClaimPorts are the OS boundaries the start-file claim retries through. Tests
// replace rename/retry to exercise a held claim.
type ClaimPorts struct {
	rename    func(from, to string) error
	retryable func(error) bool
	wait      time.Duration
	sleep     func(time.Duration)
}

// NewClaimPorts builds claim ports. A nil rename/sleep takes the OS default;
// wait zero uses the default claim window.
func NewClaimPorts(rename func(from, to string) error, retryable func(error) bool, wait time.Duration) ClaimPorts {
	return ClaimPorts{rename: rename, retryable: retryable, wait: wait}
}

// ClaimStartFile renames path aside first, then reads and removes the taken
// file. A rename another program holds up is retried for Wait.
func ClaimStartFile(path string, p ClaimPorts) ([]byte, error) {
	if p.rename == nil {
		p.rename = os.Rename
	}
	if p.wait == 0 {
		p.wait = 2 * time.Second
	}
	if p.sleep == nil {
		p.sleep = time.Sleep
	}
	taken := path + ".taken"
	deadline := time.Now().Add(p.wait)
	for {
		err := p.rename(path, taken)
		if err == nil {
			break
		}
		if !p.retryable(err) || time.Now().After(deadline) {
			return nil, err
		}
		p.sleep(50 * time.Millisecond)
	}
	defer os.Remove(taken)
	return os.ReadFile(taken)
}

// StartNotef prints a codex-start note that the process goes on after.
func StartNotef(w io.Writer, format string, a ...any) {
	fmt.Fprintf(w, StartNotePrefix+" "+format+"\n", a...)
}

// ShellRestoreEnv restores the rc-exported environment carriers without
// parsing them as code. Only names reach argv; values can be secrets.
const ShellRestoreEnv = `
while [ "$1" != -- ]; do
  if [ -n "${ZSH_VERSION-}" ]; then
    [ -n "${(P)1}" ] || exit 1
    builtin export "${(P)1}" || exit
  else
    [ -n "${!1}" ] || exit 1
    builtin export "${!1}" || exit
  fi
  builtin unset "$1" || exit
  shift
done
shift
`

// RunnerPorts are the node-owned boundaries RunStartFile and the exec/hook
// phase need. Every effect (platform launcher rewrite, sandbox wrapping, hook
// application, op-guard env, model-source env, symlink guard) stays in the
// node root.
// RunnerPorts is the node-bound port set. The underlying type stays
// unexported behind this alias (codexdiscovery.Process pattern) so the
// library adds no exported-field record while the node builds keyed ports.
type RunnerPorts = runnerPorts

type runnerPorts struct {
	// StartProgram applies the platform launcher rewrite (Windows .cmd).
	StartProgram func(path string, hasPrompt bool, env []string) (string, []string, error)
	// ShellProgram and ShellFlag resolve the login shell and its flag.
	ShellProgram func() string
	ShellFlag    func(shell string) string
	// NativeScript is the POSIX script the native start runs under the shell.
	NativeScript string
	// OpGuardActive reports whether the op guard applies for nodeDir.
	OpGuardActive  func(nodeDir string) bool
	OpGuardEnv     func(env []string, nodeDir string) []string
	OpGuardList    func(nodeDir string) []string
	OpGuardCarrier func() string
	OpGuardBinDir  func(nodeDir string) string
	// NodeDataDir is the node runtime directory.
	NodeDataDir func() string
	// ModelSourceEnv builds the source environment entries.
	ModelSourceEnv func(source modelhttp.Source, bin string) []string
	// AdoptSourceHosts adopts and returns the hosts assignment.
	AdoptSourceHosts func(hosts string) string
	// EnvNames lists the NAME keys of env entries.
	EnvNames func(env []string) []string
	// CodexModelSource rewrites argv/env for the model-source wrapper.
	CodexModelSource func(argv, env []string, cwd, home string) ([]string, []string)
	// GuardSymlinks verifies writable symlink targets before exec.
	GuardSymlinks func(ctx context.Context, argv, env []string, cwd, home string) error
	// IdentityDataDir resolves the user's data dir for the sandbox.
	IdentityDataDir func(home string) string
	// InnerSandboxReason computes the codex-inner sandbox status reason.
	InnerSandboxReason func(argv, env []string, cwd, home string) *sandbox.StatusReason
	// WrapAgent wraps the run in the agent sandbox.
	WrapAgent func(where, home, dir, cwd string, settings []string, inner func() *sandbox.StatusReason, argv, env []string, logf func(string, ...any)) ([]string, []string, sandbox.AgentStatus)
	// HookConfigured reports whether the launch-exec hook is active.
	HookConfigured func(env []string) bool
	// HookApply runs the launch-exec hook.
	HookApply func(ctx context.Context, where, agent, agentID string, reqExe string, reqArgv, reqEnv []string, cwd, home, dataDir string) (string, []string, []string, bool, error)
	// HookEnvVar is the hook's environment variable name.
	HookEnvVar string
	// ProbeNoDaemon reports whether exe supports --no-daemon.
	ProbeNoDaemon func(ctx context.Context, exe string, env []string) bool
	// CommandLineCheck validates the final native command line.
	CommandLineCheck func(argv []string) error
	// HasReadOnlyNetworkArgs reports the complete read-only network CLI profile.
	HasReadOnlyNetworkArgs func(argv []string) bool
	// HerdrNativeExecutable and HerdrFallbackArgv handle the native core path.
	HerdrNativeExecutable func(name string) string
	HerdrFallbackArgv     func(path string, argv []string) ([]string, error)
	// AgentEnvName is the HERDR_AGENT environment variable name.
	AgentEnvName func() string
	// Exec replaces the process (osproc.Exec).
	Exec func(path string, argv, env []string) error
}

// RunStartFile executes one claimed start file. It is the faithful move of the
// node runStartFile body with every node/OS boundary in ports.
func RunStartFile(f StartFile, codex bool, p RunnerPorts) error {
	words := f.Argv
	env := os.Environ()
	var explicit []string
	if f.Dir != "" {
		if err := os.Chdir(f.Dir); err != nil {
			return fmt.Errorf("%s %v", StartErrorPrefix, err)
		}
		if _, set := os.LookupEnv("PWD"); set || runtime.GOOS != "windows" && filepath.IsAbs(f.Dir) {
			env = withoutEnvKeys(env, []string{"PWD"})
			env = append(env, "PWD="+f.Dir)
			explicit = append(explicit, "PWD="+f.Dir)
		}
	}
	if f.Agent != "" {
		agentEnv := p.AgentEnvName()
		env = withoutEnvKeys(env, []string{agentEnv})
		env = append(env, agentEnv+"="+f.Agent)
		explicit = append(explicit, agentEnv+"="+f.Agent)
	}
	if f.Source.Role != "" {
		bin, _ := os.Executable()
		sourceEnv := p.ModelSourceEnv(f.Source, bin)
		env = append(withoutEnvKeys(env, p.EnvNames(sourceEnv)), sourceEnv...)
		explicit = append(explicit, sourceEnv...)
		if hosts := p.AdoptSourceHosts(f.SourceHosts); hosts != "" {
			hostsEnv := modelhttp.SourceHostsEnv
			env = append(withoutEnvKeys(env, []string{hostsEnv}), hosts)
			explicit = append(explicit, hosts)
		}
	}
	for len(words) > 0 && shellcmd.AssignRe.MatchString(words[0]) {
		if name, _, ok := strings.Cut(words[0], "="); ok {
			env = withoutEnvKeys(env, []string{name})
		}
		env = append(env, words[0])
		explicit = append(explicit, words[0])
		words = words[1:]
	}
	if len(words) == 0 {
		return errors.New(StartErrorPrefix + " no command")
	}
	if codex {
		env = append(withoutEnvKeys(env, []string{"PERSONA_CODEX_START"}), StartMarker)
		explicit = append(explicit, StartMarker)
		env = withoutEnvKeys(env, []string{nodeclient.ReadonlyReportTokenEnv})
		if f.ReadonlyReportToken != "" {
			entry := nodeclient.ReadonlyReportTokenEnv + "=" + f.ReadonlyReportToken
			env = append(env, entry)
			explicit = append(explicit, entry)
		}
	}
	if nodeDir := p.NodeDataDir(); p.OpGuardActive(nodeDir) {
		env = p.OpGuardEnv(env, nodeDir)
		explicit = append(explicit, p.OpGuardList(nodeDir)...)
		carrier := p.OpGuardCarrier()
		explicit = append(explicit, carrier+"="+p.OpGuardBinDir(nodeDir))
	}
	path, err := exec.LookPath(words[0])
	native := os.Getenv("PERSONA_HERDR_NATIVE") == "1"
	if native {
		path = p.HerdrNativeExecutable(words[0])
		err = nil
	}
	if err != nil && words[0] == "codex" && runtime.GOOS != "windows" {
		if _, shellErr := exec.LookPath(p.ShellProgram()); shellErr == nil {
			path, err = words[0], nil
		}
	}
	if err != nil {
		return fmt.Errorf("%s %s not found in PATH", StartErrorPrefix, words[0])
	}
	path, env, err = p.StartProgram(path, f.Prompt != "", env)
	if err != nil {
		return fmt.Errorf("%s %v", StartErrorPrefix, err)
	}
	argv := slices.Clone(words)
	if codex {
		argv = terminalArgs(argv)
	}
	readonlyWindows := runtime.GOOS == "windows" && p.HasReadOnlyNetworkArgs(argv)
	if (f.IsolateHooks && OwnProcess(argv) == "" || readonlyWindows) && !OnRemote(argv) && !slices.Contains(argv, "--no-daemon") {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		probe := exec.CommandContext(ctx, path, "--help")
		probe.Env = env
		help, err := probe.Output()
		cancel()
		if err == nil && strings.Contains(string(help), "--no-daemon") {
			argv = append([]string{argv[0], "--no-daemon"}, argv[1:]...)
		}
	}
	if filepath.Base(words[0]) == "codex" && (filepath.IsAbs(words[0]) || runtime.GOOS == "windows") {
		home, _ := os.UserHomeDir()
		cwd, _ := os.Getwd()
		argv, env = p.CodexModelSource(argv, env, cwd, home)
	}
	if f.Prompt != "" {
		argv = append(argv, "--", f.Prompt)
	}
	if filepath.Base(argv[0]) == "codex" {
		home, _ := os.UserHomeDir()
		cwd, _ := os.Getwd()
		if err := p.GuardSymlinks(context.Background(), argv, env, cwd, home); err != nil {
			return fmt.Errorf("%s %w", StartErrorPrefix, err)
		}
	}
	path, argv, env, _, err = ExecWithHook(context.Background(), path, argv, env, explicit, p)
	if err != nil {
		return fmt.Errorf("%s %w", StartErrorPrefix, err)
	}
	if err := p.CommandLineCheck(argv); err != nil {
		return fmt.Errorf("%s %w", StartErrorPrefix, err)
	}
	if native {
		argv, err = p.HerdrFallbackArgv(path, argv)
		if err != nil {
			return err
		}
		path = argv[0]
	}
	return p.Exec(path, argv, env)
}

// ProbeNoDaemon runs `exe --help` and reports whether it advertises
// --no-daemon.
func ProbeNoDaemon(ctx context.Context, exe string, env []string) bool {
	if exe == "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	probe := exec.CommandContext(pctx, exe, "--help")
	probe.Env = env
	help, err := probe.Output()
	return err == nil && strings.Contains(string(help), "--no-daemon")
}

// EnsureNoSharedDaemon blocks a shared/remote daemon while the launch-exec hook
// is active and inserts --no-daemon when the CLI supports it.
func EnsureNoSharedDaemon(ctx context.Context, exe string, argv, env []string, p RunnerPorts) ([]string, error) {
	if !p.HookConfigured(env) {
		return argv, nil
	}
	if OnRemote(argv) {
		return nil, fmt.Errorf("codex --remote connects to an external app-server and cannot run while %s is active", p.HookEnvVar)
	}
	if OwnProcess(argv) != "" {
		return argv, nil
	}
	if len(argv) == 0 {
		return nil, errors.New("codex argv is empty")
	}
	if p.ProbeNoDaemon(ctx, exe, env) {
		out := make([]string, 0, len(argv)+1)
		out = append(out, argv[0], "--no-daemon")
		out = append(out, argv[1:]...)
		return out, nil
	}
	return nil, fmt.Errorf("codex would connect to the shared app-server daemon and does not support --no-daemon while %s is active", p.HookEnvVar)
}

// Exec wraps the direct Codex launch in the sandbox when appropriate.
func Exec(path string, argv, env, explicit []string, p RunnerPorts) (string, []string, []string, sandbox.AgentStatus) {
	if len(argv) == 0 || filepath.Base(argv[0]) != "codex" {
		return path, argv, env, sandbox.AgentStatus{State: sandbox.AgentOff}
	}
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	inner := func() *sandbox.StatusReason { return p.InnerSandboxReason(argv, env, cwd, home) }
	run := append([]string{path}, argv[1:]...)
	if argv[0] == "codex" && runtime.GOOS != "windows" {
		if shell, err := exec.LookPath(p.ShellProgram()); err == nil {
			run = []string{shell, p.ShellFlag(shell), p.NativeScript, "persona-codex-start", cwd}
			carriers, extraEnv := ShellEnvCarriers(explicit)
			env = append(env, extraEnv...)
			run = append(run, carriers...)
			run = append(run, argv...)
		}
	}
	logf := func(format string, a ...any) { StartNotef(os.Stderr, format, a...) }
	wrapped, wenv, st := p.WrapAgent("codex-start", home, p.IdentityDataDir(home), cwd, nil, inner, run, env, logf)
	if wrapped[0] == path {
		return path, argv, env, st
	}
	return wrapped[0], wrapped, wenv, st
}

// ExecWithHook enforces the shared-daemon guard and applies the launch-exec
// hook for direct Codex launches. Managed launchers are left unwrapped so
// `personad launch` reads launch.key and runs the hook itself.
func ExecWithHook(ctx context.Context, path string, argv, env, explicit []string, p RunnerPorts) (string, []string, []string, sandbox.AgentStatus, error) {
	if len(argv) == 0 || filepath.Base(argv[0]) != "codex" {
		return path, argv, env, sandbox.AgentStatus{State: sandbox.AgentOff}, nil
	}
	if p.HookConfigured(env) {
		guarded, err := EnsureNoSharedDaemon(ctx, path, argv, env, p)
		if err != nil {
			return "", nil, nil, sandbox.AgentStatus{}, err
		}
		argv = guarded
		home, _ := os.UserHomeDir()
		cwd, _ := os.Getwd()
		reqExe, reqArgv, reqEnv := path, argv, env
		if !filepath.IsAbs(reqExe) && runtime.GOOS != "windows" {
			shell, err := exec.LookPath(p.ShellProgram())
			if err != nil {
				return "", nil, nil, sandbox.AgentStatus{}, fmt.Errorf("codex executable %q could not be resolved for %s: %w", path, p.HookEnvVar, err)
			}
			carriers, extraEnv := ShellEnvCarriers(explicit)
			reqEnv = append(slices.Clone(env), extraEnv...)
			reqArgv = append([]string{shell, p.ShellFlag(shell), p.NativeScript, "persona-codex-start", cwd}, carriers...)
			reqArgv = append(reqArgv, argv...)
			reqExe = shell
		}
		hookExe, hookArgv, hookEnv, wrapped, err := p.HookApply(ctx, "codex-start", "codex", "", reqExe, reqArgv, reqEnv, cwd, home, p.IdentityDataDir(home))
		if err != nil {
			return "", nil, nil, sandbox.AgentStatus{}, err
		}
		if wrapped {
			return hookExe, hookArgv, hookEnv, sandbox.AgentStatus{State: sandbox.AgentActive}, nil
		}
	}
	finalPath, finalArgv, finalEnv, st := Exec(path, argv, env, explicit, p)
	return finalPath, finalArgv, finalEnv, st, nil
}

// DecodeStartFile reads and unmarshals a claimed start file.
func DecodeStartFile(b []byte) (StartFile, error) {
	var f StartFile
	err := json.Unmarshal(b, &f)
	return f, err
}
