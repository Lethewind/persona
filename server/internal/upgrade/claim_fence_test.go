package upgrade_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/upgrade"
)

// newFenceAttempt begins a valid controlled attempt in the prepared phase and returns its ID.
func newFenceAttempt(t *testing.T) (upgrade.InstallState, upgrade.AttemptID) {
	t.Helper()
	root := t.TempDir()
	state := upgrade.InstallStateAt(root)
	intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"),
		[]string{"hub"}, []string{filepath.Join(root, "personad.prev")})
	if err != nil {
		t.Fatal(err)
	}
	id, err := state.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	return state, id
}

// TestClaimRollbackFenceBlocksCommitted proves the B1 fence: a granted pre-commit claim durably records
// rolling_back inside the directory lock, and every later commit-fence transition (may_commit, committed)
// is rejected. The second part holds the claim's lock open on a channel barrier so the commit call is
// genuinely concurrent and must serialize behind the claim rather than slip between its read and write.
func TestClaimRollbackFenceBlocksCommitted(t *testing.T) {
	t.Run("granted claim durably blocks commit", func(t *testing.T) {
		state, id := newFenceAttempt(t)
		verdict, err := state.ClaimRollback(id)
		if err != nil || verdict != upgrade.PreviousProgramRollback() {
			t.Fatalf("claim = %v, %v; want previous-program grant", verdict, err)
		}
		status, err := state.Inspect()
		if err != nil {
			t.Fatal(err)
		}
		if status.Phase() != upgrade.RollingBack() {
			t.Fatalf("phase after claim = %q, want rolling_back", status.Phase())
		}
		if err := state.MarkMayCommit(id); !errors.Is(err, upgrade.ErrInstallTransition) {
			t.Fatalf("MarkMayCommit after claim err = %v, want ErrInstallTransition", err)
		}
		if err := state.RecordCommitted(id); !errors.Is(err, upgrade.ErrInstallTransition) {
			t.Fatalf("RecordCommitted after claim err = %v, want ErrInstallTransition", err)
		}
	})

	t.Run("concurrent commit serializes behind the locked claim", func(t *testing.T) {
		state, id := newFenceAttempt(t)

		claimEntered := make(chan struct{})
		releaseClaim := make(chan struct{})
		claimDone := make(chan error, 1)
		go func() {
			// RollbackPrograms keeps the directory lock for a pre-commit verdict while restore runs.
			claimDone <- state.RollbackPrograms(id.String(), func() error {
				close(claimEntered)
				<-releaseClaim
				return nil
			})
		}()
		<-claimEntered // the claim has read the phase, persisted rolling_back and still holds the lock

		committed := make(chan error, 1)
		go func() { committed <- state.RecordCommitted(id) }()

		close(releaseClaim) // let the claim retire; the waiting commit then reads the fenced record
		if err := <-claimDone; err != nil {
			t.Fatalf("claim rollback: %v", err)
		}
		if err := <-committed; !errors.Is(err, upgrade.ErrInstallTransition) {
			t.Fatalf("concurrent RecordCommitted err = %v, want ErrInstallTransition", err)
		}
		status, err := state.Inspect()
		if err != nil {
			t.Fatal(err)
		}
		if !status.Resolved(id) || status.Phase() != upgrade.NoAttempt() {
			t.Fatalf("post-claim status resolved=%v phase=%q", status.Resolved(id), status.Phase())
		}
	})
}

// TestClaimRollbackDeniesFenceCrossedAttempts checks every commit-fence phase refuses the claim, so the
// watchdog never renames pending.json once the candidate crossed the fence or retired the attempt.
func TestClaimRollbackDeniesFenceCrossedAttempts(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(upgrade.InstallState, upgrade.AttemptID) error
	}{
		{"may_commit", func(s upgrade.InstallState, id upgrade.AttemptID) error { return s.MarkMayCommit(id) }},
		{"committed", func(s upgrade.InstallState, id upgrade.AttemptID) error {
			if err := s.MarkMayCommit(id); err != nil {
				return err
			}
			return s.RecordCommitted(id)
		}},
		{"commit_unknown", func(s upgrade.InstallState, id upgrade.AttemptID) error {
			if err := s.MarkMayCommit(id); err != nil {
				return err
			}
			return s.RecordCommitUnknown(id)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, id := newFenceAttempt(t)
			if err := tc.run(state, id); err != nil {
				t.Fatal(err)
			}
			verdict, err := state.ClaimRollback(id)
			if err != nil {
				t.Fatalf("fence-crossed claim returned error: %v", err)
			}
			if verdict != upgrade.RollbackBlocked() {
				t.Fatalf("verdict = %v, want blocked", verdict)
			}
		})
	}
}
