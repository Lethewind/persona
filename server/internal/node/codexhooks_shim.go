package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// The hook event names, command line, handler recognition, hooks.json install
// and ordered-JSON core live in agentexec/codex/codexhooks (node-free). This
// file keeps the Node/watch orchestration, live hook state and the historical
// node identifiers as thin aliases/wrappers (#33387, Wave 4).

const (
	codexHookStart         = codexhooks.EventStart
	codexHookPrompt        = codexhooks.EventPrompt
	codexHookStop          = codexhooks.EventStop
	codexHookInterrupt     = codexhooks.EventInterrupt
	codexHookSubagentStart = codexhooks.EventSubagentStart
	codexHookSubagentStop  = codexhooks.EventSubagentStop
	codexHookPreTool       = codexhooks.EventPreTool
	codexHookPostTool      = codexhooks.EventPostTool
	codexHookQuestion      = codexhooks.EventQuestion
)

var codexHookEvents = codexhooks.Events
var codexHookHomes codexHomeIndex

func codexHookBinary(path string) bool { return codexhooks.Binary(path) }

func codexHookCommandLine(dir, bin string) string {
	return codexHookCommandLineFor(dir, bin, CodexHookCommand)
}

func codexHookCommandLineFor(dir, bin, command string) string {
	return codexhooks.CommandLineFor(dir, bin, command)
}

func (n *Node) ensureCodexHooks(homes []string) {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" {
		return
	}
	if !codexHookBinary(n.bin) {
		return
	}
	command := codexHookCommandLine(n.dir, n.bin)
	install := func(home string) []string {
		path := filepath.Join(home, "hooks.json")
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		err := os.MkdirAll(filepath.Dir(path), 0o700)
		if err == nil {
			_, err = installCodexHooks(path, command)
		}
		if err != nil {
			n.logf("codex hooks (%s): %v", path, err)
		}
		return nil
	}
	for _, home := range homes {
		if n.codexDirBlocked(home) || n.codexTemporaryHome(home) {
			continue
		}
		codexHookHomes.probe(home, time.Now().Add(codexHomeScanWait), func() []string { return install(home) })
	}
}

func personaCodexHook(raw json.RawMessage) bool { return codexhooks.IsPersonaHook(raw) }

func installCodexHooks(path, command string) (bool, error) {
	return codexhooks.InstallHooks(path, command)
}

type codexHookState struct {
	codexHookReport
	pane, status string
	subagent     bool
}

func (n *Node) handleCodexHook(req sockRequest) bool {
	var report codexHookReport
	if n.codices == nil || len(req.Input) > 16<<10 || json.Unmarshal(req.Input, &report) != nil || n.paneHerdrSessionBlocked(req.Pane) {
		return false
	}
	event := report.Event
	if !slices.Contains(codexHookEvents[:], event) || !rolloutUUID(report.SessionID) ||
		(event == codexHookPreTool || event == codexHookPostTool) && report.Tool != codexHookQuestion {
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
		!pathWithin(realPath(path), filepath.Join(home, "sessions")) {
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
	origin := readCodexOrigin(path)
	if origin.guardian || origin.exec {
		return false
	}
	subagent := report.AgentID != "" || event == codexHookSubagentStart || event == codexHookSubagentStop || origin.sub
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
	if subagent && (thread != report.SessionID || origin.sub || prior.subagent) && !report.At.Before(prior.At) {
		// Codex can put the parent in session_id and the child in agent_id. Record the child without a pane.
		n.codexHooks[id] = codexHookState{codexHookReport: report, subagent: true}
	} else if !subagent && !report.At.Before(prior.At) {
		next := codexHookState{codexHookReport: report, pane: req.Pane, status: prior.status}
		if next.Cwd == "" {
			next.Cwd = prior.Cwd
		}
		switch event {
		case codexHookStart:
			if next.status == "" {
				next.status = proto.StatusIdle
			}
		case codexHookStop:
			// A user Stop hook can continue the turn.
		case codexHookInterrupt:
			next.status = proto.StatusDone
		case codexHookPrompt, codexHookPostTool:
			next.status = proto.StatusWorking
		case codexHookPreTool:
			next.status = proto.StatusBlocked
		}
		sameTurn := report.TurnID != "" && prior.TurnID == report.TurnID
		lateTool := sameTurn && event == codexHookPreTool && report.ToolUseID != "" &&
			prior.Event == codexHookPostTool && prior.ToolUseID == report.ToolUseID
		latePrompt := sameTurn && event == codexHookPrompt &&
			(prior.Event == codexHookPreTool || prior.Event == codexHookPostTool)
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
