package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var rootSizeKeys = []string{"src_files", "test_files", "src_lines", "test_lines", "testkit_lines"}

// rootSizeIntroducedKeys are metrics added after the original ratchet landed. The merge-base baseline does not
// carry them, so the first change registers the current count; from the next change onward they are governed by
// the same no-rise and base-count rules as every other key.
var rootSizeIntroducedKeys = []string{"testkit_lines"}

// parseRootSizeBaseBaseline parses the merge-base baseline without requiring metrics that did not exist there.
// An introduced key present in the base is validated and governed normally; one absent from the old file is
// skipped only for this base comparison, while the head baseline still requires every rootSizeKeys entry.
func parseRootSizeBaseBaseline(name, text string) (map[string]int, []string) {
	keys := slices.DeleteFunc(slices.Clone(rootSizeKeys), func(key string) bool {
		if !slices.Contains(rootSizeIntroducedKeys, key) {
			return false
		}
		for _, line := range strings.Split(text, "\n") {
			// parseRootBaseline strips comments with listLine; do the same here or an inline # note
			// makes a present introduced key look absent and parseRootBaseline rejects it as unknown.
			fields := strings.Fields(listLine(line))
			if len(fields) == 2 && fields[0] == key {
				return false
			}
		}
		return true
	})
	return parseRootBaseline(name, text, keys)
}

func rootSizeProblems(counts, limits, baseCounts, baseLimits map[string]int) []string {
	var problems []string
	for _, key := range rootSizeKeys {
		limit := limits[key]
		baseLimit, governedAtBase := baseLimits[key]
		if baseLimits != nil && governedAtBase && limit > baseLimit {
			problems = append(problems, fmt.Sprintf("%s baseline rose from %d to %d", key, baseLimit, limit))
		}
		if baseCounts != nil && (baseLimits == nil || governedAtBase) {
			limit = min(limit, baseCounts[key])
		}
		if counts[key] > limit {
			problems = append(problems, fmt.Sprintf("%s is %d, above its limit %d", key, counts[key], limit))
		}
	}
	return problems
}

// countRootSizeFiles counts the hub/node root package for TestRootPackageSizeOnlyShrinks.
// It is countRootFiles with the two shard-rollout exemptions (#33387, W10-1e0), applied to
// the head tree and, through rootFilesAt, to the merge-base tree with the same rule:
//
//   - a leading //go:build constraint and the blank separator gofmt requires after it are
//     build scaffolding rather than source or test lines, so tagging a file into a shard adds
//     no counted line;
//   - a testkit_*_test.go file that declares no top-level Test/Benchmark/Fuzz/Example
//     function holds shared helpers every shard compiles (the testkit rule enforced by
//     TestAssistantShardTags for the assistant root), so it is counted in neither the historical
//     file nor line totals. Its raw size is tracked independently as testkit_lines, which keeps
//     helper-only fixtures under a separate only-shrinks budget instead of letting the exemption
//     hide unbounded growth. A testkit file that does declare a test function is still counted.
//
// Every other line keeps countGoSourceLines' raw newline rule, comments included. testkit_lines also
// uses that raw rule, build header included, because it measures the helper file's total bulk.
func countRootSizeFiles(files map[string][]byte) (map[string]int, map[string][]string) {
	counts := map[string]int{}
	names := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		src := files[name]
		isTest := strings.HasSuffix(name, "_test.go")
		if isTest && isRootSizeTestkitHelper(name, src) {
			counts["testkit_lines"] += countGoSourceLines(src)
			continue
		}
		kind := "src"
		if isTest {
			kind = "test"
		}
		lines := countGoSourceLines(src) - rootSizeLeadingBuildHeaderLines(src)
		counts[kind+"_files"]++
		counts[kind+"_lines"] += lines
		names[kind+"_files"] = append(names[kind+"_files"], name)
	}
	return counts, names
}

// rootSizeLeadingBuildHeaderLines reports how many leading lines are a top //go:build
// constraint plus the single blank line gofmt inserts between it and the package clause.
// It is zero when the file does not open with a //go:build line.
func rootSizeLeadingBuildHeaderLines(src []byte) int {
	first, rest, ok := strings.Cut(string(src), "\n")
	if !ok || !strings.HasPrefix(first, "//go:build ") {
		return 0
	}
	n := 1
	if strings.HasPrefix(rest, "\n") {
		n++ // the blank separator line
	}
	return n
}

// isRootSizeTestkitHelper reports whether name is a testkit_*_test.go file containing only
// helpers (no top-level Test/Benchmark/Fuzz/Example function). An unparsable file is not
// exempt: the default build fails on it and the ratchet must keep counting it.
func isRootSizeTestkitHelper(name string, src []byte) bool {
	if !strings.HasPrefix(name, "testkit_") || !strings.HasSuffix(name, "_test.go") {
		return false
	}
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil {
			continue
		}
		if testFuncNameRE.MatchString(fd.Name.Name) {
			return false
		}
	}
	return true
}

func TestRootPackageSizeOnlyShrinks(t *testing.T) {
	mergeBase := domainMergeBase(t)
	for _, pkg := range []string{"hub", "node"} {
		t.Run(pkg, func(t *testing.T) {
			name := pkg + "_root.txt"
			parse := func(text string) map[string]int {
				t.Helper()
				limits, problems := parseRootBaseline(name, text, rootSizeKeys)
				if len(problems) != 0 {
					t.Fatal(strings.Join(problems, "; "))
				}
				return limits
			}
			text := readTestdata(t, name)
			limits := parse(text)
			files := readRootGoFiles(t, filepath.Join(serverDir, "internal", pkg))
			counts, _ := countRootSizeFiles(files)
			if counts["src_files"] == 0 {
				t.Fatalf("no Go source files in internal/%s", pkg)
			}
			t.Logf("internal/%s: %v", pkg, counts)
			var baseCounts, baseLimits map[string]int
			if mergeBase != "" {
				baseCounts, _ = countRootSizeFiles(rootFilesAt(t, mergeBase, "internal/"+pkg, files))
				if before, ok := testdataAtBase(t, mergeBase, name); ok {
					var baseProblems []string
					baseLimits, baseProblems = parseRootSizeBaseBaseline(name, before)
					if len(baseProblems) != 0 {
						t.Fatal(strings.Join(baseProblems, "; "))
					}
				}
			}
			if os.Getenv("ROOT_SIZE_UPDATE") != "" {
				if lowered := lowerRootCounts(text, counts); lowered != text {
					if err := os.WriteFile(filepath.Join("testdata", name), []byte(lowered), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, problem := range rootSizeProblems(counts, limits, baseCounts, baseLimits) {
				t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("RULE %s-root internal/%s %s", pkg, pkg, problem),
					"Move code and tests to the owning component under internal/"+pkg+" or to a module"))
			}
		})
	}
}

func TestPlantedRootSizeGrowth(t *testing.T) {
	counts, _ := countRootFiles(plantedRoot())
	// The synthetic base baseline contains every governed key; a key absent from the real merge-base
	// baseline is the one-time introduction case handled by parseRootSizeBaseBaseline.
	for _, key := range rootSizeKeys {
		if _, ok := counts[key]; !ok {
			counts[key] = 0
		}
	}
	for _, key := range rootSizeKeys {
		higher := maps.Clone(counts)
		higher[key]++
		for _, problems := range [][]string{
			rootSizeProblems(higher, counts, nil, nil),
			rootSizeProblems(higher, higher, counts, higher),
			rootSizeProblems(counts, higher, counts, counts),
		} {
			if len(problems) != 1 || !strings.HasPrefix(problems[0], key+" ") {
				t.Errorf("expected only %s to fail, got %q", key, problems)
			}
		}
	}
}

func TestRootSizeBaseBaselineInlineComment(t *testing.T) {
	const introduced = "testkit_lines"
	base := "# Root Go files. Lower with the baseline tool.\n" +
		"src_files 10\n" +
		"test_files 20\n" +
		"src_lines 100\n" +
		"test_lines 200\n"

	counts, problems := parseRootSizeBaseBaseline("node_root.txt",
		base+introduced+" 30 # helper-only fixtures\n")
	if len(problems) != 0 {
		t.Fatalf("inline-comment %s row rejected: %s", introduced, strings.Join(problems, "; "))
	}
	if counts[introduced] != 30 {
		t.Fatalf("%s = %d, want 30", introduced, counts[introduced])
	}

	counts, problems = parseRootSizeBaseBaseline("node_root.txt", base)
	if len(problems) != 0 {
		t.Fatalf("baseline without the introduced row rejected: %s", strings.Join(problems, "; "))
	}
	if _, ok := counts[introduced]; ok {
		t.Fatalf("absent introduced %s must stay ungoverned at the base", introduced)
	}
}

func TestRootSizeShardExemptions(t *testing.T) {
	// A file that gains the shard header grows two raw lines but the exempt counter sees
	// the same count as the header-free merge-base version.
	base := map[string][]byte{
		"cluster_test.go": []byte("package node\n\nfunc helper() {}\n"),
	}
	head := map[string][]byte{
		"cluster_test.go": []byte("//go:build !node_shard || node_x\n\npackage node\n\nfunc helper() {}\n"),
	}
	baseCounts, _ := countRootSizeFiles(base)
	headCounts, _ := countRootSizeFiles(head)
	if headCounts["test_lines"] != baseCounts["test_lines"] {
		t.Fatalf("shard header must not grow counted test_lines: base=%d head=%d",
			baseCounts["test_lines"], headCounts["test_lines"])
	}
	if got := rootSizeLeadingBuildHeaderLines(head["cluster_test.go"]); got != 2 {
		t.Fatalf("leading header lines = %d, want 2", got)
	}
	if got := rootSizeLeadingBuildHeaderLines(base["cluster_test.go"]); got != 0 {
		t.Fatalf("header-free file header lines = %d, want 0", got)
	}

	// A helper-only testkit file is exempt from the historical file/line counts but feeds the
	// independent testkit_lines budget; one carrying a test stays in the historical counts.
	shared := []byte("package node\n\nfunc sharedHelper() {}\n\nfunc (e *env) method() {}\n")
	domain := []byte("//go:build !windows\n\npackage node\n\nfunc domainHelper() {}\n")
	files := map[string][]byte{
		"testkit_node_shard_test.go":   shared,
		"testkit_shard_domain_test.go": domain,
		"testkit_withtest_test.go":     []byte("package node\n\nfunc helper() {}\n\nfunc TestHidden(t *testing.T) {}\n"),
		"testkit_bench_test.go":        []byte("package node\n\nfunc BenchmarkX(b *testing.B) {}\n"),
	}
	counts, names := countRootSizeFiles(files)
	if counts["test_files"] != 2 { // the two non-helper-only testkit files
		t.Fatalf("test_files = %d, want 2 (helper-only testkit exempt): %v", counts["test_files"], names["test_files"])
	}
	if slices.Contains(names["test_files"], "testkit_node_shard_test.go") ||
		slices.Contains(names["test_files"], "testkit_shard_domain_test.go") {
		t.Fatalf("helper-only testkit must not be counted: %v", names["test_files"])
	}
	if !slices.Contains(names["test_files"], "testkit_withtest_test.go") ||
		!slices.Contains(names["test_files"], "testkit_bench_test.go") {
		t.Fatalf("testkit files with test functions must be counted: %v", names["test_files"])
	}
	wantTestkitLines := countGoSourceLines(shared) + countGoSourceLines(domain)
	if counts["testkit_lines"] != wantTestkitLines {
		t.Fatalf("testkit_lines = %d, want %d raw lines from helper-only files (build headers included)",
			counts["testkit_lines"], wantTestkitLines)
	}
}
