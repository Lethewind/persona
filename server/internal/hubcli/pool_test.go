package hubcli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type poolCall struct {
	Method, Path, RawQuery, Auth string
	Body                         []byte
}

// fakePoolHub answers the execution pool endpoints with canned bodies and records every call.
type fakePoolHub struct {
	mu    sync.Mutex
	calls []poolCall
	reply map[string]any // "METHOD path" -> JSON body
	srv   *httptest.Server
}

func newFakePoolHub(t *testing.T, reply map[string]any) *fakePoolHub {
	t.Helper()
	f := &fakePoolHub{reply: reply}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, poolCall{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Authorization"), body})
		f.mu.Unlock()
		out, ok := f.reply[r.Method+" "+r.URL.EscapedPath()]
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"pool not found","code":"not_found"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePoolHub) local() (string, string, error) { return f.srv.URL, "local-token", nil }

func (f *fakePoolHub) only(t *testing.T) poolCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != 1 {
		t.Fatalf("calls = %+v, want exactly one", f.calls)
	}
	return f.calls[0]
}

func isUsage(err error) bool {
	var u clitext.UsageError
	return errors.As(err, &u)
}

func runPool(t *testing.T, f *fakePoolHub, stdin string, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	err := pool(context.Background(), args, strings.NewReader(stdin), &out, f.local)
	return out.String(), err
}

func samplePools() proto.ExecutionPoolCatalogView {
	return proto.ExecutionPoolCatalogView{Revision: 7, Pools: []proto.ExecutionPoolView{
		{ExecutionPoolConfig: proto.ExecutionPoolConfig{ID: "api-fast", Kind: proto.ExecutionPoolAPI,
			Spec: proto.ExecutionSpec{Channel: "gateway", Model: "small"}}},
		{ExecutionPoolConfig: proto.ExecutionPoolConfig{ID: "coding", Name: "Coding", MaxConcurrentTasks: 4,
			Candidates: []proto.ExecutionPoolCandidate{
				{Spec: proto.ExecutionSpec{Runtime: "claude", Model: "big"}},
				{Spec: proto.ExecutionSpec{Runtime: "codex", Model: "other"}, Launcher: "alt"},
			}},
			ReadyMachines: []string{"m1", "m2"}, ActiveTasks: 1, AvailableSlots: 3},
	}}
}

func TestPoolListFiltersByKind(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{"GET /api/v1/execution/pools": samplePools()})
	out, err := runPool(t, f, "", "list")
	if err != nil {
		t.Fatal(err)
	}
	want := "coding (Coding)\tkind=node\tmodels=big (+1 fallback: other)\tready=m1,m2\tslots=1/4\n"
	if out != want {
		t.Fatalf("list = %q, want %q", out, want)
	}
	if c := f.only(t); c.Auth != "Bearer local-token" || c.Method != http.MethodGet {
		t.Fatalf("call = %+v", c)
	}

	out, err = runPool(t, f, "", "list", "--kind", "api")
	if err != nil || out != "api-fast\tkind=api\tmodels=small\tready=-\tslots=0/unlimited\n" {
		t.Fatalf("list --kind api = %q, %v", out, err)
	}

	out, err = runPool(t, f, "", "list", "--kind", "all", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got []proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 2 {
		t.Fatalf("list --json = %q, %v", out, err)
	}
}

func TestPoolListEmptyJSONIsArray(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{"GET /api/v1/execution/pools": proto.ExecutionPoolCatalogView{}})
	if out, err := runPool(t, f, "", "list", "--json"); err != nil || strings.TrimSpace(out) != "[]" {
		t.Fatalf("empty list --json = %q, %v", out, err)
	}
	if out, err := runPool(t, f, "", "list"); err != nil || out != "No execution pools.\n" {
		t.Fatalf("empty list = %q, %v", out, err)
	}
}

func TestPoolShowEscapesIDAndHubText(t *testing.T) {
	view := samplePools().Pools[1]
	view.ID = "a b"
	view.Description = "line1\nline2\x1b[31m"
	f := newFakePoolHub(t, map[string]any{"GET /api/v1/execution/pools/a%20b": view})
	out, err := runPool(t, f, "", "show", "a b")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"pool: a b (Coding)\n", "kind: node\n", "description: line1<U+000A>line2<ESC>[31m\n", "members: auto_matching\n",
		"ready: m1, m2\n", "slots: 1/4\n", "  #1 [primary] runtime=claude model=big\n", "  #2 [fallback] runtime=codex model=other launcher=alt\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show missing %q in:\n%s", want, out)
		}
	}
}

func TestPoolShowFlagAfterID(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{"GET /api/v1/execution/pools/coding": samplePools().Pools[1]})
	out, err := runPool(t, f, "", "show", "coding", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var v proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.ID != "coding" || len(v.ReadyMachines) != 2 {
		t.Fatalf("show --json = %q, %v", out, err)
	}
}

func TestPoolShowHubErrorSurfaces(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{})
	_, err := runPool(t, f, "", "show", "missing")
	var he *hubclient.HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusNotFound {
		t.Fatalf("err = %v, want a 404 HTTPError", err)
	}
}

func TestPoolResolveSendsTypedRequest(t *testing.T) {
	res := proto.ExecutionPoolResolveResult{PoolID: "coding", Kind: proto.ExecutionPoolNode, Machine: "m2", StickyHit: true,
		Candidate: 1, Of: 2, Spec: proto.ExecutionSpec{Runtime: "codex", Model: "other", Effort: "high"}, Launcher: "alt",
		Reason: "first candidate blocked", Verdict: proto.CombinationVerdict{Level: proto.CombinationAllowed},
		ActiveTasks: 4, MaxConcurrentTasks: 4, Saturated: true}
	f := newFakePoolHub(t, map[string]any{"POST /api/v1/execution/pools/resolve": res})
	out, err := runPool(t, f, "", "resolve", "coding", "--model", "other", "--effort", "high", "--project", "repo", "--machine", "m2")
	if err != nil {
		t.Fatal(err)
	}
	var req proto.ExecutionPoolResolveRequest
	if err := json.Unmarshal(f.only(t).Body, &req); err != nil {
		t.Fatal(err)
	}
	if req.Pool != "coding" || req.Project != "repo" || req.StickyMachine != "m2" || len(req.AllowedMachines) != 1 ||
		req.AllowedMachines[0] != "m2" || req.SpecOverride.Model != "other" || req.SpecOverride.Effort != "high" {
		t.Fatalf("resolve request = %+v", req)
	}
	for _, want := range []string{"pool: coding (node)\n", "verdict: allowed (first candidate blocked)\n", "machine: m2 (sticky)\n",
		"candidate: #2 of 2\n", "spec: runtime=codex model=other effort=high\n", "launcher: alt\n", "slots: 4/4 (saturated)\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("resolve missing %q in:\n%s", want, out)
		}
	}
}

func TestPoolSaveFromStdin(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{"PUT /api/v1/execution/pools/coding": map[string]any{
		"ok": true, "revision": 9, "pool": map[string]any{"id": "coding"}}})
	out, err := runPool(t, f, `{"name":"Coding","max_concurrent_tasks":2,"spec":{"model":"big"}}`, "save", "coding", "--file", "-", "--revision", "8")
	if err != nil {
		t.Fatal(err)
	}
	if out != "saved pool coding (revision 9)\n" {
		t.Fatalf("save = %q", out)
	}
	c := f.only(t)
	var body map[string]any
	if err := json.Unmarshal(c.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["id"] != "coding" || body["revision"] != float64(8) || body["name"] != "Coding" || body["max_concurrent_tasks"] != float64(2) {
		t.Fatalf("save body = %s", c.Body)
	}
}

func TestPoolSaveFromFileWithoutRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pool.json")
	if err := os.WriteFile(path, []byte(`{"id":"coding","kind":"api","spec":{"channel":"gw"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakePoolHub(t, map[string]any{"PUT /api/v1/execution/pools/coding": map[string]any{"ok": true, "revision": 3}})
	out, err := runPool(t, f, "", "save", "coding", "--file", path, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var change poolChange
	if err := json.Unmarshal([]byte(out), &change); err != nil || !change.OK || change.Revision != 3 {
		t.Fatalf("save --json = %q, %v", out, err)
	}
	if strings.Contains(string(f.only(t).Body), "revision") {
		t.Fatalf("a save without --revision sent one: %s", f.only(t).Body)
	}
}

func TestPoolSaveRejectsBadFilesBeforeContactingHub(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{})
	for _, tc := range []struct{ stdin, want string }{
		{`{"allowed_zones":["z"]}`, "invalid pool JSON"}, // a field this hub's pool shape does not have
		{`not json`, "invalid pool JSON"},
		{`{} {}`, "more than one value"},
		{`{"id":"other"}`, `pool file names id "other", not "coding"`},
		{strings.Repeat(" ", poolMaxInputBytes+1), "larger than 1 MiB"},
	} {
		_, err := runPool(t, f, tc.stdin, "save", "coding", "--file", "-")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("stdin %.40q: err = %v, want %q", tc.stdin, err, tc.want)
		}
		if !isUsage(err) {
			t.Errorf("stdin %.40q: err = %v, want a usage error", tc.stdin, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("bad files reached the hub: %+v", f.calls)
	}
}

func TestPoolDeleteAndRollbackRevision(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{
		"DELETE /api/v1/execution/pools/coding": map[string]any{"ok": true, "revision": 10},
		"POST /api/v1/execution/pools/rollback": map[string]any{"ok": true, "revision": 11},
	})
	if out, err := runPool(t, f, "", "delete", "coding", "--revision", "9"); err != nil || out != "deleted pool coding (revision 10)\n" {
		t.Fatalf("delete = %q, %v", out, err)
	}
	if c := f.only(t); c.Method != http.MethodDelete || c.RawQuery != "revision=9" {
		t.Fatalf("delete call = %+v", c)
	}
	f.calls = nil
	if _, err := runPool(t, f, "", "delete", "coding"); err != nil || f.only(t).RawQuery != "" {
		t.Fatalf("delete without revision: err %v, call %+v", err, f.calls)
	}
	f.calls = nil
	if out, err := runPool(t, f, "", "rollback", "--revision", "4"); err != nil || out != "rolled back pools (revision 11)\n" {
		t.Fatalf("rollback = %q, %v", out, err)
	}
	if body := strings.TrimSpace(string(f.only(t).Body)); body != `{"revision":4}` {
		t.Fatalf("rollback body = %s", body)
	}
	f.calls = nil
	if _, err := runPool(t, f, "", "rollback"); err != nil || strings.TrimSpace(string(f.only(t).Body)) != `{}` {
		t.Fatalf("rollback latest: err %v, calls %+v", err, f.calls)
	}
}

func TestPoolRemoteHubNeverUsesLocalToken(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{"GET /api/v1/execution/pools": proto.ExecutionPoolCatalogView{}})
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("remote-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	localCalled := false
	local := func() (string, string, error) { localCalled = true; return f.srv.URL, "local-token", nil }
	var out strings.Builder
	if err := pool(context.Background(), []string{"list", "--hub", f.srv.URL, "--token-file", tokenFile}, nil, &out, local); err != nil {
		t.Fatal(err)
	}
	if localCalled || f.only(t).Auth != "Bearer remote-token" {
		t.Fatalf("local read %v, auth %q", localCalled, f.only(t).Auth)
	}
	for _, args := range [][]string{{"list", "--hub", f.srv.URL}, {"list", "--token-file", tokenFile}} {
		err := pool(context.Background(), args, nil, &out, local)
		if err == nil || !strings.Contains(err.Error(), "together") || localCalled {
			t.Fatalf("%q: err %v, local read %v", args, err, localCalled)
		}
	}
	if err := pool(context.Background(), []string{"list", "--hub", "http://hub.example", "--token-file", tokenFile}, nil, &out, local); err == nil || !isUsage(err) {
		t.Fatalf("plain HTTP to a remote hub: err %v, want a usage error", err)
	}
}

func TestPoolLocalHubFromConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", "")
	if _, _, err := poolLocalHub(); err == nil {
		t.Fatal("no hub.json: want an error")
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"listen":"127.0.0.1:18661","token":" tok "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hub, token, err := poolLocalHub()
	if err != nil || hub != "http://127.0.0.1:18661" || token != "tok" {
		t.Fatalf("got (%q, %q, %v)", hub, token, err)
	}
	t.Setenv("PERSONA_LISTEN", "127.0.0.1:19999")
	if hub, _, _ := poolLocalHub(); hub != "http://127.0.0.1:19999" {
		t.Fatalf("PERSONA_LISTEN override: hub %q", hub)
	}
}

func TestPoolUsageMistakes(t *testing.T) {
	f := newFakePoolHub(t, map[string]any{})
	for _, args := range [][]string{
		nil, {"bogus"}, {"list", "x"}, {"show"}, {"show", "a", "b"}, {"rollback", "x"}, {"list", "--kind", "bogus"},
		{"save", "p"}, {"delete", "p", "--revision", "-1"}, {"show", ".."}, {"list", "--nope"},
	} {
		if _, err := runPool(t, f, "", args...); !isUsage(err) {
			t.Errorf("%q: err = %v, want a usage error", args, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("usage mistakes reached the hub: %+v", f.calls)
	}
	for _, args := range [][]string{{"-h"}, {"help"}, {"list", "--help"}} {
		out, err := runPool(t, f, "", args...)
		if err != nil || !strings.Contains(out, "pool resolve <id>") {
			t.Errorf("%q: out %q, err %v", args, out, err)
		}
	}
}
