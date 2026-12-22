package appserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// scriptedTransport is an in-memory line transport driven by a fake server
// goroutine. Client writes land in a channel the test's server loop reads;
// server writes are queued for the client's ReadFrame.
type scriptedTransport struct {
	in  chan []byte // frames client -> server
	out chan []byte // frames server -> client

	readMu sync.Mutex
	buf    []byte

	closeOnce sync.Once
	closed    chan struct{}
}

func newScriptedTransport() *scriptedTransport {
	return &scriptedTransport{
		in:     make(chan []byte, 64),
		out:    make(chan []byte, 64),
		closed: make(chan struct{}),
	}
}

func (t *scriptedTransport) ReadFrame() ([]byte, error) {
	select {
	case line := <-t.out:
		return line, nil
	case <-t.closed:
		return nil, io.EOF
	}
}

func (t *scriptedTransport) WriteFrame(line []byte) error {
	select {
	case t.in <- append([]byte(nil), line...):
		return nil
	case <-t.closed:
		return ErrClosed
	}
}

func (t *scriptedTransport) WriteServer(line []byte) {
	t.out <- append([]byte(nil), line...)
}

func (t *scriptedTransport) Close() error {
	t.closeOnce.Do(func() { close(t.closed) })
	return nil
}

// serverLine builds one JSON line from v.
func serverLine(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFrameRoundTripAndCorrelation(t *testing.T) {
	tr := newScriptedTransport()
	eventCh := make(chan string, 4)
	c := NewClient(tr, WithEventHandler(func(method string, p *EventParams) {
		eventCh <- method
	}))
	go func() { _ = c.Run() }()
	defer c.Close()

	// Fake server: answer initialize and emit a notification.
	go func() {
		req := <-tr.in
		var r Request
		_ = json.Unmarshal(req, &r)
		tr.WriteServer(serverLine(t, Response{JSONRPC: JSONRPCVersion, ID: r.ID, Result: json.RawMessage(`{"codexHome":"/home/u/.codex"}`)}))
		tr.WriteServer(serverLine(t, Notification{JSONRPC: JSONRPCVersion, Method: NotifyTurnStarted, Params: json.RawMessage(`{"threadId":"th1","turnId":"tu1"}`)}))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	init, err := c.Handshake(ctx, ClientInfo{Name: "driver", Version: "1.0"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if init.CodexHome != "/home/u/.codex" {
		t.Fatalf("init = %+v", init)
	}
	select {
	case m := <-eventCh:
		if m != NotifyTurnStarted {
			t.Fatalf("event = %q", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("turn/started notification not delivered")
	}

	// Verify the initialized notification and initialize params on the wire.
	select {
	case line := <-tr.in:
		var n Notification
		if err := json.Unmarshal(line, &n); err != nil {
			t.Fatal(err)
		}
		if n.Method != MethodInitialized {
			t.Fatalf("method = %q", n.Method)
		}
	case <-time.After(time.Second):
		t.Fatal("initialized notification not sent")
	}
}

func TestCallErrorPropagates(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr)
	go func() { _ = c.Run() }()
	defer c.Close()

	go func() {
		req := <-tr.in
		var r Request
		_ = json.Unmarshal(req, &r)
		tr.WriteServer(serverLine(t, Response{
			JSONRPC: JSONRPCVersion, ID: r.ID,
			Error: &RPCError{Code: -32602, Message: "bad params"},
		}))
	}()

	err := c.Call(context.Background(), MethodTurnStart, map[string]any{}, nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32602 {
		t.Fatalf("err = %v", err)
	}
}

func TestApprovalRequestNeverAutoAllowsAndAnswers(t *testing.T) {
	tr := newScriptedTransport()
	var seen *ApprovalRequest
	handlerDone := make(chan struct{})
	c := NewClient(tr, WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
		seen = p
		close(handlerDone)
		return Accept(), nil
	}))
	go func() { _ = c.Run() }()
	defer c.Close()

	approval := map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  RequestCommandApproval,
		"params": map[string]any{
			"threadId": "th1", "turnId": "tu1", "itemId": "it1",
			"command": "go test ./...", "cwd": "/work", "reason": "run tests",
			"availableDecisions": []string{"accept", "decline"},
		},
	}
	tr.WriteServer(serverLine(t, approval))

	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("approval handler not called")
	}
	if seen.Command != nil {
		if s, ok := seen.CommandString(); !ok || s != "go test ./..." {
			t.Fatalf("command = %s %v", seen.Command, ok)
		}
	}

	// Read the client's response frame and assert it is an explicit accept.
	select {
	case line := <-tr.in:
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.ID.String() != "n:7" {
			t.Fatalf("id = %s", resp.ID.String())
		}
		var decision map[string]string
		_ = json.Unmarshal(resp.Result, &decision)
		if decision["decision"] != DecisionAccept {
			t.Fatalf("result = %s", resp.Result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("approval response not sent")
	}
}

func TestApprovalHandlerErrorSendsRPCError(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr, WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
		return nil, errors.New("no UI available")
	}))
	go func() { _ = c.Run() }()
	defer c.Close()

	tr.WriteServer(serverLine(t, map[string]any{
		"jsonrpc": "2.0", "id": "req-1", "method": RequestFileApproval,
		"params": map[string]any{"threadId": "t"},
	}))
	select {
	case line := <-tr.in:
		var resp Response
		_ = json.Unmarshal(line, &resp)
		if resp.Error == nil || resp.Error.Code != CodeInternalError {
			t.Fatalf("error response = %+v", resp.Error)
		}
		if resp.ID.String() != "s:req-1" {
			t.Fatalf("id = %s", resp.ID.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no error response")
	}
}

func TestNoApprovalHandlerFailsClosed(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr)
	go func() { _ = c.Run() }()
	defer c.Close()
	tr.WriteServer(serverLine(t, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": RequestUserInput, "params": map[string]any{},
	}))
	select {
	case line := <-tr.in:
		var resp Response
		_ = json.Unmarshal(line, &resp)
		if resp.Error == nil {
			t.Fatal("expected error, got result")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no fail-closed response")
	}
}

func TestNotificationDeltaDecodes(t *testing.T) {
	tr := newScriptedTransport()
	var mu sync.Mutex
	var deltas []string
	c := NewClient(tr, WithEventHandler(func(method string, p *EventParams) {
		if method == NotifyAgentMessageDelta {
			mu.Lock()
			deltas = append(deltas, p.Delta)
			mu.Unlock()
		}
	}))
	go func() { _ = c.Run() }()
	defer c.Close()

	tr.WriteServer(serverLine(t, Notification{JSONRPC: JSONRPCVersion, Method: NotifyAgentMessageDelta,
		Params: json.RawMessage(`{"threadId":"t","turnId":"u","delta":"hel"}`)}))
	tr.WriteServer(serverLine(t, Notification{JSONRPC: JSONRPCVersion, Method: NotifyAgentMessageDelta,
		Params: json.RawMessage(`{"threadId":"t","turnId":"u","delta":"lo"}`)}))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(deltas)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deltas) != 2 || deltas[0]+deltas[1] != "hello" {
		t.Fatalf("deltas = %v", deltas)
	}
}

func TestContextCancelRemovesPending(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr)
	go func() { _ = c.Run() }()
	defer c.Close()

	ctx, cancel := context.WithCancel(context.Background())
	callErr := make(chan error, 1)
	go func() {
		callErr <- c.Call(ctx, "turn/start", map[string]any{}, nil)
	}()
	<-tr.in // request written
	cancel()
	select {
	case err := <-callErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("call did not cancel")
	}
}

func TestCloseFailsPending(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr)
	go func() { _ = c.Run() }()

	errCh := make(chan error, 1)
	go func() { errCh <- c.Call(context.Background(), "initialize", map[string]any{}, nil) }()
	<-tr.in
	_ = c.Close()
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending call not failed")
	}
}

func TestParseFrameClassifies(t *testing.T) {
	frames := []struct {
		name string
		line string
		kind string
	}{
		{"response", `{"jsonrpc":"2.0","id":1,"result":{}}`, "response"},
		{"null result", `{"jsonrpc":"2.0","id":1,"result":null}`, "response"},
		{"null result string id", `{"jsonrpc":"2.0","id":"done","result":null}`, "response"},
		{"error", `{"jsonrpc":"2.0","id":"x","error":{"code":-32601,"message":"m"}}`, "response"},
		{"notification", `{"jsonrpc":"2.0","method":"turn/completed","params":{}}`, "notification"},
		{"request", `{"jsonrpc":"2.0","id":9,"method":"item/x/requestApproval","params":{}}`, "request"},
	}
	for _, tc := range frames {
		f, err := ParseFrame([]byte(tc.line))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		switch tc.kind {
		case "response":
			if f.Response == nil {
				t.Fatalf("%s: not response", tc.name)
			}
		case "notification":
			if f.Notification == nil {
				t.Fatalf("%s: not notification", tc.name)
			}
		case "request":
			if f.ServerRequest == nil {
				t.Fatalf("%s: not request", tc.name)
			}
		}
	}
	if _, err := ParseFrame([]byte(`{"hello":"world"}`)); err == nil {
		t.Fatal("expected classification error")
	}
}

// TestParseFrameExplicitNullResult verifies the exact ARK regression: an
// explicit "result": null is a present, valid success result and must classify
// as a response carrying the raw null bytes.
func TestParseFrameExplicitNullResult(t *testing.T) {
	for _, line := range []string{
		`{"jsonrpc":"2.0","id":1,"result":null}`,
		`{"id":1,"result":null}`,
	} {
		f, err := ParseFrame([]byte(line))
		if err != nil {
			t.Fatalf("ParseFrame(%s): %v", line, err)
		}
		if f.Response == nil {
			t.Fatalf("ParseFrame(%s) = no response frame", line)
		}
		if string(f.Response.Result) != "null" {
			t.Fatalf("result = %q, want raw null", f.Response.Result)
		}
	}
}

// TestCallNullResultReturnsImmediately is the -race regression for the
// dropped null-result frame: the server answers {"id":1,"result":null} and
// Call must resolve nil at once instead of waiting out the context deadline.
func TestCallNullResultReturnsImmediately(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr)
	go func() { _ = c.Run() }()
	defer c.Close()

	go func() {
		req := <-tr.in
		var r Request
		if err := json.Unmarshal(req, &r); err != nil {
			t.Errorf("unmarshal request: %v", err)
			return
		}
		// Explicit JSON null result, the shape Codex emits for void methods.
		tr.WriteServer(serverLine(t, Response{
			JSONRPC: JSONRPCVersion,
			ID:      r.ID,
			Result:  json.RawMessage("null"),
		}))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	if err := c.Call(ctx, MethodThreadNameSet, ThreadNameSetParams{ThreadID: "th1", Name: "n"}, nil); err != nil {
		t.Fatalf("Call with explicit null result: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Call took %v, expected immediate return (null result was likely dropped)", elapsed)
	}
}

// TestCallNullResultIntoOutput leaves the caller's result target untouched
// when the result is JSON null.
func TestCallNullResultIntoOutput(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr)
	go func() { _ = c.Run() }()
	defer c.Close()

	go func() {
		req := <-tr.in
		var r Request
		_ = json.Unmarshal(req, &r)
		tr.WriteServer(serverLine(t, Response{JSONRPC: JSONRPCVersion, ID: r.ID, Result: json.RawMessage("null")}))
	}()

	var out InitializeResult
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Call(ctx, MethodInitialize, InitializeParams{}, &out); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if out != (InitializeResult{}) {
		t.Fatalf("null result must not populate output: %+v", out)
	}
}

func TestIsApprovalMethod(t *testing.T) {
	for _, m := range []string{RequestCommandApproval, RequestFileApproval, RequestPermissions, RequestUserInput, RequestExecCommandApproval, RequestApplyPatchApproval} {
		if !IsApprovalMethod(m) {
			t.Errorf("%s should be approval", m)
		}
	}
	if IsApprovalMethod(NotifyTurnCompleted) {
		t.Error("notification is not an approval")
	}
}

func TestDecisionsMarshalExplicitShape(t *testing.T) {
	b, _ := json.Marshal(Accept())
	if !bytes.Contains(b, []byte(`"decision":"accept"`)) {
		t.Fatalf("accept = %s", b)
	}
	b, _ = json.Marshal(AcceptWithExecAmendment([]string{"go", "test"}))
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal exec amendment: %v", err)
	}
	decision, ok := m["decision"].(map[string]any)
	if !ok {
		t.Fatalf("exec amendment missing top-level decision object: %s", b)
	}
	outer, ok := decision["acceptWithExecpolicyAmendment"].(map[string]any)
	if !ok {
		t.Fatalf("exec amendment missing acceptWithExecpolicyAmendment under decision: %s", b)
	}
	inner, ok := outer["execpolicy_amendment"].([]any)
	if !ok || len(inner) != 2 || inner[0] != "go" || inner[1] != "test" {
		t.Fatalf("amendment = %s", b)
	}

	b, _ = json.Marshal(AcceptWithNetworkAmendment(NetworkAmendment{Action: "allow", Host: "example.com"}))
	m = nil
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal network amendment: %v", err)
	}
	decision, ok = m["decision"].(map[string]any)
	if !ok {
		t.Fatalf("network amendment missing top-level decision object: %s", b)
	}
	netOuter, ok := decision["applyNetworkPolicyAmendment"].(map[string]any)
	if !ok {
		t.Fatalf("network amendment missing applyNetworkPolicyAmendment under decision: %s", b)
	}
	netInner, ok := netOuter["network_policy_amendment"].(map[string]any)
	if !ok || netInner["action"] != "allow" || netInner["host"] != "example.com" {
		t.Fatalf("network = %s", b)
	}

	// Decline with reason.
	b, _ = json.Marshal(Decline("not allowed"))
	if !bytes.Contains(b, []byte(`"decision":"decline"`)) || !bytes.Contains(b, []byte("not allowed")) {
		t.Fatalf("decline = %s", b)
	}
}

func TestApprovalAmendmentDecisionsWrapUnderDecisionKey(t *testing.T) {
	cases := []struct {
		name     string
		decision ApprovalDecision
		wantKey  string
	}{
		{
			name:     "execpolicy amendment",
			decision: AcceptWithExecAmendment([]string{"git", "status"}),
			wantKey:  "acceptWithExecpolicyAmendment",
		},
		{
			name:     "network policy amendment",
			decision: AcceptWithNetworkAmendment(NetworkAmendment{Action: "allow", Host: "api.example.com"}),
			wantKey:  "applyNetworkPolicyAmendment",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := newScriptedTransport()
			c := NewClient(tr, WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
				return tc.decision, nil
			}))
			runDone := make(chan struct{})
			go func() {
				defer close(runDone)
				_ = c.Run()
			}()
			t.Cleanup(func() {
				_ = c.Close()
				<-runDone
			})

			tr.WriteServer(serverLine(t, map[string]any{
				"jsonrpc": "2.0",
				"id":      21,
				"method":  RequestCommandApproval,
				"params": map[string]any{
					"threadId": "th1",
					"turnId":   "tu1",
					"itemId":   "it1",
					"command":  "git status",
				},
			}))

			select {
			case line := <-tr.in:
				var resp Response
				if err := json.Unmarshal(line, &resp); err != nil {
					t.Fatalf("unmarshal response: %v", err)
				}
				if resp.Error != nil {
					t.Fatalf("unexpected rpc error: %+v", resp.Error)
				}
				var result struct {
					Decision map[string]json.RawMessage `json:"decision"`
				}
				if err := json.Unmarshal(resp.Result, &result); err != nil {
					t.Fatalf("unmarshal result %s: %v", resp.Result, err)
				}
				if len(result.Decision) != 1 || len(result.Decision[tc.wantKey]) == 0 {
					t.Fatalf("result = %s, want decision.%s", resp.Result, tc.wantKey)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("approval amendment response not sent")
			}
		})
	}
}

func TestUserInputAnswer(t *testing.T) {
	a := NewUserInputAnswer(map[string][]string{"q1": {"yes"}})
	b, _ := json.Marshal(a)
	if !bytes.Contains(b, []byte(`"answers":{"q1":{"answers":["yes"]}}`)) {
		t.Fatalf("answer = %s", b)
	}
}

func TestIDStringKeys(t *testing.T) {
	if NumberID(3).String() != "n:3" {
		t.Fatal("number key")
	}
	if StringID("abc").String() != "s:abc" {
		t.Fatal("string key")
	}
	var id ID
	_ = json.Unmarshal([]byte(`{"a":1}`), &id)
	if id.String() != `j:{"a":1}` {
		t.Fatalf("raw id key = %q", id.String())
	}
}

func TestCloseCancelsInFlightApprovalHandlerContext(t *testing.T) {
	tr := newScriptedTransport()
	entered := make(chan struct{})
	done := make(chan error, 1)
	c := NewClient(tr, WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
		close(entered)
		select {
		case <-ctx.Done():
			done <- ctx.Err()
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
			done <- errors.New("approval context was not canceled on client close")
			return nil, errors.New("timeout")
		}
	}))
	go func() { _ = c.Run() }()

	tr.WriteServer(serverLine(t, map[string]any{
		"jsonrpc": "2.0", "id": 11, "method": RequestCommandApproval,
		"params": map[string]any{"threadId": "th1", "command": "ls"},
	}))
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("approval handler not invoked")
	}
	_ = c.Close()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("approval ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("approval handler did not finish")
	}
}

func TestTransportEOFCancelsInFlightApprovalHandlerContext(t *testing.T) {
	tr := newScriptedTransport()
	entered := make(chan struct{})
	done := make(chan error, 1)
	c := NewClient(tr, WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
		close(entered)
		select {
		case <-ctx.Done():
			done <- ctx.Err()
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
			done <- errors.New("approval context was not canceled on transport EOF")
			return nil, errors.New("timeout")
		}
	}))
	go func() { _ = c.Run() }()

	tr.WriteServer(serverLine(t, map[string]any{
		"jsonrpc": "2.0", "id": 12, "method": RequestCommandApproval,
		"params": map[string]any{"threadId": "th1", "command": "ls"},
	}))
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("approval handler not invoked")
	}
	_ = tr.Close()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("approval ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("approval handler did not finish")
	}
}

func TestApprovalHandlerUnmarshalableResultSendsRPCError(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr, WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
		return make(chan int), nil
	}))
	go func() { _ = c.Run() }()
	defer c.Close()

	tr.WriteServer(serverLine(t, map[string]any{
		"jsonrpc": "2.0", "id": "req-bad-json", "method": RequestCommandApproval,
		"params": map[string]any{"threadId": "th1", "command": "ls"},
	}))

	select {
	case line := <-tr.in:
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.ID.String() != "s:req-bad-json" {
			t.Fatalf("id = %s, want s:req-bad-json", resp.ID.String())
		}
		if resp.Error == nil || resp.Error.Code != CodeInternalError {
			t.Fatalf("response error = %+v, want CodeInternalError", resp.Error)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected JSON-RPC error response for unmarshalable approval result")
	}
}

type countingCloseTransport struct {
	*scriptedTransport
	closes   atomic.Int32
	firstErr error
}

func (t *countingCloseTransport) Close() error {
	n := t.closes.Add(1)
	_ = t.scriptedTransport.Close()
	if n == 1 {
		return t.firstErr
	}
	return os.ErrClosed
}

func TestCloseClosesTransportOnceAndReturnsFirstError(t *testing.T) {
	firstErr := errors.New("wait: exit status 1")
	tr := &countingCloseTransport{
		scriptedTransport: newScriptedTransport(),
		firstErr:          firstErr,
	}
	c := NewClient(tr)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = c.Run()
	}()

	err1 := c.Close()
	err2 := c.Close()

	select {
	case <-runDone:
	case <-time.After(time.Second):
		t.Fatal("Run did not exit after Close")
	}

	if got := tr.closes.Load(); got != 1 {
		t.Fatalf("transport Close called %d times, want 1", got)
	}
	if !errors.Is(err1, firstErr) {
		t.Fatalf("first Close() err = %v, want %v", err1, firstErr)
	}
	if !errors.Is(err2, firstErr) {
		t.Fatalf("second Close() err = %v, want %v", err2, firstErr)
	}
}

type failNthWriteTransport struct {
	*scriptedTransport
	writes  atomic.Int32
	failAt  int32
	failErr error
}

func (t *failNthWriteTransport) WriteFrame(line []byte) error {
	if t.writes.Add(1) == t.failAt {
		return t.failErr
	}
	return t.scriptedTransport.WriteFrame(line)
}

func TestNotifyWriteFailureClosesClientAndFailsPendingCalls(t *testing.T) {
	tr := &failNthWriteTransport{
		scriptedTransport: newScriptedTransport(),
		failAt:            2,
		failErr:           io.ErrClosedPipe,
	}
	c := NewClient(tr, WithMaxFrameBytes(256))
	go func() { _ = c.Run() }()
	defer c.Close()

	// Oversized Notify must reject without closing the healthy client.
	if err := c.Notify("big/event", map[string]string{"pad": strings.Repeat("x", 512)}); err == nil || errors.Is(err, ErrClosed) {
		t.Fatalf("oversized Notify err = %v, want non-ErrClosed frame-limit error", err)
	}
	select {
	case <-c.Done():
		t.Fatal("oversized Notify closed a healthy client")
	default:
	}

	// Start a pending Call (write #1), then fail Notify with a broken pipe (write #2).
	callErrCh := make(chan error, 1)
	go func() {
		callErrCh <- c.Call(context.Background(), MethodTurnStart, map[string]any{}, nil)
	}()
	select {
	case <-tr.in:
	case <-time.After(time.Second):
		t.Fatal("Call did not write request frame")
	}

	notifyErr := c.Notify(MethodInitialized, map[string]any{})
	if !errors.Is(notifyErr, ErrClosed) {
		t.Fatalf("Notify broken pipe err = %v, want ErrClosed", notifyErr)
	}

	select {
	case <-c.Done():
	case <-time.After(300 * time.Millisecond):
		t.Fatal("client Done() not closed after Notify transport write failure")
	}

	select {
	case err := <-callErrCh:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("pending Call err = %v, want ErrClosed", err)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("pending Call hung after Notify transport write failure")
	}
}
