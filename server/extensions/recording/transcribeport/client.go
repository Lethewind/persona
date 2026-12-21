// Package transcribeport is the recording standard extension's strongly typed
// client for the host's runtime-instance-scoped transcription stream seam
// (Wave C2c, Tracking #36339).
//
// The host (personad's extension manager) runs a local Unix socket and grants
// each authorized recording extension run one high-entropy bearer token bound
// to that run instance. The host resolves the owner's selected transcription
// provider and its pinned installation, then proxies the frozen
// sdk/go/wire transcription protocol — GET /transcription/{cid}/info and the
// /transcription/{cid}/ws job socket — so the extension never sees a provider
// credential and cannot name a provider itself.
//
// This package imports only the public Go SDK and the standard library (plus
// the same WebSocket library the hub uses): it must never import
// server/internal. It is the extension-side half of the seam; the host half is
// server/internal/extmgr's transcription bridge.
//
//persona:layer library
package transcribeport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Environment variables the host injects into one authorized recording run.
// They are the only way the extension learns where the seam is; the token is
// per run instance and is revoked when the run exits or is replaced.
const (
	EnvSocket = "PERSONA_TRANSCRIPTION_BRIDGE_SOCKET"
	EnvToken  = "PERSONA_TRANSCRIPTION_BRIDGE_TOKEN"
)

// Paths on the host seam. They mirror the transcription point's own paths so
// the frame contract is identical end to end; the host maps them onto the
// owner's selected provider contribution.
const (
	PathInfo = "/transcription/info"
	PathWS   = "/transcription/ws"
)

// bridgeHost is the synthetic HTTP host name carried in the request URLs. The
// transport ignores it and dials the granted Unix socket.
const bridgeHost = "persona-transcription-bridge"

// writeWait bounds one frame write, matching the hub's job client.
const writeWait = 10 * time.Second

// ErrConfigMissing says the host did not grant a socket path or token.
var ErrConfigMissing = errors.New("transcribeport: host did not grant a bridge socket and token")

// defaultDialTimeout bounds the local socket connect when no option sets one.
const defaultDialTimeout = 5 * time.Second

// Option customizes a Client.
type Option func(*clientConfig)

// clientConfig holds the optional connection settings. It stays unexported with
// unexported fields: this technical client carries no domain record.
type clientConfig struct {
	dialTimeout time.Duration
}

// WithDialTimeout bounds the local Unix socket connect; a non-positive value
// keeps the default.
func WithDialTimeout(d time.Duration) Option {
	return func(c *clientConfig) { c.dialTimeout = d }
}

// Client is a connection-free handle to the host seam. It is safe for
// concurrent use: Info and Dial open independent sessions.
type Client struct {
	socketPath  string
	token       string
	dialTimeout time.Duration
	http        *http.Client
}

// New validates the explicit grant and builds a client that dials socketPath
// with the per-run token. The socket path and token come from the host grant
// (environment variables in production, see FromEnv).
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

// FromEnv builds the client from the host-injected environment. It returns
// ErrConfigMissing when the host has not granted the seam (for example a run
// started outside the controlled wiring).
func FromEnv() (*Client, error) {
	return New(envOr(EnvSocket), envOr(EnvToken))
}

// Info asks the host for the selected provider's /info. The host performs the
// user-choice and installation-identity checks before answering.
func (c *Client) Info(ctx context.Context) (wire.TranscriptionInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+bridgeHost+PathInfo, nil)
	if err != nil {
		return wire.TranscriptionInfo{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return wire.TranscriptionInfo{}, fmt.Errorf("transcribeport: info: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return wire.TranscriptionInfo{}, &HTTPStatusError{statusCode: res.StatusCode, status: res.Status}
	}
	var info wire.TranscriptionInfo
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&info); err != nil {
		return wire.TranscriptionInfo{}, fmt.Errorf("transcribeport: info decode: %w", err)
	}
	return info, nil
}

// Dial opens one long transcription stream. The returned Session is bound to
// this call and must be closed to release the host's upstream job.
func (c *Client) Dial(ctx context.Context) (*Session, error) {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+c.token)
	conn, res, err := websocket.Dial(ctx, "ws://"+bridgeHost+PathWS, &websocket.DialOptions{
		HTTPClient: c.http,
		HTTPHeader: headers,
	})
	if err != nil {
		if res != nil {
			return nil, &HandshakeError{statusCode: res.StatusCode, status: res.Status, err: err}
		}
		return nil, fmt.Errorf("transcribeport: dial: %w", err)
	}
	conn.SetReadLimit(1 << 20) // transcriptionReadMost
	return &Session{conn: conn}, nil
}

// HTTPStatusError is a non-200 answer to the Info request. Its fields are
// unexported; read the status through the package StatusCode helper.
type HTTPStatusError struct {
	statusCode int
	status     string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("transcribeport: info answered %s", e.status)
}

// StatusCode reports the HTTP status behind this error.
func (e *HTTPStatusError) StatusCode() int { return e.statusCode }

// HandshakeError is a refused WebSocket handshake (the host's 401/403/503).
type HandshakeError struct {
	statusCode int
	status     string
	err        error
}

func (e *HandshakeError) Error() string {
	return fmt.Sprintf("transcribeport: stream refused with %s", e.status)
}

func (e *HandshakeError) Unwrap() error { return e.err }

// StatusCode reports the HTTP status behind this handshake refusal.
func (e *HandshakeError) StatusCode() int { return e.statusCode }

// StatusCode reports the HTTP status behind an auth/provider refusal, or 0.
func StatusCode(err error) int {
	var he *HandshakeError
	if errors.As(err, &he) {
		return he.statusCode
	}
	var se *HTTPStatusError
	if errors.As(err, &se) {
		return se.statusCode
	}
	return 0
}
