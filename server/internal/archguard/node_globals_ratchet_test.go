package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// node_globals.txt locks two root-package size seams that parallel test cleanup keeps growing:
//   - node_fields counts every declared field of the single top-level Node struct; an embedded
//     field counts once and each name in a multi-name field counts separately.
//   - mutable_globals counts non-test top-level var names in every .go file directly in
//     internal/node. Constants do not count. A var with one name and one initializer is treated
//     as read-only only for regexp.MustCompile, errors.New and sync.Pool values; a sync.Pool
//     declared without an initializer is also excluded. Every other package var counts,
//     including function values and maps, because Go does not enforce that they stay read-only.
//
// Build tags are deliberately ignored: the AST counter sees every root source file, so adding
// an OS-specific declaration cannot hide growth behind a build constraint.
var nodeGlobalsKeys = []string{"node_fields", "mutable_globals"}

const nodeGlobalsBaseline = "node_globals.txt"

func countNodeGlobals(files map[string][]byte) (map[string]int, []string) {
	counts := map[string]int{}
	var problems []string
	nodeTypes := 0
	for name, src := range files {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			switch gen.Tok {
			case token.TYPE:
				for _, spec := range gen.Specs {
					typeSpec := spec.(*ast.TypeSpec)
					if typeSpec.Name.Name != "Node" {
						continue
					}
					if st, ok := typeSpec.Type.(*ast.StructType); ok {
						nodeTypes++
						counts["node_fields"] += countNodeStructFields(st)
					}
				}
			case token.VAR:
				for _, spec := range gen.Specs {
					counts["mutable_globals"] += countMutableNodeGlobal(spec.(*ast.ValueSpec))
				}
			}
		}
	}
	if nodeTypes != 1 {
		problems = append(problems, fmt.Sprintf("found %d top-level Node struct declarations, want exactly one", nodeTypes))
	}
	return counts, problems
}

func countNodeStructFields(st *ast.StructType) int {
	total := 0
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			total++
			continue
		}
		total += len(field.Names)
	}
	return total
}

func countMutableNodeGlobal(spec *ast.ValueSpec) int {
	if len(spec.Names) == 1 && spec.Names[0].Name == "_" {
		return 0
	}
	if isReadOnlyNodeGlobal(spec) {
		return 0
	}
	total := 0
	for _, name := range spec.Names {
		if name.Name != "_" {
			total++
		}
	}
	return total
}

func isReadOnlyNodeGlobal(spec *ast.ValueSpec) bool {
	if len(spec.Names) != 1 {
		return false
	}
	if len(spec.Values) == 0 && isSyncPoolType(spec.Type) {
		return true
	}
	if len(spec.Values) != 1 {
		return false
	}
	switch value := spec.Values[0].(type) {
	case *ast.CallExpr:
		selector, ok := value.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := selector.X.(*ast.Ident)
		if !ok {
			return false
		}
		return pkg.Name == "regexp" && selector.Sel.Name == "MustCompile" ||
			pkg.Name == "errors" && selector.Sel.Name == "New"
	case *ast.CompositeLit:
		return isSyncPoolType(value.Type)
	case *ast.UnaryExpr:
		if value.Op != token.AND {
			return false
		}
		lit, ok := value.X.(*ast.CompositeLit)
		return ok && isSyncPoolType(lit.Type)
	}
	return false
}

func isSyncPoolType(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "sync" && selector.Sel.Name == "Pool"
}

func nodeGlobalsProblems(counts, limits, baseCounts map[string]int) []string {
	var problems []string
	for _, key := range nodeGlobalsKeys {
		if limit := limits[key]; counts[key] > limit {
			problems = append(problems, fmt.Sprintf("%s is %d, above its baseline %d", key, counts[key], limit))
		}
		if baseCounts != nil && counts[key] > baseCounts[key] {
			problems = append(problems, fmt.Sprintf("%s rose from %d at the merge base to %d", key, baseCounts[key], counts[key]))
		}
	}
	return problems
}

func TestNodeGlobalsOnlyShrinks(t *testing.T) {
	files := readRootGoFiles(t, filepath.Join(serverDir, "internal", "node"))
	counts, problems := countNodeGlobals(files)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	limits, problems := parseRootBaseline(nodeGlobalsBaseline, readTestdata(t, nodeGlobalsBaseline), nodeGlobalsKeys)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	if os.Getenv("NODE_GLOBALS_UPDATE") != "" {
		text := lowerRootCounts(readTestdata(t, nodeGlobalsBaseline), counts)
		if err := os.WriteFile(filepath.Join("testdata", nodeGlobalsBaseline), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		limits, problems = parseRootBaseline(nodeGlobalsBaseline, text, nodeGlobalsKeys)
		if len(problems) != 0 {
			t.Fatal(strings.Join(problems, "; "))
		}
	}
	var baseCounts map[string]int
	if mergeBase := domainMergeBase(t); mergeBase != "" {
		baseFiles := rootFilesAt(t, mergeBase, "internal/node", maps.Clone(files))
		var baseProblems []string
		baseCounts, baseProblems = countNodeGlobals(baseFiles)
		if len(baseProblems) != 0 {
			t.Fatalf("the merge-base Node package: %s", strings.Join(baseProblems, "; "))
		}
	}
	t.Logf("internal/node: %v", counts)
	for _, problem := range nodeGlobalsProblems(counts, limits, baseCounts) {
		t.Error(guardDiagnostic(t.Name(), "RULE node-globals-only-shrinks "+problem,
			"Reuse an existing Node field or pass the dependency through the call; lower test seams into their owning domain"))
	}
}

func TestPlantedNodeGlobalsGrowth(t *testing.T) {
	files := map[string][]byte{
		"node.go": []byte(`package node

import (
	"errors"
	"regexp"
	"sync"
)

type Node struct {
	a, b int
	embedded
}

var expression = regexp.MustCompile("x")
var errExample = errors.New("x")
var pool = &sync.Pool{}
var zeroPool sync.Pool
var mutable int
var first, second string
var _ = errors.New("blank")
`),
	}
	counts, problems := countNodeGlobals(files)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	if counts["node_fields"] != 3 || counts["mutable_globals"] != 3 {
		t.Fatalf("unexpected planted counts: %v", counts)
	}
	for _, key := range nodeGlobalsKeys {
		higher := maps.Clone(counts)
		higher[key]++
		for _, problems := range [][]string{
			nodeGlobalsProblems(higher, counts, nil),
			nodeGlobalsProblems(higher, higher, counts),
		} {
			if len(problems) != 1 || !strings.HasPrefix(problems[0], key+" ") {
				t.Errorf("expected only %s to fail, got %q", key, problems)
			}
		}
	}
}
