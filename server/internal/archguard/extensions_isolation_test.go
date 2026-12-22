package archguard

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestTopLevelExtensionsIsolation enforces the monorepo firewall for top-level
// marketplace extensions under extensions/<id>/:
//  1. No extension may import any outer repository package (server/**,
//     integrations/**, tools/**, etc.) — only sdk/go and pluginkit are allowed.
//  2. No extension may import another sibling extension (extensions/<other>).
//  3. No extension go.mod may require or locally replace an outer directory
//     (other than sdk/go and pluginkit) or a sibling extension.
func TestTopLevelExtensionsIsolation(t *testing.T) {
	repoRoot := filepath.Clean(filepath.Join(serverDir, ".."))
	extRoot := filepath.Join(repoRoot, "extensions")
	entries, err := os.ReadDir(extRoot)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("top-level extensions/ directory not present in this checkout")
		}
		t.Fatalf("read extensions/: %v", err)
	}

	var violations []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		extID := entry.Name()
		extDir := filepath.Join(extRoot, extID)
		violations = append(violations, checkTopLevelExtensionDir(t, repoRoot, extDir, extID)...)
	}
	for _, v := range violations {
		t.Error(v)
	}
}

func checkTopLevelExtensionDir(t *testing.T, repoRoot, extDir, extID string) []string {
	t.Helper()
	fset := token.NewFileSet()
	extPrefix := "extensions/" + extID
	var violations []string

	err := filepath.WalkDir(extDir, func(filePath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "dist", "build", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(repoRoot, filePath)
		rel = filepath.ToSlash(rel)

		if d.Name() == "go.mod" {
			data, readErr := os.ReadFile(filePath)
			if readErr != nil {
				return readErr
			}
			violations = append(violations, checkExtensionGoMod(rel, extID, string(data))...)
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, filePath, nil, parser.ImportsOnly)
		if parseErr != nil {
			// Let the extension's own go build/test report syntax errors.
			return nil
		}
		for _, imp := range file.Imports {
			impPath, unquoteErr := strconv.Unquote(imp.Path.Value)
			if unquoteErr != nil {
				continue
			}
			if strings.HasPrefix(impPath, ".") || strings.HasPrefix(impPath, "/") {
				resolved := path.Clean(path.Join(path.Dir(rel), impPath))
				if !isUnderSlashPath(resolved, extPrefix) {
					violations = append(violations, fmt.Sprintf("%s has forbidden relative import %q (resolves to %q, outside %s/)", rel, impPath, resolved, extPrefix))
				}
				continue
			}
			if reason := forbiddenExtensionGoModule(extID, impPath); reason != "" {
				violations = append(violations, fmt.Sprintf("%s %s", rel, reason))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", extDir, err)
	}
	return violations
}

func isUnderSlashPath(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

func forbiddenExtensionGoModule(extID, imp string) string {
	allowed := []string{
		"github.com/nwverse/persona-extensions/extensions/" + extID,
		"github.com/nwverse/persona/extensions/" + extID,
		"github.com/nwverse/persona/sdk/go",
		"github.com/nwverse/persona-extensions/pluginkit",
	}
	for _, okMod := range allowed {
		if isUnderSlashPath(imp, okMod) {
			return ""
		}
	}
	for _, extPrefix := range []string{
		"github.com/nwverse/persona-extensions/extensions/",
		"github.com/nwverse/persona/extensions/",
	} {
		if strings.HasPrefix(imp, extPrefix) {
			other, _, _ := strings.Cut(strings.TrimPrefix(imp, extPrefix), "/")
			if other != "" && other != extID {
				return fmt.Sprintf("imports sibling extension %q via %q (cross-extension imports are forbidden)", other, imp)
			}
		}
	}
	if imp == "github.com/nwverse/persona" || imp == "github.com/nwverse/persona-extensions" ||
		strings.HasPrefix(imp, "github.com/nwverse/persona/") ||
		strings.HasPrefix(imp, "github.com/nwverse/persona-extensions/") {
		return fmt.Sprintf("imports forbidden outer repository package %q (only sdk/go and pluginkit are allowed)", imp)
	}
	return ""
}

func checkExtensionGoMod(rel, extID, content string) []string {
	extPrefix := "extensions/" + extID
	var violations []string
	inBlock := ""
	for i, raw := range strings.Split(content, "\n") {
		line, _, _ := strings.Cut(raw, "//")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var directive, body string
		if inBlock != "" {
			if line == ")" {
				inBlock = ""
				continue
			}
			directive = inBlock
			body = line
		} else if strings.HasPrefix(line, "require (") {
			inBlock = "require"
			continue
		} else if strings.HasPrefix(line, "replace (") {
			inBlock = "replace"
			continue
		} else if strings.HasPrefix(line, "require ") {
			directive = "require"
			body = strings.TrimSpace(strings.TrimPrefix(line, "require "))
		} else if strings.HasPrefix(line, "replace ") {
			directive = "replace"
			body = strings.TrimSpace(strings.TrimPrefix(line, "replace "))
		} else {
			continue
		}
		lineNo := i + 1
		switch directive {
		case "require":
			fields := strings.Fields(body)
			if len(fields) == 0 {
				continue
			}
			if reason := forbiddenExtensionGoModule(extID, fields[0]); reason != "" {
				violations = append(violations, fmt.Sprintf("%s:%d go.mod %s", rel, lineNo, reason))
			}
		case "replace":
			lhs, rhs, ok := strings.Cut(body, "=>")
			if !ok {
				continue
			}
			if lf := strings.Fields(lhs); len(lf) > 0 {
				if reason := forbiddenExtensionGoModule(extID, lf[0]); reason != "" {
					violations = append(violations, fmt.Sprintf("%s:%d go.mod replace %s", rel, lineNo, reason))
				}
			}
			rf := strings.Fields(rhs)
			if len(rf) == 0 {
				continue
			}
			target := rf[0]
			if strings.HasPrefix(target, ".") || strings.HasPrefix(target, "/") {
				resolved := target
				if !strings.HasPrefix(target, "/") {
					resolved = path.Clean(path.Join(path.Dir(rel), target))
				}
				if strings.HasPrefix(resolved, "extensions/") && !isUnderSlashPath(resolved, extPrefix) {
					other, _, _ := strings.Cut(strings.TrimPrefix(resolved, "extensions/"), "/")
					violations = append(violations, fmt.Sprintf("%s:%d go.mod replace points to sibling extension %q (%q)", rel, lineNo, other, target))
				} else if !isUnderSlashPath(resolved, extPrefix) &&
					!isUnderSlashPath(resolved, "sdk/go") &&
					!isUnderSlashPath(resolved, "pluginkit") {
					violations = append(violations, fmt.Sprintf("%s:%d go.mod replace points to forbidden outer directory %q (%q; only sdk/go and pluginkit are allowed)", rel, lineNo, resolved, target))
				}
			} else if reason := forbiddenExtensionGoModule(extID, target); reason != "" {
				violations = append(violations, fmt.Sprintf("%s:%d go.mod replace target %s", rel, lineNo, reason))
			}
		}
	}
	return violations
}

func TestTopLevelExtensionsIsolationRules(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("extensions/alpha/go.mod", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require (
	github.com/nwverse/persona/sdk/go v0.0.0
	github.com/nwverse/persona-extensions/pluginkit v0.0.0
	github.com/nwverse/persona/server v0.0.0
)

replace (
	github.com/nwverse/persona/sdk/go => ../../sdk/go
	github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit
	github.com/nwverse/persona-extensions/extensions/beta => ../beta
	example.com/outer => ../../tools
)
`)
	write("extensions/alpha/main.go", `package main

import (
	_ "github.com/nwverse/persona/sdk/go/ext"
	_ "github.com/nwverse/persona-extensions/pluginkit"
	_ "github.com/nwverse/persona/server/internal/hub"
	_ "github.com/nwverse/persona/integrations/runtime-sdk-go"
	_ "github.com/nwverse/persona-extensions/extensions/beta"
)
`)
	got := checkTopLevelExtensionDir(t, root, filepath.Join(root, "extensions", "alpha"), "alpha")
	joined := strings.Join(got, "\n")
	for _, want := range []string{
		"github.com/nwverse/persona/server/internal/hub",
		"github.com/nwverse/persona/integrations/runtime-sdk-go",
		`sibling extension "beta"`,
		`outer directory "tools"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected violation containing %q, got:\n%s", want, joined)
		}
	}
}
