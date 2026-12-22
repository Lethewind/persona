package dbpools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/db"
)

func TestWriterLeaseDiag(t *testing.T) {
	const ms = time.Millisecond
	for _, tc := range []struct {
		name   string
		timing *db.WriterLeaseTiming
		err    error
		want   string
	}{
		{
			name: "wrapped acquire failure",
			err: fmt.Errorf("renew: %w", &db.WriterLeaseError{
				Phase: db.WriterLeasePhasePoolAcquire, PoolRole: db.PoolControl, AcquireDur: 35 * ms, Err: db.ErrPoolSaturated,
			}),
			want: "phase=pool_acquire pool=ctl acquire=35ms sql_exec=0s total=40ms",
		},
		{
			name:   "typed SQL failure takes precedence over timing",
			timing: &db.WriterLeaseTiming{PoolRole: db.PoolControl, AcquireDur: 35 * ms},
			err: &db.WriterLeaseError{
				Phase: db.WriterLeasePhaseSQLExec, PoolRole: db.PoolForeground, AcquireDur: 2 * ms, ExecDur: 30 * ms, Err: db.ErrWriterLeaseLost,
			},
			want: "phase=sql_exec pool=fg acquire=2ms sql_exec=30ms total=40ms",
		},
		{
			name: "slower acquire on primary", timing: &db.WriterLeaseTiming{AcquireDur: 33 * ms, ExecDur: 2 * ms},
			want: "phase=pool_acquire pool=primary acquire=33ms sql_exec=2ms total=40ms",
		},
		{
			name: "slower SQL on control pool", timing: &db.WriterLeaseTiming{PoolRole: db.PoolControl, AcquireDur: 2 * ms, ExecDur: 33 * ms},
			want: "phase=sql_exec pool=ctl acquire=2ms sql_exec=33ms total=40ms",
		},
		{name: "plain saturation", err: db.ErrPoolSaturated, want: "phase=pool_acquire total=40ms"},
		{name: "no timing", err: errors.New("store unavailable"), want: "phase=unknown total=40ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WriterLeaseDiag(tc.timing, tc.err, 40*ms); got != tc.want {
				t.Fatalf("diagnostic = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWriterLeaseSlowThreshold(t *testing.T) {
	for _, tc := range []struct{ ttl, want time.Duration }{
		{50 * time.Millisecond, 25 * time.Millisecond},
		{600 * time.Millisecond, 100 * time.Millisecond},
		{15 * time.Second, time.Second},
	} {
		if got := WriterLeaseSlowThreshold(tc.ttl); got != tc.want {
			t.Errorf("slow threshold for TTL %s = %s, want %s", tc.ttl, got, tc.want)
		}
	}
}

func TestWriterLeaseAcquireLogsRetryAndSlowSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		lease := &db.ManagerWriterLease{Epoch: 1}
		var logs []string
		var calls int
		acquire := func(ctx context.Context, _ string, _ time.Duration) (*db.ManagerWriterLease, error) {
			calls++
			if calls == 1 {
				return nil, &db.WriterLeaseError{Phase: db.WriterLeasePhasePoolAcquire, PoolRole: db.PoolControl, Err: db.ErrPoolSaturated}
			}
			timing := db.WriterLeaseTimingFromContext(ctx)
			if timing == nil {
				t.Fatal("acquire context has no timing recorder")
			}
			<-time.After(30 * time.Millisecond)
			*timing = db.WriterLeaseTiming{PoolRole: db.PoolControl, ExecDur: 30 * time.Millisecond}
			return lease, nil
		}
		got, err := AcquireWriterLease(db.Control(ctx), acquire, "manager", 150*time.Millisecond, time.Millisecond, func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		})
		if err != nil || got != lease || calls != 2 {
			t.Fatalf("acquire = (%+v, %v) after %d calls", got, err, calls)
		}
		if len(logs) != 2 || !strings.Contains(logs[0], "retrying, phase=pool_acquire pool=ctl") ||
			!strings.Contains(logs[1], "acquire slow (epoch 1, phase=sql_exec pool=ctl") {
			t.Fatalf("unexpected acquire diagnostics: %v", logs)
		}
	})
}

// leaseTTL is a writer lease TTL short enough for a test to watch it lapse.
const leaseTTL = 300 * time.Millisecond

// twoManagerStores opens two pools on one migrated database, as two manager processes on the same store have them.
func twoManagerStores(t *testing.T) (*db.DB, *db.DB) {
	t.Helper()
	url := pooltest.Migrated(t, db.ManagerSet, false)
	open := func() *db.DB {
		store, err := db.Open(t.Context(), url, db.ManagerSet)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		t.Cleanup(store.Close)
		return store
	}
	return open(), open()
}

// takeLease waits for store's writer lease as a starting manager does, and binds it to the store's writes.
func takeLease(ctx context.Context, store *db.DB, holder string) (*db.ManagerWriterLease, error) {
	lease, err := AcquireWriterLease(ctx, store.AcquireManagerWriterLease, holder, leaseTTL, 10*time.Millisecond, nil)
	if err == nil {
		store.SetWriterLease(lease)
	}
	return lease, err
}

// A manager whose run ended still drains, stops its machine connections and releases its writer lease last. Until
// that release the next manager must not get the lease by its expiry, however long past the TTL the stop takes.
func TestRenewWriterLeaseHoldsTheLeaseWhileTheManagerStops(t *testing.T) {
	stopping, next := twoManagerStores(t)
	lease, err := takeLease(t.Context(), stopping, "stopping")
	if err != nil {
		t.Fatal(err)
	}
	run, end := context.WithCancel(t.Context())
	stop, _ := RenewWriterLease(run, stopping.RenewManagerWriterLease, stopping.ReclaimManagerWriterLease, lease, leaseTTL, end, t.Logf)
	end() // SIGTERM: the run is over, the stop has begun

	wait, cancel := context.WithTimeout(t.Context(), 6*leaseTTL)
	took, err := takeLease(wait, next, "next")
	cancel()
	if took != nil {
		t.Fatalf("the next manager took the writer lease (epoch %d) %s into the stop of a manager that has not released it", took.Epoch, 6*leaseTTL)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for the lease: %v", err)
	}
	if err := stopping.PutSetting(t.Context(), "assistant.lease_probe", true); err != nil {
		t.Fatalf("the stopping manager's fenced write after %s: %v", 6*leaseTTL, err)
	}

	stop()
	if err := stopping.ReleaseManagerWriterLease(t.Context(), lease); err != nil {
		t.Fatal(err)
	}
	stopping.SetWriterLease(nil)
	wait, cancel = context.WithTimeout(t.Context(), 10*leaseTTL)
	defer cancel()
	if took, err = takeLease(wait, next, "next"); err != nil || took.Epoch != lease.Epoch+1 {
		t.Fatalf("after the release the next manager gets epoch %d: lease %+v, err %v", lease.Epoch+1, took, err)
	}
}

// A stop that hangs past the hold lets the lease lapse, so a successor still starts; the stuck manager's writes are
// then refused.
func TestRenewWriterLeaseHoldEndsForAStopThatHangs(t *testing.T) {
	stopping, next := twoManagerStores(t)
	lease, err := takeLease(t.Context(), stopping, "stopping")
	if err != nil {
		t.Fatal(err)
	}
	run, end := context.WithCancel(t.Context())
	stop, _ := renewWriterLease(run, stopping.RenewManagerWriterLease, stopping.ReclaimManagerWriterLease, lease, leaseTTL, 2*leaseTTL, end, t.Logf)
	defer stop()
	end()

	wait, cancel := context.WithTimeout(t.Context(), 20*leaseTTL)
	defer cancel()
	took, err := takeLease(wait, next, "next")
	if err != nil || took.Epoch != lease.Epoch+1 {
		t.Fatalf("a successor of a stop that hangs gets epoch %d once the hold ended: lease %+v, err %v", lease.Epoch+1, took, err)
	}
	if err := stopping.PutSetting(t.Context(), "assistant.lease_probe", true); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("the stuck manager's write after its lease lapsed: %v, want %v", err, db.ErrWriterLeaseLost)
	}
}

// ReleaseWriterLease marks the lease released in Postgres without clearing the pool's bound lease, so any stray write
// that runs between ReleaseWriterLease and database.Close fails closed with db.ErrWriterLeaseLost instead of clobbering
// the successor manager.
func TestReleaseWriterLeaseKeepsBoundLeaseFailClosedUntilClose(t *testing.T) {
	stopping, next := twoManagerStores(t)
	l1, err := takeLease(t.Context(), stopping, "stopping")
	if err != nil {
		t.Fatal(err)
	}
	ReleaseWriterLease(stopping, l1, time.Second, t.Logf)
	l2, err := takeLease(t.Context(), next, "next")
	if err != nil || l2.Epoch != l1.Epoch+1 {
		t.Fatalf("successor acquire after release: lease=%+v err=%v", l2, err)
	}
	if err := next.PutSetting(t.Context(), "assistant.release_fence_probe", "successor"); err != nil {
		t.Fatalf("successor PutSetting: %v", err)
	}
	if err := stopping.PutSetting(t.Context(), "assistant.release_fence_probe", "stale"); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("stray post-release write on old pool: err=%v, want %v", err, db.ErrWriterLeaseLost)
	}
	var got string
	if ok, err := next.Setting(t.Context(), "assistant.release_fence_probe", &got); err != nil || !ok || got != "successor" {
		t.Fatalf("successor value after stray post-release write: ok=%v err=%v got=%q", ok, err, got)
	}
	if stopping.WriterLease() == nil {
		t.Fatal("ReleaseWriterLease cleared store.WriterLease before database.Close")
	}
}
