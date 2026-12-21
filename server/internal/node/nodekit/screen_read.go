package nodekit

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
