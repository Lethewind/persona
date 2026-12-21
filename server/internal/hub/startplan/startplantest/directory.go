// Package startplantest exercises session starts through the Hub HTTP surface with controlled node replies.
//
//persona:layer testkit
package startplantest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Post submits one JSON session start through the real handler.
type Post func(body string) *httptest.ResponseRecorder

// WithNode sets up one Hub with an RPC handler for a single test.
type WithNode func(*testing.T, func(string, map[string]any) (any, error)) Post

// DirectoryRefusal verifies current, legacy and unrelated errors.
func DirectoryRefusal(t *testing.T, setup WithNode) {
	const diagnostic = "directory /project gone does not exist"
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"node", &rpc.Error{Code: "directory_missing", Message: diagnostic, Data: json.RawMessage(`{"delivered":"none","directory":"/project gone"}`)}, 400, "directory_missing"},
		{"legacy", errors.New(diagnostic), 400, "directory_missing"},
		{"unrelated", errors.New("directory /some other path does not exist"), 502, "internal"},
		{"transport", errors.New("bridge failed"), 502, "internal"},
		{"different refusal", &rpc.Error{Code: "busy", Message: diagnostic}, 409, "busy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			post := setup(t, func(method string, params map[string]any) (any, error) {
				if method == "session.start" {
					return nil, tc.err
				}
				return map[string]any{}, nil
			})
			w := post(`{"machine_id":"box","cwd":"/project gone","launcher":"claude","prompt":"hello"}`)
			var got map[string]any
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || w.Code != tc.status || got["code"] != tc.code {
				t.Fatalf("start = %d %s, want %d %s", w.Code, w.Body, tc.status, tc.code)
			}
			if tc.status == 400 && (got["delivered"] != "none" || got["retryable"] == true || got["directory"] != "/project gone" || got["error"] == diagnostic) {
				t.Fatalf("missing actionable directory refusal: %s", w.Body)
			}
		})
	}
}

// Run the HTTP route, manager bus and node RPC over a real directory lifecycle.
// The same request must work again after the owner restores the directory.
func DirectoryPreflightRoundTrip(t *testing.T, setup WithNode) {
	for _, launcher := range []string{"claude", "codex", "agy"} {
		t.Run(launcher, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "project")
			var probes, starts, modelCalls atomic.Int32
			post := setup(t, func(method string, p map[string]any) (any, error) {
				switch method {
				case "fs.stat":
					probes.Add(1)
					if paths, ok := p["paths"].([]any); !ok || len(paths) != 1 || paths[0] != dir {
						return nil, errors.New("wrong path")
					}
					_, err := os.Stat(dir)
					kind := "dir"
					if os.IsNotExist(err) {
						kind = "missing"
					}
					return map[string]any{"stats": []map[string]any{{"path": dir, "kind": kind, "missing_confirmed": os.IsNotExist(err)}}}, nil
				case "launchers.models":
					modelCalls.Add(1)
					return nil, context.DeadlineExceeded
				case "launchers.list":
					return map[string]any{"launchers": []proto.Launcher{{Name: launcher, Agent: launcher, Source: "zshrc"}}}, nil
				case "session.start":
					starts.Add(1)
					if p["cwd"] != dir || p["launcher"] != launcher {
						return nil, errors.New("wrong directory or launcher")
					}
					return map[string]any{"session": proto.Session{SessionID: "started", Cwd: dir, Agent: launcher}}, nil
				}
				return map[string]any{}, nil
			})
			body, _ := json.Marshal(map[string]any{"machine_id": "box", "cwd": dir, "launcher": launcher, "prompt": "hello"})
			start := time.Now()
			w := post(string(body))
			t.Logf("%s refused in %v, probes=%d starts=%d model calls=%d", launcher, time.Since(start), probes.Load(), starts.Load(), modelCalls.Load())
			var refusal struct {
				Code string `json:"code"`
			}
			if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &refusal) != nil || refusal.Code != "directory_missing" || probes.Load() != 1 || starts.Load() != 0 || modelCalls.Load() != 0 {
				t.Fatalf("expected a local refusal before discovery: %d %s", w.Code, w.Body)
			}
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			w = post(string(body))
			if w.Code != 200 || probes.Load() != 2 || starts.Load() != 1 {
				t.Fatalf("recovered start: %d %s, probes=%d starts=%d", w.Code, w.Body, probes.Load(), starts.Load())
			}
			t.Logf("%s recovered HTTP %d, starts=%d", launcher, w.Code, starts.Load())
		})
	}
}
