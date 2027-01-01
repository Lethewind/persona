package noderunner

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// burst makes the child write lines of output, far more than a socket holds.
func burst(t *testing.T, c *Client, seq uint64, lines int) {
	t.Helper()
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: seq, Data: fmt.Appendf(nil, "burst:%d:%s\n", lines, filepath.Join(t.TempDir(), "written"))})
}

// dropped reports whether the host closed c's connection, without reading from it.
func dropped(c *Client) bool {
	return c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat}) != nil
}

// waitDropped returns once the host dropped c, which does not read.
func waitDropped(t *testing.T, c *Client) {
	t.Helper()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(30 * time.Second); !dropped(c); <-tick.C {
		if time.Now().After(end) {
			t.Fatal("the host did not drop the client")
		}
	}
}

type dialer func(t *testing.T, m runnerproto.Metadata, last uint64) *Client

// eachHost runs f against a host that refuses a replaced controller and against one from before Handshake.Reattach, at
// the same time: each has a host of its own, and most of f waits for that host's real write deadline.
func eachHost(t *testing.T, f func(t *testing.T, dial dialer)) {
	t.Run("host", func(t *testing.T) {
		t.Parallel()
		f(t, dial)
	})
	t.Run("old host", func(t *testing.T) {
		t.Parallel()
		f(t, dialOld)
	})
}

// dialOld is dial to a host from before Handshake.Reattach, which attaches any controller and does not say otherwise:
// here all of them have one name.
func dialOld(t *testing.T, m runnerproto.Metadata, last uint64) *Client {
	t.Helper()
	hs := m.Handshake(last)
	hs.Controller = "any"
	c, err := dialHandshake(context.Background(), m, hs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.runner, c.id, c.last, c.inSeq, c.back = &m, hs.Controller, last, c.ready.InSeq, time.Now()
	c.ready.Reattach = false
	return c
}

// holds fails unless c keeps the runner for d: its heartbeats are answered on the connection it has.
func holds(t *testing.T, c *Client, d time.Duration) {
	t.Helper()
	conn := c.conn
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(d); time.Now().Before(end); <-tick.C {
		if err := c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat}); err != nil {
			t.Fatalf("lost the runner: %v", err)
		}
		for {
			_ = c.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			e, err := c.Next()
			if err != nil || c.conn != conn {
				t.Fatalf("lost the runner: %v, same connection %v", err, c.conn == conn)
			}
			if e.Type == runnerproto.EventHeartbeat {
				break
			}
		}
	}
}

// ended reads c in the background until it fails.
func ended(c *Client) <-chan error {
	done := make(chan error, 1)
	go func() {
		for {
			if _, err := c.Next(); err != nil {
				done <- err
				return
			}
		}
	}()
	return done
}

func waitEnded(t *testing.T, done <-chan error, within time.Duration) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(within):
		t.Fatal("the client did not end")
	}
}

// fakeHost accepts control connections and hands each over once its handshake is read.
func fakeHost(t *testing.T) (runnerproto.Metadata, <-chan net.Conn) {
	t.Helper()
	m := runnerproto.Metadata{Conv: "fake", Socket: filepath.Join(runnerDir(t), "s")}
	ln, err := net.Listen("unix", m.Socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	conns := make(chan net.Conn, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var hs runnerproto.Handshake
			if json.NewDecoder(c).Decode(&hs) == nil {
				conns <- c
			}
		}
	}()
	return m, conns
}

func dialFake(t *testing.T, m runnerproto.Metadata, conns <-chan net.Conn) (*Client, net.Conn) {
	t.Helper()
	host := make(chan net.Conn, 1)
	go func() {
		c := <-conns
		_, _ = c.Write([]byte(`{"type":"ready","reattach":true}` + "\n"))
		host <- c
	}()
	c, err := Dial(context.Background(), m, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := <-host
	t.Cleanup(func() { conn.Close() }) // held until then: a collected connection is a closed one
	return c, conn
}

func noDial(t *testing.T, conns <-chan net.Conn) {
	t.Helper()
	select {
	case <-conns:
		t.Fatal("the client dialed again")
	case <-time.After(300 * time.Millisecond):
	}
}

// readingConn is a connection that tells when its client starts to read.
type readingConn struct {
	net.Conn
	reading chan<- struct{}
}

func (c readingConn) Read(b []byte) (int, error) {
	select {
	case c.reading <- struct{}{}:
	default:
	}
	return c.Conn.Read(b)
}

// Close is final for a client blocked in Next, and for one that was away long enough to be dropped.
func TestClosedClientDoesNotDial(t *testing.T) {
	for _, away := range []time.Duration{0, 5500 * time.Millisecond} {
		m, conns := fakeHost(t)
		c, _ := dialFake(t, m, conns)
		c.back = c.back.Add(-away)
		reading := make(chan struct{}, 1)
		c.conn.Conn = readingConn{c.conn.Conn, reading}
		done := ended(c)
		<-reading
		c.Close()
		waitEnded(t, done, time.Second)
		noDial(t, conns)
	}
}

// Close ends an attempt to attach again that waits for the host's answer, and nothing dials after it.
func TestClientClosedWhileDialing(t *testing.T) {
	m, conns := fakeHost(t)
	c, host := dialFake(t, m, conns)
	host.Close()
	done := ended(c)
	second := <-conns
	c.Close()
	waitEnded(t, done, time.Second)
	_ = second.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := second.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("the attempt is still open: %v", err)
	}
	noDial(t, conns)
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

// A handover closes the old controller while it reads and attaches a new one at once, which keeps the runner.
func TestHandoverKeepsTheNewController(t *testing.T) {
	eachHost(t, func(t *testing.T, dial dialer) {
		m, _, _ := startHost(t, 0)
		for range 40 {
			old := dial(t, m, 0)
			done := ended(old)
			old.Close()
			c := dial(t, m, 0)
			holds(t, c, 20*time.Millisecond)
			waitEnded(t, done, time.Second)
			c.Close()
		}
	})
}

// The same with an old controller that the host dropped and that attaches again just then. A host from before
// Handshake.Reattach may still take a handshake sent just before Close, so there the attempt is over first.
func TestHandoverOfADroppedController(t *testing.T) {
	t.Parallel()
	eachHost(t, func(t *testing.T, dial dialer) {
		m, _, _ := startHost(t, 0)
		old := dial(t, m, 0)
		burst(t, old, 1, 3000)
		waitDropped(t, old)
		conn := old.conn
		attaching := func() bool {
			old.connMu.Lock()
			defer old.connMu.Unlock()
			return old.conn != conn || old.next != nil && old.ready.Reattach
		}
		tick := time.NewTicker(50 * time.Microsecond)
		defer tick.Stop()
		done := ended(old)
		for end := time.Now().Add(10 * time.Second); !attaching(); <-tick.C {
			if time.Now().After(end) {
				t.Fatal("the dropped controller did not attach again")
			}
		}
		old.Close()
		c := dial(t, m, 0)
		holds(t, c, 300*time.Millisecond)
		waitEnded(t, done, time.Second)
	})
}

// Of two live controllers the last to attach keeps the runner; the other ends and does not come back.
func TestTwoControllersDoNotReplaceEachOther(t *testing.T) {
	eachHost(t, func(t *testing.T, dial dialer) {
		m, _, _ := startHost(t, 0)
		first := dial(t, m, 0)
		done := ended(first)
		second := dial(t, m, 0)
		holds(t, second, 300*time.Millisecond)
		waitEnded(t, done, time.Second)
	})
}

// A stall that did not cost the first its connection is over once it caught up: it does not take the runner back later.
func TestControllerReplacedAfterAStall(t *testing.T) {
	eachHost(t, func(t *testing.T, dial dialer) {
		m, _, _ := startHost(t, 0)
		first := dial(t, m, 0)
		first.back = time.Now().Add(-2 * controlWriteWait) // it was away, and the host had nothing to write
		holds(t, first, 50*time.Millisecond)
		done := ended(first)
		second := dial(t, m, 0)
		holds(t, second, 300*time.Millisecond)
		waitEnded(t, done, time.Second)
	})
}

// Nor does it when it caught up and then waited for output, however little came since the stall.
func TestControllerReplacedWhileWaiting(t *testing.T) {
	t.Parallel()
	for outputs := range 3 {
		t.Run(fmt.Sprint(outputs), func(t *testing.T) {
			t.Parallel()
			m, _, _ := startHost(t, 0)
			first := dialOld(t, m, 0)
			first.back = time.Now().Add(-2 * controlWriteWait)
			for range outputs {
				send(t, first, runnerproto.Request{Type: runnerproto.RequestHeartbeat})
				next(t, first)
			}
			_ = first.conn.SetReadDeadline(time.Time{})
			done := ended(first)
			time.Sleep(3 * time.Second) // sleep-ok: one real socket Read has to wait for over a second to clear the pause
			second := dialOld(t, m, 0)
			holds(t, second, 300*time.Millisecond)
			waitEnded(t, done, time.Second)
		})
	}
}

// So it does when the first was not reading, was dropped for it, and only finds out after the second attached.
func TestControllerReplacedWhileAway(t *testing.T) {
	t.Parallel()
	m, _, _ := startHost(t, 0)
	first := dial(t, m, 0)
	burst(t, first, 1, 3000)
	waitDropped(t, first)
	second := dial(t, m, 0)
	done := ended(first)
	holds(t, second, 300*time.Millisecond)
	waitEnded(t, done, time.Second)
}

// readBurst reads the outputs from..to of a burst, in order.
func readBurst(t *testing.T, c *Client, from, to int) {
	t.Helper()
	for i := from; i <= to; i++ {
		e := next(t, c)
		for e.Type == runnerproto.EventHeartbeat { // an answer to dropped
			e = next(t, c)
		}
		if e.Seq != uint64(i) || string(e.Data) != fmt.Sprintf("offline-%d", i-1) {
			t.Fatalf("output %d: %+v", i, e)
		}
	}
}

// One that reads all the time, but too slowly for the host to get rid of its output, is dropped and comes back too.
func TestSlowControllerComesBack(t *testing.T) {
	t.Parallel()
	eachHost(t, func(t *testing.T, dial dialer) {
		m, _, _ := startHost(t, 0)
		c := dial(t, m, 0)
		const lines = 3000
		burst(t, c, 1, lines)
		i := 1
		for ; !dropped(c) && i < 30; i++ {
			readBurst(t, c, i, i)
			time.Sleep(time.Second) // sleep-ok: the client is slow with each output, against the host's real write deadline
		}
		if !dropped(c) {
			t.Fatal("the host did not drop the client")
		}
		readBurst(t, c, i, lines)
	})
}

// A controller the host dropped because it did not read goes on after the last output it returned, without a gap or a
// repeat, and its next input reaches the child once.
func TestDroppedControllerComesBack(t *testing.T) {
	t.Parallel()
	eachHost(t, func(t *testing.T, dial dialer) {
		m, done, _ := startHost(t, 0)
		c := dial(t, m, 0)
		const lines = 3000
		burst(t, c, 1, lines)
		waitDropped(t, c)
		readBurst(t, c, 1, lines)
		send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: 2, Data: []byte("after\n")})
		if e := next(t, c); e.Seq != lines+1 || string(e.Data) != "after" {
			t.Fatalf("output after the input: %+v", e)
		}
		send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: 3, Data: []byte("quit\n")})
		if e := next(t, c); e.Type != runnerproto.EventExit {
			t.Fatalf("exit: %+v", e)
		}
		waitExit(t, done)
		if e, err := c.Next(); err == nil {
			t.Fatalf("after the end: %+v", e)
		}
	})
}

// The host drops a client for one output that it could not write in time, also when the client emptied the socket once
// in that time and neither pause was as long.
func TestLargeOutputAcrossTwoPauses(t *testing.T) {
	t.Parallel()
	eachHost(t, func(t *testing.T, dial dialer) {
		m, _, _ := startHost(t, 0)
		c := dial(t, m, 0)
		conn := c.conn
		read := func(seq uint64) {
			t.Helper()
			e := next(t, c)
			for e.Type == runnerproto.EventHeartbeat { // an answer to dropped
				e = next(t, c)
			}
			if e.Seq != seq {
				t.Fatalf("output %d, want %d", e.Seq, seq)
			}
		}
		send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: 1, Data: []byte("large:60000\n")})
		read(1) // from here on one Read takes all that a small socket holds
		send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: 2, Data: []byte("a\n")})
		read(2) // nothing else is on its way: the socket is empty
		send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: 3, Data: []byte("b\nc\nlarge:600000\nend\n")})
		// The large output fills the socket behind b and c.
		time.Sleep(3 * time.Second) // sleep-ok: the client's first pause, shorter than the host's real write deadline
		read(3)                     // takes the start of the large output too, and the host writes on
		waitDropped(t, c)
		c.back = c.back.Add(-time.Second) // the client is back some time after that
		for seq := uint64(4); seq <= 6; seq++ {
			read(seq)
		}
		if c.conn == conn {
			t.Fatal("the host did not drop the client")
		}
	})
}

// slowConn is a connection whose next Read takes a while, as in a process that is stuck.
type slowConn struct {
	net.Conn
	delay time.Duration
}

func (c *slowConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	time.Sleep(c.delay) // sleep-ok: the stuck process, on the synctest clock
	return n, err
}

// A Read that is slow to return with output does not make up for the pause before it: the host may have dropped the
// client by then.
func TestStuckReadKeepsThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		here, host := net.Pipe()
		defer here.Close()
		c := &controlConn{Conn: &slowConn{here, 1100 * time.Millisecond}, pause: controlWriteWait}
		go func() {
			_, _ = host.Write([]byte("output"))
			host.Close()
		}()
		if n, err := c.Read(make([]byte, 6)); n != 6 || err != nil {
			t.Fatal(n, err)
		}
		c.Conn = here
		if n, err := c.Read(make([]byte, 6)); n != 0 || err == nil {
			t.Fatal(n, err)
		}
		if c.behind() < controlWriteWait {
			t.Fatalf("behind for %v", c.behind())
		}
	})
}

// oneByteConn is a connection whose every Read finds one byte, as when the client reads faster than the host writes.
type oneByteConn struct{ net.Conn }

func (c oneByteConn) Read(b []byte) (int, error) { return c.Conn.Read(b[:1]) }

// A host may drop a client that is back from a pause while it reads a long output, or, when the host was stuck too, once
// it waits for the rest. The client comes back, but once: when another controller replaced it there, it looks the same.
func TestConnectionEndsWithinAnOutput(t *testing.T) {
	t.Parallel()
	for name, wait := range map[string]time.Duration{"reading": 0, "waiting": 1500 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, conns := fakeHost(t)
			c, host := dialFake(t, m, conns)
			c.ready.Reattach = false
			c.back = time.Now().Add(-controlWriteWait)
			if wait == 0 {
				c.conn.Conn = oneByteConn{c.conn.Conn}
			}
			done := ended(c)
			const part = `{"type":"output","seq":1`
			_, _ = host.Write([]byte(part))
			time.Sleep(wait) // sleep-ok: one real socket Read has to wait for over a second here too
			host.Close()
			select {
			case host = <-conns:
			case err := <-done:
				t.Fatalf("the client did not come back: %v", err)
			}
			_, _ = host.Write([]byte(`{"type":"ready"}` + "\n" + part))
			host.Close()
			waitEnded(t, done, time.Second)
			noDial(t, conns)
		})
	}
}
