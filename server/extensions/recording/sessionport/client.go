package sessionport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Paths on the host seam. They mirror extmgr/session_bridge.go's mux.
const (
	pathTurnSent         = "/session/turn/sent"
	pathTurnUnsent       = "/session/turn/unsent"
	pathTurnStopped      = "/session/turn/stopped"
	pathTurnRunning      = "/session/turn/running"
	pathTurnAgentRunning = "/session/turn/agent-running"
	pathJustMeMark       = "/session/justme/mark"
	pathJustMeRollback   = "/session/justme/rollback"
	pathJustMeRelease    = "/session/justme/release"
	pathGuestOf          = "/session/guest/of"
	pathRoomOf           = "/session/room/of"
	pathGuestSetRoom     = "/session/guest/set-room"
	pathGuestDrop        = "/session/guest/drop"
	pathIsRoom           = "/session/room/is"
)

const (
	defaultDialTimeout    = 5 * time.Second
	defaultCallTimeout    = 15 * time.Second
	justMeRollbackTimeout = 3 * time.Second
	maxResponseBytes      = 1 << 20
)

// Error is a classified session-seam failure. Its fields are unexported; use
// Status/Code or the predicate methods.
type Error struct {
	status  int
	code    string
	message string
	cause   error
}

func (e *Error) Error() string {
	if e.code != "" {
		return fmt.Sprintf("sessionport: %s: %s", e.code, e.message)
	}
	if e.cause != nil {
		return "sessionport: " + e.cause.Error()
	}
	return "sessionport: request failed"
}

// Unwrap exposes a transport or encoding cause.
func (e *Error) Unwrap() error { return e.cause }

// Status returns the HTTP status the host answered with (0 for transport
// errors).
func (e *Error) Status() int { return e.status }

// Code returns the host's stable error code, when one was sent.
func (e *Error) Code() string { return e.code }

// Unauthorized reports a missing, wrong, revoked or rotated instance token.
func (e *Error) Unauthorized() bool { return e.status == http.StatusUnauthorized }

// NotFound reports an unknown rollback mark.
func (e *Error) NotFound() bool { return e.status == http.StatusNotFound }

// AsError returns the *Error if err is one.
func AsError(err error) *Error {
	var se *Error
	if errors.As(err, &se) {
		return se
	}
	return nil
}

// Option customizes a Client.
type Option func(*clientConfig)

type clientConfig struct {
	dialTimeout time.Duration
	callTimeout time.Duration
}

// WithDialTimeout bounds the local Unix socket connect; non-positive keeps the
// default.
func WithDialTimeout(d time.Duration) Option {
	return func(c *clientConfig) {
		if d > 0 {
			c.dialTimeout = d
		}
	}
}

// WithCallTimeout bounds one request, including calls whose Port method has no
// context; non-positive keeps the default.
func WithCallTimeout(d time.Duration) Option {
	return func(c *clientConfig) {
		if d > 0 {
			c.callTimeout = d
		}
	}
}

const bridgeHost = "persona-session-bridge"

// Client is a connection-free handle to the host session seam. It is safe for
// concurrent use; every call opens its own HTTP request over the Unix socket.
type Client struct {
	socketPath string
	token      string
	callWait   time.Duration
	http       *http.Client
}

var _ Port = (*Client)(nil)

// NewClient validates the explicit per-run grant and builds a client dialing
// socketPath with token.
func NewClient(socketPath, token string, opts ...Option) (*Client, error) {
	if socketPath == "" || token == "" {
		return nil, ErrConfigMissing
	}
	cfg := clientConfig{dialTimeout: defaultDialTimeout, callTimeout: defaultCallTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	dial := (&net.Dialer{Timeout: cfg.dialTimeout}).DialContext
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, "unix", socketPath)
		},
	}
	return &Client{
		socketPath: socketPath,
		token:      token,
		callWait:   cfg.callTimeout,
		http:       &http.Client{Transport: transport, Timeout: cfg.callTimeout},
	}, nil
}

// Close releases idle connections.
func (c *Client) Close() error {
	c.http.CloseIdleConnections()
	return nil
}

func (c *Client) call(ctx context.Context, path string, request, response any) error {
	var body io.Reader
	if request != nil {
		raw, err := json.Marshal(request)
		if err != nil {
			return &Error{cause: err}
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+bridgeHost+path, body)
	if err != nil {
		return &Error{cause: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if request != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return &Error{cause: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return decodeError(res)
	}
	if response == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return &Error{cause: err}
	}
	if len(raw) > maxResponseBytes {
		return &Error{message: "session response exceeds 1 MiB"}
	}
	if err := json.Unmarshal(raw, response); err != nil {
		return &Error{cause: fmt.Errorf("decode response: %w", err)}
	}
	return nil
}

func decodeError(res *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var doc struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &doc)
	return &Error{status: res.StatusCode, code: doc.Error, message: doc.Message}
}

type machineRequest struct {
	Machine string `json:"machine"`
	Session string `json:"session"`
}

type turnSentRequest struct {
	Machine string `json:"machine"`
	Session string `json:"session"`
	Domain  string `json:"domain"`
	Persona bool   `json:"persona"`
}

type turnUnsentRequest struct {
	Machine string    `json:"machine"`
	Session string    `json:"session"`
	At      time.Time `json:"at"`
}

type turnStoppedRequest struct {
	Machine       string    `json:"machine"`
	Session       string    `json:"session"`
	StoppedAt     time.Time `json:"stopped_at"`
	StoppedStatus string    `json:"stopped_status"`
	Restarted     bool      `json:"restarted"`
}

type agentRunningRequest struct {
	Machine string `json:"machine"`
}

type justMeRollbackRequest struct {
	MarkID string `json:"mark_id"`
}

type guestSetRoomRequest struct {
	Machine string   `json:"machine"`
	ID      string   `json:"id"`
	Domain  string   `json:"domain"`
	Tools   []string `json:"tools,omitempty"`
}

type guestDropRequest struct {
	ID string `json:"id"`
}

type isRoomRequest struct {
	Session string `json:"session"`
}

type turnSentResponse struct {
	At time.Time `json:"at"`
}

type stoppedResponse struct {
	Stopped bool `json:"stopped"`
}

type runningResponse struct {
	Running bool `json:"running"`
}

type guestOfResponse struct {
	Tools []string `json:"tools"`
	Guest bool     `json:"guest"`
}

type roomOfResponse struct {
	Room  string `json:"room"`
	Found bool   `json:"found"`
}

type isRoomResponse struct {
	IsRoom bool `json:"is_room"`
}

type justMeMarkResponse struct {
	MarkID string `json:"mark_id"`
}

// SessionTurnSent marks a meeting batch about to start and returns the Core
// mark time.
func (c *Client) SessionTurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	var out turnSentResponse
	err := c.call(ctx, pathTurnSent, turnSentRequest{
		Machine: machine, Session: session, Domain: domain, Persona: persona,
	}, &out)
	return out.At, err
}

// SessionTurnUnsent takes back an unstarted mark. The Port signature has no
// error return, so a failed best-effort revocation is simply not confirmed.
func (c *Client) SessionTurnUnsent(machine, session string, at time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), c.callWait)
	defer cancel()
	_ = c.call(ctx, pathTurnUnsent, turnUnsentRequest{Machine: machine, Session: session, At: at}, nil)
}

// SessionTurnStopped applies a stopped session row and reports whether a turn
// ended. A failed read/write answers false.
func (c *Client) SessionTurnStopped(machine, session string, stoppedAt time.Time, stoppedStatus string, restarted bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), c.callWait)
	defer cancel()
	var out stoppedResponse
	if err := c.call(ctx, pathTurnStopped, turnStoppedRequest{
		Machine: machine, Session: session, StoppedAt: stoppedAt,
		StoppedStatus: stoppedStatus, Restarted: restarted,
	}, &out); err != nil {
		return false
	}
	return out.Stopped
}

// SessionTurnRunning reports whether a meeting turn may be open.
func (c *Client) SessionTurnRunning(ctx context.Context, machine, session string) (bool, error) {
	var out runningResponse
	if err := c.call(ctx, pathTurnRunning, machineRequest{Machine: machine, Session: session}, &out); err != nil {
		return false, err
	}
	return out.Running, nil
}

// SessionTurnAgentRunning reports whether an open non-Persona Agent turn runs
// on machine.
func (c *Client) SessionTurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	var out runningResponse
	if err := c.call(ctx, pathTurnAgentRunning, agentRunningRequest{Machine: machine}, &out); err != nil {
		return false, err
	}
	return out.Running, nil
}

// SessionJustMeMark asks the Core for a provisional Just-me mark. The returned
// closure rolls it back at most once; a failed mark is a no-op closure because
// the Port surface cannot return an error here.
func (c *Client) SessionJustMeMark(machine, session string) func() {
	rollback, _ := c.SessionJustMeMarkLease(machine, session)
	return rollback
}

// SessionJustMeMarkChecked asks the Core for a provisional Just-me mark and
// returns its handle. Unlike the Port compatibility method, it preserves the
// host's authorization, not-found and availability classification.
func (c *Client) SessionJustMeMarkChecked(ctx context.Context, machine, session string) (string, error) {
	var out justMeMarkResponse
	if err := c.call(ctx, pathJustMeMark, machineRequest{Machine: machine, Session: session}, &out); err != nil {
		return "", err
	}
	if out.MarkID == "" {
		return "", &Error{code: "invalid_response", message: "host returned an empty mark id"}
	}
	return out.MarkID, nil
}

// SessionJustMeRollbackChecked revokes an undelivered mark. The explicit error
// lets the caller fail closed instead of leaving a provisional turn behind
// silently.
func (c *Client) SessionJustMeRollbackChecked(ctx context.Context, markID string) error {
	if markID == "" {
		return &Error{code: "invalid_params", message: "mark id is required"}
	}
	return c.call(ctx, pathJustMeRollback, justMeRollbackRequest{MarkID: markID}, nil)
}

// SessionJustMeReleaseChecked forgets a mark after its message was accepted.
func (c *Client) SessionJustMeReleaseChecked(ctx context.Context, markID string) error {
	if markID == "" {
		return &Error{code: "invalid_params", message: "mark id is required"}
	}
	return c.call(ctx, pathJustMeRelease, justMeRollbackRequest{MarkID: markID}, nil)
}

// SessionJustMeMarkLease asks the Core for a provisional Just-me mark and
// returns its rollback and release closures. Rollback undoes an undelivered
// mark; release only forgets the Core's handle after a known successful send.
// The two closures share one at-most-once gate, so whichever settles first
// wins and the other becomes a no-op. A failed mark returns two no-ops.
func (c *Client) SessionJustMeMarkLease(machine, session string) (rollback, release func()) {
	noop := func() {}
	ctx, cancel := context.WithTimeout(context.Background(), c.callWait)
	markID, err := c.SessionJustMeMarkChecked(ctx, machine, session)
	cancel()
	if err != nil {
		return noop, noop
	}
	var once sync.Once
	settle := func(path string) func() {
		return func() {
			once.Do(func() {
				ctx, cancel := context.WithTimeout(context.Background(), justMeRollbackTimeout)
				defer cancel()
				switch path {
				case pathJustMeRollback:
					_ = c.SessionJustMeRollbackChecked(ctx, markID)
				case pathJustMeRelease:
					_ = c.SessionJustMeReleaseChecked(ctx, markID)
				}
			})
		}
	}
	return settle(pathJustMeRollback), settle(pathJustMeRelease)
}

// GuestOf reports machine's session is a guest and returns its tools.
func (c *Client) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	var out guestOfResponse
	if err := c.call(ctx, pathGuestOf, machineRequest{Machine: machine, Session: session}, &out); err != nil {
		return nil, false, err
	}
	return out.Tools, out.Guest, nil
}

// RoomOf returns the recording whose room machine's session is.
func (c *Client) RoomOf(ctx context.Context, machine, session string) (string, bool, error) {
	var out roomOfResponse
	if err := c.call(ctx, pathRoomOf, machineRequest{Machine: machine, Session: session}, &out); err != nil {
		return "", false, err
	}
	return out.Room, out.Found, nil
}

// GuestSetRoom registers machine's session as a room for domain.
func (c *Client) GuestSetRoom(ctx context.Context, machine, id, domain string, tools ...string) error {
	return c.call(ctx, pathGuestSetRoom, guestSetRoomRequest{
		Machine: machine, ID: id, Domain: domain, Tools: tools,
	}, nil)
}

// GuestDrop forgets a guest or room conversation.
func (c *Client) GuestDrop(ctx context.Context, id string) error {
	return c.call(ctx, pathGuestDrop, guestDropRequest{ID: id}, nil)
}

// IsRoom reports whether session is a meeting room on any machine. A failed
// read conservatively answers false, matching the in-process adapter's
// "what cannot be told is no room" contract.
func (c *Client) IsRoom(session string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), c.callWait)
	defer cancel()
	var out isRoomResponse
	if err := c.call(ctx, pathIsRoom, isRoomRequest{Session: session}, &out); err != nil {
		return false
	}
	return out.IsRoom
}
