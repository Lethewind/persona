package claude

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	claudeVersionLine = lazyre.New(`^\s*v?(\d+\.\d+\.\d+\S*)\s*(\(Claude Code\))?\s*$`)
	zshNotFoundRe     = lazyre.New(`command not found: (\S+)`)
	bashNotFoundRe    = lazyre.New(`([^\s:]+): command not found`)
	probeMissLines    = []*lazyre.Regexp{
		lazyre.New(`^(pwsh): (.+): command not found$`),
		lazyre.New(`^([^\s:]+)(?:: line \d+)?: ([^\s:]+): command not found(?:\.\.\.)?$`),
		lazyre.New(`^([^\s:]+)(?:: line \d+)?: exec: ([^\s:]+): not found$`),
		lazyre.New(`^([^\s:]+)(?::\d+)?: command not found: (\S+)$`),
		lazyre.New(`^([^\s:]+): \d+: ([^\s:]+): not found$`),
		lazyre.New(`^([^\s:]+): ([^\s:]+): not found(?: \[No such file or directory\])?$`),
		lazyre.New(`^(fish): Unknown command: (\S+)$`),
		lazyre.New(`^(fish): Unknown command '([^']+)'$`),
		lazyre.New(`^()([^\s:]+): command not found$`),
		lazyre.New(`^()Command '([^']+)' not found\b.*$`),
		lazyre.New(`^()(?:\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(?:\.\d+)? )?personad launch: (\S+) not found in PATH\b.*$`),
		lazyre.New(`^([^\s:]+)(?:: line \d+|: \d+)?: ([^\s:]+): No such file or directory$`),
		lazyre.New(`^([^\s:]+)(?::\d+)?: no such file or directory: (\S+)$`),
		lazyre.New(`^([^\s:]+)(?:: line \d+|:\d+)?: ([^\s:]+): (?:[^\s:]+: )?bad interpreter: .*$`),
		lazyre.New(`^([^\s:]+)(?:: line \d+|: \d+)?: ([^\s:]+): Permission denied$`),
		lazyre.New(`^([^\s:]+)(?::\d+)?: permission denied: (\S+)$`),
		lazyre.New(`^([^\s:]+): ([^\s:]+): cannot execute \[Permission denied\]$`),
		lazyre.New(`^(fish): The file '([^']+)' is not executable by this user$`),
	}
)

// ParseVersion extracts the Claude Code version from interactive shell output.
func ParseVersion(out string) string {
	lines := strings.Split(strings.TrimSpace(terminalEscapes.ReplaceAllString(out, "")), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if m := claudeVersionLine.FindStringSubmatch(lines[i]); m != nil {
			return m[1]
		}
	}
	return ""
}

// ProbeResult interprets `claude --version` stdout, error, and timeout status.
// Only a shell that could not find claude reports missing; a timeout, other
// failure, or missing shell leaves the version unknown and missing false.
func ProbeResult(out []byte, err error, timedOut bool) (version string, missing bool) {
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return ParseVersion(string(out)), false
	}
	var ee *exec.ExitError
	if timedOut || !errors.As(err, &ee) {
		return "", false
	}
	lines := strings.Split(string(out)+"\n"+string(ee.Stderr), "\n")
	return "", claudeMissingFromLines(lines, ee.ExitCode() == 127)
}

func probeMissWord(line string) string {
	line = strings.TrimSpace(line)
	if line != "" && len(line) <= 512 {
		for _, re := range probeMissLines {
			if m := re.FindStringSubmatch(line); m != nil {
				return m[2]
			}
		}
	}
	if m := zshNotFoundRe.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	if m := bashNotFoundRe.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

// MissingFromLines reports whether stderr/stdout lines from running launcher indicate that the Claude Code CLI itself
// is missing (as opposed to another custom launcher or an unrelated command-not-found line from shell startup files).
func MissingFromLines(launcher string, lines []string, exit127 bool) bool {
	for _, l := range lines {
		if strings.Contains(l, "claude not found in PATH") {
			return true
		}
	}
	if launcher != "" {
		mark := "personad launch " + launcher + ": cannot run its program "
		for _, l := range lines {
			if strings.Contains(l, mark) {
				return false
			}
		}
	}
	code, other := "", false
	for _, l := range lines {
		word := probeMissWord(l)
		switch {
		case word == "":
		case filepath.Base(word) == "claude":
			code = "claude"
		case launcher != "" && word == launcher:
			code = "launcher"
		default:
			other = true
		}
	}
	if code != "" {
		return code == "claude"
	}
	return exit127 && !other && (launcher == "" || launcher == "claude")
}

func claudeMissingFromLines(lines []string, exit127 bool) bool {
	return MissingFromLines("claude", lines, exit127)
}
