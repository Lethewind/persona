package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestExecPoolReservationsRealPostgresRestartAndFence(t *testing.T) {
	requireExecutionPoolsModule(t)
	base := strings.TrimSpace(os.Getenv(dbtest.Env))
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	dsn, dropDB, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(dropDB)

	openDB := func() *db.DB {
		t.Helper()
		d, err := db.Open(ctx, dsn, db.AllSets)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		t.Cleanup(d.Close)
		return d
	}

	d1 := openDB()
	l1, err := d1.AcquireManagerWriterLease(ctx, "mgr-pg-1", 30*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire l1: lease=%+v err=%v", l1, err)
	}
	d1.SetWriterLease(l1)

	seedStore := repositorystore.New(d1)
	if err := seedStore.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":           "machine-a",
		"main":                 "main-sess",
		"orchestration_policy": settings.OrchestrationAutonomous,
	}); err != nil {
		t.Fatal(err)
	}
	if err := seedStore.PutSetting(ctx, models.LaunchersZshrcKey, map[string][]proto.Launcher{
		"machine-a": {{Name: "agy", Agent: "agy"}},
		"machine-b": {{Name: "agy", Agent: "agy"}},
	}); err != nil {
		t.Fatal(err)
	}

	startManager := func(database *db.DB) (*assistant.Service, *rpc.Peer, func()) {
		t.Helper()
		mctx, mcancel := context.WithCancel(ctx)
		peerReady := make(chan *rpc.Peer, 1)
		hub := newPoolScopeHub()
		devs := newPoolScopeDevices(hub)
		wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			conn := bus.NewConn(r.Context(), ws)
			peer := rpc.New("hub", conn)
			peer.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
				switch method {
				case assistantwire.MethodHello:
					select {
					case peerReady <- peer:
					default:
					}
					return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "machine-a"}}, nil
				case assistantwire.MethodDevice:
					var call assistant.DeviceCall
					if err := json.Unmarshal(params, &call); err != nil {
						return nil, err
					}
					return hub.DeviceCall(reqCtx, call)
				default:
					return map[string]any{"ok": true}, nil
				}
			}
			_ = peer.Serve(r.Context(), conn)
		}))
		st := repositorystore.New(database)
		bh := assistant.NewBusHub(assistant.BusOptions{
			ID: "assistant", Hub: wsSrv.URL, Token: "test-token", Devices: devs, Logf: func(string, ...any) {},
		})
		svc := assistant.New(assistant.Options{
			ID: "assistant", Hub: bh, Devices: devs, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {},
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = bh.Serve(mctx, svc)
		}()
		var peer *rpc.Peer
		select {
		case peer = <-peerReady:
		case <-mctx.Done():
			t.Fatal("timed out waiting for BusHub peer")
		}
		// Wait until BusHub finishes hello and answers execution.pool_resolve.
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		ready := false
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			var res proto.ExecutionPoolResolveResult
			err := peer.Call(mctx, assistantwire.MethodExecutionPoolResolve, assistantwire.ExecutionPoolResolveParams{
				Request: proto.ExecutionPoolResolveRequest{Pool: "nonexistent"}, Lang: "en",
			}, &res)
			if err != nil && strings.Contains(strings.ToLower(err.Error()), "no such") {
				ready = true
				break
			}
			select {
			case <-ticker.C:
			case <-mctx.Done():
				t.Fatal("context cancelled waiting for execution.pool_resolve readiness")
			}
		}
		if !ready {
			t.Fatal("timed out waiting for BusHub readiness")
		}
		stop := func() {
			mcancel()
			<-done
			wsSrv.Close()
		}
		return svc, peer, stop
	}

	// 1) Manager 1 saves a cap-1 pool and reserves its sole slot (persisted to execution_pool_reservations via *db.DB).
	svc1, peer1, stop1 := startManager(d1)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/execution/pools/pg-cap1", strings.NewReader(`{
		"name": "PG Cap 1",
		"kind": "node",
		"member_mode": "explicit",
		"machines": ["machine-b"],
		"spec": {"runtime": "agy", "channel": "native:agy"},
		"launcher": "agy",
		"max_concurrent_tasks": 1
	}`))
	rec := httptest.NewRecorder()
	svc1.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT pool status=%d body=%s", rec.Code, rec.Body.String())
	}

	var res1 assistantwire.ExecutionPoolReserveResult
	if err := peer1.Call(ctx, assistantwire.MethodExecutionPoolReserve, assistantwire.ExecutionPoolResolveParams{
		Request: proto.ExecutionPoolResolveRequest{Pool: "pg-cap1"}, Lang: "en",
	}, &res1); err != nil {
		t.Fatalf("mgr1 reserve: %v", err)
	}
	if res1.Result.Saturated || res1.ReservationID == "" {
		t.Fatalf("mgr1 reserve = %+v, want granted reservation", res1)
	}

	// Verify DB row holds holder & writer_epoch from Manager 1's active lease.
	rows, err := d1.ListActiveExecutionPoolReservations(ctx)
	if err != nil || len(rows) != 1 || rows[0].ReservationKey != string(res1.ReservationID) || rows[0].Holder != "mgr-pg-1" || rows[0].WriterEpoch != l1.Epoch {
		t.Fatalf("persisted rows = (%+v, %v), want res=%q holder=mgr-pg-1 epoch=%d", rows, err, res1.ReservationID, l1.Epoch)
	}
	stop1()

	// Seed an expired row directly to prove Manager 2's lazy restore is strictly read-only (W5-1 Hook #9).
	if err := d1.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO execution_pool_reservations
			(reservation_id, pool_id, group_name, holder, writer_epoch, created_at, expires_at)
			VALUES ('res-expired-check', 'pg-cap1', 'pool:pg-cap1', 'mgr-old', 1, clock_timestamp() - interval '10 minutes', clock_timestamp() - interval '1 second')`)
		return err
	}); err != nil {
		t.Fatalf("seed expired row: %v", err)
	}

	// 2) Manager 2 starts fresh (empty in-memory admissionBook) on the same Postgres DB.
	d2 := openDB()
	l2, err := d2.TakeoverManagerWriterLease(ctx, "mgr-pg-2", 30*time.Second)
	if err != nil || l2 == nil {
		t.Fatalf("takeover l2: %+v %v", l2, err)
	}
	d2.SetWriterLease(l2)
	_, peer2, stop2 := startManager(d2)
	defer stop2()

	// Resolve triggers read-only ensureReservationsRestored: sees ActiveTasks=1, Saturated=true, zero DELETEs.
	var resolved proto.ExecutionPoolResolveResult
	if err := peer2.Call(ctx, assistantwire.MethodExecutionPoolResolve, assistantwire.ExecutionPoolResolveParams{
		Request: proto.ExecutionPoolResolveRequest{Pool: "pg-cap1"}, Lang: "en",
	}, &resolved); err != nil {
		t.Fatalf("mgr2 resolve: %v", err)
	}
	if resolved.ActiveTasks != 1 || !resolved.Saturated {
		t.Fatalf("mgr2 resolve = %+v, want ActiveTasks=1 Saturated=true", resolved)
	}
	var totalAfterRestore int
	if err := d2.QueryRow(ctx, `SELECT count(*) FROM execution_pool_reservations`).Scan(&totalAfterRestore); err != nil {
		t.Fatalf("count rows after restore: %v", err)
	}
	if totalAfterRestore != 2 {
		t.Fatalf("read-only restore modified rows: total=%d, want 2 (1 active + 1 expired)", totalAfterRestore)
	}

	// Manager 2 reserve refuses overselling.
	var oversell assistantwire.ExecutionPoolReserveResult
	if err := peer2.Call(ctx, assistantwire.MethodExecutionPoolReserve, assistantwire.ExecutionPoolResolveParams{
		Request: proto.ExecutionPoolResolveRequest{Pool: "pg-cap1"}, Lang: "en",
	}, &oversell); err != nil {
		t.Fatalf("mgr2 reserve saturated check: %v", err)
	}
	if !oversell.Result.Saturated || oversell.ReservationID != "" {
		t.Fatalf("mgr2 oversold after restart: %+v", oversell)
	}

	// Late pool_release for Manager 1's reservation frees Manager 2's restored claim and deletes the PG row.
	var relOut assistantwire.ExecutionPoolReleaseResult
	if err := peer2.Call(ctx, assistantwire.MethodExecutionPoolRelease, assistantwire.ExecutionPoolReleaseParams{
		ReservationID: res1.ReservationID,
	}, &relOut); err != nil || !relOut.Released {
		t.Fatalf("mgr2 late release = (%+v, %v), want Released=true", relOut, err)
	}
	if active, err := d2.ListActiveExecutionPoolReservations(ctx); err != nil || len(active) != 0 {
		t.Fatalf("active after late release = (%+v, %v), want empty", active, err)
	}

	// 3) Stale lease under WriterFenceModeEnforce rejects reserve and rolls back in-memory groupClaims.
	d3 := openDB()
	if _, err := d3.TakeoverManagerWriterLease(ctx, "mgr-pg-3", 30*time.Second); err != nil {
		t.Fatalf("takeover l3: %v", err)
	}
	d2.SetWriterFenceMode(db.WriterFenceModeEnforce)
	var fencedRes assistantwire.ExecutionPoolReserveResult
	if err := peer2.Call(ctx, assistantwire.MethodExecutionPoolReserve, assistantwire.ExecutionPoolResolveParams{
		Request: proto.ExecutionPoolResolveRequest{Pool: "pg-cap1"}, Lang: "en",
	}, &fencedRes); err == nil {
		t.Fatalf("stale enforce reserve unexpectedly succeeded: %+v", fencedRes)
	}
	var afterRollback proto.ExecutionPoolResolveResult
	if err := peer2.Call(ctx, assistantwire.MethodExecutionPoolResolve, assistantwire.ExecutionPoolResolveParams{
		Request: proto.ExecutionPoolResolveRequest{Pool: "pg-cap1"}, Lang: "en",
	}, &afterRollback); err != nil {
		t.Fatalf("resolve after rollback: %v", err)
	}
	if afterRollback.ActiveTasks != 0 || afterRollback.Saturated {
		t.Fatalf("in-memory claim leaked after persist failure rollback: %+v", afterRollback)
	}
}
