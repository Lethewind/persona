package node

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ultracode"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

// cliSource is the CLI a session runs, for what the CLIs answer differently about it. A flow every CLI shares picks it
// once and asks it from there; plainCLI has the answers of a CLI with nothing of its own to say.
type cliSource interface {
	// owner acts in the pane of m's session.
	owner(m paneSend) paneOwner
	// status is that of a, the live agent of session id: the CLI's own signs over its host's word.
	status(id string, a host.Agent, now time.Time, pass *listRound) string
	// live completes r, the row of a live pane.
	live(r *listedPane) liveRow
	// owesTranscript says a live session with this host status took a message, so it has a transcript somewhere.
	owesTranscript(status string) bool
	// restored puts on s what the record of its start, st, says only to this CLI.
	restored(s *proto.Session, st record.View)
	// canBypass says s can go to bypass permissions now.
	canBypass(s *proto.Session, pass *listRound) bool
	// runtimeMode and runtimeRow complete s, a row a runtime lists among rows: its permission mode, then the rest.
	runtimeMode(s *proto.Session)
	runtimeRow(s *proto.Session, rows []proto.Session, remote, assistant bool, now time.Time, pass *listRound)
	// toolLoop notes on s, a working row, the tool call it keeps repeating.
	toolLoop(s *proto.Session, pass *listRound)
	// desktopArchived says the CLI's desktop app has session id archived.
	desktopArchived(id string) bool
	// resumable says a stopped session of its own terminal is brought back by Resume (stopped.go).
	resumable() bool
	// contextSources are where s's context came from: its configuration directory, its tools and, for detail, its
	// transcript and the tools put off.
	contextSources(s *proto.Session, detail bool) (profile, transcriptPath string, tools, deferred []string)
	// fillWindow completes a row's context window from what this CLI's managed launcher or usage source knows.
	fillWindow(s *proto.Session, pass *agyRound)
	// paneReady checks pane is ready for this CLI's typed input before a send; the CLI owns its box and dialog rules.
	paneReady(ctx context.Context, pane string, opts sendOpts) error
	// steerGate reports whether a steer may press Escape into this CLI's pane now.
	steerGate(id string) bool
	// readsClaudeFile says its fixed instructions are those written for CLAUDE.md, not for AGENTS.md.
	readsClaudeFile() bool
	spareRules
	coldCompaction
	// steerBeforeEscape runs this CLI's check immediately before the steer Escape; nil when it has none.
	steerBeforeEscape(ctx context.Context, id, pane string, opts sendOpts) error
	// checkUltracodeStart refuses a new session of this CLI that asks for ultracode where it cannot be had.
	checkUltracodeStart(ctx context.Context) error
}

// rolloutReader is a CLI whose conversation file is a rollout rather than a <id>.jsonl Claude transcript. Only
// Codex and TRAE implement it.
type rolloutReader interface {
	findRollout(id string, pass *listRound) string
}

// rolloutReaders orders the rollout sources of the live agent: its own first and the other rollout family after it,
// so an empty home still lets the compatible CLI answer. The agent name is read in this one selection point.
func (n *Node) rolloutReaders(agent string) []rolloutReader {
	plain := plainCLI{n}
	switch cmp.Or(agent, "claude") {
	case "codex":
		return []rolloutReader{codexCLI{plain}, traexCLI{plain}}
	case traexAgent:
		return []rolloutReader{traexCLI{plain}, codexCLI{plain}}
	}
	return nil
}

// cli is the one place that asks which CLI a session runs. A row that names none is a Claude Code's.
func (n *Node) cli(agent string) cliSource {
	plain := plainCLI{n}
	switch cmp.Or(agent, "claude") {
	case "claude":
		return claudeCLI{plain}
	case "codex":
		return codexCLI{plain}
	case traexAgent:
		return traexCLI{plain}
	case agyAgent:
		return agyCLI{plain}
	case cursorAgent:
		return cursorCLI{plain}
	case opencodeAgent:
		return opencodeCLI{plain}
	}
	if light.IsPiFamily(agent) {
		return piCLI{plain}
	}
	return plain
}

// plainCLI is a CLI the node knows no more of than its pane or its runtime says.
type plainCLI struct{ n *Node }

func (plainCLI) owner(m paneSend) paneOwner { return m }
func (plainCLI) live(r *listedPane) liveRow { return r }
func (plainCLI) status(_ string, a host.Agent, _ time.Time, _ *listRound) string {
	return a.AgentStatus
}
func (plainCLI) checkUltracodeStart(context.Context) error { return ultracode.OtherAgent() }
func (plainCLI) owesTranscript(string) bool                { return false }
func (plainCLI) restored(*proto.Session, record.View)      {}
func (c plainCLI) canBypass(s *proto.Session, _ *listRound) bool {
	return c.n.hooks.CanBypass(s.SessionID)
}
func (plainCLI) runtimeMode(*proto.Session)                                                    {}
func (plainCLI) runtimeRow(*proto.Session, []proto.Session, bool, bool, time.Time, *listRound) {}
func (plainCLI) toolLoop(*proto.Session, *listRound)                                           {}
func (plainCLI) desktopArchived(string) bool                                                   { return false }
func (plainCLI) readsClaudeFile() bool                                                         { return false }
func (plainCLI) resumable() bool                                                               { return false }
func (plainCLI) contextSources(*proto.Session, bool) (profile, path string, tools, deferred []string) {
	return
}

// fillWindow is the generic launcher lookup every CLI without its own usage source keeps.
func (c plainCLI) fillWindow(s *proto.Session, _ *agyRound) {
	if s.ContextWindow != 0 && s.ContextWindow != transcriptindex.ClaudeWindow {
		return
	}
	l, ok := c.n.managed.Launcher(s.Launcher)
	if !ok {
		return
	}
	var req string
	if s.RequestedModel != nil {
		req = *s.RequestedModel
	}
	w := transcriptindex.LauncherContextWindow(l, int(s.ContextTokens), s.Model, req)
	if w > 0 {
		s.ContextWindow = proto.Tokens32(w)
		if existing := s.ContextBreakdown(); existing != nil {
			cp := existing.Clone()
			cp.Free = proto.Int(max(int(s.ContextWindow)-int(s.ContextTokens), 0))
			if autoCompact := c.n.sessionAutoCompactThreshold(s.SessionID, s.Launcher, int(s.ContextWindow)); autoCompact > 0 && cp.AutoCompactThreshold == nil {
				cp.AutoCompactThreshold = proto.Int(autoCompact)
			}
			s.SetContextBreakdown(cp)
		}
	}
}

// liveRow is how the CLI of a live pane completes its row. livePaneRow keeps the order of the steps. One that answers
// false has made r.s the whole row: nothing after it is asked.
type liveRow interface {
	// status takes the pane's status, once the source can be read.
	status() bool
	// identify names the row and says how messages reach it. A pane may have no conversation yet, or a source that
	// cannot be read now.
	identify() bool
	// placed follows the row's place: a turn the source knows is over ends here.
	placed() bool
	// readable says the source could still be read, after a step that read it.
	readable() bool
	// dialog is the first line of a dialog the pane waits on that its host does not tell of. rested is the row's
	// status before a lost first message marked it blocked.
	dialog(rested string) string
	// settled follows the status the row has now.
	settled()
	// said is the title and model of m, the row's transcript.
	said(m quickMeta) (title, model string)
	// modes puts on the row the modes and what else its CLI keeps outside the transcript.
	modes()
	// workingOverBlocked says a turn runs although the host has said blocked since since.
	workingOverBlocked(ctx context.Context, since time.Time) bool
	// merge joins the row with what else lists the conversation, and the controls that gives it.
	merge()
	// archived says the CLI has the conversation archived.
	archived() bool
	// decorated follows the finished row.
	decorated()
}

// listedPane is the row of a live pane as the list builds it, and the steps of a CLI with none of its own.
type listedPane struct {
	*listedPanes
	cli    cliSource
	steps  liveRow
	id     string
	a      host.Agent
	pane   host.PaneRef
	parked bool // on Claude's agents list: the transcript is its parked session's (claudebg.go)
	// watched: its screen is read for a dialog. covers is the id of another row of the same conversation, which goes.
	watched bool
	covers  string
	s       proto.Session
	meta    quickMeta // of the transcript at path, when it has one
	path    string
}

// listedPanes is what the live panes of one rebuild share.
type listedPanes struct {
	n             *Node
	pass          *listRound
	now, deadline time.Time
}

func (r *listedPane) status() bool {
	if !r.parked { // a pane on Claude's agents list stays idle: the transcript is its parked session's (claudebg.go)
		r.a.AgentStatus = r.cli.status(r.id, r.a, r.now, r.pass)
	}
	return true
}
func (r *listedPane) identify() bool       { return true }
func (r *listedPane) placed() bool         { return true }
func (r *listedPane) readable() bool       { return true }
func (r *listedPane) dialog(string) string { return "" }
func (r *listedPane) settled()             {}
func (r *listedPane) said(m quickMeta) (title, model string) {
	return m.title, r.n.shownModel(r.id, m.model)
}
func (r *listedPane) modes()                                             { r.n.terminalModesRow(&r.s, r.meta) }
func (r *listedPane) workingOverBlocked(context.Context, time.Time) bool { return false }
func (r *listedPane) archived() bool                                     { return false }
func (r *listedPane) decorated()                                         {}

func (r *listedPane) merge() {
	if r.pane.Kind != host.Botmux {
		r.s.ReadOnlyReason = light.OtherNoReader(r.a.Agent)
	}
}

// drivenByHost gives a row whose pane its host drives (agent.prompt, the keys) what that can do, nil when the row has
// its capabilities, or is stopped and says none (stoppedAgent). The mode, effort and model are the start's, so no chips
// (session.modes refuses, workAgentCalls); every other operation stays as for a terminal row that says none.
func (r *listedPane) drivenByHost() *proto.SessionCapabilities {
	if r.s.Capabilities != nil || r.s.Status == proto.StatusOffline || r.s.Status == proto.StatusInterrupted {
		return nil
	}
	r.s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true, Terminal: true, Modes: proto.CanModes(false)}
	return r.s.Capabilities
}

// introducedAs marks the row as another agent's start when the environment of its program says so. own is the session id
// the program gives its own children.
func (r *listedPane) introducedAs(own string) {
	if !r.s.AgentIntroduced() && r.a.ForegroundPID > 0 && agentIntroducedByEnv(paneEnvOfPID(r.a.ForegroundPID), r.a.Agent, own) {
		r.s.SetAgentIntroduced(true)
	}
}

// showReadonlyAsPlan shows the start's read-only binding as plan mode, for a CLI whose guard enforces it.
func showReadonlyAsPlan(s *proto.Session, st record.View) {
	if st.DispatchReadonly() {
		s.PermissionMode = proto.ModePlan
	}
}
