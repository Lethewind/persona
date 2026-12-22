package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	defaultTasksBase         = "https://tasks.googleapis.com/tasks/v1"
	googleTasksAPILibraryURL = "https://console.cloud.google.com/apis/library/tasks.googleapis.com"
)

var (
	reGoogleSecret = regexp.MustCompile(`GOCSPX-[A-Za-z0-9_-]+`)
	reGoogleAccess = regexp.MustCompile(`ya29\.[A-Za-z0-9._-]+`)
	reGoogleRefr   = regexp.MustCompile(`1//[A-Za-z0-9._-]+`)
	reBearerTok    = regexp.MustCompile(`(?i)Bearer\s+[^\s"']+`)
)

type googleAPIError struct {
	Source        string // "Google Tasks API" or "Google OAuth"
	HTTPStatus    int
	Status        string
	Reason        string
	Message       string
	ActivationURL string
	Sentinel      error
}

func (e *googleAPIError) Error() string {
	src := e.Source
	if src == "" {
		src = "Google Tasks API"
	}
	tag := fmt.Sprintf("HTTP %d", e.HTTPStatus)
	if e.Reason != "" {
		tag += ", " + e.Reason
	} else if e.Status != "" {
		tag += ", " + e.Status
	}
	if e.Message != "" {
		return fmt.Sprintf("%s (%s): %s", src, tag, e.Message)
	}
	return fmt.Sprintf("%s (%s)", src, tag)
}

func (e *googleAPIError) Unwrap() error {
	return e.Sentinel
}

func sanitizeErrorText(raw string, secrets ...string) string {
	s := raw
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	s = reGoogleSecret.ReplaceAllString(s, "[REDACTED]")
	s = reGoogleAccess.ReplaceAllString(s, "[REDACTED]")
	s = reGoogleRefr.ReplaceAllString(s, "[REDACTED]")
	s = reBearerTok.ReplaceAllString(s, "Bearer [REDACTED]")
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	return clipText(s, 300)
}

func isSafeGoogleConsoleURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 512 || strings.ContainsAny(raw, " \t\r\n<>\"'") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "console.cloud.google.com") || u.User != nil {
		return false
	}
	return true
}

func extractSafeConsoleURL(text string) string {
	for _, field := range strings.Fields(text) {
		cand := strings.Trim(field, ".,;:()[]{}<>\"'")
		if isSafeGoogleConsoleURL(cand) {
			return cand
		}
	}
	return ""
}

func parseGoogleAPIError(statusCode int, body []byte, secrets ...string) error {
	var env struct {
		Error json.RawMessage `json:"error"`
	}
	var status, reason, msg, activationURL string
	var reasons []string

	if len(body) > 0 && json.Unmarshal(body, &env) == nil && len(env.Error) > 0 {
		var errStr string
		if json.Unmarshal(env.Error, &errStr) == nil {
			msg = errStr
		} else {
			var errObj struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
				Status  string `json:"status"`
				Errors  []struct {
					Reason  string `json:"reason"`
					Domain  string `json:"domain"`
					Message string `json:"message"`
				} `json:"errors"`
				Details []struct {
					Type     string            `json:"@type"`
					Reason   string            `json:"reason"`
					Domain   string            `json:"domain"`
					Metadata map[string]string `json:"metadata"`
					Links    []struct {
						Description string `json:"description"`
						URL         string `json:"url"`
					} `json:"links"`
				} `json:"details"`
			}
			if json.Unmarshal(env.Error, &errObj) == nil {
				status = strings.TrimSpace(errObj.Status)
				msg = strings.TrimSpace(errObj.Message)
				for _, d := range errObj.Details {
					if r := strings.TrimSpace(d.Reason); r != "" {
						reasons = append(reasons, r)
					}
					if activationURL == "" && d.Metadata != nil {
						if cand := strings.TrimSpace(d.Metadata["activationUrl"]); isSafeGoogleConsoleURL(cand) {
							activationURL = cand
						}
					}
					if activationURL == "" {
						for _, lk := range d.Links {
							if cand := strings.TrimSpace(lk.URL); isSafeGoogleConsoleURL(cand) {
								activationURL = cand
								break
							}
						}
					}
				}
				for _, e := range errObj.Errors {
					if r := strings.TrimSpace(e.Reason); r != "" {
						reasons = append(reasons, r)
					}
					if msg == "" && strings.TrimSpace(e.Message) != "" {
						msg = strings.TrimSpace(e.Message)
					}
				}
			}
		}
	}

	if activationURL == "" && msg != "" {
		activationURL = extractSafeConsoleURL(msg)
	}

	hasReason := func(targets ...string) (string, bool) {
		for _, got := range reasons {
			for _, want := range targets {
				if strings.EqualFold(got, want) {
					return got, true
				}
			}
		}
		return "", false
	}

	var sentinel error
	switch statusCode {
	case http.StatusUnauthorized:
		sentinel = errAuth
		if len(reasons) > 0 {
			reason = reasons[0]
		}
	case http.StatusForbidden:
		lowerMsg := strings.ToLower(msg)
		if r, ok := hasReason("SERVICE_DISABLED", "accessNotConfigured"); ok {
			reason = r
			sentinel = errServiceDisabled
		} else if strings.Contains(lowerMsg, "has not been used in project") || strings.Contains(lowerMsg, "api has not been enabled") || strings.Contains(lowerMsg, "service_disabled") {
			reason = "SERVICE_DISABLED"
			sentinel = errServiceDisabled
		} else if r, ok := hasReason("ACCESS_TOKEN_SCOPE_INSUFFICIENT", "insufficientPermissions", "insufficient_scope", "insufficient_authentication_scopes"); ok {
			reason = r
			sentinel = errInsufficientScope
		} else if r, ok := hasReason("rateLimitExceeded", "userRateLimitExceeded", "quotaExceeded"); ok {
			reason = r
			sentinel = errRateLimited
		} else {
			if len(reasons) > 0 {
				reason = reasons[0]
			}
			sentinel = errForbidden
		}
	case http.StatusNotFound:
		sentinel = errNotFound
		if len(reasons) > 0 {
			reason = reasons[0]
		}
	case http.StatusTooManyRequests:
		sentinel = errRateLimited
		if len(reasons) > 0 {
			reason = reasons[0]
		}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		sentinel = errBadRequest
		if len(reasons) > 0 {
			reason = reasons[0]
		}
	default:
		if len(reasons) > 0 {
			reason = reasons[0]
		}
	}

	return &googleAPIError{
		Source:        "Google Tasks API",
		HTTPStatus:    statusCode,
		Status:        sanitizeErrorText(status, secrets...),
		Reason:        sanitizeErrorText(reason, secrets...),
		Message:       sanitizeErrorText(msg, secrets...),
		ActivationURL: activationURL,
		Sentinel:      sentinel,
	}
}

func parseGoogleOAuthError(statusCode int, body []byte, secrets ...string) error {
	var parsed struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	var reason, msg string
	if len(body) > 0 && json.Unmarshal(body, &parsed) == nil {
		reason = strings.TrimSpace(parsed.Error)
		msg = strings.TrimSpace(parsed.ErrorDescription)
	}
	var sentinel error
	switch statusCode {
	case http.StatusTooManyRequests:
		sentinel = errRateLimited
	case http.StatusBadRequest, http.StatusUnauthorized:
		sentinel = errAuth
	case http.StatusForbidden:
		switch strings.ToLower(reason) {
		case "invalid_grant", "invalid_client", "unauthorized_client", "invalid_token":
			sentinel = errAuth
		default:
			sentinel = errForbidden
		}
	}
	return &googleAPIError{
		Source:     "Google OAuth",
		HTTPStatus: statusCode,
		Reason:     sanitizeErrorText(reason, secrets...),
		Message:    sanitizeErrorText(msg, secrets...),
		Sentinel:   sentinel,
	}
}

type client struct {
	base string
	auth *tokenSource
	http *http.Client
}

func newClient(base string, auth *tokenSource) *client {
	if strings.TrimSpace(base) == "" {
		base = defaultTasksBase
	}
	httpClient := &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &client{
		base: strings.TrimRight(base, "/"),
		auth: auth,
		http: httpClient,
	}
}

func (c *client) configured() bool {
	return c.auth != nil && c.auth.configured()
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if !c.configured() {
		return errNotConfigured
	}
	var payload []byte
	if in != nil {
		var err error
		payload, err = json.Marshal(in)
		if err != nil {
			return err
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := c.auth.token(ctx)
		if err != nil {
			return err
		}
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
		if err != nil {
			return errUnavailable
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if len(query) > 0 {
			req.URL.RawQuery = query.Encode()
		}
		res, err := c.http.Do(req)
		if err != nil {
			return errUnavailable
		}
		data, readErr := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
		res.Body.Close()
		if readErr != nil {
			return errUnavailable
		}
		if len(data) > 4<<20 {
			return errors.New("Google Tasks returned an oversized response")
		}
		if res.StatusCode == http.StatusUnauthorized {
			c.auth.invalidate(tok)
			if attempt == 0 {
				continue
			}
			return parseGoogleAPIError(res.StatusCode, data, c.auth.secretValues(tok)...)
		}
		switch res.StatusCode {
		case http.StatusOK, http.StatusCreated:
			if out == nil || len(data) == 0 {
				return nil
			}
			if err := json.Unmarshal(data, out); err != nil {
				return errors.New("Google Tasks returned invalid JSON")
			}
			return nil
		case http.StatusNoContent:
			return nil
		case http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests, http.StatusBadRequest, http.StatusUnprocessableEntity:
			return parseGoogleAPIError(res.StatusCode, data, c.auth.secretValues(tok)...)
		default:
			return parseGoogleAPIError(res.StatusCode, data, c.auth.secretValues(tok)...)
		}
	}
	return errAuth
}

func (c *client) probeTasksAPI(ctx context.Context) error {
	var resp struct {
		Items []taskList `json:"items"`
	}
	return c.do(ctx, http.MethodGet, "/users/@me/lists", url.Values{"maxResults": {"1"}}, nil, &resp)
}

func (c *client) listTaskLists(ctx context.Context) ([]taskList, error) {
	var out []taskList
	pageToken := ""
	seen := map[string]bool{}
	for n := 0; n < 6; n++ {
		q := url.Values{"maxResults": {"100"}}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		var resp struct {
			Items         []taskList `json:"items"`
			NextPageToken string     `json:"nextPageToken"`
		}
		if err := c.do(ctx, http.MethodGet, "/users/@me/lists", q, nil, &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Items...)
		if resp.NextPageToken == "" || len(resp.Items) == 0 {
			break
		}
		if seen[resp.NextPageToken] {
			return nil, errors.New("Google Tasks repeated its pagination token")
		}
		seen[resp.NextPageToken] = true
		pageToken = resp.NextPageToken
	}
	return out, nil
}

func (c *client) listTasks(ctx context.Context, tasklistID string, showCompleted bool, pages int) ([]task, error) {
	items, _, err := c.listTasksWithMore(ctx, tasklistID, showCompleted, pages)
	return items, err
}

func (c *client) listTasksWithMore(ctx context.Context, tasklistID string, showCompleted bool, pages int) ([]task, bool, error) {
	if tasklistID == "" {
		tasklistID = "@default"
	}
	var out []task
	pageToken := ""
	seen := map[string]bool{}
	maxPages := max(1, min(pages, 6))
	truncated := false
	for n := 0; n < maxPages; n++ {
		q := url.Values{"maxResults": {"100"}}
		if showCompleted {
			q.Set("showCompleted", "true")
			q.Set("showHidden", "true")
		} else {
			q.Set("showCompleted", "false")
		}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		var resp struct {
			Items         []task `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		path := "/lists/" + url.PathEscape(tasklistID) + "/tasks"
		if err := c.do(ctx, http.MethodGet, path, q, nil, &resp); err != nil {
			return nil, false, err
		}
		for i := range resp.Items {
			resp.Items[i].TaskListID = tasklistID
		}
		out = append(out, resp.Items...)
		if resp.NextPageToken == "" || len(resp.Items) == 0 {
			break
		}
		if seen[resp.NextPageToken] {
			return nil, false, errors.New("Google Tasks repeated its pagination token")
		}
		seen[resp.NextPageToken] = true
		pageToken = resp.NextPageToken
		if n == maxPages-1 {
			truncated = true
		}
	}
	return out, truncated, nil
}

func (c *client) getTask(ctx context.Context, tasklistID, taskID string) (task, error) {
	if tasklistID == "" {
		tasklistID = "@default"
	}
	var item task
	path := "/lists/" + url.PathEscape(tasklistID) + "/tasks/" + url.PathEscape(taskID)
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &item); err != nil {
		return task{}, err
	}
	item.TaskListID = resolveTaskListID(tasklistID, item.SelfLink)
	return item, nil
}

func (c *client) createTask(ctx context.Context, tasklistID string, body map[string]any, parent, previous string) (task, error) {
	if tasklistID == "" {
		tasklistID = "@default"
	}
	q := url.Values{}
	if parent != "" {
		q.Set("parent", parent)
	}
	if previous != "" {
		q.Set("previous", previous)
	}
	var item task
	path := "/lists/" + url.PathEscape(tasklistID) + "/tasks"
	if err := c.do(ctx, http.MethodPost, path, q, body, &item); err != nil {
		return task{}, err
	}
	item.TaskListID = resolveTaskListID(tasklistID, item.SelfLink)
	return item, nil
}

func (c *client) patchTask(ctx context.Context, tasklistID, taskID string, patch map[string]any) (task, error) {
	if tasklistID == "" {
		tasklistID = "@default"
	}
	var item task
	path := "/lists/" + url.PathEscape(tasklistID) + "/tasks/" + url.PathEscape(taskID)
	if err := c.do(ctx, http.MethodPatch, path, nil, patch, &item); err != nil {
		return task{}, err
	}
	item.TaskListID = resolveTaskListID(tasklistID, item.SelfLink)
	return item, nil
}

func (c *client) moveTask(ctx context.Context, tasklistID, taskID, parent, previous, destinationTasklist string) (task, error) {
	if tasklistID == "" {
		tasklistID = "@default"
	}
	q := url.Values{}
	if parent != "" {
		q.Set("parent", parent)
	}
	if previous != "" {
		q.Set("previous", previous)
	}
	if destinationTasklist != "" {
		q.Set("destinationTasklist", destinationTasklist)
	}
	var item task
	path := "/lists/" + url.PathEscape(tasklistID) + "/tasks/" + url.PathEscape(taskID) + "/move"
	if err := c.do(ctx, http.MethodPost, path, q, nil, &item); err != nil {
		return task{}, err
	}
	targetList := tasklistID
	if destinationTasklist != "" {
		targetList = destinationTasklist
	}
	item.TaskListID = resolveTaskListID(targetList, item.SelfLink)
	return item, nil
}

func (c *client) deleteTask(ctx context.Context, tasklistID, taskID string) error {
	if tasklistID == "" {
		tasklistID = "@default"
	}
	path := "/lists/" + url.PathEscape(tasklistID) + "/tasks/" + url.PathEscape(taskID)
	return c.do(ctx, http.MethodDelete, path, nil, nil, nil)
}
