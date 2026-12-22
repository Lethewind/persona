package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/upgradetest"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/update"
)

func TestConversationPinsForwarding(t *testing.T) {
	hub := newTestHub(t)
	hub.store = &tokenStore{memStore: *newMemStore(), rows: map[string]db.DeviceToken{
		hashToken("pin-device"): {ID: "device-1", Role: roleFull},
		hashToken("watch"):      {ID: "device-2", Role: roleAnswer},
	}, rev: map[string]bool{}}
	requests, routes := mirrorManagerRequests(t, hub), hub.routes()
	for _, pattern := range []string{"GET /api/v1/assistant", "PUT /api/v1/assistant", "PATCH /api/v1/assistant",
		"POST /api/v1/assistant/conversations/chat/pin", "DELETE /api/v1/assistant/conversations/chat/pin", "POST /api/v1/assistant/directions/chat/end-and-pin"} {
		method, path, _ := strings.Cut(pattern, " ")
		for _, token := range []string{"pin-device", "watch"} {
			profile := path == "/api/v1/assistant"
			if profile && token == "watch" {
				continue
			}
			req := httptest.NewRequest(method, path, nil)
			req.RemoteAddr = "127.0.0.1:12345"
			req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
			req.Header.Set(assistantwire.ConversationPinsHeader, "forged")
			req.Header["x-persona-conversation-pins"] = []string{"forged", "1"}
			recorder := httptest.NewRecorder()
			routes.ServeHTTP(recorder, req)
			if token == "watch" {
				if recorder.Code != http.StatusForbidden {
					t.Fatalf("answer-only %s: %d", pattern, recorder.Code)
				}
				continue
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", pattern, recorder.Code, recorder.Body)
			}
			forwarded := soon(t, requests, pattern)
			values := http.Header(forwarded.Header).Values(assistantwire.ConversationPinsHeader)
			if forwarded.Path != path || forwarded.Method != method || (profile && !reflect.DeepEqual(values, []string{"1"})) || (!profile && len(values) != 0) {
				t.Fatalf("%s relayed as %s %s, capability %q", pattern, forwarded.Method, forwarded.Path, values)
			}
		}
	}
}

// Exercise authentication and the bus codec with in-memory tokens and an RPC pipe, without Postgres.
func TestBusForwardsTrustedDeviceActor(t *testing.T) {
	h := newTestHub(t)
	const token = "test-device-token"
	const limited = "test-answer-token"
	h.store = &tokenStore{memStore: *newMemStore(), rows: map[string]db.DeviceToken{
		hashToken(token):   {ID: "device-1", Name: "Trusted device", Role: roleFull},
		hashToken(limited): {ID: "device-2", Role: roleAnswer},
	}, rev: map[string]bool{}}
	got := mirrorManagerRequests(t, h)
	routes := h.routes()
	for _, tt := range []struct{ name, forged string }{{"device name", ""}, {"forged header", "Forged device"}} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/model-profiles/economy/apply", strings.NewReader(`{}`))
			r.RemoteAddr = "127.0.0.1:12345"
			r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Cookie": {"test-cookie=private"}}
			r.Header.Set(assistantwire.RoleHeader, roleAnswer)
			r.Header.Set(assistantwire.ExtensionHeader, "forged-extension")
			r.Header.Set(assistantwire.AdminHeader, "1")
			if tt.forged != "" {
				r.Header.Set(assistantwire.DeviceNameHeader, tt.forged)
				r.Header.Add(assistantwire.DeviceNameHeader, "Another forged device")
			}
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.Body.String() != `{"ok":true}` {
				t.Fatalf("forward: %d %s", w.Code, w.Body)
			}
			req := soon(t, got, "assistant request")
			requireThat(t, req.Method == http.MethodPost && req.Path == r.URL.Path && string(req.Body) == `{}`, "forwarded request: %+v", req)
			if req.ModeActor == nil || req.ModeActor.Kind != "device" || req.ModeActor.DeviceName != "Trusted device" {
				t.Errorf("trusted mode actor: %+v", req.ModeActor)
			}
			for name, want := range map[string]string{assistantwire.DeviceNameHeader: "Trusted device", assistantwire.RoleHeader: roleFull} {
				if values := req.Header[name]; len(values) != 1 || values[0] != want {
					t.Errorf("forwarded %s=%v want [%s]", name, values, want)
				}
			}
			for _, name := range []string{"Authorization", "Cookie", assistantwire.ExtensionHeader, assistantwire.AdminHeader} {
				if _, ok := req.Header[name]; ok {
					t.Errorf("forwarded untrusted or private header %s", name)
				}
			}

		})
	}
	for _, tt := range []struct {
		name, token string
		want        bool
	}{
		{"owner card answer", token, true},
		{"answer-only with forged fields", limited, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/test-card/resolve",
				strings.NewReader(`{"allow":false,"owner_answer":true,"owner_input":true}`))
			r.RemoteAddr = "127.0.0.1:12345"
			r.Header = http.Header{"Authorization": {"Bearer " + tt.token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Owner-Answer": {"true"}}
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("resolve: %d %s", w.Code, w.Body)
			}
			req := soon(t, got, "owner answer request")
			checkEqual(t, req.OwnerAnswer, tt.want, "typed owner provenance")
		})
	}

}

// Exercise routed manager requests, local hub routes and the offline response.
func TestBusForwardsTheAssistantRoutes(t *testing.T) {
	h, srv, _ := newBusHub(t)
	got := make(chan assistantwire.HTTPRequest, 4)
	r := helloAssistant(t, h, srv, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.MethodTools {
			return map[string]any{"tools": []any{}}, nil
		}
		var req assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &req) != nil {
			return nil, errors.New("unexpected " + method)
		}
		got <- req
		if req.Path == "/api/v1/assistant/runs" {
			return nil, &rpc.Error{Code: "boom", Message: "it failed"}
		}
		return assistantwire.HTTPResponse{Status: 201, Header: map[string][]string{"Content-Type": {"application/json"}, "X-Test": {"1"}},
			Body: []byte(`{"answered":"by the assistant"}`)}, nil
	})
	do := func(method, path, body string) (*http.Response, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		req.Header.Set(assistantwire.RoleHeader, "forged")
		req.Header.Set(assistantwire.ExtensionHeader, "forged")
		req.Header.Set(assistantwire.DeviceNameHeader, "forged")
		resp, err := http.DefaultClient.Do(req)
		requireNoError(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	resp, body := do("POST", "/api/v1/assistant/conversations/c1/route?x=1", `{"text":"你好"}`)
	if resp.StatusCode != 201 || body != `{"answered":"by the assistant"}` || resp.Header.Get("X-Test") != "1" {
		t.Fatalf("forwarded: %d %s %v", resp.StatusCode, body, resp.Header)
	}
	req := <-got
	if req.Method != "POST" || req.Path != "/api/v1/assistant/conversations/c1/route" || req.Query != "x=1" || string(req.Body) != `{"text":"你好"}` ||
		req.Header[assistantwire.RoleHeader][0] != roleFull || req.Header["Authorization"] != nil || req.Header[assistantwire.ExtensionHeader] != nil ||
		req.Header[assistantwire.DeviceNameHeader] != nil { // the hub's own token names no device
		t.Fatalf("the assistant got %+v", req)
	}
	if resp, body := do("GET", "/api/v1/assistant/runs", ""); resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "boom") {
		t.Fatalf("the assistant's error: %d %s", resp.StatusCode, body)
	}
	<-got
	if resp, body := do("GET", "/api/v1/task-plans?conversation=c1", ""); resp.StatusCode != 201 {
		t.Fatalf("pending task plans: %d %s", resp.StatusCode, body)
	}
	if req := <-got; req.Method != "GET" || req.Path != "/api/v1/task-plans" || req.Query != "conversation=c1" {
		t.Fatalf("pending task plans request reached the assistant as %+v", req)
	}
	const feedPath, feedQuery = "/api/v1/assistant/conversations/c1/feed", "plans=ref&older_cursor=a%2Bb"
	if resp, body := do("GET", feedPath+"?"+feedQuery, ""); resp.StatusCode != 201 {
		t.Fatalf("feed: %d %s", resp.StatusCode, body)
	}
	if req := <-got; req.Method != "GET" || req.Path != feedPath || req.Query != feedQuery {
		t.Fatalf("feed request reached the assistant as %+v", req)
	}
	for _, c := range [][2]string{{"POST", "/api/v1/task-plans/p1/start"}, {"GET", "/api/v1/task-trust"},
		{"DELETE", "/api/v1/task-trust"}, {"POST", "/api/v1/todos/t1/done-check"}, {"GET", "/api/v1/todos"},
		{"POST", "/api/v1/todos/t1/send-result"},
		{"POST", "/api/v1/todos/reorganize"},
		{"POST", "/api/v1/todos/decisions/batch"},
		{"POST", "/api/v1/todos/t1/blockers"},
		{"POST", "/api/v1/todos/t1/blockers/blk_1/satisfy"},
		{"POST", "/api/v1/todos/t1/backend-workspace/prepare"},
		{"POST", "/api/v1/assistant/repositories/repo_web/mirrors/node1/sync"},
		{"DELETE", "/api/v1/todos/t1/blockers/blk_1"},
		{"PUT", "/api/v1/todos/t1/spaces/m1/group/alpha"}, {"GET", "/api/v1/assistant"}, {"PUT", "/api/v1/assistant"},
		{"POST", "/api/v1/assistant/conversations"}, {"POST", "/api/v1/assistant/main/new"}, {"POST", "/api/v1/assistant/main/clear"},
		{"PATCH", "/api/v1/assistant/memory/note.md"}, {"DELETE", "/api/v1/assistant/memory/note.md"}} {
		if resp, _ := do(c[0], c[1], ""); resp.StatusCode != 201 {
			t.Fatalf("%s %s: %d", c[0], c[1], resp.StatusCode)
		}
		if req := <-got; req.Method != c[0] || req.Path != c[1] {
			t.Fatalf("%s %s reached the assistant as %s %s", c[0], c[1], req.Method, req.Path)
		}
	}
	// The hub's own routes stay the hub's.
	for _, c := range [][2]string{{"GET", "/api/v1/skills"}, {"GET", "/api/v1/machines"},
		{"GET", "/api/v1/todosx"}, {"GET", "/api/v1/assistantx"}} {
		do(c[0], c[1], "")
	}
	select {
	case req := <-got:
		t.Fatalf("forwarded %s %s", req.Method, req.Path)
	default:
	}
	// Not connected: 503 assistant_offline, the hub's own routes as before.
	_ = r.ws.CloseNow()
	eventually(t, 5*time.Second, "the assistant gone", func() bool { return h.busConnOf(busAssistant) == nil })
	resp, body = do("GET", "/api/v1/assistant/tasks", "")
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"assistant_offline"`) {
		t.Fatalf("offline: %d %s", resp.StatusCode, body)
	}
	if resp, _ := do("GET", "/api/v1/machines", ""); resp.StatusCode != 200 {
		t.Fatalf("the hub's own: %d", resp.StatusCode)
	}
}

func TestBusForwardWorkspaceTimeouts(t *testing.T) {
	mux := http.NewServeMux()
	(&Hub{}).assistantRoutesRelayed(mux)
	perRepo := repositorywire.MirrorEnsureTimeout + taskworkspace.GitTimeout + taskworkspace.ColdFetchTimeout
	prepare := repositorywire.MaxTaskRepositories*perRepo + taskworkspace.RPCTimeout + time.Minute
	for path, want := range map[string]time.Duration{
		"/api/v1/task-plans/p1/start":                                5 * time.Minute,
		"/api/v1/assistant/repositories/repo_web/mirrors/node1/sync": repositorywire.MirrorEnsureTimeout + time.Minute,
		"/api/v1/todos/t1/backend-workspace/prepare":                 prepare,
		"/api/v1/tasks/t1/backend-workspace/prepare":                 prepare,
	} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		_, pattern := mux.Handler(req)
		if pattern == "" {
			t.Fatalf("no route registered for %s", path)
		}
		checkEqual(t, relayHTTPTimeout(pattern), want, "response")
	}
}

// Only final HTTP statuses in range may carry the manager's headers and body.
func TestBusForwardRefusesAnImpossibleStatus(t *testing.T) {
	h, srv, _ := newBusHub(t)
	logs := &syncBuffer{}
	h.logger.SetOutput(logs)
	helloAssistant(t, h, srv, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.MethodTools {
			return map[string]any{"tools": []any{}}, nil
		}
		var req assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &req) != nil {
			return nil, errors.New("unexpected " + method)
		}
		q, _ := url.ParseQuery(req.Query)
		status, _ := strconv.Atoi(q.Get("s"))
		res := assistantwire.HTTPResponse{Status: status, Header: map[string][]string{"X-Manager": {"1"}}}
		if status != http.StatusNoContent {
			res.Body = []byte(`{"answered":true}`)
		}
		return res, nil
	})
	client := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	do := func(t *testing.T, path string, status int) (*http.Response, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) // a regression must not hang the run
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path+"?s="+strconv.Itoa(status), nil)
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := client.Do(req)
		requireThat(t, err == nil, "status %d: %v", status, err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		requireThat(t, err == nil, "status %d: reading the body: %v", status, err)
		return resp, string(b)
	}
	// One route the hub passes on, one whose answers it merges over the managers (mergedLists).
	for _, path := range []string{"/api/v1/assistant/runs", "/api/v1/todos"} {
		for _, s := range []int{42, 99, 101, 600, 1000} {
			t.Run(fmt.Sprintf("%s refused %d", path, s), func(t *testing.T) {
				resp, body := do(t, path, s)
				var e struct{ Error, Code, Detail string } // the status in error, or in detail under a localized error
				if resp.StatusCode != http.StatusBadGateway || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") ||
					json.Unmarshal([]byte(body), &e) != nil || !strings.Contains(e.Error+" "+e.Detail, strconv.Itoa(s)) || e.Code == "" {
					t.Fatalf("got %d %v %s, want 502 with a JSON error naming %d", resp.StatusCode, resp.Header, body, s)
				}
				if resp.Header.Get("X-Manager") != "" || strings.Contains(body, `"answered":true`) {
					t.Errorf("the manager's answer was passed on: %v %s", resp.Header, body)
				}
				if want := fmt.Sprintf("bus: [%s] http.request GET %s: answered HTTP status %d", busAssistant, path, s); !logs.WaitFor(want, 5*time.Second) {
					t.Errorf("no log %q in %q", want, logs.String())
				}
			})
		}
	}
	for _, c := range [][2]int{{0, http.StatusOK}, {http.StatusCreated, http.StatusCreated}, {http.StatusNoContent, http.StatusNoContent},
		{http.StatusNotFound, http.StatusNotFound}} {
		t.Run(fmt.Sprintf("passed %d", c[0]), func(t *testing.T) {
			resp, body := do(t, "/api/v1/assistant/runs", c[0])
			want := `{"answered":true}`
			if c[1] == http.StatusNoContent {
				want = ""
			}
			if resp.StatusCode != c[1] || body != want || resp.Header.Get("X-Manager") != "1" {
				t.Fatalf("got %d %v %q, want %d %q", resp.StatusCode, resp.Header, body, c[1], want)
			}
		})
	}
}

// Read actual bytes and propagate the same faults as the original bounded reader.
func TestReadRelayedIsReadAll(t *testing.T) {
	body := `{"prompt":"<a long message>"}`
	broken := func() io.Reader {
		return io.MultiReader(strings.NewReader(body[:9]), iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	for _, c := range []struct {
		name string
		size int64
		body func() io.Reader
	}{
		{"its length", int64(len(body)), nil},
		{"longer than said", int64(len(body)) - 7, nil},
		{"shorter than said", int64(len(body)) + 7, nil},
		{"said empty", 0, nil},
		{"empty", 0, func() io.Reader { return http.NoBody }},
		{"unknown length", -1, nil},
		{"over the limit", busHTTPLimit + 1, func() io.Reader { return &endlessBody{} }},
		{"over the limit, said within", int64(len(body)), func() io.Reader { return &endlessBody{} }},
		{"broken", int64(len(body)), broken},
		{"broken, unknown length", -1, broken},
	} {
		t.Run(c.name, func(t *testing.T) {
			read := func(relayed bool) ([]byte, string) {
				r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", nil)
				r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), c.size
				if c.body != nil {
					r.Body = io.NopCloser(c.body())
				}
				w := httptest.NewRecorder()
				if relayed {
					b, err := readRelayed(w, r)
					return b, fmt.Sprintf("%T %v", err, err)
				}
				b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, busHTTPLimit))
				return b, fmt.Sprintf("%T %v", err, err)
			}
			got, gerr := read(true)
			want, werr := read(false)
			if gerr != werr || (werr == "<nil> <nil>" && !bytes.Equal(got, want)) {
				t.Fatalf("read %d bytes, %s; io.ReadAll read %d, %s", len(got), gerr, len(want), werr)
			}
		})
	}
}

// callLineOf captures the actual encoded RPC request at the specified write limit.
func callLineOf(params any, budget int) ([]byte, error) {
	w := &lineThenClose{}
	w.p = rpc.New("h", w)
	w.p.Limits.FrameBytes = budget
	err := w.p.Call(context.Background(), assistantwire.MethodHTTP, params, nil)
	if errors.Is(err, rpc.ErrDropped) {
		err = nil
	}
	return w.line, err
}

// lineThenClose keeps the line a peer writes and closes the peer, so its Call returns without an answer.
type lineThenClose struct {
	p    *rpc.Peer
	line []byte
}

func (c *lineThenClose) Write(b []byte) (int, error) {
	c.line = append(c.line, b...)
	c.p.Close(io.EOF)
	return len(b), nil
}

// Pin appended and ordinary encodings byte-for-byte, including at the frame budget.
func TestHTTPParamsAreJSONMarshals(t *testing.T) {
	long := make([]byte, 1000)
	for i := range long {
		long[i] = byte(i * 31)
	}
	header := map[string][]string{"X-Html": {`<a href="?a=1&b=2">`}, "X-Sep": {"a\u2028b\u2029c"}, "X-Name": {"日本語 é"},
		"X-Bad": {"\xff\xfe\xc3"}, "Content-Type": {"application/json"}}
	for _, req := range []assistantwire.HTTPRequest{
		{Method: "POST", Path: "/api/v1/assistant/conversations", Header: header, Body: []byte(`{"prompt":"<&>\u2028"}`)},
		{Method: "POST", Path: "/api/v1/kb/recordings", Query: "q=<&>&x=\u2029\xff", Body: []byte{0}},
		{Method: "PUT", Path: "/p", Body: []byte{1, 2}},
		{Method: "PUT", Path: "/p", Body: []byte{1, 2, 3}},
		{Method: "PUT", Path: "/é", Header: header, Body: long},
		{Method: "GET", Path: "/p", Header: header, Body: []byte{}},
		{Method: "GET", Path: "/p"},
		{Body: []byte("x")}, // no method or path: written all the same, before the body
	} {
		want, werr := callLineOf(req, 0)
		got, err := callLineOf(encodedHTTPBody(req, nil), 0)
		if err != nil || werr != nil || !bytes.Equal(got, want) {
			t.Errorf("%s %s with %d body bytes:\n%q, %v\nwas %q, %v", req.Method, req.Path, len(req.Body), got, err, want, werr)
			continue
		}
		for _, budget := range []int{len(want), len(want) - 1} {
			got, err := callLineOf(encodedHTTPBody(req, nil), budget)
			want, werr := callLineOf(req, budget)
			if !bytes.Equal(got, want) || err != werr {
				t.Errorf("%s %s, frame budget %d: wrote %d bytes, %v; was %d, %v", req.Method, req.Path, budget, len(got), err, len(want), werr)
			}
		}
	}
}

func TestCallHTTPInlineUsesAppendedParams(t *testing.T) {
	req := assistantwire.HTTPRequest{
		Method: http.MethodPut, Path: "/example", Query: "a=1&b=2",
		Body: bytes.Repeat([]byte{0, 0xff, 0x1f}, bodyStreamMin/3+1),
	}
	wantLine, err := callLineOf(req, 0)
	requireNoError(t, err)
	caller := managerBusCaller{call: func(_ context.Context, _, method string, params, out any) error {
		if method == assistantwire.MethodHTTPStreamed {
			return &rpc.Error{Code: bus.CodeUnknownMethod}
		}
		requireThat(t, method == "http.request", "method = %q, want http.request", method)
		if _, ok := params.(rpc.Appended); !ok {
			t.Fatalf("large body sent as %T, want rpc.Appended", params)
		}
		got, err := callLineOf(params, 0)
		if err != nil || !bytes.Equal(got, wantLine) {
			t.Fatalf("appended request wrote %d bytes, %v, want the same %d wire bytes", len(got), err, len(wantLine))
		}
		*out.(*assistantwire.HTTPResponse) = assistantwire.HTTPResponse{Status: http.StatusCreated}
		return nil
	}}
	var res assistantwire.HTTPResponse
	r := httptest.NewRequest(req.Method, req.Path, bytes.NewReader(req.Body))
	err, bodyErr := newTestHub(t).relayUpload(t.Context(), caller, busAssistant, req, &res, httptest.NewRecorder(), r)
	requireNoError(t, bodyErr)
	requireThat(t, err == nil && res.Status == http.StatusCreated, "inline fallback: response %+v, error %v", res, err)
}

// The appended base64 body must remain the final optional request field.
func TestHTTPRequestBodyIsLast(t *testing.T) {
	typ := reflect.TypeFor[assistantwire.HTTPRequest]()
	last := typ.Field(typ.NumField() - 1)
	if last.Name != "Body" || last.Tag.Get("json") != "body,omitempty" || last.Type != reflect.TypeFor[[]byte]() {
		t.Fatalf("HTTPRequest's last field is %s %s `%s`", last.Name, last.Type, last.Tag)
	}
	if b, _ := json.Marshal(assistantwire.HTTPRequest{}); !bytes.HasPrefix(b, []byte(`{"method":"","path":""`)) {
		t.Fatalf("an empty HTTPRequest is %s", b)
	}
}

// Budget both peak allocations and retained heap for a large inline upload.
func TestRelayCopiesALargeBodyOnce(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates on its own")
	}
	h, body := answeringManager(t), largePrompt(4<<20)
	relayOnce(t, h, body)
	var before, after runtime.MemStats
	least := uint64(math.MaxUint64)
	func() {
		defer debug.SetGCPercent(debug.SetGCPercent(-1)) // no GC empties a pool in the middle of a run
		for range 3 {
			runtime.ReadMemStats(&before)
			relayOnce(t, h, body)
			runtime.ReadMemStats(&after)
			least = min(least, after.TotalAlloc-before.TotalAlloc)
		}
	}()
	if limit := uint64(float64(len(body)+base64.StdEncoding.EncodedLen(len(body)))*1.03) + 256<<10; least > limit {
		t.Errorf("relaying a %d-byte body allocated %d bytes, over %d (the body and its line)", len(body), least, limit)
	}
	runtime.GC()
	runtime.GC() // what pools keep goes at the second
	runtime.ReadMemStats(&before)
	relayOnce(t, h, body)
	runtime.GC()
	runtime.ReadMemStats(&after)
	if kept := int64(after.HeapAlloc) - int64(before.HeapAlloc); kept > int64(len(body))/8 {
		t.Errorf("relaying a %d-byte body left %d bytes on the heap after a collection", len(body), kept)
	}
}

// What the assistant sends the apps (ws.broadcast) reaches them unchanged; a message without a type does not.
func TestBusBroadcast(t *testing.T) {
	h, srv, _ := newBusHub(t)
	app := wsApp(t, h)
	r := helloAssistant(t, h, srv, echoService)
	_ = r.peer.Notify("ws.broadcast", map[string]any{"message": map[string]any{"oops": true}})
	msg := json.RawMessage(`{"type":"task_plan","plan":{"id":"p1","steps":["一","二"]}}`)
	_ = r.peer.Notify("ws.broadcast", map[string]any{"message": msg})
	select {
	case raw := <-app.out:
		requireThat(t, jsonEqual(withoutSeq(raw), withoutSeq(msg)), "the apps got %s, want %s (and the hub's event_seq)", raw, msg)
	case <-time.After(5 * time.Second):
		t.Fatal("nothing reached the apps")
	}
}

// The sidebar total crosses the manager allowlist and reaches clients without a snapshot reload.
func TestBusBroadcastSidebarTotal(t *testing.T) {
	h, srv, _ := newBusHub(t)
	app := wsApp(t, h)
	r := helloAssistant(t, h, srv, echoService)
	for _, count := range []int{2, 3, 2, 3, 2, 0} {
		msg := map[string]any{"type": "assistant_settings", "manager": "assistant", "sidebar": map[string]any{"unarchived_chat_count": count}}
		if err := r.peer.Notify("ws.broadcast", map[string]any{"message": msg}); err != nil {
			t.Fatal(err)
		}
		select {
		case raw := <-app.out:
			var got struct {
				Type    string `json:"type"`
				Sidebar struct {
					Count *int `json:"unarchived_chat_count"`
				} `json:"sidebar"`
			}
			if err := json.Unmarshal(raw, &got); err != nil || got.Type != "assistant_settings" || got.Sidebar.Count == nil || *got.Sidebar.Count != count {
				t.Fatalf("count %d: %s, %v", count, raw, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("sidebar total did not reach the apps")
		}
	}
}

// wsApp is an app connected to the hub's WebSocket.
func wsApp(t *testing.T, h *Hub) *client {
	t.Helper()
	c := &client{device: "test-device", out: make(chan []byte, 64)}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	h.onClientMessage(context.Background(), c, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-c.out // client_hello_ack
	return c
}

// helloAssistant connects a fake assistant answering the hub's calls with handle, past its handshake.
func helloAssistant(t *testing.T, h *Hub, srv *httptest.Server, handle rpc.Handler) *rawBus {
	t.Helper()
	tok := busToken(t, h, busAssistant, "助手")
	r := dialRawBusWith(t, srv, tok, handle)
	requireNoError(t, r.call("manager.hello", map[string]any{"id": busAssistant}, nil))
	return r
}

// withoutSeq is a message the apps got without the event_seq the hub numbers every message with.
func withoutSeq(b []byte) json.RawMessage {
	var m map[string]any // at every depth: the hub passes a manager's message on as it read it (keys in order)
	if json.Unmarshal(b, &m) != nil {
		return b
	}
	delete(m, "event_seq")
	out, _ := json.Marshal(m)
	return out
}

// A canceled read returns 499; an uncertain send retains its 502 delivery state (#22224).
func TestBusForwardClientCancelIs499AndSendStays502(t *testing.T) {
	h := newTestHub(t)
	reached, release := make(chan struct{}, 2), make(chan struct{})
	hp, _ := testRPCPair(t, nil, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		reached <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
		}
	}, nil)
	t.Cleanup(func() { close(release) })
	h.bus.current = map[string]*busConn{busAssistant: {peer: hp}}
	for _, tc := range []struct {
		name, method, path, body string
		handle                   func(http.ResponseWriter, *http.Request, string)
		status                   int
		drop                     bool
	}{
		{"cancel read", "GET", "/api/v1/assistant/runs", "", h.forwardHTTP, statusClientClosedRequest, false},
		{"cancel send", "POST", "/api/v1/inbox/m1/reply", `{"text":"hi"}`, h.forwardSend, http.StatusBadGateway, false},
		{"drop send", "POST", "/api/v1/inbox/m1/reply", `{"text":"hi"}`, h.forwardSend, http.StatusBadGateway, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := httptest.NewRequestWithContext(ctx, tc.method, tc.path, strings.NewReader(tc.body))
			w, done := httptest.NewRecorder(), make(chan struct{})
			go func() { defer close(done); tc.handle(w, r, busAssistant) }()
			soon(t, reached, "request to reach manager")
			if tc.drop {
				hp.Close(io.EOF)
			} else {
				cancel()
			}
			soon(t, done, "response after interruption")
			requireEqual(t, w.Code, tc.status, "HTTP status")
			if tc.status == statusClientClosedRequest {
				requireEqual(t, w.Body.Len(), 0, "canceled response bytes")
			}
			if tc.drop {
				var body map[string]any
				requireNoError(t, json.Unmarshal(w.Body.Bytes(), &body))
				requireThat(t, body["code"] == assistantwire.CodeAssistantInDoubt && body["delivered"] == "unknown", "dropped send response %v", body)
			}
		})
	}
}

func TestUploadExecutionBudgetStartsAfterIngress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		h.bus.idents = &memIdents{}
		token := busToken(t, h, busAssistant, "fixture")
		client, done, _ := watchUpgrade(h.serveRelay)
		r := httptest.NewRequest(http.MethodPost, "/upload", nil)
		body, writer := io.Pipe()
		r.Body, r.ContentLength = body, bodyStreamMin
		sourceDone := make(chan struct{})
		go func() {
			defer close(sourceDone)
			defer writer.Close()
			chunk := make([]byte, bodyStreamMin/8)
			for range 8 {
				synctest.Sleep(time.Minute)
				if _, err := writer.Write(chunk); err != nil {
					return
				}
			}
		}()
		defer func() { body.Close(); <-sourceDone }()
		peer, _ := testRPCPair(t, nil, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			ws, err := bus.DialAt(ctx, "http://hub.example.test", token, client, devicewire.RelayPath, "id="+req.BodyStream.ID)
			if err != nil {
				return nil, err
			}
			got, err := bus.ReadBody(ctx, ws, req.BodyStream.Size)
			if err != nil || int64(len(got)) != req.BodyStream.Size {
				return nil, fmt.Errorf("slow ingress received %d bytes: %w", len(got), err)
			}
			synctest.Sleep(relayHTTPTimeout(r.Pattern) - time.Second)
			return assistantwire.HTTPResponse{Status: http.StatusCreated}, nil
		}, nil)
		h.bus.current = map[string]*busConn{busAssistant: {peer: peer, presence: busPresence{Capabilities: []string{assistantwire.CapabilityHTTPBodyStream}}}}
		w := httptest.NewRecorder()
		h.forwardHTTP(w, r, busAssistant)
		meshEqual(t, "response after ingress and execution", w.Code, http.StatusCreated)
		<-done
	})
}

func TestUploadDroppedOfferIsRetryable(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/send", nil)
	r.ContentLength = bodyStreamMin
	caller := historyCaller(func(context.Context, string, any, any) error { return errBusDropped })
	err, bodyErr := newTestHub(t).relayUpload(t.Context(), caller, busAssistant, assistantwire.HTTPRequest{}, &assistantwire.HTTPResponse{}, httptest.NewRecorder(), r)
	requireNoError(t, bodyErr)
	requireErrorIs(t, err, rpc.ErrNotSent)
}

func TestBusLegacyPooledRequestWire(t *testing.T) {
	data := bytes.Repeat([]byte{0xa5}, 4*inlineBlock+1)
	req := assistantwire.HTTPRequest{Method: http.MethodPut, Path: "/recording", Header: map[string][]string{assistantwire.RoleHeader: {roleFull}}, ModeActor: &devicewire.Actor{Kind: "hub"}, Body: data}
	want, err := callLineOf(req, 0)
	requireNoError(t, err)
	h := newTestHub(t)
	replies, reply := io.Pipe()
	peer := rpc.New("h", writerFunc(func(line []byte) (int, error) {
		if !bytes.Equal(line, want) {
			t.Error("legacy request differs from the typed RPC line")
		}
		var envelope struct{ ID string }
		if err := json.Unmarshal(line, &envelope); err != nil {
			return 0, err
		}
		_, err := fmt.Fprintf(reply, "{\"id\":%q,\"result\":{\"status\":201}}\n", envelope.ID)
		return len(line), err
	}))
	h.bus.current = map[string]*busConn{busAssistant: {peer: peer}}
	go peer.Serve(t.Context(), replies)
	defer replies.Close()
	defer reply.Close()
	w := httptest.NewRecorder()
	h.forwardHTTP(w, httptest.NewRequest(req.Method, req.Path, bytes.NewReader(data)), busAssistant)
	meshEqual(t, "legacy response", w.Code, http.StatusCreated)
	var blocks inlineRelayBody
	defer blocks.release()
	requireNoError(t, blocks.read(bytes.NewReader(data)))
	if _, ok := encodedHTTPBody(req, &blocks).(rpc.Appended); !ok {
		t.Fatal("pooled body lost appended encoding")
	}
}

func TestUploadRedispatchAfterManagerReplacement(t *testing.T) {
	h := newTestHub(t)
	var methods []string
	inline, _ := testRPCPair(t, nil, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		methods = append(methods, method)
		return assistantwire.HTTPResponse{Status: http.StatusCreated}, nil
	}, nil)
	stream, _ := testRPCPair(t, nil, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		methods = append(methods, method)
		h.bus.mu.Lock()
		h.bus.current[busAssistant] = &busConn{peer: inline}
		h.bus.mu.Unlock()
		return nil, &rpc.Error{Code: bus.CodeUnknownMethod}
	}, nil)
	h.bus.current = map[string]*busConn{busAssistant: {peer: inline}}
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	r := httptest.NewRequest(http.MethodPost, "/send", nil)
	src := &historyGateReader{ReadCloser: pr, entered: make(chan struct{})}
	r.Body, r.ContentLength = src, bodyStreamMin
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		h.forwardSend(w, r, busAssistant)
		done <- w.Code
	}()
	<-src.entered
	h.bus.mu.Lock()
	h.bus.current[busAssistant] = &busConn{peer: stream, presence: busPresence{Capabilities: []string{assistantwire.CapabilityHTTPBodyStream}}}
	h.bus.mu.Unlock()
	_, err := pw.Write(make([]byte, r.ContentLength))
	requireNoError(t, err)
	pw.Close()
	meshEqual(t, "new manager response", <-done, http.StatusCreated)
	if !reflect.DeepEqual(methods, []string{assistantwire.MethodHTTPStreamed, assistantwire.MethodHTTP}) {
		t.Fatalf("dispatch sequence %v", methods)
	}
}

func TestUploadReplayAfterSpoolWriteFailure(t *testing.T) {
	f, err := openRelaySpool()
	requireNoError(t, err)
	name := f.Name()
	r := httptest.NewRequest(http.MethodPut, "/upload", strings.NewReader("tail"))
	u := bus.NewRelayUpload(r.Body, nil, 10).SetFile(f)
	u.Retain([]byte("prefix"))
	// Read-only handles let the existing prefix be read after a failed write.
	// Use a separate read-only fixture because Unix spools are already unlinked.
	requireNoError(t, f.Close())
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("spool survived close: %v", err)
	}
	file := filepath.Join(t.TempDir(), "prefix")
	requireNoError(t, os.WriteFile(file, []byte("prefix"), 0600))
	ro, err := os.Open(file)
	requireNoError(t, err)
	defer ro.Close()
	u.SetFile(ro).Retain([]byte("middle"))
	b, err := u.Replay(t.Context(), httptest.NewRecorder(), relayLimit(r), readRelayBytes)
	requireNoError(t, err)
	meshEqual(t, "replayed prefix, fallback and unread tail", string(b), "prefixmiddletail")
}

func TestBusDefaultDeadlineOnBufferedStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		peer := rpc.New("h", io.Discard)
		h.bus.current = map[string]*busConn{busAssistant: {peer: peer, presence: busPresence{Capabilities: []string{assistantwire.CapabilityHTTPBodyStream}}}}
		start := time.Now()
		err := h.callHTTP(t.Context(), busAssistant, assistantwire.HTTPRequest{Body: make([]byte, bodyStreamMin)}, &assistantwire.HTTPResponse{})
		requireErrorIs(t, err, context.DeadlineExceeded)
		meshEqual(t, "stream attempt timeout", time.Since(start), busCallTimeout)
	})
}

func TestUploadWithoutTemporaryStorageStillStreams(t *testing.T) {
	h, srv := bodyHub(t)
	m := &bodyManager{}
	connectBodyManager(t, h, srv, nil, true, m)
	missing := filepath.Join(t.TempDir(), "missing")
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, missing)
	}
	body := bodyOf(t, bodyStreamMin+7)
	code, _ := putRecording(t, h, srv, "recording", body)
	meshEqual(t, "healthy stream status", code, http.StatusOK)
	how, got := m.requests()
	if len(how) != 1 || how[0] != assistantwire.MethodHTTPStreamed || !bytes.Equal(got[0].Body, body) {
		t.Fatalf("upload left the data connection: %v", how)
	}
}

func TestBusImportDiscardsAboveLimitReservationHint(t *testing.T) {
	read := 0
	src := io.TeeReader(io.LimitReader(zerosReader{}, inlineBlock+1), writerFunc(func(b []byte) (int, error) {
		if read >= inlineBlock && len(relayReservations) != 0 {
			t.Error("above-limit length hint reserved a large buffer")
		}
		read += len(b)
		return len(b), nil
	}))
	r := httptest.NewRequest(http.MethodPost, assistantwire.StarredImportPath, src)
	r.ContentLength = busHTTPLimit
	got, err := readRelayed(httptest.NewRecorder(), r)
	requireNoError(t, err)
	meshEqual(t, "actual body length", len(got), inlineBlock+1)
}

func TestCallBusHandoverAbortBypassesActiveHold(t *testing.T) {
	h := newTestHub(t)
	upgradetest.RunBypassHoldAbortScenario(t,
		func(p *rpc.Peer) {
			h.bus.current = map[string]*busConn{busAssistant: {ident: db.BusIdentity{ID: busAssistant, Role: bus.RoleManager}, peer: p}}
		},
		&h.bus.handover,
		func(ctx context.Context, m string, p, out any) error { return h.callBus(ctx, busAssistant, m, p, out) },
	)
}

func TestChildModeProbationExitHaltsRespawnAndRollsBackImmediately(t *testing.T) {
	h := newTestHub(t)
	h.cfg, h.bus.idents = &Config{Listen: "127.0.0.1:0"}, &memIdents{}
	upgradetest.RunChildProbationFailFastScenario(t,
		func(slot *hubedge.Slot, dir string) { h.slot, h.upd = slot, newUpdater(h); h.upd.dir = dir },
		func(fn func(context.Context) (*exec.Cmd, error)) func() {
			prev := assistantCommand
			assistantCommand = fn
			return func() { assistantCommand = prev }
		},
		h.superviseAssistant, func(ctx context.Context, p update.Pending) { h.upd.confirm(ctx, p) }, func() bool { return h.bus.handover.IsHolding(busAssistant) },
	)
}
