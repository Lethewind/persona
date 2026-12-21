package modelpool

import (
	"strings"
	"unicode/utf8"
)

// BuiltinSlashCommands are the static two-stage slash-command fallbacks unioned
// with the commands learned from available_commands_update before acquiring a
// warm worker.
var BuiltinSlashCommands = []string{"plan", "grill-me", "learn"}

// NormalizeSlashCommandName canonicalizes a command name: trimmed, one leading
// slash removed, lower-cased.
func NormalizeSlashCommandName(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "/")
	return strings.ToLower(strings.TrimSpace(s))
}

// PromptMatchesSlashCommand reports whether prompt contains any `/<cmd>`
// invocation from cmds on path-safe word boundaries (case-insensitive). It
// matches `/plan`, `please check /plan now`, `(/plan)`, `run /plan.`, while
// avoiding false positives on filesystem paths or URLs like `/plan/file.txt`,
// `./plan`, `foo/plan`, `/plan.md`, `/planning`, or `/plan-v2`.
func PromptMatchesSlashCommand(prompt string, cmds map[string]struct{}) bool {
	if len(cmds) == 0 || !strings.Contains(prompt, "/") {
		return false
	}
	for i := 0; i < len(prompt); i++ {
		if prompt[i] != '/' {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(prompt[:i])
			if slashCmdLeftDisallowed(prev) {
				continue
			}
		}
		rest := prompt[i+1:]
		for cmd := range cmds {
			if len(cmd) == 0 || len(rest) < len(cmd) {
				continue
			}
			if !strings.EqualFold(rest[:len(cmd)], cmd) {
				continue
			}
			after := rest[len(cmd):]
			if slashCmdRightBoundary(after) {
				return true
			}
		}
	}
	return false
}

func slashCmdLeftDisallowed(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
		return true
	}
	switch r {
	case '_', '/', '.', '-', ':', '\\', '~':
		return true
	}
	return false
}

func slashCmdRightBoundary(after string) bool {
	if after == "" {
		return true
	}
	next, size := utf8.DecodeRuneInString(after)
	if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || (next >= '0' && next <= '9') {
		return false
	}
	switch next {
	case '_', '-', '/', '\\':
		return false
	case '.':
		// Allow sentence-ending punctuation like "run /plan." while ignoring
		// filename extensions like "/plan.md".
		if len(after) > size {
			r2, _ := utf8.DecodeRuneInString(after[size:])
			if (r2 >= 'a' && r2 <= 'z') || (r2 >= 'A' && r2 <= 'Z') || (r2 >= '0' && r2 <= '9') {
				return false
			}
		}
	}
	return true
}
