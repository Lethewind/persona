package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	fakeToken   = "SYNTHETIC_BEARER_123"
	fakeSession = "SYNTHETIC_SESSION"
	fakeCursor  = "opaque +/=?&<假>"
	privateBody = "SYNTHETIC_PRIVATE_BODY"
)

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return f(r)
}

func newFake(t *testing.T, rt fakeTransport) *Client {
	t.Helper()
	c, err := New(fakeToken)
	if err != nil {
		t.Fatal(err)
	}
	c.rt = rt
	return c
}

func response(status int, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json; charset=utf-8")
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}
}

func success(id int, result string) *http.Response {
	return response(200, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, id, result))
}

func initialized(id int, sid string) *http.Response {
	resp := success(id, `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}`)
	if sid != "" {
		resp.Header.Set("MCP-Session-Id", sid)
	}
	return resp
}

func checkFailure(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want || Code(err) != want || Code(fmt.Errorf("outer: %w", err)) != want || errors.Unwrap(err) != nil {
		t.Fatalf("expected isolated error %s", want)
	}
	for _, secret := range []string{fakeToken, fakeSession, fakeCursor, privateBody, "Authorization", "list_memory_records", endpoint} {
		if strings.Contains(fmt.Sprintf("%v %+v %#v %q", err, err, err, err), secret) {
			t.Fatal("error revealed private information")
		}
	}
}

func TestListPages(t *testing.T) {
	for _, sid := range []string{"", fakeSession} {
		t.Run(fmt.Sprintf("session=%t", sid != ""), func(t *testing.T) {
			n := 0
			const item = `{"n":9007199254740993, "arbitrary":[true]}`
			const window = `{"arbitrary":7, "next_cursor":"opaque +/=?&<假>"}`
			c := newFake(t, func(r *http.Request) (*http.Response, error) {
				n++
				if r.URL.String() != "https://memory-mcp.rayneo.cn/mcp" || r.Method != "POST" ||
					r.Header.Get("Authorization") != "Bearer "+fakeToken ||
					r.Header.Get("Accept") != "application/json, text/event-stream" ||
					r.Header.Get("Content-Type") != "application/json" {
					t.Fatal("unexpected route or headers")
				}
				deadline, ok := r.Context().Deadline()
				if !ok || time.Until(deadline) > 30*time.Second {
					t.Fatal("missing deadline")
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil || strings.Contains(string(raw), fakeToken) || strings.Contains(string(raw), fakeSession) {
					t.Fatal("bad request body")
				}
				var msg struct {
					JSONRPC string
					ID      json.RawMessage
					Method  string
					Params  map[string]any
				}
				if json.Unmarshal(raw, &msg) != nil || msg.JSONRPC != "2.0" {
					t.Fatal("invalid envelope")
				}
				if n == 1 {
					if msg.Method != "initialize" || string(msg.ID) != "1" ||
						msg.Params["protocolVersion"] != "2025-06-18" || msg.Params["clientInfo"] == nil ||
						msg.Params["capabilities"] == nil || r.Header.Get("Mcp-Session-Id") != "" {
						t.Fatal("bad initialize")
					}
					return initialized(1, sid), nil
				}
				if r.Header.Get("MCP-Protocol-Version") != "2025-11-25" ||
					r.Header.Get("Mcp-Session-Id") != sid || (sid == "" && len(r.Header.Values("Mcp-Session-Id")) > 0) {
					t.Fatal("negotiation not respected")
				}
				if n == 2 {
					if msg.Method != "notifications/initialized" || msg.ID != nil {
						t.Fatal("bad notification")
					}
					resp := response(202, "")
					resp.Header.Del("Content-Type")
					return resp, nil
				}
				args := map[string]any{"type": "lifelog", "limit": float64(1)}
				if n == 4 {
					args["limit"] = float64(50)
					args["cursor"] = fakeCursor
				}
				want := map[string]any{"name": "list_memory_records", "arguments": args}
				if msg.Method != "tools/call" || string(msg.ID) != fmt.Sprint(n-1) || !reflect.DeepEqual(msg.Params, want) {
					t.Fatal("bad call or pagination arguments")
				}
				switch n {
				case 3:
					return success(2, `{"structuredContent":{"items":[],"window":`+window+`}}`), nil
				case 4:
					return success(3, `{"structuredContent":{"items":[`+item+`],"window":{},"next_cursor":null}}`), nil
				default:
					t.Fatal("unexpected additional exchange")
					return nil, nil
				}
			})
			first, err := c.List(context.Background(), 1, nil)
			if err != nil || first.Items == nil || len(first.Items) != 0 || string(first.Window) != window ||
				first.NextCursor == nil || *first.NextCursor != fakeCursor {
				t.Fatalf("empty page lost cursor or window: %v", err)
			}
			second, err := c.List(context.Background(), 50, first.NextCursor)
			if err != nil || n != 4 || len(second.Items) != 1 || string(second.Items[0]) != item ||
				string(second.Window) != "{}" || second.NextCursor != nil {
				t.Fatalf("bad final page: %v", err)
			}
			if strings.Contains(fmt.Sprintf("%v %+v %#v", c, c, c), "SYNTHETIC") {
				t.Fatal("client formatting revealed credentials")
			}
		})
	}
}

func TestPageCursor(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"items":[],"next_cursor":"next"}`, "next"},
		{`{"items":[],"window":{"next_cursor":"old"},"next_cursor":"new"}`, "new"},
		{`{"items":[],"next_cursor":""}`, ""},
		{`{"items":[]}`, ""},
	} {
		p, err := decodePage(json.RawMessage(tc.body))
		if err != nil || (tc.want == "") != (p.NextCursor == nil) || (p.NextCursor != nil && *p.NextCursor != tc.want) {
			t.Fatal("wrong cursor")
		}
	}
}

func TestInvalidInputsNeverSent(t *testing.T) {
	for _, s := range []string{"", " ", fakeToken + "\r\nInjected: x", "Bearer " + fakeToken, strings.Repeat("x", maxHeaderValue+1)} {
		c, err := New(s)
		if c != nil {
			t.Fatal("unexpected client")
		}
		checkFailure(t, err, "invalid_token")
	}
	c := newFake(t, func(*http.Request) (*http.Response, error) { t.Fatal("unexpected I/O"); return nil, nil })
	for _, limit := range []int{-1, 0, 51} {
		_, err := c.List(context.Background(), limit, nil)
		checkFailure(t, err, "invalid_limit")
	}
	for _, s := range []string{strings.Repeat("x", maxCursor+1), "\xff"} {
		_, err := c.List(context.Background(), 1, &s)
		checkFailure(t, err, "invalid_cursor")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.List(ctx, 1, nil)
	checkFailure(t, err, "canceled")
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = c.List(ctx, 1, nil)
	checkFailure(t, err, "timeout")
	var zero Client
	_, err = zero.List(context.Background(), 1, nil)
	checkFailure(t, err, "invalid_client")
	if Code(nil) != "" || Code(errors.New(privateBody)) != "unknown" {
		t.Fatal("wrong code for external error")
	}
	if Code(context.Canceled) != "canceled" || Code(context.DeadlineExceeded) != "timeout" {
		t.Fatal("wrong code for context error")
	}
}

func TestSessionReset(t *testing.T) {
	n := 0
	c := newFake(t, func(r *http.Request) (*http.Response, error) {
		n++
		switch n {
		case 1, 3, 6:
			if r.Header.Get("Mcp-Session-Id") != "" {
				t.Fatal("reused expired or unconfirmed session")
			}
			id := map[int]int{1: 1, 3: 2, 6: 4}[n]
			return initialized(id, fakeSession), nil
		case 2:
			return response(403, privateBody), nil
		case 4, 7:
			return response(202, ""), nil
		case 5:
			return response(404, privateBody), nil
		case 8:
			return success(5, `{"structuredContent":{"items":[]}}`), nil
		default:
			t.Fatal("unexpected retry")
			return nil, nil
		}
	})
	for _, want := range []string{"http_403", "http_404", ""} {
		_, err := c.List(context.Background(), 1, nil)
		if Code(err) != want {
			t.Fatalf("expected %s, got %s", want, Code(err))
		}
	}
	if n != 8 {
		t.Fatal("missing exchanges")
	}
}
