//go:build !hub_shard || hub_update

package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func prepareControlledAttempt(t *testing.T, dir string) (installupgrade.InstallState, update.Pending) {
	t.Helper()
	return prepareControlledAttemptTo(t, dir, 2)
}

func prepareControlledAttemptTo(t *testing.T, dir string, build int64) (installupgrade.InstallState, update.Pending) {
	t.Helper()
	root := filepath.Dir(dir)
	store := installState(dir)
	p := update.Pending{FromBuild: 1, ToBuild: build, Target: filepath.Join(root, "program"), Prev: filepath.Join(root, "previous")}
	intent, err := installupgrade.NewSwitchIntent(installupgrade.NewCandidateID(), filepath.Join(root, "backup"), []string{"hub"}, []string{p.Prev})
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.Begin(intent.WithCutover(installupgrade.CutoverPlan{}, p.ToBuild))
	if err != nil {
		t.Fatal(err)
	}
	p.ControlledAttempt = id.String()
	if err := update.Save(update.PendingPath(dir), p); err != nil {
		t.Fatal(err)
	}
	return store, p
}

func TestHubUpgradeRecoveryBlocksAllUpdateTriggers(t *testing.T) {
	t.Parallel()
	h := newTestHub(t)
	u := h.upd
	u.dir = filepath.Join(t.TempDir(), "update")
	store, p := prepareControlledAttempt(t, u.dir)
	id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
	if err := store.MarkMayCommit(id); err != nil {
		t.Fatal(err)
	}
	app := wsApp(t, h)
	if _, err := u.check(t.Context()); !errors.Is(err, errUpgradeRecovery) {
		t.Fatalf("scheduled check: %v", err)
	}
	u.install(t.Context(), true)
	if u.running || u.now {
		t.Fatal("the scheduler reserved an update")
	}
	live := testUpdateEvent(t, nextTyped(t, app, "hub_update"))
	if live.Upgrade == nil || live.Upgrade.Attempt.Phase != proto.HubUpgradePhaseRecoveryBlocked {
		t.Fatalf("event: %+v", live)
	}

	api := http.NewServeMux()
	u.routes(api)
	for _, route := range []struct{ path, body string }{
		{"/api/v1/hub/update/check", `{}`},
		{"/api/v1/hub/update/check", `{"preview":true}`},
		{"/api/v1/hub/update", `{}`},
		{"/api/v1/hub/update", `{"now":true}`},
		{"/api/v1/hub/update", `{"target":"latest"}`},
		{"/api/v1/hub/update/backups/snapshot/apply", `{}`},
	} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.body)))
		var got updateView
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
			got.Upgrade == nil || got.Upgrade.Attempt.Phase != proto.HubUpgradePhaseRecoveryBlocked || got.State != "failed" || got.CanUpdate ||
			strings.Contains(w.Body.String(), p.Prev) {
			t.Fatalf("%s %s: %d %s", route.path, route.body, w.Code, w.Body)
		}
	}
	if _, err := u.boot(); !errors.Is(err, installupgrade.ErrInstallState) {
		t.Fatalf("database startup gate: %v", err)
	}
}

func TestEdgeControlledRollbackBoundary(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"ordinary", "prepared", "may_commit", "committed", "commit_unknown", "damaged", "unknown"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "update")
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: filepath.Join(root, "program"), Prev: filepath.Join(root, "previous")}
			if phase == "ordinary" {
				if err := update.Save(update.PendingPath(dir), p); err != nil {
					t.Fatal(err)
				}
			} else {
				store, pending := prepareControlledAttempt(t, dir)
				p = pending
				switch phase {
				case "may_commit", "committed", "commit_unknown":
					id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
					if err := store.MarkMayCommit(id); err != nil {
						t.Fatal(err)
					}
					var err error
					switch phase {
					case "committed":
						err = store.RecordCommitted(id)
					case "commit_unknown":
						err = store.RecordCommitUnknown(id)
					}
					if err != nil {
						t.Fatal(err)
					}
				case "damaged", "unknown":
					data := map[string]string{"damaged": "{", "unknown": `{"version":100}`}[phase]
					path := filepath.Join(filepath.Dir(store.DiagnosticPath()), "attempt.json")
					if err := os.WriteFile(path, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			for path, body := range map[string]string{p.Target: "candidate", p.Prev: "previous"} {
				if err := os.WriteFile(path, []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
			}
			claimErr := claimEdgeRollback(dir, p.ToBuild, phase != "ordinary")
			if phase == "prepared" {
				id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
				if claimErr != nil || !errors.Is(installState(dir).MarkMayCommit(id), installupgrade.ErrInstallTransition) {
					t.Fatalf("Edge did not reserve rollback before stopping the candidate: %v", claimErr)
				}
			} else if phase == "ordinary" && claimErr != nil || phase != "ordinary" && !errors.Is(claimErr, installupgrade.ErrInstallState) {
				t.Fatalf("Edge activation rollback in %s: %v", phase, claimErr)
			}
			path, rolledBack, err := restoreUpdateIn(dir, p.ToBuild, nil)
			data, readErr := os.ReadFile(p.Target)
			switch phase {
			case "ordinary", "prepared":
				if !rolledBack || err != nil || path != p.Target || readErr != nil || string(data) != "previous" {
					t.Fatalf("pre-commit rollback: %q %v %v, program %q %v", path, rolledBack, err, data, readErr)
				}
				if controlled, err := admitEdgeStart(dir, path, 0); controlled || err != nil {
					t.Fatalf("ordinary start after rollback: controlled=%t, err=%v", controlled, err)
				}
			default:
				if rolledBack || !errors.Is(err, installupgrade.ErrInstallState) || readErr != nil || string(data) != "candidate" {
					t.Fatalf("unsafe rollback: %q %v %v, program %q %v", path, rolledBack, err, data, readErr)
				}
				if errors.Is(err, hubedge.ErrUpdateCommitted) != (phase == "committed") {
					t.Fatalf("%s rollback returned %v, want a keepalive signal only for a committed attempt", phase, err)
				}
				if _, err := admitEdgeStart(dir, p.Prev, p.FromBuild); !errors.Is(err, installupgrade.ErrInstallState) {
					t.Fatalf("Edge fallback start returned %v, want install-state refusal", err)
				}
				if _, err := os.Stat(installState(dir).DiagnosticPath()); err != nil {
					t.Fatalf("local checklist: %v", err)
				}
			}
		})
	}
}
