package claude

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Ready flow: the polling state machine that waits for a Claude start to reach
// its input box, answering the start-up dialogs the node owns. The pure screen
// classification lives in readyscreen.go; this file owns the look/count/retry
// transitions and the deadline decisions. All host, pane, dialog-table and
// probe effects arrive through ReadyPort / ReadyProbe / ReadyExitChecker so the
// loop is independent of the node package and its test knobs stay node-owned.

// Dialog name literals, identical to the node's start-dialog table names.
const (
	readyDialogBypass          = "claude_bypass_confirm"
	readyDialogAutoMode        = "claude_auto_mode_default"
	readyDialogAutoCompact     = "claude_autocompact_threshold"
	readyDialogExternalImports = "claude_external_imports"
)

// BypassConfirmTries is how many times a start presses "Yes, I accept"; a
// confirmation still on screen after that is reported instead of pressed again.
const BypassConfirmTries = 3

// PaneGoneLooks is the consecutive no-such-pane looks that end a not-yet-running
// start as the pane being gone.
const PaneGoneLooks = 6

// UnknownDialogLooks is how many consecutive looks an unrecognized dialog must
// stay before it is reported.
const UnknownDialogLooks = 6

// ReadyStreakNeeded is the number of consecutive quiet input-box looks that
// confirm Claude is ready.
const ReadyStreakNeeded = 2

// BypassNotAccepted is the terminal message when the Bypass confirmation does
// not clear after the allowed accept presses.
const BypassNotAccepted = "Claude Code's Bypass Permissions confirmation stayed on screen after Persona chose \"Yes, I accept\" " +
	"for this start: accept it in a terminal on this machine, or start the session in another permission mode"

// ReadyTiming carries the node-owned wait cadence for one start. All fields are
// private; NewReadyTiming is the only constructor.
type ReadyTiming struct {
	start time.Duration
	ready time.Duration
	poll  time.Duration
	gone  time.Duration
}

// NewReadyTiming builds the wait timing from the node's test-overridable fields.
func NewReadyTiming(start, ready, poll, gone time.Duration) ReadyTiming {
	return ReadyTiming{start: start, ready: ready, poll: poll, gone: gone}
}

// ReadyProbe is the start command's evidence/rejection probe. The node adapter
// wraps its unexported startProbe.
type ReadyProbe interface {
	Echoed(screen string) bool
	ClaudeCame(screen string) bool
	MayBeRejected(screen string) bool
	Verdict(screen string, shellBack func() bool) (refused error, other string)
	RejectedLine(screen string) string
	Unread() bool
	AcceptBypass() bool
	DeclineExternalImports() bool
}

// ReadyExitChecker reports whether the start's pane engine has exited. The node
// adapter wraps the stateful paneStartExit so its sample progress persists.
type ReadyExitChecker interface {
	Check(ctx context.Context, pane, engine, screen string) error
}

// ReadyPort names the node/host/dialog capabilities WaitReady needs.
type ReadyPort interface {
	// PaneHostFlags reports whether the pane's host is herdr and whether its
	// word alone is insufficient evidence (Orca).
	PaneHostFlags(pane string) (herdr, needsEvidence bool)
	ReadPane(ctx context.Context, pane, source string, lines int) (string, error)
	// PaneGone reports whether err is the host's no-such-pane error.
	PaneGone(err error) bool
	SendKeys(ctx context.Context, pane string, keys ...string)
	// Pause waits for the dialog's keys to take effect. The node implementation
	// keeps the historical uninterruptible one-second settle.
	Pause(d time.Duration)
	// MatchDialog classifies the dialog the node answers by itself, returning
	// its table name, whether answering it proves Claude started and the keys.
	MatchDialog(screen string, acceptBypass, declineExternal bool) (name string, started bool, keys []string)
	UnknownDialog(screen string, acceptBypass, declineExternal bool) *screen.Dialog
	DialogError(d *screen.Dialog) error
	ExternalImportsShown(screen string) bool
	MayHaveShellMiss(screen string) bool
	PaneAgent(ctx context.Context, pane string) (*host.Agent, error)
	ShellBackOrUnknown(ctx context.Context, pane string) bool
	LineRejectedError(line string) error
	ForegroundNames(ctx context.Context, pane string) []string
	OnboardingBlockHint(ctx context.Context) string
	NotDelivered(wait time.Duration) error
}

// PaneGoneError is the terminal error for a pane that disappeared.
func PaneGoneError() error {
	return errors.New("claude did not start: the new tab's pane could not be found any more")
}

// StartupError names a fatal startup line the shell or claude printed, or the
// first-run screen the node cannot complete; "" when the screen is fine.
func StartupError(text string) string {
	if reason := startupErrorLine(text, "There's an issue with the selected model", "There’s an issue with the selected model",
		"Warning: Unknown --effort value", "No conversation found with session ID", "Error: No conversation found"); reason != "" {
		return reason
	}
	return FirstRunScreen(Unframed(text))
}

func startupErrorLine(text string, prefixes ...string) string {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "│┃╎•✖×⎿"))
		for _, prefix := range prefixes {
			if strings.HasPrefix(line, prefix) {
				return strings.TrimSpace(strings.TrimRight(line, "│┃╎ "))
			}
		}
	}
	return ""
}

// ReadyStreakNext advances the consecutive quiet input-box count. It returns the
// new streak and whether the ready streak threshold was reached. A look that is
// not both quiet and showing the input box resets the streak.
func ReadyStreakNext(streak int, quietAndBox bool) (int, bool) {
	if !quietAndBox {
		return 0, false
	}
	streak++
	return streak, streak >= ReadyStreakNeeded
}

// GoneSinceTick advances the "only a shell in front after Claude was seen" timer.
// It resets when Claude was never seen or a non-shell program is in front, arms
// on the first qualifying look and reports exited once goneWait elapses.
func GoneSinceTick(since time.Time, now time.Time, sawClaude, shellInFront bool, goneWait time.Duration) (time.Time, bool) {
	if !sawClaude || !shellInFront {
		return time.Time{}, false
	}
	if since.IsZero() {
		return now, false
	}
	return since, now.Sub(since) >= goneWait
}

// ShellsInFront reports whether every foreground program is a shell.
func ShellsInFront(names []string) bool {
	if len(names) == 0 {
		return false
	}
	for _, name := range names {
		if !host.ShellProgram(name) {
			return false
		}
	}
	return true
}

// ReadyShellInFront answers whether the pane's foreground programs are all shells.
func ReadyShellInFront(ctx context.Context, pane string, port ReadyPort) bool {
	return ShellsInFront(port.ForegroundNames(ctx, pane))
}

// UnrecognisedClaudeError builds the diagnostic for a herdr pane whose Claude
// shows its input box while herdr never recognized it, naming the foreground
// programs the host sees.
func UnrecognisedClaudeError(ctx context.Context, pane string, wait time.Duration, port ReadyPort) error {
	sees := ""
	if names := port.ForegroundNames(ctx, pane); len(names) > 0 {
		sees = " (herdr sees " + strings.Join(names, ", ") + " in front)"
	}
	return fmt.Errorf("claude's input box is on screen but herdr did not recognise the agent within %s%s: is claude a wrapper? "+
		"herdr knows Claude by its process name, or by HERDR_AGENT=claude, which the node types in front of the launcher "+
		"in a bash, zsh, fish, sh, dash or ksh pane; herdr on Windows and before 0.7.1 (0.7.5 on macOS) ignores it, and a "+
		"launcher that runs another command first (an alias starting with export or cd) does not pass it on to claude", wait, sees)
}

// WaitReady polls until Claude's input box is on screen, accepting the
// folder-trust dialog on the way. See the node's historical waitReady doc for
// the full start/evidence/gone semantics; this is the moved state machine.
func WaitReady(ctx context.Context, pane string, probe ReadyProbe, exit ReadyExitChecker, timing ReadyTiming, port ReadyPort) (*host.Agent, error) {
	startWait, readyWait, poll, goneWait := timing.start, timing.ready, timing.poll, timing.gone
	deadline := time.Now().Add(startWait)
	running := false
	onHerdr, hostNeedsEvidence := port.PaneHostFlags(pane)
	ownEvidence := probe != nil && hostNeedsEvidence
	echoed := false // ownEvidence: the start's line has shown in the pane at some look
	started := func() {
		if !running {
			running = true
			deadline = time.Now().Add(readyWait)
		}
	}
	readyStreak := 0
	unrecognised := false   // at the last look herdr knew no claude in the pane while its input box was on screen
	sawClaude := false      // herdr has named claude in the pane
	var goneSince time.Time // since when herdr has named no agent there after sawClaude, with only a shell in front
	shellSaid := ""         // a not-found line the tab's shell printed after the command, of something else than it
	bypassTries := 0        // times the Bypass Permissions confirmation was accepted
	gone := 0               // looks in a row at which the pane's host listed no such pane
	dialogLooks := 0        // looks in a row at which a dialog none of the known dialogs is was on screen
	autoCompactAnswers := 0
	var dialog *screen.Dialog

	acceptBypass, declineExternal := false, false
	if probe != nil {
		acceptBypass = probe.AcceptBypass()
		declineExternal = probe.DeclineExternalImports()
	}
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
		screenText, err := port.ReadPane(ctx, pane, "visible", 60)
		gone = GoneLooks(gone, port.PaneGone(err))
		if gone >= PaneGoneLooks && !running {
			return nil, PaneGoneError()
		}
		if err != nil {
			continue
		}
		if ownEvidence && !echoed {
			echoed = probe.Echoed(screenText)
		}
		// The start-up dialogs the node answers by itself.
		if name, dStarted, keys := port.MatchDialog(screenText, acceptBypass, declineExternal); name != "" {
			switch name {
			case readyDialogBypass:
				if bypassTries >= BypassConfirmTries {
					return nil, errors.New(BypassNotAccepted)
				}
				bypassTries++
				log.Printf("start in pane %s: accepting Claude Code's Bypass Permissions confirmation (the start asked for bypass)", pane)
			case readyDialogAutoMode:
				log.Printf("start in pane %s: declining Claude Code's offer to make auto mode the default (keys %v)", pane, keys)
			case readyDialogAutoCompact:
				const answerLimit = 3
				if autoCompactAnswers == answerLimit {
					return nil, NewStalled(fmt.Errorf("Claude Code's /autocompact notice is still on screen after %d attempts to keep the current threshold", answerLimit))
				}
				autoCompactAnswers++
			case readyDialogExternalImports:
				log.Printf("start in pane %s: declining Claude Code's external instructions import (keys %v)", pane, keys)
			}
			if dStarted {
				started()
			}
			port.SendKeys(ctx, pane, keys...)
			readyStreak, dialogLooks = 0, 0
			port.Pause(time.Second)
			continue
		}
		if reason := StartupError(screenText); reason != "" {
			return nil, errors.New(reason)
		}
		// A dialog the node does not know, on a start.
		externalImports := false
		if probe != nil {
			if d := port.UnknownDialog(screenText, acceptBypass, declineExternal); d != nil {
				dialog = d
				dialogLooks++
				externalImports = port.ExternalImportsShown(screenText)
				if externalImports {
					started()
				}
			} else {
				dialog = nil
				dialogLooks = 0
			}
		}
		stuck := func() error {
			if running && dialog != nil && dialogLooks >= UnknownDialogLooks {
				log.Printf("start in pane %s: an unrecognized dialog blocks it: %q", pane, dialog.Question)
				return port.DialogError(dialog)
			}
			return nil
		}
		a, err := port.PaneAgent(ctx, pane)
		gone = GoneLooks(gone, port.PaneGone(err))
		if gone >= PaneGoneLooks && !running {
			return nil, PaneGoneError()
		}
		claudeAgent := err == nil && a != nil && a.Agent == "claude"
		if claudeAgent && ownEvidence && !running && !probe.ClaudeCame(screenText) {
			claudeAgent = false // the host's word alone: looked at as a tab where claude has not come
		}
		if !claudeAgent {
			// The tab's shell could not run the command, or did not take the typed line.
			if probe != nil && !sawClaude && !running && (port.MayHaveShellMiss(screenText) || probe.MayBeRejected(screenText)) {
				if full, rerr := port.ReadPane(ctx, pane, "recent-unwrapped", 60); rerr == nil {
					refused, other := probe.Verdict(full, func() bool { return port.ShellBackOrUnknown(ctx, pane) })
					if refused != nil {
						return nil, refused
					}
					if line := probe.RejectedLine(full); line != "" {
						return nil, port.LineRejectedError(line)
					}
					shellSaid = other
				}
			}
			if !sawClaude && exit != nil {
				if err := exit.Check(ctx, pane, "Claude Code", screenText); err != nil {
					return nil, err
				}
			}
			if onHerdr && (err == nil || errors.Is(err, host.ErrNoAgent)) {
				unrecognised = InputBoxVisible(screenText)
				// claude came up and exited: no input box will come.
				shellFront := ReadyShellInFront(ctx, pane, port)
				var exited bool
				goneSince, exited = GoneSinceTick(goneSince, time.Now(), sawClaude, shellFront, goneWait)
				if exited {
					return nil, errors.New("claude exited before showing its input box")
				}
			}
			if err := stuck(); err != nil {
				return nil, err
			}
			readyStreak = 0
			continue
		}
		sawClaude, goneSince = true, time.Time{}
		unrecognised = false
		started()
		if a.AgentStatus == proto.StatusBlocked && !externalImports {
			return a, nil // some other dialog; the phone shows it as a screen interaction
		}
		if err := stuck(); err != nil {
			return nil, err
		}
		// With claude in front, the screen decides, as long as it does not show a turn running.
		quiet := a.AgentStatus == proto.StatusIdle || a.AgentStatus == proto.StatusDone ||
			a.AgentStatus == proto.StatusUnknown && !strings.Contains(screenText, "esc to interrupt")
		nextStreak, ready := ReadyStreakNext(readyStreak, quiet && InputBoxVisible(screenText))
		readyStreak = nextStreak
		if ready {
			return a, nil
		}
	}
	if unrecognised {
		wait := startWait
		if running { // the trust dialog was answered: the wait after it
			wait = readyWait
		}
		return nil, UnrecognisedClaudeError(ctx, pane, wait, port)
	}
	if !running && shellSaid != "" {
		return nil, fmt.Errorf("claude did not start within %s: after the command the tab's shell printed %q", startWait, shellSaid)
	}
	if !running && gone > 0 {
		return nil, PaneGoneError()
	}
	if !running && ownEvidence && !echoed && probe.Unread() {
		return nil, port.NotDelivered(startWait)
	}
	if !running {
		return nil, fmt.Errorf("claude did not start within %s: the tab's shell had not run it yet (is the machine busy?)", startWait)
	}
	// A start stuck on first-run screens the screen matching does not name.
	if hint := port.OnboardingBlockHint(ctx); hint != "" {
		return nil, NewStalled(fmt.Errorf("claude did not become ready within %s of starting: %s", readyWait, hint))
	}
	return nil, NewStalled(fmt.Errorf("claude did not become ready within %s of starting", readyWait))
}
