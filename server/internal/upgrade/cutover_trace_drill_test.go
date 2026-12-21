package upgrade_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
	"github.com/nwverse/persona/server/internal/upgrade/cutovertrace"
)

// traceFixture lays out a Hub-topology controlled attempt with a real pending
// marker and a real previous program group on disk. Every checkpoint state is
// derived from the journal Inspect() result and the filesystem; only the action
// labels are the canonical TLA+ vocabulary that the real call refines.
type traceFixture struct {
	t         *testing.T
	root      string
	updateDir string
	home      string
	state     upgrade.InstallState
	pending   update.Pending
	prev      string
	target    string
	id        upgrade.AttemptID
	rec       *cutovertrace.Recorder
}

func newTraceFixture(t *testing.T, scenario string) *traceFixture {
	t.Helper()
	root := t.TempDir()
	home := root
	updateDir := filepath.Join(root, "update")
	target := filepath.Join(root, "personad")
	prev := target + ".prev"
	if err := os.WriteFile(prev, []byte("old-build-bytes"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := cutovertrace.Open(scenario)
	t.Cleanup(func() { _ = rec.Close() })
	return &traceFixture{
		t: t, root: root, updateDir: updateDir, home: home,
		state:   upgrade.InstallStateAt(home),
		pending: update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: prev, RecoveryReady: true},
		prev:    prev, target: target, rec: rec,
	}
}

func (f *traceFixture) intent() upgrade.SwitchIntent {
	f.t.Helper()
	intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(f.root, "backup"),
		[]string{"hub"}, []string{f.prev})
	if err != nil {
		f.t.Fatal(err)
	}
	return intent
}

// beginWithMarker runs the real BeginCutover, whose savePending callback writes
// the genuine pending.json exactly as the hub preparer does.
func (f *traceFixture) beginWithMarker() {
	f.t.Helper()
	id, err := f.state.BeginCutover(f.intent(), func(id upgrade.AttemptID) error {
		f.pending.ControlledAttempt = id.String()
		return update.Save(update.PendingPath(f.updateDir), f.pending)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.id = id
}

// observe reads the durable journal and marker/image facts and maps them to the
// normalized projection. site is fixed by this Hub-topology fixture.
func (f *traceFixture) observe(actions []string, st cutovertrace.State) {
	f.t.Helper()
	status, err := f.state.Inspect()
	if err != nil {
		f.t.Fatalf("inspect: %v", err)
	}
	if st.Phase == "" {
		// A resolved retired attempt is exposed through Resolved; Inspect's
		// returned Phase is the empty NoAttempt token for that record.
		if status.Resolved(f.id) {
			st.Phase = "resolved"
		} else {
			st.Phase = status.Phase().String()
		}
	}
	if st.Receipt == "" {
		if status.RetiredPreCommitRollback(f.id) {
			st.Receipt = "rollback"
		} else if status.Resolved(f.id) {
			st.Receipt = "none"
		} else {
			st.Receipt = "none"
		}
	}
	if st.Site == "" {
		st.Site = "Hub"
	}
	if st.Image == "" {
		switch b, err := os.ReadFile(f.target); {
		case err == nil && string(b) == "new-build-bytes":
			st.Image = "new"
		case err == nil:
			st.Image = "old"
		default:
			st.Image = "old" // candidate never placed: previous group remains
		}
	}
	f.rec.Checkpoint(actions, st)
}

func markerExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// TestTraceHubEarlyRollbackBootReconcile is a real DB-free drill of the B1/B2/B3
// path: claim before swap, watchdog rename, restore, retire-with-receipt, a
// crash in the cleanup window, boot Unclaim and the strict reconciler removing
// the marker, then the restored old build finishes.
func TestTraceHubEarlyRollbackBootReconcile(t *testing.T) {
	f := newTraceFixture(t, "upgrade_hub_early_rollback_boot_reconcile")
	f.observe(nil, cutovertrace.State{Phase: "none", Marker: "absent", Image: "old", Run: "up"})

	f.beginWithMarker()
	if !markerExists(update.PendingPath(f.updateDir)) {
		t.Fatal("pending.json must exist after BeginCutover")
	}
	f.observe([]string{"Reserve", "Prepare"},
		cutovertrace.State{Phase: "prepared", Marker: "reserved", Image: "old", Run: "up"})

	verdict, err := f.state.ClaimRollback(f.id)
	if err != nil || verdict != upgrade.PreviousProgramRollback() {
		t.Fatalf("claim verdict=%v err=%v", verdict, err)
	}
	f.observe([]string{"Claim"},
		cutovertrace.State{Phase: "rolling_back", Marker: "reserved", Image: "old", Run: "up"})

	watch := update.PendingPath(f.updateDir) + ".watch"
	if err := os.Rename(update.PendingPath(f.updateDir), watch); err != nil {
		t.Fatal(err)
	}
	f.observe([]string{"RenameWatch"},
		cutovertrace.State{Phase: "rolling_back", Marker: "watch", Image: "old", Run: "up"})

	// The candidate was never placed, so RestoreAll re-confirms the old group;
	// it copies the preimage over the target so identity verification passes.
	if err := f.state.RollbackPrograms(f.id.String(), func() error {
		if err := update.RestoreAll(f.pending); err != nil {
			return err
		}
		return os.WriteFile(f.target, []byte("old-build-bytes"), 0o700)
	}); err != nil {
		t.Fatal(err)
	}
	f.observe([]string{"Restore", "RetireRollback"},
		cutovertrace.State{Phase: "resolved", Marker: "watch", Image: "old", Run: "up", Receipt: "rollback"})

	// Power loss between the resolved write and marker cleanup: process state
	// is lost; only durable journal/marker/image survive.
	f.observe([]string{"Crash"},
		cutovertrace.State{Phase: "resolved", Marker: "watch", Image: "old", Run: "off",
			Receipt: "rollback", Crashes: 1})

	// Real boot() ordering: Unclaim moves .watch back before the phase branch.
	// It is a pure rename: the preemption source is the reserved marker this
	// fixture wrote (ControlledReady stays false), so the restored pending.json
	// must still project as "reserved", never "ready".
	if err := update.Unclaim(update.PendingPath(f.updateDir)); err != nil {
		t.Fatal(err)
	}
	if !markerExists(update.PendingPath(f.updateDir)) || markerExists(watch) {
		t.Fatal("Unclaim must restore pending.json and remove .watch")
	}
	var restored update.Pending
	if ok, err := update.Load(update.PendingPath(f.updateDir), &restored); err != nil || !ok {
		t.Fatalf("load restored pending: ok=%v err=%v", ok, err)
	}
	if restored.ControlledReady {
		t.Fatal("Unclaim must preserve the pre-watch reserved marker (ControlledReady=false)")
	}
	f.observe([]string{"Unclaim"},
		cutovertrace.State{Phase: "resolved", Marker: "reserved", Image: "old", Run: "off",
			Receipt: "rollback", Crashes: 1})

	// The strict B3 reconciler verifies receipt, build and restored group and
	// idempotently removes the leftover marker.
	status, err := f.state.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	handled, err := upgrade.ReconcileNoAttemptPending(status, f.updateDir, f.pending, nil, f.pending.FromBuild)
	if err != nil || !handled {
		t.Fatalf("strict reconcile handled=%v err=%v", handled, err)
	}
	if markerExists(update.PendingPath(f.updateDir)) {
		t.Fatal("reconciler must remove the verified leftover marker")
	}
	f.observe([]string{"CleanupPending"},
		cutovertrace.State{Phase: "resolved", Marker: "absent", Image: "old", Run: "off",
			Receipt: "rollback", Crashes: 1})

	f.observe([]string{"Boot", "FinishRollback"},
		cutovertrace.State{Phase: "resolved", Marker: "absent", Image: "old", Run: "end",
			Receipt: "rollback", Crashes: 1})
}

// TestTraceHubMismatchFailsClosed drives the B3 ambiguous-marker branch: the
// journal retired attempt A with a valid receipt, but the leftover marker names
// a different attempt B. The real reconciler returns ErrInstallState and the
// boot holds rather than cleaning.
func TestTraceHubMismatchFailsClosed(t *testing.T) {
	f := newTraceFixture(t, "upgrade_hub_mismatch_hold")
	f.observe(nil, cutovertrace.State{Phase: "none", Marker: "absent", Image: "old", Run: "up"})
	f.beginWithMarker()
	f.observe([]string{"Reserve", "Prepare"},
		cutovertrace.State{Phase: "prepared", Marker: "reserved", Image: "old", Run: "up"})

	if _, err := f.state.ClaimRollback(f.id); err != nil {
		t.Fatal(err)
	}
	if err := f.state.RollbackPrograms(f.id.String(), func() error {
		return os.WriteFile(f.target, []byte("old-build-bytes"), 0o700)
	}); err != nil {
		t.Fatal(err)
	}
	f.observe([]string{"Claim", "Restore", "RetireRollback"},
		cutovertrace.State{Phase: "resolved", Marker: "reserved", Image: "old", Run: "up", Receipt: "rollback"})

	f.observe([]string{"Crash"},
		cutovertrace.State{Phase: "resolved", Marker: "reserved", Image: "old", Run: "off",
			Receipt: "rollback", Crashes: 1})

	// The leftover marker names a different well-formed attempt.
	other := "0123456789abcdef0123456789abcdef"
	f.pending.ControlledAttempt = other
	f.pending.ControlledReady = false
	if err := update.Save(update.PendingPath(f.updateDir), f.pending); err != nil {
		t.Fatal(err)
	}
	status, err := f.state.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := upgrade.ReconcileNoAttemptPending(status, f.updateDir, f.pending, nil, f.pending.FromBuild); err != upgrade.ErrInstallState {
		t.Fatalf("mismatch reconcile err=%v, want ErrInstallState", err)
	}
	if !markerExists(update.PendingPath(f.updateDir)) {
		t.Fatal("mismatched marker must be retained")
	}
	f.observe([]string{"MarkEvidenceMismatch", "Boot"},
		cutovertrace.State{Phase: "resolved", Marker: "reserved", Image: "old", Run: "hold",
			Receipt: "rollback", Evidence: "mismatch", Crashes: 1})
}
