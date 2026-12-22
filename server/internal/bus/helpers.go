package bus

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"iter"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// FilterCapabilityNames bounds distinct nonempty names (<=64B) to limit and returns overflow names.
func FilterCapabilityNames(in []string, limit int) (out, cut []string) {
	for _, c := range in {
		if c = strings.TrimSpace(c); c == "" || len(c) > 64 || slices.Contains(out, c) || slices.Contains(cut, c) {
			continue
		}
		if len(out) < limit {
			out = append(out, c)
		} else {
			cut = append(cut, c)
		}
	}
	return out, cut
}

// SameNameSet compares distinct names regardless of order.
func SameNameSet(a, b []string) bool {
	if slices.Equal(a, b) {
		return true
	}
	return len(a) == len(b) && !slices.ContainsFunc(a, func(name string) bool { return !slices.Contains(b, name) })
}

// BodyRefusalCode returns the RPC code when a manager refused a streamed HTTP body for inline retry.
func BodyRefusalCode(err error) string {
	var coded *rpc.Error
	if errors.As(err, &coded) && (coded.Code == assistantwire.CodeBodyIncomplete || coded.Code == CodeUnknownMethod) {
		return coded.Code
	}
	return ""
}

// OnCancel registers interrupt on ctx cancellation and returns a cleanup that joins any active run.
func OnCancel(ctx context.Context, interrupt func()) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); interrupt() })
	return func() {
		if !stop() {
			<-done
		}
	}
}

// WriteBodyChunks streams binary chunks onto c and closes normally after the last chunk.
func WriteBodyChunks(ctx context.Context, c *websocket.Conn, chunks iter.Seq[[]byte]) bool {
	defer c.CloseNow()
	ctx = c.CloseRead(ctx)
	for b := range chunks {
		if c.Write(ctx, websocket.MessageBinary, b) != nil {
			return false
		}
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
	return true
}

// RetainSpool writes b to file while no memory suffix exists, falling back to memory on write error.
func RetainSpool(file *os.File, prefix *int64, memory *[]byte, b []byte) {
	if file != nil && *memory == nil {
		n, err := file.Write(b)
		*prefix += int64(n)
		if err == nil {
			return
		}
		b = b[n:]
	}
	*memory = append(*memory, b...)
}

// PumpRelayUpload copies an upload stream onto c as binary frames until exact-size EOF.
func PumpRelayUpload(ctx context.Context, c *websocket.Conn, body io.Reader, size int64, timer *time.Timer, budget time.Duration, chunk []byte, readBlock func(io.Reader, []byte) (int, error), onReading func(bool), onChunk func([]byte)) (consumed int64, completed bool, readErr error) {
	for ctx.Err() == nil {
		onReading(true)
		if ctx.Err() != nil {
			onReading(false)
			return consumed, false, nil
		}
		n, err := readBlock(body, chunk)
		onReading(false)
		if n > 0 {
			consumed += int64(n)
			if onChunk != nil {
				onChunk(chunk[:n])
			}
		}
		if err != nil && err != io.EOF {
			if ctx.Err() == nil {
				return consumed, false, err
			}
			return consumed, false, nil
		}
		if consumed > size {
			return consumed, false, nil
		}
		if n > 0 {
			timer.Reset(budget)
			if werr := c.Write(ctx, websocket.MessageBinary, chunk[:n]); !timer.Stop() || werr != nil {
				return consumed, false, nil
			}
		}
		if err == io.EOF {
			if consumed == size {
				timer.Reset(budget)
				_ = c.Close(websocket.StatusNormalClosure, "")
				return consumed, true, nil
			}
			return consumed, false, nil
		}
	}
	return consumed, false, nil
}

// IsLoopbackHub reports whether hub's URL resolves to this machine's loopback address.
func IsLoopbackHub(hub string) bool {
	u, err := url.Parse(hub)
	if err != nil {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// EveryMinute allows one rate-limited action per minute (e.g. error logging).
type EveryMinute struct {
	mu   sync.Mutex
	next time.Time
}

// Allow reports whether at least one minute has elapsed since the previous allowed instant.
func (e *EveryMinute) Allow(now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.AllowLocked(now)
}

func (e *EveryMinute) Lock()           { e.mu.Lock() }
func (e *EveryMinute) Unlock()         { e.mu.Unlock() }
func (e *EveryMinute) Next() time.Time { return e.next }
func (e *EveryMinute) AllowLocked(now time.Time) bool {
	if now.Before(e.next) {
		return false
	}
	e.next = now.Add(time.Minute)
	return true
}

// RelayQuery removes query-authenticated credentials ("token" and signParam) while keeping all
// other parameters' original bytes, ordering, duplicates, and encoding untouched.
func RelayQuery(raw, signParam string) string {
	parts := strings.Split(raw, "&")
	kept := parts[:0]
	for _, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		if decoded, err := url.QueryUnescape(key); err == nil && (decoded == "token" || (signParam != "" && decoded == signParam)) {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

// DecodeBusReplyGzip restores an identity body before response headers are committed.
// Partial responses and bodyless responses are left untouched; h must already be canonicalized.
func DecodeBusReplyGzip(res *assistantwire.HTTPResponse, h http.Header) (decodedLen int, err error) {
	codings := h.Values("Content-Encoding")
	if len(codings) != 1 || !strings.EqualFold(strings.TrimSpace(codings[0]), "gzip") ||
		len(res.Body) == 0 || res.Status == http.StatusPartialContent || h.Get("Content-Range") != "" {
		return 0, nil
	}
	z, err := gzip.NewReader(bytes.NewReader(res.Body))
	if err != nil {
		return 0, err
	}
	defer z.Close()
	body, err := io.ReadAll(io.LimitReader(z, MaxMessage+1))
	if err != nil {
		return len(body), err
	}
	if len(body) > MaxMessage {
		return len(body), errors.New("manager gzip response exceeds the decoded size limit")
	}
	h.Del("Content-Encoding")
	h.Del("Content-Length")
	h.Del("Content-Digest")
	h.Del("Repr-Digest")
	h.Del("Content-MD5")
	if tag := h.Get("ETag"); tag != "" && !strings.HasPrefix(tag, "W/") {
		h.Set("ETag", "W/"+tag)
	}
	res.Header = h
	res.Body = body
	return len(body), nil
}

// EncodedHTTPBody appends a contiguous or chunked body directly onto the outbound RPC JSON line.
func EncodedHTTPBody(req assistantwire.HTTPRequest, size int, chunks iter.Seq[[]byte]) any {
	body := req.Body
	if size == 0 {
		return req
	}
	req.Body = nil
	head, err := rpc.Marshal(req)
	if err != nil {
		return req
	}
	head = head[:len(head)-1]
	const mid, tail = `,"body":"`, `"}`
	return rpc.Appended{
		Size: len(head) + len(mid) + base64.StdEncoding.EncodedLen(size) + len(tail),
		Append: func(b []byte) []byte {
			b = append(append(b, head...), mid...)
			if chunks == nil {
				b = base64.StdEncoding.AppendEncode(b, body)
			} else {
				for block := range chunks {
					b = base64.StdEncoding.AppendEncode(b, block)
				}
			}
			return append(b, tail...)
		},
	}
}

// InlineBlock is the largest base64-triplet-aligned slice within BodyChunk.
const InlineBlock = BodyChunk - BodyChunk%3

// ReadRelayBlock fills b from r until full or error/EOF.
func ReadRelayBlock(r io.Reader, b []byte) (int, error) {
	for n := 0; ; {
		m, err := r.Read(b[n:])
		n += m
		if err != nil || n == len(b) {
			return n, err
		}
	}
}

// FillRelayBytes reads into b[offset:] and falls back to ReadRelayBytes on overflow.
func FillRelayBytes(src io.Reader, b []byte, offset int, limit int64, chunks *sync.Pool, reservations chan struct{}) ([]byte, error) {
	n, err := ReadRelayBlock(src, b[offset:])
	b = b[:offset+n]
	if err == io.EOF {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	tail, err := ReadRelayBytes(src, -1, limit, chunks, reservations)
	return append(b, tail...), err
}

// ReadRelayBytes reads a relayed HTTP body while delaying large allocations until input arrives.
func ReadRelayBytes(r io.Reader, size, limit int64, chunks *sync.Pool, reservations chan struct{}) ([]byte, error) {
	if size >= 0 && size < BodyChunk {
		return FillRelayBytes(r, make([]byte, size+1), 0, limit, chunks, reservations)
	}
	first := chunks.Get().(*[BodyChunk]byte)
	n, err := ReadRelayBlock(r, first[:InlineBlock])
	if err != nil {
		defer chunks.Put(first)
		if err == io.EOF {
			err = nil
		}
		return bytes.Clone(first[:n]), err
	}
	if size >= BodyChunk && size <= limit && reservations != nil {
		select {
		case reservations <- struct{}{}:
			defer func() { <-reservations }()
			b := make([]byte, size+1)
			copy(b, first[:n])
			chunks.Put(first)
			b, err = FillRelayBytes(r, b, n, limit, chunks, reservations)
			if int64(len(b))*2 < size {
				b = bytes.Clone(b)
			}
			return b, err
		default:
		}
	}
	blocks := []*[BodyChunk]byte{first}
	total := n
	defer func() {
		for _, blk := range blocks {
			chunks.Put(blk)
		}
	}()
	for {
		blk := chunks.Get().(*[BodyChunk]byte)
		blocks = append(blocks, blk)
		m, rerr := ReadRelayBlock(r, blk[:InlineBlock])
		total += m
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			err = rerr
			break
		}
	}
	body := make([]byte, total)
	for i, blk := range blocks {
		copy(body[i*InlineBlock:], blk[:InlineBlock])
	}
	return body, err
}

// RelayUpload buffers an HTTP upload body while streaming over a WebSocket relay so a manager
// refusal can replay the full body inline without losing bytes.
type RelayUpload struct {
	body     io.ReadCloser
	reopen   func() (io.ReadCloser, error)
	size     int64
	file     *os.File
	prefix   int64
	memory   []byte
	readErr  error
	consumed int64
	reading  atomic.Bool
}

// NewRelayUpload creates a RelayUpload around a MaxBytesReader-wrapped body and optional reopen hook.
func NewRelayUpload(body io.ReadCloser, reopen func() (io.ReadCloser, error), size int64) *RelayUpload {
	return &RelayUpload{body: body, reopen: reopen, size: size}
}

func (u *RelayUpload) CanReopen() bool                 { return u.reopen != nil }
func (u *RelayUpload) Size() int64                     { return u.size }
func (u *RelayUpload) Reading() bool                   { return u.reading.Load() }
func (u *RelayUpload) SetReading(v bool)               { u.reading.Store(v) }
func (u *RelayUpload) ReadErr() error                  { return u.readErr }
func (u *RelayUpload) UsedMemorySpool() bool           { return len(u.memory) != 0 }
func (u *RelayUpload) SetFile(f *os.File) *RelayUpload { u.file = f; return u }
func (u *RelayUpload) Retain(b []byte)                 { RetainSpool(u.file, &u.prefix, &u.memory, b) }

// Close closes any temporary spool file opened during Pump.
func (u *RelayUpload) Close() {
	if u.file != nil {
		_ = u.file.Close()
		u.file = nil
	}
}

// Pump streams the request body over c while retaining bytes for potential inline replay.
func (u *RelayUpload) Pump(ctx context.Context, c *websocket.Conn, timer *time.Timer, budget time.Duration, chunk []byte, openSpool func() (*os.File, error)) bool {
	defer c.CloseNow()
	ctx = c.CloseRead(ctx)
	if ctx.Err() != nil {
		return false
	}
	if u.reopen == nil && openSpool != nil {
		u.file, _ = openSpool()
	}
	var onChunk func([]byte)
	if u.reopen == nil {
		onChunk = u.Retain
	}
	var completed bool
	u.consumed, completed, u.readErr = PumpRelayUpload(ctx, c, u.body, u.size, timer, budget, chunk, ReadRelayBlock, u.reading.Store, onChunk)
	return completed
}

// Replay reconstructs the full request body from reopen or the retained spool/memory prefix.
func (u *RelayUpload) Replay(ctx context.Context, w http.ResponseWriter, limit int64, readBytes func(io.Reader, int64) ([]byte, error)) ([]byte, error) {
	if u.reopen != nil && u.consumed != 0 {
		b, err := u.reopen()
		if err != nil {
			return nil, err
		}
		defer b.Close()
		defer OnCancel(ctx, func() { _ = b.Close() })()
		return readBytes(http.MaxBytesReader(w, b, limit), u.size)
	}
	var src io.Reader = u.body
	if len(u.memory) != 0 {
		src = io.MultiReader(bytes.NewReader(u.memory), src)
	}
	if u.file != nil {
		src = io.MultiReader(io.NewSectionReader(u.file, 0, u.prefix), src)
	}
	return readBytes(src, u.size)
}

type seenEntry[T any] struct {
	mu      sync.Mutex
	pending bool
	where   *T
	gen     uint64
}

// SeenTracker serializes latest per-identity presence persistence across reconnects and quiesce windows.
type SeenTracker[T any] struct {
	mu      sync.Mutex
	entries map[string]*seenEntry[T]
}

// Record queues the latest presence snapshot for id and flushes it using persist unless quiesced.
func (s *SeenTracker[T]) Record(
	ctx context.Context,
	id string,
	where *T,
	beginOrDefer func(func()) bool,
	end func(),
	persist func(context.Context, string, *T) error,
	logf func(string, ...any),
) {
	if persist == nil {
		return
	}
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[string]*seenEntry[T])
	}
	e := s.entries[id]
	if e == nil {
		e = &seenEntry[T]{}
		s.entries[id] = e
	}
	if where != nil {
		cp := *where
		where = &cp
	}
	e.where = where
	e.pending = true
	e.gen++
	wantGen := e.gen
	s.mu.Unlock()
	s.flushEntry(ctx, id, e, wantGen, beginOrDefer, end, persist, logf)
}

func (s *SeenTracker[T]) flushEntry(
	ctx context.Context,
	id string,
	e *seenEntry[T],
	wantGen uint64,
	beginOrDefer func(func()) bool,
	end func(),
	persist func(context.Context, string, *T) error,
	logf func(string, ...any),
) {
	e.mu.Lock()
	defer e.mu.Unlock()
	first := true
	for {
		s.mu.Lock()
		if !e.pending {
			s.mu.Unlock()
			return
		}
		where, gen := e.where, e.gen
		e.pending = false
		s.mu.Unlock()
		if !beginOrDefer(func() {
			s.mu.Lock()
			if e.gen == gen {
				e.pending = true
			}
			s.mu.Unlock()
		}) {
			return
		}
		useCaller := first && wantGen != 0 && gen == wantGen && ctx != nil && ctx.Err() == nil
		first = false
		wctx := ctx
		var cancel context.CancelFunc
		if !useCaller {
			wctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		}
		if err := persist(wctx, id, where); err != nil && logf != nil {
			logf("bus: [%s] roster: %v", id, err)
		}
		if cancel != nil {
			cancel()
		}
		end()
	}
}

// Resume flushes all deferred entries after quiesce ends.
func (s *SeenTracker[T]) Resume(
	spawn func(func()),
	beginOrDefer func(func()) bool,
	end func(),
	persist func(context.Context, string, *T) error,
	logf func(string, ...any),
) {
	if persist == nil {
		return
	}
	s.mu.Lock()
	var todo map[string]*seenEntry[T]
	for id, e := range s.entries {
		if e.pending {
			if todo == nil {
				todo = make(map[string]*seenEntry[T])
			}
			todo[id] = e
		}
	}
	s.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	spawn(func() {
		for id, e := range todo {
			s.flushEntry(nil, id, e, 0, beginOrDefer, end, persist, logf)
		}
	})
}

// LockEntry locks the serialization mutex for id's entry and returns its unlock function (for tests).
func (s *SeenTracker[T]) LockEntry(id string) func() {
	s.mu.Lock()
	e := s.entries[id]
	s.mu.Unlock()
	if e == nil {
		return func() {}
	}
	e.mu.Lock()
	return e.mu.Unlock
}

// Gen returns the current coalesced generation counter for id (0 if unseen).
func (s *SeenTracker[T]) Gen(id string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[id]; e != nil {
		return e.gen
	}
	return 0
}

// RosterSender coalesces numbered roster notifications without blocking the bus reader.
type RosterSender[T any] struct {
	mu      sync.Mutex
	want    uint64
	sent    uint64
	list    []T
	sending bool
}

// Send schedules delivery of gen/list if gen is newer than the last queued generation.
func (r *RosterSender[T]) Send(ctx context.Context, gen uint64, list []T, notify func(context.Context, string, any) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen <= r.want {
		return
	}
	r.want, r.list = gen, list
	if !r.sending {
		r.sending = true
		go r.run(cmp.Or(ctx, context.Background()), notify)
	}
}

func (r *RosterSender[T]) run(ctx context.Context, notify func(context.Context, string, any) error) {
	r.mu.Lock()
	for r.sent < r.want && ctx.Err() == nil {
		r.sent = r.want
		list := r.list
		r.mu.Unlock()
		err := notify(ctx, "managers", map[string]any{"managers": list})
		r.mu.Lock()
		if err != nil {
			break
		}
	}
	r.sending = false
	r.mu.Unlock()
}

// Idle reports whether the roster sender has drained all queued lists and is not currently sending.
func (r *RosterSender[T]) Idle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.sending
}

// WrapBusCallError translates low-level rpc transport errors into errDropped / errOffline while preserving
// caller-cancel markers for cancellable methods.
func WrapBusCallError(ctx context.Context, id, method string, err error, cancellable bool, errDropped, errOffline error) error {
	switch {
	case errors.Is(err, rpc.ErrDropped):
		if cause := ctx.Err(); cause != nil && errors.Is(err, cause) {
			if cancellable {
				return err
			}
			return errors.Join(errDropped, err)
		}
		return errDropped
	case errors.Is(err, rpc.ErrClosed), errors.Is(err, rpc.ErrSuspended):
		return errOffline
	}
	return err
}
