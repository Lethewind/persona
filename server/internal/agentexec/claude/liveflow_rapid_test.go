package claude

import (
	"strconv"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestLiveTrackerPushRunsUnderOrderingLock is a deterministic interleaving
// proof: while an emit push is blocked inside the callback, Emit must still hold
// the ordering mutex. If the lock were released before push (the regression
// where a late emit's wire write could overtake endLive's null), TryLock would
// succeed here.
func TestLiveTrackerPushRunsUnderOrderingLock(t *testing.T) {
	tr := &LiveTracker{}
	entered := make(chan struct{})
	release := make(chan struct{})
	var dmu sync.Mutex
	var delivered []*proto.SessionLive

	push := func(l *proto.SessionLive) {
		if l != nil {
			close(entered)
			<-release // hold the push open while the ordering lock is held
		}
		dmu.Lock()
		delivered = append(delivered, l)
		dmu.Unlock()
	}

	done := make(chan struct{})
	go func() {
		tr.Emit(&proto.SessionLive{Verb: "working", At: "a"}, push)
		close(done)
	}()
	<-entered

	if tr.mu.TryLock() {
		tr.mu.Unlock()
		close(release)
		<-done
		t.Fatal("Emit released the ordering lock before its push returned; a terminal null can overtake a late emit")
	}

	close(release)
	<-done

	tr.End(push)

	dmu.Lock()
	got := append([]*proto.SessionLive(nil), delivered...)
	dmu.Unlock()
	if len(got) != 2 {
		t.Fatalf("delivered %d frames, want emit then terminal null: %#v", len(got), got)
	}
	if got[0] == nil || got[0].Verb != "working" {
		t.Fatalf("first frame = %#v, want the working emit", got[0])
	}
	if got[1] != nil {
		t.Fatalf("last frame = %#v, want terminal null", got[1])
	}
}

// TestLiveTrackerEndNullIsLastFrame hammers emits concurrently with the terminal
// end under -race. The ordering lock guarantees the terminal null, when sent,
// is the final frame and no emit is pushed after it.
func TestLiveTrackerEndNullIsLastFrame(t *testing.T) {
	for iter := 0; iter < 200; iter++ {
		tr := &LiveTracker{}
		var mu sync.Mutex
		var frames []int // 1 = emit, -1 = terminal null
		push := func(l *proto.SessionLive) {
			mu.Lock()
			if l == nil {
				frames = append(frames, -1)
			} else {
				frames = append(frames, 1)
			}
			mu.Unlock()
		}

		// Establish a last frame so End has a null to send.
		tr.Emit(&proto.SessionLive{Verb: "working", At: "0"}, push)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 64; i++ {
				tr.Emit(&proto.SessionLive{Verb: "working", At: strconv.Itoa(i)}, push)
			}
		}()
		go func() {
			defer wg.Done()
			tr.End(push)
		}()
		wg.Wait()

		mu.Lock()
		last := 0
		if len(frames) > 0 {
			last = frames[len(frames)-1]
		}
		// Any terminal null is the last frame; once it is sent no emit follows.
		sawNull := false
		for _, f := range frames {
			if f == -1 {
				sawNull = true
			} else if sawNull {
				mu.Unlock()
				t.Fatalf("emit pushed after terminal null in iter %d: %v", iter, frames)
			}
		}
		mu.Unlock()
		if sawNull && last != -1 {
			t.Fatalf("terminal null not last in iter %d: %v", iter, frames)
		}
	}
}
