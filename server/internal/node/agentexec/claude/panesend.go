package claude

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/screen"
)

// PaneTiming is how long a send to a Claude Code pane waits for each thing, and how often it looks. The zero value
// waits for nothing: the box is looked at once, right after the typing. Like the ports below it is an alias of an
// unexported struct, so the package gains no exported-field record.
type PaneTiming = paneTiming

type paneTiming struct {
	// Grace is how long a prompt may sit in Claude's input box before Confirm presses Enter for it.
	Grace time.Duration
	// Look is how often the transcript is looked at during Grace: a prompt it already has ends the grace (#1707).
	Look time.Duration
	// Window is how long after typing Confirm waits for the transcript to take a prompt, looking at the input box every
	// Poll (#6428). Zero: one look, nothing confirmed.
	Window, Poll time.Duration
	// StaleSettle is how long Type waits for the host's blocked status to catch up with a screen that shows no dialog;
	// StalePoll the interval between tries.
	StaleSettle, StalePoll time.Duration
}

// DefaultPaneTiming is the timing of a real terminal.
func DefaultPaneTiming() PaneTiming {
	return PaneTiming{
		Grace: 2 * time.Second, Look: 100 * time.Millisecond,
		Window: 15 * time.Second, Poll: time.Second,
		StaleSettle: 4 * time.Second, StalePoll: 300 * time.Millisecond,
	}
}

// PaneSendPorts are what Type and Confirm need of the terminal and of the session's transcript. Every one is set.
type PaneSendPorts = paneSendPorts

type paneSendPorts struct {
	// Prompt pastes text into the pane and submits it.
	Prompt func(ctx context.Context, pane, text string) error
	// ReadPlainScreen is the visible screen without colors, ReadScreen the one with them, or its bottom rows when the
	// host cannot send it whole.
	ReadPlainScreen, ReadScreen func(ctx context.Context, pane string) (string, error)
	SendKeys                    func(ctx context.Context, pane string, keys ...string) error
	// Stuck reports whether box, the input box's text, is what was just prompted.
	Stuck func(box, prompted string) bool
	// WatchTook reports whether the transcript got the prompt since the typing began, WatchUsable whether it can still
	// tell: false without a transcript, or once it was written anew.
	WatchTook, WatchUsable func() bool
	Logf                   func(format string, args ...any)
}

// ErrStuckInBox: the prompt stayed in the input box although Enter was pressed for it. It is on the computer, not in
// the conversation.
var ErrStuckInBox = errors.New("the prompt is still in Claude's input box after Enter")

// DialogOnScreen: a dialog was on the screen when the prompt was about to be tried again, so nothing was typed. Plain is
// that screen, for the caller to word its refusal; the error's text leaves it out, so that it reaches no log.
type DialogOnScreen = dialogOnScreen

type dialogOnScreen struct{ Plain string }

func (*dialogOnScreen) Error() string { return "a dialog is open on Claude's screen" }

// Type prompts Claude with text, and again when the host refused it as blocked (nothing typed) while the screen, read
// just before, showed no dialog: the host's status lags the screen. An Esc that closed the dialog (an interrupt, the
// /effort picker closed) leaves herdr calling the agent blocked for a moment, and the interrupt's next instruction was
// refused for a dialog already gone. Before each try the screen is read again: a dialog on it now is a DialogOnScreen,
// nothing typed; one the screen cannot show keeps the host's refusal, the first one. The first answer other than
// blocked is returned.
func Type(ctx context.Context, pane, text string, p PaneSendPorts, t PaneTiming) error {
	blocked := p.Prompt(ctx, pane, text)
	if !hostSaysBlocked(blocked) {
		return blocked
	}
	for end := time.Now().Add(t.StaleSettle); time.Now().Before(end); {
		select {
		case <-ctx.Done():
			return blocked
		case <-time.After(t.StalePoll):
		}
		s, err := p.ReadPlainScreen(ctx, pane)
		if err != nil {
			return blocked
		}
		if plain := screen.Plain(s); screen.DialogHead(plain) != "" || screen.Choosing(plain) {
			return &DialogOnScreen{Plain: plain}
		}
		if err := p.Prompt(ctx, pane, text); !hostSaysBlocked(err) {
			if err == nil {
				p.Logf("send to %s: went in once the host stopped calling the agent blocked", pane)
			}
			return err
		}
	}
	p.Logf("send to %s refused: the host still calls the agent blocked though its screen shows no dialog", pane)
	return blocked
}

// hostSaysBlocked: the host refused a prompt, nothing typed, because it holds the agent blocked on a dialog (herdr's
// agent_blocked, herdr-core's blocked, Orca's permission wait).
func hostSaysBlocked(err error) bool {
	return errors.Is(err, host.ErrAgentBlocked) || errors.Is(err, host.ErrNotDelivered) && errors.Is(err, host.ErrDialogOpen)
}

// Confirm presses Enter once when what was just prompted is in Claude's input box after Grace (cut short once the
// transcript has the prompt: waitGrace).
// Seen with images (2026-10-31 and 11-01, Claude Code 2.1.206, a photo from the phone): the text and its
// `[Image #n]` chip sat in the box, the agent `done`, until Enter was pressed on the computer; 42 tries in an
// isolated herdr did not repeat it, so the cause is unknown. Only the box after the grace counts: right after the
// paste it can show something else for a moment (the first version gave up on that and missed one). A box that
// shows anything else is left alone.
//
// One look after the grace missed it too (#6428, 2026-11-07, Claude Code 2.1.310, two screenshots of 1-2 MB from the
// web): the send answered 200, and the text with its chips sat in the box for the next hour. So until the transcript
// shows the prompt went in (WatchTook: a line written after typing began that is this prompt), the box is looked at
// again every Poll, up to Window after typing, and Enter is pressed once when it shows the prompt. A prompt still
// there at the end, Enter pressed, is ErrStuckInBox. One look, as before, without a transcript to watch (no file, a
// slash command or `!` line, which the transcript never takes as a prompt) or a screen to look at (botmux, a read that
// failed); a window that ends with the box showing anything else is logged and counts as sent, as before. An Enter the
// host failed to send was not pressed: it is tried again while the box shows the prompt, and is ErrStuckInBox when no
// look is left. It returns the screen it read last ("" when none), for the caller to look for a guide. A finished pane
// is reported so that the caller can check for a transcript echo.
func Confirm(ctx context.Context, pane, text string, typedAt time.Time, p PaneSendPorts, t PaneTiming) (string, error) {
	if !waitGrace(ctx, p, t, t.Grace) {
		return "", nil
	}
	end := typedAt.Add(t.Window)
	var last string
	entered := false
	for look := 1; ; look++ {
		s, err := p.ReadScreen(ctx, pane)
		if errors.Is(err, herdr.ErrTerminalFinished) {
			return last, err
		}
		if err != nil {
			if look == 1 {
				return "", nil // no screen: as before, nothing says it was lost
			}
			p.Logf("cannot read %s %s after a prompt: %v", pane, time.Since(typedAt).Round(100*time.Millisecond), err)
		} else {
			last = s
			if screen.Guide(screen.Plain(s)) != "" {
				return s, nil // it took the prompt, or came up after it: the caller declines it
			}
		}
		in := screen.ClaudeInput(s)
		stuck := err == nil && in.Box && in.Draft && p.Stuck(in.Text, text)
		if t.Window > 0 && p.WatchTook() {
			return last, nil
		}
		confirm := t.Window > 0 && p.WatchUsable() // not a transcript that shrank: it tells nothing more
		switch {
		case stuck && !entered:
			p.Logf("prompt still in the input box of %s %s after typing, pressing enter", pane, time.Since(typedAt).Round(100*time.Millisecond))
			err := p.SendKeys(ctx, pane, "enter")
			if errors.Is(err, herdr.ErrTerminalFinished) {
				return last, err
			}
			if err == nil {
				entered = true
				end = later(end, time.Now().Add(t.Grace)) // the Enter gets its time too
				break
			}
			p.Logf("cannot press enter in %s: %v", pane, err)
			if !confirm || ctx.Err() != nil || !time.Now().Before(end) {
				return last, fmt.Errorf("%w: %w", ErrStuckInBox, err)
			}
		case stuck && !time.Now().Before(end):
			p.Logf("prompt still in the input box of %s after Enter, %s after typing", pane, time.Since(typedAt).Round(time.Second))
			return last, ErrStuckInBox
		}
		if !confirm {
			return last, nil
		}
		if !time.Now().Before(end) {
			p.Logf("the transcript has not shown the prompt to %s %s after typing", pane, time.Since(typedAt).Round(time.Second))
			return last, nil
		}
		// the next look at the box: after Poll, or as soon as the transcript has the prompt (#36087)
		if !waitGrace(ctx, p, t, t.Poll) {
			return last, nil
		}
	}
}

// waitGrace waits out d (Grace, or Poll between looks at the box), or less once the transcript took the prompt (#1707,
// #36087): Claude usually writes it well within a second, and the rest only guards prompts the transcript never gets
// (one stuck in the box, one a guide took), which still wait all of it. The screen read after it still looks for a
// guide. No transcript, or no confirming (Window 0): all of d, as before. False when ctx ended.
func waitGrace(ctx context.Context, p PaneSendPorts, t PaneTiming, d time.Duration) bool {
	end := time.Now().Add(d)
	look := d
	if t.Window > 0 && p.WatchUsable() {
		look = t.Look
	}
	for {
		left := time.Until(end)
		if left <= 0 || look < d && p.WatchTook() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(left, look)):
		}
	}
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
