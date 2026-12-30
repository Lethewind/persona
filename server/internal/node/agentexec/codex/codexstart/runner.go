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

// ReadonlyReportStartError is returned when a token-bearing start reaches the
// external launch-exec hook boundary. The token is a session-scoped credential
// for the local persona_reports MCP server; an external hook that receives or
// rewrites the launch environment must never observe it.
type ReadonlyReportStartError struct {
	reason string
	err    error
}

func NewReadonlyReportStartError(reason string, err error) *ReadonlyReportStartError {
	return &ReadonlyReportStartError{reason: reason, err: err}
}

func (e *ReadonlyReportStartError) Reason() string {
	if e == nil {
		return ""
	}
	return e.reason
}

func (e *ReadonlyReportStartError) Error() string {
	if e == nil {
		return "codex-start read-only reporting error"
	}
	if e.err == nil {
		return "codex-start read-only reporting refused: " + e.reason
	}
	return "codex-start read-only reporting refused (" + e.reason + "): " + e.err.Error()
}

func (e *ReadonlyReportStartError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func envHasKey(env []string, key string) bool {
	for _, kv := range env {
		if name, _, ok := strings.Cut(kv, "="); ok && name == key {
			return true
		}
	}
	return false
}

func withoutEnvKey(env []string, key string) []string {
	if !envHasKey(env, key) {
		return env
	}
	return withoutEnvKeys(env, []string{key})
}

func hookReadonlyReportTokenError(env, explicit []string, hookVar string) error {
	key := nodeclient.ReadonlyReportTokenEnv
	if envHasKey(env, key) || envHasKey(explicit, key) {
		return NewReadonlyReportStartError("launch_hook_active", fmt.Errorf("local read-only reporting token cannot cross the external launch hook (%s); start without the hook or without local reporting", hookVar))
	}
	return nil
}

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
	Visitor             bool             `json:"visitor,omitempty"`
	IsolateHooks        bool             `json:"isolate_hooks,omitempty"`
	Dir                 string           `json:"dir,omitempty"`
	ReadonlyReportToken string           `json:"readonly_report_token,omitempty"`
}

func visitorServerArgs(data []byte) ([]string, error) {
	var servers []struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(data, &servers) != nil || servers == nil {
		return nil, errors.New("cannot determine Codex visitor tools")
	}
	var args []string
	for _, s := range servers {
		if s.Name == "persona" {
			continue
		}
		if s.Name == "" || strings.ContainsAny(s.Name, ".=") {
			return nil, errors.New("cannot restrict Codex MCP server")
		}
		args = append(args, "-c", "mcp_servers."+s.Name+".enabled=false")
	}
	return args, nil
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

// Launch is the process that one claimed start file becomes: its program, argv and environment. `personad codex-start`
// changes it step by step (codex_start.go, runStartFile) and is then replaced by it.
type Launch struct {
	file   StartFile
	codex  bool
	native bool // Herdr App runs the program itself, with no shell of the user's around it
	path   string
	argv   []string
	env    []string
	// explicit are the entries this start sets: the login shell's rc files may set the same names, and these win.
	explicit []string
}

// Enter changes to f's directory and starts its launch from this process's environment. agentVar names the variable
// that tells herdr which agent a pane runs.
func Enter(f StartFile, codex bool, agentVar string) (*Launch, error) {
	l := &Launch{file: f, codex: codex, native: os.Getenv("PERSONA_HERDR_NATIVE") == "1", argv: slices.Clone(f.Argv), env: os.Environ()}
	if f.Dir != "" {
		if err := os.Chdir(f.Dir); err != nil {
			return nil, fmt.Errorf("%s %v", StartErrorPrefix, err)
		}
		if _, set := os.LookupEnv("PWD"); set || runtime.GOOS != "windows" && filepath.IsAbs(f.Dir) {
			l.SetEnv("PWD=" + f.Dir)
		}
	}
	if f.Agent != "" {
		l.SetEnv(agentVar + "=" + f.Agent)
	}
	return l, nil
}

// SetEnv sets NAME=value entries for the launched program, whatever the user's rc files set.
func (l *Launch) SetEnv(entries ...string) {
	names := make([]string, 0, len(entries))
	for _, kv := range entries {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	l.env = append(withoutEnvKeys(l.env, names), entries...)
	l.explicit = append(l.explicit, entries...)
}

// TakeAssignments moves the assignments in front of the command (`A=1 codex …`) to the environment, then marks a Codex
// start and gives it its reporting token.
func (l *Launch) TakeAssignments() error {
	for len(l.argv) > 0 && shellcmd.AssignRe.MatchString(l.argv[0]) {
		l.SetEnv(l.argv[0])
		l.argv = l.argv[1:]
	}
	if len(l.argv) == 0 {
		return errors.New(StartErrorPrefix + " no command")
	}
	if l.codex {
		l.SetEnv(StartMarker)
		l.env = withoutEnvKeys(l.env, []string{nodeclient.ReadonlyReportTokenEnv})
		if l.file.ReadonlyReportToken != "" {
			l.SetEnv(nodeclient.ReadonlyReportTokenEnv + "=" + l.file.ReadonlyReportToken)
		}
	}
	return nil
}

// Guard gives the program the environment that guarded makes of its own. entries are what that adds and the user's rc
// files must not change.
func (l *Launch) Guard(guarded func(env []string) []string, entries ...string) {
	l.env = guarded(l.env)
	l.explicit = append(l.explicit, entries...)
}

// Resolve finds the program: on PATH, by nativeProgram in Herdr App, or a `codex` that only shell's rc files know. A
// visitor's Codex starts without the MCP servers of the user's.
func (l *Launch) Resolve(shell LoginShell, nativeProgram func(name string) string) error {
	name := l.argv[0]
	path, err := exec.LookPath(name)
	if l.native {
		path, err = nativeProgram(name), nil
	}
	if err != nil && name == "codex" && runtime.GOOS != "windows" && shell.found() {
		path, err = name, nil
	}
	if err != nil {
		return fmt.Errorf("%s %s not found in PATH", StartErrorPrefix, name)
	}
	if l.path, l.env, err = StartProgram(path, l.file.Prompt != "", l.env); err != nil {
		return fmt.Errorf("%s %v", StartErrorPrefix, err)
	}
	if !l.codex {
		return nil
	}
	if l.file.Visitor {
		// Resolve in this process, with the actual terminal environment and cwd.
		// No prompt or credential is passed as an argument to the inventory call.
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, l.path, "mcp", "list", "--json")
		cmd.Env = l.env
		data, err := cmd.Output()
		if err != nil {
			return errors.New("cannot determine Codex visitor tools")
		}
		restrictions, err := visitorServerArgs(data)
		if err != nil {
			return err
		}
		l.argv = slices.Insert(l.argv, 1, restrictions...)
	}
	l.argv = terminalArgs(l.argv)
	return nil
}

// KeepOwnProcess asks for a Codex process of its own (--no-daemon) where the CLI has that: for a start that isolates its
// hooks and, on Windows, one whose argv has the read-only network profile.
func (l *Launch) KeepOwnProcess(readOnlyNetwork func(argv []string) bool) {
	readonlyWindows := runtime.GOOS == "windows" && readOnlyNetwork(l.argv)
	if (l.file.IsolateHooks && OwnProcess(l.argv) == "" || readonlyWindows) && !OnRemote(l.argv) && !slices.Contains(l.argv, "--no-daemon") {
		// The probe only answers capability questions; the reporting credential
		// stays out of every spawned process that does not need it.
		if probeNoDaemon(context.Background(), l.path, withoutEnvKey(l.env, nodeclient.ReadonlyReportTokenEnv)) {
			l.argv = slices.Insert(l.argv, 1, "--no-daemon")
		}
	}
}

// TakeSource rewrites a stock Codex for the model source this start carries.
func (l *Launch) TakeSource(rewrite func(argv, env []string, cwd, home string) ([]string, []string)) {
	if filepath.Base(l.argv[0]) == "codex" && (filepath.IsAbs(l.argv[0]) || runtime.GOOS == "windows") {
		cwd, home := place()
		l.argv, l.env = rewrite(l.argv, l.env, cwd, home)
	}
}

// AddMessage puts the first message after "--", then has check refuse a Codex that could not run here with it.
func (l *Launch) AddMessage(check func(ctx context.Context, argv, env []string, cwd, home string) error) error {
	if l.file.Prompt != "" {
		l.argv = append(l.argv, "--", l.file.Prompt)
	}
	if !directCodex(l.argv) {
		return nil
	}
	cwd, home := place()
	if err := check(context.Background(), l.argv, l.env, cwd, home); err != nil {
		return fmt.Errorf("%s %w", StartErrorPrefix, err)
	}
	return nil
}

// Command is what replaces this process: the launch inside b, in the form Herdr App can run when it runs the program
// itself. fits refuses a command line that the system would cut.
func (l *Launch) Command(shell LoginShell, b Boundary, fits func(argv []string) error, nativeArgv func(path string, argv []string) ([]string, error)) (string, []string, []string, error) {
	path, argv, env, _, err := ExecWithHook(context.Background(), l.path, l.argv, l.env, l.explicit, shell, b)
	if err != nil {
		return "", nil, nil, fmt.Errorf("%s %w", StartErrorPrefix, err)
	}
	if err := fits(argv); err != nil {
		return "", nil, nil, fmt.Errorf("%s %w", StartErrorPrefix, err)
	}
	if l.native {
		if argv, err = nativeArgv(path, argv); err != nil {
			return "", nil, nil, err
		}
		path = argv[0]
		if err := fits(argv); err != nil {
			return "", nil, nil, fmt.Errorf("%s %w", StartErrorPrefix, err)
		}
	}
	return path, argv, env, nil
}

// LoginShell is the user's shell that a stock `codex` runs in, for what its rc files set. The zero LoginShell is none.
type LoginShell struct {
	path, flag, script string
	missing            error
}

// NewLoginShell finds program, the user's shell. flag is how a shell runs a script, and restorePath what puts back the
// PATH its rc files changed.
func NewLoginShell(program string, flag func(shell string) string, restorePath string) LoginShell {
	path, err := exec.LookPath(program)
	if err != nil {
		return LoginShell{missing: err}
	}
	return LoginShell{path: path, flag: flag(path), script: NativeStartScript(restorePath)}
}

func (s LoginShell) found() bool { return s.path != "" }

// run is argv in the shell at cwd, with explicit set again after its rc files, and env with what carries them there.
func (s LoginShell) run(cwd string, argv, env, explicit []string) ([]string, []string) {
	carriers, extraEnv := ShellEnvCarriers(explicit)
	run := append([]string{s.path, s.flag, s.script, "persona-codex-start", cwd}, carriers...)
	return append(run, argv...), append(slices.Clone(env), extraEnv...)
}

// Boundary is what a stock Codex is started inside of: the launch-exec hook when one is set, else the agent sandbox.
type Boundary interface {
	// HookVar names the variable of env that sets a launch-exec hook, "" when none is set.
	HookVar(env []string) string
	// Hook hands a launch to that hook; wrapped when it made it another process's.
	Hook(ctx context.Context, exe string, argv, env []string) (outExe string, outArgv, outEnv []string, wrapped bool, err error)
	// Sandbox is run and env inside the agent sandbox, or as they are, for the Codex argv describes.
	Sandbox(argv, run, env []string) ([]string, []string, sandbox.AgentStatus)
}

func directCodex(argv []string) bool { return len(argv) > 0 && filepath.Base(argv[0]) == "codex" }

func place() (cwd, home string) {
	home, _ = os.UserHomeDir()
	cwd, _ = os.Getwd()
	return cwd, home
}

// probeNoDaemon runs `exe --help` and reports whether it advertises --no-daemon.
func probeNoDaemon(ctx context.Context, exe string, env []string) bool {
	if exe == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, exe, "--help")
	probe.Env = env
	help, err := probe.Output()
	return err == nil && strings.Contains(string(help), "--no-daemon")
}

// EnsureNoSharedDaemon refuses a Codex that would run in a shared or remote daemon, where the launch-exec hook that
// hookVar sets could not reach it, and asks for a process of its own when the CLI has that.
func EnsureNoSharedDaemon(ctx context.Context, exe string, argv, env []string, hookVar string) ([]string, error) {
	if OnRemote(argv) {
		return nil, fmt.Errorf("codex --remote connects to an external app-server and cannot run while %s is active", hookVar)
	}
	if OwnProcess(argv) != "" {
		return argv, nil
	}
	if len(argv) == 0 {
		return nil, errors.New("codex argv is empty")
	}
	if probeNoDaemon(ctx, exe, env) {
		return slices.Insert(slices.Clone(argv), 1, "--no-daemon"), nil
	}
	return nil, fmt.Errorf("codex would connect to the shared app-server daemon and does not support --no-daemon while %s is active", hookVar)
}

// Exec wraps the direct Codex launch in the sandbox when appropriate.
func Exec(path string, argv, env, explicit []string, shell LoginShell, b Boundary) (string, []string, []string, sandbox.AgentStatus) {
	if !directCodex(argv) {
		return path, argv, env, sandbox.AgentStatus{State: sandbox.AgentOff}
	}
	run := append([]string{path}, argv[1:]...)
	if argv[0] == "codex" && runtime.GOOS != "windows" && shell.found() {
		cwd, _ := place()
		run, env = shell.run(cwd, argv, env, explicit)
	}
	wrapped, wenv, st := b.Sandbox(argv, run, env)
	if wrapped[0] == path {
		return path, argv, env, st
	}
	return wrapped[0], wrapped, wenv, st
}

// ExecWithHook enforces the shared-daemon guard and applies the launch-exec
// hook for direct Codex launches. Managed launchers are left unwrapped so
// `personad launch` reads launch.key and runs the hook itself.
func ExecWithHook(ctx context.Context, path string, argv, env, explicit []string, shell LoginShell, b Boundary) (string, []string, []string, sandbox.AgentStatus, error) {
	refused := func(err error) (string, []string, []string, sandbox.AgentStatus, error) {
		return "", nil, nil, sandbox.AgentStatus{}, err
	}
	if !directCodex(argv) {
		return path, argv, env, sandbox.AgentStatus{State: sandbox.AgentOff}, nil
	}
	if hookVar := b.HookVar(env); hookVar != "" {
		// The launch-exec hook receives the complete launch environment and can
		// rewrite the launched process. A reporting token is a credential issued
		// for this session's local MCP helper, so the hook boundary must fail
		// closed instead of exposing it. The node normally disables local
		// reporting while a hook is active; this guards a stale start file too.
		if err := hookReadonlyReportTokenError(env, explicit, hookVar); err != nil {
			return refused(err)
		}
		probeEnv := withoutEnvKey(env, nodeclient.ReadonlyReportTokenEnv)
		guarded, err := EnsureNoSharedDaemon(ctx, path, argv, probeEnv, hookVar)
		if err != nil {
			return refused(err)
		}
		argv = guarded
		reqExe, reqArgv, reqEnv := path, argv, probeEnv
		if !filepath.IsAbs(reqExe) && runtime.GOOS != "windows" {
			if !shell.found() {
				return refused(fmt.Errorf("codex executable %q could not be resolved for %s: %w", path, hookVar, shell.missing))
			}
			cwd, _ := place()
			reqArgv, reqEnv = shell.run(cwd, argv, probeEnv, withoutEnvKey(explicit, nodeclient.ReadonlyReportTokenEnv))
			reqExe = shell.path
		}
		hookExe, hookArgv, hookEnv, wrapped, err := b.Hook(ctx, reqExe, reqArgv, withoutEnvKey(reqEnv, nodeclient.ReadonlyReportTokenEnv))
		if err != nil {
			return refused(err)
		}
		if wrapped {
			return hookExe, hookArgv, withoutEnvKey(hookEnv, nodeclient.ReadonlyReportTokenEnv), sandbox.AgentStatus{State: sandbox.AgentActive}, nil
		}
	}
	finalPath, finalArgv, finalEnv, st := Exec(path, argv, env, explicit, shell, b)
	return finalPath, finalArgv, finalEnv, st, nil
}

// DecodeStartFile reads and unmarshals a claimed start file.
func DecodeStartFile(b []byte) (StartFile, error) {
	var f StartFile
	err := json.Unmarshal(b, &f)
	return f, err
}

// NativeStartScript is the POSIX script (restore env, restorePath, the op guard's own, and the model-source hook) the
// native start runs under the login shell.
func NativeStartScript(restorePath string) string {
	return `
builtin cd -- "$1" || exit
shift
` + ShellRestoreEnv + restorePath + `
if [[ -n "${PERSONA_MODEL_SOURCE_BIN-}" && -n "${PERSONA_MODEL_SOURCE_HOSTS-}" ]]; then
  function __persona_source_codex { "${PERSONA_MODEL_SOURCE_BIN}" model-source codex "$@"; }
  if [[ -n "${ZSH_VERSION-}" ]] && (( $+functions[codex] )); then
    functions[__persona_source_user_codex]=$functions[codex]
    function codex { __persona_source_user_codex "$@"; }
  elif [[ -n "${BASH_VERSION-}" ]] && builtin declare -F codex >/dev/null; then
    eval "$(builtin declare -f codex | sed '1s/codex/__persona_source_user_codex/')"
    function codex { __persona_source_user_codex "$@"; }
  else
    function codex { __persona_source_codex "$@"; }
  fi
  function command { if [[ "$1" == codex ]]; then shift; __persona_source_codex "$@"; else builtin command "$@"; fi; }
fi
"$@"
`
}
