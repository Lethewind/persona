package ark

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
	"regexp"
	"strings"
	"time"
)

// Paths of the public Ark API this client speaks.
const (
	tasksPath  = "/api/v3/contents/generations/tasks"
	modelsPath = "/api/v3/models"
)

// responseMost bounds a response body the client reads.
const responseMost = 1 << 20

// State is a task's state. The set is closed: a state the client does not know is an error, never passed on as a
// string. The service's cancelled and expired end a task as StateFailed, with its status as the message when the
// service gives no error of its own.
type State string

const (
	StateQueued    State = "queued"
	StateRunning   State = "running"
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
)

// States are the closed set, in order.
var States = []State{StateQueued, StateRunning, StateSucceeded, StateFailed}

// Terminal says whether a task in this state will not change by itself.
func (s State) Terminal() bool { return s == StateSucceeded || s == StateFailed }

// ParseState maps the service's status to State. An empty status is queued (a successful create may leave it out); an
// unknown status is an error.
func ParseState(raw string) (State, error) {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "", string(StateQueued):
		return StateQueued, nil
	case string(StateRunning):
		return StateRunning, nil
	case string(StateSucceeded):
		return StateSucceeded, nil
	case string(StateFailed), "cancelled", "canceled", "expired":
		return StateFailed, nil
	default:
		return "", &Error{Kind: KindMalformed, Message: "the service reported an unknown task status " + quoteStatus(raw)}
	}
}

// quoteStatus shows an unknown status in a bounded, printable form (it comes from the service, not from us).
func quoteStatus(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if b.Len() == 32 {
			break
		}
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "(unprintable)"
	}
	return `"` + b.String() + `"`
}

// Task is one video generation task.
type Task struct {
	ID       string
	Model    string
	State    State
	VideoURL string // succeeded only, an https URL
	// ErrorCode and ErrorMessage are the service's own, redacted; they say why a failed task failed.
	ErrorCode    string
	ErrorMessage string
	CreatedAt    int64
	UpdatedAt    int64
}

// ListParams are one page of tasks.
type ListParams struct {
	PageNum  int
	PageSize int
}

// TaskPage is a page of tasks.
type TaskPage struct {
	Tasks []Task
	Total int
}

// PollOptions bound PollTask. A zero Interval is 3 s; a zero Timeout is 3 minutes.
type PollOptions struct {
	Interval time.Duration
	Timeout  time.Duration
}

// Defaults of PollOptions.
const (
	DefaultPollInterval = 3 * time.Second
	DefaultPollTimeout  = 3 * time.Minute
)

// Kind is what kind of failure an Error is.
type Kind string

const (
	KindAuth        Kind = "auth"         // 401 or 403: the key is refused
	KindRateLimited Kind = "rate_limited" // 429: slow down
	KindRequest     Kind = "request"      // another 4xx: the request itself is refused
	KindServer      Kind = "server"       // 5xx
	KindNetwork     Kind = "network"      // the service could not be reached
	KindTimeout     Kind = "timeout"      // a request or a poll ran past its time
	KindMalformed   Kind = "malformed"    // the answer was not what the API describes
	KindTaskFailed  Kind = "task_failed"  // the task ended failed
)

// Error is a failure with a kind, a redacted message and, where there was one, the service's code.
type Error struct {
	Kind    Kind
	Status  int    // the HTTP status, 0 when no answer came
	Code    string // the service's error code, bounded and redacted
	Message string // for people; never the API key or a signed URL's query
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("ark: %s (%s): %s", e.Kind, e.Code, e.Message)
	}
	return fmt.Sprintf("ark: %s: %s", e.Kind, e.Message)
}

// TaskFailedError is a task that ended failed: its id, the service's code, and a redacted message.
type TaskFailedError struct {
	TaskID  string
	Code    string
	Message string
}

func (e *TaskFailedError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("task %s failed (%s): %s", e.TaskID, e.Code, e.Message)
	}
	return fmt.Sprintf("task %s failed: %s", e.TaskID, e.Message)
}

// PollTimeoutError is a poll that ran out of time with the task unfinished.
type PollTimeoutError struct {
	Task    *Task
	Timeout time.Duration
}

func (e *PollTimeoutError) Error() string {
	id, state := "?", "unknown"
	if e.Task != nil {
		id, state = e.Task.ID, string(e.Task.State)
	}
	return fmt.Sprintf("task %s is still %s after %s", id, state, e.Timeout)
}

// AsError returns the *Error err is, if it is one.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// AsTaskFailed returns the *TaskFailedError err is, if it is one.
func AsTaskFailed(err error) (*TaskFailedError, bool) {
	var e *TaskFailedError
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// AsPollTimeout returns the *PollTimeoutError err is, if it is one.
func AsPollTimeout(err error) (*PollTimeoutError, bool) {
	var e *PollTimeoutError
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Client talks to Ark for one API key.
type Client struct {
	base string
	key  string
	http *http.Client
}

// New is a client of baseURL for key. An empty baseURL is DefaultBaseURL. The base URL is checked: https, without
// userinfo, query or fragment; http only for a loopback host, where a test or a local mock listens.
func New(baseURL, key string, httpClient *http.Client) (*Client, error) {
	base, err := ValidateBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("ark: no API key")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &Client{base: base, key: strings.TrimSpace(key), http: httpClient}, nil
}

// BaseURL is the service the client talks to, as ValidateBaseURL left it.
func (c *Client) BaseURL() string { return c.base }

// ValidateBaseURL checks a stand-in of the service and returns it without a trailing slash.
func ValidateBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultBaseURL, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("the service URL is not an http(s) address")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("the service URL must be https (http only for a loopback stand-in)")
	}
	if u.User != nil {
		return "", errors.New("the service URL must not carry a user name or password")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the service URL must not carry a query or a fragment")
	}
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		return "", errors.New("the service URL must be https unless it is loopback")
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/"), nil
}

// loopback says whether host names this machine.
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CreateTask asks the service for a video and returns the task it made.
func (c *Client) CreateTask(ctx context.Context, p Params) (*Task, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	body := createBody{
		Model: p.Model,
		Content: []content{{
			Type: "text",
			Text: p.Prompt,
		}},
		Resolution:    p.Resolution,
		Ratio:         p.Ratio,
		Duration:      p.Duration,
		GenerateAudio: p.GenerateAudio,
		Seed:          p.Seed,
	}
	var raw apiTask
	if err := c.do(ctx, http.MethodPost, tasksPath, body, &raw); err != nil {
		return nil, err
	}
	task, err := c.task(raw)
	if err != nil {
		return nil, err
	}
	if task.ID == "" {
		return nil, &Error{Kind: KindMalformed, Message: "the service answered without a task id"}
	}
	return task, nil
}

// GetTask reads one task.
func (c *Client) GetTask(ctx context.Context, id string) (*Task, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	var raw apiTask
	if err := c.do(ctx, http.MethodGet, tasksPath+"/"+url.PathEscape(id), nil, &raw); err != nil {
		return nil, err
	}
	return c.task(raw)
}

// ListTasks reads one page of tasks.
func (c *Client) ListTasks(ctx context.Context, p ListParams) (*TaskPage, error) {
	if p.PageNum <= 0 {
		p.PageNum = 1
	}
	if p.PageSize <= 0 {
		p.PageSize = 10
	}
	if p.PageSize > 100 {
		return nil, &ValidationError{Field: "page_size", Code: "bad_page_size", Message: "page_size is 1 to 100"}
	}
	q := url.Values{}
	q.Set("page_num", fmt.Sprint(p.PageNum))
	q.Set("page_size", fmt.Sprint(p.PageSize))
	var raw apiPage
	if err := c.do(ctx, http.MethodGet, tasksPath+"?"+q.Encode(), nil, &raw); err != nil {
		return nil, err
	}
	out := &TaskPage{Total: raw.Total}
	for _, item := range raw.Items {
		task, err := c.task(item)
		if err != nil {
			return nil, err
		}
		out.Tasks = append(out.Tasks, *task)
	}
	return out, nil
}

// CheckKey asks the models endpoint whether the key works. It spends no generation quota and is what settings.check
// and the page's check use.
func (c *Client) CheckKey(ctx context.Context) error {
	var raw map[string]json.RawMessage
	if err := c.do(ctx, http.MethodGet, modelsPath, nil, &raw); err != nil {
		return err
	}
	return nil
}

// PollTask reads the task until it ends, the time runs out or ctx ends. A failed task answers a *TaskFailedError
// with the task; a task unfinished at the deadline answers a *PollTimeoutError with the last read.
func (c *Client) PollTask(ctx context.Context, id string, o PollOptions) (*Task, error) {
	if o.Interval <= 0 {
		o.Interval = DefaultPollInterval
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultPollTimeout
	}
	deadline := time.Now().Add(o.Timeout)
	var last *Task
	for {
		// Each read is bounded by the poll's own deadline too: a slow answer cannot stretch the wait past it.
		reqCtx, cancel := context.WithDeadline(ctx, deadline)
		task, err := c.GetTask(reqCtx, id)
		cancel()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return last, ctxErr
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return last, &PollTimeoutError{Task: last, Timeout: o.Timeout}
			}
			return nil, err
		}
		last = task
		switch task.State {
		case StateSucceeded:
			return task, nil
		case StateFailed:
			return task, &TaskFailedError{TaskID: task.ID, Code: task.ErrorCode, Message: task.ErrorMessage}
		}
		left := time.Until(deadline)
		if left <= 0 {
			return task, &PollTimeoutError{Task: task, Timeout: o.Timeout}
		}
		wait := min(o.Interval, left)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return task, ctx.Err()
		case <-timer.C:
		}
	}
}

// checkID refuses an id the path cannot carry.
func checkID(id string) error {
	if id == "" || len(id) > 128 {
		return &ValidationError{Field: "id", Code: "bad_id", Message: "the task id is empty or too long"}
	}
	for _, r := range id {
		if r < 'a' || r > 'z' {
			if r < 'A' || r > 'Z' {
				if r < '0' || r > '9' {
					if r != '_' && r != '-' {
						return &ValidationError{Field: "id", Code: "bad_id", Message: "the task id has characters a task id does not"}
					}
				}
			}
		}
	}
	return nil
}

type createBody struct {
	Model         string    `json:"model"`
	Content       []content `json:"content"`
	Resolution    string    `json:"resolution,omitempty"`
	Ratio         string    `json:"ratio,omitempty"`
	Duration      int       `json:"duration,omitempty"`
	GenerateAudio *bool     `json:"generate_audio,omitempty"`
	Seed          *int64    `json:"seed,omitempty"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type apiTask struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Status   string `json:"status"`
	VideoURL string `json:"video_url"`
	Content  struct {
		VideoURL string `json:"video_url"`
	} `json:"content"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	CreatedAt int64 `json:"created_at"`
	UpdatedAt int64 `json:"updated_at"`
}

type apiPage struct {
	Items []apiTask `json:"items"`
	Total int       `json:"total"`
}

// task converts one answer, checking its state and, when it succeeded, its video URL.
func (c *Client) task(raw apiTask) (*Task, error) {
	state, err := ParseState(raw.Status)
	if err != nil {
		return nil, err
	}
	t := &Task{ID: raw.ID, Model: raw.Model, State: state, CreatedAt: raw.CreatedAt, UpdatedAt: raw.UpdatedAt}
	if state == StateSucceeded {
		video := raw.Content.VideoURL
		if video == "" {
			video = raw.VideoURL
		}
		if !httpsURL(video) {
			return nil, &Error{Kind: KindMalformed, Message: "the task succeeded without an https video URL"}
		}
		t.VideoURL = video
	}
	if raw.Error != nil {
		t.ErrorCode = safeCode(raw.Error.Code)
		t.ErrorMessage = clip(Redact(raw.Error.Message, c.key), 500)
	}
	if state == StateFailed && t.ErrorMessage == "" {
		t.ErrorMessage = "the service ended the task as " + quoteStatus(raw.Status)
	}
	return t, nil
}

// httpsURL says whether raw is an absolute https URL without userinfo.
func httpsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// safeCode bounds a service error code to what can be shown.
func safeCode(code string) string {
	code = strings.TrimSpace(code)
	if len(code) > 64 {
		code = code[:64]
	}
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return ""
		}
	}
	return code
}

// do sends one request and decodes its answer. A non-2xx answer becomes an *Error with the service's own code and a
// redacted message; a body that is not JSON is KindMalformed (the body itself is never shown).
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return &Error{Kind: KindRequest, Message: "the request could not be encoded"}
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return &Error{Kind: KindRequest, Message: "the request could not be built"}
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "persona-volc-video/1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return &Error{Kind: KindTimeout, Message: "the service did not answer in time"}
		}
		return &Error{Kind: KindNetwork, Message: "the service could not be reached"}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, responseMost+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return &Error{Kind: KindNetwork, Status: res.StatusCode, Message: "the answer was cut short"}
	}
	if len(raw) > responseMost {
		return &Error{Kind: KindMalformed, Status: res.StatusCode, Message: "the answer is too large"}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return apiError(res.StatusCode, raw, c.key)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return &Error{Kind: KindMalformed, Status: res.StatusCode, Message: "the answer is not the JSON the API describes"}
		}
	}
	return nil
}

// apiError maps a non-2xx answer. The service's message is kept when it has one, redacted; the status alone otherwise.
func apiError(status int, body []byte, key string) *Error {
	kind := KindRequest
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		kind = KindAuth
	case status == http.StatusTooManyRequests:
		kind = KindRateLimited
	case status >= 500:
		kind = KindServer
	}
	var shape struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	e := &Error{Kind: kind, Status: status}
	_ = json.Unmarshal(body, &shape)
	switch {
	case shape.Error != nil:
		e.Code, e.Message = safeCode(shape.Error.Code), shape.Error.Message
	case shape.Code != "" || shape.Message != "":
		e.Code, e.Message = safeCode(shape.Code), shape.Message
	}
	e.Message = clip(Redact(e.Message, key), 500)
	if e.Message == "" {
		e.Message = defaultMessage(status)
	}
	return e
}

// defaultMessage says what a status means without the service's own words.
func defaultMessage(status int) string {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "the API key was refused"
	case status == http.StatusTooManyRequests:
		return "the service asks to slow down"
	case status >= 500:
		return "the service failed"
	}
	return fmt.Sprintf("the request was refused (HTTP %d)", status)
}

// clip cuts s to at most n characters.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

// urlPattern matches an absolute URL in a message; trailing punctuation is put back after redaction.
var (
	urlPattern    = regexp.MustCompile(`(?i)https?://[^\s"'<>\\]+`)
	bearerPattern = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`)
	trailing      = ").,;:]>}"
)

// Redact removes the API key and every URL's query and fragment from s (signed URL credentials live there). It is
// used on every message that leaves an error; nothing it returns carries the key.
func Redact(s, key string) string {
	if s == "" {
		return s
	}
	if key != "" {
		s = strings.ReplaceAll(s, key, "[redacted-key]")
	}
	s = bearerPattern.ReplaceAllString(s, "Bearer [redacted]")
	return urlPattern.ReplaceAllStringFunc(s, func(match string) string {
		end := len(match)
		for end > 0 && strings.ContainsRune(trailing, rune(match[end-1])) {
			end--
		}
		u, tail := match[:end], match[end:]
		parts, err := url.Parse(u)
		if err != nil || parts.Host == "" {
			return "[redacted-url]" + tail
		}
		safe := parts.Scheme + "://" + parts.Host + parts.Path
		if parts.RawQuery != "" || parts.Fragment != "" {
			safe += "?[redacted]"
		}
		return safe + tail
	})
}
