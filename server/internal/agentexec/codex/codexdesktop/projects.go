package codexdesktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Project is one native Codex Desktop project as returned by the app-server
// project/list page. Its fields stay unexported: the library package adds no
// exported-field record, and the node adapter builds it through NewProject.
type Project struct {
	id       string
	name     string
	roots    []ProjectRoot
	position int64
}

// ProjectRoot is one registered root directory of a Project.
type ProjectRoot struct {
	path string
}

// NewProject builds a Project from the app-server wire fields.
func NewProject(id, name string, roots []ProjectRoot, position int64) Project {
	return Project{id: id, name: name, roots: roots, position: position}
}

// NewProjectRoot builds a ProjectRoot.
func NewProjectRoot(path string) ProjectRoot { return ProjectRoot{path: path} }

// ID returns the native project id.
func (p Project) ID() string { return p.id }

// Name returns the project name.
func (p Project) Name() string { return p.name }

// Position returns the app-server ordering.
func (p Project) Position() int64 { return p.position }

// Roots returns the registered root directories.
func (p Project) Roots() []ProjectRoot { return p.roots }

// projectWire is the typed project/list item envelope.
type projectWire struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Roots    []projectRootWire `json:"roots"`
	Position int64             `json:"position"`
}

type projectRootWire struct {
	Path string `json:"path"`
}

// projectPageParams is the typed project/list request page.
type projectPageParams struct {
	Cursor  *string `json:"cursor"`
	Limit   int     `json:"limit"`
	SortKey string  `json:"sortKey"`
}

// ProjectCall performs one project/list page call into the supplied typed
// response. The node adapter supplies the app-server RPC call.
type ProjectCall func(method string, params any, result any) error

// ListProjects reads every page in the app-server's position order. A
// broken/repeated cursor is an error rather than an infinite startup loop.
func ListProjects(call ProjectCall) ([]Project, error) {
	var projects []Project
	var cursor *string
	seenCursors := map[string]bool{}
	seenIDs := map[string]bool{}
	for {
		var response struct {
			Data       []projectWire `json:"data"`
			NextCursor *string       `json:"nextCursor"`
		}
		if err := call("project/list", projectPageParams{Cursor: cursor, Limit: 100, SortKey: "position"}, &response); err != nil {
			return nil, err
		}
		for _, wire := range response.Data {
			if strings.TrimSpace(wire.ID) == "" {
				return nil, errors.New("project/list: project has no id")
			}
			if seenIDs[wire.ID] {
				continue
			}
			seenIDs[wire.ID] = true
			roots := make([]ProjectRoot, 0, len(wire.Roots))
			for _, root := range wire.Roots {
				roots = append(roots, NewProjectRoot(root.Path))
			}
			projects = append(projects, NewProject(wire.ID, wire.Name, roots, wire.Position))
		}
		if response.NextCursor == nil {
			return projects, nil
		}
		if len(seenCursors) >= 100 || *response.NextCursor == "" || seenCursors[*response.NextCursor] {
			return nil, errors.New("project/list: invalid or repeated pagination cursor")
		}
		seenCursors[*response.NextCursor] = true
		cursor = response.NextCursor
	}
}

// ProjectIDForDir selects the most specific registered root. Windows spelling
// differences and symlinks are normalized as for the desktop catalog; sibling
// names with a shared prefix do not match. No project is created here.
//
// realPath resolves symlinks the way the node's realPath seam does.
func ProjectIDForDir(projects []Project, cwd string, realPath func(string) string) string {
	if !filepath.IsAbs(cwd) {
		return ""
	}
	cwd = FolderKey(realPath(filepath.Clean(cwd)))
	var best Project
	bestRoot := ""
	for _, project := range projects {
		if project.id == "" {
			continue
		}
		for _, root := range project.roots {
			if !filepath.IsAbs(root.path) {
				continue
			}
			path := FolderKey(realPath(filepath.Clean(root.path)))
			if !PathWithin(cwd, path) {
				continue
			}
			if len(path) > len(bestRoot) || len(path) == len(bestRoot) &&
				(project.position < best.position || project.position == best.position && project.id < best.id) {
				best, bestRoot = project, path
			}
		}
	}
	return best.id
}

// SelectProject never substitutes another project for an explicit selection,
// even if multiple projects share a directory. Live API roots are checked
// immediately before thread/start so stale cards cannot misassign chats.
func SelectProject(projects []Project, cwd, projectID string, realPath func(string) string) (string, error) {
	if projectID == "" {
		return ProjectIDForDir(projects, cwd, realPath), nil
	}
	for _, project := range projects {
		if project.id != projectID {
			continue
		}
		if ProjectIDForDir([]Project{project}, cwd, realPath) == projectID {
			return projectID, nil
		}
		return "", errors.New("the selected directory is outside the selected Codex project's roots")
	}
	return "", errors.New("the selected Codex project is no longer available from the desktop project API")
}

// ProjectIDPrefix is the stable catalog source-id prefix for one home. It
// mirrors the node's "codex-project:" identity contract.
func ProjectIDPrefix(home string, homeTag func(string) string) string {
	return "codex-project:" + homeTag(home) + ":"
}

// ProjectSnapshot is the catalog view ParseProjectID needs from the appdb
// snapshot. Only the project id set and the native→legacy alias map matter;
// the node adapter supplies these from its appdb.Snapshot.
type ProjectSnapshot interface {
	ProjectIDs() map[string]struct{}
	NativeProjectIDs() map[string]string
}

// ParseProjectID resolves a catalog source id to the current home's native API
// id. Migrated projects keep their legacy catalog identity, so a verified
// native-to-legacy alias must be reversed before using projectId.
//
// canonicalHome resolves the home the node would canonicalize (its realPath
// seam); snapshot reads the catalog for that home.
func ParseProjectID(home, sourceID string, canonicalHome func(string) string, projectIDPrefix func(home, id string) string, snapshot func(home string) (ProjectSnapshot, error)) (string, error) {
	if sourceID == "" {
		return "", nil
	}
	canonical := canonicalHome(home)
	if canonical == "" {
		return "", errors.New("invalid Codex home for project selection")
	}
	id, ok := strings.CutPrefix(sourceID, projectIDPrefix(canonical, ""))
	if !ok && home != canonical {
		id, ok = strings.CutPrefix(sourceID, projectIDPrefix(home, ""))
	}
	if !ok || strings.TrimSpace(id) == "" {
		return "", errors.New("the selected Codex project belongs to a different profile or has an invalid identifier")
	}
	snap, err := snapshot(canonical)
	if err != nil {
		return "", fmt.Errorf("read selected Codex project: %w", err)
	}
	// A card created by Persona may still hold the native id after the desktop
	// migrates its catalog row to the equivalent legacy id.
	if _, exists := snap.NativeProjectIDs()[id]; exists {
		return id, nil
	}
	if _, exists := snap.ProjectIDs()[id]; !exists {
		return "", errors.New("the selected Codex project no longer exists")
	}
	nativeID := ""
	for native, canonicalID := range snap.NativeProjectIDs() {
		if canonicalID != id {
			continue
		}
		if nativeID != "" && nativeID != native {
			return "", errors.New("the selected Codex project has ambiguous native project mappings")
		}
		nativeID = native
	}
	if nativeID == "" {
		return "", errors.New("the selected legacy Codex project is not available through the desktop project API yet; open or update it in Codex first")
	}
	return nativeID, nil
}

// DecodeProjectList is a small typed helper used by adapters that already have
// raw page JSON; it keeps test fakes free of untyped maps in cores.
func DecodeProjectList(raw json.RawMessage) ([]Project, error) {
	var wire []projectWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, err
	}
	projects := make([]Project, 0, len(wire))
	for _, w := range wire {
		roots := make([]ProjectRoot, 0, len(w.Roots))
		for _, r := range w.Roots {
			roots = append(roots, NewProjectRoot(r.Path))
		}
		projects = append(projects, NewProject(w.ID, w.Name, roots, w.Position))
	}
	return projects, nil
}
