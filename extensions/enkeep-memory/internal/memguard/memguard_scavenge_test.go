package memguard

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostBuildScavengeCoalescingCooldownAndStop(t *testing.T) {
	StopPostBuildScavenge()

	origNow := nowFn
	origDelay := postBuildDelay
	origCooldown := postBuildCooldown
	origFree := postBuildFreeFn
	defer func() {
		StopPostBuildScavenge()
		mu.Lock()
		nowFn = origNow
		mu.Unlock()
		postBuildMu.Lock()
		postBuildDelay = origDelay
		postBuildCooldown = origCooldown
		postBuildFreeFn = origFree
		postBuildLastRun = time.Time{}
		postBuildMu.Unlock()
	}()

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	mu.Lock()
	nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	mu.Unlock()

	var runs atomic.Int32
	doneCh := make(chan string, 4)
	postBuildMu.Lock()
	postBuildDelay = 120 * time.Millisecond
	postBuildCooldown = 10 * time.Second
	postBuildLastRun = time.Time{}
	postBuildFreeFn = func(phase string) {
		runs.Add(1)
		doneCh <- phase
	}
	postBuildMu.Unlock()

	// 1. Multiple rapid calls trailing-edge debounce into a single non-blocking async pass.
	start := time.Now()
	if !SchedulePostBuildScavenge("pool_build_first") {
		t.Fatal("first SchedulePostBuildScavenge should schedule")
	}
	if elapsed := time.Since(start); elapsed >= 30*time.Millisecond {
		t.Fatalf("SchedulePostBuildScavenge must be non-blocking, took %s", elapsed)
	}
	time.Sleep(40 * time.Millisecond)
	if SchedulePostBuildScavenge("pool_build_second") {
		t.Fatal("second rapid call must debounce into pending timer and return false")
	}
	// Because the timer was pushed out to ~160ms from start, it must not fire during the next 40ms.
	select {
	case phase := <-doneCh:
		t.Fatalf("trailing-edge debounce fired early with phase=%q", phase)
	case <-time.After(40 * time.Millisecond):
	}

	select {
	case phase := <-doneCh:
		if phase != "pool_build_second" {
			t.Fatalf("got phase=%q, want pool_build_second", phase)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async post-build scavenge")
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("debounced runs = %d, want 1", got)
	}

	// 2. Call within cooldown is throttled.
	clockMu.Lock()
	curTime = curTime.Add(5 * time.Second)
	clockMu.Unlock()
	if SchedulePostBuildScavenge("pool_build") {
		t.Fatal("call within cooldown must return false")
	}

	// 3. Call after cooldown elapses schedules again, and StopPostBuildScavenge cancels it cleanly.
	clockMu.Lock()
	curTime = curTime.Add(6 * time.Second)
	clockMu.Unlock()
	postBuildMu.Lock()
	postBuildDelay = 200 * time.Millisecond
	postBuildMu.Unlock()

	if !SchedulePostBuildScavenge("pool_build_cancel") {
		t.Fatal("call after cooldown should schedule")
	}
	StopPostBuildScavenge()
	select {
	case phase := <-doneCh:
		t.Fatalf("cancelled scavenge should not have fired (phase=%q)", phase)
	case <-time.After(60 * time.Millisecond):
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("expected 1 total run after cancel, got %d", got)
	}
}

func TestPostBuildScavengeConcurrentSafety(t *testing.T) {
	StopPostBuildScavenge()

	origDelay := postBuildDelay
	origCooldown := postBuildCooldown
	origFree := postBuildFreeFn
	defer func() {
		StopPostBuildScavenge()
		postBuildMu.Lock()
		postBuildDelay = origDelay
		postBuildCooldown = origCooldown
		postBuildFreeFn = origFree
		postBuildLastRun = time.Time{}
		postBuildMu.Unlock()
	}()

	var runs atomic.Int32
	postBuildMu.Lock()
	postBuildDelay = time.Millisecond
	postBuildCooldown = 0
	postBuildLastRun = time.Time{}
	postBuildFreeFn = func(string) {
		runs.Add(1)
	}
	postBuildMu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				SchedulePostBuildScavenge("concurrent")
				if (id+j)%7 == 0 {
					StopPostBuildScavenge()
				}
			}
		}(i)
	}
	wg.Wait()
	StopPostBuildScavenge()
}

func TestPostBuildScavengeZeroDelayYieldingConcurrency(t *testing.T) {
	ResetPostBuildScavengeForTest()

	origDelay := postBuildDelay
	origCooldown := postBuildCooldown
	origFree := postBuildFreeFn
	defer func() {
		ResetPostBuildScavengeForTest()
		postBuildMu.Lock()
		postBuildDelay = origDelay
		postBuildCooldown = origCooldown
		postBuildFreeFn = origFree
		postBuildMu.Unlock()
	}()

	var runs atomic.Int32
	postBuildMu.Lock()
	postBuildDelay = 0
	postBuildCooldown = 0
	postBuildFreeFn = func(string) {
		runtime.Gosched()
		time.Sleep(100 * time.Microsecond)
		runs.Add(1)
	}
	postBuildMu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				SchedulePostBuildScavenge("zero_delay_stress")
				if (id+j)%3 == 0 {
					runtime.Gosched()
					StopPostBuildScavenge()
				}
			}
		}(i)
	}
	wg.Wait()
	StopPostBuildScavenge()

	postBuildMu.Lock()
	active := postBuildActive
	idle := postBuildIdle
	pending := postBuildPending
	postBuildMu.Unlock()
	if active != 0 || idle != nil || pending {
		t.Fatalf("scavenger did not quiesce cleanly: active=%d idleNil=%v pending=%v", active, idle == nil, pending)
	}
	if runs.Load() == 0 {
		t.Fatal("expected at least one scavenge callback execution under zero-delay stress")
	}
}

func TestPostBuildScavengeQuietDebounceAndActivitySuppression(t *testing.T) {
	if PostBuildScavengeDelay < 1500*time.Millisecond {
		t.Fatalf("PostBuildScavengeDelay = %s, want >= 1.5s to stay clear of pagination bursts", PostBuildScavengeDelay)
	}

	var runs atomic.Int32
	doneCh := make(chan string, 4)
	restore := SetPostBuildScavengeForTest(70*time.Millisecond, 0, func(phase string) {
		runs.Add(1)
		doneCh <- phase
	})
	defer restore()

	// Simulate page 1: BeginPostBuildActivity wraps the request and schedules scavenge on return.
	endP1 := BeginPostBuildActivity()
	if !SchedulePostBuildScavenge("pool_build") {
		t.Fatal("expected SchedulePostBuildScavenge to queue pending scavenge during p1")
	}
	// While p1 is still in flight, scavenge must NEVER fire even past the configured delay.
	select {
	case phase := <-doneCh:
		t.Fatalf("scavenge fired while p1 activity was still active: %q", phase)
	case <-time.After(110 * time.Millisecond):
	}
	endP1()

	// Simulate back-to-back p2 and p3 arriving every 35ms (< 70ms delay);
	// scavenge must stay deferred throughout continuous pagination.
	for i := 0; i < 4; i++ {
		time.Sleep(35 * time.Millisecond)
		endPage := BeginPostBuildActivity()
		time.Sleep(15 * time.Millisecond)
		endPage()
		if got := runs.Load(); got != 0 {
			t.Fatalf("scavenge fired during active pagination burst at step %d", i)
		}
	}

	// Once traffic settles for >= 70ms, scavenge must fire reliably once.
	select {
	case phase := <-doneCh:
		if phase != "pool_build" {
			t.Fatalf("got phase=%q, want pool_build", phase)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for quiet-window post-build scavenge after last page")
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("quiet-window scavenge runs = %d, want 1", got)
	}
}

func TestPostBuildScavengeMaxDeferPreventsStarvation(t *testing.T) {
	if PostBuildScavengeMaxDefer <= PostBuildScavengeDelay {
		t.Fatalf("PostBuildScavengeMaxDefer (%s) must exceed PostBuildScavengeDelay (%s)", PostBuildScavengeMaxDefer, PostBuildScavengeDelay)
	}

	t.Run("continuous_sequential_activity", func(t *testing.T) {
		var runs atomic.Int32
		doneCh := make(chan string, 4)
		restore := SetPostBuildScavengeForTest(80*time.Millisecond, 0, func(phase string) {
			runs.Add(1)
			doneCh <- phase
		})
		defer restore()
		restoreMax := SetPostBuildScavengeMaxDeferForTest(160 * time.Millisecond)
		defer restoreMax()

		if !SchedulePostBuildScavenge("seq_starve") {
			t.Fatal("expected SchedulePostBuildScavenge to queue")
		}

		// Repeated short sequential requests arriving every 30ms (< 80ms delay)
		// must NOT starve scavenge past the 160ms max-defer cap.
		deadline := time.Now().Add(900 * time.Millisecond)
		fired := false
		for time.Now().Before(deadline) {
			end := BeginPostBuildActivity()
			time.Sleep(15 * time.Millisecond)
			end()
			select {
			case phase := <-doneCh:
				if phase != "seq_starve" {
					t.Fatalf("got phase=%q, want seq_starve", phase)
				}
				fired = true
			default:
			}
			if fired {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !fired {
			t.Fatal("continuous sequential requests starved post-build scavenge past max-defer cap")
		}
		if got := runs.Load(); got != 1 {
			t.Fatalf("scavenge runs = %d, want 1", got)
		}
	})

	t.Run("continuous_overlapping_activity", func(t *testing.T) {
		var runs atomic.Int32
		doneCh := make(chan string, 4)
		restore := SetPostBuildScavengeForTest(80*time.Millisecond, 0, func(phase string) {
			runs.Add(1)
			doneCh <- phase
		})
		defer restore()
		restoreMax := SetPostBuildScavengeMaxDeferForTest(150 * time.Millisecond)
		defer restoreMax()

		// Overlapping activity keeps postBuildBusy >= 1 continuously without ever hitting 0.
		endOuter := BeginPostBuildActivity()
		defer endOuter()

		if !SchedulePostBuildScavenge("overlap_starve") {
			t.Fatal("expected SchedulePostBuildScavenge to queue during active request")
		}

		// Must not fire immediately during the initial quiet window.
		select {
		case phase := <-doneCh:
			t.Fatalf("scavenge fired too early while overlapping activity was active: %q", phase)
		case <-time.After(60 * time.Millisecond):
		}

		// Churn nested overlapping requests while outer stays held; max-defer cap must still fire.
		stopChurn := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopChurn:
					return
				default:
					endInner := BeginPostBuildActivity()
					time.Sleep(10 * time.Millisecond)
					endInner()
				}
			}
		}()

		select {
		case phase := <-doneCh:
			if phase != "overlap_starve" {
				t.Fatalf("got phase=%q, want overlap_starve", phase)
			}
		case <-time.After(1 * time.Second):
			close(stopChurn)
			wg.Wait()
			t.Fatal("continuous overlapping requests starved post-build scavenge past max-defer cap")
		}
		close(stopChurn)
		wg.Wait()
		if got := runs.Load(); got != 1 {
			t.Fatalf("overlapping scavenge runs = %d, want 1", got)
		}
	})
}
