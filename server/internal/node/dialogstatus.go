package node

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// A Claude Code dialog that is not a tool's question can hold its terminal while herdr calls the agent done or idle:
// 2026-11-05, Claude Code 2.1.309's auto mode billing notice ("We're changing auto mode… Enter to continue · Esc to
// cancel") stopped three agents for minutes, listed as "Done, unseen", and messages to them were refused as dialog_open
// (#2553). So the node looks at a resting Claude's screen now and then (paneDialogEvery, in the background: the list
// never waits for a read) and lists one with a dialog at the bottom as blocked, the dialog's first line its reason.

// paneDialogEvery is the normal interval between dialog reads. Tests shorten it.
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
	text, err := n.dialogScreen(ctx, pane)
	cancel()
	head := ""
	if err == nil && codex {
		if screen.CodexHooksReview(text) {
			head = "Hooks need review"
		} else if d := screen.CodexRateLimitPicker(text); d != nil {
			head = d.Question
		}
	} else if err == nil {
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

// waitsOnUser rechecks whether the host reports the Agent blocked or its terminal shows a dialog the list can detect.
// This includes an unaccepted allow, a dialog that kept out the first prompt, a resting Claude's picker (#4941),
// and a resting herdr Codex's hook review (#27041). A forced close needs a fresh screen read for a screen-only dialog.
func (n *Node) waitsOnUser(ctx context.Context, id string) bool {
	a, ok := n.agent(id)
	if !ok {
		return false
	}
	if a.AgentStatus == proto.StatusBlocked {
		return true
	}
	n.mu.Lock()
	onList := n.onAgentsList[id]
	n.mu.Unlock()
	if onList || n.isDriving(id) {
		return false
	}
	// A host that still calls an unaccepted allow or a lost first prompt working can leave a dialog
	// holding the terminal. Those rows are blocked (sessions.go), so close may act only when the
	// current screen still shows that dialog; a plain working Agent is never read.
	if n.allowDialog(id) != "" || n.lostFirstPromptDialog(id) {
		return n.dialogShown(ctx, a.PaneID)
	}
	// Use the list's codexTurnOver correction so a hook review listed as blocked gets the same screen check here.
	status := a.AgentStatus
	if a.Agent == "codex" && status == proto.StatusWorking && n.codexTurnOver(id, time.Now()) {
		status = proto.StatusDone
	}
	if restingCodexPane(a, status) {
		return n.codexHooksShown(ctx, a.PaneID)
	}
	return restingClaude(a, a.AgentStatus) && n.dialogShown(ctx, a.PaneID)
}

// dialogShown reads the pane now: a forced close must not act on a dialog already gone.
func (n *Node) dialogShown(ctx context.Context, pane string) bool {
	text, err := n.dialogScreen(ctx, pane)
	return err == nil && screen.DialogHead(text) != ""
}

// codexHooksShown rechecks the recognized resting dialog before a forced close.
func (n *Node) codexHooksShown(ctx context.Context, pane string) bool {
	text, err := n.dialogScreen(ctx, pane)
	return err == nil && (screen.CodexHooksReview(text) || screen.CodexRateLimitPicker(text) != nil)
}

// lostFirstPromptDialog: the first message was kept out by a dialog, even when the host or a transcript in
// progress has since called the Agent working. Other lost-first reasons are not dialogs and stay closed.
func (n *Node) lostFirstPromptDialog(id string) bool {
	p, ok := n.lostFirst.get(id)
	return ok && (p.why == lostDialog || p.why == lostWorkDialog())
}
