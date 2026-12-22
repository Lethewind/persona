package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Fail at the tool call after a successful handshake, using only synthetic data.
func checkCallError(t *testing.T, resp *http.Response, transportErr error, want string) {
	t.Helper()
	calls := 0
	c := newFake(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch calls {
		case 1:
			return initialized(1, fakeSession), nil
		case 2:
			return response(202, ""), nil
		case 3:
			return resp, transportErr
		default:
			t.Fatal("followed a redirect or retried")
			return nil, nil
		}
	})
	cursor := fakeCursor
	page, err := c.List(context.Background(), 1, &cursor)
	checkFailure(t, err, want)
	if calls != 3 || page.Items != nil || page.Window != nil || page.NextCursor != nil {
		t.Fatal("unexpected call count or data on failure")
	}
}

type brokenBody struct{ closed bool }

func (b *brokenBody) Read([]byte) (int, error) { return 0, errors.New(fakeToken + privateBody) }
func (b *brokenBody) Close() error             { b.closed = true; return nil }

func TestSafeErrors(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308, 400, 401, 403, 429, 500, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			r := response(status, privateBody+fakeToken)
			want := fmt.Sprintf("http_%d", status)
			if status < 400 {
				want = "redirect"
				r.Header.Set("Location", "https://synthetic.invalid/"+fakeToken)
			}
			checkCallError(t, r, nil, want)
		})
	}
	checkCallError(t, nil, errors.New("POST "+endpoint+" Authorization: Bearer "+fakeToken+" list_memory_records "+fakeCursor+" "+fakeSession), "transport_error")
	checkCallError(t, nil, fmt.Errorf("%s: %w", fakeToken, context.DeadlineExceeded), "timeout")
	checkCallError(t, nil, fmt.Errorf("%s: %w", fakeSession, context.Canceled), "canceled")
	checkCallError(t, response(999, privateBody), nil, "http_error")
	b := &brokenBody{}
	r := response(200, "")
	r.Body = b
	checkCallError(t, r, nil, "transport_error")
	if !b.closed {
		t.Fatal("read failure left body open")
	}
}

func TestResponseValidation(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"rpc", `{"jsonrpc":"2.0","id":2,"error":{"code":-32603,"message":"SYNTHETIC_PRIVATE_BODY","data":"SYNTHETIC_BEARER_123"}}`, "rpc_error"},
		{"truncated", `{"jsonrpc":"2.0","id":2,"result":"SYNTHETIC_PRIVATE_BODY"`, "invalid_response"},
		{"trailing", `{"jsonrpc":"2.0","id":2,"result":{"structuredContent":{"items":[]}}} {}`, "invalid_response"},
		{"wrong-id", `{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"items":[]}}}`, "invalid_response"},
		{"wrong-version", `{"jsonrpc":"1.0","id":2,"result":{}}`, "invalid_response"},
		{"no-result", `{"jsonrpc":"2.0","id":2}`, "invalid_response"},
		{"text-only", `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"SYNTHETIC_PRIVATE_BODY"}]}}`, "invalid_page"},
		{"null-items", `{"jsonrpc":"2.0","id":2,"result":{"structuredContent":{"items":null}}}`, "invalid_page"},
		{"bad-cursor", `{"jsonrpc":"2.0","id":2,"result":{"structuredContent":{"items":[],"next_cursor":17}}}`, "invalid_page"},
		{"bad-window-cursor", `{"jsonrpc":"2.0","id":2,"result":{"structuredContent":{"items":[],"window":{"next_cursor":[]}}}}`, "invalid_page"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkCallError(t, response(200, tc.body), nil, tc.want) })
	}
	r := response(200, "data: "+privateBody+"\n\n")
	r.Header.Set("Content-Type", "text/event-stream")
	checkCallError(t, r, nil, "unsupported_content_type")
	cursor := strings.Repeat("x", maxCursor+1)
	checkCallError(t, success(2, `{"structuredContent":{"items":[],"next_cursor":"`+cursor+`"}}`), nil, "invalid_page")
	r = response(200, "")
	r.ContentLength = maxResponse + 1
	checkCallError(t, r, nil, "response_too_large")
	// Unknown length: ensure the reader stops after the single overflow byte.
	src := strings.NewReader(strings.Repeat(" ", maxResponse+100))
	r = response(200, "")
	r.Body = io.NopCloser(src)
	checkCallError(t, r, nil, "response_too_large")
	if src.Len() != 99 {
		t.Fatal("response read was not bounded")
	}
}

func TestToolErrors(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{`{"code":"INVALID_CURSOR","message":"SYNTHETIC_PRIVATE_BODY"}`, "tool_invalid_cursor"},
		{`{"error":{"code":"token_expired","message":"SYNTHETIC_BEARER_123"}}`, "tool_token_expired"},
		{`{"error":"INVALID_TOKEN"}`, "tool_invalid_token"},
		{`{"code":429}`, "tool_rate_limited"},
		{`{"error_code":"INVALID_CURSOR"}`, "tool_invalid_cursor"},
		{`{"code":"INVALID_CURSOR_SYNTHETIC_PRIVATE_BODY"}`, "tool_error"},
		{`{"code":"INVALID_CURSOR: SYNTHETIC_PRIVATE_BODY"}`, "tool_error"},
		{`{"error":`, "tool_error"},
		{strings.Repeat("X", 65), "tool_error"},
		{"[CURSOR_EXPIRED] " + fakeCursor, "tool_cursor_expired"},
		{"error: FORBIDDEN: " + fakeToken, "tool_forbidden"},
		{"code=UNAUTHORIZED " + fakeSession, "tool_unauthorized"},
		{"INVALID_PARAMS： " + privateBody, "tool_invalid_params"},
		{"NOT_FOUND", "tool_not_found"},
		{"INTERNAL_ERROR: " + fakeToken, "tool_internal_error"},
		{`{"code":"SYNTHETIC_BEARER_123"}`, "tool_error"},
		{"unrecognized text, INVALID_CURSOR " + fakeToken, "tool_error"},
		{fakeToken, "tool_error"},
		{"", "tool_error"},
	} {
		quoted, _ := json.Marshal(tc.text)
		// isError takes precedence even when the response includes a usable page.
		result := `{"isError":true,"structuredContent":{"items":[{}]},"content":[{"type":"image","text":"INVALID_CURSOR"},{"type":"text","text":` + string(quoted) + `}]}`
		checkCallError(t, success(2, result), nil, tc.want)
	}
	checkCallError(t, success(2, `{"isError":true}`), nil, "tool_error")
}

func TestInvalidHandshake(t *testing.T) {
	for _, tc := range []struct{ name, version, sid, want string }{
		{"unknown protocol", "unknown", fakeSession, "unsupported_protocol"},
		{"unsafe session", protocol, "bad\r\n" + fakeToken, "invalid_session"},
		{"long session", protocol, strings.Repeat("x", maxHeaderValue+1), "invalid_session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			c := newFake(t, func(*http.Request) (*http.Response, error) {
				n++
				resp := success(1, `{"protocolVersion":"`+tc.version+`"}`)
				resp.Header.Set("Mcp-Session-Id", tc.sid)
				return resp, nil
			})
			_, err := c.List(context.Background(), 1, nil)
			checkFailure(t, err, tc.want)
			if n != 1 || c.version != "" || c.session != "" {
				t.Fatal("bad handshake accepted")
			}
		})
	}
}

func TestCanceledBetweenHandshakeSteps(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newFake(t, func(*http.Request) (*http.Response, error) {
		cancel()
		return initialized(1, fakeSession), nil
	})
	_, err := c.List(ctx, 1, nil)
	checkFailure(t, err, "canceled")
	if c.session != "" || c.version != "" {
		t.Fatal("canceled handshake left session state")
	}
}

func TestConcurrentCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	done := make(chan error, 1)
	c := newFake(t, func(r *http.Request) (*http.Response, error) {
		close(started)
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-release:
			return nil, errors.New(privateBody)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _, err := c.List(ctx, 1, nil); done <- err }()
	<-started
	waiting, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()
	_, err := c.List(waiting, 1, nil)
	checkFailure(t, err, "timeout")
	cancel()
	checkFailure(t, <-done, "canceled")
}

func TestGatewayDenialsAndRetryHints(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"SCOPE_DENIED", "tool_scope_denied"}, {"ITEM_TOO_LARGE", "tool_too_large"}, {"SOURCE_UNAVAILABLE", "tool_unavailable"}, {"INVALID_ARGUMENT", "tool_invalid_params"},
	} {
		checkCallError(t, success(2, `{"isError":true,"content":[{"type":"text","text":"`+tc.code+`"}]}`), nil, tc.want)
	}
	checkCallError(t, response(200, `{"jsonrpc":"2.0","id":2,"error":{"code":401}}`), nil, "tool_unauthorized")
	checkCallError(t, success(2, `{"structuredContent":{"items":[],"type":"task"}}`), nil, "invalid_page")
	r := response(429, "")
	r.Header.Set("Retry-After", "1260")
	e := readReply(t.Context(), r, 1, nil)
	if Code(e) != "http_429" || RetryDelay(e) != 21*time.Minute {
		t.Fatal("missing Retry-After")
	}
	e = toolError(json.RawMessage(`[{"type":"text","text":"{\"code\":\"RATE_LIMITED\",\"retry_after_seconds\":900}"}]`))
	if Code(e) != "tool_rate_limited" || RetryDelay(e) != 15*time.Minute {
		t.Fatal("missing tool delay")
	}
}
