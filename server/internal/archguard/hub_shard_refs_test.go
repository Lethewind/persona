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

// A shard build of the hub root package compiles its source files, its untagged test files and the test files of one
// cluster (hub_shard_test.go). A test file that names a helper only another cluster's test files declare still
// compiles in the default build, which CI runs, and fails to compile in every shard without that cluster.
// TestHubShardRefs reads the references from the source with go/parser and no type checking, the same way
// TestAssistantShardRefs does; the parsing and reference extraction are reused from readShardRefFile, with the hub
// cluster clause applied afterwards. The hub pilot shares one untagged helper file, hub_shard_helpers_test.go, which
// every shard compiles.

const (
	hubShardRefsDoc  = `see docs/operations/testing.md "Shard tags for the hub root package's tests"`
	hubShardRefsGood = "server/internal/hub/hub_shard_helpers_test.go"
)

func TestHubShardRefs(t *testing.T) {
	if _, err := os.Stat(filepath.Join(serverDir, "..", filepath.FromSlash(hubShardRefsGood))); err != nil {
		t.Errorf("hub-shard-refs's GOOD path %s does not exist: point it at the shared hub testkit", hubShardRefsGood)
	}
	names, err := filepath.Glob(filepath.Join("..", "hub", "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no files in internal/hub: %v", err)
	}
	files := map[string]string{}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(n)] = string(b)
	}
	for _, p := range hubShardRefProblems(files) {
		t.Error(p)
	}
}

// readHubShardRefFile parses one file with the shared reference reader and replaces its cluster with the hub
// clause the file actually carries. The shared reader classifies assistant clauses only; hub clauses resolve to ""
// there and are reclassified here.
func readHubShardRefFile(fset *token.FileSet, name, src string) *shardRefFile {
	f := readShardRefFile(fset, name, src)
	if f != nil && f.test {
		f.cluster = hubShardClusterOf(src)
	}
	return f
}

// hubShardClusterOf is the cluster a test file's hub shard clause names, alone or after `<constraint> &&`, or ""
// for a file without one. TestHubShardTags, not this, refuses an unknown cluster or a clause with extra tags: the
// cluster such a file names is still the only shard that compiles it.
func hubShardClusterOf(src string) string {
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
	if m := hubShardClauseRE.FindStringSubmatch(build); m != nil {
		return m[1]
	}
	if m := hubShardCombinedRE.FindStringSubmatch(build); m != nil {
		return m[1]
	}
	return ""
}

// hubShardRefProblems checks the root package's files, by base name: no test file references a name that only test
// files of clusters other than its own declare. A file that does not parse is skipped: the default build fails on it.
func hubShardRefProblems(files map[string]string) []string {
	names := slices.Sorted(maps.Keys(files))
	fset := token.NewFileSet()
	read := make([]*shardRefFile, len(names))
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				read[i] = readHubShardRefFile(fset, names[i], files[names[i]])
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
		if f.cluster == "" && len(every) == 1 && !isHubSharedHelperFile(f.name) {
			retag = every[0]
		}
		slices.SortFunc(ps, func(a, b problem) int {
			return cmp.Or(a.use.line-b.use.line, strings.Compare(a.use.name, b.use.name), int(a.use.kind-b.use.kind))
		})
		for _, p := range ps {
			out = append(out, hubShardRefMessage(f, p.use, p.in, p.clusters, retag))
		}
	}
	return out
}

// hubShardRefMessage reports one problem of f. retag is the cluster that every problem of f is declared in, when f is
// untagged and may be that cluster's test, else "".
func hubShardRefMessage(f *shardRefFile, u shardRefUse, in []*shardRefFile, clusters []string, retag string) string {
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
	fix := "move " + decl + " into hub_shard_helpers_test.go, which every shard compiles"
	if retag != "" {
		fix += ", or tag " + f.name + " `//go:build !hub_shard || hub_" + retag + "` if it is a " + retag + " test"
	}
	return fmt.Sprintf("RULE hub-shard-refs internal/hub/%s:%d uses %s, declared only in %s test files (%s). "+
		"WHY a shard build compiles the source files, the untagged test files and its own cluster's test files, so %s "+
		"fails to compile %s. FIX %s. GOOD %s. %s", f.name, u.line, what, strings.Join(clusters, ", "),
		strings.Join(where, ", "), broken, f.name, fix, hubShardRefsGood, hubShardRefsDoc)
}

func TestHubShardRefsPlanted(t *testing.T) {
	const push = "//go:build !hub_shard || hub_push\n\npackage hub\n"
	const update = "//go:build !hub_shard || hub_update\n\npackage hub\n"
	files := map[string]string{
		"service.go": "package hub\n\ntype Service struct{ store int }\n\nfunc (s *Service) reload() {}\n\n" +
			"func sourceHelper() {}\n",
		"fake_test.go": "package hub\n\ntype memStore struct{}\n\nfunc newMemStore() *memStore { return nil }\n",
		"push_store_test.go": push + `
type pushEnv struct{ seeded bool }

var pushFixture = 1

const pushKind = "push"

func newPushEnv() *pushEnv { return &pushEnv{seeded: true} }

func (s *Service) seedPush() {}

func (e *pushEnv) close() {}
`,
		// an untagged file that uses a push-only helper: the default build sees it, the empty shard does not
		"push_route_test.go": `package hub

func TestPushRoute(t *testing.T) {
	env := newPushEnv()
	_ = pushFixture
	_ = pushKind
	s := &Service{store: 1}
	s.seedPush()
	s.reload()
	env.close()
	_ = sourceHelper()
	_ = newMemStore()
}
`,
		// a tagged update file reaching into push-only declarations: it breaks the update shard
		"update_run_test.go": update + `
func TestUpdateRun(t *testing.T) {
	_ = newPushEnv()
	_ = pushFixture
}
`,
		"update_helpers_test.go": update + "\nfunc updateHelper() string { return \"\" }\n",
		// an untagged file using helpers of both clusters: tagging it for either leaves the other's use broken
		"cross_golden_test.go": "package hub\n\nfunc TestCrossGolden(t *testing.T) { _ = newPushEnv(); _ = updateHelper() }\n",
		// the shared testkit is untagged and every shard compiles it; it must stay self-contained
		"hub_shard_helpers_test.go": "package hub\n\nfunc sharedHubHelper() int { return 7 }\n",
		"uses_testkit_test.go":      "package hub\n\nfunc TestUsesTestkit(t *testing.T) { _ = sharedHubHelper() }\n",
	}
	got := hubShardRefProblems(files)
	want := []struct {
		at, cluster, broken string
		retag               bool
	}{
		{"push_route_test.go:4 uses newPushEnv, declared only in push test files (push_store_test.go)", "push", "every shard but push", true},
		{"push_route_test.go:5 uses pushFixture, declared only in push test files (push_store_test.go)", "push", "every shard but push", true},
		{"push_route_test.go:6 uses pushKind, declared only in push test files (push_store_test.go)", "push", "every shard but push", true},
		{"push_route_test.go:8 uses .seedPush, a field or method, declared only in push test files (push_store_test.go)", "push", "every shard but push", true},
		{"push_route_test.go:10 uses .close, a field or method, declared only in push test files (push_store_test.go)", "push", "every shard but push", true},
		{"update_run_test.go:6 uses newPushEnv, declared only in push test files (push_store_test.go)", "push", "the update shard", false},
		{"update_run_test.go:7 uses pushFixture, declared only in push test files (push_store_test.go)", "push", "the update shard", false},
		{"cross_golden_test.go:3 uses updateHelper, declared only in update test files (update_helpers_test.go)", "update", "every shard but update", false},
		{"cross_golden_test.go:3 uses newPushEnv, declared only in push test files (push_store_test.go)", "push", "every shard but push", false},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for _, w := range want {
		i := slices.IndexFunc(got, func(g string) bool {
			return strings.HasPrefix(g, "RULE hub-shard-refs internal/hub/"+w.at+". WHY ")
		})
		if i < 0 {
			t.Errorf("missing problem %q in:\n%s", w.at, strings.Join(got, "\n"))
			continue
		}
		g, file := got[i], w.at[:strings.Index(w.at, ":")]
		if !strings.Contains(g, " so "+w.broken+" fails to compile "+file+". FIX move ") ||
			!strings.Contains(g, " into hub_shard_helpers_test.go, which every shard compiles") ||
			strings.Contains(g, ", or tag ") != w.retag ||
			w.retag && !strings.Contains(g, ", or tag "+file+" `//go:build !hub_shard || hub_"+w.cluster+
				"` if it is a "+w.cluster+" test. ") ||
			!strings.HasSuffix(g, ". GOOD "+hubShardRefsGood+". "+hubShardRefsDoc) {
			t.Errorf("message without its WHY, FIX, GOOD and doc: %s", g)
		}
	}
}
