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
		Permissions struct {
			Hub []string `json:"hub"`
		} `json:"permissions"`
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
	// The process contributes the recording HTTP API and the existing
	// "kb.changed" event subscription. No model, agent or MCP point is added.
	var contributes struct {
		API []struct {
			ID     string   `json:"id"`
			Prefix string   `json:"prefix"`
			Routes []string `json:"routes"`
			Events []string `json:"events"`
		} `json:"api"`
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
	if len(contributes.API) != 1 {
		t.Fatalf("contributes.api must have exactly one item, got %d", len(contributes.API))
	}
	api := contributes.API[0]
	if api.ID != extensionID || api.Prefix != "recordings" {
		t.Errorf("api contribution = %+v, want id recording and prefix recordings", api)
	}
	if len(api.Routes) != 25 {
		t.Errorf("api routes = %d, want 25", len(api.Routes))
	}
	if len(api.Events) != 1 || api.Events[0] != "meeting_live" {
		t.Errorf("api events = %v, want [meeting_live]", api.Events)
	}
	if len(rawPoints) != 2 {
		t.Errorf("contributes points = %v, want [api events]", mapsKeys(rawPoints))
	}
	for _, point := range []string{"api", "events"} {
		if _, ok := rawPoints[point]; !ok {
			t.Errorf("contributes points = %v, want %s", mapsKeys(rawPoints), point)
		}
	}
	if len(m.Permissions.Hub) != 1 || m.Permissions.Hub[0] != "kb.read" {
		t.Errorf("permissions.hub = %v, want [kb.read] (existing frozen scope)", m.Permissions.Hub)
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
	setRecordingBridgeEnv(t)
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
	exttest.Check(t, Manifest, exttest.Serve(t, p))
}

var recordingHostEnvKeys = []string{
	"PERSONA_EXTENSION_SOCKET",
	"PERSONA_SESSION_BRIDGE_SOCKET", "PERSONA_AUDIO_BRIDGE_SOCKET",
	"PERSONA_TRANSCRIPTION_BRIDGE_SOCKET",
	"PERSONA_SESSION_BRIDGE_TOKEN", "PERSONA_AUDIO_BRIDGE_TOKEN",
	"PERSONA_TRANSCRIPTION_BRIDGE_TOKEN", captureTokenEnv,
}

func setRecordingBridgeEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	for _, key := range recordingHostEnvKeys[1:4] {
		t.Setenv(key, filepath.Join(dir, strings.ToLower(key)+".sock"))
	}
	for _, key := range recordingHostEnvKeys[4:] {
		t.Setenv(key, "c5c-test-token")
	}
}

func withoutRecordingHostEnv(env []string) []string {
	removed := make(map[string]struct{}, len(recordingHostEnvKeys))
	for _, key := range recordingHostEnvKeys {
		removed[key] = struct{}{}
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, drop := removed[key]; !drop {
			out = append(out, entry)
		}
	}
	return out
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
