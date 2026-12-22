package ark

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testKey = "sk-test-key-0123456789"

// newTestClient is a client of srv for testKey, with the requests it sent recorded.
func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, testKey, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c, srv
}

func validParams() Params {
	return Params{
		Model:      DefaultModel,
		Prompt:     "a red kite over a grey sea",
		Resolution: "720p",
		Ratio:      "16:9",
		Duration:   5,
		FPS:        24,
	}
}

func TestCreatePollSucceed(t *testing.T) {
	var (
		mu      sync.Mutex
		creates []map[string]any
		auth    string
		gets    []string
	)
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		auth = r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == tasksPath:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("create body: %v", err)
			}
			creates = append(creates, body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"cgt-1","status":"queued"}`)
		case r.Method == http.MethodGet && r.URL.Path == tasksPath+"/cgt-1":
			gets = append(gets, r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			if len(gets) == 1 {
				_, _ = io.WriteString(w, `{"id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"running"}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"succeeded","content":{"video_url":"https://tos-cn-beijing.volces.com/bucket/out.mp4?X-Tos-Signature=abc123&X-Tos-Credential=x"}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	})

	audio := true
	seed := int64(7)
	p := validParams()
	p.GenerateAudio = &audio
	p.Seed = &seed
	task, err := c.CreateTask(context.Background(), p)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.ID != "cgt-1" || task.State != StateQueued {
		t.Fatalf("created %+v", task)
	}
	if auth != "Bearer "+testKey {
		t.Fatalf("Authorization %q", auth)
	}
	if len(creates) != 1 {
		t.Fatalf("creates %d", len(creates))
	}
	body := creates[0]
	if body["model"] != DefaultModel || body["resolution"] != "720p" || body["ratio"] != "16:9" ||
		body["duration"] != float64(5) || body["generate_audio"] != true || body["seed"] != float64(7) {
		t.Fatalf("create body %#v", body)
	}
	content, _ := body["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content %#v", body["content"])
	}
	item := content[0].(map[string]any)
	if item["type"] != "text" || item["text"] != p.Prompt {
		t.Fatalf("content item %#v", item)
	}

	task, err = c.PollTask(context.Background(), "cgt-1", PollOptions{Interval: time.Millisecond, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("PollTask: %v", err)
	}
	if task.State != StateSucceeded || task.VideoURL == "" ||
		task.VideoURL != "https://tos-cn-beijing.volces.com/bucket/out.mp4?X-Tos-Signature=abc123&X-Tos-Credential=x" {
		t.Fatalf("polled %+v", task)
	}
	if len(gets) != 2 {
		t.Fatalf("gets %d", len(gets))
	}
}

func TestFailedTaskIsRedacted(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"id":"cgt-2"}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"cgt-2","status":"failed","error":{"code":"InvalidParameter","message":"the key `+testKey+` cannot read https://tos.example/v.mp4?X-Tos-Signature=SECRET"}}`)
	})
	if _, err := c.CreateTask(context.Background(), validParams()); err != nil {
		t.Fatal(err)
	}
	task, err := c.PollTask(context.Background(), "cgt-2", PollOptions{Interval: time.Millisecond, Timeout: time.Second})
	failed, ok := AsTaskFailed(err)
	if !ok || failed == nil {
		t.Fatalf("want a TaskFailedError, got %v", err)
	}
	if task == nil || task.State != StateFailed {
		t.Fatalf("task %+v", task)
	}
	if strings.Contains(failed.Message, testKey) || strings.Contains(failed.Message, "SECRET") {
		t.Fatalf("the failure leaks the key or the signed query: %q", failed.Message)
	}
	if !strings.Contains(failed.Message, "?[redacted]") || !strings.Contains(failed.Message, "[redacted-key]") {
		t.Fatalf("the failure is not redacted: %q", failed.Message)
	}
}

func TestHTTPErrors(t *testing.T) {
	cases := []struct {
		status int
		kind   Kind
	}{
		{http.StatusUnauthorized, KindAuth},
		{http.StatusForbidden, KindAuth},
		{http.StatusTooManyRequests, KindRateLimited},
		{http.StatusBadRequest, KindRequest},
		{http.StatusInternalServerError, KindServer},
		{http.StatusBadGateway, KindServer},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":{"code":"SomethingWrong","message":"refused `+testKey+` for https://api.example/x?sign=SECRET"}}`)
			})
			err := c.CheckKey(context.Background())
			e, ok := AsError(err)
			if !ok {
				t.Fatalf("want *Error, got %v", err)
			}
			if e.Kind != tc.kind || e.Status != tc.status {
				t.Fatalf("kind %s status %d, want %s %d", e.Kind, e.Status, tc.kind, tc.status)
			}
			if e.Code != "SomethingWrong" {
				t.Fatalf("code %q", e.Code)
			}
			if strings.Contains(e.Error(), testKey) || strings.Contains(e.Error(), "SECRET") {
				t.Fatalf("the error leaks: %q", e.Error())
			}
		})
	}
}

func TestMalformedJSON(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html>not json `+testKey+`</html>`)
	})
	_, err := c.CreateTask(context.Background(), validParams())
	e, ok := AsError(err)
	if !ok || e.Kind != KindMalformed {
		t.Fatalf("want KindMalformed, got %v", err)
	}
	if strings.Contains(e.Error(), testKey) || strings.Contains(e.Error(), "html") {
		t.Fatalf("the malformed answer's body is in the error: %q", e.Error())
	}
}

func TestListTasks(t *testing.T) {
	var query string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[{"id":"cgt-1","status":"queued"},{"id":"cgt-2","status":"succeeded","content":{"video_url":"https://cdn.example/v.mp4?x=1"}}],"total":2}`)
	})
	page, err := c.ListTasks(context.Background(), ListParams{PageNum: 2, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if query != "page_num=2&page_size=20" {
		t.Fatalf("query %q", query)
	}
	if page.Total != 2 || len(page.Tasks) != 2 || page.Tasks[0].State != StateQueued || page.Tasks[1].State != StateSucceeded {
		t.Fatalf("page %+v", page)
	}
	if _, err := c.ListTasks(context.Background(), ListParams{PageSize: 101}); err == nil {
		t.Fatal("a page size over 100 was accepted")
	}
}

func TestCheckKey(t *testing.T) {
	seen := ""
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		seen = r.Method + " " + r.URL.Path
		_, _ = io.WriteString(w, `{"items":[],"total":0}`)
	})
	if err := c.CheckKey(context.Background()); err != nil {
		t.Fatal(err)
	}
	if seen != "GET "+modelsPath {
		t.Fatalf("asked %q", seen)
	}
}

func TestCancellationAndTimeouts(t *testing.T) {
	// A GET that holds until its request is cancelled.
	release := make(chan struct{})
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"id":"cgt-3"}`)
			return
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	defer close(release)
	if _, err := c.CreateTask(context.Background(), validParams()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	_, err := c.PollTask(ctx, "cgt-3", PollOptions{Interval: time.Millisecond, Timeout: 5 * time.Second})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("the poll did not stop when cancelled")
	}

	// A task that never finishes runs the poll into its own deadline.
	c2, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"cgt-4","status":"running"}`)
	})
	task, err := c2.PollTask(context.Background(), "cgt-4", PollOptions{Interval: 5 * time.Millisecond, Timeout: 40 * time.Millisecond})
	timeout, ok := AsPollTimeout(err)
	if !ok {
		t.Fatalf("want a PollTimeoutError, got %v", err)
	}
	if timeout.Task == nil || timeout.Task.State != StateRunning || task == nil || task.State != StateRunning {
		t.Fatalf("timeout %+v, task %+v", timeout, task)
	}

	// A poll's own deadline bounds a slow read too: the answer cannot stretch the wait past it.
	hanging, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	began := time.Now()
	if _, err := hanging.PollTask(context.Background(), "cgt-6", PollOptions{Interval: time.Millisecond, Timeout: 40 * time.Millisecond}); err == nil {
		t.Fatal("a hanging read let the poll finish")
	} else if _, ok := AsPollTimeout(err); !ok {
		t.Fatalf("want a PollTimeoutError, got %v", err)
	}
	if took := time.Since(began); took > 500*time.Millisecond {
		t.Fatalf("the poll waited %s for a 40ms deadline", took)
	}

	// The HTTP client's own timeout is a KindTimeout, not a network error.
	slow, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	})
	slow.http = &http.Client{Timeout: 20 * time.Millisecond}
	err = slow.CheckKey(context.Background())
	e, ok := AsError(err)
	if !ok || e.Kind != KindTimeout {
		t.Fatalf("want KindTimeout, got %v", err)
	}
}

func TestParseState(t *testing.T) {
	cases := map[string]State{
		"": StateQueued, "queued": StateQueued, "RUNNING": StateRunning, "succeeded": StateSucceeded,
		"failed": StateFailed, "cancelled": StateFailed, "canceled": StateFailed, "expired": StateFailed,
	}
	for raw, want := range cases {
		got, err := ParseState(raw)
		if err != nil || got != want {
			t.Errorf("ParseState(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := ParseState("weird status <script>"); err == nil {
		t.Fatal("an unknown state was accepted")
	}
}

func TestValidationMatrix(t *testing.T) {
	audio := true
	long := strings.Repeat("字", 2001)
	seedHigh := int64(2147483648)
	seedLow := int64(-1)
	cases := []struct {
		name   string
		mutate func(*Params)
		code   string
	}{
		{"empty prompt", func(p *Params) { p.Prompt = "  " }, "prompt_empty"},
		{"long prompt", func(p *Params) { p.Prompt = long }, "prompt_too_long"},
		{"unknown model", func(p *Params) { p.Model = "doubao-seedance-9-9" }, "unknown_model"},
		{"model not in list", func(p *Params) { p.Model = "seedance-2.5" }, "unknown_model"},
		{"bad resolution", func(p *Params) { p.Resolution = "4k" }, "bad_resolution"},
		{"bad ratio", func(p *Params) { p.Ratio = "2:1" }, "bad_ratio"},
		{"duration too short", func(p *Params) { p.Duration = 3 }, "bad_duration"},
		{"duration too long", func(p *Params) { p.Duration = 31 }, "bad_duration"},
		{"2.0 duration over 15", func(p *Params) { p.Model = "doubao-seedance-2-0-260128"; p.Duration = 16 }, "bad_duration"},
		{"fps 30", func(p *Params) { p.FPS = 30 }, "bad_fps"},
		{"fps 0", func(p *Params) { p.FPS = 0 }, "bad_fps"},
		{"seed negative", func(p *Params) { p.Seed = &seedLow }, "bad_seed"},
		{"seed high", func(p *Params) { p.Seed = &seedHigh }, "bad_seed"},
		{"audio on 1.0", func(p *Params) {
			p.Model = "doubao-seedance-1-0-pro-fast-251015"
			p.Duration = 5
			p.GenerateAudio = &audio
		}, "no_audio"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := validParams()
			tc.mutate(&p)
			err := p.Validate()
			v, ok := AsValidation(err)
			if !ok || v.Code != tc.code {
				t.Fatalf("want code %q, got %v", tc.code, err)
			}
		})
	}
}

func TestEveryModelAcceptsItsDefaults(t *testing.T) {
	for _, model := range Models {
		spec := Specs[model]
		audio := true
		p := validParams()
		p.Model = model
		p.Duration = spec.MinDuration
		p.Resolution = spec.Resolutions[0]
		if spec.Audio {
			p.GenerateAudio = &audio
		}
		if err := p.Validate(); err != nil {
			t.Errorf("%s: %v", model, err)
		}
		p.Duration = spec.MaxDuration
		if err := p.Validate(); err != nil {
			t.Errorf("%s at its longest: %v", model, err)
		}
		p.Duration = spec.MinDuration
		for _, resolution := range spec.Resolutions {
			p.Resolution = resolution
			if err := p.Validate(); err != nil {
				t.Errorf("%s at %s: %v", model, resolution, err)
			}
		}
	}
	if DefaultModel != Models[0] {
		t.Fatalf("the default model %q is not the first of the allowlist", DefaultModel)
	}
	if len(Models) != 6 || len(Specs) != 6 {
		t.Fatalf("models %d, specs %d", len(Models), len(Specs))
	}
}

func TestValidateSettings(t *testing.T) {
	if err := ValidateSettings("", "", "", 5, nil); err != nil {
		t.Fatalf("the defaults were refused: %v", err)
	}
	if err := ValidateSettings("doubao-seedance-2-0-260128", "1080p", "16:9", 5, nil); err == nil {
		t.Fatal("2.0 at 1080p was accepted")
	}
	if err := ValidateSettings(DefaultModel, "720p", "16:9", 0, nil); err == nil {
		t.Fatal("a zero duration was accepted")
	}
}

func TestValidateBaseURL(t *testing.T) {
	good := map[string]string{
		"":                                   DefaultBaseURL,
		"https://ark.cn-beijing.volces.com/": "https://ark.cn-beijing.volces.com",
		"http://127.0.0.1:8080":              "http://127.0.0.1:8080",
		"http://localhost:9/":                "http://localhost:9",
		"https://ark.example/prefix":         "https://ark.example/prefix",
	}
	for raw, want := range good {
		got, err := ValidateBaseURL(raw)
		if err != nil || got != want {
			t.Errorf("ValidateBaseURL(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"http://ark.example.com", "ftp://ark.example.com", "https://user:pass@ark.example.com",
		"https://ark.example.com/?x=1", "https://ark.example.com/#frag", "not a url",
	} {
		if _, err := ValidateBaseURL(raw); err == nil {
			t.Errorf("ValidateBaseURL(%q) was accepted", raw)
		}
	}
}

func TestCheckID(t *testing.T) {
	if err := checkID("cgt-20260101_abc"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", strings.Repeat("a", 129), "../etc/passwd", "a b", "a/b", "a?b", "任务"} {
		if err := checkID(id); err == nil {
			t.Errorf("id %q was accepted", id)
		}
	}
}

func TestRedact(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain words", "plain words"},
		{testKey, "[redacted-key]"},
		{"key " + testKey + " refused", "key [redacted-key] refused"},
		{"Bearer abc.def-123", "Bearer [redacted]"},
		{"see https://tos.example/a.mp4?X-Tos-Signature=SECRET&x=1 now",
			"see https://tos.example/a.mp4?[redacted] now"},
		{"(https://tos.example/a.mp4?S=1), after", "(https://tos.example/a.mp4?[redacted]), after"},
		{"https://user:pass@tos.example/a.mp4", "https://tos.example/a.mp4"},
		{"two https://a.example/x?y=1 and http://b.example/z", "two https://a.example/x?[redacted] and http://b.example/z"},
		{"https://example.com/path#frag", "https://example.com/path?[redacted]"},
	}
	for _, tc := range cases {
		if got := Redact(tc.in, testKey); got != tc.want {
			t.Errorf("Redact(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}

func TestTaskWithoutVideoURLIsMalformed(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"cgt-5","status":"succeeded"}`)
	})
	_, err := c.GetTask(context.Background(), "cgt-5")
	e, ok := AsError(err)
	if !ok || e.Kind != KindMalformed {
		t.Fatalf("want KindMalformed, got %v", err)
	}
}
