package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/proxyproto"
)

var errReadOnlyDisabled = errors.New("read-only sessions disabled")

// wsUpgrade captures the transport without depending on websocket's private connection fields.
type wsUpgrade struct {
	http.ResponseWriter
	conn net.Conn
}

func (w *wsUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	w.conn = conn
	return conn, rw, err
}

func setHeartbeatKeepAlive(conn net.Conn, hb heartbeatConfig) error {
	if !hb.negotiated {
		return nil // Keep the transport defaults for legacy clients.
	}
	for conn != nil {
		switch c := conn.(type) {
		case interface {
			SetKeepAliveConfig(net.KeepAliveConfig) error
		}:
			return c.SetKeepAliveConfig(net.KeepAliveConfig{Enable: true, Idle: time.Duration(hb.Interval) * time.Second, Interval: time.Duration(hb.PongTimeout) * time.Second, Count: 3})
		case interface{ NetConn() net.Conn }:
			conn = c.NetConn()
		case *proxyproto.Conn:
			conn = c.Conn
		default:
			// An edge slot receives a Unix socket. Its TCP endpoint is owned by the edge.
			return nil
		}
	}
	return nil
}

// During bootstrap the writer consumes two ordered batches: hello/replay, then
// the initial snapshots and any interleaved live events. The live channel
// stays bounded after the constructor publishes the last batch.
type socketBootstrap struct {
	mu      sync.Mutex
	frames  [][]byte
	batches chan [][]byte
	sealed  bool
}

func (s *socketBootstrap) drain(out chan []byte) {
	n := len(out)
	s.frames = slices.Grow(s.frames, n)
	for range n {
		s.frames = append(s.frames, <-out)
	}
}

func (s *socketBootstrap) publish(out chan []byte, last bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drain(out)
	s.batches <- s.frames
	s.frames = nil
	if last {
		s.sealed = true
		close(s.batches)
	}
}

func (c *client) makeBootstrapRoom(frame []byte) bool {
	s := c.bootstrap
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return false
	}
	s.drain(c.out)
	s.frames = append(s.frames, frame)
	return true
}

type heartbeatAck struct {
	Heartbeat heartbeatConfig `json:"heartbeat"`
	Type      string          `json:"type"`
}

// This private queue marker is identified by address. No wire payload can match it.
var heartbeatMarker = [1]byte{}

type wsWriter interface {
	Write(context.Context, websocket.MessageType, []byte) error
	Ping(context.Context) error
}

// writeWS keeps a pending protocol ping from blocking application replies or heartbeat changes.
func (c *client) writeWS(ctx context.Context, conn wsWriter, keepAlive func(heartbeatConfig)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hb := defaultHeartbeat()
	ping := time.NewTicker(time.Duration(hb.Interval) * time.Second)
	defer ping.Stop()
	pong := time.NewTimer(time.Hour)
	pong.Stop()
	defer pong.Stop()
	var pongDeadline <-chan time.Time
	var pingStarted time.Time
	var pingCancel context.CancelFunc // a child of ctx: the deferred cancel above ends an outstanding ping too
	result := make(chan error, 1)
	startPing := func() error {
		if c.hub.rejectDisabledReadOnly(c) {
			return errReadOnlyDisabled
		}
		if pongDeadline != nil {
			return nil // Only one protocol ping may be outstanding.
		}
		pingStarted = time.Now()
		c.recordSocketTraffic("websocket_ping", "started", 0, 0)
		pong.Reset(time.Duration(hb.PongTimeout) * time.Second)
		pongDeadline = pong.C
		pingCtx, stopPing := context.WithCancel(ctx)
		pingCancel = stopPing
		go func() { result <- conn.Ping(pingCtx) }()
		return nil
	}
	finishPing := func(err error) error {
		if pingCancel != nil {
			pingCancel()
			pingCancel = nil
		}
		if err != nil {
			return err
		}
		pong.Stop()
		c.recordSocketTraffic("websocket_pong", "received", 0, time.Since(pingStarted))
		pongDeadline = nil
		return nil
	}
	c.mu.Lock()
	negotiations := c.meta.updates
	c.mu.Unlock()
	var minute <-chan time.Time
	var tick *time.Timer
	if c.meter != nil {
		tick = time.NewTimer(time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)))
		defer tick.Stop()
		minute = tick.C
	}
	out := c.out
	var batches <-chan [][]byte
	if c.bootstrap != nil {
		batches, out = c.bootstrap.batches, nil
	}
	var pending [][]byte
	for {
		// Prioritize cancellation, ping completion, expired pong deadlines, and overdue pings
		// ahead of queued frames in both bootstrap pending batches and c.out.
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case err := <-result:
			if err := finishPing(err); err != nil {
				return err
			}
			continue
		case <-pongDeadline:
			return errDeviceSessionPongTimeout
		default:
		}
		if pongDeadline == nil {
			select {
			case <-ping.C:
				if err := startPing(); err != nil {
					return err
				}
				continue
			default:
			}
		}
		var b []byte
		if len(pending) != 0 {
			b = pending[0]
			pending[0] = nil
			pending = pending[1:]
		} else {
			select {
			case batch, ok := <-batches:
				if !ok {
					batches, out = nil, c.out
				}
				pending = batch
				continue
			case now := <-minute:
				c.rotateSocketTraffic(now, false)
				tick.Reset(time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)))
				continue
			case <-ctx.Done():
				return ctx.Err()
			case b = <-out:
			case <-ping.C:
				if err := startPing(); err != nil {
					return err
				}
				continue
			case err := <-result:
				if err := finishPing(err); err != nil {
					return err
				}
				continue
			case <-pongDeadline:
				return errDeviceSessionPongTimeout
			}
		}
		if len(b) == 1 && &b[0] == &heartbeatMarker[0] {
			hb = <-negotiations
			ping.Reset(time.Duration(hb.Interval) * time.Second)
			if pongDeadline != nil {
				pong.Reset(max(0, time.Duration(hb.PongTimeout)*time.Second-time.Since(pingStarted)))
			}
			keepAlive(hb)
			c.rotateSocketTraffic(time.Now(), false)
			b, _ = json.Marshal(heartbeatAck{Heartbeat: hb, Type: "client_hello_ack"})
		}
		if c.role == roleScoped {
			if b = c.scopedSocketFrame(b); b == nil {
				continue
			}
		} else if c.role == roleExtension {
			if b = c.extSocket.Frame(b); b == nil {
				continue
			}
		} else if c.role == roleReadOnly {
			if c.hub.rejectDisabledReadOnly(c) {
				return errReadOnlyDisabled
			}
			if b = c.readOnlySocketFrame(b); b == nil {
				continue
			}
		}
		if c.dropped.Load() {
			// Drain until the slow-client close goes out without advancing a cursor past the lost frame.
			continue
		}
		b = c.boundedSocketFrame(b)
		c.frameMu.Lock() // rejectClientHello holds it from its error frame through its close
		writeCtx, stopWrite := context.WithTimeout(ctx, 20*time.Second)
		err := conn.Write(writeCtx, websocket.MessageText, b)
		stopWrite()
		c.frameMu.Unlock()
		if err != nil {
			return err
		}
		if c.meter != nil {
			c.meter.written.add(int64(len(b)))
		}
		c.warnOversizedFrame(b)
	}
}

func (h *Hub) rejectDisabledReadOnly(c *client) bool {
	if c.role != roleReadOnly || h == nil {
		return false
	}
	if c.readOnlyRejected.Load() {
		return true
	}
	if h.readOnlyPrincipalAllowed(c.kind) {
		return false
	}
	if !c.readOnlyRejected.CompareAndSwap(false, true) {
		return true
	}
	if c.conn != nil {
		go c.conn.Close(wsCloseReadOnlyExpired, "read-only sessions disabled")
	}
	if c.cancel != nil {
		c.cancel()
	}
	go h.disconnectReadOnlyClients()
	return true
}
