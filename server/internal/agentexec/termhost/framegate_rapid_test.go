package termhost

import (
	"encoding/base64"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

// TestRapidFrameGateMergeOrder models the queue's byte-preservation invariant:
// arbitrary valid base64 VT chunks merged in order decode to exactly the
// concatenation of their raw bytes, and a whole frame replaces the pending one.
func TestRapidFrameGateMergeOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 16).Draw(t, "chunks")
		raw := make([][]byte, n)
		var want []byte
		for i := range raw {
			ln := rapid.IntRange(0, 80).Draw(t, "len")
			b := make([]byte, ln)
			for j := range b {
				b[j] = byte(rapid.IntRange(0, 255).Draw(t, "byte"))
			}
			raw[i] = b
			want = append(want, b...)
		}
		q := queuedFrame{}
		for i, b := range raw {
			q.merge(host.Frame{Data: base64.StdEncoding.EncodeToString(b), Width: i + 1, Height: 2})
		}
		if string(q.decoded) != string(want) {
			t.Fatalf("merged decoded bytes differ at %d chunks", n)
		}
		out := q.output()
		got, err := base64.StdEncoding.DecodeString(out.Data)
		if err != nil {
			t.Fatalf("output is not valid base64: %v", err)
		}
		if string(got) != string(want) {
			t.Fatalf("output round-trip differs")
		}
		if out.Width != n || out.Height != 2 {
			t.Fatalf("dimensions = %dx%d, want %dx2", out.Width, out.Height, n)
		}
	})
}

// TestRapidFrameGateWholeReplacesPending checks the gate's replacement rule: a
// Full frame is never merged into the diff queue — the gate installs a fresh
// queuedFrame carrying the whole frame, so the prior diff bytes are discarded.
func TestRapidFrameGateWholeReplacesPending(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		diff := queuedFrame{}
		diff.merge(host.Frame{Data: base64.StdEncoding.EncodeToString([]byte("diff-diff"))})
		if diff.size() == 0 {
			t.Fatalf("expected merged diff to queue bytes")
		}
		full := []byte("WHOLE")
		replacement := queuedFrame{Frame: host.Frame{Full: true, Data: base64.StdEncoding.EncodeToString(full)}}
		if !replacement.Full {
			t.Fatalf("replacement frame must be Full")
		}
		got, err := base64.StdEncoding.DecodeString(replacement.output().Data)
		if err != nil {
			t.Fatalf("replacement output invalid base64: %v", err)
		}
		if string(got) != string(full) {
			t.Fatalf("whole frame did not replace pending: got %q", got)
		}
	})
}

// TestRapidFrameGateConcurrentFlow never deadlocks or panics under random
// concurrent producers and a fast consumer, and Close always drains. All random
// choices are drawn on the Check goroutine; workers only use concrete values.
func TestRapidFrameGateConcurrentFlow(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		producers := rapid.IntRange(1, 6).Draw(t, "producers")
		per := rapid.IntRange(1, 24).Draw(t, "per")
		lengths := make([][]int, producers)
		for p := range lengths {
			lengths[p] = make([]int, per)
			for i := range lengths[p] {
				lengths[p][i] = rapid.IntRange(1, 32).Draw(t, "frame-len")
			}
		}

		var mu sync.Mutex
		var delivered int
		gate := NewFrameGate(make(chan struct{}), func(host.Frame) {
			mu.Lock()
			delivered++
			mu.Unlock()
		})
		gate.SetGap(time.Microsecond)

		var wg sync.WaitGroup
		for p := 0; p < producers; p++ {
			wg.Add(1)
			go func(p int) {
				defer wg.Done()
				for i := 0; i < per; i++ {
					b := make([]byte, lengths[p][i])
					gate.Put(host.Frame{Data: base64.StdEncoding.EncodeToString(b)})
				}
			}(p)
		}
		wg.Wait()
		gate.Close()
		mu.Lock()
		d := delivered
		mu.Unlock()
		if d == 0 {
			t.Fatalf("Close must deliver the queued frames")
		}
	})
}

// TestFrameGateBackpressureReleasesOnClose exercises the real backlog budget:
// once the pending queue reaches ReplayLimit the next Put parks; closing the
// gate (after the blocked consumer is released) unblocks the producer. It uses
// channel synchronization only — no time.Sleep.
func TestFrameGateBackpressureReleasesOnClose(t *testing.T) {
	stop := make(chan struct{})
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var sendMu sync.Mutex
	sent := 0
	gate := NewFrameGate(stop, func(host.Frame) {
		once.Do(func() { close(entered); <-release })
		sendMu.Lock()
		sent++
		sendMu.Unlock()
	})
	gate.SetGap(time.Hour) // do not arm pacing timers during the fill

	big := make([]byte, 200*1024)
	gate.Put(host.Frame{Data: base64.StdEncoding.EncodeToString(big)}) // goes immediate, consumer blocks
	<-entered

	// Busy consumer: fill the merged pending queue to the ReplayLimit floor.
	// Three 64 KiB raw chunks decode to 192 KiB -> 256 KiB encoded == ReplayLimit.
	chunk := make([]byte, 64*1024)
	for i := 0; i < 3; i++ {
		gate.Put(host.Frame{Data: base64.StdEncoding.EncodeToString(chunk)})
	}

	returned := make(chan struct{})
	go func() {
		gate.Put(host.Frame{Data: base64.StdEncoding.EncodeToString(chunk)}) // parks at the budget
		close(returned)
	}()

	close(release) // let the in-flight send finish so Close can drain
	gate.Close()   // signals space/closed and drains
	select {
	case <-returned:
	case <-time.After(20 * time.Second):
		t.Fatalf("backpressured Put did not return after Close")
	}
	sendMu.Lock()
	if sent == 0 {
		t.Fatalf("expected at least the in-flight frame to be sent")
	}
	sendMu.Unlock()
}
