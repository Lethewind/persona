package node

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/proto"
)

// projectSpace prefixes the space of a repository's desktop-app sessions on a
// computer, shared by Codex and Claude desktop projects. Clients remember it.
const projectSpace = "codex-project:"

// One folder, one space (#13533). Each way an Agent runs names its space its own way: a terminal host by its workspace
// (herdr's w1), the desktop apps by their project (projectSpace), a runtime with no workspaces of its own by its
// directory (agy, DSH, opencode outside a terminal: space_id is the directory). The hub and every client group a
// computer's sessions by space_id, so a folder whose Agents ran in herdr, in the Claude desktop app and on the agy
// runtime was three projects with one name. Once the list is built, every session whose space only stands for a folder
// (spaceFolder) is put in that folder's space on this computer: the terminal workspace rooted in it (folderWorkspaces),
// else the folder's own, projectSpace and the folder's physical path. A session keeps its space_kind, which says what
// it runs in; only its place changes. Folders are compared by their physical paths (sessionWorkspaceCwd: symbolic links
// resolved, as a home on another volume is reached), and a folder this computer does not have (a daemon's on another
// machine, a folder removed since) keeps the space its session named.

// codexAppKind is the space_kind of the Codex App's chats (decorateCodexSessionIn): its projects have names and an order of
// their own, which the folder's own space keeps.
const codexAppKind = "codex_app"

// spaceFolder is the folder s's space stands for: a desktop app's project (projectSpace and its root), or the directory a
// runtime that keeps no workspaces names its space by. "" for a space a host keeps (a terminal host's workspace, an
// engine's project: Paseo, Cindy, T3 Code), for no space, and for the assistant's own conversations, which are in no
// project (fillGitPlace).
func spaceFolder(s *proto.Session) string {
	if s.Assistant || s.SpaceID == "" {
		return ""
	}
	dir, project := strings.CutPrefix(s.SpaceID, projectSpace)
	if !project {
		if _, engine := engineRuntimes[s.SourceInstanceID]; s.SourceKind != proto.SourceRuntime || engine {
			return ""
		}
	}
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}

// folderWorkspace is a workspace of the terminal host of kind.
type folderWorkspace struct {
	kind  string
	space host.Space
}

// terminalWorkspaces are the workspaces the terminal hosts' last snapshots say a directory of, but the home space,
// whose shells may have gone anywhere (panes_home.go): it is no folder's space.
func (n *Node) terminalWorkspaces() []folderWorkspace {
	var out []folderWorkspace
	for kind, l := range n.panes.View().Layouts() {
		h := n.hosts.Get(kind)
		for w := range l.SpaceValues() {
			if w.Cwd != "" && !homeSpaceCandidate(h, w) {
				out = append(out, folderWorkspace{kind, w})
			}
		}
	}
	return out
}

// joinFolderSpaces puts each session of list whose space stands for a folder in that folder's space (placeInFolders).
// A list with no such session is left as it is, with nothing looked up. agents are the live agents by session id: a
// row with none whose folder is a macOS personal folder reads nothing there (listedFolderDir, #29180).
func (n *Node) joinFolderSpaces(list []proto.Session, agents map[string]host.Agent) {
	workspaces := n.terminalWorkspaces()
	for i := range list { // by index: a range value copies every (large) session it passes
		if spaceFolder(&list[i]) != "" {
			rowDir := func(s *proto.Session, folder string) string {
				_, live := agents[s.SessionID]
				return n.listedFolderDir(s, live, folder)
			}
			placeInFolders(list[i:], workspaces, n.defaultKind(), n.sessionWorkspaceCwd, rowDir)
			break
		}
	}
	isExited := func(id string) bool {
		return n.codices != nil && n.codices.exits.IsExited(id)
	}
	codexhierarchy.ClearSpacesFor(list, isExited)
	if len(workspaces) == 0 || !codexhierarchy.HasUnplacedRunningCodexRoot(list, isExited) {
		return
	}
	herdrSpaces := make([]codexhierarchy.HerdrSpace, 0, len(workspaces))
	for _, w := range workspaces {
		herdrSpaces = append(herdrSpaces, codexhierarchy.NewHerdrSpace(w.kind, w.space.ID, w.space.Label, w.space.Cwd, w.space.ParentID, w.space.Number))
	}
	memo := make(map[string]string, len(herdrSpaces)+4)
	resolveCached := func(p string) string {
		if dir, ok := memo[p]; ok {
			return dir
		}
		dir := n.sessionWorkspaceCwd(p)
		memo[p] = dir
		return dir
	}
	codexhierarchy.AssociateHerdrSpaces(list, herdrSpaces, n.home, resolveCached, isExited)
	codexhierarchy.ClearSpacesFor(list, isExited)
}

func placeInFolders(list []proto.Session, workspaces []folderWorkspace, def string, physical func(string) string,
	rowDir func(*proto.Session, string) string) {
	ws := make([]codexhierarchy.FolderWorkspace, 0, len(workspaces))
	for _, w := range workspaces {
		ws = append(ws, codexhierarchy.NewFolderWorkspace(w.kind, w.space))
	}
	codexhierarchy.PlaceInFolders(list, ws, def, projectSpace, dirSpace, codexAppKind,
		physical, rowDir, spaceFolder, codexdesktop.FolderKey, orcahost.StandsForFolder)
}
