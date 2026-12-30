package codexstart

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// Terminal is the one terminal a start opened. The start recognised it when it opened it: the waits below look at it
// again and never go by a name or by another pane in the same directory.
type Terminal interface {
	// Read is what the terminal shows now.
	Read(ctx context.Context) (string, error)
	SendKeys(ctx context.Context, keys ...string) error
	// Failure is what ended the start in this terminal, which shows text; nil while it goes on.
	Failure(ctx context.Context, text string) error
	// RunsCodex reports whether Codex still runs in it.
	RunsCodex(ctx context.Context) bool
	// Threads are the recent rollouts of the Codex homes this terminal may write to.
	Threads() iter.Seq[codexask.LazyThread]
	// Claim binds thread to this terminal; false when another one has it.
	Claim(thread string) bool
}

// Wait is how long, and how often, one start looks at its terminal.
type Wait struct {
	terminal    Terminal
	poll, limit time.Duration
	dialogPause time.Duration
}

// NewWait looks at t every poll, for limit at most. dialogPause lets an answered dialog go before the next look, which
// would otherwise answer it again.
func NewWait(t Terminal, poll, limit, dialogPause time.Duration) Wait {
	return Wait{terminal: t, poll: poll, limit: limit, dialogPause: dialogPause}
}

// NotSignedIn is the refusal of a start that met Codex's sign-in screen (SignInScreen). Its code is what the hub words
// in the user's language and counts as the launcher's sign-in (launcher health's auth), never as a stalled start.
func NotSignedIn() error {
	return refuse(proto.CodeCodexNotLoggedIn, i18n.T(i18n.Default, "node-codex-start.not_logged_in"), refusalData{})
}

// HooksReview is the refusal of a paused start that cannot be resumed.
func HooksReview(ctx context.Context) error {
	return refuse(proto.CodeAgentStartStalled, i18n.T(i18n.From(ctx), "node-codex-start.hooks_review"),
		refusalData{Reason: proto.StartReasonHooksReview, TerminalAction: "review"})
}

// refusalData says of a refused start that nothing of its message went in, and why.
type refusalData struct {
	Delivered      string  `json:"delivered"`
	Reason         string  `json:"reason,omitempty"`
	Seconds        float64 `json:"seconds,omitempty"`
	TerminalAction string  `json:"terminal_action,omitempty"`
}

func refuse(code, message string, data refusalData) error {
	data.Delivered = "none"
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}

// DialogKeys answer what Codex shows before its input box as the user would for a start they asked for: the folder is
// trusted (they chose it), an update offer is skipped, with Skip's own key only and never enter, which would take the
// highlighted "Update now" and run the installer. nil when text shows neither.
func DialogKeys(text string) []string {
	if keys := TrustKeys(text); keys != nil {
		return keys
	}
	return codexask.SkipUpdateKeys(text)
}

// Thread waits until the start's own thread is claimed, the terminal shows a failure or the sign-in screen, or the
// limit passes. The thread is the one that began in cwd since began with prompt as its first message.
func (w Wait) Thread(ctx context.Context, cwd, prompt string, began time.Time) (string, error) {
	deadline := time.Now().Add(w.limit)
	matches := w.threads(cwd, prompt, began)
	for left := time.Until(deadline); left > 0; left = time.Until(deadline) {
		if !hooks.SleepContext(ctx, min(left, w.poll)) {
			return "", ctx.Err()
		}
		// A matching rollout in this directory can belong to a concurrent
		// launch. Never adopt one over a live startup review.
		text, err := w.terminal.Read(ctx)
		if err == nil && screen.CodexHooksReview(text) {
			return "", PauseReview(text, HooksReview(ctx))
		}
		for id := range matches {
			if w.terminal.Claim(id) {
				return id, nil
			}
		}
		if err != nil {
			continue
		}
		if err := w.terminal.Failure(ctx, text); err != nil {
			return "", err
		}
		if SignInScreen(text) {
			return "", NotSignedIn()
		}
		if keys := TrustKeys(text); keys != nil {
			_ = w.terminal.SendKeys(ctx, keys...)
			if !hooks.SleepContext(ctx, time.Second) {
				return "", ctx.Err()
			}
			continue
		}
		if keys := codexask.SkipUpdateKeys(text); keys != nil {
			_ = w.terminal.SendKeys(ctx, keys...)
			_ = hooks.SleepContext(ctx, w.dialogPause)
		}
	}
	message := i18n.T(i18n.From(ctx), "node-codex-start.thread_claim_timeout", i18n.Args{"seconds": w.limit.Seconds()})
	if w.terminal.RunsCodex(ctx) {
		return "", &rpc.Error{Code: proto.CodeAgentStartStalled, Message: message}
	}
	return "", errors.New(message)
}

// threads are the public ids of the threads this start may have made, looked for anew each time.
func (w Wait) threads(cwd, prompt string, began time.Time) iter.Seq[string] {
	resolved := cwd
	if r, err := filepath.EvalSymlinks(cwd); err == nil {
		resolved = r
	}
	here := func(candidate string) bool { return sameCwd(candidate, cwd, resolved, localpath.SameDir) }
	return func(yield func(string) bool) {
		for t := range w.terminal.Threads() {
			if id := t.StartedWith(prompt, began, here); id != "" && !yield(id) {
				return
			}
		}
	}
}

func sameCwd(candidate, requested, resolved string, sameDir func(left, right string) bool) bool {
	return candidate == requested || candidate == resolved || sameDir(candidate, requested) || sameDir(candidate, resolved)
}
