package node

import (
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

// Plugin question classification and orchestration live in agentexec/claude
// (askflow_w9b.go); this file keeps the white-box-locked per-pane book and the
// node process/keeper checks bound to the sink's tiny function seams.

// pluginAskBody is the question body word for word; node tests pin it.
const pluginAskBody = claude.PluginAskBody

func pluginAskKeys(d *screen.Dialog, id string) []string { return claude.PluginAskKeys(d, id) }

// pluginAskKeeper is an alias of the sink seam so fake keepers and method values line up.
type pluginAskKeeper = claude.PluginAskKeeper

// pluginAsks is the per-pane state book. White-box tests lock mu, read
// panes[pane] and set keeper/configDir, so the book stays in node.
type pluginAsks struct {
	mu        sync.Mutex
	panes     map[string]*pluginAskPane
	keeper    pluginAskKeeper
	configDir func(pid int) (string, bool)
}

type pluginAskPane struct {
	touched, looked, at time.Time
	looking, busy       bool
	rev, why            string
}

// pane returns p's state for pane, creating it and evicting untouched idle panes. Callers hold p.mu.
func (p *pluginAsks) pane(pane string, now time.Time) *pluginAskPane {
	if p.panes == nil {
		p.panes = map[string]*pluginAskPane{}
	}
	for k, s := range p.panes {
		if k != pane && !s.busy && !s.looking && now.Sub(s.touched) > claude.PluginAskForget {
			delete(p.panes, k)
		}
	}
	s := p.panes[pane]
	if s == nil {
		s = &pluginAskPane{}
		p.panes[pane] = s
	}
	s.touched = now
	return s
}

// begin takes rev in pane up; false while answering or taken up within pluginAskAgain.
func (p *pluginAsks) begin(pane, rev string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.pane(pane, now)
	if s.busy || s.rev == rev && now.Sub(s.at) < claude.PluginAskAgain {
		return false
	}
	s.busy = true
	return true
}

// end records how rev was left ("" answered); changed reports a new reason for one log line.
func (p *pluginAsks) end(pane, rev, why string, now time.Time) (changed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.pane(pane, now)
	changed = s.rev != rev || s.why != why
	s.busy, s.rev, s.at, s.why = false, rev, now, why
	return changed
}

// due starts a lone screen read; false while one runs or one started within paneDialogEvery.
func (p *pluginAsks) due(pane string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.pane(pane, now)
	if s.looking || now.Sub(s.looked) < paneDialogEvery {
		return false
	}
	s.looking, s.looked = true, now
	return true
}

func (p *pluginAsks) doneLooking(pane string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.panes[pane]; s != nil {
		s.looking = false
	}
}

func (n *Node) pluginAskKeeper() pluginAskKeeper {
	if k := n.pluginAsks.keeper; k != nil {
		return k
	}
	if k := claudePluginKeeper.Load(); k != nil { // concrete nil must not become a non-nil interface
		return k
	}
	return nil
}

func screenPolledPane(pane string) bool { return claude.ScreenPolledPane(pane) }

func (n *Node) seePluginAsk(id, pane, text string) {
	claude.SeePluginAskFlow(id, pane, text, n.pluginAskKeeper(),
		n.pluginAsks.begin, n.pluginAsks.end, n.logf, n.answerPluginAsk)
}

func (n *Node) answerPluginAsk(id, pane, rev string, keys []string, k pluginAskKeeper, plugin string) {
	claude.AnswerPluginAskFlow(id, pane, rev, plugin, keys, k,
		n.pluginAskSession, n.dialogScreen, n.sendKeys, n.forgetDialog,
		func() {
			if n.events != nil {
				n.events.Poke(true)
			}
		},
		n.logf, n.pluginAsks.end)
}

// pluginAskSession resolves the listed polled Claude pane, its live pid and config dir; the decision body is in the sink.
func (n *Node) pluginAskSession(id string) (pane string, pid int, dir, why string) {
	return claude.PluginAskSessionFlow(id,
		func() (string, string, bool, bool) {
			n.mu.Lock()
			defer n.mu.Unlock()
			a, ok := n.agents[id]
			return a.Agent, a.PaneID, ok, n.onAgentsList[id]
		},
		n.personaStartedSessionsOnly.Load,
		func() bool { return n.startedByPersona(&proto.Session{SessionID: id}) },
		func() (int, string, bool) {
			run, ok := n.sessionRun(id)
			return run.PID, run.Start, ok
		},
		procStartMark, n.pluginAskConfigDir)
}

// pluginAskConfigDir is pid's CLAUDE_CONFIG_DIR or ~/.claude; false when its environment was not read.
func (n *Node) pluginAskConfigDir(pid int) (string, bool) {
	if f := n.pluginAsks.configDir; f != nil {
		return f(pid)
	}
	pe, ok := scanClaudeProcesses()[pid]
	if !ok {
		return "", false
	}
	if pe.ConfigDir == "" {
		return filepath.Join(n.home, ".claude"), true
	}
	return proto.ExpandHome(pe.ConfigDir, n.home), true
}

func (n *Node) lookForPluginAsk(id string, a host.Agent) {
	claude.LookForPluginAskFlow(id, a, n.pluginAskKeeper() != nil,
		n.pluginAsks.due, n.pluginAsks.doneLooking, n.dialogScreen, n.seePluginAsk)
}

// pluginAskNode is the serving resident Node whose panes the keeper's InUse asks about.
var pluginAskNode sessionexec.ConnectionRef[func(int) bool]

func answersPluginAsk(pid int) bool {
	n := pluginAskNode.Load()
	return n != nil && n(pid)
}

func (n *Node) answersPluginAskFor(pid int) bool {
	n.mu.Lock()
	var ids []string
	for id, a := range n.agents {
		if a.Agent == "claude" {
			ids = append(ids, id)
		}
	}
	n.mu.Unlock()
	return claude.PluginAskAnswersFor(pid, ids, func(id string) (int, bool) {
		run, ok := n.sessionRun(id)
		return run.PID, ok
	}, n.pluginAskSession)
}

var _ pluginAskKeeper = (*claudeplugin.Keeper)(nil)
