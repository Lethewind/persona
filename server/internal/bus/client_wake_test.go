package bus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestClientOnWakeRunsBeforeRedial(t *testing.T) {
	var orderMu sync.Mutex
	var events []string
	record := func(ev string) {
		orderMu.Lock()
		events = append(events, ev)
		orderMu.Unlock()
	}

	var dials atomic.Int32
	secondDialed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == healthPath {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		n := dials.Add(1)
		record("dial")
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		c := newConn(r.Context(), ws, MaxMessage)
		p := rpc.New("h", c)
		p.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return map[string]any{"bus_epoch": int64(n)}, nil
		}
		if n == 1 {
			// Answer first hello then immediately close so Client enters pause().
			go func() {
				<-p.Done()
			}()
			done := make(chan struct{})
			orig := p.OnRequest
			p.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				res, err := orig(ctx, method, params)
				go func() {
					close(done)
				}()
				return res, err
			}
			go func() {
				<-done
				// Let reply flush via peer wait before closing.
				_ = ws.Close(websocket.StatusGoingAway, "drop")
			}()
			_ = p.Serve(r.Context(), c)
			return
		}
		close(secondDialed)
		_ = p.Serve(r.Context(), c)
	}))
	defer srv.Close()

	baseWall := time.Now()
	var helloed atomic.Bool
	var pauseWallSamples atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var wakeCalls atomic.Int32
	client := &Client{
		Hub:         srv.URL,
		Token:       "tok",
		HelloMethod: "manager.hello",
		Backoff:     50 * time.Millisecond,
		MaxBackoff:  50 * time.Millisecond,
		probeOver:   time.Hour,
		probeEvery:  10 * time.Millisecond,
		wallNow: func() time.Time {
			// Call 1 after hello is Run's post-session check; call 2 is pause()'s wallBegan; call >= 3 triggers pause sleep.
			if helloed.Load() && pauseWallSamples.Add(1) > 2 {
				return baseWall.Add(30 * time.Second)
			}
			return baseWall
		},
		OnHello: func(json.RawMessage) error {
			// Advance wall clock after pause() records wallBegan so slept() detects sleep.
			helloed.Store(true)
			return nil
		},
		OnWake: func(ctx context.Context) error {
			record("wake")
			if wakeCalls.Add(1) == 1 {
				// First wake verification returns transient error -> must NOT dial yet!
				return errors.New("transient db error")
			}
			return nil
		},
	}

	runDone := make(chan error, 1)
	go func() { runDone <- client.Run(ctx) }()

	select {
	case <-secondDialed:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for reconnect after wake")
	}
	cancel()
	<-runDone

	orderMu.Lock()
	got := append([]string(nil), events...)
	orderMu.Unlock()
	if len(got) < 4 || got[0] != "dial" || got[1] != "wake" || got[2] != "wake" || got[3] != "dial" {
		t.Fatalf("event order = %v, want [dial wake wake dial ...]", got)
	}
}

func TestClientOnWakeStopsWithoutRedialWhenLeaseLostCancelsCtx(t *testing.T) {
	var dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = ws.Close(websocket.StatusGoingAway, "drop")
	}))
	defer srv.Close()

	baseWall := time.Now()
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	client := &Client{
		Hub:         srv.URL,
		Token:       "tok",
		HelloMethod: "manager.hello",
		Backoff:     20 * time.Millisecond,
		MaxBackoff:  20 * time.Millisecond,
		probeOver:   time.Hour,
		probeEvery:  5 * time.Millisecond,
		wallNow: func() time.Time {
			if calls.Add(1) > 1 {
				return baseWall.Add(30 * time.Second)
			}
			return baseWall
		},
		OnWake: func(ctx context.Context) error {
			cancel()
			return errors.New("writer lease lost")
		},
	}

	err := client.Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run err = %v, want context.Canceled", err)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("dials = %d, want 1 (must not redial after OnWake cancels ctx)", got)
	}
}

func TestClientOnWakeRunsWhenSleepHappensDuringActiveSession(t *testing.T) {
	var orderMu sync.Mutex
	var events []string
	record := func(ev string) {
		orderMu.Lock()
		events = append(events, ev)
		orderMu.Unlock()
	}

	var dials atomic.Int32
	var healthHits atomic.Int32
	secondDialed := make(chan struct{})
	baseWall := time.Now()
	var sleptDuringSession atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == healthPath {
			healthHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		n := dials.Add(1)
		record("dial")
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		c := newConn(r.Context(), ws, MaxMessage)
		p := rpc.New("h", c)
		p.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return map[string]any{"bus_epoch": int64(n)}, nil
		}
		if n == 1 {
			done := make(chan struct{})
			orig := p.OnRequest
			p.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				res, err := orig(ctx, method, params)
				go func() { close(done) }()
				return res, err
			}
			go func() {
				<-done
				// Simulate OS sleep happening while the WebSocket session is active,
				// causing the session to disconnect on wake.
				sleptDuringSession.Store(true)
				_ = ws.Close(websocket.StatusGoingAway, "wake_drop")
			}()
			_ = p.Serve(r.Context(), c)
			return
		}
		close(secondDialed)
		_ = p.Serve(r.Context(), c)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	client := &Client{
		Hub:         srv.URL,
		Token:       "tok",
		HelloMethod: "manager.hello",
		Backoff:     5 * time.Second, // large backoff proves sessionSlept skips pause/probe
		MaxBackoff:  5 * time.Second,
		probeOver:   time.Millisecond,
		probeEvery:  10 * time.Millisecond,
		wallNow: func() time.Time {
			if sleptDuringSession.Load() {
				return baseWall.Add(30 * time.Second)
			}
			return baseWall
		},
		OnWake: func(ctx context.Context) error {
			record("wake")
			return nil
		},
	}

	runDone := make(chan error, 1)
	go func() { runDone <- client.Run(ctx) }()

	select {
	case <-secondDialed:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for immediate wake+redial after in-session sleep")
	}
	cancel()
	<-runDone

	orderMu.Lock()
	got := append([]string(nil), events...)
	orderMu.Unlock()
	if len(got) < 3 || got[0] != "dial" || got[1] != "wake" || got[2] != "dial" {
		t.Fatalf("event order = %v, want [dial wake dial ...]", got)
	}
	if healthHits.Load() != 0 {
		t.Fatalf("health probe hits = %d, want 0 (must skip probe before OnWake when sessionSlept)", healthHits.Load())
	}
}
