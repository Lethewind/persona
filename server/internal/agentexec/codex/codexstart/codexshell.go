package codexstart

import "runtime"

// AssistantPathPrelude restores the managed command bin after shell startup
// files, which may replace PATH. It is a no-op for ordinary Agent sessions.
const AssistantPathPrelude = `if [[ -n "${PERSONA_ASSISTANT_BIN:-}" ]]; then
  export PATH="$PERSONA_ASSISTANT_BIN${PATH:+:$PATH}"
fi
`

// CodexShell runs the launcher with `codex` turned into `codex <its flags>
// <sub> <ours>`: the launcher's function sets what it sets (env, -c
// model_provider, -m ...) exactly as when it starts the TUI. Use alias-safe
// definitions and calls: zsh expands aliases while parsing the script.
func CodexShell(launcher, sub string) string {
	if runtime.GOOS == "windows" {
		if sub != "" {
			return PowerShellCodexPrelude + launcher + " " + sub
		}
		return PowerShellCodexPrelude + launcher
	}
	return AssistantPathPrelude + `__persona_args=("$@")
function __persona_codex {
  if [[ -n "${PERSONA_MODEL_SOURCE_BIN-}" && -n "${PERSONA_MODEL_SOURCE_HOSTS-}" ]]; then
    "${PERSONA_MODEL_SOURCE_BIN}" model-source codex "$@" ` + sub + ` "${__persona_args[@]}"
  else
    builtin command codex "$@" ` + sub + ` "${__persona_args[@]}"
  fi
}
if [[ -n "${ZSH_VERSION-}" ]] && (( $+functions[codex] )); then
  # Keep a user-defined codex() launcher intact while routing its final command through the app-server wrapper.
  # Copy it through the functions table: functions -c needs zsh 5.8, and a subscript never expands aliases.
  functions[__persona_user_codex]=$functions[codex]
  function codex { __persona_user_codex "$@"; }
else
  function codex { __persona_codex "$@"; }
fi
function command { if [[ "$1" == codex ]]; then shift; __persona_codex "$@"; else builtin command "$@"; fi; }
` + launcher
}

// PowerShellAssistantPathPrelude also applies to custom launchers that
// manage their own Codex command and model routing.
const PowerShellAssistantPathPrelude = `
if ($env:PERSONA_ASSISTANT_BIN) {
  $env:PATH = "$env:PERSONA_ASSISTANT_BIN;$env:PATH"
}
`

// PowerShellCodexPrelude routes a Codex launcher through the model-source
// binary on Windows, matching the POSIX wrapper above.
const PowerShellCodexPrelude = PowerShellAssistantPathPrelude + `if ($env:PERSONA_MODEL_SOURCE_BIN -and $env:PERSONA_MODEL_SOURCE_HOSTS) {
  $personaCodexCommand = Get-Command codex -ErrorAction SilentlyContinue
  if ($personaCodexCommand -and $personaCodexCommand.CommandType -eq 'Application') {
    function codex { & $env:PERSONA_MODEL_SOURCE_BIN model-source codex @args }
  }
  function codex.exe { & $env:PERSONA_MODEL_SOURCE_BIN model-source codex @args }
}
`
