package nodekit

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

var (
	errCut      = errors.New("answer cut short")
	errFinished = errors.New("terminal finished")
)

// A refusal names what kind of read failed, from the sentinels the error wraps, never its words (#36072).
func TestReadErrorClass(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{host.Mark(errors.New("botmux sessions are read through their transcripts"), host.ErrUnsupported), "unsupported"},
		{fmt.Errorf("read: %w", errCut), "truncated"},
		{fmt.Errorf("pane gone: %w", errFinished), "terminal_finished"},
		{fmt.Errorf("herdr: %w", context.DeadlineExceeded), "timeout"},
		{context.Canceled, "canceled"},
		{errors.New("no tmux host on this machine"), "failed"},
	} {
		if got := ReadErrorClass(c.err, errCut, errFinished); got != c.want {
			t.Errorf("ReadErrorClass(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// In a paste only newline, carriage return and tab stay controls: an escape, which could end the paste and press the
// keys after it, any other C0, DEL and C1 are shown instead, and bytes that are not UTF-8 are replaced.
func TestInertControls(t *testing.T) {
	for in, want := range map[string]string{
		"fix the build":             "fix the build",
		"一\n二\r\n\t三 🙂 <ESC>":       "一\n二\r\n\t三 🙂 <ESC>",
		"go\x1b[201~\x1b[Z":         "go<ESC>[201~<ESC>[Z",
		"a\x00b\x03c\x08d\x7fe":     "a<U+0000>b<U+0003>c<U+0008>d<U+007F>e",
		"a\u0085b\u009b201~\u009bZ": "a<U+0085>b<U+009B>201~<U+009B>Z",
		"a\x9b201~\xff":             "a\uFFFD201~\uFFFD",
	} {
		if got := InertControls(in, "<ESC>"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestFinishedTerminalGracePeriod(t *testing.T) {
	for v, want := range map[string]time.Duration{"": DefaultTerminalGrace, "45m": 45 * time.Minute, "off": 0, "0": 0, "nonsense": DefaultTerminalGrace, "-1s": DefaultTerminalGrace} {
		d, err := TerminalGrace(v)
		if d != want || (err != nil) != (v == "nonsense" || v == "-1s") {
			t.Errorf("%q: grace = %s (%v), want %s", v, d, err, want)
		}
	}
}
