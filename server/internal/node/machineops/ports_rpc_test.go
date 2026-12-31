package machineops

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"pgregory.net/rapid"
)

type blockingLinks struct {
	gate       *ScreenLinks
	endEntered chan struct{}
	endRelease chan struct{}
	opened     atomic.Int32
	unlocked   atomic.Int32
}

func (b *blockingLinks) checkLocked() {
	if b.gate != nil && b.gate.mu.TryLock() {
		b.unlocked.Add(1)
		b.gate.mu.Unlock()
	}
}

func (b *blockingLinks) Get(string) screenport.Session { return nil }

func (b *blockingLinks) Open(_ string, rfb io.ReadWriteCloser) io.ReadWriteCloser {
	b.checkLocked()
	b.opened.Add(1)
	return rfb
}

func (b *blockingLinks) EndAll() {
	b.checkLocked()
	if b.endEntered != nil {
		close(b.endEntered)
	}
	if b.endRelease != nil {
		<-b.endRelease
	}
}

func (b *blockingLinks) Len() int { return int(b.opened.Load()) }

func TestScreenLinksOpenSerializesWithEndAll(t *testing.T) {
	raw := &blockingLinks{
		endEntered: make(chan struct{}),
		endRelease: make(chan struct{}),
	}
	var gate ScreenLinks
	raw.gate = &gate
	gate.Set(raw)
	var on atomic.Bool
	on.Store(true)

	endDone := make(chan struct{})
	go func() {
		defer close(endDone)
		on.Store(false)
		gate.EndAll()
	}()
	<-raw.endEntered

	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	openDone := make(chan bool, 1)
	go func() {
		_, ok := gate.Open(func() bool {
			raw.checkLocked()
			return on.Load()
		}, "pair-1", a)
		openDone <- ok
	}()

	close(raw.endRelease)
	<-endDone
	if ok := <-openDone; ok || raw.opened.Load() != 0 || raw.unlocked.Load() != 0 {
		t.Fatalf("Open admitted after EndAll: ok=%v opened=%d unlocked=%d", ok, raw.opened.Load(), raw.unlocked.Load())
	}
}

func TestRapidScreenLinksSerializesAdmissionAndEndAll(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(1, 16).Draw(rt, "count")
		mask := rapid.Uint64().Draw(rt, "enabled")
		var gate ScreenLinks
		raw := &blockingLinks{gate: &gate}
		gate.Set(raw)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wantOpens := 0
		for i := range count {
			end := i%4 == 0
			enabled := mask&(1<<i) != 0
			if !end && enabled {
				wantOpens++
			}
			wg.Add(1)
			go func(end, enabled bool) {
				defer wg.Done()
				<-start
				if end {
					gate.EndAll()
					return
				}
				_, _ = gate.Open(func() bool {
					raw.checkLocked()
					return enabled
				}, "pair-1", nil)
			}(end, enabled)
		}
		close(start)
		wg.Wait()
		if got := raw.unlocked.Load(); got != 0 {
			rt.Fatalf("admission or EndAll ran outside the gate lock %d times", got)
		}
		if got := raw.opened.Load(); got != int32(wantOpens) {
			rt.Fatalf("opens = %d, want %d", got, wantOpens)
		}
	})
}
