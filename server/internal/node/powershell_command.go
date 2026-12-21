package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/herdr"
)

// localShellQuote quotes a value for this node's login shell. POSIX quoting stays
// available separately for scripts that explicitly target a POSIX shell.
func localShellQuote(value string) string {
	if runtime.GOOS == "windows" {
		return powerShellQuote(value)
	}
	return shellQuote(value)
}

func localShellArgs(args []string) string {
	var out strings.Builder
	for _, arg := range args {
		out.WriteByte(' ')
		out.WriteString(localShellQuote(arg))
	}
	return out.String()
}

// shellCLICommand keeps native argument values in literal strings instead of
// handing PowerShell POSIX positional parameters or environment assignments.
func shellCLICommand(ctx context.Context, shell, command string, args []string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, shell, "-NoLogo", "-NonInteractive", "-Command", powerShellProcessScript(command+localShellArgs(args)))
	}
	return exec.CommandContext(ctx, shell, append([]string{shellFlag(shell), command + ` "$@"`, "persona"}, args...)...)
}

func powerShellProcessScript(command string) string {
	return "$ErrorActionPreference = 'Stop'; $global:LASTEXITCODE = 0; try { " + powerShellRestoreManagedEnv + command +
		"; exit $LASTEXITCODE } catch { [Console]::Error.WriteLine($_.ToString()); exit 1 }"
}

const powerShellRestoreManagedEnv = `if ($env:PERSONA_PWSH_RESTORE_ENV) { $personaRestore = $env:PERSONA_PWSH_RESTORE_ENV | ConvertFrom-Json -AsHashtable; foreach ($personaKey in $personaRestore.Keys) { [Environment]::SetEnvironmentVariable($personaKey, $personaRestore[$personaKey], 'Process') }; Remove-Item Env:PERSONA_PWSH_RESTORE_ENV }; `

func powerShellManagedEnvironment(assignments []string) string {
	values := map[string]string{}
	for _, assignment := range assignments {
		key, value, ok := strings.Cut(assignment, "=")
		if ok {
			values[key] = value
		}
	}
	data, _ := json.Marshal(values)
	return "PERSONA_PWSH_RESTORE_ENV=" + string(data)
}

func powerShellStartScript(path, command, prelude string) string {
	names := append(agentUnsetNames(), "PERSONA_HOME", "PERSONA_AGENT", "HERDR_AGENT", "CLAUDE_CONFIG_DIR")
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = powerShellQuote(name)
	}
	return "$ErrorActionPreference = 'Stop'\nRemove-Item -LiteralPath " + powerShellQuote(path) + " -Force\n" +
		"$personaSavedEnvironment = @{}; foreach ($personaKey in @(" + strings.Join(quoted, ",") + ")) { $personaSavedEnvironment[$personaKey] = [Environment]::GetEnvironmentVariable($personaKey) }\n" +
		"$global:LASTEXITCODE = 0\ntry {\n" + prelude + command +
		"\n} catch { [Console]::Error.WriteLine($_.ToString()); if ($_.Exception -is [System.Management.Automation.CommandNotFoundException]) { [Console]::Error.WriteLine('pwsh: ' + $_.TargetObject + ': command not found') }; $global:LASTEXITCODE = 1 } finally {\n" +
		"foreach ($personaKey in $personaSavedEnvironment.Keys) { [Environment]::SetEnvironmentVariable($personaKey, $personaSavedEnvironment[$personaKey], 'Process') }\n" +
		"[Console]::Out.WriteLine(" + powerShellQuote("__PERSONA_START_EXIT__:"+filepath.Base(path)+":") + " + $LASTEXITCODE)\n}\n"
}

func powerShellCodexCommand(command string, args []string, routeCodex bool) string {
	prelude := codexstart.PowerShellAssistantPathPrelude
	if routeCodex {
		prelude = codexstart.PowerShellCodexPrelude
	}
	return prelude + command + localShellArgs(args)
}

func localEnvironment(name, value, command string) string {
	if runtime.GOOS == "windows" {
		return "[Environment]::SetEnvironmentVariable(" + powerShellQuote(name) + ", " + powerShellQuote(value) + ", 'Process'); " + command
	}
	return name + "=" + shellQuote(value) + " " + command
}

func localUnset(name, command string) string {
	if runtime.GOOS == "windows" {
		return "[Environment]::SetEnvironmentVariable(" + powerShellQuote(name) + ", $null, 'Process'); " + command
	}
	return "unset " + name + "; " + command
}

func localDirectoryCommand(dir, command string) string {
	if runtime.GOOS == "windows" {
		return "Set-Location -LiteralPath " + powerShellQuote(dir) + "; " + command
	}
	return "cd " + scriptPath(dir) + " && " + command
}

func localCommandPath(command string) string {
	if runtime.GOOS == "windows" {
		return "(Get-Command -Name " + powerShellQuote(command) + " -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source"
	}
	return "command -v " + shellQuote(command)
}

func localInvocation(program string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		return "& " + powerShellQuote(program)
	}
	return q(program)
}

func localCallableCommand(command string) string {
	if runtime.GOOS == "windows" {
		return "Get-Command -Name " + powerShellQuote(command) + " -ErrorAction Stop | Out-Null"
	}
	return "command -v " + shellQuote(command) + " >/dev/null"
}

func powerShellAgyFileSignIn(dataDir, command string) string {
	if !agy.KeepsFileSignIn(nil, dataDir) {
		return command
	}
	return "if (-not (Test-Path Env:" + agy.FileSignInEnv + ")) { $env:" + agy.FileSignInEnv + " = '1' }; " + command
}

func localEnvironmentRead(name, marker string) string {
	if runtime.GOOS == "windows" {
		return "[Console]::Out.WriteLine(" + powerShellQuote(marker) + " + [Environment]::GetEnvironmentVariable(" + powerShellQuote(name) + "))"
	}
	return "printf '%s\\n' " + shellQuote(marker) + "\"$" + name + "\" </dev/null"
}

func localClaudeCommand() string {
	if runtime.GOOS == "windows" {
		return "& (Get-Command claude -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source"
	}
	return "command claude"
}

func localClaudeVersionCommand() string { return localClaudeCommand() + " --version" }

var windowsClassicReload = func(ctx context.Context, client *herdr.Client) error { return client.ReloadConfig(ctx) }

func windowsClassicTerminalGuard(ctx context.Context, client *herdr.Client) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	configured := herdr.TerminalDefaultShell(home)
	if !filepath.IsAbs(configured) || windowsShellName(configured) != "pwsh" {
		return fmt.Errorf("configure Herdr [terminal].default_shell with an absolute PowerShell 7 pwsh.exe path before opening a Windows terminal")
	}
	_, err = checkedClassicPowerShell(configured)
	if err != nil {
		return err
	}
	if err := windowsClassicReload(ctx, client); err != nil {
		return fmt.Errorf("apply Herdr's PowerShell 7 terminal configuration before creating a pane: %w", err)
	}
	return nil
}

func claudeHomeStartDirectory(goos, agent, cwd, home, assistant string) string {
	if goos != "windows" || agent != "claude" || home == "" || assistant == "" {
		return cwd
	}
	cwdAbs, cwdErr := filepath.Abs(cwd)
	homeAbs, homeErr := filepath.Abs(home)
	if cwdErr == nil && homeErr == nil && strings.EqualFold(filepath.Clean(cwdAbs), filepath.Clean(homeAbs)) {
		return assistant
	}
	return cwd
}

// The frame and separators match launcherScript so the existing discovery parser
// can retain one result format across platforms. PowerShell profiles define the
// Windows launchers; POSIX rc files are never loaded here.
const powerShellLauncherScript = `
[Console]::Out.Write([char]1 + 'persona-launchers-begin' + [char]1)
if (Get-Command _claude_launchers -ErrorAction SilentlyContinue) { _claude_launchers }
[Console]::Out.Write([char]29)
Get-Alias | ForEach-Object { [Console]::Out.Write($_.Name + [char]31 + $_.Definition + [char]31 + [char]30) }
foreach ($personaName in @('codex','traex','omp','pi','cursor-agent','agy')) {
  [Console]::Out.Write([char]29)
  $personaCommand = Get-Command -Name $personaName -ErrorAction SilentlyContinue | Select-Object -First 1
  if ($personaCommand) { [Console]::Out.WriteLine($personaCommand.Source) }
}
[Console]::Out.Write([char]29)
Get-Command -CommandType Function,Alias | ForEach-Object { [Console]::Out.WriteLine($_.Name) }
[Console]::Out.Write([char]29)
[Console]::Out.Write($env:PATH)
[Console]::Out.Write([char]29)
$personaClaude = Get-Command claude -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if ($personaClaude) { [Console]::Out.Write($personaClaude.Source) }
[Console]::Out.Write([char]1 + 'persona-launchers-end' + [char]1)
`

const powerShellProbeEnvironment = `
function __persona_env {
  Get-ChildItem Env: | ForEach-Object { [Console]::Out.Write($_.Name + '=' + $_.Value + [char]0) }
}
[Console]::Out.Write("` + "`n" + `__PERSONA_LAUNCHER_PROBE__ base "); __persona_env; [Console]::Out.WriteLine()
`

// powerShellProbeScript is probeScript for PowerShell. The stubs are defined before the lookup, as in the zsh/bash
// script: a function takes precedence over an application of the same name, so `claude` itself (an npm shim on PATH)
// resolves to its stub and reports agent claude, where looking it up first would find the shim, report it as a file and
// fail to read it as a wrapper script.
func powerShellProbeScript(name string, args []string) string {
	return powerShellProbeEnvironment + `
function __persona_report($agent, $argv) {
  [Console]::Out.WriteLine('__PERSONA_LAUNCHER_PROBE__ agent ' + $agent)
  foreach ($arg in $argv) { [Console]::Out.WriteLine('__PERSONA_LAUNCHER_PROBE__ arg ' + $arg) }
  [Console]::Out.Write('__PERSONA_LAUNCHER_PROBE__ env '); __persona_env; [Console]::Out.WriteLine()
}
function claude { __persona_report 'claude' $args }
function codex { __persona_report 'codex' $args }
function traex { __persona_report 'traex' $args }
function agy { __persona_report 'agy' $args }
function omp { __persona_report 'omp' $args }
$personaTarget = Get-Command -Name ` + powerShellQuote(name) + ` -ErrorAction Stop
if ($personaTarget.CommandType -in @('Application','ExternalScript')) {
  [Console]::Out.WriteLine('__PERSONA_LAUNCHER_PROBE__ file ' + $personaTarget.Source)
} else {
  & ` + powerShellQuote(name) + localShellArgs(args) + "\n}"
}
