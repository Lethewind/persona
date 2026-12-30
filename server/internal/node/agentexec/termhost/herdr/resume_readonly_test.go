package herdr

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOnlyItsOwnAgentGetsABackfilledMode(t *testing.T) {
	for _, kind := range []string{"", "claude", "codex", "pi", "cursor", "traex", "omp"} {
		if got := AgyBackfillMode(kind, proto.ModeBypass); got != "" {
			t.Errorf("AgyBackfillMode(%q, bypassPermissions) = %q, want empty", kind, got)
		}
	}
	if got := AgyBackfillMode(AgyAgent, proto.ModeBypass); got != proto.ModeBypass {
		t.Errorf("AgyBackfillMode(agy, bypassPermissions) = %q", got)
	}
	if got := BackfillPlanThen("codex", proto.ModeBypass, false); got != "" {
		t.Errorf("BackfillPlanThen(codex) = %q", got)
	}
}

func TestCodexBackfillMode(t *testing.T) {
	if got := BackfillMode("codex", proto.ModePlan, false, false, true); got != proto.ModePlan {
		t.Fatalf("BackfillMode(codex, plan) = %q, want %q", got, proto.ModePlan)
	}
	if got := BackfillMode("codex", proto.ModeBypass, false, false, true); got != "" {
		t.Fatalf("BackfillMode(codex, bypass) = %q, want empty", got)
	}
}

func TestBackfillModeDispatch(t *testing.T) {
	cases := []struct {
		kind, appMode   string
		explicit, valid bool
		want            string
	}{
		{"claude", proto.ModeBypass, true, true, proto.ModeBypass},
		{"", "acceptEdits", true, true, "acceptEdits"},
		{"claude", proto.ModeBypass, false, true, ""}, // legacy, not explicit
		{"claude", "", true, true, ""},
		{"claude", "bogus", true, false, ""},
		{AgyAgent, proto.ModeBypass, true, true, proto.ModeBypass},
		{"codex", proto.ModeBypass, true, true, ""},
		{"pi", proto.ModeBypass, true, true, ""},
	}
	for _, tc := range cases {
		if got := BackfillMode(tc.kind, tc.appMode, tc.explicit, false, tc.valid); got != tc.want {
			t.Errorf("BackfillMode(%q, %q) = %q, want %q", tc.kind, tc.appMode, got, tc.want)
		}
	}
}
