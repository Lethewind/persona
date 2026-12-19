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
