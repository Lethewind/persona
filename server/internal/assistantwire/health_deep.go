package assistantwire

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
)

// MethodHealthDeep queries the manager's deep health diagnostics over the bus using its
// control pool (:ctl), so it still answers even when :fg is saturated (#18578).
const MethodHealthDeep = "assistant.health_deep"

// HealthDeepMethod is the typed bus descriptor for MethodHealthDeep.
var HealthDeepMethod = buswire.Method[buswire.None, HealthDeepReport]{Name: MethodHealthDeep}

// MethodDebugGoroutineDump captures a bounded goroutine stack dump on the target manager over
// the bus control lane so hub threshold-3 diagnostics attribute stalls to the stuck manager.
const MethodDebugGoroutineDump = "assistant.debug.goroutine_dump"

// DebugGoroutineDumpMethod is the typed bus descriptor for MethodDebugGoroutineDump.
var DebugGoroutineDumpMethod = buswire.Method[buswire.None, GoroutineDumpResult]{Name: MethodDebugGoroutineDump}

// PoolRole is which of a database's connection pools a PoolStatView describes (#18578).
type PoolRole string

const (
	// PoolRoleSingle: the database's only pool, not split by role.
	PoolRoleSingle PoolRole = ""
	// PoolRoleForeground: the pool that serves requests.
	PoolRoleForeground PoolRole = "fg"
	// PoolRoleBackground: the pool for the manager's own loops and batch writes.
	PoolRoleBackground PoolRole = "bg"
	// PoolRoleControl: the pool for probes and control-plane reads.
	PoolRoleControl PoolRole = "ctl"
)

// Valid reports whether r is one of the four roles.
func (r PoolRole) Valid() bool {
	return r == PoolRoleSingle || r == PoolRoleForeground || r == PoolRoleBackground || r == PoolRoleControl
}

// HealthDBFailure says why a deep-health probe could not use its database. The driver's own words go beside it
// (DBErrorMessage); a report from an older manager may still carry those words here, so a reader checks Valid.
type HealthDBFailure string

const (
	// HealthDBUnreachable: the probe's SELECT 1 failed.
	HealthDBUnreachable HealthDBFailure = "unreachable"
	// HealthDBTimeout: the probe's SELECT 1 did not answer within its deadline.
	HealthDBTimeout HealthDBFailure = "timeout"
	// HealthDBUnexpectedPing: SELECT 1 answered something other than 1.
	HealthDBUnexpectedPing HealthDBFailure = "unexpected_ping"
)

// Valid reports whether f is one of the three failures.
func (f HealthDBFailure) Valid() bool {
	return f == HealthDBUnreachable || f == HealthDBTimeout || f == HealthDBUnexpectedPing
}

// HealthDBPingFailure is the failure for a probe whose SELECT 1 returned err (never nil).
func HealthDBPingFailure(err error) HealthDBFailure {
	if errors.Is(err, context.DeadlineExceeded) {
		return HealthDBTimeout
	}
	return HealthDBUnreachable
}

// PoolStatView is one DB pool's live status in /api/v1/health/deep.
type PoolStatView struct {
	Role        PoolRole `json:"role"`
	Application string   `json:"application"`
	MaxConns    int32    `json:"max_conns"`
	Total       int32    `json:"total"`
	Acquired    int32    `json:"acquired"`
	Idle        int32    `json:"idle"`
	Waiting     int64    `json:"waiting"`
	Saturated   bool     `json:"saturated"`
}

// IdleInTxView describes one backend session idle in transaction beyond the age threshold.
type IdleInTxView struct {
	PID         int32   `json:"pid"`
	Application string  `json:"application"`
	AgeSeconds  float64 `json:"age_seconds"`
	Query       string  `json:"query,omitempty"`
}

// LockWaitView describes one backend currently waiting for a Postgres lock.
type LockWaitView struct {
	PID         int32   `json:"pid"`
	Application string  `json:"application"`
	AgeSeconds  float64 `json:"age_seconds"`
	WaitEvent   string  `json:"wait_event"`
	Query       string  `json:"query,omitempty"`
}

// HealthDeepReport is returned by assistant.health_deep and embedded in GET /api/v1/health/deep.
type HealthDeepReport struct {
	OK          bool            `json:"ok"`
	DBReachable bool            `json:"db_reachable"`
	DBError     HealthDBFailure `json:"db_error,omitempty"`
	// DBErrorMessage is the database driver's own words for DBError, for a person reading the report.
	DBErrorMessage                string                       `json:"db_error_message,omitempty"`
	Pools                         []PoolStatView               `json:"pools"`
	AgedIdleInTx                  int                          `json:"aged_idle_in_tx"`
	AgedIdleInTxRows              []IdleInTxView               `json:"aged_idle_in_tx_rows,omitempty"`
	DBPoolReentrantAcquireTotal   int64                        `json:"db_pool_reentrant_acquire_total"`
	DBPoolSaturatedTotal          int64                        `json:"db_pool_saturated_total"`
	DBLockWaiting                 int                          `json:"db_lock_waiting"`
	DBLockWaitRows                []LockWaitView               `json:"db_lock_wait_rows,omitempty"`
	DBLockNotAvailableTotal       int64                        `json:"db_lock_not_available_total"`
	ExtensionLeaseRenewAgeSeconds float64                      `json:"extension_lease_renew_age_seconds"`
	Breakers                      []BreakerSnapshot            `json:"breakers,omitempty"`
	CapabilityDrift               *FleetCapabilityDriftSummary `json:"capability_drift,omitempty"`
	Timestamp                     time.Time                    `json:"timestamp"`
}

// BreakerState is the closed wire state reported for a circuit breaker snapshot in deep health.
type BreakerState string

const (
	BreakerClosed      BreakerState = "closed"
	BreakerDegraded    BreakerState = "degraded"
	BreakerHalfOpen    BreakerState = "half_open"
	BreakerPaused      BreakerState = "paused"
	BreakerQuarantined BreakerState = "quarantined"
	BreakerOpen        BreakerState = "open"
)

// Valid reports whether s is a supported wire circuit breaker state.
func (s BreakerState) Valid() bool {
	switch s {
	case BreakerClosed, BreakerDegraded, BreakerHalfOpen, BreakerPaused, BreakerQuarantined, BreakerOpen:
		return true
	default:
		return false
	}
}

// BreakerSnapshot is one read-only circuit breaker status entry in /api/v1/health/deep.
type BreakerSnapshot struct {
	Name   string       `json:"name"`
	Scope  string       `json:"scope,omitempty"`
	State  BreakerState `json:"state"`
	Since  time.Time    `json:"since,omitzero"`
	Reason string       `json:"reason,omitempty"`
}

// GoroutineDumpResult is returned by assistant.debug.goroutine_dump on the bus control lane.
type GoroutineDumpResult struct {
	Stack      string    `json:"stack"`
	Goroutines int       `json:"goroutines"`
	Truncated  bool      `json:"truncated,omitempty"`
	CapturedAt time.Time `json:"captured_at"`
}
