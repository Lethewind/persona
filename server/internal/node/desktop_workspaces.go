package node

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// desktopWorkspaces lists saved desktop projects independently of running terminals and conversations. A scoped
// assistant node must not discover the user's desktop projects, even if its process inherited that user's home.
func (n *Node) desktopWorkspaces() ([]proto.Workspace, int, []proto.WorkspaceSourceError) {
	if n.sessionScope != nil || !filepath.IsAbs(n.home) {
		return nil, 0, nil
	}
	var out []proto.Workspace
	var failures []proto.WorkspaceSourceError
	sources := 0
	homes := append([]string{n.codexHome()}, n.codexInventory().Homes...)
	seenHomes := map[string]bool{}
	deadline := time.Now().Add(n.codexHomeListBudget())
	for _, home := range homes {
		home = canonicalCodexHome(home, n.home)
		if home == "" || seenHomes[codexdesktop.FolderKey(home)] {
			continue
		}
		seenHomes[codexdesktop.FolderKey(home)] = true
		if n.codices != nil && !n.codexHomeReadable(home, deadline) {
			continue
		}
		projects, order, err := codexDesktopProjects(home)
		if err != nil {
			failures = append(failures, proto.WorkspaceSourceError{Source: "codex_app", Error: err.Error()})
		}
		if projects == nil {
			continue // No saved desktop project source, rather than a successful empty terminal inventory.
		}
		sources++
		ids := slices.Clone(order)
		seenIDs := map[string]bool{}
		ids = slices.DeleteFunc(ids, func(id string) bool {
			_, exists := projects[id]
			if !exists || seenIDs[id] {
				return true
			}
			seenIDs[id] = true
			return false
		})
		var rest []string
		for id := range projects {
			if !seenIDs[id] {
				rest = append(rest, id)
			}
		}
		sort.Strings(rest)
		ids = append(ids, rest...)
		for i, id := range ids {
			p := projects[id]
			projectID := codexDesktopProjectID(home, id)
			roots := p.RootPaths()
			if len(roots) == 0 {
				out = append(out, proto.Workspace{ID: projectID, Source: "codex_app", SourceID: projectID,
					Title: p.Name(), ProjectID: projectID, ProjectName: p.Name(), Index: i + 1, Online: true})
				continue
			}
			seenRoots := map[string]bool{}
			for _, root := range roots {
				if !filepath.IsAbs(root) || identity.InICloud(root) || n.claudeDirsOwner().CwdBlocked(root) {
					continue
				}
				cwd := filepath.Clean(root)
				real := n.sessionWorkspaceCwd(cwd)
				if real != "" {
					cwd = real
				}
				if seenRoots[codexdesktop.FolderKey(cwd)] {
					continue
				}
				seenRoots[codexdesktop.FolderKey(cwd)] = true
				// Saved project identity distinguishes projects sharing a directory. Root-specific row IDs keep
				// every directory of one project independently selectable.
				out = append(out, proto.Workspace{ID: projectID + ":" + codexdesktop.FolderKey(cwd), Source: "codex_app", SourceID: projectID,
					Title: firstNonEmpty(strings.TrimSpace(p.Name()), filepath.Base(cwd)), Cwd: cwd,
					ProjectID: projectID, ProjectName: p.Name(), ProjectPath: cwd, Index: i + 1, Online: true, Available: real != ""})
			}
		}
	}

	for _, dir := range desktop.DefaultDirs(n.home) {
		environments, err := desktop.ReadEnvironments(dir)
		if err != nil {
			failures = append(failures, proto.WorkspaceSourceError{Source: proto.SourceClaudeDesktop, Error: err.Error()})
			continue
		}
		if environments == nil {
			continue
		}
		sources++
		for i, environment := range environments {
			id := desktop.EnvironmentID(dir, environment.AccountID, environment.ID)
			seenRoots := map[string]bool{}
			for _, root := range append([]string{environment.Cwd}, environment.AdditionalFolders...) {
				if !filepath.IsAbs(root) || identity.InICloud(root) || n.claudeDirsOwner().CwdBlocked(root) {
					continue
				}
				cwd := filepath.Clean(root)
				real := n.sessionWorkspaceCwd(cwd)
				if real != "" {
					cwd = real
				}
				key := codexdesktop.FolderKey(cwd)
				if seenRoots[key] {
					continue
				}
				seenRoots[key] = true
				out = append(out, proto.Workspace{ID: id + ":" + key, Source: proto.SourceClaudeDesktop, SourceID: id,
					Title: environment.Name, Cwd: cwd, ProjectID: id, ProjectName: environment.Name, ProjectPath: cwd,
					Index: i + 1, Online: true, Available: real != ""})
			}
		}
	}
	claudeSource := false
	for _, dir := range desktop.DefaultDirs(n.home) {
		if st, err := os.Stat(filepath.Join(dir, "claude-code-sessions")); err == nil && st.IsDir() {
			claudeSource = true
			break
		}
	}
	if claudeSource {
		sources++
		index := desktop.ReadIndex(n.home)
		projects := map[string]string{}
		roots := map[string]string{}
		for _, about := range index.About {
			if _, saved := index.Environments[about.Environment]; saved {
				continue
			}
			root := n.claudeDesktopProjectRoot(firstNonEmpty(about.OriginCwd, about.Cwd), projects)
			if root == "" || identity.InICloud(root) || n.claudeDirsOwner().CwdBlocked(root) {
				continue
			}
			roots[codexdesktop.FolderKey(root)] = root
		}
		keys := make([]string, 0, len(roots))
		for key := range roots {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for i, key := range keys {
			root := roots[key]
			id, name := claudeDesktopDirectoryProject(root, n.home)
			if id == "" {
				continue
			}
			out = append(out, proto.Workspace{ID: id, Source: proto.SourceClaudeDesktop, SourceID: id,
				Title: name, Cwd: root, ProjectID: id, ProjectName: name, ProjectPath: root,
				Index: i + 1, Online: true, Available: n.sessionWorkspaceCwd(root) != ""})
		}
	}
	return out, sources, failures
}

func codexDesktopProjectID(home, id string) string {
	return "codex-project:" + codexhome.CodexHomeTag(home) + ":" + id
}

func (n *Node) claudeDesktopProjectRoot(cwd string, projects map[string]string) string {
	if !filepath.IsAbs(cwd) || identity.InICloud(cwd) {
		return ""
	}
	return n.codexProjectRoot(cwd, projects)
}

// Directory-only projects share Codex's space and the session list's home/ancestor exclusions. Native saved
// environments keep their own identities even when several of them use the same directory.
func claudeDesktopDirectoryProject(root, home string) (id, name string) {
	rows := []proto.Session{{Agent: "claude", SourceKind: proto.SourceClaudeDesktop, RepoRoot: root}}
	desktop.Listing{}.Place(rows, home, physicalRoot)
	return rows[0].SpaceID, rows[0].SpaceName
}

// decorateClaudeDesktop gives s, a Claude Code row, the same project identity live and offline. The original folder
// survives a desktop-created worktree or a later cwd change; the session's own working directory and transcript
// identity stay.
func (n *Node) decorateClaudeDesktop(s *proto.Session, index desktop.ClaudeDesktopIndex, projects map[string]string) {
	if n.sessionScope != nil || s.PaneID != "" || s.SpaceID != "" || s.Assistant ||
		(s.SourceKind != "" && s.SourceKind != proto.SourceClaudeDesktop) {
		return
	}
	about, indexed := index.About[s.SessionID]
	pendingImport := n.pendingClaudeDesktopImport(s.SessionID, index)
	if !indexed && !pendingImport && s.SourceKind == "" && s.AgentSurface == transcript.SurfaceDesktop && n.state != nil {
		if st, ok := n.state.Get(s.SessionID); ok && st.ConfigDir() != "" && st.Launcher() != claudeDesktopLauncher {
			// A fork of a Desktop transcript retains the historical entrypoint in its copied lines.
			s.AgentSurface = ""
			return
		}
	}
	if !indexed && !pendingImport && s.SourceKind != proto.SourceClaudeDesktop && s.AgentSurface != transcript.SurfaceDesktop {
		return
	}
	s.AgentName, s.AgentSurface, s.SourceKind = "Claude Desktop", transcript.SurfaceDesktop, proto.SourceClaudeDesktop
	if s.Capabilities == nil {
		// Resting desktop rows carry SourceKind: claude_desktop, and clients treat any sourced row with nil
		// capabilities as read-only / non-sendable. Populate explicit capabilities without touching live rows
		// whose Capabilities already came from outsideCapabilities.
		s.Capabilities = n.offlineClaudeDesktopCapabilities(s.SessionID, index, pendingImport)
	}
	if index.Scheduled[s.SessionID] {
		s.SetAgentIntroduced(true)
	}
	root := n.claudeDesktopProjectRoot(firstNonEmpty(about.OriginCwd, about.Cwd, s.Cwd), projects)
	if environment, saved := index.Environments[about.Environment]; saved {
		if root == "" {
			root = n.claudeDesktopProjectRoot(environment.Cwd, projects)
		}
		s.RepoRoot = root
		s.SpaceKind, s.SpaceID, s.SpaceName = proto.SourceClaudeDesktop, about.Environment, environment.Name
		return
	}
	if root == "" {
		return
	}
	// Older Desktop entries can lack their original folder. A transcript in an actual
	// worktree then identifies the repository even if the index only kept a plain directory.
	if about.OriginCwd == "" && about.Cwd != s.Cwd && filepath.IsAbs(s.Cwd) && !identity.InICloud(s.Cwd) &&
		!codexhierarchy.RepositoryMarker(root) && codexhierarchy.RepositoryMarker(s.Cwd) {
		root = n.claudeDesktopProjectRoot(s.Cwd, projects)
	}
	s.RepoRoot = root
	if id, name := claudeDesktopDirectoryProject(root, n.home); id != "" {
		s.SpaceKind, s.SpaceID, s.SpaceName = proto.SourceClaudeDesktop, id, name
	}
}

// claudeDesktopCapabilities returns baseline capabilities for a resting or newly started Claude Desktop row.
// Modes and pane queue controls stay explicitly false to match live Claude Desktop rows (#1843, #12789).
func claudeDesktopCapabilities(canSend bool) *proto.SessionCapabilities {
	return &proto.SessionCapabilities{
		Read:         true,
		Send:         canSend,
		Modes:        proto.CanModes(false),
		QueueEdit:    proto.Bool(false),
		QueueSendNow: proto.Bool(false),
	}
}

// pendingClaudeDesktopImport reports whether session id is a persisted claude-desktop launch awaiting import
// that ensureDesktopImport will still accept (not deleted, archived, or already replaced).
func (n *Node) pendingClaudeDesktopImport(id string, index desktop.ClaudeDesktopIndex) bool {
	if !claudeDesktopOpens || n.sessionScope != nil || n.state == nil || index.About[id].Local != "" {
		return false
	}
	st, ok := n.state.Get(id)
	if !ok || st.Launcher() != claudeDesktopLauncher {
		return false
	}
	if !index.Named[id] && (index.Deleted[id] || index.DeletedFromEntry[id]) {
		return false
	}
	if visible, known := index.Visible[id]; known && !visible {
		return false
	}
	return len(index.Earlier[id]) == 0
}

// offlineClaudeDesktopCapabilities advertises Send only when this node can wake and deliver to the resting
// session through sendThroughDesktopApp or desktopWentOn.
func (n *Node) offlineClaudeDesktopCapabilities(id string, index desktop.ClaudeDesktopIndex, pendingImport bool) *proto.SessionCapabilities {
	caps := claudeDesktopCapabilities(false)
	if !claudeDesktopOpens || n.sessionScope != nil {
		return caps
	}
	if index.About[id].Local != "" || pendingImport {
		caps.Send = true
		return caps
	}
	for _, next := range index.Earlier[id] {
		if !next.Archived {
			caps.Send = true
			return caps
		}
	}
	return caps
}
