package larkgate

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// LiteralLarkLoopCommands binds each literal for-list value for classification
// only. It never executes shell code. Validate the whole tree before returning
// any commands: a later mutation or an opaque outer loop invalidates all bindings.
func LiteralLarkLoopCommands(cmd string, gates []proto.CommandGate, safePath func(string) bool) ([]string, bool) {
	if !strings.Contains(cmd, "for") {
		return nil, false
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return nil, false
	}
	vars := map[string]string{}
	var commands []string
	resolved := false
	loops, steps, size := 0, 0, 0
	hasControl, onlyReadsAndFilters := false, true
	var visit func(*syntax.Stmt, bool, bool) bool
	visit = func(stmt *syntax.Stmt, top, first bool) bool {
		steps++
		// Bound Cartesian products of nested lists and duplicated command text.
		if steps > 256 || stmt.Background || stmt.Coprocess || stmt.Negated {
			return false
		}
		if _, simple := stmt.Cmd.(*syntax.CallExpr); !simple && len(stmt.Redirs) > 0 {
			return false
		}
		switch n := stmt.Cmd.(type) {
		case *syntax.ForClause:
			list, ok := n.Loop.(*syntax.WordIter)
			if !ok || n.Select || !list.InPos.IsValid() || len(list.Items) == 0 || list.Name == nil {
				return false
			}
			name := list.Name.Value
			if _, shadow := vars[name]; shadow || LarkShellManaged(name) || LarkExecutableEnv[name] {
				return false // the shell rewrites a managed name (cd, =~, RANDOM) instead of retaining the binding
			}
			values := make([]string, len(list.Items))
			for i, item := range list.Items {
				value, _, ok := LiteralLoopWord(item, nil)
				if !ok || strings.ContainsAny(value, "$`*?[]{}") || WordExpandsToMany(item) {
					return false
				}
				values[i] = value
			}
			loops++
			for _, value := range values {
				vars[name] = value
				for _, body := range n.Do {
					if !visit(body, false, false) {
						return false
					}
				}
			}
			delete(vars, name) // later uses need their own proven binding
			return true
		case *syntax.BinaryCmd:
			if n.Op == syntax.AndStmt || n.Op == syntax.OrStmt {
				// The right arm may be skipped. Only a leading `cd /tmp &&` always runs the right arm
				// (consistent with LarkLiteralConstants and WalkNormStmt); all other conditional assignments stay conservative.
				rightTop := top && first && n.Op == syntax.AndStmt && LarkAlwaysSucceeds(n.X, true)
				return visit(n.X, top, first) && visit(n.Y, rightTop, false)
			}
			return visit(n.X, false, false) && visit(n.Y, false, false) // a pipe's assignments do not reach the parent shell
		case *syntax.Block:
			for _, body := range n.Stmts {
				if !visit(body, false, false) {
					return false
				}
			}
			return true
		case *syntax.IfClause:
			for clause := n; clause != nil; clause = clause.Else {
				for _, body := range append(append([]*syntax.Stmt{}, clause.Cond...), clause.Then...) {
					if !visit(body, false, false) {
						return false
					}
				}
			}
			return true
		case *syntax.DeclClause:
			onlyReadsAndFilters = false
			if !top || len(stmt.Redirs) != 0 || !LarkSafeExportDecl(n, cmd, gates) {
				return false
			}
			for _, a := range n.Args {
				delete(vars, a.Name.Value)
				if value, ok := LarkLiteralAssignValue(a.Value, cmd); ok && SafeLiteralCommand(value) {
					vars[a.Name.Value] = value
				}
			}
			return true
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				onlyReadsAndFilters = false
				if !top || len(stmt.Redirs) != 0 || !BindLiteralLoopAssignments(n.Assigns, vars, cmd) {
					return false
				}
				return true
			}
			if top {
				if unsetNames, ok := LarkSafeUnsetCall(n, stmt.Redirs, 1, gates); ok {
					onlyReadsAndFilters = false
					for _, u := range unsetNames {
						delete(vars, u)
					}
					return true
				}
			}
			if !LiteralLoopEnvAssignments(n.Assigns) {
				return false
			}
			// Locate the executable before resolving it: a variable must never
			// become a wrapper, shell, CLI or gate, even if its arguments look safe.
			original := make([]string, len(n.Args))
			for i, word := range n.Args {
				original[i], _ = ExecutionWord(word)
			}
			rest, ok := UnwrapCommand(original)
			if !ok || len(rest) == 0 {
				return false
			}
			index := len(original) - len(rest)
			words := make([]string, len(n.Args))
			bound := make([]bool, len(n.Args))
			for i, word := range n.Args {
				var ok bool
				words[i], bound[i], ok = LiteralLoopWord(word, vars)
				if !ok {
					return false
				}
				if IsAssignment(words[i]) {
					k, _, _ := strings.Cut(words[i], "=")
					if i <= index || bound[i] || k == "IFS" || LarkExecutableEnv[k] {
						return false
					}
				}
			}
			name := words[index]
			base := filepath.Base(name)
			gate := GateOf(gates, name)
			gated := gate >= 0 || IsLarkCLI(name)
			if bound[index] {
				_, wrapper := CommandWrappers[base]
				if !SafeLiteralCommand(strings.TrimPrefix(name, "~/")) || gated || GateOf(gates, base) >= 0 || wrapper ||
					CommandShells[strings.TrimRight(base, "0123456789.")] || IndirectLarkCommand(base) {
					return false
				}
			}
			// A variable method, lark-cli subcommand word, or sensitive flag remains unknown, matching the gate policy.
			if gated && index+1 < len(bound) && bound[index+1] {
				return false
			}
			if IsLarkCLI(name) && LarkCLILoopBindingUnsafe(words[index+1:], original[index+1:], bound[index+1:]) {
				return false
			}
			if gate >= 0 && (index+1 >= len(words) || !strings.EqualFold(words[index+1], "GET") && !strings.EqualFold(words[index+1], "HEAD")) {
				return false // preserve the existing approval/denial path for explicit writes
			}
			resolved = resolved || bound[index]
			if gated {
				for _, changed := range bound[index+1:] {
					resolved = resolved || changed
				}
			}
			// These commands cannot mutate a binding in the parent shell. Unknown
			// builtins/functions and all assignment/declaration forms fall back.
			filter := IsLarkFilter(words[index:]) && name != "printf" && name != "cd"
			plainTest := false
			if name == "[" && len(n.Args) > index+2 && words[len(words)-1] == "]" {
				checkArgs := n.Args[index+1 : len(n.Args)-1]
				plainTest = LarkPlainTest(checkArgs) && !slices.ContainsFunc(checkArgs, func(w *syntax.Word) bool { return !LarkPlainTestWordSafe(w) })
			} else if name == "test" && len(n.Args) > index+1 {
				checkArgs := n.Args[index+1:]
				plainTest = LarkPlainTest(checkArgs) && !slices.ContainsFunc(checkArgs, func(w *syntax.Word) bool { return !LarkPlainTestWordSafe(w) })
			}
			ordinary := plainTest || map[string]bool{":": true, "false": true, "cd": true, "ls": true, "stat": true, "rm": true, "mkdir": true, "git": true, "go": true, "pwd": true, "sleep": true, "cat": true, "tee": true, "python": true, "python3": true, "sha256sum": true}[name] ||
				filter || larkgateport.FileProjection(words[index:], nil, safePath)
			external := (filepath.IsAbs(name) || strings.HasPrefix(name, "~/")) && !CommandShells[base] && !IndirectLarkCommand(base) && IsSafeFilterInvocation(base, words[index+1:])
			control := index == 0 && len(n.Assigns) == 0 && len(stmt.Redirs) == 0 && LiteralLoopControl(n.Args)
			if !gated && !ordinary && !external && !control {
				return false
			}
			hasControl = hasControl || control
			if onlyReadsAndFilters && !control {
				plain := index == 0 || index == 2 && original[0] == "timeout" && LarkDuration.MatchString(original[1])
				onlyReadsAndFilters = plain && !bound[index] && len(n.Assigns) == 0 && len(stmt.Redirs) == 0 &&
					(gate >= 0 || filter && !slices.ContainsFunc(n.Args[index+1:], WordExpandsToMany))
			}
			type replacement struct {
				start, end int
				text       string
			}
			var replacements []replacement
			valid := true
			envValues := map[*syntax.Word]bool{}
			for _, a := range n.Assigns {
				envValues[a.Value] = true
			}
			syntax.Walk(stmt, func(node syntax.Node) bool {
				if r, ok := node.(*syntax.Redirect); ok && r.Hdoc != nil {
					// A literal heredoc is preserved byte for byte. Expansion in an unquoted body makes the whole
					// binding attempt opaque; a quoted body is data and needs no variable replacement.
					_, dynamic := ExecutionWord(r.Hdoc)
					valid = valid && !dynamic
					return false
				}
				word, ok := node.(*syntax.Word)
				if !ok {
					return valid
				}
				if envValues[word] {
					return false // invocation-local environment values stay for the nested classifier
				}
				value, changed, ok := LiteralLoopWord(word, vars)
				if !ok {
					valid = false
				} else if changed {
					quoted, err := syntax.Quote(value, syntax.LangBash)
					valid = valid && err == nil
					replacements = append(replacements, replacement{int(word.Pos().Offset()), int(word.End().Offset()), quoted})
				}
				return false
			})
			if !valid {
				return false
			}
			sort.Slice(replacements, func(i, j int) bool { return replacements[i].start < replacements[j].start })
			var out strings.Builder
			at := int(stmt.Pos().Offset())
			for _, r := range replacements {
				out.WriteString(cmd[at:r.start])
				out.WriteString(r.text)
				at = r.end
			}
			out.WriteString(cmd[at:stmt.End().Offset()])
			size += out.Len()
			if size > 256*1024 {
				return false
			}
			commands = append(commands, out.String())
			return true
		default:
			return false
		}
	}
	for si, stmt := range tree.Stmts {
		if !visit(stmt, true, si == 0) {
			return nil, false
		}
	}
	// Expansion loses the context of pipelines and branches. Only admit the
	// new control-bearing shapes when every other command is a read or a filter.
	if hasControl && !onlyReadsAndFilters {
		return nil, false
	}
	return commands, loops > 0 && resolved
}

// LarkCLILoopBindingUnsafe rejects loop-variable bindings in lark-cli subcommand words, api HTTP methods, flag names,
// bare positional arguments after flags, and sensitive flags (--as, --method, -X, --request, --dry-run,
// --help, --version). Ordinary flag values and api GET/HEAD paths may still be bound from a literal for-list (#16755).
func LarkCLILoopBindingUnsafe(args, origArgs []string, bound []bool) bool {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		key, _, inline := strings.Cut(args[i], "=")
		if !strings.Contains(" --as --profile --format -q --jq -o --output ", " "+key+" ") {
			break
		}
		origKey, _, _ := strings.Cut(origArgs[i], "=")
		if bound[i] && (!inline || strings.Contains(origKey, "$") || LarkCLISensitiveFlags[key]) {
			return true
		}
		i++
		if !inline {
			if i == len(args) {
				return true
			}
			if LarkCLISensitiveFlags[key] && bound[i] {
				return true
			}
			i++
		}
	}
	subStart := i
	for ; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			break
		}
	}
	subWords, subBound := args[subStart:i], bound[subStart:i]
	if len(subWords) > 0 && subWords[0] == "api" {
		if subBound[0] || len(subWords) > 1 && subBound[1] {
			return true
		}
	} else {
		for _, b := range subBound {
			if b {
				return true
			}
		}
	}
	afterDashDash := false
	for ; i < len(args); i++ {
		f := args[i]
		if afterDashDash {
			if bound[i] {
				return true
			}
			continue
		}
		if f == "--" {
			afterDashDash = true
			continue
		}
		if !strings.HasPrefix(f, "-") {
			if bound[i] {
				return true
			}
			continue
		}
		key, _, inline := strings.Cut(f, "=")
		origKey, _, _ := strings.Cut(origArgs[i], "=")
		if bound[i] && (!inline || strings.Contains(origKey, "$") || LarkCLISensitiveFlags[key]) {
			return true
		}
		if inline || LarkCLIBoolFlags[key] || LarkCLIReadBoolFlags[key] {
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
			if LarkCLISensitiveFlags[key] && bound[i] {
				return true
			}
			continue
		}
		if LarkCLISensitiveFlags[key] {
			return true
		}
	}
	return false
}

// These shell controls can change which statements run without changing any loop binding.
func LiteralLoopControl(args []*syntax.Word) bool {
	switch args[0].Lit() {
	case "set":
		return len(args) == 3 && args[1].Lit() == "-o" && args[2].Lit() == "pipefail"
	case "exit":
		if len(args) == 1 {
			return true
		}
		if len(args) == 2 && len(args[1].Parts) == 1 {
			status, ok := args[1].Parts[0].(*syntax.ParamExp)
			return ok && ScalarParameter(status) && status.Param.Value == "?"
		}
	}
	return false
}

// BindLiteralLoopAssignments records only top-level scalar assignments whose value is one literal executable word.
// They have the same lifetime as a literal for-list binding. Anything dynamic or multiword stays for the normal gate.
func BindLiteralLoopAssignments(assigns []*syntax.Assign, vars map[string]string, cmd string) bool {
	if len(assigns) == 0 {
		return false
	}
	for _, a := range assigns {
		if a.Name == nil || a.Append || a.Index != nil || a.Array != nil || a.Value == nil || LarkShellManaged(a.Name.Value) || LarkExecutableEnv[a.Name.Value] {
			return false
		}
		value, dynamic := ExecutionWord(a.Value)
		if home, ok := LarkHomeWord(a.Value, cmd); ok {
			value, dynamic = home, false
		}
		if dynamic || !SafeLiteralCommand(value) {
			return false
		}
		vars[a.Name.Value] = value
	}
	return true
}

// LiteralLoopEnvAssignments permits environment prefixes on one invocation without treating them as persistent
// bindings. Their values are classified normally, including any nested command; executable-loading variables and
// IFS remain opaque because they can change what the expanded words mean.
func LiteralLoopEnvAssignments(assigns []*syntax.Assign) bool {
	for _, a := range assigns {
		if a.Name == nil || a.Append || a.Index != nil || a.Array != nil || a.Value == nil || LarkShellManaged(a.Name.Value) || LarkExecutableEnv[a.Name.Value] {
			return false
		}
	}
	return true
}

// LiteralLoopWord removes shell quotes and substitutes only plain scalar loop
// bindings. An unquoted binding must remain one nonempty, non-globbing word.
func LiteralLoopWord(word *syntax.Word, vars map[string]string) (string, bool, bool) {
	var out strings.Builder
	changed := false
	var parts func([]syntax.WordPart, bool) bool
	parts = func(items []syntax.WordPart, quoted bool) bool {
		for _, item := range items {
			switch p := item.(type) {
			case *syntax.Lit:
				for i := 0; i < len(p.Value); i++ {
					c := p.Value[i]
					if c == '\\' && i+1 < len(p.Value) && (!quoted || strings.ContainsRune("\"\\$`\n", rune(p.Value[i+1]))) {
						i++
						c = p.Value[i]
						if c == '\n' {
							continue
						}
					}
					out.WriteByte(c)
				}
			case *syntax.SglQuoted:
				if p.Dollar {
					return false
				}
				out.WriteString(p.Value)
			case *syntax.DblQuoted:
				if p.Dollar || !parts(p.Parts, true) {
					return false
				}
			case *syntax.ParamExp:
				if !ScalarParameter(p) {
					return false
				}
				if p.Param.Value == "?" {
					// `echo "$d exit=$?"` (#11193): the last exit status is always a number, set by the shell, never by
					// the command, so it cannot name a program or a lark-cli word. Kept as text: a word holding it is
					// not a literal the classifier can read as a command, a method or a path.
					out.WriteString("$?")
					continue
				}
				value, ok := vars[p.Param.Value]
				if !ok || !quoted && !SafeLiteralCommand(strings.TrimPrefix(value, "~/")) {
					return false
				}
				out.WriteString(value)
				changed = true
			default:
				return false
			}
		}
		return true
	}
	ok := parts(word.Parts, false)
	// A neighboring glob or brace must not become quoted by replacement.
	if changed && BraceExpansion(word) {
		ok = false
	}
	for _, part := range word.Parts {
		if lit, isLit := part.(*syntax.Lit); changed && isLit && strings.ContainsAny(lit.Value, "*?[") {
			ok = false
		}
	}
	return out.String(), changed, ok
}

// LarkFileReadLoops: the command has a `for` loop over a command substitution, and every such loop is one the gate
// can read as reads (#15860). Its list is the words of files the command names (`$(cat file…)`, `$(< file)`, either
// piped only through output filters), and its body only runs known lark-cli reads, piped only into output filters and
// redirected only to files (LarkLoopReadStmt). The loop variable, like any expansion there, can only be the whole
// double-quoted value of a flag (LarkLoopCLIArgs). Anything else (another program, a nested loop, eval, a
// substitution in the body, a variable in a command word, flag name or --as) leaves the loop opaque, as before.
// Nothing here runs a command.
func LarkFileReadLoops(cmd string, risk LarkRisk) bool {
	if !strings.Contains(cmd, "for") {
		return false
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return false
	}
	loops, ok := 0, true
	loopNodes := map[*syntax.ForClause]bool{}
	tainted := map[string]bool{}
	syntax.Walk(tree, func(node syntax.Node) bool {
		if !ok {
			return false
		}
		switch n := node.(type) {
		case *syntax.CallExpr:
			// A quoted `"for"` is a command the classifier's segments cannot tell from a loop's header.
			if len(n.Args) > 0 {
				if name, _ := ExecutionWord(n.Args[0]); LarkShellKeywords[name] {
					ok = false
				}
			}
		case *syntax.ForClause:
			list, words := n.Loop.(*syntax.WordIter)
			if !words || !LarkWordsExpand(list.Items) {
				return true // a literal list: LiteralLarkLoopCommands or the usual reading
			}
			loops++
			ok = LarkFileReadLoop(n, list, risk)
			if ok && list.Name != nil {
				loopNodes[n] = true
				tainted[list.Name.Value] = true
			}
			return false // its body is read whole above
		}
		return true
	})
	return ok && loops > 0 && !LarkFileReadLoopTaintEscapes(tree, loopNodes, tainted)
}

// LarkFileReadLoopTaintEscapes reports whether any loop variable populated by a validated file-read loop is
// referenced outside those validated loops (e.g. exfiltrated via curl, copied via ${y:=$s}, or fed into another loop).
func LarkFileReadLoopTaintEscapes(tree *syntax.File, loopNodes map[*syntax.ForClause]bool, tainted map[string]bool) bool {
	if len(tainted) == 0 {
		return false
	}
	escaped := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if escaped {
			return false
		}
		switch n := node.(type) {
		case *syntax.ForClause:
			if loopNodes[n] {
				return false
			}
		case *syntax.ParamExp:
			if n.Param != nil && tainted[n.Param.Value] {
				escaped = true
				return false
			}
		case *syntax.ArithmExp, *syntax.ArithmCmd:
			syntax.Walk(node, func(inner syntax.Node) bool {
				if lit, ok := inner.(*syntax.Lit); ok && tainted[lit.Value] {
					escaped = true
					return false
				}
				return !escaped
			})
			return !escaped
		}
		return true
	})
	return escaped
}

// LarkShellKeywords open or close a compound command: a segment starting with one is part of it.
var LarkShellKeywords = map[string]bool{"for": true, "in": true, "do": true, "done": true, "while": true, "until": true,
	"if": true, "then": true, "elif": true, "else": true, "fi": true, "case": true, "esac": true, "select": true, "function": true}

// LarkWordsExpand: a word runs something or does arithmetic as it expands.
func LarkWordsExpand(words []*syntax.Word) bool {
	found := false
	for _, w := range words {
		syntax.Walk(w, func(node syntax.Node) bool {
			switch node.(type) {
			case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ArithmExp:
				found = true
			}
			return !found
		})
	}
	return found
}

// LarkFileReadLoop is one loop LarkFileReadLoops accepts.
func LarkFileReadLoop(n *syntax.ForClause, list *syntax.WordIter, risk LarkRisk) bool {
	if n.Select || list.Name == nil || len(list.Items) != 1 || len(n.Do) == 0 {
		return false
	}
	if name := list.Name.Value; name == "IFS" || LarkExecutableEnv[name] {
		return false
	}
	item := list.Items[0]
	if len(item.Parts) != 1 {
		return false
	}
	sub, ok := item.Parts[0].(*syntax.CmdSubst)
	if !ok || len(sub.Stmts) != 1 || !LarkFileWordsSource(sub.Stmts[0]) {
		return false
	}
	for _, stmt := range n.Do {
		if !LarkLoopReadStmt(stmt, risk) {
			return false
		}
	}
	return true
}

// LarkPipeline is a statement's pipeline, in order; nil for anything else (`|&`, a list, a negation, background).
func LarkPipeline(stmt *syntax.Stmt) []*syntax.Stmt {
	if stmt.Background || stmt.Negated || stmt.Coprocess {
		return nil
	}
	if b, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
		if b.Op != syntax.Pipe || len(stmt.Redirs) != 0 {
			return nil
		}
		x, y := LarkPipeline(b.X), LarkPipeline(b.Y)
		if x == nil || y == nil {
			return nil
		}
		return append(x, y...)
	}
	return []*syntax.Stmt{stmt}
}

// LarkFileWordsSource: a loop's list reads files only: `cat file…` or `< file` (LarkFileReadSubstitution, #9101),
// piped only through output filters with literal words.
func LarkFileWordsSource(stmt *syntax.Stmt) bool {
	pipe := LarkPipeline(stmt)
	if len(pipe) == 0 {
		return false
	}
	var text strings.Builder
	if syntax.NewPrinter().Print(&text, pipe[0]) != nil || !LarkFileReadSubstitution(text.String()) {
		return false
	}
	for _, s := range pipe[1:] {
		if _, ok := LarkLiteralFilter(s); !ok {
			return false
		}
	}
	return true
}

// LarkLiteralFilter: a statement is one output filter (LarkFilters but cd) with literal words and no assignment or
// redirection; its words.
func LarkLiteralFilter(s *syntax.Stmt) ([]string, bool) {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 || len(call.Assigns) != 0 || len(s.Redirs) != 0 {
		return nil, false
	}
	words := make([]string, len(call.Args))
	for i, arg := range call.Args {
		value, dynamic := ExecutionWord(arg)
		if dynamic {
			return nil, false
		}
		words[i] = value
	}
	return words, IsLarkFilter(words) && words[0] != "cd"
}

// LarkLoopReadStmt is one statement of a file-read loop's body: a known lark-cli read (LarkLoopCLIRead), optionally
// under `timeout`, piped only into output filters (LarkLoopFilter); or an output filter alone. Every part writes only
// to files named from the current directory down or to another descriptor (LarkLoopRedirects).
func LarkLoopReadStmt(stmt *syntax.Stmt, risk LarkRisk) bool {
	pipe := LarkPipeline(stmt)
	if len(pipe) == 0 {
		return false
	}
	for i, s := range pipe {
		call, ok := s.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 || len(call.Assigns) != 0 || !LarkLoopRedirects(s.Redirs) {
			return false
		}
		for _, arg := range call.Args {
			if LarkWordsExpand([]*syntax.Word{arg}) || !LarkLoopParameters(arg) {
				return false
			}
		}
		if !(i == 0 && LarkLoopCLIRead(call, risk) || LarkLoopFilter(call, i > 0)) {
			return false
		}
	}
	return true
}

// LarkLoopParameters: every expansion in a word is a plain scalar variable ($t, ${t}).
func LarkLoopParameters(word *syntax.Word) bool {
	ok := true
	syntax.Walk(word, func(node syntax.Node) bool {
		switch p := node.(type) {
		case *syntax.ParamExp:
			ok = ok && ScalarParameter(p)
		case *syntax.ExtGlob, *syntax.BraceExp:
			ok = false
		}
		return ok
	})
	return ok
}

// LarkLoopRedirects: output goes to /dev/null, another descriptor or a file: never one a variable starts the path of
// (only the literal text before the first expansion says where it is), one in /dev, /proc or /sys (where bash's
// /dev/tcp sends what it is given), or one past "..". Nothing is read from a file.
func LarkLoopRedirects(redirs []*syntax.Redirect) bool {
	for _, r := range redirs {
		if r.Hdoc != nil || r.Word == nil || r.N != nil && r.N.Value != "1" && r.N.Value != "2" {
			return false
		}
		value, dynamic := ExecutionWord(r.Word)
		switch r.Op {
		case syntax.DplOut:
			if dynamic || value != "1" && value != "2" {
				return false
			}
		case syntax.RdrOut, syntax.AppOut, syntax.RdrAll, syntax.AppAll, syntax.ClbOut:
			if value == "/dev/null" && !dynamic {
				continue
			}
			prefix, _, _ := strings.Cut(value, "$") // ExecutionWord writes each expansion as "$"
			if prefix == "" || strings.HasPrefix(prefix, "-") || strings.Contains(value, "..") {
				return false
			}
			if root := strings.TrimPrefix(prefix, "~"); strings.HasPrefix(root, "/") {
				top, _, named := strings.Cut(root[1:], "/")
				if !named && dynamic || top == "" || top == "dev" || top == "proc" || top == "sys" {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

// LarkLoopFilter: an output filter (LarkFilters but cd, which moves later relative paths) or sed with a script that
// only prints (sedScriptReadsOnly), reading its input when piped. A variable may only stand in echo's and printf's
// double-quoted words, which they print; every other filter's words are literal.
func LarkLoopFilter(call *syntax.CallExpr, piped bool) bool {
	words := make([]string, len(call.Args))
	dynamic := false
	for i, arg := range call.Args {
		var d bool
		words[i], d = ExecutionWord(arg)
		if d && i == 0 {
			return false
		}
		if d {
			for _, part := range arg.Parts {
				if _, quoted := part.(*syntax.DblQuoted); !quoted {
					return false
				}
			}
			dynamic = true
		}
	}
	switch name := words[0]; {
	case name == "echo":
		return true
	case name == "printf":
		return !LarkPrintfAssignsVar(words[1:], call.Args[1:])
	case dynamic:
		return false
	case name == "sed":
		if !piped {
			return false
		}
		scripts, hasFiles, ok := larkgateport.SedScripts(words[1:])
		if !ok || hasFiles {
			return false
		}
		for _, code := range scripts {
			if !larkgateport.SedScriptReadsOnly(code) {
				return false
			}
		}
		return true
	default:
		return IsLarkFilter(words) && name != "cd"
	}
}

// LarkPrintfAssignsVar reports whether printf may write a shell variable via -v (including -vNAME or a dynamic
// leading option word before --), which would let a file-read loop variable escape into another variable (#16755).
func LarkPrintfAssignsVar(words []string, args []*syntax.Word) bool {
	for i, w := range words {
		if w == "--" {
			return false
		}
		_, dyn := ExecutionWord(args[i])
		if dyn {
			return i == 0 && len(words) > 1
		}
		if !strings.HasPrefix(w, "-") {
			return false
		}
		if strings.Contains(w[1:], "v") {
			return true
		}
	}
	return false
}

// LarkLoopSensitiveFlags never take a loop's word: who the call acts as, its method, where its output
// goes and the program that formats it.
var LarkLoopSensitiveFlags = map[string]bool{"--as": true, "--method": true, "--request": true,
	"--output": true, "--jq": true, "--format": true, "--dry-run": true, "--help": true}

// LarkLoopCLIRead: a lark-cli call, alone or under `timeout [options] DURATION`, that only reads (CliRead, LarkRead,
// LarkBypassSafe; not made one by --dry-run or --help) with every expansion as the whole double-quoted value of a
// flag (LarkLoopCLIArgs).
func LarkLoopCLIRead(call *syntax.CallExpr, risk LarkRisk) bool {
	words := make([]string, len(call.Args))
	for i, arg := range call.Args {
		words[i], _ = ExecutionWord(arg)
	}
	at := 0
	if words[0] == "timeout" {
		for at = 1; at < len(words) && !IsLarkCLI(words[at]); at++ {
			if !strings.HasPrefix(words[at], "-") && !LarkDuration.MatchString(words[at]) {
				return false
			}
		}
	}
	if at >= len(words) || !IsLarkCLI(words[at]) || !SafeLiteralCommand(words[at]) {
		return false
	}
	for _, arg := range call.Args[:at+1] {
		if _, dynamic := ExecutionWord(arg); dynamic {
			return false
		}
	}
	args := call.Args[at+1:]
	if !LarkLoopCLIArgs(args) {
		return false
	}
	c, deny, ok := ParseLarkCLI(words[at+1:], risk, false)
	return ok && deny == "" && c.CliRead() && LarkRead(c) && LarkBypassSafe(c) &&
		!FlagOn(words[at+1:], "--dry-run", "-h", "--help")
}

// LarkDuration is timeout's duration.
var LarkDuration = lazyre.New(`^[0-9]+(\.[0-9]+)?[smhd]?$`)

// LarkLoopCLIArgs: lark-cli's words, read as pflag reads them, put an expansion only in a flag's value: the whole
// double-quoted word after a long flag that is neither sensitive (LarkLoopSensitiveFlags) nor known to take no value
// (LarkCLIBoolFlags), or the double-quoted part of `--flag="…"`. Never in a leading option, a command word, a flag's
// name or past `--`.
func LarkLoopCLIArgs(args []*syntax.Word) bool {
	values := make([]string, len(args))
	dynamic := make([]bool, len(args))
	for i, arg := range args {
		values[i], dynamic[i] = ExecutionWord(arg)
	}
	i := 0
	// Leading options ParseLarkCLI takes before the command words, with their values.
	for i < len(args) && strings.HasPrefix(values[i], "-") {
		name, _, inline := strings.Cut(values[i], "=")
		if !strings.Contains(" --as --format -q --jq -o --output ", " "+name+" ") {
			break
		}
		if dynamic[i] {
			return false
		}
		i++
		if !inline {
			if i == len(args) || dynamic[i] {
				return false
			}
			i++
		}
	}
	// Command words.
	for ; i < len(args) && !strings.HasPrefix(values[i], "-"); i++ {
		if dynamic[i] {
			return false
		}
	}
	valueOf := "" // the flag the next word is the value of
	for ; i < len(args); i++ {
		if valueOf != "" {
			if dynamic[i] && !(LarkLoopValueFlag(valueOf) && LarkDoubleQuoted(args[i].Parts)) {
				return false
			}
			valueOf = ""
			continue
		}
		if dynamic[i] {
			lit, ok := args[i].Parts[0].(*syntax.Lit)
			if !ok || len(args[i].Parts) < 2 {
				return false
			}
			name, rest, inline := strings.Cut(lit.Value, "=")
			if !inline || rest != "" || !LarkLoopValueFlag(name) || !LarkDoubleQuoted(args[i].Parts[1:]) {
				return false
			}
			continue
		}
		if values[i] == "--" {
			return !slices.Contains(dynamic[i:], true)
		}
		if !strings.HasPrefix(values[i], "-") {
			continue // a literal argument
		}
		name, _, inline := strings.Cut(values[i], "=")
		if !inline && !LarkCLIReadBoolFlags[name] && !LarkCLIUnambiguousBoolFlag(name) {
			valueOf = name
		}
	}
	return true
}

// LarkLoopValueFlag: a long flag a loop's word may be the value of.
func LarkLoopValueFlag(name string) bool {
	return strings.HasPrefix(name, "--") && len(name) > 2 && !LarkLoopSensitiveFlags[name] && SafeLiteralCommand(name)
}

// LarkDoubleQuoted: parts are double-quoted text, so an expansion in them stays one word and is never a glob.
func LarkDoubleQuoted(parts []syntax.WordPart) bool {
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if _, ok := part.(*syntax.DblQuoted); !ok {
			return false
		}
	}
	return true
}
