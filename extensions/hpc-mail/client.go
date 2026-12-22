package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	userAgent        = "Persona-HPC-Mail/0.1.0"
	maxJSONBytes     = 4 * 1024 * 1024
	maxErrorBytes    = 8192
	maxRetryAfterCap = 5 * time.Minute
)

var (
	errNotConfigured = errors.New("HPC Mail base_url and api_key must be configured")
	errUnauthorized  = errors.New("HPC Mail API key was rejected or revoked")
	errForbidden     = errors.New("HPC Mail API key lacks required permission or scope")
	errNotFound      = errors.New("HPC Mail message or attachment was not found")
	errEdgeBlocked   = errors.New("HPC Mail returned a non-JSON response (possible edge or proxy challenge)")
	errTooLarge      = errors.New("HPC Mail attachment exceeds the configured max_attachment_bytes limit")
)

type rateLimitError struct {
	Message    string
	RetryAfter time.Duration
	RequestID  string
}

func (e *rateLimitError) Error() string {
	if e.RequestID != "" {
		return fmt.Sprintf("%s (requestId=%s)", e.Message, e.RequestID)
	}
	return e.Message
}

type apiError struct {
	Status    int
	Code      string
	Message   string
	Fix       string
	RequestID string
}

func (e *apiError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = fmt.Sprintf("HPC Mail returned HTTP %d", e.Status)
	}
	if e.Code != "" {
		msg = fmt.Sprintf("%s: %s", e.Code, msg)
	}
	if e.Fix != "" {
		msg += " | fix: " + e.Fix
	}
	if e.RequestID != "" {
		msg += " (requestId=" + e.RequestID + ")"
	}
	return msg
}

type hpcClient struct {
	baseURL            string
	apiKey             string
	http               *http.Client
	attPreFinalizeHook func()
}

func newHPCClient(baseURL, apiKey string, customHTTP *http.Client) *hpcClient {
	hc := customHTTP
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		hc = &http.Client{
			Transport: tr,
			Timeout:   65 * time.Second,
			// Never follow redirects automatically so Bearer credentials and request paths cannot cross origins.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	} else {
		cp := *hc
		cp.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		if cp.Timeout == 0 {
			cp.Timeout = 65 * time.Second
		}
		hc = &cp
	}
	return &hpcClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		apiKey:  strings.TrimSpace(apiKey),
		http:    hc,
	}
}

func (c *hpcClient) configured() bool {
	return c != nil && c.baseURL != "" && c.apiKey != ""
}

func (c *hpcClient) getJSON(ctx context.Context, path string, query url.Values, ifNoneMatch string, out any) (etag string, notModified bool, err error) {
	if !c.configured() {
		return "", false, errNotConfigured
	}
	reqURL := c.baseURL + "/v1" + path
	if len(query) > 0 {
		reqURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", false, errors.New(redactSecrets(err.Error(), c.apiKey))
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return "", false, errors.New(redactSecrets(err.Error(), c.apiKey))
	}
	defer res.Body.Close()

	if res.StatusCode == http.StatusNotModified {
		return res.Header.Get("ETag"), true, nil
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return "", false, fmt.Errorf("HPC Mail refused unexpected redirect (HTTP %d)", res.StatusCode)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", false, c.decodeError(res)
	}
	ct := strings.ToLower(res.Header.Get("Content-Type"))
	if !strings.Contains(ct, "application/json") {
		return "", false, errEdgeBlocked
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxJSONBytes+1))
	if err != nil {
		return "", false, errors.New(redactSecrets(err.Error(), c.apiKey))
	}
	if len(body) > maxJSONBytes {
		return "", false, errors.New("HPC Mail JSON response exceeded 4 MiB limit")
	}
	if err := json.Unmarshal(body, out); err != nil {
		return "", false, errors.New(redactSecrets("invalid HPC Mail JSON response: "+err.Error(), c.apiKey))
	}
	return res.Header.Get("ETag"), false, nil
}

func (c *hpcClient) decodeError(res *http.Response) error {
	reqID := clipText(redactSecrets(strings.TrimSpace(res.Header.Get("X-Request-ID")), c.apiKey), 120)
	ct := strings.ToLower(res.Header.Get("Content-Type"))

	statusFallback := func(reason string) error {
		switch res.StatusCode {
		case http.StatusUnauthorized:
			if reqID != "" {
				return fmt.Errorf("%w (%s, requestId=%s)", errUnauthorized, reason, reqID)
			}
			return fmt.Errorf("%w (%s)", errUnauthorized, reason)
		case http.StatusForbidden:
			if reqID != "" {
				return fmt.Errorf("%w (%s, requestId=%s)", errForbidden, reason, reqID)
			}
			return fmt.Errorf("%w (%s)", errForbidden, reason)
		case http.StatusNotFound:
			return fmt.Errorf("%w (%s, requestId=%s)", errNotFound, reason, reqID)
		case http.StatusTooManyRequests:
			return &rateLimitError{
				Message:    fmt.Sprintf("HPC Mail rate limited (%s)", reason),
				RetryAfter: parseRateLimitWait(res),
				RequestID:  reqID,
			}
		default:
			if !strings.Contains(ct, "application/json") {
				return fmt.Errorf("%w (HTTP %d)", errEdgeBlocked, res.StatusCode)
			}
			return fmt.Errorf("HPC Mail HTTP %d: %s (requestId=%s)", res.StatusCode, reason, reqID)
		}
	}

	if !strings.Contains(ct, "application/json") {
		return statusFallback("non-JSON response")
	}

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxErrorBytes+1))
	if err != nil {
		return statusFallback("error body read failed")
	}
	if len(raw) > maxErrorBytes {
		return statusFallback("oversized error body")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return statusFallback("empty error body")
	}
	var env errorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return statusFallback("malformed error JSON")
	}
	if env.RequestID != "" {
		reqID = clipText(redactSecrets(strings.TrimSpace(env.RequestID), c.apiKey), 120)
	}
	code := clipText(redactSecrets(strings.TrimSpace(env.Error.Code), c.apiKey), 80)
	msg := clipText(redactSecrets(strings.TrimSpace(env.Error.Message), c.apiKey), 400)
	fix := clipText(redactSecrets(strings.TrimSpace(env.Error.Fix), c.apiKey), 300)

	switch res.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s (requestId=%s)", errUnauthorized, msg, reqID)
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s%s (requestId=%s)", errForbidden, msg, formatFix(fix), reqID)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s (requestId=%s)", errNotFound, msg, reqID)
	case http.StatusTooManyRequests:
		return &rateLimitError{
			Message:    msg,
			RetryAfter: parseRateLimitWait(res),
			RequestID:  reqID,
		}
	default:
		return &apiError{
			Status:    res.StatusCode,
			Code:      code,
			Message:   msg,
			Fix:       fix,
			RequestID: reqID,
		}
	}
}

func formatFix(fix string) string {
	if fix == "" {
		return ""
	}
	return " | fix: " + fix
}

func parseRateLimitWait(res *http.Response) time.Duration {
	if raw := strings.TrimSpace(res.Header.Get("Retry-After")); raw != "" {
		if secs, err := strconv.ParseInt(raw, 10, 64); err == nil && secs > 0 {
			d := time.Duration(secs) * time.Second
			if d > maxRetryAfterCap {
				return maxRetryAfterCap
			}
			return d
		}
		if ts, err := http.ParseTime(raw); err == nil {
			d := time.Until(ts)
			if d < time.Second {
				d = time.Second
			}
			if d > maxRetryAfterCap {
				d = maxRetryAfterCap
			}
			return d
		}
	}
	if raw := strings.TrimSpace(res.Header.Get("X-RateLimit-Reset")); raw != "" {
		if unixSec, err := strconv.ParseInt(raw, 10, 64); err == nil {
			d := time.Until(time.Unix(unixSec, 0)) + time.Second
			if d < time.Second {
				d = 5 * time.Second
			}
			if d > maxRetryAfterCap {
				d = maxRetryAfterCap
			}
			return d
		}
	}
	return 15 * time.Second
}

func (c *hpcClient) getMe(ctx context.Context) (meData, error) {
	var env apiEnvelope[meData]
	_, _, err := c.getJSON(ctx, "/me", nil, "", &env)
	return env.Data, err
}

func (c *hpcClient) listOwnedMailboxes(ctx context.Context, q, domain string) ([]mailbox, error) {
	return c.listMailboxEndpoint(ctx, "/mailboxes", q, domain)
}

func (c *hpcClient) listSharedMailboxes(ctx context.Context, q, domain string) ([]mailbox, error) {
	return c.listMailboxEndpoint(ctx, "/mailboxes/shared", q, domain)
}

func (c *hpcClient) listMailboxEndpoint(ctx context.Context, path, q, domain string) ([]mailbox, error) {
	query := url.Values{}
	if strings.TrimSpace(q) != "" {
		query.Set("q", strings.TrimSpace(q))
	}
	if strings.TrimSpace(domain) != "" {
		query.Set("domain", strings.TrimSpace(domain))
	}
	var env apiEnvelope[[]mailbox]
	_, _, err := c.getJSON(ctx, path, query, "", &env)
	return env.Data, err
}

func (c *hpcClient) listMessages(ctx context.Context, in listMessagesQuery) (messagePage, error) {
	q := url.Values{}
	if in.Direction != "" {
		q.Set("direction", in.Direction)
	}
	if in.Address != "" {
		q.Set("address", in.Address)
	}
	if in.Domain != "" {
		q.Set("domain", in.Domain)
	}
	if in.Query != "" {
		q.Set("q", in.Query)
	}
	if in.From != "" {
		q.Set("from", in.From)
	}
	if in.To != "" {
		q.Set("to", in.To)
	}
	if in.Since != "" {
		q.Set("since", in.Since)
	}
	if in.Until != "" {
		q.Set("until", in.Until)
	}
	if in.UnreadOnly {
		q.Set("unread", "1")
	}
	if in.StarredOnly {
		q.Set("starred", "1")
	}
	if in.TrashOnly {
		q.Set("trash", "1")
	}
	if in.HasCode {
		q.Set("hasCode", "1")
	}
	if in.HasAttachments {
		q.Set("hasAttachments", "1")
	}
	if in.HasAfterID {
		q.Set("afterId", strconv.FormatInt(in.AfterID, 10))
	}
	if in.Cursor != "" {
		q.Set("cursor", in.Cursor)
	}
	if in.Limit > 0 {
		q.Set("limit", strconv.Itoa(in.Limit))
	}
	var env apiEnvelope[messagePage]
	_, _, err := c.getJSON(ctx, "/messages", q, "", &env)
	return env.Data, err
}

func (c *hpcClient) waitMessage(ctx context.Context, afterID int64, timeoutSec int, addresses []string, domain string, includeBody bool) (waitResult, error) {
	q := url.Values{}
	q.Set("afterId", strconv.FormatInt(afterID, 10))
	q.Set("timeout", strconv.Itoa(timeoutSec))
	if len(addresses) > 0 {
		q.Set("address", strings.Join(addresses, ","))
	}
	if domain != "" {
		q.Set("domain", domain)
	}
	if includeBody {
		q.Set("include", "body")
	}
	var env apiEnvelope[waitResult]
	_, _, err := c.getJSON(ctx, "/messages/wait", q, "", &env)
	return env.Data, err
}

func (c *hpcClient) getMessage(ctx context.Context, id int64, ifNoneMatch string) (messageDetail, bool, error) {
	var env apiEnvelope[messageDetail]
	etag, notMod, err := c.getJSON(ctx, fmt.Sprintf("/messages/%d", id), nil, ifNoneMatch, &env)
	if err != nil {
		return messageDetail{}, false, err
	}
	if notMod {
		return messageDetail{ETag: etag}, true, nil
	}
	env.Data.ETag = etag
	return env.Data, false, nil
}

func (c *hpcClient) getThread(ctx context.Context, id int64) (threadResult, error) {
	var env apiEnvelope[threadResult]
	_, _, err := c.getJSON(ctx, fmt.Sprintf("/messages/%d/thread", id), nil, "", &env)
	return env.Data, err
}

// downloadAttachment uses atomic temp-file writes to keep partial or oversize payloads out of the target path.
func (c *hpcClient) downloadAttachment(ctx context.Context, messageID, attachmentID int64, destPath string, maxBytes int64) (written int64, sha256Hex string, contentType string, err error) {
	return c.downloadAttachmentGuarded(ctx, messageID, attachmentID, destPath, maxBytes, nil)
}

func (c *hpcClient) downloadAttachmentGuarded(ctx context.Context, messageID, attachmentID int64, destPath string, maxBytes int64, finalize func(func() error) error) (written int64, sha256Hex string, contentType string, err error) {
	if !c.configured() {
		return 0, "", "", errNotConfigured
	}
	reqURL := fmt.Sprintf("%s/v1/messages/%d/attachments/%d", c.baseURL, messageID, attachmentID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return 0, "", "", errors.New(redactSecrets(err.Error(), c.apiKey))
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("User-Agent", userAgent)

	res, err := c.http.Do(req)
	if err != nil {
		return 0, "", "", errors.New(redactSecrets(err.Error(), c.apiKey))
	}
	defer res.Body.Close()

	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return 0, "", "", fmt.Errorf("HPC Mail refused unexpected redirect (HTTP %d)", res.StatusCode)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return 0, "", "", c.decodeError(res)
	}
	if res.ContentLength > maxBytes {
		return 0, "", "", fmt.Errorf("%w (%d > %d)", errTooLarge, res.ContentLength, maxBytes)
	}

	tmp, err := os.CreateTemp(filepathDir(destPath), ".hpc-att-*")
	if err != nil {
		return 0, "", "", err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		return 0, "", "", err
	}
	hasher := sha256.New()
	limited := io.LimitReader(res.Body, maxBytes+1)
	n, err := io.Copy(io.MultiWriter(tmp, hasher), limited)
	if err != nil {
		return 0, "", "", errors.New(redactSecrets(err.Error(), c.apiKey))
	}
	if n > maxBytes {
		return 0, "", "", fmt.Errorf("%w (> %d bytes)", errTooLarge, maxBytes)
	}
	if err := tmp.Close(); err != nil {
		return 0, "", "", err
	}
	if c.attPreFinalizeHook != nil {
		c.attPreFinalizeHook()
	}
	if finalize == nil {
		finalize = func(fn func() error) error {
			if fn == nil {
				return nil
			}
			return fn()
		}
	}
	if err := finalize(func() error {
		if err := os.Rename(tmpName, destPath); err != nil {
			return err
		}
		cleanup = false
		return nil
	}); err != nil {
		return 0, "", "", err
	}
	return n, hex.EncodeToString(hasher.Sum(nil)), res.Header.Get("Content-Type"), nil
}

func filepathDir(p string) string {
	idx := strings.LastIndexAny(p, "/\\")
	if idx <= 0 {
		return "."
	}
	return p[:idx]
}

func int64String(v int64) string {
	return strconv.FormatInt(v, 10)
}
