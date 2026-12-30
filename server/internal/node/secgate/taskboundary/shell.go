package taskboundary

import (
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"mvdan.cc/sh/v3/syntax"
)

const maxShellWrapDepth = 8

type resolvedArg struct {
	val    string
	static bool
}

type varValue struct {
	val     string
	known   bool
	nameref bool
}

type shellCall struct {
	args []resolvedArg
}

// parseShellCalls parses a POSIX/bash script into all static/dynamic command invocations,
// tracking simple sequential constant assignments and failing closed on syntax errors.
func parseShellCalls(cmd string, depth int) ([]shellCall, bool) {
	if depth > maxShellWrapDepth {
		return nil, false
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(cmd), "")
	if err != nil {
		return nil, false
	}
	var calls []shellCall
	env := map[string]varValue{}
	ok := collectStmts(file.Stmts, env, &calls, depth, false)
	return calls, ok
}

func collectStmts(stmts []*syntax.Stmt, env map[string]varValue, calls *[]shellCall, depth int, conditional bool) bool {
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		if !collectStmt(stmt, env, calls, depth, conditional) {
			return false
		}
	}
	return true
}

func collectStmt(stmt *syntax.Stmt, env map[string]varValue, calls *[]shellCall, depth int, conditional bool) bool {
	if stmt == nil {
		return true
	}
	stmtEnv := env
	stmtCond := conditional
	if stmt.Background || stmt.Coprocess {
		stmtEnv = maps.Clone(env)
		stmtCond = true
	}
	for _, redir := range stmt.Redirs {
		if redir == nil {
			continue
		}
		if redir.Word != nil && !collectWordSubsts(redir.Word, stmtEnv, calls, depth) {
			return false
		}
		if redir.Hdoc != nil && !collectWordSubsts(redir.Hdoc, stmtEnv, calls, depth) {
			return false
		}
	}
	return collectCommand(stmt.Cmd, stmtEnv, calls, depth, stmtCond)
}

func collectCommand(cmd syntax.Command, env map[string]varValue, calls *[]shellCall, depth int, conditional bool) bool {
	if cmd == nil {
		return true
	}
	switch x := cmd.(type) {
	case *syntax.CallExpr:
		for _, assign := range x.Assigns {
			if assign == nil {
				continue
			}
			if assign.Index != nil && !collectArithmExpr(assign.Index, env, calls, depth) {
				return false
			}
			if assign.Value != nil && !collectWordSubsts(assign.Value, env, calls, depth) {
				return false
			}
			if assign.Array != nil && !collectNodeSubsts(assign.Array, env, calls, depth) {
				return false
			}
			if assign.Name == nil {
				continue
			}
			if len(x.Args) == 0 {
				name := assign.Name.Value
				if cur, ok := env[name]; ok && cur.nameref {
					taintAllEnv(env)
					continue
				}
				if conditional || assign.Append || assign.Array != nil || assign.Index != nil {
					env[name] = varValue{known: false}
				} else if assign.Value == nil {
					env[name] = varValue{val: "", known: true}
				} else if v, ok := evalWord(assign.Value, env); ok {
					env[name] = varValue{val: v, known: true}
				} else {
					env[name] = varValue{known: false}
				}
			}
		}
		if len(x.Args) == 0 {
			return true
		}
		args := make([]resolvedArg, 0, len(x.Args))
		for _, w := range x.Args {
			if !collectWordSubsts(w, env, calls, depth) {
				return false
			}
			v, ok := evalWord(w, env)
			args = append(args, resolvedArg{val: v, static: ok})
		}
		*calls = append(*calls, shellCall{args: args})
		taintBuiltinVars(args, env)
		return unwrapCall(args, calls, depth)

	case *syntax.BinaryCmd:
		if x.Op == syntax.Pipe || x.Op == syntax.PipeAll {
			if !collectStmt(x.X, maps.Clone(env), calls, depth, true) {
				return false
			}
			return collectStmt(x.Y, maps.Clone(env), calls, depth, true)
		}
		branchCond := conditional || x.Op == syntax.OrStmt || x.Op == syntax.AndStmt
		if !collectStmt(x.X, env, calls, depth, conditional) {
			return false
		}
		return collectStmt(x.Y, env, calls, depth, branchCond)

	case *syntax.Subshell:
		return collectStmts(x.Stmts, maps.Clone(env), calls, depth, true)

	case *syntax.Block:
		return collectStmts(x.Stmts, env, calls, depth, conditional)

	case *syntax.IfClause:
		if !collectStmts(x.Cond, env, calls, depth, true) {
			return false
		}
		if !collectStmts(x.Then, env, calls, depth, true) {
			return false
		}
		if x.Else != nil {
			return collectCommand(x.Else, env, calls, depth, true)
		}
		return true

	case *syntax.WhileClause:
		if !collectStmts(x.Cond, env, calls, depth, true) {
			return false
		}
		return collectStmts(x.Do, env, calls, depth, true)

	case *syntax.ForClause:
		switch loop := x.Loop.(type) {
		case nil:
		case *syntax.WordIter:
			if loop.Name != nil {
				env[loop.Name.Value] = varValue{known: false}
			}
			for _, item := range loop.Items {
				if !collectWordSubsts(item, env, calls, depth) {
					return false
				}
			}
		case *syntax.CStyleLoop:
			for _, expr := range []syntax.ArithmExpr{loop.Init, loop.Cond, loop.Post} {
				if !collectArithmExpr(expr, env, calls, depth) {
					return false
				}
			}
		default:
			return false
		}
		return collectStmts(x.Do, env, calls, depth, true)

	case *syntax.CaseClause:
		if !collectWordSubsts(x.Word, env, calls, depth) {
			return false
		}
		for _, item := range x.Items {
			if item == nil {
				continue
			}
			for _, pat := range item.Patterns {
				if !collectWordSubsts(pat, env, calls, depth) {
					return false
				}
			}
			if !collectStmts(item.Stmts, env, calls, depth, true) {
				return false
			}
		}
		return true

	case *syntax.FuncDecl:
		return collectStmt(x.Body, maps.Clone(env), calls, depth, true)

	case *syntax.TimeClause:
		return collectStmt(x.Stmt, env, calls, depth, conditional)

	case *syntax.CoprocClause:
		return collectStmt(x.Stmt, maps.Clone(env), calls, depth, true)

	case *syntax.DeclClause:
		isNameref := x.Variant != nil && x.Variant.Value == "nameref"
		nonLiteral := isNameref
		dynamicDecl := false
		endFlags := false
		for _, assign := range x.Args {
			if assign == nil {
				continue
			}
			if assign.Index != nil && !collectArithmExpr(assign.Index, env, calls, depth) {
				return false
			}
			if assign.Value != nil && !collectWordSubsts(assign.Value, env, calls, depth) {
				return false
			}
			if assign.Array != nil && !collectNodeSubsts(assign.Array, env, calls, depth) {
				return false
			}
			if !endFlags && assign.Name == nil && assign.Value != nil {
				v, ok := evalWord(assign.Value, env)
				if !ok {
					dynamicDecl = true
					nonLiteral = true
					continue
				}
				if v == "--" {
					endFlags = true
					continue
				}
				if strings.HasPrefix(v, "-") && len(v) > 1 {
					for _, ch := range v[1:] {
						switch ch {
						case 'n':
							isNameref = true
							nonLiteral = true
						case 'x', 'r', 'g', 't':
							// Attribute flags that preserve literal string assignment.
						default:
							// -i, -l, -u, -a, -A, -f, -F, -p, or unknown flags.
							nonLiteral = true
						}
					}
				} else if strings.HasPrefix(v, "+") && len(v) > 1 {
					for _, ch := range v[1:] {
						switch ch {
						case 'n', 'i', 'l', 'u':
							nonLiteral = true
						}
					}
				}
			}
		}
		if dynamicDecl {
			taintAllEnv(env)
		}
		for _, assign := range x.Args {
			if assign == nil || assign.Name == nil {
				continue
			}
			name := assign.Name.Value
			if isNameref {
				env[name] = varValue{known: false, nameref: true}
				if assign.Value != nil {
					if target, ok := evalWord(assign.Value, env); ok {
						taintEnvVar(env, baseVarName(target))
					} else {
						taintAllEnv(env)
					}
				}
				continue
			}
			if cur, ok := env[name]; ok && cur.nameref {
				taintAllEnv(env)
				continue
			}
			if !conditional && !nonLiteral && !dynamicDecl && assign.Value != nil && assign.Index == nil && assign.Array == nil && !assign.Append {
				if v, ok := evalWord(assign.Value, env); ok {
					env[name] = varValue{val: v, known: true}
					continue
				}
			}
			env[name] = varValue{known: false}
		}
		return true

	case *syntax.ArithmCmd:
		return collectArithmExpr(x.X, env, calls, depth)

	case *syntax.TestClause:
		if x.X == nil {
			return true
		}
		return collectNodeSubsts(x.X, env, calls, depth)

	case *syntax.LetClause:
		for _, expr := range x.Exprs {
			if !collectArithmExpr(expr, env, calls, depth) {
				return false
			}
		}
		return true

	default:
		return false
	}
}

func collectArithmExpr(expr syntax.ArithmExpr, env map[string]varValue, calls *[]shellCall, depth int) bool {
	if expr == nil {
		return true
	}
	taintArithmVars(expr, env)
	return collectNodeSubsts(expr, env, calls, depth)
}

func taintArithmVars(node syntax.Node, env map[string]varValue) {
	if node == nil || env == nil {
		return
	}
	syntax.Walk(node, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			return false
		case *syntax.BinaryArithm:
			switch x.Op {
			case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn,
				syntax.RemAssgn, syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn:
				if w, ok := x.X.(*syntax.Word); ok {
					if name := w.Lit(); name != "" {
						env[name] = varValue{known: false}
					}
				}
			}
		case *syntax.UnaryArithm:
			if x.Op == syntax.Inc || x.Op == syntax.Dec {
				if w, ok := x.X.(*syntax.Word); ok {
					if name := w.Lit(); name != "" {
						env[name] = varValue{known: false}
					}
				}
			}
		}
		return true
	})
}

func collectWordSubsts(w *syntax.Word, env map[string]varValue, calls *[]shellCall, depth int) bool {
	if w == nil {
		return true
	}
	return collectNodeSubsts(w, env, calls, depth)
}

func collectNodeSubsts(node syntax.Node, env map[string]varValue, calls *[]shellCall, depth int) bool {
	if node == nil {
		return true
	}
	ok := true
	syntax.Walk(node, func(n syntax.Node) bool {
		if !ok {
			return false
		}
		switch sub := n.(type) {
		case *syntax.CmdSubst:
			if !collectStmts(sub.Stmts, maps.Clone(env), calls, depth+1, true) {
				ok = false
				return false
			}
			return false
		case *syntax.ProcSubst:
			if !collectStmts(sub.Stmts, maps.Clone(env), calls, depth+1, true) {
				ok = false
				return false
			}
			return false
		case *syntax.ArithmExp:
			if sub.X != nil {
				taintArithmVars(sub.X, env)
			}
		case *syntax.ParamExp:
			if sub.Slice != nil {
				if sub.Slice.Offset != nil && !collectNodeSubsts(sub.Slice.Offset, env, calls, depth) {
					ok = false
					return false
				}
				if sub.Slice.Length != nil && !collectNodeSubsts(sub.Slice.Length, env, calls, depth) {
					ok = false
					return false
				}
			}
		}
		return true
	})
	return ok
}

func evalWord(w *syntax.Word, env map[string]varValue) (string, bool) {
	if w == nil {
		return "", false
	}
	var sb strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			sb.WriteString(p.Value)
		case *syntax.SglQuoted:
			sb.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				v, ok := evalWordPart(dp, env)
				if !ok {
					return "", false
				}
				sb.WriteString(v)
			}
		default:
			v, ok := evalWordPart(part, env)
			if !ok {
				return "", false
			}
			sb.WriteString(v)
		}
	}
	return sb.String(), true
}

func evalWordPart(part syntax.WordPart, env map[string]varValue) (string, bool) {
	switch p := part.(type) {
	case *syntax.Lit:
		return p.Value, true
	case *syntax.SglQuoted:
		return p.Value, true
	case *syntax.ParamExp:
		if p.Param == nil || p.Short && p.Param.Value == "" || p.Slice != nil || p.Repl != nil || p.Exp != nil || p.Length || p.Width || p.Index != nil {
			return "", false
		}
		if v, ok := env[p.Param.Value]; ok && v.known {
			return v.val, true
		}
		return "", false
	default:
		return "", false
	}
}

func unwrapCall(args []resolvedArg, calls *[]shellCall, depth int) bool {
	if depth > maxShellWrapDepth {
		return false
	}
	if len(args) == 0 || !args[0].static {
		return true
	}
	base := execBaseName(args[0].val)
	switch base {
	case "eval":
		if len(args) < 2 {
			return true
		}
		parts := make([]string, 0, len(args)-1)
		for _, a := range args[1:] {
			if !a.static {
				return false
			}
			parts = append(parts, a.val)
		}
		sub, ok := parseShellCalls(strings.Join(parts, " "), depth+1)
		if !ok {
			return false
		}
		*calls = append(*calls, sub...)
		return true

	case "sh", "bash", "zsh", "dash", "ksh", "ash":
		sawC := false
		for i := 1; i < len(args); i++ {
			if !args[i].static {
				return false
			}
			flag := args[i].val
			if flag == "--" || flag == "-" {
				if !sawC {
					return true
				}
				if i+1 >= len(args) || !args[i+1].static {
					return false
				}
				sub, ok := parseShellCalls(args[i+1].val, depth+1)
				if !ok {
					return false
				}
				*calls = append(*calls, sub...)
				return true
			}
			if len(flag) > 1 && (flag[0] == '-' || flag[0] == '+') {
				valArgs, flagC, ok := classifyShellOption(flag)
				if !ok {
					return false
				}
				if flagC {
					sawC = true
				}
				for k := 0; k < valArgs; k++ {
					if i+1 >= len(args) {
						return !sawC
					}
					if !args[i+1].static {
						return false
					}
					i++
				}
				continue
			}
			if !sawC {
				return true
			}
			sub, ok := parseShellCalls(flag, depth+1)
			if !ok {
				return false
			}
			*calls = append(*calls, sub...)
			return true
		}
		return !sawC

	case "fish":
		scripts, ok := extractFishScripts(args[1:])
		if !ok {
			return false
		}
		for _, script := range scripts {
			sub, ok := parseShellCalls(script, depth+1)
			if !ok {
				return false
			}
			*calls = append(*calls, sub...)
		}
		return true

	case "env":
		endOpts := false
		for i := 1; i < len(args); i++ {
			if !args[i].static {
				return false
			}
			v := args[i].val
			if !endOpts {
				if v == "--" {
					endOpts = true
					continue
				}
				if v == "-" {
					continue
				}
				if v == "-S" || v == "--split-string" {
					if i+1 >= len(args) || !args[i+1].static {
						return false
					}
					return unwrapEnvSplit(args[i+1].val, args[i+2:], calls, depth+1)
				}
				if rest, ok := strings.CutPrefix(v, "--split-string="); ok {
					return unwrapEnvSplit(rest, args[i+1:], calls, depth+1)
				}
				if strings.HasPrefix(v, "--") {
					switch {
					case v == "--ignore-environment", v == "--null", v == "--debug", v == "--list-signal-handling",
						v == "--help", v == "--version",
						strings.HasPrefix(v, "--unset="), strings.HasPrefix(v, "--chdir="),
						strings.HasPrefix(v, "--argv0="),
						v == "--block-signal", strings.HasPrefix(v, "--block-signal="),
						v == "--default-signal", strings.HasPrefix(v, "--default-signal="),
						v == "--ignore-signal", strings.HasPrefix(v, "--ignore-signal="):
						continue
					case v == "--unset", v == "--chdir", v == "--argv0":
						if i+1 >= len(args) || !args[i+1].static {
							return false
						}
						i++
						continue
					default:
						return false
					}
				}
				if strings.HasPrefix(v, "-") && len(v) > 1 {
					for j := 1; j < len(v); j++ {
						switch v[j] {
						case 'S':
							split := v[j+1:]
							var trailing []resolvedArg
							if split == "" {
								if i+1 >= len(args) || !args[i+1].static {
									return false
								}
								split = args[i+1].val
								trailing = args[i+2:]
							} else {
								trailing = args[i+1:]
							}
							return unwrapEnvSplit(split, trailing, calls, depth+1)
						case 'u', 'C', 'P', 'a':
							if j+1 == len(v) {
								if i+1 >= len(args) || !args[i+1].static {
									return false
								}
								i++
							}
							j = len(v)
						case 'i', '0', 'v':
							// Known no-argument short options.
						default:
							return false
						}
					}
					continue
				}
			}
			if strings.Contains(v, "=") && !strings.HasPrefix(v, "=") {
				continue
			}
			rest := args[i:]
			*calls = append(*calls, shellCall{args: rest})
			return unwrapCall(rest, calls, depth+1)
		}
		return true

	case "command", "builtin", "exec", "nohup", "sudo", "doas", "nice", "timeout", "stdbuf", "xargs", "ionice":
		i := 1
		endOpts := false
		consumedDuration := false
		for i < len(args) {
			if !args[i].static {
				if base == "xargs" || base == "timeout" {
					return false
				}
				break
			}
			v := args[i].val
			if !endOpts {
				if v == "--" {
					endOpts = true
					i++
					continue
				}
				if strings.HasPrefix(v, "-") {
					takesValue, ok := wrapperClassifyFlag(base, v)
					if !ok {
						return false
					}
					if takesValue {
						if i+1 >= len(args) {
							return false
						}
						i += 2
						continue
					}
					i++
					continue
				}
			}
			if base == "sudo" && strings.Contains(v, "=") && !strings.HasPrefix(v, "=") {
				i++
				continue
			}
			if base == "timeout" && !consumedDuration {
				// First positional operand to timeout (even after `--`) is the required duration.
				consumedDuration = true
				i++
				break
			}
			break
		}
		if i < len(args) {
			rest := args[i:]
			*calls = append(*calls, shellCall{args: rest})
			return unwrapCall(rest, calls, depth+1)
		}
		return true
	}
	return true
}

// classifyShellOption classifies a POSIX/bash/zsh shell option token (starting with
// '-' or '+', len > 1). Long options (both '--name' and legacy single-dash '-name')
// are checked before short-flag clustering so forms like '-posix' or '-rcfile' cannot
// be misread as '-o'/'-c' clusters. Unrecognized options fail closed (ok=false).
func classifyShellOption(flag string) (valArgs int, sawC bool, ok bool) {
	if flag[0] == '-' {
		switch flag {
		case "--rcfile", "-rcfile", "--init-file", "-init-file":
			return 1, false, true
		case "--debug", "-debug",
			"--debugger", "-debugger",
			"--dump-po-strings", "-dump-po-strings",
			"--dump-strings", "-dump-strings",
			"--help", "-help",
			"--login", "-login",
			"--noediting", "-noediting",
			"--noprofile", "-noprofile",
			"--norc", "-norc",
			"--posix", "-posix",
			"--pretty-print", "-pretty-print",
			"--protected", "-protected",
			"--restricted", "-restricted",
			"--rpm-requires", "-rpm-requires",
			"--verbose", "-verbose",
			"--version", "-version",
			"--wordexp", "-wordexp":
			return 0, false, true
		}
		if strings.HasPrefix(flag, "--rcfile=") || strings.HasPrefix(flag, "--init-file=") {
			return 0, false, true
		}
		if strings.HasPrefix(flag, "--") {
			return 0, false, false
		}
	}
	for _, r := range flag[1:] {
		switch r {
		case 'c':
			if flag[0] != '-' {
				return 0, false, false
			}
			sawC = true
		case 'o', 'O':
			valArgs++
		case 'a', 'b', 'e', 'f', 'h', 'i', 'k', 'l', 'm', 'n', 'p', 'r', 's', 't', 'u', 'v', 'x',
			'B', 'C', 'D', 'E', 'H', 'P', 'T', 'V':
			// Known no-argument POSIX/bash/zsh short option.
		default:
			return 0, false, false
		}
	}
	return valArgs, sawC, true
}

// extractFishScripts extracts all -c / -C / --command / --init-command / inline -c... / -C...
// scripts from fish arguments, failing closed on any non-static arg, missing script, `--`,
// positional script, or unrecognized flag.
func extractFishScripts(args []resolvedArg) ([]string, bool) {
	var scripts []string
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return nil, false
		}
		flag := args[i].val
		if flag == "--" || !strings.HasPrefix(flag, "-") || flag == "-" {
			return nil, false
		}
		if strings.HasPrefix(flag, "--") {
			name, eqVal, hasEq := strings.Cut(flag, "=")
			switch name {
			case "--command", "--init-command":
				if hasEq {
					scripts = append(scripts, eqVal)
					continue
				}
				if i+1 >= len(args) || !args[i+1].static {
					return nil, false
				}
				scripts = append(scripts, args[i+1].val)
				i++
			case "--debug", "--debug-output", "--features", "--profile", "--profile-startup":
				if !hasEq {
					if i+1 >= len(args) || !args[i+1].static {
						return nil, false
					}
					i++
				}
			case "--interactive", "--login", "--no-exec", "--no-config", "--private",
				"--version", "--help", "--print-rusage-self", "--print-debug-categories":
				if hasEq {
					return nil, false
				}
			default:
				return nil, false
			}
			continue
		}
		for j := 1; j < len(flag); j++ {
			ch := flag[j]
			switch ch {
			case 'c', 'C':
				if j+1 < len(flag) {
					scripts = append(scripts, flag[j+1:])
				} else {
					if i+1 >= len(args) || !args[i+1].static {
						return nil, false
					}
					scripts = append(scripts, args[i+1].val)
					i++
				}
				j = len(flag)
			case 'd', 'o', 'f', 'p':
				if j+1 == len(flag) {
					if i+1 >= len(args) || !args[i+1].static {
						return nil, false
					}
					i++
				}
				j = len(flag)
			case 'i', 'l', 'n', 'N', 'P', 'v', 'h':
				// Known no-argument fish short options.
			default:
				return nil, false
			}
		}
	}
	if len(scripts) == 0 {
		return nil, false
	}
	return scripts, true
}

// unwrapEnvSplit evaluates `env -S/--split-string` by tokenizing split, prepending the
// resulting tokens before trailing argv, and re-running env unwrapping on the combined
// argument vector. Any dynamic trailing argument or ambiguous/expanding split syntax
// fails closed.
func unwrapEnvSplit(split string, trailing []resolvedArg, calls *[]shellCall, depth int) bool {
	if depth > maxShellWrapDepth {
		return false
	}
	for _, a := range trailing {
		if !a.static {
			return false
		}
	}
	splitArgs, ok := parseEnvSplitString(split)
	if !ok {
		return false
	}
	combined := make([]resolvedArg, 0, 1+len(splitArgs)+len(trailing))
	combined = append(combined, resolvedArg{val: "env", static: true})
	combined = append(combined, splitArgs...)
	combined = append(combined, trailing...)
	return unwrapCall(combined, calls, depth+1)
}

// parseEnvSplitString tokenizes an `env -S` string into static arguments. It fails
// closed on variable expansion ($), unclosed quotes, or escape forms whose semantics
// vary across GNU and BSD env implementations (such as \_, \c, or backslashes inside
// single quotes).
func parseEnvSplitString(s string) ([]resolvedArg, bool) {
	var out []resolvedArg
	var cur strings.Builder
	inToken := false
	flush := func() {
		if inToken {
			out = append(out, resolvedArg{val: cur.String(), static: true})
			cur.Reset()
			inToken = false
		}
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch c {
		case ' ', '\t', '\n', '\r', '\v', '\f':
			flush()
			i++
		case '#':
			if !inToken {
				return out, true
			}
			cur.WriteByte(c)
			i++
		case '$':
			return nil, false
		case '\'':
			inToken = true
			i++
			closed := false
			for i < len(s) {
				if s[i] == '\\' {
					// GNU and BSD env -S disagree on backslash escapes inside single quotes.
					return nil, false
				}
				if s[i] == '\'' {
					i++
					closed = true
					break
				}
				cur.WriteByte(s[i])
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
				if s[i] == '$' {
					return nil, false
				}
				if s[i] == '\\' {
					if i+1 >= len(s) {
						return nil, false
					}
					next := s[i+1]
					if next != '"' && next != '\\' {
						return nil, false
					}
					cur.WriteByte(next)
					i += 2
					continue
				}
				if s[i] == '"' {
					i++
					closed = true
					break
				}
				cur.WriteByte(s[i])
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
			case '\\', '"', '\'', ' ':
				inToken = true
				cur.WriteByte(next)
				i += 2
			default:
				// Fail closed on env -S directives like \_, \c, \$, \#, \t.
				return nil, false
			}
		default:
			inToken = true
			cur.WriteByte(c)
			i++
		}
	}
	flush()
	return out, true
}

func taintAllEnv(env map[string]varValue) {
	for k, v := range env {
		env[k] = varValue{known: false, nameref: v.nameref}
	}
}

func taintEnvVar(env map[string]varValue, name string) {
	if name == "" {
		return
	}
	if cur, ok := env[name]; ok && cur.nameref {
		taintAllEnv(env)
		return
	}
	env[name] = varValue{known: false}
}

func baseVarName(s string) string {
	if idx := strings.IndexByte(s, '['); idx >= 0 {
		return s[:idx]
	}
	return s
}

func unwrapBuiltinPrefix(args []resolvedArg) (string, []resolvedArg, bool) {
	i := 0
	for i < len(args) {
		if !args[i].static {
			return "", nil, false
		}
		b := execBaseName(args[i].val)
		switch b {
		case "command":
			i++
			for i < len(args) {
				if !args[i].static {
					return "", nil, false
				}
				v := args[i].val
				if v == "--" {
					i++
					break
				}
				if v == "-v" || v == "-V" {
					return "", nil, true
				}
				if v == "-p" || (strings.HasPrefix(v, "-") && len(v) > 1 && strings.Trim(v[1:], "p") == "") {
					i++
					continue
				}
				if strings.HasPrefix(v, "-") {
					return "", nil, false
				}
				break
			}
		case "builtin":
			i++
			if i < len(args) && args[i].static && args[i].val == "--" {
				i++
			}
		default:
			return b, args[i+1:], true
		}
	}
	return "", nil, true
}

func taintBuiltinVars(args []resolvedArg, env map[string]varValue) {
	if len(args) == 0 || env == nil {
		return
	}
	base, rest, ok := unwrapBuiltinPrefix(args)
	if !ok {
		taintAllEnv(env)
		return
	}
	switch base {
	case "eval", "source", ".":
		taintAllEnv(env)
	case "read":
		taintEnvVar(env, "REPLY")
		for _, a := range rest {
			if !a.static {
				taintAllEnv(env)
				return
			}
			if strings.HasPrefix(a.val, "-") {
				continue
			}
			taintEnvVar(env, baseVarName(a.val))
		}
	case "mapfile", "readarray":
		taintEnvVar(env, "MAPFILE")
		for _, a := range rest {
			if !a.static {
				taintAllEnv(env)
				return
			}
			if a.val == "-C" || strings.HasPrefix(a.val, "-C") {
				taintAllEnv(env)
				return
			}
			if strings.HasPrefix(a.val, "-") {
				continue
			}
			taintEnvVar(env, baseVarName(a.val))
		}
	case "printf":
		for i := 0; i < len(rest); i++ {
			if !rest[i].static {
				taintAllEnv(env)
				return
			}
			v := rest[i].val
			if v == "--" {
				return
			}
			if v == "-v" {
				if i+1 >= len(rest) {
					return
				}
				if !rest[i+1].static {
					taintAllEnv(env)
					return
				}
				taintEnvVar(env, baseVarName(rest[i+1].val))
				i++
				continue
			}
			if strings.HasPrefix(v, "-v") && len(v) > 2 {
				taintEnvVar(env, baseVarName(v[2:]))
				continue
			}
			if strings.HasPrefix(v, "-") {
				continue
			}
			return
		}
	case "getopts":
		taintEnvVar(env, "OPTARG")
		taintEnvVar(env, "OPTIND")
		for _, a := range rest {
			if !a.static {
				taintAllEnv(env)
				return
			}
			if strings.HasPrefix(a.val, "-") {
				continue
			}
			taintEnvVar(env, baseVarName(a.val))
		}
	case "unset", "vared":
		for _, a := range rest {
			if !a.static {
				taintAllEnv(env)
				return
			}
			if strings.HasPrefix(a.val, "-") {
				continue
			}
			taintEnvVar(env, baseVarName(a.val))
		}
	case "wait":
		for i := 0; i < len(rest); i++ {
			if !rest[i].static {
				taintAllEnv(env)
				return
			}
			v := rest[i].val
			if v == "--" {
				return
			}
			if v == "-p" {
				if i+1 >= len(rest) {
					return
				}
				if !rest[i+1].static {
					taintAllEnv(env)
					return
				}
				taintEnvVar(env, baseVarName(rest[i+1].val))
				i++
			}
		}
	}
}

func wrapperFlagTakesValue(base, flag string) bool {
	takesValue, ok := wrapperClassifyFlag(base, flag)
	return ok && takesValue
}

// wrapperClassifyFlag determines whether a static wrapper flag token consumes the
// following argv element (takesValue) and whether the flag is recognized (ok).
// Unrecognized flags fail closed (ok=false) so unknown value-taking options cannot
// hide the wrapped command.
func wrapperClassifyFlag(base, flag string) (takesValue bool, ok bool) {
	if flag == "-" {
		return false, true
	}
	if strings.HasPrefix(flag, "--") {
		name, _, hasEq := strings.Cut(flag, "=")
		switch base {
		case "timeout":
			switch name {
			case "--kill-after", "--signal":
				return !hasEq, true
			case "--preserve-status", "--foreground", "--verbose", "--help", "--version":
				return false, !hasEq
			}
		case "nice":
			switch name {
			case "--adjustment":
				return !hasEq, true
			case "--help", "--version":
				return false, !hasEq
			}
		case "sudo":
			switch name {
			case "--chdir", "--other-user", "--user", "--group", "--host", "--prompt",
				"--role", "--type", "--close-from", "--command-timeout", "--auth",
				"--login-class", "--chroot":
				return !hasEq, true
			case "--preserve-env":
				return false, true
			case "--askpass", "--background", "--bell", "--edit", "--help", "--inline",
				"--list", "--login", "--non-interactive", "--no-update", "--preserve-groups",
				"--remove-timestamp", "--reset-timestamp", "--set-home", "--shell",
				"--stdin", "--validate", "--version":
				return false, !hasEq
			}
		case "stdbuf":
			switch name {
			case "--input", "--output", "--error":
				return !hasEq, true
			case "--help", "--version":
				return false, !hasEq
			}
		case "xargs":
			switch name {
			case "--max-lines", "--max-args", "--max-procs", "--max-chars",
				"--delimiter", "--arg-file", "--process-slot-var":
				return !hasEq, true
			case "--replace", "--eof":
				// --replace[=R] and --eof[=END] take an optional inline argument only, never the next argv token.
				return false, true
			case "--null", "--no-run-if-empty", "--interactive", "--open-tty",
				"--verbose", "--exit", "--show-limits", "--help", "--version":
				return false, !hasEq
			}
		case "ionice":
			switch name {
			case "--class", "--classdata", "--pid", "--pgid", "--uid":
				return !hasEq, true
			case "--ignore", "--help", "--version":
				return false, !hasEq
			}
		case "env":
			switch name {
			case "--unset", "--chdir", "--split-string", "--argv0":
				return !hasEq, true
			case "--block-signal", "--default-signal", "--ignore-signal":
				return false, true
			case "--ignore-environment", "--null", "--debug", "--list-signal-handling",
				"--help", "--version":
				return false, !hasEq
			}
		case "nohup":
			if !hasEq && (name == "--help" || name == "--version") {
				return false, true
			}
		}
		return false, false
	}

	if strings.Contains(flag, "=") {
		return false, false
	}
	if base == "nice" && len(flag) > 1 && strings.Trim(flag[1:], "0123456789") == "" {
		return false, true
	}

	for j := 1; j < len(flag); j++ {
		ch := flag[j]
		var isValue, isBool bool
		switch base {
		case "timeout":
			isValue = ch == 'k' || ch == 's' || ch == 't'
			isBool = ch == 'v' || ch == 'p' || ch == 'f'
		case "nice":
			isValue = ch == 'n'
		case "sudo":
			isValue = ch == 'u' || ch == 'g' || ch == 'C' || ch == 'p' || ch == 'h' ||
				ch == 'D' || ch == 'U' || ch == 'r' || ch == 't' || ch == 'T' ||
				ch == 'a' || ch == 'c' || ch == 'R'
			isBool = ch == 'A' || ch == 'b' || ch == 'B' || ch == 'E' || ch == 'e' ||
				ch == 'H' || ch == 'i' || ch == 'K' || ch == 'k' || ch == 'l' ||
				ch == 'n' || ch == 'N' || ch == 'P' || ch == 'S' || ch == 's' ||
				ch == 'V' || ch == 'v'
		case "doas":
			isValue = ch == 'u' || ch == 'a' || ch == 'C'
			isBool = ch == 'L' || ch == 'n' || ch == 's'
		case "stdbuf":
			isValue = ch == 'i' || ch == 'o' || ch == 'e'
		case "xargs":
			isValue = ch == 'I' || ch == 'L' || ch == 'n' || ch == 'P' || ch == 's' ||
				ch == 'd' || ch == 'E' || ch == 'a' || ch == 'J' || ch == 'R' || ch == 'S'
			// -i[R] and -e[END] are optional inline only, never consume the next token.
			if ch == 'i' || ch == 'e' {
				return false, true
			}
			isBool = ch == '0' || ch == 'l' || ch == 'o' || ch == 'p' || ch == 'r' ||
				ch == 't' || ch == 'x'
		case "ionice":
			isValue = ch == 'c' || ch == 'n' || ch == 'p' || ch == 'P' || ch == 'u'
			isBool = ch == 't' || ch == 'h' || ch == 'V'
		case "env":
			isValue = ch == 'u' || ch == 'C' || ch == 'S' || ch == 'P' || ch == 'a'
			isBool = ch == 'i' || ch == '0' || ch == 'v'
		case "exec":
			isValue = ch == 'a'
			isBool = ch == 'c' || ch == 'l'
		case "command":
			isBool = ch == 'p' || ch == 'v' || ch == 'V'
		}
		if isValue {
			return j+1 == len(flag), true
		}
		if !isBool {
			return false, false
		}
	}
	return false, true
}

func execBaseName(cmd string) string {
	b := strings.ToLower(filepath.Base(strings.TrimSpace(cmd)))
	return strings.TrimSuffix(b, ".exe")
}

// gitConfigEnvSetsAlias reports whether a --config-env value names a git alias.
// Its single value has the form <name>=<envvar>.
func gitConfigEnvSetsAlias(value string) bool {
	name, _, found := strings.Cut(value, "=")
	return found && strings.HasPrefix(strings.ToLower(name), "alias.")
}

// checkShellGitPushMerge returns (subject, true) if cmd executes or might execute
// git push / git merge / PR merge (failing closed on unparseable or dynamic syntax).
func checkShellGitPushMerge(cmd string) (string, bool) {
	calls, ok := parseShellCalls(cmd, 0)
	if !ok {
		return "unverified shell syntax", true
	}
	for _, call := range calls {
		if len(call.args) == 0 {
			continue
		}
		if !call.args[0].static {
			return "dynamic command", true
		}
		base := execBaseName(call.args[0].val)
		switch base {
		case "git":
			if subj, blocked := checkGitCallPushMerge(call.args[1:]); blocked {
				return subj, true
			}
		case "gh", "ghx", "glab":
			if subj, blocked := checkForgeCallMerge(base, call.args[1:]); blocked {
				return subj, true
			}
		}
	}
	return "", false
}

func checkGitCallPushMerge(args []resolvedArg) (string, bool) {
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return "git <dynamic>", true
		}
		v := args[i].val
		switch {
		case v == "-C" || v == "--git-dir" || v == "--work-tree" || v == "--namespace" ||
			v == "--super-prefix" || v == "--exec-path" || v == "--attr-source":
			i++
			continue
		case v == "--config-env":
			// --config-env takes one value of the form <name>=<envvar>.
			if i+1 >= len(args) || !args[i+1].static {
				return "git --config-env <dynamic>", true
			}
			if gitConfigEnvSetsAlias(args[i+1].val) {
				return "git -c alias", true
			}
			i++
			continue
		case strings.HasPrefix(v, "--config-env="):
			if gitConfigEnvSetsAlias(strings.TrimPrefix(v, "--config-env=")) {
				return "git -c alias", true
			}
			continue
		case v == "-c":
			if i+1 >= len(args) || !args[i+1].static {
				return "git -c <dynamic>", true
			}
			if strings.HasPrefix(strings.ToLower(args[i+1].val), "alias.") {
				return "git -c alias", true
			}
			i++
			continue
		case strings.HasPrefix(v, "-c"):
			if strings.HasPrefix(strings.ToLower(strings.TrimPrefix(v, "-c")), "alias.") {
				return "git -c alias", true
			}
			continue
		case strings.HasPrefix(v, "-"):
			continue
		default:
			sub := strings.ToLower(v)
			switch sub {
			case "push", "merge", "send-pack", "send-email":
				return "git " + sub, true
			default:
				return "", false
			}
		}
	}
	return "", false
}

func checkForgeCallMerge(base string, args []resolvedArg) (string, bool) {
	var pos []string
	apiIdx := -1
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			if len(pos) < 2 {
				return base + " <dynamic>", true
			}
			continue
		}
		v := args[i].val
		if v == "-R" || v == "--repo" {
			i++
			continue
		}
		if strings.HasPrefix(v, "-") {
			continue
		}
		low := strings.ToLower(v)
		pos = append(pos, low)
		if len(pos) == 1 && low == "api" {
			apiIdx = i
			break
		}
		if len(pos) == 2 {
			break
		}
	}
	if apiIdx >= 0 {
		endpoint, mutating, dynamic := parseForgeAPI(args[apiIdx+1:])
		if dynamic {
			return base + " api <dynamic>", true
		}
		if mutating && forgeAPIEndpointMayPushOrMerge(endpoint) {
			return base + " api " + cmp.Or(endpoint, "merge"), true
		}
		return "", false
	}
	if len(pos) >= 2 && (pos[0] == "pr" || pos[0] == "mr") && (pos[1] == "merge" || pos[1] == "update-branch") {
		return base + " " + pos[0] + " " + pos[1], true
	}
	return "", false
}

// parseForgeAPI inspects arguments after `gh/ghx/glab api` to determine the target endpoint,
// whether the HTTP call is mutating (explicit non-GET/HEAD method or body/field flags), and
// whether any argument is non-static.
func parseForgeAPI(args []resolvedArg) (endpoint string, mutating, dynamic bool) {
	explicitMethod := ""
	hasBody := false
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return "", true, true
		}
		v := args[i].val
		switch {
		case v == "-X" || v == "--method":
			if i+1 >= len(args) || !args[i+1].static {
				return "", true, true
			}
			explicitMethod = strings.ToUpper(strings.TrimSpace(args[i+1].val))
			i++
		case strings.HasPrefix(v, "--method="):
			explicitMethod = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(v, "--method=")))
		case strings.HasPrefix(v, "-X") && len(v) > 2:
			explicitMethod = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v, "-X"), "=")))
		case v == "-f" || v == "-F" || v == "--field" || v == "--raw-field" || v == "--input":
			hasBody = true
			if i+1 < len(args) {
				if !args[i+1].static {
					return "", true, true
				}
				i++
			}
		case strings.HasPrefix(v, "-f") && len(v) > 2 ||
			strings.HasPrefix(v, "-F") && len(v) > 2 ||
			strings.HasPrefix(v, "--field=") || strings.HasPrefix(v, "--raw-field=") || strings.HasPrefix(v, "--input="):
			hasBody = true
		case v == "-H" || v == "--header" || v == "-q" || v == "--jq" || v == "-t" || v == "--template" ||
			v == "--hostname" || v == "--cache" || v == "-p" || v == "--preview":
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(v, "-"):
			continue
		default:
			if endpoint == "" {
				endpoint = strings.ToLower(strings.TrimSpace(v))
			}
		}
	}
	if explicitMethod != "" {
		mutating = explicitMethod != "GET" && explicitMethod != "HEAD"
	} else {
		mutating = hasBody
	}
	return endpoint, mutating, false
}

func forgeAPIEndpointMayPushOrMerge(endpoint string) bool {
	ep := strings.ToLower(strings.TrimSpace(endpoint))
	if ep == "" || strings.Contains(ep, "%") {
		return true
	}
	ep = strings.TrimPrefix(ep, "/")
	if idx := strings.IndexAny(ep, "?#"); idx >= 0 {
		ep = ep[:idx]
	}
	ep = strings.TrimSuffix(ep, "/")
	if ep == "graphql" || strings.HasSuffix(ep, "/graphql") {
		return true
	}
	normEp := "/" + ep
	if strings.HasSuffix(normEp, "/update-branch") || strings.Contains(normEp, "/update-branch/") ||
		(strings.Contains(normEp, "/pulls/") && strings.HasSuffix(normEp, "/update")) {
		return true
	}
	for _, marker := range []string{
		"/merge", "/merges", "/git/refs", "/git/ref/", "/git/commits", "/git/trees", "/git/blobs",
		"/contents/", "/merge_requests/", "/branches/",
		"/repository/commits", "/repository/branches", "/repository/files", "/repository/tags",
	} {
		if strings.Contains(normEp, marker) {
			return true
		}
	}
	return false
}

// checkShellOutwardSend returns (subject, true) if cmd performs or may perform
// an outward message, email, push, PR/issue mutation, or mutating HTTP request.
func checkShellOutwardSend(cmd, cwd string, external readonlycmd.ExternalClassifier) (string, bool) {
	calls, ok := parseShellCalls(cmd, 0)
	if !ok {
		return "unverified shell syntax", true
	}
	for _, call := range calls {
		if len(call.args) == 0 {
			continue
		}
		if !call.args[0].static {
			return "dynamic command", true
		}
		base := execBaseName(call.args[0].val)
		if external != nil {
			staticArgs, allStatic := collectStaticArgs(call.args[1:])
			if allStatic {
				if handled, readOnly := external(base, staticArgs, cwd); handled {
					if !readOnly {
						return base, true
					}
					continue
				}
			}
		}
		switch base {
		case "sendmail", "mail", "mailx", "mutt", "neomutt", "msmtp", "s-nail", "ssmtp",
			"ssh", "scp", "sftp", "nc", "ncat", "netcat", "socat", "telnet":
			return base, true
		case "lark-cli", "ol":
			return base, true
		case "rsync":
			for _, a := range call.args[1:] {
				if !a.static || strings.HasPrefix(a.val, "rsync://") || strings.Contains(a.val, ":") {
					return "rsync", true
				}
			}
		case "git":
			if subj, blocked := checkGitCallOutward(call.args[1:]); blocked {
				return subj, true
			}
		case "gh", "ghx", "glab":
			if subj, blocked := checkForgeCallOutward(base, call.args[1:]); blocked {
				return subj, true
			}
		case "curl":
			if checkCurlOutward(call.args[1:]) {
				return "curl", true
			}
		case "wget":
			if checkWgetOutward(call.args[1:]) {
				return "wget", true
			}
		}
	}
	return "", false
}

func collectStaticArgs(args []resolvedArg) ([]string, bool) {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if !a.static {
			return nil, false
		}
		out = append(out, a.val)
	}
	return out, true
}

func checkGitCallOutward(args []resolvedArg) (string, bool) {
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return "git <dynamic>", true
		}
		v := args[i].val
		switch {
		case v == "-C" || v == "--git-dir" || v == "--work-tree" || v == "--namespace" ||
			v == "--super-prefix" || v == "--exec-path" || v == "--attr-source":
			i++
			continue
		case v == "--config-env":
			// --config-env takes one value of the form <name>=<envvar>.
			if i+1 >= len(args) || !args[i+1].static {
				return "git --config-env <dynamic>", true
			}
			if gitConfigEnvSetsAlias(args[i+1].val) {
				return "git -c alias", true
			}
			i++
			continue
		case strings.HasPrefix(v, "--config-env="):
			if gitConfigEnvSetsAlias(strings.TrimPrefix(v, "--config-env=")) {
				return "git -c alias", true
			}
			continue
		case v == "-c":
			if i+1 >= len(args) || !args[i+1].static {
				return "git -c <dynamic>", true
			}
			if strings.HasPrefix(strings.ToLower(args[i+1].val), "alias.") {
				return "git -c alias", true
			}
			i++
			continue
		case strings.HasPrefix(v, "-c"):
			if strings.HasPrefix(strings.ToLower(strings.TrimPrefix(v, "-c")), "alias.") {
				return "git -c alias", true
			}
			continue
		case strings.HasPrefix(v, "-"):
			continue
		default:
			sub := strings.ToLower(v)
			if sub == "push" || sub == "send-email" || sub == "send-pack" {
				return "git " + sub, true
			}
			return "", false
		}
	}
	return "", false
}

func checkForgeCallOutward(base string, args []resolvedArg) (string, bool) {
	var pos []string
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return base + " <dynamic>", true
		}
		v := args[i].val
		if v == "-R" || v == "--repo" {
			i++
			continue
		}
		if strings.HasPrefix(v, "-") {
			continue
		}
		pos = append(pos, strings.ToLower(v))
		if len(pos) == 2 {
			break
		}
	}
	if len(pos) == 0 {
		return "", false
	}
	if pos[0] == "api" {
		apiIdx := 0
		for i := 0; i < len(args); i++ {
			if args[i].static && strings.EqualFold(args[i].val, "api") {
				apiIdx = i
				break
			}
		}
		_, mutating, dynamic := parseForgeAPI(args[apiIdx+1:])
		if dynamic || mutating {
			return base + " api", true
		}
		return "", false
	}
	if len(pos) < 2 {
		return "", false
	}
	switch pos[0] {
	case "pr", "mr", "issue", "release", "gist", "repo":
		switch pos[1] {
		case "create", "comment", "review", "merge", "edit", "close", "reopen", "delete", "upload", "ready":
			return base + " " + pos[0] + " " + pos[1], true
		}
	}
	return "", false
}

func checkCurlOutward(args []resolvedArg) bool {
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return true
		}
		v := args[i].val
		if v == "--" {
			break
		}
		switch {
		case v == "-X" || v == "--request":
			if i+1 >= len(args) || !args[i+1].static {
				return true
			}
			m := strings.ToUpper(strings.TrimSpace(args[i+1].val))
			if m != "GET" && m != "HEAD" {
				return true
			}
			i++
		case strings.HasPrefix(v, "--request="):
			m := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(v, "--request=")))
			if m != "GET" && m != "HEAD" {
				return true
			}
		case v == "--data" || v == "--data-raw" || v == "--data-binary" || v == "--data-urlencode" || v == "--data-ascii" ||
			v == "--form" || v == "--form-string" || v == "--upload-file" ||
			v == "--json" || v == "--mail-from" || v == "--mail-rcpt" ||
			strings.HasPrefix(v, "--data") || strings.HasPrefix(v, "--form") || strings.HasPrefix(v, "--upload-file=") ||
			strings.HasPrefix(v, "--json="):
			return true
		case strings.HasPrefix(v, "-") && !strings.HasPrefix(v, "--") && len(v) > 1:
			// Scan POSIX/curl short-option clusters (e.g. -XPOST, -sXPUT, -sd payload).
			for j := 1; j < len(v); j++ {
				ch := v[j]
				switch ch {
				case 'X':
					var m string
					if j+1 < len(v) {
						m = v[j+1:]
					} else {
						if i+1 >= len(args) || !args[i+1].static {
							return true
						}
						m = args[i+1].val
						i++
					}
					m = strings.ToUpper(strings.TrimSpace(m))
					if m != "GET" && m != "HEAD" {
						return true
					}
					j = len(v)
				case 'd', 'F', 'T':
					return true
				case 'H', 'u', 'A', 'e', 'b', 'c', 'w', 'm', 'x', 'U', 'K', 'E', 'r', 'D', 'y', 'Y', 'z', 'C', 'Q', 'o':
					if j+1 == len(v) && i+1 < len(args) {
						i++
					}
					j = len(v)
				}
			}
		}
	}
	return false
}

func checkWgetOutward(args []resolvedArg) bool {
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return true
		}
		v := args[i].val
		switch {
		case v == "--post-data" || v == "--post-file" || v == "--body-data" || v == "--body-file" ||
			strings.HasPrefix(v, "--post-data=") || strings.HasPrefix(v, "--post-file=") ||
			strings.HasPrefix(v, "--body-data=") || strings.HasPrefix(v, "--body-file="):
			return true
		case v == "--method":
			if i+1 >= len(args) || !args[i+1].static {
				return true
			}
			m := strings.ToUpper(args[i+1].val)
			if m != "GET" && m != "HEAD" {
				return true
			}
			i++
		case strings.HasPrefix(v, "--method="):
			m := strings.ToUpper(strings.TrimPrefix(v, "--method="))
			if m != "GET" && m != "HEAD" {
				return true
			}
		}
	}
	return false
}

const maxTrackedCwds = 16

type trackedCwd struct {
	physical string
	logical  string
}

type cwdOutcome struct {
	onZero    []trackedCwd
	onNonZero []trackedCwd
}

func (o cwdOutcome) all() []trackedCwd {
	return mergeCwds(o.onZero, o.onNonZero)
}

func initialTrackedCwd(cwd string) trackedCwd {
	logical := filepath.Clean(cwd)
	if phys, err := filepath.EvalSymlinks(cwd); err == nil {
		return trackedCwd{physical: filepath.Clean(phys), logical: logical}
	}
	return trackedCwd{physical: cwd, logical: logical}
}

func mergeCwds(sets ...[]trackedCwd) []trackedCwd {
	var out []trackedCwd
	for _, set := range sets {
		for _, dir := range set {
			if dir.physical == "" || dir.logical == "" {
				continue
			}
			if !slices.Contains(out, dir) {
				out = append(out, dir)
			}
		}
	}
	return out
}

// checkShellWritableRoots verifies a non-readonly shell command strictly confines every write
// target (redirections and simple file-mutating builtins) to wb. Anything dynamic, wrapped,
// unparseable, or unknown fails closed.
func checkShellWritableRoots(cmd, cwd string, wb writeboundary.Boundary) (string, bool) {
	if !filepath.IsAbs(cwd) {
		return cwd, false
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(cmd), "")
	if err != nil {
		return "unparseable shell", false
	}
	_, subj, ok := verifyStmtsWritableRoots(file.Stmts, []trackedCwd{initialTrackedCwd(cwd)}, wb)
	return subj, ok
}

func verifyStmtsWritableRoots(stmts []*syntax.Stmt, inCwds []trackedCwd, wb writeboundary.Boundary) (cwdOutcome, string, bool) {
	cur := inCwds
	last := cwdOutcome{onZero: inCwds, onNonZero: inCwds}
	hasStmt := false
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		if len(cur) == 0 || len(cur) > maxTrackedCwds {
			return cwdOutcome{}, "cwd", false
		}
		out, subj, ok := verifyStmtWritableRoots(stmt, cur, wb)
		if !ok {
			return cwdOutcome{}, subj, false
		}
		last = out
		cur = out.all()
		hasStmt = true
	}
	if !hasStmt {
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true
	}
	return last, "", true
}

func verifyStmtWritableRoots(stmt *syntax.Stmt, inCwds []trackedCwd, wb writeboundary.Boundary) (cwdOutcome, string, bool) {
	if stmt == nil {
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true
	}
	if len(inCwds) == 0 || len(inCwds) > maxTrackedCwds {
		return cwdOutcome{}, "cwd", false
	}
	if stmt.Coprocess {
		return cwdOutcome{}, "unsupported shell construct", false
	}
	for _, redir := range stmt.Redirs {
		if redir == nil {
			continue
		}
		if wordHasSubstitution(redir.Word) || wordHasSubstitution(redir.Hdoc) {
			return cwdOutcome{}, "dynamic redirection", false
		}
		if isWriteRedir(redir.Op) {
			if redir.Word == nil {
				return cwdOutcome{}, "redirection", false
			}
			target, ok := staticLiteralWord(redir.Word)
			if !ok || strings.TrimSpace(target) == "" {
				return cwdOutcome{}, "dynamic redirection", false
			}
			if target == "/dev/null" {
				continue
			}
			if subj, ok := checkWriteTargetsInCwds(inCwds, []string{target}, wb); !ok {
				return cwdOutcome{}, subj, false
			}
		}
	}

	var out cwdOutcome
	switch x := stmt.Cmd.(type) {
	case nil:
		out = cwdOutcome{onZero: inCwds, onNonZero: inCwds}
	case *syntax.BinaryCmd:
		var subj string
		var ok bool
		switch x.Op {
		case syntax.AndStmt:
			outX, s, okX := verifyStmtWritableRoots(x.X, inCwds, wb)
			if !okX {
				return cwdOutcome{}, s, false
			}
			outY, s, okY := verifyStmtWritableRoots(x.Y, outX.onZero, wb)
			if !okY {
				return cwdOutcome{}, s, false
			}
			out = cwdOutcome{
				onZero:    outY.onZero,
				onNonZero: mergeCwds(outX.onNonZero, outY.onNonZero),
			}
			ok = true
		case syntax.OrStmt:
			outX, s, okX := verifyStmtWritableRoots(x.X, inCwds, wb)
			if !okX {
				return cwdOutcome{}, s, false
			}
			outY, s, okY := verifyStmtWritableRoots(x.Y, outX.onNonZero, wb)
			if !okY {
				return cwdOutcome{}, s, false
			}
			out = cwdOutcome{
				onZero:    mergeCwds(outX.onZero, outY.onZero),
				onNonZero: outY.onNonZero,
			}
			ok = true
		case syntax.Pipe, syntax.PipeAll:
			if _, s, okX := verifyStmtWritableRoots(x.X, inCwds, wb); !okX {
				return cwdOutcome{}, s, false
			}
			outY, s, okY := verifyStmtWritableRoots(x.Y, inCwds, wb)
			if !okY {
				return cwdOutcome{}, s, false
			}
			// Pipeline stages run in subshells by default, leaving the parent cwd at inCwds.
			// Retaining outY's possible cwds also covers shells with lastpipe enabled.
			out = cwdOutcome{
				onZero:    mergeCwds(inCwds, outY.onZero),
				onNonZero: mergeCwds(inCwds, outY.onNonZero),
			}
			ok = true
		default:
			subj = "unsupported shell construct"
			ok = false
		}
		if !ok {
			return cwdOutcome{}, subj, false
		}
	case *syntax.CallExpr:
		// A prefix assignment's value can contain a command substitution that
		// writes before the traced command runs; inspect it before trusting args.
		if assignmentHasSubstitution(x.Assigns) {
			return cwdOutcome{}, "dynamic assignment", false
		}
		if hasShellCwdEnvAssignment(x.Assigns) {
			return cwdOutcome{}, "cd environment assignment", false
		}
		if len(x.Args) == 0 {
			out = cwdOutcome{onZero: inCwds, onNonZero: inCwds}
			break
		}
		args := make([]string, 0, len(x.Args))
		for _, w := range x.Args {
			s, ok := staticLiteralWord(w)
			if !ok {
				return cwdOutcome{}, "dynamic argument", false
			}
			args = append(args, s)
		}
		var subj string
		var ok bool
		out, subj, ok = verifySimpleCommandWritableRoots(args, len(x.Assigns) > 0, inCwds, wb)
		if !ok {
			return cwdOutcome{}, subj, false
		}
	default:
		// Loops, subshells, conditionals, functions, etc. with non-readonly side effects fail closed.
		return cwdOutcome{}, "unsupported shell construct", false
	}

	// Any redirection failure aborts the statement before Cmd executes, leaving cwd at inCwds.
	if len(stmt.Redirs) > 0 {
		out.onNonZero = mergeCwds(out.onNonZero, inCwds)
	}
	if stmt.Negated {
		out.onZero, out.onNonZero = out.onNonZero, out.onZero
	}
	// Background statements run in an asynchronous subshell and never change the parent cwd.
	if stmt.Background {
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true
	}
	if len(out.onZero) > maxTrackedCwds || len(out.onNonZero) > maxTrackedCwds {
		return cwdOutcome{}, "cwd", false
	}
	return out, "", true
}

func hasShellCwdEnvAssignment(assigns []*syntax.Assign) bool {
	for _, assign := range assigns {
		if assign == nil || assign.Name == nil {
			continue
		}
		switch assign.Name.Value {
		case "CDPATH", "PWD", "OLDPWD", "HOME":
			return true
		}
	}
	return false
}

func checkWriteTargetsInCwds(cwds []trackedCwd, targets []string, wb writeboundary.Boundary) (string, bool) {
	for _, cwd := range cwds {
		for _, target := range targets {
			if d := wb.CheckPaths(cwd.physical, []string{target}); d.Action() != writeboundary.Allow {
				return target, false
			}
		}
	}
	return "", true
}

// resolveExistingCdDir verifies that target resolves to an existing directory under both
// logical (cd -L) and physical (cd -P) resolution without crossing a symlink/.. mismatch,
// and retains the lexical logical PWD alongside the canonical physical path for later cd steps.
func resolveExistingCdDir(cur trackedCwd, target string) (trackedCwd, bool) {
	if target == "" || strings.HasPrefix(target, "-") || strings.HasPrefix(target, "~") || strings.ContainsRune(target, 0) {
		return trackedCwd{}, false
	}
	var physRaw, nextLogical string
	if filepath.IsAbs(target) {
		physRaw = target
		nextLogical = filepath.Clean(target)
	} else {
		if !filepath.IsAbs(cur.physical) || !filepath.IsAbs(cur.logical) {
			return trackedCwd{}, false
		}
		if strings.HasSuffix(cur.physical, string(filepath.Separator)) {
			physRaw = cur.physical + target
		} else {
			physRaw = cur.physical + string(filepath.Separator) + target
		}
		nextLogical = filepath.Clean(filepath.Join(cur.logical, target))
	}
	physReal, err := filepath.EvalSymlinks(physRaw)
	if err != nil {
		return trackedCwd{}, false
	}
	logicalReal, err := filepath.EvalSymlinks(nextLogical)
	if err != nil {
		return trackedCwd{}, false
	}
	physClean := filepath.Clean(physReal)
	if physClean != filepath.Clean(logicalReal) {
		return trackedCwd{}, false
	}
	info, err := os.Stat(physClean)
	if err != nil || !info.IsDir() {
		return trackedCwd{}, false
	}
	return trackedCwd{
		physical: physClean,
		logical:  nextLogical,
	}, true
}

func isWriteRedir(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return true
	default:
		return false
	}
}

func staticLiteralWord(w *syntax.Word) (string, bool) {
	return evalWord(w, nil)
}

func wordHasSubstitution(w *syntax.Word) bool {
	if w == nil {
		return false
	}
	return nodeHasSubstitution(w)
}

func nodeHasSubstitution(node syntax.Node) bool {
	if node == nil {
		return false
	}
	found := false
	syntax.Walk(node, func(n syntax.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			found = true
			return false
		case *syntax.ParamExp:
			if x.Slice != nil {
				if (x.Slice.Offset != nil && nodeHasSubstitution(x.Slice.Offset)) ||
					(x.Slice.Length != nil && nodeHasSubstitution(x.Slice.Length)) {
					found = true
					return false
				}
			}
		}
		return true
	})
	return found
}

// assignmentHasSubstitution reports whether a prefix assignment runs a nested
// command or process substitution, whose side effects this proof cannot trace.
func assignmentHasSubstitution(assigns []*syntax.Assign) bool {
	for _, assign := range assigns {
		if assign != nil && nodeHasSubstitution(assign) {
			return true
		}
	}
	return false
}

func verifySimpleCommandWritableRoots(args []string, hasAssigns bool, inCwds []trackedCwd, wb writeboundary.Boundary) (cwdOutcome, string, bool) {
	if args[0] == "cd" {
		if hasAssigns || len(args) != 2 {
			return cwdOutcome{}, "cd", false
		}
		nextCwds := make([]trackedCwd, 0, len(inCwds))
		for _, cur := range inCwds {
			next, ok := resolveExistingCdDir(cur, args[1])
			if !ok {
				return cwdOutcome{}, "cd", false
			}
			if !slices.Contains(nextCwds, next) {
				nextCwds = append(nextCwds, next)
			}
		}
		return cwdOutcome{
			onZero:    nextCwds,
			onNonZero: inCwds,
		}, "", true
	}

	base := execBaseName(args[0])
	switch base {
	case "cd":
		// External or case-folded cd binaries do not change the parent shell's cwd.
		return cwdOutcome{}, "cd", false

	case "echo", "printf", "true", "false", "pwd", "cat", "head", "tail", "wc", "cut", "tr", "ls":
		// Pure stdout producers; any write redirection was already checked against wb.
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true

	case "sort":
		targets, ok := sortOutputTargets(args[1:])
		if !ok {
			return cwdOutcome{}, "sort", false
		}
		if subj, ok := checkWriteTargetsInCwds(inCwds, targets, wb); !ok {
			return cwdOutcome{}, subj, false
		}
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true

	case "uniq":
		target, ok := uniqOutputTarget(args[1:])
		if !ok {
			return cwdOutcome{}, "uniq", false
		}
		if target != "" {
			if subj, ok := checkWriteTargetsInCwds(inCwds, []string{target}, wb); !ok {
				return cwdOutcome{}, subj, false
			}
		}
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true

	case "touch", "mkdir", "rmdir", "rm", "tee":
		targets, ok := simpleWriteTargets(base, args[1:])
		if !ok || len(targets) == 0 {
			return cwdOutcome{}, base, false
		}
		if subj, ok := checkWriteTargetsInCwds(inCwds, targets, wb); !ok {
			return cwdOutcome{}, subj, false
		}
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true

	case "cp":
		targets, ok := cpDestTargets(args[1:])
		if !ok || len(targets) == 0 {
			return cwdOutcome{}, "cp", false
		}
		if subj, ok := checkWriteTargetsInCwds(inCwds, targets, wb); !ok {
			return cwdOutcome{}, subj, false
		}
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true

	case "mv":
		targets, ok := mvAllTargets(args[1:])
		if !ok || len(targets) < 2 {
			return cwdOutcome{}, "mv", false
		}
		if subj, ok := checkWriteTargetsInCwds(inCwds, targets, wb); !ok {
			return cwdOutcome{}, subj, false
		}
		return cwdOutcome{onZero: inCwds, onNonZero: inCwds}, "", true

	default:
		return cwdOutcome{}, base, false
	}
}

func simpleWriteTargets(base string, args []string) ([]string, bool) {
	var targets []string
	flagsDone := false
	for _, a := range args {
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && strings.HasPrefix(a, "-") {
			switch base {
			case "mkdir":
				if a != "-p" {
					return nil, false
				}
			case "rm":
				if a != "-f" && a != "-r" && a != "-rf" && a != "-fr" {
					return nil, false
				}
			case "tee":
				if a != "-a" {
					return nil, false
				}
			case "touch", "rmdir":
				return nil, false
			}
			continue
		}
		targets = append(targets, a)
	}
	return targets, true
}

func cpDestTargets(args []string) ([]string, bool) {
	var pos []string
	flagsDone := false
	for _, a := range args {
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && strings.HasPrefix(a, "-") {
			if a != "-r" && a != "-R" && a != "-p" && a != "-f" {
				return nil, false
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) < 2 {
		return nil, false
	}
	return []string{pos[len(pos)-1]}, true
}

func mvAllTargets(args []string) ([]string, bool) {
	var pos []string
	flagsDone := false
	for _, a := range args {
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && strings.HasPrefix(a, "-") {
			if a != "-f" && a != "-n" {
				return nil, false
			}
			continue
		}
		pos = append(pos, a)
	}
	return pos, true
}

const (
	longOptBool uint8 = iota
	longOptOptVal
	longOptValue
	longOptOutput
	longOptDeny
)

type longOptSpec struct {
	name string
	kind uint8
}

// gnuSortLongOpts mirrors GNU coreutils sort's long_options table so getopt_long unambiguous
// prefix abbreviations (e.g. --o, --ou, --out, --outp, --outpu -> --output) resolve accurately
// and unrecognized, ambiguous, or unsafe options (--compress-program, --temporary-directory) fail closed.
var gnuSortLongOpts = []longOptSpec{
	{"ignore-leading-blanks", longOptBool},
	{"dictionary-order", longOptBool},
	{"ignore-case", longOptBool},
	{"general-numeric-sort", longOptBool},
	{"ignore-nonprinting", longOptBool},
	{"month-sort", longOptBool},
	{"human-numeric-sort", longOptBool},
	{"numeric-sort", longOptBool},
	{"random-sort", longOptBool},
	{"random-source", longOptValue},
	{"reverse", longOptBool},
	{"sort", longOptValue},
	{"version-sort", longOptBool},
	{"batch-size", longOptValue},
	{"check", longOptOptVal},
	{"compress-program", longOptDeny},
	{"debug", longOptBool},
	{"files0-from", longOptValue},
	{"key", longOptValue},
	{"merge", longOptBool},
	{"output", longOptOutput},
	{"stable", longOptBool},
	{"buffer-size", longOptValue},
	{"field-separator", longOptValue},
	{"temporary-directory", longOptDeny},
	{"parallel", longOptValue},
	{"unique", longOptBool},
	{"zero-terminated", longOptBool},
	{"help", longOptBool},
	{"version", longOptBool},
}

var gnuUniqLongOpts = []longOptSpec{
	{"count", longOptBool},
	{"repeated", longOptBool},
	{"all-repeated", longOptOptVal},
	{"group", longOptOptVal},
	{"ignore-case", longOptBool},
	{"unique", longOptBool},
	{"zero-terminated", longOptBool},
	{"skip-fields", longOptValue},
	{"skip-chars", longOptValue},
	{"check-chars", longOptValue},
	{"help", longOptBool},
	{"version", longOptBool},
}

func resolveLongOpt(table []longOptSpec, name string) (longOptSpec, bool) {
	if name == "" {
		return longOptSpec{}, false
	}
	var matched longOptSpec
	count := 0
	for _, spec := range table {
		if spec.name == name {
			return spec, true
		}
		if strings.HasPrefix(spec.name, name) {
			matched = spec
			count++
		}
	}
	return matched, count == 1
}

// sortOutputTargets extracts output file operands specified via -o / --output (including GNU
// getopt_long unambiguous prefixes like --o / --out and clustered short options like -ruo).
// Unrecognized, ambiguous, or unsafe options (--compress-program, --temporary-directory, -T) fail closed.
func sortOutputTargets(args []string) ([]string, bool) {
	var targets []string
	flagsDone := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if flagsDone {
			continue
		}
		switch {
		case strings.HasPrefix(a, "--"):
			optName, eqVal, hasEq := strings.Cut(strings.TrimPrefix(a, "--"), "=")
			spec, ok := resolveLongOpt(gnuSortLongOpts, optName)
			if !ok {
				return nil, false
			}
			switch spec.kind {
			case longOptDeny:
				return nil, false
			case longOptBool:
				if hasEq {
					return nil, false
				}
			case longOptOptVal:
				continue
			case longOptValue:
				if !hasEq {
					if i+1 >= len(args) {
						return nil, false
					}
					i++
				}
			case longOptOutput:
				var val string
				if hasEq {
					val = eqVal
				} else {
					if i+1 >= len(args) {
						return nil, false
					}
					val = args[i+1]
					i++
				}
				if strings.TrimSpace(val) == "" {
					return nil, false
				}
				targets = append(targets, val)
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				ch := a[j]
				switch ch {
				case 'o':
					var val string
					if j+1 < len(a) {
						val = a[j+1:]
					} else {
						if i+1 >= len(args) {
							return nil, false
						}
						val = args[i+1]
						i++
					}
					if strings.TrimSpace(val) == "" {
						return nil, false
					}
					targets = append(targets, val)
					j = len(a)
				case 'k', 't', 'S':
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return nil, false
						}
						i++
					}
					j = len(a)
				case 'b', 'd', 'f', 'g', 'i', 'M', 'h', 'n', 'R', 'r', 'V', 'c', 'C', 'm', 's', 'u', 'z':
					continue
				default:
					// Reject -T (temporary directory outside writable_roots) and unknown short flags fail-closed.
					return nil, false
				}
			}
		}
	}
	return targets, true
}

// uniqOutputTarget extracts the optional second positional output operand of uniq ([INPUT [OUTPUT]]).
// Returns ("", true) when uniq writes only to stdout, (path, true) when writing to OUTPUT, or ok=false
// when options/operands cannot be proven safe.
func uniqOutputTarget(args []string) (string, bool) {
	var pos []string
	flagsDone := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && strings.HasPrefix(a, "-") && a != "-" {
			if strings.HasPrefix(a, "--") {
				optName, _, hasEq := strings.Cut(strings.TrimPrefix(a, "--"), "=")
				spec, ok := resolveLongOpt(gnuUniqLongOpts, optName)
				if !ok {
					return "", false
				}
				switch spec.kind {
				case longOptBool:
					if hasEq {
						return "", false
					}
				case longOptOptVal:
				case longOptValue:
					if !hasEq {
						if i+1 >= len(args) {
							return "", false
						}
						i++
					}
				}
				continue
			}
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'f', 's', 'w':
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return "", false
						}
						i++
					}
					j = len(a)
				case 'c', 'd', 'D', 'i', 'u', 'z':
					continue
				default:
					return "", false
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) <= 1 {
		return "", true
	}
	if len(pos) > 2 {
		return "", false
	}
	if pos[1] == "-" {
		return "", true
	}
	return pos[1], true
}
