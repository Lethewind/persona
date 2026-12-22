package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	maxResponseBytes = 4 << 20
	maxPageItems     = 50
	maxIDChars       = 128
	maxCursorChars   = 512
	maxTokenChars    = 4096
)

const (
	infoPingPath     = "/api/v1/info/ping"
	infoSpacesPath   = "/api/v1/info/spaces"
	infoSessionsPath = "/api/v1/info/sessions"
	infoSearchPath   = "/api/v1/info/search"
)

var (
	opaqueIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	cursorPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

var (
	errNotConfigured     = errors.New("Enkeep info is not configured; set the instance URL and info token")
	errCredential        = errors.New("Enkeep rejected the info token; replace it in extension settings")
	errScope             = errors.New("the info token does not have permission for this Enkeep information")
	errNotFound          = errors.New("the requested Enkeep information was not found or is not visible")
	errRateLimited       = errors.New("Enkeep rate limited this request; try again later")
	errUnavailable       = errors.New("Enkeep info is unavailable; try again later")
	errTimeout           = errors.New("the Enkeep info request timed out")
	errCanceled          = errors.New("the Enkeep info request was canceled")
	errRedirect          = errors.New("Enkeep returned a redirect; redirects are not followed")
	errInvalidResponse   = errors.New("Enkeep returned an invalid information response")
	errResponseLarge     = errors.New("Enkeep returned more than 4 MiB of data")
	errTooManyItems      = errors.New("Enkeep returned more than 50 items in one page")
	errRejected          = errors.New("Enkeep rejected the information request")
	errAPIValidation     = errors.New("Enkeep rejected the request parameters; check the tool arguments")
	errSearchUnavailable = errors.New("Enkeep search index is temporarily unavailable; the other Enkeep info tools remain available")
	errUpstream          = errors.New("Enkeep info is temporarily unavailable because the upstream server failed")
)

const (
	kindNotConfigured     = "not_configured"
	kindUnauthorized      = "unauthorized"
	kindForbidden         = "forbidden"
	kindNotFound          = "not_found"
	kindRateLimited       = "rate_limited"
	kindUnavailable       = "unavailable"
	kindTimeout           = "timeout"
	kindCanceled          = "canceled"
	kindRedirect          = "redirect_blocked"
	kindInvalidResponse   = "invalid_response"
	kindResponseLarge     = "response_too_large"
	kindTooManyItems      = "too_many_items"
	kindRejected          = "rejected"
	kindValidation        = "validation_error"
	kindSearchUnavailable = "search_unavailable"
	kindUpstream          = "upstream_unavailable"
	kindUnknown           = "error"
)

type retryAfterError struct {
	seconds int
}

func (e *retryAfterError) Error() string {
	return fmt.Sprintf("Enkeep rate limited this request; retry after %d seconds", e.seconds)
}

func (e *retryAfterError) Unwrap() error { return errRateLimited }

type client struct {
	base  string
	token string
	http  *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(base, "/"),
		token: token,
		http: &http.Client{
			Timeout: 30 * time.Second,
			// Never follow a redirect: the Authorization header must only go to the configured origin.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *client) ping(ctx context.Context) error {
	var data pingData
	if err := c.do(ctx, infoPingPath, nil, &data); err != nil {
		return err
	}
	if !data.OK || data.APIVersion != "1" || data.Scope != "info:read" {
		return errInvalidResponse
	}
	if data.ExpiresAt != nil && *data.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, *data.ExpiresAt); err != nil {
			return errInvalidResponse
		}
	}
	return nil
}

func (c *client) spaces(ctx context.Context, limit int, cursor string) (cursorPage[space], error) {
	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	var out cursorPage[space]
	if err := c.do(ctx, infoSpacesPath, query, &out); err != nil {
		return out, err
	}
	if err := out.validate(); err != nil {
		return cursorPage[space]{}, err
	}
	return out, nil
}

type sessionQuery struct {
	SpaceID      string
	UpdatedSince string
	Cursor       string
	Limit        int
}

func (c *client) sessions(ctx context.Context, in sessionQuery) (cursorPage[session], error) {
	query := url.Values{}
	query.Set("limit", strconv.Itoa(in.Limit))
	if in.SpaceID != "" {
		query.Set("space_id", in.SpaceID)
	}
	if in.UpdatedSince != "" {
		normalized, err := normalizeUpdatedSince(in.UpdatedSince)
		if err != nil {
			return cursorPage[session]{}, err
		}
		query.Set("updated_since", normalized)
	}
	if in.Cursor != "" {
		query.Set("cursor", in.Cursor)
	}
	var out cursorPage[session]
	if err := c.do(ctx, infoSessionsPath, query, &out); err != nil {
		return out, err
	}
	if err := out.validate(); err != nil {
		return cursorPage[session]{}, err
	}
	return out, nil
}

func (c *client) sessionMessages(ctx context.Context, sessionID string, limit int, before string) (messagesPage, error) {
	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	if before != "" {
		query.Set("before", before)
	}
	path := infoSessionsPath + "/" + url.PathEscape(sessionID) + "/messages"
	var out messagesPage
	if err := c.do(ctx, path, query, &out); err != nil {
		return out, err
	}
	if err := out.validate(sessionID); err != nil {
		return messagesPage{}, err
	}
	return out, nil
}

type searchQuery struct {
	Query     string
	SpaceID   string
	SessionID string
	Limit     int
}

func (c *client) search(ctx context.Context, in searchQuery) (searchPage, error) {
	query := url.Values{}
	query.Set("q", in.Query)
	query.Set("limit", strconv.Itoa(in.Limit))
	if in.SpaceID != "" {
		query.Set("space_id", in.SpaceID)
	}
	if in.SessionID != "" {
		query.Set("session_id", in.SessionID)
	}
	var out searchPage
	if err := c.do(ctx, infoSearchPath, query, &out); err != nil {
		return out, err
	}
	if err := out.validate(); err != nil {
		return searchPage{}, err
	}
	return out, nil
}

type responseEnvelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
}

func (c *client) do(ctx context.Context, path string, query url.Values, out any) error {
	if c == nil || c.base == "" || c.token == "" {
		return errNotConfigured
	}
	if !strings.HasPrefix(path, "/api/v1/info/") {
		return errRejected
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return errRejected
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	// The info API rejects browser context headers. A request built here never needs either.
	req.Header.Del("Cookie")
	req.Header.Del("Origin")

	res, err := c.http.Do(req)
	if err != nil {
		return mapRequestError(ctx, err)
	}
	defer res.Body.Close()

	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return mapRequestError(ctx, err)
	}
	if len(data) > maxResponseBytes {
		return errResponseLarge
	}

	errorCode := ""
	if res.StatusCode >= http.StatusBadRequest {
		var envelope struct {
			Success bool `json:"success"`
			Error   struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &envelope); err == nil && !envelope.Success {
			errorCode = envelope.Error.Code
		}
	}

	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		var envelope responseEnvelope
		if err := json.Unmarshal(data, &envelope); err != nil || !envelope.Success ||
			len(envelope.Data) == 0 || string(envelope.Data) == "null" {
			return errInvalidResponse
		}
		if out != nil {
			if err := json.Unmarshal(envelope.Data, out); err != nil {
				return errInvalidResponse
			}
		}
		return nil
	case res.StatusCode == http.StatusUnauthorized:
		return errCredential
	case res.StatusCode == http.StatusForbidden:
		return errScope
	case res.StatusCode == http.StatusNotFound:
		return errNotFound
	case res.StatusCode == http.StatusBadRequest && path == infoSearchPath &&
		errorCode == "VALIDATION_ERROR":
		return errAPIValidation
	case res.StatusCode == http.StatusRequestTimeout:
		return errTimeout
	case res.StatusCode == http.StatusTooManyRequests:
		return rateLimitError(res)
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return errRedirect
	case res.StatusCode == http.StatusServiceUnavailable && path == infoSearchPath &&
		errorCode == "INFO_SEARCH_UNAVAILABLE":
		return errSearchUnavailable
	case res.StatusCode >= 500:
		return errUpstream
	default:
		return errRejected
	}
}

func rateLimitError(res *http.Response) error {
	raw := strings.TrimSpace(res.Header.Get("Retry-After"))
	if raw == "" {
		return errRateLimited
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 1 || seconds > 86400 {
		return errRateLimited
	}
	return &retryAfterError{seconds: seconds}
}

func mapRequestError(ctx context.Context, err error) error {
	if ctx != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errTimeout
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return errCanceled
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errTimeout
	}
	if errors.Is(err, context.Canceled) {
		return errCanceled
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errTimeout
	}
	return errUnavailable
}

func errorKind(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errNotConfigured):
		return kindNotConfigured
	case errors.Is(err, errCredential):
		return kindUnauthorized
	case errors.Is(err, errScope):
		return kindForbidden
	case errors.Is(err, errNotFound):
		return kindNotFound
	case errors.Is(err, errRateLimited):
		return kindRateLimited
	case errors.Is(err, errUnavailable):
		return kindUnavailable
	case errors.Is(err, errTimeout):
		return kindTimeout
	case errors.Is(err, errCanceled):
		return kindCanceled
	case errors.Is(err, errRedirect):
		return kindRedirect
	case errors.Is(err, errInvalidResponse):
		return kindInvalidResponse
	case errors.Is(err, errResponseLarge):
		return kindResponseLarge
	case errors.Is(err, errTooManyItems):
		return kindTooManyItems
	case errors.Is(err, errRejected):
		return kindRejected
	case errors.Is(err, errAPIValidation):
		return kindValidation
	case errors.Is(err, errSearchUnavailable):
		return kindSearchUnavailable
	case errors.Is(err, errUpstream):
		return kindUpstream
	default:
		return kindUnknown
	}
}

func instanceURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" || len(value) > 2048 || hasSpaceOrControl(value) {
		return "", errors.New("instance_url must be one clean absolute HTTPS address")
	}
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.RawPath != "" {
		return "", errors.New("instance_url must be a clean absolute address without credentials, query or fragment")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && isLoopbackHost(u.Hostname())) {
		return "", errors.New("instance_url requires HTTPS except for a loopback HTTP instance")
	}
	if hasDotPathSegment(u.Path) || strings.ContainsAny(u.Path, "\\\x00") {
		return "", errors.New("instance_url contains an unsupported path")
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func hasDotPathSegment(value string) bool {
	for _, segment := range strings.Split(value, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

func hasSpaceOrControl(value string) bool {
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func validToken(value string) bool {
	if value == "" || len(value) > maxTokenChars {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validOpaqueID(value string) bool {
	return value != "" && len(value) <= maxIDChars && opaqueIDPattern.MatchString(value)
}

func validCursor(value string) bool {
	if value == "" {
		return false
	}
	return len(value) <= maxCursorChars && cursorPattern.MatchString(value)
}

func normalizeUpdatedSince(value string) (string, error) {
	if value == "" {
		return "", errors.New("updated_since must be an RFC 3339 timestamp")
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		date, dateErr := time.Parse("2006-01-02", value)
		if dateErr != nil {
			return "", errors.New("updated_since must be an RFC 3339 timestamp")
		}
		t = date
	}
	return t.UTC().Format(time.RFC3339Nano), nil
}
