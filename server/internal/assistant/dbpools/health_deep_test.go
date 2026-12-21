package dbpools

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// healthDeepStore is a store that answers the deep-health probe: its pools and its SELECT 1.
type healthDeepStore struct {
	pools            []db.PoolStat
	ping             error
	lockWaits        []db.LockWait
	lockNotAvailable int64
}

func (s healthDeepStore) QueryRow(context.Context, string, ...any) pgx.Row { return healthPing{s.ping} }
func (s healthDeepStore) PoolStats() db.PoolStatsReport {
	return db.PoolStatsReport{Pools: s.pools, LockNotAvailableTotal: s.lockNotAvailable}
}
func (s healthDeepStore) AgedIdleInTx(context.Context, time.Duration) ([]db.IdleInTx, error) {
	return nil, nil
}
func (s healthDeepStore) LockWaits(context.Context, time.Duration) ([]db.LockWait, error) {
	return s.lockWaits, nil
}

type healthPing struct{ err error }

func (p healthPing) Scan(dest ...any) error {
	if p.err != nil {
		return p.err
	}
	*dest[0].(*int) = 1
	return nil
}

// The manager's report names its pools by their closed roles and a failed probe by a closed code beside the driver's
// words (#18792).
func TestHealthDeepReportTypesRolesAndFailures(t *testing.T) {
	ctx := t.Context()
	rep := HealthDeep(ctx, healthDeepStore{pools: []db.PoolStat{
		{Role: db.PoolForeground.String(), MaxConns: 2, Acquired: 2, Waiting: 1},
		{Role: db.PoolControl.String(), MaxConns: 2},
	}, lockWaits: []db.LockWait{{PID: 42, Application: "persona-manager:fg", Age: 250 * time.Millisecond, WaitEvent: "transactionid", Query: "SELECT ... FOR UPDATE"}}, lockNotAvailable: 2}, nil)
	if len(rep.Pools) != 2 || rep.Pools[0].Role != assistantwire.PoolRoleForeground || !rep.Pools[0].Saturated ||
		rep.Pools[1].Role != assistantwire.PoolRoleControl || rep.Pools[1].Saturated {
		t.Fatalf("pools: %+v", rep.Pools)
	}
	if rep.OK || !rep.DBReachable || rep.DBError != "" {
		t.Fatalf("a saturated foreground pool on a reachable database: %+v", rep)
	}
	if rep.DBLockWaiting != 1 || rep.DBLockNotAvailableTotal != 2 || len(rep.DBLockWaitRows) != 1 ||
		rep.DBLockWaitRows[0].PID != 42 || rep.DBLockWaitRows[0].WaitEvent != "transactionid" || rep.DBLockWaitRows[0].AgeSeconds != 0.25 {
		t.Fatalf("lock telemetry: %+v", rep)
	}

	rep = HealthDeep(ctx, healthDeepStore{ping: fmt.Errorf("select 1: %w", context.DeadlineExceeded)}, nil)
	if rep.OK || rep.DBReachable || rep.DBError != assistantwire.HealthDBTimeout || rep.DBErrorMessage == "" {
		t.Fatalf("a ping past its deadline: %+v", rep)
	}

	// No database store (none yet, a test's fake): the bare report, with the extensions' lease age all the same.
	rep = HealthDeep(ctx, nil, leaseAge(1500*time.Millisecond))
	if !rep.OK || !rep.DBReachable || rep.Pools != nil || rep.ExtensionLeaseRenewAgeSeconds != 1.5 {
		t.Fatalf("no database store: %+v", rep)
	}
}

type leaseAge time.Duration

func (a leaseAge) ExtensionLeaseRenewAge() time.Duration { return time.Duration(a) }

type fakeManifestSnapshotter struct {
	online    map[string]string
	manifests map[string]proto.MachineCapabilityManifest
	supported map[string]bool
}

func (f fakeManifestSnapshotter) CapabilityManifestSnapshot() (map[string]string, map[string]proto.MachineCapabilityManifest, map[string]bool) {
	return f.online, f.manifests, f.supported
}

// T2b: Three-node capability drift populates HealthDeepReport.CapabilityDrift as strictly report-only
// and NEVER flips OK or DBReachable to false.
func TestHealthDeepCapabilityDriftIsStrictlyReportOnly(t *testing.T) {
	devs := fakeManifestSnapshotter{
		online:    map[string]string{"m1": "Mac", "m2": "LinuxA", "m3": "LinuxB"},
		supported: map[string]bool{"m1": true, "m2": true, "m3": true},
		manifests: map[string]proto.MachineCapabilityManifest{
			"m1": {
				SchemaVersion: 1,
				CLIs:          []proto.CapabilityCLI{{Name: "go", Found: true, Version: "1.27.1", State: proto.CapabilityCLIReady}},
				Skills:        proto.CapabilitySkills{Fingerprint: "s1-aaa"},
				Repos:         []proto.CapabilityRepo{{Origin: "github.com/nwverse/persona"}},
			},
			"m2": {
				SchemaVersion: 1,
				CLIs:          []proto.CapabilityCLI{{Name: "go", Found: true, Version: "1.26.0", State: proto.CapabilityCLIReady}},
				Skills:        proto.CapabilitySkills{Fingerprint: "s1-bbb"},
				Repos:         []proto.CapabilityRepo{{Origin: "github.com/nwverse/persona"}},
			},
			"m3": {
				SchemaVersion: 1,
				CLIs:          []proto.CapabilityCLI{{Name: "go", Found: true, Version: "1.27.1", State: proto.CapabilityCLIReady}},
				Skills:        proto.CapabilitySkills{Fingerprint: "s1-aaa"},
			},
		},
	}
	rep := HealthDeepWithDevices(t.Context(), healthDeepStore{pools: []db.PoolStat{
		{Role: db.PoolForeground.String(), MaxConns: 12, Acquired: 1},
		{Role: db.PoolControl.String(), MaxConns: 2},
	}}, nil, devs)
	if !rep.OK || !rep.DBReachable {
		t.Fatalf("report-only capability drift must never flip OK/DBReachable: %+v", rep)
	}
	if rep.CapabilityDrift == nil || !rep.CapabilityDrift.Drifted || len(rep.CapabilityDrift.Items) < 3 {
		t.Fatalf("expected 3-node drift items in HealthDeepReport, got %+v", rep.CapabilityDrift)
	}
}
