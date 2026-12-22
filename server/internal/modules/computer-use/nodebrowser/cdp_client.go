package nodebrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

type cdpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpRPCError) Error() string {
	return fmt.Sprintf("cdp %d: %s", e.Code, e.Message)
}

type cdpReply struct {
	result json.RawMessage
	err    error
}

type cdpEvent struct {
	SessionID string
	Method    string
	Params    json.RawMessage
}

// cdpClient is a pure-Go WebSocket Chrome DevTools Protocol client pinned to a validated loopback ws:// endpoint.
type cdpClient struct {
	conn       *websocket.Conn
	httpClient *httpClientCloser
	readCtx    context.Context
	readCancel context.CancelFunc
	writeMu    sync.Mutex
	nextID     atomic.Int64

	mu        sync.Mutex
	pending   map[int64]chan cdpReply
	subs      map[int64]func(cdpEvent)
	nextSubID int64
	done      chan struct{}
	err       error
	closeOnce sync.Once
}

type httpClientCloser struct {
	closeIdle func()
}

func dialCDP(ctx context.Context, rawWSURL string, expectedPort int) (*cdpClient, error) {
	u, err := validateLoopbackWSURL(rawWSURL, expectedPort)
	if err != nil {
		return nil, err
	}
	hc := newLoopbackHTTPClient(0)
	conn, _, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient: hc,
	})
	if err != nil {
		hc.CloseIdleConnections()
		return nil, fmt.Errorf("dial loopback CDP websocket: %w", err)
	}
	conn.SetReadLimit(cdpWSReadLimit)
	readCtx, readCancel := context.WithCancel(context.Background())
	c := &cdpClient{
		conn:       conn,
		httpClient: &httpClientCloser{closeIdle: hc.CloseIdleConnections},
		readCtx:    readCtx,
		readCancel: readCancel,
		pending:    map[int64]chan cdpReply{},
		subs:       map[int64]func(cdpEvent){},
		done:       make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func cdpConnect(ctx context.Context) (*cdpClient, cdpVersionInfo, error) {
	cfg, configured, err := loadCDPConfig()
	if !configured {
		return nil, cdpVersionInfo{}, errors.New("Linux browser CDP is not configured: set PERSONA_BROWSER_CDP_PORT or PERSONA_BROWSER_CDP_URL to a loopback Chromium endpoint")
	}
	if err != nil {
		return nil, cdpVersionInfo{}, err
	}
	info, err := discoverCDP(ctx, cfg)
	if err != nil {
		if ctx.Err() == nil {
			invalidateCDPCache()
		}
		return nil, cdpVersionInfo{}, fmt.Errorf("reach loopback CDP at %s: %w", cfg.BaseURL, err)
	}
	client, err := dialCDP(ctx, info.WebSocketDebuggerURL, cfg.Port)
	if err != nil {
		if ctx.Err() == nil {
			invalidateCDPCache()
		}
		return nil, cdpVersionInfo{}, err
	}
	return client, info, nil
}

func (c *cdpClient) subscribe(fn func(cdpEvent)) func() {
	c.mu.Lock()
	c.nextSubID++
	id := c.nextSubID
	c.subs[id] = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.subs, id)
		c.mu.Unlock()
	}
}

func (c *cdpClient) readLoop() {
	var readErr error
	for {
		_, data, err := c.conn.Read(c.readCtx)
		if err != nil {
			readErr = err
			break
		}
		var msg struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			Result    json.RawMessage `json:"result"`
			Error     *cdpRPCError    `json:"error"`
			SessionID string          `json:"sessionId"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Method != "" {
			ev := cdpEvent{SessionID: msg.SessionID, Method: msg.Method, Params: msg.Params}
			c.mu.Lock()
			subs := make([]func(cdpEvent), 0, len(c.subs))
			for _, fn := range c.subs {
				subs = append(subs, fn)
			}
			c.mu.Unlock()
			for _, fn := range subs {
				fn(ev)
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[msg.ID]
		delete(c.pending, msg.ID)
		c.mu.Unlock()
		if ch != nil {
			rep := cdpReply{result: msg.Result}
			if msg.Error != nil {
				rep.err = msg.Error
			}
			ch <- rep
		}
	}
	c.mu.Lock()
	if readErr == nil {
		readErr = errors.New("CDP websocket closed")
	}
	c.err = readErr
	for id, ch := range c.pending {
		ch <- cdpReply{err: readErr}
		delete(c.pending, id)
	}
	close(c.done)
	c.mu.Unlock()
}

func (c *cdpClient) call(ctx context.Context, sessionID, method string, params any, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := c.nextID.Add(1)
	req := struct {
		ID        int64  `json:"id"`
		Method    string `json:"method"`
		Params    any    `json:"params,omitempty"`
		SessionID string `json:"sessionId,omitempty"`
	}{
		ID:        id,
		Method:    method,
		Params:    params,
		SessionID: sessionID,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ch := make(chan cdpReply, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		err := c.err
		c.mu.Unlock()
		return err
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()

	// Use an independent short write timeout bound to the connection lifetime (not the caller's cancellable ctx)
	// because coder/websocket terminates the underlying connection if a Write context is canceled mid-call, which
	// would break deferred cleanup RPCs such as Target.closeTarget after a script timeout.
	c.writeMu.Lock()
	wctx, wcancel := context.WithTimeout(c.readCtx, 5*time.Second)
	writeErr := c.conn.Write(wctx, websocket.MessageText, payload)
	wcancel()
	c.writeMu.Unlock()
	if writeErr != nil {
		c.forget(id)
		return writeErr
	}
	select {
	case rep := <-ch:
		if rep.err != nil {
			return rep.err
		}
		if out != nil && len(rep.result) > 0 {
			return json.Unmarshal(rep.result, out)
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	}
}

func (c *cdpClient) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *cdpClient) close() {
	c.closeOnce.Do(func() {
		c.readCancel()
		_ = c.conn.CloseNow()
		<-c.done
		if c.httpClient != nil {
			c.httpClient.closeIdle()
		}
	})
}
