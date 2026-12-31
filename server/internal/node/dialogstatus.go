package node

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A Claude Code dialog that is not a tool's question can hold its terminal while herdr calls the agent done or idle:
// 2026-11-05, Claude Code 2.1.309's auto mode billing notice ("We're changing auto mode… Enter to continue · Esc to
// cancel") stopped three agents for minutes, listed as "Done, unseen", and messages to them were refused as dialog_open
// (#2553). So the node looks at a resting Claude's screen now and then (paneDialogEvery, in the background: the list
// never waits for a read) and lists one with a dialog at the bottom as blocked, the dialog's first line its reason.

// paneDialogEvery is the normal interval between dialog reads. Tests doctor.Shorten it.
var paneDialogEvery = 5 * time.Second

// oscRestingDialogEvery catches terminal-only dialogs and rewinds that Claude has no OSC 7501 report for.
const oscRestingDialogEvery = 30 * time.Second

type paneDialog struct {
	at      time.Time // when the last read was started
	head    string    // the dialog's first line on the last read, "" when none
	reading bool
	session string // the session in the pane, for terminalrewind.go
	report  dialogwire.OSC7501Status
	pid     int
	// rewindLooked: what the last look for a rewind in the terminal was made on (terminalrewind.go): the same is not
	// looked at again.
	rewindLooked string
}

// paneDialogs remembers, per pane, the dialog its last screen read showed.
type paneDialogs struct {
	mu sync.Mutex
	m  map[string]*paneDialog
}

// dialogOn is the first line of the dialog the pane showed when last read, "" when none (or not read yet). The first
// read comes once the pane has rested paneDialogEvery (a turn that just ended is not read at once), then each read
// older than that starts a new one in the background; a change it finds pushes the list again.
func (n *Node) dialogOn(id, pane string) string {
	return n.pollDialog(id, pane, 0, dialogwire.OSC7501Status{}, true, false)
}

func (n *Node) restingDialogOn(id, pane string, codex bool) string {
	return n.pollDialog(id, pane, 0, dialogwire.OSC7501Status{}, true, codex)
}

// claudeDialogOn reads promptly when a foreground Claude reports blocked. Resting panes without a usable report
// keep their normal interval. Resting reporters still get an occasional read for dialogs that emit no status.
func (n *Node) claudeDialogOn(id string, a host.Agent, resting bool) string {
	if a.OSC7501 != nil && a.OSC7501.Authoritative {
		return n.pollDialog(id, a.PaneID, a.ForegroundPID, *a.OSC7501, resting, false)
	}
	return n.pollDialog(id, a.PaneID, 0, dialogwire.OSC7501Status{}, resting, false)
}

// codexDialogDue uses the program's state for screen cards, with the legacy host status as fallback.
// Rollout and app-server questions do not depend on the screen.
func codexDialogDue(a host.Agent) bool {
	if a.OSC7501 != nil && a.OSC7501.Authoritative {
		return a.OSC7501.State == dialogwire.OSC7501Blocked
	}
	return a.AgentStatus == proto.StatusBlocked
}

func (n *Node) pollDialog(id, pane string, pid int, report dialogwire.OSC7501Status, resting, codex bool) string {
	d := &n.dialogs
	d.mu.Lock()
	defer d.mu.Unlock()
	blocked := report.State == dialogwire.OSC7501Blocked
	if report.State == dialogwire.OSC7501Working || !resting && !blocked {
		delete(d.m, pane)
		return ""
	}
	if d.m == nil {
		d.m = map[string]*paneDialog{}
	}
	now := time.Now()
	p := d.m[pane]
	if p == nil || p.session != "" && p.session != id || p.pid != pid ||
		p.report.State != report.State || p.report.Kind != report.Kind {
		p = &paneDialog{at: now, session: id, report: report, pid: pid}
		if blocked {
			p.at = time.Time{} // the report can arrive before the choices are drawn, so retry on the regular cadence
		}
		d.m[pane] = p
	}
	if p.session == "" {
		p.session = id
	}
	every := paneDialogEvery
	if report.Authoritative && !blocked && p.head == "" {
		every = oscRestingDialogEvery
	}
	if !p.reading && now.Sub(p.at) >= every {
		p.reading, p.at = true, now
		go n.readDialogFor(pane, p, codex)
	}
	return p.head
}

func (n *Node) readDialogFor(pane string, p *paneDialog, codex bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	before := n.books().Picks().BeforeRead(pane)
	text, err := n.dialogScreen(ctx, pane)
	cancel()
	head := ""
	if err == nil && codex {
		head = codexask.RestingDialogHead(text)
	} else if err == nil {
		n.correctMode(pane, before, text)
		n.seePluginAsk(p.session, pane, text) // "Turn on the plugin …?" for this build's plugin (claudeplugin_ask.go)
		if p.report.State == dialogwire.OSC7501Blocked &&
			(p.report.Kind == dialogwire.OSC7501Permission || p.report.Kind == dialogwire.OSC7501Question) {
			if dialog := screen.ParseDialog(text); dialog != nil && len(dialog.Options) > 0 {
				head = dialog.Question
			}
		}
		if head == "" {
			head = screen.DialogHead(text)
		}
	}
	if !codex && err == nil && head == "" && p.report.State != dialogwire.OSC7501Blocked {
		n.dialogs.mu.Lock()
		current := n.dialogs.m[pane] == p
		n.dialogs.mu.Unlock()
		if current {
			n.seeTerminalRewind(p.session, pane, text, p) // a rewind done in the terminal leaves its prompt in the box
		}
	}
	n.dialogs.mu.Lock()
	p.reading = false
	if n.dialogs.m[pane] != p {
		n.dialogs.mu.Unlock()
		return // the report or occupant changed while the read was in flight
	}
	changed := err == nil && head != p.head
	if err == nil {
		p.head = head
	}
	n.dialogs.mu.Unlock()
	if changed && n.events != nil {
		n.events.Poke(true) // a list rebuild carries it to the hub
	}
}

// forgetDialog drops what a pane's last read showed: keys went into it (the dialog may be gone).
func (n *Node) forgetDialog(pane string) {
	n.dialogs.mu.Lock()
	delete(n.dialogs.m, pane)
	n.dialogs.mu.Unlock()
	n.forgetAllowDialog(pane)
}

// forgetDialogs drops the panes no longer live.
func (n *Node) forgetDialogs(live map[string]bool) {
	n.dialogs.mu.Lock()
	for pane, p := range n.dialogs.m {
		if !live[pane] && (!p.reading || p.report.Authoritative) {
			delete(n.dialogs.m, pane)
		}
	}
	n.dialogs.mu.Unlock()
}

// waitsOnUser rechecks whether the host reports the Agent blocked or its terminal shows a wait the list or force-close
// can verify (unaccepted allow, lost first prompt, resting Claude picker #4941, resting Codex hooks/rate-limit #27041,
// or resting Codex composer draft + cxq_ question deadlock #47087).
func (n *Node) waitsOnUser(ctx context.Context, id string) bool {
	return n.forceCloseAllowed(ctx, id, nil)
}

func (n *Node) forceCloseAllowed(ctx context.Context, id string, params json.RawMessage) bool {
	a, ok := n.agent(id)
	if !ok {
		return false
	}
	if a.AgentStatus == proto.StatusBlocked {
		return true
	}
	if n.panes.View().OnAgentsList(id) || n.isDriving(id) {
		return false
	}
	if n.allowDialog(id) != "" || n.lostFirstPromptDialog(id) {
		return n.dialogShown(ctx, a.PaneID)
	}
	status := a.AgentStatus
	if a.Agent == "codex" && status == proto.StatusWorking && n.codexTurnOverIn(id, time.Now(), nil) {
		status = proto.StatusDone
	}
	if n.codexForceCloseWait(ctx, id, a, status, params) {
		return true
	}
	return restingClaude(a, a.AgentStatus) && n.dialogShown(ctx, a.PaneID)
}

func (n *Node) codexForceCloseWait(ctx context.Context, id string, a host.Agent, status string, params json.RawMessage) bool {
	if !codexask.IsCodexTerminalPane(a.Agent, a.PaneID, host.ParsePane(a.PaneID).Kind == host.Botmux) {
		return false
	}
	hasCodexQID := codexask.HasCodexQuestionParams(params)
	turnWorking, hasOpenAsync := false, false
	if status == proto.StatusIdle || status == proto.StatusDone {
		if tail := n.cx.tail(id, n.codexPath(id)); tail != nil {
			tail.mu.Lock()
			if tail.read() {
				turnWorking = tail.asks.TurnWorking()
				hasOpenAsync = slices.ContainsFunc(tail.asks.Open(), func(q transcript.CodexAsk) bool { return q.Async })
			}
			tail.mu.Unlock()
		}
	}
	hasRef := hasCodexQID || hasOpenAsync
	if !hasRef || status != proto.StatusIdle && status != proto.StatusDone {
		return codexask.RestingPane(host.ParsePane(a.PaneID), status) && n.codexHooksShown(ctx, a.PaneID)
	}
	_, t, err := n.codexOwner(id)
	appWorking := err == nil && t.status == proto.StatusWorking
	if turnWorking || appWorking {
		return false
	}
	s, serr := n.codexScreen(ctx, a.PaneID)
	return codexask.ForceCloseRestingCodex(codexask.NewForceCloseCodexInput(a.Agent, status, false, false, turnWorking, appWorking, serr == nil, s, hasRef))
}

// dialogShown reads the pane now: a forced close must not act on a dialog already gone.
func (n *Node) dialogShown(ctx context.Context, pane string) bool {
	text, err := n.dialogScreen(ctx, pane)
	return err == nil && screen.DialogHead(text) != ""
}

func (n *Node) codexHooksShown(ctx context.Context, pane string) bool {
	text, err := n.dialogScreen(ctx, pane)
	return err == nil && codexask.RestingDialogHead(text) != ""
}

// lostFirstPromptDialog: the first message was kept out by a dialog, even when the host or a transcript in
// progress has since called the Agent working. Other lost-first reasons are not dialogs and stay closed.
func (n *Node) lostFirstPromptDialog(id string) bool {
	p, ok := n.lostFirst.get(id)
	return ok && (p.why == lostDialog || p.why == lostWorkDialog())
}
