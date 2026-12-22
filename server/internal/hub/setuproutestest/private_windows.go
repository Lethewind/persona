package setuproutestest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/focusbox"
)

type simulatedQueue struct{ calls atomic.Int32 }

func (*simulatedQueue) Probe(focusbox.Target, focusbox.Message) (string, error) { return "", nil }
func (q *simulatedQueue) Add(_ focusbox.Target, m focusbox.Message) error {
	q.calls.Add(1)
	if m.ID == "lost" {
		return errors.New("lost receipt")
	}
	return nil
}

type SessionHandler func(func(context.Context, string, json.RawMessage) (any, error)) http.Handler

func newPrivateLoopback(t *testing.T, handle SessionHandler) (*simulatedQueue, func(), func(string, string, bool) focusbox.View) {
	t.Helper()
	dir := t.TempDir()
	target := focusbox.Target{Session: "s1", Thread: "one", Home: dir}
	store := focusbox.Open(dir)
	if err := store.Init(target); err != nil {
		t.Fatal(err)
	}
	q := &simulatedQueue{}

	start := func() *httptest.Server {
		mux := handle(func(_ context.Context, method string, params json.RawMessage) (any, error) {

			var cmd focusbox.Command
			var ids struct {
				Session string `json:"session_id"`
			}
			if method != "session.focus" || json.Unmarshal(params, &ids) != nil || ids.Session != "s1" || json.Unmarshal(params, &cmd) != nil {
				return nil, errors.New("bad request")
			}
			return store.Control(target, cmd, func(b focusbox.Box, id, action string) error { _, e := store.Manual(b, id, action, q); return e })
		})
		return httptest.NewServer(mux)
	}
	server := start()
	t.Cleanup(func() { server.Close() })
	post := func(role, body string, ok bool) focusbox.View {
		t.Helper()
		r, _ := http.NewRequest("POST", server.URL+"/api/v1/sessions/m1/s1/focus", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Test-Role", role)
		resp, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if (resp.StatusCode == 200) != ok || strings.Contains(string(data), "sensitive") {
			t.Fatal(resp.StatusCode, string(data))
		}
		var v focusbox.View
		if ok && (json.Unmarshal(data, &v) != nil || v.Session != "s1" || resp.Header.Get("Cache-Control") != "no-store") {
			t.Fatal(string(data))
		}
		return v
	}
	return q, func() { server.Close(); server = start() }, post
}
func CheckPrivateLoopback(t *testing.T, roleFull string, handle SessionHandler) {
	if !focusbox.Available {
		t.Skip("requires focuslab")
	}
	q, restart, post := newPrivateLoopback(t, handle)
	status := `{"action":"status"}`
	v := post(roleFull, status, true)
	run := func(action, id string, ok bool) {
		body := map[string]string{"action": action, "revision": v.Revision}
		if id != "" {
			body["id"] = id
		}
		if action == "hold" {
			body["text"] = "sensitive"
		}
		payload, _ := json.Marshal(body)
		next := post(roleFull, string(payload), ok)
		if ok {
			v = next
		}
	}
	run("disable", "", true)
	if v.Enabled {
		t.Fatal("still enabled")
	}
	run("hold", "x", false)
	run("enable", "", true)
	run("hold", "m", true)
	old := fmt.Sprintf(`{"action":"release-once","id":"m","revision":"%s"}`, v.Revision)
	run("hold", "lost", true)
	post(roleFull, old, false)
	run("disable", "", false)
	run("release-once", "lost", false)
	run("cancel", "m", true)
	restart()
	v = post(roleFull, status, true)
	if len(v.Rows) != 2 || v.Rows[0].State != "cancelled" || v.Rows[1].State != "held" {
		t.Fatal(v)
	}
	run("release-once", "lost", false)
	restart()
	v = post(roleFull, status, true)
	if v.Rows[1].State != "unknown" {
		t.Fatal(v)
	}
	run("release-once", "lost", false)
	run("check", "lost", true)
	run("cancel", "lost", false)
	run("disable", "", false)
	if q.calls.Load() != 1 || v.Rows[1].State != "unknown" {
		t.Fatal("replayed")
	}
}
