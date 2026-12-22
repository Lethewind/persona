package archguard

import (
	"go/parser"
	"go/token"
	"slices"
	"testing"
)

func TestPlantedExecutionImports(t *testing.T) {
	files := []goFile{
		{pkg: "internal/agentexec/pi", imports: []string{modulePath + "internal/node"}},
		{pkg: "internal/sessionexec", imports: []string{modulePath + "internal/bridge"}},
		{pkg: "internal/bridge", name: "bridge_windows.go", imports: []string{modulePath + "internal/nodecmd/localrpc"}},
		{pkg: "internal/hooks", test: true, imports: []string{modulePath + "internal/node/nodekit"}},
		{pkg: "internal/hooks/hookwire", imports: []string{modulePath + "internal/node"}},
		{pkg: "internal/execpolicy", imports: []string{modulePath + "internal/node", modulePath + "internal/assistant/jobs"}},
		{pkg: "internal/agentexec", imports: []string{modulePath + "internal/nodeproto", modulePath + "internal/sessionhost"}},
		{pkg: "internal/sessionhost", test: true, imports: []string{modulePath + "internal/node"}},
		{pkg: "internal/nodecmd", imports: []string{modulePath + "internal/agentexec", modulePath + "internal/node"}},
	}
	want := []string{
		"internal/agentexec/pi -> internal/node",
		"internal/sessionexec -> internal/bridge -> internal/nodecmd/localrpc",
		"internal/hooks -> internal/node/nodekit",
		"internal/hooks/hookwire -> internal/node",
		"internal/execpolicy -> internal/node",
		"internal/execpolicy -> internal/assistant/jobs",
	}
	if got := executionImportProblems(files); !slices.Equal(got, want) {
		t.Fatalf("forbidden paths = %v, want %v", got, want)
	}
}

func TestPlantedExecutionPayloads(t *testing.T) {
	const src = `package adapter
type payload = map[string](any)
type sender interface { Send([]map[string]interface{}) }
type envelope struct { Body map[string]any }
func typed() map[string]string { return map[string]string{} }
func send() { _ = map[string]any{} }
`
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, "adapter.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, pos := range executionUntypedMaps(file) {
		lines = append(lines, set.Position(pos).Line)
	}
	if !slices.Equal(lines, []int{2, 3, 4, 6}) {
		t.Fatalf("untyped payloads on lines %v, want [2 3 4 6]", lines)
	}
}

// TestWave10DualPathExecutionRecognition pins the Plan C hybrid window (#33387
// W10-1a0): the new internal/node/<domain> execution homes are recognized as device
// execution domains with the same no-node/manager-import edge as the legacy top-level
// roots, while the shared contract roots (taskworkspace/preview) and the dual-host
// usagemeter/local are not promoted into the strict execution set.
func TestWave10DualPathExecutionRecognition(t *testing.T) {
	for _, pkg := range []string{
		"internal/node/agentexec",
		"internal/node/agentexec/codex",
		"internal/node/sessionexec",
		"internal/node/hooks/hookreceipt",
		"internal/node/execpolicy",
		"internal/node/machineops",
	} {
		if !executionDomain(pkg) {
			t.Errorf("executionDomain(%q) = false, want true for the Wave 10 node home", pkg)
		}
	}
	for _, pkg := range []string{
		"internal/agentexec", // legacy top-level path stays recognized
		"internal/sessionexec",
		"internal/hooks",
		"internal/execpolicy",
	} {
		if !executionDomain(pkg) {
			t.Errorf("executionDomain(%q) = false, want true for the legacy top-level domain", pkg)
		}
	}
	for _, pkg := range []string{
		// larkgate is an ordinary node policy domain: nodePart still enforces the four-plane boundary, but it is
		// not one of the strict execution domains.
		"internal/node/larkgate",
		"internal/node/secgate", // ordinary node domain, not an executionDomain root
		"internal/taskworkspace",
		"internal/preview",
		"internal/usagemeter",
		"internal/usagemeter/local",
		"internal/node/agentexecutive", // segment look-alike
	} {
		if executionDomain(pkg) {
			t.Errorf("executionDomain(%q) = true, want false (ordinary node/contract/dual-host/look-alike)", pkg)
		}
	}

	// A file under the new node agentexec home that imports the node root or a manager
	// package must be reported exactly like the legacy domain edge.
	files := []goFile{
		{pkg: "internal/node/agentexec/codex", imports: []string{modulePath + "internal/node"}},
		{pkg: "internal/node/hooks", imports: []string{modulePath + "internal/assistant"}},
	}
	got := executionImportProblems(files)
	want := []string{
		"internal/node/agentexec/codex -> internal/node",
		"internal/node/hooks -> internal/assistant",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dual-path forbidden edges = %v, want %v", got, want)
	}

	// The dual-host collector is registered and is not promoted into the strict
	// execution-domain set (it stays at its top-level path in W10-2).
	if !slices.Contains(dualHostCollectors, "internal/usagemeter/local") {
		t.Fatal("dualHostCollectors must register internal/usagemeter/local")
	}
	for _, root := range dualHostCollectors {
		if executionDomain(root) {
			t.Errorf("dual-host collector %q must not be classified as a strict execution domain", root)
		}
	}
}
