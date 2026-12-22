package archguard

import (
	"cmp"
	"fmt"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A shard build of the node root package compiles its source files, its untagged test files and the test files of one
// cluster (node_shard_test.go). A test file that names a helper only another cluster's test files declare still
// compiles in the default build, which CI runs, and fails to compile in every shard without that cluster.
// TestNodeShardRefs reads the references from the source with go/parser and no type checking, the same way
// TestAssistantShardRefs does; the parsing and reference extraction are reused from readShardRefFile, with the node
// cluster clause applied afterwards. Universal helpers live in the domain-owned testkit_shard_<domain>_test.go
// files, which every shard compiles; testkit_node_shard_test.go is only a pointer entry and holds no helpers.

const (
	nodeShardRefsDoc  = `see docs/operations/testing.md "Shard tags for the node root package's tests"`
	nodeShardRefsGood = "server/internal/node/testkit_shard_<domain>_test.go"
)

func TestNodeShardRefs(t *testing.T) {
	goodPattern := filepath.Join(serverDir, "..", "server", "internal", "node", "testkit_shard_*_test.go")
	if matches, err := filepath.Glob(goodPattern); err != nil || len(matches) == 0 {
		t.Errorf("node-shard-refs's GOOD pattern %s matches no domain testkit: point it at the real consuming domain", goodPattern)
	}
	names, err := filepath.Glob(filepath.Join("..", "node", "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no files in internal/node: %v", err)
	}
	files := map[string]string{}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(n)] = string(b)
	}
	for _, p := range nodeShardRefProblems(files) {
		t.Error(p)
	}
}

// readNodeShardRefFile parses one file with the shared reference reader and replaces its cluster with the node
// clause the file actually carries. The shared reader classifies assistant clauses only; node clauses resolve to ""
// there and are reclassified here.
func readNodeShardRefFile(fset *token.FileSet, name, src string) *shardRefFile {
	f := readShardRefFile(fset, name, src)
	if f != nil && f.test {
		f.cluster = nodeShardClusterOf(src)
	}
	return f
}

// nodeShardClusterOf is the cluster a test file's node shard clause names, alone or after `<constraint> &&`, or ""
// for a file without one. TestNodeShardTags, not this, refuses an unknown cluster or a clause with extra tags: the
// cluster such a file names is still the only shard that compiles it.
func nodeShardClusterOf(src string) string {
	build := ""
	for rest := src; rest != ""; {
		var l string
		l, rest, _ = strings.Cut(rest, "\n")
		if strings.HasPrefix(l, "package ") {
			break
		}
		if strings.HasPrefix(l, "//go:build ") {
			build = strings.TrimPrefix(l, "//go:build ")
		}
	}
	if m := nodeShardClauseRE.FindStringSubmatch(build); m != nil {
		return m[1]
	}
	if m := nodeShardCombinedRE.FindStringSubmatch(build); m != nil {
		return m[1]
	}
	return ""
}

// nodeShardRefProblems checks the root package's files, by base name: no test file references a name that only test
// files of clusters other than its own declare. A file that does not parse is skipped: the default build fails on it.
func nodeShardRefProblems(files map[string]string) []string {
	names := slices.Sorted(maps.Keys(files))
	fset := token.NewFileSet()
	read := make([]*shardRefFile, len(names))
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				read[i] = readNodeShardRefFile(fset, names[i], files[names[i]])
			}
		})
	}
	for i := range names {
		next <- i
	}
	close(next)
	wg.Wait()

	type ref struct {
		pkg, name string
		member    bool
	}
	declaredIn := map[ref][]*shardRefFile{}
	field := map[ref]bool{} // the package has an unexported struct field of that name
	for _, f := range read {
		if f == nil {
			continue
		}
		for _, n := range f.decls {
			declaredIn[ref{f.pkg, n, false}] = append(declaredIn[ref{f.pkg, n, false}], f)
		}
		for _, n := range f.members {
			declaredIn[ref{f.pkg, n, true}] = append(declaredIn[ref{f.pkg, n, true}], f)
		}
		for _, n := range f.fields {
			field[ref{f.pkg, n, true}] = true
		}
	}
	type problem struct {
		use      shardRefUse // of kind shardRefName or shardRefMember
		in       []*shardRefFile
		clusters []string // in's clusters, each once
	}
	var out []string
	for _, f := range read {
		if f == nil || !f.test {
			continue
		}
		var ps []problem
		at := map[ref]int{} // a problem's index in ps
		for _, u := range f.uses {
			if u.kind == shardRefKey {
				if token.IsExported(u.name) || field[ref{f.pkg, u.name, true}] {
					continue // it may key a struct field, of another package's struct if exported
				}
				u.kind = shardRefName
			}
			r := ref{f.pkg, u.name, u.kind == shardRefMember}
			if i, ok := at[r]; ok {
				ps[i].use.line = min(ps[i].use.line, u.line)
				continue
			}
			in := declaredIn[r]
			if len(in) == 0 || slices.ContainsFunc(in, func(d *shardRefFile) bool {
				return d.cluster == "" || d.cluster == f.cluster
			}) {
				continue
			}
			p := problem{use: u, in: in}
			for _, d := range in {
				if !slices.Contains(p.clusters, d.cluster) {
					p.clusters = append(p.clusters, d.cluster)
				}
			}
			at[r] = len(ps)
			ps = append(ps, p)
		}
		// Tagging the file for a cluster fixes its every problem only when each name is declared in that cluster.
		var every []string
		for i, p := range ps {
			if i == 0 {
				every = p.clusters
				continue
			}
			every = slices.DeleteFunc(slices.Clone(every), func(c string) bool { return !slices.Contains(p.clusters, c) })
		}
		retag := ""
		if f.cluster == "" && len(every) == 1 && !strings.HasPrefix(f.name, "testkit_") {
			retag = every[0]
		}
		slices.SortFunc(ps, func(a, b problem) int {
			return cmp.Or(a.use.line-b.use.line, strings.Compare(a.use.name, b.use.name), int(a.use.kind-b.use.kind))
		})
		for _, p := range ps {
			out = append(out, nodeShardRefMessage(f, p.use, p.in, p.clusters, retag))
		}
	}
	return out
}

// nodeShardRefMessage reports one problem of f. retag is the cluster that every problem of f is declared in, when f is
// untagged and may be that cluster's test, else "".
func nodeShardRefMessage(f *shardRefFile, u shardRefUse, in []*shardRefFile, clusters []string, retag string) string {
	where := make([]string, len(in))
	for i, d := range in {
		where[i] = d.name
	}
	what, decl := u.name, u.name
	if u.kind == shardRefMember {
		what, decl = "."+u.name+", a field or method", "the field or method "+u.name
	}
	broken := "every shard but " + strings.Join(clusters, ", ")
	if f.cluster != "" {
		broken = "the " + f.cluster + " shard"
	}
	fix := "move " + decl + " into the untagged testkit_shard_<domain>_test.go owned by its real consuming domain " +
		"(or a //persona:layer testkit subpackage for a secondary domain); do not add cross-domain tools to one giant fixture file"
	if retag != "" {
		fix += ", or tag " + f.name + " `//go:build !node_shard || node_" + retag + "` if it is a " + retag + " test"
	}
	return fmt.Sprintf("RULE node-shard-refs internal/node/%s:%d uses %s, declared only in %s test files (%s). "+
		"WHY a shard build compiles the source files, the untagged test files and its own cluster's test files, so %s "+
		"fails to compile %s. FIX %s. GOOD %s. %s", f.name, u.line, what, strings.Join(clusters, ", "),
		strings.Join(where, ", "), broken, f.name, fix, nodeShardRefsGood, nodeShardRefsDoc)
}

func TestNodeShardRefsPlanted(t *testing.T) {
	const cursor = "//go:build !node_shard || node_cursoracp\n\npackage node\n"
	const bridge = "//go:build !node_shard || node_t3codebridge\n\npackage node\n"
	files := map[string]string{
		"service.go": "package node\n\ntype Service struct{ store int }\n\nfunc (s *Service) reload() {}\n\n" +
			"func sourceHelper() {}\n",
		"fake_test.go": "package node\n\ntype memStore struct{}\n\nfunc newMemStore() *memStore { return nil }\n",
		"cursor_store_test.go": cursor + `
type cursorEnv struct{ seeded bool }

var cursorFixture = 1

const cursorKind = "cursor"

func newCursorEnv() *cursorEnv { return &cursorEnv{seeded: true} }

func (s *Service) seedCursor() {}

func (e *cursorEnv) close() {}
`,
		// an untagged file that uses a cursor-only helper: the default build sees it, the empty shard does not
		"cursor_route_test.go": `package node

func TestCursorRoute(t *testing.T) {
	env := newCursorEnv()
	_ = cursorFixture
	_ = cursorKind
	s := &Service{store: 1}
	s.seedCursor()
	s.reload()
	env.close()
	_ = sourceHelper()
	_ = newMemStore()
}
`,
		// a tagged t3 file reaching into cursor-only declarations: it breaks the t3 shard
		"bridge_run_test.go": bridge + `
func TestBridgeRun(t *testing.T) {
	_ = newCursorEnv()
	_ = cursorFixture
}
`,
		"bridge_helpers_test.go": bridge + "\nfunc bridgeHelper() string { return \"\" }\n",
		// an untagged file using helpers of both clusters: tagging it for either leaves the other's use broken
		"cross_golden_test.go": "package node\n\nfunc TestCrossGolden(t *testing.T) { _ = newCursorEnv(); _ = bridgeHelper() }\n",
		// the shared domain testkit is untagged and every shard compiles it; it must stay self-contained
		"testkit_shard_misc_test.go": "package node\n\nfunc sharedNodeHelper() int { return 7 }\n",
		"uses_testkit_test.go":       "package node\n\nfunc TestUsesTestkit(t *testing.T) { _ = sharedNodeHelper() }\n",
	}
	got := nodeShardRefProblems(files)
	want := []struct {
		at, cluster, broken string
		retag               bool
	}{
		{"cursor_route_test.go:4 uses newCursorEnv, declared only in cursoracp test files (cursor_store_test.go)", "cursoracp", "every shard but cursoracp", true},
		{"cursor_route_test.go:5 uses cursorFixture, declared only in cursoracp test files (cursor_store_test.go)", "cursoracp", "every shard but cursoracp", true},
		{"cursor_route_test.go:6 uses cursorKind, declared only in cursoracp test files (cursor_store_test.go)", "cursoracp", "every shard but cursoracp", true},
		{"cursor_route_test.go:8 uses .seedCursor, a field or method, declared only in cursoracp test files (cursor_store_test.go)", "cursoracp", "every shard but cursoracp", true},
		{"cursor_route_test.go:10 uses .close, a field or method, declared only in cursoracp test files (cursor_store_test.go)", "cursoracp", "every shard but cursoracp", true},
		{"bridge_run_test.go:6 uses newCursorEnv, declared only in cursoracp test files (cursor_store_test.go)", "cursoracp", "the t3codebridge shard", false},
		{"bridge_run_test.go:7 uses cursorFixture, declared only in cursoracp test files (cursor_store_test.go)", "cursoracp", "the t3codebridge shard", false},
		{"cross_golden_test.go:3 uses bridgeHelper, declared only in t3codebridge test files (bridge_helpers_test.go)", "t3codebridge", "every shard but t3codebridge", false},
		{"cross_golden_test.go:3 uses newCursorEnv, declared only in cursoracp test files (cursor_store_test.go)", "cursoracp", "every shard but cursoracp", false},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for _, w := range want {
		i := slices.IndexFunc(got, func(g string) bool {
			return strings.HasPrefix(g, "RULE node-shard-refs internal/node/"+w.at+". WHY ")
		})
		if i < 0 {
			t.Errorf("missing problem %q in:\n%s", w.at, strings.Join(got, "\n"))
			continue
		}
		g, file := got[i], w.at[:strings.Index(w.at, ":")]
		if !strings.Contains(g, " so "+w.broken+" fails to compile "+file+". FIX move ") ||
			!strings.Contains(g, " into the untagged testkit_shard_<domain>_test.go owned by its real consuming domain ") ||
			!strings.Contains(g, "do not add cross-domain tools to one giant fixture file") ||
			strings.Contains(g, ", or tag ") != w.retag ||
			w.retag && !strings.Contains(g, ", or tag "+file+" `//go:build !node_shard || node_"+w.cluster+
				"` if it is a "+w.cluster+" test. ") ||
			!strings.HasSuffix(g, ". GOOD "+nodeShardRefsGood+". "+nodeShardRefsDoc) {
			t.Errorf("message without its WHY, FIX, GOOD and doc: %s", g)
		}
	}
}
