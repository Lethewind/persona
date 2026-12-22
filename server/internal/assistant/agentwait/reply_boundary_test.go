package agentwait

import (
	"testing"
	"time"
)

func TestReplyWakeMergeTimingUrgentWinsBothOrders(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	deferredTarget := NewReplyWakeTarget("m", "a", "A", "replied", start, start)
	urgentTarget := NewReplyWakeTarget("m", "b", "B", "needs_you", start, start)
	for _, deferredFirst := range []bool{true, false} {
		firstTime, firstInterval, secondTime, secondInterval := start.Add(15*time.Minute), 15*time.Minute, time.Time{}, time.Duration(0)
		firstTargets, secondTargets := []ReplyWakeTarget{deferredTarget}, []ReplyWakeTarget{urgentTarget}
		if !deferredFirst {
			firstTime, firstInterval, secondTime, secondInterval = secondTime, secondInterval, firstTime, firstInterval
			firstTargets, secondTargets = secondTargets, firstTargets
		}
		if got, _ := MergeReplyWakeTiming(firstTime, firstInterval, secondTime, secondInterval); !got.IsZero() {
			t.Fatalf("deferredFirst=%v delayed an urgent target until %s", deferredFirst, got)
		}
		if got := MergeReplyWakeTargets(firstTargets, secondTargets); len(got) != 2 {
			t.Fatalf("deferredFirst=%v lost a target: %+v", deferredFirst, got)
		}
	}
}

func TestReplyWakeMergeTimingUsesEarlierDeadlineAndItsInterval(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	earlier, earlierInterval := start.Add(15*time.Minute), 15*time.Minute
	later, laterInterval := start.Add(20*time.Minute), 20*time.Minute
	got, interval := MergeReplyWakeTiming(earlier, earlierInterval, later, laterInterval)
	if !got.Equal(earlier) || interval != earlierInterval {
		t.Fatalf("earlier deadline lost its custom interval: time=%s interval=%s", got, interval)
	}
	got, interval = MergeReplyWakeTiming(later, laterInterval, earlier, earlierInterval)
	if !got.Equal(earlier) || interval != earlierInterval {
		t.Fatalf("argument order changed the earlier deadline: time=%s interval=%s", got, interval)
	}
}

func TestHandledBookObserveWakeKeyAfterStaleSnapshot(t *testing.T) {
	var original HandledBook
	original.NextEpoch()
	raw, err := original.HandoverSnapshot(time.Now(), 6*time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	var restored HandledBook
	if err := restored.HandoverRestore(raw, time.Now(), 6*time.Hour); err != nil {
		t.Fatal(err)
	}
	restored.ObserveWakeKey("1700000000000000000@5")
	if got := restored.NextEpoch(); got != 6 {
		t.Fatalf("stale snapshot reused a pending epoch: got %d want 6", got)
	}
	restored.ObserveWakeKey("1700000000000000000@7~8")
	if got := restored.NextEpoch(); got != 9 {
		t.Fatalf("narrowed wake key did not raise the epoch: got %d want 9", got)
	}
}
