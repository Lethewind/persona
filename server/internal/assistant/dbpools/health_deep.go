package dbpools

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/db"
)

const healthDeepAgedIdleThreshold = 5 * time.Second

type healthDeepDB interface {
	QueryRow(ctx context.Context, query string, args ...any) pgx.Row
	PoolStats() db.PoolStatsReport
	AgedIdleInTx(ctx context.Context, minAge time.Duration) ([]db.IdleInTx, error)
	LockWaits(ctx context.Context, minAge time.Duration) ([]db.LockWait, error)
}

type extensionLeaseAgeReader interface {
	ExtensionLeaseRenewAge() time.Duration
}

// HealthDeep is the manager's deep-health report (assistant.health_deep, #18578, #18792): its pool telemetry
// (:fg/:bg/:ctl), aged idle-in-tx count, re-entrant acquire counter, lock waits and extension lease renewal age, read
// on the control pool (:ctl) so diagnostics remain responsive even when :fg is completely saturated. store is the
// manager's store and ext its extensions, each type-asserted: a store that is not a database (none, a test's) gives
// the bare report.
func HealthDeep(ctx context.Context, store, ext any, probes ...breakerreg.Probe) assistantwire.HealthDeepReport {
	return HealthDeepWithDevices(ctx, store, ext, nil, probes...)
}

// HealthDeepWithDevices is HealthDeep plus a strictly report-only fleet capability drift rollup
// read from devs' in-memory cache. Capability drift never flips OK or DBReachable.
func HealthDeepWithDevices(ctx context.Context, store, ext, devs any, probes ...breakerreg.Probe) assistantwire.HealthDeepReport {
	now := time.Now().UTC()
	rep := assistantwire.HealthDeepReport{
		OK:              true,
		DBReachable:     true,
		CapabilityDrift: placement.FleetDriftFromDevices(devs, now),
		Timestamp:       now,
	}
	if len(probes) > 0 {
		var reg breakerreg.Registry
		for _, p := range probes {
			reg.Register(p)
		}
		rep.Breakers = toWireBreakers(reg.Snapshots(now))
	}
	if r, ok := ext.(extensionLeaseAgeReader); ok {
		rep.ExtensionLeaseRenewAgeSeconds = r.ExtensionLeaseRenewAge().Seconds()
	}

	hdb, ok := store.(healthDeepDB)
	if !ok {
		return rep
	}

	stats := hdb.PoolStats()
	rep.DBPoolReentrantAcquireTotal = stats.ReentrantAcquireTotal
	rep.DBPoolSaturatedTotal = stats.SaturatedTotal
	rep.DBLockNotAvailableTotal = stats.LockNotAvailableTotal
	rep.Pools = make([]assistantwire.PoolStatView, 0, len(stats.Pools))
	fgSaturated := false
	for _, p := range stats.Pools {
		sat := p.MaxConns > 0 && p.Acquired >= p.MaxConns && p.Waiting > 0
		if sat && (p.Role == db.PoolForeground.String() || p.Role == "") {
			fgSaturated = true
		}
		rep.Pools = append(rep.Pools, assistantwire.PoolStatView{
			Role:        assistantwire.PoolRole(p.Role),
			Application: p.Application,
			MaxConns:    p.MaxConns,
			Total:       p.Total,
			Acquired:    p.Acquired,
			Idle:        p.Idle,
			Waiting:     p.Waiting,
			Saturated:   sat,
		})
	}

	ctrlCtx, cancel := context.WithTimeout(db.Control(ctx), 2*time.Second)
	defer cancel()
	var one int
	if err := hdb.QueryRow(ctrlCtx, `SELECT 1`).Scan(&one); err != nil || one != 1 {
		rep.DBReachable = false
		rep.OK = false
		if err != nil {
			rep.DBError, rep.DBErrorMessage = assistantwire.HealthDBPingFailure(err), err.Error()
		} else {
			rep.DBError = assistantwire.HealthDBUnexpectedPing
		}
		return rep
	}

	if aged, err := hdb.AgedIdleInTx(ctrlCtx, healthDeepAgedIdleThreshold); err == nil {
		rep.AgedIdleInTx = len(aged)
		for _, row := range aged {
			rep.AgedIdleInTxRows = append(rep.AgedIdleInTxRows, assistantwire.IdleInTxView{
				PID:         row.PID,
				Application: row.Application,
				AgeSeconds:  row.Age.Seconds(),
				Query:       row.Query,
			})
		}
	}

	if waits, err := hdb.LockWaits(ctrlCtx, 0); err == nil {
		rep.DBLockWaiting = len(waits)
		for _, row := range waits {
			rep.DBLockWaitRows = append(rep.DBLockWaitRows, assistantwire.LockWaitView{
				PID:         row.PID,
				Application: row.Application,
				AgeSeconds:  row.Age.Seconds(),
				WaitEvent:   row.WaitEvent,
				Query:       row.Query,
			})
		}
	}

	if fgSaturated || rep.AgedIdleInTx > 0 {
		rep.OK = false
	}
	return rep
}
