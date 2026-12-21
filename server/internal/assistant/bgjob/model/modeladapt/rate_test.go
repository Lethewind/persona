package modeladapt

import (
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

func rateJob(now time.Time) w.Job {
	return w.Job{
		ID: "job-a", UpdatedAt: now, ObservedState: w.StateRunning, AlertState: "healthy",
		StepTimeoutSec: 900, MaxRestSec: 86400, PollIntervalSec: 60,
	}
}

func TestThroughputDegradationOpensAndKeepsOneStalledEpisode(t *testing.T) {
	now := time.Date(2030, 2, 3, 9, 0, 0, 0, time.UTC)
	j := rateJob(now)
	opened := ObserveWithRate(j, w.JobSnapshot{State: w.StateRunning, Cursor: "c1"}, true, false, false)
	if opened.AlertState != "stalled" || opened.ReasonCode != "throughput_degraded" ||
		opened.LatestReasonCode != "throughput_degraded" || opened.IncidentSeq != 1 || opened.IncidentOpenedAt == nil {
		t.Fatalf("throughput incident did not open: %+v", opened)
	}
	seq, key, started := opened.IncidentSeq, opened.IncidentKey, *opened.IncidentOpenedAt

	opened.UpdatedAt = now.Add(time.Minute)
	ongoing := ObserveWithRate(opened, w.JobSnapshot{State: w.StateRunning, Cursor: "c2"}, true, false, false)
	if ongoing.AlertState != "stalled" || ongoing.ReasonCode != "throughput_degraded" ||
		ongoing.LatestReasonCode != "throughput_degraded" || ongoing.IncidentSeq != seq ||
		ongoing.IncidentKey != key || ongoing.IncidentOpenedAt == nil || !ongoing.IncidentOpenedAt.Equal(started) {
		t.Fatalf("ongoing degradation changed the episode: %+v", ongoing)
	}

	ongoing.UpdatedAt = now.Add(2 * time.Minute)
	held := ObserveWithRate(ongoing, w.JobSnapshot{State: w.StateRunning, Cursor: "c3"}, false, true, false)
	if held.AlertState != "stalled" || held.IncidentSeq != seq || held.LatestReasonCode != "throughput_degraded" {
		t.Fatalf("insufficient post-restart evidence cleared the episode: %+v", held)
	}

	held.UpdatedAt = now.Add(3 * time.Minute)
	recovered := ObserveWithRate(held, w.JobSnapshot{State: w.StateRunning, Cursor: "c4"}, false, false, true)
	if recovered.AlertState != "healthy" || recovered.IncidentOpenedAt != nil || recovered.IncidentSeq != seq ||
		recovered.LatestReasonCode != "" {
		t.Fatalf("healthy throughput did not recover cleanly: %+v", recovered)
	}
}
