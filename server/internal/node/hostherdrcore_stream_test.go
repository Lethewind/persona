//go:build !node_shard || node_host

package node

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

func watchHerdrCore(t *testing.T, h host.Watcher) (<-chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	started := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() { done <- h.Watch(ctx, nil, func(bool) { started <- struct{}{} }) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("watch failed to start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not start")
	}
	return done, cancel
}

func TestHerdrCoreObserveCapabilityFollowsConnection(t *testing.T) {
	hc := newFakeHC(t)
	h := hcHost(hc)
	support := func(map[string]any) any {
		return map[string]any{"features": []string{"framed", "attach", "resize_notifications"}}
	}
	hc.handle("hello", support)
	assertChecks := func(wantPlain bool, wantHellos int) {
		t.Helper()
		for range 3 {
			if plain := h.PlainScreen(); plain != wantPlain {
				t.Fatalf("PlainScreen = %v, want %v", plain, wantPlain)
			}
			if observe := h.CanObserve(); observe == wantPlain {
				t.Fatalf("CanObserve = %v, want %v", observe, !wantPlain)
			}
		}
		if calls := len(hc.trace("hello")); calls != wantHellos {
			t.Fatalf("hello calls = %d, want %d", calls, wantHellos)
		}
	}

	done, _ := watchHerdrCore(t, h)
	assertChecks(false, 1)
	hc.mu.Lock()
	for _, c := range hc.subs {
		_ = c.Close()
	}
	hc.subs = nil
	hc.mu.Unlock()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("watch ended without a transport error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not notice the disconnect")
	}
	assertChecks(true, 1)

	hc.handle("hello", func(map[string]any) any {
		return map[string]any{"features": []string{"framed", "attach"}}
	})
	done, cancel := watchHerdrCore(t, h)
	assertChecks(true, 2)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop on cancellation")
	}

	hc.handle("hello", support)
	watchHerdrCore(t, h)
	assertChecks(false, 3)
}

func TestHerdrCoreObserveCapabilityBeforeWatch(t *testing.T) {
	hc := newFakeHC(t)
	hc.handle("hello", func(map[string]any) any {
		return map[string]any{"features": []string{"framed", "attach", "resize_notifications"}}
	})
	h := hcHost(hc)
	if got := h.PlainScreen(); !got {
		t.Errorf("PlainScreen = %v without a watch connection, want plain fallback", got)
	}
	if calls := len(hc.trace("hello")); calls != 0 {
		t.Errorf("a capability check made %d hello calls without a watch connection", calls)
	}
}

// Through the host, including its capability declaration and colored screen
// route; the transport is a named pipe on Windows and a Unix socket elsewhere.
func TestHerdrCorePhoneStreamAndColor(t *testing.T) {
	n, hc := hcSession(t)
	hc.handle("hello", func(map[string]any) any {
		return map[string]any{"features": []string{"framed", "attach", "resize_notifications"}}
	})
	hc.framed = func(c net.Conn, r *bufio.Reader) {
		_ = c.SetDeadline(time.Now().Add(time.Second))
		var header [9]byte
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return
		}
		data := make([]byte, int(binary.LittleEndian.Uint32(header[5:])))
		if _, err := io.ReadFull(r, data); err != nil {
			return
		}
		var req struct {
			ID     int            `json:"id"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(data, &req)
		if req.Params["observe"] != true || req.Params["history"] != float64(0) {
			return
		}
		send := func(ch uint32, kind byte, p []byte) {
			b := make([]byte, 9+len(p))
			binary.LittleEndian.PutUint32(b, ch)
			b[4] = kind
			binary.LittleEndian.PutUint32(b[5:], uint32(len(p)))
			copy(b[9:], p)
			_, _ = c.Write(b)
		}
		send(0, 0, []byte(`{"jsonrpc":"2.0","id":2,"result":{"channel":3,"resize_notifications":true,"terminal":{"cols":120,"rows":40}}}`))
		send(3, 0, []byte("\x18\x1b[H\x1b[31mcolored phone\x1b[0m\x1b[?9001l"))
		_, _ = io.Copy(io.Discard, r)
	}
	h, ref, err := n.paneHost("herdr-core:t1")
	if err != nil {
		t.Fatal(err)
	}
	watchHerdrCore(t, h.(host.Watcher))
	stream := h.(host.Streamer)
	if !stream.CanObserve() || h.(host.PlainScreen).PlainScreen() {
		t.Fatal("capabilities not advertised")
	}
	if w, r, err := stream.PaneSize(context.Background(), ref); err != nil || w != 120 || r != 40 {
		t.Fatalf("size=%dx%d %v", w, r, err)
	}
	text, err := h.Read(context.Background(), ref, host.ReadOpts{ANSI: true})
	if err != nil || !strings.Contains(text, "\x1b[31mcolored phone") {
		t.Fatalf("color=%q %v", text, err)
	}
	if calls := len(hc.trace("hello")); calls != 1 {
		t.Fatalf("unframed hello calls after ANSI read = %d, want 1", calls)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var got host.Frame
	err = stream.Observe(ctx, ref, 1, 1, func(f host.Frame) { got = f; cancel() })
	b, _ := base64.StdEncoding.DecodeString(got.Data)
	if !got.Full || got.Width != 120 || got.Height != 40 || !strings.Contains(string(b), "colored phone") {
		t.Fatalf("stream=%+v %v", got, err)
	}
	if h.(host.TextTyper).CanTypeText() {
		t.Fatal("unsafe typing enabled")
	}
	if err := h.SendText(context.Background(), ref, "draft"); !errors.Is(err, host.ErrUnsupported) {
		t.Fatalf("typing=%v", err)
	}
}
