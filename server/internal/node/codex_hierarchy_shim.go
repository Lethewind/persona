package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) projectRoots() *codexhierarchy.ProjectRoots {
	return codexhierarchy.SharedProjectRoots(func(clean string) (string, string) {
		return codexhierarchy.ResolveRoot(clean, realPath, git)
	})
}

func (n *Node) codexProjectRoot(cwd string, cache map[string]string) string {
	return n.projectRoots().Resolve(cwd, cache)
}

// decorateCodexSessionIn supplies node-owned origin/App facts to the hierarchy
// and space decoration rules in codexhierarchy.
func (n *Node) decorateCodexSessionIn(s *proto.Session, src codexSource, legacy string, projects map[string]string, pass *codexRound) {
	origin := codexThreadOriginIn(src, pass)
	app := pass.appState(src.home)
	_, hasAppRow := codexAppThreadOfIn(src, pass.rolloutFacts())
	appListed := app.listed(src.thread)
	var placement *codexhierarchy.AppPlacement
	if app != nil {
		placement = codexhierarchy.NewAppPlacement(app.assigned, app.projects, app.order, app.projectless, &app.folderOnce, &app.folderIndex)
	}
	facts := codexhierarchy.NewSessionFacts(src.home, src.thread, legacy, origin, hasAppRow, appListed, placement)
	codexhierarchy.DecorateSession(s, facts, projects, n.codexProjectRoot, codexDesktopProjectID)
}

// programRun: a one-shot run a program started (`codex exec`, an SDK; an evaluation opens dozens at once, #2131),
// known only from its rollout: not one of the user's agents. A thread a shared app-server holds is drivable and stays,
// as does a run the Codex App lists in its sidebar.
func (n *Node) programRun(id string, src codexSource, pass *codexRound) bool {
	if src.path == "" || !readCodexOriginIn(src.path, pass).Exec() {
		return false
	}
	if _, _, err := n.codexOwner(id); err != errCodexNoOwner {
		return false
	}
	return !codexDesktopChatIn(src, pass)
}
