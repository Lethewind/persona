package node

import (
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
)

// listGOOS is the platform the session list's personal-folder rule applies on (tests replace it).
var listGOOS = runtime.GOOS

// inPersonalFolder reports whether path lies inside one of the folders macOS asks the user about before a program reads
// them (Desktop, Documents, Downloads; protectedDirs in files.go). It is the doctor's matcher (protectedFolderTop), so
// the list rule and the doctor report name the same folders; like it, it never touches the filesystem, so asking it
// cannot itself reach the folder.
func inPersonalFolder(goos, home, path string) bool {
	return goos == "darwin" && filepath.IsAbs(home) && filepath.IsAbs(path) && protectedFolderTop(path, home) != ""
}

// quietPersonalFolder: s is an offline or interrupted row with no live agent (live), and path, a folder the row names
// (its cwd, its space's folder), is a macOS personal folder (#29180). The list is built every second; reading such a
// folder for such a row would be Persona reading it in the background although nobody opened it, which can need the
// user's consent or wait on a consent dialog. So the list reads nothing there for the row: it keeps what it carries
// plus what earlier reads left in the caches (a live session in the same folder refreshes them). Live rows, other
// folders and other platforms are read as before; opening a folder or a file still goes through the normal paths,
// where macOS asks the user as usual.
func (n *Node) quietPersonalFolder(s *proto.Session, live bool, path string) bool {
	return !live && (s.Status == proto.StatusOffline || s.Status == proto.StatusInterrupted) &&
		inPersonalFolder(listGOOS, n.home, n.resolvePath(path, ""))
}

// enrichListedWorkspace runs fill, the optional workspace and Git enrichment of a listed row, unless the row's cwd is
// quiet (quietPersonalFolder): then only the caches' last answers apply, and no new read starts.
func (n *Node) enrichListedWorkspace(s *proto.Session, live bool, fill func()) {
	if !n.quietPersonalFolder(s, live, s.Cwd) {
		fill()
		return
	}
	s.WorkspaceCwd = n.cachedSessionWorkspaceCwd(s.Cwd)
	gitops.FillGitPlaceFromPeek(s)
}

// listedFolderDir is the physical path of folder, the folder s's space stands for, for joinFolderSpaces: the cache's
// last answer only ("" when none, so the row keeps the space it named) for a quiet row, else sessionWorkspaceCwd.
func (n *Node) listedFolderDir(s *proto.Session, live bool, folder string) string {
	if n.quietPersonalFolder(s, live, folder) {
		return n.cachedSessionWorkspaceCwd(folder)
	}
	return n.sessionWorkspaceCwd(folder)
}
