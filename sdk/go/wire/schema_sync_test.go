package wire

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEmbeddedSchemasMatchMonorepoCanonicalSchemas(t *testing.T) {
	canonicalDir := filepath.Join("..", "..", "..", "schema", "extension")
	if _, err := os.Stat(canonicalDir); errors.Is(err, os.ErrNotExist) {
		t.Skip("outside monorepo: schema/extension directory not present")
	} else if err != nil {
		t.Fatalf("stat %s: %v", canonicalDir, err)
	}

	embeddedEntries, err := fs.ReadDir(schemaFS, "schema")
	if err != nil {
		t.Fatalf("read embedded schema dir: %v", err)
	}
	if len(embeddedEntries) == 0 {
		t.Fatal("embedded schema dir is empty")
	}

	for _, entry := range embeddedEntries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".schema.json") {
			continue
		}
		if name == "stored-web-bundle.schema.json" {
			// Derived from manifest.schema.json by scripts/gen/extension_schema.py.
			continue
		}
		want, err := os.ReadFile(filepath.Join(canonicalDir, name))
		if err != nil {
			t.Fatalf("read canonical %s: %v", name, err)
		}
		got, err := fs.ReadFile(schemaFS, "schema/"+name)
		if err != nil {
			t.Fatalf("read embedded %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("embedded schema/%s differs from canonical schema/extension/%s; run python3 scripts/gen/extension_schema.py", name, name)
		}
	}
}

func TestWireGenTimeFieldsUseOmitzeroNotOmitempty(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "wire_gen.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse wire_gen.go: %v", err)
	}

	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok || st.Fields == nil {
				continue
			}
			for _, field := range st.Fields.List {
				sel, ok := field.Type.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "time" || sel.Sel.Name != "Time" || field.Tag == nil {
					continue
				}
				tag := reflect.StructTag(strings.Trim(field.Tag.Value, "`")).Get("json")
				if strings.Contains(tag, ",omitempty") {
					t.Errorf("%s.%s uses time.Time with json tag %q (use ,omitzero instead of ,omitempty)", ts.Name.Name, fieldNames(field.Names), tag)
				}
			}
		}
	}
}

func fieldNames(idents []*ast.Ident) string {
	names := make([]string, len(idents))
	for i, id := range idents {
		names[i] = id.Name
	}
	return strings.Join(names, ",")
}
