// TUI start-flag filtering, mode/effort append and pane shell quoting. These
// are pure argv/string rules shared by the node's TUI bridge and its tests.
//
//persona:layer application
package assistant

import "strings"

// PrintOnlyFlags are the flags of a print-mode start that an interactive one
// goes without (with their value arity).
var PrintOnlyFlags = map[string]int{
	"-p": 0, "--print": 0, "--verbose": 0, "--include-partial-messages": 0,
	"--input-format": 1, "--output-format": 1,
}

// WithStartModes appends the permission mode and effort a start runs with,
// unless already present or at the default/auto value.
func WithStartModes(args []string, mode, effort string) []string {
	out := slicesClone(args)
	if mode != "" && mode != "default" && !containsArg(out, "--permission-mode") {
		out = append(out, "--permission-mode", mode)
	}
	if effort != "" && effort != "auto" && !containsArg(out, "--effort") {
		out = append(out, "--effort", effort)
	}
	return out
}

// TUIArgs strips print-only flags (and their values) from a print-mode start's
// flags to form an interactive start's flags.
func TUIArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if n, ok := PrintOnlyFlags[args[i]]; ok {
			i += n
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// ShellQuoteSingle quotes one argument for a POSIX sh single-quoted word.
func ShellQuoteSingle(a string) string {
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}

// TUIScript builds the pane's shell script: forget tmux environment, set or
// unset PWD to the path the print-mode process gets, then exec the quoted
// command. It is node-free so the quoting contract is tested on every host.
func TUIScript(argv []string, pwd string, hasPWD bool) string {
	var sb strings.Builder
	sb.WriteString("unset TMUX TMUX_PANE TERM_PROGRAM TERM_PROGRAM_VERSION\n")
	if hasPWD {
		sb.WriteString("export PWD=" + ShellQuoteSingle(pwd) + "\n")
	} else {
		sb.WriteString("unset PWD\n")
	}
	sb.WriteString("exec")
	for _, a := range argv {
		sb.WriteString(" " + ShellQuoteSingle(a))
	}
	sb.WriteString("\n")
	return sb.String()
}

func slicesClone(in []string) []string { return append([]string(nil), in...) }

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}
