package hubcli

import (
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
	"github.com/nwverse/persona/server/internal/upgrade/cutovertrace"
)

// TestTraceHubcliWatchClaimBarrier records the real B1 watchdog claim/rename/
// restore/retire/cleanup sequence through the same barrier drill as
// TestWatchdogClaimBarrierFencesConcurrentCommit. The trace is opt-in via
// PERSONA_UPGRADE_TRACE_OUT and refines the UnifiedCutover graph.
func TestTraceHubcliWatchClaimBarrier(t *testing.T) {
	journal, path, p, id := writeWatchFixture(t, nil)
	rec := cutovertrace.Open("hubcli_watch_claim_barrier")
	defer rec.Close()

	// The fixture has already staged the candidate program on disk (target is the
	// new bytes); normalize that to the canonical Reserve/Prepare/SwapComplete
	// prefix reaching prepared + ready + new.
	rec.Checkpoint([]string{"Reserve", "Prepare", "SwapComplete"}, cutovertrace.State{
		Site: "Hub", Phase: "prepared", Marker: "ready", Image: "new", Run: "up", Receipt: "none",
	})

	claimed := make(chan struct{})
	proceed := make(chan struct{})
	watchDone := make(chan error, 1)
	go func() {
		err := update.Watch(t.Context(), &http.Client{Timeout: 5 * time.Second}, p, path, time.Now(), time.Second,
			func() error {
				if err := claimWatchRollback(journal, p.ControlledAttempt); err != nil {
					return err
				}
				close(claimed)
				<-proceed
				return nil
			},
			func() error {
				return journal.RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) })
			},
			func() error { return nil })
		watchDone <- err
	}()

	<-claimed
	rec.Checkpoint([]string{"Claim"}, cutovertrace.State{
		Site: "Hub", Phase: "rolling_back", Marker: "ready", Image: "new", Run: "up", Receipt: "none",
	})
	if err := journal.RecordCommitted(id); !errors.Is(err, upgrade.ErrInstallTransition) {
		t.Fatalf("concurrent RecordCommitted err = %v, want ErrInstallTransition", err)
	}

	close(proceed)
	if err := <-watchDone; err != nil {
		t.Fatalf("watch after lawful claim: %v", err)
	}
	status, err := journal.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if !status.RetiredPreCommitRollback(id) {
		t.Fatal("retired attempt must carry the rollback receipt")
	}
	content, _ := os.ReadFile(p.Target)
	if string(content) != "old" {
		t.Fatalf("restored program = %q, want old", content)
	}
	rec.Checkpoint([]string{"RenameWatch", "Restore", "RetireRollback", "CleanupPending", "FinishRollback"},
		cutovertrace.State{
			Site: "Hub", Phase: "resolved", Marker: "absent", Image: "old", Run: "end",
			Receipt: "rollback",
		})
}

// TestTraceHubcliBootUnclaim records the real B2 committed+.watch recovery:
// boot Unclaim restores pending.json before the committed branch resumes.
func TestTraceHubcliBootUnclaim(t *testing.T) {
	f := newBootFixture(t, 2)
	f.bindCutover(t, upgrade.CutoverPlan{})
	if err := f.state.MarkMayCommit(f.id); err != nil {
		t.Fatal(err)
	}
	if err := f.state.RecordCommitted(f.id); err != nil {
		t.Fatal(err)
	}
	f.pending.ControlledReady = true
	f.savePending(t)
	claimed := update.PendingPath(f.updateDir) + ".watch"
	if err := os.Rename(update.PendingPath(f.updateDir), claimed); err != nil {
		t.Fatal(err)
	}

	rec := cutovertrace.Open("hubcli_boot_committed_unclaim")
	defer rec.Close()
	// The journal-level B2 drill seeds the committed phase through the real
	// MarkMayCommit/RecordCommitted API and the .watch artifact via a real
	// rename; seed the frontier at the matching graph node rather than replaying
	// the full production pipeline this marker-ordering test does not drive.
	rec.CheckpointSeed(cutovertrace.State{
		Site: "Hub", Phase: "committed", Marker: "watch", Run: "off", Count: 1, Receipt: "none"})

	updating, err := hub.BootRecoveryForTest(f.updateDir, 2)
	if err != nil || !updating {
		t.Fatalf("boot recovery updating=%v err=%v", updating, err)
	}
	if _, err := os.Stat(update.PendingPath(f.updateDir)); err != nil {
		t.Fatalf("boot did not Unclaim: %v", err)
	}
	rec.Checkpoint([]string{"Unclaim", "Boot"},
		cutovertrace.State{Site: "Hub", Phase: "committed", Marker: "ready", Run: "up",
			Count: 1, Receipt: "none"})
}

// TestTraceHubcliMismatchHold records the B3 ambiguous-marker fail-closed path.
func TestTraceHubcliMismatchHold(t *testing.T) {
	f := newBootFixture(t, 2)
	f.bindCutover(t, upgrade.CutoverPlan{})
	if _, err := f.state.ClaimRollback(f.id); err != nil {
		t.Fatal(err)
	}
	if err := f.state.RollbackPrograms(f.pending.ControlledAttempt, func() error {
		return update.RestoreAll(f.pending)
	}); err != nil {
		t.Fatal(err)
	}
	other := "0123456789abcdef0123456789abcdef"
	f.pending.ControlledAttempt = other
	f.pending.ControlledReady = false
	f.savePending(t)

	rec := cutovertrace.Open("hubcli_mismatch_hold")
	defer rec.Close()
	rec.Checkpoint([]string{"Reserve", "Prepare", "Claim", "Restore", "RetireRollback", "Crash"},
		cutovertrace.State{Site: "Hub", Phase: "resolved", Marker: "reserved", Image: "old", Run: "off",
			Receipt: "rollback", Crashes: 1})

	if _, err := hub.BootRecoveryForTest(f.updateDir, 1); !errors.Is(err, upgrade.ErrInstallState) {
		t.Fatalf("mismatch boot err=%v, want ErrInstallState", err)
	}
	rec.Checkpoint([]string{"MarkEvidenceMismatch", "Boot"},
		cutovertrace.State{Site: "Hub", Phase: "resolved", Marker: "reserved", Image: "old", Run: "hold",
			Receipt: "rollback", Evidence: "mismatch", Crashes: 1})
}
