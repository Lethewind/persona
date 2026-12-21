package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
)

// Native project metadata is read to place new desktop chats in an existing
// project. Persona does not write the desktop project's database or sidebar state.
// The pagination, most-specific-root selection and alias parsing rules live in
// agentexec/codex/codexdesktop (W10-1a2); these node aliases are the wire
// adapters the app-server call and codexapp_new wiring use.
type codexDesktopProject = codexdesktop.Project
type codexDesktopProjectRoot = codexdesktop.ProjectRoot

// listCodexDesktopProjects reads every page in the app-server's position order.
func listCodexDesktopProjects(call codexAppCall) ([]codexDesktopProject, error) {
	return codexdesktop.ListProjects(func(method string, params any, result any) error {
		return call(method, params, result)
	})
}

// codexDesktopProjectIDForDir selects the most specific registered root.
func codexDesktopProjectIDForDir(projects []codexDesktopProject, cwd string) string {
	return codexdesktop.ProjectIDForDir(projects, cwd, realPath)
}

// readCodexProjectSelection is a read-only snapshot seam for selection tests.
var readCodexProjectSelection = codexDesktopProjectSnapshot

// codexProjectSnapshotView adapts the appdb snapshot to the core parser's
// minimal id-set contract.
type codexProjectSnapshotView struct{ snap codexProjectSnapshot }

func (v codexProjectSnapshotView) ProjectIDs() map[string]struct{} {
	ids := v.snap.Projects()
	out := make(map[string]struct{}, len(ids))
	for id := range ids {
		out[id] = struct{}{}
	}
	return out
}

func (v codexProjectSnapshotView) NativeProjectIDs() map[string]string {
	return v.snap.NativeProjectIDs()
}

// parseCodexDesktopProjectID resolves a catalog source id to the current home's
// native API id. Migrated projects keep their legacy catalog identity, so a
// verified native-to-legacy alias must be reversed before using projectId.
func parseCodexDesktopProjectID(home, sourceID string) (string, error) {
	return codexdesktop.ParseProjectID(
		home, sourceID,
		func(h string) string { return canonicalCodexHome(h, "") },
		func(h, id string) string { return codexDesktopProjectID(h, id) },
		func(h string) (codexdesktop.ProjectSnapshot, error) {
			snap, err := readCodexProjectSelection(h)
			if err != nil {
				return nil, err
			}
			return codexProjectSnapshotView{snap: snap}, nil
		},
	)
}

// selectCodexDesktopProject never substitutes another project for an explicit
// selection, even if multiple projects share a directory.
func selectCodexDesktopProject(projects []codexDesktopProject, cwd, projectID string) (string, error) {
	return codexdesktop.SelectProject(projects, cwd, projectID, realPath)
}
