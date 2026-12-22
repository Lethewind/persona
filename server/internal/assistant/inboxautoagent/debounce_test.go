package inboxautoagent

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestIsGroupChatItem(t *testing.T) {
	cases := []struct {
		name                                            string
		kind                                            string
		hasLark, larkGroup, hasGroup, mail, doc, moment bool
		want                                            bool
	}{
		{"lark group", "group", true, true, false, false, false, false, true},
		{"lark mention", "mention", true, true, false, false, false, false, true},
		{"lark legacy group flag", "", true, true, false, false, false, false, true},
		{"grouped connector group", "group", false, false, true, false, false, false, true},
		{"grouped connector custom topic", "topic", false, false, true, false, false, false, true},
		{"grouped connector DM must NOT debounce", "dm", false, false, true, false, false, false, false},
		{"grouped connector bot must NOT debounce", "bot", false, false, true, false, false, false, false},
		{"lark DM", "dm", true, false, false, false, false, false, false},
		{"mail", "mail", false, false, false, true, false, false, false},
		{"doc comment", "doc", true, true, false, false, true, false, false},
		{"moment", "moment", false, false, true, false, false, true, false},
		{"github issue", "issue", false, false, false, false, false, false, false},
	}
	for _, tc := range cases {
		if got := IsGroupChatItem(tc.kind, tc.hasLark, tc.larkGroup, tc.hasGroup, tc.mail, tc.doc, tc.moment); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestGroupDebounceDeadlineAndCoalesce(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 10, 0, time.UTC)

	// Disabled (default 0) -> zero deadline.
	if d := GroupDebounceDeadline(now, now, now, assistantwire.InboxAgentConfig{GroupDebounceSeconds: 0}); !d.IsZero() {
		t.Fatalf("debounce=0 returned %v", d)
	}

	cfg := assistantwire.InboxAgentConfig{GroupDebounceSeconds: 30}
	// Fresh message at now -> now + 30s.
	if d := GroupDebounceDeadline(now, time.Time{}, now, cfg); !d.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("fresh deadline = %v, want %v", d, now.Add(30*time.Second))
	}
	// Message already 35s old -> already settled (zero deadline).
	if d := GroupDebounceDeadline(now.Add(-35*time.Second), time.Time{}, now, cfg); !d.IsZero() {
		t.Fatalf("settled message returned %v, want zero", d)
	}
	// Message 10s old -> remaining 20s.
	if d := GroupDebounceDeadline(now.Add(-10*time.Second), time.Time{}, now, cfg); !d.Equal(now.Add(20 * time.Second)) {
		t.Fatalf("partial elapsed deadline = %v, want +20s", d)
	}
	// Future clock skew clamps to now.
	if d := GroupDebounceDeadline(now.Add(5*time.Minute), time.Time{}, now, cfg); !d.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("future skew deadline = %v, want +30s", d)
	}

	// NextDebounceWake identifies due vs earliest future.
	due, earliest := NextDebounceWake([]time.Time{now.Add(25 * time.Second), now.Add(10 * time.Second)}, now)
	if due || !earliest.Equal(now.Add(10*time.Second)) {
		t.Fatalf("NextDebounceWake future = (%v, %v)", due, earliest)
	}
	due, earliest = NextDebounceWake([]time.Time{now.Add(-time.Second), now.Add(15 * time.Second)}, now)
	if !due || !earliest.Equal(now.Add(15*time.Second)) {
		t.Fatalf("NextDebounceWake due+future = (%v, %v)", due, earliest)
	}

	// CoalesceTrailingNewMessage replaces trailing new_messages without clobbering user instructions.
	type note struct {
		name, ctx string
		deferred  bool
	}
	isReadyNew := func(n note) bool { return !n.deferred && n.name == "new_messages" }
	list := []note{{name: "new_messages", ctx: "msg1"}}
	list, ok := CoalesceTrailingNewMessage(list, note{name: "new_messages", ctx: "msg1\nmsg2"}, isReadyNew)
	if !ok || len(list) != 1 || list[0].ctx != "msg1\nmsg2" {
		t.Fatalf("coalesced = (%+v, %v)", list, ok)
	}
	list = append(list, note{name: "instructed", ctx: "user ask"})
	list, ok = CoalesceTrailingNewMessage(list, note{name: "new_messages", ctx: "msg3"}, isReadyNew)
	if ok || len(list) != 2 {
		t.Fatalf("must not coalesce over instructed note: (%+v, %v)", list, ok)
	}
}

func TestWakeAlarmSyncRescheduleAndStop(t *testing.T) {
	var alarm WakeAlarm
	defer alarm.Stop()

	fired := make(chan int, 4)
	var seq atomic.Int32
	now := time.Now().UTC()

	// Arm for 150ms, then reschedule earlier to 25ms.
	alarm.Sync(now.Add(150*time.Millisecond), now, func() { fired <- int(seq.Add(1)) })
	alarm.Sync(now.Add(25*time.Millisecond), now, func() { fired <- int(seq.Add(10)) })

	select {
	case got := <-fired:
		if got != 10 {
			t.Fatalf("rescheduled alarm fired wrong callback seq=%d, want 10", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WakeAlarm")
	}

	// Stop cancels a pending alarm cleanly.
	alarm.Sync(time.Now().UTC().Add(50*time.Millisecond), time.Now().UTC(), func() { fired <- 99 })
	alarm.Stop()
	select {
	case got := <-fired:
		t.Fatalf("stopped alarm unexpectedly fired: %d", got)
	case <-time.After(90 * time.Millisecond):
	}
}

func TestDebounceExpiredAndPlanGroupMessageNote(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 10, 0, time.UTC)
	cfg := assistantwire.InboxAgentConfig{GroupDebounceSeconds: 30}
	disabled := assistantwire.InboxAgentConfig{GroupDebounceSeconds: 0}

	if DebounceExpired(time.Time{}, now, cfg) {
		t.Fatal("zero deadline should not report expired")
	}
	if !DebounceExpired(now.Add(10*time.Second), now, disabled) {
		t.Fatal("non-zero deadline must report expired when debounce is disabled")
	}
	if !DebounceExpired(now, now, cfg) || !DebounceExpired(now.Add(-time.Second), now, cfg) {
		t.Fatal("past or exact-now deadline must report expired")
	}
	if DebounceExpired(now.Add(time.Second), now, cfg) {
		t.Fatal("future deadline must not report expired")
	}

	type note struct {
		name, ctx string
		deferred  bool
	}
	isReadyNew := func(n note) bool { return !n.deferred && n.name == "new_messages" }
	// Group chat coalesces trailing new_messages and sets future deadline.
	out, deadline, coalesced := PlanGroupMessageNote(
		[]note{{name: "new_messages", ctx: "m1"}},
		note{name: "new_messages", ctx: "m1\nm2"},
		isReadyNew, false, false, "group", true, true, false, false, false, false,
		now, now, now, cfg,
	)
	if !coalesced || len(out) != 1 || out[0].ctx != "m1\nm2" || !deadline.Equal(now.Add(30*time.Second)) {
		t.Fatalf("PlanGroupMessageNote group = (%+v, %v, %v)", out, deadline, coalesced)
	}
	// DM or user-pending bypasses debounce cleanly.
	out, deadline, coalesced = PlanGroupMessageNote(
		[]note{{name: "new_messages", ctx: "m1"}},
		note{name: "new_messages", ctx: "m2"},
		isReadyNew, true, false, "group", true, true, false, false, false, false,
		now, now, now, cfg,
	)
	if coalesced || !deadline.IsZero() || len(out) != 1 || out[0].ctx != "m1" {
		t.Fatalf("PlanGroupMessageNote userPending = (%+v, %v, %v)", out, deadline, coalesced)
	}
}

func TestSyncFutureDebounceWakeNeverFiresExpired(t *testing.T) {
	var alarm WakeAlarm
	defer alarm.Stop()

	var calls atomic.Int32
	fired := make(chan struct{}, 8)
	wake := func() {
		calls.Add(1)
		fired <- struct{}{}
	}
	now := time.Now().UTC()

	// Only expired deadlines: must never invoke wake synchronously or asynchronously.
	SyncFutureDebounceWake(&alarm, []time.Time{now.Add(-5 * time.Second), now}, now, wake)
	select {
	case <-fired:
		t.Fatalf("SyncFutureDebounceWake unexpectedly fired for expired deadlines (calls=%d)", calls.Load())
	case <-time.After(80 * time.Millisecond):
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("expired-only calls = %d, want 0", got)
	}

	// Mixed expired + future deadline: must NOT fire synchronously, then fires once when future deadline arrives.
	now = time.Now().UTC()
	SyncFutureDebounceWake(&alarm, []time.Time{now.Add(-10 * time.Second), now.Add(35 * time.Millisecond)}, now, wake)
	if got := calls.Load(); got != 0 {
		t.Fatalf("SyncFutureDebounceWake fired synchronously for mixed deadlines: calls=%d", got)
	}
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for future deadline wake")
	}
	select {
	case <-fired:
		t.Fatalf("unexpected extra wake after future deadline (calls=%d)", calls.Load())
	case <-time.After(80 * time.Millisecond):
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("total future wake calls = %d, want 1", got)
	}

	// CollectDebounceWake (periodic restart sweep): fires once for overdue AND keeps future deadline armed.
	calls.Store(0)
	now = time.Now().UTC()
	CollectDebounceWake(&alarm, []time.Time{now.Add(-time.Second), now.Add(40 * time.Millisecond)}, now, wake)
	if got := calls.Load(); got != 1 {
		t.Fatalf("CollectDebounceWake immediate calls = %d, want 1", got)
	}
	<-fired
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("CollectDebounceWake dropped future alarm when an overdue deadline was also present")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("CollectDebounceWake total calls = %d, want 2", got)
	}
}

func TestWakeAlarmFencesStaleCallbackOnStopAndReschedule(t *testing.T) {
	t.Run("stop_beats_fired_callback", func(t *testing.T) {
		var alarm WakeAlarm
		defer alarm.Stop()

		fired := make(chan int, 2)
		t0 := time.Now().UTC()
		alarm.Sync(t0.Add(15*time.Millisecond), t0, func() { fired <- 1 })

		// Hold alarm.mu so Stop() queues ahead of the soon-to-fire AfterFunc callback on the mutex.
		alarm.mu.Lock()
		stopEntered, stopDone := make(chan struct{}), make(chan struct{})
		go func() {
			close(stopEntered)
			alarm.Stop()
			close(stopDone)
		}()
		<-stopEntered
		<-time.After(5 * time.Millisecond)
		<-time.After(25 * time.Millisecond)
		if alarm.timer.Stop() {
			alarm.mu.Unlock()
			t.Fatal("expected timer to have already fired while mu was held")
		}
		alarm.mu.Unlock()
		<-stopDone

		select {
		case got := <-fired:
			t.Fatalf("stale callback fired after Stop(): %d", got)
		case <-time.After(40 * time.Millisecond):
		}
	})

	t.Run("reschedule_beats_fired_callback", func(t *testing.T) {
		var alarm WakeAlarm
		defer alarm.Stop()

		fired := make(chan int, 2)
		t0 := time.Now().UTC()
		later := t0.Add(time.Hour)
		alarm.Sync(t0.Add(15*time.Millisecond), t0, func() { fired <- 1 })

		alarm.mu.Lock()
		syncEntered, syncDone := make(chan struct{}), make(chan struct{})
		go func() {
			close(syncEntered)
			alarm.Sync(later, t0, func() { fired <- 2 })
			close(syncDone)
		}()
		<-syncEntered
		<-time.After(5 * time.Millisecond)
		<-time.After(25 * time.Millisecond)
		if alarm.timer.Stop() {
			alarm.mu.Unlock()
			t.Fatal("expected initial timer to have already fired while mu was held")
		}
		alarm.mu.Unlock()
		<-syncDone

		select {
		case got := <-fired:
			t.Fatalf("stale callback fired after Sync rescheduled to later deadline: %d", got)
		case <-time.After(40 * time.Millisecond):
		}
		alarm.mu.Lock()
		armed := alarm.timer != nil && alarm.wakeAt.Equal(later)
		alarm.mu.Unlock()
		if !armed {
			t.Fatal("rescheduled timer was not preserved")
		}
	})
}
