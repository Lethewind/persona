package appserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

// EventHandler receives decoded server notifications. The callback runs on the
// client's read goroutine; implementations must not block. For long work,
// hand off to a channel or goroutine.
type EventHandler func(method string, params *EventParams)

// ApprovalHandler answers a server request (an approval or user-input prompt).
// It must return an explicit result value (the object placed in the JSON-RPC
// "result") or a non-nil error. Returning an error sends a JSON-RPC error
// response; the handler itself must never default to allow.
type ApprovalHandler func(ctx context.Context, req *ServerRequest, params *ApprovalRequest) (result any, err error)

// Option configures a Client.
type Option func(*Client)

// WithEventHandler sets the notification callback.
func WithEventHandler(h EventHandler) Option {
	return func(c *Client) { c.onEvent = h }
}

// WithApprovalHandler sets the request/approval callback.
func WithApprovalHandler(h ApprovalHandler) Option {
	return func(c *Client) { c.onApproval = h }
}

// WithMaxFrameBytes overrides the inbound frame limit.
func WithMaxFrameBytes(n int) Option {
	return func(c *Client) {
		if n > 0 {
			c.maxFrame = n
			c.maxFrameSet = true
		}
	}
}

// Client is a correlated JSON-RPC client over a line transport. It owns one
// read loop; Call matches responses by id, notifications are dispatched to
// the event handler and server requests to the approval handler.
//
// A Client is safe for concurrent Call use. Close terminates the read loop and
// fails all pending calls with ErrClosed.
type Client struct {
	tr          Transport
	maxFrame    int
	maxFrameSet bool
	onEvent     EventHandler
	onApproval  ApprovalHandler
	ctx         context.Context
	cancel      context.CancelFunc

	nextID atomic.Int64

	writeMu     sync.Mutex
	trCloseOnce sync.Once
	trCloseErr  error

	mu       sync.Mutex
	closed   bool
	closeErr error
	pending  map[string]chan callResult
	wg       sync.WaitGroup
	done     chan struct{}
}

type callResult struct {
	result json.RawMessage
	err    error
}

// NewClient creates a client over tr. The read loop is not started until Run
// or Initialize.
func NewClient(tr Transport, opts ...Option) *Client {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{
		tr:       tr,
		maxFrame: defaultMaxFrameBytes,
		ctx:      ctx,
		cancel:   cancel,
		pending:  make(map[string]chan callResult),
		done:     make(chan struct{}),
	}
	for _, o := range opts {
		o(c)
	}
	// The frame limit is enforced by the transport's line reader, so the
	// option must reach it; otherwise WithMaxFrameBytes is a no-op. Applied
	// before Run starts, so no synchronization is needed.
	if c.maxFrameSet {
		if cfg, ok := tr.(MaxFrameConfigurer); ok {
			cfg.SetMaxFrameBytes(c.maxFrame)
		}
	}
	return c
}

// Run starts the read loop and blocks until the transport ends or Close. It
// returns the read error (io.EOF for a clean close). Frames arriving after
// Close are drained without dispatching callbacks or spawning approval
// handlers.
func (c *Client) Run() error {
	c.wg.Add(1)
	defer c.wg.Done()
	for {
		line, err := c.tr.ReadFrame()
		if err != nil {
			c.close(err)
			return err
		}
		if c.isClosed() {
			continue
		}
		c.dispatch(line)
	}
}

func (c *Client) isClosed() bool {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	return closed
}

// Close closes the transport once, fails pending calls, and returns the
// transport's close error.
func (c *Client) Close() error {
	c.close(ErrClosed)
	return c.closeTransport()
}

func (c *Client) closeTransport() error {
	c.trCloseOnce.Do(func() {
		c.trCloseErr = c.tr.Close()
	})
	return c.trCloseErr
}

// Done is closed when the client has shut down.
func (c *Client) Done() <-chan struct{} { return c.done }

func (c *Client) dispatch(line []byte) {
	frame, err := ParseFrame(line)
	if err != nil {
		// A malformed frame must not kill the stream; the server speaks
		// JSON-RPC and a bad line is exceptional.
		return
	}
	switch {
	case frame.Response != nil:
		c.resolve(frame.Response)
	case frame.Notification != nil:
		c.handleNotification(frame.Notification)
	case frame.ServerRequest != nil:
		c.handleServerRequest(frame.ServerRequest)
	}
}

func (c *Client) resolve(resp *Response) {
	key := resp.ID.String()
	c.mu.Lock()
	ch, ok := c.pending[key]
	if ok {
		delete(c.pending, key)
	}
	c.mu.Unlock()
	if !ok {
		return
	}
	var r callResult
	if resp.Error != nil {
		r.err = resp.Error
	} else {
		r.result = resp.Result
	}
	ch <- r
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func (c *Client) handleNotification(n *Notification) {
	var params EventParams
	if !isJSONNull(n.Params) {
		_ = json.Unmarshal(n.Params, &params)
		params.Raw = n.Params
	}
	if c.onEvent != nil {
		c.onEvent(n.Method, &params)
	}
}

func (c *Client) handleServerRequest(req *ServerRequest) {
	var params ApprovalRequest
	if !isJSONNull(req.Params) {
		_ = json.Unmarshal(req.Params, &params)
		params.Raw = append(json.RawMessage(nil), req.Params...)
	}
	// Answer asynchronously so a slow approval UI does not block the read
	// loop (which would stall response correlation).
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		var (
			result any
			err    error
		)
		if c.onApproval == nil {
			// Fail closed: no handler means no implicit approval.
			err = errors.New("appserver: no approval handler registered")
		} else {
			result, err = c.onApproval(c.ctx, req, &params)
		}
		if err != nil {
			_ = c.sendErrorBounded(req.ID, CodeInternalError, err.Error())
			return
		}
		raw, mErr := json.Marshal(result)
		if mErr != nil {
			_ = c.sendErrorBounded(req.ID, CodeInternalError, fmt.Sprintf("appserver: encode approval result: %v", mErr))
			return
		}
		if isJSONNull(raw) {
			_ = c.sendErrorBounded(req.ID, CodeInternalError, "appserver: approval handler returned empty result")
			return
		}
		if sErr := c.sendRawResult(req.ID, raw); sErr != nil {
			var tooLarge frameTooLargeError
			if errors.As(sErr, &tooLarge) {
				_ = c.sendErrorBounded(req.ID, CodeInternalError, sErr.Error())
			}
		}
	}()
}

// Call sends a request and waits for its response. resultOut, when non-nil, is
// decoded from the successful result.
func (c *Client) Call(ctx context.Context, method string, params any, resultOut any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := NumberID(c.nextID.Add(1))
	rawParams, err := marshalParams(params)
	if err != nil {
		return fmt.Errorf("appserver: encode %s params: %w", method, err)
	}
	req := Request{JSONRPC: JSONRPCVersion, ID: id, Method: method, Params: rawParams}
	line, err := encodeFrame(req)
	if err != nil {
		return err
	}
	if err := c.checkFrameSize(line); err != nil {
		return err
	}
	ch := make(chan callResult, 1)
	key := id.String()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.pending[key] = ch
	c.mu.Unlock()

	if err := c.writeLine(line); err != nil {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
		var tooLarge frameTooLargeError
		if errors.As(err, &tooLarge) {
			return err
		}
		c.close(err)
		return ErrClosed
	}

	select {
	case r := <-ch:
		if r.err != nil {
			return r.err
		}
		if resultOut != nil && !isJSONNull(r.result) {
			if err := json.Unmarshal(r.result, resultOut); err != nil {
				return fmt.Errorf("appserver: decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		if _, still := c.pending[key]; still {
			delete(c.pending, key)
		}
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Notify sends a notification (no id, no response).
func (c *Client) Notify(method string, params any) error {
	rawParams, err := marshalParams(params)
	if err != nil {
		return err
	}
	n := Notification{JSONRPC: JSONRPCVersion, Method: method, Params: rawParams}
	line, err := encodeFrame(n)
	if err != nil {
		return err
	}
	return c.writeLine(line)
}

// sendRawResult writes a pre-marshaled JSON response to a server request id.
func (c *Client) sendRawResult(id ID, raw json.RawMessage) error {
	resp := Response{JSONRPC: JSONRPCVersion, ID: id, Result: raw}
	line, err := encodeFrame(resp)
	if err != nil {
		return err
	}
	return c.writeLine(line)
}

// sendError writes a JSON-RPC error response.
func (c *Client) sendError(id ID, code int, message string) error {
	resp := Response{JSONRPC: JSONRPCVersion, ID: id, Error: &RPCError{Code: code, Message: message}}
	line, err := encodeFrame(resp)
	if err != nil {
		return err
	}
	return c.writeLine(line)
}

// sendErrorBounded writes a JSON-RPC error response, truncating message at a
// valid UTF-8 boundary when the encoded error frame exceeds the frame limit so
// server requests do not hang unanswered. If even the minimum error envelope
// cannot fit within the frame limit, the client is closed so the peer observes
// disconnect rather than waiting indefinitely.
func (c *Client) sendErrorBounded(id ID, code int, message string) error {
	err := c.sendError(id, code, message)
	var tooLarge frameTooLargeError
	if err == nil || !errors.As(err, &tooLarge) {
		return err
	}
	limit := tooLarge.limit
	if c.maxFrame > 0 && (limit <= 0 || c.maxFrame < limit) {
		limit = c.maxFrame
	}
	baseLine, bErr := encodeFrame(Response{JSONRPC: JSONRPCVersion, ID: id, Error: &RPCError{Code: code, Message: ""}})
	if bErr != nil || limit <= 0 || len(baseLine) > limit {
		c.close(err)
		return err
	}
	budget := limit - len(baseLine)
	if budget == 0 {
		return c.writeBoundedErrorLine(baseLine)
	}
	candidate := message
	if len(candidate) > budget {
		candidate = candidate[:budget]
		// Drop only an incomplete multi-byte UTF-8 sequence split at the cut boundary.
		for cut := len(candidate) - 1; cut >= 0 && cut >= len(candidate)-utf8.UTFMax; cut-- {
			if utf8.RuneStart(candidate[cut]) {
				if !utf8.FullRuneInString(candidate[cut:]) {
					candidate = candidate[:cut]
				}
				break
			}
		}
	}
	runes := []rune(strings.ToValidUTF8(candidate, "\uFFFD"))

	fit := func(suffix string) ([]byte, bool) {
		lo, hi := 0, len(runes)
		var best []byte
		for lo <= hi {
			mid := (lo + hi) / 2
			msg := string(runes[:mid]) + suffix
			line, eErr := encodeFrame(Response{JSONRPC: JSONRPCVersion, ID: id, Error: &RPCError{Code: code, Message: msg}})
			if eErr == nil && len(line) <= limit {
				best = line
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		return best, best != nil
	}

	if line, ok := fit("..."); ok {
		return c.writeBoundedErrorLine(line)
	}
	if line, ok := fit(""); ok {
		return c.writeBoundedErrorLine(line)
	}
	return c.writeBoundedErrorLine(baseLine)
}

func (c *Client) writeBoundedErrorLine(line []byte) error {
	err := c.writeLine(line)
	if err != nil {
		var tooLarge frameTooLargeError
		if errors.As(err, &tooLarge) {
			c.close(err)
		}
	}
	return err
}

func (c *Client) checkFrameSize(line []byte) error {
	if c.maxFrame > 0 && len(line) > c.maxFrame {
		return frameTooLargeError{limit: c.maxFrame}
	}
	return nil
}

func (c *Client) writeLine(line []byte) error {
	if err := c.checkFrameSize(line); err != nil {
		return err
	}
	c.writeMu.Lock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		c.writeMu.Unlock()
		return ErrClosed
	}
	err := c.tr.WriteFrame(line)
	c.writeMu.Unlock()
	if err != nil {
		var tooLarge frameTooLargeError
		if errors.As(err, &tooLarge) {
			return err
		}
		c.close(err)
		return ErrClosed
	}
	return nil
}

func (c *Client) close(cause error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if cause == nil {
		cause = ErrClosed
	}
	c.closeErr = cause
	pending := c.pending
	c.pending = make(map[string]chan callResult)
	c.mu.Unlock()

	c.cancel()
	_ = c.closeTransport()
	for _, ch := range pending {
		select {
		case ch <- callResult{err: ErrClosed}:
		default:
		}
	}
	close(c.done)
}

// ErrClosed is returned by calls after the client is closed.
var ErrClosed = errors.New("appserver: client closed")

// Handshake runs initialize and the initialized notification in the canonical
// order. It must be called after Run has started the read loop (or Run may be
// run in a goroutine).
func (c *Client) Handshake(ctx context.Context, info ClientInfo, experimental bool) (*InitializeResult, error) {
	caps := map[string]bool{}
	if experimental {
		caps["experimentalApi"] = true
	}
	var init InitializeResult
	if err := c.Call(ctx, MethodInitialize, InitializeParams{ClientInfo: info, Capabilities: caps}, &init); err != nil {
		return nil, err
	}
	if err := c.Notify(MethodInitialized, map[string]any{}); err != nil {
		return nil, err
	}
	return &init, nil
}

// StartThread creates a thread.
func (c *Client) StartThread(ctx context.Context, params ThreadStartParams) (*ThreadResult, error) {
	var res ThreadResult
	if err := c.Call(ctx, MethodThreadStart, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ResumeThread resumes a thread.
func (c *Client) ResumeThread(ctx context.Context, params ThreadResumeParams) (*ThreadResult, error) {
	var res ThreadResult
	if err := c.Call(ctx, MethodThreadResume, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// StartTurn starts a turn.
func (c *Client) StartTurn(ctx context.Context, params TurnStartParams) (*TurnResult, error) {
	var res TurnResult
	if err := c.Call(ctx, MethodTurnStart, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// InterruptTurn interrupts the active turn.
func (c *Client) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	return c.Call(ctx, MethodTurnInterrupt, TurnInterruptParams{ThreadID: threadID, TurnID: turnID}, nil)
}

// SetThreadName sets a thread's display name.
func (c *Client) SetThreadName(ctx context.Context, threadID, name string) error {
	return c.Call(ctx, MethodThreadNameSet, ThreadNameSetParams{ThreadID: threadID, Name: name}, nil)
}

// UpdateThreadSettings updates model/effort.
func (c *Client) UpdateThreadSettings(ctx context.Context, threadID, model, effort string) error {
	return c.Call(ctx, MethodThreadSettings, ThreadSettingsUpdateParams{ThreadID: threadID, Model: model, Effort: effort}, nil)
}

// QueueInput enqueues input for a busy thread.
func (c *Client) QueueInput(ctx context.Context, params QueueAddParams) (*QueueAddResult, error) {
	var res QueueAddResult
	if err := c.Call(ctx, MethodThreadQueueAdd, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func marshalParams(params any) (json.RawMessage, error) {
	if params == nil {
		return json.RawMessage(`{}`), nil
	}
	if raw, ok := params.(json.RawMessage); ok {
		if len(raw) == 0 {
			return json.RawMessage(`{}`), nil
		}
		return raw, nil
	}
	return json.Marshal(params)
}
