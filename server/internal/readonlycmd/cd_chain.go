package readonlycmd

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
)

// evaluateCDChain evaluates a flattened command line that contains a `cd`
// segment. It is only reached for node-local dispatch scopes (policy.local),
// where the filesystem can be inspected.
//
// The chain tracks two working directories, matching the shell:
//   - logicCwd is the lexical PWD a default `cd` (-L) reports. `..` is popped
//     lexically against this path, so a symlink component is NOT followed before
//     the pop.
//   - physCwd is the kernel/physical cwd used to resolve later relative paths.
//
// A `-P` cd resolves `..` physically. A default/-L cd is accepted only when its
// lexical-`..` landing and the physical-first landing are the same directory;
// a disagreement is the symlink-plus-`..` ambiguity and fails closed. Any
// control-flow shape that could give `cd` a different scope (pipes, '||',
// subshells, groups, negation) or any cd form that is not a single literal
// directory also fails closed.
func (policy scope) evaluateCDChain(segments [][]string, line, cwd string, external ExternalClassifier) (Verdict, bool) {
	if !shellread.SequentialChain(line) {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}, true
	}
	// Conditional-skip guard. Inside one ';' / newline statement, a `cd` is only
	// guaranteed to run when every command to its left in the '&&' list is also a
	// cd (those cds were themselves proven). A non-cd left side may fail and skip
	// the cd. If such a conditional cd is followed by another top-level
	// statement, that later statement runs regardless and would be checked against
	// a cwd the shell may not have changed. Tracking every possible cwd is out of
	// scope, so this mixed shape is refused. A conditional cd in the LAST
	// statement stays provable: anything after it in the same '&&' list only runs
	// when the cd succeeds.
	groups, ok := shellread.SequentialChainGroups(line)
	if !ok {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}, true
	}
	if conditionalCDFollowedByStatement(groups) {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}, true
	}
	physCwd := cwd
	logicCwd := policy.logicalRoot
	if logicCwd == "" {
		logicCwd = cwd
	}
	for _, w := range segments {
		if w[0] == "cd" {
			// An external classifier owns gated tools, never the cd builtin in
			// practice; honor a handled denial, but still validate and propagate
			// the directory ourselves so cwd tracking cannot be bypassed.
			if external != nil {
				if handled, allowed := external(w[0], w[1:], physCwd); handled && !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}, true
				}
			}
			nextPhys, nextLogic, verdict := policy.resolveCD(w, physCwd, logicCwd)
			if !verdict.Allowed {
				return verdict, true
			}
			physCwd = nextPhys
			logicCwd = nextLogic
			continue
		}
		if external != nil {
			if handled, allowed := external(w[0], w[1:], physCwd); handled {
				if !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}, true
				}
				continue
			}
		}
		denied := false
		policy.denied = &denied
		if !policy.safeReadonlySegment(w, physCwd) {
			code := "deny_command_unproven"
			if denied {
				code = "deny_protected_path"
			}
			return Verdict{Code: code, Subject: w[0]}, true
		}
	}
	return Verdict{Allowed: true}, true
}

// resolveCD validates one literal cd and returns the next physical and logical
// working directories.
func (policy scope) resolveCD(w []string, physCwd, logicCwd string) (string, string, Verdict) {
	dir, physicalMode, ok := parseLiteralCD(w[1:])
	if !ok {
		// Bare `cd` (HOME), `cd -` (OLDPWD), extra arguments or unsupported
		// flags are not a single provable literal directory. Variable and
		// command-substitution forms already fail CheckedPipeline with
		// deny_shell_syntax before reaching this propagator.
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	if !cdOperandCDPATHProvable(dir) {
		// A bare relative operand (e.g. `sub`, `links/x`, `sub/..`) is resolved
		// by bash against the caller's CDPATH before the current directory. The
		// hook cannot observe or pin the interactive shell's CDPATH, so a same
		// named tree elsewhere could be entered. Require a provable form and point
		// the guidance at `./sub`.
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}

	// Physical-first interpretation (symlinks resolved before ".."). This is
	// also the path gate every other segment and `git -C` use.
	denied := false
	policy.denied = &denied
	if !policy.readPath(dir, physCwd, false) {
		code := "deny_command_unproven"
		if denied {
			code = "deny_protected_path"
		}
		return "", "", Verdict{Code: code, Subject: "cd"}
	}
	physFirst, ok := policy.resolve(dir, physCwd)
	if !ok {
		return "", "", Verdict{Code: "deny_protected_path", Subject: "cd"}
	}
	if policy.protectedAncestor(physFirst) {
		// Refuse to land on a home/state root or a filesystem root, mirroring
		// the `git -C` guard. Deeper ordinary subdirectories are unaffected.
		return "", "", Verdict{Code: "deny_protected_path", Subject: "cd"}
	}
	info, err := os.Stat(physFirst)
	if err != nil || !info.IsDir() {
		// A cd target that is missing or not a directory cannot be the effective
		// cwd; tolerating it would recreate the missing-relative-path confusion.
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	if !dirSearchable(physFirst) {
		// Deterministic runtime cd failure (no search permission). With a ';'
		// separator the next segment would run in the old cwd, so do not
		// propagate the target as if cd succeeded.
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}

	if physicalMode {
		// cd -P resolves ".." physically and sets PWD to the physical path.
		return physFirst, physFirst, Verdict{Allowed: true}
	}

	// cd -L / default: bash pops ".." lexically against the logical PWD.
	newLogic := lexicalJoin(logicCwd, dir)
	lexPhys, ok := physicalPath(newLogic)
	if !ok {
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	// Consistency guard: when the lexical-`..` landing and the physical-first
	// landing differ, a symlink was crossed by "..". The two models disagree
	// about the effective cwd; fail closed instead of guessing.
	if filepath.Clean(lexPhys) != filepath.Clean(physFirst) {
		return "", "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	// Consistent: the kernel cwd is physFirst. Keep the lexical logical path so
	// a later ".." pops the symlink component the way bash -L does.
	return physFirst, newLogic, Verdict{Allowed: true}
}

// lexicalJoin joins an absolute logical base with a cd argument using lexical
// ".." handling. An absolute argument replaces the base.
func lexicalJoin(base, arg string) string {
	if filepath.IsAbs(arg) {
		return filepath.Clean(arg)
	}
	return filepath.Clean(filepath.Join(base, arg))
}

// conditionalCDFollowedByStatement reports whether some `cd` in a top-level
// statement has a non-cd command to its left in the same '&&' list while that
// statement is not the final one. Such a cd may be skipped by a failed left
// side, yet the following ';' / newline statement still runs in the old cwd.
func conditionalCDFollowedByStatement(groups [][]string) bool {
	for gi, names := range groups {
		sawNonCD := false
		for _, name := range names {
			if name == "cd" {
				if sawNonCD && gi < len(groups)-1 {
					return true
				}
				continue
			}
			sawNonCD = true
		}
	}
	return false
}

// cdOperandCDPATHProvable reports whether a literal cd operand is independent
// of the caller's CDPATH lookup. Bash consults CDPATH for any relative operand
// that is not exactly "." / ".." and does not start with "./" or "../"; an
// absolute operand bypasses CDPATH entirely. This mirrors the same gate used
// by the Lark literal-directory normalizer.
func cdOperandCDPATHProvable(dir string) bool {
	if filepath.IsAbs(dir) {
		return true
	}
	if dir == "." || dir == ".." {
		return true
	}
	return strings.HasPrefix(dir, "./") || strings.HasPrefix(dir, "../")
}

// parseLiteralCD accepts only a single literal cd directory with the supported
// -L/-P mode options. The words have already been proven literal (no
// expansion/glob) by CheckedPipeline.
//
// Bash parses cd options only before the first positional operand and lets the
// LAST of -L/-P win (including inside a clustered short option such as -PL).
// Anything else — unknown options (-e/-@), clustered unsupported flags, a lone
// `-` (OLDPWD), more than one operand, or no directory — is rejected so the
// caller fails closed. A `--` ends option parsing; following -L/-P tokens are
// literal directory names.
func parseLiteralCD(args []string) (dir string, physicalMode bool, ok bool) {
	physical := false
	optionsDone := false
	haveDir := false
	for _, a := range args {
		if !optionsDone && !haveDir {
			if a == "--" {
				optionsDone = true
				continue
			}
			// A lone "-" is OLDPWD, which is not statically provable.
			if a == "-" {
				return "", false, false
			}
			// A clustered short option such as "-PL"/"-LP": each rune is an
			// option, and the last L/P determines the mode. Any other rune makes
			// the cluster unsupported and we fail closed.
			if strings.HasPrefix(a, "-") && a != "-" {
				cluster := strings.TrimPrefix(a, "-")
				if cluster == "" {
					return "", false, false
				}
				for _, r := range cluster {
					switch r {
					case 'P':
						physical = true
					case 'L':
						physical = false
					default:
						return "", false, false
					}
				}
				continue
			}
		}
		// Positional operand. Bash stops option parsing at the first operand, so
		// any further token (including a trailing -L/-P) is a second argument.
		if haveDir {
			return "", false, false
		}
		dir = a
		haveDir = true
	}
	if !haveDir {
		return "", false, false // bare `cd` resolves to $HOME
	}
	return dir, physical, true
}
