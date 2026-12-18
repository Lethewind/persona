package shellread

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// SequentialChain reports whether line is a flat sequence of simple commands
// executed in order: top-level statements joined by newlines or ';', and lists
// joined by '&&'. It rejects pipes, '||' lists, subshells, groups, loops,
// conditionals and background/coprocess execution.
//
// When it returns true, the flattened words produced by CheckedPipeline for the
// same line preserve execution order, so a caller can propagate one effective
// working directory across literal `cd` segments. It describes control-flow
// shape only; literalness and redirection safety are still proven by
// CheckedPipeline.
func SequentialChain(line string) bool {
	if len(line) > maxCommandBytes || strings.ContainsAny(line, "\x00\r") || strings.Contains(line, "\\\n") {
		return false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) == 0 {
		return false
	}
	for _, st := range file.Stmts {
		if st == nil || st.Background || st.Coprocess || !sequentialStmt(st) {
			return false
		}
	}
	return true
}

func sequentialStmt(st *syntax.Stmt) bool {
	if st == nil || st.Negated {
		// `! cmd` inverts the exit status and changes how a following && / ;
		// chain behaves; the linear cwd model cannot prove it.
		return false
	}
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		return true
	case *syntax.BinaryCmd:
		// Only '&&' is a guaranteed ordered same-scope chain. '||' conditionally
		// skips the right side, and pipes run each stage in a child scope.
		if c.Op != syntax.AndStmt {
			return false
		}
		return sequentialStmt(c.X) && sequentialStmt(c.Y)
	default:
		// Subshells, groups, loops, conditionals, declarations and bare redirections.
		return false
	}
}

// SequentialChainGroups returns the ordered command base names of a line that
// SequentialChain accepts, grouped by top-level statement (';' or newline).
// Each inner slice is the left-to-right flattening of that statement's '&&'
// list. A cd inside an inner slice is guaranteed to run only when every command
// before it in the same slice is also a cd; a non-cd predecessor makes it
// conditional on that predecessor's success. The grouping lets a caller tell
// such a conditional cd apart from one whose following ';' statement runs
// regardless of the cd result.
//
// It is a structural view only; literalness/redirection safety are proven by
// CheckedPipeline. It returns ok=false for any shape SequentialChain rejects.
func SequentialChainGroups(line string) (groups [][]string, ok bool) {
	if len(line) > maxCommandBytes || strings.ContainsAny(line, "\x00\r") || strings.Contains(line, "\\\n") {
		return nil, false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) == 0 {
		return nil, false
	}
	for _, st := range file.Stmts {
		names, good := andChainNames(st)
		if !good {
			return nil, false
		}
		groups = append(groups, names)
	}
	return groups, true
}

// andChainNames flattens a sequential top-level statement into command names.
// It enforces the same shape as sequentialStmt so the two views cannot diverge.
func andChainNames(st *syntax.Stmt) ([]string, bool) {
	if st == nil || st.Background || st.Coprocess || st.Negated {
		return nil, false
	}
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		if len(c.Args) == 0 {
			return nil, false
		}
		name, _, literalOK := literal(c.Args[0])
		if !literalOK || name == "" {
			return nil, false
		}
		return []string{name}, true
	case *syntax.BinaryCmd:
		if c.Op != syntax.AndStmt {
			return nil, false
		}
		left, ok := andChainNames(c.X)
		if !ok {
			return nil, false
		}
		right, ok := andChainNames(c.Y)
		if !ok {
			return nil, false
		}
		return append(left, right...), true
	default:
		return nil, false
	}
}
