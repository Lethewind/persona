package codexhierarchy

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ProjectSpace prefixes the space of a repository's desktop-app sessions on a
// computer, shared by Codex and Claude desktop projects.
const projectSpace = "codex-project:"

// AppPlacement is one home's native project/sidebar projection used while
// decorating Codex rows. It is immutable after construction.
type AppPlacement struct {
	assigned    map[string]string
	projects    map[string]appdb.CodexAppProject
	projectless map[string]bool
	order       []string
	folderOnce  *sync.Once
	folders     *codexdesktop.FolderIndex
}

// NewAppPlacement builds the folder/name/order projection once per list pass.
func NewAppPlacement(assigned map[string]string, projects map[string]appdb.CodexAppProject,
	order []string, projectless map[string]bool, folderOnce *sync.Once, folders *codexdesktop.FolderIndex) *AppPlacement {
	return &AppPlacement{
		assigned: assigned, projects: projects, projectless: projectless, order: order,
		folderOnce: folderOnce, folders: folders,
	}
}

func (a *AppPlacement) project(thread, cwd string) (id, name string) {
	if a == nil {
		return "", ""
	}
	return codexdesktop.MatchProject(a.assigned, a.projects, thread, cwd)
}

func (a *AppPlacement) inNoProject(thread string) bool {
	return a != nil && a.projectless[thread]
}

func (a *AppPlacement) folderName(root string) string {
	if a == nil || root == "" {
		return ""
	}
	a.folderOnce.Do(func() { *a.folders = codexdesktop.NewFolderIndex(a.order, a.projects) })
	return a.folders.Name(root)
}

func (a *AppPlacement) folderPlace(root string) int {
	if a == nil || root == "" {
		return 0
	}
	a.folderOnce.Do(func() { *a.folders = codexdesktop.NewFolderIndex(a.order, a.projects) })
	return a.folders.Place(root)
}

// SessionFacts identifies one Codex source and its origin for decoration.
type SessionFacts struct {
	home      string
	thread    string
	legacy    string
	origin    codexdesktop.Origin
	hasAppRow bool
	appListed bool
	app       *AppPlacement
}

// NewSessionFacts captures the node-owned source, origin and App facts for one row.
func NewSessionFacts(home, thread, legacy string, origin codexdesktop.Origin, hasAppRow, appListed bool, app *AppPlacement) SessionFacts {
	return SessionFacts{home: home, thread: thread, legacy: legacy, origin: origin,
		hasAppRow: hasAppRow, appListed: appListed, app: app}
}

// DecorateSession places a thread's row and names its source. resolveRoot is
// the node's TTL-backed repository-root lookup; desktopProjectID preserves the
// existing home-scoped native project identity.
func DecorateSession(s *proto.Session, facts SessionFacts, projects map[string]string,
	resolveRoot func(string, map[string]string) string,
	desktopProjectID func(home, id string) string) {
	origin := facts.origin
	s.ParentThreadID = firstNonEmpty(s.ParentThreadID, origin.Parent())
	s.IsSubagent = s.IsSubagent || origin.Sub() || s.ParentThreadID != ""
	if origin.Started() != nil && s.Hierarchy == nil {
		s.Hierarchy = origin.Started() // shares immutable cached StartedAt + AgentIntroduced (#5120, #19545)
	}
	if (s.IsSubagent || origin.AgentCreated() || origin.Exec()) && !s.AgentIntroduced() {
		s.SetAgentIntroduced(true)
	}
	if s.ParentThreadID != "" {
		s.ParentSessionID = codexhome.SourceID(facts.home, s.ParentThreadID, facts.legacy)
	}
	if s.IsSubagent && origin.Root() != "" && origin.Root() != facts.thread {
		s.RootSessionID = codexhome.SourceID(facts.home, origin.Root(), facts.legacy)
	}
	if s.IsSubagent {
		s.Capabilities.Send, s.Capabilities.Attach, s.Capabilities.Interrupt = false, false, false
		s.Capabilities.Rewind = proto.CanModes(false)
		s.Capabilities.EditInPlace = false
	}
	if !desktopOriginThread(origin, facts) {
		// An App chat whose rollout is gone is grouped as one with a rollout.
		if !facts.hasAppRow {
			return
		}
	}
	s.AgentName, s.AgentSurface = "Codex App", transcript.SurfaceDesktop
	app := facts.app
	s.SpaceKind = "codex_app"
	chat := facts.thread
	if s.IsSubagent {
		chat = firstNonEmpty(origin.Root(), s.ParentThreadID, chat)
	}
	cwd := s.Cwd
	if pid, _ := app.project(chat, cwd); pid != "" {
		project := app.projects[pid]
		roots := project.RootPaths()
		if len(roots) == 1 && filepath.IsAbs(roots[0]) {
			cwd = roots[0]
		}
	}
	s.RepoRoot = resolveRoot(cwd, projects)
	if app != nil && !app.inNoProject(chat) {
		if pid := app.assigned[chat]; pid != "" {
			if p, ok := app.projects[pid]; ok {
				s.SpaceID = desktopProjectID(facts.home, pid)
				s.SpaceName = strings.TrimSpace(p.Name())
				if s.SpaceName == "" && s.RepoRoot != "" {
					s.SpaceName = filepath.Base(s.RepoRoot)
				}
				s.SpaceName = firstNonEmpty(s.SpaceName, "Codex project")
				s.SpaceIndex = int32(slices.Index(app.order, pid) + 1)
				return
			}
		}
	}
	// A chat the App keeps in no project is under "Codex chats", as the App's
	// sidebar lists it, whatever folder the App made for it. A subagent goes by
	// its chat, but not when the chat is not listed.
	if s.RepoRoot != "" && !app.inNoProject(chat) {
		s.SpaceID, s.SpaceName = projectSpace+s.RepoRoot, firstNonEmpty(app.folderName(s.RepoRoot), filepath.Base(s.RepoRoot))
		s.SpaceIndex = int32(app.folderPlace(s.RepoRoot))
	} else {
		s.SpaceID, s.SpaceName = "codex-chats:"+facts.home, "Codex 对话" // i18n-ignore: hub rewrites the original product label
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// desktopOriginThread uses the same ambiguous-stamp corroboration as the node
// flow: a desktop origin, or a shared stamp listed in the App sidebar.
func desktopOriginThread(o codexdesktop.Origin, facts SessionFacts) bool {
	return o.Desktop() || o.SharedStamp() && facts.appListed
}
