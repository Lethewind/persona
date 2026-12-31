package claude

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

const (
	paneRule   = "────────────"
	paneEmpty  = paneRule + "\n❯ \n" + paneRule + "\n  ? for shortcuts"
	paneTyped  = paneRule + "\n❯ run the tests\n" + paneRule + "\n  ? for shortcuts"
	paneDialog = "Do you want to run this command?\n  secret-command --token abc\n❯ 1. Yes\n  2. No\n"
)

// scriptedPane answers each prompt and each screen read with the next of its scripts, the last one from then on.
type scriptedPane struct {
	prompts []error
	reads   []error
	screen  string
	watched bool
	typed   int
	looks   int
	keys    []string
	log     []string
}

func next(script []error, n int) error {
	if len(script) == 0 {
		return nil
	}
	return script[min(n, len(script))-1]
}

func (s *scriptedPane) ports() PaneSendPorts {
	read := func(context.Context, string) (string, error) {
		s.looks++
		return s.screen, next(s.reads, s.looks)
	}
	return PaneSendPorts{
		Prompt:          func(context.Context, string, string) error { s.typed++; return next(s.prompts, s.typed) },
		ReadPlainScreen: read, ReadScreen: read,
		SendKeys:    func(_ context.Context, _ string, keys ...string) error { s.keys = append(s.keys, keys...); return nil },
		Stuck:       func(box, prompted string) bool { return box == prompted },
		WatchTook:   func() bool { return false },
		WatchUsable: func() bool { return s.watched },
		Logf:        func(format string, args ...any) { s.log = append(s.log, fmt.Sprintf(format, args...)) },
	}
}

func blockedAs(words string) error { return host.Mark(errors.New(words), host.ErrAgentBlocked) }

// A host that keeps calling the agent blocked over a screen without a dialog refuses the send with its first answer,
// when the wait runs out and when the send is cancelled alike.
func TestTypeKeepsTheFirstBlockedRefusal(t *testing.T) {
	for name, wait := range map[string]time.Duration{"the wait runs out": time.Hour, "cancelled": time.Second} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), wait)
				defer cancel()
				first := blockedAs("first")
				s := &scriptedPane{prompts: []error{first, blockedAs("later")}, screen: paneEmpty}
				start := time.Now()
				if err := Type(ctx, "w1:p1", "run the tests", s.ports(), DefaultPaneTiming()); err != first {
					t.Fatalf("Type = %v, want the first refusal", err)
				}
				if took := time.Since(start); s.typed < 2 || took > 4*time.Second+300*time.Millisecond {
					t.Fatalf("prompted %d times in %s", s.typed, took)
				}
			})
		})
	}
}

// The first answer other than blocked is the send's, whether it went in or failed another way.
func TestTypeReturnsTheFirstOtherAnswer(t *testing.T) {
	for _, want := range []error{nil, errors.New("socket closed")} {
		synctest.Test(t, func(t *testing.T) {
			s := &scriptedPane{prompts: []error{blockedAs("first"), blockedAs("second"), want}, screen: paneEmpty}
			if err := Type(t.Context(), "w1:p1", "run the tests", s.ports(), DefaultPaneTiming()); err != want || s.typed != 3 {
				t.Fatalf("Type = %v after %d prompts, want %v after 3", err, s.typed, want)
			}
		})
	}
}

// A dialog that shows up meanwhile ends the tries with nothing typed again. Its screen is the caller's to word a
// refusal from; no word of it is in the error or the log.
func TestTypeStopsAtADialogWithoutQuotingIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scriptedPane{prompts: []error{blockedAs("first"), nil}, screen: paneDialog}
		err := Type(t.Context(), "w1:p1", "run the tests", s.ports(), DefaultPaneTiming())
		var dialog *DialogOnScreen
		if !errors.As(err, &dialog) || dialog.Plain != paneDialog || s.typed != 1 {
			t.Fatalf("Type = %v after %d prompts, want the dialog after 1", err, s.typed)
		}
		if said := err.Error() + strings.Join(s.log, "\n"); strings.Contains(said, "secret-command") || strings.Contains(said, "Do you want") {
			t.Fatalf("the screen's words are in %q", said)
		}
	})
}

// No screen to look at after the prompt (botmux has none; here a read that cannot be made): one try, as before, not a
// wait for the window.
func TestConfirmWithoutAScreenTakesOneLook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scriptedPane{reads: []error{errors.New("cut")}, watched: true}
		start := time.Now()
		if last, err := Confirm(t.Context(), "w1:p1", "run the tests", start, s.ports(), DefaultPaneTiming()); last != "" || err != nil {
			t.Fatalf("Confirm = %q, %v", last, err)
		}
		if took := time.Since(start); s.looks != 1 || took > 3*time.Second {
			t.Fatalf("%d looks in %s with no screen", s.looks, took)
		}
	})
}

// A read that fails after the first look is logged with what failed, and the looks go on.
func TestConfirmLogsWhyAReadFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scriptedPane{reads: []error{nil, errors.New("socket closed"), nil}, screen: paneEmpty, watched: true}
		if _, err := Confirm(t.Context(), "w1:p1", "run the tests", time.Now(), s.ports(), DefaultPaneTiming()); err != nil {
			t.Fatal(err)
		}
		if want := "cannot read w1:p1 3s after a prompt: socket closed"; !slices.Contains(s.log, want) {
			t.Fatalf("log %q, want %q", s.log, want)
		}
		if s.looks < 10 {
			t.Fatalf("%d looks, want them to go on to the end of the window", s.looks)
		}
	})
}

// A prompt still in the box gets one Enter after the grace, and is reported stuck when the window ends.
func TestConfirmReportsAPromptStuckInTheBox(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scriptedPane{screen: paneTyped, watched: true}
		start := time.Now()
		last, err := Confirm(t.Context(), "w1:p1", "run the tests", start, s.ports(), DefaultPaneTiming())
		if !errors.Is(err, ErrStuckInBox) || last != paneTyped || !slices.Equal(s.keys, []string{"enter"}) {
			t.Fatalf("Confirm = %q, %v, keys %v", last, err, s.keys)
		}
		if took := time.Since(start); took != 15*time.Second {
			t.Fatalf("gave up after %s, want the window", took)
		}
	})
}

// An Enter the host failed to send was not pressed: it is pressed again while the box shows the prompt, and only one
// that went in counts.
func TestConfirmPressesAFailedEnterAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scriptedPane{screen: paneTyped, watched: true}
		p, tries := s.ports(), 0
		p.SendKeys = func(context.Context, string, ...string) error {
			if tries++; tries < 3 {
				return errors.New("socket closed")
			}
			s.screen = paneEmpty
			return nil
		}
		if _, err := Confirm(t.Context(), "w1:p1", "run the tests", time.Now(), p, DefaultPaneTiming()); err != nil || tries != 3 {
			t.Fatalf("Confirm = %v after %d tries at Enter, want nil after 3; log %q", err, tries, s.log)
		}
		if want := "cannot press enter in w1:p1: socket closed"; !slices.Contains(s.log, want) {
			t.Fatalf("log %q, want %q", s.log, want)
		}
	})
}

// A prompt whose Enter never went in is stuck in the box, not sent: at the end of the window, and at once where there
// is one look only (no transcript to watch) or the send was cancelled.
func TestConfirmReportsAnEnterThatNeverWentIn(t *testing.T) {
	for name, tc := range map[string]struct {
		watched, cancel bool
		took            time.Duration
	}{
		"the window ends": {watched: true, took: 15 * time.Second},
		"one look":        {took: DefaultPaneTiming().Grace},
		"cancelled":       {watched: true, cancel: true, took: DefaultPaneTiming().Grace},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				failed := errors.New("socket closed")
				s := &scriptedPane{screen: paneTyped, watched: tc.watched}
				p := s.ports()
				p.SendKeys = func(context.Context, string, ...string) error {
					if tc.cancel {
						cancel()
					}
					return failed
				}
				start := time.Now()
				last, err := Confirm(ctx, "w1:p1", "run the tests", start, p, DefaultPaneTiming())
				if !errors.Is(err, ErrStuckInBox) || !errors.Is(err, failed) || last != paneTyped {
					t.Fatalf("Confirm = %q, %v, want the prompt stuck because %v", last, err, failed)
				}
				if took := time.Since(start); took != tc.took {
					t.Fatalf("gave up after %s, want %s", took, tc.took)
				}
			})
		})
	}
}
