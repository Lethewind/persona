package termhost

import (
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

func TestFrameGateMergesBurstsOnly(t *testing.T) {
	const gap = 40 * time.Millisecond
	var mu sync.Mutex
	var sent []host.Frame
	var at []time.Time
	sentCh := make(chan struct{}, 16)
	g := &FrameGate{minGap: gap, send: func(f host.Frame) {
		mu.Lock()
		sent = append(sent, f)
		at = append(at, time.Now())
		mu.Unlock()
		select {
		case sentCh <- struct{}{}:
		default:
		}
	}}
	b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	start := time.Now()

	// After a quiet spell: at once. Then a burst: held, merged.
	g.Put(host.Frame{Full: true, Data: b("F")})
	g.Put(host.Frame{Data: b("a")})
	g.Put(host.Frame{Data: b("b")})
	// Wait for the first frame and the merged burst to go out (signalled by the
	// send callback, not a fixed poll), then wait until three gaps past the burst
	// so the next burst starts from a genuinely quiet spell.
	for i := 0; i < 2; i++ {
		select {
		case <-sentCh:
		case <-time.After(5 * time.Second):
			mu.Lock()
			n := len(at)
			mu.Unlock()
			t.Fatalf("the burst never went out (sent %d)", n)
		}
	}
	mu.Lock()
	last := at[len(at)-1]
	mu.Unlock()
	if d := time.Until(last.Add(3 * gap)); d > 0 {
		<-time.After(d)
	}
	// Quiet again: at once. Then held, and a whole frame replaces the diffs before it; the last size wins.
	g.Put(host.Frame{Data: b("c")})
	g.Put(host.Frame{Data: b("d")})
	g.Put(host.Frame{Full: true, Width: 90, Data: b("G")})
	g.Put(host.Frame{Width: 91, Data: b("e")})
	g.Flush() // the stream ended: what is held goes now

	mu.Lock()
	defer mu.Unlock()
	var got []string
	for _, f := range sent {
		d, _ := base64.StdEncoding.DecodeString(f.Data)
		got = append(got, fmt.Sprintf("%v:%s", f.Full, d))
	}
	if want := []string{"true:F", "false:ab", "false:c", "true:Ge"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("sent %v, want %v", got, want)
	}
	if at[0].Sub(start) > gap/2 || at[2].Sub(at[1]) < 3*gap {
		t.Fatalf("first frames held: %v, then %v", at[0].Sub(start), at[2].Sub(at[1]))
	}
	if gap := at[1].Sub(at[0]); gap < 35*time.Millisecond {
		t.Fatalf("burst went out %v after the frame before it", gap)
	}
	if sent[3].Width != 91 {
		t.Fatalf("merged frame keeps the last size: %+v", sent[3])
	}
}

// A slow link: while a frame is being written, herdr's reader is not held up; what comes meanwhile merges and goes
// next, in order, and once it outgrows a whole screen a whole frame is asked for instead.
func TestFrameGateWhileTheLinkIsBusy(t *testing.T) {
	b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	release := make(chan struct{})
	refreshCh := make(chan struct{}, 1)
	var mu sync.Mutex
	var sent []string
	refreshes := 0
	g := &FrameGate{minGap: time.Millisecond, send: func(f host.Frame) {
		d, _ := base64.StdEncoding.DecodeString(f.Data)
		mu.Lock()
		first := len(sent) == 0
		sent = append(sent, fmt.Sprintf("%v:%d:%.6s", f.Full, len(d), d))
		mu.Unlock()
		if first {
			<-release // the link takes its time over the first one
		}
	}, refresh: func() {
		mu.Lock()
		refreshes++
		mu.Unlock()
		select {
		case refreshCh <- struct{}{}:
		default:
		}
	}}

	g.Put(host.Frame{Full: true, Data: b("FIRST")})
	done := make(chan struct{})
	go func() {
		// None of these may wait for the link.
		g.Put(host.Frame{Data: b("ab")})
		g.Put(host.Frame{Data: b("cd")})
		big := strings.Repeat("x", GateBudget)
		g.Put(host.Frame{Data: b(big)}) // past the budget: one refresh
		g.Put(host.Frame{Data: b(big)})
		g.Put(host.Frame{Full: true, Data: b("WHOLE")}) // herdr's answer drops the diffs it covers
		g.Put(host.Frame{Data: b("ef")})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("put waited for the link")
	}
	select {
	case <-refreshCh: // refresh runs on its own goroutine
	case <-time.After(5 * time.Second):
		t.Fatal("the whole-frame refresh never ran")
	}
	close(release)
	g.Flush()
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"true:5:FIRST", "true:7:WHOLEe"}; fmt.Sprint(sent) != fmt.Sprint(want) {
		t.Fatalf("sent %v, want %v", sent, want)
	}
	if refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", refreshes)
	}
}

// The stream's end waits for the frame on the wire and sends what is held before the caller says the stream ended.
func TestFrameGateFlushWaitsForTheLink(t *testing.T) {
	b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	release := make(chan struct{})
	var mu sync.Mutex
	var sent []string
	g := &FrameGate{minGap: time.Hour, send: func(f host.Frame) { // nothing goes out on a timer here
		d, _ := base64.StdEncoding.DecodeString(f.Data)
		mu.Lock()
		first := len(sent) == 0
		sent = append(sent, string(d))
		mu.Unlock()
		if first {
			<-release
		}
	}}
	g.Put(host.Frame{Full: true, Data: b("A")})
	g.Put(host.Frame{Data: b("b")})
	flushed := make(chan struct{})
	go func() { g.Flush(); close(flushed) }()
	select {
	case <-flushed:
		t.Fatal("flush returned while a frame was still on the wire")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-flushed:
	case <-time.After(5 * time.Second):
		t.Fatal("flush never returned")
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(sent) != fmt.Sprint([]string{"A", "b"}) {
		t.Fatalf("sent %v", sent)
	}
}
