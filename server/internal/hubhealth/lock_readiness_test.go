package hubhealth

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestReportSaturatedIncludesAgedLocksOnly(t *testing.T) {
	rep := assistantwire.HealthDeepReport{
		DBReachable:    true,
		Pools:          []assistantwire.PoolStatView{{Role: assistantwire.PoolRoleForeground, MaxConns: 4, Acquired: 1}},
		DBLockWaiting:  1,
		DBLockWaitRows: []assistantwire.LockWaitView{{AgeSeconds: 0.2, Query: `UPDATE settings SET value = $1`}},
	}
	if sat, _ := ReportSaturated(rep); sat {
		t.Fatal("sub-second lock contention saturated the manager")
	}
	rep.DBLockWaitRows[0].AgeSeconds = 2
	if sat, reason := ReportSaturated(rep); !sat || reason != "manager_critical_table_lock_wait" {
		t.Fatalf("aged settings lock = (%v, %q), want manager saturation", sat, reason)
	}
}

func TestHubLockReadinessTripsWithoutManagerRestart(t *testing.T) {
	t.Setenv(EnvSelfHealAutoRestart, "1")
	var r Registry
	now := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)
	for i := 0; i < 15; i++ {
		st := r.EvaluateHubLocks(now.Add(time.Duration(i)*5*time.Second), true, true, "hub_critical_table_lock_wait")
		if i >= 4 && st.Ready() {
			t.Fatalf("Hub lock readiness stayed ready at sample %d: %+v", i, st)
		}
		if st.Restarts() != 0 {
			t.Fatalf("Hub-local lock readiness restarted a manager %d times", st.Restarts())
		}
	}
}
