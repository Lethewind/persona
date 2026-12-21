package component

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Run serves the component until ctx ends, the Hub rejects its credentials, or bus.ErrSuperseded in enforce mode.
func (c *Component) Run(ctx context.Context) error {
	if !c.running.CompareAndSwap(false, true) {
		return errors.New("component is already running")
	}
	defer c.running.Store(false)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	c.client.OnRequest = func(requestCtx context.Context, method string, params json.RawMessage) (any, error) {
		if method != extwire.MethodAccept {
			return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: method}
		}
		var p extwire.Accept
		if err := json.Unmarshal(params, &p); err != nil || p.ID == "" {
			return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: "relay ID is required"}
		}
		dialCtx, cancel := context.WithTimeout(requestCtx, 10*time.Second)
		defer cancel()
		query := url.Values{"id": {string(p.ID)}}.Encode()
		ws, err := bus.DialAt(dialCtx, c.client.Hub, c.client.Token, c.client.HTTPClient, devicewire.RelayPath, query)
		if err != nil {
			return nil, err
		}
		go serveRelay(ctx, c.handler, ws)
		return buswire.None{}, nil
	}
	return c.client.Run(ctx)
}

func serveRelay(parent context.Context, handler http.Handler, ws *websocket.Conn) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	srv := &http.Server{
		Handler: handler, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	ws.SetReadLimit(bus.MaxMessage)
	relay := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	server, pipe := net.Pipe()
	listener := &relayListener{addr: server.LocalAddr(), conn: server, done: make(chan struct{})}
	stop := context.AfterFunc(ctx, func() {
		_ = ws.CloseNow()
		_ = pipe.Close()
	})
	defer stop()

	// HTTP cancels a pending read with a deadline when a WebSocket handler hijacks the
	// connection. A pipe confines that deadline to the server side of the relay.
	go func() {
		_ = srv.Serve(listener)
	}()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(pipe, relay); done <- struct{}{} }()
	go func() { _, _ = io.Copy(relay, pipe); done <- struct{}{} }()
	<-done
	cancel()
	_ = pipe.Close()
	_ = relay.Close()
	_ = listener.Close()
	<-done
}

// relayListener hands one stream to net/http and then waits for the stream to close.
type relayListener struct {
	addr net.Addr
	conn net.Conn
	done chan struct{}
	once sync.Once
}

func (l *relayListener) Accept() (net.Conn, error) {
	if l.conn != nil {
		conn := l.conn
		l.conn = nil
		return conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *relayListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *relayListener) Addr() net.Addr { return l.addr }
