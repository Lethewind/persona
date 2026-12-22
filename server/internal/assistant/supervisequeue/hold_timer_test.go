package supervisequeue

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestHoldCallbacksClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var callbacks HoldCallbacks
		timers := HoldTimers{}
		release, done := make(chan struct{}), make(chan struct{})
		unexpected := func() { t.Error("cancelled or rearmed timer fired") }
		mu.Lock()
		callbacks.ScheduleLocked(&mu, timers, "pending", time.Hour, unexpected)
		callbacks.ScheduleLocked(&mu, timers, "pending", time.Hour, unexpected)
		callbacks.ScheduleLocked(&mu, timers, "active", 0, func() {
			<-release
			mu.Lock()
			defer mu.Unlock()
			callbacks.ScheduleLocked(&mu, timers, "active", 0, unexpected)
		})
		mu.Unlock()
		synctest.Wait()
		if timers["active"] != nil || timers["pending"] == nil {
			t.Fatal("expected one unlisted callback and one pending timer")
		}
		go func() { callbacks.Close(&mu, &timers); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("close returned while a drain was blocked")
		default:
		}
		close(release)
		<-done
		if len(timers) != 0 {
			t.Fatal("close left timers behind")
		}
	})
}

func TestHoldCallbacksFencesStaleCallback(t *testing.T) {
	t.Run("stop_locked_beats_fired_callback", func(t *testing.T) {
		var mu sync.Mutex
		var callbacks HoldCallbacks
		timers := HoldTimers{}
		fired := make(chan int, 2)

		mu.Lock()
		callbacks.ScheduleLocked(&mu, timers, "conv", 15*time.Millisecond, func() { fired <- 1 })
		stale := timers["conv"]
		// Hold mu until the timer fires and its callback queues on mu.Lock(), then cancel under mu.
		<-time.After(35 * time.Millisecond)
		if stale.timer.Stop() {
			mu.Unlock()
			t.Fatal("expected timer to have already fired while mu was held")
		}
		timers.StopLocked("conv")
		mu.Unlock()

		callbacks.Close(&mu, &timers)
		select {
		case got := <-fired:
			t.Fatalf("cancelled callback fired after StopLocked: %d", got)
		default:
		}
	})

	t.Run("reschedule_beats_fired_callback", func(t *testing.T) {
		var mu sync.Mutex
		var callbacks HoldCallbacks
		timers := HoldTimers{}
		fired := make(chan int, 2)

		mu.Lock()
		callbacks.ScheduleLocked(&mu, timers, "conv", 15*time.Millisecond, func() { fired <- 1 })
		stale := timers["conv"]
		<-time.After(35 * time.Millisecond)
		if stale.timer.Stop() {
			mu.Unlock()
			t.Fatal("expected initial timer to have already fired while mu was held")
		}
		callbacks.ScheduleLocked(&mu, timers, "conv", time.Hour, func() { fired <- 2 })
		replacement := timers["conv"]
		mu.Unlock()

		select {
		case got := <-fired:
			t.Fatalf("superseded callback fired after ScheduleLocked replaced it: %d", got)
		case <-time.After(40 * time.Millisecond):
		}
		mu.Lock()
		preserved := timers["conv"] == replacement
		mu.Unlock()
		if !preserved {
			t.Fatal("replacement timer was removed from index")
		}
		callbacks.Close(&mu, &timers)
	})

	t.Run("close_beats_fired_callback", func(t *testing.T) {
		var mu sync.Mutex
		var callbacks HoldCallbacks
		timers := HoldTimers{}
		fired := make(chan int, 2)

		mu.Lock()
		callbacks.ScheduleLocked(&mu, timers, "conv", 20*time.Millisecond, func() { fired <- 1 })
		stale := timers["conv"]
		// Queue Close on mu before the timer fires so Close acquires mu ahead of the fired callback.
		closeEntered, closeDone := make(chan struct{}), make(chan struct{})
		go func() {
			close(closeEntered)
			callbacks.Close(&mu, &timers)
			close(closeDone)
		}()
		<-closeEntered
		<-time.After(5 * time.Millisecond)
		<-time.After(35 * time.Millisecond)
		if stale.timer.Stop() {
			mu.Unlock()
			<-closeDone
			t.Fatal("expected timer to have already fired while mu was held")
		}
		mu.Unlock()
		<-closeDone

		select {
		case got := <-fired:
			t.Fatalf("stale callback fired after Close: %d", got)
		default:
		}
	})
}
