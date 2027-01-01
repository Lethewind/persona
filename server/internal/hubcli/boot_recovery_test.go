package hubcli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

// bootFixture holds the on-disk recovery layout one boot reads.
type bootFixture struct {
	root      string
	updateDir string
	state     upgrade.InstallState
	pending   update.Pending
	id        upgrade.AttemptID
}

func newBootFixture(t *testing.T, toBuild int64) *bootFixture {
	t.Helper()
	root := t.TempDir()
	updateDir := filepath.Join(root, "update")
	target := filepath.Join(root, "personad")
	prev := target + ".prev"
	if err := os.WriteFile(target, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prev, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &bootFixture{
		root:      root,
		updateDir: updateDir,
		state:     upgrade.InstallStateAt(root),
		pending:   update.Pending{FromBuild: 1, ToBuild: toBuild, Target: target, Prev: prev, RecoveryReady: true},
	}
}

// bindCutover journals a prepared controlled attempt bound to the candidate build. An empty plan is enough for the
// boot matching predicates, which only need the cutover build binding; the database-backed B3 test uses a real plan.
func (f *bootFixture) bindCutover(t *testing.T, plan upgrade.CutoverPlan) {
	t.Helper()
	intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(f.root, "backup"),
		[]string{"hub"}, []string{f.pending.Prev})
	if err != nil {
		t.Fatal(err)
	}
	intent = intent.WithCutover(plan, f.pending.ToBuild)
	id, err := f.state.BeginCutover(intent, func(id upgrade.AttemptID) error {
		f.pending.ControlledAttempt = id.String()
		return update.Save(update.PendingPath(f.updateDir), f.pending)
	})
	if err != nil {
		t.Fatal(err)
	}
	f.id = id
}

func (f *bootFixture) savePending(t *testing.T) {
	t.Helper()
	if err := update.Save(update.PendingPath(f.updateDir), f.pending); err != nil {
		t.Fatal(err)
	}
}

// TestBootCommittedUnclaimsWatch is B2: after a power loss while the watchdog held pending.json as .watch and the
// candidate had already recorded Committed, the new build's real boot must put the marker back BEFORE the Committed
// branch and resume controlled confirmation instead of hard-failing on a missing pending.json.
func TestBootCommittedUnclaimsWatch(t *testing.T) {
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

	updating, err := hub.BootRecoveryForTest(f.updateDir, 2)
	if err != nil {
		t.Fatalf("committed boot with a claimed marker: %v", err)
	}
	if !updating {
		t.Fatal("committed candidate must enter controlled startup (updating=true)")
	}
	if _, err := os.Stat(update.PendingPath(f.updateDir)); err != nil {
		t.Fatalf("boot did not Unclaim pending.json: %v", err)
	}
	if _, err := os.Stat(claimed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".watch claim should be gone after Unclaim, stat err=%v", err)
	}
}

// TestBootCommittedResolvedNeverCleansOldProgram is the B3 negative: an attempt that crossed the fence and was
// resolved by normal commit confirmation has no pre-commit rollback receipt. A leftover ready pending.json must
// never be cleaned as a rollback; boot fails closed and leaves the marker and program untouched.
func TestBootCommittedResolvedNeverCleansOldProgram(t *testing.T) {
	f := newBootFixture(t, 2)
	f.bindCutover(t, upgrade.CutoverPlan{})
	if err := f.state.MarkMayCommit(f.id); err != nil {
		t.Fatal(err)
	}
	if err := f.state.RecordCommitted(f.id); err != nil {
		t.Fatal(err)
	}
	if err := f.state.Resolve(f.id); err != nil {
		t.Fatal(err)
	}
	f.pending.ControlledReady = true
	f.savePending(t)
	// The committed candidate is still the program on disk: no pre-commit restore ran.
	if err := os.WriteFile(f.pending.Target, []byte("new"), 0o700); err != nil {
		t.Fatal(err)
	}

	status, err := f.state.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if status.RetiredPreCommitRollback(f.id) {
		t.Fatal("commit-resolved attempt must not carry a rollback receipt")
	}

	updating, err := hub.BootRecoveryForTest(f.updateDir, 1)
	if !errors.Is(err, upgrade.ErrInstallState) {
		t.Fatalf("boot err = %v, want ErrInstallState", err)
	}
	if updating {
		t.Fatal("fail-closed boot must not report an update to resume")
	}
	if _, err := os.Stat(update.PendingPath(f.updateDir)); err != nil {
		t.Fatalf("commit-resolved marker must be retained, got %v", err)
	}
	content, err := os.ReadFile(f.pending.Target)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "new" {
		t.Fatalf("committed program must not be replaced by old-program cleanup, got %q", content)
	}
}

// TestBootRetiredAttemptMismatchFailsClosed is B3's attempt-mismatch case: the journal retired attempt A with a
// valid pre-commit receipt, but the leftover pending marker names a different valid attempt B. Even with the marker
// unpublished and the build/program identity matching, boot must not clean it; the ambiguous marker is retained and
// boot fails closed.
func TestBootRetiredAttemptMismatchFailsClosed(t *testing.T) {
	f := newBootFixture(t, 2)
	f.bindCutover(t, upgrade.CutoverPlan{})
	verdict, err := f.state.ClaimRollback(f.id)
	if err != nil || verdict != upgrade.PreviousProgramRollback() {
		t.Fatalf("claim verdict=%v err=%v", verdict, err)
	}
	if err := f.state.RollbackPrograms(f.pending.ControlledAttempt, func() error {
		return update.RestoreAll(f.pending)
	}); err != nil {
		t.Fatal(err)
	}
	other := "0123456789abcdef0123456789abcdef" // a second well-formed attempt id
	if _, err := upgrade.ParseAttemptID(other); err != nil {
		t.Fatal(err)
	}
	f.pending.ControlledAttempt = other
	f.pending.ControlledReady = false
	f.savePending(t)

	updating, err := hub.BootRecoveryForTest(f.updateDir, 1)
	if !errors.Is(err, upgrade.ErrInstallState) {
		t.Fatalf("mismatched attempt boot err = %v, want ErrInstallState", err)
	}
	if updating {
		t.Fatal("mismatched attempt must not report an update to resume")
	}
	if _, err := os.Stat(update.PendingPath(f.updateDir)); err != nil {
		t.Fatalf("mismatched marker must be retained, got %v", err)
	}
}

// TestBootRetiredRollbackWritesRolledBackMarker is P2-2 end to end through the real boot seam: a pre-commit
// rollback retired the journal and restored the old group, but the crash landed before rolledback.json was written.
// Boot reconciliation must persist the equivalent marker (so the bad build reaches history/Bad) and then remove
// pending.json. A second boot with the marker present keeps it byte-for-byte unchanged.
func TestBootRetiredRollbackWritesRolledBackMarker(t *testing.T) {
	f := newBootFixture(t, 2)
	f.bindCutover(t, upgrade.CutoverPlan{})
	verdict, err := f.state.ClaimRollback(f.id)
	if err != nil || verdict != upgrade.PreviousProgramRollback() {
		t.Fatalf("edge claim verdict=%v err=%v", verdict, err)
	}
	if err := f.state.RollbackPrograms(f.pending.ControlledAttempt, func() error {
		return update.RestoreAll(f.pending)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(update.RolledBackPath(f.updateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture must have no rolledback.json yet, stat err=%v", err)
	}

	updating, err := hub.BootRecoveryForTest(f.updateDir, 1)
	if err != nil {
		t.Fatalf("old build boot must recover and write the rollback marker: %v", err)
	}
	if updating {
		t.Fatal("reconciled rollback must not report an update to resume")
	}
	if _, err := os.Stat(update.PendingPath(f.updateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending.json must be cleaned after reconciliation, stat err=%v", err)
	}
	var rb update.RolledBack
	if ok, err := update.Load(update.RolledBackPath(f.updateDir), &rb); err != nil || !ok {
		t.Fatalf("reconciliation must write rolledback.json: ok=%v err=%v", ok, err)
	}
	if rb.ToBuild != 2 || rb.FromVersion != f.pending.FromVersion || rb.Reason == "" {
		t.Fatalf("marker must carry the failed build and reason for history/Bad: %+v", rb)
	}
	first, err := os.ReadFile(update.RolledBackPath(f.updateDir))
	if err != nil {
		t.Fatal(err)
	}

	// A second boot must not overwrite the marker.
	updating, err = hub.BootRecoveryForTest(f.updateDir, 1)
	if err != nil || updating {
		t.Fatalf("second boot updating=%v err=%v", updating, err)
	}
	second, err := os.ReadFile(update.RolledBackPath(f.updateDir))
	if err != nil {
		t.Fatal(err)
	}
	if string(second) != string(first) {
		t.Fatalf("existing rolledback.json was rewritten across boots")
	}
}

// TestBootRetiredRollbackKeepsExistingMarker: when rolledback.json was already written by the normal rollback path,
// boot reconciliation removes pending.json but preserves the existing record verbatim.
func TestBootRetiredRollbackKeepsExistingMarker(t *testing.T) {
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
	existing := update.RolledBack{FromVersion: "v-old", ToVersion: "v-new", ToBuild: 777, Reason: "recorded first"}
	if err := update.Save(update.RolledBackPath(f.updateDir), existing); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(update.RolledBackPath(f.updateDir))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := hub.BootRecoveryForTest(f.updateDir, 1); err != nil {
		t.Fatalf("boot: %v", err)
	}
	after, err := os.ReadFile(update.RolledBackPath(f.updateDir))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(raw) {
		t.Fatal("existing rolledback.json must be preserved verbatim")
	}
}

// TestBootPreCommitRollbackFiveInjectionPoints mirrors the Astra crash-point characterization with the real boot and
// a migrated PostgreSQL plan. At each of the five crash points between a pre-commit rollback's durable resolved
// write and pending.json cleanup, two consecutive boots of the restored old build must both recover and finish the
// idempotent cleanup.
func TestBootPreCommitRollbackFiveInjectionPoints(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required for the controlled rollback boot drill")
	}
	points := []struct {
		name    string
		ready   bool
		quiet   bool
		noted   bool
		cleared bool
	}{
		{"before_ready", false, false, false, false},
		{"ready", true, false, false, false},
		{"quiet", true, true, false, false},
		{"noted", true, false, true, false},
		{"cleared", true, false, true, true},
	}
	for _, tc := range points {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel() // each point migrates a database of its own
			dsn, _ := upgradetest.Database(t, base, db.HubSet)
			d, err := db.Attach(t.Context(), dsn, db.HubSet)
			if err != nil {
				t.Fatal(err)
			}
			ledger, err := db.ReadMigrationLedger(t.Context(), d)
			if err != nil {
				t.Fatal(err)
			}
			var plan upgrade.CutoverPlan
			if err := plan.Select(t.Context(), d, ledger, db.HubMigrationTrack(), 1); err != nil {
				t.Fatal(err)
			}
			if plan.Empty() {
				t.Fatal("requires a nonempty controlled plan")
			}
			d.Close()

			f := newBootFixture(t, 2)
			next := filepath.Join(f.root, "stage")
			if err := os.WriteFile(next, []byte("new"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := update.PrepareProgramRecovery(&f.pending); err != nil {
				t.Fatal(err)
			}
			f.bindCutover(t, plan)
			if err := update.InstallPrepared(f.pending.Target, next); err != nil {
				t.Fatal(err)
			}
			if tc.ready {
				f.pending.InstallComplete = true
				f.pending.ControlledReady = true
				f.savePending(t)
			}
			if tc.quiet {
				if err := f.state.MarkQuiesced(f.id); err != nil {
					t.Fatal(err)
				}
			}

			// Edge claim first (as claimEdgeRollback), then the restoring claim that retires the attempt.
			verdict, err := f.state.ClaimRollback(f.id)
			if err != nil || verdict != upgrade.PreviousProgramRollback() {
				t.Fatalf("edge claim verdict=%v err=%v", verdict, err)
			}
			err = f.state.RollbackPrograms(f.pending.ControlledAttempt, func() error {
				return update.RestoreAll(f.pending)
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.noted {
				if err := update.Save(update.RolledBackPath(f.updateDir), update.RolledBack{ToBuild: 2}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.cleared {
				if err := os.Remove(update.PendingPath(f.updateDir)); err != nil {
					t.Fatal(err)
				}
			}

			status, err := f.state.Inspect()
			if err != nil {
				t.Fatal(err)
			}
			if !status.Resolved(f.id) || status.Phase() != upgrade.NoAttempt() {
				t.Fatalf("rollback did not retire the attempt: resolved=%v phase=%q", status.Resolved(f.id), status.Phase())
			}
			if !status.RetiredPreCommitRollback(f.id) {
				t.Fatal("pre-commit rollback must record a verifiable receipt")
			}
			if content, err := os.ReadFile(f.pending.Target); err != nil || string(content) != "old" {
				t.Fatalf("program not restored to old image: content=%q err=%v", content, err)
			}

			for boot := 1; boot <= 2; boot++ {
				updating, bootErr := hub.BootRecoveryForTest(f.updateDir, 1)
				if bootErr != nil {
					t.Fatalf("old program boot %d must recover: %v", boot, bootErr)
				}
				if updating {
					t.Fatalf("old program boot %d must not resume an update", boot)
				}
				if !tc.cleared {
					if _, err := os.Stat(update.PendingPath(f.updateDir)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("boot %d did not finish pending cleanup, stat err=%v", boot, err)
					}
				}
			}
			if content, err := os.ReadFile(f.pending.Target); err != nil || string(content) != "old" {
				t.Fatalf("old program changed across boots: content=%q err=%v", content, err)
			}
		})
	}
}
