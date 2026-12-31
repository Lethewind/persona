package agy

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// lateTerminal is an agy terminal whose screen shows a key's effect only some looks after the key. The terminal itself
// takes the key at once.
type lateTerminal struct {
	cycle []string // prompt lines in shift+tab order
	late  int      // looks a screen is behind
	mode  int
	shown []int // the mode at each look
	keys  int
}

func (m *lateTerminal) deps() SwitchOrchDeps {
	rule := strings.Repeat("─", 40)
	return SwitchOrchDeps{
		StartNotice: func(string) bool { return false },
		Sleep:       func(ctx context.Context) bool { return ctx.Err() == nil },
		SendKeys: func(context.Context, string, string) error {
			m.keys++
			m.mode = (m.mode + 1) % len(m.cycle)
			return nil
		},
		ReadPane: func(context.Context, string, string, int) (string, error) {
			m.shown = append(m.shown, m.mode)
			seen := m.shown[max(0, len(m.shown)-1-m.late)]
			return rule + "\n" + m.cycle[seen] + "\n" + rule + "\n", nil
		},
	}
}

func modeCycle() []string {
	return []string{">", "> Plan mode (shift+tab to cycle)", "> Auto mode (shift+tab to cycle)", "> Accept-edits mode (shift+tab to cycle)"}
}

// A mode reported as set is the terminal's, however late the screen shows a key: no key goes in on top of one whose
// effect is not on the screen yet, which would carry the terminal past the mode asked for.
func TestSetPermissionModeWaitsForTheScreen(t *testing.T) {
	for _, late := range []int{0, 1, 3, 20} {
		for want, target := range map[string]int{proto.ModePlan: 1, proto.ModeDefault: 0} {
			for from := range modeCycle() {
				t.Run(fmt.Sprintf("%d looks late, %d to %s", late, from, want), func(t *testing.T) {
					m := &lateTerminal{cycle: modeCycle(), late: late, mode: from}
					keys := (target - from + len(m.cycle)) % len(m.cycle)
					err := SwitchOrchSetPermissionMode(m.deps(), t.Context(), "p", want)
					if err != nil || m.mode != target || m.keys != keys {
						t.Fatalf("err = %v, terminal at %q after %d keys, want %q after %d", err, m.cycle[m.mode], m.keys, m.cycle[target], keys)
					}
				})
			}
		}
	}
}

// A screen that never shows the key is unconfirmed after one key, and a cycle without the mode after five.
func TestSetPermissionModeGivesUp(t *testing.T) {
	for name, tc := range map[string]struct {
		m    lateTerminal
		keys int
	}{
		"the screen stays as it was": {lateTerminal{cycle: modeCycle(), late: 1 << 20}, 1},
		"no such mode":               {lateTerminal{cycle: append(modeCycle()[:1:1], modeCycle()[2:]...)}, 5},
	} {
		t.Run(name, func(t *testing.T) {
			err := SwitchOrchSetPermissionMode(tc.m.deps(), t.Context(), "p", proto.ModePlan)
			if !IsSwitchUnconfirmed(err) || tc.m.keys != tc.keys {
				t.Fatalf("err = %v after %d keys, want unconfirmed after %d", err, tc.m.keys, tc.keys)
			}
		})
	}
}
