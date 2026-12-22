package shellread

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// SequentialChain reports whether line is a flat sequence of simple commands
// (and non-cd pipelines) executed in order: top-level statements joined by
// newlines or ';', and lists joined by '&&'. A pipeline is permitted when no
// stage inside the pipeline is `cd` (so `cd sub && git status | head` works
// while `cd sub | cat` stays rejected because a piped `cd` runs in a subshell).
// It rejects '||' lists, subshells, groups, loops, conditionals and
// background/coprocess execution.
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
		switch c.Op {
		case syntax.AndStmt:
			return sequentialStmt(c.X) && sequentialStmt(c.Y)
		case syntax.Pipe, syntax.PipeAll:
			// A pipeline whose stages contain no `cd` runs entirely in the
			// current effective cwd and never changes cwd for later statements.
			_, ok := pipeNonCDNames(st)
			return ok
		default:
			// '||' conditionally skips the right side.
			return false
		}
	default:
		// Subshells, groups, loops, conditionals, declarations and bare redirections.
		return false
	}
}

// pipeNonCDNames flattens a pipeline into command names, rejecting any stage
// that invokes `cd` (since `cd` inside a pipeline runs in a child scope).
func pipeNonCDNames(st *syntax.Stmt) ([]string, bool) {
	if st == nil || st.Background || st.Coprocess || st.Negated {
		return nil, false
	}
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		if len(c.Args) == 0 {
			return nil, false
		}
		name, _, literalOK := literal(c.Args[0])
		if !literalOK || name == "" || name == "cd" {
			return nil, false
		}
		return []string{name}, true
	case *syntax.BinaryCmd:
		if c.Op != syntax.Pipe && c.Op != syntax.PipeAll {
			return nil, false
		}
		left, ok := pipeNonCDNames(c.X)
		if !ok {
			return nil, false
		}
		right, ok := pipeNonCDNames(c.Y)
		if !ok {
			return nil, false
		}
		return append(left, right...), true
	default:
		return nil, false
	}
}

// SequentialChainGroups returns the ordered command base names of a line that
// SequentialChain accepts, grouped by top-level statement (';' or newline).
// Each inner slice is the left-to-right flattening of that statement's '&&'
// list (including non-cd pipeline stages). A cd inside an inner slice is
// guaranteed to run only when every command before it in the same slice is also
// a cd; a non-cd predecessor makes it conditional on that predecessor's success.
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
		switch c.Op {
		case syntax.AndStmt:
			left, ok := andChainNames(c.X)
			if !ok {
				return nil, false
			}
			right, ok := andChainNames(c.Y)
			if !ok {
				return nil, false
			}
			return append(left, right...), true
		case syntax.Pipe, syntax.PipeAll:
			return pipeNonCDNames(st)
		default:
			return nil, false
		}
	default:
		return nil, false
	}
}
