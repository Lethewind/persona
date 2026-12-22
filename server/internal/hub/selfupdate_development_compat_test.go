//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

func TestDevelopmentCompatibility(t *testing.T) {
	for _, scenario := range []string{"latest", "automatic", "new commit", "self-check failed", "backup failed", "new device during backup", "restore"} {
		t.Run(scenario, func(t *testing.T) {
			server, target, execs := compatibilityHub(t)
			updater := server.upd
			updater.client = newUpdater(server).client
			updater.loaded, updater.settings.Source, updater.settings.DevelopmentAuto = true, "web-dev", scenario == "automatic"
			server.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
			t.Setenv("PERSONA_NODE_BINARIES", t.TempDir())
			commit := strings.Repeat("b", 40)
			saved := update.DevelopmentVersion{ID: "snapshot-fixture", Version: "v0.9.0", Build: 202611010001, Commit: commit}
			var builds, resolutions, backups, notices int
			updater.notify = func(string, string) { notices++ }
			updater.devRun = func(ctx context.Context, config *update.DevelopmentConfig, dir, operation string, input map[string]any, result any, resume func(), report func(update.DevelopmentProgress)) error {
				var response any
				switch operation {
				case "resolve":
					resolutions++
					response = update.DevelopmentCandidate{Branch: "main", Commit: commit}
				case "preflight":
					return nil
				case "backups":
					response = map[string]any{"backups": []update.DevelopmentVersion{saved}}
				case "build", "prepare_backup":
					builds++
					return developmentCompatibilityFixture(dir, input, result, operation == "prepare_backup", server.build.Commit)
				case "backup":
					backups++
					if scenario == "backup failed" {
						return errors.New("required backup failed")
					}
					if scenario == "new device during backup" {
						server.apps.mu.Lock()
						server.apps.byCred["new"] = server.apps.byCred["tablet"]
						server.apps.mu.Unlock()
					}
					response = update.DevelopmentBackup{ID: "snapshot-current", Retained: 1}
				default:
					return fmt.Errorf("unexpected operation: %s", operation)
				}
				data, err := json.Marshal(response)
				if err != nil {
					return err
				}
				return json.Unmarshal(data, result)
			}
			if scenario == "restore" {
				if err := updater.beginDevelopmentRestore(t.Context(), saved.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				preview, err := updater.checkMode(t.Context(), true)
				if err != nil || preview.Manifest.Protocol != 0 || updater.view().Latest.Notes == "" || updater.view().Upgrade != nil || builds != 0 {
					t.Fatalf("unexpected compatibility claim before build: %+v, %v", preview, err)
				}
				if scenario == "automatic" {
					setSessions(server.machines[0], proto.Session{SessionID: "busy", Status: proto.StatusWorking})
					updater.install(t.Context(), true)
					setSessions(server.machines[0])
					if notices != 1 || updater.wantsAuto() {
						t.Fatalf("automatic build was not held: %d notifications", notices)
					}
				} else {
					postCompatibility(t, updater, `{"target":"latest","now":true}`, http.StatusOK)
				}
			}
			waitForUpdate(t, updater, "staged warning", func() bool { return updater.view().ConfirmClientCompat != "" })
			view := postCompatibility(t, updater, `{"now":true}`, http.StatusConflict)
			if view.State != "available" || view.CanCancel || view.Latest.Notes != "" || view.Upgrade.Risk != proto.HubUpgradeRiskClientCompatWarning ||
				len(view.Upgrade.AffectedClients) != 1 || builds != 1 || backups != 0 || len(updater.settings.History) != 0 || len(execs()) != 0 {
				t.Fatalf("incorrect hold: %+v, builds=%d backups=%d", view, builds, backups)
			}
			stage := updater.stagedDir(view.Latest.Build)
			if _, err := os.Stat(filepath.Join(stage, "packages", "manifest.json")); err != nil {
				t.Fatal("missing verified packages", err)
			}
			if scenario != "restore" {
				contract := updater.release.Manifest
				if contract.Protocol != 3 || contract.MinClientProtocol != proto.MinClientProtocol+1 || contract.MinAppBuild != 5 {
					t.Fatal("staged manifest lost the candidate's compiled contract")
				}
				if _, err := updater.check(t.Context()); err != nil {
					t.Fatal(err)
				}
				updater.noteHeld(t.Context())
				if updater.view().ConfirmClientCompat != view.ConfirmClientCompat || updater.wantsAuto() || notices > 1 {
					t.Fatal("unchanged poll dropped the staging decision or repeated the notice")
				}
			}
			commit = strings.Repeat("c", 40)
			before := resolutions
			confirm := fmt.Sprintf(`{"target":"latest","confirm_client_compat":%q}`, view.ConfirmClientCompat)
			if scenario == "new commit" {
				if _, err := updater.check(t.Context()); err != nil {
					t.Fatal(err)
				}
				postCompatibility(t, updater, confirm, http.StatusConflict)
				if _, err := os.Stat(stage); !os.IsNotExist(err) || updater.view().ConfirmClientCompat != "" {
					t.Fatal("another commit inherited the previous stage")
				}
				return
			}
			if scenario == "self-check failed" {
				if err := os.WriteFile(filepath.Join(stage, "reject-preflight"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			postCompatibility(t, updater, confirm, http.StatusOK)
			wantBackups := 1
			switch scenario {
			case "self-check failed":
				wantBackups = 0
				waitForUpdate(t, updater, "candidate refusal", func() bool { return updater.view().State == "failed" })
				if refused := updater.view(); refused.CanUpdate || refused.ConfirmClientCompat != "" || refused.Upgrade.Risk != proto.HubUpgradeRiskHardBlock {
					t.Fatal("confirmation bypassed a failed self-check")
				}
			case "backup failed":
				waitForUpdate(t, updater, "backup refusal", func() bool { return updater.view().State == "failed" })
			case "new device during backup":
				waitForUpdate(t, updater, "new risk after backup", func() bool { return updater.view().State == "available" })
				if next := updater.view(); next.ConfirmClientCompat == "" || next.ConfirmClientCompat == view.ConfirmClientCompat || next.Upgrade.NewlyIncompatibleCount != 2 || len(updater.settings.History) != 0 {
					t.Fatalf("backup recheck did not require a new decision: %+v", next)
				}
			default:
				waitForUpdate(t, updater, "adoption of the confirmed stage", func() bool { return len(execs()) == 1 })
				var pending update.Pending
				if ok, err := update.Load(update.PendingPath(updater.dir), &pending); !ok || err != nil || pending.ToBuild != view.Latest.Build || pending.Development.Commit != saved.Commit || pending.Auto {
					t.Fatalf("wrong confirmed adoption: %+v, %v", pending.Development, err)
				}
			}
			if builds != 1 || resolutions != before || backups != wantBackups {
				t.Fatalf("confirmed stage was not reused: builds=%d resolves=%d (was %d) backups=%d", builds, resolutions, before, backups)
			}
			if scenario == "self-check failed" || scenario == "backup failed" || scenario == "new device during backup" {
				if data, err := os.ReadFile(target); err != nil || !strings.Contains(string(data), "echo old") || len(execs()) != 0 || update.HasPendingRecovery(updater.dir) {
					t.Fatal("unsafe switch after backup", err)
				}
			}
		})
	}
}

func developmentCompatibilityFixture(dir string, input map[string]any, result any, restore bool, ancestor string) error {
	artifacts := filepath.Join(dir, "build-fixture", "artifacts")
	if err := os.MkdirAll(artifacts, 0700); err != nil {
		return err
	}
	manifest := update.Manifest{Version: input["version"].(string), Build: input["build"].(int64), Commit: input["candidate"].(*update.DevelopmentCandidate).Commit,
		Protocol: 3, MinClientProtocol: proto.MinClientProtocol + 1, MinAppBuild: 5, HubPreflight: json.RawMessage(`{"format":1,"client":{"min_client_protocol":3,"min_app_build":5}}`)}
	if restore {
		manifest.Protocol = proto.Protocol
	}
	program := fmt.Sprintf(`#!/bin/sh
if [ "$1" = hub ]; then
    [ ! -f "${0%%/*}/reject-preflight" ] || exit 1
    read -r request || :
    case "$request" in *'"protocol":%d'*'"clients":['*) ;; *) exit 1 ;; esac
    echo '{"format":1,"checks":[{"category":"client","severity":"blocking","code":"client_incompatible","next_step":"update_client"}]}'
    exit
fi
echo %s
echo 'channel release, build %d'
`, manifest.Protocol, manifest.Version, manifest.Build)
	name := "personad-" + runtime.GOOS + "-" + runtime.GOARCH + ".gz"
	if err := os.WriteFile(filepath.Join(artifacts, name), gz([]byte(program)), 0600); err != nil {
		return err
	}
	produced, err := update.BuildManifest(artifacts, manifest)
	if err != nil {
		return err
	}
	if err := update.Save(filepath.Join(artifacts, "manifest.json"), produced); err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{"artifacts": artifacts, "ancestors": []string{ancestor}, "hub_preflight": manifest.HubPreflight})
	if err != nil {
		return err
	}
	return json.Unmarshal(data, result)
}
