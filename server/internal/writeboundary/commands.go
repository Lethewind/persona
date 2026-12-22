package writeboundary

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/shellread"
)

func (c *shellCheck) invoke(words []shellWord, state *shellState, depth int) {
	if c.first.Action() != Pass || len(words) == 0 {
		return
	}
	if depth > maxShellDepth || words[0].dynamic || words[0].text == "" {
		c.refuse("unverified shell executable", words[0].text)
		return
	}
	name := strings.TrimPrefix(words[0].text, "=") // zsh's =name expands to an executable on PATH.
	executable := filepath.Base(name)
	if executable != name && !trustedExecutableLocation(filepath.Dir(name)) {
		c.refuse("unverified shell executable", name)
		return
	}
	args := words[1:]
	switch executable {
	case "git":
		if sub, ok := readOnlyGit(args); !ok {
			c.refuse("Git command can write", "git "+sub)
		}
	case "gh":
		if !readOnlyGH(args) {
			c.refuse("unverified GitHub CLI command", operation("gh", args))
		}
	case "sh", "bash", "dash", "zsh", "ksh":
		if len(args) < 2 || args[0].dynamic || args[1].dynamic || !slices.Contains([]string{"-c", "-lc", "-cl"}, args[0].text) {
			c.refuse("unverified shell script", executable)
			return
		}
		child := state.fork()
		// A new shell reads inherited environment. Local constants from the parent are not necessarily exported.
		child.vars = map[string]string{"HOME": c.home}
		if state.vars["HOME"] != c.home {
			delete(child.vars, "HOME")
		}
		c.script(args[1].text, child, depth+1)
	case "eval":
		if dynamicWords(args) {
			c.refuse("unverified shell script", executable)
			return
		}
		c.script(strings.Join(wordValues(args), " "), state, depth+1)
	case "command":
		if rest, queryOnly, ok := stripCommandOptions(args); ok {
			if queryOnly {
				return
			}
			if len(rest) != 0 {
				c.invoke(rest, state, depth+1)
			}
			return
		}
		c.refuse("unverified shell command", executable)
	case "nice":
		if rest, ok := stripNiceOptions(args); ok {
			if len(rest) != 0 {
				c.invoke(rest, state, depth+1)
			}
			return
		}
		c.refuse("unverified shell command", executable)
	case "timeout":
		if rest, ok := stripTimeoutOptions(args); ok {
			c.invoke(rest, state.fork(), depth+1)
			return
		}
		c.refuse("unverified shell command", executable)
	case "builtin", "exec", "nohup":
		if len(args) > 0 && args[0].text == "--" && !args[0].dynamic {
			args = args[1:]
		}
		if len(args) != 0 {
			c.invoke(args, state, depth+1)
		}
	case "env":
		c.environment(args, state, depth)
	case "cd":
		c.changeDirectory(args, state)
	case "echo", "true", "false", "test", "[", ":":
		return
	case "printf":
		if len(args) > 0 && (args[0].dynamic || strings.HasPrefix(args[0].text, "-v")) {
			c.refuse("unverified shell variable write", executable)
		}
	case "tee", "touch", "mkdir", "rmdir", "rm", "mv", "cp", "sed":
		c.fileCommand(executable, args, state)
	default:
		if !readOnlyUtility(executable, args) {
			c.refuse("unverified shell command", executable)
		}
	}
}

func trustedExecutableLocation(dir string) bool {
	return slices.Contains([]string{"/bin", "/sbin", "/usr/bin", "/usr/sbin", "/usr/local/bin", "/opt/homebrew/bin"}, dir)
}

func wordValues(words []shellWord) []string {
	values := make([]string, len(words))
	for i, word := range words {
		values[i] = word.text
	}
	return values
}

func dynamicWords(words []shellWord) bool {
	return slices.ContainsFunc(words, func(word shellWord) bool { return word.dynamic })
}

func operation(executable string, words []shellWord) string {
	var names []string
	for _, word := range words {
		if word.dynamic || strings.HasPrefix(word.text, "-") {
			break
		}
		names = append(names, word.text)
		if len(names) == 2 {
			break
		}
	}
	return strings.TrimSpace(executable + " " + strings.Join(names, " "))
}

func (c *shellCheck) environment(args []shellWord, state *shellState, depth int) {
	unsetVar := func(name string) bool {
		if !shellName.MatchString(name) {
			c.refuse("unverified environment wrapper", "env")
			return false
		}
		if name == "HOME" {
			state = state.fork()
			delete(state.vars, "HOME")
		}
		return true
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg.dynamic {
			c.refuse("unverified environment wrapper", "env")
			return
		}
		if arg.text == "--" {
			c.invoke(args[i+1:], state.fork(), depth+1)
			return
		}
		if arg.text == "-i" || arg.text == "--ignore-environment" {
			state = state.fork()
			delete(state.vars, "HOME")
			continue
		}
		if arg.text == "-u" || arg.text == "--unset" {
			if i+1 >= len(args) || args[i+1].dynamic {
				c.refuse("unverified environment wrapper", "env")
				return
			}
			i++
			if !unsetVar(args[i].text) {
				return
			}
			continue
		}
		if varName, ok := strings.CutPrefix(arg.text, "--unset="); ok {
			if !unsetVar(varName) {
				return
			}
			continue
		}
		if strings.HasPrefix(arg.text, "-u") && len(arg.text) > 2 {
			if !unsetVar(arg.text[2:]) {
				return
			}
			continue
		}
		name, _, assignment := strings.Cut(arg.text, "=")
		if assignment && shellName.MatchString(name) {
			if executableSetting(name) || name == "HOME" {
				c.refuse("shell execution configuration", name)
				return
			}
			continue
		}
		c.invoke(args[i:], state.fork(), depth+1)
		return
	}
}

var (
	shellName         = lazyre.New(`^[A-Za-z_][A-Za-z_0-9]*$`)
	niceIntRe         = lazyre.New(`^[+-]?[0-9]+$`)
	timeoutDurationRe = lazyre.New(`^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)[smhd]?$`)
	timeoutSignalRe   = lazyre.New(`^(?:[0-9]+|[A-Za-z][A-Za-z0-9+_-]*)$`)
)

func stripCommandOptions(args []shellWord) (rest []shellWord, queryOnly, ok bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a.dynamic {
			return nil, queryOnly, queryOnly
		}
		if a.text == "--" {
			return args[i+1:], queryOnly, true
		}
		if !strings.HasPrefix(a.text, "-") || a.text == "-" {
			return args[i:], queryOnly, true
		}
		for j := 1; j < len(a.text); j++ {
			switch a.text[j] {
			case 'p':
			case 'v', 'V':
				queryOnly = true
			default:
				return nil, false, false
			}
		}
	}
	return nil, queryOnly, true
}

func stripNiceOptions(args []shellWord) ([]shellWord, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a.dynamic {
			return nil, false
		}
		if a.text == "--" {
			return args[i+1:], true
		}
		if a.text == "-n" || a.text == "--adjustment" {
			if i+1 >= len(args) || args[i+1].dynamic || !niceIntRe.MatchString(args[i+1].text) {
				return nil, false
			}
			i++
			continue
		}
		if val, ok := strings.CutPrefix(a.text, "--adjustment="); ok {
			if !niceIntRe.MatchString(val) {
				return nil, false
			}
			continue
		}
		if strings.HasPrefix(a.text, "-n") && len(a.text) > 2 {
			if !niceIntRe.MatchString(a.text[2:]) {
				return nil, false
			}
			continue
		}
		if strings.HasPrefix(a.text, "-") && a.text != "-" {
			return nil, false
		}
		return args[i:], true
	}
	return nil, true
}

func stripTimeoutOptions(args []shellWord) ([]shellWord, bool) {
	i := 0
	for i < len(args) {
		a := args[i]
		if a.dynamic {
			return nil, false
		}
		if a.text == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a.text, "-") || a.text == "-" {
			break
		}
		if strings.HasPrefix(a.text, "--") {
			flag, val, inline := strings.Cut(a.text, "=")
			switch flag {
			case "--preserve-status", "--foreground", "--verbose":
				if inline {
					return nil, false
				}
			case "--kill-after":
				if !inline {
					if i+1 >= len(args) || args[i+1].dynamic {
						return nil, false
					}
					i++
					val = args[i].text
				}
				if !timeoutDurationRe.MatchString(val) {
					return nil, false
				}
			case "--signal":
				if !inline {
					if i+1 >= len(args) || args[i+1].dynamic {
						return nil, false
					}
					i++
					val = args[i].text
				}
				if !timeoutSignalRe.MatchString(val) {
					return nil, false
				}
			default:
				return nil, false
			}
			i++
			continue
		}
		flags := a.text[1:]
		for j := 0; j < len(flags); j++ {
			switch flags[j] {
			case 'v':
			case 'k':
				var val string
				if j+1 < len(flags) {
					val = flags[j+1:]
				} else {
					if i+1 >= len(args) || args[i+1].dynamic {
						return nil, false
					}
					i++
					val = args[i].text
				}
				if !timeoutDurationRe.MatchString(val) {
					return nil, false
				}
				j = len(flags)
			case 's':
				var val string
				if j+1 < len(flags) {
					val = flags[j+1:]
				} else {
					if i+1 >= len(args) || args[i+1].dynamic {
						return nil, false
					}
					i++
					val = args[i].text
				}
				if !timeoutSignalRe.MatchString(val) {
					return nil, false
				}
				j = len(flags)
			default:
				return nil, false
			}
		}
		i++
	}
	if i+1 >= len(args) || args[i].dynamic || !timeoutDurationRe.MatchString(args[i].text) {
		return nil, false
	}
	return args[i+1:], true
}

// readOnlyGit accepts known subcommands and declines shell/config execution and file output options even on reads.
// An unrecognized subcommand can be a configured alias, including a shell alias.
func readOnlyGit(words []shellWord) (string, bool) {
	if dynamicWords(words) {
		return "with unresolved arguments", false
	}
	args := wordValues(words)
	for len(args) > 0 {
		option, _, inline := strings.Cut(args[0], "=")
		switch {
		case option == "-P", option == "--no-pager", option == "--no-optional-locks", option == "--no-replace-objects",
			option == "--literal-pathspecs", option == "--no-literal-pathspecs", option == "--no-lazy-fetch", option == "--no-advice",
			option == "--glob-pathspecs", option == "--noglob-pathspecs", option == "--icase-pathspecs", option == "--bare":
			args = args[1:]
		case option == "--version", option == "--help", option == "-v", option == "-h":
			return option, !inline && len(args) == 1
		case option == "-C", option == "--git-dir", option == "--work-tree", option == "--namespace":
			args = args[1:]
			if !inline && len(args) > 0 {
				args = args[1:]
			}
		case strings.HasPrefix(args[0], "-C") && len(args[0]) > 2:
			args = args[1:]
		default:
			return args[0], gitSubcommandReadOnly(args[0], args[1:])
		}
	}
	return "", true
}

type gitFlagPrefix struct {
	flag   string
	minLen int
}

var gitExecOrOutputFlags = []gitFlagPrefix{
	{"--output", len("--out")},
	{"--ext-diff", len("--ext")},
	{"--external-diff", len("--ext")},
	{"--textconv", len("--textc")},
	{"--open-files-in-pager", len("--op")},
	{"--exec", len("--exe")},
	{"--exec-path", len("--exec-p")},
}

var gitGrepLongValueFlags = []gitFlagPrefix{
	{"--after-context", len("--af")},
	{"--before-context", len("--be")},
	{"--context", len("--con")},
	{"--max-count", len("--max-c")},
	{"--max-depth", len("--max-d")},
	{"--parent-basename", len("--pa")},
	{"--threads", len("--th")},
}

func gitSubcommandReadOnly(sub string, args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		flag, _, inline := strings.Cut(arg, "=")
		if strings.HasPrefix(flag, "--") && slices.ContainsFunc(gitExecOrOutputFlags, func(unsafe gitFlagPrefix) bool {
			return len(flag) >= unsafe.minLen && strings.HasPrefix(unsafe.flag, flag)
		}) {
			return false
		}
		if sub == "grep" {
			openPager, takesNext := inspectGitGrepShortFlag(arg)
			if openPager {
				return false
			}
			if takesNext || (!inline && strings.HasPrefix(flag, "--") && slices.ContainsFunc(gitGrepLongValueFlags, func(opt gitFlagPrefix) bool {
				return len(flag) >= opt.minLen && strings.HasPrefix(opt.flag, flag)
			})) {
				i++
			}
		}
	}
	switch sub {
	case "version":
		return len(args) == 0 || (len(args) == 1 && args[0] == "--build-options")
	case "status", "log", "diff", "diff-tree", "diff-index", "diff-files", "range-diff", "show", "rev-parse", "ls-files", "blame",
		"merge-base", "describe", "ls-tree", "grep", "rev-list", "shortlog", "show-ref", "name-rev", "for-each-ref", "cherry",
		"count-objects", "show-branch", "check-ignore", "check-attr", "var", "annotate":
		return true
	case "cat-file":
		return gitCatFileReadOnly(args)
	case "config":
		return gitConfigReadOnly(args)
	case "remote":
		return gitRemoteReadOnly(args)
	case "reflog":
		return len(args) == 0 || (args[0] != "expire" && args[0] != "delete" && args[0] != "drop" && args[0] != "write")
	case "symbolic-ref":
		return gitSymbolicRefReadOnly(args)
	case "submodule":
		return gitSubmoduleReadOnly(args)
	case "notes":
		return gitNotesReadOnly(args)
	case "branch":
		return refList(args, "l", "arviq", []string{"--all", "--remotes", "--verbose", "--show-current", "--quiet"}, false)
	case "tag":
		return refList(args, "l", "i", nil, true)
	case "worktree":
		return len(args) > 0 && args[0] == "list"
	case "stash":
		return len(args) > 0 && (args[0] == "list" || args[0] == "show")
	}
	return false
}

// inspectGitGrepShortFlag scans a git grep short-option bundle for -O
// (--open-files-in-pager) and reports whether the bundle consumes the next
// argument as a required option value (-e, -f, -A, -B, -C, -m).
func inspectGitGrepShortFlag(arg string) (openPager, takesNext bool) {
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") || len(arg) <= 1 {
		return false, false
	}
	bundle := arg[1:]
	for i := 0; i < len(bundle); i++ {
		switch bundle[i] {
		case 'O':
			return true, false
		case 'e', 'f', 'A', 'B', 'C', 'm':
			return false, i == len(bundle)-1
		}
	}
	return false, false
}

func gitConfigReadOnly(args []string) bool {
	if len(args) == 0 {
		return false
	}
	sub := ""
	mode := ""
	start := 0
	if args[0] == "list" || args[0] == "get" {
		sub = args[0]
		mode = args[0]
		start = 1
	}
	posCount := 0
	afterEnd := false
	for i := start; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && arg != "-" {
			if strings.HasPrefix(arg, "--") {
				flag, val, inline := strings.Cut(arg, "=")
				switch flag {
				case "--list", "--get", "--get-all", "--get-regexp", "--get-urlmatch":
					if inline || sub != "" || mode != "" {
						return false
					}
					mode = flag
				case "--system", "--global", "--local", "--worktree", "--includes", "--no-includes",
					"--null", "--name-only", "--show-origin", "--show-scope",
					"--bool", "--int", "--bool-or-int", "--bool-or-str", "--path", "--expiry-date", "--no-type",
					"--fixed-value":
					if inline {
						return false
					}
				case "--all", "--regexp", "--show-names":
					if inline || sub != "get" {
						return false
					}
				case "--file", "--blob", "--type", "--default":
					if inline {
						if val == "" {
							return false
						}
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
				case "--url", "--value":
					if sub != "get" {
						return false
					}
					if inline {
						if val == "" {
							return false
						}
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
				default:
					return false
				}
				continue
			}
			flags := arg[1:]
			for j := 0; j < len(flags); j++ {
				switch flags[j] {
				case 'l':
					if sub != "" || mode != "" {
						return false
					}
					mode = "-l"
				case 'z':
				case 'f', 't':
					if j+1 == len(flags) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(flags)
				default:
					return false
				}
			}
			continue
		}
		posCount++
	}
	switch mode {
	case "-l", "--list", "list":
		return posCount == 0
	case "--get", "--get-all", "--get-regexp", "--get-urlmatch", "get":
		return posCount >= 1
	default:
		return false
	}
}

func isPlainDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func gitSubmoduleReadOnly(args []string) bool {
	i := 0
	for i < len(args) && (args[i] == "-q" || args[i] == "--quiet") {
		i++
	}
	if i >= len(args) {
		return false
	}
	switch args[i] {
	case "status":
		for i++; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				return true
			}
			if strings.HasPrefix(arg, "-") {
				switch arg {
				case "-q", "--quiet", "--cached", "--recursive":
				default:
					return false
				}
			}
		}
		return true
	case "summary":
		for i++; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				return true
			}
			if strings.HasPrefix(arg, "-") {
				switch {
				case arg == "--cached", arg == "--files":
				case arg == "-n", arg == "--summary-limit":
					if i+1 >= len(args) || !isPlainDigits(args[i+1]) {
						return false
					}
					i++
				case strings.HasPrefix(arg, "-n") && len(arg) > 2:
					if !isPlainDigits(arg[2:]) {
						return false
					}
				case strings.HasPrefix(arg, "--summary-limit="):
					if !isPlainDigits(strings.TrimPrefix(arg, "--summary-limit=")) {
						return false
					}
				default:
					return false
				}
			}
		}
		return true
	default:
		return false
	}
}

func gitNotesReadOnly(args []string) bool {
	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--ref" {
			if i+1 >= len(args) {
				return false
			}
			i += 2
			continue
		}
		if val, ok := strings.CutPrefix(arg, "--ref="); ok {
			if val == "" {
				return false
			}
			i++
			continue
		}
		break
	}
	if i >= len(args) {
		return false
	}
	sub := args[i]
	rest := args[i+1:]
	switch sub {
	case "get-ref":
		return len(rest) == 0
	case "list", "show":
		posCount := 0
		afterEnd := false
		for _, arg := range rest {
			if !afterEnd && arg == "--" {
				afterEnd = true
				continue
			}
			if !afterEnd && strings.HasPrefix(arg, "-") {
				return false
			}
			posCount++
		}
		return posCount <= 1
	default:
		return false
	}
}

func gitRemoteReadOnly(args []string) bool {
	if len(args) > 0 && (args[0] == "-v" || args[0] == "--verbose") {
		args = args[1:]
	}
	return len(args) == 0 || args[0] == "get-url" || args[0] == "show"
}

func gitCatFileReadOnly(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return true
		}
		flag, _, _ := strings.Cut(arg, "=")
		if flag == "--filters" || strings.HasPrefix(flag, "--filter") {
			return false
		}
	}
	return true
}

func gitSymbolicRefReadOnly(args []string) bool {
	posCount := 0
	afterEnd := false
	for _, arg := range args {
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") {
			switch arg {
			case "-q", "--quiet", "--short", "--no-recurse", "--recurse":
			default:
				return false
			}
			continue
		}
		posCount++
	}
	return posCount <= 1
}

func allShortFlagsIn(arg, allowed string) bool {
	if allowed == "" || len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	for i := 1; i < len(arg); i++ {
		if strings.IndexByte(allowed, arg[i]) < 0 {
			return false
		}
	}
	return true
}

func tagListNFlag(arg string) bool {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	i := 1
	for i < len(arg) && (arg[i] == 'l' || arg[i] == 'i') {
		i++
	}
	if i >= len(arg) || arg[i] != 'n' {
		return false
	}
	for i++; i < len(arg); i++ {
		if arg[i] < '0' || arg[i] > '9' {
			return false
		}
	}
	return true
}

func refList(args []string, shortListChars, shortBoolChars string, extras []string, allowTagAnnotation bool) bool {
	list := false
	hasPositional := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-l", "--list":
			list = true
		case "--":
			if i+1 < len(args) {
				hasPositional = true
			}
			return !hasPositional || list
		case "--color", "--no-color", "--ignore-case", "--no-abbrev", "--no-column", "--omit-empty":
		case "--format", "--sort":
			if i+1 >= len(args) {
				return false
			}
			i++
		default:
			if allowTagAnnotation && tagListNFlag(arg) {
				list = true
				continue
			}
			if allShortFlagsIn(arg, shortListChars+shortBoolChars) {
				if strings.ContainsAny(arg[1:], shortListChars) {
					list = true
				}
				continue
			}
			if slices.Contains(extras, arg) {
				continue
			}
			flag, _, inline := strings.Cut(arg, "=")
			switch flag {
			case "--merged", "--no-merged", "--contains", "--no-contains", "--points-at":
				list = true
				continue
			case "--abbrev", "--column":
				continue
			case "--format", "--sort", "--color":
				if inline {
					continue
				}
			}
			if strings.HasPrefix(arg, "-") {
				return false
			}
			hasPositional = true
		}
	}
	return !hasPositional || list
}

func readOnlyGH(words []shellWord) bool {
	if dynamicWords(words) || len(words) < 1 {
		return false
	}
	args := wordValues(words)
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		return true
	}
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		switch args[0] {
		case "api", "pr", "issue", "repo", "run", "workflow", "release", "search", "auth", "label", "gist", "status",
			"project", "ruleset", "cache", "alias", "extension":
			return true
		}
	}
	return shellread.GitHubQuery(args)
}

func readOnlyUtility(command string, args []shellWord) bool {
	switch command {
	case "cat", "head", "tail", "ls", "pwd", "wc", "nl", "cut", "tr", "basename", "dirname", "realpath",
		"stat", "uname", "whoami", "id", "which", "whereis", "type", "readlink", "diff", "cmp",
		"sha1sum", "sha224sum", "sha256sum", "sha384sum", "sha512sum", "shasum", "b2sum", "md5sum", "md5", "cksum",
		"paste", "hexdump", "od", "nproc", "uptime", "free", "df", "du", "ps", "pgrep",
		"column", "fold", "expand", "unexpand", "fmt", "rev", "strings", "tac", "comm",
		"grep", "egrep", "fgrep",
		"sw_vers", "groups", "getconf", "seq", "expr", "join", "printenv":
		return true
	case "date":
		return safeDate(args)
	}
	if dynamicWords(args) {
		return false
	}
	values := wordValues(args)
	switch command {
	case "file":
		return readOnlyFileArgs(values)
	case "rg":
		return readOnlyGrepArgs(values)
	case "sort":
		return sortReadOnlyArgs(args)
	case "uniq":
		paths, ok := uniqReadOnlyOperands(args)
		return ok && len(paths) <= 1
	case "find":
		return lacksOptionPrefix(values, "-delete", "-exec", "-ok", "-fprint", "-fprintf", "-fls")
	case "fd", "fdfind":
		return shellread.FdReads(values)
	case "jq":
		return lacksOptionPrefix(values, "--run-tests")
	case "tree":
		_, ok := fileOperandsWithArgs(args, "aAcCdDfFhiJlnNpqQrstuUvx", "LIP", []string{
			"--dirsfirst", "--filesfirst", "--noreport", "--gitignore", "--prune", "--si", "--du",
			"--ignore-case", "--matchdirs", "--inodes", "--device", "--nolinks",
		}, []string{"--filelimit", "--sort", "--timefmt", "--charset"})
		return ok
	case "awk":
		return shellread.AwkReads(values)
	case "yq":
		return shellread.YqReads(values)
	case "lsof":
		return shellread.LsofQuery(append([]string{command}, values...))
	case "hostname":
		return shellread.HostnameReads(values)
	}
	return false
}

func sortReadOnlyArgs(args []shellWord) bool {
	const (
		sortShortBool = "bCcdfghiMmnRrsuVz"
		sortShortVal  = "ktS"
	)
	sortLongVal := []string{"--key", "--field-separator", "--parallel", "--buffer-size", "--batch-size", "--sort"}
	normalized := make([]shellWord, 0, len(args))
	options := true
	expectVal := false
	for _, w := range args {
		if w.dynamic {
			return false
		}
		if expectVal {
			expectVal = false
			normalized = append(normalized, w)
			continue
		}
		if options && w.text == "--" {
			options = false
		} else if options && strings.HasPrefix(w.text, "--") {
			flag, val, inline := strings.Cut(w.text, "=")
			if flag == "--check" && inline {
				switch val {
				case "quiet", "silent", "diagnose-first":
					normalized = append(normalized, shellWord{text: "--check"})
					continue
				default:
					return false
				}
			}
			if !inline && slices.Contains(sortLongVal, flag) {
				expectVal = true
			}
		} else if options && strings.HasPrefix(w.text, "-") && len(w.text) > 1 {
			flags := w.text[1:]
			for j := 0; j < len(flags); j++ {
				if strings.IndexByte(sortShortVal, flags[j]) >= 0 {
					if j+1 == len(flags) {
						expectVal = true
					}
					break
				}
			}
		}
		normalized = append(normalized, w)
	}
	_, ok := fileOperandsWithArgs(normalized, sortShortBool, sortShortVal, []string{
		"--reverse", "--unique", "--numeric-sort", "--version-sort", "--human-numeric-sort",
		"--general-numeric-sort", "--ignore-case", "--ignore-leading-blanks", "--ignore-nonprinting", "--dictionary-order",
		"--month-sort", "--stable", "--zero-terminated", "--check", "--merge", "--debug", "--random-sort",
	}, sortLongVal)
	return ok
}

func uniqReadOnlyOperands(args []shellWord) ([]shellWord, bool) {
	var paths []shellWord
	options := true
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word.dynamic {
			return nil, false
		}
		if options && strings.HasPrefix(word.text, "-") && word.text != "-" {
			switch {
			case word.text == "--":
				options = false
			case strings.HasPrefix(word.text, "--"):
				flag, val, inline := strings.Cut(word.text, "=")
				switch flag {
				case "--count", "--repeated", "--ignore-case", "--unique", "--zero-terminated":
					if inline {
						return nil, false
					}
				case "--all-repeated":
					if inline && val != "none" && val != "prepend" && val != "separate" {
						return nil, false
					}
				case "--group":
					if inline && val != "separate" && val != "prepend" && val != "append" && val != "both" {
						return nil, false
					}
				case "--skip-fields", "--skip-chars", "--check-chars":
					if inline {
						if val == "" {
							return nil, false
						}
					} else {
						if i+1 >= len(args) || args[i+1].dynamic {
							return nil, false
						}
						i++
					}
				default:
					return nil, false
				}
			default:
				flags := word.text[1:]
				for j := 0; j < len(flags); j++ {
					ch := flags[j]
					if strings.IndexByte("cdDiuz", ch) >= 0 {
						continue
					}
					if strings.IndexByte("fsw", ch) >= 0 {
						if j+1 == len(flags) {
							if i+1 >= len(args) || args[i+1].dynamic {
								return nil, false
							}
							i++
						}
						break
					}
					return nil, false
				}
			}
		} else {
			paths = append(paths, word)
		}
	}
	return paths, true
}

var rgLongBool = map[string]bool{
	"--line-number": true, "--no-line-number": true, "--with-filename": true, "--no-filename": true,
	"--ignore-case": true, "--case-sensitive": true, "--smart-case": true, "--fixed-strings": true,
	"--invert-match": true, "--word-regexp": true, "--line-regexp": true, "--count": true,
	"--count-matches": true, "--files-with-matches": true, "--files-without-match": true,
	"--only-matching": true, "--quiet": true, "--no-messages": true, "--hidden": true,
	"--no-ignore": true, "--no-ignore-vcs": true, "--no-ignore-dot": true, "--no-ignore-global": true,
	"--no-ignore-parent": true, "--no-require-git": true, "--multiline": true, "--multiline-dotall": true,
	"--pcre2": true, "--heading": true, "--no-heading": true, "--column": true, "--vimgrep": true,
	"--json": true, "--stats": true, "--null": true, "--null-data": true, "--trim": true,
	"--text": true, "--binary": true, "--no-config": true, "--one-file-system": true,
	"--passthrough": true, "--passthru": true, "--glob-case-insensitive": true, "--include-zero": true,
	"--byte-offset": true, "--pretty": true, "--max-columns-preview": true,
	"--no-context-separator": true, "--line-buffered": true, "--block-buffered": true,
	"--files": true, "--follow": true, "--no-follow": true, "--search-zip": true, "--unrestricted": true,
	"--unicode": true, "--no-unicode": true, "--crlf": true, "--no-crlf": true, "--mmap": true, "--no-mmap": true,
	"--no-column": true, "--stop-on-nonmatch": true, "--no-stats": true, "--type-list": true,
	"--no-ignore-messages": true, "--no-ignore-files": true, "--no-ignore-exclude": true,
}

var fileLongBool = map[string]bool{
	"--brief": true, "--checking-printout": true, "--debug": true, "--dereference": true,
	"--no-dereference": true, "--mime": true, "--mime-type": true, "--mime-encoding": true,
	"--keep-going": true, "--list": true, "--no-buffer": true, "--no-pad": true,
	"--preserve-date": true, "--raw": true, "--special-files": true, "--uncompress": true,
	"--uncompress-noreport": true, "--uncompress-norestore": true, "--print0": true,
	"--apple": true, "--extension": true, "--no-sandbox": true, "--version": true, "--help": true,
}

// argUnconsumed reports whether args[i] cannot have been consumed as the value of args[i-1].
func argUnconsumed(args []string, i int, shortBool, shortValue string, longBool map[string]bool) bool {
	if i == 0 {
		return true
	}
	prev := args[i-1]
	if !strings.HasPrefix(prev, "-") || prev == "-" {
		return true
	}
	if strings.HasPrefix(prev, "--") {
		return strings.Contains(prev, "=") || longBool[prev]
	}
	if len(prev) <= 1 {
		return false
	}
	for j := 1; j < len(prev); j++ {
		if strings.IndexByte(shortBool, prev[j]) >= 0 {
			continue
		}
		if strings.IndexByte(shortValue, prev[j]) >= 0 {
			return j+1 < len(prev)
		}
		return false
	}
	return true
}

func readOnlyFileArgs(args []string) bool {
	const fileShortBool = "bcdDEhiIklLnNprsSvzZ0"
	const fileShortValue = "eFfMmP"
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" && argUnconsumed(args, i, fileShortBool, fileShortValue, fileLongBool) {
			return true
		}
		if strings.HasPrefix(arg, "--") {
			flag, _, _ := strings.Cut(arg, "=")
			if len(flag) >= 3 && strings.HasPrefix("--compile", flag) {
				return false
			}
			continue
		}
		if len(arg) < 2 || arg[0] != '-' {
			continue
		}
		for j := 1; j < len(arg); j++ {
			if arg[j] == 'C' {
				return false
			}
			if strings.IndexByte(fileShortValue, arg[j]) >= 0 {
				break
			}
		}
	}
	return true
}

func readOnlyGrepArgs(args []string) bool {
	const rgShortBool = "nNHIisSFvwxcloqUPua0bp.Lhz"
	const rgShortValue = "ABCdeEfgjmMrtT"
	prevConsumed := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		canParse := prevConsumed || argUnconsumed(args, i, rgShortBool, rgShortValue, rgLongBool)
		prevConsumed = false
		if arg == "--" && canParse {
			return true
		}
		if (arg == "-e" || arg == "--regexp") && canParse {
			i++
			prevConsumed = true
			continue
		}
		if len(arg) > 2 && arg[0] == '-' && arg[1] != '-' && arg[len(arg)-1] == 'e' && canParse && allShortFlagsIn(arg[:len(arg)-1], rgShortBool) {
			i++
			prevConsumed = true
			continue
		}
		flag, _, inline := strings.Cut(arg, "=")
		if flag == "--pre" || flag == "--pre-glob" || flag == "--hostname-bin" || (inline && flag == "--engine") {
			return false
		}
	}
	return true
}

func safeDate(args []shellWord) bool {
	noSet := false
	hasInputFormat := false
	nonFormatPositionals := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg.dynamic || arg.text == "" {
			return false
		}
		switch {
		case arg.text == "--utc", arg.text == "--universal",
			arg.text == "--rfc-email", arg.text == "--rfc-2822",
			strings.HasPrefix(arg.text, "+"):
			continue
		case arg.text == "--iso-8601":
			continue
		case strings.HasPrefix(arg.text, "--iso-8601="):
			if validDateISOFormat(strings.TrimPrefix(arg.text, "--iso-8601=")) {
				continue
			}
			return false
		case strings.HasPrefix(arg.text, "--rfc-3339="):
			switch strings.TrimPrefix(arg.text, "--rfc-3339=") {
			case "date", "seconds", "ns":
				continue
			}
			return false
		case arg.text == "--rfc-3339":
			if i+1 >= len(args) || args[i+1].dynamic {
				return false
			}
			i++
			switch args[i].text {
			case "date", "seconds", "ns":
				continue
			}
			return false
		case arg.text == "--date", arg.text == "--reference":
			if i+1 >= len(args) || args[i+1].dynamic || args[i+1].text == "" {
				return false
			}
			i++
			continue
		case strings.HasPrefix(arg.text, "--date="), strings.HasPrefix(arg.text, "--reference="):
			_, val, _ := strings.Cut(arg.text, "=")
			if val == "" {
				return false
			}
			continue
		case strings.HasPrefix(arg.text, "-") && !strings.HasPrefix(arg.text, "--") && len(arg.text) > 1:
			for j := 1; j < len(arg.text); j++ {
				switch arg.text[j] {
				case 'u', 'R':
				case 'j':
					noSet = true
				case 'I':
					if !validDateISOFormat(arg.text[j+1:]) {
						return false
					}
					j = len(arg.text)
				case 'd', 'r', 'v', 'z', 'f':
					var val string
					if j+1 < len(arg.text) {
						val = arg.text[j+1:]
					} else {
						if i+1 >= len(args) || args[i+1].dynamic {
							return false
						}
						i++
						val = args[i].text
					}
					if val == "" {
						return false
					}
					if arg.text[j] == 'f' {
						hasInputFormat = true
					}
					j = len(arg.text)
				default:
					return false
				}
			}
			continue
		case !strings.HasPrefix(arg.text, "-"):
			nonFormatPositionals++
			continue
		default:
			return false
		}
	}
	if hasInputFormat || nonFormatPositionals > 0 {
		return noSet && nonFormatPositionals == 1
	}
	return true
}

func validDateISOFormat(format string) bool {
	switch format {
	case "", "d", "date", "h", "hours", "m", "minutes", "s", "seconds", "n", "ns":
		return true
	default:
		return false
	}
}

func lacksOptionPrefix(args []string, prefixes ...string) bool {
	for _, arg := range args {
		for _, prefix := range prefixes {
			if strings.HasPrefix(arg, prefix) {
				return false
			}
		}
	}
	return true
}
