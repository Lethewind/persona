package modelpool

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Warm-worker process/turn engine for the Antigravity (`agy acp`) model.run pool.
//
// AgyWorker owns the isolated child process, its JSON-RPC framing over stdio, the
// server-request fail-closed policy, the session/update stream collector and the
// ordered teardown. The node root supplies the Node-coupled construction pieces
// (command resolution, isolated HOME/data preparation and secret redaction) through
// constructor options and the OutputSanitizer Port; this package never imports
// internal/node.

const (
	agyWarmCloseSessionWait  = 2 * time.Second
	agyWarmControlWriteWait  = 200 * time.Millisecond
	agyWarmDefaultWriteWait  = 30 * time.Second
	agyWarmCommandsProbeWait = 50 * time.Millisecond
	agyWarmMaxScanTokenSize  = 16 * 1024 * 1024
	agyWarmStderrBufLimit    = 8 * 1024
	agyWarmDefaultStopGrace  = 2 * time.Second
	rpcCodeStdoutClosed      = -32001
	// RPCCodeStdoutClosed is the JSON-RPC code synthesized when the worker stdout closes.
	RPCCodeStdoutClosed = rpcCodeStdoutClosed
)

// OutputSanitizer is the node-owned text policy the engine needs before surfacing
// an error: terminal escapes, secrets/URLs/IPs and length summarization. The node
// adapter wraps checkOutput/redactCheck/clipText; a nil port falls back to a
// terminal-escape-only summary (used by in-package tests).
type OutputSanitizer interface {
	// SummarizeOutput strips terminal escapes, redacts sensitive tokens and summarizes to 400 chars.
	SummarizeOutput(string) string
	// RedactAndClip redacts sensitive tokens and clips to n characters.
	RedactAndClip(string, int) string
}

type defaultOutputSanitizer struct{}

func (defaultOutputSanitizer) SummarizeOutput(s string) string {
	return textfmt.LauncherErrorSummary(textfmt.StripTerminalEscapes(s), 400)
}

func (defaultOutputSanitizer) RedactAndClip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// RPCError is a JSON-RPC error returned by the agy process. All fields are
// unexported; construct with NewRPCError and read via accessors.
type RPCError struct {
	code    int
	message string
	data    json.RawMessage
}

// NewRPCError builds an RPCError.
func NewRPCError(code int, message string, data json.RawMessage) *RPCError {
	return &RPCError{code: code, message: message, data: data}
}

// Code is the JSON-RPC error code.
func (e *RPCError) Code() int {
	if e == nil {
		return 0
	}
	return e.code
}

// Message is the JSON-RPC error message.
func (e *RPCError) Message() string {
	if e == nil {
		return ""
	}
	return e.message
}

// Data is the raw JSON-RPC error data payload.
func (e *RPCError) Data() json.RawMessage {
	if e == nil {
		return nil
	}
	return e.data
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.message != "" {
		return e.message
	}
	return fmt.Sprintf("ACP error %d", e.code)
}

// rpcErrorWire is the JSON decode shape for an ACP error. RPCError's fields are
// unexported (no app-exported record), so decoding goes through this local wire
// type and is then copied into the typed error.
type rpcErrorWire struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (w *rpcErrorWire) toRPCError() *RPCError {
	if w == nil {
		return nil
	}
	return NewRPCError(w.Code, w.Message, w.Data)
}

type rpcResponse struct {
	Result json.RawMessage
	Err    *RPCError
}

type agyWriteReq struct {
	data     []byte
	deadline time.Time
	errCh    chan error
}

// AgyWorker is one warm `agy acp` process and its RPC/turn engine. The zero value
// is not usable; construct with NewAgyWorker. All fields are unexported and all
// exported methods are safe for concurrent use.
type AgyWorker struct {
	key       WarmKey
	workerDir string
	wsDir     string
	isoHome   string // the replaced HOME, "" when agy got its folder by flag
	isoData   string
	stopGrace time.Duration

	cmd      *exec.Cmd
	pid      int
	stdin    *os.File // immutable after init; closed only via abortStdin/closeStdinOnce
	stdout   *os.File
	stderr   *os.File
	nextID   atomic.Int64
	requests int

	writeCh        chan agyWriteReq
	stopWriteCh    chan struct{}
	stopWriteOnce  sync.Once
	closeStdinOnce sync.Once
	stdinAborted   atomic.Bool
	writerDone     chan struct{}
	onBeforeWrite  func()

	mu             sync.Mutex
	pending        map[int64]chan rpcResponse
	turn           *turnCollector
	dynamicCmds    map[string]struct{}
	initialized    bool
	startupAuthHit bool
	stderrBuf      bytes.Buffer
	destroyed      bool

	startupAuthCh chan struct{}
	startupAuth1  sync.Once
	commandsReady chan struct{}
	commandsOnce  sync.Once
	stdoutDone    chan struct{}
	stderrDone    chan struct{}
	waitDone      chan struct{}
	waitErr       error
	destroyOnce   sync.Once

	text OutputSanitizer
}

// AgyWorkerOption configures an AgyWorker at construction.
type AgyWorkerOption func(*AgyWorker)

// WithAgyDirs records the worker, workspace, isolated HOME and isolated data dirs.
func WithAgyDirs(workerDir, wsDir, isoHome, isoData string) AgyWorkerOption {
	return func(w *AgyWorker) {
		w.workerDir, w.wsDir, w.isoHome, w.isoData = workerDir, wsDir, isoHome, isoData
	}
}

// WithAgyStopGrace sets the SIGTERM grace before SIGKILL.
func WithAgyStopGrace(d time.Duration) AgyWorkerOption {
	return func(w *AgyWorker) { w.stopGrace = d }
}

// WithAgyOutputSanitizer injects the node-owned text redaction/summary policy.
func WithAgyOutputSanitizer(s OutputSanitizer) AgyWorkerOption {
	return func(w *AgyWorker) { w.text = s }
}

// NewAgyWorker prepares a worker before Start attaches its process and pipes.
func NewAgyWorker(key WarmKey, opts ...AgyWorkerOption) *AgyWorker {
	w := &AgyWorker{
		key:           key,
		writeCh:       make(chan agyWriteReq),
		stopWriteCh:   make(chan struct{}),
		writerDone:    make(chan struct{}),
		pending:       map[int64]chan rpcResponse{},
		dynamicCmds:   map[string]struct{}{},
		startupAuthCh: make(chan struct{}),
		commandsReady: make(chan struct{}),
		stdoutDone:    make(chan struct{}),
		stderrDone:    make(chan struct{}),
		waitDone:      make(chan struct{}),
		text:          defaultOutputSanitizer{},
	}
	for _, opt := range opts {
		opt(w)
	}
	if w.text == nil {
		w.text = defaultOutputSanitizer{}
	}
	return w
}

// Capture the executable before probing. An upgrade during initialize must not
// attach the old process's verdict to the replacement.
func AgyBinaryFingerprint(path string) [32]byte {
	if path == "" {
		return [32]byte{}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return [32]byte{}
	}
	f, err := os.Open(resolved)
	if err != nil {
		return [32]byte{}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return [32]byte{}
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00%d\x00", resolved, st.ModTime().UnixNano(), st.Size())
	if _, err := io.Copy(h, f); err != nil {
		return [32]byte{}
	}
	return [32]byte(h.Sum(nil))
}

// Start owns the pipes so Wait can reap the process independently of the readers.
func (w *AgyWorker) Start(cmd *exec.Cmd) error {
	inR, inW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer inR.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		inW.Close()
		return err
	}
	defer outW.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		inW.Close()
		outR.Close()
		return err
	}
	defer errW.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	reap, err := StartAgyProcess(cmd)
	if err != nil {
		inW.Close()
		outR.Close()
		errR.Close()
		return err
	}
	w.cmd, w.pid = cmd, cmd.Process.Pid
	w.stdin, w.stdout, w.stderr = inW, outR, errR
	go func() {
		w.waitErr = w.cmd.Wait()
		reap()
		close(w.waitDone)
	}()
	go w.writeLoop()
	go w.readStdoutLoop()
	go w.readStderrLoop()
	return nil
}

// PID is the child process id.
func (w *AgyWorker) PID() int { return w.pid }

// WorkerDir is the temporary per-worker directory removed on destroy.
func (w *AgyWorker) WorkerDir() string { return w.workerDir }

// WSDir is the worker workspace directory (session/new cwd).
func (w *AgyWorker) WSDir() string { return w.wsDir }

// ISOHome is the isolated HOME ("" when agy takes the folder by flag).
func (w *AgyWorker) ISOHome() string { return w.isoHome }

// ISOData is the isolated data directory holding settings and session artifacts.
func (w *AgyWorker) ISOData() string { return w.isoData }

// Key is the warm key the worker was started with.
func (w *AgyWorker) Key() WarmKey { return w.key }

// WaitError is the error from cmd.Wait (valid after the worker is destroyed).
func (w *AgyWorker) WaitError() error { return w.waitErr }

// StartupAuthCh is the abort channel for the initialize handshake.
func (w *AgyWorker) StartupAuthCh() <-chan struct{} { return w.startupAuthCh }

// WarmKey adapts the worker to the pool's Worker Port.
func (w *AgyWorker) WarmKey() WarmKey { return w.key }

// Alive reports whether the worker process is still serving.
func (w *AgyWorker) Alive() bool {
	select {
	case <-w.waitDone:
		return false
	case <-w.stdoutDone:
		return false
	default:
	}
	w.mu.Lock()
	dead := w.destroyed
	w.mu.Unlock()
	return !dead
}

// Requests is the number of turns served since start.
func (w *AgyWorker) Requests() int { return w.requests }

// AddRequest increments the served-turn counter.
func (w *AgyWorker) AddRequest() { w.requests++ }

func (w *AgyWorker) hasCommands() bool {
	select {
	case <-w.commandsReady:
		return true
	default:
		return false
	}
}

// SnapshotDynamicCommands returns slash commands learned after start.
func (w *AgyWorker) SnapshotDynamicCommands() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.dynamicCmds) == 0 {
		return nil
	}
	out := make([]string, 0, len(w.dynamicCmds))
	for c := range w.dynamicCmds {
		out = append(out, c)
	}
	return out
}

func (w *AgyWorker) allSlashCommands() map[string]struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	cmds := make(map[string]struct{}, len(BuiltinSlashCommands)+len(w.dynamicCmds))
	for _, c := range BuiltinSlashCommands {
		cmds[c] = struct{}{}
	}
	for c := range w.dynamicCmds {
		cmds[c] = struct{}{}
	}
	return cmds
}

func (w *AgyWorker) stderrText() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(w.stderrBuf.String())
}

// StderrText returns the trimmed bounded stderr buffer (diagnostics).
func (w *AgyWorker) StderrText() string { return w.stderrText() }

func (w *AgyWorker) noteStartupAuth() {
	w.mu.Lock()
	if w.initialized {
		w.mu.Unlock()
		return
	}
	w.startupAuthHit = true
	w.mu.Unlock()
	w.startupAuth1.Do(func() { close(w.startupAuthCh) })
}

func (w *AgyWorker) markInitialized() {
	w.mu.Lock()
	w.initialized = true
	w.mu.Unlock()
}

// MarkInitialized records that the initialize capability probe succeeded. After
// this point a late interactive-auth line no longer signals startup auth.
func (w *AgyWorker) MarkInitialized() { w.markInitialized() }

func (w *AgyWorker) sawStartupAuth() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.startupAuthHit
}

// SawStartupAuth reports whether an interactive auth prompt was observed at startup.
func (w *AgyWorker) SawStartupAuth() bool { return w.sawStartupAuth() }

func (w *AgyWorker) stopWrite() {
	w.stopWriteOnce.Do(func() { close(w.stopWriteCh) })
}

// abortStdin immediately interrupts any blocked w.stdin.Write (via write deadline + Close on Go's netpoller)
// without acquiring any write lock, so destroy() and ctx cancellation can never deadlock against a full pipe.
func (w *AgyWorker) abortStdin() {
	w.stdinAborted.Store(true)
	w.stopWrite()
	w.closeStdinOnce.Do(func() {
		if w.stdin != nil {
			_ = w.stdin.SetWriteDeadline(time.Now())
			_ = w.stdin.Close()
		}
	})
}

func (w *AgyWorker) writeLoop() {
	defer close(w.writerDone)
	for {
		select {
		case <-w.stopWriteCh:
			return
		case req := <-w.writeCh:
			if w.stdinAborted.Load() {
				req.errCh <- io.ErrClosedPipe
				return
			}
			// Apply write deadline when supported by the pipe; ignore os.ErrNoDeadline on platforms without pollable pipes.
			if w.onBeforeWrite != nil {
				w.onBeforeWrite()
			}
			_ = w.stdin.SetWriteDeadline(req.deadline)
			_, err := w.stdin.Write(req.data)
			if err != nil {
				req.errCh <- err
				w.abortStdin()
				return
			}
			_ = w.stdin.SetWriteDeadline(time.Time{})
			req.errCh <- nil
		}
	}
}

func (w *AgyWorker) writeFrame(ctx context.Context, v any, abortCh <-chan struct{}) error {
	if w.stdinAborted.Load() {
		return io.ErrClosedPipe
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(agyWarmDefaultWriteWait)
	}
	req := agyWriteReq{
		data:     b,
		deadline: deadline,
		errCh:    make(chan error, 1),
	}

	select {
	case w.writeCh <- req:
	case <-w.stopWriteCh:
		return io.ErrClosedPipe
	case <-abortCh:
		return ErrAgyWarmAborted
	case <-ctx.Done():
		return ctx.Err()
	}

	select {
	case err := <-req.errCh:
		return err
	case <-w.stopWriteCh:
		select {
		case err := <-req.errCh:
			return err
		default:
			return io.ErrClosedPipe
		}
	case <-abortCh:
		w.abortStdin()
		return ErrAgyWarmAborted
	case <-ctx.Done():
		// Interrupt any blocked write immediately; partial writes invalidate JSON-RPC framing so this worker cannot be reused.
		w.abortStdin()
		return ctx.Err()
	}
}

func (w *AgyWorker) notify(ctx context.Context, method string, params any) error {
	return w.writeFrame(ctx, rpcEnvelope{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}, nil)
}

// Call performs a client->server JSON-RPC request and waits for its response.
func (w *AgyWorker) Call(ctx context.Context, method string, params any, abortCh <-chan struct{}) (json.RawMessage, *RPCError, error) {
	id := w.nextID.Add(1)
	ch := make(chan rpcResponse, 1)

	w.mu.Lock()
	if w.destroyed {
		w.mu.Unlock()
		return nil, nil, errors.New("agy acp worker closed")
	}
	w.pending[id] = ch
	w.mu.Unlock()

	defer func() {
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
	}()

	if err := w.writeFrame(ctx, rpcEnvelope{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}, abortCh); err != nil {
		return nil, nil, err
	}

	var resp rpcResponse
	select {
	case resp = <-ch:
	case <-abortCh:
		return nil, nil, ErrAgyWarmAborted
	case <-w.stdoutDone:
		select {
		case resp = <-ch:
		default:
			return nil, nil, errors.New("agy acp stdout closed")
		}
	case <-w.waitDone:
		// Wait may beat the reader of the final frame. Bound the drain even
		// when a descendant outside the process group inherited stdout.
		select {
		case resp = <-ch:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
			return nil, nil, errors.New("agy acp process exited")
		}
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	if resp.Err != nil {
		return nil, resp.Err, nil
	}
	return resp.Result, nil, nil
}

// ErrAgyWarmAborted is returned when a call is aborted by the startup-auth channel.
var ErrAgyWarmAborted = errors.New("agy acp call aborted")

func (w *AgyWorker) readStdoutLoop() {
	defer close(w.stdoutDone)
	defer func() {
		// Unblock any pending RPC callers on EOF.
		w.mu.Lock()
		for id, ch := range w.pending {
			delete(w.pending, id)
			select {
			case ch <- rpcResponse{Err: &RPCError{code: rpcCodeStdoutClosed, message: "agy acp stdout closed"}}:
			default:
			}
		}
		w.mu.Unlock()
	}()

	sc := bufio.NewScanner(w.stdout)
	sc.Buffer(make([]byte, 64*1024), agyWarmMaxScanTokenSize)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "{") {
			if IsAgyInteractiveAuthPrompt(line) {
				w.noteStartupAuth()
			}
			continue
		}
		var msg struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   *rpcErrorWire   `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			if IsAgyInteractiveAuthPrompt(line) {
				w.noteStartupAuth()
			}
			continue
		}

		// Response to a client->server RPC request.
		if len(msg.ID) > 0 && msg.Method == "" && (len(msg.Result) > 0 || msg.Error != nil) {
			var id int64
			if err := json.Unmarshal(msg.ID, &id); err == nil {
				w.mu.Lock()
				ch := w.pending[id]
				delete(w.pending, id)
				w.mu.Unlock()
				if ch != nil {
					ch <- rpcResponse{Result: msg.Result, Err: msg.Error.toRPCError()}
				}
			}
			continue
		}

		// Server->client RPC request: Guardrail ④ immediately refuses and fails closed.
		if len(msg.ID) > 0 && msg.Method != "" {
			w.handleServerRequest(msg.ID, msg.Method)
			continue
		}

		// Server->client notification.
		if msg.Method == "session/update" && len(msg.Params) > 0 {
			w.handleSessionUpdate(msg.Params)
		}
	}
}

func (w *AgyWorker) readStderrLoop() {
	defer close(w.stderrDone)
	sc := bufio.NewScanner(w.stderr)
	sc.Buffer(make([]byte, 16*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if IsAgyInteractiveAuthPrompt(line) {
			w.noteStartupAuth()
		}
		w.mu.Lock()
		if w.stderrBuf.Len() < agyWarmStderrBufLimit {
			if w.stderrBuf.Len() > 0 {
				w.stderrBuf.WriteByte('\n')
			}
			rem := agyWarmStderrBufLimit - w.stderrBuf.Len()
			if len(line) > rem {
				line = line[:rem]
			}
			w.stderrBuf.WriteString(line)
		}
		w.mu.Unlock()
	}
}

func (w *AgyWorker) handleServerRequest(rawID json.RawMessage, method string) {
	replyCtx, cancel := context.WithTimeout(context.Background(), agyWarmControlWriteWait)
	defer cancel()
	switch method {
	case "session/request_permission":
		_ = w.writeFrame(replyCtx, rpcReply{
			JSONRPC: "2.0",
			ID:      rawID,
			Result:  acpPermissionResult{Outcome: acpPermissionOutcome{Outcome: "cancelled"}},
		}, nil)
		w.failActiveSecurity(errors.New("agy requested tool permission during zero-tool model.run"))
	case "elicitation/create":
		_ = w.writeFrame(replyCtx, rpcReply{
			JSONRPC: "2.0",
			ID:      rawID,
			Result:  acpActionResult{Action: "cancel"},
		}, nil)
		w.failActiveSecurity(errors.New("agy requested elicitation during zero-tool model.run"))
	default:
		_ = w.writeFrame(replyCtx, rpcReply{
			JSONRPC: "2.0",
			ID:      rawID,
			Error:   &rpcReplyError{Code: -32601, Message: "Method not found: " + method},
		}, nil)
		w.failActiveSecurity(fmt.Errorf("agy sent unexpected ACP request %q during zero-tool model.run", method))
	}
}

func (w *AgyWorker) failActiveSecurity(err error) {
	w.mu.Lock()
	turn := w.turn
	w.mu.Unlock()
	if turn != nil {
		turn.failSecurity(err)
	}
}

func (w *AgyWorker) handleSessionUpdate(raw json.RawMessage) {
	var env struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate     string `json:"sessionUpdate"`
			AvailableCommands []struct {
				Name string `json:"name"`
			} `json:"availableCommands"`
			// One block in a message chunk, an array of them in a tool call.
			Content       json.RawMessage      `json:"content"`
			ToolCallID    string               `json:"toolCallId"`
			ConfigOptions []agyACPConfigOption `json:"configOptions"`
			Name          string               `json:"name"`
			Title         string               `json:"title"`
			Kind          string               `json:"kind"`
			Meta          *struct {
				ToolName string `json:"toolName"`
			} `json:"_meta"`
		} `json:"update"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		// A field of another type leaves the rest decoded: a tool call is refused in a shape not known here too.
		if kind := env.Update.SessionUpdate; kind == "tool_call" || kind == "tool_call_update" {
			w.failActiveSecurity(errors.New("agy sent an unreadable tool call during zero-tool model.run"))
		}
		return
	}

	switch env.Update.SessionUpdate {
	case "available_commands_update":
		w.mu.Lock()
		for _, c := range env.Update.AvailableCommands {
			if norm := NormalizeSlashCommandName(c.Name); norm != "" {
				w.dynamicCmds[norm] = struct{}{}
			}
		}
		w.mu.Unlock()
		w.commandsOnce.Do(func() { close(w.commandsReady) })

	case "agent_thought_chunk":
		// Explicitly ignored: never surfaced in ModelRunAnswer.Text.

	case "agent_message_chunk":
		var block struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(env.Update.Content, &block) == nil && block.Text != "" {
			w.mu.Lock()
			turn := w.turn
			w.mu.Unlock()
			if turn != nil {
				turn.appendTextFor(env.SessionID, block.Text)
			}
		}

	case "config_option_update":
		info := extractAgyConfigOptions(env.Update.ConfigOptions)
		if info.present {
			w.mu.Lock()
			turn := w.turn
			w.mu.Unlock()
			if turn != nil {
				turn.updateConfigFor(env.SessionID, "", info)
			}
		}

	case "tool_call", "tool_call_update":
		toolName := ""
		if env.Update.Meta != nil && strings.TrimSpace(env.Update.Meta.ToolName) != "" {
			toolName = strings.TrimSpace(env.Update.Meta.ToolName)
		} else if strings.TrimSpace(env.Update.Name) != "" {
			toolName = strings.TrimSpace(env.Update.Name)
		} else if strings.TrimSpace(env.Update.Title) != "" {
			toolName = strings.TrimSpace(env.Update.Title)
		}
		w.mu.Lock()
		turn := w.turn
		w.mu.Unlock()
		if turn == nil {
			return
		}
		key := toolCallKey{session: env.SessionID, call: env.Update.ToolCallID}
		switch {
		case strings.EqualFold(toolName, "manage_task"):
			turn.admitTool(key)
		case toolName == "" && env.Update.SessionUpdate == "tool_call_update" && turn.toolAdmitted(key):
			// Progress of a tolerated call.
		default:
			turn.failSecurity(fmt.Errorf("agy attempted unexpected tool call %q during zero-tool model.run", cmp.Or(toolName, "unknown")))
		}
	}
}

// Destroy enforces Guardrail ③ teardown ordering:
// close stdin -> StopGroup(SIGTERM, grace) -> StopGroup(SIGKILL) -> Wait() + SweepGroup() -> drain readers -> RemoveAll(workerDir).
func (w *AgyWorker) Destroy() {
	if w == nil {
		return
	}
	w.destroyOnce.Do(func() {
		w.mu.Lock()
		w.destroyed = true
		w.mu.Unlock()

		// 1. Interrupt any blocked stdin write and close stdin without holding a write lock so agy acp sees EOF
		// and teardown can never deadlock against a stalled pipe.
		w.abortStdin()

		// 2. Give the process a brief window to drain any final stdin frame (cancel / permission refusal) and exit on EOF,
		// then send SIGTERM with grace window, escalating to SIGKILL if still alive.
		if w.pid > 0 {
			grace := w.stopGrace
			if grace <= 0 {
				grace = agyWarmDefaultStopGrace
			}
			eofDrain := min(grace/4, 100*time.Millisecond)
			eofTimer := time.NewTimer(eofDrain)
			select {
			case <-w.waitDone:
				eofTimer.Stop()
			case <-eofTimer.C:
				_ = osproc.StopGroup(w.pid, false)
				timer := time.NewTimer(grace)
				select {
				case <-w.waitDone:
					timer.Stop()
				case <-timer.C:
					_ = osproc.StopGroup(w.pid, true)
					<-w.waitDone
				}
			}
		} else {
			<-w.waitDone
		}

		// 4. Briefly let readStderrLoop drain buffered output from the exited process before closing read ends so
		// startup diagnostics are not lost to an EBADF race, then wait for all goroutines so zero fds leak.
		drainTimer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-w.stderrDone:
		case <-drainTimer.C:
		}
		drainTimer.Stop()
		if w.stdout != nil {
			_ = w.stdout.Close()
		}
		if w.stderr != nil {
			_ = w.stderr.Close()
		}
		<-w.writerDone
		<-w.stdoutDone
		<-w.stderrDone

		// 5. Only after the process group has fully exited may workerDir be removed (prevents shutdown flush race).
		if w.workerDir != "" {
			_ = os.RemoveAll(w.workerDir)
		}
	})
}

func (w *AgyWorker) closeAndCleanSession(sid string) bool {
	closeCtx, cancel := context.WithTimeout(context.Background(), agyWarmCloseSessionWait)
	defer cancel()
	_, rpcErr, callErr := w.Call(closeCtx, "session/close", acpSessionIDParams{SessionID: sid}, nil)
	w.cleanSessionFiles(sid)
	return rpcErr == nil && callErr == nil
}

func (w *AgyWorker) cleanSessionFiles(sid string) {
	if sid == "" || strings.ContainsAny(sid, `/\`) || sid == "." || sid == ".." || strings.Contains(sid, "..") {
		return
	}
	_ = os.RemoveAll(filepath.Join(w.isoData, "brain", sid))
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(w.isoData, "conversations", sid+".db"+suffix))
	}
	_ = os.Remove(filepath.Join(w.isoData, "annotations", sid+".pbtxt"))
}
