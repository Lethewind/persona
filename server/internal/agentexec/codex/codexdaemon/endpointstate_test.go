package codexdaemon_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/proto"
)

// The connection-state suite moved verbatim from the node root
// codex_reject_log_test.go / codex_backoff_test.go (#33387, W10-1a2): the
// refusal log and the endpoint retry schedule are node-free state machines now
// owned by this package. Assertions and table cases are unchanged; only the
// root registry receiver is replaced by the core books and the root dial shell
// by ValidateEndpoint/Dial.

func TestDialCodexClosesRefusedHandshakes(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		var wg sync.WaitGroup
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				wg.Add(1)
			} else if s == http.StateClosed || s == http.StateHijacked {
				wg.Done()
			}
		}
		srv.Start()
		const n = 20
		for i := 0; i < n; i++ {
			if _, status, _, err := dialEndpoint(t, "ws://"+srv.Listener.Addr().String()); err == nil || status != code {
				t.Fatalf("dial %d: status %d err %v, want %d and an error", i, status, err, code)
			}
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("status %d: refused connections stayed open", code)
		}
		srv.Close()
	}
}

func TestDialCodexKeepsAcceptedSocket(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		typ, b, err := c.Read(r.Context())
		if err == nil {
			_ = c.Write(r.Context(), typ, b)
		}
	}))
	defer srv.Close()
	before := time.Now()
	socket, status, returned, err := dialEndpoint(t, "ws://"+srv.Listener.Addr().String())
	if returned.Before(before) || returned.After(time.Now()) {
		t.Fatalf("returned %v outside the dial", returned)
	}
	if err != nil || status != 0 {
		t.Fatalf("dial: status %d err %v", status, err)
	}
	defer socket.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := socket.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, b, err := socket.Read(ctx); err != nil || string(b) != "ping" {
		t.Fatalf("echo %q %v", b, err)
	}
}

const testEP = "ws://127.0.0.1:1/"

func lastAt(t *testing.T, line string) string {
	t.Helper()
	i := strings.Index(line, "last_at=")
	if i < 0 {
		t.Fatalf("no last_at in %q", line)
	}
	return line[i+len("last_at="):]
}

func TestCodexRejectFirstAndDue(t *testing.T) {
	r := codexdaemon.NewRejectLog()
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	lines := r.NoteRejected(testEP, 401, t0)
	if len(lines) != 1 || !strings.Contains(lines[0], "status=401 attempts=1 ") || lastAt(t, lines[0]) != t0.Format(time.RFC3339Nano) {
		t.Fatalf("first: %q", lines)
	}
	// Refusals every 5 s, each returning 10 s after its dial started: lines only once 5 minutes have passed.
	var got []string
	var at time.Time
	for i := 1; i <= 62; i++ {
		at = t0.Add(time.Duration(i)*5*time.Second + 10*time.Second)
		got = append(got, r.NoteRejected(testEP, 401, at)...)
		if len(got) > 0 {
			break
		}
	}
	if len(got) != 1 {
		t.Fatalf("due: %q", got)
	}
	if gap := at.Sub(t0); gap < codexdaemon.RejectEvery || gap > codexdaemon.RejectEvery+15*time.Second {
		t.Fatalf("gap %v", gap)
	}
	if lastAt(t, got[0]) != at.Format(time.RFC3339Nano) || !strings.Contains(got[0], "attempts=58 ") {
		t.Fatalf("due line %q at %v", got[0], at)
	}
}

func TestCodexRejectStatusChangeAndBoundary(t *testing.T) {
	r := codexdaemon.NewRejectLog()
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	r.NoteRejected(testEP, 401, base) // first line at t=0
	var at time.Time
	for s := 5; s <= 295; s += 5 { // pending 401s, newest at t=295
		at = base.Add(time.Duration(s) * time.Second)
		if l := r.NoteRejected(testEP, 401, at); len(l) != 0 {
			t.Fatalf("early line at %v: %q", at, l)
		}
	}
	lines := r.NoteRejected(testEP, 503, base.Add(300*time.Second))
	if len(lines) != 2 {
		t.Fatalf("status change: %q", lines)
	}
	if !strings.Contains(lines[0], "status=401 attempts=59 ") || lastAt(t, lines[0]) != at.Format(time.RFC3339Nano) {
		t.Fatalf("flush %q", lines[0])
	}
	if !strings.Contains(lines[1], "status=503 attempts=1 ") || lastAt(t, lines[1]) != base.Add(300*time.Second).Format(time.RFC3339Nano) {
		t.Fatalf("new status %q", lines[1])
	}
	// The 401 flush carries t=295, outside an interval (299, 899]: the evaluator gives it no credit there.
	if !(at.Before(base.Add(299 * time.Second))) {
		t.Fatalf("flush last_at %v inside (299,899]", at)
	}
}

func TestCodexRejectSubSecondLastAt(t *testing.T) {
	r := codexdaemon.NewRejectLog()
	at := time.Date(2026, 12, 14, 0, 10, 0, 100_000_000, time.UTC) // T+100ms
	l := r.NoteRejected(testEP, 401, at)
	if lastAt(t, l[0]) != "2026-12-14T00:10:00.1Z" {
		t.Fatalf("last_at %q", lastAt(t, l[0]))
	}
}

func TestCodexRejectSuccessResets(t *testing.T) {
	r := codexdaemon.NewRejectLog()
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	r.NoteRejected(testEP, 401, t0)
	r.NoteRejected(testEP, 401, t0.Add(5*time.Second))
	r.NoteReached(testEP)
	l := r.NoteRejected(testEP, 401, t0.Add(10*time.Second))
	if len(l) != 1 || !strings.Contains(l[0], "attempts=1 ") {
		t.Fatalf("after success: %q", l)
	}
}

// dialEndpoint is the core counterpart of the node test helper: validate the
// endpoint through the same core validator the node shell delegates to, then
// dial it. ws endpoints never consult the private-socket checker.
func dialEndpoint(t *testing.T, endpoint string) (*websocket.Conn, int, time.Time, error) {
	t.Helper()
	target, client, err := codexdaemon.ValidateEndpoint(endpoint, func(string) error { return nil })
	if err != nil {
		t.Fatalf("endpoint %s: %v", endpoint, err)
	}
	return codexdaemon.Dial(context.Background(), target, client)
}

// TestCodexRetryBackoff moved from codex_backoff_test.go: the 5/10/20/40/60
// schedule, socket-print change and WebSocket fixed tick are all properties of
// the node-free RetryBook.
func TestCodexRetryBackoff(t *testing.T) {
	unix := proto.CodexServer{ID: "s", Home: "/h", Endpoint: "unix:///h/app-server-control/app-server-control.sock"}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// fail makes n attempts at spec fail, each as soon as it is due, and returns the waits between them.
	fail := func(r *codexdaemon.RetryBook, spec proto.CodexServer, print string, at time.Time, n int) ([]time.Duration, time.Time) {
		var waits []time.Duration
		for range n {
			r.Begin(spec.ID, spec, at, print)
			r.End(spec.ID, spec, false)
			next := at
			for !r.Due(spec.ID, spec, next, print) {
				next = next.Add(100 * time.Millisecond)
			}
			waits = append(waits, next.Sub(at)+codex.RetrySlack)
			at = next
		}
		return waits, at
	}
	sec := func(waits []time.Duration) (out []int) {
		for _, w := range waits {
			out = append(out, int(w/time.Second))
		}
		return out
	}

	r := codexdaemon.NewRetryBook()
	waits, at := fail(r, unix, "p", t0, 7)
	if got, want := sec(waits), []int{5, 10, 20, 40, 60, 60, 60}; !slices.Equal(got, want) {
		t.Fatalf("waits %v, want %v", got, want)
	}
	r.Begin(unix.ID, unix, at, "p") // at: when the next was due
	r.End(unix.ID, unix, false)
	if r.Due(unix.ID, unix, at.Add(time.Second), "p") {
		t.Fatal("due a second after a failed attempt")
	}
	if !r.Due(unix.ID, unix, at.Add(time.Second), "p2") {
		t.Fatal("a changed socket waited")
	}
	moved := unix
	moved.Endpoint = "unix:///h/other.sock"
	if !r.Due(moved.ID, moved, at.Add(time.Second), "p") {
		t.Fatal("another spec waited")
	}

	// A handshake that went through: the next failure waits 5 s again.
	r.Begin(unix.ID, unix, at, "p")
	r.End(unix.ID, unix, true)
	if !r.Due(unix.ID, unix, at, "p") {
		t.Fatal("waited after a connection")
	}
	if waits, _ := fail(r, unix, "p", at, 2); !slices.Equal(sec(waits), []int{5, 10}) {
		t.Fatalf("after a connection: waits %v", sec(waits))
	}

	// WebSocket endpoints keep the 5 s of runCodex's ticks. The root test fed
	// an empty socket print, which Due treats as always due; the +slack in the
	// helper yields the same 2 s ceiling as the original table.
	tcp := proto.CodexServer{ID: "w", Home: "/h", Endpoint: "ws://127.0.0.1:1"}
	if waits, _ := fail(codexdaemon.NewRetryBook(), tcp, "", t0, 6); !slices.Equal(sec(waits), []int{2, 2, 2, 2, 2, 2}) {
		t.Fatalf("a WebSocket endpoint waited %v (0 s: due at once, shown plus the slack)", sec(waits))
	}
}
