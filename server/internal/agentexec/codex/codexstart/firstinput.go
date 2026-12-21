package codexstart

import (
	"context"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/screen"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// FirstInputPorts are the node-owned screen/input boundaries the startup first
// prompt machine needs. Every effect (readPane, sendKeys, sendText, screen
// decode, clock waits) stays in the node root. The port set is an alias over an
// unexported struct so the library adds no exported-field record.
type FirstInputPorts = firstInputPorts

type firstInputPorts struct {
	// Ready reports whether the Codex composer is ready.
	Ready func(ctx context.Context, pane string) error
	// ReadVisible reads the visible pane text for dialog classification.
	ReadVisible func(ctx context.Context, pane string) (string, error)
	// SkipUpdateKeys classifies an update-offer screen into the keys that skip it.
	SkipUpdateKeys func(text string) []string
	// SendKeys sends the given keys.
	SendKeys func(ctx context.Context, pane string, keys ...string) error
	// SendText types the paste-chip-wrapped prompt.
	SendText func(ctx context.Context, pane, text string) error
	// Paste wraps the prompt with paste markers.
	Paste func(prompt string) string
	// InertControls scrubs terminal-unsafe control characters.
	InertControls func(text string) string
	// Screen decodes the Codex screen state.
	Screen func(ctx context.Context, pane string) (screen.CodexScreen, error)
	// Uncertain marks a delivery error as possibly delivered.
	Uncertain func(err error) error
	// PromptUnconfirmed builds the timeout's unconfirmed-paste error with view.
	PromptUnconfirmed func(view string) error
	// Wait sleeps for d unless ctx is done; returns false on cancellation.
	Wait func(ctx context.Context, d time.Duration) bool
	// ConfirmTimeout is the overall confirmation budget.
	ConfirmTimeout time.Duration
	// DialogPause is the pause after answering a dialog.
	DialogPause time.Duration
	// Step is the post-paste poll interval.
	Step time.Duration
}

// FirstInput drives only startup, including a waiting row's first message. It
// installs no update listener: it skips at most one recognized offer and
// replays a paste at most once, only into an empty unqueued composer after that
// skip. There has been no Enter at that point; it never clears or appends to a
// different draft.
func FirstInput(ctx context.Context, pane, prompt string, p FirstInputPorts) error {
	confirm, cancel := context.WithTimeout(ctx, p.ConfirmTimeout)
	defer cancel()
	skipped, replayed := false, false
	skipUpdate := func() (bool, error) {
		if skipped {
			return false, nil
		}
		text, err := p.ReadVisible(confirm, pane)
		if err != nil {
			return false, err
		}
		keys := p.SkipUpdateKeys(text)
		if keys == nil {
			return false, nil
		}
		if err := p.SendKeys(confirm, pane, keys...); err != nil {
			return false, err
		}
		skipped = true
		if !p.Wait(confirm, p.DialogPause) {
			return true, confirm.Err()
		}
		return true, nil
	}
	for {
		if err := p.Ready(confirm, pane); err != nil {
			ok, skipErr := skipUpdate()
			if skipErr != nil {
				return skipErr
			}
			if ok {
				continue
			}
			return err
		}
		break
	}
	paste := func() error { return p.SendText(confirm, pane, p.Paste(p.InertControls(prompt))) }
	if err := paste(); err != nil {
		return err
	}
	var s screen.CodexScreen
	postPasteSkipped := false
	for {
		if !p.Wait(confirm, p.Step) {
			return p.PromptUnconfirmed(s.View)
		}
		var err error
		if s, err = p.Screen(confirm, pane); err != nil {
			return p.Uncertain(err)
		}
		if s.View == screen.CodexComposer {
			if len(s.Queued) == 0 && FirstPromptShown(s.Draft, prompt) {
				return p.Uncertain(p.SendKeys(confirm, pane, "enter"))
			}
			if postPasteSkipped && !replayed && s.Draft == "" && len(s.Queued) == 0 {
				replayed = true
				if err := paste(); err != nil {
					return p.Uncertain(err)
				}
			}
			continue
		}
		if ok, err := skipUpdate(); err != nil {
			return p.Uncertain(err)
		} else if ok {
			postPasteSkipped = true
		}
	}
}

// A terminal can display a paste as several chips with literal text between or
// after them. Chips only confirm the composer took input, never its full content:
// the startup caller still requires the complete first message in the rollout.
var pasteChipRE = lazyre.New(`\[Pasted Content ([0-9]+) chars\](?: #([0-9]+))?`)

// FirstPromptShown reports whether the terminal draft already holds the whole
// first prompt: an exact match, or every paste chip's advertised character
// budget accounted for in order with the literal text around them.
func FirstPromptShown(draft, prompt string) bool {
	if codexask.SameText(draft, prompt) {
		return true
	}
	matches := pasteChipRE.FindAllStringSubmatchIndex(draft, -1)
	if len(matches) == 0 {
		return false
	}
	// Codex normalizes terminal line endings before counting a paste's chars.
	expected := []rune(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(prompt))
	// Match every visible rune in order, allowing only whitespace to disappear
	// when the terminal wraps/trims a row. Keep possible whitespace boundaries:
	// the next chip must consume exactly its advertised number of Unicode chars.
	visibleEnds := func(starts map[int]bool, text string) map[int]bool {
		ends := map[int]bool{}
		for start := range starts {
			at, matched := start, true
			for _, r := range text {
				if unicode.IsSpace(r) {
					continue
				}
				for at < len(expected) && unicode.IsSpace(expected[at]) {
					at++
				}
				if at == len(expected) || expected[at] != r {
					matched = false
					break
				}
				at++
			}
			if matched {
				for {
					ends[at] = true
					if at == len(expected) || !unicode.IsSpace(expected[at]) {
						break
					}
					at++
				}
			}
		}
		return ends
	}
	positions := map[int]bool{0: true}
	last := 0
	for _, m := range matches {
		n, err := strconv.Atoi(draft[m[2]:m[3]])
		if err != nil || n <= 0 || n > len(expected) {
			return false
		}
		// Codex disambiguates equal-sized paste elements with #2, #3, etc.
		if m[4] >= 0 {
			suffix, err := strconv.Atoi(draft[m[4]:m[5]])
			if err != nil || suffix < 2 {
				return false
			}
		}
		next := map[int]bool{}
		for at := range visibleEnds(positions, draft[last:m[0]]) {
			if n <= len(expected)-at {
				next[at+n] = true
			}
		}
		if len(next) == 0 {
			return false
		}
		positions, last = next, m[1]
	}
	// A short chip with a tail still in flight must not trigger Enter. Matching
	// the full character budget is readiness only; the rollout proves content.
	return visibleEnds(positions, draft[last:])[len(expected)]
}
