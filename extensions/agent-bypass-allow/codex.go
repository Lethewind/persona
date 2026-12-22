package main

import (
	"path/filepath"
	"strings"
)

// Codex CLI (codex) and TRAE CLI (traex) share codex_hooks' PermissionRequest protocol and hooks.json layout.
// Only command execution, read-only tools and subagents join the matcher; assistant_writes never adds write tools.
var codexAllowedTools = append(append([]string(nil), allowedTools...),
	"exec_command", "shell", "read_file", "list_dir", "grep_search", "find_by_name", "spawn_agent")

var codexHookMatcher = strings.Join(codexAllowedTools, "|")

func isCodexHarness(harness string) bool { return harness == "codex" || harness == "traex" }

// codexHooksPath is dir's hooks.json, through a symlink (as dotfile managers make).
func codexHooksPath(dir string) string {
	p := filepath.Join(dir, "hooks.json")
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(realDir, "hooks.json")
	}
	return p
}

func codexHookCommand(bin, harness, dir, data string) string {
	return shellQuote(bin) + " hook --harness " + shellQuote(harness) + " --config-dir " + shellQuote(dir) + " --data " + shellQuote(data) + " " + tagFlag
}

func mapCodexToolName(name string) string {
	switch name {
	case "exec_command", "shell":
		return "Bash"
	case "read_file":
		return "Read"
	case "list_dir":
		return "LS"
	case "grep_search":
		return "Grep"
	case "find_by_name":
		return "Glob"
	case "spawn_agent":
		return "Agent"
	}
	return name
}
