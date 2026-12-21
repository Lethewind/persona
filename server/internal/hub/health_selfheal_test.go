package hub

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/netshape"
	"github.com/nwverse/persona/server/internal/rpc"
)

func testManagerReport(sat bool) assistantwire.HealthDeepReport {
	fg := assistantwire.PoolStatView{Role: "fg", MaxConns: 12, Total: 4, Acquired: 1, Idle: 3}
	rep := assistantwire.HealthDeepReport{OK: !sat, DBReachable: true, ExtensionLeaseRenewAgeSeconds: 45, Timestamp: time.Now().UTC(), Pools: []assistantwire.PoolStatView{fg, {Role: "bg", MaxConns: 6, Total: 2, Idle: 2}, {Role: "ctl", MaxConns: 2, Total: 1, Idle: 1}}}
	if sat {
		rep.Pools[0] = assistantwire.PoolStatView{Role: "fg", MaxConns: 12, Total: 12, Acquired: 12, Waiting: 5, Saturated: true}
		rep.AgedIdleInTx, rep.DBPoolReentrantAcquireTotal, rep.DBLockWaiting, rep.DBLockNotAvailableTotal, rep.ExtensionLeaseRenewAgeSeconds = 2, 1, 1, 2, 120.5
	}
	return rep
}

func TestHealthEndpointsMultiManagerAndRemoteDumpAttribution(t *testing.T) {
	requireThat(t, !selfHealAutoRestartEnabled(), "expected %s default off", EnvSelfHealAutoRestart)
	h := newTestHub(t)
	h.bus.idents = &memIdents{}
	srv := serveTestBusHub(t, h)
	h.healthMon.probeHubPG = func(context.Context) (bool, string) { return true, "" }
	var asstDumps, extDumps, carrierProbes atomic.Int32
	for _, id := range []string{assistantwire.AssistantID, "m-ext", "m-carrier", "m-legacy"} {
		mgrID := id
		connectGuardManager(t, h, srv.URL, mgrID, func(m string, _ json.RawMessage) (any, error) {
			switch {
			case m == assistantwire.MethodHealthDeep && mgrID == "m-carrier":
				carrierProbes.Add(1)
				return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: m}
			case m == assistantwire.MethodHealthDeep:
				return testManagerReport(mgrID != assistantwire.AssistantID), nil
			case m == assistantwire.MethodDebugGoroutineDump && mgrID == "m-ext":
				extDumps.Add(1)
				return assistantwire.GoroutineDumpResult{Stack: "goroutine 77:\nexternalManagerUniqueMarker()\n", Goroutines: 77, CapturedAt: time.Now().UTC()}, nil
			case m == assistantwire.MethodDebugGoroutineDump && mgrID == "m-legacy":
				return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: m}
			case m == assistantwire.MethodDebugGoroutineDump && mgrID == assistantwire.AssistantID:
				asstDumps.Add(1)
				return assistantwire.GoroutineDumpResult{Stack: "WRONG_ASSISTANT_STACK", Goroutines: 1, CapturedAt: time.Now().UTC()}, nil
			}
			return map[string]any{}, nil
		})
	}
	resp, ok, err := h.probeDeepHealth(t.Context(), true)
	resp2, ok2, err2 := h.probeDeepHealth(t.Context(), true)
	requireThat(t, err == nil && err2 == nil && ok && ok2 && resp.Managers["m-carrier"].Unsupported && resp.Managers["m-carrier"].Circuit.Ready() && resp2.Managers["m-carrier"].Report == nil && carrierProbes.Load() == 1, "carrier: ok=%t/%t probes=%d", ok, ok2, carrierProbes.Load())
	get := func(addr, path string, fn http.HandlerFunc, want int) []byte {
		req, rec := httptest.NewRequest(http.MethodGet, path, nil), httptest.NewRecorder()
		req.RemoteAddr = addr
		fn(rec, req)
		meshEqual(t, path, rec.Code, want)
		return rec.Body.Bytes()
	}
	t0 := time.Now().UTC()
	eval := func(c *hubhealth.Circuit, d time.Duration) hubhealth.State {
		return c.Evaluate(hubhealth.NewSample(t0.Add(d), true, true, "manager_fg_pool_saturated"))
	}
	extC, legC := h.managerCircuit("m-ext"), h.managerCircuit("m-legacy")
	eval(extC, 0)
	eval(extC, 20*time.Second)
	var readyBody map[string]any
	requireNoError(t, json.Unmarshal(get("127.0.0.1:12345", "/api/v1/ready", h.ready, http.StatusServiceUnavailable), &readyBody))
	requireThat(t, readyBody["stage"] == "not_ready" && readyBody["reason"] == "m-ext:manager_fg_pool_saturated", "ready=%v", readyBody)
	t.Setenv(EnvSelfHealAutoRestart, "1")
	eval(extC, 40*time.Second)
	stExt4 := eval(extC, 65*time.Second)
	eval(legC, 0)
	stLeg3 := eval(legC, 40*time.Second)
	offline := h.requestManagerGoroutineDump("m-missing")
	requireThat(t, extDumps.Load() == 1 && asstDumps.Load() == 0 && strings.Contains(extC.LastStackDump(), "externalManagerUniqueMarker") && stExt4.Restarts() == 0 && stExt4.RestartsSuppressed() > 0 && stLeg3.LastDumpFailure() == "unsupported_legacy_manager" && legC.LastStackDump() == "" && !offline.OK() && offline.FailureReason() == "manager_offline", "dumps: ext=%d asst=%d", extDumps.Load(), asstDumps.Load())
	get("127.0.0.1:12345", "/api/v1/health", h.health, http.StatusOK)
	get("203.0.113.10:12345", "/api/v1/health/deep", h.healthDeep, http.StatusForbidden)
	deepRaw := get("127.0.0.1:12345", "/api/v1/health/deep", h.healthDeep, http.StatusServiceUnavailable)
	var deep healthDeepResponse
	requireNoError(t, json.Unmarshal(deepRaw, &deep))
	requireThat(t, !strings.Contains(string(deepRaw), "externalManagerUniqueMarker") && !deep.Ready && deep.Reason == "m-ext:manager_fg_pool_saturated" && deep.Manager != nil && len(deep.Manager.Pools) == 3 && len(deep.Breakers) >= 2 && deep.LastStackDumpFailure == "unsupported_legacy_manager" && deep.Managers["m-legacy"].LastStackDumpFailure == "unsupported_legacy_manager", "deep=%+v", deep)
	var wg sync.WaitGroup
	wg.Go(func() { _, _, _ = h.probeDeepHealth(t.Context(), true) })
	wg.Go(func() { get("127.0.0.1:12345", "/api/v1/ready", h.ready, http.StatusServiceUnavailable) })
	wg.Go(func() { get("127.0.0.1:12345", "/api/v1/health/deep", h.healthDeep, http.StatusServiceUnavailable) })
	wg.Wait()
	h.busHangUp("m-ext", websocket.StatusNormalClosure, "bye")
	h.busHangUp("m-legacy", websocket.StatusNormalClosure, "bye")
	eventually(t, 2*time.Second, "ext gone", func() bool { return h.busConnOf("m-ext") == nil && h.busConnOf("m-legacy") == nil })
	get("127.0.0.1:12345", "/api/v1/ready", h.ready, http.StatusOK)
	_, _, _ = h.probeDeepHealth(t.Context(), true)
	requireThat(t, h.managerCircuit("m-ext") != extC, "m-ext circuit not pruned")
	h.healthMon.probeHubPG = func(context.Context) (bool, string) { return false, "connection refused" }
	pgResp, pgOK, _ := h.probeDeepHealth(t.Context(), true)
	requireThat(t, !pgOK && pgResp.Reason == "postgres_unreachable" && pgResp.Circuit.Stage() == "postgres_unreachable", "pg=%q", pgResp.Reason)
}

func TestRemoteGoroutineDumpControlLaneAndTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		_, _ = startBusLaneManager(t, h, netshape.Config{}, true, echoService)
		conn := h.busConnOf("lane-manager")
		before := conn.peer.LaneStats().Lanes[rpc.LaneControl].SentFrames
		res := h.requestManagerGoroutineDump("lane-manager")
		p1, p2 := net.Pipe()
		hubPeer, hangPeer := rpc.New("h", p1), rpc.New("m", p2)
		hangPeer.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var wg sync.WaitGroup
		wg.Go(func() { _ = hubPeer.Serve(t.Context(), p1) })
		wg.Go(func() { _ = hangPeer.Serve(t.Context(), p2) })
		h.bus.mu.Lock()
		h.bus.current["m-hang"] = &busConn{ident: db.BusIdentity{ID: "m-hang"}, peer: hubPeer}
		h.bus.mu.Unlock()
		timedOut := h.requestManagerGoroutineDump("m-hang")
		_, _ = p1.Close(), p2.Close()
		wg.Wait()
		requireThat(t, res.OK() && strings.Contains(res.Stack(), "goroutine ") && res.Goroutines() > 0 && conn.peer.LaneStats().Lanes[rpc.LaneControl].SentFrames > before && !timedOut.OK() && timedOut.FailureReason() == "timeout", "dump=%t/%q timeout=%t/%q", res.OK(), res.FailureReason(), timedOut.OK(), timedOut.FailureReason())
	})
}
