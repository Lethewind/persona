package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hook installation orchestration, live hook state and session status for
// Codex homes. The event names, command line, handler recognition, hooks.json
// install and ordered-JSON core are owned by agentexec/codex/codexhooks.

var codexHookHomes = codexhome.NewHomeIndex(0, 0, 0)

func (n *Node) ensureCodexHooks(homes []string) {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" {
		return
	}
	if !codexhooks.Binary(n.bin) {
		return
	}
	command, err := codexhooks.StableCommand(n.home, n.dir, n.bin)
	if err != nil {
		n.logf("codex hook launcher: %v", err)
		return
	}
	if command == "" {
		return
	}
	install := func(home string) []string {
		path := filepath.Join(home, "hooks.json")
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		err := os.MkdirAll(filepath.Dir(path), 0o700)
		if err == nil {
			_, err = codexhooks.InstallHooks(path, command)
		}
		if err != nil {
			n.logf("codex hooks (%s): %v", path, err)
		}
		return nil
	}
	for _, home := range homes {
		if n.codexDirBlockedIn(home, nil) || n.codexTemporaryHome(home) {
			continue
		}
		codexHookHomes.Probe(home, time.Now().Add(codexhome.DefaultScanWait), func() []string { return install(home) })
	}
}

type codexHookState struct {
	codexhooks.Report
	pane, status string
	subagent     bool
}

func (n *Node) handleCodexHook(req sockRequest) bool {
	var report codexhooks.Report
	if n.codices == nil || len(req.Input) > 16<<10 || json.Unmarshal(req.Input, &report) != nil || n.paneHerdrSessionBlocked(req.Pane) {
		return false
	}
	event := report.Event
	if !slices.Contains(codexhooks.Events[:], event) || !rolloutUUID(report.SessionID) ||
		(event == codexhooks.EventPreTool || event == codexhooks.EventPostTool) && report.Tool != codexhooks.EventQuestion {
		return false
	}
	now := time.Now()
	if report.At.IsZero() || report.At.After(now) {
		report.At = now
	}
	path, thread := stripWinExtendedPath(report.TranscriptPath), report.SessionID
	if child := report.AgentID; rolloutUUID(child) && child != thread {
		thread = child
		path = stripWinExtendedPath(firstNonEmpty(report.AgentTranscriptPath, path))
	}
	report.Cwd = stripWinExtendedPath(report.Cwd)
	home := canonicalCodexHome(firstNonEmpty(report.Home, codexHomeOf(path), n.codexHome()), n.home)
	if home == "" || !filepath.IsAbs(path) || !strings.HasPrefix(filepath.Base(path), "rollout-") || !strings.EqualFold(rolloutID(path), thread) ||
		!codexdesktop.PathWithin(realPath(path), filepath.Join(home, "sessions")) {
		path = ""
	} else if st, err := os.Stat(path); err == nil && !st.Mode().IsRegular() {
		path = ""
	}
	if !filepath.IsAbs(report.Cwd) {
		report.Cwd = ""
	}
	if identity.IsAssistantDir(report.Cwd) || !n.sessionScopeAllows(report.Cwd) {
		return false
	}
	origin := readCodexOriginIn(path, nil)
	if origin.Guardian() || origin.Exec() {
		return false
	}
	subagent := report.AgentID != "" || event == codexhooks.EventSubagentStart || event == codexhooks.EventSubagentStop || origin.Sub()
	id := n.registerCanonicalCodex(home, thread, path)
	if id == "" {
		return false
	}
	n.mu.Lock()
	if n.codexHooks == nil {
		n.codexHooks = make(map[string]codexHookState)
		n.codexHookPanes = make(map[string]string)
	}
	prior := n.codexHooks[id]
	subagent = subagent || prior.subagent
	report.TranscriptPath = path
	if subagent && (thread != report.SessionID || origin.Sub() || prior.subagent) && !report.At.Before(prior.At) {
		// Codex can put the parent in session_id and the child in agent_id. Record the child without a pane.
		n.codexHooks[id] = codexHookState{Report: report, subagent: true}
	} else if !subagent && !report.At.Before(prior.At) {
		next := codexHookState{Report: report, pane: req.Pane, status: prior.status}
		if next.Cwd == "" {
			next.Cwd = prior.Cwd
		}
		switch event {
		case codexhooks.EventStart:
			if next.status == "" {
				next.status = proto.StatusIdle
			}
		case codexhooks.EventStop:
			// A user Stop hook can continue the turn.
		case codexhooks.EventInterrupt:
			next.status = proto.StatusDone
		case codexhooks.EventPrompt, codexhooks.EventPostTool:
			next.status = proto.StatusWorking
		case codexhooks.EventPreTool:
			next.status = proto.StatusBlocked
		}
		sameTurn := report.TurnID != "" && prior.TurnID == report.TurnID
		lateTool := sameTurn && event == codexhooks.EventPreTool && report.ToolUseID != "" &&
			prior.Event == codexhooks.EventPostTool && prior.ToolUseID == report.ToolUseID
		latePrompt := sameTurn && event == codexhooks.EventPrompt &&
			(prior.Event == codexhooks.EventPreTool || prior.Event == codexhooks.EventPostTool)
		if !lateTool && !latePrompt && !(sameTurn && prior.status == proto.StatusDone && next.status != proto.StatusDone) {
			n.codexHooks[id] = next
			if pane := req.Pane; pane != "" && !report.At.Before(n.codexHooks[n.codexHookPanes[pane]].At) {
				n.codexHookPanes[pane] = id
			}
		}
	}
	n.mu.Unlock()
	if !subagent && req.Pane != "" {
		if sig, ok := n.watcherSignal(host.ParsePane(req.Pane).Kind); ok {
			sig.Poke(false)
		}
	}
	n.notifyCodex()
	return true
}

func (n *Node) codexHook(id string) codexHookState {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.codexHooks[id]
}

func (n *Node) pruneCodexHooks(now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, o := range n.codexHooks {
		if now.Sub(o.At) > 10*time.Minute && !o.activeTurn() {
			delete(n.codexHooks, id)
		}
	}
	for pane, id := range n.codexHookPanes {
		if n.codexHooks[id].pane != pane {
			delete(n.codexHookPanes, pane)
		}
	}
}

func (n *Node) codexHookPane(a host.Agent) string {
	n.mu.Lock()
	id := n.codexHookPanes[a.PaneID]
	o := n.codexHooks[id]
	n.mu.Unlock()
	if o.pane != a.PaneID || !o.fresh() || a.AgentStatus == proto.StatusOffline {
		return ""
	}
	// A shared daemon can inherit the environment from the pane that launched it. When the host has a
	// foreground PID, require that process or independent confirmation of the thread from the host.
	if a.ForegroundPID > 0 && a.ForegroundPID != o.ParentPID && a.ForegroundPID != o.ShellParentPID && a.SessionID() != o.SessionID {
		return ""
	}
	return id
}

func (o codexHookState) fresh() bool { return time.Since(o.At) < codexFreshWorking }

func (o codexHookState) apply(s *proto.Session, m quickMeta) {
	if s.Cwd == "" {
		s.Cwd = o.Cwd
	}
	if !o.fresh() || o.status == "" || m.turnActivityAt.After(o.At) ||
		o.status == proto.StatusIdle && (s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked) ||
		o.TurnID != "" && m.codexClosedTurnID == o.TurnID && o.status != proto.StatusDone {
		return
	}
	s.Status = o.status
	if s.Status != proto.StatusBlocked {
		s.AttentionReason = ""
	}
	if s.UpdatedAt.Before(o.At) {
		s.UpdatedAt = o.At.UTC()
	}
}
