package runtimeextras

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func liveBucket() proto.UsageBucket {
	return proto.UsageBucket{Minute: 1_700_000_000, Model: "toy-model", Launcher: "toy-launcher",
		Agent: "toy", Output: 12, Requests: 1}
}

func drainLive(u *UsageReports) []liveObservation {
	var got []liveObservation
	u.DrainLive(func(atNanos int64, model, launcher, session string, output int64) {
		got = append(got, liveObservation{atNanos: atNanos, model: model, launcher: launcher, session: session, output: output})
	})
	return got
}

// TestUsageLiveObservationDedup proves only an accepted, non-duplicate request
// reaches the live buffer once; a retried request id is not buffered again.
func TestUsageLiveObservationDedup(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	at := now.Add(-2 * time.Second)
	var u UsageReports
	b := liveBucket()
	u.Record(1, "s1", "req-1", now, at, b)
	u.Record(1, "s1", "req-1", now, at, b) // exact retry: dropped
	u.Record(1, "s2", "req-1", now, at, b) // same id, other session: distinct key
	u.Record(1, "s1", "req-2", now, at, b)

	got := drainLive(&u)
	if len(got) != 3 {
		t.Fatalf("live observations = %d, want 3 (dedup retry): %+v", len(got), got)
	}
	if got[0].session != "s1" || got[0].atNanos != at.UnixNano() || got[0].output != 12 ||
		got[0].model != "toy-model" || got[0].launcher != "toy-launcher" {
		t.Fatalf("first observation mismatch: %+v", got[0])
	}
	if got[1].session != "s2" || got[2].session != "s1" {
		t.Fatalf("session attribution wrong: %+v", got)
	}
	// The drain clears the buffer; a second drain is empty.
	if again := drainLive(&u); len(again) != 0 {
		t.Fatalf("second drain returned %d observations", len(again))
	}
}

// TestUsageLiveObservationRequestIDsScopedToConnection matches the ledger: the
// same request id on a different runtime connection (serial) is a new report.
func TestUsageLiveObservationRequestIDsScopedToConnection(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var u UsageReports
	b := liveBucket()
	u.Record(1, "s1", "same", now, now, b)
	u.Record(2, "s1", "same", now, now, b)

	got := drainLive(&u)
	if len(got) != 2 {
		t.Fatalf("cross-connection request id must be buffered per serial: got %d", len(got))
	}
}

// TestUsageLiveBufferBounded drops the oldest observations once the cap is
// reached, so a drain that never runs cannot grow memory without bound.
func TestUsageLiveBufferBounded(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var u UsageReports
	for i := 0; i < runtimeLiveMax+50; i++ {
		b := liveBucket()
		b.Output = int64(i + 1)
		u.Record(1, "s", "req-"+strconv.Itoa(i), now, now, b)
	}
	got := drainLive(&u)
	if len(got) != runtimeLiveMax {
		t.Fatalf("buffer length = %d, want cap %d", len(got), runtimeLiveMax)
	}
	// The oldest 50 (output 1..50) were dropped; retention keeps output 51..max+50.
	if got[0].output != 51 || got[len(got)-1].output != int64(runtimeLiveMax+50) {
		t.Fatalf("oldest-drop ordering wrong: first=%d last=%d", got[0].output, got[len(got)-1].output)
	}
	if u.live != nil {
		t.Fatal("drain must release the buffer slice")
	}
}

// TestUsageLiveDrainConcurrent races Record against DrainLive under -race.
func TestUsageLiveDrainConcurrent(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var u UsageReports
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				b := liveBucket()
				u.Record(g, "s", "req-"+strconv.Itoa(i), now, now, b)
				if i%7 == 0 {
					_ = drainLive(&u)
				}
			}
		}(g)
	}
	wg.Wait()
	_ = drainLive(&u)
}
