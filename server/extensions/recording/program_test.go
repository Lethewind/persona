package recordingext

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
)

func TestManifestIsValidSkeleton(t *testing.T) {
	var m struct {
		ManifestVersion int    `json:"manifest_version"`
		ID              string `json:"id"`
		Name            string `json:"name"`
		Version         string `json:"version"`
		Runtime         struct {
			RPC     string            `json:"rpc"`
			HTTP    bool              `json:"http"`
			Command map[string]string `json:"command"`
		} `json:"runtime"`
		Permissions map[string]any  `json:"permissions"`
		Contributes json.RawMessage `json:"contributes"`
	}
	if err := json.Unmarshal(Manifest, &m); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	if m.ManifestVersion != 1 {
		t.Errorf("manifest_version = %d, want 1", m.ManifestVersion)
	}
	if m.ID != extensionID {
		t.Errorf("id = %q, want %q", m.ID, extensionID)
	}
	if m.Name == "" || m.Version == "" {
		t.Errorf("name and version are required: %q %q", m.Name, m.Version)
	}
	if m.Runtime.RPC != "stdio" {
		t.Errorf("runtime.rpc = %q, want stdio", m.Runtime.RPC)
	}
	if !m.Runtime.HTTP {
		t.Error("runtime.http must be true so the shared SDK serves the socket /health probe")
	}
	if len(m.Runtime.Command) == 0 {
		t.Error("runtime.command must name the packed binaries")
	}
	// The hub rejects a manifest with no contribution at all
	// (internal/extension manifest_validate.go "contributes: nothing"), so the
	// skeleton declares exactly one contribution. It must reuse an already
	// frozen point/topic/scope and introduce no new public contract ID: the
	// "events" point, the "kb.changed" topic and the existing kb.read scope.
	var contributes struct {
		Events []struct {
			ID        string   `json:"id"`
			Subscribe []string `json:"subscribe"`
		} `json:"events"`
	}
	if err := json.Unmarshal(m.Contributes, &contributes); err != nil {
		t.Fatalf("contributes must be an object with an events list: %v", err)
	}
	if len(contributes.Events) != 1 {
		t.Fatalf("contributes.events must have exactly one item, got %d", len(contributes.Events))
	}
	ev := contributes.Events[0]
	if ev.ID != extensionID {
		t.Errorf("events[0].id = %q, want %q", ev.ID, extensionID)
	}
	if len(ev.Subscribe) != 1 || ev.Subscribe[0] != "kb.changed" {
		t.Errorf("events[0].subscribe = %v, want [kb.changed]", ev.Subscribe)
	}
	var rawPoints map[string]json.RawMessage
	if err := json.Unmarshal(m.Contributes, &rawPoints); err != nil {
		t.Fatal(err)
	}
	if len(rawPoints) != 1 {
		t.Errorf("contributes must reuse exactly one existing point, got %v", mapsKeys(rawPoints))
	}
	if _, ok := rawPoints["events"]; !ok {
		t.Errorf("contributes points = %v, want only [events]", mapsKeys(rawPoints))
	}
	hub, _ := m.Permissions["hub"].([]any)
	if len(hub) != 1 || hub[0] != "kb.read" {
		t.Errorf("permissions.hub = %v, want [kb.read] (existing frozen scope)", hub)
	}
}

func mapsKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestProgramIdentityAndConformance(t *testing.T) {
	p := Program()
	if p.ID != extensionID {
		t.Fatalf("program id = %q, want %q", p.ID, extensionID)
	}
	if p.Version != extensionVersion {
		t.Fatalf("version = %q, want %q", p.Version, extensionVersion)
	}
	if len(p.Manifest) == 0 {
		t.Fatal("embedded manifest is empty")
	}
	// The skeleton must still pass the in-process protocol handshake, ping and
	// unknown-method handling with no namespaces declared.
	exttest.Check(t, Manifest, exttest.Serve(t, Program()))
}

// TestNoPrivateServerImports locks the standalone-module boundary: production
// and test sources may import only the public SDK, the standard library and
// this module's own packages. In particular no server/internal package and no
// other bundled extension may be referenced.
func TestNoPrivateServerImports(t *testing.T) {
	const (
		forbiddenInternal = "github.com/nwverse/persona/server/internal/"
		extensionPrefix   = "github.com/nwverse/persona/server/extensions/"
		selfModule        = "github.com/nwverse/persona/server/extensions/recording"
	)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(filePath string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(filePath, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, filePath, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		relFile, _ := filepath.Rel(root, filePath)
		for _, imp := range f.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(importPath, forbiddenInternal) {
				t.Errorf("%s imports private server package %s", relFile, importPath)
			}
			if strings.HasPrefix(importPath, extensionPrefix) && importPath != selfModule &&
				!strings.HasPrefix(importPath, selfModule+"/") {
				t.Errorf("%s imports another extension %s", relFile, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk sources: %v", err)
	}
}
