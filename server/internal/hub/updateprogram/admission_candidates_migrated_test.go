package updateprogram_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
)

// Migrated from server/internal/hub/selfupdate_admission_test.go. The candidate-script admission matrix needs only
// a temp directory and the exported Edge switch fence, so it lives with the admission rules and keeps its Unix-shell
// fixture and Windows skip unchanged.
func TestEdgeAdmitsOnlyDirectStartCandidates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("candidate fixture uses a Unix shell")
	}
	t.Parallel()
	for _, tc := range []struct{ verdict, exit string }{
		{"direct_start", "0"},
		{"direct_start", "1"},
		{"requires_controlled_update: use controlled update", "1"},
		{"unknown: PostgreSQL unavailable", "1"},
		{"legacy command output", "0"},
	} {
		t.Run(tc.verdict+"/"+tc.exit, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, "candidate")
			script := "#!/bin/sh\n[ \"$*\" = 'upgrade check' ] || exit 2\nprintf '%s\\n' '" + tc.verdict + "'\nexit " + tc.exit + "\n"
			if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			err := updateprogram.AdmitEdgeSwitch(t.Context(), filepath.Join(home, "update"), hubedge.Msg{Binary: bin, Kind: hubedge.KindDeploy})
			if allowed := tc.verdict == "direct_start" && tc.exit == "0"; (err == nil) != allowed {
				t.Fatalf("Edge admission: %v, want allow=%t", err, allowed)
			}
			if strings.Contains(tc.verdict, ":") && !strings.Contains(err.Error(), tc.verdict) {
				t.Fatalf("Edge lost the candidate's verdict: %v", err)
			}
			if err := updateprogram.AdmitEdgeSwitch(t.Context(), filepath.Join(home, "update"), hubedge.Msg{Binary: bin, Kind: hubedge.KindRollback}); err != nil {
				t.Fatalf("ordinary rollback was refused: %v", err)
			}
		})
	}
}
