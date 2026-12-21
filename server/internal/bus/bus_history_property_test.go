package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/rpc"
)

func busRandom(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 0x4e45542d41554431)) }

func TestBusHistory(t *testing.T) {
	t.Run("BUS-PARTIAL-WRITE", historyWrites)       // #20443, 49df510268d2
	t.Run("BUS-STREAM-LINE", historyReads)          // #2900, 26b5e077d7cf
	t.Run("BUS-ALTERNATE-DIAL", historyDial)        // #20443, 49df510268d2
	t.Run("BUS-UPGRADE", historyUpgrade)            // #18403, 9450b6e0dd90; #20443, 49df510268d2
	t.Run("BUS-BACKOFF", historyBackoff)            // #10755, 629d600cc161; Z21
	t.Run("BUS-HELLO-CLOSE", historyHello)          // #17223, 62d20a3a7a3c; #5650, dbdcf25c0bdb
	t.Run("BUS-PONG", historyPong)                  // #18403, 9450b6e0dd90
	t.Run("BUS-PEER-FINISHED", historyPeerFinished) // #15958, ab646ec8b46c
}

func historyWrites(t *testing.T) {
	r := busRandom(0x6d58fe527984c6c4)
	cws, sws := wsPair(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for trace := range 128 {
		limit := 8 + r.IntN(24)
		c := newConn(ctx, cws, int64(limit))
		steps := []string{"ok\n" + strings.Repeat("x", limit+1), "ok\n", strings.Repeat(" ", limit+1) + "\n",
			"ok\n" + strings.Repeat("y", limit+1) + "\n", "part", strings.Repeat("z", limit-3), "next\n"}
		alphabet := []byte("ab \t\r\n")
		for range 12 {
			b := make([]byte, r.IntN(limit+5))
			for j := range b {
				b[j] = alphabet[r.IntN(len(alphabet))]
			}
			steps = append(steps, string(b))
		}
		steps = append(steps, "\n", "end\n")
		pending := ""
		for step, input := range steps {
			consumed := 0
			var frames []string
			failed := false
			for _, piece := range strings.SplitAfter(input, "\n") {
				line := pending + strings.TrimSuffix(piece, "\n")
				full := strings.HasSuffix(piece, "\n")
				if len(line) > limit && !(full && strings.TrimSpace(line) == "") {
					pending, failed = "", true
					break
				}
				if full {
					if strings.TrimSpace(line) != "" {
						frames = append(frames, line)
					}
					pending = ""
				} else {
					pending = line
				}
				consumed += len(piece)
			}
			n, err := c.Write([]byte(input))
			if n != consumed || (err != nil) != failed || failed && !errors.Is(err, rpc.ErrMessageTooLarge) || string(c.wbuf) != pending {
				t.Fatalf("trace %d step %d %q: n=%d err=%v pending=%q; want %d/%v/%q", trace, step, input, n, err, c.wbuf, consumed, failed, pending)
			}
			for _, want := range frames {
				typ, got, err := sws.Read(ctx)
				if err != nil || typ != websocket.MessageText || string(got) != want {
					t.Fatalf("trace %d step %d: frame %q, %v; want %q", trace, step, got, err, want)
				}
			}
		}
	}
}

func historyReads(t *testing.T) {
	r := busRandom(0xe3d9f165f25f12ea)
	cws, sws := wsPair(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	c := NewConn(ctx, cws)
	for trace := range 128 {
		var want []byte
		for i := range 1 + r.IntN(5) {
			data := []byte(strings.Repeat("q", r.IntN(64)))
			if trace == 0 && i == 0 {
				data = []byte("ab\nc\n")
			}
			typ := websocket.MessageText
			if i > 0 && r.IntN(3) == 0 {
				typ = websocket.MessageBinary
			}
			w, err := sws.Writer(ctx, typ)
			if err != nil {
				t.Fatal(err)
			}
			split := r.IntN(len(data) + 1)
			if _, err = w.Write(data[:split]); err != nil {
				t.Fatal(err)
			}
			if _, err = w.Write(data[split:]); err != nil {
				t.Fatal(err)
			}
			if err = w.Close(); err != nil {
				t.Fatal(err)
			}
			if typ == websocket.MessageText {
				want = append(append(want, data...), '\n')
			}
		}
		var got []byte
		buf := make([]byte, 1+r.IntN(9))
		for len(got) < len(want) {
			n, err := c.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, buf[:n]...)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("trace %d: %q, want %q", trace, got, want)
		}
	}
	// A complete JSON prefix in an unfinished frame must acquire a poison byte before its error.
	w, err := sws.Writer(ctx, websocket.MessageText)
	if err != nil {
		t.Fatal(err)
	}
	prefix := []byte(`{"event":"incomplete"}`)
	if _, err = w.Write(append(bytes.Clone(prefix), bytes.Repeat([]byte(" "), 8192)...)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(prefix))
	if n, err := c.Read(buf); err != nil || n != len(prefix) || !bytes.Equal(buf, prefix) {
		t.Fatalf("partial read %q, %v", buf, err)
	}
	cancel()
	// Already-buffered padding can be delivered before cancellation reaches the
	// socket. None of those bytes may complete the line.
	for remaining := 8192; ; {
		n, err := c.Read(buf)
		if n == 1 && buf[0] == 0 && err == nil {
			break
		}
		if err != nil || n == 0 || n > remaining || len(bytes.Trim(buf[:n], " ")) != 0 {
			t.Fatalf("incomplete frame before poison: %d %q %v", n, buf[:n], err)
		}
		remaining -= n
	}
	if n, err := c.Read(buf); n != 0 || err == nil || err == io.EOF || cap(c.tail) > 2 {
		t.Fatalf("terminal read %d, %v, retained %d", n, err, cap(c.tail))
	}
}

type countedBody struct {
	io.Reader
	closes int
}

func (b *countedBody) Close() error { b.closes++; return nil }

func historyDial(t *testing.T) {
	r := busRandom(0x4491c6741d5d2cb7)
	type reply struct {
		status  int
		body    string
		revoked bool
	}
	valid := `{"code":"token_revoked"}`
	replies := []reply{{401, valid, true}, {401, `{"error":"denied"}`, false}, {503, valid, false}, {403, `{"detail":"relay reason"}`, false},
		{401, valid + `{}`, false}, {401, `{"code":"token_revoked","code":null}`, false}, {401, `{"code":"token_revoked","CODE":37}`, false}, {401, valid + strings.Repeat(" ", 1024) + `!`, false}}
	for trace := range 128 {
		scheme := []string{"http", "https", "ws", "wss", "ftp"}[r.IntN(5)]
		idx := r.IntN(len(replies))
		if trace < len(replies) {
			idx, scheme = trace, "wss"
		}
		v := replies[idx]
		for _, relay := range []bool{false, true} {
			body := &countedBody{Reader: strings.NewReader(v.body)}
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				path, query := Path, ""
				if relay {
					path, query = "/relay", "x=one%20two"
				}
				wantScheme := map[string]string{"http": "http", "https": "https", "ws": "http", "wss": "https"}[scheme]
				if req.URL.Scheme != wantScheme || req.URL.Host != "hub.example" || req.URL.Path != "/base"+path || req.URL.RawQuery != query || req.Header.Get("Authorization") != "Bearer test" {
					t.Fatalf("trace %d: unexpected upgrade %s", trace, req.URL)
				}
				return &http.Response{StatusCode: v.status, Header: make(http.Header), Body: body, ContentLength: int64(len(v.body))}, nil
			})
			client := &http.Client{Transport: rt}
			var err error
			hub := scheme + "://hub.example/base/"
			if relay {
				_, err = DialAt(t.Context(), hub, "test", client, "/relay", "x=one%20two")
			} else {
				_, err = Dial(t.Context(), hub, "test", client)
			}
			if scheme == "ftp" {
				if err == nil || body.closes != 0 {
					t.Fatalf("invalid scheme: %v, closes %d", err, body.closes)
				}
			} else if err == nil || errors.Is(err, ErrRevoked) != v.revoked || errors.Is(err, ErrRejected) != (v.status == 401) ||
				body.closes != 1 || relay && v.status == 403 && err.Error() != "relay reason" {
				t.Fatalf("trace %d relay=%v status %d: %v, closes %d", trace, relay, v.status, err, body.closes)
			}
		}
	}
}

// B3: a transport can return a complete-looking prefix of a larger declared
// refusal. The WebSocket dialer's diagnostic copy discards the body read error.
func TestTruncatedRefusalKeepsGenericRejection(t *testing.T) {
	b := `{"code":"token_revoked"}`
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Header: make(http.Header), ContentLength: int64(len(b) + 1), Body: io.NopCloser(strings.NewReader(b))}, nil
	})}
	if _, err := Dial(t.Context(), "http://hub.example", "test", client); !errors.Is(err, ErrRejected) || errors.Is(err, ErrRevoked) {
		t.Fatalf("incomplete refusal classified as %v", err)
	}
}

func TestRefusalDiagnosticDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		exited := make(chan struct{})
		const code = `{"code":"token_revoked"}`
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			tail := bodyRead(func([]byte) (int, error) {
				defer close(exited)
				<-req.Context().Done()
				return 0, req.Context().Err()
			})
			body := io.MultiReader(strings.NewReader(code+strings.Repeat(" ", 1024-len(code))), tail)
			return &http.Response{StatusCode: 401, Body: io.NopCloser(body), ContentLength: -1}, nil
		})}
		start := time.Now()
		_, err := Dial(ctx, "https://hub.example", "test", client)
		<-exited
		if time.Since(start) != 3*time.Second || !errors.Is(err, ErrRejected) || errors.Is(err, ErrRevoked) || ctx.Err() != nil {
			t.Fatalf("incomplete refusal after %s: %v (caller %v)", time.Since(start), err, ctx.Err())
		}
	})
}

func historyUpgrade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := busRandom(0x1004c2520249a28e)
		for trace := range 128 {
			caller, clientTime := time.Duration(r.IntN(4))*time.Second, time.Duration(r.IntN(4))*time.Second
			if trace == 0 {
				caller, clientTime = 0, 0
			}
			for _, relay := range []bool{false, true} {
				ctx, cancel := context.WithCancel(t.Context())
				if caller != 0 {
					cancel()
					ctx, cancel = context.WithTimeout(t.Context(), caller)
				}
				want := caller
				if clientTime > 0 && (want == 0 || clientTime < want) {
					want = clientTime
				}
				if want == 0 {
					want = dialTimeout
				}
				start := time.Now()
				elapsed, wantErr := want, error(context.DeadlineExceeded)
				timely := trace%4 == 1
				if timely {
					elapsed, wantErr = want/2, nil
				}
				if trace%4 == 2 {
					elapsed, wantErr = want/2, context.Canceled
					time.AfterFunc(elapsed, cancel)
				}
				client := &http.Client{Timeout: clientTime, Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					deadline, ok := req.Context().Deadline()
					if !ok || deadline.Sub(start) != want {
						t.Fatalf("trace %d: deadline %v, want %s", trace, deadline, want)
					}
					if timely {
						<-time.After(elapsed)
						return busPipeTransport(func(w http.ResponseWriter, r *http.Request) {
							ws, err := websocket.Accept(w, r, nil)
							if err == nil {
								ws.CloseNow()
							}
						}).RoundTrip(req)
					}
					<-req.Context().Done()
					return nil, req.Context().Err()
				})}
				var ws *websocket.Conn
				var err error
				if relay {
					ws, err = DialAt(ctx, "http://hub.example", "test", client, "/relay", "")
				} else {
					ws, err = Dial(ctx, "http://hub.example", "test", client)
				}
				if ws != nil {
					ws.CloseNow()
				}
				cancel()
				if !errors.Is(err, wantErr) || time.Since(start) != elapsed || (ws != nil) != timely {
					t.Fatalf("trace %d: %s, %v; want %s, %v", trace, time.Since(start), err, elapsed, wantErr)
				}
			}
		}
	})
}

func historyBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := busRandom(0xc9c4b253fe0811a5)
		const tick = time.Millisecond
		for trace := range 128 {
			first, capDelay := time.Duration(1+r.IntN(12))*tick, time.Duration(4+r.IntN(10))*tick
			// Each failure specifies the first healthy probe; zero means no recovery.
			healthyAt := [4]int{r.IntN(4), r.IntN(4), r.IntN(4), r.IntN(4)}
			refused := [4]bool{false, r.IntN(2) == 0, false, false}
			switch trace {
			case 0:
				first, capDelay, healthyAt = 4*tick, 8*tick, [4]int{0, 0, 2, 1}
			case 1:
				first, capDelay = 12*tick, 4*tick
			case 2:
				first, capDelay, healthyAt, refused = math.MaxInt64/2+1, math.MaxInt64, [4]int{2, 2, 2, 2}, [4]bool{}
			}
			ctx, cancel := context.WithCancel(t.Context())
			var attempts []time.Time
			var probes [4]int
			var delays []time.Duration
			client := &Client{Hub: "http://hub.example", HelloMethod: "hello", Backoff: first, MaxBackoff: capDelay, probeOver: 3 * tick, probeEvery: tick}
			client.Logf = func(format string, args ...any) {
				if strings.Contains(format, "again in") {
					delays = append(delays, logRetryDelay(format, args))
				}
			}
			client.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				status, body := 503, ""
				i := len(attempts) - 1
				if req.URL.Path == healthPath {
					probes[i]++
					if healthyAt[i] > 0 && probes[i] >= healthyAt[i] {
						status, body = 200, `{"ok":true}`
					}
				} else {
					attempts = append(attempts, time.Now())
					if len(attempts) == 5 {
						cancel()
						return nil, context.Canceled
					}
					if refused[len(attempts)-1] {
						status = 401
					}
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})}
			if err := client.Run(ctx); err != context.Canceled || len(attempts) != 5 || len(delays) != 4 {
				t.Fatalf("trace %d: %d attempts, %v", trace, len(attempts), err)
			}
			d := min(first, capDelay)
			for i := range 4 {
				limit := d
				if refused[i] {
					limit = capDelay
				} else if d > capDelay/2 {
					d = capDelay
				} else {
					d *= 2
				}
				wait := limit
				if !refused[i] && limit > 3*tick && healthyAt[i] >= 2 {
					wait = min(wait, time.Duration(healthyAt[i]-1)*tick)
				}
				got := attempts[i+1].Sub(attempts[i])
				if delays[i] != limit || got != wait || (refused[i] || limit <= 3*tick) && probes[i] != 0 || !refused[i] && limit > 3*tick && healthyAt[i] == 1 && probes[i] != 1 {
					t.Fatalf("trace %d step %d: delay %s/%s, waited %s/%s, probes %d", trace, i, delays[i], limit, got, wait, probes[i])
				}
			}
		}
	})
}

func historyPong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := busRandom(0xaded63cdf8b2d8d3)
		for trace := range 128 {
			answers := []bool{false, true, false, false}
			if trace > 0 {
				answers = make([]bool, r.IntN(12))
				for i := range answers {
					answers[i] = r.IntN(3) != 0
				}
				answers = append(answers, false, false)
			}
			cancelAt := -1
			if trace%4 == 1 {
				cancelAt = r.IntN(len(answers))
			}
			ctx, cancel := context.WithCancel(t.Context())
			var actual []bool
			rt := busPipeTransport(func(w http.ResponseWriter, req *http.Request) {
				ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{OnPingReceived: func(context.Context, []byte) bool {
					i := len(actual)
					if i >= len(answers) {
						t.Errorf("extra ping at %d", i)
						cancel()
						return false
					}
					actual = append(actual, answers[i])
					if i == cancelAt {
						cancel()
						return false
					}
					return answers[i]
				}})
				if err == nil {
					defer ws.CloseNow()
					_, _, _ = ws.Read(ctx)
				}
			})
			ws, err := Dial(ctx, "http://hub.example", "test", &http.Client{Transport: rt})
			if err != nil {
				t.Fatal(err)
			}
			ws.CloseRead(ctx)
			wantRTT, miss, count := 0, 0, 0
			wantErr := context.DeadlineExceeded
			for i, ok := range answers {
				count++
				if i == cancelAt {
					wantErr = context.Canceled
					break
				}
				if ok {
					wantRTT++
					miss = 0
				} else {
					miss++
				}
				if miss == 2 {
					break
				}
			}
			rtts := 0
			err = KeepaliveWithRTT(ctx, ws, time.Second, time.Millisecond, func(time.Duration) { rtts++ })
			cancel()
			ws.CloseNow()
			synctest.Wait()
			if !slices.Equal(actual, answers[:count]) || rtts != wantRTT || !errors.Is(err, wantErr) {
				t.Fatalf("trace %d: pings %v, RTTs %d, %v; want %v/%d/%v", trace, actual, rtts, err, answers[:count], wantRTT, wantErr)
			}
		}
	})
}

func historyHello(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := busRandom(0x95e0d6dcdee43d42)
		for trace := range 128 {
			code := []websocket.StatusCode{CloseRevoked, CloseRefused, CloseReplaced}[r.IntN(3)]
			if trace == 0 {
				code = CloseRevoked
			}
			p := rpc.New("s", io.Discard)
			served := make(chan error, 1)
			delay := time.Duration(1+r.IntN(20)) * time.Millisecond
			go func() { <-time.After(delay); served <- websocket.CloseError{Code: code} }()
			err := helloError(io.ErrClosedPipe, p, served, t.Context(), t.Context())
			if errors.Is(err, ErrRevoked) != (code == CloseRevoked) || errors.Is(err, ErrRejected) != (code != CloseReplaced) {
				t.Fatalf("trace %d: delayed %v returned %v", trace, code, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			kind := r.IntN(4) // revoked/refused close, ordinary 401, unavailable store
			stop, legacy := r.IntN(2) == 0, r.IntN(2) == 0
			attempts := 0
			retryDelay := time.Duration(0)
			handler := busPipeTransport(func(w http.ResponseWriter, req *http.Request) {
				ws, e := websocket.Accept(w, req, nil)
				if e != nil {
					return
				}
				if _, _, e = ws.Read(ctx); e == nil {
					_ = ws.Close([]websocket.StatusCode{CloseRevoked, CloseRefused}[kind], "hello")
				}
			})
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				attempts++
				if attempts == 2 {
					cancel()
					return nil, context.Canceled
				}
				if kind < 2 {
					return handler.RoundTrip(req)
				}
				status := []int{401, 503}[kind-2]
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"store_unavailable"}`))}, nil
			})
			c := &Client{Hub: "http://hub.example", HelloMethod: "hello", HTTPClient: &http.Client{Transport: rt}, StopWhenRevoked: stop, StopWhenRejected: legacy,
				Backoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond, Logf: func(f string, a ...any) {
					if strings.Contains(f, "again in") {
						retryDelay = logRetryDelay(f, a)
					}
				}}
			err = c.Run(ctx)
			cancel()
			terminal := stop && (kind == 0 || legacy && kind < 3)
			wantDelay := 2 * time.Millisecond
			if kind == 3 {
				wantDelay = time.Millisecond
			}
			if terminal && (!errors.Is(err, ErrRevoked) || attempts != 1) || !terminal && (err != context.Canceled || attempts != 2 || retryDelay != wantDelay) {
				t.Fatalf("trace %d kind %d flags %t/%t: attempts %d, delay %s, %v", trace, kind, stop, legacy, attempts, retryDelay, err)
			}
		}
	})
}

func historyPeerFinished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := busRandom(0xfc3f6218356fb280)
		for trace := range 128 {
			ctx, cancel := context.WithCancel(t.Context())
			type endpoint struct {
				peer *rpc.Peer
				ws   *websocket.Conn
			}
			serverPeers := make(chan endpoint, 2)
			entered, release := make(chan struct{}), make(chan struct{})
			attempts := 0
			rt := busPipeTransport(func(w http.ResponseWriter, req *http.Request) {
				ws, e := websocket.Accept(w, req, nil)
				if e != nil {
					return
				}
				defer ws.CloseNow()
				conn := NewConn(ctx, ws)
				p := rpc.New("hub", conn)
				p.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return struct{}{}, nil }
				serverPeers <- endpoint{p, ws}
				_ = p.Serve(ctx, conn)
			})
			logged := make(chan string, 2)
			client := &Client{Hub: "http://hub.example", HelloMethod: "hello", HTTPClient: &http.Client{Transport: rt},
				Backoff: time.Millisecond, OnHello: func(json.RawMessage) error { attempts++; return nil },
				OnEvent: func(string, json.RawMessage) { close(entered); <-release },
				Logf: func(f string, a ...any) {
					if strings.Contains(f, "again in") {
						logged <- logRetryReason(f, a)
					}
				}}
			ran := make(chan error, 1)
			go func() { ran <- client.Run(ctx) }()
			if err := client.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			first, server := client.Peer(), <-serverPeers
			order := r.IntN(3)
			if trace == 0 {
				order = 0
			}
			if order == 0 {
				go server.peer.Notify("hold", nil)
				<-entered
			}
			var want string
			if order == 2 {
				want = "replaced by a newer connection"
				go server.ws.Close(CloseReplaced, "handover")
			} else {
				var cause error = io.ErrClosedPipe
				if r.IntN(2) == 0 {
					cause = nil
				}
				first.Close(cause)
				if cause == nil {
					cause = rpc.ErrClosed
				}
				want = cause.Error()
			}
			select {
			case got := <-logged:
				if !strings.Contains(got, want) {
					t.Fatalf("trace %d: reason %q, want %v", trace, got, want)
				}
			case <-time.After(5 * time.Millisecond):
				close(release)
				cancel()
				t.Fatalf("trace %d: a closed peer held the session", trace)
			}
			if e := client.Wait(ctx); e != nil || client.Peer() == first || attempts != 2 {
				t.Fatalf("trace %d: redial attempts %d, %v", trace, attempts, e)
			}
			close(release)
			cancel()
			if e := <-ran; e != context.Canceled {
				t.Fatal(e)
			}
			synctest.Wait()
		}
	})
}

func TestClosedConnDropsPartialLine(t *testing.T) {
	cws, sws := wsPair(t, false)
	c := NewConn(t.Context(), cws)
	if _, err := c.Write(bytes.Repeat([]byte("x"), keptLine+1)); err != nil {
		t.Fatal(err)
	}
	sws.CloseRead(t.Context())
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Write([]byte("unfinished")); n != 0 || !errors.Is(err, net.ErrClosed) || c.wbuf != nil {
		t.Fatalf("closed write: %d %v, retained %d bytes", n, err, cap(c.wbuf))
	}
}

func logRetryDelay(format string, args []any) time.Duration {
	if len(args) > 0 {
		if d, ok := args[len(args)-1].(time.Duration); ok {
			return d
		}
	}
	if _, rest, ok := strings.Cut(format, " wait="); ok {
		tok, _, _ := strings.Cut(rest, " ")
		if d, err := time.ParseDuration(tok); err == nil {
			return d
		}
	}
	return 0
}

func logRetryReason(format string, args []any) string {
	if len(args) > 0 {
		return fmt.Sprint(args[0])
	}
	if _, rest, ok := strings.Cut(format, " reason="); ok {
		if strings.HasPrefix(rest, `"`) {
			if u, err := strconv.Unquote(rest); err == nil {
				return u
			}
		}
		return rest
	}
	return format
}
