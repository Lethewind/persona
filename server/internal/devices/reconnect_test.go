package devices

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRequestedReconnectPreservesRealFailureBackoff(t *testing.T) {
	oldRetry := pathRetry
	pathRetry = time.Second
	t.Cleanup(func() { pathRetry = oldRetry })
	d := newTestDevices(t)
	d.jitterFn = func(max time.Duration) time.Duration { return max }
	n := &testNode{}
	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh"})
	p := cfgPath(m)
	var failDial atomic.Bool
	dialed := make(chan pathHealth, 8)
	m.dialNode = func(ctx context.Context) (net.Conn, error) {
		if failDial.Load() {
			return nil, errors.New("dial failed")
		}
		d.fleet.mu.Lock()
		h := *d.fleet.healthLocked(p.key)
		d.fleet.mu.Unlock()
		dialed <- h
		return n.dial(ctx)
	}
	d.addEntry(m)
	runMachine(t, m)
	connected := func() *rpc.Peer {
		t.Helper()
		select {
		case h := <-dialed:
			if h.fails != 0 || !h.failUntil.IsZero() || h.err != "" {
				t.Fatalf("requested reconnect penalized the path: %+v", h)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("requested reconnect did not dial")
		}
		eventually(t, 5*time.Second, "connected", func() bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			return m.peer != nil && m.peer.Err() == nil && m.online
		})
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.peer
	}
	peer := connected()
	for range 3 {
		previous := peer
		m.reconnect()
		peer = connected()
		if peer == previous {
			t.Fatal("reconnect reused the closed peer")
		}
	}

	// Repeated requested reconnects must not exempt the next disconnect or failed dial.
	failDial.Store(true)
	before := time.Now()
	peer.Close(io.ErrUnexpectedEOF)
	for want := 1; want <= 2; want++ {
		eventually(t, 5*time.Second, "real failure recorded", func() bool {
			d.fleet.mu.Lock()
			defer d.fleet.mu.Unlock()
			return d.fleet.healthLocked(p.key).fails == want
		})
		d.fleet.mu.Lock()
		h := *d.fleet.healthLocked(p.key)
		d.fleet.mu.Unlock()
		backoff := time.Second << want
		if h.failUntil.Before(before.Add(backoff)) || h.failUntil.After(time.Now().Add(backoff)) || h.err == "" {
			t.Fatalf("failure %d lost its exponential backoff: %+v", want, h)
		}
		if chosen, wait := d.choosePath(m); chosen != nil || wait <= 0 {
			t.Fatalf("failed path selected: path=%v wait=%s", chosen, wait)
		}
		m.reconnect() // No connected peer: this must not forgive a failed dial.
		if want == 1 {
			before = time.Now()
			d.fleet.mu.Lock()
			d.fleet.healthLocked(p.key).failUntil = before.Add(-time.Second)
			d.fleet.mu.Unlock()
			m.wake()
		}
	}
}

func TestReconnectUsesOnlyThePeersFirstCloseCause(t *testing.T) {
	for _, cause := range []error{io.ErrUnexpectedEOF, errors.New("reconnect requested")} {
		t.Run(cause.Error(), func(t *testing.T) {
			peer := rpc.New("test", io.Discard)
			m := &Machine{peer: peer, kick: make(chan struct{}, 1)}
			peer.Close(cause)
			m.reconnect()
			if peer.Err() != cause || errors.Is(peer.Err(), errReconnect) {
				t.Fatalf("reconnect reclassified an existing failure: %v", peer.Err())
			}
		})
	}
	t.Run("replacement peer", func(t *testing.T) {
		peer, replacement := rpc.New("old", io.Discard), rpc.New("new", io.Discard)
		m := &Machine{peer: peer, kick: make(chan struct{}, 1)}
		closed, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		peer.OnClose = func(error, []string) { close(closed); <-release }
		go func() { m.reconnect(); close(done) }()
		<-closed
		m.mu.Lock()
		m.peer = replacement
		m.mu.Unlock()
		replacement.Close(io.ErrUnexpectedEOF)
		close(release)
		<-done
		if !errors.Is(peer.Err(), errReconnect) || replacement.Err() != io.ErrUnexpectedEOF {
			t.Fatalf("reconnect affected the replacement: old=%v new=%v", peer.Err(), replacement.Err())
		}
	})
	t.Run("concurrent close", func(t *testing.T) {
		for range 100 {
			peer := rpc.New("test", io.Discard)
			m := &Machine{peer: peer, kick: make(chan struct{}, 1)}
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); <-start; m.reconnect() }()
			go func() { defer wg.Done(); <-start; peer.Close(io.ErrUnexpectedEOF) }()
			close(start)
			wg.Wait()
			first := peer.Err()
			m.reconnect()
			peer.Close(io.ErrUnexpectedEOF)
			if first != errReconnect && first != io.ErrUnexpectedEOF || peer.Err() != first {
				t.Fatalf("first close cause was not preserved: first=%v now=%v", first, peer.Err())
			}
		}
	})
}
