package nodekit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// cuaMCPIdleTimeout reaps an idle resident `cua-driver mcp` child so it does not linger forever.
	cuaMCPIdleTimeout = 5 * time.Minute
	// cuaMCPHandshakeTimeout bounds the MCP initialize handshake with a freshly started child.
	cuaMCPHandshakeTimeout = 10 * time.Second
	// cuaMCPExitWait bounds graceful shutdown waiting on stdin EOF before killing the child.
	cuaMCPExitWait = 500 * time.Millisecond
)

var (
	// errCuaMCPUnsupported signals that this cua-driver binary does not implement the stdio `mcp` subcommand;
	// callers seamlessly fall back to one-shot `cua-driver call --screenshot-out-file`.
	errCuaMCPUnsupported = errors.New("cua-driver mcp unsupported")
	// errCuaMCPEnded signals that a running `cua-driver mcp` child exited or broke its stdio pipe.
	errCuaMCPEnded = errors.New("cua-driver mcp process ended")
	// errCuaBadMCPFrame signals non-JSON/non-MCP output on stdout during MCP framing.
	errCuaBadMCPFrame = errors.New("bad cua-driver MCP frame")
)

// cuaBinSig identifies a cua-driver binary on disk so replacing or upgrading the binary automatically clears cached
// unsupported flags and recycles any resident child started from the previous executable.
type cuaBinSig struct {
	size    int64
	modUnix int64
}

func statCuaBin(bin string) cuaBinSig {
	if st, err := os.Stat(bin); err == nil {
		return cuaBinSig{size: st.Size(), modUnix: st.ModTime().UnixNano()}
	}
	return cuaBinSig{}
}

// cuaMCPPool manages resident `cua-driver mcp` stdio clients keyed by executable path, with automatic fallback for
// older binaries or test mocks that do not implement `mcp`.
type cuaMCPPool struct {
	mu               sync.Mutex
	clients          map[string]*cuaMCPClient
	unsupported      map[string]cuaBinSig
	idleTimeout      time.Duration
	handshakeTimeout time.Duration
	startCmd         func(bin string) *exec.Cmd
}

func newCuaMCPPool(idleTimeout, handshakeTimeout time.Duration) *cuaMCPPool {
	if idleTimeout <= 0 {
		idleTimeout = cuaMCPIdleTimeout
	}
	if handshakeTimeout <= 0 {
		handshakeTimeout = cuaMCPHandshakeTimeout
	}
	return &cuaMCPPool{
		clients:          map[string]*cuaMCPClient{},
		unsupported:      map[string]cuaBinSig{},
		idleTimeout:      idleTimeout,
		handshakeTimeout: handshakeTimeout,
		startCmd: func(bin string) *exec.Cmd {
			return exec.Command(bin, "mcp")
		},
	}
}

// defaultCuaMCPPool is the node-wide resident MCP client pool for Cua Driver.
var defaultCuaMCPPool = newCuaMCPPool(cuaMCPIdleTimeout, cuaMCPHandshakeTimeout)

// defaultComputerFrames tracks per-session/window screenshot tile signatures for diff & ROI cropping.
var defaultComputerFrames = newDefaultFrameTracker()

// call invokes one Cua Driver tool via the resident MCP process for bin, returning the parsed ComputerResult and raw
// decoded screenshot bytes (if any) without touching disk. Returns errCuaMCPUnsupported when bin does not support MCP.
func (p *cuaMCPPool) call(ctx context.Context, bin, tool string, input json.RawMessage) (*proto.ComputerResult, []byte, error) {
	sig := statCuaBin(bin)
	p.mu.Lock()
	if prevSig, ok := p.unsupported[bin]; ok && prevSig == sig {
		p.mu.Unlock()
		return nil, nil, errCuaMCPUnsupported
	}
	client := p.clients[bin]
	var stale *cuaMCPClient
	if client != nil && client.sig != sig {
		stale = client
		client = nil
		delete(p.clients, bin)
	}
	if client == nil {
		client = newCuaMCPClient(bin, sig, p.idleTimeout, p.handshakeTimeout, p.startCmd)
		p.clients[bin] = client
	}
	p.mu.Unlock()

	if stale != nil {
		stale.close()
	}

	res, rawImg, err := client.call(ctx, tool, input)
	if errors.Is(err, errCuaMCPUnsupported) {
		p.mu.Lock()
		if p.clients[bin] == client {
			p.unsupported[bin] = sig
			delete(p.clients, bin)
		}
		p.mu.Unlock()
		client.close()
		return nil, nil, errCuaMCPUnsupported
	}
	return res, rawImg, err
}

// invalidate closes and evicts any resident MCP client for bin (for example after restarting the Cua Driver daemon).
func (p *cuaMCPPool) invalidate(bin string) {
	p.mu.Lock()
	client := p.clients[bin]
	delete(p.clients, bin)
	p.mu.Unlock()
	if client != nil {
		client.close()
	}
}

// closeAll gracefully terminates every resident MCP client in the pool.
func (p *cuaMCPPool) closeAll() {
	p.mu.Lock()
	clients := make([]*cuaMCPClient, 0, len(p.clients))
	for bin, c := range p.clients {
		clients = append(clients, c)
		delete(p.clients, bin)
	}
	p.mu.Unlock()
	for _, c := range clients {
		c.close()
	}
}

// reset closes all clients and clears cached unsupported markers (used by tests).
func (p *cuaMCPPool) reset() {
	p.mu.Lock()
	clients := make([]*cuaMCPClient, 0, len(p.clients))
	for bin, c := range p.clients {
		clients = append(clients, c)
		delete(p.clients, bin)
	}
	clear(p.unsupported)
	p.mu.Unlock()
	for _, c := range clients {
		c.close()
	}
}

// cuaMCPClient owns one resident `cua-driver mcp` child process with multiplexed JSON-RPC IDs, crash recovery,
// idle timeout reaping, and graceful shutdown.
type cuaMCPClient struct {
	bin              string
	sig              cuaBinSig
	idleTimeout      time.Duration
	handshakeTimeout time.Duration
	startCmd         func(bin string) *exec.Cmd

	ensureMu sync.Mutex // serializes process start/restart so concurrent callers never double-spawn
	wmu      sync.Mutex // serializes writes to stdin

	mu        sync.Mutex
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	wait      chan struct{}
	pending   map[int64]chan mcpMessage
	next      int64
	failed    error
	everReady bool
	closed    bool
	inFlight  int
	lastUsed  time.Time
	idleTimer *time.Timer
}

func newCuaMCPClient(bin string, sig cuaBinSig, idleTimeout, handshakeTimeout time.Duration, startCmd func(string) *exec.Cmd) *cuaMCPClient {
	return &cuaMCPClient{
		bin:              bin,
		sig:              sig,
		idleTimeout:      idleTimeout,
		handshakeTimeout: handshakeTimeout,
		startCmd:         startCmd,
		pending:          map[int64]chan mcpMessage{},
		wait:             closedChan(),
	}
}

func closedChan() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// cuaReadOnlyTools may be safely replayed once after a mid-flight resident MCP process crash.
var cuaReadOnlyTools = map[string]bool{
	"get_desktop_state":      true,
	"get_accessibility_tree": true,
	"get_window_state":       true,
	"list_apps":              true,
	"list_windows":           true,
}

func (c *cuaMCPClient) acquire() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errCuaMCPEnded
	}
	c.inFlight++
	if c.idleTimer != nil {
		c.idleTimer.Stop()
	}
	return nil
}

func (c *cuaMCPClient) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFlight > 0 {
		c.inFlight--
	}
	c.lastUsed = time.Now()
	if c.inFlight == 0 && c.cmd != nil && !c.closed && c.idleTimeout > 0 {
		if c.idleTimer != nil {
			c.idleTimer.Stop()
		}
		c.idleTimer = time.AfterFunc(c.idleTimeout, c.reapIfIdle)
	}
}

func (c *cuaMCPClient) reapIfIdle() {
	c.mu.Lock()
	if c.closed || c.inFlight > 0 || c.cmd == nil || time.Since(c.lastUsed) < c.idleTimeout {
		c.mu.Unlock()
		return
	}
	cmd, stdin, wait := c.cmd, c.stdin, c.wait
	c.cmd, c.stdin, c.failed = nil, nil, nil
	c.idleTimer = nil
	c.mu.Unlock()
	stopCuaProcess(cmd, stdin, wait)
}

func (c *cuaMCPClient) call(ctx context.Context, tool string, input json.RawMessage) (*proto.ComputerResult, []byte, error) {
	if err := c.acquire(); err != nil {
		return nil, nil, err
	}
	defer c.release()

	cctx, cancel := context.WithTimeout(ctx, computerCallTimeout)
	defer cancel()

	res, rawImg, err := c.callOnce(cctx, tool, input)
	if err != nil && errors.Is(err, errCuaMCPEnded) && cctx.Err() == nil {
		// A disconnect does not prove that a write had no effect.
		if cuaReadOnlyTools[tool] {
			res, rawImg, err = c.callOnce(cctx, tool, input)
		}
	}
	return res, rawImg, err
}

func (c *cuaMCPClient) callOnce(ctx context.Context, tool string, input json.RawMessage) (res *proto.ComputerResult, rawImg []byte, err error) {
	if err := c.ensure(ctx); err != nil {
		return nil, nil, err
	}
	c.mu.Lock()
	cmd, wait := c.cmd, c.wait
	if c.closed || c.stdin == nil || c.failed != nil {
		c.mu.Unlock()
		return nil, nil, errCuaMCPEnded
	}
	c.next++
	id := c.next
	ch := make(chan mcpMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	argsRaw := bytes.TrimSpace(input)
	if len(argsRaw) == 0 {
		argsRaw = json.RawMessage("{}")
	}
	params, err := json.Marshal(struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{
		Name:      tool,
		Arguments: argsRaw,
	})
	if err != nil {
		return nil, nil, err
	}

	if err := c.write(ctx, cmd, mcpMessage{JSONRPC: "2.0", ID: &id, Method: "tools/call", Params: params}); err != nil {
		return nil, nil, c.writeFailed(cmd, err)
	}

	select {
	case msg := <-ch:
		if msg.Error != nil {
			return nil, nil, fmt.Errorf("cua-driver %s: %s", tool, FirstLine(msg.Error.Message))
		}
		res, rawImg, err := cuaMCPToolResult(tool, msg.Result)
		return res, rawImg, err
	case <-wait:
		return nil, nil, errCuaMCPEnded
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, nil, fmt.Errorf("cua-driver %s: timed out after %s", tool, computerCallTimeout.String())
		}
		return nil, nil, fmt.Errorf("cua-driver %s: %s", tool, FirstLine(ctx.Err().Error()))
	}
}

func (c *cuaMCPClient) ensure(ctx context.Context) error {
	// Serialize even the fast path until initialize has completed.
	c.ensureMu.Lock()
	defer c.ensureMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errCuaMCPEnded
	}
	if c.stdin != nil && c.failed == nil {
		c.mu.Unlock()
		return nil
	}
	prevCmd, prevStdin, prevWait := c.cmd, c.stdin, c.wait
	c.cmd, c.stdin, c.failed = nil, nil, nil
	c.pending = map[int64]chan mcpMessage{}
	everReady := c.everReady
	c.mu.Unlock()

	if prevCmd != nil || prevStdin != nil {
		stopCuaProcess(prevCmd, prevStdin, prevWait)
	}

	cmd := c.startCmd(c.bin)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		if !everReady {
			return errCuaMCPUnsupported
		}
		return fmt.Errorf("start cua-driver mcp: %w", err)
	}

	wait := make(chan struct{})
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = stdin.Close()
		_ = stdout.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		return errCuaMCPEnded
	}
	c.cmd, c.stdin, c.wait, c.failed = cmd, stdin, wait, nil
	c.mu.Unlock()

	var readErr error
	var readErrMu sync.Mutex
	go func() {
		rerr := c.readLoop(stdout)
		if rerr != nil {
			readErrMu.Lock()
			readErr = rerr
			readErrMu.Unlock()
		}
		// An invalid frame can leave the child waiting forever for input.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		c.mu.Lock()
		if c.cmd == cmd && c.failed == nil {
			c.failed = errCuaMCPEnded
		}
		c.mu.Unlock()
		close(wait)
	}()

	if err := c.initialize(ctx, cmd, wait); err != nil {
		c.mu.Lock()
		wasClosed := c.closed
		if c.cmd == cmd {
			c.cmd, c.stdin, c.failed = nil, nil, err
		}
		c.mu.Unlock()
		stopCuaProcess(cmd, stdin, wait)

		if wasClosed {
			return errCuaMCPEnded
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		readErrMu.Lock()
		rerr := readErr
		readErrMu.Unlock()
		// A binary that has never completed initialize and exits immediately, refuses initialize, or prints non-MCP
		// output does not support `cua-driver mcp`; fall back cleanly to one-shot `cua-driver call`.
		if !everReady && (errors.Is(err, errCuaMCPEnded) || errors.Is(err, errCuaMCPUnsupported) || errors.Is(rerr, errCuaBadMCPFrame)) {
			return errCuaMCPUnsupported
		}
		return err
	}

	c.mu.Lock()
	if c.closed {
		if c.cmd == cmd {
			c.cmd, c.stdin = nil, nil
		}
		c.mu.Unlock()
		stopCuaProcess(cmd, stdin, wait)
		return errCuaMCPEnded
	}
	c.everReady = true
	c.mu.Unlock()
	return nil
}

func (c *cuaMCPClient) initialize(ctx context.Context, cmd *exec.Cmd, exited <-chan struct{}) error {
	c.mu.Lock()
	c.next++
	id := c.next
	ch := make(chan mcpMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	params, _ := json.Marshal(map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "persona-node", "version": "1"},
	})
	if err := c.write(ctx, cmd, mcpMessage{JSONRPC: "2.0", ID: &id, Method: "initialize", Params: params}); err != nil {
		return c.writeFailed(cmd, err)
	}

	timer := time.NewTimer(c.handshakeTimeout)
	defer timer.Stop()

	select {
	case msg := <-ch:
		if msg.Error != nil {
			return fmt.Errorf("%w: %s", errCuaMCPUnsupported, msg.Error.Message)
		}
	case <-ctx.Done():
		return ctx.Err()
	case <-exited:
		return errCuaMCPEnded
	case <-timer.C:
		return fmt.Errorf("%w: initialize timeout", errCuaMCPUnsupported)
	}

	if err := c.write(ctx, cmd, mcpMessage{JSONRPC: "2.0", Method: "notifications/initialized"}); err != nil {
		return c.writeFailed(cmd, err)
	}
	return nil
}

func (c *cuaMCPClient) write(ctx context.Context, cmd *exec.Cmd, msg mcpMessage) error {
	msg.JSONRPC = "2.0"
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	body = append(body, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.mu.Lock()
	w := c.stdin
	same := c.cmd == cmd
	c.mu.Unlock()
	if !same || w == nil {
		return errCuaMCPEnded
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	_, err = w.Write(body)
	return err
}

func (c *cuaMCPClient) writeFailed(cmd *exec.Cmd, err error) error {
	if !errors.Is(err, syscall.EPIPE) && !errors.Is(err, os.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, errCuaMCPEnded) {
		return err
	}
	c.mu.Lock()
	if c.cmd == cmd && c.failed == nil {
		c.failed = errCuaMCPEnded
	}
	c.mu.Unlock()
	return fmt.Errorf("%w: %w", errCuaMCPEnded, err)
}

func (c *cuaMCPClient) readLoop(r io.Reader) error {
	// Large buffer so multi-megabyte base64 PNG responses read with minimal syscalls and no line-length cap.
	br := bufio.NewReaderSize(r, 256*1024)
	for {
		raw, err := readCuaMCP(br)
		if err != nil {
			return err
		}
		var msg mcpMessage
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		if msg.ID == nil {
			continue
		}
		// This client does not advertise server-initiated requests.
		if msg.Method != "" {
			continue
		}
		c.mu.Lock()
		ch := c.pending[*msg.ID]
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- msg:
			default:
			}
		}
	}
}

func (c *cuaMCPClient) close() {
	c.mu.Lock()
	c.closed = true
	if c.idleTimer != nil {
		c.idleTimer.Stop()
		c.idleTimer = nil
	}
	cmd, stdin, wait := c.cmd, c.stdin, c.wait
	c.cmd, c.stdin = nil, nil
	c.mu.Unlock()
	stopCuaProcess(cmd, stdin, wait)
}

func stopCuaProcess(cmd *exec.Cmd, stdin io.WriteCloser, wait <-chan struct{}) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	if wait != nil {
		select {
		case <-wait:
			return
		case <-time.After(cuaMCPExitWait):
		}
	}
	_ = cmd.Process.Kill()
	if wait != nil {
		select {
		case <-wait:
		case <-time.After(cuaMCPExitWait):
		}
	}
}

// readCuaMCP reads one MCP JSON-RPC message from stdio: newline-delimited JSON (the MCP stdio spec) and also tolerates
// Content-Length framed messages if a server emits LSP-style headers.
func readCuaMCP(r *bufio.Reader) (json.RawMessage, error) {
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 && trimmed[0] == '{' {
					return trimmed, nil
				}
			}
			return nil, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		if trimmed[0] == '{' {
			return trimmed, nil
		}
		if rest, ok := cutHeaderFold(trimmed, "Content-Length:"); ok {
			n, perr := strconv.Atoi(strings.TrimSpace(string(rest)))
			if perr != nil || n <= 0 || n > 128<<20 {
				return nil, errCuaBadMCPFrame
			}
			// Drain remaining headers until blank line.
			for {
				hdr, herr := r.ReadBytes('\n')
				if herr != nil {
					return nil, herr
				}
				if len(bytes.TrimSpace(hdr)) == 0 {
					break
				}
			}
			body := make([]byte, n)
			if _, rerr := io.ReadFull(r, body); rerr != nil {
				return nil, rerr
			}
			return bytes.TrimSpace(body), nil
		}
		return nil, errCuaBadMCPFrame
	}
}

func cutHeaderFold(line []byte, prefix string) ([]byte, bool) {
	if len(line) < len(prefix) {
		return nil, false
	}
	if strings.EqualFold(string(line[:len(prefix)]), prefix) {
		return line[len(prefix):], true
	}
	return nil, false
}

// cuaMCPToolResult decodes an MCP tools/call result into ComputerResult and raw screenshot bytes (decoded from inline
// base64 image blocks in memory, without writing any temp file to disk).
func cuaMCPToolResult(tool string, raw json.RawMessage) (*proto.ComputerResult, []byte, error) {
	var res struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, nil, fmt.Errorf("cua-driver %s: invalid MCP response JSON", tool)
	}

	var text strings.Builder
	var rawImg []byte
	for _, item := range res.Content {
		switch item.Type {
		case "text":
			if text.Len() > 0 {
				text.WriteByte('\n')
			}
			text.WriteString(item.Text)
		case "image":
			if len(rawImg) == 0 && item.Data != "" {
				if decoded, err := base64.StdEncoding.DecodeString(item.Data); err == nil && len(decoded) > 0 {
					rawImg = decoded
				}
			}
		}
	}

	if res.IsError {
		msg := strings.TrimSpace(text.String())
		if msg == "" {
			msg = "tool call failed"
		}
		return nil, nil, fmt.Errorf("cua-driver %s: %s", tool, FirstLine(msg))
	}

	out := &proto.ComputerResult{}
	trimmed := strings.TrimSpace(text.String())
	switch {
	case trimmed != "" && json.Valid([]byte(trimmed)):
		out.Output = json.RawMessage(trimmed)
	case trimmed != "":
		out.Text = text.String()
	case len(bytes.TrimSpace(res.StructuredContent)) > 0 && string(bytes.TrimSpace(res.StructuredContent)) != "null":
		out.Output = json.RawMessage(bytes.TrimSpace(res.StructuredContent))
	}
	return out, rawImg, nil
}

type mcpMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}
