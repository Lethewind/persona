package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

const workspaceDirectoryCacheTTL = 30 * time.Second

var errWorkspaceNotDirectory = errors.New("workspace path is not a directory")

type workspaceDirectoryEntry struct {
	cwd string
	at  time.Time
}

type workspaceDirectoryCache struct {
	sync.Mutex
	entries map[string]workspaceDirectoryEntry
}

// sessionWorkspaceCwd verifies physical directory identity without changing the
// runtime's original cwd. Cache both successful and failed lookups: offline
// transcripts and live sessions are listed every second, often sharing a cwd.
func (n *Node) sessionWorkspaceCwd(cwd string) string {
	path := n.resolvePath(cwd, "")
	if path == "" || inICloud(path) {
		return ""
	}
	c := &n.workspaceDirs
	c.Lock()
	defer c.Unlock()
	if entry, ok := c.entries[path]; ok && time.Since(entry.at) < workspaceDirectoryCacheTTL {
		return entry.cwd
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || inICloud(real) {
		real = ""
	} else if st, err := os.Stat(real); err != nil || !st.IsDir() {
		real = ""
	}
	// The catalog of recent session directories is bounded; discard old entries
	// if a long-lived node has visited more paths than the recent inventory holds.
	if c.entries == nil || len(c.entries) >= 512 {
		c.entries = map[string]workspaceDirectoryEntry{}
	}
	c.entries[path] = workspaceDirectoryEntry{cwd: real, at: time.Now()}
	return real
}

// cachedSessionWorkspaceCwd is sessionWorkspaceCwd's last answer for cwd, however old, without reading the
// filesystem: "" when nothing was cached (#29180, personal_folders.go).
func (n *Node) cachedSessionWorkspaceCwd(cwd string) string {
	path := n.resolvePath(cwd, "")
	if path == "" || inICloud(path) {
		return ""
	}
	c := &n.workspaceDirs
	c.Lock()
	defer c.Unlock()
	return c.entries[path].cwd
}

// fillSpaceDirectories uses actual pane directories only when they agree. A
// workspace may contain panes opened in unrelated folders, so no root is guessed.
func fillSpaceDirectories(spaces []host.Space, panes []host.Agent) {
	dirs := map[string]string{}
	conflict := map[string]bool{}
	for _, p := range panes {
		if p.Cwd == "" {
			continue
		}
		if old := dirs[p.WorkspaceID]; old != "" && old != p.Cwd {
			conflict[p.WorkspaceID] = true
		}
		dirs[p.WorkspaceID] = p.Cwd
	}
	for i := range spaces {
		if spaces[i].Cwd == "" && !conflict[spaces[i].ID] {
			spaces[i].Cwd = dirs[spaces[i].ID]
		}
	}
}

// listWorkspaces is the machine's workspace catalog: native desktop projects, each terminal host's workspaces, and
// those of each engine runtime that keeps workspaces of its own (Paseo's, runtimeworkspaces.go), with or without sessions.
func (n *Node) listWorkspaces(ctx context.Context) (proto.WorkspacesResponse, error) {
	out := proto.WorkspacesResponse{Workspaces: []proto.Workspace{}}
	desktop, desktopSources, desktopErrors := n.desktopWorkspaces()
	out.Workspaces = append(out.Workspaces, desktop...)
	out.Errors = append(out.Errors, desktopErrors...)
	hs := n.hosts.All()
	runtimes, runtimeEngine := n.catalogRuntimes()
	if len(hs) == 0 && !runtimeEngine && desktopSources == 0 && len(desktopErrors) == 0 {
		return out, fmt.Errorf("unsupported: this node has no workspace host")
	}
	var failures []error
	for _, failure := range desktopErrors {
		failures = append(failures, fmt.Errorf("%s workspaces: %s", failure.Source, failure.Error))
	}
	succeeded := desktopSources
	untimed := map[int]bool{} // the rows a host pinned with no pin time (Orca's), by place in out.Workspaces
	for _, h := range hs {
		var spaces []host.Space
		var err error
		// Classic herdr's launcher listing predates snapshot support. Prefer the
		// full layout for its pane directories, keeping workspace.list as fallback.
		if classic, ok := h.(*herdrHost); ok {
			if l, e := h.Snapshot(ctx); e == nil && l != nil {
				spaces = l.Spaces
			} else {
				spaces, err = classic.Spaces(ctx)
			}
		} else if lister, ok := h.(host.SpaceLister); ok {
			spaces, err = lister.Spaces(ctx)
		} else {
			var l *host.Layout
			l, err = h.Snapshot(ctx)
			if err == nil && l != nil {
				spaces = l.Spaces
			} else if err == nil {
				err = fmt.Errorf("unsupported: host returned no workspace layout")
			}
		}
		if errors.Is(err, host.ErrNotRunning) {
			// Not running on this computer (Orca not started, no botmux daemon): it has no workspaces, as in the agents
			// list. Not a source error the board should show.
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s workspaces: %w", h.Kind(), err))
			out.Errors = append(out.Errors, proto.WorkspaceSourceError{Source: h.Kind(), Error: err.Error()})
			continue
		}
		succeeded++
		seen := map[string]bool{}
		for _, s := range spaces {
			if s.ID == "" || seen[s.ID] {
				continue
			}
			if homeSpaceCandidate(h, s) {
				// The home space (or another workspace labelled as it is, which could take over from it) keeps the
				// user's own shells, not a folder an Agent works in: no row, so the Agents workspace tree, the board and
				// the task pickers neither show nor offer it, as the automatic placements leave it out (panes_home.go).
				// herdr's own "~" workspace is an ordinary one and keeps its row.
				continue
			}
			seen[s.ID] = true
			if s.Pinned {
				untimed[len(out.Workspaces)] = true
			}
			out.Workspaces = append(out.Workspaces, proto.Workspace{ID: s.ID, Source: h.Kind(), SourceID: s.ID,
				Title: firstOf(s.DisplayName, s.Label), Cwd: n.catalogDir(s.Cwd), Branch: s.Branch, Online: true, Available: true,
				ParentSourceID: s.ParentID, Index: s.Number,
				ProjectID: s.ProjectID, ProjectName: s.ProjectName, ProjectPath: s.ProjectPath, IsMain: s.IsMain,
				Unread: s.Unread, SidebarStatus: s.SidebarStatus, WorkspaceKind: s.WorkspaceKind, Head: s.Head})
		}
	}
	for _, h := range runtimes {
		succeeded++
		out.Workspaces = append(out.Workspaces, n.runtimeWorkspaceRows(h)...)
	}
	if succeeded == 0 && len(failures) > 0 {
		// Every source that runs here failed: an error, not an empty catalog.
		return proto.WorkspacesResponse{}, errors.Join(failures...)
	}
	rankNativePins(out.Workspaces, untimed, n.defaultKind())
	return out, nil
}

// rankNativePins numbers the catalog's natively pinned workspaces 1, 2, … (PinOrder) in the order the Agents workspace
// tree shows them, so that every client reads one order instead of working it out (docs/protocol/protocol.md
// "Workspace catalog lineage (#1399)"): the pins of the computer's default engine (first) come first, then each other
// source's, in the order the catalog lists the sources; within a source, a pin with a time (Paseo's pinned_at) newest
// first, then the pins with none (Orca's: untimed, by place in rows) in the order the host lists them (worktree.ps).
// Pins are only read here: nothing changes either app's.
func rankNativePins(rows []proto.Workspace, untimed map[int]bool, first string) {
	type pin struct {
		row, source int
		at          time.Time
		timed       bool
	}
	sources := map[string]int{}
	var pins []pin
	for i := range rows {
		rows[i].PinOrder = 0
		at, err := time.Parse(time.RFC3339Nano, rows[i].PinnedAt)
		timed := err == nil && !at.IsZero()
		if !timed && !untimed[i] {
			continue
		}
		place, ok := sources[rows[i].Source]
		if !ok {
			place = len(sources) + 1
			sources[rows[i].Source] = place
		}
		if rows[i].Source == first {
			place = 0
		}
		pins = append(pins, pin{row: i, source: place, at: at, timed: timed})
	}
	slices.SortStableFunc(pins, func(a, b pin) int {
		switch {
		case a.source != b.source:
			return cmp.Compare(a.source, b.source)
		case a.timed != b.timed:
			if a.timed {
				return -1
			}
			return 1
		case a.timed:
			return b.at.Compare(a.at)
		}
		return 0 // the host's own order: the catalog's
	})
	for i, p := range pins {
		rows[p.row].PinOrder = i + 1
	}
}

// workspaceDirectoryFromHandle lets tests exercise the fallback without a Windows junction.
var workspaceDirectoryFromHandle = openWorkspaceDirectory

// resolveWorkspace validates a directory binding on the machine that owns it.
// It performs no host, terminal, agent, or Git operations. The id is the physical path; so is the cwd, unless terminal
// asks for the spelling an Agent is started in: the home's own spelling of that directory when the home is a link
// (visiblePath), since a terminal in a container that mounts the home at $HOME has no directory under the home's real
// path (#10365). The hub compares task folders with the home's two spellings folded (node.info home_real), so either
// names the same folder there. For a terminal it also makes the git links of the linked worktree the directory is in
// portable (portableWorktreeLinks: files only, no git run), as a checkout made before, or by git on the host, still
// names the real path.
func (n *Node) resolveWorkspace(asked string, terminal bool) (proto.Workspace, error) {
	path := n.resolvePath(asked, "")
	if path == "" {
		return proto.Workspace{}, fmt.Errorf("workspace path must be an absolute directory or ~/ path")
	}
	if inICloud(path) {
		return proto.Workspace{}, fmt.Errorf("iCloud Drive files are not readable remotely")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = workspaceDirectoryFromHandle(path)
		if real == "" {
			return proto.Workspace{}, fmt.Errorf("resolve workspace directory: %w", err)
		}
	}
	if inICloud(real) {
		return proto.Workspace{}, fmt.Errorf("iCloud Drive files are not readable remotely")
	}
	st, err := os.Stat(real)
	if err != nil {
		return proto.Workspace{}, fmt.Errorf("stat workspace directory: %w", err)
	}
	if !st.IsDir() {
		return proto.Workspace{}, errWorkspaceNotDirectory
	}
	cwd := real
	if terminal {
		cwd = n.visiblePath(real)
		if top := localws.WorktreeTop(real); top != "" {
			n.localWorkspace().PortableWorktreeLinks(top)
		}
	}
	return proto.Workspace{ID: real, Source: "directory", SourceID: real, Title: filepath.Base(real),
		Cwd: cwd, Online: true, Available: true}, nil
}
