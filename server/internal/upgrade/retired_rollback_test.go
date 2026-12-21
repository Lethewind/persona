package upgrade_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

// retiredRollbackFixture lays out a restored old program group and a journal retired through a real pre-commit
// rollback receipt, exactly as the watchdog/edge claim path leaves it.
type retiredRollbackFixture struct {
	root      string
	updateDir string
	state     upgrade.InstallState
	pending   update.Pending
	id        upgrade.AttemptID
}

func newRetiredRollbackFixture(t *testing.T) *retiredRollbackFixture {
	t.Helper()
	root := t.TempDir()
	updateDir := filepath.Join(root, "update")
	target := filepath.Join(root, "personad")
	prev := target + ".prev"
	if err := os.WriteFile(target, []byte("old-image"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prev, []byte("old-image"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := &retiredRollbackFixture{
		root:      root,
		updateDir: updateDir,
		state:     upgrade.InstallStateAt(root),
		pending: update.Pending{
			FromVersion: "v1", FromBuild: 1,
			ToVersion: "v2", ToBuild: 2,
			Target: target, Prev: prev, RecoveryReady: true,
			Started: time.Now().Add(-time.Hour),
			Auto:    true,
		},
	}
	intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"),
		[]string{"hub"}, []string{prev})
	if err != nil {
		t.Fatal(err)
	}
	id, err := f.state.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	f.id = id
	f.pending.ControlledAttempt = id.String()
	if _, err := f.state.ClaimRollback(id); err != nil {
		t.Fatal(err)
	}
	if err := f.state.RollbackPrograms(id.String(), func() error { return update.RestoreAll(f.pending) }); err != nil {
		t.Fatal(err)
	}
	if err := update.Save(update.PendingPath(updateDir), f.pending); err != nil {
		t.Fatal(err)
	}
	status, err := f.state.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if !status.RetiredPreCommitRollback(id) {
		t.Fatal("fixture must retire the attempt with a pre-commit rollback receipt")
	}
	return f
}

func (f *retiredRollbackFixture) inspect(t *testing.T) upgrade.InstallStatus {
	t.Helper()
	status, err := f.state.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func (f *retiredRollbackFixture) loadMarker(t *testing.T) update.RolledBack {
	t.Helper()
	var rb update.RolledBack
	ok, err := update.Load(update.RolledBackPath(f.updateDir), &rb)
	if err != nil || !ok {
		t.Fatalf("rolledback.json missing or unreadable: ok=%v err=%v", ok, err)
	}
	return rb
}

// TestReconcileWritesMissingRolledBackMarker is P2-2: when the crash landed after the journal retired the attempt
// but before rolledback.json was written, reconciliation persists the equivalent marker (same wire fields as a
// watchdog/edge rollback) before removing pending.json, so the bad ToBuild reaches history and the Bad list.
func TestReconcileWritesMissingRolledBackMarker(t *testing.T) {
	t.Parallel()
	f := newRetiredRollbackFixture(t)
	if _, err := os.Stat(update.RolledBackPath(f.updateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture must start without rolledback.json, stat err=%v", err)
	}

	handled, err := upgrade.ReconcileNoAttemptPending(f.inspect(t), f.updateDir, f.pending, nil, f.pending.FromBuild)
	if err != nil || !handled {
		t.Fatalf("reconcile handled=%v err=%v, want handled true nil", handled, err)
	}
	if _, err := os.Stat(update.PendingPath(f.updateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending.json must be removed, stat err=%v", err)
	}
	rb := f.loadMarker(t)
	if rb.ToBuild != f.pending.ToBuild {
		t.Fatalf("marker must carry the failed ToBuild %d, got %d", f.pending.ToBuild, rb.ToBuild)
	}
	if rb.FromVersion != f.pending.FromVersion || rb.ToVersion != f.pending.ToVersion ||
		!rb.Started.Equal(f.pending.Started) || !rb.Auto || rb.Reason == "" {
		t.Fatalf("marker fields must match pending rollback record: %+v", rb)
	}
	if !rb.At.After(f.pending.Started) {
		t.Fatalf("marker At must record reconciliation time: %+v", rb.At)
	}

	// Idempotent second pass: the absent pending marker is tolerated and the marker is not rewritten.
	handled, err = upgrade.ReconcileNoAttemptPending(f.inspect(t), f.updateDir, f.pending, nil, f.pending.FromBuild)
	if err != nil || !handled {
		t.Fatalf("second reconcile handled=%v err=%v", handled, err)
	}
	again := f.loadMarker(t)
	if !again.At.Equal(rb.At) || again.Reason != rb.Reason {
		t.Fatalf("existing marker must stay untouched: first=%+v second=%+v", rb, again)
	}
}

// TestReconcileKeepsExistingRolledBackMarker: an existing rolledback.json (written by the normal rollback path
// before the crash) is never overwritten, even when its contents differ from what reconciliation would derive.
func TestReconcileKeepsExistingRolledBackMarker(t *testing.T) {
	t.Parallel()
	f := newRetiredRollbackFixture(t)
	existing := update.RolledBack{
		FromVersion: "v-old", ToVersion: "v-new", ToBuild: 999,
		Started: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		At:      time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC),
		Reason:  "already recorded", Auto: false,
	}
	if err := update.Save(update.RolledBackPath(f.updateDir), existing); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(update.RolledBackPath(f.updateDir))
	if err != nil {
		t.Fatal(err)
	}

	handled, err := upgrade.ReconcileNoAttemptPending(f.inspect(t), f.updateDir, f.pending, nil, f.pending.FromBuild)
	if err != nil || !handled {
		t.Fatalf("reconcile handled=%v err=%v", handled, err)
	}
	after, err := os.ReadFile(update.RolledBackPath(f.updateDir))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(raw) {
		t.Fatalf("existing rolledback.json was overwritten:\nbefore: %s\nafter:  %s", raw, after)
	}
	rb := f.loadMarker(t)
	if rb.ToBuild != 999 || rb.Reason != "already recorded" {
		t.Fatalf("existing record changed: %+v", rb)
	}
}

// TestReconcileNegativeCasesFailClosedWithoutMarker locks every strict negative: no pending cleanup and no
// rolledback.json may be written when evidence does not match.
func TestReconcileNegativeCasesFailClosedWithoutMarker(t *testing.T) {
	t.Parallel()
	t.Run("committed then resolved has no rollback receipt", func(t *testing.T) {
		t.Parallel()
		f := newRetiredRollbackFixture(t)
		// Rebuild the journal path as a commit confirmation: fresh fixture intent, fence, commit, resolve.
		state := upgrade.InstallStateAt(f.root)
		intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(f.root, "backup2"),
			[]string{"hub"}, []string{f.pending.Prev})
		if err != nil {
			t.Fatal(err)
		}
		id, err := state.Begin(intent)
		if err != nil {
			t.Fatal(err)
		}
		if err := state.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		if err := state.RecordCommitted(id); err != nil {
			t.Fatal(err)
		}
		if err := state.Resolve(id); err != nil {
			t.Fatal(err)
		}
		f.pending.ControlledAttempt = id.String()
		f.pending.ControlledReady = true
		if err := update.Save(update.PendingPath(f.updateDir), f.pending); err != nil {
			t.Fatal(err)
		}
		// The committed candidate's image is still on disk, not the restored old group.
		if err := os.WriteFile(f.pending.Target, []byte("new-image"), 0o700); err != nil {
			t.Fatal(err)
		}
		status, err := state.Inspect()
		if err != nil {
			t.Fatal(err)
		}
		if status.RetiredPreCommitRollback(id) {
			t.Fatal("commit-resolved attempt must not carry a rollback receipt")
		}

		handled, err := upgrade.ReconcileNoAttemptPending(status, f.updateDir, f.pending, nil, f.pending.FromBuild)
		if !handled || !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("want handled=true ErrInstallState, got handled=%v err=%v", handled, err)
		}
		assertPendingAndNoMarker(t, f)
	})

	t.Run("attempt id mismatch", func(t *testing.T) {
		t.Parallel()
		f := newRetiredRollbackFixture(t)
		other := "0123456789abcdef0123456789abcdef"
		if _, err := upgrade.ParseAttemptID(other); err != nil {
			t.Fatal(err)
		}
		f.pending.ControlledAttempt = other
		if err := update.Save(update.PendingPath(f.updateDir), f.pending); err != nil {
			t.Fatal(err)
		}
		handled, err := upgrade.ReconcileNoAttemptPending(f.inspect(t), f.updateDir, f.pending, nil, f.pending.FromBuild)
		if !handled || !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("want handled=true ErrInstallState, got handled=%v err=%v", handled, err)
		}
		assertPendingAndNoMarker(t, f)
	})

	t.Run("program group identity mismatch", func(t *testing.T) {
		t.Parallel()
		f := newRetiredRollbackFixture(t)
		if err := os.WriteFile(f.pending.Target, []byte("tampered-image"), 0o700); err != nil {
			t.Fatal(err)
		}
		handled, err := upgrade.ReconcileNoAttemptPending(f.inspect(t), f.updateDir, f.pending, nil, f.pending.FromBuild)
		if !handled || !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("want handled=true ErrInstallState, got handled=%v err=%v", handled, err)
		}
		assertPendingAndNoMarker(t, f)
	})

	t.Run("running build mismatch", func(t *testing.T) {
		t.Parallel()
		f := newRetiredRollbackFixture(t)
		handled, err := upgrade.ReconcileNoAttemptPending(f.inspect(t), f.updateDir, f.pending, nil, f.pending.ToBuild)
		if !handled || !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("want handled=true ErrInstallState, got handled=%v err=%v", handled, err)
		}
		assertPendingAndNoMarker(t, f)
	})
}

func assertPendingAndNoMarker(t *testing.T, f *retiredRollbackFixture) {
	t.Helper()
	if _, err := os.Stat(update.PendingPath(f.updateDir)); err != nil {
		t.Fatalf("pending.json must be retained on negative case: %v", err)
	}
	if _, err := os.Stat(update.RolledBackPath(f.updateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rolledback.json must not be written on negative case, stat err=%v", err)
	}
}

// TestReconcileUnpublishedReserveWritesNoMarker keeps the historical cleanup for a marker whose attempt was never
// journaled and whose programs were never replaced: it removes pending.json but must not invent rollback history.
func TestReconcileUnpublishedReserveWritesNoMarker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	updateDir := filepath.Join(root, "update")
	state := upgrade.InstallStateAt(root) // no journal at all
	p := update.Pending{
		FromBuild: 1, ToBuild: 2, Target: filepath.Join(root, "personad"),
		RecoveryReady: true, ControlledAttempt: "0123456789abcdef0123456789abcdef",
	}
	if err := update.Save(update.PendingPath(updateDir), p); err != nil {
		t.Fatal(err)
	}
	status, err := state.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	handled, err := upgrade.ReconcileNoAttemptPending(status, updateDir, p, nil, p.FromBuild)
	if err != nil || !handled {
		t.Fatalf("reserve reconcile handled=%v err=%v", handled, err)
	}
	if _, err := os.Stat(update.PendingPath(updateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reserve pending must be cleaned, stat err=%v", err)
	}
	if _, err := os.Stat(update.RolledBackPath(updateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unpublished reserve must not create rolledback.json, stat err=%v", err)
	}
}

// TestReconcileMarkerIsConsumableByHistoryReader proves the reconciled marker round-trips through the same
// update.Load shape the hub's recordRolledBack consumes to append history and the Bad build list.
func TestReconcileMarkerIsConsumableByHistoryReader(t *testing.T) {
	t.Parallel()
	f := newRetiredRollbackFixture(t)
	if _, err := upgrade.ReconcileNoAttemptPending(f.inspect(t), f.updateDir, f.pending, nil, f.pending.FromBuild); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(update.RolledBackPath(f.updateDir))
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["to_build"].(float64) != float64(f.pending.ToBuild) || wire["from_build"] != nil {
		t.Fatalf("wire marker must carry to_build=%d and no unknown from_build: %s", f.pending.ToBuild, raw)
	}
	var rb update.RolledBack
	if ok, err := update.Load(update.RolledBackPath(f.updateDir), &rb); err != nil || !ok {
		t.Fatalf("history reader cannot load marker: ok=%v err=%v", ok, err)
	}
	// recordRolledBack suppresses while the failed build is still serving; the restored old build (FromBuild)
	// is a different number, so the marker is recorded and ToBuild enters Bad.
	if rb.ToBuild == 0 || rb.ToBuild == f.pending.FromBuild {
		t.Fatalf("marker ToBuild=%d must be the failed build distinct from serving %d", rb.ToBuild, f.pending.FromBuild)
	}
}
