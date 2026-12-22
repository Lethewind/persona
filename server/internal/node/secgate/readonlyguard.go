// Package secgate is the node security-gate domain: the fail-closed pre-execution
// read-only tool classifier and the plan-then permission-mode validation, together
// with the handed-over-secret redaction engine that hides values in node output.
//
// The Node root keeps the *Node-coupled staging and send-path wiring and thin entry
// points; the pure classification and redaction logic lives here.
//
//persona:layer library
package secgate

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/shellread"
)

const (
	// ToolMatcher registers the built-ins that ordinary Persona hooks intercept on PreToolUse.
	ToolMatcher = "PowerShell|Write|Edit|MultiEdit|NotebookEdit|ExitPlanMode"
	// DispatchMatcher routes every tool call on an enforced read-only dispatch through PreToolUse
	// so built-ins, third-party MCPs, and future tools enforce default-deny before execution.
	DispatchMatcher = "*"
	// ReadonlyPluginName is the Claude Code plugin name for the read-only dispatch PreToolUse hook.
	ReadonlyPluginName = "persona-readonly-hooks"
)

// IsAllowedReadonlyBuiltin reports whether toolName is a known non-mutating Claude Code built-in
// that a readonly dispatch may run without command inspection.
// Tools omitted here — including delegating tools (Skill, Task, Agent), local task-state tools
// (TodoWrite, TaskCreate, TaskUpdate, TaskList, TaskGet), and background output readers (TaskOutput) —
// are denied by default-deny.
func IsAllowedReadonlyBuiltin(toolName string) bool {
	switch toolName {
	case "Read", "Grep", "Glob", "LS", "NotebookRead", "WebFetch", "WebSearch", "ToolSearch", "AskUserQuestion":
		return true
	}
	return false
}

// IsPersonaMCPTool reports whether toolName belongs to Persona's exact MCP server namespace
// (`mcp__<server>__<tool>`). If mcpServerName is supplied by the hook, it must match that exact
// Persona server name as well.
func IsPersonaMCPTool(toolName, mcpServerName string) bool {
	rest, ok := strings.CutPrefix(toolName, "mcp__")
	if !ok {
		return false
	}
	server, tool, ok := strings.Cut(rest, "__")
	if !ok || tool == "" || strings.Contains(tool, "__") || !compat.IsMCPServer(server) {
		return false
	}
	return mcpServerName == "" || (mcpServerName == server && compat.IsMCPServer(mcpServerName))
}

// AllowsWithoutState reports whether toolName is permitted on a readonly dispatch in PreToolUse
// without command inspection (known read-only built-ins and Persona's own MCP tools, where
// non-pre-allowed tools still require PermissionRequest / hub approval in default mode).
func AllowsWithoutState(toolName, mcpServerName string) bool {
	return IsAllowedReadonlyBuiltin(toolName) || IsPersonaMCPTool(toolName, mcpServerName)
}

// ShouldDeny reports whether a tool call must be refused before execution on a readonly dispatch.
// Only known read-only built-ins, Persona's own MCP tools, and provably read-only Bash inspection pass.
func ShouldDeny(toolName string, toolInput json.RawMessage, cwd string, stateDirs ...string) bool {
	return !Evaluate(toolName, toolInput, cwd, nil, stateDirs...).Allowed
}

func Evaluate(toolName string, toolInput json.RawMessage, cwd string, external readonlycmd.ExternalClassifier, stateDirs ...string) readonlycmd.Verdict {
	return EvaluateWithServer(toolName, "", toolInput, cwd, external, stateDirs...)
}

func EvaluateWithServer(toolName, mcpServerName string, toolInput json.RawMessage, cwd string, external readonlycmd.ExternalClassifier, stateDirs ...string) readonlycmd.Verdict {
	switch toolName {
	case "Bash":
		return readonlycmd.EvaluateForDispatch(toolInput, cwd, external, stateDirs...)
	case "PowerShell", "Write", "Edit", "MultiEdit", "NotebookEdit", "ExitPlanMode":
		return readonlycmd.Verdict{Code: "write_denied", Subject: toolName}
	case "EnterPlanMode":
		return readonlycmd.Verdict{Code: "deny_plan_mode", Subject: toolName}
	}
	if AllowsWithoutState(toolName, mcpServerName) {
		return readonlycmd.Verdict{Allowed: true}
	}
	return readonlycmd.Verdict{Code: "deny_tool_not_readonly", Subject: cmp.Or(toolName, "unknown")}
}

// EvaluateWithOSSandbox evaluates a tool call on a read-only dispatch that is already protected
// by an OS-level read-only filesystem sandbox (Landlock / Seatbelt / Agy readonly_sandbox).
// Explicit write built-ins stay denied, and Bash enforces credential path isolation and raw
// personad JSON-RPC bypass refusal without stacking the static command allowlist on top.
func EvaluateWithOSSandbox(toolName, mcpServerName string, toolInput json.RawMessage, cwd string, stateDirs ...string) readonlycmd.Verdict {
	switch toolName {
	case "Bash":
		return readonlycmd.EvaluateOSSandboxBash(toolInput, cwd, stateDirs...)
	case "PowerShell", "Write", "Edit", "MultiEdit", "NotebookEdit", "ExitPlanMode":
		return readonlycmd.Verdict{Code: "write_denied", Subject: toolName}
	case "EnterPlanMode":
		return readonlycmd.Verdict{Code: "deny_plan_mode", Subject: toolName}
	}
	if AllowsWithoutState(toolName, mcpServerName) {
		return readonlycmd.Verdict{Allowed: true}
	}
	return readonlycmd.Verdict{Code: "deny_tool_not_readonly", Subject: cmp.Or(toolName, "unknown")}
}

// ResolveDispatchReadonly decides whether a PreToolUse hook must be enforced as a read-only
// dispatch. Requests carrying the read-only marker always enforce (even if hub state has not
// loaded); ordinary sessions without the marker check loaded state and never fail closed on state
// unavailability.
func ResolveDispatchReadonly(event, sid, tool, mcpServerName string, reportOnly, reqReadonly bool, lookup func() (cwd string, readonly, found bool), await func() error) (cwd string, enforce bool) {
	if event != "PreToolUse" || reportOnly {
		return "", false
	}
	var ro, ok bool
	if sid != "" {
		cwd, ro, ok = lookup()
	}
	if reqReadonly {
		if !ok && await != nil && await() == nil && sid != "" {
			cwd, _, _ = lookup()
		}
		return cwd, true
	}
	if !ok && !AllowsWithoutState(tool, mcpServerName) && await != nil && await() == nil && sid != "" {
		cwd, ro, ok = lookup()
	}
	if !ok || !ro {
		return "", false
	}
	return cwd, true
}

// EvaluateDispatchReadonly combines state resolution and tool evaluation for a PreToolUse hook.
func EvaluateDispatchReadonly(event, sid, tool, mcpServerName string, input json.RawMessage, cwd string, reportOnly, reqReadonly bool,
	lookup func() (stCwd string, readonly, found bool), await func() error,
	external readonlycmd.ExternalClassifier, stateDirs ...string) (verdict readonlycmd.Verdict, enforced bool) {
	stCwd, enforce := ResolveDispatchReadonly(event, sid, tool, mcpServerName, reportOnly, reqReadonly, lookup, await)
	if !enforce {
		return readonlycmd.Verdict{Allowed: true}, false
	}
	return EvaluateWithServer(tool, mcpServerName, input, cmp.Or(cwd, stCwd), external, stateDirs...), true
}

// ClaudeStartMode returns the Claude CLI permission mode for a start or restore.
// Enforced read-only dispatches must not launch Claude in plan mode (which requires writing a plan
// file and calling ExitPlanMode) or bypassPermissions (which drops Claude's PermissionRequest second
// gate). Launching in default (ask) mode avoids plan mode while keeping both PreToolUse readonlyguard
// and PermissionRequest / hub capability rules active.
func ClaudeStartMode(mode string, enforceReadonly bool) string {
	if enforceReadonly {
		return proto.ModeDefault
	}
	return mode
}

// StoredClaudeMode returns the AppMode persisted in session state: enforced read-only Claude
// dispatches keep "plan" in state so rolling back to an older node restores plan mode.
func StoredClaudeMode(mode string, enforceReadonly bool) string {
	if enforceReadonly {
		return proto.ModePlan
	}
	return mode
}

// ResolveClaudeStart computes the CLI launch mode, persisted AppMode, post-approval plan mode,
// herdr resume mode, explicit-mode flag, and bypass-confirmation flag for a Claude terminal start.
func ResolveClaudeStart(mode, planThen string, enforceReadonly, fresh bool, defaultMode func() string, allowed []string) (effective, storedMode, then, resumeMode string, explicit, acceptBypass bool) {
	effective = mode
	if fresh && effective == "" && defaultMode != nil {
		effective = defaultMode()
	}
	effective = ClaudeStartMode(effective, enforceReadonly)
	storedMode = StoredClaudeMode(effective, enforceReadonly)
	then = PlanThenOf(effective, planThen, allowed)
	acceptBypass = effective == proto.ModeBypass || then == proto.ModeBypass
	if mode != "" || enforceReadonly {
		explicit, resumeMode = true, effective
	}
	return effective, storedMode, then, resumeMode, explicit, acceptBypass
}

// BackfillClaudeMode returns the permission mode to restore into a Claude pane's resume command
// after a node restart, translating enforced read-only sessions to default mode while preserving
// rollback-safe "plan" in persisted state.
func BackfillClaudeMode(appMode string, explicit, readonly, valid bool) string {
	if !explicit && !readonly || appMode != "" && !valid {
		return ""
	}
	return ClaudeStartMode(appMode, readonly)
}

// SourceClaudeMode clamps a live Claude session's attested mode to plan whenever the node enforces
// DispatchReadonly, so the session never attests writable or bypass authority.
func SourceClaudeMode(readonly bool, liveMode func() string) string {
	if readonly {
		return proto.ModePlan
	}
	return liveMode()
}

// ClaudeNodeHook builds one Claude Code command hook entry (native argv on Windows, shell command on POSIX).
func ClaudeNodeHook(goos, bin, dir, command, homeFlag string, timeout int) map[string]any {
	h := map[string]any{"type": "command", "command": command, "timeout": timeout}
	if goos == "windows" {
		args := []string{"hook"}
		if dir != "" {
			args = append(args, homeFlag, dir)
		}
		h["command"], h["args"] = bin, args
	}
	return h
}

// HookSettingsForOS builds the ordinary Persona Claude Code hooks settings map for a given OS.
func HookSettingsForOS(goos, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher, powerShellEnv string) map[string]any {
	hook := func(timeout int) map[string]any { return ClaudeNodeHook(goos, bin, dir, cmd, homeFlag, timeout) }
	blocking := func(matcher string) map[string]any {
		return map[string]any{"matcher": matcher, "hooks": []any{hook(86400)}}
	}
	notify := map[string]any{"hooks": []any{hook(10)}}
	permission := hook(86400)
	if args, ok := permission["args"].([]string); ok {
		permission["args"] = append(args, resultContextFlag)
	} else {
		permission["command"] = cmd + " " + resultContextFlag
	}
	pre := []any{blocking("AskUserQuestion"), blocking("Bash"), blocking(ToolMatcher)}
	if goos == "darwin" {
		h := hook(60)
		h["command"] = cmd
		pre = append(pre, map[string]any{"matcher": cuaMatcher, "hooks": []any{h}})
	}
	settings := map[string]any{"hooks": map[string]any{
		"PreToolUse":         pre,
		"PostToolUse":        []any{notify},
		"PostToolUseFailure": []any{notify},
		"PermissionRequest":  []any{map[string]any{"matcher": "*", "hooks": []any{permission}}},
		"Elicitation":        []any{blocking("*")},
		"Notification":       []any{notify},
		"Stop":               []any{notify},
		"SubagentStop":       []any{notify},
		"UserPromptSubmit":   []any{notify},
		"PreCompact":         []any{map[string]any{"hooks": []any{hook(2)}}},
		"SessionStart":       []any{notify},
	}}
	if goos == "windows" {
		settings["env"] = map[string]any{powerShellEnv: "1"}
		settings["defaultShell"] = "powershell"
	}
	return settings
}

// ReadonlyPreToolEntry builds the wildcard fail-closed PreToolUse hook block attached only to
// read-only Claude dispatches.
func ReadonlyPreToolEntry(goos, bin, dir, command, homeFlag, readonlyFlag string) map[string]any {
	h := ClaudeNodeHook(goos, bin, dir, command, homeFlag, 86400)
	if args, ok := h["args"].([]string); ok {
		h["args"] = append(args, readonlyFlag)
	}
	h["onFailure"] = "block"
	return map[string]any{"matcher": DispatchMatcher, "hooks": []any{h}}
}

// HookCmd formats a Persona hook shell command, prefixing rootAssign(dir) when dir is set.
func HookCmd(bin, dir, args string, quote func(string) string, rootAssign func(string, func(string) string) string) string {
	cmd := quote(bin) + " " + args
	if dir != "" {
		return rootAssign(dir, quote) + cmd
	}
	return cmd
}

// ReadonlyPluginFiles builds the manifest and hooks.json for the read-only dispatch hook plugin.
func ReadonlyPluginFiles(entry map[string]any) (map[string][]byte, error) {
	hooks := map[string]any{"PreToolUse": []any{entry}}
	raw, err := json.Marshal(hooks)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	manifest, err := json.MarshalIndent(map[string]any{
		"name":        ReadonlyPluginName,
		"version":     "1.0.0-" + hex.EncodeToString(sum[:6]),
		"description": "Persona fail-closed PreToolUse guard for read-only Claude dispatches",
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	hooksJSON, err := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		filepath.Join(".claude-plugin", "plugin.json"): append(manifest, '\n'),
		filepath.Join("hooks", "hooks.json"):           append(hooksJSON, '\n'),
	}, nil
}

// EnsureReadonlyPlugin writes the read-only hook plugin files under dir when dir is absolute and returns dir.
func EnsureReadonlyPlugin(dir string, entry map[string]any, write func(path string, content []byte) error) string {
	if !filepath.IsAbs(dir) {
		return dir
	}
	if files, err := ReadonlyPluginFiles(entry); err == nil {
		for rel, content := range files {
			_ = write(filepath.Join(dir, rel), content)
		}
	}
	return dir
}

// MergeReadonlyPreTool appends entry to hooks.PreToolUse in an existing Claude settings document.
func MergeReadonlyPreTool(raw []byte, entry map[string]any) ([]byte, error) {
	doc := map[string]any{}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
	}
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	pre, _ := hooks["PreToolUse"].([]any)
	hooks["PreToolUse"] = append(pre, entry)
	doc["hooks"] = hooks
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// WriteReadonlySettings merges entry into settings (if non-empty) and persists the resulting settings file.
func WriteReadonlySettings(settings string, entry map[string]any, read func(string) ([]byte, error), write func([]byte) (string, error)) (string, error) {
	var raw []byte
	if settings != "" {
		var err error
		if raw, err = read(settings); err != nil {
			return "", err
		}
	}
	out, err := MergeReadonlyPreTool(raw, entry)
	if err != nil {
		return "", err
	}
	return write(out)
}

// EngineSwitchMode returns the permission mode the target engine should start in when switching engines.
// Enforced read-only sessions stay in each engine's read-only/prompting mode (plan on Claude/Codex,
// interactive default on Antigravity) and never silently escalate to bypassPermissions.
func EngineSwitchMode(to, mode string, readonly bool) string {
	if readonly {
		mode = proto.ModePlan
	}
	if to == "agy" {
		switch mode {
		case proto.ModeBypass, "acceptEdits", "auto":
			return mode
		case proto.ModePlan, proto.ModeDefault:
			return proto.ModeDefault
		}
		return ""
	}
	switch mode {
	case proto.ModePlan:
		return mode
	case proto.ModeBypass:
		if to == "codex" || to == "claude" {
			return mode
		}
	}
	return ""
}

// PlanThenOf returns the post-approval mode to record for a plan-mode start when then is a known non-plan mode.
func PlanThenOf(mode, then string, allowed []string) string {
	if mode != "plan" || then == "" || then == "plan" || !slices.Contains(allowed, then) {
		return ""
	}
	return then
}

// PlanThenFlags returns the extra Claude flag required when a plan-mode start continues in bypassPermissions.
func PlanThenFlags(mode, then string, allowed []string) string {
	if PlanThenOf(mode, then, allowed) == proto.ModeBypass {
		return " --allow-dangerously-skip-permissions"
	}
	return ""
}

// GateUsageAllowed trusts a known local query or the usage wrapper in the
// original launch directory. Never use a hook-supplied working directory.
func GateUsageAllowed(valid, local bool, launch, fallback string, hasWrapper func(string) bool) bool {
	if !valid {
		return false
	}
	if local {
		return true
	}
	if launch == "" {
		launch = fallback
	}
	return launch != "" && hasWrapper(launch)
}

// WorkspaceWrite requires a positive writable mode at the hook, even if
// the manager's last session snapshot has not yet entered plan mode.
func WorkspaceWrite(mode, tool string, raw json.RawMessage, cwd string) bool {
	switch mode {
	case proto.ModeDefault, "acceptEdits", "auto":
		return readonlycmd.WorkspaceTool(tool, raw, cwd)
	}
	return false
}

// ReadPaths proves a Bash inspection where it runs, for a card asked from
// cardCwd: loop covers fixed loop operands, read every path the command names.
func ReadPaths(tool string, raw json.RawMessage, cwd, cardCwd string) (loop, read bool) {
	if tool != "Bash" || cardCwd != cwd {
		return false, false
	}
	return LoopPaths(tool, raw, cwd), readonlycmd.WorkspaceRead(raw, cwd)
}

// LoopPaths proves loop operands at the execution site. Other shell commands
// keep their existing card policy.
func LoopPaths(tool string, raw json.RawMessage, cwd string) bool {
	if tool != "Bash" {
		return false
	}
	var input struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(raw, &input) != nil || !shellread.IsFixedLoop(input.Command) {
		return false
	}
	return readonlycmd.Safe(raw, cwd)
}
