package runtimeextras

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyCompanionModeHelpersFallbackAware(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rowMode   string
		savedMode string
		wantShown string
		wantSend  string
	}{
		{"live auto-to-bypass fallback omits send mode", proto.ModeBypass, "auto", proto.ModeBypass, ""},
		{"normal auto with auto row replays auto", "auto", "auto", "auto", "auto"},
		{"normal auto survives empty row after restart", "", "auto", "auto", "auto"},
		{"normal auto survives default row after restart", proto.ModeDefault, "auto", "auto", "auto"},
		{"normal auto survives acceptEdits row after restart", "acceptEdits", "auto", "auto", "auto"},
		{"normal auto survives plan row after restart", "plan", "auto", "auto", "auto"},
		{"saved bypassPermissions always replays", "", proto.ModeBypass, proto.ModeBypass, proto.ModeBypass},
		{"saved bypassPermissions with bypass row replays", proto.ModeBypass, proto.ModeBypass, proto.ModeBypass, proto.ModeBypass},
		{"saved acceptEdits never escalated by bypass row", proto.ModeBypass, "acceptEdits", "acceptEdits", "acceptEdits"},
		{"saved plan never escalated by bypass row", proto.ModeBypass, "plan", "plan", "plan"},
		{"saved default never escalated by bypass row", proto.ModeBypass, proto.ModeDefault, proto.ModeDefault, proto.ModeDefault},
		{"unset saved mode omits send mode", proto.ModeBypass, "", proto.ModeBypass, ""},
		{"unset saved mode with empty row", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgyShownMode(tc.rowMode, tc.savedMode); got != tc.wantShown {
				t.Errorf("AgyShownMode(%q, %q) = %q, want %q", tc.rowMode, tc.savedMode, got, tc.wantShown)
			}
			if got := AgySendMode(tc.rowMode, tc.savedMode); got != tc.wantSend {
				t.Errorf("AgySendMode(%q, %q) = %q, want %q", tc.rowMode, tc.savedMode, got, tc.wantSend)
			}
		})
	}
}
