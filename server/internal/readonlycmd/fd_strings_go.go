package readonlycmd

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
)

func (policy scope) safeReadonlyStrings(args []string, cwd string) bool {
	if !policy.stdinOnly && shellread.MetadataQuery(append([]string{"strings"}, args...)) {
		return true
	}
	if readonlyGuardedDir(policy.mask(cwd)) {
		return false
	}
	// GNU binutils strings expands @response-file arguments via libiberty expandargv()
	// before option parsing; reject any @-prefixed token fail-closed.
	for _, arg := range args {
		if strings.HasPrefix(strings.TrimSpace(arg), "@") {
			return false
		}
	}
	type fileArg struct {
		val      string
		afterEnd bool
	}
	var files []fileArg
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && len(arg) > 1 && arg[0] == '-' && isUnsignedDigits(arg[1:]) {
			if seenOperand {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--all", "--data", "--print-file-name", "--include-all-whitespace":
				if inline {
					return false
				}
			case "--bytes", "--radix", "--encoding", "--output-separator":
				if !inline {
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
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'a', 'd', 'o', 'f', 'w':
				case 'n', 't', 'e', 's':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		files = append(files, fileArg{val: arg, afterEnd: afterEnd})
	}
	for _, f := range files {
		if policy.stdinOnly {
			if f.afterEnd || f.val != "-" {
				return false
			}
			continue
		}
		if (f.afterEnd || f.val != "-") && !policy.readPath(f.val, cwd, false) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyFD(args []string, cwd string) bool {
	if !policy.stdinOnly && shellread.MetadataQuery(append([]string{"fd"}, args...)) {
		return true
	}
	if policy.stdinOnly || readonlyGuardedDir(policy.mask(cwd)) {
		return false
	}
	effBase := cwd
	seenBaseDir := false
	var flagFiles, searchPaths, pos []string
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			// Rejects --exec, --exec-batch, --follow, and unknown flags.
			switch key {
			case "--hidden", "--no-hidden", "--no-ignore", "--no-ignore-vcs", "--no-ignore-parent",
				"--no-ignore-dot", "--no-ignore-global", "--no-require-git", "--no-follow", "--unrestricted",
				"--case-sensitive", "--ignore-case", "--glob", "--regex", "--fixed-strings", "--absolute-path",
				"--list-details", "--full-path", "--print0", "--quiet", "--prune",
				"--one-file-system", "--show-errors":
				if inline {
					return false
				}
			case "--strip-cwd-prefix":
				if inline && val != "auto" && val != "always" && val != "never" {
					return false
				}
			case "--ignore-contain", "--max-buffer-time":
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
			case "--max-depth", "--min-depth", "--exact-depth", "--type", "--extension", "--exclude",
				"--size", "--changed-within", "--changed-after", "--changed-before", "--color", "--threads",
				"--max-results", "--format", "--path-separator", "--and":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--ignore-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					return false
				}
				flagFiles = append(flagFiles, val)
			case "--search-path":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					return false
				}
				searchPaths = append(searchPaths, val)
			case "--base-directory":
				if seenBaseDir {
					return false
				}
				seenBaseDir = true
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					return false
				}
				if !policy.readPath(val, cwd, true) {
					return false
				}
				if policy.local() {
					resolved, ok := policy.resolve(val, cwd)
					if !ok {
						return false
					}
					effBase = resolved
				} else if filepath.IsAbs(val) || cwd == "" {
					effBase = path.Clean(normalizeReadonlySlash(val))
				} else {
					effBase = path.Clean(normalizeReadonlySlash(cwd) + "/" + normalizeReadonlySlash(val))
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'H', 'I', 'u', 's', 'i', 'g', 'F', 'a', 'l', 'p', '0', '1', 'q':
				case 'd', 't', 'e', 'E', 'S', 'c', 'j':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		pos = append(pos, arg)
	}
	for _, f := range flagFiles {
		if !policy.readPath(f, effBase, false) {
			return false
		}
		if effBase != cwd && !policy.readPath(f, cwd, false) {
			return false
		}
	}
	if len(searchPaths) > 0 {
		if len(pos) > 1 {
			return false
		}
		for _, p := range searchPaths {
			if !policy.readPath(p, effBase, true) {
				return false
			}
		}
		return true
	}
	if len(pos) >= 2 {
		for _, p := range pos[1:] {
			if !policy.readPath(p, effBase, true) {
				return false
			}
		}
		return true
	}
	return policy.readPath(".", effBase, true)
}

func (policy scope) safeReadonlyGo(args []string, cwd string) bool {
	if policy.stdinOnly || len(args) == 0 {
		return false
	}
	if shellread.MetadataQuery(append([]string{"go"}, args...)) {
		return true
	}
	if readonlyGuardedDir(policy.mask(cwd)) {
		return false
	}
	switch args[0] {
	case "version":
		var files []string
		for _, a := range args[1:] {
			switch a {
			case "-m", "-v":
			default:
				if strings.HasPrefix(a, "-") {
					return false
				}
				files = append(files, a)
			}
		}
		for _, f := range files {
			if !policy.readPath(f, cwd, true) {
				return false
			}
		}
		return true
	case "doc":
		if !policy.readPath(".", cwd, false) {
			return false
		}
		posCount := 0
		for _, a := range args[1:] {
			switch a {
			case "-all", "--all", "-c", "--c", "-cmd", "--cmd", "-short", "--short", "-src", "--src", "-u", "--u":
			default:
				if strings.HasPrefix(a, "-") {
					return false
				}
				if strings.HasPrefix(a, "/") || strings.HasPrefix(a, "~") || strings.Contains(a, "..") ||
					strings.ContainsRune(a, '\\') || strings.ContainsRune(a, '\x00') {
					return false
				}
				posCount++
			}
		}
		return posCount <= 2
	case "list":
		if !policy.readPath(".", cwd, false) {
			return false
		}
		afterEnd := false
		for i := 1; i < len(args); i++ {
			a := args[i]
			if !afterEnd && a == "--" {
				afterEnd = true
				continue
			}
			if !afterEnd && strings.HasPrefix(a, "-") {
				flag, val, hasVal := strings.Cut(a, "=")
				switch flag {
				case "-e", "-deps", "-test", "-json", "-m", "-find", "-export=false":
					if hasVal && flag != "-export=false" && val != "true" && val != "false" {
						return false
					}
				case "-f", "-tags":
					if !hasVal {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
				case "-mod":
					if !hasVal {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if val != "readonly" && val != "vendor" {
						return false
					}
				default:
					return false
				}
				continue
			}
			if strings.HasPrefix(a, "~") || strings.ContainsRune(a, '\\') || strings.ContainsRune(a, '\x00') {
				return false
			}
			for _, seg := range strings.Split(normalizeReadonlySlash(a), "/") {
				if readonlyCredentialSegment(seg) {
					return false
				}
			}
			if strings.HasPrefix(a, "/") || strings.HasPrefix(a, ".") {
				target := strings.TrimSuffix(a, "/...")
				if target == "" || target == "." {
					target = "."
				}
				if !policy.readPath(target, cwd, false) {
					return false
				}
			}
		}
		return true
	default:
		return false
	}
}
