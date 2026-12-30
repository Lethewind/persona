package syncsucc_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	_ "github.com/nwverse/persona/server/internal/modules/all"
)

// managed is a running extension manager.
type managed struct {
	t       *testing.T
	manager *extmgr.Manager
	dir     string
	mu      sync.Mutex
	log     []string
}

func openStore(t *testing.T) *db.DB {
	t.Helper()
	store, _ := openStoreAt(t)
	return store
}

// openStoreAt also says where the test's own database is.
func openStoreAt(t *testing.T) (*db.DB, string) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	lease, err := store.AcquireManagerWriterLease(ctx, "syncsucc-test", 5*time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("writer lease: %v", err)
	}
	store.SetWriterLease(lease)
	return store, url
}

// newManaged has the extension example, which has a connector, switched off.
func newManaged(t *testing.T, contributes string) *managed {
	t.Helper()
	m := startManaged(t, openStore(t))
	m.install("example", `"contributes": {`+contributes+`}`)
	m.do("PUT", "/api/v1/connectors/examplesync/settings", map[string]any{"enabled": false}, http.StatusOK)
	if got := m.status(); got != "stopped" {
		t.Fatalf("with its connector off it is %q", got)
	}
	return m
}

func startManaged(t *testing.T, store *db.DB) *managed {
	t.Helper()
	return startManagedWith(t, store, nil, extmgr.FeishuBotSettings{})
}

// startManagedWith also takes a changed configuration and the bot's saved settings.
func startManagedWith(t *testing.T, store extmgr.Store, change func(*extmgr.Config), bot extmgr.FeishuBotSettings) *managed {
	t.Helper()
	ctx := t.Context()
	// The program is this test binary, outside its package.
	if err := store.PutSetting(ctx, "extension_sandbox", json.RawMessage(`{"seeded":true,"on":{"example":false}}`)); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "ss-") // short: sockets live under it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	config := &extmgr.Config{Listen: ":18660", Token: "synthetic", PublicURL: "http://hub.example:18660"}
	if change != nil {
		change(config)
		if err := store.PutSetting(ctx, "bots.feishu", bot); err != nil {
			t.Fatal(err)
		}
	}
	m := &managed{t: t, dir: dir}
	m.manager = extmgr.New(extmgr.Options{Dir: filepath.Join(dir, "home"), Store: store, Lang: func() i18n.Lang { return i18n.En },
		Config: config,
		Logf: func(format string, args ...any) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.log = append(m.log, fmt.Sprintf(format, args...))
		}})
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.manager.Run(run) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-m.manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}
	return m
}

// install installs a directory and reports whether it reconnected retained test data.
func (m *managed) install(id, parts string) bool {
	m.t.Helper()
	pkg := filepath.Join(m.dir, "pkg-"+id)
	for name, body := range packageFiles(m.t, id, "1.0.0", parts) {
		path := filepath.Join(pkg, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			m.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			m.t.Fatal(err)
		}
	}
	preview := m.do("POST", "/api/v1/extensions/-/preview", map[string]any{"source": "dir:" + pkg}, http.StatusOK)
	body := map[string]any{"permissions_digest": preview["permissions_digest"]}
	key := preview["preview_id"].(string)
	offer, reconnect := preview["reconnect"].(map[string]any)
	if reconnect {
		// Reinstalling after keep_data must explicitly reconnect the test's note.
		items, _ := offer["items"].([]any)
		if len(items) != 1 {
			m.t.Fatalf("expected one retained record space, got %d", len(items))
		}
		item := items[0].(map[string]any)
		body["storage_confirmation"] = map[string]any{"preview_id": key, "choices": map[string]any{key: item["request_id"]}}
	} else {
		body["preview_id"] = key
	}
	m.do("POST", "/api/v1/extensions/-/install", body, http.StatusOK)
	return reconnect
}

// packageFiles is a package whose program is this test binary.
func packageFiles(t *testing.T, id, version, parts string) map[string]string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"bin/run": "#!/bin/sh\nSYNCSUCC_TEST_PLUGIN=1 exec " + self + "\n",
		extension.ManifestFile: fmt.Sprintf(`{"manifest_version": 1, "id": %q, "name": "Example", "version": %q, "engines": {"extension_protocol": 1},
			"runtime": {"command": {%q: "bin/run"}, "rpc": "stdio"}, %s}`, id, version, runtime.GOOS+"-"+runtime.GOARCH, parts)}
}

func (m *managed) do(method, path string, body any, want int) map[string]any {
	m.t.Helper()
	code, out := m.send(method, path, body)
	if code != want {
		m.t.Fatalf("%s %s: %d %v", method, path, code, out)
	}
	return out
}

func (m *managed) send(method, path string, body any) (int, map[string]any) {
	m.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequestWithContext(m.t.Context(), method, path, strings.NewReader(string(raw)))
	r.Header.Set(extwire.HeaderRole, "full")
	r.Header.Set(extwire.HeaderOwner, "1") // the master token on this machine, which may install a directory
	r.Header.Set(extwire.HeaderAdmin, "1")
	w := httptest.NewRecorder()
	m.manager.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (m *managed) status() string {
	m.t.Helper()
	return fmt.Sprint(m.do("GET", "/api/v1/extensions/example/-/", nil, http.StatusOK)["status"])
}

func (m *managed) logged(text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Contains(strings.Join(m.log, "\n"), text)
}

const exampleConnector = `"connectors": [{"id": "examplesync", "name": "Example sync", "capabilities": ["status"]}],
	"ui": [{"id": "page", "title": "Example", "placement": "extension_page"}]`

// A connector's switch is what runs its program: off, a call does not.
func TestACallDoesNotStartAConnectorWithoutTokens(t *testing.T) {
	m := newManaged(t, exampleConnector)
	m.do("POST", "/api/v1/extensions/example/-/ui/page", map[string]any{"method": "ui.render"}, http.StatusBadGateway)
	if got := m.status(); got != "stopped" {
		t.Fatalf("a call made it %q", got)
	}
}

// The app's tokens come from the program also while its connector is off, and from nothing once it is switched off.
func TestACallStartsATokenProviderUntilItIsSwitchedOff(t *testing.T) {
	if !botport.InBuild() {
		t.Skip("this build has no bot to ask for a token")
	}
	m := newManaged(t, exampleConnector+`, "lark_token_providers": [{"id": "app", "name": "Example", "kinds": ["feishu", "lark"]}]`)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","bot":{"open_id":"ou_bot","app_name":"Example","activate_status":2}}`))
	}))
	defer platform.Close()
	m.do("POST", "/api/v1/bots/feishu/token-source", map[string]any{"provider": "example/app", "app_id": "cli_example", "domain": platform.URL}, http.StatusOK)
	if got := m.status(); got != "running" {
		t.Fatalf("a token call left it %q", got)
	}
	m.do("PUT", "/api/v1/extensions/example/-/enabled", map[string]any{"enabled": false}, http.StatusOK)
	m.do("POST", "/api/v1/bots/feishu/token-source/test", nil, http.StatusBadGateway)
	if !m.logged("lark_tokens.tenant for app cli_example: no_provider") {
		t.Fatal("the refusal does not say that no provider is on")
	}
}
