package nodecua

// The Agents' own Cua Driver, kept away from System Settings and macOS's permission prompts (#4349, the follow-up of
// #4336; docs/extensions/computer-use.md "c) Per-App approval"). The assistant's computer_run goes through the
// manager, which refuses those (extmgr/computer_protected.go). An Agent Persona starts may have Cua Driver's own MCP
// server, or run `cua-driver call` in Bash; neither goes through the hub. The sessions Persona starts load PreToolUse
// hooks for both (generated.go hookSettingsForOS, on a Mac): this decides them here, at once, with no card, by the same
// rules (protectedapps.Look.Check): a call is refused when it could reach System Settings or a prompt, not because
// one is open (#7560). Reads pass. What a script does once it runs, the sessions the user starts themselves (their
// global hooks only report, globalhooks.go), and any other program driving the screen are not covered.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// cuaToolOf is the Cua Driver tool of an MCP tool name, "" for one of another server: mcp__<server>__<tool> with
// "cua" in the server's name (cua-driver, or whatever the user named it).
func cuaToolOf(name string) string {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return ""
	}
	i := strings.LastIndex(rest, "__")
	if i <= 0 || !strings.Contains(strings.ToLower(rest[:i]), "cua") {
		return ""
	}
	return rest[i+2:]
}

// cuaRead is the gate's own read of the Mac through Cua Driver (list_apps, list_windows, and get_window_state to trace
// an element token, protectedapps.Look), a variable so tests can say what is on the screen.
var cuaRead = func(ctx context.Context, tool string, args map[string]any) (json.RawMessage, bool) {
	params, _ := json.Marshal(map[string]any{"tool": tool, "args": args, "session": "persona-gate"})
	res, err := computerCall(ctx, params)
	if err != nil || res == nil || len(res.Output) == 0 {
		return nil, false
	}
	return res.Output, true
}

// cuaGateOS is the system the gate runs on (tests set it): the protected apps are macOS's, so elsewhere it lets
// everything go.
var cuaGateOS = runtime.GOOS

var cuaInputGuard = protectedapps.NewInputGuard()

// cuaVerdict checks direct Cua Driver calls made by agents on a Mac.
func cuaVerdict(ctx context.Context, tool string, args json.RawMessage) string {
	if cuaGateOS != "darwin" {
		return ""
	}
	return cuaInputGuard.CheckDriverCall(tool, args, func(tool string, in map[string]any) (json.RawMessage, bool) {
		return cuaRead(ctx, tool, in)
	})
}

// cuaCall is one `cua-driver call <tool> [json]` of a Bash command; args nil when it has none there (read from stdin).
type cuaCall struct {
	tool string
	args json.RawMessage
}

// cuaFlagsWithValue: `cua-driver call` options that take the next word.
var cuaFlagsWithValue = map[string]bool{"--screenshot-out-file": true, "--socket": true}

// cuaCallText looks like a cua-driver call somewhere in a command (including with leading flags before call):
// what cannot be followed is refused only then.
var cuaCallText = lazyre.New(`cua-driver\S*(?:[ \t]+-\S+(?:[ \t]+[^-\s]\S*)*)*[ \t]+call\b`)

func skipCuaFlags(words []string) (rest []string, sawFlag, stopped bool) {
	for len(words) > 0 && strings.HasPrefix(words[0], "-") && words[0] != "-" {
		if words[0] == "--" {
			return words[1:], sawFlag, true
		}
		sawFlag = true
		w := words[0]
		words = words[1:]
		if cuaFlagsWithValue[w] && len(words) > 0 {
			words = words[1:]
		}
	}
	return words, sawFlag, false
}

var cuaQuoteStripper = strings.NewReplacer("\\\n", "", "'", "", "\"", "", "\\", "")

func cuaLooksLikeCall(cmd string) bool {
	return cuaCallText.MatchString(cmd) || cuaCallText.MatchString(cuaQuoteStripper.Replace(cmd))
}

// cuaShellCommandArg returns the command string passed via -c (including short-flag clusters such as -cu,
// separate flags after -c, and `--` before the command string) to sh / bash / zsh.
func cuaShellCommandArg(args []string) (string, bool) {
	sawC := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || a == "-" {
			if sawC && i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
		if a == "-o" || a == "+o" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") {
			if strings.ContainsRune(a[1:], 'c') {
				sawC = true
			}
			continue
		}
		if strings.HasPrefix(a, "--") || strings.HasPrefix(a, "+") {
			continue
		}
		if sawC {
			return a, true
		}
		return "", false
	}
	return "", false
}

// cuaCalls is the `cua-driver call`s a Bash command runs: cua-driver as the program of a simple command (after
// variable assignments, shell control keywords, and wrappers such as env, sudo, or timeout), inside sh / bash / zsh -c,
// or in a command substitution. A mention of cua-driver as an argument (grep, a commit message) is none. ok is false
// when a command that looks like a cua-driver call cannot be followed (a heredoc, a subshell, unbalanced quotes): the
// gate then refuses rather than guess. This is a best effort: a shell can drive the screen in other ways
// (docs/extensions/computer-use.md).
func cuaCalls(cmd string) (calls []cuaCall, ok bool) {
	return cuaCallsDepth(cmd, 0)
}

func cuaCallsDepth(cmd string, depth int) (calls []cuaCall, ok bool) {
	if !strings.Contains(cmd, "cua-driver") && !strings.Contains(cuaQuoteStripper.Replace(cmd), "cua-driver") {
		return nil, true
	}
	segs, ok := shellcmd.Split(cmd)
	if !ok {
		return nil, !cuaLooksLikeCall(cmd)
	}
	recurse := func(sub string) bool {
		if depth > 2 {
			return !cuaLooksLikeCall(sub)
		}
		inner, ok := cuaCallsDepth(sub, depth+1)
		if !ok {
			return false
		}
		calls = append(calls, inner...)
		return true
	}
	for _, s := range segs {
		for _, nested := range s.Nested {
			if !recurse(nested) {
				return nil, false
			}
		}
		words := s.Words
		for len(words) > 0 && shellcmd.ShellControlWords[words[0]] {
			words = words[1:]
		}
		commandLookup := false
		for {
			for len(words) > 0 && shellcmd.IsAssignment(words[0]) {
				words = words[1:]
			}
			if len(words) == 0 || !shellcmd.WrapperPrograms[filepath.Base(words[0])] {
				break
			}
			name := filepath.Base(words[0])
			words = words[1:]
			if name == "command" && len(words) > 0 && (words[0] == "-v" || words[0] == "-V") {
				commandLookup = true
			}
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				w := words[0]
				words = words[1:]
				if w == "--" {
					break
				}
				if name == "env" && (w == "--split-string" || w == "-S") {
					if len(words) == 0 {
						break
					}
					if !recurse(words[0]) {
						return nil, false
					}
					words = words[1:]
					continue
				}
				if name == "env" && strings.HasPrefix(w, "--split-string=") {
					if !recurse(strings.TrimPrefix(w, "--split-string=")) {
						return nil, false
					}
					continue
				}
				if name == "env" && strings.HasPrefix(w, "-S") && len(w) > 2 {
					if !recurse(w[2:]) {
						return nil, false
					}
					continue
				}
				if strings.Contains(w, "=") {
					continue // --option=value
				}
				if shellcmd.WrapperValueOptions[name][w] && len(words) > 0 {
					words = words[1:]
				}
			}
			if name == "timeout" && len(words) > 0 {
				words = words[1:] // the duration before the program
			}
		}
		if len(words) == 0 || commandLookup {
			continue
		}
		switch filepath.Base(words[0]) {
		case "sh", "bash", "zsh":
			if script, found := cuaShellCommandArg(words[1:]); found {
				if !recurse(script) {
					return nil, false
				}
			}
			continue
		case "cua-driver":
		default:
			continue
		}
		words = words[1:]
		var sawLeadingFlag, stopped bool
		words, sawLeadingFlag, stopped = skipCuaFlags(words)
		if len(words) == 0 {
			continue
		}
		if words[0] != "call" {
			if sawLeadingFlag && !stopped && slices.Contains(words[1:], "call") {
				return nil, false
			}
			continue // another subcommand: status, permissions, mcp, …
		}
		words = words[1:]
		var positional []string
		endFlags := false
		for len(words) > 0 {
			if !endFlags && strings.HasPrefix(words[0], "-") && words[0] != "-" {
				if words[0] == "--" {
					endFlags = true
					words = words[1:]
					continue
				}
				w := words[0]
				words = words[1:]
				if cuaFlagsWithValue[w] {
					if len(words) == 0 {
						return nil, false
					}
					words = words[1:]
				}
				continue
			}
			positional = append(positional, words[0])
			words = words[1:]
		}
		if len(positional) == 0 || len(positional) > 2 {
			return nil, false
		}
		c := cuaCall{tool: positional[0]}
		if len(positional) == 2 {
			if !json.Valid([]byte(positional[1])) {
				return nil, false
			}
			c.args = json.RawMessage(positional[1])
		}
		calls = append(calls, c)
	}
	return calls, true
}

// cuaBashVerdict is why a Bash command running cua-driver is refused, "" to let it go.
func cuaBashVerdict(ctx context.Context, cmd string) string {
	calls, ok := cuaCalls(cmd)
	if !ok {
		return "Refused: Persona could not follow this command's cua-driver call to check it. Run `cua-driver call " +
			"<tool> '<json>'` as a plain command, or use the Cua Driver MCP tools."
	}
	for _, c := range calls {
		if why := cuaVerdict(ctx, c.tool, c.args); why != "" {
			return why
		}
	}
	return ""
}
