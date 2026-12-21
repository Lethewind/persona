package termhost

import (
	"encoding/base64"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

func TestFrameGateFlushDrainsWithoutDanglingTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
		inSend1 := make(chan struct{})
		release1 := make(chan struct{})
		inSend2 := make(chan struct{})
		release2 := make(chan struct{})

		var mu sync.Mutex
		var sent []string
		g := &FrameGate{minGap: 50 * time.Millisecond, send: func(f host.Frame) {
			raw, _ := base64.StdEncoding.DecodeString(f.Data)
			s := string(raw)
			mu.Lock()
			sent = append(sent, s)
			mu.Unlock()
			switch s {
			case "F1":
				close(inSend1)
				<-release1
			case "F2":
				close(inSend2)
				<-release2
			}
		}}

		g.Put(host.Frame{Full: true, Data: b("F1")})
		<-inSend1
		g.Put(host.Frame{Data: b("F2")})
		close(release1)
		synctest.Wait() // deliver("F1") finished within minGap and armed timer for "F2"

		flushed := make(chan struct{})
		go func() {
			g.Flush()
			close(flushed)
		}()
		<-inSend2
		// A frame arrives while flush is delivering "F2".
		g.Put(host.Frame{Data: b("F3")})
		close(release2)
		<-flushed

		mu.Lock()
		got := append([]string(nil), sent...)
		mu.Unlock()
		if want := []string{"F1", "F2", "F3"}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("after flush returned: sent = %v, want %v (dangling pending frame/timer left behind)", got, want)
		}
		g.mu.Lock()
		hasTimer := g.timer != nil
		hasPending := g.pending != nil
		g.mu.Unlock()
		if hasTimer || hasPending {
			t.Fatalf("flush left dangling state: timer=%v pending=%v", hasTimer, hasPending)
		}
	})
}

func TestFrameGateCloseAndDiscardRejectLatePutsAndStaleTimers(t *testing.T) {
	const gap = 50 * time.Millisecond

	synctest.Test(t, func(t *testing.T) {
		b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
		var mu sync.Mutex
		var sent []string
		g := &FrameGate{minGap: gap, send: func(f host.Frame) {
			raw, _ := base64.StdEncoding.DecodeString(f.Data)
			mu.Lock()
			sent = append(sent, string(raw))
			mu.Unlock()
		}}

		g.Put(host.Frame{Full: true, Data: b("A")})
		synctest.Wait()
		g.Put(host.Frame{Data: b("B")}) // buffered behind timer
		g.mu.Lock()
		staleGen := g.timerGen
		g.mu.Unlock()

		// Manual flush drains B and invalidates staleGen.
		g.Flush()
		// Buffer C behind a new timer (50ms).
		g.Put(host.Frame{Data: b("C")})
		// A late callback from the invalidated timer generation must not flush C early.
		g.onTimer(staleGen)
		mu.Lock()
		gotBefore := append([]string(nil), sent...)
		mu.Unlock()
		if want := []string{"A", "B"}; fmt.Sprint(gotBefore) != fmt.Sprint(want) {
			t.Fatalf("stale timer flushed C early: sent = %v, want %v", gotBefore, want)
		}

		// Close drains C and permanently rejects later puts and timers.
		g.Close()
		g.Put(host.Frame{Data: b("LATE")})
		<-time.After(2 * gap)
		synctest.Wait()

		mu.Lock()
		gotAfter := append([]string(nil), sent...)
		mu.Unlock()
		if want := []string{"A", "B", "C"}; fmt.Sprint(gotAfter) != fmt.Sprint(want) {
			t.Fatalf("after close: sent = %v, want %v", gotAfter, want)
		}

		// Discard drops buffered frames without sending them and cancels pending timers.
		var discarded []string
		g2 := &FrameGate{minGap: gap, send: func(f host.Frame) {
			raw, _ := base64.StdEncoding.DecodeString(f.Data)
			mu.Lock()
			discarded = append(discarded, string(raw))
			mu.Unlock()
		}}
		g2.Put(host.Frame{Full: true, Data: b("X")})
		synctest.Wait()
		g2.Put(host.Frame{Data: b("DROP")})
		g2.Discard()
		g2.Put(host.Frame{Data: b("AFTER_DISCARD")})
		<-time.After(2 * gap)
		synctest.Wait()

		mu.Lock()
		gotDiscarded := append([]string(nil), discarded...)
		mu.Unlock()
		if want := []string{"X"}; fmt.Sprint(gotDiscarded) != fmt.Sprint(want) {
			t.Fatalf("after discard: sent = %v, want %v", gotDiscarded, want)
		}
	})
}

func TestFrameGateInFlightCloseAndDiscard(t *testing.T) {
	b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	t.Run("close_while_busy_drains_pending_immediately", func(t *testing.T) {
		inSend1 := make(chan struct{})
		release1 := make(chan struct{})
		var mu sync.Mutex
		var sent []string
		g := &FrameGate{minGap: time.Hour, send: func(f host.Frame) {
			raw, _ := base64.StdEncoding.DecodeString(f.Data)
			s := string(raw)
			mu.Lock()
			sent = append(sent, s)
			mu.Unlock()
			if s == "F1" {
				close(inSend1)
				<-release1
			}
		}}

		g.Put(host.Frame{Full: true, Data: b("F1")})
		<-inSend1
		g.Put(host.Frame{Data: b("F2")})

		closed := make(chan struct{})
		go func() {
			g.Close()
			close(closed)
		}()

		// Wait deterministically until close() has acquired g.mu and marked g.closed = true.
		for {
			g.mu.Lock()
			isClosed := g.closed
			g.mu.Unlock()
			if isClosed {
				break
			}
			runtime.Gosched()
		}
		select {
		case <-closed:
			t.Fatal("close() returned while F1 was still in flight")
		default:
		}

		// A concurrent put arriving after close() started must be ignored.
		g.Put(host.Frame{Data: b("F3")})
		close(release1)
		<-closed

		mu.Lock()
		got := append([]string(nil), sent...)
		mu.Unlock()
		if want := []string{"F1", "F2"}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("sent = %v, want %v", got, want)
		}
		g.mu.Lock()
		hasTimer, hasPending := g.timer != nil, g.pending != nil
		g.mu.Unlock()
		if hasTimer || hasPending {
			t.Fatalf("close while busy left dangling state: timer=%v pending=%v", hasTimer, hasPending)
		}
	})

	t.Run("discard_while_busy_drops_pending_without_timer", func(t *testing.T) {
		inSend1 := make(chan struct{})
		release1 := make(chan struct{})
		var mu sync.Mutex
		var sent []string
		g := &FrameGate{minGap: time.Hour, send: func(f host.Frame) {
			raw, _ := base64.StdEncoding.DecodeString(f.Data)
			s := string(raw)
			mu.Lock()
			sent = append(sent, s)
			mu.Unlock()
			if s == "F1" {
				close(inSend1)
				<-release1
			}
		}}

		g.Put(host.Frame{Full: true, Data: b("F1")})
		<-inSend1
		g.Put(host.Frame{Data: b("F2")})

		discarded := make(chan struct{})
		go func() {
			g.Discard()
			close(discarded)
		}()

		// Wait deterministically until discard() has marked g.closed and cleared g.pending.
		for {
			g.mu.Lock()
			doneMarking := g.closed && g.pending == nil
			g.mu.Unlock()
			if doneMarking {
				break
			}
			runtime.Gosched()
		}
		select {
		case <-discarded:
			t.Fatal("discard() returned while F1 was still in flight")
		default:
		}

		g.Put(host.Frame{Data: b("F3")})
		close(release1)
		<-discarded

		mu.Lock()
		got := append([]string(nil), sent...)
		mu.Unlock()
		if want := []string{"F1"}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("sent = %v, want %v", got, want)
		}
		g.mu.Lock()
		hasTimer, hasPending := g.timer != nil, g.pending != nil
		g.mu.Unlock()
		if hasTimer || hasPending {
			t.Fatalf("discard while busy left dangling state: timer=%v pending=%v", hasTimer, hasPending)
		}
	})
}

type fakeTermControl struct {
	done    chan struct{}
	once    sync.Once
	onClose func()
}
