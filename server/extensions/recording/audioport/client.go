package audioport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ErrConfigMissing says the host did not grant a socket path or token.
var ErrConfigMissing = errors.New("audioport: host did not grant an audio bridge socket and token")

// Classification kinds are untyped constants: the domain ratchet counts named
// primitive types in a new library package, and callers use the Error
// predicates rather than naming a kind.
const (
	kindUnknown = iota
	kindTransport
	kindUnauthorized
	kindReadOnly
	kindFinal
	kindExpired
	kindDeleted
	kindNotFound
	kindInvalid
	kindPersistence
)

// State is the durable coverage of one recording's audio in samples. It mirrors
// the host's kb.AudioRangeState wire document. Its fields are unexported behind
// accessors (technical IO shape); UnmarshalJSON reads the stable JSON document.
type State struct {
	spans       [][2]int64
	gaps        [][2]int64
	confirmedTo int64
	final       bool
}

// Spans returns the held sample ranges as a union.
func (s State) Spans() [][2]int64 { return s.spans }

// Gaps returns the missing sample intervals before the latest held sample.
func (s State) Gaps() [][2]int64 { return s.gaps }

// ConfirmedTo returns the end sample of the latest chunk.
func (s State) ConfirmedTo() int64 { return s.confirmedTo }

// Final reports whether the recording is locked against new writes.
func (s State) Final() bool { return s.final }

type stateWire struct {
	Spans       [][2]int64 `json:"spans"`
	Gaps        [][2]int64 `json:"gaps"`
	ConfirmedTo int64      `json:"confirmed_to"`
	Final       bool       `json:"final"`
}

// UnmarshalJSON decodes the host's snake_case state document.
func (s *State) UnmarshalJSON(data []byte) error {
	var w stateWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	s.spans, s.gaps, s.confirmedTo, s.final = w.Spans, w.Gaps, w.ConfirmedTo, w.Final
	return nil
}

// Range is one bounded contiguous PCM read. PCM starts at From and covers
// [From, Next) in samples; EOF is true when no sample is held at or after From.
type Range struct {
	pcm  []byte
	from int64
	next int64
	eof  bool
}

// PCM returns the read bytes.
func (r Range) PCM() []byte { return r.pcm }

// From returns the sample offset the read starts at.
func (r Range) From() int64 { return r.from }

// Next returns the sample offset immediately after the returned bytes.
func (r Range) Next() int64 { return r.next }

// EOF reports whether no sample is held at or after From.
func (r Range) EOF() bool { return r.eof }

// Error is a classified seam failure. Its fields are unexported; classify with
// the predicate methods or AsError.
type Error struct {
	kind    int
	status  int
	code    string
	message string
	cause   error
}

func (e *Error) Error() string {
	if e.code != "" {
		return fmt.Sprintf("audioport: %s: %s", e.code, e.message)
	}
	if e.cause != nil {
		return "audioport: " + e.cause.Error()
	}
	return "audioport: request failed"
}

func (e *Error) Unwrap() error { return e.cause }

// Status returns the HTTP status the host answered with (0 for transport errors).
func (e *Error) Status() int { return e.status }

// Code returns the host's stable error code, when it sent one.
func (e *Error) Code() string { return e.code }

// Retryable reports whether the operation may be safely attempted again:
// transport failures and host persistence failures (Append/PutRange store only
// missing ranges, so a retry is idempotent).
func (e *Error) Retryable() bool {
	return e.kind == kindTransport || e.kind == kindPersistence
}

// Unauthorized reports a missing, wrong, revoked or rotated instance token.
func (e *Error) Unauthorized() bool { return e.kind == kindUnauthorized }

// ReadOnly reports the host archive is opened read-only: the write or delete
// was refused with kb_read_only and must not be retried.
func (e *Error) ReadOnly() bool { return e.kind == kindReadOnly }

// Final reports the recording is final and rejects new writes.
func (e *Error) Final() bool { return e.kind == kindFinal }

// Expired reports the audio window expired or the recording was trimmed.
func (e *Error) Expired() bool { return e.kind == kindExpired }

// Deleted reports the recording or its audio was deleted.
func (e *Error) Deleted() bool { return e.kind == kindDeleted }

// Persistence reports a host disk/sync failure that blocked confirmation.
func (e *Error) Persistence() bool { return e.kind == kindPersistence }

// AsError returns the *Error if err is one.
func AsError(err error) *Error {
	var ae *Error
	if errors.As(err, &ae) {
		return ae
	}
	return nil
}

// Option customizes a Client.
type Option func(*clientConfig)

type clientConfig struct {
	dialTimeout time.Duration
}

// WithDialTimeout bounds the local Unix socket connect; a non-positive value
// keeps the default.
func WithDialTimeout(d time.Duration) Option {
	return func(c *clientConfig) { c.dialTimeout = d }
}

// bridgeHost is the synthetic HTTP host name carried in request URLs; the
// transport ignores it and dials the granted Unix socket.
const bridgeHost = "persona-audio-bridge"

const defaultDialTimeout = 5 * time.Second

// Client is a connection-free handle to the host seam. It is safe for
// concurrent use; every call opens its own request.
type Client struct {
	socketPath  string
	token       string
	dialTimeout time.Duration
	http        *http.Client
}

// New validates the explicit grant and builds a client dialing socketPath with
// the per-run token.
func New(socketPath, token string, opts ...Option) (*Client, error) {
	if socketPath == "" || token == "" {
		return nil, ErrConfigMissing
	}
	cfg := clientConfig{dialTimeout: defaultDialTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.dialTimeout <= 0 {
		cfg.dialTimeout = defaultDialTimeout
	}
	dial := (&net.Dialer{Timeout: cfg.dialTimeout}).DialContext
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, "unix", socketPath)
		},
	}
	return &Client{
		socketPath:  socketPath,
		token:       token,
		dialTimeout: cfg.dialTimeout,
		http:        &http.Client{Transport: transport},
	}, nil
}

func (c *Client) url(path string) string { return "http://" + bridgeHost + path }

// do performs one authenticated request and returns the response. The caller
// closes the body. Transport failures are classified retryable.
func (c *Client) do(ctx context.Context, method, path, query string, body io.Reader, contentType string) (*http.Response, error) {
	u := c.url(path)
	if query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, &Error{kind: kindInvalid, cause: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, &Error{kind: kindTransport, cause: err}
	}
	return res, nil
}

// idQuery builds the canonical id/from query.
func idQuery(id string, from int64) string {
	q := url.Values{}
	q.Set("id", id)
	q.Set("from", strconv.FormatInt(from, 10))
	return q.Encode()
}

func idOnlyQuery(id string) string {
	q := url.Values{}
	q.Set("id", id)
	return q.Encode()
}

// decodeState reads a JSON state response or classifies the error body.
func decodeState(res *http.Response) (State, error) {
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return State{}, decodeError(res)
	}
	var st State
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&st); err != nil {
		return State{}, &Error{kind: kindTransport, cause: fmt.Errorf("decode state: %w", err)}
	}
	return st, nil
}

// decodeOK reads a tiny {"ok":true} response or classifies the error.
func decodeOK(res *http.Response) error {
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return decodeError(res)
	}
	return nil
}

// decodeError maps the host's JSON error document and HTTP status to a kind.
func decodeError(res *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var doc struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &doc)
	ae := &Error{status: res.StatusCode, code: doc.Error, message: doc.Message}
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		ae.kind = kindUnauthorized
	case res.StatusCode == http.StatusForbidden && doc.Error == "kb_read_only":
		ae.kind = kindReadOnly
	case res.StatusCode == http.StatusConflict && doc.Error == "final":
		ae.kind = kindFinal
	case res.StatusCode == http.StatusConflict && doc.Error == "expired":
		ae.kind = kindExpired
	case res.StatusCode == http.StatusGone:
		ae.kind = kindDeleted
	case res.StatusCode == http.StatusNotFound:
		ae.kind = kindNotFound
	case res.StatusCode == http.StatusRequestEntityTooLarge || res.StatusCode == http.StatusBadRequest:
		ae.kind = kindInvalid
	case res.StatusCode >= 500:
		if doc.Error == "persistence" {
			ae.kind = kindPersistence
		} else {
			ae.kind = kindTransport
		}
	default:
		ae.kind = kindUnknown
	}
	return ae
}

// Append streams one bounded PCM16 frame at sample from. The host stores only
// not-yet-held ranges; the returned state is not yet durably synced.
func (c *Client) Append(ctx context.Context, id string, from int64, pcm []byte) (State, error) {
	if len(pcm)%2 != 0 {
		return State{}, &Error{kind: kindInvalid, code: "invalid_request", message: "PCM must be whole 16-bit samples"}
	}
	res, err := c.do(ctx, http.MethodPost, PathAppend, idQuery(id, from), bytes.NewReader(pcm), "application/octet-stream")
	if err != nil {
		return State{}, err
	}
	return decodeState(res)
}

// Sync durably persists appended PCM and the index and returns coverage.
func (c *Client) Sync(ctx context.Context, id string) (State, error) {
	res, err := c.do(ctx, http.MethodPost, PathSync, idOnlyQuery(id), nil, "")
	if err != nil {
		return State{}, err
	}
	return decodeState(res)
}

// PutRange backfills a gap with up to 10 MiB of PCM16 at sample from and
// returns the durably synced coverage.
func (c *Client) PutRange(ctx context.Context, id string, from int64, pcm []byte) (State, error) {
	if len(pcm)%2 != 0 {
		return State{}, &Error{kind: kindInvalid, code: "invalid_request", message: "PCM must be whole 16-bit samples"}
	}
	res, err := c.do(ctx, http.MethodPost, PathPutRange, idQuery(id, from), bytes.NewReader(pcm), "application/octet-stream")
	if err != nil {
		return State{}, err
	}
	return decodeState(res)
}

// ReadRange reads up to maxBytes contiguous held PCM16 from sample from. A
// non-positive maxBytes uses DefaultReadMost. The read never crosses a hole.
func (c *Client) ReadRange(ctx context.Context, id string, from, maxBytes int64) (Range, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultReadMost
	}
	q := url.Values{}
	q.Set("id", id)
	q.Set("from", strconv.FormatInt(from, 10))
	q.Set("max_bytes", strconv.FormatInt(maxBytes, 10))
	res, err := c.do(ctx, http.MethodGet, PathRead, q.Encode(), nil, "")
	if err != nil {
		return Range{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Range{}, decodeError(res)
	}
	pcm, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+2))
	if err != nil {
		return Range{}, &Error{kind: kindTransport, cause: fmt.Errorf("read PCM: %w", err)}
	}
	r := Range{pcm: pcm}
	r.from, _ = strconv.ParseInt(res.Header.Get("X-Audio-From"), 10, 64)
	r.next, _ = strconv.ParseInt(res.Header.Get("X-Audio-Next"), 10, 64)
	r.eof = res.Header.Get("X-Audio-EOF") == "true"
	return r, nil
}

// State returns held spans, gaps and the final flag.
func (c *Client) State(ctx context.Context, id string) (State, error) {
	res, err := c.do(ctx, http.MethodGet, PathState, idOnlyQuery(id), nil, "")
	if err != nil {
		return State{}, err
	}
	return decodeState(res)
}

// MarkFinal locks the recording against new writes; reads stay allowed.
func (c *Client) MarkFinal(ctx context.Context, id string) error {
	res, err := c.do(ctx, http.MethodPost, PathFinal, idOnlyQuery(id), nil, "")
	if err != nil {
		return err
	}
	return decodeOK(res)
}

// Delete removes the recording's audio and marks it deleted.
func (c *Client) Delete(ctx context.Context, id string) error {
	res, err := c.do(ctx, http.MethodPost, PathDelete, idOnlyQuery(id), nil, "")
	if err != nil {
		return err
	}
	return decodeOK(res)
}
