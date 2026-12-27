# Bypass auto-allow (Claude Code, Antigravity CLI, Codex CLI & TRAE CLI)

> **Category: Public extension** — General-purpose extension using only public Persona extension APIs; credentials and user data stay strictly in installed settings and local extension data.

Claude Code (`bypassPermissions`), Google Antigravity CLI (`agy`, `toolPermission: "always-proceed"`), Codex CLI (`codex`, `bypassPermissions`) and TRAE CLI (`traex`, `bypassPermissions`) in bypass mode can still stop on some calls, such as a read outside the working directories or a command with a dynamic target, and an unattended agent waits there. On the computers you choose, this extension installs a local hook (`PermissionRequest` for Claude Code, `codex` and `traex`; `PreToolUse` for `agy`) that allows those calls for Bash (`run_command`/`exec_command`/`shell`), the read-only tools (`Read`/`read_file`/`view_file`, `Glob`/`find_by_name`, `Grep`/`grep_search`, `LS`/`list_dir`, `NotebookRead`) and subagents (`Agent`/`invoke_subagent`/`spawn_agent`), only in bypass sessions. For Claude Code, Persona assistant channel profiles are discovered and kept up to date automatically, alongside the default `~/.claude` and any additional configured directories. Commands that delete or overwrite data still ask, unless every target is in a temporary or work directory (`/tmp`, the session's working directories, `~/ag-work`, `~/wt`, Claude Code's worktrees) or the "Auto-allow deleting and overwriting too" setting is on. Version 0.2.34 keeps agy assistant writes working when ACP `additionalDirectories` add the current conversation's Persona supervision directory (in either supported layout under the agy directory) or an exact `~/.persona`/`~/.jarvis` `runtime-packages/persona-antigravity-runtime/<64 lowercase hex>` directory to `workspacePaths`; these extra roots do not replace the required assistant workspace or become writable themselves. Unrelated project workspaces and other sessions' directories still ask. Version 0.2.32 covers shell-parser confirmations, including zsh `${(P)k}` probes and statically resolved indirect scratch targets. Known root/home deletion targets, dynamic executables and evaluated zsh expansions still ask even with that setting on. Force pushes, permission changes, every other tool, and your own ask and deny rules always ask. Each allow is logged with the command cut and secrets masked. A separate setting, off by default, also allows `Write`/`write_file` and `Edit`/`edit_file` from Persona's main and supervisor conversations in Claude Code and agy into listed directories (`~/.jarvis/assistant`, `~/.persona/assistant`).

- [Extension guide: what triggers the prompts, what is allowed, limits](../../docs/extensions/agent-bypass-allow.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)

## Native harness support (0.3.0)

| Harness | Default hook file | Event | Required bypass mode | Directory setting |
| --- | --- | --- | --- | --- |
| Claude Code | `~/.claude/settings.json` | `PermissionRequest` | `bypassPermissions` (`--dangerously-skip-permissions`) | `config_dirs` |
| Antigravity CLI / `agy` | `~/.gemini/config/hooks.json` | `PreToolUse` | `always-proceed` | `agy_dirs` |
| Codex CLI / `codex` | `~/.codex/hooks.json` | `PermissionRequest` | `bypassPermissions` | `codex_dirs` |
| TRAE CLI / `traex` | `~/.trae/cli/hooks.json` | `PermissionRequest` | `bypassPermissions` | `traex_dirs` |

Codex and TRAE invoke `hook-bin` in the node program's private data directory. Review the new command on first migration. Subsequent package upgrades atomically switch the link to the tested binary. Other changes to the hook definition may require another review.

For explicit cleanup after stopping the node program, run the extension binary with `uninstall-hooks ~/.codex ~/.trae/cli`, substituting your configured directories. This removes both versioned and stable tagged entries while preserving other handlers in the same group.

`codex_dirs` defaults to `["~/.codex"]` and `traex_dirs` to `["~/.trae/cli"]`. Each accepts up to eight directory strings of 1–512 characters; `~` means that computer's home directory, and a configured list replaces the default. Each directory's `hooks.json` receives the hook. When left at their defaults, missing agy, Codex or TRAE directories are skipped automatically and silently; the extension does not create them. Missing custom directories are reported on the extension page.

Codex and TRAE share the `hooks.PermissionRequest` layout and approval response. Their hook requires stdin to report `permission_mode: "bypassPermissions"`; a missing or different mode leaves the request alone. `Bash`, `exec_command` and `shell` are normalized to the same command policy, taking the command from `command` or, if absent, `cmd`. The adapter also maps their read-only tools and `spawn_agent` to the existing policy. `assistant_writes` does not add Codex or TRAE write tools.

Installation, refresh and removal edit only this extension's tagged entries, preserving Persona's `codex-hook`, user hooks and unrelated settings, including other handlers in a shared matcher group. Start a new CLI session after installing or updating hooks. An approval hook can answer only requests the harness sends it: an earlier denial, sandbox restriction or human-only confirmation remains in force. In particular, Codex can mark a dangerous command `Forbidden` under `approval_policy=Never` before invoking approval hooks.

Stopping the node program removes the Claude and AGY entries. Codex and TRAE groups stay in `hooks.json` across every process exit: the SDK gives the node no stop reason, so a restart or upgrade cannot be told apart from switching the computer off, disabling or uninstalling the extension. The heartbeat is removed on exit, so a retained group fails closed and answers nothing until a healthy node reconciles; after disable or uninstall it therefore grants nothing, but the group remains until you delete this extension's tagged `PermissionRequest` group (whose command carries `--persona-extension=claude-bypass-allow`) from `hooks.json`. Removing a directory from `codex_dirs` or `traex_dirs` does remove that directory's group on the next reconciliation, and a failed hook self-test still removes every entry through the probe-failure path.

## Other agents without native hook support

These harnesses are not natively hooked by this extension. A pre-execution hook's `allow` can mean only "not blocked"; it does not necessarily approve a confirmation prompt. The extension also requires evidence of bypass mode before auto-allowing a request.

| Harness | Why it is not hooked | Recommended native configuration |
| --- | --- | --- |
| `grok` | No `PermissionRequest` event; `PreToolUse` allow means "not blocked" and does not auto-approve confirmation prompts | `--always-approve`, `--permission-mode bypassPermissions`, or `~/.grok/config.toml` |
| Gemini CLI / `gemini` | `BeforeTool` is a pre-execution intercept hook; allow means "not blocked", with no `PermissionRequest` approval protocol | `--yolo` or `approvalMode: "yolo"` |
| Cursor / `cursor` | `~/.cursor/hooks.json` `preToolUse` does not include `permission_mode: "bypassPermissions"` in stdin, so the extension cannot enforce its bypass-only safety invariant | Cursor native settings |
| OpenCode / `opencode` | No native local `PermissionRequest` hook | `opencode.json` permission rules or CLI flags |
| pi (`omp`) | No native local `PermissionRequest` hook | The CLI's native permission/approval flags |

## macOS packaging

`scripts/package.sh` uses Go 1.26.11 for the Darwin builds of this extension and ATS to support macOS 12 Monterey. Go 1.27 requires macOS 13 Ventura. These builds use `CGO_ENABLED=0`, so the Go toolchain determines the deployment target and writes an ad-hoc signature for arm64.

The node tests its executable with empty hook input before registering it, during heartbeat refreshes and when status is requested. A single failed probe, including a timeout, removes the tagged Claude Code, Antigravity, Codex and TRAE entries, stops the heartbeat, and shows a warning in status. The node keeps probing on each refresh and status request. The next successful probe clears the warning, restores the hooks, and resumes the heartbeat.
