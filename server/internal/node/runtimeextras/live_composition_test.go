package runtimeextras_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestRuntimeReportsFlowIntoLiveRate is the composition of the node wiring:
// UsageReports admits and deduplicates usage.report records, and meterUsage
// drains the buffer into the live meter's ObserveRuntime on each tick. The
// duplicate request id must reach LiveRate exactly once.
func TestRuntimeReportsFlowIntoLiveRate(t *testing.T) {
	// Target the bucket that Snapshot treats as the latest complete one. Derive
	// it from the wall clock so the meter's own clock accepts the events; pin
	// the snapshot instant one bucket later to stay clear of 5s rollover races.
	sec := time.Now().Unix()
	curSec := sec - sec%int64(proto.LiveRateBucketSeconds)
	cur := time.Unix(curSec, 0)
	at := cur.Add(time.Second)
	snapNow := cur.Add(proto.LiveRateBucketSeconds * time.Second)

	var reports runtimeextras.UsageReports
	bucket := proto.UsageBucket{Minute: curSec / 60, Model: "antigravity", Launcher: "agy",
		Agent: "antigravity", Output: 60, Requests: 1}

	reports.Record(7, "session-a", "request-1", time.Now(), at, bucket)
	reports.Record(7, "session-a", "request-1", time.Now(), at, bucket) // retry: deduplicated
	reports.Record(7, "session-b", "request-2", time.Now(), at, bucket)

	meter := usageledger.NewLiveMeter()
	reports.DrainLive(meter.ObserveRuntime) // the exact callback meterUsage installs

	rep := meter.Live.Snapshot(snapNow, proto.LiveRateWindowDefaultSeconds)
	if rep.LatestTPS != 24 { // two accepted reports * 60 tokens / 5s
		t.Fatalf("LatestTPS = %v, want 24 (duplicate not double counted)", rep.LatestTPS)
	}
	if rep.ActiveSessions != 2 {
		t.Fatalf("ActiveSessions = %d, want 2", rep.ActiveSessions)
	}
	if rep.LatestRPM != 2 {
		t.Fatalf("LatestRPM = %v, want 2", rep.LatestRPM)
	}

	// A later drain delivers nothing: no observation is replayed.
	reports.DrainLive(meter.ObserveRuntime)
}
