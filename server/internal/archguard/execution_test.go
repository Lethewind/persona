package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/wirecount"
)

func executionDomain(pkg string) bool {
	return slices.ContainsFunc(executionDomains, func(root string) bool { return under(pkg, root) })
}

// executionDomainRoot returns the recognized domain root containing pkg. Node homes live below internal/node, so
// their own subtree must not be mistaken for the forbidden node root.
func executionDomainRoot(pkg string) string {
	for _, root := range executionDomains {
		if under(pkg, root) {
			return root
		}
	}
	return ""
}

// Inspect the local import graph across build tags and platforms. Domain tests
// must stand alone too. Tests of unrelated dependencies do not enter the graph.
func executionImportProblems(files []goFile) []string {
	imports := make(map[string][]string)
	var roots []string
	for _, f := range files {
		if executionDomain(f.pkg) || slices.ContainsFunc(localExecutors, func(root string) bool { return under(f.pkg, root) }) {
			roots = append(roots, f.pkg)
		} else if f.test {
			continue
		}
		for _, imp := range f.imports {
			if dep, ok := strings.CutPrefix(imp, modulePath); ok {
				imports[f.pkg] = append(imports[f.pkg], dep)
			}
		}
	}

	forbidden := slices.Concat([]string{"internal/node", "internal/nodecmd"}, hubPart, managerPart)
	var problems []string
	seen := make(map[string]bool)
	var visit func(string, string, string)
	visit = func(pkg, path, ownDomain string) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		for _, dep := range imports[pkg] {
			next := path + " -> " + dep
			if slices.ContainsFunc(forbidden, func(root string) bool {
				return under(dep, root) && (ownDomain == "" || !under(dep, ownDomain))
			}) {
				problems = append(problems, next)
				continue
			}
			visit(dep, next, ownDomain)
		}
	}
	for _, root := range roots {
		visit(root, root, executionDomainRoot(root))
	}
	return problems
}

func TestExecutionDomainsDoNotImportNode(t *testing.T) {
	for _, path := range executionImportProblems(serverGoFiles(t)) {
		t.Errorf("execution domain imports a node or management package: %s; depend on contracts and inject implementations from nodecmd", path)
	}
}

// A node-home domain may import itself from an external test and its own subpackages, but the exemption stops at that
// domain: the node root, node kits and sibling execution domains stay forbidden.
func TestExecutionNodeHomeAllowsOnlyItsOwnSubtree(t *testing.T) {
	own := "internal/node/execpolicy"
	files := []goFile{
		{pkg: own, test: true, imports: []string{modulePath + own}},
		{pkg: own, imports: []string{modulePath + own + "/records"}},
	}
	if got := executionImportProblems(files); len(got) != 0 {
		t.Fatalf("own-subtree imports = %v, want none", got)
	}
	for _, dep := range []string{"internal/node", "internal/node/nodekit", "internal/node/sessionexec"} {
		got := executionImportProblems([]goFile{{pkg: own, imports: []string{modulePath + dep}}})
		want := []string{own + " -> " + dep}
		if !slices.Equal(got, want) {
			t.Errorf("forbidden import %s problems = %v, want %v", dep, got, want)
		}
	}
}

// Check signatures, aliases and literals as well as the contract fields counted
// by the wire ratchet, including in adapter subpackages.
func executionUntypedMaps(file *ast.File) []token.Pos {
	var positions []token.Pos
	for m := range ast.Preorder(file) {
		if typ, ok := m.(*ast.MapType); ok && wirecount.IsMapAny(typ) {
			positions = append(positions, typ.Pos())
		}
	}
	return positions
}

func TestExecutionDomainsKeepPayloadsTyped(t *testing.T) {
	for _, f := range serverGoFiles(t) {
		if f.test || !(executionDomain(f.pkg) || under(f.pkg, "internal/taskworkspace/local")) {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, filepath.Join(serverDir, f.pkg, f.name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, pos := range executionUntypedMaps(file) {
			t.Errorf("%s: use a typed execution payload or an existing protocol type instead of an untyped map", set.Position(pos))
		}
	}
}
