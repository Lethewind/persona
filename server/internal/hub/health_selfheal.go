package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/lockhealth"
	"github.com/nwverse/persona/server/internal/hubhealth"
)

// EnvSelfHealAutoRestart controls whether threshold 4 actively restarts a saturated child manager.
// Default is OFF (#18578).
const EnvSelfHealAutoRestart = hubhealth.EnvSelfHealAutoRestart

func selfHealAutoRestartEnabled() bool { return hubhealth.AutoRestartEnabled() }

type healthProbeStore interface {
	QueryRow(ctx context.Context, query string, args ...any) pgx.Row
	PoolStats() db.PoolStatsReport
	AgedIdleInTx(ctx context.Context, minAge time.Duration) ([]db.IdleInTx, error)
	LockWaits(ctx context.Context, minAge time.Duration) ([]db.LockWait, error)
}

// healthMonitor holds per-manager deep-health circuits and optional test hooks.
type healthMonitor struct {
	registry         hubhealth.Registry
	circuit          *hubhealth.Circuit // optional test override for AssistantID
	probeHubPG       func(context.Context) (bool, string)
	probeManager     func(context.Context) (assistantwire.HealthDeepReport, bool, error)
	probeManagerByID func(context.Context, string) (assistantwire.HealthDeepReport, bool, error)
	dumpManagerStack func(context.Context, string) hubhealth.DumpResult
}

func (h *Hub) managerCircuit(id string) *hubhealth.Circuit {
	if id == assistantwire.AssistantID && h.healthMon.circuit != nil {
		return h.healthMon.circuit
	}
	return h.healthMon.registry.Get(id, func() *hubhealth.Circuit {
		var onRestart func() bool
		if id == assistantwire.AssistantID {
			onRestart = func() bool { return h.assistantProc.restartIfRunning() }
		}
		return hubhealth.NewCircuit(id, hubhealth.DefaultConfig(), selfHealAutoRestartEnabled,
			func() hubhealth.DumpResult { return h.requestManagerGoroutineDump(id) }, onRestart, h.logf)
	})
}

func (h *Hub) healthMonitorLoop(ctx context.Context) {
	t := time.NewTicker(hubhealth.DefaultConfig().ProbeInterval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, _, _ = h.probeDeepHealth(pctx, true)
		cancel()
	}
}

type hubDeepSection struct {
	DBReachable                 bool                          `json:"db_reachable"`
	DBError                     assistantwire.HealthDBFailure `json:"db_error,omitempty"`
	DBErrorMessage              string                        `json:"db_error_message,omitempty"`
	Pools                       []assistantwire.PoolStatView  `json:"pools"`
	AgedIdleInTx                int                           `json:"aged_idle_in_tx"`
	DBPoolReentrantAcquireTotal int64                         `json:"db_pool_reentrant_acquire_total"`
	DBPoolSaturatedTotal        int64                         `json:"db_pool_saturated_total"`
	DBLockWaiting               int                           `json:"db_lock_waiting"`
	DBLockWaitRows              []assistantwire.LockWaitView  `json:"db_lock_wait_rows,omitempty"`
	DBLockNotAvailableTotal     int64                         `json:"db_lock_not_available_total"`
}

type managerDeepSection struct {
	Connected            bool                            `json:"connected"`
	Unsupported          bool                            `json:"unsupported,omitempty"`
	Report               *assistantwire.HealthDeepReport `json:"report,omitempty"`
	ProbeFailure         string                          `json:"error,omitempty"`
	Circuit              hubhealth.State                 `json:"circuit"`
	LastStackDumpFailure string                          `json:"last_stack_dump_error,omitempty"`
}

type healthDeepResponse struct {
	Ready                         bool                              `json:"ready"`
	Reason                        string                            `json:"reason,omitempty"`
	Hub                           hubDeepSection                    `json:"hub"`
	Manager                       *assistantwire.HealthDeepReport   `json:"manager,omitempty"`
	ManagerError                  string                            `json:"manager_error,omitempty"`
	LastStackDumpFailure          string                            `json:"last_stack_dump_error,omitempty"`
	Managers                      map[string]managerDeepSection     `json:"managers,omitempty"`
	AgedIdleInTx                  int                               `json:"aged_idle_in_tx"`
	DBPoolReentrantAcquireTotal   int64                             `json:"db_pool_reentrant_acquire_total"`
	DBLockWaiting                 int                               `json:"db_lock_waiting"`
	DBLockNotAvailableTotal       int64                             `json:"db_lock_not_available_total"`
	ExtensionLeaseRenewAgeSeconds float64                           `json:"extension_lease_renew_age_seconds"`
	Circuit                       hubhealth.State                   `json:"circuit"`
	Breakers                      []assistantwire.BreakerSnapshot   `json:"breakers,omitempty"`
	BusCounters                   *assistantwire.BusCountersSummary `json:"bus_counters,omitempty"`
	Timestamp                     time.Time                         `json:"timestamp"`
	readyStage                    string
}

func (h *Hub) probeHubDB(ctx context.Context) hubDeepSection {
	sec := hubDeepSection{DBReachable: true}
	if h.healthMon.probeHubPG != nil {
		ok, errMsg := h.healthMon.probeHubPG(ctx)
		sec.DBReachable = ok
		if !ok {
			sec.DBError, sec.DBErrorMessage = assistantwire.HealthDBUnreachable, errMsg
		}
		return sec
	}
	hdb, ok := h.store.(healthProbeStore)
	if !ok {
		return sec
	}
	stats := hdb.PoolStats()
	sec.DBPoolReentrantAcquireTotal = stats.ReentrantAcquireTotal
	sec.DBPoolSaturatedTotal = stats.SaturatedTotal
	sec.DBLockNotAvailableTotal = stats.LockNotAvailableTotal
	for _, p := range stats.Pools {
		sat := p.MaxConns > 0 && p.Acquired >= p.MaxConns && p.Waiting > 0
		sec.Pools = append(sec.Pools, assistantwire.PoolStatView{
			Role: assistantwire.PoolRole(p.Role), Application: p.Application,
			MaxConns: p.MaxConns, Total: p.Total, Acquired: p.Acquired, Idle: p.Idle, Waiting: p.Waiting, Saturated: sat,
		})
	}
	pctx, cancel := context.WithTimeout(db.Control(ctx), 1500*time.Millisecond)
	defer cancel()
	var one int
	if err := hdb.QueryRow(pctx, `SELECT 1`).Scan(&one); err != nil || one != 1 {
		sec.DBReachable = false
		if err != nil {
			sec.DBError, sec.DBErrorMessage = assistantwire.HealthDBPingFailure(err), err.Error()
		} else {
			sec.DBError = assistantwire.HealthDBUnexpectedPing
		}
		return sec
	}
	if aged, err := hdb.AgedIdleInTx(pctx, 5*time.Second); err == nil {
		sec.AgedIdleInTx = len(aged)
	}
	if waits, err := hdb.LockWaits(pctx, 0); err == nil {
		sec.DBLockWaiting = len(waits)
		sec.DBLockWaitRows = lockhealth.LockWaitViews(waits)
	}
	return sec
}

// requestManagerGoroutineDump asks the target manager for its goroutine stacks over the bus
// control lane. It never falls back to dumping the hub's own goroutines.
func (h *Hub) requestManagerGoroutineDump(id string) hubhealth.DumpResult {
	dctx, cancel := context.WithTimeout(cmp.Or(h.deployCtx, context.Background()), 3*time.Second)
	defer cancel()
	if h.healthMon.dumpManagerStack != nil {
		return h.healthMon.dumpManagerStack(dctx, id)
	}
	if h.busConnOf(id) == nil {
		return hubhealth.DumpFailed("manager_offline")
	}
	res, err := buswire.Call(dctx, h.managerCaller(id), assistantwire.DebugGoroutineDumpMethod, buswire.None{})
	return hubhealth.ClassifyGoroutineDump(res, err, errors.Is(err, errBusOffline))
}

type managerProbeOutcome struct {
	id          string
	connected   bool
	unsupported bool
	report      assistantwire.HealthDeepReport
	err         error
}

func (h *Hub) probeOneManager(ctx context.Context, id string) managerProbeOutcome {
	if h.healthMon.probeManagerByID != nil {
		rep, conn, err := h.healthMon.probeManagerByID(ctx, id)
		return managerProbeOutcome{id: id, connected: conn, unsupported: buswire.IsUnknownMethodErr(err), report: rep, err: err}
	}
	if id == assistantwire.AssistantID && h.healthMon.probeManager != nil {
		rep, conn, err := h.healthMon.probeManager(ctx)
		return managerProbeOutcome{id: id, connected: conn, unsupported: buswire.IsUnknownMethodErr(err), report: rep, err: err}
	}
	conn := h.busConnOf(id)
	if conn == nil {
		return managerProbeOutcome{id: id}
	}
	if conn.healthDeepUnsupported.Load() {
		return managerProbeOutcome{id: id, connected: true, unsupported: true}
	}
	mctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	rep, err := buswire.Call(mctx, conn, assistantwire.HealthDeepMethod, buswire.None{})
	if err != nil {
		unsupported := buswire.IsUnknownMethodErr(err)
		if unsupported {
			conn.healthDeepUnsupported.Store(true)
		}
		return managerProbeOutcome{id: id, connected: true, unsupported: unsupported, err: err}
	}
	return managerProbeOutcome{id: id, connected: true, report: rep}
}

func (h *Hub) probeAllManagers(ctx context.Context) ([]managerProbeOutcome, map[string]bool) {
	roster := h.busRoster()
	connected := make(map[string]bool, len(roster))
	ids := make([]string, 0, len(roster)+1)
	for _, p := range roster {
		if p.Role == bus.RoleManager && (h.healthMon.probeManagerByID != nil || h.busConnOf(p.ID) != nil) {
			connected[p.ID] = true
			ids = append(ids, p.ID)
		}
	}
	if h.healthMon.probeManager != nil && h.healthMon.probeManagerByID == nil && !connected[assistantwire.AssistantID] {
		ids = append(ids, assistantwire.AssistantID)
		slices.Sort(ids)
	}
	if len(ids) == 0 {
		return nil, connected
	}
	outcomes := make([]managerProbeOutcome, len(ids))
	if len(ids) == 1 {
		outcomes[0] = h.probeOneManager(ctx, ids[0])
		return outcomes, connected
	}
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() { outcomes[i] = h.probeOneManager(ctx, id) })
	}
	wg.Wait()
	return outcomes, connected
}

func (h *Hub) probeDeepHealth(ctx context.Context, advanceCircuit bool) (healthDeepResponse, bool, error) {
	now := time.Now().UTC()
	hubSec := h.probeHubDB(ctx)
	outcomes, connected := h.probeAllManagers(ctx)
	if advanceCircuit {
		h.healthMon.registry.PruneExcept(assistantwire.AssistantID, connected)
	}
	resp := healthDeepResponse{
		Ready:                       hubSec.DBReachable,
		Hub:                         hubSec,
		AgedIdleInTx:                hubSec.AgedIdleInTx,
		DBPoolReentrantAcquireTotal: hubSec.DBPoolReentrantAcquireTotal,
		DBLockWaiting:               hubSec.DBLockWaiting,
		DBLockNotAvailableTotal:     hubSec.DBLockNotAvailableTotal,
		Timestamp:                   now,
		readyStage:                  "healthy",
	}
	if len(outcomes) > 0 {
		resp.Managers = make(map[string]managerDeepSection, len(outcomes))
	}
	if !hubSec.DBReachable {
		resp.Reason, resp.readyStage = "postgres_unreachable", "postgres_unreachable"
	}
	var assistantState hubhealth.State
	var sawAssistant bool
	mgrBreakers := map[string][]assistantwire.BreakerSnapshot{}
	for _, o := range outcomes {
		if o.id != assistantwire.AssistantID && !o.connected {
			continue
		}
		probeFailed := o.err != nil && !errors.Is(o.err, context.Canceled) && !errors.Is(o.err, errBusOffline)
		st := hubhealth.EvaluateProbe(h.managerCircuit(o.id), now, hubSec.DBReachable, o.connected, o.unsupported, probeFailed, o.report, advanceCircuit)
		sec := managerDeepSection{Connected: o.connected, Unsupported: o.unsupported, Circuit: st, LastStackDumpFailure: st.LastDumpFailure()}
		if o.connected && o.err != nil {
			sec.ProbeFailure = o.err.Error()
		} else if o.connected && !o.unsupported {
			repCopy := o.report
			sec.Report = &repCopy
			resp.AgedIdleInTx += o.report.AgedIdleInTx
			resp.DBPoolReentrantAcquireTotal += o.report.DBPoolReentrantAcquireTotal
			resp.DBLockWaiting += o.report.DBLockWaiting
			resp.DBLockNotAvailableTotal += o.report.DBLockNotAvailableTotal
			resp.ExtensionLeaseRenewAgeSeconds = max(resp.ExtensionLeaseRenewAgeSeconds, o.report.ExtensionLeaseRenewAgeSeconds)
			if len(o.report.Breakers) > 0 {
				mgrBreakers[o.id] = o.report.Breakers
			}
		}
		resp.Managers[o.id] = sec
		if o.id == assistantwire.AssistantID {
			sawAssistant, assistantState, resp.Manager = true, st, sec.Report
			if o.connected && o.err != nil {
				resp.ManagerError = o.err.Error()
			}
			if st.LastDumpFailure() != "" {
				resp.LastStackDumpFailure = st.LastDumpFailure()
			}
		} else if resp.LastStackDumpFailure == "" {
			resp.LastStackDumpFailure = st.LastDumpFailure()
		}
		if !o.unsupported {
			resp.readyStage = hubhealth.WorstStage(resp.readyStage, st.Stage())
		}
		if !o.unsupported && !st.Ready() {
			resp.Ready = false
			if resp.Reason == "" {
				if o.id == assistantwire.AssistantID {
					resp.Reason = st.Reason()
				} else {
					resp.Reason = o.id + ":" + st.Reason()
				}
			}
		}
	}
	if !sawAssistant {
		assistantState = hubhealth.EvaluateProbe(h.managerCircuit(assistantwire.AssistantID), now, hubSec.DBReachable, false, false, false, assistantwire.HealthDeepReport{}, advanceCircuit)
		resp.readyStage = hubhealth.WorstStage(resp.readyStage, assistantState.Stage())
		if resp.LastStackDumpFailure == "" {
			resp.LastStackDumpFailure = assistantState.LastDumpFailure()
		}
		if !assistantState.Ready() {
			resp.Ready = false
			if resp.Reason == "" {
				resp.Reason = assistantState.Reason()
			}
		}
	}
	reason := lockhealth.HubReason(hubSec.DBLockWaiting, hubSec.DBLockWaitRows)
	if lockState := h.healthMon.registry.EvaluateHubLocks(now, hubSec.DBReachable, advanceCircuit, reason); !lockState.Ready() {
		resp.Ready = false
		resp.readyStage = hubhealth.WorstStage(resp.readyStage, lockState.Stage())
		if resp.Reason == "" {
			resp.Reason = lockState.Reason()
		}
	}
	resp.Circuit = assistantState
	resp.Breakers = hubhealth.CollectDeepBreakers(&h.healthMon.registry, h.healthMon.circuit, hubSec.DBReachable, h.bus.storeDown.Load(), mgrBreakers, now)
	resp.BusCounters = hubhealth.BusCountersSummary(&h.bus.counters)
	return resp, resp.Ready, nil
}

// ready answers GET /api/v1/ready with 200 when Hub PG and monitored managers are ready,
// or 503 when PG is unreachable or any supported manager's hysteresis readiness threshold has tripped (#18578).
// GET /api/v1/health stays pure in-memory 200 for the self-update watchdog.
func (h *Hub) ready(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	resp, ok, _ := h.probeDeepHealth(r.Context(), false)
	hubhealth.WriteReadyResponse(w, ok, h.sourceOf(r) != sourcePublic, resp.Reason, resp.readyStage, resp.Hub.DBReachable, resp.AgedIdleInTx, resp.DBPoolReentrantAcquireTotal, resp.ExtensionLeaseRenewAgeSeconds)
}

// healthz answers GET /healthz with GET /api/v1/ready's answer, plus 503 center_unreachable on a disconnected member (#28863).
func (h *Hub) healthz(w http.ResponseWriter, r *http.Request) {
	if h.isMember() {
		if l := h.nextLink(h.centerID()); l == nil || l.Proxy == nil { // as forwardToCenter finds no way there
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"ready": false, "reason": "center_unreachable"})
			return
		}
	}
	h.ready(w, r)
}

// healthDeep answers GET /api/v1/health/deep with full three-pool (:fg/:bg/:ctl), aged_idle_in_tx,
// db_pool_reentrant_acquire_total, extension_lease_renew_age_seconds, and per-manager circuit diagnostics.
func (h *Hub) healthDeep(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.sourceOf(r) == sourcePublic {
		h.securityError(w, r, http.StatusForbidden, "forbidden", 0)
		return
	}
	resp, ok, _ := h.probeDeepHealth(r.Context(), false)
	status := http.StatusOK
	if !ok {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}
