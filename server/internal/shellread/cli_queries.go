package shellread

import (
	"net/netip"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	gwCmdNameRe    = lazyre.New(`^[A-Za-z0-9._-]+$`)
	gwPsColsRe     = lazyre.New(`^[A-Za-z0-9_,=%: -]+$`)
	gwPsPIDsRe     = lazyre.New(`^[0-9]+(?:,[0-9]+)*$`)
	gwPsNameListRe = lazyre.New(`^[A-Za-z0-9_][A-Za-z0-9._-]*(?:,[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)
	gwPsSortKeyRe  = lazyre.New(`^[+-]?%?[a-z][a-z0-9_]*$`)
)

func isCommandLookupFlag(word string) (lookup, valid bool) {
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

func proveWhichArgs(args []string) bool {
	if len(args) == 0 || len(args) > 16 {
		return false
	}
	seenName := false
	for _, a := range args {
		if a == "-a" && !seenName {
			continue
		}
		if strings.HasPrefix(a, "-") || !gwCmdNameRe.MatchString(a) {
			return false
		}
		seenName = true
	}
	return seenName
}

func proveCommandVArgs(args []string) bool {
	if len(args) < 2 {
		return false
	}
	i := 0
	lookup := false
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		isLookup, valid := isCommandLookupFlag(a)
		if !valid {
			return false
		}
		lookup = lookup || isLookup
		i++
	}
	names := args[i:]
	if !lookup || len(names) == 0 || len(names) > 16 {
		return false
	}
	for _, a := range names {
		if strings.HasPrefix(a, "-") || !gwCmdNameRe.MatchString(a) {
			return false
		}
	}
	return true
}

func validPsCols(v string) bool {
	trimmed := strings.TrimSpace(v)
	return trimmed != "" && !strings.HasPrefix(trimmed, "-") && gwPsColsRe.MatchString(v)
}

func validPsSort(v string) bool {
	if v == "" {
		return false
	}
	for _, part := range strings.Split(v, ",") {
		if !gwPsSortKeyRe.MatchString(part) {
			return false
		}
	}
	return true
}

func provePsArgs(args []string) bool {
	if len(args) == 0 {
		return true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--no-headers", "--no-header", "--forest":
				if inline {
					return false
				}
			case "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !validPsCols(val) {
					return false
				}
			case "--pid", "--ppid":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !gwPsPIDsRe.MatchString(val) {
					return false
				}
			case "--user", "--group":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !gwPsNameListRe.MatchString(val) {
					return false
				}
			case "--sort":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !validPsSort(val) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if a == "-u" || a == "-U" || a == "-G" || a == "-C" {
			// Accept -u/-U/-G/-C only as standalone flags with a separate user/group/command list;
			// bundled/attached forms like -auxe, -ue, or -Ce fall back to BSD `e` (env dump) in procps-ng/FreeBSD.
			if i+1 >= len(args) || !gwPsNameListRe.MatchString(args[i+1]) {
				return false
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			// POSIX dashed flags only: reject macOS/BSD -E (environment dump) and unknown flags.
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'e', 'f', 'A', 'a', 'x', 'w', 'H', 'L', 'l':
				case 'o':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !validPsCols(val) {
						return false
					}
					j = len(a)
				case 'p':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !gwPsPIDsRe.MatchString(val) {
						return false
					}
					j = len(a)
				default:
					return false
				}
			}
			continue
		}
		switch a {
		case "aux", "auxw", "auxww", "auxf", "auxfw", "auxfww", "ax", "axw", "axww", "axf", "axfw", "axfww":
		case "axo", "axwo", "axwwo":
			if i+1 >= len(args) || !validPsCols(args[i+1]) {
				return false
			}
			i++
		default:
			// Accept purely numeric positional PIDs (e.g., `ps -o pid,comm 1234`, `ps 1234`);
			// reject BSD `e` (environment dump, e.g., `ps auxe`, `ps eww`, `ps e`) and all other unknown flags.
			if !digits(a) {
				return false
			}
		}
	}
	return true
}

// JqFilterWithExpr reports whether w is a safe stdin jq stage carrying an explicit
// filter expression (never an implicit `.`), suitable as the prefix before file operands.
func JqFilterWithExpr(w []string) bool {
	return len(w) > 0 && w[0] == "jq" && stdinJq(w[1:], true)
}

// stdinJq permits jq as a pure query filter with safe query/formatting flags
// (blocking --run-tests, -f/--from-file, -L/--library-path, --rawfile,
// --slurpfile, and --argfile), zero file operands, and a validated filter
// expression. When requireFilter is false, zero operands are permitted because
// jq defaults to the identity `.` filter on stdin.
func stdinJq(args []string, requireFilter bool) bool {
	// Deliberately excludes -L/--library-path, -f/--from-file, --run-tests,
	// --rawfile, --slurpfile, --argfile.
	const shortBool = "rceSMasjCRnb"
	afterEnd := false
	filterSeen := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && !filterSeen && strings.HasPrefix(a, "--") {
			switch a {
			case "--raw-output", "--compact-output", "--exit-status", "--sort-keys",
				"--monochrome-output", "--ascii-output", "--slurp", "--unbuffered",
				"--join-output", "--color-output", "--raw-input", "--tab", "--raw-output0",
				"--seq", "--stream", "--stream-errors", "--null-input", "--binary":
				continue
			case "--indent":
				if i+1 >= len(args) || !digits(args[i+1]) {
					return false
				}
				i++
				continue
			case "--arg", "--argjson":
				if i+2 >= len(args) || args[i+1] == "" || args[i+1] == "ENV" {
					return false
				}
				i += 2
				continue
			default:
				return false
			}
		}
		if !afterEnd && !filterSeen && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		if !filterSeen {
			if !isSafeJqFilterExpr(a) {
				return false
			}
			filterSeen = true
			continue
		}
		// Any positional argument after the filter is a file operand: rejected for Tier 0.
		return false
	}
	return filterSeen || !requireFilter
}

func CommandLookup(w []string) bool {
	if len(w) < 2 {
		return false
	}
	switch w[0] {
	case "which", "type":
		return proveWhichArgs(w[1:])
	case "command":
		return proveCommandVArgs(w[1:])
	}
	return false
}
func ProcessQuery(w []string) bool {
	if len(w) == 0 {
		return false
	}
	if w[0] == "ps" {
		return provePsArgs(w[1:])
	}
	if w[0] == "docker" && len(w) > 1 {
		if w[1] == "ps" || (w[1] == "container" && len(w) > 2 && (w[2] == "ls" || w[2] == "ps")) {
			return ContainerQuery(w)
		}
	}
	return false
}
func validYqOutputFormat(v string) bool {
	switch v {
	case "yaml", "y", "json", "j", "props", "p", "csv", "c", "tsv", "t", "xml", "x", "toml":
		return true
	default:
		return false
	}
}

func validYqInputFormat(v string) bool {
	switch v {
	case "auto", "yaml", "y", "json", "j", "props", "p", "csv", "c", "tsv", "t", "xml", "x", "toml", "ini":
		return true
	default:
		return false
	}
}

func isGuardedYqDotfile(expr string) bool {
	n := strings.ToLower(strings.TrimSpace(expr))
	switch {
	case n == ".env", strings.HasPrefix(n, ".env."), strings.HasSuffix(n, ".env"),
		strings.HasSuffix(n, ".cred"), strings.HasSuffix(n, ".creds"),
		strings.HasSuffix(n, ".pem"), strings.HasSuffix(n, ".key"),
		strings.HasSuffix(n, ".p12"), strings.HasSuffix(n, ".pfx"),
		strings.HasSuffix(n, ".keychain"),
		n == ".netrc", n == ".npmrc", n == ".pypirc", n == ".claude.json",
		n == ".ssh", n == ".aws", n == ".gnupg", n == ".docker", n == ".kube",
		n == ".persona", n == ".claude", n == ".codex":
		return true
	}
	return false
}

func parseYqFilter(args []string) ([]string, bool) {
	i := 0
	seenSub := false
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !seenSub && (a == "eval" || a == "e") {
			seenSub = true
			i++
			continue
		}
		if strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--unwrapScalar", "--prettyPrint", "--no-colors", "--colors", "--no-doc",
				"--exit-status", "--compact-output", "--raw-output", "--sort-keys", "--monochrome-output":
				if inline {
					return nil, false
				}
			case "--output-format":
				if !inline {
					if i+1 >= len(args) {
						return nil, false
					}
					i++
					val = args[i]
				}
				if !validYqOutputFormat(val) {
					return nil, false
				}
			case "--input-format":
				if !inline {
					if i+1 >= len(args) {
						return nil, false
					}
					i++
					val = args[i]
				}
				if !validYqInputFormat(val) {
					return nil, false
				}
			case "--indent":
				if !inline {
					if i+1 >= len(args) {
						return nil, false
					}
					i++
					val = args[i]
				}
				if !digits(val) {
					return nil, false
				}
			default:
				return nil, false
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'r', 'P', 'M', 'C', 'N', 'e', 'c':
				case 'o', 'p', 'I':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return nil, false
						}
						i++
						val = args[i]
					} else if strings.HasPrefix(val, "=") {
						val = val[1:]
					}
					switch a[j] {
					case 'o':
						if !validYqOutputFormat(val) {
							return nil, false
						}
					case 'p':
						if !validYqInputFormat(val) {
							return nil, false
						}
					case 'I':
						if !digits(val) {
							return nil, false
						}
					}
					j = len(a)
				default:
					return nil, false
				}
			}
			i++
			continue
		}
		break
	}
	if i >= len(args) || !strings.HasPrefix(args[i], ".") || isGuardedYqDotfile(args[i]) || !isSafeYqFilterExpr(args[i]) {
		return nil, false
	}
	return args[i+1:], true
}

func YqQuery(w []string) bool {
	if len(w) < 2 || w[0] != "yq" {
		return false
	}
	rest, ok := parseYqFilter(w[1:])
	return ok && len(rest) == 0
}

// YqReads reports whether yq args run a safe read-only projection over stdin or file operands.
func YqReads(args []string) bool {
	rest, ok := parseYqFilter(args)
	if !ok {
		return false
	}
	afterEnd := false
	for _, f := range rest {
		if !afterEnd && f == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(f, "-") && f != "-" {
			return false
		}
		if strings.ContainsRune(f, 0) {
			return false
		}
	}
	return true
}

// Consume a required flag argument exactly once, including the inline form.
// A following option must never disappear into a missing value.
func optionValue(w []string, i *int) (string, string, bool) {
	k, v, inline := strings.Cut(w[*i], "=")
	if !inline {
		if *i+1 >= len(w) {
			return k, "", false
		}
		*i++
		v = w[*i]
	}
	return k, v, v != "" && !strings.HasPrefix(v, "-")
}

func safeSince(s string) bool {
	if digits(s) {
		return true
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d >= 0
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

func dockerFilter(v string) bool {
	k, val, ok := strings.Cut(v, "=")
	return ok && BareName(k) && val != ""
}

var (
	dockerProjection = lazyre.New("^(?:table )?[{][{][.][A-Za-z0-9_.]+[}][}]((?:[\\t :|-]|\\\\t)+[{][{][.][A-Za-z0-9_.]+[}][}])*$")
	dockerRegistryRe = lazyre.New("^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?(?::[0-9]{1,5})?$")
	dockerRepoSegRe  = lazyre.New("^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*$")
	dockerTagRe      = lazyre.New("^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$")
	dockerDigestRe   = lazyre.New("^(?:sha256:[0-9a-fA-F]{64}|sha384:[0-9a-fA-F]{96}|sha512:[0-9a-fA-F]{128})$")
)

func validDockerImageRef(s string) bool {
	if s == "" || len(s) > 256 || strings.Contains(s, "..") {
		return false
	}
	nameTag, digest, hasDigest := strings.Cut(s, "@")
	if hasDigest && !dockerDigestRe.MatchString(digest) {
		return false
	}
	repo := nameTag
	lastSlash := strings.LastIndexByte(nameTag, '/')
	if colon := strings.LastIndexByte(nameTag, ':'); colon > lastSlash {
		if !dockerTagRe.MatchString(nameTag[colon+1:]) {
			return false
		}
		repo = nameTag[:colon]
	}
	if repo == "" || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") {
		return false
	}
	parts := strings.Split(repo, "/")
	if len(parts) > 8 {
		return false
	}
	start := 0
	if len(parts) >= 2 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		if !dockerRegistryRe.MatchString(parts[0]) {
			return false
		}
		start = 1
	}
	for _, seg := range parts[start:] {
		if !dockerRepoSegRe.MatchString(seg) {
			return false
		}
	}
	return true
}

func validDockerProjection(v string) bool {
	if v == "json" || v == "table" {
		return true
	}
	lower := strings.ToLower(v)
	return dockerProjection.MatchString(v) && !strings.Contains(lower, "env") && !strings.Contains(lower, "config") && !strings.Contains(lower, "mounts")
}

func validDockerComposeStatus(v string) bool {
	switch v {
	case "paused", "restarting", "removing", "running", "dead", "created", "exited":
		return true
	default:
		return false
	}
}

func validDockerPortSpec(v string) bool {
	port, proto, hasProto := strings.Cut(v, "/")
	if !digits(port) {
		return false
	}
	if !hasProto {
		return true
	}
	return proto == "tcp" || proto == "udp" || proto == "sctp"
}

func ContainerQuery(w []string) bool {
	if len(w) < 2 || w[0] != "docker" {
		return false
	}
	cmd := w[1]
	startIdx := 2
	switch cmd {
	case "container":
		if len(w) < 3 || (w[2] != "ls" && w[2] != "ps") {
			return false
		}
		cmd, startIdx = "ps", 3
	case "image":
		if len(w) < 3 || w[2] != "ls" {
			return false
		}
		cmd, startIdx = "images", 3
	case "port":
		if len(w) != 3 && len(w) != 4 {
			return false
		}
		if !BareName(w[2]) {
			return false
		}
		return len(w) == 3 || validDockerPortSpec(w[3])
	case "network", "volume":
		if len(w) < 3 || w[2] != "ls" {
			return false
		}
		formatted := false
		for i := 3; i < len(w); i++ {
			switch w[i] {
			case "-q", "--quiet":
				continue
			case "--no-trunc":
				if cmd != "network" {
					return false
				}
				continue
			}
			if !strings.HasPrefix(w[i], "-") {
				return false
			}
			k, v, ok := optionValue(w, &i)
			if !ok {
				return false
			}
			switch k {
			case "-f", "--filter":
				if !dockerFilter(v) {
					return false
				}
			case "--format":
				if formatted || !validDockerProjection(v) {
					return false
				}
				formatted = true
			default:
				return false
			}
		}
		return true
	case "compose":
		subIdx := 2
		hasProject := false
		for subIdx < len(w) && strings.HasPrefix(w[subIdx], "-") {
			k, v, ok := optionValue(w, &subIdx)
			if !ok || (k != "-p" && k != "--project-name") || !BareName(v) {
				return false
			}
			hasProject = true
			subIdx++
		}
		if subIdx >= len(w) {
			return false
		}
		switch w[subIdx] {
		case "version":
			if hasProject {
				return false
			}
			formatted := false
			for i := subIdx + 1; i < len(w); i++ {
				if w[i] == "--short" {
					continue
				}
				if !strings.HasPrefix(w[i], "-") {
					return false
				}
				k, v, ok := optionValue(w, &i)
				if !ok || (k != "-f" && k != "--format") || formatted || (v != "json" && v != "pretty") {
					return false
				}
				formatted = true
			}
			return true
		case "ls":
			if hasProject {
				return false
			}
			formatted := false
			for i := subIdx + 1; i < len(w); i++ {
				switch w[i] {
				case "-a", "--all", "-q", "--quiet", "-aq", "-qa":
					continue
				}
				if !strings.HasPrefix(w[i], "-") {
					return false
				}
				k, v, ok := optionValue(w, &i)
				if !ok {
					return false
				}
				switch k {
				case "--filter":
					if !dockerFilter(v) {
						return false
					}
				case "--format":
					if formatted || !validDockerProjection(v) {
						return false
					}
					formatted = true
				default:
					return false
				}
			}
			return true
		case "ps":
			formatted := false
			for i := subIdx + 1; i < len(w); i++ {
				switch w[i] {
				case "-a", "--all", "-q", "--quiet", "-aq", "-qa", "--services", "--no-trunc",
					"--orphans", "--orphans=true", "--orphans=false":
					continue
				}
				if !strings.HasPrefix(w[i], "-") {
					if !BareName(w[i]) {
						return false
					}
					continue
				}
				k, v, ok := optionValue(w, &i)
				if !ok {
					return false
				}
				switch k {
				case "--status":
					if !validDockerComposeStatus(v) {
						return false
					}
				case "--filter":
					if !dockerFilter(v) {
						return false
					}
				case "--format":
					if formatted || !validDockerProjection(v) {
						return false
					}
					formatted = true
				default:
					return false
				}
			}
			return true
		case "logs":
			for i := subIdx + 1; i < len(w); i++ {
				switch w[i] {
				case "-t", "--timestamps", "--no-color", "--no-log-prefix":
					continue
				}
				if !strings.HasPrefix(w[i], "-") {
					if !BareName(w[i]) {
						return false
					}
					continue
				}
				if v, ok := strings.CutPrefix(w[i], "-n"); ok && v != "" && !strings.HasPrefix(v, "=") {
					if !digits(v) && v != "all" {
						return false
					}
					continue
				}
				k, v, ok := optionValue(w, &i)
				if !ok {
					return false
				}
				switch k {
				case "--tail", "-n":
					if !digits(v) && v != "all" {
						return false
					}
				case "--since", "--until":
					if !safeSince(v) {
						return false
					}
				default:
					return false
				}
			}
			return true
		default:
			return false
		}
	case "ps", "images", "logs", "inspect", "version", "info", "stats":
	default:
		return false
	}
	formatted, noStream := false, false
	operands := 0
	for i := startIdx; i < len(w); i++ {
		switch w[i] {
		case "--no-stream":
			if cmd != "stats" {
				return false
			}
			noStream = true
		case "-a", "--all", "-q", "--quiet", "-aq", "-qa", "--no-trunc":
			if cmd != "ps" && cmd != "images" && cmd != "stats" {
				return false
			}
		case "-l", "--latest", "-s", "--size":
			if cmd != "ps" {
				return false
			}
		case "-t", "--timestamps", "--details":
			if cmd != "logs" {
				return false
			}
		case "--digests":
			if cmd != "images" {
				return false
			}
		default:
			if !strings.HasPrefix(w[i], "-") {
				if !BareName(w[i]) && !((cmd == "images" || cmd == "inspect") && validDockerImageRef(w[i])) {
					return false
				}
				operands++
				continue
			}
			if cmd == "logs" || cmd == "ps" {
				if v, ok := strings.CutPrefix(w[i], "-n"); ok && v != "" && !strings.HasPrefix(v, "=") {
					if !digits(v) && !(cmd == "logs" && v == "all") {
						return false
					}
					continue
				}
			}
			k, v, ok := optionValue(w, &i)
			if !ok {
				return false
			}
			switch k {
			case "--tail":
				if cmd != "logs" || (!digits(v) && v != "all") {
					return false
				}
			case "--last":
				if cmd != "ps" || !digits(v) {
					return false
				}
			case "-n":
				if (cmd != "logs" && cmd != "ps") || (!digits(v) && !(cmd == "logs" && v == "all")) {
					return false
				}
			case "--since", "--until":
				if cmd != "logs" || !safeSince(v) {
					return false
				}
			case "--filter":
				if (cmd != "ps" && cmd != "images") || !dockerFilter(v) {
					return false
				}
			case "--format", "-f":
				if k == "-f" && (cmd == "ps" || cmd == "images") {
					if !dockerFilter(v) {
						return false
					}
					continue
				}
				if k == "-f" && cmd != "inspect" {
					return false
				}
				if formatted || cmd == "logs" {
					return false
				}
				formatted = true
				if cmd == "inspect" {
					switch v {
					case "{{.State.Status}}", "{{.State.Health.Status}}", "{{.State.Running}}",
						"{{.State.ExitCode}}", "{{.State.StartedAt}}", "{{.State.FinishedAt}}",
						"{{.State.OOMKilled}}", "{{.State.Pid}}", "{{.RestartCount}}",
						"{{.Name}}", "{{.Image}}", "{{.Id}}", "{{.Created}}":
					default:
						return false
					}
				} else if !validDockerProjection(v) {
					return false
				}
			default:
				return false
			}
		}
	}
	switch cmd {
	case "stats":
		return noStream
	case "inspect":
		return formatted && operands > 0
	case "logs":
		return operands == 1
	}
	return true
}

var (
	kubeSortPathRe   = lazyre.New(`^\.[A-Za-z0-9_.\[\]-]+$`)
	kubeLabelKeyRe   = lazyre.New(`^[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,251}[A-Za-z0-9])?(?:/[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?)?$`)
	kubeAPIVersionRe = lazyre.New(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?:/[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?)?$`)
)

func isKubeBoolFlag(arg, flag string) bool {
	return arg == flag || arg == flag+"=true" || arg == flag+"=false"
}

func validKubeLabelColumns(v string) bool {
	if v == "" {
		return false
	}
	for _, part := range strings.Split(v, ",") {
		if !kubeLabelKeyRe.MatchString(part) {
			return false
		}
	}
	return true
}

func validKubeVerbs(v string) bool {
	if v == "" {
		return false
	}
	for _, part := range strings.Split(v, ",") {
		if !BareName(part) {
			return false
		}
	}
	return true
}

func KubeQuery(w []string) bool {
	if len(w) < 2 || w[0] != "kubectl" {
		return false
	}
	for _, arg := range w[1:] {
		lower := strings.ToLower(arg)
		if strings.Contains(lower, "secret") || strings.Contains(lower, "template") || strings.Contains(lower, "file") || strings.Contains(arg, "..") {
			return false
		}
		for _, part := range strings.FieldsFunc(lower, func(r rune) bool { return strings.ContainsRune(",./=:", r) }) {
			if strings.TrimSpace(part) == "sec" {
				return false
			}
		}
	}
	subIdx := 1
	for subIdx < len(w) && strings.HasPrefix(w[subIdx], "-") {
		k, v, ok := optionValue(w, &subIdx)
		if !ok || (k != "-n" && k != "--namespace") || !BareName(v) {
			return false
		}
		subIdx++
	}
	if subIdx >= len(w) {
		return false
	}
	hasNS := subIdx > 1
	sub := w[subIdx]
	switch sub {
	case "config":
		if hasNS || subIdx+1 >= len(w) {
			return false
		}
		switch w[subIdx+1] {
		case "current-context":
			return len(w) == subIdx+2
		case "get-contexts":
			for i := subIdx + 2; i < len(w); i++ {
				if w[i] == "--no-headers" {
					continue
				}
				if !strings.HasPrefix(w[i], "-") {
					if !BareName(w[i]) {
						return false
					}
					continue
				}
				k, v, ok := optionValue(w, &i)
				if !ok || (k != "-o" && k != "--output") || v != "name" {
					return false
				}
			}
			return true
		default:
			return false
		}
	case "cluster-info":
		return !hasNS && len(w) == subIdx+1
	case "rollout":
		if subIdx+1 >= len(w) || w[subIdx+1] != "history" {
			return false
		}
		operands := 0
		for i := subIdx + 2; i < len(w); i++ {
			if !strings.HasPrefix(w[i], "-") {
				operands++
				continue
			}
			k, v, ok := optionValue(w, &i)
			if !ok {
				return false
			}
			switch k {
			case "-n", "--namespace":
				if !BareName(v) {
					return false
				}
			case "--revision":
				if !digits(v) {
					return false
				}
			case "-o", "--output":
				switch v {
				case "wide", "yaml", "json", "name":
				default:
					if !strings.HasPrefix(v, "jsonpath=") {
						return false
					}
				}
			case "-l", "--selector":
			default:
				return false
			}
		}
		return operands > 0
	case "get", "describe", "logs", "explain", "version", "top", "api-resources":
	default:
		return false
	}
	for i := subIdx + 1; i < len(w); i++ {
		if !strings.HasPrefix(w[i], "-") {
			continue
		}
		switch w[i] {
		case "-A", "--all-namespaces", "--client", "--no-headers":
			continue
		case "-p", "--previous", "--timestamps", "--all-containers", "--prefix":
			if sub != "logs" {
				return false
			}
			continue
		case "--show-labels":
			if sub != "get" {
				return false
			}
			continue
		case "--ignore-not-found":
			if sub != "get" && sub != "describe" {
				return false
			}
			continue
		case "--containers":
			if sub != "top" {
				return false
			}
			continue
		}
		if sub == "logs" && isKubeBoolFlag(w[i], "--ignore-errors") ||
			sub == "get" && isKubeBoolFlag(w[i], "--show-kind") ||
			sub == "describe" && isKubeBoolFlag(w[i], "--show-events") ||
			sub == "explain" && isKubeBoolFlag(w[i], "--recursive") ||
			sub == "version" && isKubeBoolFlag(w[i], "--short") ||
			sub == "top" && isKubeBoolFlag(w[i], "--sum") ||
			sub == "api-resources" && (isKubeBoolFlag(w[i], "--namespaced") || w[i] == "--api-group=") {
			continue
		}
		if sub == "api-resources" && w[i] == "--api-group" && i+1 < len(w) && w[i+1] == "" {
			i++
			continue
		}
		k, v, ok := optionValue(w, &i)
		if !ok {
			return false
		}
		switch k {
		case "-n", "--namespace", "-c", "--container":
			if !BareName(v) {
				return false
			}
		case "--tail":
			if !digits(v) {
				return false
			}
		case "--limit-bytes", "--max-log-requests":
			if sub != "logs" || !digits(v) {
				return false
			}
		case "--verbs":
			if sub != "api-resources" || !validKubeVerbs(v) {
				return false
			}
		case "--api-group":
			if sub != "api-resources" || !BareName(v) {
				return false
			}
		case "-L", "--label-columns":
			if sub != "get" || !validKubeLabelColumns(v) {
				return false
			}
		case "--api-version":
			if sub != "explain" || !kubeAPIVersionRe.MatchString(v) {
				return false
			}
		case "--since":
			if !safeSince(v) {
				return false
			}
		case "--since-time":
			if sub != "logs" {
				return false
			}
			if _, err := time.Parse(time.RFC3339, v); err != nil {
				return false
			}
		case "--field-selector":
			if sub != "get" {
				return false
			}
		case "--sort-by":
			switch sub {
			case "top":
				if v != "cpu" && v != "memory" {
					return false
				}
			case "get":
				if !kubeSortPathRe.MatchString(v) {
					return false
				}
			default:
				return false
			}
		case "-o", "--output":
			switch v {
			case "wide", "yaml", "json", "name":
			default:
				if strings.HasPrefix(v, "jsonpath=") {
					break
				}
				if sub == "get" {
					if spec, ok := strings.CutPrefix(v, "custom-columns="); ok && spec != "" {
						break
					}
					if spec, ok := strings.CutPrefix(v, "custom-columns-no-headers="); ok && spec != "" {
						break
					}
				}
				return false
			}
		case "-l", "--selector":
		default:
			return false
		}
	}
	return true
}

func validLsofPortRange(s string) bool {
	if s == "" {
		return false
	}
	lo, hi, hasRange := strings.Cut(s, "-")
	if !hasRange {
		return digits(lo)
	}
	return digits(lo) && digits(hi)
}

func validLsofPortSpec(s string) bool {
	if s == "" {
		return false
	}
	for _, part := range strings.Split(s, ",") {
		if !validLsofPortRange(part) {
			return false
		}
	}
	return true
}

func validLsofHost(host string, ipVer byte) bool {
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		if ipVer == '4' {
			return false
		}
		addr, err := netip.ParseAddr(host[1 : len(host)-1])
		return err == nil && addr.Is6() && addr.Zone() == ""
	}
	if ipVer == '6' {
		return false
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Is4()
}

func validLsofInternetSpec(s string) bool {
	if s == "" {
		return false
	}
	var ipVer byte
	if s[0] == '4' || s[0] == '6' {
		ipVer = s[0]
		s = s[1:]
	}
	if len(s) >= 3 && (strings.EqualFold(s[:3], "TCP") || strings.EqualFold(s[:3], "UDP")) {
		s = s[3:]
	}
	if s == "" {
		return true
	}
	if s[0] == '@' {
		rest := s[1:]
		var host string
		if strings.HasPrefix(rest, "[") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return false
			}
			host = rest[:end+1]
			s = rest[end+1:]
		} else if idx := strings.IndexByte(rest, ':'); idx >= 0 {
			host = rest[:idx]
			s = rest[idx:]
		} else {
			host = rest
			s = ""
		}
		if !validLsofHost(host, ipVer) {
			return false
		}
		if s == "" {
			return true
		}
	}
	if s[0] != ':' {
		return false
	}
	return validLsofPortSpec(s[1:])
}

func validLsofStateSpec(s string) bool {
	proto, states, ok := strings.Cut(s, ":")
	if !ok || !strings.EqualFold(proto, "TCP") || states == "" {
		return false
	}
	for _, state := range strings.Split(states, ",") {
		switch strings.ToUpper(state) {
		case "LISTEN", "ESTABLISHED", "SYN_SENT", "SYN_RECV",
			"FIN_WAIT_1", "FIN_WAIT_2", "TIME_WAIT", "CLOSE",
			"CLOSE_WAIT", "LAST_ACK", "CLOSING", "CLOSED", "BOUND", "IDLE":
		default:
			return false
		}
	}
	return true
}

func validLsofPIDList(s string) bool {
	if s == "" {
		return false
	}
	for _, part := range strings.Split(s, ",") {
		if !digits(part) {
			return false
		}
	}
	return true
}

func LsofQuery(w []string) bool {
	if len(w) < 1 || w[0] != "lsof" {
		return false
	}
	for i := 1; i < len(w); i++ {
		arg := w[i]
		if len(arg) < 2 || arg[0] != '-' {
			return false
		}
		flags := arg[1:]
		for j := 0; j < len(flags); j++ {
			switch flags[j] {
			case 'n', 'P', 'U', 't', 'a', 'w', 'l':
				continue
			case 'i':
				rest := flags[j+1:]
				if rest == "" {
					if i+1 < len(w) && validLsofInternetSpec(w[i+1]) {
						i++
					}
					j = len(flags)
					continue
				}
				if validLsofInternetSpec(rest) {
					j = len(flags)
					continue
				}
				// Otherwise `-i` has no inline spec and is followed by more short flags (e.g. `-nPiU`).
			case 's':
				val := flags[j+1:]
				if val == "" {
					if i+1 >= len(w) {
						return false
					}
					i++
					val = w[i]
				}
				if !validLsofStateSpec(val) {
					return false
				}
				j = len(flags)
			case 'p':
				val := flags[j+1:]
				if val == "" {
					if i+1 >= len(w) {
						return false
					}
					i++
					val = w[i]
				}
				if !validLsofPIDList(val) {
					return false
				}
				j = len(flags)
			default:
				return false
			}
		}
	}
	return true
}

const treeShortBoolFlags = "adfspugDhxNCncrQvqFJtUiAS"

var treeFlag = lazyre.New("^-[" + treeShortBoolFlags + "]+$")

// TreeFlagTakesNext reports whether arg is a tree option accepted by TreeReads
// that consumes the following argument (single-dash short-flag bundles ending in
// 'L', 'I', or 'P', or space-separated valued long options).
func TreeFlagTakesNext(arg string) bool {
	if treeShortValueFlag(arg) != 0 {
		return true
	}
	switch arg {
	case "--sort", "--filelimit", "--timefmt", "--charset":
		return true
	}
	return false
}

func treeShortValueFlag(arg string) byte {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return 0
	}
	last := arg[len(arg)-1]
	if last != 'L' && last != 'I' && last != 'P' {
		return 0
	}
	for i := 1; i < len(arg)-1; i++ {
		if strings.IndexByte(treeShortBoolFlags, arg[i]) < 0 {
			return 0
		}
	}
	return last
}

func TreeReads(w []string) bool {
	if len(w) == 0 || w[0] != "tree" {
		return false
	}
	afterEnd := false
	for i := 1; i < len(w); i++ {
		if afterEnd {
			continue
		}
		if w[i] == "--" {
			afterEnd = true
			continue
		}
		switch treeShortValueFlag(w[i]) {
		case 'L':
			if i+1 >= len(w) || !digits(w[i+1]) {
				return false
			}
			i++
			continue
		case 'I', 'P':
			if i+1 >= len(w) || w[i+1] == "" || strings.HasPrefix(w[i+1], "-") {
				return false
			}
			i++
			continue
		}
		if v, ok := strings.CutPrefix(w[i], "-L"); ok && digits(v) {
			continue
		}
		if strings.HasPrefix(w[i], "--") {
			flag, val, inline := strings.Cut(w[i], "=")
			switch flag {
			case "--dirsfirst", "--filesfirst", "--noreport", "--gitignore", "--prune",
				"--si", "--du", "--ignore-case", "--matchdirs", "--inodes", "--device", "--nolinks":
				if inline {
					return false
				}
				continue
			case "--filelimit":
				if !inline {
					if i+1 >= len(w) {
						return false
					}
					i++
					val = w[i]
				}
				if !digits(val) {
					return false
				}
				continue
			case "--sort", "--timefmt", "--charset":
				if !inline {
					if i+1 >= len(w) {
						return false
					}
					i++
					val = w[i]
				}
				if val == "" || strings.HasPrefix(val, "-") {
					return false
				}
				continue
			default:
				return false
			}
		}
		if strings.HasPrefix(w[i], "-") && !treeFlag.MatchString(w[i]) {
			return false
		}
	}
	return true
}
