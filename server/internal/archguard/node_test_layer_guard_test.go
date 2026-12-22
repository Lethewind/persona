package archguard

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// nodeTestLayerRoot is the flat device-plane root whose first-level fixture packages are constrained. A direct child
// counts as a production package only when a non-test .go file sits directly in it; nested packages and test-only
// clusters do not occupy the 45-domain group ceiling.
const nodeTestLayerRoot = "internal/node"

// allowedFlatNodeProductionFixturePackages is the closed list of historical first-level production fixture packages.
// Entries may be removed when the package is retired or moved into a domain; new entries are never added. Pure
// *_test.go directories such as agytranscripttest and zero-production node/integration/<cluster> packages are not in
// this list because the rule below lets them through without an exception.
var allowedFlatNodeProductionFixturePackages = map[string]string{
	"codexapptest": "legacy Codex app-server fixture package; move reusable production helpers into a domain testkit",
}

// scanNodeTestLayer finds new first-level production fixture packages. A package is a fixture when its directory name
// ends in "test" or any of its Go files declares //persona:layer testkit, but only when it contains production Go:
// a directory made exclusively of *_test.go is a black-box test cluster and is always allowed.
func scanNodeTestLayer(tree fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(tree, nodeTestLayerRoot)
	if err != nil {
		return nil, err
	}
	var findings []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		child := path.Join(nodeTestLayerRoot, name)
		files, err := fs.ReadDir(tree, child)
		if err != nil {
			return nil, err
		}
		hasProductionGo := false
		declaresTestkit := false
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".go") {
				continue
			}
			if !strings.HasSuffix(file.Name(), "_test.go") {
				hasProductionGo = true
				src, err := fs.ReadFile(tree, path.Join(child, file.Name()))
				if err != nil {
					return nil, err
				}
				if declaresNodeTestkitLayer(src) {
					declaresTestkit = true
				}
			}
		}
		if !hasProductionGo {
			continue
		}
		if !strings.HasSuffix(name, "test") && !declaresTestkit {
			continue
		}
		if _, ok := allowedFlatNodeProductionFixturePackages[name]; ok {
			continue
		}
		kind := "name ends in \"test\""
		if declaresTestkit && !strings.HasSuffix(name, "test") {
			kind = "declares //persona:layer testkit"
		}
		findings = append(findings, fmt.Sprintf(
			"RULE node-test-layer-flat %s contains production Go and %s, but is not a registered historical exception. "+
				"WHY a flat fixture package under internal/node grows the first-level surface and couples unrelated tests to the root. "+
				"FIX move the production fixture into a second-level domain package such as internal/node/<domain>/<pkg>test "+
				"declaring //persona:layer testkit, or into server/internal/testkit/*; keep test-only clusters such as "+
				"internal/node/agytranscripttest and internal/node/integration/<cluster> free of production .go files and they need no exception. "+
				"See docs/operations/testing.md \"Node test placement and fixture layering\".",
			child, kind))
	}
	slices.Sort(findings)
	return findings, nil
}

func declaresNodeTestkitLayer(src []byte) bool {
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimSpace(line)
		if line == "//persona:layer testkit" || line == "// persona:layer testkit" {
			return true
		}
	}
	return false
}

// nodeTestLayerExceptionsAtBase measures the historical fixture set at mergeBase rather than trusting the current
// allowlist. A new name added to the map therefore cannot evade the rule merely by editing the allowlist.
func nodeTestLayerExceptionsAtBase(t *testing.T, mergeBase string) map[string]bool {
	t.Helper()
	out := domainGit(t, "ls-tree", "-r", "--name-only", "-z", mergeBase, "--", ":(top)server/"+nodeTestLayerRoot)
	candidates := map[string][]string{}
	var blobsPaths []string
	for _, p := range strings.Split(out, "\x00") {
		rel, ok := strings.CutPrefix(p, nodeTestLayerRoot+"/")
		if !ok {
			rel, ok = strings.CutPrefix(p, "server/"+nodeTestLayerRoot+"/")
		}
		if !ok {
			continue
		}
		parts := strings.SplitN(rel, "/", 3)
		if len(parts) != 2 { // <child>/<file> only; nested packages do not admit the child.
			continue
		}
		child, file := parts[0], parts[1]
		if child == "testdata" || strings.HasPrefix(child, ".") || strings.HasPrefix(child, "_") ||
			!strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			continue
		}
		fullPath := p
		if !strings.HasPrefix(fullPath, "server/") {
			fullPath = "server/" + fullPath
		}
		candidates[child] = append(candidates[child], fullPath)
		blobsPaths = append(blobsPaths, fullPath)
	}
	blobs := gitBlobs(t, mergeBase, blobsPaths)
	exceptions := map[string]bool{}
	for child, paths := range candidates {
		if strings.HasSuffix(child, "test") {
			exceptions[child] = true
			continue
		}
		for _, p := range paths {
			if declaresNodeTestkitLayer([]byte(blobs[p])) {
				exceptions[child] = true
				break
			}
		}
	}
	return exceptions
}

func nodeTestLayerAllowlistFindings(allowed map[string]string, base map[string]bool, hasBase bool) []string {
	if !hasBase {
		return nil
	}
	var added []string
	for name := range allowed {
		if !base[name] {
			added = append(added, name)
		}
	}
	if len(added) == 0 {
		return nil
	}
	slices.Sort(added)
	return []string{fmt.Sprintf(
		"RULE node-test-layer-allowlist-growth %s was added to the flat node fixture allowlist, but was not a historical "+
			"fixture at the merge base; the allowlist may only shrink. WHY exceptions are temporary and must not become a "+
			"way to admit new first-level fixture packages. FIX remove the new exception and move the reusable production "+
			"helpers into internal/node/<domain>/<pkg>test or server/internal/testkit/*; keep test-only clusters without "+
			"production Go. See docs/operations/testing.md \"Node test placement and fixture layering\".",
		strings.Join(added, ", "))}
}

func TestNodeTestLayerGuard(t *testing.T) {
	for name, reason := range allowedFlatNodeProductionFixturePackages {
		t.Logf("historical production fixture exception %s: %s", name, reason)
	}
	findings, err := scanNodeTestLayer(os.DirFS(serverDir))
	if err != nil {
		t.Fatal(err)
	}
	if mergeBase := domainMergeBase(t); mergeBase != "" {
		base := nodeTestLayerExceptionsAtBase(t, mergeBase)
		t.Logf("flat node fixture exceptions at merge base %s: %v", mergeBase[:12], slices.Sorted(maps.Keys(base)))
		findings = append(findings, nodeTestLayerAllowlistFindings(allowedFlatNodeProductionFixturePackages, base, true)...)
	}
	for _, finding := range findings {
		t.Error(guardDiagnostic(t.Name(), finding, ""))
	}
}

func TestNodeTestLayerGuardPlanted(t *testing.T) {
	tree := fstest.MapFS{
		// The one registered historical exception.
		"internal/node/codexapptest/server.go": {Data: []byte("//persona:layer testkit\npackage codexapptest\n")},
		// An ordinary production domain package is not made a testkit by a declaration in its _test.go file.
		"internal/node/resident/resident.go":      {Data: []byte("package resident\n")},
		"internal/node/resident/resident_test.go": {Data: []byte("//persona:layer testkit\npackage resident_test\n")},
		// Pure test clusters, including the nested integration shape, are always allowed.
		"internal/node/agytranscripttest/doc_test.go":        {Data: []byte("//persona:layer testkit\npackage agytranscripttest_test\n")},
		"internal/node/agytranscripttest/transcript_test.go": {Data: []byte("package agytranscripttest_test\n")},
		"internal/node/integration/cluster/cluster_test.go":  {Data: []byte("package cluster_test\n")},
	}
	findings, err := scanNodeTestLayer(tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("allowed tree produced findings: %v", findings)
	}

	tree["internal/node/newfixturetest/fixture.go"] = &fstest.MapFile{Data: []byte("package newfixturetest\n")}
	findings, err = scanNodeTestLayer(tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0], "internal/node/newfixturetest") {
		t.Fatalf("new *test production package findings = %v", findings)
	}
	for _, want := range []string{"FIX ", "internal/node/<domain>/<pkg>test", "server/internal/testkit/*",
		"internal/node/integration/<cluster>", "docs/operations/testing.md"} {
		if !strings.Contains(findings[0], want) {
			t.Errorf("finding lacks %q: %s", want, findings[0])
		}
	}

	delete(tree, "internal/node/newfixturetest/fixture.go")
	tree["internal/node/domainfixture/doc.go"] = &fstest.MapFile{
		Data: []byte("//persona:layer testkit\n// Package domainfixture holds a fixture.\npackage domainfixture\n"),
	}
	findings, err = scanNodeTestLayer(tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0], "declares //persona:layer testkit") {
		t.Fatalf("new testkit-layer production package findings = %v", findings)
	}

	// Removing the production file turns the same directory into an allowed pure test cluster.
	tree["internal/node/domainfixture/doc_test.go"] = &fstest.MapFile{Data: []byte("package domainfixture\n")}
	delete(tree, "internal/node/domainfixture/doc.go")
	findings, err = scanNodeTestLayer(tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("test-only directory was rejected: %v", findings)
	}

	baseExceptions := map[string]bool{"codexapptest": true}
	grown := map[string]string{"codexapptest": "historical", "newfixturetest": "new"}
	if findings := nodeTestLayerAllowlistFindings(grown, baseExceptions, true); len(findings) != 1 ||
		!strings.Contains(findings[0], "newfixturetest") || !strings.Contains(findings[0], "may only shrink") {
		t.Fatalf("allowlist growth findings = %v", findings)
	}
	for _, allowed := range []map[string]string{
		{"codexapptest": "historical"},
		{}, // the historical exception was retired: the list shrank.
	} {
		if findings := nodeTestLayerAllowlistFindings(allowed, baseExceptions, true); len(findings) != 0 {
			t.Fatalf("shrinking allowlist %v produced findings: %v", allowed, findings)
		}
	}
}

// nodeExportTestLineLimit is the hard total ceiling for the node root's white-box export helpers. Such files expose
// unexported internals to tests; they must stay a small compatibility surface rather than become a second backdoor
// package. Cross-package diagnostics belong in a production read-only nodeproto snapshot instead.
const nodeExportTestLineLimit = 150

func isNodeExportTestFile(name string) bool {
	if name == "export_test.go" {
		return true
	}
	matched, err := path.Match("export_*_test.go", name)
	return err == nil && matched
}

func scanNodeExportTestLines(tree fs.FS) (int, []string, error) {
	entries, err := fs.ReadDir(tree, nodeTestLayerRoot)
	if err != nil {
		return 0, nil, err
	}
	total := 0
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !isNodeExportTestFile(entry.Name()) {
			continue
		}
		src, err := fs.ReadFile(tree, path.Join(nodeTestLayerRoot, entry.Name()))
		if err != nil {
			return 0, nil, err
		}
		lines := countGoSourceLines(src)
		total += lines
		names = append(names, fmt.Sprintf("%s (%d lines)", entry.Name(), lines))
	}
	slices.Sort(names)
	return total, names, nil
}

func nodeExportTestFinding(total int, names []string) string {
	if total <= nodeExportTestLineLimit {
		return ""
	}
	return fmt.Sprintf(
		"RULE node-export-test-lines internal/node export_test.go plus export_*_test.go total %d lines, above the hard limit %d: %s. "+
			"WHY the root's white-box export surface must not grow into a second test-only API. "+
			"FIX move helpers to the consuming domain's testkit file or a second-level //persona:layer testkit package, and expose "+
			"cross-package diagnostic state as a production read-only snapshot/RPC type in nodeproto instead. "+
			"See docs/operations/testing.md \"Node test placement and fixture layering\".",
		total, nodeExportTestLineLimit, strings.Join(names, ", "))
}

func TestNodeExportTestLineLimit(t *testing.T) {
	tree := os.DirFS(serverDir)
	total, names, err := scanNodeExportTestLines(tree)
	if err != nil {
		t.Fatal(err)
	}
	if finding := nodeExportTestFinding(total, names); finding != "" {
		t.Error(guardDiagnostic(t.Name(), finding, ""))
	}
}

func TestNodeExportTestLineLimitPlanted(t *testing.T) {
	lines := func(n int) []byte { return []byte(strings.Repeat("// export helper\n", n)) }
	tree := fstest.MapFS{
		"internal/node/export_test.go":       {Data: lines(100)},
		"internal/node/export_agy_test.go":   {Data: lines(50)},
		"internal/node/exports_test.go":      {Data: lines(1000)}, // not the export_* pattern
		"internal/node/export_helper.go":     {Data: lines(1000)}, // production file, not a test export
		"internal/node/child/export_test.go": {Data: lines(1000)}, // nested package, not the root
	}
	total, names, err := scanNodeExportTestLines(tree)
	if err != nil {
		t.Fatal(err)
	}
	if total != 150 {
		t.Fatalf("total = %d, want 150; files %v", total, names)
	}
	if finding := nodeExportTestFinding(total, names); finding != "" {
		t.Fatalf("exactly 150 lines must pass: %s", finding)
	}

	tree["internal/node/export_agy_test.go"] = &fstest.MapFile{Data: lines(51)}
	total, names, err = scanNodeExportTestLines(tree)
	if err != nil {
		t.Fatal(err)
	}
	finding := nodeExportTestFinding(total, names)
	if total != 151 || finding == "" {
		t.Fatalf("151 lines: total=%d finding=%q", total, finding)
	}
	for _, want := range []string{"151", "150", "export_test.go (100 lines)", "export_agy_test.go (51 lines)",
		"FIX ", "nodeproto", "docs/operations/testing.md"} {
		if !strings.Contains(finding, want) {
			t.Errorf("finding lacks %q: %s", want, finding)
		}
	}
}
