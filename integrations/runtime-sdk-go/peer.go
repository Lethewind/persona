package runtimesdk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
)

const defaultMaxFrameBytes = 64 * 1024 * 1024

type rpcReply struct {
	result json.RawMessage
	err    error
}

type runningRequest struct {
	cancel context.CancelFunc
}

type peer struct {
	conn      net.Conn
	prefix    string
	maxFrame  int
	onRequest RequestHandler
	onEvent   func(event string, params json.RawMessage)

	nextID atomic.Int64

	writeMu sync.Mutex

	mu         sync.Mutex
	closed     bool
	closeErr   error
	pending    map[string]chan rpcReply
	running    map[string]*runningRequest
	done       chan struct{}
	handlersWG sync.WaitGroup
}

func newPeer(
	conn net.Conn,
	prefix string,
	maxFrame int,
	onRequest RequestHandler,
	onEvent func(event string, params json.RawMessage),
) *peer {
	if prefix == "" {
		prefix = "g"
	}
	if maxFrame <= 0 {
		maxFrame = defaultMaxFrameBytes
	}
	p := &peer{
		conn:      conn,
		prefix:    prefix,
		maxFrame:  maxFrame,
		onRequest: onRequest,
		onEvent:   onEvent,
		pending:   make(map[string]chan rpcReply),
		running:   make(map[string]*runningRequest),
		done:      make(chan struct{}),
	}
	return p
}

func (p *peer) start() {
	go p.readLoop()
}

func (p *peer) readLoop() {
	r := bufio.NewReaderSize(p.conn, 64*1024)
	for {
		line, err := readLineLimited(r, p.maxFrame)
		if err != nil {
			if errors.Is(err, io.EOF) {
				p.close(ErrClosed)
			} else {
				p.close(err)
			}
			return
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		p.dispatch(trimmed)
	}
}

func readLineLimited(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			return nil, fmt.Errorf("frame exceeds %d bytes", limit)
		}
		buf = append(buf, frag...)
		if err == nil {
			return buf, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(buf) > 0 {
			return buf, nil
		}
		return nil, err
	}
}

func (p *peer) dispatch(line []byte) {
	var frame wireFrame
	if err := json.Unmarshal(line, &frame); err != nil {
		return
	}
	switch {
	case frame.Method != "" && frame.ID != "":
		p.startRequest(frame)
	case frame.Event != "":
		if frame.Event == EventRPCCancel {
			var c CancelEvent
			if len(frame.Params) > 0 && json.Unmarshal(frame.Params, &c) == nil && c.ID != "" {
				p.cancelRunning(c.ID)
			}
			return
		}
		if p.onEvent != nil {
			params := frame.Params
			if len(params) == 0 {
				params = json.RawMessage(`{}`)
			}
			p.onEvent(frame.Event, params)
		}
	case frame.ID != "":
		p.resolvePending(frame)
	}
}

func (p *peer) startRequest(frame wireFrame) {
	ctx, cancel := context.WithCancel(context.Background())

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		cancel()
		return
	}
	if prev, ok := p.running[frame.ID]; ok {
		prev.cancel()
	}
	entry := &runningRequest{cancel: cancel}
	p.running[frame.ID] = entry
	p.handlersWG.Add(1)
	p.mu.Unlock()

	go func() {
		defer p.handlersWG.Done()
		defer func() {
			p.mu.Lock()
			if p.running[frame.ID] == entry {
				delete(p.running, frame.ID)
			}
			p.mu.Unlock()
			cancel()
		}()

		params := frame.Params
		if len(params) == 0 {
			params = json.RawMessage(`{}`)
		}

		var (
			res any
			err error
		)
		if p.onRequest == nil {
			err = NewRPCError(ErrCodeUnsupported, "no request handler registered", nil)
		} else {
			res, err = p.onRequest(ctx, frame.Method, params)
		}

		reply := wireFrame{ID: frame.ID}
		if err != nil {
			reply.Error = toRPCError(err)
		} else {
			raw, mErr := marshalResult(res)
			if mErr != nil {
				reply.Error = NewRPCError(ErrCodeInternal, fmt.Sprintf("encode result: %v", mErr), nil)
			} else {
				reply.Result = raw
			}
		}
		if wErr := p.writeFrame(reply); wErr != nil && !errors.Is(wErr, ErrClosed) {
			_ = p.writeFrame(wireFrame{
				ID:    frame.ID,
				Error: NewRPCError(ErrCodeInternal, wErr.Error(), nil),
			})
		}
	}()
}

func (p *peer) cancelRunning(id string) {
	p.mu.Lock()
	entry := p.running[id]
	p.mu.Unlock()
	if entry != nil {
		entry.cancel()
	}
}

func (p *peer) resolvePending(frame wireFrame) {
	p.mu.Lock()
	ch, ok := p.pending[frame.ID]
	if ok {
		delete(p.pending, frame.ID)
	}
	p.mu.Unlock()
	if !ok {
		return
	}
	var rep rpcReply
	if frame.Error != nil {
		rep.err = frame.Error
	} else {
		rep.result = frame.Result
	}
	ch <- rep
}

func (p *peer) call(ctx context.Context, method string, params any, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rawParams, err := marshalParams(params)
	if err != nil {
		return NewRPCError(ErrCodeInternal, fmt.Sprintf("%s: encode params: %v", method, err), nil)
	}
	id := p.prefix + strconv.FormatInt(p.nextID.Add(1), 10)
	ch := make(chan rpcReply, 1)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrClosed
	}
	p.pending[id] = ch
	p.mu.Unlock()

	if err := p.writeFrame(wireFrame{ID: id, Method: method, Params: rawParams}); err != nil {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return err
	}

	select {
	case rep := <-ch:
		if rep.err != nil {
			return rep.err
		}
		if result != nil && len(rep.result) > 0 && !bytes.Equal(bytes.TrimSpace(rep.result), []byte("null")) {
			if err := json.Unmarshal(rep.result, result); err != nil {
				return fmt.Errorf("%s: decode result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		p.mu.Lock()
		_, stillPending := p.pending[id]
		if stillPending {
			delete(p.pending, id)
		}
		p.mu.Unlock()
		if stillPending {
			_ = p.notify(EventRPCCancel, CancelEvent{ID: id})
		}
		return ctx.Err()
	}
}

func (p *peer) notify(event string, params any) error {
	rawParams, err := marshalParams(params)
	if err != nil {
		return NewRPCError(ErrCodeInternal, fmt.Sprintf("%s: encode params: %v", event, err), nil)
	}
	return p.writeFrame(wireFrame{Event: event, Params: rawParams})
}

func (p *peer) writeFrame(frame wireFrame) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return p.writeLine(data)
}

func (p *peer) writeLine(line []byte) error {
	if len(line) > p.maxFrame {
		return fmt.Errorf("outgoing frame exceeds %d bytes", p.maxFrame)
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()

	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrClosed
	}
	if _, err := p.conn.Write(line); err != nil {
		p.close(err)
		return ErrClosed
	}
	return nil
}

func (p *peer) close(cause error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	if cause == nil {
		cause = ErrClosed
	}
	p.closeErr = cause
	pending := p.pending
	p.pending = make(map[string]chan rpcReply)
	running := p.running
	p.running = make(map[string]*runningRequest)
	p.mu.Unlock()

	_ = p.conn.Close()

	for _, entry := range running {
		entry.cancel()
	}
	for _, ch := range pending {
		ch <- rpcReply{err: ErrClosed}
	}
	close(p.done)
}

func (p *peer) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *peer) err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closeErr
}

func (p *peer) waitHandlers() {
	p.handlersWG.Wait()
}

func marshalParams(params any) (json.RawMessage, error) {
	if params == nil {
		return json.RawMessage(`{}`), nil
	}
	if raw, ok := params.(json.RawMessage); ok {
		if len(bytes.TrimSpace(raw)) == 0 {
			return json.RawMessage(`{}`), nil
		}
		return raw, nil
	}
	b, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func marshalResult(result any) (json.RawMessage, error) {
	if result == nil {
		return json.RawMessage(`null`), nil
	}
	if raw, ok := result.(json.RawMessage); ok {
		if len(bytes.TrimSpace(raw)) == 0 {
			return json.RawMessage(`null`), nil
		}
		return raw, nil
	}
	b, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func toRPCError(err error) *RPCError {
	var re *RPCError
	if errors.As(err, &re) {
		return re
	}
	if errors.Is(err, context.Canceled) {
		return NewRPCError(ErrCodeCancelled, err.Error(), nil)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NewRPCError(ErrCodeTimeout, err.Error(), nil)
	}
	return NewRPCError(ErrCodeInternal, err.Error(), nil)
}
