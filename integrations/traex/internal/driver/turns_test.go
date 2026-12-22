package driver

import (
	"context"
	"testing"
	"time"
)

func TestTurnTrackerWaitAfterComplete(t *testing.T) {
	tr := newTurnTracker()
	tr.register("t1")
	tr.complete("t1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !tr.wait(ctx, "t1") {
		t.Fatal("wait must return true after complete")
	}
}

func TestTurnTrackerCompleteBeforeRegister(t *testing.T) {
	tr := newTurnTracker()
	// Completion notification wins the race against the StartTurn response.
	tr.complete("early")
	tr.register("early")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !tr.wait(ctx, "early") {
		t.Fatal("early completion must still settle the later wait")
	}
}

func TestTurnTrackerWaitTimeout(t *testing.T) {
	tr := newTurnTracker()
	tr.register("hung")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if tr.wait(ctx, "hung") {
		t.Fatal("wait must report false on timeout")
	}
}

func TestTurnTrackerUnknownTurnSettled(t *testing.T) {
	tr := newTurnTracker()
	ctx := context.Background()
	if !tr.wait(ctx, "never-registered") {
		t.Fatal("unknown turn is treated as already settled")
	}
}

func TestTurnTrackerConcurrent(t *testing.T) {
	tr := newTurnTracker()
	const n = 64
	done := make(chan bool, n)
	for i := 0; i < n; i++ {
		id := "turn-" + string(rune('a'+i%26)) + "-" + itoaTest(i)
		tr.register(id)
		go func(id string) {
			time.Sleep(time.Millisecond)
			tr.complete(id)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			done <- tr.wait(ctx, id)
		}(id)
	}
	for i := 0; i < n; i++ {
		if !<-done {
			t.Fatal("concurrent turn did not settle")
		}
	}
}

func TestTurnTrackerGenerationIsolationAndLateRegistration(t *testing.T) {
	tr := newTurnTracker()
	tr.registerGen(1, "turn-gen1")
	tr.registerGen(2, "turn-gen2")

	// Closing generation 1 settles turn-gen1 without disturbing generation 2.
	tr.closeGeneration(1)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if !tr.wait(ctx, "turn-gen1") {
		t.Fatal("generation 1 turn did not settle on closeGeneration(1)")
	}
	if tr.quiet() {
		t.Fatal("closeGeneration(1) prematurely settled active generation 2 turn")
	}
	if tr.wait(ctx, "turn-gen2") {
		t.Fatal("generation 2 turn must still be active after closeGeneration(1)")
	}

	// Late registration for dead generation 1 settles immediately without
	// disturbing generation 2 or wedging quiet() once generation 2 finishes.
	tr.registerGen(1, "turn-gen1-late")
	waitLateCtx, waitLateCancel := context.WithTimeout(context.Background(), time.Second)
	defer waitLateCancel()
	if !tr.wait(waitLateCtx, "turn-gen1-late") {
		t.Fatal("late registration for closed generation 1 did not settle immediately")
	}

	tr.complete("turn-gen2")
	if !tr.quiet() {
		t.Fatal("turnTracker stayed non-quiet after generation 2 completed and dead generation 1 had a late registration")
	}
}

func TestTurnTrackerGenerationReuseOfTurnID(t *testing.T) {
	tr := newTurnTracker()
	tr.registerGen(1, "turn-1")
	tr.closeGeneration(1)

	// A replacement app-server generation reusing the same turn ID must track
	// an active signal rather than inheriting the closed signal from generation 1.
	tr.registerGen(2, "turn-1")
	if tr.quiet() {
		t.Fatal("replacement generation reusing turn-1 must not start quiet")
	}
	tr.complete("turn-1")
	if !tr.quiet() {
		t.Fatal("replacement generation turn-1 should settle on complete")
	}
}

func itoaTest(i int) string {
	if i == 0 {
		return "0"
	}
	var b [12]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(b[pos:])
}
