package bus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/netshape"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestManagerLanesLegacyHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var offers atomic.Int32
		wsPing := make(chan struct{}, 1)
		hub := busPipeTransport(func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
				OnPingReceived: func(context.Context, []byte) bool {
					select {
					case wsPing <- struct{}{}:
					default:
					}
					return true
				},
			})
			if err != nil {
				return
			}
			defer ws.CloseNow()
			conn := NewConn(ctx, ws)
			p := rpc.New("h", conn) // the old hub has no frame support
			p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case assistantwire.MethodHello:
					return map[string]string{"name": "legacy"}, nil
				case "rpc.lanes":
					offers.Add(1)
					return nil, &rpc.Error{Code: CodeUnknownMethod, Message: method}
				}
				return method, nil
			}
			_ = p.Serve(ctx, conn)
		})
		c := &Client{
			Hub: "http://hub.example.com", Token: "test-token", HTTPClient: &http.Client{Transport: hub},
			HelloMethod: assistantwire.MethodHello, ManagerLanes: true,
			HelloParams: func() any {
				return map[string]any{"capabilities": []string{assistantwire.CapabilityBusLanes}}
			},
			PingEvery: time.Second,
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = c.Run(ctx)
		}()
		defer func() { cancel(); <-done }()
		requireNoError(t, c.Wait(ctx))
		peer := c.Peer()
		select {
		case <-wsPing:
		case <-ctx.Done():
			t.Fatal("legacy hub did not get a WebSocket ping")
		}
		var out string
		requireNoError(t, c.Call(ctx, "test.echo", nil, &out))
		if out != "test.echo" || c.Peer() != peer || peer.Framed() || offers.Load() != 0 {
			t.Fatalf("legacy exchange: reply=%q, upgraded=%t, offers=%d", out, peer.Framed(), offers.Load())
		}
	})
}

func TestManagerLanesKeepaliveReplyActivity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		streaming bool
	}{
		{"streaming reply", true},
		{"silent link", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const every, timeout = 400 * time.Millisecond, 300 * time.Millisecond
				// Even an immediate pong takes longer to arrive than two consecutive ping deadlines.
				downlink := netshape.Config{Rate: 128 << 10, Delay: time.Second}
				body := strings.Repeat("x", 512<<10)
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				hubDone := make(chan struct{})
				hub := busPipeTransport(func(w http.ResponseWriter, r *http.Request) {
					defer close(hubDone)
					ws, err := websocket.Accept(w, r, nil) // Keep compression disabled for the paced reply.
					if err != nil {
						t.Error(err)
						return
					}
					defer ws.CloseNow()
					conn := NewConn(ctx, ws)
					peer := rpc.New("h", conn)
					EnableManagerLanes(peer)
					peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
						if method == MethodPing {
							return struct{}{}, nil
						}
						return body, nil
					}
					_ = peer.Serve(ctx, conn)
				})
				transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					client, server := netshape.Pipe(netshape.Config{}, downlink)
					return hub.RoundTripPipe(r, client, server)
				})
				ws, err := Dial(ctx, "http://hub.example.com", "test-token", &http.Client{Transport: transport})
				requireNoError(t, err)
				var workers sync.WaitGroup
				defer func() {
					cancel()
					_ = ws.CloseNow()
					workers.Wait()
					<-hubDone
				}()
				conn := NewConn(ctx, ws)
				peer := rpc.New("m", conn)
				EnableManagerLanes(peer)
				workers.Go(func() { _ = peer.Serve(ctx, conn) })
				requireNoError(t, peer.UpgradeLanes(ctx))

				var reply string
				replyDone := make(chan error, 1)
				if tc.streaming {
					workers.Go(func() { replyDone <- peer.Call(ctx, "test.large", nil, &reply) })
					synctest.Sleep(2 * downlink.Delay) // Let the first reply frames reach the manager.
				}

				keepaliveCtx, stop := context.WithCancel(ctx)
				defer stop()
				keepaliveDone := make(chan error, 1)
				controlFrames := peer.LaneStats().Lanes[rpc.LaneControl].SentFrames
				start := time.Now()
				workers.Go(func() { keepaliveDone <- conn.Keepalive(keepaliveCtx, peer, every, timeout) })
				synctest.Sleep(2*every + timeout + time.Millisecond)

				if sent := peer.LaneStats().Lanes[rpc.LaneControl].SentFrames - controlFrames; sent != 2 {
					t.Fatalf("sent %d control frames, want two pings", sent)
				}
				select {
				case err := <-keepaliveDone:
					if tc.streaming || !errors.Is(err, context.DeadlineExceeded) || keepaliveCtx.Err() != nil {
						t.Fatalf("keepalive returned %v (parent %v, streaming %t)", err, keepaliveCtx.Err(), tc.streaming)
					}
				default:
					if !tc.streaming {
						t.Fatal("keepalive is still running after two silent ping deadlines")
					}
				}
				if !tc.streaming {
					return
				}
				if !peer.PingActivity().After(start.Add(2 * every)) {
					t.Fatal("no reply activity during the second scheduled ping")
				}
				stop()
				if err := <-keepaliveDone; !errors.Is(err, context.Canceled) {
					t.Fatalf("keepalive returned %v after cancellation", err)
				}
				requireNoError(t, <-replyDone)
				if reply != body {
					t.Fatalf("large reply changed in transit (got %d bytes, want %d)", len(reply), len(body))
				}
			})
		})
	}
}

func TestClientGoroutineDumpBypassesOnRequestAndUsesControlLane(t *testing.T) {
	for _, lanes := range []bool{true, false} {
		name := "legacy"
		if lanes {
			name = "framed"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				hubPeerCh := make(chan *rpc.Peer, 1)
				hubDone := make(chan struct{})
				hub := busPipeTransport(func(w http.ResponseWriter, r *http.Request) {
					defer close(hubDone)
					ws, err := websocket.Accept(w, r, nil)
					if err != nil {
						return
					}
					defer ws.CloseNow()
					conn := NewConn(ctx, ws)
					p := rpc.New("h", conn)
					if lanes {
						EnableManagerLanes(p)
					}
					p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
						if method == assistantwire.MethodHello {
							return assistantwire.BusLanesHello{BusLanes: lanes}, nil
						}
						return struct{}{}, nil
					}
					hubPeerCh <- p
					_ = p.Serve(ctx, conn)
				})
				blockHandler := make(chan struct{})
				c := &Client{
					Hub: "http://hub.example.com", Token: "test-token", HTTPClient: &http.Client{Transport: hub},
					HelloMethod: assistantwire.MethodHello, ManagerLanes: lanes,
					HelloParams: func() any {
						return map[string]any{"capabilities": []string{assistantwire.CapabilityBusLanes}}
					},
					OnRequest: func(context.Context, string, json.RawMessage) (any, error) {
						<-blockHandler
						return nil, nil
					},
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = c.Run(ctx)
				}()
				defer func() {
					close(blockHandler)
					cancel()
					<-done
					<-hubDone
				}()
				requireNoError(t, c.Wait(ctx))
				hubPeer := <-hubPeerCh
				beforeControl := hubPeer.LaneStats().Lanes[rpc.LaneControl].SentFrames
				var dump assistantwire.GoroutineDumpResult
				requireNoError(t, hubPeer.Call(ctx, assistantwire.MethodDebugGoroutineDump, nil, &dump))
				if !strings.Contains(dump.Stack, "goroutine ") || dump.Goroutines <= 0 || dump.CapturedAt.IsZero() {
					t.Fatalf("unexpected goroutine dump: goroutines=%d captured=%v stackLen=%d", dump.Goroutines, dump.CapturedAt, len(dump.Stack))
				}
				if len(dump.Stack) > maxGoroutineDumpBytes {
					t.Fatalf("goroutine dump exceeded cap: %d > %d", len(dump.Stack), maxGoroutineDumpBytes)
				}
				if lanes && hubPeer.LaneStats().Lanes[rpc.LaneControl].SentFrames <= beforeControl {
					t.Fatal("expected assistant.debug.goroutine_dump to use control lane")
				}
			})
		})
	}
}
