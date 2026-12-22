package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// The apps' Sentry SDK envelopes (docs/protocol/protocol.md "Sentry SDK envelopes"): an app (the web app, the iPhone
// app) cannot reach the operator's Sentry-compatible backend, and the backend's key must not be in the app, so the
// app posts each envelope to its manager (extmgr's sdk_envelope.go), which forwards it here. Only the item types
// listed in sdkItems leave; the envelope's own dsn is dropped and the configured key goes in X-Sentry-Auth. What is in
// an item is the SDK's JSON, scrubbed by the app and again by the backend; it does not go through the OTLP egress.
//
// The backend is PERSONA_SENTRY_DSN, from the environment or the hub's "telemetry" block like the OTLP settings
// (settings.go): https://<public key>@<host>[:port][/<path>]/<project id>. Unset or not a DSN: nothing is forwarded,
// and the apps are not told to send.
const (
	envSentryDSN = "PERSONA_SENTRY_DSN"
	// EnvelopeSentMost is the most bytes one envelope may have as an app sends it (gzipped or not), EnvelopeMost once
	// decompressed, EnvelopeItemsMost the most items in it. They follow the SDKs' own ceilings: the browser SDK sends a
	// span batch when it reaches 1,000 spans or 5,000,000 estimated bytes (uncompressed where the browser cannot
	// gzip), and an on-error replay segment holds at most 20,000,000 bytes before it is gzipped. Measured on the
	// repository's mock data: a page load's span batch 448,630 bytes (20,121 gzipped), a first replay segment 617,422
	// (82,951 gzipped).
	EnvelopeSentMost  = 6 << 20
	EnvelopeMost      = 20 << 20
	EnvelopeItemsMost = 100
	envelopeTimeout   = 10 * time.Second
	tunnelClient      = "persona-tunnel/1"
	// an envelope bigger than this goes to the backend gzipped
	gzipFrom = 64 << 10
)

// sdkItems are the item types forwarded: errors, transactions and streamed spans, release health, the SDK's own
// counts of what it dropped, profiles, a session replay (the web SDK's as its event and its recording, the iPhone SDK's
// as one replay_video item holding its event, its recording and its video; masked and scrubbed by the app), and the
// SDK's own metrics (trace_metric: numbers with a name and a few attributes the SDK sets, such as the web SDK's
// back/forward cache restores). Anything else (attachments such as screenshots, feedback, logs, check-ins) is left out.
var sdkItems = map[string]bool{
	"event": true, "transaction": true, "span": true, "session": true, "sessions": true, "client_report": true,
	"profile": true, "profile_chunk": true, "replay_event": true, "replay_recording": true, "replay_video": true,
	"trace_metric": true,
}

var (
	// ErrEnvelopesOff is ForwardEnvelope's failure while no backend is configured.
	ErrEnvelopesOff = errors.New("telemetry: no Sentry-compatible backend is configured")
	// ErrBadEnvelope is ForwardEnvelope's failure for a body that is not a Sentry envelope within the limits.
	ErrBadEnvelope = errors.New("telemetry: not a Sentry envelope")
)

// tunnel is where the apps' envelopes go: the backend's envelope URL and the X-Sentry-Auth it takes.
type tunnel struct {
	url, auth string
	client    *http.Client
}

// sdkTunnel is the running program's backend for the apps' envelopes, nil while none is configured.
var sdkTunnel atomic.Pointer[tunnel]

// configureTunnel sets the backend from PERSONA_SENTRY_DSN (or takes it away).
func configureTunnel(s settings) {
	sdkTunnel.Store(tunnelOf(s(envSentryDSN)))
}

// tunnelOf is the backend dsn names: its envelope endpoint and key; nil when dsn is not an http(s) DSN with a public
// key, a host and a numeric project id.
func tunnelOf(dsn string) *tunnel {
	u, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User == nil || u.User.Username() == "" ||
		u.RawQuery != "" || u.Fragment != "" {
		return nil
	}
	dir, project := "", strings.TrimSuffix(u.Path, "/")
	if i := strings.LastIndex(project, "/"); i >= 0 {
		dir, project = project[:i], project[i+1:]
	}
	if _, err := strconv.ParseUint(project, 10, 64); err != nil {
		return nil
	}
	endpoint := url.URL{Scheme: u.Scheme, Host: u.Host, Path: dir + "/api/" + project + "/envelope/"}
	return &tunnel{
		url:    endpoint.String(),
		auth:   "Sentry sentry_version=7, sentry_client=" + tunnelClient + ", sentry_key=" + u.User.Username(),
		client: &http.Client{Timeout: envelopeTimeout},
	}
}

// EnvelopesOn says whether a backend for the apps' envelopes is configured.
func EnvelopesOn() bool { return sdkTunnel.Load() != nil }

// backOffHeaders are the headers of the backend's answer that tell an SDK to stop sending for a while.
var backOffHeaders = []string{"Retry-After", "X-Sentry-Rate-Limits"}

// ForwardEnvelope sends body, one envelope from an app's SDK (not compressed), to the backend once the items it may
// not carry are taken out, and says how the backend answered: its status, and those of its headers that tell the SDK
// to back off (Retry-After, X-Sentry-Rate-Limits). An envelope with no item left is not sent (200). ErrEnvelopesOff
// while no backend is configured, ErrBadEnvelope for a body that is not an envelope within the limits.
func ForwardEnvelope(ctx context.Context, body []byte) (int, http.Header, error) {
	t := sdkTunnel.Load()
	if t == nil {
		return 0, nil, ErrEnvelopesOff
	}
	out, items, err := filterEnvelope(body)
	if err != nil {
		return 0, nil, err
	}
	if items == 0 {
		return http.StatusOK, http.Header{}, nil
	}
	gzipped := len(out) > gzipFrom
	if gzipped {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		if _, err := z.Write(out); err != nil {
			return 0, nil, err
		}
		if err := z.Close(); err != nil {
			return 0, nil, err
		}
		out = b.Bytes()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(out))
	if err != nil {
		return 0, nil, err
	}
	if gzipped {
		req.Header.Set("Content-Encoding", "gzip")
	}
	req.Header.Set("Content-Type", "application/x-sentry-envelope")
	req.Header.Set("X-Sentry-Auth", t.auth)
	req.Header.Set("User-Agent", tunnelClient)
	resp, err := t.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	back := http.Header{}
	for _, name := range backOffHeaders {
		if v := resp.Header.Get(name); v != "" {
			back.Set(name, v)
		}
	}
	return resp.StatusCode, back, nil
}

// filterEnvelope is body with its header's dsn taken out and only the items of the types in sdkItems, and how many
// items it keeps. An envelope is a JSON header line, then items: a JSON header line with the item's type and, when
// it has one, its length in bytes, and the payload (that many bytes, or up to the end of the line).
func filterEnvelope(body []byte) ([]byte, int, error) {
	if len(body) == 0 || len(body) > EnvelopeMost {
		return nil, 0, ErrBadEnvelope
	}
	line, rest := cutLine(body)
	var header map[string]json.RawMessage
	if json.Unmarshal(line, &header) != nil || header == nil {
		return nil, 0, ErrBadEnvelope
	}
	delete(header, "dsn")
	head, err := json.Marshal(header)
	if err != nil {
		return nil, 0, ErrBadEnvelope
	}
	out := append(head, '\n')
	kept, seen := 0, 0
	for len(rest) > 0 {
		var itemLine []byte
		if itemLine, rest = cutLine(rest); len(bytes.TrimSpace(itemLine)) == 0 {
			continue // a trailing newline
		}
		if seen++; seen > EnvelopeItemsMost {
			return nil, 0, ErrBadEnvelope
		}
		var item struct {
			Type   string `json:"type"`
			Length *int   `json:"length"`
		}
		if json.Unmarshal(itemLine, &item) != nil || item.Type == "" {
			return nil, 0, ErrBadEnvelope
		}
		var payload []byte
		if item.Length != nil {
			n := *item.Length
			if n < 0 || n > len(rest) {
				return nil, 0, ErrBadEnvelope
			}
			payload, rest = rest[:n], rest[n:]
			if len(rest) > 0 {
				if rest[0] != '\n' {
					return nil, 0, ErrBadEnvelope
				}
				rest = rest[1:]
			}
		} else {
			payload, rest = cutLine(rest)
		}
		if !sdkItems[item.Type] {
			continue
		}
		out = append(out, itemLine...)
		out = append(out, '\n')
		out = append(out, payload...)
		out = append(out, '\n')
		kept++
	}
	return out, kept, nil
}

// cutLine is b up to its first newline, and what follows the newline.
func cutLine(b []byte) ([]byte, []byte) {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		return b[:i], b[i+1:]
	}
	return b, nil
}
