// Package transport reads lifelog pages from the RayNeo Memory Gateway.
package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"time"
	"unicode/utf8"
)

const (
	endpoint       = "https://memory-mcp.rayneo.cn/mcp"
	protocol       = "2025-06-18"
	listTimeout    = 30 * time.Second
	maxResponse    = 8 << 20
	maxHeaderValue = 8 << 10
	maxCursor      = 16 << 10
)

// Page contains private application data. An empty Items slice need not be the last page.
type Page struct {
	Items      []json.RawMessage `json:"items"`
	Window     json.RawMessage   `json:"window"`
	NextCursor *string           `json:"next_cursor"`
}

// Client serializes calls within a single, lazily initialized MCP session.
// Construct with New. Do not copy a Client after first use.
type Client struct {
	rt      http.RoundTripper
	token   string
	gate    chan struct{}
	version string
	session string
	id      uint64
}

func (*Client) String() string   { return "transport.Client" }
func (*Client) GoString() string { return "transport.Client" }

// New keeps the raw bearer token in memory and performs no I/O.
func New(token string) (*Client, error) {
	if !headerValue(token) {
		return nil, failure("invalid_token")
	}
	return &Client{
		token: token,
		gate:  make(chan struct{}, 1),
		rt: &http.Transport{
			Proxy:                  requiredProxy,
			ForceAttemptHTTP2:      true,
			TLSHandshakeTimeout:    10 * time.Second,
			IdleConnTimeout:        60 * time.Second,
			MaxResponseHeaderBytes: 64 << 10,
		},
	}, nil
}

// Match only the proxy shapes injected by the pinned host. Its sandbox
// remains the trust boundary: an environment variable cannot prove ownership.
var darwinProxy = regexp.MustCompile(`^http://ext:[0-9a-f]{48}@127[.]0[.]0[.]1:[1-9][0-9]{0,4}$`)

// HostProxyReady checks the same route before restoring any Inbox projection.
// It performs no I/O. Transport repeats the check on every new connection.
func HostProxyReady() bool {
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return false
	}
	_, err = requiredProxy(req)
	return err == nil
}

func requiredProxy(req *http.Request) (*url.URL, error) {
	p, err := http.ProxyFromEnvironment(req)
	if err == nil && p != nil {
		switch runtime.GOOS {
		case "darwin":
			if darwinProxy.MatchString(p.String()) {
				if _, err := strconv.ParseUint(p.Port(), 10, 16); err == nil {
					return p, nil
				}
			}
		case "linux":
			if p.String() == "http://127.0.0.1:3128" {
				return p, nil
			}
		}
	}
	return nil, failure("proxy_required")
}

// Only visible ASCII is allowed in bearer and MCP session values.
func headerValue(s string) bool {
	if len(s) == 0 || len(s) > maxHeaderValue {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// List reads one page. Pass nil for the first page, then use Page.NextCursor.
// The deadline covers queueing, initialization and the tool call together.
func (c *Client) List(ctx context.Context, limit int, cursor *string) (Page, error) {
	if c == nil || c.gate == nil {
		return Page{}, failure("invalid_client")
	}
	if ctx == nil {
		return Page{}, failure("invalid_context")
	}
	if limit < 1 || limit > 50 {
		return Page{}, failure("invalid_limit")
	}
	args := map[string]any{"type": "lifelog", "limit": limit}
	if cursor != nil && *cursor != "" {
		if !validCursor(*cursor) {
			return Page{}, failure("invalid_cursor")
		}
		args["cursor"] = *cursor
	}

	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-ctx.Done():
		return Page{}, safeIOError(ctx, ctx.Err())
	}
	if c.version == "" {
		if err := c.initialize(ctx); err != nil {
			c.version, c.session = "", ""
			return Page{}, err
		}
	}

	var result struct {
		IsError    bool            `json:"isError"`
		Content    json.RawMessage `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
	}
	params := map[string]any{"name": "list_memory_records", "arguments": args}
	if err := c.post(ctx, "tools/call", params, &result); err != nil {
		// An expired session must not be reused. Leave retry policy to the caller.
		if err == failure("http_404") && c.session != "" {
			c.version, c.session = "", ""
		}
		return Page{}, err
	}
	if result.IsError {
		return Page{}, toolError(result.Content)
	}
	return decodePage(result.Structured)
}

func validCursor(s string) bool { return len(s) <= maxCursor && utf8.ValidString(s) }

func decodePage(raw json.RawMessage) (Page, error) {
	var page Page
	var envelope struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &envelope) != nil || (envelope.Type != "" && envelope.Type != "lifelog") {
		return Page{}, failure("invalid_page")
	}
	if json.Unmarshal(raw, &page) != nil || page.Items == nil {
		return Page{}, failure("invalid_page")
	}
	// Keep the original window intact even if it also supplies the cursor.
	if page.NextCursor == nil && len(page.Window) > 0 && page.Window[0] == '{' {
		var window struct {
			Next *string `json:"next_cursor"`
		}
		if json.Unmarshal(page.Window, &window) != nil {
			return Page{}, failure("invalid_page")
		}
		page.NextCursor = window.Next
	}
	if next := page.NextCursor; next != nil {
		if !validCursor(*next) {
			return Page{}, failure("invalid_page")
		}
		if *next == "" {
			page.NextCursor = nil
		}
	}
	return page, nil
}

func (c *Client) initialize(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion": protocol,
		"capabilities":    struct{}{},
		"clientInfo":      map[string]string{"name": "persona-rayneo", "version": "1.0.0"},
	}
	var init struct {
		Version string `json:"protocolVersion"`
	}
	if err := c.post(ctx, "initialize", params, &init); err != nil {
		return err
	}
	switch init.Version {
	case protocol, "2025-03-26", "2025-11-25":
		c.version = init.Version
	default:
		return failure("unsupported_protocol")
	}
	return c.post(ctx, "notifications/initialized", nil, nil)
}

type request struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

func (c *Client) post(ctx context.Context, method string, params, out any) error {
	if ctx.Err() != nil {
		return safeIOError(ctx, ctx.Err())
	}
	msg := request{JSONRPC: "2.0", Method: method, Params: params}
	if out != nil {
		c.id++
		msg.ID = c.id
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return failure("invalid_request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return failure("invalid_request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.version != "" {
		req.Header.Set("MCP-Protocol-Version", c.version)
	}
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}

	// Exactly one exchange. RoundTrip never follows a Location header.
	resp, err := c.rt.RoundTrip(req)
	if err != nil {
		return safeIOError(ctx, err)
	}
	if err := readReply(ctx, resp, msg.ID, out); err != nil {
		return err
	}
	if method == "initialize" {
		if values := resp.Header.Values("Mcp-Session-Id"); len(values) > 0 {
			if len(values) != 1 || !headerValue(values[0]) {
				return failure("invalid_session")
			}
			c.session = values[0]
		}
	}
	return nil
}

func readReply(ctx context.Context, resp *http.Response, id uint64, out any) error {
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return failure("redirect")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode < 100 || resp.StatusCode > 599 {
			return failure("http_error")
		}
		f := failure("http_" + strconv.Itoa(resp.StatusCode))
		if resp.StatusCode == 429 || resp.StatusCode == 503 {
			return withDelay(f, resp.Header.Get("Retry-After"))
		}
		return f
	}
	if resp.ContentLength > maxResponse {
		return failure("response_too_large")
	}
	if out != nil {
		media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			return failure("unsupported_content_type")
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return safeIOError(ctx, err)
	}
	if len(data) > maxResponse {
		return failure("response_too_large")
	}
	if out == nil && len(bytes.TrimSpace(data)) == 0 {
		return nil
	}

	var reply struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      uint64          `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &reply) != nil || reply.JSONRPC != "2.0" || reply.ID != id {
		return failure("invalid_response")
	}
	if reply.Error != nil {
		if reply.Error.Code == 401 || reply.Error.Code == 403 {
			return failure("tool_unauthorized")
		}
		return failure("rpc_error")
	}
	if out == nil || json.Unmarshal(reply.Result, out) != nil {
		return failure("invalid_response")
	}
	return nil
}
