package sessionexec

import (
	"runtime"
	"testing"
	"time"
)

// Work that gives way to input waits for a brief holder of the lock, but never goes ahead of an input (#35565).
func TestTakeIdleWaitsForTheLockButGivesWayToInput(t *testing.T) {
	var d Directory
	held := d.Writes().Take("s") // a reader holding the lock for a moment
	got := make(chan bool, 1)
	go func() {
		release, ok := d.TakeIdle("s")
		if ok {
			release()
		}
		got <- ok
	}()
	select {
	case ok := <-got:
		t.Fatalf("TakeIdle returned %t while the lock was held", ok)
	case <-time.After(50 * time.Millisecond):
	}
	held()
	if !<-got {
		t.Fatal("TakeIdle refused once the lock was free and no input was pending")
	}

	finish := d.Input().Arrive("s") // an input on its way
	if release, ok := d.TakeIdle("s"); ok {
		release()
		t.Fatal("TakeIdle went ahead of a pending input")
	}
	finish()

	held = d.Writes().Take("s")
	holder := d.Writes().tailOf("s")
	go func() {
		release, ok := d.TakeIdle("s")
		if ok {
			release()
		}
		got <- ok
	}()
	for deadline := time.Now().Add(5 * time.Second); d.Writes().tailOf("s") == holder; runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatal("TakeIdle never queued for the lock")
		}
	}
	finish = d.Input().Arrive("s") // arrives while TakeIdle waits for the lock
	held()
	if <-got {
		t.Fatal("TakeIdle kept the lock although an input arrived while it waited")
	}
	finish()
}
