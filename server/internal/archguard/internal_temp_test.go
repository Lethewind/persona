package archguard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// Discover implementations independently of the inventory. Each module declares
// its ID in module.json and implements modapi.Module in the same package. Read
// every build variant, including nested packages and platform-specific files.
func scanInternalTemp(t *testing.T, tree fs.FS) []string {
	t.Helper()
	ids := map[string]string{}
	registrations := map[string]int{}
	err := fs.WalkDir(tree, modulesDir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		dir := path.Dir(name)
		if entry.Name() == "module.json" {
			data, err := fs.ReadFile(tree, name)
			if err != nil {
				return err
			}
			var manifest moduleManifest
			if err := json.Unmarshal(data, &manifest); err != nil || manifest.ID == "" {
				return fmt.Errorf("%s: expected a module manifest with an ID", name)
			}
			ids[dir] = manifest.ID
			return nil
		}
		// The composition roots also register metadata for standard extensions.
		if dir == modulesAll || dir == modulesNode || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := fs.ReadFile(tree, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "Register" || fn.Type.Params.NumFields() != 1 {
				continue
			}
			alias, host := strings.CutSuffix(receiverType(fn.Type.Params.List[0].Type), ".Host")
			if pkg, _ := importedDir(file, alias); host && pkg == "internal/modapi" {
				registrations[dir]++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for dir, count := range registrations {
		if ids[dir] == "" || count != 1 {
			t.Errorf("%s: expected one module.json and one module implementation, got ID %q and %d registrations", dir, ids[dir], count)
		}
	}
	var rows []string
	for dir, id := range ids {
		if registrations[dir] == 0 {
			t.Errorf("%s: module.json remains without a module implementation", dir)
			continue
		}
		// Only these exact roots have permanent, deferred or metadata-only
		// ownership. Reusing one of their IDs elsewhere grants no exemption.
		if dir == modulesDir+"/"+id {
			switch id {
			case "task-workspace", "execution-pools", "health", "captures", "phone-extra", "screen-share", "engines-extra", "office", "computer-use":
				continue
			}
		}
		rows = append(rows, id+" "+dir)
	}
	slices.Sort(rows)
	return rows
}

func TestInternalTempPlanted(t *testing.T) {
	const voice = "voice internal/modules/voice"
	const implementation = `package example
import api "github.com/nwverse/persona/server/internal/modapi"
type Module struct{}
func (Module) Register(api.Host) error { return nil }`
	for _, tc := range []struct {
		name, dir, id, added string
	}{
		{"new module", "weather", "weather", "weather internal/modules/weather"},
		{"changed ID", "voice", "health", "health internal/modules/voice"},
		{"alias", "voice-copy", "voice", "voice internal/modules/voice-copy"},
		{"nested", "voice/other", "voice", "voice internal/modules/voice/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := modulesDir + "/" + tc.dir
			got := scanInternalTemp(t, fstest.MapFS{
				dir + "/module.json":      {Data: []byte(fmt.Sprintf(`{"id":%q}`, tc.id))},
				dir + "/extra_windows.go": {Data: []byte(implementation)},
				dir + "/fake_test.go":     {Data: []byte(implementation)},
			})
			if added := missing(got, []string{voice}); !slices.Equal(added, []string{tc.added}) {
				t.Fatalf("unexpected implementations: %q, want %q", added, tc.added)
			}
		})
	}
	t.Run("retired", func(t *testing.T) {
		got := scanInternalTemp(t, fstest.MapFS{
			"internal/modules/health/module.json": {Data: []byte(`{"id":"health"}`)},
			"internal/modules/health/module.go":   {Data: []byte(implementation)},
			"internal/modules/health/other.go":    {Data: []byte(strings.Replace(implementation, "modapi", "other", 1))},
		})
		if stale := missing([]string{voice}, got); !slices.Equal(stale, []string{voice}) || len(got) != 0 {
			t.Fatalf("remaining implementations %q, stale entries %q", got, stale)
		}
	})
}
