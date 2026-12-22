package nodekit

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/host"
)

// ReadErrorClass names a failed screen read for a screen_unreadable refusal's read_error (#36072): what failed, never
// the error's words, which may carry paths. The host reads no screens (unsupported: botmux), herdr cut its answer short
// (truncated, the node's sentinel for it), the terminal is gone (terminal_finished, finished), the read ran out of time
// (timeout) or was cancelled (canceled); failed for any other.
func ReadErrorClass(err, truncated, finished error) string {
	switch {
	case errors.Is(err, host.ErrUnsupported):
		return "unsupported"
	case errors.Is(err, truncated):
		return "truncated"
	case errors.Is(err, finished):
		return "terminal_finished"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "failed"
}

// InertControls is text as it may go into a terminal in a paste: an ESC becomes escape and every other control
// character but newline, carriage return and tab (Unicode Cc) becomes <U+XXXX>, so none of them is a key; bytes that
// are not UTF-8 become U+FFFD.
func InertControls(text, escape string) string {
	if utf8.ValidString(text) && !strings.ContainsFunc(text, PasteControl) {
		return text
	}
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\x1b':
			b.WriteString(escape)
		case PasteControl(r):
			fmt.Fprintf(&b, "<U+%04X>", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// PasteControl: a control character InertControls makes inert.
func PasteControl(r rune) bool {
	return unicode.Is(unicode.Cc, r) && r != '\n' && r != '\r' && r != '\t'
}

const DefaultTerminalGrace = 30 * time.Minute

// TerminalGrace parses the configured grace period. An invalid value retains
// the default and returns an error so the caller can report the setting.
func TerminalGrace(v string) (time.Duration, error) {
	switch strings.ToLower(v) {
	case "":
		return DefaultTerminalGrace, nil
	case "0", "off", "false", "never", "no":
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return DefaultTerminalGrace, errors.New("invalid terminal grace period")
	}
	return d, nil
}

// ReadFinishedScreen hashes the visible screen of ref, falling back to bounded bottom slices when herdr's socket
// truncates a full-screen read over 8 KB (truncated).
func ReadFinishedScreen(ctx context.Context, h host.Host, ref host.PaneRef, truncated error) ([32]byte, bool) {
	text, err := h.Read(ctx, ref, host.ReadOpts{Source: "visible"})
	if err == nil {
		return sha256.Sum256([]byte(text)), true
	}
	if errors.Is(err, truncated) {
		for _, lines := range []int{40, 30, 24, 16, 12} {
			text, err = h.Read(ctx, ref, host.ReadOpts{Source: "visible", Lines: lines})
			if err == nil {
				return sha256.Sum256([]byte(fmt.Sprintf("lines=%d\x00%s", lines, text))), true
			}
			if !errors.Is(err, truncated) {
				break
			}
		}
	}
	return [32]byte{}, false
}

// FinishedCloseTick is how often the node looks; a short grace period is looked at four times within it.
func FinishedCloseTick(grace time.Duration) time.Duration {
	tick := time.Minute
	if q := grace / 4; q < tick {
		tick = max(q, 5*time.Second)
	}
	return tick
}
