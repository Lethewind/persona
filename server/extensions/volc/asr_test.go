package volc

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/volc/volctest"
)

// stallWriteConn wraps a real net.Conn so tests can deterministically block subsequent writes (simulating a half-open
// silent TCP peer with a full send buffer) without time.Sleep or kernel buffer-size assumptions.
type stallWriteConn struct {
	net.Conn
	blockWrites  atomic.Bool
	failWrites   atomic.Bool
	writeBlocked chan struct{}
	stalledFrame chan []byte
	closed       chan struct{}
	blockOnce    sync.Once
	closeOnce    sync.Once
}

func newStallWriteConn(c net.Conn) *stallWriteConn {
	return &stallWriteConn{
		Conn:         c,
		writeBlocked: make(chan struct{}),
		stalledFrame: make(chan []byte, 1),
		closed:       make(chan struct{}),
	}
}

var errTestWrite = errors.New("test upstream write failure")

func (c *stallWriteConn) Write(p []byte) (int, error) {
	if c.failWrites.Load() {
		c.blockOnce.Do(func() { close(c.writeBlocked) })
		return 0, errTestWrite
	}
	if c.blockWrites.Load() {
		c.blockOnce.Do(func() { close(c.writeBlocked) })
		select {
		case c.stalledFrame <- bytes.Clone(p):
		default:
		}
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *stallWriteConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func testServerResult(seq int32, last bool, payload []byte) []byte {
	var b bytes.Buffer
	flags := byte(flagPosSeq)
	if last {
		flags, seq = flagNegSeq, -seq
	}
	z := gzipBytes(payload)
	b.Write([]byte{0x11, msgFullServer<<4 | flags, serJSON<<4 | compGzip, 0})
	_ = binary.Write(&b, binary.BigEndian, seq)
	_ = binary.Write(&b, binary.BigEndian, uint32(len(z)))
	b.Write(z)
	return b.Bytes()
}

func testServerError(code uint32, payload string) []byte {
	var b bytes.Buffer
	b.Write([]byte{0x11, msgError << 4, serNone<<4 | compNone, 0})
	_ = binary.Write(&b, binary.BigEndian, code)
	_ = binary.Write(&b, binary.BigEndian, uint32(len(payload)))
	b.WriteString(payload)
	return b.Bytes()
}

// installStallDial replaces asrDial for the test so each dialed upstream socket is wrapped in a stallWriteConn.
// onDial is invoked with the 1-based dial index and the newly wrapped conn before the HTTP upgrade completes.
func installStallDial(t *testing.T, onDial func(n int, c *stallWriteConn)) {
	t.Helper()
	oldDial := asrDial
	var dials atomic.Int32
	t.Cleanup(func() { asrDial = oldDial })
	asrDial = func(ctx context.Context, url string, h http.Header) (*websocket.Conn, *http.Response, error) {
		n := int(dials.Add(1))
		tr := &http.Transport{
			DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
				raw, err := (&net.Dialer{}).DialContext(dctx, network, addr)
				if err != nil {
					return nil, err
				}
				sc := newStallWriteConn(raw)
				if onDial != nil {
					onDial(n, sc)
				}
				return sc, nil
			},
		}
		t.Cleanup(tr.CloseIdleConnections)
		return websocket.Dial(ctx, url, &websocket.DialOptions{
			HTTPHeader: h,
			HTTPClient: &http.Client{Transport: tr},
		})
	}
}

// newSilentStallSession completes a real ASR handshake, then arms the next client write to stall. The session's reader
// runs, but no job forwarder does: direct pump tests can therefore distinguish synchronous handling from reader events.
func newSilentStallSession(t *testing.T, ask asrAsk) (*asrSession, *stallWriteConn, func()) {
	t.Helper()
	var mu sync.Mutex
	var conn *stallWriteConn
	installStallDial(t, func(_ int, sc *stallWriteConn) {
		mu.Lock()
		conn = sc
		mu.Unlock()
	})
	base, waitSrv := startSilentASRServer(t, func(ctx context.Context, _ int, c *websocket.Conn) {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
		_, _, _ = c.Read(ctx)
	})
	endpoint := endpointLive
	if ask.speakers {
		endpoint = endpointReplay
	}
	s, err := dialASRAt(context.Background(), base, credentials{key: "k"}, ASRModels[0], endpoint, nil, ask)
	if err != nil {
		t.Fatalf("dialASRAt: %v", err)
	}
	t.Cleanup(s.close)
	mu.Lock()
	sc := conn
	mu.Unlock()
	sc.blockWrites.Store(true)
	return s, sc, waitSrv
}

// dialManagerSink gives a direct job.pump test a real manager socket that accepts and discards warnings and frames.
func dialManagerSink(t *testing.T) *websocket.Conn {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return c
}

func waitClosed(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

// stalledAudioPCM unwraps the client-masked WebSocket frame and its compressed ASR audio payload. It lets the hole test
// prove that the write which stalled was silence padding rather than ordinary post-hole audio.
func stalledAudioPCM(t *testing.T, c *stallWriteConn) []byte {
	t.Helper()
	var frame []byte
	select {
	case frame = <-c.stalledFrame:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for the stalled wire frame")
	}
	if len(frame) < 6 || frame[0]&0x0f != byte(websocket.MessageBinary) || frame[1]&0x80 == 0 {
		t.Fatalf("stalled frame is not a masked binary WebSocket frame: %x", frame)
	}
	length := uint64(frame[1] & 0x7f)
	off := 2
	switch length {
	case 126:
		if len(frame) < off+2 {
			t.Fatal("short WebSocket extended length")
		}
		length = uint64(binary.BigEndian.Uint16(frame[off : off+2]))
		off += 2
	case 127:
		if len(frame) < off+8 {
			t.Fatal("short WebSocket extended length")
		}
		length = binary.BigEndian.Uint64(frame[off : off+8])
		off += 8
	}
	if length > uint64(len(frame)) || uint64(off+4)+length > uint64(len(frame)) {
		t.Fatal("short masked WebSocket payload")
	}
	mask := frame[off : off+4]
	off += 4
	payload := slices.Clone(frame[off : off+int(length)])
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	if len(payload) < 12 || payload[1]>>4 != msgAudioOnly {
		t.Fatalf("stalled WebSocket payload is not ASR audio: %x", payload)
	}
	header := int(payload[0]&0x0f) * 4
	if header < 4 || len(payload) < header+8 {
		t.Fatal("short ASR audio header")
	}
	rest := payload[header:]
	compressed := uint64(binary.BigEndian.Uint32(rest[4:8]))
	if compressed > uint64(len(rest[8:])) {
		t.Fatal("short compressed ASR audio payload")
	}
	pcm, err := gunzipBytes(rest[8 : 8+int(compressed)])
	if err != nil {
		t.Fatalf("decompress stalled ASR audio: %v", err)
	}
	return pcm
}

func waitSessionEventsClosed(t *testing.T, s *asrSession) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-s.events:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for asrSession reader to close events")
		}
	}
}

// startSilentASRServer accepts ASR connections, completes the initial request/ack handshake, optionally echoes audio
// frames, and keeps the socket open silently when asked.
func startSilentASRServer(t *testing.T, onAccept func(ctx context.Context, n int, c *websocket.Conn)) (string, func()) {
	t.Helper()
	var n atomic.Int32
	var wg sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wg.Add(1)
		defer wg.Done()
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		onAccept(r.Context(), int(n.Add(1)), c)
	}))
	wait := func() {
		srv.Close()
		wg.Wait()
	}
	t.Cleanup(wait)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v3/sauc/", wait
}

func TestASRSessionWriteTimeoutAndCancel(t *testing.T) {
	oldWriteWait := asrWriteWait
	t.Cleanup(func() { asrWriteWait = oldWriteWait })

	t.Run("send times out on stalled write and closes socket and reader", func(t *testing.T) {
		asrWriteWait = 40 * time.Millisecond
		var mu sync.Mutex
		var conn *stallWriteConn
		installStallDial(t, func(_ int, sc *stallWriteConn) {
			mu.Lock()
			conn = sc
			mu.Unlock()
		})
		base, _ := startSilentASRServer(t, func(ctx context.Context, _ int, c *websocket.Conn) {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
			// Keep connection open silently until client tears it down.
			_, _, _ = c.Read(ctx)
		})

		s, err := dialASRAt(context.Background(), base, credentials{key: "k"}, ASRModels[0], endpointLive, nil, asrAsk{})
		if err != nil {
			t.Fatalf("dialASRAt: %v", err)
		}
		defer s.close()

		mu.Lock()
		sc := conn
		mu.Unlock()
		sc.blockWrites.Store(true)

		err = s.send(context.Background(), make([]byte, packetBytes))
		if err == nil || kindOf(err) != failNetwork || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("send err = %v (kind=%s), want network context.DeadlineExceeded", err, kindOf(err))
		}
		waitClosed(t, sc.closed, "stalled send socket close")
		waitSessionEventsClosed(t, s)

		// Socket must remain unusable after write timeout so out-of-order frames cannot be sent.
		if err := s.send(context.Background(), make([]byte, packetBytes)); err == nil {
			t.Fatal("expected follow-up send on timed-out session to fail")
		}
	})

	t.Run("finish times out on stalled write and closes socket and reader", func(t *testing.T) {
		asrWriteWait = 40 * time.Millisecond
		var mu sync.Mutex
		var conn *stallWriteConn
		installStallDial(t, func(_ int, sc *stallWriteConn) {
			mu.Lock()
			conn = sc
			mu.Unlock()
		})
		gotAudio := make(chan struct{})
		base, _ := startSilentASRServer(t, func(ctx context.Context, _ int, c *websocket.Conn) {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			close(gotAudio)
			_, _, _ = c.Read(ctx)
		})

		s, err := dialASRAt(context.Background(), base, credentials{key: "k"}, ASRModels[0], endpointLive, nil, asrAsk{})
		if err != nil {
			t.Fatalf("dialASRAt: %v", err)
		}
		defer s.close()

		if err := s.send(context.Background(), make([]byte, packetBytes)); err != nil {
			t.Fatalf("initial send: %v", err)
		}
		waitClosed(t, gotAudio, "server receiving initial audio packet")

		mu.Lock()
		sc := conn
		mu.Unlock()
		sc.blockWrites.Store(true)

		err = s.finish(context.Background())
		if err == nil || kindOf(err) != failNetwork || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("finish err = %v (kind=%s), want network context.DeadlineExceeded", err, kindOf(err))
		}
		waitClosed(t, sc.closed, "stalled finish socket close")
		waitSessionEventsClosed(t, s)
	})

	t.Run("parent ctx cancellation unblocks stalled send and finish before write timeout", func(t *testing.T) {
		for _, op := range []string{"send", "finish"} {
			t.Run(op, func(t *testing.T) {
				asrWriteWait = 10 * time.Second
				var mu sync.Mutex
				var conn *stallWriteConn
				installStallDial(t, func(_ int, sc *stallWriteConn) {
					mu.Lock()
					conn = sc
					mu.Unlock()
				})
				base, _ := startSilentASRServer(t, func(ctx context.Context, _ int, c *websocket.Conn) {
					if _, _, err := c.Read(ctx); err != nil {
						return
					}
					_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
					_, _, _ = c.Read(ctx)
				})

				s, err := dialASRAt(context.Background(), base, credentials{key: "k"}, ASRModels[0], endpointLive, nil, asrAsk{})
				if err != nil {
					t.Fatalf("dialASRAt: %v", err)
				}
				defer s.close()

				mu.Lock()
				sc := conn
				mu.Unlock()
				sc.blockWrites.Store(true)

				ctx, cancel := context.WithCancel(context.Background())
				errCh := make(chan error, 1)
				go func() {
					if op == "send" {
						errCh <- s.send(ctx, make([]byte, packetBytes))
					} else {
						errCh <- s.finish(ctx)
					}
				}()

				waitClosed(t, sc.writeBlocked, op+" blocking on write")
				cancel()

				select {
				case err := <-errCh:
					if err == nil || kindOf(err) != failNetwork || !errors.Is(err, context.Canceled) {
						t.Fatalf("%s err = %v (kind=%s), want network context.Canceled", op, err, kindOf(err))
					}
				case <-time.After(3 * time.Second):
					t.Fatalf("%s did not unblock on parent ctx cancel", op)
				}
				waitClosed(t, sc.closed, op+" socket close on cancel")
				waitSessionEventsClosed(t, s)
			})
		}
	})

	t.Run("already cancelled parent ctx fails deterministically", func(t *testing.T) {
		for _, op := range []string{"send", "finish"} {
			t.Run(op, func(t *testing.T) {
				asrWriteWait = 10 * time.Second
				var mu sync.Mutex
				var conn *stallWriteConn
				installStallDial(t, func(_ int, sc *stallWriteConn) {
					mu.Lock()
					conn = sc
					mu.Unlock()
				})
				base, _ := startSilentASRServer(t, func(ctx context.Context, _ int, c *websocket.Conn) {
					if _, _, err := c.Read(ctx); err != nil {
						return
					}
					_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
					_, _, _ = c.Read(ctx)
				})

				s, err := dialASRAt(context.Background(), base, credentials{key: "k"}, ASRModels[0], endpointLive, nil, asrAsk{})
				if err != nil {
					t.Fatalf("dialASRAt: %v", err)
				}
				defer s.close()

				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if op == "send" {
					err = s.send(ctx, make([]byte, packetBytes))
				} else {
					err = s.finish(ctx)
				}
				if err == nil || kindOf(err) != failNetwork || !errors.Is(err, context.Canceled) {
					t.Fatalf("%s err = %v (kind=%s), want network context.Canceled", op, err, kindOf(err))
				}
				mu.Lock()
				sc := conn
				mu.Unlock()
				waitClosed(t, sc.closed, op+" socket close on pre-cancelled ctx")
				waitSessionEventsClosed(t, s)
			})
		}
	})

	t.Run("normal send and finish succeed under write timeout", func(t *testing.T) {
		asrWriteWait = 5 * time.Second
		fv := fake(t)
		s, err := dialASR(context.Background(), credentials{key: "k"}, ASRModels[0], endpointLive, nil)
		if err != nil {
			t.Fatalf("dialASR: %v", err)
		}
		defer s.close()

		pcm := volctest.PCM(line(1, 0.4, 0.4))
		for len(pcm) > 0 {
			n := min(len(pcm), packetBytes)
			if err := s.send(context.Background(), pcm[:n]); err != nil {
				t.Fatalf("send: %v", err)
			}
			pcm = pcm[n:]
		}
		if err := s.finish(context.Background()); err != nil {
			t.Fatalf("finish: %v", err)
		}

		var gotLast bool
		deadline := time.After(3 * time.Second)
		for !gotLast {
			select {
			case ev, ok := <-s.events:
				if !ok {
					t.Fatal("events closed before final result")
				}
				if ev.err != nil {
					t.Fatalf("unexpected session error: %v", ev.err)
				}
				if ev.last {
					gotLast = true
				}
			case <-deadline:
				t.Fatal("timed out waiting for final result")
			}
		}
		waitSessionEventsClosed(t, s)
		if sess := fv.Session(0); sess == nil || !sess.Last {
			t.Fatalf("expected fake session to receive finish packet: %+v", sess)
		}
	})
}

func dialTrackedJob(t *testing.T, pl *Plugin) (*manager, <-chan struct{}) {
	t.Helper()
	jobDone := make(chan struct{})
	var once sync.Once
	h := pl.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer once.Do(func() { close(jobDone) })
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/transcription/volc/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		c.CloseNow()
		<-done
	})
	m := &manager{t: t, c: c, frames: make(chan wire.TranscriptionFrame, 1024)}
	go func() {
		defer close(done)
		defer close(m.frames)
		for {
			_, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			var f wire.TranscriptionFrame
			if err := json.Unmarshal(b, &f); err != nil {
				t.Errorf("frame %s: %v", b, err)
				return
			}
			m.frames <- f
		}
	}()
	return m, jobDone
}

func TestJobRunHandlesUpstreamWriteTimeout(t *testing.T) {
	oldWriteWait := asrWriteWait
	oldBase := asrBase
	t.Cleanup(func() {
		asrWriteWait = oldWriteWait
		asrBase = oldBase
	})

	t.Run("stalled live send retries on a new session and completes", func(t *testing.T) {
		fast(t)
		liveQuietEnd = 10 * time.Second
		asrWriteWait = 40 * time.Millisecond

		var mu sync.Mutex
		conns := map[int]*stallWriteConn{}
		installStallDial(t, func(n int, sc *stallWriteConn) {
			mu.Lock()
			conns[n] = sc
			mu.Unlock()
		})

		base, waitSrv := startSilentASRServer(t, func(ctx context.Context, n int, c *websocket.Conn) {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			if n == 1 {
				// Arm the write stall strictly before sending the handshake ack so the first audio packet always blocks.
				mu.Lock()
				conns[n].blockWrites.Store(true)
				mu.Unlock()
				_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
				_, _, _ = c.Read(ctx)
				return
			}
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
			for seq := int32(2); ; seq++ {
				_, raw, err := c.Read(ctx)
				if err != nil {
					return
				}
				if len(raw) >= 8 && int32(binary.BigEndian.Uint32(raw[4:8])) < 0 {
					_ = c.Write(ctx, websocket.MessageBinary, testServerResult(seq, true,
						[]byte(`{"audio_info":{"duration":600},"result":{"utterances":[{"text":"recovered","start_time":0,"end_time":600,"definite":true}]}}`)))
					_ = c.Close(websocket.StatusNormalClosure, "")
					return
				}
			}
		})
		asrBase = base

		m, jobDone := dialTrackedJob(t, testPlugin(t, settingsForm{}, "k"))
		m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: "live", At: wire.F(0.0)})
		m.until(wire.TFReady)
		m.audio(volctest.PCM(line(1, 0.6, 0.2)))
		early, warn := m.until(wire.TFWarning)
		if warn.Code != wire.TWSessionDropped {
			t.Fatalf("warning = %+v, want %s", warn, wire.TWSessionDropped)
		}
		m.send(wire.TranscriptionFrame{Type: wire.TFEnd})
		rest, _ := m.until(wire.TFDone)
		got := append(append(early, warn), rest...)
		if !slices.Equal(texts(got), []string{"recovered"}) {
			t.Fatalf("sentences = %v, want [recovered] (%s)", texts(got), frameList(got))
		}
		waitClosed(t, jobDone, "job.run exit after retry recovery")
		mu.Lock()
		c1 := conns[1]
		dials := len(conns)
		mu.Unlock()
		if dials != 2 {
			t.Fatalf("dialed %d live sessions, want exactly one retry", dials)
		}
		waitClosed(t, c1.closed, "first stalled upstream conn close")
		waitSrv()
	})

	t.Run("persistent stalled live send converges to fatal upstream_unavailable without hanging", func(t *testing.T) {
		fast(t)
		liveQuietEnd = 10 * time.Second
		asrWriteWait = 40 * time.Millisecond

		var mu sync.Mutex
		var allConns []*stallWriteConn
		bySession := map[int]*stallWriteConn{}
		installStallDial(t, func(n int, sc *stallWriteConn) {
			mu.Lock()
			allConns = append(allConns, sc)
			bySession[n] = sc
			mu.Unlock()
		})

		base, waitSrv := startSilentASRServer(t, func(ctx context.Context, n int, c *websocket.Conn) {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			mu.Lock()
			bySession[n].blockWrites.Store(true)
			mu.Unlock()
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
			_, _, _ = c.Read(ctx)
		})
		asrBase = base

		m, jobDone := dialTrackedJob(t, testPlugin(t, settingsForm{}, "k"))
		m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: "live", At: wire.F(0.0)})
		m.until(wire.TFReady)
		m.audio(volctest.PCM(line(1, 0.6, 0.2)))

		_, fatal := m.until(wire.TFError)
		if !fatal.Fatal || fatal.Code != wire.TEUpstreamUnavailable || !strings.Contains(fatal.Message, context.DeadlineExceeded.Error()) {
			t.Fatalf("fatal = %+v, want fatal %s mentioning deadline exceeded", fatal, wire.TEUpstreamUnavailable)
		}
		waitClosed(t, jobDone, "job.run exit after persistent write timeouts")
		mu.Lock()
		conns := slices.Clone(allConns)
		mu.Unlock()
		if len(conns) != len(retryDelays)+1 {
			t.Fatalf("dialed %d sessions, want %d", len(conns), len(retryDelays)+1)
		}
		for i, sc := range conns {
			waitClosed(t, sc.closed, fmt.Sprintf("upstream conn %d close", i+1))
		}
		waitSrv()
	})

	t.Run("stalled live finish exits promptly instead of blocking job.run", func(t *testing.T) {
		fast(t)
		liveQuietEnd = 10 * time.Second
		asrFinalWait = 10 * time.Second
		asrWriteWait = 40 * time.Millisecond

		var mu sync.Mutex
		var conn *stallWriteConn
		dials := 0
		installStallDial(t, func(_ int, sc *stallWriteConn) {
			mu.Lock()
			conn = sc
			dials++
			mu.Unlock()
		})

		base, waitSrv := startSilentASRServer(t, func(ctx context.Context, _ int, c *websocket.Conn) {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
			// Receive the first audio packet, then arm the stall before answering so finish blocks deterministically.
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			mu.Lock()
			conn.blockWrites.Store(true)
			mu.Unlock()
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(2, false,
				[]byte(`{"audio_info":{"duration":200},"result":{"utterances":[{"text":"before-stall","start_time":0,"end_time":200,"definite":true}]}}`)))
			_, _, _ = c.Read(ctx)
		})
		asrBase = base

		m, jobDone := dialTrackedJob(t, testPlugin(t, settingsForm{}, "k"))
		m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: "live", At: wire.F(0.0)})
		m.until(wire.TFReady)
		m.audio(volctest.PCM(line(1, 0.2, 0)))
		// Wait until the server has read packet #1, armed blockWrites, and sent the definite sentence.
		_, sent := m.until(wire.TFSentence)
		if sent.Text == nil || *sent.Text != "before-stall" {
			t.Fatalf("sentence = %+v, want before-stall", sent)
		}
		m.send(wire.TranscriptionFrame{Type: wire.TFEnd})

		got, _ := m.until(wire.TFDone)
		var droppedWarn bool
		for _, f := range got {
			if f.Type == wire.TFWarning && f.Code == wire.TWSessionDropped {
				droppedWarn = true
			}
		}
		if !droppedWarn {
			t.Fatalf("expected session_dropped warning on finish write timeout: %s", frameList(got))
		}
		waitClosed(t, jobDone, "job.run exit after finish write timeout")
		mu.Lock()
		sc := conn
		gotDials := dials
		mu.Unlock()
		if gotDials != 1 {
			t.Fatalf("dialed %d live sessions after finish timeout, want no retry", gotDials)
		}
		waitClosed(t, sc.closed, "upstream conn close after finish timeout")
		waitSrv()
	})

	t.Run("live finish drains a result queued during the stalled write", func(t *testing.T) {
		fast(t)
		liveQuietEnd = 10 * time.Second
		asrFinalWait = 10 * time.Second
		asrWriteWait = 40 * time.Millisecond

		var mu sync.Mutex
		var conn *stallWriteConn
		installStallDial(t, func(_ int, sc *stallWriteConn) {
			mu.Lock()
			conn = sc
			mu.Unlock()
		})
		gotAudio := make(chan struct{})
		base, waitSrv := startSilentASRServer(t, func(ctx context.Context, _ int, c *websocket.Conn) {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			mu.Lock()
			sc := conn
			sc.blockWrites.Store(true)
			mu.Unlock()
			close(gotAudio)
			// The job is now blocked in finish. Its reader can queue this final result before the write deadline fires.
			<-sc.writeBlocked
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(2, true,
				[]byte(`{"audio_info":{"duration":200},"result":{"utterances":[{"text":"late-live-finish","start_time":0,"end_time":200,"definite":true}]}}`)))
			_, _, _ = c.Read(ctx)
		})
		asrBase = base

		m, jobDone := dialTrackedJob(t, testPlugin(t, settingsForm{}, "k"))
		m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: "live", At: wire.F(0.0)})
		m.until(wire.TFReady)
		m.audio(volctest.PCM(line(1, 0.2, 0)))
		waitClosed(t, gotAudio, "live finish server receiving audio")
		m.send(wire.TranscriptionFrame{Type: wire.TFEnd})
		got, _ := m.until(wire.TFDone)
		if !slices.Equal(texts(got), []string{"late-live-finish"}) {
			t.Fatalf("late live-finish sentences = %v (%s)", texts(got), frameList(got))
		}
		usage := false
		for _, f := range got {
			if f.Type == wire.TFUsage && f.Sessions == 1 && near(f.Seconds, 0.2) {
				usage = true
			}
		}
		if !usage {
			t.Fatalf("late live-finish usage missing from %s", frameList(got))
		}
		waitClosed(t, jobDone, "job.run exit after draining late live-finish result")
		mu.Lock()
		sc := conn
		mu.Unlock()
		waitClosed(t, sc.closed, "late live-finish conn close")
		waitSrv()
	})

	t.Run("stalled replay finish retries window and completes", func(t *testing.T) {
		fast(t)
		asrFinalWait = 10 * time.Second
		asrWriteWait = 40 * time.Millisecond

		var mu sync.Mutex
		bySession := map[int]*stallWriteConn{}
		installStallDial(t, func(n int, sc *stallWriteConn) {
			mu.Lock()
			bySession[n] = sc
			mu.Unlock()
		})

		gotPacket1 := make(chan struct{})
		base, waitSrv := startSilentASRServer(t, func(ctx context.Context, n int, c *websocket.Conn) {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
			if n == 1 {
				// Receive the sole 200 ms audio packet, arm the stall, and notify the test before TFEnd triggers finish.
				if _, _, err := c.Read(ctx); err != nil {
					return
				}
				mu.Lock()
				bySession[n].blockWrites.Store(true)
				mu.Unlock()
				close(gotPacket1)
				_, _, _ = c.Read(ctx)
				return
			}
			for seq := int32(2); ; seq++ {
				_, raw, err := c.Read(ctx)
				if err != nil {
					return
				}
				if len(raw) >= 8 && int32(binary.BigEndian.Uint32(raw[4:8])) < 0 {
					_ = c.Write(ctx, websocket.MessageBinary, testServerResult(seq, true,
						[]byte(`{"audio_info":{"duration":200},"result":{"text":"replay-recovered"}}`)))
					_ = c.Close(websocket.StatusNormalClosure, "")
					return
				}
			}
		})
		asrBase = base

		m, jobDone := dialTrackedJob(t, testPlugin(t, settingsForm{}, "k"))
		m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: "replay", Speed: 1000, At: wire.F(0.0)})
		m.until(wire.TFReady)
		m.audio(volctest.PCM(line(1, 0.2, 0)))
		waitClosed(t, gotPacket1, "replay session 1 receiving first audio packet")
		m.send(wire.TranscriptionFrame{Type: wire.TFEnd})
		got, _ := m.until(wire.TFDone)
		if !slices.Equal(texts(got), []string{"replay-recovered"}) {
			t.Fatalf("replay sentences = %v, want [replay-recovered] (%s)", texts(got), frameList(got))
		}
		var droppedWarn, gotWindow bool
		for _, f := range got {
			if f.Type == wire.TFWarning && f.Code == wire.TWSessionDropped {
				droppedWarn = true
			}
			if f.Type == wire.TFWindow && !f.Kept {
				gotWindow = true
			}
		}
		if !droppedWarn || !gotWindow {
			t.Fatalf("expected session_dropped warning and window frame: %s", frameList(got))
		}
		waitClosed(t, jobDone, "replay job.run exit")
		mu.Lock()
		c1 := bySession[1]
		dials := len(bySession)
		mu.Unlock()
		if dials != 2 {
			t.Fatalf("dialed %d replay sessions, want exactly one retry", dials)
		}
		waitClosed(t, c1.closed, "replay stalled conn close")
		waitSrv()
	})
}

// No forwarder reads these sessions, so only pump's synchronous timeout path can mark them failed or warn. The reader
// fallback cannot make these assertions pass.
func TestPumpHandlesWriteTimeoutBeforeReaderEvent(t *testing.T) {
	t.Run("live finish", func(t *testing.T) {
		fast(t)
		oldWriteWait := asrWriteWait
		t.Cleanup(func() { asrWriteWait = oldWriteWait })
		asrWriteWait = 40 * time.Millisecond
		s, _, waitSrv := newSilentStallSession(t, asrAsk{})
		j := &job{pl: testPlugin(t, settingsForm{}, "k"), c: dialManagerSink(t), ctx: context.Background(),
			mode: wire.TranscriptionLive, lastAck: 0.2}
		ss := &sess{s: s, n: 1, at: 0, sentTo: 0.2, until: 0.2, sent: true, paceT: time.Now()}
		j.sessions = []*sess{ss}

		j.pump()

		if !ss.failed || j.warnings != 1 || len(j.retry) != 0 {
			t.Fatalf("finish timeout was not handled by pump: failed=%v warnings=%d retries=%d", ss.failed, j.warnings, len(j.retry))
		}
		s.close()
		waitSessionEventsClosed(t, s)
		waitSrv()
	})

	t.Run("speaker hole padding", func(t *testing.T) {
		speakerTimes(t)
		oldWriteWait := asrWriteWait
		t.Cleanup(func() { asrWriteWait = oldWriteWait })
		asrWriteWait = 40 * time.Millisecond
		ask := asrAsk{speakers: true, ssd: true}
		s, _, waitSrv := newSilentStallSession(t, ask)
		j := &job{pl: testPlugin(t, settingsForm{}, "k"), c: dialManagerSink(t), ctx: context.Background(),
			mode: wire.TranscriptionReplay, speed: 1000, speakers: true, ssd: true, lastAck: 60}
		ss := &sess{s: s, n: 1, at: 0, sentTo: 60, until: 60, svc: 4.4, paceSvc: 4.4, paceT: time.Now(),
			pad: holePad, sent: true, lastDef: 200, ask: ask}
		j.sessions = []*sess{ss}

		j.pump()

		if !ss.failed || j.warnings != 1 || j.fails != 1 || len(j.retry) != 1 || len(j.sessions) != 0 {
			t.Fatalf("padding timeout was not handled by pump: failed=%v warnings=%d fails=%d retries=%d sessions=%d",
				ss.failed, j.warnings, j.fails, len(j.retry), len(j.sessions))
		}
		s.close()
		waitSessionEventsClosed(t, s)
		waitSrv()
	})
}

// Parent cancellation closes the socket but must not produce a job warning, retry, or failure-policy transition.
func TestJobPumpCancellationStaysOutOfSessionRecovery(t *testing.T) {
	for _, op := range []string{"send", "finish"} {
		t.Run(op, func(t *testing.T) {
			fast(t)
			oldWriteWait := asrWriteWait
			t.Cleanup(func() { asrWriteWait = oldWriteWait })
			asrWriteWait = 10 * time.Second
			s, sc, waitSrv := newSilentStallSession(t, asrAsk{})
			j := &job{pl: testPlugin(t, settingsForm{}, "k"), c: dialManagerSink(t), mode: wire.TranscriptionLive, speed: 1000}
			ss := &sess{s: s, n: 1, at: 0, until: -1, paceT: time.Now()}
			if op == "send" {
				j.ring = ring{at: 0, most: 4 * packetBytes}
				j.ring.add(bytes.Repeat([]byte{1}, packetBytes))
			} else {
				ss.sentTo, ss.until, ss.sent = 0.2, 0.2, true
				j.lastAck = 0.2
			}
			j.sessions = []*sess{ss}
			ctx, cancel := context.WithCancel(context.Background())
			j.ctx = ctx
			done := make(chan struct{})
			go func() {
				defer close(done)
				j.pump()
			}()
			defer func() {
				cancel()
				s.close()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Error("pump did not exit during cleanup")
				}
			}()

			waitClosed(t, sc.writeBlocked, op+" blocking before job cancellation")
			cancel()
			waitClosed(t, done, op+" pump return after job cancellation")

			if ss.failed || j.warnings != 0 || j.fails != 0 || len(j.retry) != 0 || len(j.sessions) != 1 || j.fatal != nil {
				t.Fatalf("cancellation entered session recovery: failed=%v warnings=%d fails=%d retries=%d sessions=%d fatal=%v",
					ss.failed, j.warnings, j.fails, len(j.retry), len(j.sessions), j.fatal)
			}
			if op == "send" && (ss.sent || ss.sentTo != 0 || ss.svc != 0) {
				t.Fatalf("cancelled send advanced state: sent=%v sentTo=%.2f svc=%.2f", ss.sent, ss.sentTo, ss.svc)
			}
			s.close()
			waitSessionEventsClosed(t, s)
			waitSrv()
		})
	}
}

// A plain write error is not a write timeout: pump leaves the session for the reader, which can still consume the
// service's queued error frame. No job recovery runs before that reader event.
func TestJobPumpKeepsNonTimeoutWriteFailureReaderLed(t *testing.T) {
	fast(t)
	oldWriteWait := asrWriteWait
	t.Cleanup(func() { asrWriteWait = oldWriteWait })
	asrWriteWait = 5 * time.Second
	var mu sync.Mutex
	var conn *stallWriteConn
	installStallDial(t, func(_ int, sc *stallWriteConn) {
		mu.Lock()
		conn = sc
		mu.Unlock()
	})
	sendError := make(chan struct{})
	var errorOnce sync.Once
	releaseError := func() { errorOnce.Do(func() { close(sendError) }) }
	base, waitSrv := startSilentASRServer(t, func(ctx context.Context, _ int, c *websocket.Conn) {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
		<-sendError
		_ = c.Write(ctx, websocket.MessageBinary, testServerError(45000000, "upstream detail"))
	})
	t.Cleanup(releaseError)
	s, err := dialASRAt(context.Background(), base, credentials{key: "k"}, ASRModels[0], endpointLive, nil, asrAsk{})
	if err != nil {
		t.Fatalf("dialASRAt: %v", err)
	}
	defer s.close()
	mu.Lock()
	sc := conn
	mu.Unlock()
	sc.failWrites.Store(true)

	j := &job{pl: testPlugin(t, settingsForm{}, "k"), c: dialManagerSink(t), ctx: context.Background(),
		mode: wire.TranscriptionLive, speed: 1000}
	j.ring = ring{at: 0, most: 4 * packetBytes}
	j.ring.add(bytes.Repeat([]byte{1}, packetBytes))
	ss := &sess{s: s, n: 1, at: 0, until: -1, paceT: time.Now()}
	j.sessions = []*sess{ss}
	j.pump()

	if ss.failed || j.warnings != 0 || j.fails != 0 || len(j.retry) != 0 || len(j.sessions) != 1 {
		t.Fatalf("plain write error bypassed the reader: failed=%v warnings=%d fails=%d retries=%d sessions=%d",
			ss.failed, j.warnings, j.fails, len(j.retry), len(j.sessions))
	}
	if ss.sent || ss.sentTo != 0 || ss.svc != 0 {
		t.Fatalf("failed plain write advanced state: sent=%v sentTo=%.2f svc=%.2f", ss.sent, ss.sentTo, ss.svc)
	}
	select {
	case <-sc.closed:
		t.Fatal("plain write error closed the socket before the reader event")
	default:
	}

	releaseError()
	select {
	case ev := <-s.events:
		var f *failure
		if !errors.As(ev.err, &f) || f.msg != "upstream detail" || f.code != 45000000 {
			t.Fatalf("reader event = %+v, want the upstream error frame", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not consume the upstream error frame after a plain write error")
	}
	waitSessionEventsClosed(t, s)
	waitSrv()
}

// A result can already be queued when a timed-out write fails its session. The replacement replays that audio, so the
// late result must neither emit text nor reset the consecutive-failure count.
func TestJobResultQueuedBeforeWriteTimeoutStaysWithRetry(t *testing.T) {
	j := &job{mode: wire.TranscriptionLive, fails: 2}
	ss := &sess{failed: true, lastDef: 100}
	r := &asrResult{}
	r.AudioInfo.Duration = 600
	r.Result.Utterances = []utterance{{Text: "late-result", Start: 0, End: 200, Definite: true}}

	j.onEvent(sessEv{ss: ss, ev: asrEvent{res: r, last: true}})

	if len(ss.queue) != 0 || ss.lastDef != 100 || j.fails != 2 || ss.dur != 600 || !ss.done {
		t.Fatalf("late result changed failed session: queue=%s lastDef=%d fails=%d dur=%d done=%v",
			frameList(ss.queue), ss.lastDef, j.fails, ss.dur, ss.done)
	}
}

// Live finishing has no replacement session, so its already-queued text must still be handed on. It must not reset the
// job's failure count while doing so.
func TestJobResultQueuedBeforeLiveFinishTimeoutIsStillEmitted(t *testing.T) {
	j := &job{mode: wire.TranscriptionLive, fails: 2}
	ss := &sess{failed: true, finish: true, lastDef: 100}
	r := &asrResult{}
	r.AudioInfo.Duration = 600
	r.Result.Utterances = []utterance{{Text: "late-finish-result", Start: 100, End: 200, Definite: true}}

	j.onEvent(sessEv{ss: ss, ev: asrEvent{res: r, last: true}})

	if len(ss.queue) != 1 || ss.queue[0].Text == nil || *ss.queue[0].Text != "late-finish-result" || ss.lastDef != 200 || j.fails != 2 {
		t.Fatalf("late live-finish result was lost or reset retries: queue=%s lastDef=%d fails=%d", frameList(ss.queue), ss.lastDef, j.fails)
	}
}

// Replay failures have replacement audio too. A late final result must not take the old window, emit its text, or clear
// the failure count while that replacement owns the replay.
func TestJobResultQueuedBeforeReplayWriteTimeoutStaysWithRetry(t *testing.T) {
	j := &job{mode: wire.TranscriptionReplay, fails: 2}
	ss := &sess{failed: true, finish: true, lastDef: 100, at: 0, sentTo: 0.2, until: 0.2}
	r := &asrResult{}
	r.AudioInfo.Duration = 600
	r.Result.Utterances = []utterance{{Text: "late-replay-result", Start: 0, End: 200, Definite: true}}

	j.onEvent(sessEv{ss: ss, ev: asrEvent{res: r, last: true}})

	if len(ss.queue) != 0 || ss.final != nil || j.fails != 2 || ss.dur != 600 || !ss.done {
		t.Fatalf("late replay result escaped its retry: queue=%s final=%v fails=%d dur=%d done=%v",
			frameList(ss.queue), ss.final != nil, j.fails, ss.dur, ss.done)
	}
}

// A speaker session sends silence before audio after a hole. A stall on that padding write must use the same retry path
// as an audio write, without losing the speaker ids or leaving the job's event loop blocked.
func TestSpeakerJobWriteTimeoutAcrossHole(t *testing.T) {
	speakerTimes(t)
	oldWriteWait := asrWriteWait
	oldBase := asrBase
	t.Cleanup(func() {
		asrWriteWait = oldWriteWait
		asrBase = oldBase
	})
	asrWriteWait = 40 * time.Millisecond

	var mu sync.Mutex
	bySession := map[int]*stallWriteConn{}
	installStallDial(t, func(n int, sc *stallWriteConn) {
		mu.Lock()
		bySession[n] = sc
		mu.Unlock()
	})

	firstAudioRead := make(chan struct{})
	base, waitSrv := startSilentASRServer(t, func(ctx context.Context, n int, c *websocket.Conn) {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
		if n == 1 {
			// Read all eight audio packets before the hole. The definite result gives the session a speaker and a retry point.
			for packet := 1; packet <= 8; packet++ {
				if _, _, err := c.Read(ctx); err != nil {
					return
				}
				if packet == 5 {
					_ = c.Write(ctx, websocket.MessageBinary, testServerResult(6, false,
						[]byte(`{"audio_info":{"duration":200},"result":{"utterances":[{"text":"before-hole","start_time":0,"end_time":200,"definite":true,"additions":{"speaker_id":"0"}}]}}`)))
				}
			}
			// No write is in flight after the eighth packet was read. The next write is the hole's silence padding.
			mu.Lock()
			bySession[n].blockWrites.Store(true)
			mu.Unlock()
			close(firstAudioRead)
			_, _, _ = c.Read(ctx)
			return
		}
		for seq := int32(2); ; seq++ {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			if len(raw) >= 8 && int32(binary.BigEndian.Uint32(raw[4:8])) < 0 {
				_ = c.Write(ctx, websocket.MessageBinary, testServerResult(seq, true,
					[]byte(`{"audio_info":{"duration":6200},"result":{"utterances":[{"text":"speaker-recovered","start_time":4400,"end_time":5400,"definite":true,"additions":{"speaker_id":"7"}}]}}`)))
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	})
	asrBase = base

	m, jobDone := dialTrackedJob(t, testPlugin(t, settingsForm{}, "k"))
	m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: "replay", Speed: 1000, At: wire.F(0.0), Speakers: true})
	_, ready := m.until(wire.TFReady)
	if !slices.Contains(ready.Features, wire.TranscriptionSpeakers) {
		t.Fatalf("ready features = %v, want speakers", ready.Features)
	}
	m.audio(volctest.PCM(line(1, 1.0, 0.6)))
	waitClosed(t, firstAudioRead, "speaker session reading audio before the hole")
	early, sent := m.until(wire.TFSentence)
	if sent.Text == nil || *sent.Text != "before-hole" || sent.Speaker != "1:0" {
		t.Fatalf("first speaker sentence = %+v", sent)
	}

	m.send(wire.TranscriptionFrame{Type: wire.TFSeek, At: wire.F(60.0)})
	m.audio(volctest.PCM(line(2, 1.0, 0.8)))
	beforeWarn, warn := m.until(wire.TFWarning)
	if warn.Code != wire.TWSessionDropped {
		t.Fatalf("warning = %+v, want %s", warn, wire.TWSessionDropped)
	}
	mu.Lock()
	c1 := bySession[1]
	mu.Unlock()
	padding := stalledAudioPCM(t, c1)
	if len(padding) != packetBytes || !bytes.Equal(padding, make([]byte, packetBytes)) {
		t.Fatalf("stalled hole write carried %d bytes of non-padding PCM", len(padding))
	}
	m.send(wire.TranscriptionFrame{Type: wire.TFEnd})
	rest, _ := m.until(wire.TFDone)
	got := append(slices.Clone(early), sent)
	got = append(got, beforeWarn...)
	got = append(got, warn)
	got = append(got, rest...)
	if !slices.Equal(texts(got), []string{"before-hole", "speaker-recovered"}) || !slices.Equal(speakersOf(got), []string{"1:0", "2:7"}) {
		t.Fatalf("recovered speaker frames = %s", frameList(got))
	}
	sentences := sentencesOf(got)
	if len(sentences) != 2 || !near(*sentences[1].Start, 60) || !near(*sentences[1].End, 61) {
		t.Fatalf("post-hole speaker times = %s, want 60–61", frameList(sentences))
	}
	tiled(t, got, 0, 61.8)
	waitClosed(t, jobDone, "speaker job.run exit after padding write retry")
	mu.Lock()
	dials := len(bySession)
	mu.Unlock()
	if dials != 2 {
		t.Fatalf("dialed %d speaker sessions, want 2", dials)
	}
	waitClosed(t, c1.closed, "stalled speaker padding conn close")
	waitSrv()
}

// A speaker finish timeout keeps the sentence already labelled, retries only the remaining audio, and gives the
// replacement session's sentences its own label prefix while the windows stay tiled.
func TestSpeakerJobFinishWriteTimeout(t *testing.T) {
	speakerTimes(t)
	oldWriteWait := asrWriteWait
	oldBase := asrBase
	t.Cleanup(func() {
		asrWriteWait = oldWriteWait
		asrBase = oldBase
	})
	asrWriteWait = 40 * time.Millisecond

	var mu sync.Mutex
	bySession := map[int]*stallWriteConn{}
	installStallDial(t, func(n int, sc *stallWriteConn) {
		mu.Lock()
		bySession[n] = sc
		mu.Unlock()
	})

	firstAudioRead := make(chan struct{})
	base, waitSrv := startSilentASRServer(t, func(ctx context.Context, n int, c *websocket.Conn) {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageBinary, testServerResult(1, false, []byte(`{"result":{"text":""}}`)))
		if n == 1 {
			for packet := 1; packet <= 5; packet++ {
				if _, _, err := c.Read(ctx); err != nil {
					return
				}
				if packet == 1 {
					_ = c.Write(ctx, websocket.MessageBinary, testServerResult(2, false,
						[]byte(`{"audio_info":{"duration":200},"result":{"utterances":[{"text":"speaker-before-finish","start_time":0,"end_time":200,"definite":true,"additions":{"speaker_id":"3"}}]}}`)))
				}
			}
			// All audio has arrived and no client write remains in flight, so the next write is finish.
			mu.Lock()
			bySession[n].blockWrites.Store(true)
			mu.Unlock()
			close(firstAudioRead)
			_, _, _ = c.Read(ctx)
			return
		}
		for seq := int32(2); ; seq++ {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			if len(raw) >= 8 && int32(binary.BigEndian.Uint32(raw[4:8])) < 0 {
				_ = c.Write(ctx, websocket.MessageBinary, testServerResult(seq, true,
					[]byte(`{"audio_info":{"duration":800},"result":{"utterances":[{"text":"speaker-after-finish","start_time":0,"end_time":800,"definite":true,"additions":{"speaker_id":"4"}}]}}`)))
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	})
	asrBase = base

	m, jobDone := dialTrackedJob(t, testPlugin(t, settingsForm{}, "k"))
	m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: "replay", Speed: 1000, At: wire.F(0.0), Speakers: true})
	m.until(wire.TFReady)
	m.audio(volctest.PCM(line(1, 1.0, 0)))
	waitClosed(t, firstAudioRead, "speaker session reading audio before finish")
	early, sent := m.until(wire.TFSentence)
	if sent.Text == nil || *sent.Text != "speaker-before-finish" || sent.Speaker != "1:3" || !near(*sent.End, 0.2) {
		t.Fatalf("first speaker sentence = %+v", sent)
	}
	m.send(wire.TranscriptionFrame{Type: wire.TFEnd})
	rest, _ := m.until(wire.TFDone)
	got := append(slices.Clone(early), sent)
	got = append(got, rest...)
	if !slices.Equal(texts(got), []string{"speaker-before-finish", "speaker-after-finish"}) || !slices.Equal(speakersOf(got), []string{"1:3", "2:4"}) {
		t.Fatalf("recovered speaker finish frames = %s", frameList(got))
	}
	sentences := sentencesOf(got)
	if len(sentences) != 2 || !near(*sentences[1].Start, 0.2) || !near(*sentences[1].End, 1.0) {
		t.Fatalf("speaker retry times = %s", frameList(sentences))
	}
	tiled(t, got, 0, 1.0)
	waitClosed(t, jobDone, "speaker job.run exit after finish write retry")
	mu.Lock()
	c1 := bySession[1]
	dials := len(bySession)
	mu.Unlock()
	if dials != 2 {
		t.Fatalf("dialed %d speaker sessions after finish timeout, want 2", dials)
	}
	waitClosed(t, c1.closed, "stalled speaker finish conn close")
	waitSrv()
}
