package node

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	codexProjectCacheTTL   = 30 * time.Second
	codexProjectCacheLimit = 512
	codexProjectProbeWait  = 500 * time.Millisecond
)

var codexProjectSlots = make(chan struct{}, 8)

type codexProjectCacheEntry struct {
	root string
	at   time.Time
}

type codexProjectRun struct {
	done    chan struct{}
	started time.Time
	real    string
	root    string
	ok      bool
}

var codexProjectRoots = struct {
	sync.Mutex
	entries   map[string]codexProjectCacheEntry
	rawToReal map[string]string
	pending   map[string]*codexProjectRun
	probeWait time.Duration // 0 uses codexProjectProbeWait
}{
	entries:   make(map[string]codexProjectCacheEntry),
	rawToReal: make(map[string]string),
	pending:   make(map[string]*codexProjectRun),
}

// codexRepositoryMarker reports whether cwd or an ancestor has a .git entry.
func codexRepositoryMarker(cwd string) bool {
	return codexhierarchy.RepositoryMarker(cwd)
}

var codexProjectResolve = resolveCodexProjectRoot

func resolveCodexProjectRoot(clean string) (string, string) {
	return codexhierarchy.ResolveRoot(clean, realPath, git)
}

// Resolve Git's shared metadata on the source machine, never by directory name.
// Slow or blocked working directories wait at most codexProjectProbeWait once so
// offline mounts or permission prompts cannot stall sessionList or desktopWorkspaces.
func codexProjectRoot(cwd string, cache map[string]string) string {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return ""
	}
	clean := filepath.Clean(cwd)
	if root, ok := cache[clean]; ok {
		return root
	}
	codexProjectRoots.Lock()
	if real, ok := codexProjectRoots.rawToReal[clean]; ok {
		if entry, cached := codexProjectRoots.entries[real]; cached && time.Since(entry.at) < codexProjectCacheTTL {
			codexProjectRoots.Unlock()
			cache[clean] = entry.root
			cache[real] = entry.root
			return entry.root
		}
	}
	if entry, cached := codexProjectRoots.entries[clean]; cached && time.Since(entry.at) < codexProjectCacheTTL {
		codexProjectRoots.Unlock()
		cache[clean] = entry.root
		return entry.root
	}
	probeWait := codexProjectRoots.probeWait
	if probeWait <= 0 {
		probeWait = codexProjectProbeWait
	}
	run := codexProjectRoots.pending[clean]
	if run != nil && time.Since(run.started) >= probeWait {
		codexProjectRoots.Unlock()
		return clean
	}
	if run == nil {
		select {
		case codexProjectSlots <- struct{}{}:
		default:
			codexProjectRoots.Unlock()
			return clean
		}
		resolve := codexProjectResolve
		run = &codexProjectRun{done: make(chan struct{}), started: time.Now()}
		codexProjectRoots.pending[clean] = run
		go func() {
			var real, root string
			var ok bool
			defer func() {
				<-codexProjectSlots
				codexProjectRoots.Lock()
				if ok {
					// Failures use the same short TTL: a later git init or restored directory
					// must become visible without restarting the node.
					if len(codexProjectRoots.entries) >= codexProjectCacheLimit {
						clear(codexProjectRoots.entries)
						clear(codexProjectRoots.rawToReal)
					}
					codexProjectRoots.rawToReal[clean] = real
					codexProjectRoots.entries[real] = codexProjectCacheEntry{root: root, at: time.Now()}
					run.real, run.root, run.ok = real, root, true
				}
				if codexProjectRoots.pending[clean] == run {
					delete(codexProjectRoots.pending, clean)
				}
				close(run.done)
				codexProjectRoots.Unlock()
			}()
			real, root = resolve(clean)
			ok = true
		}()
	}
	codexProjectRoots.Unlock()

	remain := probeWait - time.Since(run.started)
	if remain <= 0 {
		select {
		case <-run.done:
			if run.ok {
				cache[clean] = run.root
				cache[run.real] = run.root
				return run.root
			}
		default:
		}
		return clean
	}
	timer := time.NewTimer(remain)
	defer timer.Stop()
	select {
	case <-run.done:
		if run.ok {
			cache[clean] = run.root
			cache[run.real] = run.root
			return run.root
		}
		return clean
	case <-timer.C:
		return clean
	}
}

func (n *Node) decorateCodexSession(s *proto.Session, src codexSource, legacy string, projects map[string]string) {
	n.decorateCodexSessionIn(s, src, legacy, projects, nil)
}

// decorateCodexSessionIn is decorateCodexSession with the App's state looked up once per home in a list pass
// (codexListPass).
func (n *Node) decorateCodexSessionIn(s *proto.Session, src codexSource, legacy string, projects map[string]string, pass *codexListPass) {
	origin := codexThreadOriginIn(src, pass) // a rollout's first line, else the App's database row (#8191)
	s.ParentThreadID = firstNonEmpty(s.ParentThreadID, origin.parent)
	s.IsSubagent = s.IsSubagent || origin.sub || s.ParentThreadID != ""
	if origin.started != nil && s.Hierarchy == nil {
		s.Hierarchy = origin.started // shares immutable cached StartedAt + AgentIntroduced (#5120, #19545)
	}
	if (s.IsSubagent || origin.agentCreated || origin.exec) && !s.AgentIntroduced() {
		s.SetAgentIntroduced(true)
	}
	if s.ParentThreadID != "" {
		s.ParentSessionID = codexSourceID(src.home, s.ParentThreadID, legacy)
	}
	if s.IsSubagent && origin.root != "" && origin.root != src.thread {
		s.RootSessionID = codexSourceID(src.home, origin.root, legacy)
	}
	if s.IsSubagent {
		s.Capabilities.Send, s.Capabilities.Attach, s.Capabilities.Interrupt = false, false, false
		s.Capabilities.Rewind = proto.CanModes(false)
		s.Capabilities.EditInPlace = false
	}
	if !origin.desktopThread(src, pass) {
		// An App chat whose rollout is gone is grouped as one with a rollout (codex_appdb.go).
		if _, app := codexAppThreadOfIn(src, pass); !app {
			return
		}
	}
	s.AgentName, s.AgentSurface = "Codex App", transcript.SurfaceDesktop
	app := pass.appState(src.home)
	s.SpaceKind = "codex_app"
	chat := src.thread
	if s.IsSubagent {
		chat = firstNonEmpty(origin.root, s.ParentThreadID, chat)
	}
	cwd := s.Cwd
	if pid, _ := app.project(chat, cwd); pid != "" {
		project := app.projects[pid]
		roots := project.RootPaths()
		if len(roots) == 1 && filepath.IsAbs(roots[0]) {
			cwd = roots[0]
		}
	}
	s.RepoRoot = codexProjectRoot(cwd, projects)
	if app != nil && !app.inNoProject(chat) {
		if pid := app.assigned[chat]; pid != "" {
			if p, ok := app.projects[pid]; ok {
				s.SpaceID = codexDesktopProjectID(src.home, pid)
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
	// A chat the App keeps in no project (projectless-thread-ids) is under "Codex chats", as the App's sidebar lists it
	// and placeCodexDesktop placed it, whatever folder the App made for it (~/Documents/Codex/<date>/<name>): by its
	// folder it was a project of its own. A subagent goes by its chat: resolveCodexHierarchy gives it its chat's place,
	// but not when the chat is not listed (archived in the App, or read from its database without sqlite3).
	// A project is named as the App names it when its folder is the repository's root (folderName), else by the folder,
	// and numbered by its place in the App's sidebar (space_index, folderPlace; 0, none, for any other).
	if s.RepoRoot != "" && !app.inNoProject(chat) {
		s.SpaceID, s.SpaceName = projectSpace+s.RepoRoot, firstNonEmpty(app.folderName(s.RepoRoot), filepath.Base(s.RepoRoot))
		s.SpaceIndex = int32(app.folderPlace(s.RepoRoot))
	} else {
		s.SpaceID, s.SpaceName = "codex-chats:"+src.home, "Codex 对话"
	}
}

// projectSpace prefixes the space of a repository's desktop-app sessions on a computer, the root following it: the Codex
// App's chats in a project (decorateCodexSession) and the Claude desktop app's sessions (placeClaudeDesktop) alike, so
// both apps' sessions of a repository are one project. The name is the Codex App's from before Claude's were placed:
// pins and clients' remembered sections name spaces by it.
const projectSpace = "codex-project:"

// resolveCodexHierarchy delegates to the node-free core; the parent-chain walk
// and space propagation are pure session rules.
func resolveCodexHierarchy(sessions []proto.Session) {
	codexhierarchy.ResolveSessions(sessions)
}

// programRun: a one-shot run a program started (`codex exec`, an SDK; an evaluation opens dozens at once, #2131),
// known only from its rollout: not one of the user's agents. A thread a shared app-server holds is drivable and stays,
// as does a run the Codex App lists in its sidebar.
func (n *Node) programRun(id string, src codexSource, pass *codexListPass) bool {
	if src.path == "" || !readCodexOriginIn(src.path, pass).exec {
		return false
	}
	if _, _, err := n.codexOwner(id); err != errCodexNoOwner {
		return false
	}
	return !codexDesktopChatIn(src, pass)
}
