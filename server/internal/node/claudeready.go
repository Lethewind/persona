package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/screen"
)

// The pure Claude-ready screen classification and key selection live in
// agentexec/claude/readyscreen.go; the polling state machine (waitReady's
// look/count/retry/transition loop) now lives in agentexec/claude/readyflow.go.
// This file keeps the node-owned timing knobs, the Port/Probe/Exit adapters and
// the same-name wrappers so the start path and white-box tests are stable.

// screenDialog is a dialog read off a pane (screen.ParseDialog); named here for
// the historical white-box surface.
type screenDialog = screen.Dialog

// claudeStartWait is how long a new tab's shell may take to run claude: on a machine busy with a dozen agents,
// loading ~/.zshrc took most of a minute (#1396). claudeReadyWait is how long claude then has to show its input box.
// A node's claudeStart and claudeReady replace them when set (tests shorten both): fields, not package variables a
// test reassigns, since a start's goroutine reads them after the request that began it has returned (#4800).
const claudeStartWait, claudeReadyWait = 3 * time.Minute, time.Minute

// claudeGoneWait is how long herdr may go without naming the claude it saw in a starting pane, with only a shell in
// front, before the start fails as claude having exited (#1447): a wrapper that runs claude twice is back in it sooner.
const claudeGoneWait = 3 * time.Second

// bypassConfirmTries is how many times a start presses "Yes, I accept"; a confirmation still on screen after that is
// reported (bypassNotAccepted) instead of pressed again. The value is owned by the sink state machine.
const bypassConfirmTries = claude.BypassConfirmTries

const bypassNotAccepted = claude.BypassNotAccepted

// claudeWaits is how long this node's starts wait for the shell to run claude, then for claude's input box.
func (n *Node) claudeWaits() (start, ready time.Duration) {
	start, ready = claudeStartWait, claudeReadyWait
	if n.claudeStart > 0 {
		start = n.claudeStart
	}
	if n.claudeReady > 0 {
		ready = n.claudeReady
	}
	return start, ready
}

// readinessPoll keeps normal terminal starts at their existing cadence. Scripted
// hosts produce their frames and rollouts synchronously and can be observed sooner.
func (n *Node) readinessPoll() time.Duration {
	if n.readyPoll > 0 {
		return n.readyPoll
	}
	return 500 * time.Millisecond
}

// startWait bounds a whole start: the shell, claude, and the first message after.
func (n *Node) startWait() time.Duration {
	start, ready := n.claudeWaits()
	return start + ready + 30*time.Second
}

// readyPort adapts the Node/host/dialog effects to claude.ReadyPort.
type readyPort struct{ n *Node }

func (p readyPort) PaneHostFlags(pane string) (herdr, needsEvidence bool) {
	h, _, _ := p.n.paneHost(pane)
	_, herdr = h.(*herdrHost)
	return herdr, startNeedsEvidence(h)
}

func (p readyPort) ReadPane(ctx context.Context, pane, source string, lines int) (string, error) {
	return p.n.readPane(ctx, pane, source, lines)
}

func (p readyPort) PaneGone(err error) bool { return errors.Is(err, errNoOrcaTerminal) }

func (p readyPort) SendKeys(ctx context.Context, pane string, keys ...string) {
	_ = p.n.sendKeys(ctx, pane, keys...)
}

func (p readyPort) Pause(d time.Duration) { time.Sleep(d) }

func (p readyPort) MatchDialog(screenText string, acceptBypass, declineExternal bool) (string, bool, []string) {
	d, keys := matchStartDialog(claudeStartDialogs, screenText, startDialogPolicy{
		AcceptBypass:           acceptBypass,
		DeclineExternalImports: declineExternal,
	})
	if d == nil {
		return "", false, nil
	}
	return d.Name, d.Started, keys
}

func (p readyPort) UnknownDialog(screenText string, acceptBypass, declineExternal bool) *screen.Dialog {
	return unknownStartDialog(screenText, startDialogPolicy{
		AcceptBypass:           acceptBypass,
		DeclineExternalImports: declineExternal,
	})
}

func (p readyPort) DialogError(d *screen.Dialog) error { return unknownDialogError(d) }

func (p readyPort) ExternalImportsShown(screenText string) bool {
	return externalImportsShown(screenText)
}

func (p readyPort) MayHaveShellMiss(screenText string) bool { return mayHaveShellMiss(screenText) }

func (p readyPort) PaneAgent(ctx context.Context, pane string) (*host.Agent, error) {
	return p.n.paneAgent(ctx, pane)
}

func (p readyPort) ShellBackOrUnknown(ctx context.Context, pane string) bool {
	return p.n.shellBackOrUnknown(ctx, pane)
}

func (p readyPort) LineRejectedError(line string) error { return &startLineRejected{line: line} }

func (p readyPort) ForegroundNames(ctx context.Context, pane string) []string {
	h, ref, err := p.n.paneHost(pane)
	if err != nil {
		return nil
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return nil
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil {
		return nil
	}
	return names
}

func (p readyPort) OnboardingBlockHint(ctx context.Context) string {
	return p.n.onboardingBlockHint(ctx)
}

func (p readyPort) NotDelivered(wait time.Duration) error { return startNotDelivered(wait) }

// readyProbeAdapter exposes the unexported startProbe evidence surface.
type readyProbeAdapter struct{ p *startProbe }

func (a *readyProbeAdapter) Echoed(screenText string) bool { return a.p.echoed(screenText) }
func (a *readyProbeAdapter) ClaudeCame(screenText string) bool {
	return a.p.claudeCame(screenText)
}
func (a *readyProbeAdapter) MayBeRejected(screenText string) bool {
	return a.p.mayBeRejected(screenText)
}
func (a *readyProbeAdapter) Verdict(screenText string, shellBack func() bool) (error, string) {
	return a.p.verdict(screenText, shellBack)
}
func (a *readyProbeAdapter) RejectedLine(screenText string) string {
	return a.p.rejectedLine(screenText)
}
func (a *readyProbeAdapter) Unread() bool                 { return a.p.unread() }
func (a *readyProbeAdapter) AcceptBypass() bool           { return a.p.acceptBypass }
func (a *readyProbeAdapter) DeclineExternalImports() bool { return a.p.declineExternalImports }

// readyExitAdapter keeps the stateful paneStartExit sample progress.
type readyExitAdapter struct {
	e *paneStartExit
	n *Node
}

func (a *readyExitAdapter) Check(ctx context.Context, pane, engine, screenText string) error {
	return a.e.check(ctx, a.n, pane, engine, screenText)
}

// waitReady polls until claude's input box is on screen, accepting the folder-trust dialog on the way. The state
// machine lives in claude.WaitReady; this shell supplies the node timing knobs and adapters.
func (n *Node) waitReady(ctx context.Context, pane string, probe *startProbe) (*host.Agent, error) {
	start, ready := n.claudeWaits()
	timing := claude.NewReadyTiming(start, ready, n.readinessPoll(), claudeGoneWait)
	var rp claude.ReadyProbe
	if probe != nil {
		rp = &readyProbeAdapter{p: probe}
	}
	exit := &readyExitAdapter{e: &paneStartExit{}, n: n}
	if probe != nil {
		exit.e.file = probe.startFile
	}
	return claude.WaitReady(ctx, pane, rp, exit, timing, readyPort{n})
}

// claudeStalled is the node-visible alias for the extracted stalled error, so
// control and evidence tests keep their errors.As target.
type claudeStalled = claude.Stalled

// unrecognisedClaude is why a start in a herdr pane failed whose claude showed its input box while herdr never
// reported it, with the programs herdr sees in front of the pane.
func (n *Node) unrecognisedClaude(ctx context.Context, pane string, wait time.Duration) error {
	return claude.UnrecognisedClaudeError(ctx, pane, wait, readyPort{n})
}

// shellInFront: the pane's host names its foreground programs and they are all shells (the agent in it has exited).
func (n *Node) shellInFront(ctx context.Context, pane string) bool {
	return claude.ReadyShellInFront(ctx, pane, readyPort{n})
}

func inputBoxVisible(screenText string) bool { return claude.InputBoxVisible(screenText) }

func trustKeys(screenText string) []string { return claude.TrustKeys(screenText) }

const themePickerQuestion = claude.ThemePickerQuestion

func firstRunKeys(screenText string) []string { return claude.FirstRunKeys(screenText) }

func themePickerKeys(screenText string) []string { return claude.ThemePickerKeys(screenText) }

func securityNotesKeys(screenText string) []string { return claude.SecurityNotesKeys(screenText) }

func unframed(screenText string) string { return claude.Unframed(screenText) }

func styleChoice(line string) string { return claude.StyleChoice(line) }

const bypassConfirmQuestion = claude.BypassConfirmQuestion

func bypassConfirmKeys(screenText string) []string { return claude.BypassConfirmKeys(screenText) }

func firstRunScreen(screenText string) string { return claude.FirstRunScreen(screenText) }

// claudeStartupError names a fatal startup line the shell or claude printed, or
// the first-run screen the node cannot complete; "" when the screen is fine.
func claudeStartupError(text string) string { return claude.StartupError(text) }

func lastLines(s string, n int) string { return osproc.LastLines(s, n) }

// paneGoneLooks: this many looks in a row (500 ms apart) at which the pane's host lists no such pane end a start
// whose claude has not come: a pane that is gone does not come back.
const paneGoneLooks = claude.PaneGoneLooks

// goneLooks counts the looks in a row whose error says the pane's host lists no such pane (Orca's errNoOrcaTerminal),
// rather than failing to answer: n+1 then, else 0.
func goneLooks(n int, err error) int {
	return claude.GoneLooks(n, errors.Is(err, errNoOrcaTerminal))
}

// errPaneGone: not a slow shell, the node lost the pane (closed, or its engine moved it where the node does not find
// it, #5547).
func errPaneGone() error { return claude.PaneGoneError() }
