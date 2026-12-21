package hubcli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/upgrade"
)

// TestClaimWatchRollbackOrdinaryChecksJournal is P2-1: an ordinary (non-controlled) update still passes through
// CheckRollback("") instead of returning nil unconditionally. A missing journal is the normal no-attempt case and
// passes; an unreadable/damaged journal or any active controlled attempt (below or across the commit fence) fails
// closed; a retired resolved attempt no longer owns the program group and passes.
func TestClaimWatchRollbackOrdinaryChecksJournal(t *testing.T) {
	t.Parallel()

	t.Run("no journal passes", func(t *testing.T) {
		t.Parallel()
		journal := upgrade.InstallStateAt(t.TempDir())
		if err := claimWatchRollback(journal, ""); err != nil {
			t.Fatalf("ordinary update without a journal must pass: %v", err)
		}
	})

	t.Run("damaged journal fails closed", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		journal := upgrade.InstallStateAt(root)
		if err := os.MkdirAll(filepath.Join(root, "controlled-upgrade"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "controlled-upgrade", "attempt.json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := claimWatchRollback(journal, "")
		if !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("damaged journal err = %v, want ErrInstallState", err)
		}
	})

	t.Run("unreadable journal fails closed", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		root := t.TempDir()
		dir := filepath.Join(root, "controlled-upgrade")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "attempt.json"), []byte(`{"version":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		err := claimWatchRollback(upgrade.InstallStateAt(root), "")
		if !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("unreadable journal err = %v, want ErrInstallState", err)
		}
	})

	for _, phase := range []string{"prepared", "quiesced", "rolling_back", "may_commit", "committed", "commit_unknown"} {
		t.Run("active "+phase+" fails closed", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			journal := upgrade.InstallStateAt(root)
			intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"),
				[]string{"hub"}, []string{filepath.Join(root, "personad.prev")})
			if err != nil {
				t.Fatal(err)
			}
			id, err := journal.Begin(intent)
			if err != nil {
				t.Fatal(err)
			}
			switch phase {
			case "quiesced":
				// MarkQuiesced requires a nonempty cutover plan, which the external test package cannot build;
				// publish the same phase the transition would. CheckRollback treats every active phase alike.
				path := journal.DiagnosticPath()
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var record map[string]any
				if err := json.Unmarshal(raw, &record); err != nil {
					t.Fatal(err)
				}
				record["phase"] = "quiesced"
				updated, err := json.MarshalIndent(record, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(updated, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
			case "rolling_back":
				if _, err := journal.ClaimRollback(id); err != nil {
					t.Fatal(err)
				}
			case "may_commit", "committed", "commit_unknown":
				if err := journal.MarkMayCommit(id); err != nil {
					t.Fatal(err)
				}
				switch phase {
				case "committed":
					if err := journal.RecordCommitted(id); err != nil {
						t.Fatal(err)
					}
				case "commit_unknown":
					if err := journal.RecordCommitUnknown(id); err != nil {
						t.Fatal(err)
					}
				}
			}
			err = claimWatchRollback(journal, "")
			if !errors.Is(err, upgrade.ErrInstallState) {
				t.Fatalf("ordinary claim against active %s attempt err = %v, want ErrInstallState", phase, err)
			}
		})
	}

	t.Run("retired resolved attempt passes", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		journal := upgrade.InstallStateAt(root)
		intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"),
			[]string{"hub"}, []string{filepath.Join(root, "personad.prev")})
		if err != nil {
			t.Fatal(err)
		}
		id, err := journal.Begin(intent)
		if err != nil {
			t.Fatal(err)
		}
		// A commit confirmation retires the attempt through Resolve without a rollback receipt.
		if err := journal.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		if err := journal.RecordCommitted(id); err != nil {
			t.Fatal(err)
		}
		if err := journal.Resolve(id); err != nil {
			t.Fatal(err)
		}
		if err := claimWatchRollback(journal, ""); err != nil {
			t.Fatalf("retired attempt must not block an ordinary update: %v", err)
		}
	})

	t.Run("controlled attempt still uses fenced claim", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		journal := upgrade.InstallStateAt(root)
		intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"),
			[]string{"hub"}, []string{filepath.Join(root, "personad.prev")})
		if err != nil {
			t.Fatal(err)
		}
		id, err := journal.Begin(intent)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		if err := journal.RecordCommitted(id); err != nil {
			t.Fatal(err)
		}
		if err := claimWatchRollback(journal, id.String()); !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("fence-crossed controlled claim err = %v, want ErrInstallState", err)
		}
	})
}
