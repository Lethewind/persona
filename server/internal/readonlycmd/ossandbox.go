package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
)

// EvaluateOSSandboxBash evaluates a Bash tool invocation when the runtime already enforces
// an OS-level read-only filesystem sandbox (such as Landlock, Seatbelt, or Agy readonly_sandbox).
// Rather than re-running a brittle static command allowlist on top of the kernel sandbox,
// it enforces only the two non-filesystem redlines that an OS read-only mount cannot prevent:
//  1. Raw personad JSON-RPC/stdio bypass attempts (PersonadJSONRPCBypass).
//  2. Reads of protected credential/secret paths (.ssh, .aws, .persona/hub.json, .env, *.pem, etc.).
func EvaluateOSSandboxBash(toolInput json.RawMessage, cwd string, stateDirs ...string) Verdict {
	rawCmd, ok := shellread.InputCommand(toolInput, false)
	if !ok {
		return Verdict{Code: "deny_command_unproven", Subject: "Bash"}
	}
	var line string
	if json.Unmarshal(rawCmd, &line) != nil || strings.TrimSpace(line) == "" {
		return Verdict{Code: "deny_command_unproven", Subject: "Bash"}
	}
	if shellread.PersonadJSONRPCBypass(line) {
		return Verdict{Code: "deny_shell_syntax", Subject: "personad"}
	}
	if osSandboxCommandTouchesProtected(line, cwd, stateDirs...) {
		return Verdict{Code: "deny_protected_path", Subject: "Bash"}
	}
	return Verdict{Allowed: true}
}

func isHarmlessDevicePath(p string) bool {
	switch filepath.ToSlash(filepath.Clean(p)) {
	case "/dev/null", "/dev/stdin", "/dev/stdout", "/dev/stderr", "/dev/zero":
		return true
	}
	return false
}

func osSandboxCommandTouchesProtected(line, cwd string, stateDirs ...string) bool {
	policy := scope{rootHint: cwd}
	if cwd != "" {
		if loc, ok := localScope(cwd, stateDirs...); ok {
			policy = loc
		} else if readonlyGuardedDir(policy.mask(cwd)) {
			return true
		}
	}
	home, _ := os.UserHomeDir()
	// Tokenize conservatively on whitespace and common shell delimiters/quotes so credential
	// paths cannot hide inside assignments, redirects, flags (--file=...), or quoted strings.
	tokens := strings.FieldsFunc(line, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', ';', '|', '&', '(', ')', '<', '>', '\'', '"', '`', ',', '{', '}':
			return true
		}
		return false
	})
	checkStateDirs := func(target, phys string, hasPhys bool) bool {
		for _, dir := range stateDirs {
			if dir == "" {
				continue
			}
			resolvedDir := dir
			if p, ok := physicalPath(dir); ok {
				resolvedDir = p
			}
			inManagedRoot := policy.local() && policy.managedStateFor(policy.root) == resolvedDir
			if within(target, dir) && !(inManagedRoot && within(target, policy.root)) {
				return true
			}
			if hasPhys && within(phys, resolvedDir) && !(inManagedRoot && within(phys, policy.root)) {
				return true
			}
		}
		return false
	}
	checkCandidate := func(cand string) bool {
		if cand == "" || isHarmlessDevicePath(cand) {
			return false
		}
		expanded := cand
		if home != "" {
			if expanded == "~" || strings.HasPrefix(expanded, "~/") {
				expanded = filepath.Join(home, strings.TrimPrefix(expanded, "~"))
			}
			expanded = strings.ReplaceAll(expanded, "$HOME", home)
			expanded = strings.ReplaceAll(expanded, "${HOME}", home)
		}
		if isHarmlessDevicePath(expanded) {
			return false
		}
		masked := policy.mask(expanded)
		if protected(masked) || readonlyGuardedDir(masked) {
			return true
		}
		if strings.Contains(expanded, "/") {
			target := expanded
			if !filepath.IsAbs(target) && cwd != "" {
				target = filepath.Join(cwd, target)
			}
			if protected(policy.mask(target)) || readonlyGuardedDir(policy.mask(target)) {
				return true
			}
			phys, hasPhys := physicalPath(target)
			if hasPhys && !isHarmlessDevicePath(phys) && (protected(policy.mask(phys)) || readonlyGuardedDir(policy.mask(phys))) {
				return true
			}
			if checkStateDirs(target, phys, hasPhys) {
				return true
			}
			return false
		}
		// Bare relative filename in cwd: guard symlinks pointing to protected/credential/state paths.
		if cwd != "" && !strings.HasPrefix(expanded, "-") {
			target := filepath.Join(cwd, expanded)
			if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
				phys, hasPhys := physicalPath(target)
				if !hasPhys {
					return true
				}
				if !isHarmlessDevicePath(phys) && (protected(policy.mask(phys)) || readonlyGuardedDir(policy.mask(phys))) {
					return true
				}
				if checkStateDirs(target, phys, hasPhys) {
					return true
				}
			}
		}
		return false
	}
	for _, tok := range tokens {
		if checkCandidate(tok) {
			return true
		}
		if _, rhs, hasEq := strings.Cut(tok, "="); hasEq && checkCandidate(rhs) {
			return true
		}
	}
	return false
}
