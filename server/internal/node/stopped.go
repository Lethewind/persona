package node

import (
	"context"
	"log"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stopped agents are read-only (#4754, docs/integrations/engines.md "Agents run in a terminal"). An agent of a
// terminal engine (herdr, Herdr App, Orca, Tern) that is not running — stopped by Persona (retire.go), closed by the
// user, exited by itself or cut off by a restart — keeps its conversation and its terminal and takes no messages: a
// send to it is refused as agent_stopped with nothing typed, where it used to be resumed (claude --resume, codex
// resume) in a new tab. The one path back is session.start with resume_session_id: the user's Resume, or an explicit
// supervised resume with a known non-user stop cause (#8214). It types into the shell the agent left when it is still there
// (inKeptTerminal), else opens a new tab as before. Left as they were: assistant conversations, sessions of Claude's
// desktop app, of runtimes and of engines that run agents themselves (Paseo, Cindy), and a branch nothing has started
// yet (fork.go), whose first message starts it.

const agentStopped = proto.CodeAgentStopped

// stoppedReason is a stopped agent's read_only_reason (the apps show their own words for it).
const stoppedReason = "Agent 已停止：对话和终端可以看，它不再收消息；要它接着做，在终端页点「恢复」"

// desktopSession: Claude's desktop app names transcript id (a session of its sidebar, archived or not, or one it went
// on from): the app's session, which a message continues as before (claudedesktop_open.go), not a stopped agent. Only
// where the app takes it (claudeDesktopOpens): elsewhere a send is handled as it was before the index was read.
func (n *Node) desktopSession(id string) bool {
	if n.sessionScope != nil || !claudeDesktopOpens {
		return false
	}
	x := readClaudeDesktopIndex(n.home)
	_, named := x.Visible[id]
	return named || len(x.Earlier[id]) > 0
}

// stoppedRefusal refuses a send to session id's stopped agent: nothing was typed.
func (n *Node) stoppedRefusal(id string) error {
	log.Printf("send %s: the agent has stopped: refused, nothing typed", id)
	return refusal(agentStopped, "这个 Agent 已经停了：对话和终端还在，它不再收消息，这次没有发送。要它接着做，在它的终端页点「恢复」。",
		map[string]any{"delivered": "none"})
}

// freshFork says session id is a branch nothing has started yet (fork.go): its first message starts it. The mark is
// kept in the session's state too (sessionState.FreshFork), which outlives a node restart (#23004).
func (n *Node) freshFork(id string) bool {
	n.mu.Lock()
	fresh := n.freshForks[id]
	n.mu.Unlock()
	if fresh || n.state == nil {
		return fresh
	}
	st, ok := n.state.get(id)
	return ok && st.FreshFork
}

// forkStarted: session id's branch has run, and is an agent like any other from now on.
func (n *Node) forkStarted(id string) {
	n.mu.Lock()
	delete(n.freshForks, id)
	n.mu.Unlock()
	if n.state != nil {
		n.state.update(id, func(v *sessionState) bool {
			if !v.FreshFork {
				return false
			}
			v.FreshFork = false
			return true
		})
	}
}

// markStopped makes a stopped agent's row read-only: it can be read and its terminal opened (the shell it left, or
// Resume when there is none), nothing else.
func (n *Node) markStopped(s *proto.Session) { n.markStoppedIn(s, nil) }

// markStoppedIn is markStopped with the list pass's path resolutions and guest-directory memo (nil for fresh checks).
func (n *Node) markStoppedIn(s *proto.Session, pass *codexListPass) {
	if s.SourceKind != "" || s.Assistant || s.Capabilities != nil || s.PaneID != "" || s.AgentSurface == "desktop" {
		return
	}
	if s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted {
		return
	}
	switch s.Agent {
	case "", "claude", "codex", traexAgent:
	default:
		return
	}
	if h, _, known := n.runtimes.belongs(s.SessionID); h != nil || known || n.runtimes.unlistedTranscripts()[s.SessionID] {
		return
	}
	kind := s.Host
	if kind == "" {
		kind = n.recordedTerminalHost(s.SessionID)
	}
	if kind == "" {
		kind = n.defaultKind()
	}
	if _, runtime := engineRuntimes[kind]; runtime || n.hosts.Get(kind) == nil {
		return
	}
	if n.isAssistantSessionIn(s.SessionID, pass) || n.runtimeAssistantIn(s.SessionID, pass) || n.freshFork(s.SessionID) {
		return
	}
	n.noteGatewayStop(s)
	s.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: n.stopCause(s.SessionID)}
	s.ReadOnlyReason = stoppedReason
}

// keptPane is the pane session id's agent left behind: one Persona opened for it (personaTabToken, or the node's own
// record on Orca: personaTabLocked), with no agent in it now. ok false when there is none (the user closed it, or a
// herdr restart dropped its mark, or a node restart the node's record).
func (n *Node) keptPane(id string) (p host.Agent, ok bool) {
	if !validID(id) {
		return p, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	inUse := map[string]bool{}
	for _, a := range n.agents {
		inUse[a.PaneID] = true
	}
	for _, l := range n.layouts {
		for _, q := range l.panes {
			if q.PaneID != "" && n.personaTabLocked(q) == id && q.Agent == "" && !inUse[q.PaneID] {
				return q, true
			}
		}
	}
	return p, false
}

// inKeptTerminal has the resume of session id (the user's Resume) run in the shell its agent left behind, when that
// shell is at rest in the session's directory cwd (claude --resume finds a session by its folder); otherwise ctx as
// it was, and the resume opens a new tab. The pane is the user's from then on, as one picked for "Run Agent Here":
// a resume that fails leaves it open.
func (n *Node) inKeptTerminal(ctx context.Context, id, cwd string) context.Context {
	if adoptedPane(ctx) != nil {
		return ctx
	}
	p, ok := n.keptPane(id) // in the hosts' last snapshots, which every change in the engine refreshes
	if !ok {
		return ctx
	}
	h, ref, err := n.paneHost(p.PaneID)
	if err != nil {
		return ctx
	}
	launch, err := n.launcherFor(n.startKind(ctx))
	if err != nil {
		return ctx
	}
	if lh, ok := launch.(host.Host); !ok || lh.Kind() != h.Kind() {
		return ctx
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return ctx
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil || len(names) == 0 || !allShells(names) {
		return ctx // something else is in front: someone is using it
	}
	if cwd != "" && !keptShellIn(launch, paneDir(p), cwd) {
		return ctx
	}
	log.Printf("resume %s: in the terminal it left (%s)", id, p.PaneID)
	return withAdoptedPane(ctx, &host.Created{SlotID: p.TabID, SpaceID: p.WorkspaceID, Pane: ref}, names)
}

// keptShellIn: a kept shell whose pane is in dir can run the resume of a session of cwd. claude --resume finds a
// session by the folder it runs in, so the shell has to be at rest there, except on Orca, which lists a terminal by
// its worktree and whose start changes to the session's folder itself (orcaHost.Run): there cwd has to be in that
// worktree.
func keptShellIn(launch host.Launcher, dir, cwd string) bool {
	if dir == "" {
		return false
	}
	if _, cds := launch.(*orcaHost); cds {
		return isInsideOrEqual(orcaLaunchPath(cwd), orcaLaunchPath(dir))
	}
	return filepath.Clean(dir) == filepath.Clean(cwd)
}

// allShells: every program in front of a pane is a shell.
func allShells(names []string) bool {
	for _, name := range names {
		if !shellProgram(name) {
			return false
		}
	}
	return true
}

// finishedTerminal is a terminal a stopped agent left, as panes.close_finished lists it.
type finishedTerminal struct {
	Pane        string `json:"pane"`
	SessionID   string `json:"session_id"`
	TabID       string `json:"tab_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	Why         string `json:"why,omitempty"` // a kept one: why it was not closed
}

// closeFinished is the user's "Close finished terminals" (#4754): it closes the terminals stopped agents left — panes
// Persona opened for a session (personaTabToken, or the node's record on Orca: personaTabLocked) with no agent in them
// and only shells in front, looked at again now — only those in only (comma-separated pane ids, what the user
// confirmed) when given. preview lists them and closes nothing. Nothing calls it on a timer.
func (n *Node) closeFinished(ctx context.Context, only string, preview bool) (map[string]any, error) {
	want := map[string]bool{}
	for _, p := range strings.Split(only, ",") {
		if p = strings.TrimSpace(p); p != "" {
			want[p] = true
		}
	}
	type cand struct {
		p  host.Agent
		h  host.Host
		id string // the session the pane's mark names (personaTabLocked)
	}
	var cands []cand
	n.mu.Lock()
	inUse := map[string]bool{}
	for _, a := range n.agents {
		inUse[a.PaneID] = true
	}
	for _, h := range n.hosts.All() {
		for _, p := range n.layouts[h.Kind()].panes {
			id := n.personaTabLocked(p)
			if p.PaneID == "" || !validID(id) || p.Agent != "" || inUse[p.PaneID] || len(want) > 0 && !want[p.PaneID] {
				continue
			}
			cands = append(cands, cand{p, h, id})
		}
	}
	n.mu.Unlock()
	closed, kept := []finishedTerminal{}, []finishedTerminal{}
	for _, c := range cands {
		func() {
			t := finishedTerminal{Pane: c.p.PaneID, SessionID: c.id, TabID: c.p.TabID, WorkspaceID: c.p.WorkspaceID}
			if !preview {
				release := n.execution().Recovery().Take(t.SessionID)
				defer release()
			}
			st, _ := n.state.get(t.SessionID)
			if h, ok := c.h.(*orcaHost); ok && st.OrcaTerminal != nil {
				var closedOrVerified bool
				var err error
				if preview {
					target, _, checkErr := n.orcaStoppedTarget(ctx, h, t.SessionID, t.Pane, st)
					closedOrVerified, err = target.Handle != "", checkErr
				} else {
					unlock := n.execution().Writes().Take(t.SessionID)
					defer unlock()
					closedOrVerified, err = n.closeStoppedOrca(ctx, h, t.SessionID, t.Pane, st, func() error {
						return n.saveStopCause(ctx, t.SessionID, proto.StopUser)
					})
				}
				if closedOrVerified {
					closed = append(closed, t)
					return
				}
				if err == nil {
					err = orcaTerminalRefusal()
				}
				t.Why = err.Error()
				kept = append(kept, t)
				return
			}
			org, ok2 := c.h.(host.Organizer)
			if !ok2 {
				t.Why = "this engine cannot close it from here"
				kept = append(kept, t)
				return
			}
			ref := n.hosts.Ref(c.p.PaneID)
			var idle bool
			switch h := c.h.(type) {
			case restingShell:
				rest, err := h.PaneShellAtRest(ctx, ref)
				idle = err == nil && rest
			case host.ForegroundNamer:
				names, err := h.PaneForeground(ctx, ref)
				idle = err == nil && len(names) > 0 && allShells(names)
			default:
				t.Why = "this engine cannot close it from here"
				kept = append(kept, t)
				return
			}
			if !idle {
				t.Why = "something runs in it" // the user is using it
				kept = append(kept, t)
				return
			}
			if !preview {
				if err := n.saveStopCause(ctx, t.SessionID, proto.StopUser); err != nil {
					t.Why = err.Error()
					kept = append(kept, t)
					return
				}
				defer n.state.stopped(t.SessionID, proto.StopUser)
				if err := org.Close(ctx, ref, c.p.WorkspaceID, c.p.TabID); err != nil {
					t.Why = err.Error()
					kept = append(kept, t)
					return
				}
				log.Printf("finished terminal %s (session %s): closed by the user", c.p.PaneID, t.SessionID)
			}
			closed = append(closed, t)
		}()
	}
	if !preview && len(closed) > 0 {
		_ = n.refreshHosts(ctx)
		n.notifySessions()
	}
	return map[string]any{"closed": closed, "kept": kept, "preview": preview}, nil
}
