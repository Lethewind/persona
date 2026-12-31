package invokehttp_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeExtension struct {
	id       string
	rpcSock  string
	httpSock string
	calls    atomic.Int64
	token    atomic.Value

	// When set, MInitialize waits on releaseInit after signaling initEntered, modeling an extension that is still
	// initializing when its invoke endpoint is first called.
	initEntered chan struct{}
	releaseInit chan struct{}
}

func startFakeExtension(t *testing.T, id, manifest string) *fakeExtension {
	t.Helper()
	dir := filepath.Join("/tmp", fmt.Sprintf("inv-%s-%d", id, time.Now().UnixNano()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeExtension{id: id}
	f.httpSock = filepath.Join(dir, "http.sock")
	f.rpcSock = filepath.Join(dir, "rpc.sock")

	httpLn, err := net.Listen("unix", f.httpSock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, manifest)
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/outbound/send", func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		_, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"ok":true,"message_id":"om_1","text":"sent"}`)
	})
	mux.HandleFunc("GET /count", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]int64{"calls": f.calls.Load()})
	})
	httpSrv := &http.Server{Handler: mux}
	go httpSrv.Serve(httpLn)
	t.Cleanup(func() { _ = httpSrv.Close() })

	rpcLn, err := net.Listen("unix", f.rpcSock)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := rpcLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				peer := rpc.New(id, conn)
				peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					switch method {
					case extension.MManifest:
						var m map[string]any
						if err := json.Unmarshal([]byte(manifest), &m); err != nil {
							return nil, err
						}
						return m, nil
					case extension.MInitialize:
						var params extension.InitializeParams
						_ = json.Unmarshal(raw, &params)
						if f.initEntered != nil {
							select {
							case f.initEntered <- struct{}{}:
							default:
							}
							<-f.releaseInit
						}
						f.token.Store(params.Hub.Token)
						return extension.InitializeResult{Protocol: extension.Protocol, ID: id, Version: "1.0.0"}, nil
					default:
						return map[string]any{}, nil
					}
				}
				_ = peer.Serve(context.Background(), conn)
			}(conn)
		}
	}()
	return f
}

type memoryStore struct {
	mu     sync.Mutex
	rows   map[string]extension.Record
	values map[string]json.RawMessage
}

func (s *memoryStore) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extension.Record, 0, len(s.rows))
	for _, r := range s.rows {
		out = append(out, r)
	}
	return out, nil
}
func (s *memoryStore) PutExtension(_ context.Context, r extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[r.ID] = r
	return nil
}
func (s *memoryStore) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	return nil
}
func (s *memoryStore) ExtensionSecrets(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (s *memoryStore) PutExtensionSecret(context.Context, string, string, string) error { return nil }
func (s *memoryStore) DeleteExtensionSecret(context.Context, string, string) error      { return nil }
func (s *memoryStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}
func (s *memoryStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.values[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}
func (s *memoryStore) PutSetting(_ context.Context, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.values[key] = raw
	return nil
}

func startManager(t *testing.T) *extmgr.Manager {
	t.Helper()
	dir := filepath.Join("/tmp", fmt.Sprintf("inv-mgr-%d", time.Now().UnixNano()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m := extmgr.New(extmgr.Options{
		Dir:     dir,
		Store:   &memoryStore{rows: map[string]extension.Record{}, values: map[string]json.RawMessage{}},
		Config:  &extmgr.Config{Listen: "127.0.0.1:0", Token: "test-master"},
		Modules: moduleswitch.Set{},
		Lang:    func() i18n.Lang { return i18n.En },
		Logf:    func(format string, args ...any) { t.Logf(format, args...) },
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-m.Started():
	case <-time.After(20 * time.Second):
		t.Fatal("manager did not start")
	}
	return m
}

func call(t *testing.T, m *extmgr.Manager, method, path, body string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.RemoteAddr = "127.0.0.1:1"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

var fullHeaders = map[string]string{
	"X-Persona-Role": "full", "X-Persona-Device": "dev-full", "X-Persona-Owner": "1",
}

func installRemote(t *testing.T, m *extmgr.Manager, f *fakeExtension) {
	t.Helper()
	source := fmt.Sprintf("remote:rpc=%s,http=%s", f.rpcSock, f.httpSock)
	code, pv := call(t, m, "POST", "/api/v1/extensions/-/preview", fmt.Sprintf(`{"source":"%s"}`, source), fullHeaders)
	if code != 200 {
		t.Fatalf("preview %d: %v", code, pv)
	}
	code, out := call(t, m, "POST", "/api/v1/extensions/-/install",
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"]), fullHeaders)
	if code != 200 {
		t.Fatalf("install %d: %v", code, out)
	}
}

func installDir(t *testing.T, m *extmgr.Manager, dir string) {
	t.Helper()
	code, pv := call(t, m, "POST", "/api/v1/extensions/-/preview", fmt.Sprintf(`{"source":"dir:%s"}`, dir), fullHeaders)
	if code != 200 {
		t.Fatalf("preview %d: %v", code, pv)
	}
	code, out := call(t, m, "POST", "/api/v1/extensions/-/install",
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"]), fullHeaders)
	if code != 200 {
		t.Fatalf("install %d: %v", code, out)
	}
}

// waitInvokeDelivered retries the owner call while the registrant's contribution change restarts its run; the restart
// window is a definite extension_not_called, and a later call is delivered.
func waitInvokeDelivered(t *testing.T, m *extmgr.Manager, role, ext, path, body string) (int, map[string]any) {
	t.Helper()
	timeout := time.After(20 * time.Second)
	var code int
	var out map[string]any
	for {
		code, out = asCaller(t, m, role, ext, "POST", path, body)
		if code == http.StatusOK {
			return code, out
		}
		if code != http.StatusConflict || out["code"] != "extension_not_called" {
			t.Fatalf("unexpected invoke while waiting for readiness: %d %v", code, out)
		}
		select {
		case <-timeout:
			t.Fatalf("invoke was not delivered after readiness wait: %d %v", code, out)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func waitReady(t *testing.T, m *extmgr.Manager, id string) {
	t.Helper()
	timeout := time.After(15 * time.Second)
	for {
		code, _ := call(t, m, "GET", "/api/v1/extensions/"+id+"/count", "", fullHeaders)
		if code == 200 {
			return
		}
		select {
		case <-timeout:
			code, out := call(t, m, "GET", "/api/v1/extensions/"+id+"/count", "", fullHeaders)
			t.Fatalf("%s not ready: %d %v", id, code, out)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func asCaller(t *testing.T, m *extmgr.Manager, role, ext, method, path, body string) (int, map[string]any) {
	h := map[string]string{"X-Persona-Role": role, "X-Persona-Device": "dev"}
	if ext != "" {
		h["X-Persona-Extension"] = ext
		h["X-Persona-Device"] = "extension:" + ext
	}
	return call(t, m, method, path, body, h)
}

func callsCount(t *testing.T, m *extmgr.Manager) int64 {
	t.Helper()
	code, out := asCaller(t, m, "full", "", "GET", "/api/v1/extensions/sender/count", "")
	if code != 200 {
		t.Fatalf("count %d %v", code, out)
	}
	n, ok := out["calls"].(float64)
	if !ok {
		t.Fatalf("count response missing numeric calls: %v", out)
	}
	return int64(n)
}

func TestInvokeHTTPEndToEndThroughManagerProxy(t *testing.T) {
	m := startManager(t)
	owner := startFakeExtension(t, "point-owner", `{
      "manifest_version": 1, "id": "point-owner", "name": "Owner", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"api": [{"id": "ownerapi", "prefix": "ownerapi"}]},
      "exports": {"extension_points": [{"id": "sender", "version": 2, "invoke_http": true}]}
    }`)
	sender := startFakeExtension(t, "sender", `{
      "manifest_version": 1, "id": "sender", "name": "Sender", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"point-owner.sender": [{"id": "default", "invoke_path": "/outbound/send"}]}
    }`)
	installRemote(t, m, owner)
	installRemote(t, m, sender)
	waitReady(t, m, "sender")

	path := "/api/v1/extensions/sender/outbound/send"
	body := `{"ref":"channel:1","body":"hi"}`
	before := callsCount(t, m)
	code, out := waitInvokeDelivered(t, m, "extension", "point-owner", path, body)
	if code != 200 || out["ok"] != true {
		t.Fatalf("owner call: %d %v", code, out)
	}
	if callsCount(t, m) != before+1 {
		t.Fatal("registrant did not receive exactly one request")
	}

	refused := []struct {
		name, role, ext, method, path string
		wantCode                      int
		wantCodeName                  string
	}{
		{"other extension", "extension", "other", "POST", path, 403, "permission_denied"},
		{"full device", "full", "", "POST", path, 403, "permission_denied"},
		{"owner GET", "extension", "point-owner", "GET", path, 409, "extension_not_called"},
		{"query string", "extension", "point-owner", "POST", path + "?x=1", 409, "extension_not_called"},
		{"adjacent path", "extension", "point-owner", "POST", path + "/extra", 409, "extension_not_called"},
		{"escaped spelling", "extension", "point-owner", "POST", "/api/v1/extensions/sender/%6futbound/send", 409, "extension_not_called"},
		{"dot segment", "extension", "point-owner", "POST", "/api/v1/extensions/sender/outbound/%2e%2e/outbound/send", 409, "extension_not_called"},
		{"uppercase spelling by other", "extension", "other", "POST", "/api/v1/extensions/sender/OUTBOUND/send", 403, "permission_denied"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			before := callsCount(t, m)
			code, out := asCaller(t, m, tc.role, tc.ext, tc.method, tc.path, body)
			if code != tc.wantCode || out["code"] != tc.wantCodeName {
				t.Fatalf("code=%d body=%v want %d %s", code, out, tc.wantCode, tc.wantCodeName)
			}
			if callsCount(t, m) != before {
				t.Fatal("registrant received a request")
			}
		})
	}

	switchContribution(t, m, "sender", "point-owner.sender", "default", false)
	directBefore := sender.calls.Load()
	before = callsCount(t, m)
	code, out = asCaller(t, m, "extension", "point-owner", "POST", path, body)
	if code != 409 || out["code"] != "extension_not_called" {
		t.Fatalf("switched off: %d %v", code, out)
	}
	if callsCount(t, m) != before || sender.calls.Load() != directBefore {
		t.Fatal("request forwarded after switch-off")
	}
	switchContribution(t, m, "sender", "point-owner.sender", "default", true)
	waitInvokeDelivered(t, m, "extension", "point-owner", path, body)

	setEnabled(t, m, "sender", false)
	code, out = asCaller(t, m, "extension", "point-owner", "POST", path, body)
	if code != 409 || out["code"] != "extension_not_called" {
		t.Fatalf("sender disabled: %d %v", code, out)
	}
	setEnabled(t, m, "sender", true)
	waitInvokeDelivered(t, m, "extension", "point-owner", path, body)

	// The owner token's scope list is empty and opens no ordinary route.
	token, _ := owner.token.Load().(string)
	if token == "" {
		t.Fatal("owner initialize token missing")
	}
	hash := sha256.Sum256([]byte(token))
	auth := func(p extwire.Authorize) extwire.Authorized {
		raw, _ := json.Marshal(p)
		res, _, err := m.Request(context.Background(), extwire.MethodAuthorize, raw)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(res)
		var out extwire.Authorized
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("%T %v", res, err)
		}
		return out
	}
	wantHash := hex.EncodeToString(hash[:])
	a := auth(extwire.Authorize{Hash: wantHash, Pattern: "/api/v1/extensions/", Method: "POST", Path: path})
	if !a.OK || len(a.Scopes) != 0 {
		t.Fatalf("invoke authorize: %+v", a)
	}
	// A4: an unregistered ordinary path is relayed as an attempt, then the forward guard refuses it before reaching
	// the plugin; the empty scope token never opens the interface.
	b := auth(extwire.Authorize{Hash: wantHash, Pattern: "/api/v1/extensions/", Method: "GET", Path: "/api/v1/extensions/sender/count"})
	if !b.OK {
		t.Fatalf("unregistered owner path should be an attempt verdict: %+v", b)
	}
	beforeCalls := sender.calls.Load()
	code, out = asCaller(t, m, "extension", "point-owner", "GET", "/api/v1/extensions/sender/count", "")
	if code != 409 || out["code"] != "extension_not_called" {
		t.Fatalf("ordinary path via owner token: %d %v", code, out)
	}
	if sender.calls.Load() != beforeCalls {
		t.Fatal("unregistered path reached the registrant")
	}
	// Reserved manager controls and ordinary hub API routes are denied at authorization.
	for _, path := range []string{"/api/v1/extensions/sender/-/drain", "/api/v1/kb-search"} {
		if r := auth(extwire.Authorize{Hash: wantHash, Method: "GET", Path: path}); r.OK {
			t.Fatalf("empty-scope owner token opened %s: %+v", path, r)
		}
	}
}

func dirPackage(t *testing.T, id, manifest string, broken bool) string {
	t.Helper()
	dir := filepath.Join("/tmp", fmt.Sprintf("inv-dir-%s-%d", id, time.Now().UnixNano()))
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if broken {
		// Exits before creating the HTTP socket: an on_http start failure, so BeginHTTP never dials.
		script := "#!/bin/sh\nexit 1\n"
		if err := os.WriteFile(filepath.Join(dir, "bin", "broken"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestInvokeUnreachableProgramIsNotCalled covers the two pre-forward failure modes the owner must read as
// "definitely not executed": no running program at all, and an on_http program whose start fails.
func TestInvokeUnreachableProgramIsNotCalled(t *testing.T) {
	m := startManager(t)
	owner := startFakeExtension(t, "point-owner", `{
      "manifest_version": 1, "id": "point-owner", "name": "Owner", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"api": [{"id": "ownerapi", "prefix": "ownerapi"}]},
      "exports": {"extension_points": [{"id": "sender", "version": 2, "invoke_http": true}]}
    }`)
	installRemote(t, m, owner)

	noneDir := dirPackage(t, "sender-none", `{
      "manifest_version": 1, "id": "sender-none", "name": "None", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "contributes": {"point-owner.sender": [{"id": "none", "invoke_path": "/not-running"}]}
    }`, false)
	brokenDir := dirPackage(t, "sender-broken", `{
      "manifest_version": 1, "id": "sender-broken", "name": "Broken", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/broken"}, "http": true},
      "activation_events": ["on_http"],
      "contributes": {"point-owner.sender": [{"id": "broken", "invoke_path": "/broken"}]}
    }`, true)
	installDir(t, m, noneDir)
	installDir(t, m, brokenDir)

	for _, tc := range []struct {
		id, path string
	}{
		{"sender-none", "/not-running"},
		{"sender-broken", "/broken"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			code, out := asCaller(t, m, "extension", "point-owner", "POST",
				"/api/v1/extensions/"+tc.id+tc.path, `{}`)
			if code != 409 || out["code"] != "extension_not_called" {
				t.Fatalf("%s: code=%d body=%v, want 409 extension_not_called", tc.id, code, out)
			}
		})
	}
}

func switchContribution(t *testing.T, m *extmgr.Manager, id, point, cid string, enabled bool) {
	t.Helper()
	code, out := call(t, m, "PUT", fmt.Sprintf("/api/v1/extensions/%s/-/contributions/%s/%s", id, point, cid),
		fmt.Sprintf(`{"enabled":%t}`, enabled), fullHeaders)
	if code != 200 {
		t.Fatalf("switch %s %d: %v", point, code, out)
	}
}

func setEnabled(t *testing.T, m *extmgr.Manager, id string, enabled bool) {
	t.Helper()
	code, out := call(t, m, "PUT", "/api/v1/extensions/"+id+"/-/enabled",
		fmt.Sprintf(`{"enabled":%t}`, enabled), fullHeaders)
	if code != 200 {
		t.Fatalf("setEnabled %s %d: %v", id, code, out)
	}
}

// TestFullHubGrantForwardsOrdinaryPath covers the all-scopes token: EveryScope does not contain the dynamic
// extensions.call:<id> name, but the recorded hub_api grant authorizes ordinary extension HTTP.
func TestFullHubGrantForwardsOrdinaryPath(t *testing.T) {
	m := startManager(t)
	sender := startFakeExtension(t, "sender", `{
      "manifest_version": 1, "id": "sender", "name": "Sender", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"point-owner.sender": [{"id": "d", "invoke_path": "/outbound/send"}]}
    }`)
	ownerFull := startFakeExtension(t, "owner-full", `{
      "manifest_version": 1, "id": "owner-full", "name": "Owner Full", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "permissions": {"hub_api": true},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"api": [{"id": "ownerapi", "prefix": "ownerapi"}]},
      "exports": {"extension_points": [{"id": "sender", "version": 2, "invoke_http": true}]}
    }`)
	installRemote(t, m, sender)
	installRemote(t, m, ownerFull)
	waitReady(t, m, "sender")

	code, out := asCaller(t, m, "extension", "owner-full", "GET", "/api/v1/extensions/sender/count", "")
	if code != 200 || out["calls"] == nil {
		t.Fatalf("full-hub owner ordinary path not forwarded: %d %v", code, out)
	}
}

// TestInvokeRefusedWhileRegistrantInitializingThenDelivered covers an on_startup registrant still in initialize:
// BeginHTTP does not wait for it, and the post-start guard refuses before the request is sent. Once initialized, the
// same owner call is delivered exactly once.
func TestInvokeRefusedWhileRegistrantInitializingThenDelivered(t *testing.T) {
	m := startManager(t)
	owner := startFakeExtension(t, "point-owner", `{
      "manifest_version": 1, "id": "point-owner", "name": "Owner", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"api": [{"id": "ownerapi", "prefix": "ownerapi"}]},
      "exports": {"extension_points": [{"id": "sender", "version": 2, "invoke_http": true}]}
    }`)
	sender := startFakeExtension(t, "sender", `{
      "manifest_version": 1, "id": "sender", "name": "Sender", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"point-owner.sender": [{"id": "d", "invoke_path": "/outbound/send"}]}
    }`)
	sender.initEntered = make(chan struct{}, 1)
	sender.releaseInit = make(chan struct{})
	installRemote(t, m, owner)
	installRemote(t, m, sender)
	select {
	case <-sender.initEntered:
	case <-time.After(15 * time.Second):
		t.Fatal("sender initialize did not start")
	}

	path := "/api/v1/extensions/sender/outbound/send"
	code, out := asCaller(t, m, "extension", "point-owner", "POST", path, `{}`)
	if code != http.StatusConflict || out["code"] != "extension_not_called" {
		t.Fatalf("while initializing: %d %v, want 409 extension_not_called", code, out)
	}
	if sender.calls.Load() != 0 {
		t.Fatalf("registrant received %d calls before ready", sender.calls.Load())
	}

	close(sender.releaseInit)
	timeout := time.After(15 * time.Second)
	for {
		code, out = asCaller(t, m, "extension", "point-owner", "POST", path, `{}`)
		if code == http.StatusOK {
			break
		}
		select {
		case <-timeout:
			t.Fatalf("after initialize: %d %v", code, out)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if sender.calls.Load() != 1 {
		t.Fatalf("registrant calls = %d, want 1 after ready", sender.calls.Load())
	}
}

// TestCallerLivenessIsBoundToItsOwnRegistration verifies a live same-path registration for owner B does not rescue
// owner A after A's contribution was switched off: A is not delivered, while B is.
func TestCallerLivenessIsBoundToItsOwnRegistration(t *testing.T) {
	m := startManager(t)
	ownerA := startFakeExtension(t, "owner-a", `{
      "manifest_version": 1, "id": "owner-a", "name": "A", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"api": [{"id": "ownerapi-a", "prefix": "ownerapi-a"}]},
      "exports": {"extension_points": [{"id": "sender", "version": 2, "invoke_http": true}]}
    }`)
	ownerB := startFakeExtension(t, "owner-b", `{
      "manifest_version": 1, "id": "owner-b", "name": "B", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {"api": [{"id": "ownerapi-b", "prefix": "ownerapi-b"}]},
      "exports": {"extension_points": [{"id": "sender", "version": 2, "invoke_http": true}]}
    }`)
	sender := startFakeExtension(t, "sender", `{
      "manifest_version": 1, "id": "sender", "name": "Sender", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "runtime": {"command": {"linux-amd64": "bin/x"}, "http": true},
      "activation_events": ["on_startup"],
      "contributes": {
        "owner-a.sender": [{"id": "a", "invoke_path": "/outbound/send"}],
        "owner-b.sender": [{"id": "b", "invoke_path": "/outbound/send"}]
      }
    }`)
	installRemote(t, m, ownerA)
	installRemote(t, m, ownerB)
	installRemote(t, m, sender)
	waitReady(t, m, "sender")
	switchContribution(t, m, "sender", "owner-a.sender", "a", false)

	path := "/api/v1/extensions/sender/outbound/send"
	before := sender.calls.Load()
	code, out := asCaller(t, m, "extension", "owner-a", "POST", path, `{}`)
	if code != http.StatusConflict || out["code"] != "extension_not_called" {
		t.Fatalf("A code=%d body=%v, want 409 extension_not_called", code, out)
	}
	if sender.calls.Load() != before {
		t.Fatalf("registrant received A's call: %d -> %d", before, sender.calls.Load())
	}
	code, out = waitInvokeDelivered(t, m, "extension", "owner-b", path, `{}`)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("B code=%d body=%v, want 200", code, out)
	}
	if sender.calls.Load() != before+1 {
		t.Fatalf("registrant calls = %d, want %d", sender.calls.Load(), before+1)
	}
}
