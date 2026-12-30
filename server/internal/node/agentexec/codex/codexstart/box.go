package codexstart

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/screen"
)

// ErrBoxLate: Codex runs in the terminal but its input box did not come up in time.
var ErrBoxLate = errors.New("codex box late")

// Box waits for Codex's input box. It stops before answering any choice when the user needs to review hooks. Only a
// running Codex with no blocking dialog can be late. adopted is a start in a terminal the user had open.
func (w Wait) Box(ctx context.Context, adopted bool) error {
	deadline := time.Now().Add(w.limit)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(time.Until(deadline), w.poll)):
		}
		text, err := w.terminal.Read(ctx)
		if err != nil {
			continue
		}
		if err := w.terminal.Failure(ctx, text); err != nil {
			return err
		}
		if SignInScreen(text) { // no input box comes before someone signs in
			return NotSignedIn()
		}
		if screen.CodexHooksReview(text) {
			return PauseReview(text, HooksReview(ctx))
		}
		if keys := DialogKeys(text); keys != nil {
			_ = w.terminal.SendKeys(ctx, keys...)
			_ = hooks.SleepContext(ctx, w.dialogPause)
			continue
		}
		if screen.ReadCodex(text).View == screen.CodexComposer && !codexask.LoadingRE.MatchString(text) {
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.terminal.RunsCodex(ctx) {
		return ErrBoxLate
	}
	args := i18n.Args{"seconds": w.limit.Seconds()}
	if adopted { // Run Agent Here (#5504) leaves the user's pane open.
		return refuse("codex_no_box_here", i18n.T(i18n.Default, "node-codex-start.no_box_here", args), refusalData{Seconds: w.limit.Seconds()})
	}
	return refuse("codex_no_box", i18n.T(i18n.Default, "node-codex-start.no_box", args), refusalData{Seconds: w.limit.Seconds()})
}
