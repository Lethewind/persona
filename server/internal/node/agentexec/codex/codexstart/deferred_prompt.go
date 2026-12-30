package codexstart

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/screen"
)

// DeferredPasteConfirmMax bounds how long an oversized initial prompt waits for
// Windows ConPTY to finish rendering the paste into Codex's composer before
// pressing Enter.
const DeferredPasteConfirmMax = 90 * time.Second

// DeferredConfirmTimeout scales the composer-confirmation budget to prompt's
// Unicode rune count while leaving at least half of startWait for rollout
// confirmation after Enter.
func DeferredConfirmTimeout(prompt string, startWait, dialogPause time.Duration) time.Duration {
	timing := DefaultPasteTiming()
	need := timing.ShowBase + time.Duration(utf8.RuneCountInString(prompt))*timing.PerRune + max(dialogPause, 0)
	capWait := DeferredPasteConfirmMax
	if startWait > 0 {
		if half := startWait / 2; half < capWait {
			capWait = half
		}
		if capWait <= 0 {
			capWait = startWait
		}
	}
	if need > capWait {
		return capWait
	}
	return need
}

// DeliverDeferredPrompt delivers an oversized initial prompt into a ready Codex
// composer without putting the prompt on Windows' CreateProcessW command line.
//
// On hosts that support separate paste and Enter (classic herdr, Orca, Tern),
// it writes one bracketed-paste frame and waits for RequiredStableLooks
// consecutive polls (default 2, matching ConPTY key-stream safety) where
// BoxShows confirms the full prompt before pressing Enter. On hosts that only
// support whole-prompt submission (Herdr Core), it submits once through Prompt
// and never retries an ambiguous write.
//
// sent is false only when failure occurred before any input could reach Codex.
func DeliverDeferredPrompt(ctx context.Context, pane, prompt string, p FirstInputPorts) (sent bool, err error) {
	now := p.Now
	if now == nil {
		now = time.Now
	}
	wait := p.Wait
	if wait == nil {
		wait = func(c context.Context, d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-c.Done():
				return false
			case <-t.C:
				return true
			}
		}
	}
	timeout := p.ConfirmTimeout
	if timeout <= 0 {
		timeout = DeferredConfirmTimeout(prompt, DefaultStartWait, p.DialogPause)
	}
	requiredLooks := p.RequiredStableLooks
	if requiredLooks <= 0 {
		requiredLooks = 2
	}
	markUncertain := func(e error) error {
		if e == nil || p.Uncertain == nil {
			return e
		}
		return p.Uncertain(e)
	}
	unconfirmed := func(view string) error {
		if p.PromptUnconfirmed != nil {
			return p.PromptUnconfirmed(view)
		}
		return fmt.Errorf("Codex first prompt unconfirmed (%s)", view)
	}
	notifyErr := func(e error) {
		if e != nil && p.OnError != nil {
			p.OnError(pane, e)
		}
	}

	confirm, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline := now().Add(timeout)

	skipped, replayed := false, false
	skipUpdate := func() (bool, error) {
		if skipped || p.ReadVisible == nil || p.SkipUpdateKeys == nil {
			return false, nil
		}
		text, readErr := p.ReadVisible(confirm, pane)
		if readErr != nil {
			return false, readErr
		}
		keys := p.SkipUpdateKeys(text)
		if keys == nil {
			return false, nil
		}
		if keyErr := p.SendKeys(confirm, pane, keys...); keyErr != nil {
			notifyErr(keyErr)
			return false, keyErr
		}
		skipped = true
		if !wait(confirm, p.DialogPause) {
			return true, confirm.Err()
		}
		return true, nil
	}

	if p.Ready != nil {
		for {
			if readyErr := p.Ready(confirm, pane); readyErr != nil {
				ok, skipErr := skipUpdate()
				if skipErr != nil {
					return false, skipErr
				}
				if ok {
					continue
				}
				return false, readyErr
			}
			break
		}
	}

	scrubbed := prompt
	if p.InertControls != nil {
		scrubbed = p.InertControls(scrubbed)
	}

	if p.CanTypeText != nil && !p.CanTypeText(pane) {
		if p.Prompt == nil {
			return false, errors.New("host cannot submit deferred Codex prompt")
		}
		if promptErr := p.Prompt(confirm, pane, scrubbed); promptErr != nil {
			notifyErr(promptErr)
			if p.NotDelivered != nil && p.NotDelivered(promptErr) {
				return false, promptErr
			}
			return true, markUncertain(promptErr)
		}
		return true, nil
	}

	payload := scrubbed
	if p.Paste != nil {
		payload = p.Paste(payload)
	}
	if sendErr := p.SendText(confirm, pane, payload); sendErr != nil {
		notifyErr(sendErr)
		if p.NotDelivered != nil && p.NotDelivered(sendErr) {
			return false, sendErr
		}
		return true, markUncertain(sendErr)
	}

	var s screen.CodexScreen
	shown := 0
	postPasteSkipped := false
	for {
		if !wait(confirm, p.Step) {
			if ctx.Err() != nil {
				return true, markUncertain(ctx.Err())
			}
			return true, markUncertain(unconfirmed(s.View))
		}
		var screenErr error
		if s, screenErr = p.Screen(confirm, pane); screenErr != nil {
			notifyErr(screenErr)
			return true, markUncertain(screenErr)
		}
		if s.View == screen.CodexComposer {
			if len(s.Queued) == 0 && BoxShows(s.Draft, scrubbed) {
				shown++
				if shown >= requiredLooks {
					enterErr := p.SendKeys(confirm, pane, "enter")
					notifyErr(enterErr)
					return true, markUncertain(enterErr)
				}
				continue
			}
			shown = 0
			if postPasteSkipped && !replayed && s.Draft == "" && len(s.Queued) == 0 {
				replayed = true
				if sendErr := p.SendText(confirm, pane, payload); sendErr != nil {
					notifyErr(sendErr)
					return true, markUncertain(sendErr)
				}
				continue
			}
		} else {
			shown = 0
			if ok, skipErr := skipUpdate(); skipErr != nil {
				return true, markUncertain(skipErr)
			} else if ok {
				postPasteSkipped = true
				continue
			}
		}
		if now().After(deadline) {
			return true, markUncertain(unconfirmed(s.View))
		}
	}
}

// DeliverDeferredStart delivers an oversized initial prompt into an already
// open Codex composer and waits for the complete first message to appear in a
// fresh rollout, sharing the wait's limit from startedAt.
func DeliverDeferredStart(
	ctx context.Context,
	pane, cwd, prompt string,
	startedAt, began time.Time,
	input FirstInputPorts,
	wait Wait,
) (id string, sent bool, err error) {
	budget := wait.limit
	if budget <= 0 {
		budget = DefaultStartWait
	}
	if !startedAt.IsZero() {
		if elapsed := time.Since(startedAt); elapsed > 0 {
			budget -= elapsed
		}
	}
	if budget < time.Second {
		budget = time.Second
	}
	deadline := time.Now().Add(budget)
	if input.ConfirmTimeout <= 0 {
		input.ConfirmTimeout = DeferredConfirmTimeout(prompt, budget, input.DialogPause)
	}
	sent, err = DeliverDeferredPrompt(ctx, pane, prompt, input)
	if err != nil {
		return "", sent, err
	}
	remaining := time.Until(deadline)
	floor := max(wait.poll, time.Second)
	if remaining < floor {
		remaining = floor
	}
	wait.limit = remaining
	id, err = wait.Thread(ctx, cwd, prompt, began)
	return id, sent, err
}

// DeliverDeferredResume waits for a resumed Codex pane's composer box, delivers
// an oversized prompt, and confirms submission cleared the composer. On an
// adopted pane, failures after input may have reached Codex are wrapped with
// unconfirmed so the caller never replays the message.
func DeliverDeferredResume(
	ctx context.Context,
	pane, prompt string,
	budget time.Duration,
	waitBox func(context.Context, string, time.Duration) error,
	input FirstInputPorts,
	confirmSubmitted func(context.Context, string) error,
	adopted bool,
	unconfirmed func(error) error,
) error {
	if err := waitBox(ctx, pane, budget); err != nil {
		return err
	}
	if input.ConfirmTimeout <= 0 {
		input.ConfirmTimeout = DeferredConfirmTimeout(prompt, budget, input.DialogPause)
	}
	sent, err := DeliverDeferredPrompt(ctx, pane, prompt, input)
	if err != nil {
		if adopted && sent && unconfirmed != nil {
			return unconfirmed(err)
		}
		return err
	}
	if err := confirmSubmitted(ctx, pane); err != nil {
		if adopted && unconfirmed != nil {
			return unconfirmed(err)
		}
		return err
	}
	return nil
}
