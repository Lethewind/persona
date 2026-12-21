package settingsmeta

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestManagerCatalogCoverage(t *testing.T) {
	want := managerCatalogKeys(t)
	view, ok := New(true).View()
	if !ok {
		t.Fatal("sidecar is not available after opt-in")
	}
	keyPattern := regexp.MustCompile(`^[a-z][a-z0-9_.]*$`)
	defaultPattern := regexp.MustCompile(`^(none|bool:(true|false)|int:[0-9]+|(choice|empty|policy):[a-z0-9_-]+)$`)
	var got []assistantwire.SettingKey
	for _, entry := range view.Entries {
		got = append(got, entry.Key)
		if !keyPattern.MatchString(string(entry.Key)) || !defaultPattern.MatchString(string(entry.Default)) || strings.TrimSpace(entry.Impact) == "" {
			t.Errorf("invalid key, default or impact for %q: %+v", entry.Key, entry)
		}
		if entry.Scope != account && entry.Scope != device && entry.Scope != followAccount {
			t.Errorf("unknown scope for %q: %q", entry.Key, entry.Scope)
		}
		if entry.Exposure != basic && entry.Exposure != advanced && entry.Exposure != experimental {
			t.Errorf("unknown exposure for %q: %q", entry.Key, entry.Exposure)
		}
		if entry.Risk != low && entry.Risk != medium && entry.Risk != high {
			t.Errorf("unknown risk for %q: %q", entry.Key, entry.Risk)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("sidecar keys (%d): %v\nmanager catalog keys (%d): %v", len(got), got, len(want), want)
	}
	t.Logf("sidecar covers all %d registered keys", len(want))
}

func TestViewIsDetached(t *testing.T) {
	sidecar := New(true)
	first, _ := sidecar.View()
	entry := first.Entries[0]
	first.Entries[0] = assistantwire.SettingMetadata{}
	second, _ := sidecar.View()
	if second.Entries[0] != entry || second.CatalogHash != first.CatalogHash {
		t.Fatal("changing the caller's response changed the sidecar")
	}
}

// The registry is deliberately private. Read its declaration here, rather than adding a second runtime enumeration
// path to the old settings package or checking against a second hand-maintained list of keys.
func managerCatalogKeys(t *testing.T) []assistantwire.SettingKey {
	t.Helper()
	consts := map[string]string{}
	files := token.NewFileSet()
	settingsFiles, err := filepath.Glob("../settings/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append(settingsFiles, "../../modapi/owner_utterances.go", "../scheduledrun/detach_policy.go") {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.CONST {
				continue
			}
			for _, spec := range group.Specs {
				value := spec.(*ast.ValueSpec)
				for i, expr := range value.Values {
					if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						consts[file.Name.Name+"."+value.Names[i].Name] = unquoteKey(t, lit)
					}
				}
			}
		}
	}
	file, err := parser.ParseFile(files, "../settings/catalog.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var keys []assistantwire.SettingKey
	ast.Inspect(file, func(n ast.Node) bool {
		decl, ok := n.(*ast.ValueSpec)
		if !ok || len(decl.Names) != 1 || decl.Names[0].Name != "managerCatalog" {
			return true
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if _, ok := lit.Type.(*ast.MapType); !ok {
				return true
			}
			for _, row := range lit.Elts {
				key := row.(*ast.KeyValueExpr).Key
				var text string
				switch k := key.(type) {
				case *ast.BasicLit:
					text = unquoteKey(t, k)
				case *ast.Ident:
					text = consts["settings."+k.Name]
				case *ast.SelectorExpr:
					text = consts[k.X.(*ast.Ident).Name+"."+k.Sel.Name]
				}
				if text == "" {
					t.Fatalf("cannot read manager catalog key at %s", files.Position(key.Pos()))
				}
				keys = append(keys, assistantwire.SettingKey(text))
			}
			return false
		})
		return false
	})
	if len(keys) == 0 {
		t.Fatal("could not find the manager catalog declaration")
	}
	slices.Sort(keys)
	return keys
}

func unquoteKey(t *testing.T, lit *ast.BasicLit) string {
	t.Helper()
	text, err := strconv.Unquote(lit.Value)
	if err != nil {
		t.Fatal(err)
	}
	return text
}
