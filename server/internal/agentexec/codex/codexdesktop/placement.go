package codexdesktop

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// Placement resolves how an App thread's turn status is presented in the
// session list after its rollout is read. The node owns the rollout read,
// unread map and archive lookup; this applies the deterministic display rules.
type Placement struct {
	status          string
	enableInterrupt bool
}

// ResolvePlacement returns the displayed status and whether the phone may
// interrupt a working turn. done is the rollout-derived status; the remaining
// facts describe the App's read/archive state and the session's capabilities.
func ResolvePlacement(done string, subagent, appKnown, unread, archived, hasSend bool) Placement {
	p := Placement{status: done}
	if done == proto.StatusDone && (subagent || !appKnown || !unread || archived) {
		// A subagent's finished turn is idle; a looked-at or archived App chat is idle too.
		p.status = proto.StatusIdle
	}
	p.enableInterrupt = done == proto.StatusWorking && !subagent && hasSend
	return p
}

// Status is the final displayed status.
func (p Placement) Status() string { return p.status }

// EnableInterrupt reports whether the session should expose the stop action.
func (p Placement) EnableInterrupt() bool { return p.enableInterrupt }

// SlotSessions numbers each desktop project's threads newest first (thread ids
// are time-ordered), as the App lists them. The list is sorted by session id,
// oldest first; only codex_app rows are numbered.
func SlotSessions(list []proto.Session) {
	next := map[string]int{}
	for i := len(list) - 1; i >= 0; i-- {
		s := &list[i]
		if s.SpaceKind != "codex_app" {
			continue
		}
		s.SlotIndex = int32(next[s.SpaceID])
		next[s.SpaceID]++
	}
}

// FolderKey normalizes a project folder for comparison: Windows paths do not
// tell case apart, and the verbatim prefix is stripped before the key is taken.
func FolderKey(p string) string {
	p = localpath.StripWinExtendedPath(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// PathWithin reports whether dir is inside root (or equal to it).
func PathWithin(dir, root string) bool { return localpath.Within(dir, root) }

// ResolvedFolderKey resolves p's symlinks as far as they exist and keys the
// result for folder comparison, so two spellings of one place compare equal.
func ResolvedFolderKey(p string) string {
	return FolderKey(localpath.ResolveExisting(filepath.Clean(p), filepath.EvalSymlinks))
}

// MatchProject names the App project a thread is listed under: the one it was
// put in, else the one whose root holds its cwd. The longest matching root
// wins when several projects share a folder tree.
func MatchProject(assigned map[string]string, projects map[string]appdb.CodexAppProject, thread, cwd string) (id, name string) {
	if pid := assigned[thread]; pid != "" {
		if p, ok := projects[pid]; ok && p.Name() != "" {
			return pid, p.Name()
		}
	}
	best := ""
	for pid, p := range projects {
		for _, root := range p.RootPaths() {
			root = filepath.Clean(localpath.StripWinExtendedPath(root))
			if PathWithin(cwd, root) && len(root) > len(best) {
				best, id, name = root, pid, p.Name()
			}
		}
	}
	return id, name
}

// FolderIndex is the App sidebar's folder → name/order projection, built once
// from the project catalog and the sidebar's project order. The zero value is
// empty. Fields are unexported so the library adds no exported-field record.
type FolderIndex struct {
	names  map[string]string
	places map[string]int
}

// NewFolderIndex builds the folder index. order is the App's project ids in
// sidebar order; projects is the native catalog (id → project).
func NewFolderIndex(order []string, projects map[string]appdb.CodexAppProject) FolderIndex {
	idx := FolderIndex{names: map[string]string{}, places: map[string]int{}}
	place := map[string]int{}
	for i, id := range order {
		if _, ok := place[id]; !ok {
			place[id] = i + 1
		}
	}
	for id, p := range projects {
		name := strings.TrimSpace(p.Name())
		for _, r := range p.RootPaths() {
			r = localpath.StripWinExtendedPath(r)
			if !filepath.IsAbs(r) {
				continue
			}
			k := ResolvedFolderKey(r)
			if old, ok := idx.names[k]; name != "" && (!ok || name < old) {
				idx.names[k] = name
			}
			if i := place[id]; i > 0 && (idx.places[k] == 0 || i < idx.places[k]) {
				idx.places[k] = i
			}
		}
	}
	return idx
}

// Name returns the App's name for the project whose folder is root, "" when no
// project of the App has that folder. Of two projects with the same folder the
// name that sorts first wins.
func (x FolderIndex) Name(root string) string {
	if root == "" {
		return ""
	}
	return x.names[FolderKey(root)]
}

// Place returns the folder's 1-based place in the App's project order, 0 when
// no ordered project has that folder.
func (x FolderIndex) Place(root string) int {
	if root == "" {
		return 0
	}
	return x.places[FolderKey(root)]
}
