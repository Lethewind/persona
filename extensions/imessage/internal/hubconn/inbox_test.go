package hubconn

// inbox_test.go replays the hub Inbox parity golden written by T16271-2 from the built-in Remote at the pinned
// persona commit (../../testdata/parity/hub/inbox.json): a scripted NodeCaller answers connector.chats and
// connector.older from the golden's canned answers, the clock is fixed at meta.now and the zone is UTC. After one
// look, Collect (and the connector.inbox.collect handler) must equal the golden's things under decoded JSON
// equality, the first look must emit the built-in's ["chats","inbox"] scopes, and every content read must carry
// keep=contacts with the built-in's exact parameters. A not_handed refusal clears the memory and Collect answers
// the golden's things_ai_off ([]). The Watch loop's not_handed backoff and event emission are covered too, and the
// parity runs assert the process stderr stays empty (the package logs no text, numbers or names).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/wire"
)

// inboxGoldenFile is testdata/parity/hub/inbox.json.
type inboxGoldenFile struct {
	Answers     map[string]json.RawMessage `json:"answers"`
	Now         string                     `json:"now"`
	Things      json.RawMessage            `json:"things"`
	ThingsAIOff json.RawMessage            `json:"things_ai_off"`
}

func loadInboxGolden(t *testing.T) *inboxGoldenFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "hub", "inbox.json"))
	if err != nil {
		t.Fatalf("read inbox golden: %v", err)
	}
	var g inboxGoldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatalf("decode inbox golden: %v", err)
	}
	if len(g.Answers) != 2 {
		t.Fatalf("inbox golden answers = %d methods, want 2", len(g.Answers))
	}
	return &g
}

func parseMetaNow(t *testing.T, s string) time.Time {
	t.Helper()
	now, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parse meta.now %q: %v", s, err)
	}
	return now
}

func fixedAt(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

// recordedNodeCall is one nodes.call the Conn made, with the inner params as marshaled JSON.
type recordedNodeCall struct {
	Method string
	Params string
}

// scriptedNode is the package test's equivalent of persona's scripted Caller: it answers each method with the
// golden's raw JSON (or a fixed error), records every call's params, and answers connector.list with a healthy
// entry so a Check leaves the status ok for Watch tests.
type scriptedNode struct {
	mu      sync.Mutex
	answers map[string]json.RawMessage
	errs    map[string]error
	calls   []recordedNodeCall
}

func (s *scriptedNode) call(_ context.Context, _ string, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.calls = append(s.calls, recordedNodeCall{Method: method, Params: string(raw)})
	callErr := s.errs[method]
	answer := s.answers[method]
	s.mu.Unlock()
	if callErr != nil {
		return callErr
	}
	if method == imessagewire.MethodList && len(answer) == 0 {
		answer = json.RawMessage(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`)
	}
	if len(answer) == 0 {
		return fmt.Errorf("scripted node: no answer for method %s", method)
	}
	return json.Unmarshal(answer, out)
}

func (s *scriptedNode) recorded() []recordedNodeCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedNodeCall(nil), s.calls...)
}

func (s *scriptedNode) refuse(method string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errs == nil {
		s.errs = map[string]error{}
	}
	s.errs[method] = err
}

// assertJSONEqual compares two JSON payloads after decoding into generic values (order-independent, as the parity
// replay's "decoded JSON equality" requires).
func assertJSONEqual(t *testing.T, got, want json.RawMessage) {
	t.Helper()
	var gotAny, wantAny any
	if err := json.Unmarshal(got, &gotAny); err != nil {
		t.Fatalf("decode got JSON: %v\n%s", err, got)
	}
	if err := json.Unmarshal(want, &wantAny); err != nil {
		t.Fatalf("decode golden JSON: %v\n%s", err, want)
	}
	if !reflect.DeepEqual(gotAny, wantAny) {
		t.Errorf("JSON differs from the built-in golden\n got: %s\nwant: %s", indentJSON(got), indentJSON(want))
	}
}

func indentJSON(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// captureStderr runs fn with fd 2 redirected to a pipe and returns everything written to the process stderr. The
// hubconn port has no logging path (the built-in look/context/Changes never log content), so the parity replays
// must leave it empty. Linux-only fd surgery; the spec's verification environment is Linux and production code is
// platform-independent (the darwin cross-build compiles non-test files only).
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	saved, err := syscall.Dup(2)
	if err != nil {
		t.Fatalf("dup stderr fd: %v", err)
	}
	var buf bytes.Buffer
	readerDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(readerDone)
	}()
	restore := func() {
		_ = syscall.Dup2(saved, 2)
		_ = syscall.Close(saved)
	}
	t.Cleanup(restore)
	if err := syscall.Dup2(int(w.Fd()), 2); err != nil {
		t.Fatalf("redirect stderr: %v", err)
	}
	fn()
	restore()
	_ = w.Close()
	<-readerDone
	_ = r.Close()
	return buf.String()
}

// TestInboxParityGolden is the slice's core Inbox acceptance: the replayed look produces exactly the golden things,
// the handler's inbox.collect answers the same rows, the scopes and node parameters match the built-in, and no
// stderr output is produced.
func TestInboxParityGolden(t *testing.T) {
	g := loadInboxGolden(t)
	now := parseMetaNow(t, g.Now)
	node := &scriptedNode{answers: g.Answers}
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes:   node.call,
		Now:     fixedAt(now),
		Zone:    time.UTC,
	})
	ctx := context.Background()

	var scopes []string
	stderr := captureStderr(t, func() {
		c.look(ctx, func(scope string) { scopes = append(scopes, scope) })

		things := c.Collect(ctx)
		got, err := json.Marshal(things)
		if err != nil {
			t.Errorf("marshal Collect: %v", err)
			return
		}
		assertJSONEqual(t, got, g.Things)

		res, err := c.Handle(ctx, "inbox.collect", json.RawMessage(`{"contribution":"imessage"}`))
		if err != nil {
			t.Errorf("inbox.collect handler: %v", err)
			return
		}
		cr, ok := res.(wire.ConnectorCollectResult)
		if !ok {
			t.Errorf("inbox.collect result type %T", res)
			return
		}
		handlerJSON, err := json.Marshal(cr.Things)
		if err != nil {
			t.Errorf("marshal handler things: %v", err)
			return
		}
		assertJSONEqual(t, handlerJSON, g.Things)
	})

	if got, want := strings.Join(scopes, ","), "chats,inbox"; got != want {
		t.Errorf("look scopes = %q, want %q", got, want)
	}
	if strings.TrimSpace(stderr) != "" {
		t.Errorf("parity look/collect wrote stderr:\n%s", stderr)
	}

	calls := node.recorded()
	if len(calls) != 3 {
		t.Fatalf("node calls = %d (%+v), want chats + two older", len(calls), calls)
	}
	if calls[0].Method != imessagewire.MethodChats {
		t.Fatalf("first call = %s, want connector.chats", calls[0].Method)
	}
	// The exact parameter object the built-in sent (map keys sort on the wire): id, keep, limit.
	if calls[0].Params != `{"id":"imessage","keep":"contacts","limit":30}` {
		t.Errorf("chats params = %s", calls[0].Params)
	}
	wantOlderChats := []string{"imessage-000000000001", "imessage-000000000002"}
	for i, wantChat := range wantOlderChats {
		call := calls[i+1]
		if call.Method != imessagewire.MethodOlder {
			t.Errorf("call %d method = %s, want connector.older", i+1, call.Method)
		}
		var p map[string]any
		if err := json.Unmarshal([]byte(call.Params), &p); err != nil {
			t.Fatalf("older params %s: %v", call.Params, err)
		}
		if p["keep"] != imessagewire.KeepContacts {
			t.Errorf("older %s keep = %v, want contacts", wantChat, p["keep"])
		}
		if p["chat"] != wantChat {
			t.Errorf("older chat = %v, want %s", p["chat"], wantChat)
		}
		if p["limit"] != float64(contextLines) {
			t.Errorf("older limit = %v, want %d", p["limit"], contextLines)
		}
	}
}

// TestInboxNotHandedMatchesAIOff drives a successful look (four things, as the golden) and then makes the chats
// read answer ErrNotHanded, exactly the host gate while Hand to Persona is off. The second look must report
// not_handed, emit no scope, clear the memory, and Collect/inbox.collect must equal the golden's things_ai_off
// (the empty array). A not_handed older read is covered by the archive test's shared-clear path.
func TestInboxNotHandedMatchesAIOff(t *testing.T) {
	g := loadInboxGolden(t)
	now := parseMetaNow(t, g.Now)
	node := &scriptedNode{answers: g.Answers}
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes:   node.call,
		Now:     fixedAt(now),
		Zone:    time.UTC,
	})
	ctx := context.Background()

	c.look(ctx, func(string) {})
	if things := c.Collect(ctx); len(things) != 4 {
		t.Fatalf("precondition: after look %d things, want 4", len(things))
	}

	node.refuse(imessagewire.MethodChats, ErrNotHanded)
	var scopes []string
	stderr := captureStderr(t, func() {
		notHanded := c.look(ctx, func(scope string) { scopes = append(scopes, scope) })
		if !notHanded {
			t.Error("look after not_handed must report the gate refusal")
		}
		things := c.Collect(ctx)
		if len(things) != 0 {
			t.Errorf("Collect after not_handed = %d things, want 0", len(things))
		}
		got, err := json.Marshal(things)
		if err != nil {
			t.Fatal(err)
		}
		assertJSONEqual(t, got, g.ThingsAIOff)

		res, err := c.Handle(ctx, "inbox.collect", json.RawMessage(`{"contribution":"imessage"}`))
		if err != nil {
			t.Errorf("inbox.collect after off: %v", err)
			return
		}
		cr := res.(wire.ConnectorCollectResult)
		if len(cr.Things) != 0 {
			t.Errorf("handler things = %d, want 0", len(cr.Things))
		}
		handlerJSON, _ := json.Marshal(cr.Things)
		assertJSONEqual(t, handlerJSON, g.ThingsAIOff)
	})
	if len(scopes) != 0 {
		t.Errorf("a failed look must emit no scopes, got %v", scopes)
	}
	if strings.TrimSpace(stderr) != "" {
		t.Errorf("not_handed run wrote stderr:\n%s", stderr)
	}
}

// TestWatchEmitsScopesAndCollects runs the real Watch loop with shortened intervals against the golden answers and
// asserts the first pass emits chats+inbox through the event sink and Collect holds the four golden things; the
// loop exits on context cancel.
func TestWatchEmitsScopesAndCollects(t *testing.T) {
	oldPoll, oldBackoff := watchPoll, watchBackoff
	watchPoll, watchBackoff = 15*time.Millisecond, 15*time.Millisecond
	t.Cleanup(func() { watchPoll, watchBackoff = oldPoll, oldBackoff })

	g := loadInboxGolden(t)
	now := parseMetaNow(t, g.Now)
	node := &scriptedNode{answers: g.Answers}
	var scopeMu sync.Mutex
	var scopes []string
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes:   node.call,
		Now:     fixedAt(now),
		Zone:    time.UTC,
		Changed: func(scope string) error {
			scopeMu.Lock()
			scopes = append(scopes, scope)
			scopeMu.Unlock()
			return nil
		},
	})
	c.Check(context.Background()) // healthy connector.list → Status ok, so Watch runs look

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Watch(ctx); close(done) }()

	waitUntil(t, func() bool {
		scopeMu.Lock()
		defer scopeMu.Unlock()
		return len(scopes) >= 2
	}, 3*time.Second, "Watch should emit the first look's scopes")
	if things := c.Collect(context.Background()); len(things) != 4 {
		t.Errorf("Watch Collect = %d things, want 4", len(things))
	}
	scopeMu.Lock()
	gotScopes := append([]string(nil), scopes...)
	scopeMu.Unlock()
	if strings.Join(gotScopes[:2], ",") != "chats,inbox" {
		t.Errorf("first scopes = %v, want chats,inbox", gotScopes)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not return after ctx cancel")
	}
}

// TestWatchBacksOffOnNotHanded pins the E3 backoff: with every content read refused by the gate and the intervals
// shortened (poll 10ms, backoff 120ms), the loop must call connector.chats at the backoff rate (a handful of
// calls in 400ms, not the ~40 the normal poll would produce), emit no scope and keep Collect empty.
func TestWatchBacksOffOnNotHanded(t *testing.T) {
	oldPoll, oldBackoff := watchPoll, watchBackoff
	watchPoll, watchBackoff = 10*time.Millisecond, 120*time.Millisecond
	t.Cleanup(func() { watchPoll, watchBackoff = oldPoll, oldBackoff })

	var calls atomic.Int32
	var scopeMu sync.Mutex
	var scopes []string
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Now:     time.Now,
		Nodes: func(_ context.Context, _ string, _ string, _ any, out any) error {
			return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`), out)
		},
		Changed: func(scope string) error {
			scopeMu.Lock()
			scopes = append(scopes, scope)
			scopeMu.Unlock()
			return nil
		},
	})
	c.Check(context.Background())
	// Swap the status-list caller for the gated content caller (the status check already stamped ok).
	c.nodes = func(context.Context, string, string, any, any) error {
		calls.Add(1)
		return ErrNotHanded
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Watch(ctx); close(done) }()
	time.Sleep(400 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not return after ctx cancel")
	}

	n := calls.Load()
	if n < 2 {
		t.Errorf("Watch made %d gated chats calls, want the loop to run", n)
	}
	if n > 8 {
		t.Errorf("Watch made %d chats calls in 400ms; the not_handed backoff (120ms) should keep it near 4", n)
	}
	scopeMu.Lock()
	gotScopes := append([]string(nil), scopes...)
	scopeMu.Unlock()
	if len(gotScopes) != 0 {
		t.Errorf("gated Watch must emit no scopes, got %v", gotScopes)
	}
	if things := c.Collect(context.Background()); len(things) != 0 {
		t.Errorf("gated Watch left %d things in memory", len(things))
	}
}
