package codexdesktop

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Project selection suite moved from the node root codex_projects_test.go
// (#33387, W10-1a2). Pagination, most-specific-root selection, exact-selection
// and native-alias parsing are node-free rules now owned by codexdesktop; the
// node keeps the app-server call and the appdb snapshot adapter.

func projectReply(result any, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, result)
}

type fakeProjectSnapshot struct {
	projects       map[string]struct{}
	nativeToLegacy map[string]string
}

func (s fakeProjectSnapshot) ProjectIDs() map[string]struct{} { return s.projects }
func (s fakeProjectSnapshot) NativeProjectIDs() map[string]string {
	return s.nativeToLegacy
}

func TestCodexDesktopProjectsListPages(t *testing.T) {
	calls := 0
	projects, err := ListProjects(func(method string, params any, result any) error {
		calls++
		if method != "project/list" {
			t.Fatalf("unexpected method %q", method)
		}
		p := params.(projectPageParams)
		if p.Limit != 100 || p.SortKey != "position" {
			t.Fatalf("params = %#v", p)
		}
		cursor := p.Cursor
		switch calls {
		case 1:
			if cursor != nil {
				t.Fatal("the first page has a cursor")
			}
			return projectReply(result, map[string]any{"data": []any{map[string]any{"id": "first", "name": "Empty", "roots": []any{}}}, "nextCursor": "next"})
		case 2:
			if cursor == nil || *cursor != "next" {
				t.Fatalf("cursor = %v", cursor)
			}
			return projectReply(result, map[string]any{"data": []any{map[string]any{"id": "first"}, map[string]any{"id": "second", "name": "Project"}}, "nextCursor": nil})
		default:
			t.Fatalf("unexpected page %d", calls)
			return nil
		}
	})
	if err != nil || len(projects) != 2 || projects[0].Name() != "Empty" || projects[1].ID() != "second" {
		t.Fatalf("projects = %+v, %v", projects, err)
	}
}

func TestCodexDesktopProjectsListRejectsBrokenPagination(t *testing.T) {
	for _, name := range []string{"repeated cursor", "empty cursor", "missing project id", "server error"} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			_, err := ListProjects(func(_ string, _ any, result any) error {
				calls++
				switch name {
				case "server error":
					return errors.New("project/list unsupported")
				case "missing project id":
					return projectReply(result, map[string]any{"data": []any{map[string]string{"name": "Invalid"}}})
				case "empty cursor":
					return projectReply(result, map[string]any{"data": []any{}, "nextCursor": ""})
				default:
					return projectReply(result, map[string]any{"data": []any{}, "nextCursor": "same"})
				}
			})
			if err == nil || calls > 2 {
				t.Fatalf("calls = %d, error = %v", calls, err)
			}
		})
	}
}

func TestCodexDesktopProjectForDirectory(t *testing.T) {
	base := t.TempDir()
	root, nested := filepath.Join(base, "app"), filepath.Join(base, "app", "module")
	real := func(p string) string { return p }
	projects := []Project{
		NewProject("broad", "", []ProjectRoot{NewProjectRoot(root)}, 1),
		NewProject("nested-later", "", []ProjectRoot{NewProjectRoot(nested)}, 2),
		NewProject("nested-first", "", []ProjectRoot{NewProjectRoot(nested)}, 0),
		NewProject("invalid", "", []ProjectRoot{NewProjectRoot("relative")}, 0),
	}
	for _, tc := range []struct{ dir, want string }{
		{root, "broad"},
		{filepath.Join(nested, "src"), "nested-first"},
		{filepath.Join(base, "app-other"), ""},
		{"relative", ""},
	} {
		if got := ProjectIDForDir(projects, tc.dir, real); got != tc.want {
			t.Errorf("project for %q = %q, want %q", tc.dir, got, tc.want)
		}
	}
	if runtime.GOOS == "windows" {
		if got := ProjectIDForDir(projects, strings.ToUpper(filepath.Join(nested, "src")), real); got != "nested-first" {
			t.Fatalf("Windows case-insensitive project = %q", got)
		}
	}
}

func TestParseCodexDesktopProjectIDUsesVerifiedNativeAliases(t *testing.T) {
	home := t.TempDir()
	canonicalHome := func(string) string { return home }
	prefix := func(h, id string) string { return "codex-project:" + h + ":" + id }
	snapshotFor := func(snap ProjectSnapshot) func(string) (ProjectSnapshot, error) {
		return func(string) (ProjectSnapshot, error) { return snap, nil }
	}
	snap := fakeProjectSnapshot{
		projects:       map[string]struct{}{"legacy": {}, "native-only": {}, "old-only": {}},
		nativeToLegacy: map[string]string{"native": "legacy", "native-only": "native-only"},
	}
	for _, tc := range []struct{ source, want string }{
		{"", ""},
		{prefix(home, "legacy"), "native"},
		{prefix(home, "native"), "native"},
		{prefix(home, "native-only"), "native-only"},
	} {
		got, err := ParseProjectID(home, tc.source, canonicalHome, prefix, snapshotFor(snap))
		if err != nil || got != tc.want {
			t.Errorf("parse %q = %q, %v; want %q", tc.source, got, err, tc.want)
		}
	}
	for _, id := range []string{"old-only", "missing", " "} {
		if _, err := ParseProjectID(home, prefix(home, id), canonicalHome, prefix, snapshotFor(snap)); err == nil {
			t.Errorf("accepted unavailable selection %q", id)
		}
	}
	otherPrefix := func(h, id string) string {
		if h == filepath.Join(home, "other") {
			return "codex-project:" + h + ":" + id
		}
		return prefix(h, id)
	}
	if _, err := ParseProjectID(home, otherPrefix(filepath.Join(home, "other"), "native"), canonicalHome, otherPrefix, snapshotFor(snap)); err == nil {
		t.Fatal("accepted another Codex profile")
	}
	if _, err := ParseProjectID(home, prefix(home, "native"), canonicalHome, prefix, func(string) (ProjectSnapshot, error) {
		return nil, errors.New("snapshot unavailable")
	}); err == nil {
		t.Fatal("accepted unavailable snapshot")
	}
	ambiguous := fakeProjectSnapshot{
		projects:       map[string]struct{}{"legacy": {}},
		nativeToLegacy: map[string]string{"first": "legacy", "second": "legacy"},
	}
	if _, err := ParseProjectID(home, prefix(home, "legacy"), canonicalHome, prefix, snapshotFor(ambiguous)); err == nil {
		t.Fatal("accepted ambiguous native mappings")
	}
}

func TestSelectCodexDesktopProjectRespectsExactSelection(t *testing.T) {
	root := t.TempDir()
	real := func(p string) string { return p }
	projects := []Project{
		NewProject("first", "", []ProjectRoot{NewProjectRoot(root)}, 0),
		NewProject("second", "", []ProjectRoot{NewProjectRoot(root)}, 1),
	}
	if got, err := SelectProject(projects, root, "", real); err != nil || got != "first" {
		t.Fatalf("automatic selection = %q, %v", got, err)
	}
	if got, err := SelectProject(projects, filepath.Join(root, "src"), "second", real); err != nil || got != "second" {
		t.Fatalf("explicit selection = %q, %v", got, err)
	}
	for _, tc := range []struct{ cwd, id string }{
		{root, "missing"},
		{root + "-other", "second"},
		{"relative", "second"},
	} {
		if got, err := SelectProject(projects, tc.cwd, tc.id, real); err == nil || got != "" {
			t.Errorf("invalid selection %+v = %q, %v", tc, got, err)
		}
	}
}
