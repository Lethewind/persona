package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/netshape"
)

// resumeLink is a manager peer h and a node peer n, framed and resumable over a shaped link that a test cuts (both
// ends closed, what was on its way lost) and resumes over a new one.
type resumeLink struct {
	t            *testing.T
	link         netshape.Config
	h, n         *Peer
	hLost, nLost chan error
	mu           sync.Mutex
	a, b         net.Conn
	served       chan error
}

// newResumeLink makes the pair; setup, when set, configures both peers (handlers) before they serve. hResume and
// nResume enable resuming on each side with window (0: not).
func newResumeLink(t *testing.T, link netshape.Config, window time.Duration, hResume, nResume bool, setup func(h, n *Peer)) *resumeLink {
	t.Helper()
	l := &resumeLink{t: t, link: link, hLost: make(chan error, 8), nLost: make(chan error, 8), served: make(chan error, 2)}
	l.a, l.b = silentPipe(link)
	l.h, l.n = New("h", l.a), New("n", l.b)
	for _, side := range []struct {
		p      *Peer
		resume bool
		lost   chan error
	}{{l.h, hResume, l.hLost}, {l.n, nResume, l.nLost}} {
		side.p.EnableLanes([]string{"ping"}, []string{"bulk", "bulk.event"})
		if side.resume {
			side.p.EnableResume(window)
		}
		lost := side.lost
		side.p.OnLost = func(err error) { lost <- err }
		side.p.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	}
	if setup != nil {
		setup(l.h, l.n)
	}
	go func() { l.served <- l.h.Serve(context.Background(), l.a) }()
	go func() { l.served <- l.n.Serve(context.Background(), l.b) }()
	t.Cleanup(func() {
		l.h.Close(ErrClosed)
		l.n.Close(ErrClosed)
		l.mu.Lock()
		defer l.mu.Unlock()
		l.a.Close()
		l.b.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	requireOK(t, l.h.UpgradeLanes(ctx))
	eventually(t, func() bool { return l.n.Framed() })
	if hResume && nResume { // both inputs framed too: a cut before the node read the marker line ends the connection
		eventually(t, func() bool { return l.h.readsResumable() && l.n.readsResumable() })
	}
	return l
}

// readsResumable: this side's input is framed and read through a transport a resume can replace.
func (p *Peer) readsResumable() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.resume != nil && p.resume.sr != nil
}

// silentConn is a transport that can go silent without a word (silence): what it is given goes nowhere, nothing comes,
// and neither end is told, as when a computer's address changes.
type silentConn struct {
	net.Conn
	silent atomic.Bool
	gone   chan struct{}
	once   sync.Once
}

func silentPipe(link netshape.Config) (net.Conn, net.Conn) {
	a, b := netshape.Pipe(link, link)
	return &silentConn{Conn: a, gone: make(chan struct{})}, &silentConn{Conn: b, gone: make(chan struct{})}
}

func (c *silentConn) Read(b []byte) (int, error) {
	n, err := 0, error(nil)
	if !c.silent.Load() {
		n, err = c.Conn.Read(b)
	}
	if c.silent.Load() {
		<-c.gone
		return 0, net.ErrClosed
	}
	return n, err
}

func (c *silentConn) Write(b []byte) (int, error) {
	if c.silent.Load() {
		return len(b), nil
	}
	return c.Conn.Write(b)
}

func (c *silentConn) Close() error {
	c.once.Do(func() { close(c.gone) })
	return c.Conn.Close()
}

// silence makes the transport go silent both ways.
func (l *resumeLink) silence() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.a.(*silentConn).silent.Store(true)
	l.b.(*silentConn).silent.Store(true)
}

// cut closes both ends of the transport: what was on its way either way is lost.
func (l *resumeLink) cut() {
	l.mu.Lock()
	a, b := l.a, l.b
	l.mu.Unlock()
	a.Close()
	b.Close()
}

func (l *resumeLink) cutAndWait() {
	l.cut()
	l.waitLost()
}

// waitLost waits until both sides were told the transport was lost.
func (l *resumeLink) waitLost() {
	l.t.Helper()
	for _, ch := range []chan error{l.hLost, l.nLost} {
		receiveWithin(l.t, ch, 5*time.Second, "a side was not told its transport was lost")
	}
}

// resume connects the two again over a new link: h asks with its token, n answers as a resident node does, from the
// first line of the new transport.
func (l *resumeLink) resume() error {
	a, b := silentPipe(l.link)
	accepted := async(func() error { return acceptOn(l.n, b) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := l.h.Resume(ctx, a, a)
	if err != nil { // a terminal peer rejects the attempt before writing a handshake
		a.Close()
		b.Close()
		<-accepted
		return err
	}
	err = <-accepted
	if err != nil {
		a.Close()
		b.Close()
		return err
	}
	l.mu.Lock()
	l.a, l.b = a, b
	l.mu.Unlock()
	return nil
}

// eventSequence records arrival order on one peer. The optional hold parks the read loop before recording that event.
type eventSequence struct {
	mu     sync.Mutex
	values []int
}

func (s *eventSequence) record(holdAt int, release <-chan struct{}) EventHandler {
	return func(_ string, params json.RawMessage) {
		var e struct{ I int }
		_ = json.Unmarshal(params, &e)
		if release != nil && e.I == holdAt {
			<-release
		}
		s.mu.Lock()
		s.values = append(s.values, e.I)
		s.mu.Unlock()
	}
}

func (s *eventSequence) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.values)
}

func (s *eventSequence) verify(t *testing.T, start, count int) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	requireEqual(t, len(s.values), count)
	for i, v := range s.values {
		require(t, v == start+i, "event %d arrived at position %d", v, i)
	}
}

func sendEvents(p *Peer, name string, count int, pad func(int) string) error {
	for i := 1; i <= count; i++ {
		if err := p.Notify(name, map[string]any{"i": i, "pad": pad(i)}); err != nil {
			return err
		}
	}
	return nil
}

func TestResumeKeepsCallsAndEventsExactlyOnce(t *testing.T) {
	const events = 1500
	release := make(chan struct{})
	var received eventSequence
	l := newResumeLink(t, netshape.Config{Rate: 20_000_000, Delay: 10 * time.Millisecond, Queue: 256 << 10}, 10*time.Second, true, true, func(h, n *Peer) {
		n.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == "slow" {
				<-release
			}
			return json.RawMessage(params), nil
		}
		h.OnEvent = received.record(0, nil)
	})
	sent := async(func() error {
		return sendEvents(l.n, "bulk.event", events, func(i int) string { return strings.Repeat("x", (i%5)*9000) })
	})
	slow := make(chan error, 8)
	for i := range 8 {
		go func() {
			var out map[string]int
			err := l.h.Call(context.Background(), "slow", map[string]int{"k": i}, &out)
			if err == nil && out["k"] != i {
				err = fmt.Errorf("answer %v to call %d", out, i)
			}
			slow <- err
		}()
	}
	eventually(t, func() bool { return received.count() > events/4 })
	l.cutAndWait()
	require(t, l.h.Lost() && l.n.Lost(), "a side not waiting to be resumed after the cut")
	requireOK(t, l.resume())
	close(release)
	for range 8 {
		requireOK(t, receiveWithin(t, slow, 10*time.Second, "a call in flight never answered"))
	}
	requireOK(t, <-sent)
	eventually(t, func() bool { return received.count() >= events })
	received.verify(t, 1, events)
	require(t, l.h.LaneStats().Resent != 0 || l.n.LaneStats().Resent != 0, "nothing written again: the cut lost nothing on its way")
}

// A second cut while the first resume is writing again what was lost: the next resume takes it from where that one got.
func TestResumeAgainDuringAResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const events = 2000
		var received eventSequence
		l := newResumeLink(t, netshape.Config{Rate: 4_000_000, Delay: 20 * time.Millisecond, Queue: 256 << 10}, 10*time.Second, true, true, func(h, n *Peer) {
			h.OnEvent = received.record(0, nil)
		})
		go sendEvents(l.n, "bulk.event", events, func(int) string { return strings.Repeat("y", 4000) })
		eventually(t, func() bool { return received.count() > 200 })
		l.cutAndWait()
		requireOK(t, l.resume())
		l.cut() // at once: what the first resume wrote again is on its way, partly
		l.waitLost()
		requireOK(t, l.resume())
		eventually(t, func() bool { return received.count() >= events })
		received.verify(t, 1, events)
	})
}

// Not resumed within the window: the peer closes as a connection always did, its calls dropped.
func TestResumeWindowEnds(t *testing.T) {
	arrived := make(chan struct{}, 1)
	l := newResumeLink(t, netshape.Config{}, 200*time.Millisecond, true, true, func(h, n *Peer) {
		n.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			select {
			case arrived <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
	})
	call := async(func() error { return l.h.Call(context.Background(), "wait", nil, nil) })
	// In flight: the node has the request. Pending alone is not enough: a call is pending before its line is written,
	// and one cut before then was never sent (ErrClosed, not ErrDropped).
	receiveWithin(t, arrived, 5*time.Second, "the request never reached the node")
	l.cutAndWait()
	requireErrorIs(t, receiveWithin(t, call, 5*time.Second, "the call still waits after the window"), ErrDropped)
	if !strings.Contains(fmt.Sprint(l.h.Err()), "not resumed within") {
		t.Fatalf("closed with %v", l.h.Err())
	}
	require(t, l.resume() != nil, "resumed after the window")
}

// A peer that never enabled resuming answers rpc.lanes as before: nothing is kept, and a cut ends the connection.
func TestResumeNeedsBothSides(t *testing.T) {
	for _, c := range []struct{ h, n bool }{{true, false}, {false, true}} {
		l := newResumeLink(t, netshape.Config{}, time.Second, c.h, c.n, nil)
		if l.h.Resumable() || l.n.Resumable() {
			t.Fatalf("resumable with h %t, n %t", c.h, c.n)
		}
		l.cut()
		for range 2 {
			select {
			case <-l.served:
			case <-time.After(5 * time.Second):
				t.Fatalf("h %t, n %t: a side still serves after the cut", c.h, c.n)
			}
		}
		select {
		case err := <-l.hLost:
			t.Fatalf("h told lost (%v) on a connection that cannot resume", err)
		default:
		}
	}
}

func TestResumeTokenOnceAndOwn(t *testing.T) {
	l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, nil)
	l.h.mu.Lock()
	first := l.h.resume.token
	l.h.mu.Unlock()
	l.cutAndWait()
	requireOK(t, l.resume())
	ctx := testTimeout(t, 5*time.Second)
	requireOK(t, l.h.Call(ctx, "echo", nil, nil))
	other := New("n", io.Discard)
	other.EnableLanes(nil, nil)
	other.EnableResume(time.Second)
	for name, c := range map[string]struct {
		p     *Peer
		token string
	}{
		"used":    {l.n, first},
		"made up": {l.n, newResumeToken()},
		"other":   {other, first},
	} {
		var w bytes.Buffer
		if err := c.p.AcceptResume(ResumeRequest{ID: "h99", Token: c.token}, strings.NewReader(""), &w); !errors.Is(err, ErrResumeRefused) {
			t.Errorf("%s token: %v", name, err)
		}
		if w.Len() > 0 {
			t.Errorf("%s token: wrote %q", name, w.String())
		}
	}
	require(t, !l.n.Lost(), "a refused token suspended the connection")
	var out map[string]any
	requireOK(t, l.h.Call(ctx, "echo", nil, &out))
}

func TestResumeBeforeTheOtherSideNoticed(t *testing.T) {
	l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, nil)
	l.mu.Lock()
	oldA, oldB := l.a, l.b
	l.mu.Unlock()
	oldA.Close() // the manager's end only: the node's still looks open
	receiveWithin(t, l.hLost, 5*time.Second, "h not told lost")
	requireOK(t, l.resume())
	oldB.Close() // as the resident node does once a resume took over
	var out map[string]any
	ctx := testTimeout(t, 5*time.Second)
	requireOK(t, l.h.Call(ctx, "echo", nil, &out))
	require(t, !l.n.Lost() && !l.h.Lost(), "still suspended after resuming")
}

func TestResumeKeepIsBounded(t *testing.T) {
	old := resumeKeepMax
	resumeKeepMax = 100 << 10
	t.Cleanup(func() { resumeKeepMax = old })
	lw := newLaneWriter(io.Discard, make(chan struct{}), func(error) {}, nil)
	lw.keep = true
	now := time.Now()
	frame := make([]byte, 30<<10)
	for seq := uint64(1); seq <= 3; seq++ {
		lw.seq = seq
		lw.keepLocked(seq, frame, now)
	}
	require(t, lw.resumable() && lw.canResume(0), "90 KiB kept: not resumable")
	lw.seq = 4
	lw.keepLocked(4, frame, now) // 120 KiB: over
	if lw.keptBytes != 0 || lw.resumable() || lw.canResume(2) {
		t.Fatalf("over the bound: %d bytes kept, resumable %t", lw.keptBytes, lw.resumable())
	}
	lw.seq = 5
	lw.keepLocked(5, frame, now)
	requireOK(t, lw.acked(4, 0))
	require(t, lw.resumable() && lw.canResume(4) && !lw.canResume(3), "the gap acknowledged: not resumable from it")
	lw.seq = 6
	lw.keepLocked(6, frame, now.Add(resumeKeepAge+time.Second)) // the oldest kept too old: the other side is not reading
	require(t, !lw.resumable(), "frames kept unacknowledged past resumeKeepAge: still resumable")
}

func TestStaleHeartbeatCannotLoseResumedTransport(t *testing.T) {
	l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, nil)
	epoch, live := l.h.TransportEpoch()
	require(t, live, "initial transport is unavailable")
	late := make(chan struct{})
	result := async(func() bool {
		<-late
		return l.h.LoseTransport(epoch, errors.New("old ping expired"))
	})
	l.cutAndWait()
	err := l.resume()
	close(late)
	handled := <-result
	requireOK(t, err)
	current, live := l.h.TransportEpoch()
	require(t, handled && live && current != epoch, "old probe retired the replacement")
	requireOK(t, l.h.Call(testTimeout(t, 5*time.Second), "echo", nil, nil))
}

func TestResumeLosesASilentTransport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resumeTimings(t, 300*time.Millisecond, 20*time.Millisecond, allAckDelay)
		l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, nil)
		<-time.After(3 * resumeStale) // quiet: nothing waits to be acknowledged
		require(t, !l.h.Lost() && !l.n.Lost(), "a quiet transport was lost")
		l.silence()
		call := make(chan error, 1)
		go func() {
			ctx := testTimeout(t, 10*time.Second)
			call <- l.h.Call(ctx, "echo", nil, nil)
		}()
		receiveWithin(t, l.hLost, 5*time.Second, "the silent transport was never lost")
		l.mu.Lock()
		oldA, oldB := l.a, l.b
		l.mu.Unlock()
		oldA.Close() // as the manager does when told
		requireOK(t, l.resume())
		oldB.Close() // as the resident node does once a resume took its connection over
		requireOK(t, <-call)
	})
}

func TestResumeDropsFramesReadTwice(t *testing.T) {
	line := func(i int) []byte { return []byte(fmt.Sprintf(`{"event":"e","params":{"i":%d}}`, i)) }
	var lines [][]byte
	for i := 1; i <= 7; i++ {
		lines = append(lines, line(i))
	}
	first, _ := frames(0, LaneEvents, framePayloadMax, lines[:5]...) // 1..5 over the old transport
	again, _ := frames(2, LaneEvents, framePayloadMax, lines[2:]...) // 3..7 written again after a resume
	fr := newFrameReader(&resumedReader{parts: [][]byte{first, again}}, 64<<20)
	var got []string
	for fr.Scan() {
		got = append(got, string(fr.Bytes()))
	}
	requireOK(t, fr.Err())
	require(t, len(got) == 7, "%d lines, want 7: %q", len(got), got)
	for i, g := range got {
		requireEqual(t, g, string(lines[i]))
	}
}

// resumedReader hands out its parts one after the other, errResumed between two as a replaced transport does.
type resumedReader struct {
	parts [][]byte
	gap   bool
}

func (r *resumedReader) Read(b []byte) (int, error) {
	if len(r.parts) == 0 {
		return 0, io.EOF
	}
	if r.gap {
		r.gap = false
		return 0, errResumed
	}
	n := copy(b, r.parts[0])
	if r.parts[0] = r.parts[0][n:]; len(r.parts[0]) == 0 {
		r.parts = r.parts[1:]
		r.gap = len(r.parts) > 0
	}
	return n, nil
}

// A resume writes again only what the other side did not read: the frames after the last one it read.
func TestResumeWritesAgainFromWhatWasRead(t *testing.T) {
	lw := newLaneWriter(io.Discard, make(chan struct{}), func(error) {}, nil)
	lw.keep = true
	now := time.Now()
	for seq := uint64(1); seq <= 5; seq++ {
		lw.seq = seq
		f, _ := frames(seq-1, LaneEvents, framePayloadMax, []byte(fmt.Sprintf(`{"event":"e%d"}`, seq)))
		lw.keepLocked(seq, f, now)
	}
	lw.resume(io.Discard, 1, 3)
	lw.mu.Lock()
	batch := lw.resendLocked(nil)
	lw.mu.Unlock()
	heads, _ := heads(t, batch)
	var seqs []uint64
	for _, h := range heads {
		if h.kind == frameData {
			seqs = append(seqs, h.seq)
		}
	}
	require(t, fmt.Sprint(seqs) == "[4 5]", "written again: %v, want [4 5]", seqs)
}

func TestResumeKeptGoesOnceRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, nil)
		for i := range 50 {
			requireOK(t, l.n.Notify("ev", map[string]int{"i": i}))
		}
		eventually(t, func() bool { return l.n.LaneStats().Kept == 0 })
	})
}

func TestResumeWhileTheReaderIsBusy(t *testing.T) {
	const events = 400
	hold := make(chan struct{})
	var received eventSequence
	l := newResumeLink(t, netshape.Config{Rate: 4_000_000, Delay: 5 * time.Millisecond, Queue: 256 << 10}, 10*time.Second, true, true, func(h, n *Peer) {
		h.OnEvent = received.record(50, hold)
	})
	go sendEvents(l.n, "ev", events, func(int) string { return strings.Repeat("z", 3000) })
	eventually(t, func() bool { return received.count() == 49 })
	<-time.After(50 * time.Millisecond) // more of the node's frames in h's buffer, one in part
	l.cut()
	require(t, l.h.Lose(errors.New("pings unanswered")), "not resumable")
	receiveWithin(t, l.nLost, 5*time.Second, "n not told lost")
	requireOK(t, l.resume())
	close(hold)
	eventually(t, func() bool { return received.count() >= events })
	received.verify(t, 1, events)
	requireOK(t, l.h.Err())
}

func TestResumeAnswerFailsAndTheWindowRuns(t *testing.T) {
	l := newResumeLink(t, netshape.Config{}, 300*time.Millisecond, true, true, nil)
	l.n.mu.Lock()
	token := l.n.resume.token
	l.n.mu.Unlock()
	if err := l.n.AcceptResume(ResumeRequest{ID: "h9", Token: token}, strings.NewReader(""), failingWriter{}); err == nil || errors.Is(err, ErrResumeRefused) {
		t.Fatalf("an answer that could not be written: %v", err)
	}
	require(t, l.n.Lost(), "not lost after a failed take over")
	receiveWithin(t, l.n.Done(), 5*time.Second, "still open after its window")
}

func TestResumeAnswerLostAsksAgain(t *testing.T) {
	l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, nil)
	l.h.mu.Lock()
	first := l.h.resume.token
	l.h.mu.Unlock()
	l.cutAndWait()
	a, b := silentPipe(netshape.Config{})
	go func() { _, _ = io.Copy(io.Discard, a) }() // the answer goes nowhere
	accepted := async(func() error { return acceptOn(l.n, b) })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	never, _ := io.Pipe()
	require(t, l.h.Resume(ctx, never, a) != nil, "a resume whose answer never came succeeded")
	cancel()
	requireOK(t, <-accepted)
	a.Close() // the manager lets the transport go
	b.Close()
	requireOK(t, l.resume())
	cctx := testTimeout(t, 5*time.Second)
	requireOK(t, l.h.Call(cctx, "echo", nil, nil))
	var w bytes.Buffer // the new transport carried a call: the token asked with twice is used now
	requireErrorIs(t, l.n.AcceptResume(ResumeRequest{ID: "h98", Token: first}, strings.NewReader(""), &w), ErrResumeRefused)
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("the new transport failed") }

func TestResumeBusyReaderIsNotSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resumeTimings(t, 200*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond)
		hold, busy, asked := make(chan struct{}), make(chan struct{}), make(chan struct{})
		l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, func(h, n *Peer) {
			h.OnEvent = func(string, json.RawMessage) {
				close(busy)
				<-hold
			}
			n.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
				close(asked)
				<-hold
				return map[string]any{}, nil
			}
		})
		requireOK(t, l.n.Notify("ev", map[string]int{"i": 1}))
		<-busy                                                                                  // the hub's read loop is held from here on
		call := async(func() error { return l.h.Call(context.Background(), "echo", nil, nil) }) // kept until an acknowledgement is read
		<-asked
		<-time.After(5 * resumeStale)
		require(t, !l.h.lw.oldestKept().IsZero(), "the call was acknowledged: the hub's read loop was not busy")
		if l.h.Lost() || l.n.Lost() {
			t.Fatalf("a transport lost while its read loop was busy with a line: hub %t, node %t", l.h.Lost(), l.n.Lost())
		}
		close(hold)
		requireOK(t, <-call)
	})
}

func TestResumeHeldReaderLearnsAtOnce(t *testing.T) {
	resumeTimings(t, 200*time.Millisecond, 20*time.Millisecond, allAckDelay)
	hold := make(chan struct{})
	var received eventSequence
	l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, func(h, n *Peer) {
		h.OnEvent = received.record(0, hold)
	})
	const events = 200
	go func() {
		for i := range events {
			_ = l.n.Notify("ev", map[string]int{"i": i})
		}
	}()
	receiveWithin(t, l.nLost, 5*time.Second, "the node's side never took the transport for dead") // its frames unacknowledged, nothing read
	close(hold)
	receiveWithin(t, l.hLost, 2*time.Second, "the held side was not told: it would have waited for its pings, past the other side's window")
	requireOK(t, l.resume())
	eventually(t, func() bool { return received.count() == events })
	received.verify(t, 0, events)
}

func TestResumeSlowReadLoopIsNotSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resumeTimings(t, 1500*time.Millisecond, 20*time.Millisecond, allAckDelay)
		const events = 10
		var handled atomic.Int32
		l := newResumeLink(t, netshape.Config{}, 5*time.Second, true, true, func(h, n *Peer) {
			h.OnEvent = func(string, json.RawMessage) {
				time.Sleep(400 * time.Millisecond) // sleep-ok: a handler holding the read loop, well under resumeStale
				handled.Add(1)
			}
		})
		for i := range events {
			requireOK(t, l.n.Notify("ev", map[string]int{"i": i}))
		}
		deadline := time.Now().Add(10 * time.Second)
		for handled.Load() < events && time.Now().Before(deadline) {
			select {
			case err := <-l.nLost:
				t.Fatalf("lost after %d of %d slow lines (%v): %v", handled.Load(), events, events*400*time.Millisecond, err)
			case <-time.After(20 * time.Millisecond):
			}
		}
		require(t, handled.Load() >= events, "the lines were not all handled")
		require(t, !l.n.Lost() && !l.h.Lost(), "a side took the transport for silent")
	})
}

type failAfterWriteConn struct {
	net.Conn
	failNext atomic.Bool
}

func (c *failAfterWriteConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil && c.failNext.CompareAndSwap(true, false) {
		return n, errors.New("write error after peer read")
	}
	return n, err
}

func TestResumeReleasesHeldLinesWhenPeerAlreadyReadThem(t *testing.T) {
	aRaw, b := net.Pipe()
	a := &failAfterWriteConn{Conn: aRaw}
	h, n := New("h", a), New("n", b)
	h.EnableLanes([]string{"ping"}, []string{"bulk"})
	n.EnableLanes([]string{"ping"}, []string{"bulk"})
	h.EnableResume(5 * time.Second)
	n.EnableResume(5 * time.Second)

	hLost := make(chan error, 4)
	h.OnLost = func(err error) { hLost <- err }
	gotEvent := make(chan struct{})
	var eventOnce sync.Once
	n.OnEvent = func(event string, _ json.RawMessage) {
		if event == "ev" {
			eventOnce.Do(func() { close(gotEvent) })
		}
	}

	go h.Serve(context.Background(), a)
	go n.Serve(context.Background(), b)
	t.Cleanup(func() {
		h.Close(ErrClosed)
		n.Close(ErrClosed)
		_ = a.Close()
		_ = b.Close()
	})

	ctx := testTimeout(t, 5*time.Second)
	requireOK(t, h.UpgradeLanes(ctx))
	eventually(t, func() bool { return n.Framed() && h.readsResumable() && n.readsResumable() })

	// Arm a write failure after the peer has received the frame bytes.
	a.failNext.Store(true)
	notifyDone := make(chan error, 1)
	go func() {
		notifyDone <- h.Notify("ev", map[string]int{"i": 1})
	}()

	receiveWithin(t, gotEvent, 5*time.Second, "peer never received the event frame")
	receiveWithin(t, hLost, 5*time.Second, "sender never marked the transport lost")

	// Resume over a fresh transport; n already read frame 1 so h has zero frames to resend and no acks due.
	a2, b2 := net.Pipe()
	t.Cleanup(func() { _ = a2.Close(); _ = b2.Close() })
	acceptErr := async(func() error { return acceptOn(n, b2) })
	requireOK(t, h.Resume(ctx, a2, a2))
	requireOK(t, <-acceptErr)

	requireOK(t, receiveWithin(t, notifyDone, 2*time.Second, "Notify deadlocked in lw.held after resume when peer had already read its frame"))
}

type scriptWriter struct {
	fn func([]byte) (int, error)
}

func (w scriptWriter) Write(p []byte) (int, error) { return w.fn(p) }

func TestLaneWriterReleasesHeldLinesWhenAckClearsResend(t *testing.T) {
	closed := make(chan struct{})
	defer close(closed)

	var writes atomic.Int32
	lostCh := make(chan struct{}, 1)
	w1 := scriptWriter{fn: func(p []byte) (int, error) {
		if writes.Add(1) == 2 {
			return 0, errors.New("second frame failed")
		}
		return len(p), nil
	}}

	var lw *laneWriter
	lw = newLaneWriter(w1, closed, func(err error) { t.Errorf("unexpected fail: %v", err) }, nil)
	lw.keep = true
	lw.lose = func(_ error, gen uint64) bool {
		lw.mu.Lock()
		lw.lost = lw.gen == gen
		lw.mu.Unlock()
		select {
		case lostCh <- struct{}{}:
		default:
		}
		return true
	}
	lw.start()

	// Two-frame line: frame 1 succeeds, frame 2 fails and moves the line into lw.held.
	payload := append(bytes.Repeat([]byte("x"), framePayloadMax+100), '\n')
	line := &outLine{b: payload, lane: LaneEvents, done: make(chan error, 1)}
	if _, err := lw.enqueue(line); err != nil {
		t.Fatal(err)
	}
	receiveWithin(t, lostCh, 5*time.Second, "writer never lost transport on second frame")

	// Resume from peerRead=0 so resend starts at frame 1; while frame 1 is writing, ack both frames.
	wroteFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	unblockFirst := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(unblockFirst)
	var firstOnce sync.Once
	w2 := scriptWriter{fn: func(p []byte) (int, error) {
		firstOnce.Do(func() {
			close(wroteFirst)
			<-releaseFirst
		})
		return len(p), nil
	}}
	lw.resume(w2, 1, 0)

	receiveWithin(t, wroteFirst, 5*time.Second, "resend never started writing frame 1")
	requireOK(t, lw.acked(2, 0))
	unblockFirst()

	requireOK(t, receiveWithin(t, line.done, 2*time.Second, "line deadlocked in lw.held after ack cleared remaining resend frames"))
}

// oldestKept is when the oldest frame waiting to be acknowledged was written; zero with none.
func (lw *laneWriter) oldestKept() time.Time {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	if len(lw.kept) == 0 {
		return time.Time{}
	}
	return lw.kept[0].at
}

func resumeTimings(t *testing.T, stale, check, ack time.Duration) {
	oldStale, oldCheck, oldAck := resumeStale, resumeCheck, allAckDelay
	resumeStale, resumeCheck, allAckDelay = stale, check, ack
	t.Cleanup(func() { resumeStale, resumeCheck, allAckDelay = oldStale, oldCheck, oldAck })
}
