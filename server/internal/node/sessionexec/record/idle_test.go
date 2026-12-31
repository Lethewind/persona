package record

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRetryEligible(t *testing.T) {
	finished := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	started := finished.Add(-time.Second)
	now := finished.Add(RetryDelay)
	run := proto.Compaction{State: proto.CompactionFailed, StartedAt: started, FinishedAt: &finished}
	for _, failure := range []string{
		"Summarization produced empty response", "HTTP 502", "HTTP 503", "HTTP 504", "HTTP 529",
		"UPSTREAM request failed", "Request TIMEOUT", "DEADLINE EXCEEDED", "Service OVERLOADED",
		"CONNECTION RESET by peer", "unexpected EOF", "Bad Gateway",
	} {
		t.Run(failure, func(t *testing.T) {
			run.Error = failure
			if !RetryEligible(false, started, &run, now) {
				t.Fatal("transient failure was not eligible at the retry deadline")
			}
		})
	}
	for _, failure := range []string{"", "not enough messages to compact", "authentication failed (401)", "context canceled"} {
		run.Error = failure
		if RetryEligible(false, started, &run, now) {
			t.Errorf("permanent failure %q was eligible for retry", failure)
		}
	}
	run.Error = "502 Bad Gateway"
	if RetryEligible(false, started, &run, now.Add(-time.Nanosecond)) {
		t.Error("retried before the delay elapsed")
	}
	for _, otherRun := range []*proto.Compaction{
		nil,
		{State: proto.CompactionRunning, StartedAt: started, FinishedAt: &finished, Error: run.Error},
		{State: proto.CompactionFailed, StartedAt: started.Add(-time.Second), FinishedAt: &finished, Error: run.Error},
		{State: proto.CompactionFailed, StartedAt: started, Error: run.Error},
	} {
		if RetryEligible(false, started, otherRun, now) {
			t.Errorf("retried without the matching completed failure: %+v", otherRun)
		}
	}
	// A second attempt (Retried=true) must not earn a third retry.
	if RetryEligible(true, started, &run, now) {
		t.Error("an already-retried generation was eligible for another attempt")
	}
}

func TestAgyIdleMarkersObserve(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	m, changed := AgyIdleMarkers{}.Observe(MarkAgyIdleCompacted(at))
	if !changed || !m.Compacted() || !m.CompactedAt().Equal(at) {
		t.Fatalf("set compacted: %+v changed=%v", m, changed)
	}
	// Applying the same value again is not a change.
	if again, changed := m.Observe(MarkAgyIdleCompacted(at)); changed || !again.Compacted() {
		t.Fatalf("same set changed=%v markers=%+v", changed, again)
	}
	// Clearing an absent marker is not a change; clearing a present one is.
	if _, changed := m.Observe(ClearAgyIdleMarkers(true, false)); changed {
		t.Fatal("clearing an absent marker reported a change")
	}
	cleared, changed := m.Observe(ClearAgyIdleMarkers(false, true))
	if !changed || cleared.Compacted() || !cleared.CompactedAt().IsZero() {
		t.Fatalf("clear compacted: %+v changed=%v", cleared, changed)
	}
	// Clearing and then setting the same marker in sequence leaves it present and counts the change.
	clearedAgain, _ := m.Observe(ClearAgyIdleMarkers(false, true))
	reset, changed := clearedAgain.Observe(MarkAgyIdleCompacted(at))
	if !changed || !reset.Compacted() || !reset.CompactedAt().Equal(at) {
		t.Fatalf("clear then set: %+v changed=%v", reset, changed)
	}
	// A zero timestamp with the presence bit set is a real marker.
	zero, changed := AgyIdleMarkers{}.Observe(MarkAgyIdleUnreadable(time.Time{}))
	if !changed || !zero.Unreadable() || !zero.UnreadableAt().IsZero() {
		t.Fatalf("zero-time marker: %+v changed=%v", zero, changed)
	}
}

func TestIdleAttemptRules(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	policy := &assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 300000}

	// Unmanaged conversations never stamp an attempt.
	if _, changed := StartIdleAttempt(nil, false, at); changed {
		t.Fatal("unmanaged nil clock changed")
	}

	clock := &recordwire.IdleCompactionState{Since: at.Add(-time.Hour), Tokens: 400000}
	next, changed := StartIdleAttempt(clock, true, at)
	if !changed || !next.Attempted || next.AttemptStartedAt != at || next.Retried {
		t.Fatalf("start attempt = %+v changed=%v", next, changed)
	}
	// The original pointer is untouched by the copy semantics.
	if clock.Attempted {
		t.Fatal("StartIdleAttempt mutated the current clock")
	}
	if _, changed := StartIdleAttempt(&next, true, at.Add(time.Minute)); changed {
		t.Fatal("second start changed an already-attempted clock")
	}

	// Unmanaged side chats (not main or leader) never claim.
	side := &recordwire.IdleCompactionState{Since: at.Add(-time.Hour), Tokens: 400000}
	if _, ok := ClaimIdleAttempt(side, policy, at.Add(31*time.Minute), nil, false); ok {
		t.Fatal("side chat claimed the idle attempt")
	}
	// A missing clock returns the zero value and never claims.
	if got, ok := ClaimIdleAttempt(nil, policy, at.Add(31*time.Minute), nil, true); ok || got != (recordwire.IdleCompactionState{}) {
		t.Fatalf("nil clock claim = %+v ok=%v", got, ok)
	}
	// First claim on an un-attempted, due clock succeeds and stamps the attempt.
	fresh := &recordwire.IdleCompactionState{Since: at.Add(-time.Hour), Tokens: 400000}
	claimed, ok := ClaimIdleAttempt(fresh, policy, at.Add(31*time.Minute), nil, true)
	if !ok || !claimed.Attempted || claimed.AttemptStartedAt != at.Add(31*time.Minute) {
		t.Fatalf("claim = %+v ok=%v", claimed, ok)
	}
	// Not due yet.
	recent := &recordwire.IdleCompactionState{Since: at, Tokens: 400000}
	if _, ok := ClaimIdleAttempt(recent, policy, at.Add(time.Minute), nil, true); ok {
		t.Fatal("claim succeeded before the idle interval")
	}
	for _, tokens := range []int{299999, 0} {
		small := &recordwire.IdleCompactionState{Since: at.Add(-time.Hour), Tokens: tokens}
		if _, ok := ClaimIdleAttempt(small, policy, at.Add(31*time.Minute), nil, true); ok {
			t.Fatalf("context tokens %d below the floor must not claim", tokens)
		}
	}
	// An attempted clock retries only after a matching, old-enough transient failure.
	run := &proto.Compaction{State: proto.CompactionFailed, StartedAt: at.Add(31 * time.Minute), FinishedAt: &at}
	if _, ok := ClaimIdleAttempt(&claimed, policy, at.Add(31*time.Minute), run, true); ok {
		t.Fatal("a failure finished at now is not yet retry-eligible")
	}
	finished := at.Add(31 * time.Minute)
	old := finished.Add(-10 * time.Minute)
	run = &proto.Compaction{State: proto.CompactionFailed, StartedAt: at.Add(31 * time.Minute), FinishedAt: &old, Error: "upstream timeout"}
	if _, ok := ClaimIdleAttempt(&claimed, policy, finished, run, true); !ok {
		t.Fatal("a matching transient failure past the delay should be retry-eligible")
	}
}

func TestNoteIdleInputRules(t *testing.T) {
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := old.Add(time.Hour)
	newPolicy := assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 60, ContextTokens: 300000}
	oldPolicy := assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 300000}
	current := &recordwire.IdleCompactionState{
		Since: now, Policy: newPolicy, Tokens: 100,
		Attempted: true, AttemptStartedAt: now,
	}

	// An older background receipt carrying a different policy must neither move
	// the clock back nor replace the policy, and must not write.
	older, changed := NoteIdleInput(current, old, &oldPolicy, false, true)
	if changed {
		t.Fatalf("older background receipt changed the clock: %+v", older)
	}
	if !older.Since.Equal(now) || older.Policy != newPolicy {
		t.Fatalf("older receipt rewrote Since/Policy: Since=%v Policy=%+v", older.Since, older.Policy)
	}

	// A newer receipt carrying a different policy updates time and policy and
	// clears the attempt latch.
	fresh := now.Add(time.Minute)
	next, changed := NoteIdleInput(current, fresh, &oldPolicy, true, true)
	if !changed || !next.Since.Equal(fresh) || next.Policy != oldPolicy {
		t.Fatalf("newer policy receipt = %+v changed=%v", next, changed)
	}
	if next.Attempted || !next.AttemptStartedAt.IsZero() || next.Retried {
		t.Fatalf("newer policy receipt kept the attempt latch: %+v", next)
	}

	// An equal state is not a change.
	if _, changed := NoteIdleInput(&next, fresh, &oldPolicy, true, true); changed {
		t.Fatal("equal receipt reported a change")
	}
}

func TestRecordIdleContextRules(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	current := &recordwire.IdleCompactionState{
		Since: at.Add(-time.Hour), Tokens: 450000,
		Policy: assistantwire.IdleCompaction{ContextTokens: 300000}, Attempted: true,
	}
	// Unmanaged side chats and older managers never record context even when the clock survives a row merge.
	if _, changed := RecordIdleContext(current, 400000, at, false); changed {
		t.Fatal("unmanaged row recorded idle context")
	}
	// A missing clock returns the zero value and writes nothing.
	if got, changed := RecordIdleContext(nil, 400000, at, true); changed || got != (recordwire.IdleCompactionState{}) {
		t.Fatalf("nil clock context = %+v changed=%v", got, changed)
	}

	next, changed := RecordIdleContext(current, 400000, at, true)
	if !changed || next.Tokens != 400000 || !next.Since.Equal(at) {
		t.Fatalf("decrease = %+v changed=%v", next, changed)
	}
	if !next.Attempted {
		t.Fatal("decrease above the threshold must keep the attempt latch")
	}

	below, changed := RecordIdleContext(current, 200000, at, true)
	if !changed || below.Attempted || below.Retried {
		t.Fatalf("drop below threshold should rearm: %+v changed=%v", below, changed)
	}
	if _, changed := RecordIdleContext(&next, 400000, at, true); changed {
		t.Fatal("same token count reported a change")
	}
}

// Of the messages that find the user away at once, one has the context compacted.
func TestClaimIdleAttemptOnce(t *testing.T) {
	now := time.Now().UTC()
	policy := &assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 300_000}
	s := testStore(map[string]wireRow{"c": {IsMain: true, IdleCompaction: &recordwire.IdleCompactionState{Policy: *policy, Since: now.Add(-time.Hour), Tokens: 400_000}}})
	var all sync.WaitGroup
	var claims atomic.Int32
	start := make(chan struct{})
	for range 8 {
		all.Go(func() {
			<-start
			if s.ClaimIdleAttempt("c", policy, now) {
				claims.Add(1)
			}
		})
	}
	close(start)
	all.Wait()
	got, _ := s.stored("c")
	if claims.Load() != 1 || got.IdleCompaction == nil || !got.IdleCompaction.Attempted || got.IdleCompaction.Retried || !got.IdleCompaction.AttemptStartedAt.Equal(now) {
		t.Fatalf("%d claims, the record keeps %+v", claims.Load(), got.IdleCompaction)
	}
}
