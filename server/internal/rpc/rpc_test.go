package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// pair builds two Peers wired back to back through io.Pipe, the way hub and node talk over SSH stdio.
// Each Serve runs in its own goroutine and is stopped by the returned cleanup.
func pair(t *testing.T) (*Peer, *Peer) { return pipePair(t, "h", "n", nil) }

func pipePair(t *testing.T, left, right string, setup func(*Peer, *Peer)) (*Peer, *Peer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	a2bR, a2bW := io.Pipe()
	b2aR, b2aW := io.Pipe()
	hub, node := New(left, a2bW), New(right, b2aW)
	if setup != nil {
		setup(hub, node)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = hub.Serve(ctx, b2aR) }()
	go func() { defer wg.Done(); _ = node.Serve(ctx, a2bR) }()
	t.Cleanup(func() {
		cancel()
		_ = a2bW.Close()
		_ = b2aW.Close()
		wg.Wait()
	})
	return hub, node
}

func jsonArg(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	requireOK(t, json.Unmarshal(raw, &m))
	return m
}

func TestCallBothDirections(t *testing.T) {
	hub, node := pair(t)
	node.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "node.ping":
			return map[string]any{"pong": jsonArg(t, params)["n"]}, nil
		case "node.add":
			p := jsonArg(t, params)
			return map[string]any{"sum": p["a"].(float64) + p["b"].(float64)}, nil
		}
		return nil, errors.New("unknown method " + method)
	}
	hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != "hub.hello" {
			return nil, errors.New("unknown method")
		}
		return map[string]any{"who": jsonArg(t, params)["who"]}, nil
	}

	ctx := testTimeout(t, 5*time.Second)

	var pong struct {
		Pong string `json:"pong"`
	}
	var sum struct {
		Sum float64 `json:"sum"`
	}
	var hello struct {
		Who string `json:"who"`
	}
	for _, tc := range []struct {
		peer    *Peer
		method  string
		params  map[string]any
		out     any
		matches func() bool
	}{
		{hub, "node.ping", map[string]any{"n": "hi"}, &pong, func() bool { return pong.Pong == "hi" }},
		{hub, "node.add", map[string]any{"a": 2, "b": 3}, &sum, func() bool { return sum.Sum == 5 }},
		{node, "hub.hello", map[string]any{"who": "node"}, &hello, func() bool { return hello.Who == "node" }},
	} {
		t.Run(tc.method, func(t *testing.T) {
			requireOK(t, tc.peer.Call(ctx, tc.method, tc.params, tc.out))
			require(t, tc.matches(), "unexpected reply %#v", tc.out)
		})
	}
}

func TestCallPropagatesErrorMessage(t *testing.T) {
	hub, node := pair(t)
	node.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return nil, errors.New("herdr is not running")
	}
	ctx := testTimeout(t, 5*time.Second)
	err := hub.Call(ctx, "session.start", nil, nil)
	require(t, err != nil && err.Error() == "herdr is not running", "want the remote message, got %v", err)
}

func TestCallKeepsHTMLCharacters(t *testing.T) {
	const html = `<b>&amp;</b>`
	hub, node := pair(t)
	var got json.RawMessage
	node.OnRequest = func(_ context.Context, _ string, params json.RawMessage) (any, error) {
		got = append(json.RawMessage(nil), params...)
		return map[string]string{"html": html}, nil
	}
	ctx := testTimeout(t, 5*time.Second)
	var reply json.RawMessage
	requireOK(t, hub.Call(ctx, "session.send", map[string]string{"html": html}, &reply))
	for hop, b := range map[string]json.RawMessage{"params": got, "reply": reply} {
		t.Run(hop, func(t *testing.T) { checkEqual(t, string(b), `{"html":"`+html+`"}`) })
	}
}

func TestNoHandlerIsAnError(t *testing.T) {
	hub, node := pair(t)
	node.OnRequest = nil
	ctx := testTimeout(t, 5*time.Second)
	require(t, hub.Call(ctx, "node.info", nil, nil) != nil, "want an error when the far side has no handler")
}

func TestNotifyDeliversEvents(t *testing.T) {
	hub, node := pair(t)
	got := make(chan map[string]any, 1)
	node.OnEvent = func(event string, params json.RawMessage) {
		if event != "session.screen" {
			return
		}
		got <- jsonArg(t, params)
	}
	requireOK(t, hub.Notify("session.screen", map[string]any{"session_id": "s1", "status": "working"}))
	if p := receiveWithin(t, got, 5*time.Second, "event was not delivered"); p["session_id"] != "s1" || p["status"] != "working" {
		t.Fatalf("unexpected params %+v", p)
	}
}

func TestNotifyWithoutHandlerDoesNotBlock(t *testing.T) {
	hub, node := pair(t)
	node.OnEvent = nil
	done := async(func() error { return hub.Notify("sessions.changed", map[string]any{}) })
	requireOK(t, receiveWithin(t, done, 5*time.Second, "notify blocked"))
}

func TestCallAfterPeerClosedReturnsErrClosed(t *testing.T) {
	hub := New("h", io.Discard)
	hub.Close(io.EOF)
	ctx := testTimeout(t, time.Second)
	requireErrorIs(t, hub.Call(ctx, "x", nil, nil), ErrClosed)
	require(t, ready(hub.Done()), "Done() should be closed")
}

func TestCallDroppedWhileOutIsErrDropped(t *testing.T) {
	closed := New("h", io.Discard)
	closed.Close(io.EOF)
	if err := closed.Call(context.Background(), "x", nil, nil); errors.Is(err, ErrDropped) || !errors.Is(err, ErrNotSent) || !errors.Is(err, ErrClosed) {
		t.Fatalf("not sent, yet dropped or not marked not sent: %v", err)
	}
	out := New("h", io.Discard)
	go func() {
		time.Sleep(50 * time.Millisecond)
		out.Close(io.EOF)
	}()
	ctx := testTimeout(t, 5*time.Second)
	err := out.Call(ctx, "x", nil, nil)
	require(t, errors.Is(err, ErrDropped) && errors.Is(err, ErrClosed) && err.Error() == ErrClosed.Error() && !errors.Is(err, ErrNotSent), "want ErrDropped (as ErrClosed), not marked not sent, got %v", err)
}

type writeErrStub struct{ err error }

func (f writeErrStub) Write([]byte) (int, error) { return 0, f.err }

func TestCallWriteFailureAndLaneStopMarkErrDropped(t *testing.T) {
	p := New("h", writeErrStub{err: io.ErrClosedPipe})
	err := p.Call(context.Background(), "session.modes", map[string]any{"permission_mode": "bypassPermissions"}, nil)
	require(t, errors.Is(err, ErrDropped) && errors.Is(err, ErrClosed) && errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, ErrNotSent), "lines write failure = %v, want ErrDropped + ErrClosed + io.ErrClosedPipe (not ErrNotSent)", err)

	// Framed non-resumable write failure.
	fp := New("h", writeErrStub{err: io.EOF})
	fp.EnableLanes([]string{"ping"}, nil)
	lw := newLaneWriter(writeErrStub{err: io.EOF}, fp.closed, fp.Close, nil)
	lw.start()
	fp.out.Store(lw)
	ferr := fp.Call(context.Background(), "session.modes", map[string]any{"permission_mode": "bypassPermissions"}, nil)
	require(t, errors.Is(ferr, ErrDropped) && errors.Is(ferr, ErrClosed) && errors.Is(ferr, io.EOF) && !errors.Is(ferr, ErrNotSent), "framed write failure = %v, want ErrDropped + ErrClosed + io.EOF (not ErrNotSent)", ferr)

	// Held-for-resume line stopped when the peer closes before resume finishes must carry ErrDropped, not bare ErrClosed.
	closed := make(chan struct{})
	hlw := newLaneWriter(io.Discard, closed, func(error) {}, nil)
	heldLine := &outLine{b: []byte(`{"id":"1"}`), lane: LaneInteractive, started: true, done: make(chan error, 1)}
	queuedLine := &outLine{b: []byte(`{"id":"2"}`), lane: LaneInteractive, started: false, done: make(chan error, 1)}
	hlw.held = []*outLine{heldLine}
	hlw.lanes[LaneInteractive].lines = []*outLine{queuedLine}
	hlw.stop(ErrClosed)
	if herr := <-heldLine.done; !errors.Is(herr, ErrDropped) || !errors.Is(herr, ErrClosed) || errors.Is(herr, ErrNotSent) {
		t.Fatalf("held line stop = %v, want ErrDropped (not ErrNotSent)", herr)
	}
	if qerr := <-queuedLine.done; !errors.Is(qerr, ErrNotSent) || !errors.Is(qerr, ErrClosed) || errors.Is(qerr, ErrDropped) {
		t.Fatalf("queued line stop = %v, want NotSent(ErrClosed) (not ErrDropped)", qerr)
	}
}

func TestServeReturnsOnEOF(t *testing.T) {
	r, w := io.Pipe()
	p := New("h", io.Discard)
	errc := async(func() error { return p.Serve(context.Background(), r) })
	_ = w.Close()
	requireErrorIs(t, receiveWithin(t, errc, 5*time.Second, "Serve did not return"), io.EOF)
}

// servePipe serves p from a pipe. Each write is one raw read of Serve's, and returns only once Serve has taken it in:
// an empty write follows it, which goes through only when Serve reads again, after the lines it had.
func serveInput(t *testing.T, p *Peer, wait time.Duration) *io.PipeWriter {
	t.Helper()
	r, w := io.Pipe()
	done := async(func() error { return p.Serve(context.Background(), r) })
	t.Cleanup(func() {
		_ = w.Close()
		_ = r.Close()
		p.Close(io.EOF)
		select {
		case <-done:
		case <-time.After(wait):
			t.Error("Serve did not stop")
		}
	})
	return w
}

func writeRead(t *testing.T, w *io.PipeWriter, b []byte, timeout time.Duration) {
	t.Helper()
	done := async(func() error {
		if _, err := w.Write(b); err != nil {
			return err
		}
		_, err := w.Write(nil) // Serve asks for another read after it consumes the preceding bytes.
		return err
	})
	requireOK(t, receiveWithin(t, done, timeout, "write did not reach Serve"))
}

func servePipe(t *testing.T, p *Peer) func(string) {
	w := serveInput(t, p, time.Second)
	return func(read string) { writeRead(t, w, []byte(read), time.Second) }
}

func TestPingActivityTracksAnUnfinishedFrame(t *testing.T) {
	const start = `{"event":"file.chunk","params":"`
	p := New("h", io.Discard)
	require(t, p.PingActivity().IsZero(), "expected a zero timestamp")
	write := servePipe(t, p)
	write(start)
	require(t, p.PingActivity().IsZero(), "expected a zero timestamp")
	write(`still being written`)
	require(t, p.PingActivity().IsZero(), "expected a zero timestamp")
	write(strings.Repeat("x", pingFrameMiddleBytes+100))
	require(t, !p.PingActivity().IsZero(), "expected a timestamp")
}

func TestPingActivityIgnoresLateDeadlineResponses(t *testing.T) {
	p := New("h", io.Discard)
	write := servePipe(t, p)
	write(`{"id":"h1","error":{"message":"context deadline exceeded"}}` + "\n")
	require(t, p.PingActivity().IsZero(), "expected a zero timestamp")
	write(`{"id":"h2","result":{}}` + "\n")
	active := p.PingActivity()
	require(t, !active.IsZero(), "a late reply did not count as activity")
	write(`{"id":"h3","error":{"message":"context deadline exceeded"}}` + "\n")
	if got := p.PingActivity(); !got.Equal(active) {
		t.Fatalf("another late deadline moved activity from %v to %v", active, got)
	}
}

func TestPingActivityCountsRepliesAndFramesStillArriving(t *testing.T) {
	const (
		request = `{"id":"n1","method":"state.load","params":{}}` + "\n"
		event   = `{"event":"session.screen","params":{"session_id":"s1","status":"working"}}` + "\n"
	)
	for _, tc := range []struct {
		name   string
		reads  []string // one raw read each
		active bool
	}{
		{name: "late reply", reads: []string{`{"id":"h1","result":{}}` + "\n"}, active: true},
		{name: "late null result", reads: []string{`{"id":"h1","result":null}` + "\n"}, active: true},
		{name: "late error reply", reads: []string{`{"id":"h1","error":{"message":"busy"}}` + "\n"}, active: true},
		{name: "reply behind node traffic", reads: []string{request + event + `{"id":"h1","result":{}}` + "\n"}, active: true},
		{name: "reply cut in two", reads: []string{`{"id":"h1","res`, `ult":{}}` + "\n"}, active: true},
		{name: "late deadline reply", reads: []string{`{"id":"h1","error":{"message":"context deadline exceeded"}}` + "\n"}, active: false},
		{name: "request", reads: []string{request}, active: false},
		{name: "event", reads: []string{event}, active: false},
		{name: "requests and events in one read", reads: []string{request + event + request + event}, active: false},
		{name: "small event cut in two", reads: []string{`{"event":"session.screen","par`, `ams":{}}` + "\n"}, active: false},
		{name: "small lines cut across reads", reads: []string{event + `{"id":"n2","met`, `hod":"state.load"}` + "\n" + `{"ev`, `ent":"x"}` + "\n"}, active: false},
		{name: "first read of a frame", reads: []string{`{"event":"file.chunk","params":"`}, active: false},
		{name: "small frame mid-arrival", reads: []string{`{"event":"file.chunk","params":"`, `still arriving`}, active: false},
		{name: "small frame mid-arrival begun behind a line", reads: []string{event + `{"event":"file.chunk","params":"`, `still arriving`}, active: false},
		{name: "large frame mid-arrival", reads: []string{`{"event":"file.chunk","params":"`, strings.Repeat("x", pingFrameMiddleBytes+100)}, active: true},
		{name: "large frame mid-arrival begun behind a line", reads: []string{event + `{"event":"file.chunk","params":"`, strings.Repeat("x", pingFrameMiddleBytes+100)}, active: true},
		{name: "large event that arrived whole", reads: []string{`{"event":"sessions.changed","params":{"list":"` + strings.Repeat("x", 4096) + `"}}` + "\n"}, active: false},
		{name: "large event whose pieces all arrived", reads: []string{`{"event":"sessions.changed","params":"`, `more of the list`, `the rest"}` + "\n"}, active: false},
		{name: "large reply whose pieces all arrived", reads: []string{`{"id":"h1","result":"`, `more of the answer`, `the rest"}` + "\n"}, active: true},
		{name: "whole event leaves the last reply", reads: []string{`{"id":"h1","result":{}}` + "\n", `{"event":"x"}` + "\n"}, active: true},
		{name: "line that cannot be decoded", reads: []string{"not json\n"}, active: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New("h", io.Discard)
			write := servePipe(t, p)
			for _, read := range tc.reads {
				write(read)
			}
			if got := p.PingActivity(); got.IsZero() == tc.active {
				t.Fatalf("PingActivity = %v, active = %v", got, tc.active)
			}
		})
	}
}

func TestPingActivityClassifiesReadAheadBeforeReply(t *testing.T) {
	const deadline = `{"id":"h1","error":{"message":"context deadline exceeded"}}`
	for _, tc := range []struct {
		name   string
		tail   string
		active bool
	}{
		{name: "complete reply", tail: `{"id":"h2","result":{"sessions":[]}}` + "\n", active: true},
		{name: "complete error reply", tail: `{"id":"h2","error":{"message":"busy"}}` + "\n", active: true},
		{name: "partial result", tail: `{"id":"h2","result":{"sessions":[{"id":"s1","title":"still arriving`, active: true},
		{name: "complete line that cannot be decoded", tail: "not json\n", active: true},
		{name: "complete event", tail: `{"event":"file.chunk","params":{"data":"x"}}` + "\n", active: false},
		{name: "complete request", tail: `{"id":"n1","method":"state.load","params":{"result":"x"}}` + "\n", active: false},
		{name: "partial event", tail: `{"event":"file.chunk","params":"still arriving`, active: false},
		{name: "partial request", tail: `{"id":"n1","method":"state.load","params":{"result":"still arriving`, active: false},
		{name: "request piece inside params with a nested result", tail: `{"result":"still arriving`, active: false},
		{name: "event piece inside params with a nested result", tail: `"screen":{"result":1},"x":"still`, active: false},
		{name: "complete second deadline", tail: `{"id":"h2","error":{"message":"context deadline exceeded"}}` + "\n", active: false},
		{name: "partial second deadline", tail: `{"id":"h2","error":{"message":"context dead`, active: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New("h", io.Discard)
			reply := make(chan message, 1)
			p.pending["h1"] = pendingCall{reply: reply, method: "ping"}
			w := serveInput(t, p, time.Second)
			writeDone := async(func() error { _, err := io.WriteString(w, deadline+"\n"+tc.tail); return err })
			receiveWithin(t, reply, time.Second, "deadline reply was not delivered")
			if got := p.PingActivity(); got.IsZero() == tc.active {
				t.Fatalf("PingActivity = %v, active = %v", got, tc.active)
			}
			requireOK(t, receiveWithin(t, writeDone, time.Second, "combined write did not finish"))
		})
	}
}

func TestCallContextCancelled(t *testing.T) {
	// The far side never answers, so the caller has to fall back to its context.
	p := New("h", io.Discard)
	p.OnRequest = nil
	ctx := testTimeout(t, 100*time.Millisecond)
	if err := p.Call(ctx, "x", nil, nil); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNotSent) {
		t.Fatalf("want the context error of a request that went out (not ErrNotSent), got %v", err)
	}
}

func TestPeerPrefixDistinguishesIDs(t *testing.T) {
	hub, node := pair(t)
	seen := make(chan string, 2)
	node.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		seen <- method
		return struct{}{}, nil
	}
	hub.OnRequest = node.OnRequest
	ctx := testTimeout(t, 5*time.Second)
	requireOK(t, hub.Call(ctx, "a", nil, nil))
	requireOK(t, node.Call(ctx, "b", nil, nil))
	got := map[string]bool{}
	for range 2 {
		got[<-seen] = true
	}
	require(t, got["a"] && got["b"], "missing calls: %+v", got)
}

func TestUnknownJSONLinesAreSkipped(t *testing.T) {
	r, w := io.Pipe()
	p := New("h", io.Discard)
	events := make(chan string, 4)
	p.OnEvent = func(event string, _ json.RawMessage) { events <- event }
	errc := async(func() error { return p.Serve(context.Background(), r) })
	for _, line := range []string{"garbage", `{}`, `{"event":"one"}`, `{"event":"two"}`} {
		if _, err := w.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	_ = w.Close()
	<-errc
	close(events)
	var got []string
	for e := range events {
		got = append(got, e)
	}
	require(t, len(got) == 2 && got[0] == "one" && got[1] == "two", "events = %+v", got)
}

func TestCodedErrorReachesCaller(t *testing.T) {
	a, b := pair(t)
	b.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return nil, &Error{Code: "input_draft", Message: "draft there", Data: json.RawMessage(`{"draft":"hi"}`)}
	}
	err := a.Call(t.Context(), "x", nil, nil)
	var re *Error
	require(t, errors.As(err, &re) && re.Code == "input_draft" && string(re.Data) == `{"draft":"hi"}` && re.Message == "draft there", "got %#v", err)
}

// A caller that stopped waiting before dispatch must not start work on the remote machine.
func TestCanceledCallDoesNotSend(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(map[bool]string{false: "canceled", true: "deadline"}[expired], func(t *testing.T) {
			var wire bytes.Buffer
			p := New("h", &wire)
			ctx, cancel := context.WithCancel(context.Background())
			if expired {
				cancel()
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			} else {
				cancel()
			}
			defer cancel()
			wantErr := ctx.Err()
			if err := p.Call(ctx, "session.start", map[string]string{"prompt": "hello"}, nil); !errors.Is(err, wantErr) ||
				!errors.Is(err, ErrNotSent) || err.Error() != wantErr.Error() {
				t.Fatalf("call = %v, want %v marked not sent", err, wantErr)
			}
			requireEqual(t, wire.Len(), 0)
		})
	}
}

type callMarshalFunc func() ([]byte, error)

func (f callMarshalFunc) MarshalJSON() ([]byte, error) { return f() }

func TestCallCanceledDuringMarshalDoesNotSend(t *testing.T) {
	var wire bytes.Buffer
	p := New("h", &wire)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	params := callMarshalFunc(func() ([]byte, error) {
		cancel()
		return []byte(`{}`), nil
	})
	if err := p.Call(ctx, "session.start", params, nil); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrNotSent) {
		t.Fatalf("call = %v, want canceled, not sent", err)
	}
	requireEqual(t, wire.Len(), 0)
}

// stuckWriter blocks every Write until release is closed, like SSH stdin to a frozen node; then it records the
// bytes. started gets a signal per Write that has begun.
type stuckWriter struct {
	release chan struct{}
	started chan struct{}
	mu      sync.Mutex
	wire    bytes.Buffer
}

func newStuckWriter() *stuckWriter {
	return &stuckWriter{release: make(chan struct{}), started: make(chan struct{}, 16)}
}

func (w *stuckWriter) Write(b []byte) (int, error) {
	w.started <- struct{}{}
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.wire.Write(b)
}

func (w *stuckWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.wire.String()
}

// blockWriter has p send a Notify that sticks in Write, so the writer is busy for whatever comes next.
func blockWriter(t *testing.T, p *Peer, w *stuckWriter) {
	t.Helper()
	go func() { _ = p.Notify("stuck", nil) }()
	receiveWithin(t, w.started, time.Second, "first write did not start")
}

func TestCallCanceledBeforeWriterAvailableDoesNotSend(t *testing.T) {
	w := newStuckWriter()
	p := New("h", w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	marshaled := make(chan struct{})
	params := callMarshalFunc(func() ([]byte, error) {
		close(marshaled)
		return []byte(`{}`), nil
	})
	// Another outbound message owns the writer until after this call loses its caller.
	blockWriter(t, p, w)
	done := async(func() error { return p.Call(ctx, "session.start", params, nil) })
	select {
	case <-marshaled:
	case <-time.After(time.Second):
		close(w.release)
		t.Fatal("request did not reach serialization")
	}
	cancel()
	if err := receiveWithin(t, done, time.Second, "canceled call did not return while the writer was busy"); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrNotSent) {
		t.Fatalf("call = %v, want canceled, not sent", err)
	}
	close(w.release)
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(w.String(), "session.start") {
		t.Fatalf("queued canceled request reached wire: %s", w.String())
	}
}

// A write stuck on the wire must not hold later calls past their own deadline (#2994).
func TestCallDeadlineWhileWriterBlocked(t *testing.T) {
	w := newStuckWriter()
	p := New("h", w)
	blockWriter(t, p, w)
	ctx := testTimeout(t, 200*time.Millisecond)
	start := time.Now()
	done := async(func() error { return p.Call(ctx, "session.start", nil, nil) })
	select {
	case err := <-done:
		require(t, errors.Is(err, context.DeadlineExceeded) && errors.Is(err, ErrNotSent), "call = %v, want deadline exceeded, not sent", err)
		if took := time.Since(start); took > time.Second {
			t.Fatalf("call took %v, want about its 200ms deadline", took)
		}
	case <-time.After(2 * time.Second):
		close(w.release)
		t.Fatal("call still blocked behind a stuck write 2s after its 200ms deadline")
	}
	close(w.release)
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(w.String(), "session.start") {
		t.Fatalf("timed-out request reached wire after the writer freed up: %s", w.String())
	}
}

// Close wakes calls and notifications waiting for a stuck writer with ErrClosed (#2994).
func TestCloseWakesWritersWaitingBehindStuckWrite(t *testing.T) {
	w := newStuckWriter()
	p := New("h", w)
	defer close(w.release)
	blockWriter(t, p, w)
	callDone := make(chan error, 1)
	notifyDone := make(chan error, 1)
	go func() { callDone <- p.Call(context.Background(), "session.start", nil, nil) }()
	go func() { notifyDone <- p.Notify("later", nil) }()
	time.Sleep(50 * time.Millisecond)
	p.Close(nil)
	for name, ch := range map[string]chan error{"call": callDone, "notify": notifyDone} {
		select {
		case err := <-ch:
			require(t, errors.Is(err, ErrClosed) && errors.Is(err, ErrNotSent) && !errors.Is(err, ErrDropped), "%s = %v, want ErrClosed, not sent", name, err)
		case <-time.After(time.Second):
			t.Fatalf("%s still blocked behind a stuck write after Close", name)
		}
	}
}

func TestCancelReachesTheHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub, node := pair(t)
		node.Cancels = map[string]bool{"wait": true}
		ended := make(chan string, 2)
		hub.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
			select {
			case <-ctx.Done():
				ended <- method + " cancelled"
			case <-time.After(300 * time.Millisecond):
				ended <- method + " ran on"
			}
			return nil, nil
		}
		for _, method := range []string{"wait", "other"} {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			requireErrorIs(t, node.Call(ctx, method, nil, nil), context.DeadlineExceeded)
			cancel()
			select {
			case got := <-ended:
				want := map[string]string{"wait": "wait cancelled", "other": "other ran on"}[method]
				require(t, got == want, "got %q, want %q", got, want)
			case <-time.After(2 * time.Second):
				t.Fatalf("%s: the handler never ended", method)
			}
		}
	})
}

func TestConnContextOutlivesTheRequest(t *testing.T) {
	hub, node := pair(t)
	type seen struct{ req, conn context.Context }
	got := make(chan seen, 1)
	hub.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		got <- seen{ctx, ConnContext(ctx)}
		return nil, nil
	}
	requireOK(t, node.Call(context.Background(), "watch", nil, nil))
	s := <-got
	receiveWithin(t, s.req.Done(), 2*time.Second, "the request's ctx did not end with its reply")
	if s.conn.Err() != nil {
		t.Fatalf("the connection's ctx ended with the request: %v", s.conn.Err())
	}
	require(t, ConnContext(context.Background()) != nil, "a ctx that did not come from Serve is its own connection")
}

func receiveWithin[T any](t *testing.T, ch <-chan T, timeout time.Duration, failure string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(timeout):
		t.Fatal(failure)
	}
	var zero T
	return zero
}

func require(t *testing.T, ok bool, format string, args ...any) {
	if !ok {
		t.Helper()
		t.Fatalf(format, args...)
	}
}

func check(t *testing.T, ok bool, format string, args ...any) {
	if !ok {
		t.Helper()
		t.Errorf(format, args...)
	}
}

func requireOK(t *testing.T, err error) {
	if err != nil {
		t.Helper()
		t.Fatal(err)
	}
}

func requireErrorIs(t *testing.T, got, want error) {
	if !errors.Is(got, want) {
		t.Helper()
		t.Fatalf("got %v, want %v", got, want)
	}
}

func requireEqual[T comparable](t *testing.T, got, want T) {
	if got != want {
		t.Helper()
		t.Fatalf("got %v, want %v", got, want)
	}
}

func checkEqual[T comparable](t *testing.T, got, want T) {
	if got != want {
		t.Helper()
		t.Errorf("got %v, want %v", got, want)
	}
}

func testTimeout(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), d)
	t.Cleanup(cancel)
	return ctx
}

func async[T any](fn func() T) <-chan T {
	result := make(chan T, 1)
	go func() { result <- fn() }()
	return result
}

func ready[T any](ch <-chan T) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func testWriter(t *testing.T, w io.Writer) *laneWriter {
	closed := make(chan struct{})
	t.Cleanup(func() { close(closed) })
	return newLaneWriter(w, closed, func(error) {}, nil)
}

func acceptOn(p *Peer, conn io.ReadWriter) error {
	line, rest, err := ReadFirstLine(conn, resumeLineMax)
	if err != nil {
		return err
	}
	req, ok := ParseResume(line)
	if !ok {
		return io.ErrUnexpectedEOF
	}
	return p.AcceptResume(req, rest, conn)
}

func serveDuplex(t *testing.T, left *Peer, a io.ReadWriteCloser, right *Peer, b io.ReadWriteCloser) {
	t.Helper()
	var readers sync.WaitGroup
	readers.Go(func() { left.Serve(context.Background(), a) })
	readers.Go(func() { right.Serve(context.Background(), b) })
	t.Cleanup(func() { _ = a.Close(); _ = b.Close(); readers.Wait() })
}

func TestQuiescentRejectsBothEndsOfPackageRequest(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	a, b := pipePair(t, "node", "runtime", func(a, b *Peer) {
		a.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			close(entered)
			<-release
			return true, nil
		}
	})
	if !a.Quiescent() || !b.Quiescent() {
		t.Fatal("quiet peers rejected")
	}
	done := make(chan error, 1)
	go func() { done <- b.Call(t.Context(), "runtime.package", struct{}{}, nil) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("request not delivered")
	}
	busy := !a.Quiescent() && !b.Quiescent()
	close(release)
	if err := <-done; err != nil || !busy {
		t.Fatalf("in-flight request: busy=%v err=%v", busy, err)
	}
	a.Close(io.EOF)
	if a.Quiescent() {
		t.Fatal("closed peer declared idle")
	}
}

func TestWithAfterDispatchedChainsCallbacksBeforeReply(t *testing.T) {
	entered := make(chan struct{})
	releaseReply := make(chan struct{})
	hub, node := pair(t)
	node.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		close(entered)
		<-releaseReply
		return map[string]any{"ok": true}, nil
	}

	outerFired := make(chan struct{})
	innerFired := make(chan struct{})
	ctx := WithAfterDispatched(testTimeout(t, 5*time.Second), func() { close(outerFired) })
	ctx = WithAfterDispatched(ctx, func() { close(innerFired) })

	callDone := make(chan error, 1)
	go func() {
		callDone <- hub.Call(ctx, "slow.op", map[string]any{}, nil)
	}()

	// BOTH chained callbacks MUST fire immediately upon request wire dispatch, BEFORE reply is released!
	for name, ch := range map[string]chan struct{}{"outer": outerFired, "inner": innerFired} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			close(releaseReply)
			t.Fatalf("%s WithAfterDispatched callback did not fire before reply", name)
		}
	}
	select {
	case err := <-callDone:
		t.Fatalf("Call returned prematurely before reply released: %v", err)
	default:
	}

	<-entered
	close(releaseReply)
	requireOK(t, <-callDone)
}
