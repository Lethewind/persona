package updateprogram_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/proto"
)

// Migrated from server/internal/hub/selfupdate_topology_test.go. The fail-closed probe-order table is pure rule
// logic: it now calls the exported topology rules directly with injected probes, with no Hub host fixture.
func TestControlledTopologyFailsClosedOnlyForMatchingTransitions(t *testing.T) {
	tests := []struct {
		reason string
		code   proto.HubUpgradeCode
	}{
		{"upgrade_split_database", proto.HubUpgradeCodeTopologyUnsupported},
		{"upgrade_restart_edge", proto.HubUpgradeCodeTopologyUnsupported},
		{"upgrade_split_node", proto.HubUpgradeCodeTopologyUnsupported},
		{"upgrade_install_pg_dump", proto.HubUpgradeCodeBackupUnavailable},
		{"upgrade_restore_permission", proto.HubUpgradeCodeBackupUnavailable},
		{"upgrade_backup_space", proto.HubUpgradeCodeBackupUnavailable},
	}
	if got := updateprogram.CheckControlledTopology(false, updateprogram.TopologyProbes{}); got != "" {
		t.Fatalf("ordinary update attempted a topology probe: %q", got)
	}
	for i, tc := range tests {
		t.Run(tc.reason, func(t *testing.T) {
			calls := 0
			probe := func() bool { calls++; return calls != i+1 }
			p := updateprogram.TopologyProbes{Split: probe, Edge: probe, Exclusive: probe, Dump: probe, Restore: probe, Space: probe}
			reason := updateprogram.CheckControlledTopology(true, p)
			if reason != tc.reason || calls != i+1 {
				t.Fatalf("reason %q, probe calls %d", reason, calls)
			}
			finding := updateprogram.TopologyFinding(reason)
			if finding.Code != tc.code || finding.Severity != proto.HubUpgradeSeverityBlocking || !finding.NextStep.Valid() {
				t.Fatalf("finding %+v", finding)
			}
		})
	}
}
