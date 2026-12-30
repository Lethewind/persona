package larkgate

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

// Each wrapper describes options without a value, options with a value, and
// required positional arguments before the executable. Unknown options stop parsing.
type CommandWrapper struct {
	flags, values string
	positional    int
	assignments   bool
}

var CommandWrappers = map[string]CommandWrapper{
	"env":       {flags: "- -i --ignore-environment -0 --null -v --debug", values: "-u --unset -C --chdir --argv0", assignments: true},
	"sudo":      {flags: "-A -b -E -H -K -k -n -P -S --askpass --background --preserve-env --set-home --reset-timestamp --non-interactive --stdin", values: "-u --user -g --group -h --host -p --prompt -C --close-from -D --chdir -R --chroot -T --command-timeout -r --role -t --type --other-user", assignments: true},
	"nice":      {values: "-n --adjustment"},
	"timeout":   {flags: "--preserve-status --foreground -v --verbose", values: "-s --signal -k --kill-after", positional: 1},
	"nohup":     {},
	"command":   {flags: "-p"},
	"builtin":   {},
	"exec":      {flags: "-c -l", values: "-a"},
	"xargs":     {flags: "-0 --null -o --open-tty -r --no-run-if-empty -t --verbose -p --interactive -x --exit", values: "-I -J -a --arg-file -d --delimiter -E -L --max-lines -n --max-args -P --max-procs -s --max-chars --process-slot-var"},
	"stdbuf":    {values: "-i --input -o --output -e --error"},
	"time":      {flags: "-p --portability -v --verbose -a --append -q --quiet", values: "-f --format -o --output"},
	"setsid":    {flags: "-c --ctty -f --fork -w --wait"},
	"busybox":   {},
	"-":         {},
	"noglob":    {},
	"nocorrect": {},
}

func WrapperOption(spec CommandWrapper, word string) (takes, known bool) {
	return WrapperHasOption(spec.values, word), WrapperHasOption(spec.values+" "+spec.flags, word)
}

func WrapperHasOption(list, word string) bool {
	for _, item := range strings.Fields(list) {
		if item == word {
			return true
		}
	}
	return false
}

// IsCommandLookupFlag reports whether a single short option word passed to POSIX
// `command` (before `--`) enables lookup-only mode (`-v`/`-V`), optionally
// bundled with `-p` (e.g. `-v`, `-V`, `-pv`, `-pV`, `-vp`, `-Vp`).
func IsCommandLookupFlag(word string) (lookup, valid bool) {
	if !strings.HasPrefix(word, "-") || len(word) < 2 || strings.HasPrefix(word, "--") {
		return false, false
	}
	for i := 1; i < len(word); i++ {
		switch word[i] {
		case 'p':
		case 'v', 'V':
			lookup = true
		default:
			return false, false
		}
	}
	return lookup, true
}

func unwrapOneWrapper(words []string) ([]string, bool) {
	if len(words) == 0 {
		return words, true
	}
	name := filepath.Base(words[0])
	spec, wrapper := CommandWrappers[name]
	if !wrapper {
		return words, true
	}
	words = words[1:]
	// command's lookup mode (-v/-V, optionally combined with -p) prints names rather than invoking them.
	if name == "command" {
		lookup := false
		for len(words) > 0 {
			w := words[0]
			if w == "--" {
				words = words[1:]
				break
			}
			if !strings.HasPrefix(w, "-") || w == "-" {
				break
			}
			isLookup, valid := IsCommandLookupFlag(w)
			if !valid {
				return words, false
			}
			lookup = lookup || isLookup
			words = words[1:]
		}
		if lookup {
			return nil, true
		}
		return words, true
	}
	for len(words) > 0 {
		w := words[0]
		if w == "--" {
			words = words[1:]
			break
		}
		if spec.assignments && IsAssignment(w) {
			words = words[1:]
			continue
		}
		if w == "-" && WrapperHasOption(spec.flags, w) {
			words = words[1:]
			continue
		}
		if !strings.HasPrefix(w, "-") || w == "-" {
			break
		}
		// nice also accepts an adjustment as -NUMBER.
		if name == "nice" && len(w) > 1 && strings.Trim(w[1:], "0123456789") == "" {
			words = words[1:]
			continue
		}
		// xargs --replace[=replace-str] and --eof[=eof-str] take optional inline values and never consume the next token.
		if name == "xargs" && (w == "--replace" || strings.HasPrefix(w, "--replace=") || w == "--eof" || strings.HasPrefix(w, "--eof=")) {
			words = words[1:]
			continue
		}
		option, _, inline := strings.Cut(w, "=")
		takes, known := WrapperOption(spec, option)
		if strings.HasPrefix(w, "--") {
			if !known || inline && !takes {
				return words, false
			}
		} else {
			// Short options can be combined; a value consumes the rest of the word.
			known, takes, inline = true, false, false
			for j := 1; j < len(w); j++ {
				if name == "xargs" && (w[j] == 'i' || w[j] == 'e') {
					// -i[replace-str] and -e[eof-str] take optional inline values and never consume the next token.
					break
				}
				if name == "xargs" && w[j] == 'l' {
					// -l[max-lines] takes an optional inline numeric value and never consumes the next token.
					if j+1 < len(w) && strings.Trim(w[j+1:], "0123456789") != "" {
						known = false
					}
					break
				}
				var found bool
				takes, found = WrapperOption(spec, "-"+w[j:j+1])
				if !found {
					known = false
					break
				}
				if takes {
					inline = j+1 < len(w)
					break
				}
			}
			if !known {
				return words, false
			}
		}
		words = words[1:]
		if takes && !inline {
			if len(words) == 0 {
				return words, false
			}
			words = words[1:]
		}
	}
	if spec.assignments {
		for len(words) > 0 && IsAssignment(words[0]) {
			words = words[1:]
		}
	}
	if len(words) < spec.positional {
		return words, false
	}
	words = words[spec.positional:]
	return words, true
}

// UnwrapCommand returns a suffix of words, retaining its indexes for syntax metadata.
func UnwrapCommand(words []string) ([]string, bool) {
	for len(words) > 0 {
		name := filepath.Base(words[0])
		if _, wrapper := CommandWrappers[name]; !wrapper {
			return words, true
		}
		var ok bool
		words, ok = unwrapOneWrapper(words)
		if !ok {
			return words, false
		}
	}
	return words, true
}

func parseEnvSplitArgs(s string) ([]string, bool) {
	var args []string
	var cur strings.Builder
	inToken := false
	flush := func() {
		if inToken {
			args = append(args, cur.String())
			cur.Reset()
			inToken = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '$' || c == '`' {
			return nil, false
		}
		switch c {
		case ' ', '\t', '\n', '\r':
			flush()
		case '#':
			if !inToken {
				// In GNU env -S, # at a word boundary starts a comment to end of string.
				return args, true
			}
			cur.WriteByte(c)
		case '\'':
			inToken = true
			i++
			closed := false
			for i < len(s) {
				ch := s[i]
				if ch == '$' || ch == '`' {
					return nil, false
				}
				if ch == '\'' {
					closed = true
					break
				}
				cur.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, false
			}
		case '"':
			inToken = true
			i++
			closed := false
			for i < len(s) {
				ch := s[i]
				if ch == '$' || ch == '`' {
					return nil, false
				}
				if ch == '"' {
					closed = true
					break
				}
				if ch == '\\' {
					if i+1 >= len(s) {
						return nil, false
					}
					next := s[i+1]
					switch next {
					case '"', '\\', '\'', ' ':
						cur.WriteByte(next)
						i += 2
						continue
					case '_':
						cur.WriteByte(' ')
						i += 2
						continue
					default:
						return nil, false
					}
				}
				cur.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, false
			}
		case '\\':
			if i+1 >= len(s) {
				return nil, false
			}
			next := s[i+1]
			switch next {
			case '_':
				// In GNU env -S, unquoted \_ acts as an argument separator space.
				flush()
				i++
			case ' ', '"', '\'', '\\':
				inToken = true
				cur.WriteByte(next)
				i++
			default:
				return nil, false
			}
		default:
			inToken = true
			cur.WriteByte(c)
		}
	}
	flush()
	return args, true
}

// extractEnvSplitArgs extracts the tokenized command arguments and formatted
// command line represented by an `env -S` / `env --split-string` invocation
// (possibly behind outer wrappers). hasSplit reports whether `-S`/`--split-string`
// was encountered; ok reports whether the split string parsed safely.
func extractEnvSplitArgs(words []string) (allArgs []string, envCmd string, hasSplit, ok bool) {
	for len(words) > 0 {
		name := filepath.Base(words[0])
		if name == "env" {
			break
		}
		if _, wrapper := CommandWrappers[name]; !wrapper {
			return nil, "", false, false
		}
		next, stepOK := unwrapOneWrapper(words)
		if !stepOK {
			return nil, "", false, false
		}
		words = next
	}
	if len(words) == 0 || filepath.Base(words[0]) != "env" {
		return nil, "", false, false
	}
	spec := CommandWrappers["env"]
	i := 1
	splitStr := ""
	for i < len(words) {
		w := words[i]
		if w == "--" {
			return nil, "", false, false
		}
		if IsAssignment(w) || w == "-" {
			i++
			continue
		}
		if !strings.HasPrefix(w, "-") {
			return nil, "", false, false
		}
		if w == "-S" || w == "--split-string" {
			hasSplit = true
			if i+1 >= len(words) {
				return nil, "", true, false
			}
			splitStr = words[i+1]
			i += 2
			break
		}
		if val, cutOK := strings.CutPrefix(w, "--split-string="); cutOK {
			splitStr = val
			hasSplit = true
			i++
			break
		}
		if strings.HasPrefix(w, "-S") && len(w) > 2 {
			splitStr = w[2:]
			hasSplit = true
			i++
			break
		}
		option, _, inline := strings.Cut(w, "=")
		takes, known := WrapperOption(spec, option)
		if strings.HasPrefix(w, "--") {
			if !known || inline && !takes {
				return nil, "", false, false
			}
			i++
			if takes && !inline {
				if i >= len(words) {
					return nil, "", false, false
				}
				i++
			}
			continue
		}
		consumed := false
		for j := 1; j < len(w); j++ {
			if w[j] == 'S' {
				hasSplit = true
				if j+1 < len(w) {
					splitStr = w[j+1:]
				} else {
					if i+1 >= len(words) {
						return nil, "", true, false
					}
					i++
					splitStr = words[i]
				}
				i++
				consumed = true
				break
			}
			t, found := WrapperOption(spec, "-"+w[j:j+1])
			if !found {
				return nil, "", false, false
			}
			if t {
				if j+1 == len(w) {
					if i+1 >= len(words) {
						return nil, "", false, false
					}
					i++
				}
				break
			}
		}
		if consumed {
			break
		}
		i++
	}
	if !hasSplit {
		return nil, "", false, false
	}
	splitArgs, splitOK := parseEnvSplitArgs(splitStr)
	if !splitOK || len(splitArgs) == 0 {
		return nil, "", true, false
	}
	allArgs = append(splitArgs, words[i:]...)
	var b strings.Builder
	b.WriteString("env")
	for _, a := range allArgs {
		b.WriteByte(' ')
		b.WriteByte('\'')
		b.WriteString(strings.ReplaceAll(a, "'", `'"'"'`))
		b.WriteByte('\'')
	}
	return allArgs, b.String(), true, true
}

// Direct invocations and applets exposed by busybox use the same shell table.
var CommandShells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
	"ash": true, "hush": true, "mksh": true, "pdksh": true, "posh": true, "yash": true,
	"oksh": true, "loksh": true, "csh": true, "tcsh": true, "rbash": true, "rksh": true,
}

func inlineShellOptionArg(shell, rest string) bool {
	if rest == "" {
		return false
	}
	switch shell {
	case "bash", "rbash":
		return false
	case "sh":
		// On Linux /bin/sh (dash), -o<name> takes the option name inline; on macOS /bin/sh (bash),
		// -oc/-oe treat trailing letters as clustered short flags and consume the next word.
		switch rest {
		case "allexport", "braceexpand", "emacs", "errexit", "hashall", "ignoreeof",
			"interactive", "keyword", "monitor", "noclobber", "noexec", "noglob",
			"nolog", "notify", "nounset", "onecmd", "physical", "pipefail",
			"posix", "privileged", "stdin", "verbose", "vi", "xtrace":
			return true
		}
		return false
	default:
		return true
	}
}

// extractFishScriptsDetail extracts script strings and [from, to) word spans
// for a fish invocation, plus non-inline argument indices for ShellScriptIndex/
// ShellCommandUnknown. Inline scripts (--command=..., --init-command=..., -c...,
// -C...) or multiple scripts mark opaque=true.
func extractFishScriptsDetail(words []string) (scripts []string, spans [][2]int, indices []int, opaque bool) {
	for i := 1; i < len(words); i++ {
		option := words[i]
		if option == "--" || option == "-" || !strings.HasPrefix(option, "-") {
			break
		}
		if option == "--command" || option == "--init-command" {
			if i+1 < len(words) {
				scripts = append(scripts, words[i+1])
				spans = append(spans, [2]int{i + 1, i + 2})
				indices = append(indices, i+1)
				i++
			}
			continue
		}
		if val, ok := strings.CutPrefix(option, "--command="); ok {
			scripts = append(scripts, val)
			spans = append(spans, [2]int{i, i + 1})
			opaque = true
			continue
		}
		if val, ok := strings.CutPrefix(option, "--init-command="); ok {
			scripts = append(scripts, val)
			spans = append(spans, [2]int{i, i + 1})
			opaque = true
			continue
		}
		if WrapperHasOption("--debug --debug-output --features --profile --profile-startup", option) {
			i++
			continue
		}
		if strings.HasPrefix(option, "--") {
			continue
		}
		for j := 1; j < len(option); j++ {
			switch option[j] {
			case 'c', 'C':
				if j+1 < len(option) {
					scripts = append(scripts, option[j+1:])
					spans = append(spans, [2]int{i, i + 1})
					opaque = true
					j = len(option)
				} else if i+1 < len(words) {
					scripts = append(scripts, words[i+1])
					spans = append(spans, [2]int{i + 1, i + 2})
					indices = append(indices, i+1)
					i++
				}
			case 'd', 'o', 'f', 'p':
				if j+1 < len(option) {
					j = len(option)
				} else {
					i++
				}
			}
		}
	}
	if len(scripts) > 1 {
		opaque = true
	}
	return scripts, spans, indices, opaque
}

// parseFishScripts extracts script operand indices for a fish invocation and
// reports whether any script is passed inline (--command=..., --init-command=...,
// -c..., -C...) or multiple -c/-C scripts are present so callers that only
// inspect a single operand can fail closed.
func parseFishScripts(words []string) (indices []int, opaque bool) {
	_, _, indices, opaque = extractFishScriptsDetail(words)
	return indices, opaque
}

// extractShellScripts extracts every carried script from a shell invocation in
// words together with its [from, to) word span in words. For fish, multi-script
// (-c/-C/--command/--init-command) and inline (--command=..., --init-command=...,
// -c..., -C...) forms are all extracted while keeping opaque=true.
func extractShellScripts(words []string) (scripts []string, spans [][2]int, opaque bool) {
	if len(words) == 0 {
		return nil, nil, false
	}
	shell := strings.TrimRight(filepath.Base(words[0]), "0123456789.")
	if !CommandShells[shell] {
		return nil, nil, false
	}
	if shell == "fish" {
		scripts, spans, _, opaque = extractFishScriptsDetail(words)
		return scripts, spans, opaque
	}
	if idx := ShellScriptIndex(words); idx >= 0 {
		return []string{words[idx]}, [][2]int{{idx, idx + 1}}, false
	}
	return nil, nil, false
}

// A shell consumes the command operand selected by -c (including -lc, -cl, post--c flags/--,
// and bundled -o/-O options) or --command. Match basenames with optional numeric versions,
// such as ksh93 and bash5.2.
func ShellScriptIndex(words []string) int {
	if len(words) == 0 {
		return -1
	}
	shell := strings.TrimRight(filepath.Base(words[0]), "0123456789.")
	if !CommandShells[shell] {
		return -1
	}
	if shell == "fish" {
		indices, _ := parseFishScripts(words)
		if len(indices) > 0 {
			return indices[0]
		}
		return -1
	}
	directArg := shell == "csh" || shell == "tcsh"
	takesCapO := shell == "bash" || shell == "rbash" || shell == "sh"
	wantScript := false
	for i := 1; i < len(words); i++ {
		option := words[i]
		if option == "--" || option == "-" {
			if wantScript && i+1 < len(words) {
				return i + 1
			}
			return -1
		}
		if !strings.HasPrefix(option, "-") && !strings.HasPrefix(option, "+") {
			if wantScript {
				return i
			}
			return -1
		}
		if option == "--command" {
			if i+1 < len(words) {
				return i + 1
			}
			return -1
		}
		if WrapperHasOption("--rcfile --init-file", option) {
			i++
			continue
		}
		if strings.HasPrefix(option, "--") {
			continue
		}
		isMinus := option[0] == '-'
		extraArgs := 0
		endOpts := false
		for j := 1; j < len(option); j++ {
			switch option[j] {
			case 'c':
				if isMinus {
					if directArg {
						if i+1 < len(words) {
							return i + 1
						}
						return -1
					}
					wantScript = true
				}
			case 'b':
				if shell == "zsh" {
					endOpts = true
				}
			case 'o':
				if inlineShellOptionArg(shell, option[j+1:]) {
					j = len(option)
					break
				}
				extraArgs++
			case 'O':
				if !takesCapO {
					continue
				}
				if inlineShellOptionArg(shell, option[j+1:]) {
					j = len(option)
					break
				}
				extraArgs++
			}
		}
		i += extraArgs
		if endOpts {
			if wantScript && i+1 < len(words) {
				return i + 1
			}
			return -1
		}
	}
	return -1
}

// ExecutionWord retains whether expansion happens now, rather than when literal
// shell/eval code is parsed again. Thus sh -c 'echo "$HOME"' remains ordinary.
func ExecutionWord(word *syntax.Word) (value string, dynamic bool) {
	value, dynamic, _ = shellcmd.DecodeWord(word, nil)
	return
}

func WriteUnescapedLit(out *strings.Builder, value string, quoted bool) bool {
	return shellcmd.WriteUnescapedLiteral(out, value, quoted)
}

// DynamicCommandName reports expansions in an executable position. The test
// command's literal brackets are syntax, not a glob or brace expansion.
func DynamicCommandName(name string) bool {
	if name == "[" || name == "[[" {
		return false
	}
	return strings.ContainsAny(name, "$`*?[]{}")
}

// Inspect partial syntax trees too: a shell can execute complete statements before
// reporting a later syntax error. Only executable positions expand the gate's scope.
func ShellCommandUnknown(cmd string, includeCLI bool, depth int) bool {
	if depth > 16 {
		return true
	}
	tree, _ := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	unknown := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if unknown {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		words := make([]string, len(call.Args))
		dynamic := make([]bool, len(call.Args))
		for i, word := range call.Args {
			words[i], dynamic[i] = ExecutionWord(word)
		}
		if !dynamic[0] {
			words[0] = strings.TrimPrefix(words[0], "=")
		}
		rest, parsed := UnwrapCommand(words)
		offset := len(words) - len(rest)
		if !parsed {
			for i, w := range rest {
				unknown = unknown || dynamic[offset+i] || strings.ContainsAny(w, "$`*?[]{}") || LarkCLIRe.MatchString(w)
			}
			return !unknown
		}
		if len(rest) == 0 {
			return true
		}
		unknown = dynamic[offset] || DynamicCommandName(rest[0]) || includeCLI && IsLarkCLI(rest[0])
		name := filepath.Base(rest[0])
		if name == "eval" || name == "source" || name == "." {
			for _, d := range dynamic[offset+1:] {
				unknown = unknown || d
			}
			if name == "eval" && !unknown {
				unknown = ShellCommandUnknown(strings.Join(rest[1:], " "), includeCLI, depth+1)
			}
		}
		if strings.TrimRight(name, "0123456789.") == "fish" {
			indices, opaque := parseFishScripts(rest)
			if opaque {
				unknown = true
			} else {
				for _, i := range indices {
					unknown = unknown || dynamic[offset+i]
				}
			}
		} else if i := ShellScriptIndex(rest); i >= 0 {
			// A dynamic script is opaque here. A literal one is classified recursively by ClassifyLarkAt after its own
			// assignments have been normalized; checking its expansions again here would lose those literal bindings.
			unknown = unknown || dynamic[offset+i]
		}
		return !unknown
	})
	return unknown
}
