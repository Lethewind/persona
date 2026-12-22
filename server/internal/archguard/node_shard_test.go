package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The node root package's cursoracp, t3codebridge (W10-1e0 pilot), agy, claude, larkgate, host (W10-1e1),
// runtime, extgate (W10-1e2) and assistant (W10-1e3) test clusters carry opt-in shard tags while the package is
// being split (Refs #33387), mirroring the assistant shards (#22546, #22704) and docs/operations/testing.md
// "Shard tags for the node root package's tests": a test file of one cluster starts with
// `//go:build !node_shard || node_<cluster>`, so a default build compiles every file and
// `-tags node_shard,node_<cluster>` compiles the untagged files and that cluster's tests only. Helpers that tests
// outside a cluster also use live in the untagged testkit_shard_<domain>_test.go owned by their real consuming
// domain (or a //persona:layer testkit subpackage for a secondary domain), which every shard compiles and which
// holds no Test, Benchmark, Fuzz or Example function. testkit_node_shard_test.go is only a pointer entry and holds
// no helpers. Drop a cluster here only together with its tags.
var nodeShardClusters = []string{
	"cursoracp", "t3codebridge", // W10-1e0 pilot
	"agy", "claude", "larkgate", "host", // W10-1e1 re-integrated C-class clusters
	"runtime", "extgate", // W10-1e2 re-integrated C-class clusters
	"assistant",           // W10-1e3 assistant*/guest* cluster
	"session", "launcher", // W10-1e4 session*/sessions*/task*/inbox* and launcher*/launchers*/usagewindows*/engine* clusters
	"codex", // W10-1e5 codex* cluster
}

var (
	nodeShardTagRE      = regexp.MustCompile(`\bnode_[A-Za-z0-9_]+\b`)
	nodeShardClauseRE   = regexp.MustCompile(`^!node_shard \|\| node_([a-z0-9_]+)$`)
	nodeShardCombinedRE = regexp.MustCompile(`^.+ && \(!node_shard \|\| node_([a-z0-9_]+)\)$`)
	// nodeTestRunRE captures the re-exec child entry named by a `-test.run=` literal, the dynamic reference the
	// symbol-level node-shard-refs guard cannot see. It intentionally covers only the real `^TestName` / `TestName`
	// shape; quoted-shell and alternation spellings are not used for shard-hidden entries.
	nodeTestRunRE = regexp.MustCompile(`-test\.run=\^?(Test[A-Za-z0-9_]+)`)
)

func TestNodeShardTags(t *testing.T) {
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
	for _, p := range nodeShardProblems(files) {
		t.Error(p)
	}
}

// nodeShardProblems checks the root package's files, by base name: shard tags only on test files, only the known
// clusters, only in the `!node_shard || node_<cluster>` clause (alone or after another constraint), the shared
// testkit file untagged and free of test functions, and no exported method in a tagged file on a type that file's
// cluster does not declare.
func nodeShardProblems(files map[string]string) []string {
	var out []string
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	fset := token.NewFileSet()
	clusterOf := map[string]string{}      // tagged test file -> its shard cluster
	shardTagged := map[string]bool{}      // every file carrying a node_shard clause, even a malformed one
	parsed := map[string]*ast.File{}      // every file that parses
	typeClusters := map[string][]string{} // type name -> cluster of each file declaring it ("" untagged or source)
	for _, name := range names {
		src := files[name]
		isTest := strings.HasSuffix(name, "_test.go")
		build := ""
		for _, l := range strings.Split(src, "\n") {
			if strings.HasPrefix(l, "package ") {
				break
			}
			if strings.HasPrefix(l, "//go:build ") {
				build = strings.TrimPrefix(l, "//go:build ")
			}
		}
		if tags := nodeShardTagRE.FindAllString(build, -1); len(tags) > 0 {
			shardTagged[name] = true
			cluster := ""
			if m := nodeShardClauseRE.FindStringSubmatch(build); m != nil {
				cluster = m[1]
			} else if m := nodeShardCombinedRE.FindStringSubmatch(build); m != nil {
				cluster = m[1]
			}
			switch {
			case !isTest:
				out = append(out, "internal/node/"+name+": shard tags are for test files only")
			case cluster == "" || len(tags) != 2:
				out = append(out, "internal/node/"+name+": the shard constraint must be `!node_shard || node_<cluster>`, "+
					"alone or as `<constraint> && (!node_shard || node_<cluster>)`, not "+build)
			case !slices.Contains(nodeShardClusters, cluster):
				out = append(out, "internal/node/"+name+": unknown shard cluster "+cluster+" (known: "+
					strings.Join(nodeShardClusters, ", ")+")")
			default:
				clusterOf[name] = cluster
			}
			if strings.HasPrefix(name, "testkit_") {
				out = append(out, "internal/node/"+name+": a node testkit file carries no shard tag; every shard compiles it")
			}
		}
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			if isTest && strings.HasPrefix(name, "testkit_") {
				out = append(out, "internal/node/"+name+": "+err.Error())
			}
			continue
		}
		parsed[name] = f
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.TYPE {
				for _, sp := range g.Specs {
					tn := sp.(*ast.TypeSpec).Name.Name
					typeClusters[tn] = append(typeClusters[tn], clusterOf[name])
				}
			}
		}
		// Process-wide entrypoints and global defaults must be linked into every shard binary. A TestMain or init in a
		// cluster-tagged file is absent from every other shard, so those shards skip HOME isolation, child-mode
		// dispatch and the safe default hooks (the W10-1e1 process-hook P1). TestMain belongs in a shard-untagged
		// harness file (it cannot move to testkit: TestMain matches the test-function rule and would end the testkit
		// size exemption); small init stubs move into their consuming domain's untagged
		// testkit_shard_<domain>_test.go (or a secondary domain's testkit subpackage), which every shard compiles.
		if shardTagged[name] {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Recv != nil {
					continue
				}
				switch fd.Name.Name {
				case "TestMain":
					out = append(out, "internal/node/"+name+": func TestMain is process-wide and must live in a shard-untagged file; "+
						"its node_<cluster> clause omits it from every other shard binary, so those shards skip HOME isolation and child-mode dispatch. "+
						"Remove the shard clause to make the harness file universal (do not move TestMain into testkit, which must stay helper-only)")
				case "init":
					out = append(out, "internal/node/"+name+": func init is process-wide; move the hook into the untagged "+
						"testkit_shard_<domain>_test.go owned by its real consuming domain (or a //persona:layer testkit "+
						"subpackage for a secondary domain), or make this file universal. A cluster-tagged init is absent "+
						"from every other shard, so its global default is missing there")
				}
			}
		}
		if !isTest || !strings.HasPrefix(name, "testkit_") {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && testFuncNameRE.MatchString(fd.Name.Name) {
				out = append(out, "internal/node/"+name+": "+fd.Name.Name+" in a testkit file; testkit files hold helpers only, "+
					"put the test in a test file of its cluster")
			}
		}
	}
	// An exported method changes its type's method set, which the code reads at run time. Declared in a tagged file on
	// a type every shard compiles (a source type, an untagged file's type, another cluster's type), it is missing from
	// the other shards, which then compile and take another branch.
	for _, name := range names {
		cluster, f := clusterOf[name], parsed[name]
		if cluster == "" || f == nil {
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) == 0 || !fd.Name.IsExported() {
				continue
			}
			recv := receiverTypeName(fd.Recv.List[0].Type)
			if recv == "" || slices.Contains(typeClusters[recv], cluster) {
				continue
			}
			out = append(out, "internal/node/"+name+": exported method "+recv+"."+fd.Name.Name+" on a type no "+cluster+
				" test file declares: other shards compile "+recv+" without it and a run-time type assertion takes another "+
				"branch there; move the method into the untagged testkit_shard_<domain>_test.go owned by its real consuming "+
				"domain (or a //persona:layer testkit subpackage for a secondary domain); do not add cross-domain tools "+
				"to one giant fixture file")
		}
	}
	// A re-exec harness launches the current test binary with `-test.run=^TestFoo$` so TestFoo runs as a fake child
	// process. That name is a string literal, invisible to the symbol-reference guard. The child entry must be linked
	// into every shard binary that can launch it: an untagged caller is compiled into every shard, and a caller in
	// another cluster only has that cluster's files plus the universal ones. If TestFoo is declared in a shard-tagged
	// file the caller's binary omits it, so the re-exec parent fails or times out (the #36390 P2). The fix is to make
	// the entry's file universal or move the entry to an untagged file; platform constraints are orthogonal and kept.
	testDeclCluster := map[string]string{}
	testDeclFile := map[string]string{}
	for _, name := range names {
		f := parsed[name]
		if f == nil {
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") {
				continue
			}
			testDeclCluster[fd.Name.Name] = clusterOf[name]
			testDeclFile[fd.Name.Name] = name
		}
	}
	for _, name := range names {
		f := parsed[name]
		if f == nil {
			continue
		}
		callerCluster := clusterOf[name]
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			for _, m := range nodeTestRunRE.FindAllStringSubmatch(lit.Value, -1) {
				target := m[1]
				declCluster, known := testDeclCluster[target]
				if !known || declCluster == "" || declCluster == callerCluster {
					continue // universal entry, or the same shard; a target outside this package is not our concern
				}
				callerWhere := "untagged and compiled into every shard"
				if callerCluster != "" {
					callerWhere = "tagged node_" + callerCluster + " and compiled only in that shard"
				}
				out = append(out, fmt.Sprintf(
					"internal/node/%s: -test.run re-exec launches %s, declared in %s in the node_%s shard, but this file "+
						"is %s; the caller's shard binary omits %s, so the re-exec parent fails or times out. Make %s universal "+
						"(remove its node_shard clause and keep any platform constraint) or move %s into an untagged file; a "+
						"-test.run= child entry must compile into every shard that can launch it. See docs/operations/testing.md "+
						"\"Re-exec -test.run child helpers\" (Refs #33387)",
					name, target, testDeclFile[target], declCluster, callerWhere, target,
					testDeclFile[target], target))
			}
			return true
		})
	}
	return out
}

func TestNodeShardTagsPlanted(t *testing.T) {
	const cursor = "//go:build !node_shard || node_cursoracp\n\npackage node\n"
	const t3 = "//go:build !node_shard || node_t3codebridge\n\npackage node\n"
	files := map[string]string{
		"cursoracp_test.go":          cursor + "\nfunc TestCursor(t *testing.T) {}\n",
		"image_test.go":              "//go:build eval && (!node_shard || node_t3codebridge)\n\npackage node\n",
		"untagged_test.go":           "package node\n",
		"testkit_helpers_test.go":    "package node\n\nfunc newThing() {}\n\nfunc (x thing) TestLike() {}\n",
		"service.go":                 "//go:build !node_shard || node_cursoracp\n\npackage node\n",
		"weather_test.go":            "//go:build !node_shard || node_weather\n\npackage node\n",
		"backwards_test.go":          "//go:build node_cursoracp || !node_shard\n\npackage node\n",
		"two_test.go":                "//go:build !node_shard || node_cursoracp || node_t3codebridge\n\npackage node\n",
		"testkit_shard_misc_test.go": cursor,
		"testkit_withtest_test.go":   "package node\n\nfunc TestHidden(t *testing.T) {}\n\nfunc BenchmarkHidden(b *testing.B) {}\n",
		"fake_test.go":               "package node\n\ntype memStore struct{}\n",
		"cursor_env_test.go":         cursor + "\ntype cursorEnv struct{}\n\nfunc (e *cursorEnv) Open() {}\n",
		"t3_store_test.go": t3 + "\ntype crossEnv[T any] struct{}\n\nfunc (e *crossEnv[T]) Seed() {}\n\n" +
			"func (m *memStore) helper() {}\n\nfunc (m *memStore) PlacementAudit() {}\n",
		"cursor_routes_test.go": "//go:build unix && (!node_shard || node_cursoracp)\n\npackage node\n\n" +
			"func (e *crossEnv[T]) Ring() {}\n\nfunc (s *Service) Answer() {}\n",
		// Process-wide hooks in a tagged file are the W10-1e1 P1: both must be reported.
		"hook_main_test.go": cursor + "\nfunc TestMain(m *testing.M) {}\n",
		"hook_init_test.go": t3 + "\nfunc init() {}\n",
		// The same hooks in an untagged universal file are correct and must not be reported.
		"universal_hooks_test.go": "package node\n\nfunc TestMain(m *testing.M) {}\n\nfunc init() {}\n",
		// A testkit (every shard compiles it) re-execs a helper hidden in the cursoracp shard: the -test.run=
		// string is invisible to the symbol-refs guard but must be reported here.
		"testkit_reexec_planted_test.go": "package node\n\n" +
			"func plantedUseShardHelper() {\n\t_ = \"-test.run=^TestPlantedShardHelper$\"\n}\n",
		"reexec_shard_helper_test.go": cursor + "\nfunc TestPlantedShardHelper(t *testing.T) {}\n",
		// The same re-exec from an untagged caller into an untagged helper is the correct universal shape.
		"reexec_universal_caller_test.go": "package node\n\n" +
			"func TestReexecUniversalCaller(t *testing.T) {\n\t_ = \"-test.run=^TestPlantedUniversalHelper$\"\n}\n",
		"reexec_universal_helper_test.go": "package node\n\nfunc TestPlantedUniversalHelper(t *testing.T) {}\n",
	}
	got := nodeShardProblems(files)
	want := []string{
		"backwards_test.go: the shard constraint must be",
		"cursor_routes_test.go: exported method Service.Answer on a type no cursoracp test file declares",
		"cursor_routes_test.go: exported method crossEnv.Ring on a type no cursoracp test file declares",
		"hook_init_test.go: func init is process-wide",
		"hook_main_test.go: func TestMain is process-wide",
		"service.go: shard tags are for test files only",
		"testkit_shard_misc_test.go: a node testkit file carries no shard tag",
		"testkit_withtest_test.go: TestHidden in a testkit file",
		"testkit_withtest_test.go: BenchmarkHidden in a testkit file",
		"t3_store_test.go: exported method memStore.PlacementAudit on a type no t3codebridge test file declares",
		"testkit_reexec_planted_test.go: -test.run re-exec launches TestPlantedShardHelper",
		"two_test.go: the shard constraint must be",
		"weather_test.go: unknown shard cluster weather",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, "internal/node/"+w) }) {
			t.Errorf("missing problem %q in:\n%s", w, strings.Join(got, "\n"))
		}
	}
	// The process-hook and exported-method diagnostics must name the current home for shared fixtures, not the
	// retired monolithic testkit file.
	for _, g := range got {
		var wantGuidance string
		switch {
		case strings.HasPrefix(g, "internal/node/hook_init_test.go:"):
			wantGuidance = "func init is process-wide; move the hook into the untagged testkit_shard_<domain>_test.go " +
				"owned by its real consuming domain (or a //persona:layer testkit subpackage for a secondary domain)"
		case strings.Contains(g, "memStore.PlacementAudit"):
			wantGuidance = "move the method into the untagged testkit_shard_<domain>_test.go owned by its real consuming " +
				"domain (or a //persona:layer testkit subpackage for a secondary domain)"
		default:
			continue
		}
		if !strings.Contains(g, wantGuidance) || strings.Contains(g, "testkit_node_shard_test.go") {
			t.Errorf("diagnostic must point at the consuming domain's testkit: %s", g)
		}
	}
	// The green planted case: an untagged caller re-executing an untagged helper is universal and must be allowed.
	for _, g := range got {
		if strings.Contains(g, "TestPlantedUniversalHelper") || strings.Contains(g, "reexec_universal") {
			t.Errorf("universal re-exec helper must be allowed, got problem:\n%s", g)
		}
	}
}

// TestNodeShardReexecRunPlanted exercises the -test.run= guard as two explicit cases: a testkit/untagged caller that
// re-execs a shard-tagged child entry is red, while the same reference to an untagged universal entry is green.
func TestNodeShardReexecRunPlanted(t *testing.T) {
	const cursor = "//go:build !node_shard || node_cursoracp\n\npackage node\n"
	red := map[string]string{
		"testkit_launcher_test.go": "package node\n\nfunc launch() {\n\t_ = \"-test.run=^TestHiddenChild$\"\n}\n",
		"hidden_child_test.go":     cursor + "\nfunc TestHiddenChild(t *testing.T) {}\n",
	}
	if got := nodeShardProblems(red); !slices.ContainsFunc(got, func(g string) bool {
		return strings.HasPrefix(g, "internal/node/testkit_launcher_test.go: -test.run re-exec launches TestHiddenChild")
	}) {
		t.Fatalf("expected cross-shard -test.run problem, got:\n%s", strings.Join(got, "\n"))
	}
	green := map[string]string{
		"launcher_test.go": "package node\n\nfunc TestLaunch(t *testing.T) {\n\t_ = \"-test.run=^TestUniversalChild$\"\n}\n",
		"child_test.go":    "package node\n\nfunc TestUniversalChild(t *testing.T) {}\n",
	}
	if got := nodeShardProblems(green); len(got) != 0 {
		t.Fatalf("expected no problems for universal -test.run helper, got:\n%s", strings.Join(got, "\n"))
	}
}
