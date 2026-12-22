// Package readonlycmd classifies Bash inspections for permission cards and read-only dispatches.
//
//persona:layer library
package readonlycmd

import (
	"encoding/json"
	"path"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/readonlycmd/readonlywire"
	"github.com/nwverse/persona/server/internal/shellread"
	"slices"
)

// Safe reports whether a Bash permission request is a
// strictly read-only inspection command (for example git show/diff/log, gh pr view/diff, rg/grep/cat
// within the task workspace). It fails closed on any unparseable syntax, command substitution,
// output redirection, inline environment override, mutating subcommand, dangerous flag, or credential path.
func Safe(raw json.RawMessage, cwd string) bool {
	return Evaluate(raw, cwd, nil).Allowed
}

// Verdict is the shared result of an inspection.
type Verdict = readonlywire.Verdict

// ExternalClassifier reports whether a configured tool owns the decision.
// A handled denial must never fall through to generic metadata queries.
type ExternalClassifier func(cmd string, args []string, cwd string) (handled, allowed bool)

func Evaluate(raw json.RawMessage, cwd string, external ExternalClassifier) Verdict {
	return scope{rootHint: cwd}.evaluate(raw, cwd, external)
}
func (policy scope) evaluate(raw json.RawMessage, cwd string, external ExternalClassifier) Verdict {
	return policy.evaluatePaths(raw, cwd, external, func(file string) bool { return workspaceFile(file, cwd) })
}

// SafeCard cannot inspect a remote filesystem. Require the node's proof for
// loop paths and still check the expanded commands against the card policy.
func SafeCard(raw json.RawMessage, cwd string, loopVerified bool) bool {
	return scope{rootHint: cwd}.evaluatePaths(raw, cwd, nil, func(string) bool { return loopVerified }).Allowed
}

func (policy scope) evaluatePaths(raw json.RawMessage, cwd string, external ExternalClassifier, check func(string) bool) Verdict {
	value, ok := shellread.InputCommand(raw, false)
	var line string
	syntax := Verdict{Code: "deny_shell_syntax", Subject: "Bash"}
	if !ok || json.Unmarshal(value, &line) != nil {
		return syntax
	}
	if shellread.PersonadJSONRPCBypass(line) {
		return Verdict{Code: "deny_command_unproven", Subject: "personad"}
	}
	var inputCheck func(string) bool
	sawRelInputRedir := false
	if policy.local() {
		inputCheck = func(target string) bool {
			if !filepath.IsAbs(target) {
				sawRelInputRedir = true
			}
			return policy.readPath(target, cwd, false)
		}
	}
	segments, ok := shellread.CheckedPipelineWithOptions(line, stdinStage, check, inputCheck, policy.local())
	verdict := syntax
	if ok {
		// Node-local dispatch can propagate a validated literal `cd` through the
		// ordered segments. Card/remote scopes (no local filesystem) keep the
		// historical per-segment evaluation against the supplied cwd.
		if policy.local() && containsCDSegment(segments) {
			if sawRelInputRedir {
				return Verdict{Code: "deny_cd_chain", Subject: "cd"}
			}
			if result, handled := policy.evaluateCDChain(segments, line, cwd, external); handled {
				return result
			}
		}
		verdict = policy.evaluateSegments(segments, cwd, external)
	}
	// Refine generic failures only. An explicit policy denial keeps its reason.
	if !verdict.Allowed && (verdict.Code == "deny_shell_syntax" || verdict.Code == "deny_command_unproven") &&
		shellread.ScriptedReadOnlyQuery(line, "ol") {
		return Verdict{Code: "deny_shell_syntax", Subject: "ol"}
	}
	return verdict
}

// evaluateSegments evaluates every flattened segment against one cwd.
func (policy scope) evaluateSegments(segments [][]string, cwd string, external ExternalClassifier) Verdict {
	for _, w := range segments {
		if external != nil {
			if handled, allowed := external(w[0], w[1:], cwd); handled {
				if !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}
				}
				continue
			}
		}
		denied := false
		policy.denied = &denied
		if !policy.safeReadonlySegment(w, cwd) {
			code := "deny_command_unproven"
			if denied {
				code = "deny_protected_path"
			}
			return Verdict{Code: code, Subject: w[0]}
		}
	}
	return Verdict{Allowed: true}
}

func containsCDSegment(segments [][]string) bool {
	for _, w := range segments {
		if len(w) > 0 && w[0] == "cd" {
			return true
		}
	}
	return false
}

// matchesLongFlagPrefix reports whether flag (without any =value suffix) is an unambiguous
// prefix of blocked with at least minLen characters (matching getopt_long / git parse_options).
func matchesLongFlagPrefix(flag, blocked string, minLen int) bool {
	return len(flag) >= minLen && strings.HasPrefix(blocked, flag)
}

// matchesAbbrevLongValueFlag reports whether flag is an abbreviated prefix of any
// long flag in valueFlags (matching getopt_long prefix resolution) other than an
// exact key in valueFlags or an explicitly excluded boolean flag.
func matchesAbbrevLongValueFlag(flag string, valueFlags map[string]bool, exclude ...string) bool {
	if valueFlags[flag] || slices.Contains(exclude, flag) {
		return false
	}
	for k := range valueFlags {
		if strings.HasPrefix(k, "--") && matchesLongFlagPrefix(flag, k, 3) {
			return true
		}
	}
	return false
}

func (policy scope) safeReadonlySegment(words []string, cwd string) bool {
	if words[0] == "find" {
		return policy.safeFind(words[1:], cwd) || len(words) == 2 && (words[1] == "--help" || words[1] == "--version")
	}
	switch words[0] {
	case "docker":
		return shellread.ContainerQuery(words) || shellread.TopicHelp(words)
	case "kubectl":
		return shellread.KubeQuery(words) || shellread.TopicHelp(words)
	case "lsof":
		return shellread.LsofQuery(words)
	case "tree":
		if !shellread.TreeReads(words) {
			return false
		}
		found := false
		afterEnd := false
		for i := 1; i < len(words); i++ {
			if !afterEnd && words[i] == "--" {
				afterEnd = true
				continue
			}
			if !afterEnd && shellread.TreeFlagTakesNext(words[i]) {
				i++
				continue
			}
			if afterEnd || !strings.HasPrefix(words[i], "-") {
				found = true
				if !policy.readPath(words[i], cwd, true) {
					return false
				}
			}
		}
		return found || policy.readPath(".", cwd, true)
	case "ps":
		return shellread.ProcessQuery(words)
	case "jq", "yq", "sed", "awk":
		return policy.safeReadonlyFilterWithFiles(words, cwd)
	case "which", "type", "command":
		return shellread.CommandLookup(words)
	case "du":
		return policy.safeReadonlyDu(words[1:], cwd)
	case "df":
		return policy.safeReadonlyDf(words[1:], cwd)
	case "readlink", "realpath":
		return policy.safeReadonlyRealpathReadlink(words[0], words[1:], cwd)
	case "git":
		return policy.safeReadonlyGit(words[1:], cwd)
	case "gh":
		return shellread.GitHubQuery(words[1:]) || shellread.TopicHelp(words)
	case "personad":
		return policy.safeReadonlyPersonaTool(words[1:], cwd) || shellread.TopicHelp(words)
	case "rg":
		return policy.safeReadonlySearch(words[1:], cwd, true)
	case "grep", "egrep", "fgrep":
		return policy.safeReadonlySearch(words[1:], cwd, false)
	case "sort":
		return policy.safeReadonlySort(words[1:], cwd)
	case "uniq":
		return policy.safeReadonlyUniq(words[1:], cwd)
	case "cut":
		return policy.safeReadonlyCut(words[1:], cwd)
	case "tr":
		return safeReadonlyTr(words[1:])
	case "nl":
		return policy.safeReadonlyNl(words[1:], cwd)
	case "diff":
		return policy.safeReadonlyDiff(words[1:], cwd)
	case "cmp":
		return policy.safeReadonlyCmp(words[1:], cwd)
	case "comm":
		return policy.safeReadonlyComm(words[1:], cwd)
	case "paste":
		return policy.safeReadonlyPaste(words[1:], cwd)
	case "tac":
		return policy.safeReadonlyTac(words[1:], cwd)
	case "rev":
		return policy.safeReadonlyStrictFileTool(words[1:], cwd, "", "", nil, nil, -1)
	case "fold":
		return policy.safeReadonlyFold(words[1:], cwd)
	case "fmt":
		return policy.safeReadonlyFmt(words[1:], cwd)
	case "expand":
		return policy.safeReadonlyExpand(words[1:], cwd)
	case "unexpand":
		return policy.safeReadonlyUnexpand(words[1:], cwd)
	case "column":
		return policy.safeReadonlyColumn(words[1:], cwd)
	case "stat":
		return policy.safeReadonlyStat(words[1:], cwd)
	case "file":
		return policy.safeReadonlyFile(words[1:], cwd)
	case "strings":
		return policy.safeReadonlyStrings(words[1:], cwd)
	case "fd", "fdfind":
		return policy.safeReadonlyFD(words[1:], cwd)
	case "go":
		return policy.safeReadonlyGo(words[1:], cwd)
	case "sha1sum", "sha224sum", "sha256sum", "sha384sum", "sha512sum", "b2sum", "shasum", "md5sum", "md5":
		return policy.safeReadonlyChecksum(words[0], words[1:], cwd)
	case "basename", "dirname":
		return safeReadonlyPathNameUtil(words[0], words[1:])
	case "uname":
		return safeReadonlyUname(words[1:])
	case "whoami", "uptime", "nproc", "free":
		return safeReadonlySysInfo(words[0], words[1:])
	case "date":
		return safeReadonlyDate(words[1:])
	case "hostname":
		return safeReadonlyHostname(words[1:])
	case "id":
		return safeReadonlyID(words[1:])
	case "echo":
		return safeReadonlyEcho(words[1:])
	case "printf":
		return safeReadonlyPrintf(words[1:])
	case "true", "false":
		return len(words) == 1
	case "cat":
		return policy.safeReadonlyFileTool(words[1:], cwd, false, false, false, nil)
	case "head":
		return policy.safeReadonlyFileTool(words[1:], cwd, false, false, false, map[string]bool{
			"-n": true, "-c": true, "--lines": true, "--bytes": true,
		})
	case "tail":
		return policy.safeReadonlyFileTool(words[1:], cwd, true, false, false, map[string]bool{
			"-n": true, "-c": true, "--lines": true, "--bytes": true,
		})
	case "ls":
		// Do not include --color (optional =WHEN only, never consumes the next token) or -w / -I
		// (take no argument on BSD/macOS ls). Reject -L/-H/--dereference symlink following.
		return policy.safeReadonlyFileTool(words[1:], cwd, false, false, true, map[string]bool{
			"--ignore": true, "--hide": true, "--time": true, "--time-style": true,
			"--sort": true, "--format": true, "--indicator-style": true, "--quoting-style": true, "--width": true,
		})
	case "wc":
		return policy.safeReadonlyFileTool(words[1:], cwd, false, true, false, nil)
	case "pwd":
		for _, a := range words[1:] {
			if a != "-L" && a != "-P" {
				return false
			}
		}
		return true
	default:
		return shellread.MetadataQuery(words)
	}
}

func (policy scope) safeReadonlyGit(args []string, cwd string) bool {
	if readonlyGuardedDir(policy.mask(cwd)) {
		return false
	}
	if shellread.GitMetadata(args) {
		return true
	}
	if slices.Contains(args, "--help") {
		return false
	}
	curCwd := cwd
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--no-pager" || a == "-P" || a == "--no-optional-locks" ||
			a == "--no-replace-objects" || a == "--literal-pathspecs" ||
			a == "--no-literal-pathspecs" || a == "--no-lazy-fetch" || a == "--no-advice" ||
			a == "--glob-pathspecs" || a == "--noglob-pathspecs" ||
			a == "--icase-pathspecs" || a == "--bare" {
			i++
			continue
		}
		if a == "-C" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return false
			}
			next := args[i+1]
			base := curCwd
			if filepath.IsAbs(next) {
				base = cwd
			}
			if !policy.readPath(next, base, false) {
				return false
			}
			if policy.local() {
				resolved, ok := policy.resolve(next, base)
				if !ok {
					return false
				}
				if policy.protectedAncestor(resolved) {
					return false
				}
				curCwd = resolved
			} else {
				if !policy.inWorkspace(next, base) {
					return false
				}
				curCwd = filepath.Clean(next)
				if !filepath.IsAbs(next) {
					curCwd = filepath.Join(base, filepath.FromSlash(normalizeReadonlySlash(next)))
				}
			}
			i += 2
			continue
		}
		if a == "-c" {
			if i+1 >= len(args) || !safeReadonlyGitConfigFlag(args[i+1]) {
				return false
			}
			i += 2
			continue
		}
		if strings.HasPrefix(a, "-c") && len(a) > 2 {
			if !safeReadonlyGitConfigFlag(a[2:]) {
				return false
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			// Reject --config-env, --exec-path, --git-dir, --work-tree, --paginate, etc.
			return false
		}
		break
	}
	if i >= len(args) {
		return false
	}
	sub := args[i]
	if len(args) > i+1 && args[i+1] == "--help" {
		return false
	}
	switch sub {
	case "version":
		rest := args[i+1:]
		return len(rest) == 0 || (len(rest) == 1 && rest[0] == "--build-options")
	case "ls-remote":
		for _, a := range args[i+1:] {
			switch a {
			case "--heads", "--tags", "--refs", "--exit-code", "--symref":
				continue
			}
			if !shellread.BareName(a) && !strings.HasPrefix(a, "refs/") {
				return false
			}
			if strings.ContainsAny(a, ":\\") || strings.Contains(a, "..") {
				return false
			}
		}
		return true
	case "config":
		a := args[i+1:]
		if len(a) >= 2 && a[0] == "--file" {
			if !policy.workspacePath(a[1], curCwd) || !policy.readPath(a[1], curCwd, false) {
				return false
			}
			a = a[2:]
		}
		if len(a) != 2 || a[0] != "--get" {
			return false
		}
		switch strings.ToLower(a[1]) {
		case "user.name", "user.email", "core.bare", "core.autocrlf", "core.ignorecase", "init.defaultbranch":
			return true
		}
		return false

	case "branch":
		return policy.safeReadonlyGitBranch(args[i+1:], curCwd)
	case "tag":
		return policy.safeReadonlyGitTag(args[i+1:], curCwd)
	case "symbolic-ref":
		return policy.safeReadonlyGitSymbolicRef(args[i+1:], curCwd)
	case "remote":
		return policy.safeReadonlyGitRemote(args[i+1:], curCwd)
	case "stash":
		return policy.safeReadonlyGitStash(args[i+1:], curCwd)
	case "worktree":
		return safeReadonlyGitWorktree(args[i+1:])
	case "reflog":
		return policy.safeReadonlyGitReflog(args[i+1:], curCwd)
	case "submodule":
		return policy.safeReadonlyGitSubmodule(args[i+1:], curCwd)
	case "count-objects":
		return safeReadonlyGitCountObjects(args[i+1:])
	case "apply":
		return policy.safeReadonlyGitApplyCheck(args[i+1:], curCwd)
	case "notes":
		return safeReadonlyGitNotes(args[i+1:])
	case "show", "diff", "diff-tree", "diff-index", "diff-files", "range-diff", "log", "status", "rev-parse", "rev-list", "merge-base", "ls-files", "ls-tree", "cat-file", "grep", "blame", "annotate", "describe", "shortlog", "show-ref", "name-rev", "for-each-ref", "cherry", "check-ignore", "check-attr", "fsck", "verify-commit":
	default:
		return false
	}
	rest := args[i+1:]
	afterDashDash := false
	grepHasPattern := false
	grepLongValueFlags := map[string]bool{
		"--after-context": true, "--before-context": true, "--context": true,
		"--max-count": true, "--max-depth": true, "--threads": true,
	}
	for j := 0; j < len(rest); j++ {
		a := rest[j]
		if !afterDashDash {
			if a == "--" {
				afterDashDash = true
				continue
			}
			if sub == "grep" && a == "-e" {
				if j+1 >= len(rest) {
					return false
				}
				grepHasPattern = true
				j++
				continue
			}
			if strings.HasPrefix(a, "--") {
				flag, _, hasVal := strings.Cut(a, "=")
				if flag == "--help" || matchesLongFlagPrefix(flag, "--ext-diff", len("--ext")) ||
					matchesLongFlagPrefix(flag, "--textconv", len("--textc")) ||
					matchesLongFlagPrefix(flag, "--no-index", len("--no-i")) ||
					matchesLongFlagPrefix(flag, "--output", len("--out")) ||
					matchesLongFlagPrefix(flag, "--exec", len("--exe")) ||
					matchesLongFlagPrefix(flag, "--paginate", len("--pag")) ||
					matchesLongFlagPrefix(flag, "--batch-command", len("--batch-co")) ||
					matchesLongFlagPrefix(flag, "--write-commit-graph", len("--write-c")) {
					return false
				}
				switch sub {
				case "cat-file":
					if matchesLongFlagPrefix(flag, "--textconv", len("--t")) ||
						matchesLongFlagPrefix(flag, "--filters", len("--fi")) {
						return false
					}
				case "blame", "annotate":
					if matchesLongFlagPrefix(flag, "--contents", len("--con")) ||
						(flag != "--ignore-rev" && matchesLongFlagPrefix(flag, "--ignore-revs-file", len("--ignore-r"))) {
						return false
					}
				case "ls-files":
					if matchesLongFlagPrefix(flag, "--exclude-from", len("--exclude-f")) ||
						matchesLongFlagPrefix(flag, "--exclude-per-directory", len("--exclude-p")) {
						return false
					}
					if (flag == "--format" || flag == "--exclude") && !hasVal {
						if j+1 >= len(rest) {
							return false
						}
						j++
					}
				case "rev-parse":
					if matchesLongFlagPrefix(flag, "--resolve-git-dir", len("--resolve-g")) {
						return false
					}
				case "fsck":
					if matchesLongFlagPrefix(flag, "--lost-found", len("--lost")) {
						return false
					}
				case "diff", "diff-tree", "diff-index", "diff-files":
					switch flag {
					case "--word-diff-regex", "--ignore-matching-lines", "--color-moved-ws",
						"--diff-filter", "--src-prefix", "--dst-prefix":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					case "--remerge-diff":
						if sub == "diff-tree" {
							return false
						}
					case "--diff-merges":
						if sub == "diff-tree" {
							val := strings.TrimPrefix(a, flag+"=")
							if !hasVal {
								if j+1 >= len(rest) {
									return false
								}
								j++
								val = rest[j]
							}
							if val == "remerge" || val == "r" {
								return false
							}
						}
					}
				case "range-diff":
					switch flag {
					case "--word-diff-regex", "--ignore-matching-lines", "--color-moved-ws", "--creation-factor", "--diff-merges":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "log", "shortlog", "show":
					// On git shortlog, --committer (-c) is a boolean grouping flag (not a pattern filter) and shortlog has no diff output.
					switch flag {
					case "--grep", "--author", "--since", "--after", "--until", "--before", "--max-count", "--skip", "--date":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					case "--remerge-diff":
						if sub != "shortlog" {
							return false
						}
					case "--diff-merges":
						if sub != "shortlog" {
							val := strings.TrimPrefix(a, flag+"=")
							if !hasVal {
								if j+1 >= len(rest) {
									return false
								}
								j++
								val = rest[j]
							}
							if val == "remerge" || val == "r" {
								return false
							}
						}
					case "--committer", "--word-diff-regex", "--ignore-matching-lines", "--color-moved-ws", "--exclude",
						"--diff-filter", "--src-prefix", "--dst-prefix":
						if sub != "shortlog" && !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "rev-list":
					switch flag {
					case "--grep", "--author", "--committer", "--since", "--after", "--until", "--before", "--format", "--max-count", "--skip", "--date", "--exclude":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "describe":
					switch flag {
					case "--match", "--exclude":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "for-each-ref":
					switch flag {
					case "--format", "--sort", "--contains", "--no-contains", "--points-at", "--count", "--exclude":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "name-rev":
					switch flag {
					case "--refs", "--exclude":
						if !hasVal {
							if j+1 >= len(rest) {
								return false
							}
							j++
						}
					}
				case "grep":
					if matchesLongFlagPrefix(flag, "--file", len("--fil")) ||
						matchesLongFlagPrefix(flag, "--open-files-in-pager", len("--op")) ||
						matchesLongFlagPrefix(flag, "--untracked", len("--u")) ||
						matchesLongFlagPrefix(flag, "--no-exclude-standard", len("--no-ex")) {
						return false
					}
					if grepLongValueFlags[flag] && !hasVal {
						if j+1 >= len(rest) {
							return false
						}
						j++
					}
				}
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				if (sub != "grep" && sub != "ls-files" && strings.HasPrefix(a, "-o")) ||
					(sub != "ls-files" && strings.HasPrefix(a, "-x")) {
					return false
				}
				switch sub {
				case "diff", "diff-tree", "diff-index", "diff-files", "range-diff", "show", "log", "rev-list":
					bundle := a[1:]
					for k := 0; k < len(bundle); k++ {
						ch := bundle[k]
						if ch == 'o' || ch == 'O' || ch == 'x' {
							return false
						}
						if ch == 'G' || ch == 'S' || (ch == 'I' && sub != "rev-list") {
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
							}
							break
						}
						if ch == 'L' && sub == "log" {
							var lval string
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
								lval = rest[j]
							} else {
								lval = bundle[k+1:]
							}
							idx := strings.LastIndex(lval, ":")
							if idx < 0 || idx+1 >= len(lval) || !policy.safeReadonlyGitArg(lval[idx+1:], curCwd) {
								return false
							}
							break
						}
						if strings.ContainsRune("nULMCBl", rune(ch)) {
							break
						}
					}
				case "ls-files":
					bundle := a[1:]
					for k := 0; k < len(bundle); k++ {
						ch := bundle[k]
						if ch == 'X' {
							return false
						}
						if ch == 'x' {
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
							}
							break
						}
					}
				case "blame", "annotate":
					bundle := a[1:]
					for k := 0; k < len(bundle); k++ {
						ch := bundle[k]
						if ch == 'S' || ch == 'o' || ch == 'x' {
							return false
						}
						if ch == 'L' {
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
							}
							break
						}
						if ch == 'C' || ch == 'M' {
							break
						}
					}
				case "grep":
					bundle := a[1:]
					for k := 0; k < len(bundle); k++ {
						ch := bundle[k]
						if ch == 'f' || ch == 'O' || ch == 'x' {
							return false
						}
						if ch == 'e' {
							grepHasPattern = true
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
							}
							break
						}
						if ch == 'A' || ch == 'B' || ch == 'C' || ch == 'm' {
							if k == len(bundle)-1 {
								if j+1 >= len(rest) {
									return false
								}
								j++
							}
							break
						}
					}
				}
				continue
			}
			if sub == "grep" && !grepHasPattern {
				grepHasPattern = true
				continue
			}
		}
		if !policy.safeReadonlyGitArg(a, curCwd) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyGitBranch(args []string, curCwd string) bool {
	hasList := false
	posCount := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--list":
				if inline {
					return false
				}
				hasList = true
			case "--all", "--remotes", "--verbose", "--show-current", "--quiet",
				"--color", "--no-color", "--abbrev", "--no-abbrev",
				"--column", "--no-column", "--ignore-case", "--omit-empty":
			case "--merged", "--no-merged":
				hasList = true
				if inline && val != "" && !policy.safeReadonlyGitArg(val, curCwd) {
					return false
				}
			case "--contains", "--no-contains", "--points-at":
				hasList = true
				if inline {
					if val != "" && !policy.safeReadonlyGitArg(val, curCwd) {
						return false
					}
				} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					if !policy.safeReadonlyGitArg(args[i], curCwd) {
						return false
					}
				}
			case "--sort", "--format":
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
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l':
					hasList = true
				case 'a', 'r', 'v', 'i', 'q':
				default:
					return false
				}
			}
			continue
		}
		if !policy.safeReadonlyGitArg(arg, curCwd) {
			return false
		}
		posCount++
	}
	return posCount == 0 || hasList
}

func (policy scope) safeReadonlyGitTag(args []string, curCwd string) bool {
	if len(args) == 0 {
		return true
	}
	hasList := false
	posCount := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--list":
				if inline {
					return false
				}
				hasList = true
			case "--color", "--no-color", "--column", "--no-column", "--ignore-case", "--omit-empty":
			case "--merged", "--no-merged":
				hasList = true
				if inline && val != "" && !policy.safeReadonlyGitArg(val, curCwd) {
					return false
				}
			case "--contains", "--no-contains", "--points-at":
				hasList = true
				if inline {
					if val != "" && !policy.safeReadonlyGitArg(val, curCwd) {
						return false
					}
				} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					if !policy.safeReadonlyGitArg(args[i], curCwd) {
						return false
					}
				}
			case "--sort", "--format":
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
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l':
					hasList = true
				case 'i':
				case 'n':
					for k := j + 1; k < len(arg); k++ {
						if arg[k] < '0' || arg[k] > '9' {
							return false
						}
					}
					hasList = true
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if !policy.safeReadonlyGitArg(arg, curCwd) {
			return false
		}
		posCount++
	}
	return posCount == 0 || hasList
}

func (policy scope) safeReadonlyGitSymbolicRef(args []string, curCwd string) bool {
	posCount := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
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
		if !policy.safeReadonlyGitArg(arg, curCwd) {
			return false
		}
		posCount++
	}
	return posCount <= 1
}

func (policy scope) safeReadonlyGitRemote(args []string, curCwd string) bool {
	if len(args) == 0 {
		return true
	}
	if args[0] == "get-url" {
		posCount := 0
		afterEnd := false
		for _, arg := range args[1:] {
			if !afterEnd && arg == "--" {
				afterEnd = true
				continue
			}
			if !afterEnd && strings.HasPrefix(arg, "-") {
				if arg != "--push" && arg != "--all" {
					return false
				}
				continue
			}
			if !policy.safeReadonlyGitArg(arg, curCwd) {
				return false
			}
			posCount++
		}
		return posCount == 1
	}
	if args[0] == "show" {
		hasNoQuery := false
		posCount := 0
		afterEnd := false
		for _, arg := range args[1:] {
			if !afterEnd && arg == "--" {
				afterEnd = true
				continue
			}
			if !afterEnd && strings.HasPrefix(arg, "-") {
				if arg != "-n" {
					return false
				}
				hasNoQuery = true
				continue
			}
			if !policy.safeReadonlyGitArg(arg, curCwd) {
				return false
			}
			posCount++
		}
		return hasNoQuery && posCount == 1
	}
	for _, arg := range args {
		if arg != "-v" && arg != "--verbose" {
			return false
		}
	}
	return true
}

func safeReadonlyGitCountObjects(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "-v", "--verbose", "-H", "--human-readable":
		default:
			if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
				return false
			}
			for j := 1; j < len(arg); j++ {
				if arg[j] != 'v' && arg[j] != 'H' {
					return false
				}
			}
		}
	}
	return true
}

func isGitPlainDigits(s string) bool {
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

func (policy scope) safeReadonlyGitSubmodule(args []string, curCwd string) bool {
	i := 0
	for i < len(args) && (args[i] == "-q" || args[i] == "--quiet") {
		i++
	}
	if i >= len(args) {
		return false
	}
	sub := args[i]
	if sub != "status" && sub != "summary" {
		return false
	}
	afterEnd := false
	for i++; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") {
			if sub == "status" {
				switch arg {
				case "-q", "--quiet", "--cached", "--recursive":
				default:
					return false
				}
				continue
			}
			switch {
			case arg == "--cached", arg == "--files":
			case arg == "-n", arg == "--summary-limit":
				if i+1 >= len(args) || !isGitPlainDigits(args[i+1]) {
					return false
				}
				i++
			case strings.HasPrefix(arg, "-n") && len(arg) > 2:
				if !isGitPlainDigits(arg[2:]) {
					return false
				}
			case strings.HasPrefix(arg, "--summary-limit="):
				if !isGitPlainDigits(strings.TrimPrefix(arg, "--summary-limit=")) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !policy.safeReadonlyGitArg(arg, curCwd) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyGitStash(args []string, curCwd string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "list":
		return policy.safeReadonlyGit(append([]string{"log"}, args[1:]...), curCwd)
	case "show":
		return policy.safeReadonlyGit(append([]string{"diff"}, args[1:]...), curCwd)
	default:
		return false
	}
}

func safeReadonlyGitWorktree(args []string) bool {
	if len(args) == 0 || args[0] != "list" {
		return false
	}
	for _, arg := range args[1:] {
		switch arg {
		case "-v", "--verbose", "--porcelain", "-z":
		default:
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyGitReflog(args []string, curCwd string) bool {
	if len(args) == 0 {
		return true
	}
	switch args[0] {
	case "list":
		return len(args) == 1
	case "exists":
		return len(args) == 2 && !strings.HasPrefix(args[1], "-") && policy.safeReadonlyGitArg(args[1], curCwd)
	case "expire", "delete", "drop", "write":
		return false
	case "show":
		args = args[1:]
	}
	return policy.safeReadonlyGit(append([]string{"log"}, args...), curCwd)
}

func gitArgEmbeddedPaths(arg string) []string {
	var out []string
	add := func(p string) {
		if p != "" {
			out = append(out, p)
		}
	}
	if strings.HasPrefix(arg, ":") {
		s := arg[1:]
		if strings.HasPrefix(s, "(") {
			if end := strings.IndexByte(s, ')'); end >= 0 {
				add(s[end+1:])
			}
		} else {
			// Short pathspec magic (:!, :^, :/) or stage syntax (:0:path).
			trimmed := strings.TrimLeft(s, "!^/")
			add(trimmed)
		}
	}
	for i := 0; i < len(arg); i++ {
		if arg[i] != ':' {
			continue
		}
		after := arg[i+1:]
		if after == "" {
			continue
		}
		if strings.HasPrefix(after, "(") {
			if end := strings.IndexByte(after, ')'); end >= 0 {
				add(after[end+1:])
				continue
			}
		}
		if i == 0 && strings.HasPrefix(after, "/") {
			add(strings.TrimLeft(after, "/"))
			continue
		}
		add(after)
	}
	return out
}

// safeReadonlyGitArg validates a non-flag git argument (revision, pathspec, or diff operand)
// so implicit --no-index paths (such as `git diff /dev/null /etc/passwd` or `.env`) and
// tilde/traversal/credential paths cannot escape the task workspace, while allowing quoted
// tracked-only git pathspecs (such as `git diff -- '*.go'`).
func (policy scope) safeReadonlyGitArg(arg, cwd string) bool {
	if arg == "" || strings.ContainsRune(arg, '\x00') || strings.HasPrefix(arg, "~") || strings.ContainsRune(arg, '$') {
		return false
	}
	if strings.ContainsRune(arg, '\\') || isUnsafeCrossOSOrUNCPath(arg) || hasWindowsDrivePrefix(arg) || readonlyGuardedTarget(policy.mask(arg), policy.mask(cwd)) {
		return false
	}
	for _, seg := range strings.Split(normalizeReadonlySlash(policy.mask(arg)), "/") {
		if seg == ".." || readonlyCredentialSegment(seg) {
			return false
		}
	}
	for _, sub := range gitArgEmbeddedPaths(arg) {
		if policy.local() && !policy.inWorkspace(sub, cwd) {
			return false
		}
		if strings.HasPrefix(sub, "~") || strings.ContainsRune(sub, '\\') || isUnsafeCrossOSOrUNCPath(sub) || hasWindowsDrivePrefix(sub) || readonlyGuardedTarget(policy.mask(sub), policy.mask(cwd)) {
			return false
		}
		for _, seg := range strings.Split(normalizeReadonlySlash(policy.mask(sub)), "/") {
			if seg == ".." || readonlyCredentialSegment(seg) {
				return false
			}
		}
	}
	return policy.inWorkspace(arg, cwd)
}

func (policy scope) safeReadonlySearch(args []string, cwd string, isRG bool) bool {
	if readonlyGuardedDir(policy.mask(cwd)) {
		return false
	}
	valueFlags := map[string]bool{
		"-e": true, "--regexp": true,
		"-A": true, "--after-context": true,
		"-B": true, "--before-context": true,
		"-C": true,
		"-m": true, "--max-count": true,
		"--label": true, "--binary-files": true,
		"-d": true, "--directories": true,
	}
	shortValueFlags := map[byte]bool{
		'A': true, 'B': true, 'C': true, 'm': true, 'd': true,
	}
	if isRG {
		for _, f := range []string{
			"-g", "--glob", "--iglob", "-t", "--type", "-T", "--type-not", "--type-add", "--type-clear",
			"--max-depth", "--maxdepth", "--max-columns", "--max-filesize", "--sort", "--sortr",
			"-j", "--threads", "--engine", "-E", "--encoding", "--color", "--colors", "--context", "--replace",
			"--field-context-separator", "--field-match-separator", "--context-separator", "--path-separator",
		} {
			valueFlags[f] = true
		}
		for _, ch := range []byte{'g', 't', 'T', 'E', 'r', 'M', 'j'} {
			shortValueFlags[ch] = true
		}
	} else {
		for _, f := range []string{"--include", "--include-dir", "--exclude", "--exclude-dir", "--devices", "--group-separator"} {
			valueFlags[f] = true
		}
		shortValueFlags['D'] = true
	}
	hasPatternFlag := false
	filesMode := false
	typeListMode := false
	var pos []string
	endOfFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endOfFlags {
			if a == "--" {
				endOfFlags = true
				continue
			}
			if strings.HasPrefix(a, "--") {
				flag, _, hasVal := strings.Cut(a, "=")
				if isRG && (flag == "--files" || flag == "--type-list") {
					if hasVal {
						return false
					}
					if flag == "--files" {
						filesMode = true
					} else {
						typeListMode = true
					}
					continue
				}
				if matchesLongFlagPrefix(flag, "--file", len("--fil")) ||
					matchesLongFlagPrefix(flag, "--pre", len("--pre")) ||
					matchesLongFlagPrefix(flag, "--pre-glob", len("--pre-g")) ||
					matchesLongFlagPrefix(flag, "--search-zip", len("--search-z")) ||
					matchesLongFlagPrefix(flag, "--ignore-file", len("--ignore-f")) ||
					matchesLongFlagPrefix(flag, "--ignore-file-case-insensitive", len("--ignore-file-c")) ||
					matchesLongFlagPrefix(flag, "--exclude-from", len("--exclude-f")) ||
					matchesLongFlagPrefix(flag, "--hostname-bin", len("--hostname-b")) {
					return false
				}
				if isRG && (matchesLongFlagPrefix(flag, "--follow", len("--fol")) ||
					matchesLongFlagPrefix(flag, "--hidden", len("--hid")) ||
					matchesLongFlagPrefix(flag, "--no-ignore", len("--no-ig")) ||
					strings.HasPrefix(flag, "--no-ignore-") ||
					matchesLongFlagPrefix(flag, "--unrestricted", len("--unr"))) {
					return false
				}
				if !isRG && (matchesLongFlagPrefix(flag, "--file", len("--fi")) ||
					strings.HasPrefix(flag, "--dereference") || matchesLongFlagPrefix(flag, "--dereference-recursive", len("--der"))) {
					return false
				}
				if !isRG && matchesAbbrevLongValueFlag(flag, valueFlags, "--binary") {
					return false
				}
				if flag == "--regexp" {
					hasPatternFlag = true
					if !hasVal {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					continue
				}
				if valueFlags[flag] && !hasVal {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				if a == "-e" {
					if i+1 >= len(args) {
						return false
					}
					hasPatternFlag = true
					i++
					continue
				}
				if valueFlags[a] {
					if i+1 >= len(args) {
						return false
					}
					i++
					continue
				}
				// Short flag bundle (e.g. -ni, -nE); stop at the first value-taking short flag
				// so attached flag values (e.g. -Tmake, -g'*.feature') are not misparsed as flags.
				bundle := a[1:]
				for j := 0; j < len(bundle); j++ {
					ch := bundle[j]
					if ch == 'f' || (isRG && (ch == 'z' || ch == 'L' || ch == 'u' || ch == '.')) || (!isRG && strings.ContainsRune("RSOp", rune(ch))) {
						return false
					}
					if ch == 'e' {
						hasPatternFlag = true
						if j == len(bundle)-1 {
							if i+1 >= len(args) {
								return false
							}
							i++
						}
						break
					}
					if shortValueFlags[ch] {
						if j == len(bundle)-1 {
							if i+1 >= len(args) {
								return false
							}
							i++
						}
						break
					}
				}
				continue
			}
		}
		pos = append(pos, a)
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "--version") {
		return true
	}
	if !filesMode && !typeListMode && !hasPatternFlag {
		if len(pos) == 0 {
			return false
		}
		pos = pos[1:]
	}
	if len(pos) == 0 && policy.local() {
		return policy.readPath(".", cwd, true)
	}
	for _, p := range pos {
		if !policy.readPath(p, cwd, true) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyFileTool(args []string, cwd string, noFollow, rejectFiles0, noDeref bool, valueFlags map[string]bool) bool {
	if readonlyGuardedDir(policy.mask(cwd)) {
		return false
	}
	// GNU ls accepts recursive flags after paths. Collect all operands
	// before applying one traversal policy to the entire invocation.
	var operands []string
	recursive := false
	endOfFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endOfFlags {
			if a == "--" {
				endOfFlags = true
				continue
			}
			if strings.HasPrefix(a, "--") {
				flag, _, hasVal := strings.Cut(a, "=")
				if noDeref && matchesLongFlagPrefix(flag, "--recursive", 3) {
					recursive = true
				}
				if noFollow && (matchesLongFlagPrefix(flag, "--follow", len("--f")) || matchesLongFlagPrefix(flag, "--pid", len("--p"))) {
					return false
				}
				if rejectFiles0 && matchesLongFlagPrefix(flag, "--files0-from", len("--f")) {
					return false
				}
				if noDeref && (strings.HasPrefix(flag, "--dereference") || matchesLongFlagPrefix(flag, "--dereference", len("--de"))) {
					return false
				}
				if matchesAbbrevLongValueFlag(flag, valueFlags) {
					return false
				}
				if valueFlags[flag] && !hasVal {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				if noFollow && strings.ContainsAny(a[1:], "fF") {
					return false
				}
				if noDeref && strings.Contains(a[1:], "R") {
					recursive = true
				}
				// -I and -w take a value on GNU ls but not on every BSD.
				// Do not let an ambiguous value hide the next option.
				if noDeref && strings.ContainsAny(a[1:], "Iw") && i+1 < len(args) && args[i+1] == "--" {
					return false
				}
				if noDeref && strings.ContainsAny(a[1:], "LH") {
					return false
				}
				if valueFlags[a] {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				continue
			}
		}
		operands = append(operands, a)
	}
	for _, a := range operands {
		if !policy.readPath(a, cwd, recursive) {
			return false
		}
	}
	return !recursive || len(operands) > 0 || policy.readPath(".", cwd, true)
}

func (policy scope) safeReadonlyStrictFileTool(args []string, cwd, shortBool, shortVal string, longFlags, longInlineOK map[string]bool, maxFiles int) bool {
	if readonlyGuardedDir(policy.mask(cwd)) {
		return false
	}
	type fileOperand struct {
		val      string
		afterEnd bool
	}
	var files []fileOperand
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
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			takesVal, ok := longFlags[key]
			if !ok {
				return false
			}
			if takesVal {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			} else if inline && !longInlineOK[key] {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				ch := rune(arg[j])
				if strings.ContainsRune(shortBool, ch) {
					continue
				}
				if strings.ContainsRune(shortVal, ch) {
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					break
				}
				return false
			}
			continue
		}
		seenOperand = true
		files = append(files, fileOperand{val: arg, afterEnd: afterEnd})
	}
	if maxFiles >= 0 && len(files) > maxFiles {
		return false
	}
	for _, f := range files {
		if policy.stdinOnly {
			if f.afterEnd || f.val != "-" {
				return false
			}
			continue
		}
		if (f.afterEnd || f.val != "-") && !policy.workspacePath(f.val, cwd) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlySort(args []string, cwd string) bool {
	// Rejects -o/--output, --compress-program, --files0-from, -T/--temporary-directory, --random-source.
	return policy.safeReadonlyStrictFileTool(args, cwd, "bdfgiMhnRrVcCmsuz", "ktS", map[string]bool{
		"--ignore-leading-blanks": false, "--dictionary-order": false, "--ignore-case": false,
		"--general-numeric-sort": false, "--ignore-nonprinting": false, "--month-sort": false,
		"--human-numeric-sort": false, "--numeric-sort": false, "--random-sort": false,
		"--reverse": false, "--version-sort": false, "--check": false, "--merge": false,
		"--stable": false, "--unique": false, "--zero-terminated": false, "--debug": false,
		"--key": true, "--field-separator": true, "--buffer-size": true,
		"--batch-size": true, "--parallel": true, "--sort": true,
	}, map[string]bool{"--check": true}, -1)
}

func (policy scope) safeReadonlyUniq(args []string, cwd string) bool {
	// At most 1 positional operand: a second operand is an output file path.
	return policy.safeReadonlyStrictFileTool(args, cwd, "cdDiuz", "fsw", map[string]bool{
		"--count": false, "--repeated": false, "--all-repeated": false, "--group": false,
		"--ignore-case": false, "--unique": false, "--zero-terminated": false,
		"--skip-fields": true, "--skip-chars": true, "--check-chars": true,
	}, map[string]bool{"--all-repeated": true, "--group": true}, 1)
}

func (policy scope) safeReadonlyCut(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "nsz", "bcfd", map[string]bool{
		"--complement": false, "--only-delimited": false, "--zero-terminated": false,
		"--bytes": true, "--characters": true, "--fields": true, "--delimiter": true, "--output-delimiter": true,
	}, nil, -1)
}

func safeReadonlyTr(args []string) bool {
	posCount := 0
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
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			switch arg {
			case "--complement", "--delete", "--squeeze-repeats", "--truncate-set1":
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
				case 'c', 'C', 'd', 's', 't':
				default:
					return false
				}
			}
			continue
		}
		if strings.ContainsRune(arg, '\x00') {
			return false
		}
		seenOperand = true
		posCount++
	}
	return posCount >= 1 && posCount <= 2
}

func (policy scope) safeReadonlyNl(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "p", "bdfhilnsvw", map[string]bool{
		"--body-numbering": true, "--section-delimiter": true, "--footer-numbering": true,
		"--header-numbering": true, "--line-increment": true, "--join-blank-lines": true,
		"--number-format": true, "--no-renumber": false, "--number-separator": true,
		"--starting-line-number": true, "--number-width": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyDiff(args []string, cwd string) bool {
	// File-to-file non-recursive diff only: rejects -r/--recursive, --from-file, --to-file, -X/--exclude-from.
	return policy.safeReadonlyStrictFileTool(args, cwd, "abBcdeEinpNqstuwyZ", "CUWLFI", map[string]bool{
		"--brief": false, "--report-identical-files": false, "--unified": false, "--context": false,
		"--minimal": false, "--ignore-case": false, "--ignore-space-change": false,
		"--ignore-all-space": false, "--ignore-blank-lines": false, "--ignore-trailing-space": false,
		"--ignore-tab-expansion": false, "--new-file": false,
		"--strip-trailing-cr": false, "--show-c-function": false, "--side-by-side": false,
		"--suppress-common-lines": false, "--text": false, "--expand-tabs": false,
		"--no-dereference": false, "--color": false,
		"--width": true, "--label": true, "--show-function-line": true, "--ignore-matching-lines": true,
		"--tabsize": true,
	}, map[string]bool{"--unified": true, "--context": true, "--color": true}, 2)
}

func (policy scope) safeReadonlyCmp(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "bls", "in", map[string]bool{
		"--print-bytes": false, "--verbose": false, "--quiet": false, "--silent": false,
		"--ignore-initial": true, "--bytes": true,
	}, nil, 2)
}

func (policy scope) safeReadonlyComm(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "123iz", "", map[string]bool{
		"--check-order": false, "--nocheck-order": false, "--total": false,
		"--zero-terminated": false, "--output-delimiter": true,
	}, nil, 2)
}

func (policy scope) safeReadonlyPaste(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "sz", "d", map[string]bool{
		"--serial": false, "--zero-terminated": false, "--delimiters": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyTac(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "br", "s", map[string]bool{
		"--before": false, "--regex": false, "--separator": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyFold(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "bs", "w", map[string]bool{
		"--bytes": false, "--spaces": false, "--width": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyFmt(args []string, cwd string) bool {
	// Reject -p fail-closed: BSD/macOS fmt -p is boolean while GNU fmt -p takes a prefix argument; --prefix remains available.
	return policy.safeReadonlyStrictFileTool(args, cwd, "cstu", "wg", map[string]bool{
		"--crown-margin": false, "--split-only": false, "--tagged-paragraph": false, "--uniform-spacing": false,
		"--width": true, "--goal": true, "--prefix": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyExpand(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "i", "t", map[string]bool{
		"--initial": false, "--tabs": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyUnexpand(args []string, cwd string) bool {
	return policy.safeReadonlyStrictFileTool(args, cwd, "a", "t", map[string]bool{
		"--all": false, "--first-only": false, "--tabs": true,
	}, nil, -1)
}

func (policy scope) safeReadonlyColumn(args []string, cwd string) bool {
	// Omit -n fail-closed: BSD column -n is boolean while util-linux column -n takes a table name.
	return policy.safeReadonlyStrictFileTool(args, cwd, "txeLJd", "socNORTWH", map[string]bool{
		"--table": false, "--separator": true, "--output-separator": true, "--output-width": true,
		"--fillrows": false, "--json": false, "--table-columns": true, "--table-noheadings": false,
		"--table-order": true, "--table-right": true, "--table-truncate": true, "--table-hide": true,
		"--table-wrap": true, "--table-empty-lines": false, "--table-header-repeat": false,
	}, nil, -1)
}

func (policy scope) safeReadonlyStat(args []string, cwd string) bool {
	// Rejects -L/--dereference (symlink following) as well as -f and -t (whose arity differs between GNU and BSD/macOS stat).
	return policy.safeReadonlyStrictFileTool(args, cwd, "xsrln", "c", map[string]bool{
		"--format": true, "--printf": true, "--terse": false, "--file-system": false,
	}, nil, -1)
}

func (policy scope) safeReadonlyFile(args []string, cwd string) bool {
	// Rejects -L/--dereference, -f/--files-from, -m/--magic-file, -z/-Z/--uncompress, and -s/--special-files.
	return policy.safeReadonlyStrictFileTool(args, cwd, "biIhkN0", "", map[string]bool{
		"--brief": false, "--mime": false, "--mime-type": false, "--mime-encoding": false,
		"--no-dereference": false, "--keep-going": false, "--no-pad": false, "--print0": false,
	}, nil, -1)
}

// safeReadonlyGitConfigFlag allows strictly read-only display/formatting `-c key=value`
// options while rejecting executable, hook, credential, pager-command, or file-loading keys.
func safeReadonlyGitConfigFlag(kv string) bool {
	key, val, hasVal := strings.Cut(kv, "=")
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" || !hasVal {
		return false
	}
	if strings.HasPrefix(k, "advice.") {
		return true
	}
	if strings.HasPrefix(k, "pager.") {
		v := strings.ToLower(strings.TrimSpace(val))
		return v == "false" || v == "0" || v == "no" || v == "off"
	}
	switch k {
	case "core.quotepath", "core.autocrlf", "core.ignorecase", "core.filemode",
		"core.abbrev", "core.bare", "core.symlinks", "core.precomposeunicode",
		"core.eol", "core.safecrlf", "core.checkstat", "core.untrackedcache",
		"color.ui", "color.diff", "color.status", "color.branch", "color.grep",
		"color.interactive", "color.pager", "color.decorate",
		"diff.algorithm", "diff.renames", "diff.renamelimit", "diff.mnemonicprefix",
		"diff.noprefix", "diff.colormoved", "diff.colormovedws", "diff.context",
		"diff.interhunkcontext", "diff.statgraphwidth", "diff.statnamewidth",
		"diff.statwidth", "diff.dirstat", "diff.ignoresubmodules", "diff.submodule",
		"diff.wserrorhighlight",
		"log.abbrevcommit", "log.date", "log.decorate", "log.follow",
		"log.graphcolors", "log.showsignature", "log.initialdecoration",
		"status.showuntrackedfiles", "status.submodulesummary", "status.branch",
		"status.short", "status.aheadbehind", "status.relativepaths",
		"status.renames", "status.renamelimit",
		"grep.linenumber", "grep.patterntype", "grep.extendedregexp",
		"grep.fallbacktonoindex", "grep.fullname", "grep.threads", "grep.column",
		"merge.conflictstyle", "merge.renamelimit",
		"i18n.logoutputencoding", "i18n.commitencoding",
		"format.pretty", "format.subjectprefix", "format.numbered",
		"column.ui", "column.status", "column.branch", "column.tag",
		"tag.sort", "branch.sort", "versionsort.suffix":
		return true
	}
	return false
}

func (policy scope) safeReadonlyGitApplyCheck(args []string, cwd string) bool {
	hasCheck := false
	afterEnd := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") {
			switch a {
			case "--check", "--stat", "--numstat", "--summary", "-v", "--verbose", "-q", "--quiet",
				"--reverse", "-R", "--3way", "-3", "--ignore-space-change", "--ignore-whitespace",
				"--whitespace=nowarn", "--whitespace=warn", "--whitespace=error", "--whitespace=error-all":
				if a == "--check" || a == "--stat" || a == "--numstat" || a == "--summary" {
					hasCheck = true
				}
				continue
			case "-p", "--directory":
				if i+1 >= len(args) {
					return false
				}
				i++
				continue
			default:
				if strings.HasPrefix(a, "-p") || strings.HasPrefix(a, "--directory=") {
					continue
				}
				return false
			}
		}
		if !policy.readPath(a, cwd, false) {
			return false
		}
	}
	return hasCheck
}

func safeReadonlyGitNotes(args []string) bool {
	if len(args) == 0 {
		return true
	}
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--ref" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return false
			}
			i += 2
			continue
		}
		if strings.HasPrefix(a, "--ref=") {
			i++
			continue
		}
		break
	}
	if i >= len(args) {
		return true
	}
	switch args[i] {
	case "list", "show":
		for _, a := range args[i+1:] {
			if strings.HasPrefix(a, "-") {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (policy scope) safeReadonlyChecksum(cmd string, args []string, cwd string) bool {
	// Allow hashing and -c/--check over any non-protected readable file (including /tmp artifacts),
	// while strictly preserving credential path isolation via policy.readPath.
	if readonlyGuardedDir(policy.mask(cwd)) {
		return false
	}
	var shortBool, shortVal string
	var longFlags map[string]bool
	switch cmd {
	case "shasum":
		shortBool, shortVal = "btU0cws", "a"
		longFlags = map[string]bool{
			"--algorithm": true, "--binary": false, "--text": false,
			"--UNIVERSAL": false, "--01": false, "--tag": false,
			"--check": false, "--warn": false, "--status": false, "--quiet": false, "--strict": false, "--ignore-missing": false,
		}
	case "b2sum":
		shortBool, shortVal = "btzcw", "l"
		longFlags = map[string]bool{
			"--binary": false, "--text": false, "--tag": false, "--zero": false, "--length": true,
			"--check": false, "--warn": false, "--status": false, "--quiet": false, "--strict": false, "--ignore-missing": false,
		}
	case "md5":
		shortBool, shortVal = "qrp", "s"
	default:
		shortBool = "btzcw"
		longFlags = map[string]bool{
			"--binary": false, "--text": false, "--tag": false, "--zero": false,
			"--check": false, "--warn": false, "--status": false, "--quiet": false, "--strict": false, "--ignore-missing": false,
		}
	}
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			takesVal, ok := longFlags[key]
			if !ok {
				return false
			}
			if takesVal && !inline {
				if i+1 >= len(args) {
					return false
				}
				i++
			} else if !takesVal && inline {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				ch := rune(arg[j])
				if strings.ContainsRune(shortBool, ch) {
					continue
				}
				if strings.ContainsRune(shortVal, ch) {
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					break
				}
				return false
			}
			continue
		}
		if arg == "-" && !afterEnd {
			continue
		}
		if policy.stdinOnly {
			return false
		}
		if !policy.readPath(arg, cwd, false) {
			return false
		}
	}
	return true
}

func safeReadonlyPathNameUtil(cmd string, args []string) bool {
	multi := false
	posCount := 0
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
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--zero":
				if inline {
					return false
				}
			case "--multiple":
				if cmd != "basename" || inline {
					return false
				}
				multi = true
			case "--suffix":
				if cmd != "basename" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				multi = true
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
				case 'z':
				case 'a':
					if cmd != "basename" {
						return false
					}
					multi = true
				case 's':
					if cmd != "basename" {
						return false
					}
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					multi = true
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if strings.ContainsRune(arg, '\x00') {
			return false
		}
		seenOperand = true
		posCount++
	}
	if posCount == 0 {
		return false
	}
	if cmd == "basename" && !multi && posCount > 2 {
		return false
	}
	return true
}

func safeReadonlyUname(args []string) bool {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			switch arg {
			case "--all", "--kernel-name", "--nodename", "--kernel-release",
				"--kernel-version", "--machine", "--processor",
				"--hardware-platform", "--operating-system":
			default:
				return false
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				if !strings.ContainsRune("asnrvmpio", rune(arg[j])) {
					return false
				}
			}
			continue
		}
		return false
	}
	return true
}

func safeReadonlySysInfo(cmd string, args []string) bool {
	switch cmd {
	case "whoami":
		return len(args) == 0
	case "uptime":
		for _, arg := range args {
			if strings.HasPrefix(arg, "--") {
				if arg != "--pretty" && arg != "--since" {
					return false
				}
				continue
			}
			if strings.HasPrefix(arg, "-") && len(arg) > 1 {
				for j := 1; j < len(arg); j++ {
					if arg[j] != 'p' && arg[j] != 's' {
						return false
					}
				}
				continue
			}
			return false
		}
		return true
	case "nproc":
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--all" {
				continue
			}
			if key, val, inline := strings.Cut(arg, "="); key == "--ignore" {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" {
					return false
				}
				for j := 0; j < len(val); j++ {
					if val[j] < '0' || val[j] > '9' {
						return false
					}
				}
				continue
			}
			return false
		}
		return true
	case "free":
		for _, arg := range args {
			if strings.HasPrefix(arg, "--") {
				switch arg {
				case "--bytes", "--kibi", "--mebi", "--gibi", "--tebi",
					"--kilo", "--mega", "--giga", "--human", "--si",
					"--total", "--wide", "--lohi":
				default:
					return false
				}
				continue
			}
			if strings.HasPrefix(arg, "-") && len(arg) > 1 {
				for j := 1; j < len(arg); j++ {
					if !strings.ContainsRune("bkmghtwl", rune(arg[j])) {
						return false
					}
				}
				continue
			}
			return false
		}
		return true
	default:
		return false
	}
}

func safeReadonlyDate(args []string) bool {
	seenFormat := false
	noSet := false
	hasInputFormat := false
	nonFormatPos := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.ContainsRune(a, '\x00') {
			return false
		}
		switch {
		case strings.HasPrefix(a, "+"):
			if seenFormat {
				return false
			}
			seenFormat = true
		case a == "-u" || a == "-R" || a == "--utc" || a == "--universal" || a == "--rfc-email" || a == "--rfc-2822":
		case a == "-I" || a == "--iso-8601":
		case strings.HasPrefix(a, "--date="):
			if strings.TrimPrefix(a, "--date=") == "" {
				return false
			}
		case a == "--date":
			if i+1 >= len(args) || args[i+1] == "" {
				return false
			}
			i++
		case strings.HasPrefix(a, "-I"):
			switch strings.TrimPrefix(a, "-I") {
			case "date", "hours", "minutes", "seconds", "ns":
			default:
				return false
			}
		case strings.HasPrefix(a, "--iso-8601="):
			switch strings.TrimPrefix(a, "--iso-8601=") {
			case "date", "hours", "minutes", "seconds", "ns":
			default:
				return false
			}
		case strings.HasPrefix(a, "--rfc-3339="):
			switch strings.TrimPrefix(a, "--rfc-3339=") {
			case "date", "seconds", "ns":
			default:
				return false
			}
		case a == "--rfc-3339":
			if i+1 >= len(args) {
				return false
			}
			i++
			switch args[i] {
			case "date", "seconds", "ns":
			default:
				return false
			}
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'u', 'R':
				case 'j':
					noSet = true
				case 'I':
					switch a[j+1:] {
					case "", "date", "hours", "minutes", "seconds", "ns":
					default:
						return false
					}
					j = len(a)
				case 'v', 'z', 'f':
					var val string
					if j+1 < len(a) {
						val = a[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if val == "" || strings.ContainsRune(val, '\x00') {
						return false
					}
					if a[j] == 'f' {
						hasInputFormat = true
					}
					j = len(a)
				default:
					return false
				}
			}
		case !strings.HasPrefix(a, "-") && a != "":
			nonFormatPos++
		default:
			return false
		}
	}
	if hasInputFormat || nonFormatPos > 0 {
		return noSet && nonFormatPos == 1
	}
	return true
}

func safeReadonlyHostname(args []string) bool {
	if len(args) == 0 {
		return true
	}
	if len(args) != 1 {
		return false
	}
	switch args[0] {
	case "-s", "-f", "-d", "-i", "-I", "-a",
		"--short", "--fqdn", "--domain", "--ip-address", "--all-ip-addresses", "--alias":
		return true
	default:
		return false
	}
}

func safeReadonlyID(args []string) bool {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			switch arg {
			case "--user", "--group", "--groups", "--name", "--real":
			default:
				return false
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				if !strings.ContainsRune("ugGnr", rune(arg[j])) {
					return false
				}
			}
			continue
		}
		return false
	}
	return true
}

func safeReadonlyEcho(args []string) bool {
	for _, a := range args {
		if strings.ContainsRune(a, '\x00') {
			return false
		}
	}
	return true
}

func safeReadonlyPrintf(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		if strings.ContainsRune(a, '\x00') {
			return false
		}
	}
	if args[0] == "--" {
		args = args[1:]
		if len(args) == 0 {
			return false
		}
	} else if strings.HasPrefix(args[0], "-") && args[0] != "-" {
		// Reject any leading option (including bash/zsh -v variable assignment and zsh -s/-u/-p flags).
		return false
	}
	fmtStr := args[0]
	var specs []byte
	for i := 0; i < len(fmtStr); i++ {
		if fmtStr[i] == '\\' {
			i++
			if i >= len(fmtStr) {
				return false
			}
			switch fmtStr[i] {
			case '\\', 'a', 'b', 'f', 'n', 'r', 't', 'v', 'e', 'E', '"', '\'':
				continue
			default:
				// Reject \u, \U, \x, octal \0-\7, \c, etc. (zsh/ksh expand \u0025/\U00000025 to '%' before directive parsing).
				return false
			}
		}
		if fmtStr[i] != '%' {
			continue
		}
		i++
		if i >= len(fmtStr) {
			return false
		}
		if fmtStr[i] == '%' {
			continue
		}
		for i < len(fmtStr) && strings.IndexByte("-+ #0", fmtStr[i]) >= 0 {
			i++
		}
		for i < len(fmtStr) && fmtStr[i] >= '0' && fmtStr[i] <= '9' {
			i++
		}
		if i < len(fmtStr) && fmtStr[i] == '.' {
			i++
			for i < len(fmtStr) && fmtStr[i] >= '0' && fmtStr[i] <= '9' {
				i++
			}
		}
		if i >= len(fmtStr) {
			return false
		}
		switch fmtStr[i] {
		case 's', 'b', 'c', 'q', 'd', 'i', 'o', 'u', 'x', 'X', 'e', 'E', 'f', 'F', 'g', 'G':
			specs = append(specs, fmtStr[i])
		default:
			// Reject %n (variable write/RCE in zsh/ksh), dynamic * width/precision, %m$ positional args, and unknown specifiers.
			return false
		}
	}
	if len(specs) == 0 {
		return true
	}
	for idx, arg := range args[1:] {
		switch specs[idx%len(specs)] {
		case 's', 'b', 'c', 'q':
		case 'd', 'i', 'o', 'u', 'x', 'X':
			if !isPlainNumberLiteral(arg, false) {
				return false
			}
		default:
			if !isPlainNumberLiteral(arg, true) {
				return false
			}
		}
	}
	return true
}

func isPlainNumberLiteral(s string, allowDot bool) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '+' || s[0] == '-' {
		i++
	}
	digits := 0
	seenDot := false
	for ; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			digits++
			continue
		}
		if allowDot && c == '.' && !seenDot {
			seenDot = true
			continue
		}
		return false
	}
	return digits > 0
}

func normalizeReadonlySlash(p string) string {
	return strings.ReplaceAll(filepath.ToSlash(p), "\\", "/")
}

func hasWindowsDrivePrefix(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':'
}

func isUnsafeCrossOSOrUNCPath(arg string) bool {
	if strings.HasPrefix(arg, `\`) {
		return true
	}
	norm := normalizeReadonlySlash(arg)
	if strings.HasPrefix(norm, "//") {
		return true
	}
	if strings.HasPrefix(norm, "/") && !filepath.IsAbs(arg) {
		return true
	}
	return false
}

func readonlyGuardedTarget(arg, cwd string) bool {
	normArg := normalizeReadonlySlash(arg)
	if readonlyGuardedDir(normArg) {
		return true
	}
	if cwd != "" && !filepath.IsAbs(arg) && !strings.HasPrefix(normArg, "/") {
		if readonlyGuardedDir(normalizeReadonlySlash(cwd) + "/" + normArg) {
			return true
		}
	}
	return false
}

func (policy scope) validPathSyntax(arg, cwd string, allowParent bool) bool {
	if arg == "" || strings.ContainsRune(arg, '\x00') {
		return false
	}
	if strings.HasPrefix(arg, "~") || strings.ContainsAny(arg, "*?[]{}$") || hasWindowsDrivePrefix(arg) || isUnsafeCrossOSOrUNCPath(arg) {
		return false
	}
	if readonlyGuardedDir(policy.mask(cwd)) || readonlyGuardedTarget(policy.mask(arg), policy.mask(cwd)) {
		return false
	}
	for _, seg := range strings.Split(normalizeReadonlySlash(policy.mask(arg)), "/") {
		if (!allowParent && seg == "..") || readonlyCredentialSegment(seg) {
			return false
		}
	}
	return true
}

func (policy scope) workspacePath(arg, cwd string) bool {
	return policy.validPathSyntax(arg, cwd, false) && policy.inWorkspace(arg, cwd)
}

func readonlyGuardedDir(dir string) bool {
	if dir == "" {
		return false
	}
	slash := strings.ToLower(path.Clean(normalizeReadonlySlash(dir)))
	if slash == ".config/gh" || strings.HasPrefix(slash, ".config/gh/") ||
		strings.HasSuffix(slash, "/.config/gh") || strings.Contains(slash, "/.config/gh/") ||
		slash == ".config/gcloud" || strings.HasPrefix(slash, ".config/gcloud/") ||
		strings.HasSuffix(slash, "/.config/gcloud") || strings.Contains(slash, "/.config/gcloud/") {
		return true
	}
	for _, seg := range strings.Split(slash, "/") {
		if readonlyCredentialSegment(seg) {
			return true
		}
	}
	return false
}

func readonlyCredentialSegment(seg string) bool {
	n := strings.ToLower(seg)
	switch {
	case n == "", n == ".":
		return false
	case n == ".env", strings.HasPrefix(n, ".env."), strings.HasSuffix(n, ".env"),
		strings.HasSuffix(n, ".cred"), strings.HasSuffix(n, ".creds"),
		strings.HasSuffix(n, ".pem"), strings.HasSuffix(n, ".key"),
		strings.HasSuffix(n, ".p12"), strings.HasSuffix(n, ".pfx"),
		strings.HasSuffix(n, ".keychain"), strings.HasSuffix(n, ".keychain-db"),
		strings.HasPrefix(n, "id_rsa"), strings.HasPrefix(n, "id_ed25519"), strings.HasPrefix(n, "id_ecdsa"),
		n == "hub.json", n == "credentials.json", n == "auth.json", n == "secrets.json", n == "admin.cred",
		n == ".netrc", n == ".npmrc", n == ".pypirc", n == ".git-credentials", n == "hosts.yml",
		n == ".ssh", n == ".aws", n == ".gnupg", n == ".docker", n == ".kube",
		n == ".persona", n == compat.StateDir, n == ".claude", n == ".codex", n == ".claude.json",
		strings.Contains(n, "launcher-settings"):
		return true
	}
	return false
}

// safeReadonlyFilterWithFiles accepts a stdin-only jq/yq/sed/awk filter or one
// followed by one or more safe workspace file operands (with optional `--`).
func (policy scope) safeReadonlyFilterWithFiles(words []string, cwd string) bool {
	query := shellread.StreamFilter
	if words[0] == "yq" {
		query = shellread.YqQuery
	}
	if query(words) {
		return true
	}
	splitQuery := query
	if words[0] == "jq" {
		// File-bearing jq invocations must provide an explicit filter before file operands.
		splitQuery = shellread.JqFilterWithExpr
	}
	isAwk := words[0] == "awk"
	for split := len(words) - 1; split >= 2; split-- {
		if !splitQuery(words[:split]) {
			continue
		}
		rest := words[split:]
		afterDashDash := false
		if rest[0] == "--" {
			afterDashDash = true
			rest = rest[1:]
		}
		if len(rest) == 0 {
			continue
		}
		allOK := true
		for _, f := range rest {
			if !afterDashDash && strings.HasPrefix(f, "-") {
				allOK = false
				break
			}
			if isAwk && strings.Contains(f, "=") {
				allOK = false
				break
			}
			if !policy.readPath(f, cwd, false) {
				allOK = false
				break
			}
		}
		if allOK {
			return true
		}
	}
	return false
}

// Additional stdin consumers still pass through the full argument checks.
func stdinStage(w []string) bool {
	a := w[1:]
	switch w[0] {
	case "personad":
		return len(a) == 3 && a[0] == "tool" && isReadonlyPersonaTool(a[1]) && a[2] == "-"
	case "rev", "tr":
		return w[0] == "tr" || len(a) == 0
	case "yq":
		return shellread.YqQuery(w)
	case "paste", "expand", "unexpand", "strings", "column", "sort", "uniq", "cut", "nl", "tac", "fold", "fmt",
		"sha1sum", "sha224sum", "sha256sum", "sha384sum", "sha512sum", "b2sum", "md5sum", "md5", "shasum":
		return scope{stdinOnly: true}.safeReadonlySegment(w, "")
	}
	return shellread.StreamFilter(w)
}

func isUnsignedDigits(s string) bool {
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

func (policy scope) safeReadonlyDu(args []string, cwd string) bool {
	afterEnd := false
	found := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--summarize", "--human-readable", "--total", "--all", "--bytes", "--one-file-system",
				"--apparent-size", "--si", "--inodes", "--separate-dirs", "--null", "--count-links":
				if inline {
					return false
				}
			case "--time":
				if inline {
					switch val {
					case "atime", "access", "use", "ctime", "status", "mtime", "birth", "creation":
					default:
						return false
					}
				}
			case "--max-depth":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !isUnsignedDigits(val) {
					return false
				}
			case "--exclude", "--block-size", "--threshold", "--time-style":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" || (flag != "--threshold" && strings.HasPrefix(val, "-")) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 's', 'h', 'k', 'l', 'm', 'g', 'b', 'a', 'c', 'x', 'P', 'S', '0':
				case 'd':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !isUnsignedDigits(val) {
						return false
					}
					j = len(a)
				case 'B', 't', 'I':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if val == "" || (a[j] != 't' && strings.HasPrefix(val, "-")) {
						return false
					}
					j = len(a)
				default:
					return false
				}
			}
			continue
		}
		found = true
		if !policy.readPath(a, cwd, true) {
			return false
		}
	}
	return found || policy.readPath(".", cwd, true)
}

func (policy scope) safeReadonlyDf(args []string, cwd string) bool {
	afterEnd := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--human-readable", "--print-type", "--portability", "--inodes", "--local",
				"--si", "--all", "--total":
				if inline {
					return false
				}
			case "--output":
				// Optional inline =FIELD_LIST; never consumes the following argument.
				if inline && val == "" {
					return false
				}
			case "--type", "--exclude-type", "--block-size":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" || strings.HasPrefix(val, "-") {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'h', 'T', 'k', 'm', 'g', 'P', 'i', 'l', 'a', 'H', 'Y':
				case 't', 'x', 'B':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if val == "" || strings.HasPrefix(val, "-") {
						return false
					}
					j = len(a)
				default:
					return false
				}
			}
			continue
		}
		if !policy.readPath(a, cwd, false) {
			return false
		}
	}
	return true
}

func (policy scope) safeReadonlyRealpathReadlink(cmd string, args []string, cwd string) bool {
	shortFlags := "femnqsvz"
	if cmd == "realpath" {
		// Omit -L/--logical because it resolves ".." before expanding symlinks,
		// which diverges from policy.readPath's physical-path validation.
		shortFlags = "emqszP"
	}
	afterEnd := false
	found := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			if found {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			if found {
				return false
			}
			key, val, inline := strings.Cut(a, "=")
			switch key {
			case "--canonicalize-existing", "--canonicalize-missing", "--quiet", "--zero":
				if inline {
					return false
				}
			case "--canonicalize", "--no-newline", "--silent", "--verbose":
				if cmd != "readlink" || inline {
					return false
				}
			case "--strip", "--no-symlinks", "--physical":
				if cmd != "realpath" || inline {
					return false
				}
			case "--relative-to", "--relative-base":
				if cmd != "realpath" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" || !policy.readPath(val, cwd, false) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			if found {
				return false
			}
			for j := 1; j < len(a); j++ {
				if strings.IndexByte(shortFlags, a[j]) < 0 {
					return false
				}
			}
			continue
		}
		found = true
		if !policy.readPath(a, cwd, false) {
			return false
		}
	}
	return found || policy.readPath(".", cwd, false)
}
