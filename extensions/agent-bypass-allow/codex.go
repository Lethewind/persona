package main

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Codex CLI (codex) and TRAE CLI (traex) share codex_hooks' PermissionRequest protocol and hooks.json layout.
// Only command execution, read-only tools and subagents join the matcher; assistant_writes never adds write tools.
var codexAllowedTools = append(append([]string(nil), allowedTools...),
	"exec_command", "shell", "read_file", "list_dir", "grep_search", "find_by_name", "spawn_agent")

var codexHookMatcher = strings.Join(codexAllowedTools, "|")

func isCodexHarness(harness string) bool { return harness == "codex" || harness == "traex" }

// The node's private data directory survives package upgrades and rollbacks.
// Keep the version out of the command Codex reviews. Probe the real
// executable before publishing it, even when a link already exists.
const codexHookLink = "hook-bin"

func (n *node) ensureCodexHookLink() (string, error) {
	link := filepath.Join(n.data, codexHookLink)
	if !filepath.IsAbs(link) || !filepath.IsAbs(n.bin) || link == n.bin {
		return "", os.ErrInvalid
	}
	dir, err := os.Lstat(n.data)
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 {
		return "", os.ErrPermission
	}
	target, err := os.Readlink(link)
	if err == nil && target == n.bin {
		return link, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err // Leave a conflicting file or directory alone.
	}
	// Rename within the same directory so readers see either complete link.
	tmp := link + "." + rand.Text()
	if err := os.Symlink(n.bin, tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return link, nil
}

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
