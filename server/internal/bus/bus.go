// Package bus carries bidirectional RPC between services and the hub over WebSocket.
package bus

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// Path is where the hub accepts the services' connections.
	Path = "/api/v1/bus"
	// JoinPath exchanges a one-time install code for manager credentials.
	JoinPath = "/api/v1/bus/join"

	// RoleManager identifies a manager token.
	RoleManager = "manager"
	// RoleComponent identifies a peer that declares its own API prefixes and WebSocket events.
	RoleComponent = "component"

	// MaxMessage is the largest RPC line either side takes.
	MaxMessage = 64 << 20
)

// Keepalive and handshake budgets shared by both endpoints.
const (
	PingEvery    = 30 * time.Second
	PingTimeout  = 20 * time.Second
	HelloTimeout = 40 * time.Second
)

// dialTimeout bounds the HTTP upgrade when the caller and HTTP client leave it unbounded.
const dialTimeout = 8 * time.Second

// Error codes of the bus's own refusals (rpc.Error.Code).
const (
	CodeWrongIdentity   = "wrong_identity"            // the handshake names another identity than the token's: the hub hangs up
	CodeStaleConnection = buswire.CodeStaleConnection // no handshake on this connection yet, or a newer one replaced it
	// Only this explicit 401 code signals revocation.
	CodeTokenRevoked = "token_revoked"
	// CodeStoreUnavailable is the code of the hub's 503 when it cannot look tokens up (its database): try again.
	CodeStoreUnavailable = "store_unavailable"
	CodeUnknownMethod    = "unknown_method"
	CodeInvalidParams    = "invalid_params"
)

// Close codes besides the standard ones (1001: the hub is stopping), as on the computer link (internal/link).
const (
	CloseReplaced websocket.StatusCode = 4001 // a newer connection of the same identity took over
	CloseRevoked  websocket.StatusCode = 4002 // the token was revoked or replaced
	CloseRefused  websocket.StatusCode = 4003 // the handshake was wrong or did not come in time
)

// ErrRejected triggers the longest retry backoff.
var ErrRejected = errors.New("the hub rejected the token")

// ErrRevoked wraps ErrRejected when the hub explicitly revokes or replaces the token.
var ErrRevoked = fmt.Errorf("%w: it was revoked or replaced", ErrRejected)

// Conn streams legacy RPC lines as WebSocket text messages and negotiated frames as binary messages.
type Conn struct {
	ws  *websocket.Conn
	ctx context.Context

	rmu   sync.Mutex
	limit int64     // the largest message read: MaxMessage
	msg   io.Reader // the text message being read; nil between messages
	got   int64     // its bytes handed on so far
	tail  [2]byte   // the limit probe and/or newline to hand on before the next message
	ntail uint8
	rerr  error // owed next: the error of a message that failed part-way

	closed atomic.Bool
	wmu    sync.Mutex
	wbuf   []byte // a line written in pieces, until its newline
}

// keptLine is the largest partial-line buffer Write keeps once its line went out; a larger one is let go.
const keptLine = 64 << 10

// NewConn wraps ws; ctx bounds every read and write (canceling it closes the connection without a close frame).
func NewConn(ctx context.Context, ws *websocket.Conn) *Conn { return newConn(ctx, ws, MaxMessage) }

func newConn(ctx context.Context, ws *websocket.Conn, limit int64) *Conn {
	ws.SetReadLimit(limit)
	return &Conn{ws: ws, ctx: ctx, limit: limit}
}

// Read skips binary messages and poisons a partially delivered, failed line with NUL.
func (c *Conn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.rmu.Lock()
	defer c.rmu.Unlock()
	for {
		if c.ntail != 0 {
			n := copy(p, c.tail[:c.ntail])
			c.ntail -= uint8(n)
			c.tail[0] = c.tail[1]
			return n, nil
		}
		if err := c.rerr; err != nil {
			c.rerr = nil
			return 0, readError(err)
		}
		if c.msg == nil {
			typ, r, err := c.ws.Reader(c.ctx)
			if err != nil {
				return 0, readError(err)
			}
			if typ != websocket.MessageText {
				if _, err := io.Copy(io.Discard, r); err != nil {
					return 0, readError(err)
				}
				continue
			}
			c.msg, c.got = r, 0
		}
		// Never past the limit before atLimit has seen what follows it.
		n, err := c.msg.Read(p[:min(int64(len(p)), c.limit-c.got)])
		c.got += int64(n)
		if err == nil && c.got == c.limit {
			err = c.atLimit()
		}
		if err == io.EOF { // the message is complete: its newline
			c.msg = nil
			if c.ntail != 0 || n == len(p) {
				c.tail[c.ntail] = '\n'
				c.ntail++
			} else {
				p[n] = '\n'
				n++
			}
		} else if err != nil {
			c.msg, c.ntail = nil, 0
			if c.got > int64(n) { // its start was handed on
				p[0], c.rerr = 0, err
				return 1, nil
			}
			return 0, readError(err)
		}
		if n > 0 {
			return n, nil
		}
	}
}

// atLimit probes the WebSocket reader so its own limit and close code take precedence.
func (c *Conn) atLimit() error {
	for {
		n, err := c.msg.Read(c.tail[:1])
		if n == 0 && err == nil {
			continue
		}
		if n == 1 {
			c.ntail = 1
			if err == nil { // past the limit: the library fails the next read
				if _, err = c.msg.Read(c.tail[1:]); err == nil || err == io.EOF {
					err = fmt.Errorf("bus: a message over %d bytes", c.limit)
				}
			}
		}
		return err
	}
}

// readError is a read's error as the reader takes it: a normal closure is the end of the input.
func readError(err error) error {
	if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
		return io.EOF
	}
	return err
}

// Write sends nonblank lines and buffers only an unfinished line.
func (c *Conn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	written := 0
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if c.closed.Load() {
				return written, net.ErrClosed
			}
			if err := c.ctx.Err(); err != nil {
				c.wbuf = nil
				return written, err
			}
			if err := c.checkLimit(len(p)); err != nil {
				c.dropLine()
				return written, err
			}
			c.wbuf = append(c.wbuf, p...)
			return written + len(p), nil
		}
		err := c.writeLine(p[:i])
		c.dropLine()
		if err != nil {
			return written, err
		}
		written += i + 1
		p = p[i+1:]
	}
	return written, nil
}

func (c *Conn) writeLine(line []byte) error {
	if len(bytes.TrimSpace(c.wbuf)) == 0 && len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	if err := c.checkLimit(len(line)); err != nil {
		return err
	}
	if len(c.wbuf) == 0 {
		return c.ws.Write(c.ctx, websocket.MessageText, line)
	}
	// Pool bounded joins so a split bulk line compresses as a single frame.
	n := len(c.wbuf) + len(line)
	if n > keptLine && n <= 4<<20 && n > cap(c.wbuf) {
		joined := lineBuffers.Get().(*bytes.Buffer)
		joined.Reset()
		joined.Grow(n)
		joined.Write(c.wbuf)
		joined.Write(line)
		err := c.sendLine(joined.Bytes())
		if joined.Cap() <= 4<<20 {
			lineBuffers.Put(joined)
		}
		return err
	}
	c.wbuf = append(c.wbuf, line...)
	return c.sendLine(c.wbuf)
}

var lineBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func (c *Conn) sendLine(line []byte) error {
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	return c.ws.Write(c.ctx, websocket.MessageText, line)
}

func (c *Conn) checkLimit(extra int) error {
	if n := int64(len(c.wbuf)) + int64(extra); c.limit > 0 && n > c.limit {
		return fmt.Errorf("bus: outgoing message is %d bytes (limit %d): %w", n, c.limit, rpc.ErrMessageTooLarge)
	}
	return nil
}

// dropLine empties wbuf, and lets a large one go.
func (c *Conn) dropLine() {
	if cap(c.wbuf) > keptLine {
		c.wbuf = nil
		return
	}
	c.wbuf = c.wbuf[:0]
}

// Close ends the connection with a normal closure (the other side reads io.EOF).
func (c *Conn) Close() error {
	c.closed.Store(true)
	err := c.ws.Close(websocket.StatusNormalClosure, "")
	c.wmu.Lock()
	c.wbuf = nil
	c.wmu.Unlock()
	return err
}

// Keepalive tolerates one missed pong while a concurrent reader processes control frames.
func Keepalive(ctx context.Context, ws *websocket.Conn, every, timeout time.Duration) error {
	return KeepaliveWithRTT(ctx, ws, every, timeout, nil)
}

// KeepaliveWithRTT runs Keepalive and reports the round trip of each successful ping. onPong must return promptly.
func KeepaliveWithRTT(ctx context.Context, ws *websocket.Conn, every, timeout time.Duration, onPong func(time.Duration)) error {
	return keepalive(ctx, ws.Ping, every, timeout, onPong)
}

func keepalive(ctx context.Context, ping func(context.Context) error, every, timeout time.Duration, onPong func(time.Duration)) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		// Confirm a timeout right away so detecting a dead link costs only one additional pong window.
		for attempt := range 2 {
			if err := ctx.Err(); err != nil {
				return err
			}
			pctx, cancel := context.WithTimeout(ctx, timeout)
			start := time.Now()
			err := ping(pctx)
			cancel()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == nil {
				if onPong != nil {
					onPong(time.Since(start))
				}
				break
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if attempt == 1 {
				return fmt.Errorf("no pong within %s: %w", timeout, err)
			}
		}
	}
}

// Dial connects to the hub bus using the supplied token and optional pinned client.
func Dial(ctx context.Context, hub, token string, client *http.Client) (*websocket.Conn, error) {
	return upgrade(ctx, hub, token, client, Path, "", websocket.CompressionContextTakeover, false)
}

// DialAt opens another authenticated endpoint and preserves the hub’s refusal reason.
func DialAt(ctx context.Context, hub, token string, client *http.Client, path, query string) (*websocket.Conn, error) {
	return upgrade(ctx, hub, token, client, path, query, websocket.CompressionDisabled, true)
}

func upgrade(ctx context.Context, hub, token string, client *http.Client, path, query string, mode websocket.CompressionMode, relay bool) (*websocket.Conn, error) {
	return upgradeWithInstance(ctx, hub, token, client, path, query, mode, relay, "")
}

func upgradeWithInstance(ctx context.Context, hub, token string, client *http.Client, path, query string, mode websocket.CompressionMode, relay bool, instanceTag string) (*websocket.Conn, error) {
	target, err := hubURL(hub, path)
	if err != nil {
		return nil, err
	}
	if relay {
		target.RawQuery = query
	}
	var cancel context.CancelFunc
	if _, bounded := ctx.Deadline(); !bounded && (client == nil || client.Timeout <= 0) {
		ctx, cancel = context.WithTimeout(ctx, dialTimeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	hc := *cmp.Or(client, http.DefaultClient)
	transport := &frameTransport{RoundTripper: cmp.Or(hc.Transport, http.DefaultTransport)}
	hc.Transport = transport
	hdr := http.Header{"Authorization": {"Bearer " + token}}
	if tag := SanitizeInstanceTag(instanceTag); tag != "" {
		hdr.Set(HeaderBusInstance, tag)
	}
	ws, resp, err := websocket.Dial(ctx, target.String(), &websocket.DialOptions{
		HTTPClient:      &hc,
		HTTPHeader:      hdr,
		CompressionMode: mode,
	})
	if err == nil || resp == nil {
		return ws, err
	}
	if resp.Body == nil {
		resp.Body = http.NoBody
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		if transport.revoked {
			return nil, ErrRevoked
		}
		return nil, ErrRejected
	}
	if relay && resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if why := apierr.Reason(b); why != "" {
			return nil, errors.New(why)
		}
	}
	return nil, err
}

// Endpoint is the bus's URL on the hub at base URL hub.
func Endpoint(hub string) (string, error) {
	base, err := hubURL(hub, Path)
	if err != nil {
		return "", err
	}
	return base.String(), nil
}

func hubURL(hub, path string) (*url.URL, error) {
	base, err := url.Parse(strings.TrimRight(hub, "/") + "/")
	if err != nil || base.Host == "" {
		return nil, fmt.Errorf("bad hub url %q", hub)
	}
	switch base.Scheme {
	case "http", "https", "ws", "wss":
	default:
		return nil, fmt.Errorf("bad hub url %q: want http(s)://", hub)
	}
	return base.JoinPath(strings.TrimPrefix(path, "/")), nil
}

// Pool masked writes below the codec and flush at FIN frame boundaries.
var frameBuffers = sync.Pool{New: func() any { return bufio.NewWriterSize(nil, 64<<10) }}

type frameTransport struct {
	http.RoundTripper
	revoked bool // result from the original HTTP response, before websocket.Dial truncates it
}

func (t *frameTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(r)
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.StatusCode == http.StatusUnauthorized && resp.Body != nil {
		t.revoked = revokedResponse(r.Context(), resp.Body, resp.ContentLength)
		resp.Body = http.NoBody
	}
	if _, standard := t.RoundTripper.(*http.Transport); standard && resp.StatusCode == http.StatusSwitchingProtocols {
		body, ok := resp.Body.(io.ReadWriteCloser)
		_, exposesAddr := resp.Body.(net.Conn)
		if ok && !exposesAddr { // preserve the addresses websocket.NetConn exposes on custom transports
			resp.Body = &frameWriter{ReadWriteCloser: body}
		}
	}
	return resp, err
}

// A complete refusal fits in the diagnostic prefix. Only JSON whitespace may follow it.
func revokedResponse(ctx context.Context, body io.ReadCloser, length int64) bool {
	budget, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	stopClose := context.AfterFunc(budget, func() { _ = body.Close() })
	result := make(chan bool, 1)
	go func() {
		revoked := readRevocation(body, length)
		if stopClose() {
			_ = body.Close()
		}
		result <- revoked
	}()
	select {
	case revoked := <-result:
		return revoked && budget.Err() == nil
	case <-budget.Done():
		// Returning ends the dial context even for a body whose Close cannot interrupt Read.
		return false
	}
}

func readRevocation(body io.Reader, length int64) bool {
	const limit = 1024
	prefix, err := io.ReadAll(io.LimitReader(body, limit))
	var refusal struct {
		Code *string `json:"code"`
	}
	if err != nil || json.Unmarshal(prefix, &refusal) != nil || refusal.Code == nil || *refusal.Code != CodeTokenRevoked {
		return false
	}
	n := int64(len(prefix))
	if n == limit {
		for {
			k, err := body.Read(prefix)
			n += int64(k)
			if len(bytes.Trim(prefix[:k], " \t\r\n")) != 0 || err != nil && err != io.EOF {
				return false
			}
			if err == io.EOF {
				break
			}
		}
	}
	return length <= 0 || length == n
}

type frameWriter struct {
	io.ReadWriteCloser
	reader     *bufio.Reader
	smallReads int
	buffer     *bufio.Writer
	left       int64 // wire bytes remaining in this frame; negative means pass all writes through
}

// Read ahead only after eight consecutive full 4 KiB codec refills.
func (w *frameWriter) Read(p []byte) (int, error) {
	if w.reader != nil {
		return w.reader.Read(p)
	}
	n, err := w.ReadWriteCloser.Read(p)
	if n == 4096 && n == len(p) && err == nil {
		w.smallReads++
		if w.smallReads == 8 {
			w.reader = bufio.NewReaderSize(w.ReadWriteCloser, 32<<10)
		}
	} else {
		w.smallReads = 0
	}
	return n, err
}

// Only FIN frames can buffer across writes without stalling a streaming reader.
func (w *frameWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		if w.left == 0 {
			w.left = maskedFrameSize(p)
			if w.left > int64(len(p)) && p[0]&0x80 != 0 {
				w.buffer = frameBuffers.Get().(*bufio.Writer)
				w.buffer.Reset(w.ReadWriteCloser)
			}
		}
		if w.left < 0 { // split header or unfamiliar layout: preserve the original writes
			n, err := w.ReadWriteCloser.Write(p)
			return written + n, err
		}
		piece := p[:min(int64(len(p)), w.left)]
		var out io.Writer = w.ReadWriteCloser
		if w.buffer != nil {
			out = w.buffer
		}
		n, err := out.Write(piece)
		w.left -= int64(n)
		written += n
		if n != len(piece) && err == nil {
			err = io.ErrShortWrite
		}
		if w.buffer != nil && (w.left == 0 || err != nil) {
			if err == nil {
				err = w.buffer.Flush()
			}
			w.buffer.Reset(nil)
			frameBuffers.Put(w.buffer)
			w.buffer = nil
		}
		if err != nil {
			w.left = -1
			return written, err
		}
		p = p[n:]
	}
	return written, nil
}

// maskedFrameSize reads a complete outgoing header, including its mask key.
func maskedFrameSize(p []byte) int64 {
	if len(p) < 2 || p[1]&0x80 == 0 {
		return -1
	}
	switch n := p[1] & 0x7f; n {
	case 126:
		if len(p) >= 8 {
			return 8 + int64(binary.BigEndian.Uint16(p[2:]))
		}
	case 127:
		if len(p) >= 14 {
			if n := binary.BigEndian.Uint64(p[2:]); n <= math.MaxInt64-14 {
				return 14 + int64(n)
			}
		}
	default:
		if len(p) >= 6 {
			return 6 + int64(n)
		}
	}
	return -1
}

// BodyChunk is the largest binary message of a body stream.
const BodyChunk = 256 << 10

// WriteBody sends binary chunks and closes normally after the last byte.
func WriteBody(ctx context.Context, c *websocket.Conn, body []byte) error {
	ctx = c.CloseRead(ctx)
	for off := 0; off < len(body); off += BodyChunk {
		if err := c.Write(ctx, websocket.MessageBinary, body[off:min(off+BodyChunk, len(body))]); err != nil {
			_ = c.CloseNow()
			return err
		}
	}
	return c.Close(websocket.StatusNormalClosure, "")
}

// ReadBody requires exactly size bytes in bounded binary messages followed by a normal close.
func ReadBody(ctx context.Context, c *websocket.Conn, size int64) ([]byte, error) {
	defer c.CloseNow()
	if size < 0 || size > MaxMessage {
		return nil, fmt.Errorf("body stream: size %d out of range", size)
	}
	c.SetReadLimit(BodyChunk)
	body := make([]byte, size)
	n := 0
	var one [1]byte
	for {
		typ, r, err := c.Reader(ctx)
		if err != nil {
			if n == len(body) && websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return body, nil
			}
			return nil, fmt.Errorf("body stream: ended after %d of %d bytes: %w", n, len(body), err)
		}
		if typ != websocket.MessageBinary {
			return nil, errors.New("body stream: a text message")
		}
		k, err := readBodyChunk(r, body[n:], one[:])
		n += k
		if err != nil {
			return nil, fmt.Errorf("body stream: after %d of %d bytes: %w", n, len(body), err)
		}
		if n > len(body) {
			return nil, fmt.Errorf("body stream: more than %d bytes", len(body))
		}
	}
}

// Read the message EOF explicitly to preserve errors accompanying the final expected byte.
func readBodyChunk(r io.Reader, dst, probe []byte) (int, error) {
	n := 0
	for {
		p := dst[n:]
		if len(p) == 0 {
			p = probe
		}
		k, err := r.Read(p)
		n += k
		if n > BodyChunk && (err == nil || err == io.EOF) {
			// The codec allows one probe byte, then sends close 1009 on its next read.
			if _, err = r.Read(probe); err == nil || err == io.EOF {
				err = websocket.ErrMessageTooBig
			}
		}
		if err == io.EOF || n > len(dst) && err == nil {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}
