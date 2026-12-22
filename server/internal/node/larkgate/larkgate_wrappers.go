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
	"xargs":     {flags: "-0 --null -r --no-run-if-empty -t --verbose -p --interactive -x --exit", values: "-I --replace -d --delimiter -E --eof -L --max-lines -n --max-args -P --max-procs -s --max-chars --process-slot-var"},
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

// UnwrapCommand returns a suffix of words, retaining its indexes for syntax metadata.
func UnwrapCommand(words []string) ([]string, bool) {
	for len(words) > 0 {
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
			continue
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
	}
	return words, true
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
	directArg := shell == "csh" || shell == "tcsh" || shell == "fish"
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
			case 'o', 'O':
				if inlineShellOptionArg(shell, option[j+1:]) {
					j = len(option)
					break
				}
				extraArgs++
			}
		}
		i += extraArgs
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
		if i := ShellScriptIndex(rest); i >= 0 {
			// A dynamic script is opaque here. A literal one is classified recursively by ClassifyLarkAt after its own
			// assignments have been normalized; checking its expansions again here would lose those literal bindings.
			unknown = unknown || dynamic[offset+i]
		}
		return !unknown
	})
	return unknown
}
