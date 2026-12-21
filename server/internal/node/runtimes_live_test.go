//go:build !node_shard || node_runtime

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type liveTestBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *liveTestBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *liveTestBuf) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *liveTestBuf) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

type livePushEvent struct {
	SessionID string             `json:"session_id"`
	Live      *proto.SessionLive `json:"live"`
}

func decodeLiveEvents(t *testing.T, buf *liveTestBuf) []livePushEvent {
	t.Helper()
	var out []livePushEvent
	dec := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	for dec.More() {
		var env struct {
			Event  string          `json:"event"`
			Params json.RawMessage `json:"params"`
		}
		if err := dec.Decode(&env); err != nil {
			t.Fatalf("decode rpc event: %v", err)
		}
		if env.Event != "session.live" {
			continue
		}
		var p livePushEvent
		if err := json.Unmarshal(env.Params, &p); err != nil {
			t.Fatalf("decode session.live params: %v", err)
		}
		out = append(out, p)
	}
	return out
}

func TestRuntimeLiveForwardSanitizeAndCleanup(t *testing.T) {
	n, _ := testNode(t)
	var out liveTestBuf
	n.peer = rpc.New("test", &out)
	n.runtimes = newRuntimeRegistry()
	host := &RuntimeHost{reg: n.runtimes, logger: log.New(io.Discard, "", 0)}
	host.hub.Bind(n)

	h := n.runtimes.add(nil)
	h.ready = true
	h.hello.Runtime = "agy"
	h.hello.Agent = "agy"

	sendSessions := func(rows ...proto.Session) {
		b, _ := json.Marshal(map[string]any{"sessions": rows})
		host.event(h, "runtime.sessions", b)
	}
	sendLive := func(sid string, live any) {
		b, _ := json.Marshal(map[string]any{"session_id": sid, "live": live})
		host.event(h, "session.live", b)
	}

	sendSessions(
		proto.Session{SessionID: "agy-1", Agent: "agy", Status: proto.StatusWorking},
		proto.Session{SessionID: "agy-2", Agent: "agy", Status: proto.StatusIdle},
	)

	// Unwatched session must not forward.
	sendLive("agy-1", map[string]any{"verb": "Thinking", "tokens_down": 42, "thinking": true, "at": "2026-12-02T07:00:01.250Z"})
	if got := decodeLiveEvents(t, &out); len(got) != 0 {
		t.Fatalf("unwatched session forwarded: %+v", got)
	}

	// Watch both sessions, but agy-2 is idle so only agy-1 may forward.
	n.runtimes.watch(h, "agy-1", 0, "", context.Background())
	n.runtimes.watch(h, "agy-2", 0, "", context.Background())

	sendLive("agy-2", map[string]any{"verb": "Thinking", "tokens_down": 10, "at": "2026-12-02T07:00:01.250Z"})
	sendLive("agy-foreign", map[string]any{"verb": "Thinking", "tokens_down": 10, "at": "2026-12-02T07:00:01.250Z"})
	if got := decodeLiveEvents(t, &out); len(got) != 0 {
		t.Fatalf("non-working or foreign session forwarded: %+v", got)
	}

	// Sanitization: negative counts clamped, whole-second timestamp gets .000Z, long verb clipped.
	longVerb := strings.Repeat("x", maxRuntimeLiveVerbRunes+20)
	sendLive("agy-1", map[string]any{
		"verb":        longVerb,
		"elapsed_s":   -5,
		"tokens_down": 120,
		"thinking":    true,
		"at":          "2026-12-02T07:00:01Z",
	})
	// Duplicate content with different At is suppressed by sameLive.
	sendLive("agy-1", map[string]any{
		"verb":        longVerb,
		"elapsed_s":   0,
		"tokens_down": 120,
		"thinking":    true,
		"at":          "2026-12-02T07:00:02.500Z",
	})
	// Paused transition (tool call) and token rise both forward.
	sendLive("agy-1", map[string]any{
		"verb":        "Working",
		"elapsed_s":   3,
		"tokens_down": 120,
		"paused":      true,
		"at":          "2026-12-02T07:00:04.123Z",
	})

	evs := decodeLiveEvents(t, &out)
	if len(evs) != 2 {
		t.Fatalf("expected 2 live events, got %d: %+v", len(evs), evs)
	}
	if evs[0].SessionID != "agy-1" || evs[0].Live == nil {
		t.Fatalf("unexpected first event: %+v", evs[0])
	}
	if len([]rune(evs[0].Live.Verb)) != maxRuntimeLiveVerbRunes {
		t.Fatalf("verb len=%d want %d", len([]rune(evs[0].Live.Verb)), maxRuntimeLiveVerbRunes)
	}
	if evs[0].Live.ElapsedS != 0 || evs[0].Live.TokensDown != 120 || !evs[0].Live.Thinking {
		t.Fatalf("unexpected sanitized fields: %+v", evs[0].Live)
	}
	if evs[0].Live.At != "2026-12-02T07:00:01.000Z" {
		t.Fatalf("expected fractional ms timestamp, got %q", evs[0].Live.At)
	}
	if evs[1].Live == nil || !evs[1].Live.Paused || evs[1].Live.At != "2026-12-02T07:00:04.123Z" {
		t.Fatalf("unexpected paused event: %+v", evs[1])
	}

	// Explicit null clears once; repeated null does not re-send.
	out.Reset()
	sendLive("agy-1", nil)
	sendLive("agy-1", nil)
	evs = decodeLiveEvents(t, &out)
	if len(evs) != 1 || evs[0].SessionID != "agy-1" || evs[0].Live != nil {
		t.Fatalf("expected single live:null clear, got %+v", evs)
	}

	// Status transition working -> done automatically emits live: null.
	out.Reset()
	sendLive("agy-1", map[string]any{"verb": "Generating", "elapsed_s": 5, "tokens_down": 240, "at": "2026-12-02T07:00:06.250Z"})
	sendSessions(proto.Session{SessionID: "agy-1", Agent: "agy", Status: proto.StatusDone})
	evs = decodeLiveEvents(t, &out)
	if len(evs) != 2 || evs[0].Live == nil || evs[1].Live != nil || evs[1].SessionID != "agy-1" {
		t.Fatalf("expected live update then auto null on done, got %+v", evs)
	}
}

func TestRuntimeLiveCleanupOnUnwatchDisconnectAndHelloFeature(t *testing.T) {
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	var out liveTestBuf
	n.peer = rpc.New("test", &out)
	rh := newNodeTestRuntime(n, "")
	rh.attach(n)

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rh.serve(context.Background(), serverConn)
	}()

	rtPeer := rpc.New("d", clientConn)
	rtPeer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = rtPeer.Serve(context.Background(), clientConn) }()

	var helloRes struct {
		Features []string `json:"features"`
	}
	if err := rtPeer.Call(context.Background(), "runtime.hello", map[string]any{
		"runtime": "agy2",
		"name":    "Antigravity 2",
		"agent":   "agy",
	}, &helloRes); err != nil {
		t.Fatalf("runtime.hello: %v", err)
	}
	if !slices.Contains(helloRes.Features, "session_live") {
		t.Fatalf("hello features missing session_live: %v", helloRes.Features)
	}

	// Push two working sessions.
	if err := rtPeer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{
			{"session_id": "agy2-a", "agent": "agy", "status": "working"},
			{"session_id": "agy2-b", "agent": "agy", "status": "working"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Wait until the server peer processes runtime.sessions and records ownership.
	deadline := time.Now().Add(2 * time.Second)
	for n.runtimes.ownerOf("agy2-a") == nil && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	h := n.runtimes.ownerOf("agy2-a")
	if h == nil {
		t.Fatal("runtime did not register agy2-a")
	}

	// Watch both sessions via runtimeHandle.
	for _, sid := range []string{"agy2-a", "agy2-b"} {
		params, _ := json.Marshal(map[string]any{"session_id": sid, "since_seq": 0})
		if _, err, handled := n.runtimeHandle(context.Background(), h, "session.watch", params); !handled || err != nil {
			t.Fatalf("watch %s: handled=%v err=%v", sid, handled, err)
		}
	}

	// Push live for both sessions.
	for _, sid := range []string{"agy2-a", "agy2-b"} {
		if err := rtPeer.Notify("session.live", map[string]any{
			"session_id": sid,
			"live":       map[string]any{"verb": "Generating", "elapsed_s": 2, "tokens_down": 99, "at": "2026-12-02T07:00:02.100Z"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Wait until both session.live pushes are recorded and forwarded.
	deadline = time.Now().Add(2 * time.Second)
	for len(decodeLiveEvents(t, &out)) < 2 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	if got := decodeLiveEvents(t, &out); len(got) != 2 {
		t.Fatalf("expected 2 initial live events, got %+v", got)
	}

	// Unwatch agy2-a -> must push live: null for agy2-a immediately.
	out.Reset()
	unwatchParams, _ := json.Marshal(map[string]any{"session_id": "agy2-a"})
	if _, err, handled := n.runtimeHandle(context.Background(), h, "session.unwatch", unwatchParams); !handled || err != nil {
		t.Fatalf("unwatch agy2-a: handled=%v err=%v", handled, err)
	}
	evs := decodeLiveEvents(t, &out)
	if len(evs) != 1 || evs[0].SessionID != "agy2-a" || evs[0].Live != nil {
		t.Fatalf("expected live:null on unwatch agy2-a, got %+v", evs)
	}

	// Disconnect runtime -> must push live: null for remaining active session agy2-b.
	out.Reset()
	_ = clientConn.Close()
	<-served
	evs = decodeLiveEvents(t, &out)
	if len(evs) != 1 || evs[0].SessionID != "agy2-b" || evs[0].Live != nil {
		t.Fatalf("expected live:null on disconnect for agy2-b, got %+v", evs)
	}
}

func TestDaemonLinkForwardsSessionLive(t *testing.T) {
	var out liveTestBuf
	l := &daemonLink{cfg: daemonConfig{ID: "remote"}, rp: rpc.New("d", &out)}
	l.fromDaemonEvent("session.live", json.RawMessage(`{"session_id":"s1","live":{"verb":"Thinking","tokens_down":55,"at":"2026-12-02T07:00:01.500Z"}}`))
	evs := decodeLiveEvents(t, &out)
	if len(evs) != 1 || evs[0].SessionID != "remote.s1" || evs[0].Live == nil || evs[0].Live.TokensDown != 55 {
		t.Fatalf("unexpected daemon live relay: %+v", evs)
	}
}

func TestRuntimeLiveDoesNotOverrideClaudePane(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, workingClaude())
	var out liveTestBuf
	n.peer = rpc.New("test", &out)
	n.runtimes = newRuntimeRegistry()
	host := &RuntimeHost{reg: n.runtimes, logger: log.New(io.Discard, "", 0)}
	host.hub.Bind(n)
	h := n.runtimes.add(nil)
	h.ready = true
	h.hello.Runtime = "ext"
	b, _ := json.Marshal(map[string]any{"sessions": []proto.Session{{SessionID: sidA, Agent: "claude", Status: proto.StatusWorking}}})
	host.event(h, "runtime.sessions", b)
	n.runtimes.watch(h, sidA, 0, "", context.Background())

	lb, _ := json.Marshal(map[string]any{"session_id": sidA, "live": map[string]any{"verb": "Fake", "tokens_down": 123, "at": "2026-12-02T07:00:01.500Z"}})
	host.event(h, "session.live", lb)
	if got := decodeLiveEvents(t, &out); len(got) != 0 {
		t.Fatalf("runtime live must not override Claude pane: %+v", got)
	}
}
