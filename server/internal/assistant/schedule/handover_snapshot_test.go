package schedule

import (
	"sync"
	"testing"
	"time"
)

func TestScheduleHandoverSnapshotRoundTripAndPruning(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	src := &Component{}
	src.sched.now = func() time.Time { return now }
	src.sched.held = map[string]time.Time{
		"live-hold":    now.Add(10 * time.Minute),
		"expired-hold": now.Add(-time.Minute),
	}
	src.sched.deletedBy = map[string]taskDeletion{
		"recent-del": {session: "conv-1", at: now.Add(-time.Hour)},
		"stale-del":  {session: "conv-old", at: now.Add(-48 * time.Hour)},
	}
	src.sched.Clean = map[string]string{"conv-1": "task-1"}
	src.sched.WaitTold = map[string]string{"task-2": "wait-key-2"}
	src.sched.EndedRounds = map[string]time.Time{
		RoundKey("m1", "s1"): now.Add(-5 * time.Minute),
		RoundKey("m2", "s2"): now.Add(-48 * time.Hour),
	}
	src.sched.rounds = map[string][]schedRound{
		RoundKey("m1", "s1"): {
			{Task: "t-live", runID: "r1", at: now.Add(-10 * time.Minute), basis: "cron", label: "Daily", briefing: true},
			{Task: "t-stale", runID: "r2", at: now.Add(-3 * time.Hour), basis: "cron"},
		},
	}

	ver, payload, err := src.HandoverSnapshot(t.Context())
	if err != nil || ver != 1 {
		t.Fatalf("HandoverSnapshot: ver=%d err=%v", ver, err)
	}

	dst := &Component{}
	dst.sched.now = func() time.Time { return now }
	if err := dst.HandoverRestore(t.Context(), ver, payload); err != nil {
		t.Fatalf("HandoverRestore: %v", err)
	}

	if _, ok := dst.sched.held["expired-hold"]; ok {
		t.Fatal("expired hold should have been pruned")
	}
	if !dst.sched.held["live-hold"].Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("live-hold mismatch: %v", dst.sched.held)
	}
	if dst.sched.deletedBy["recent-del"].session != "conv-1" || dst.sched.deletedBy["stale-del"].session != "" {
		t.Fatalf("deletedBy mismatch: %+v", dst.sched.deletedBy)
	}
	if dst.sched.Clean["conv-1"] != "task-1" || dst.sched.WaitTold["task-2"] != "wait-key-2" {
		t.Fatalf("Clean/WaitTold mismatch: %+v %+v", dst.sched.Clean, dst.sched.WaitTold)
	}
	if len(dst.sched.EndedRounds) != 1 || !dst.sched.EndedRounds[RoundKey("m1", "s1")].Equal(now.Add(-5*time.Minute)) {
		t.Fatalf("EndedRounds mismatch: %+v", dst.sched.EndedRounds)
	}
	rounds := dst.sched.rounds[RoundKey("m1", "s1")]
	if len(rounds) != 1 || rounds[0].Task != "t-live" || rounds[0].runID != "r1" || !rounds[0].briefing {
		t.Fatalf("rounds mismatch: %+v", rounds)
	}

	// Race test concurrent snapshot and restore.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, _ = dst.HandoverSnapshot(t.Context())
		}()
		go func() {
			defer wg.Done()
			_ = dst.HandoverRestore(t.Context(), ver, payload)
		}()
	}
	wg.Wait()
}
