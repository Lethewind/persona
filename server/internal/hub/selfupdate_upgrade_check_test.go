//go:build !hub_shard || hub_update

package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/upgradetest"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func TestUpgradeCheckUsesExpectedStartupGenerations(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	t.Setenv("PERSONA_DATABASE_URL", "")
	hubURL, _ := upgradetest.Database(t, base, db.HubSet)
	managerURL, _ := upgradetest.Database(t, base, db.ManagerSet)
	home := t.TempDir()
	if err := managerconf.WriteOwnDatabase(home, managerconf.OwnDatabase{Name: db.DatabaseName(managerURL), Moved: time.Now()}); err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(map[string]string{"token": "fixture", "database_url": hubURL})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "hub.json")
	if err := os.WriteFile(path, config, 0o644); err != nil {
		t.Fatal(err)
	}
	var requiredTrack db.MigrationTrack
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	check := func(declaration string, hub, manager int64, want upgradeVerdict) error {
		t.Helper()
		rules := func() (json.RawMessage, error) { return json.RawMessage(declaration), nil }
		compatibility := func(track db.MigrationTrack) db.CompatibilityPolicy {
			generation := hub
			if track == db.ManagerMigrationTrack() {
				generation = manager
			}
			window := db.GenerationRange{Min: generation, Max: generation}
			policy := db.CompatibilityPolicy{Track: track, Read: window, Write: window}
			if track == requiredTrack {
				policy.RequiredMigrations = []string{"9999_required_startup_milestone.sql"}
			}
			return policy
		}
		got, err := inspectUpgrade(ctx, home, rules, compatibility)
		if got != want || (err == nil) != (want == directStart) {
			t.Fatalf("%s with Hub=%d Manager=%d: %s, %v, want %s", declaration, hub, manager, got.Code, err, want.Code)
		}
		return err
	}
	const managerCutover = `{"format":1,"manager_from_generation":1}`
	check(`{}`, 1, 1, directStart)
	check(`{"format":1}`, 1, 2, incompatibleStart) // an unselected generation-one Manager must pass
	check(managerCutover, 1, 2, controlledUpdate)
	check(managerCutover, 1, 1, incompatibleStart) // supports the live Manager generation but misses the target
	check(managerCutover, 2, 2, incompatibleStart) // selected Manager fits, unselected Hub does not
	check(`{"format":1,"hub_from_generation":1,"manager_from_generation":1}`, 2, 2, controlledUpdate)
	requiredTrack = db.ManagerMigrationTrack()
	check(managerCutover, 1, 2, incompatibleStart)
	requiredTrack = db.HubMigrationTrack()
	check(managerCutover, 1, 2, incompatibleStart)
	requiredTrack = db.MigrationTrack{}

	manager, err := db.Attach(t.Context(), managerURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	ledger, err := db.ReadMigrationLedger(t.Context(), manager)
	if err != nil || ledger.Generation(db.ManagerMigrationTrack()) != 1 {
		t.Fatalf("read-only check changed the Manager ledger: %v", err)
	}
	if err := manager.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `INSERT INTO schema_migrations (version, name, part) VALUES (-2, 'upgrade:fixture', 'upgrade:manager')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(managerCutover, 1, 2, directStart)
	check(managerCutover, 1, 1, incompatibleStart)
	if got, err := os.Stat(path); err != nil || got.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("inspection changed the config permissions: %v, %v", got, err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, config) {
		t.Fatalf("inspection changed the config: %v", err)
	}
	if err := managerconf.WriteOwnDatabase(home, managerconf.OwnDatabase{URL: "postgres://localhost:1/fixture?sslmode=disable", Container: "fixture", Moved: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// Nothing answers on port 1, and the connection is retried until the check's context ends: UpgradeCheck bounds it
	// by upgradeCheckLimit, t.Context() not at all, which left the connection's own 30 s. Two seconds still reach the
	// Manager's database, as the reason says.
	var cancel context.CancelFunc
	ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var reason *i18n.Message
	if err := check(managerCutover, 1, 2, unknownStart); !errors.As(err, &reason) || reason.Key != "upgrade-recovery.check_manager_database" {
		t.Fatalf("an unreachable Manager database: %v, want the reason upgrade-recovery.check_manager_database", err)
	}
}

func TestUpgradeCheckAndDirectSwitchShareUnfinishedAdoptionFence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	dir := filepath.Join(home, "update")
	adoption := update.DevelopmentAdoptionPath(dir)
	var out bytes.Buffer
	ok, err := UpgradeCheck(t.Context(), &out, false)
	if err != nil || !ok || strings.TrimSpace(out.String()) != directStart.Code {
		t.Fatalf("empty installation check = %q, %t, %v", &out, ok, err)
	}
	receipt := update.Pending{ToBuild: 2, InstallComplete: true, Development: &update.DevelopmentCandidate{}}
	if err := update.Save(adoption, receipt); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(adoption)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	ok, err = UpgradeCheck(t.Context(), &out, false)
	if err != nil || ok || !strings.HasPrefix(out.String(), blockedRecovery.Code) || !strings.Contains(out.String(), adoption) {
		t.Fatalf("deploy candidate check = %q, %t, %v", &out, ok, err)
	}
	binary := filepath.Join(home, "candidate")
	for _, err := range []error{
		AdmitDirectSwitch(t.Context(), binary, false),
		admitEdgeSwitch(t.Context(), dir, hubedge.Msg{Kind: hubedge.KindDeploy, Binary: binary}),
	} {
		if err == nil || !strings.HasPrefix(err.Error(), blockedRecovery.Code) || !strings.Contains(err.Error(), adoption) {
			t.Fatalf("switch attempted to run a candidate while adoption was unfinished: %v", err)
		}
	}
	after, err := os.ReadFile(adoption)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("admission changed the adoption receipt: %v", err)
	}
}

func TestUpgradeCheckLeavesFreshDatabaseEmpty(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	url, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if url == base {
		t.Skip("requires a fresh database")
	}
	// The candidate can create a fresh generation-two layout even though an existing generation-one
	// installation would require a controlled cutover. The check itself must leave the empty database alone.
	t.Setenv("PERSONA_DATABASE_URL", url)
	declaration := func() (json.RawMessage, error) { return json.RawMessage(`{"format":1,"hub_from_generation":1}`), nil }
	compatibility := func(track db.MigrationTrack) db.CompatibilityPolicy {
		window := db.GenerationRange{Min: 2, Max: 2}
		return db.CompatibilityPolicy{Track: track, Read: window, Write: window}
	}
	verdict, err := inspectUpgrade(t.Context(), t.TempDir(), declaration, compatibility)
	if err != nil || verdict != directStart {
		t.Fatalf("first use of an empty database: %s, %v", verdict.Code, err)
	}
	hub, err := db.Attach(t.Context(), url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if ledger, err := db.ReadMigrationLedger(t.Context(), hub); err != nil || !ledger.Fresh() {
		t.Fatalf("upgrade check initialized the database: %v", err)
	}
}

func TestPublishedHubPreflightMustAttestDatabaseWindows(t *testing.T) {
	h := newTestHub(t)
	releaseAdmissionDatabases(t, h, db.MigrationTrack{})
	h.cfg.Assistant.External = true
	path := filepath.Join(t.TempDir(), "candidate")
	// The response is valid except for the missing write-window attestation.
	const script = `#!/bin/sh
read -r request || :
case "$request" in *'"database_generations":{"hub":1}'*) ;; *) exit 2 ;; esac
printf '%s\n' '{"format":1,"checks":[]}'
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	declaration, err := installupgrade.PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	candidate := &update.Published{Manifest: &update.Manifest{Build: 202611021700, HubPreflight: declaration}}
	result := h.upd.candidatePreflight(t.Context(), candidate, path)
	if !result.Plan().Empty() || result.Problem() != "upgrade_check_unavailable" || len(result.Checks()) != 1 || result.Checks()[0].Code != proto.HubUpgradeCodeCheckRequired {
		t.Fatalf("baseline release bypassed candidate verification: %+v", result)
	}
	verified := strings.Replace(script, `"checks":[]`, `"checks":[],"checked_database_writes":true`, 1)
	if err := os.WriteFile(path, []byte(verified), 0o700); err != nil {
		t.Fatal(err)
	}
	if result := h.upd.candidatePreflight(t.Context(), candidate, path); !result.Plan().Empty() || len(result.Checks()) != 0 || result.Problem() != "" {
		t.Fatalf("candidate proof at generation one: %+v", result)
	}
}

func TestUpgradeCheckBlocksContractMigrationDDL(t *testing.T) {
	declaration := func() (json.RawMessage, error) { return json.RawMessage(`{}`), nil }
	contractCheck := func(db.Sets) ([]db.MigrationContractViolation, error) {
		return []db.MigrationContractViolation{{
			Part:      "manager",
			Migration: "20261204120000_drop_col.sql",
			Rule:      "drop_column",
			Detail:    "ALTER TABLE todos DROP COLUMN old breaks N-1 queries",
		}}, nil
	}
	verdict, err := inspectUpgradeWithContract(t.Context(), t.TempDir(), declaration, db.CurrentCompatibility, contractCheck)
	var msg *i18n.Message
	if verdict != incompatibleStart || !errors.As(err, &msg) || msg.Key != "upgrade-recovery.check_contract_ddl" {
		t.Fatalf("contract DDL verdict = %s (%v), want incompatible with upgrade-recovery.check_contract_ddl", verdict.Code, err)
	}
}
