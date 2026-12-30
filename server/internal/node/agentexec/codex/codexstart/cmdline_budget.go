package codexstart

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

const (
	// WindowsCommandLineLimit is Windows CreateProcessW's maximum lpCommandLine
	// length in UTF-16 code units, including the terminating NUL unit.
	WindowsCommandLineLimit = 32767

	// WindowsArgvHeadroom reserves UTF-16 code units for arguments added after
	// start.json is written: resolved codex.exe paths, --no-daemon,
	// --no-alt-screen, visitor MCP restrictions, model-source overrides, and
	// managed-launcher provider configuration.
	WindowsArgvHeadroom = 4096

	// WindowsPromptArgvLimit is the maximum UTF-16 command-line length
	// (including quoting and NUL) that passes the initial prompt via CLI argv on
	// Windows before switching to post-start composer delivery.
	WindowsPromptArgvLimit = WindowsCommandLineLimit - WindowsArgvHeadroom
)

// ErrCommandLineNUL reports an embedded NUL byte in a Windows command line.
var ErrCommandLineNUL = errors.New("command line contains NUL byte")

// escapeWindowsArg applies the exact Windows CommandLineToArgvW quoting rules
// used by golang.org/x/sys/windows.EscapeArg and Go's syscall.EscapeArg.
func escapeWindowsArg(s string) string {
	if len(s) == 0 {
		return `""`
	}
	n := len(s)
	hasSpace := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"', '\\':
			n++
		case ' ', '\t':
			hasSpace = true
		}
	}
	if hasSpace {
		n += 2
	}
	if n == len(s) {
		return s
	}
	qs := make([]byte, n)
	j := 0
	if hasSpace {
		qs[j] = '"'
		j++
	}
	slashes := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		default:
			slashes = 0
			qs[j] = s[i]
		case '\\':
			slashes++
			qs[j] = s[i]
		case '"':
			for ; slashes > 0; slashes-- {
				qs[j] = '\\'
				j++
			}
			qs[j] = '\\'
			j++
			qs[j] = s[i]
		}
		j++
	}
	if hasSpace {
		for ; slashes > 0; slashes-- {
			qs[j] = '\\'
			j++
		}
		qs[j] = '"'
		j++
	}
	return string(qs[:j])
}

// composeWindowsCommandLine mirrors golang.org/x/sys/windows.ComposeCommandLine
// so Windows UTF-16 command-line budgets can be measured identically on every OS.
func composeWindowsCommandLine(args []string) string {
	if len(args) == 0 {
		return ""
	}
	prog := args[0]
	mustQuote := len(prog) == 0
	for i := 0; i < len(prog); i++ {
		c := prog[i]
		if c <= ' ' || (c == '"' && i == 0) {
			mustQuote = true
			break
		}
	}
	var line []byte
	if mustQuote {
		line = make([]byte, 0, len(prog)+2)
		line = append(line, '"')
		for i := 0; i < len(prog); i++ {
			if prog[i] == '"' {
				continue
			}
			line = append(line, prog[i])
		}
		line = append(line, '"')
	} else {
		if len(args) == 1 {
			return prog
		}
		line = []byte(prog)
	}
	for _, arg := range args[1:] {
		line = append(line, ' ')
		line = append(line, escapeWindowsArg(arg)...)
	}
	return string(line)
}

// WindowsCommandLineUTF16Units returns the UTF-16 code unit count of argv after
// Windows CommandLineToArgvW quoting, including the terminating NUL unit. Non-BMP
// code points (surrogate pairs, e.g. emoji) count as 2 units.
func WindowsCommandLineUTF16Units(argv []string) (int, error) {
	line := composeWindowsCommandLine(argv)
	if strings.IndexByte(line, 0) >= 0 {
		return 0, ErrCommandLineNUL
	}
	units := 1 // terminating NUL required by CreateProcessW
	for _, r := range line {
		if r >= 0x10000 {
			units += 2
		} else {
			units++
		}
	}
	return units, nil
}

// CheckWindowsCommandLine validates argv against Windows CreateProcessW's
// 32,767 UTF-16 code unit limit, including quoting and the terminating NUL.
func CheckWindowsCommandLine(argv []string) error {
	units, err := WindowsCommandLineUTF16Units(argv)
	if err != nil {
		return err
	}
	if units > WindowsCommandLineLimit {
		return fmt.Errorf("%s", i18n.T(i18n.Default, "node-codex-start.command_line_too_long", i18n.Args{"units": units, "limit": WindowsCommandLineLimit}))
	}
	return nil
}

// stripLeadingEnvAssignments removes leading KEY=VAL words that Launch.TakeAssignments
// moves into the child process environment instead of passing in argv.
func stripLeadingEnvAssignments(argv []string) []string {
	for len(argv) > 0 && shellcmd.AssignRe.MatchString(argv[0]) {
		argv = argv[1:]
	}
	return argv
}

// ShouldDeferPrompt reports whether a Codex start on goos must withhold prompt
// from start.json's CLI arguments and deliver it after Codex's composer opens.
// Non-Windows platforms and empty prompts never defer.
func ShouldDeferPrompt(goos string, argv []string, prompt string) bool {
	return ShouldDeferPromptWithLimit(goos, argv, prompt, WindowsPromptArgvLimit)
}

// ShouldDeferPromptWithLimit applies the Windows prompt-deferral gate with an
// explicit UTF-16 ceiling (clamped to WindowsCommandLineLimit). When launcher
// argv alone already exceeds WindowsCommandLineLimit or contains NUL, it returns
// false so CheckCommandLine fails closed immediately.
func ShouldDeferPromptWithLimit(goos string, argv []string, prompt string, limit int) bool {
	if goos != "windows" || prompt == "" {
		return false
	}
	if limit <= 0 || limit > WindowsCommandLineLimit {
		limit = WindowsCommandLineLimit
	}
	words := stripLeadingEnvAssignments(argv)
	if len(words) == 0 {
		return false
	}
	baseUnits, err := WindowsCommandLineUTF16Units(words)
	if err != nil || baseUnits > WindowsCommandLineLimit {
		return false
	}
	withPrompt := make([]string, 0, len(words)+2)
	withPrompt = append(withPrompt, words...)
	withPrompt = append(withPrompt, "--", prompt)
	units, err := WindowsCommandLineUTF16Units(withPrompt)
	return err != nil || units > limit
}

// NormalizeWindowsPrompt normalizes line endings to LF and makes terminal
// control characters inert on Windows starts. Outside Windows it returns prompt
// unchanged.
func NormalizeWindowsPrompt(goos, prompt string, inert func(string) string) string {
	if goos != "windows" || prompt == "" {
		return prompt
	}
	if inert != nil {
		prompt = inert(prompt)
	}
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(prompt)
}

// PlanPromptDelivery normalizes prompt for Windows and selects either native
// start.json argv delivery (deferred=false) or post-start composer delivery
// (deferred=true, filePrompt="") when the Windows command line would exceed
// WindowsPromptArgvLimit.
func PlanPromptDelivery(goos string, argv []string, prompt string, inert func(string) string) (normalized, filePrompt string, deferred bool) {
	normalized = NormalizeWindowsPrompt(goos, prompt, inert)
	if ShouldDeferPrompt(goos, argv, normalized) {
		return normalized, "", true
	}
	return normalized, normalized, false
}
