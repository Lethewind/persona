package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	cutoverRow = `INSERT INTO schema_migrations (version, name, part) VALUES (-2, 'upgrade:manager-cutover', 'upgrade:manager');`
	claimRow   = `INSERT INTO schema_migrations (version, name, part) VALUES (-3, 'upgrade:health-authority-claimed', 'upgrade:manager');`
	splitRow   = `INSERT INTO schema_migrations (version, name, part) VALUES (-4, 'upgrade:split-todos-storage', 'upgrade:manager');`
)

func splitCatalog(track db.MigrationTrack) []db.ControlledMigration {
	if track != db.ManagerMigrationTrack() {
		return bridgeCatalog(track)
	}
	step := pipelineUnit(3, db.TodosSplitReceipt).migration
	step.JoinsFrom, step.CutoffVersion = 1, 20261226035514
	return []db.ControlledMigration{step}
}

// Selection, the sender, the candidate, the startup check and the planner must agree on every Manager state.
func TestJoiningStepAcrossUpgradeGates(t *testing.T) {
	const source = `{"format":1,"manager_from_generation":3}`
	hub, manager := db.HubMigrationTrack(), db.ManagerMigrationTrack()
	registry := registryFromCatalog(splitCatalog)
	policy, err := ParseHubPolicy([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	policy = policy.WithClientFloors(proto.MinAppBuild, proto.MinClientProtocol)
	compat := func(track db.MigrationTrack) db.CompatibilityPolicy {
		if track == hub {
			return bridgeCompatibility(track)
		}
		window := db.GenerationRange{Min: 4, Max: 4}
		return db.CompatibilityPolicy{Track: track, Read: window, Write: window}
	}
	for _, tc := range []struct {
		name, setup    string
		steps          int
		blocked, chain bool
	}{
		{name: "ordinary", steps: 1, chain: true},
		{name: "Health claimed", setup: claimRow, steps: 1},
		{name: "cutover then claimed", setup: cutoverRow + claimRow, steps: 1},
		{name: "split and claimed", setup: dbtest.SplitTodosSQL + ";" + splitRow + claimRow},
		{name: "split, cutover and claimed", setup: dbtest.SplitTodosSQL + ";" + cutoverRow + claimRow + splitRow},
		{name: "claimed with an unknown receipt", setup: claimRow + `INSERT INTO schema_migrations (version, name, part) VALUES (-5, 'upgrade:forged', 'upgrade:manager')`, blocked: true},
		{name: "already split", setup: dbtest.SplitTodosSQL + ";" + splitRow},
		{name: "cutover only", setup: cutoverRow, blocked: true},
		{name: "unknown generation 3", setup: `INSERT INTO schema_migrations (version, name, part) VALUES (-3, 'upgrade:forged', 'upgrade:manager')`, blocked: true},
		{name: "unknown generation 4", setup: dbtest.SplitTodosSQL + `;INSERT INTO schema_migrations (version, name, part) VALUES (-4, 'upgrade:forged', 'upgrade:manager')`, blocked: true},
		{name: "receipt without the tables", setup: splitRow, blocked: true},
		{name: "tables without the receipt", setup: dbtest.SplitTodosSQL, blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			d, err := db.Open(ctx, pipelineDatabase(t), db.AllSets)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if err := d.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, tc.setup); return err }); err != nil {
				t.Fatal(err)
			}
			ledger, err := db.ReadMigrationLedger(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			verdict := func(gate string, err error) {
				t.Helper()
				if (err != nil) != tc.blocked || tc.blocked && !errors.Is(err, db.ErrMigrationPrerequisite) {
					t.Errorf("%s: %v, want blocked=%t", gate, err, tc.blocked)
				}
			}
			var plan CutoverPlan
			verdict("select", plan.Select(ctx, d, ledger, manager, 3))
			if plan.Empty() != (tc.steps == 0) || plan.ManagerChain() != tc.chain {
				t.Errorf("plan = %+v", plan)
			}
			units, err := registry.ResolveMigrationRange(compat(manager), 3, ledger)
			verdict("resolve", err)
			if len(units) != tc.steps {
				t.Errorf("resolved %d steps, want %d", len(units), tc.steps)
			}
			verdict("startup", registry.CheckStartup(compat(manager), policy, 4, ledger))

			s := policy.NewSnapshot(10, proto.Protocol)
			verdict("sender", s.RecordStartup(manager, 4, ledger))
			// Whatever the sender checked, the candidate reaches the same verdict from the receipts it is given.
			// The tables are visible only to the sender.
			s = policy.NewSnapshot(10, proto.Protocol)
			s.RequireDatabaseStartup(hub, 1, ledger.CompatibilitySnapshot(hub))
			s.RequireDatabaseStartup(manager, 4, ledger.CompatibilitySnapshot(manager))
			for _, r := range ledger.Receipts(manager) {
				s.data.DatabaseLedgers.Manager.Receipts = append(s.data.DatabaseLedgers.Manager.Receipts, candidateReceipt{r.Generation, r.UnitID})
			}
			request := candidateRequest{Format: 1, Policy: policy.rules, Snapshot: s.data}
			request.RequireChain = request.needsChain()
			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			var response candidateResponse
			err = ServeHubPreflightWithRegistry(ctx, bytes.NewReader(payload), &out, 10, []byte(source), registry, compat)
			if err != nil || decodePreflight(out.Bytes(), &response) != nil {
				t.Fatalf("candidate: %s, %v", &out, err)
			}
			tablesOnly := tc.name == "receipt without the tables" || tc.name == "tables without the receipt"
			if refused := len(response.Checks) != 0; refused != (tc.blocked && !tablesOnly) {
				t.Errorf("candidate: %s", &out)
			}
		})
	}
}

// A release without a Manager step must plan nothing for a claimed Manager, whoever asks: the standalone guardian, and
// a cutover that changes only the Hub. The split stays beyond that release's window.
func TestClaimedManagerWithoutStep(t *testing.T) {
	t.Parallel()
	track := db.ManagerMigrationTrack()
	policy := db.CurrentCompatibility(track)
	registry := HubMigrationRegistry()
	ctx := t.Context()
	d, err := db.Open(ctx, pipelineDatabase(t), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, tc := range []struct {
		setup string
		want  error
	}{
		{claimRow, nil},
		{dbtest.SplitTodosSQL + ";" + splitRow, db.ErrUnsupportedGeneration},
	} {
		if err := d.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, tc.setup); return err }); err != nil {
			t.Fatal(err)
		}
		ledger, err := db.ReadMigrationLedger(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		steps, err := registry.ResolveMigrationRange(policy, 0, ledger)
		if !errors.Is(err, tc.want) || len(steps) != 0 {
			t.Fatalf("resolved %d steps, %v, want %v", len(steps), err, tc.want)
		}
		if err := registry.CheckStartup(policy, HubPolicy{}, ledger.Generation(track), ledger); !errors.Is(err, tc.want) {
			t.Fatalf("startup: %v, want %v", err, tc.want)
		}
	}
}

func TestJoiningStepRegistryConflicts(t *testing.T) {
	split := NewMigrationUnit(splitCatalog(db.ManagerMigrationTrack())[0], true)
	for from := int64(1); from <= 4; from++ {
		var registry Registry
		if err := registry.RegisterMigration(split); err != nil {
			t.Fatal(err)
		}
		if err := registry.RegisterMigration(pipelineUnit(from, "other")); (err != nil) != (from <= 3) {
			t.Errorf("step from generation %d beside the joining step: %v", from, err)
		}
	}
	// The catalog's lower bound is part of the step's identity.
	narrow := split.migration
	narrow.JoinsFrom = 2
	registry := Registry{units: []MigrationUnit{NewMigrationUnit(narrow, true)}, catalog: splitCatalog}
	if _, err := registry.resolveSteps(db.ManagerMigrationTrack(), nil, 4); !errors.Is(err, db.ErrMigrationPrerequisite) {
		t.Fatalf("registry changed the catalog's lower bound: %v", err)
	}
	// A target inside the range has no step that ends there.
	registry = registryFromCatalog(splitCatalog)
	if _, err := registry.resolveSteps(db.ManagerMigrationTrack(), nil, 2); !errors.Is(err, db.ErrMigrationPrerequisite) {
		t.Fatalf("stopped in the middle of a joining step: %v", err)
	}
}

func TestCommitBudget(t *testing.T) {
	needs := func(budgets ...time.Duration) (d cutoverDatabase) {
		for _, budget := range budgets {
			u := pipelineUnit(1, "step")
			u.migration.MinCommitBudget = budget
			d.steps = append(d.steps, u)
		}
		return d
	}
	small := needs(time.Second)
	if got := commitBudget(small); got != minimumCommitBudget {
		t.Fatalf("a small declaration lowered the floor to %s", got)
	}
	if got := commitBudget(small, needs(time.Minute, time.Minute)); got != 2*time.Minute+time.Second {
		t.Fatalf("budget = %s, want the sum of every step", got)
	}
	if err := checkCommitBudget(context.Background(), minimumCommitBudget); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("no deadline: %v", err)
	}
}
