package writerlease

import (
	"context"
	"errors"
	"testing"
)

// One reclaim check at a time, the loss handler at most once, and a handler that can be taken away.
func TestWatch(t *testing.T) {
	var w Watch
	if w.OnLost() != nil {
		t.Fatal("the zero Watch has a handler")
	}
	if !w.BeginReclaim() || w.BeginReclaim() {
		t.Fatal("a second reclaim check started while one ran")
	}
	w.EndReclaim()
	if !w.BeginReclaim() {
		t.Fatal("no reclaim check after the last one ended")
	}
	calls := 0
	w.SetOnLost(func() { calls++ })
	for range 3 {
		w.LostOnce(w.OnLost())
	}
	if calls != 1 {
		t.Fatalf("the loss handler ran %d times, want once", calls)
	}
	w.SetOnLost(nil)
	if w.OnLost() != nil {
		t.Fatal("SetOnLost(nil) kept the handler")
	}
}

type fence struct{ ctx context.Context }

func (f fence) Context() context.Context { return f.ctx }

// Without a fence a send is never held back; with one, Held is the fence's context until the fence is taken away.
func TestWatchHeld(t *testing.T) {
	var w Watch
	if w.Held().Done() != nil {
		t.Fatal("the zero Watch's Held can end")
	}
	gone, end := context.WithCancel(t.Context())
	end()
	w.SetFence(fence{gone})
	if w.Held().Err() == nil {
		t.Fatal("Held did not end with the fence's context")
	}
	w.SetFence(nil)
	if w.Held().Done() != nil {
		t.Fatal("SetFence(nil) kept the fence")
	}
}

// A bound context ends with the fence's cause when the fence ends, also while a send runs in it; one bound after the
// fence ended is ended already; done ends it and lets go of the fence; without a fence it ends only with its parent.
func TestWatchBind(t *testing.T) {
	var w Watch
	free, done := w.Bind(t.Context())
	if free.Err() != nil {
		t.Fatal("a context bound without a fence ended")
	}
	done()
	if free.Err() == nil {
		t.Fatal("done did not end the bound context")
	}

	held, end := context.WithCancelCause(t.Context())
	w.SetFence(fence{held})
	sending, done := w.Bind(t.Context())
	defer done()
	if sending.Err() != nil {
		t.Fatal("a context bound to a live fence ended")
	}
	lost := errors.New("writer lease lost")
	end(lost)
	<-sending.Done()
	if !errors.Is(context.Cause(sending), lost) {
		t.Fatalf("the bound context's cause %v, want the fence's %v", context.Cause(sending), lost)
	}
	late, lateDone := w.Bind(t.Context())
	defer lateDone()
	if !errors.Is(context.Cause(late), lost) {
		t.Fatalf("a context bound after the fence ended: %v, want it ended with the fence's cause", context.Cause(late))
	}

	again, endAgain := context.WithCancel(t.Context())
	defer endAgain()
	w.SetFence(fence{again})
	kept, keptDone := w.Bind(t.Context())
	keptDone()
	endAgain()
	if !errors.Is(context.Cause(kept), context.Canceled) {
		t.Fatalf("a context that let go of its fence ended with %v, want only its own end", context.Cause(kept))
	}
}
