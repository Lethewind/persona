package hubcli

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

// writeWatchFixture lays out a controlled pending marker bound to a valid attempt and returns the paths.
func writeWatchFixture(t *testing.T, phase func(upgrade.InstallState, upgrade.AttemptID) error) (upgrade.InstallState, string, update.Pending, upgrade.AttemptID) {
	t.Helper()
	root := t.TempDir()
	journal := upgrade.InstallStateAt(root)
	target := filepath.Join(root, "personad")
	prev := target + ".prev"
	if err := os.WriteFile(target, []byte("new"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prev, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: prev, RecoveryReady: true}
	intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"), []string{"hub"}, []string{prev})
	if err != nil {
		t.Fatal(err)
	}
	id, err := journal.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	if phase != nil {
		if err := phase(journal, id); err != nil {
			t.Fatal(err)
		}
	}
	p.ControlledAttempt = id.String()
	path := update.PendingPath(filepath.Join(root, "update"))
	if err := update.Save(path, p); err != nil {
		t.Fatal(err)
	}
	return journal, path, p, id
}

// TestWatchdogCommittedNeverRenamesPending is the B1 regression for the lock-free TOCTOU: once the attempt has
// crossed the commit fence (committed), the watchdog's locked claim is denied and Watch returns before it can move
// pending.json to pending.json.watch, so the new Hub's confirm never sees a missing marker.
func TestWatchdogCommittedNeverRenamesPending(t *testing.T) {
	journal, path, p, _ := writeWatchFixture(t, func(s upgrade.InstallState, id upgrade.AttemptID) error {
		if err := s.MarkMayCommit(id); err != nil {
			return err
		}
		return s.RecordCommitted(id)
	})
	restarted := false
	err := watchHubUpdate(t.Context(), p, path, time.Now(), func() error { restarted = true; return nil })
	if !errors.Is(err, upgrade.ErrInstallState) {
		t.Fatalf("watch err = %v, want ErrInstallState", err)
	}
	if restarted {
		t.Fatal("watchdog restarted a fence-crossed update")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pending.json must remain for the committed candidate's confirm: %v", err)
	}
	if _, err := os.Stat(path + ".watch"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending.json.watch must not exist, stat err=%v", err)
	}
	content, err := os.ReadFile(p.Target)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "new" {
		t.Fatalf("fence-crossed program was restored: %q", content)
	}
	if _, err := journal.Inspect(); err != nil {
		t.Fatal(err)
	}
}

// TestWatchdogClaimBarrierFencesConcurrentCommit drives the real Watch rename with a channel barrier placed
// after the durable ClaimRollback but before the rename. A commit attempt started in that window must be refused;
// releasing the barrier lets the lawful claim rename and restore exactly once. No time.Sleep coordinates this.
func TestWatchdogClaimBarrierFencesConcurrentCommit(t *testing.T) {
	journal, path, p, id := writeWatchFixture(t, nil) // starts prepared

	claimed := make(chan struct{})
	proceed := make(chan struct{})
	watchDone := make(chan error, 1)
	restoreRan := make(chan struct{}, 1)

	go func() {
		err := update.Watch(t.Context(), &http.Client{Timeout: 5 * time.Second}, p, path, time.Now(), time.Second,
			func() error {
				if err := claimWatchRollback(journal, p.ControlledAttempt); err != nil {
					return err
				}
				close(claimed)
				<-proceed // deterministic TOCTOU window: claim durable, rename not yet done
				return nil
			},
			func() error {
				restoreRan <- struct{}{}
				return journal.RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) })
			},
			func() error { return nil })
		watchDone <- err
	}()

	<-claimed // ClaimRollback has persisted rolling_back inside the lock
	if err := journal.RecordCommitted(id); !errors.Is(err, upgrade.ErrInstallTransition) {
		t.Fatalf("RecordCommitted while claim is durable err = %v, want ErrInstallTransition", err)
	}
	if err := journal.MarkMayCommit(id); !errors.Is(err, upgrade.ErrInstallTransition) {
		t.Fatalf("MarkMayCommit while claim is durable err = %v, want ErrInstallTransition", err)
	}

	close(proceed)
	if err := <-watchDone; err != nil {
		t.Fatalf("watch after lawful claim: %v", err)
	}
	select {
	case <-restoreRan:
	default:
		t.Fatal("watchdog did not run the restore callback after the granted claim")
	}
	content, err := os.ReadFile(p.Target)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "old" {
		t.Fatalf("restored program = %q, want previous image", content)
	}
	status, err := journal.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if !status.RetiredPreCommitRollback(id) {
		t.Fatal("retired attempt must carry the pre-commit rollback receipt")
	}
}
